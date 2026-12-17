#!/usr/bin/env bash
# Resto shaman stat weights from Warcraft Logs boss kills, replayed in the sim.
#
#   tools/resto_weights.sh add <report link or code> <healer name>
#       Exports every boss kill the healer was in and records the pair in sources.txt.
#   tools/resto_weights.sh refresh
#       Exports every report in sources.txt again (after a tool change, or on a new machine).
#   tools/resto_weights.sh top [--tiers "PCT:N ..."] [--zones "ID ..."]
#       Restoration Shaman kills from each boss's Warcraft Logs HPS rankings in the Forever raids, one per
#       fight, exported as fights/top-*.json: N kills from each percentile tier, downward from that percentile
#       (100 = the best). Default "100:4 75:2 50:2 25:2": 10 a boss, from the best healers to average ones.
#       Run it again to refresh: new picks are exported, ones no longer picked deleted, the rest kept.
#       Zones default to Onyxia, Hyjal Summit and Barrow Deeps (3001 3002 3003).
#   tools/resto_weights.sh since [<date> | off]
#       Only fights that started at or after this date are downloaded, by add, refresh and top (stored in
#       $RESTO_WEIGHTS_DIR/since; e.g. after a patch that changed boss damage). Without an argument, shows it.
#       Fights already on disk are not touched.
#   tools/resto_weights.sh list
#       The sources and the fights on disk.
#   tools/resto_weights.sh gear <character>
#       Reads the gear PawnSpec saved in game (on /reload or logout) into gear/<character>.gear.json.
#   tools/resto_weights.sh run [--gear <character>] [--with-damage] [--no-consumables] [--solo] [--iters N] [--only GLOB]
#       The fight's other priests, Holy Paladins and resto shamans are simulated too, in their logged gear, so they
#       react to your heals (fights exported before 2026-12-16 have no healer list: refresh them). --solo: only you.
#       Stat weights on every exported fight, combined by fight length, and a Pawn scale. The healer takes
#       no damage unless --with-damage (then Stamina, armor and resistances are weighed too). The output is
#       saved in results/ with the commit, settings and fight list, so a run can be compared or repeated.
#       Without --gear the sim wears the Restoration P1 BiS preset.
#   tools/resto_weights.sh update <character> [run options]
#       gear, then run --gear, then writes the Pawn scale into the PawnSpec addon (PawnSpecSimWeights.lua):
#       /reload in game and PawnSpec imports it as "Resto Shaman (sim, <name>)", picked for Restoration unless
#       another scale is picked there. Save the gear with a /reload first.
#   tools/resto_weights.sh auto <character>
#       For a watcher (tools/resto_weights-watch.sh installs one): update, but only when the saved gear or the
#       fights changed since the last auto run, and only once World of Warcraft is closed (it waits) unless PawnSpec's Sim now asked for it, with AUTO_ITERS iterations (default 1000), and a desktop notification at the end.
#   tools/resto_weights.sh compare --gear <character> <slot> <item id[:enchant]>... [--with-damage] [--iters N] [--only GLOB]
#       Effective HPS of your gear as it is against the same gear with each item in that slot (head neck
#       shoulder back chest wrist hands waist legs feet finger1 finger2 trinket1 trinket2 mainhand offhand
#       ranged), over every fight. An item keeps the enchant you have on that slot unless one is given (:0 none).
#
# Data lives in $RESTO_WEIGHTS_DIR (default ~/.local/share/wowsims-forever/replays): sources.txt, fights/,
# gear/, results/. Warcraft Logs credentials: ~/.config/warcraftlogs/credentials (see tools/wcl_timeline).
# The game's WTF folder: $WOW_WTF (default the Forever install under ~/.../battlenet).
# Haste and Stamina in the Pawn scale are set by hand: PAWN_HASTE (per 1%, default 5), PAWN_STAMINA (0.5).
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
data=${RESTO_WEIGHTS_DIR:-$HOME/.local/share/wowsims-forever/replays}
sources=$data/sources.txt
fights=$data/fights
results=$data/results
gears=$data/gear
wtf=${WOW_WTF:-/mnt/data_ssd/Games/battlenet/drive_c/Program Files (x86)/World of Warcraft/_forever_/WTF}
mkdir -p "$fights" "$results" "$gears"
touch "$sources"

# Unix time of the cutoff in $data/since: fights that started before it are not downloaded. 0 when unset.
since=0
[[ -s $data/since ]] && since=$(<"$data/since")

export_report() { # <report> <healer>
	(cd "$repo" && go run ./tools/wcl_timeline -healer "$2" -kills "$fights" -since "$since" "$1")
}

# gear/<character>.gear.json from PawnSpec's SavedVariables: item, enchant and random suffix by sim slot.
read_gear() { # <character>
	local sv
	sv=$(find "$wtf/Account" -ipath "*/$1/SavedVariables/PawnSpec.lua" 2>/dev/null | head -1)
	[[ -n $sv ]] || { echo "no PawnSpec data for '$1' under $wtf (log in with PawnSpec, then /reload)" >&2; exit 1; }
	python3 -I - "$sv" "$gears/$1.gear.json" "$repo/assets/database/db.json" <<'PY'
import json, re, sys
sv, out, db = sys.argv[1:]
text = open(sv, encoding="utf-8").read()
m = re.search(r'\["gear"\] = \{(.*?)\n\},?\n', text, re.S)
if not m:
    sys.exit("PawnSpec has no gear saved yet: /reload in game (or /pspec gear, then /reload)")
block = m.group(1)
links, n = {}, 0
for key, link, idx in re.findall(r'(?:\[(\d+)\] = )?"([^"\n]*?\|Hitem:[^"\n]*)",?(?: -- \[(\d+)\])?', block):
    n += 1
    links[int(key or idx or n)] = link
# The game's inventory slots, in the sim's order (shirt and tabard left out).
order = [1, 2, 3, 15, 5, 9, 10, 6, 7, 8, 11, 12, 13, 14, 16, 17, 18]
dbj = json.load(open(db))
names = {i["id"]: i.get("name", "?") for i in dbj["items"]}
enchants = {e.get("effectId") for e in dbj["enchants"]}
items = []
for slot in order:
    link = links.get(slot)
    if not link:
        items.append({})
        continue
    f = re.search(r"Hitem:([^|]*)", link).group(1).split(":")
    num = lambda i: int(f[i]) if i < len(f) and f[i].lstrip("-").isdigit() else 0
    item = {"id": num(0)}
    if num(1):
        item["enchant"] = num(1)
    if num(6):
        item["randomSuffix"] = abs(num(6))
    if item["id"] not in names:
        print(f"  warning: item {item['id']} (slot {slot}) is not in the sim's database: left empty", file=sys.stderr)
        items.append({})
        continue
    if item.get("enchant") and item["enchant"] not in enchants:
        print(f"  warning: enchant {item.pop('enchant')} on {names[item['id']]} is not in the sim's database: left off", file=sys.stderr)
    items.append(item)
    print(f"  {slot:2} {names.get(item['id'], '?'):40} {item}", file=sys.stderr)
when = re.search(r'\["time"\] = (\d+)', block)
json.dump({"items": items}, open(out, "w"), indent=1)
print(f"saved {out}" + (f" (recorded in game at unix time {when.group(1)})" if when else ""), file=sys.stderr)
PY
}

cmd=${1:-}
shift || true
case "$cmd" in
since)
	case ${1:-} in
	"") ;;
	off) rm -f "$data/since"; since=0 ;;
	*) since=$(date -d "$1" +%s) && echo "$since" >"$data/since" ;;
	esac
	if ((since)); then echo "only fights from $(date -d "@$since" '+%F %R %Z') on"; else echo "no cutoff"; fi
	;;
add)
	[[ $# -eq 2 ]] || { echo "usage: $0 add <report link or code> <healer name>" >&2; exit 2; }
	export_report "$1" "$2"
	# One line per report and healer: "<report>\t<healer>".
	if ! grep -qxF "$1"$'\t'"$2" "$sources"; then
		printf '%s\t%s\n' "$1" "$2" >>"$sources"
	fi
	;;
top)
	tiers="100:4 75:2 50:2 25:2" zones="3001 3002 3003"
	while [[ $# -gt 0 ]]; do
		case $1 in
		--tiers) tiers=$2; shift 2 ;;
		--zones) zones=$2; shift 2 ;;
		*) echo "unknown option $1" >&2; exit 2 ;;
		esac
	done
	list=$(mktemp)
	trap 'rm -f "$list"' EXIT
	python3 -I - "$tiers" "$zones" "$since" >"$list" <<'PY'
import base64, json, os, re, sys, urllib.request
tiers = [(float(t.split(":")[0]), int(t.split(":")[1])) for t in sys.argv[1].split()]
zones = [int(z) for z in sys.argv[2].split()]
since_ms = int(sys.argv[3]) * 1000
kv = {}
if os.environ.get("WCL_CLIENT_ID"):
    kv = {k: os.environ[k] for k in ("WCL_CLIENT_ID", "WCL_CLIENT_SECRET")}
else:
    for line in open(os.path.expanduser("~/.config/warcraftlogs/credentials")):
        k, _, v = line.strip().partition("=")
        kv[k.strip()] = v.strip()
auth = base64.b64encode(f"{kv['WCL_CLIENT_ID']}:{kv['WCL_CLIENT_SECRET']}".encode()).decode()
req = urllib.request.Request("https://www.warcraftlogs.com/oauth/token", data=b"grant_type=client_credentials",
                             headers={"Authorization": "Basic " + auth})
token = json.load(urllib.request.urlopen(req))["access_token"]
def q(query, variables):
    req = urllib.request.Request("https://www.warcraftlogs.com/api/v2/client",
                                 data=json.dumps({"query": query, "variables": variables}).encode(),
                                 headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
    out = json.load(urllib.request.urlopen(req))
    if "errors" in out:
        sys.exit(f"Warcraft Logs: {out['errors']}")
    return out["data"]
slug = lambda t: re.sub(r"[^a-z0-9]+", "", t.lower())
seen_enc = set()
for zone in zones:
    for enc in q("query($z:Int){worldData{zone(id:$z){encounters{id name}}}}", {"z": zone})["worldData"]["zone"]["encounters"]:
        if enc["id"] in seen_enc:
            continue
        seen_enc.add(enc["id"])
        # Every ranking of the boss, best first, one per fight: two shamans of one kill would count it twice.
        ranks, fights, page = [], set(), 1
        while True:
            r = q('query($e:Int,$p:Int){worldData{encounter(id:$e){characterRankings(className:"Shaman",specName:"Restoration",metric:hps,page:$p)}}}',
                  {"e": enc["id"], "p": page})["worldData"]["encounter"]["characterRankings"]
            for rank in r.get("rankings", []):
                key = (rank["report"]["code"], rank["report"]["fightID"])
                if rank.get("startTime", 0) < since_ms:
                    continue
                if key not in fights:
                    fights.add(key)
                    ranks.append(rank)
            if not r.get("hasMorePages"):
                break
            page += 1
        picked, taken = 0, set()
        for pct, n in tiers:
            # From the tier's place in the list downward, skipping fights an earlier tier took.
            k = min(len(ranks), int(round((100 - pct) / 100 * len(ranks))))
            got = 0
            while k < len(ranks) and got < n:
                rank = ranks[k]
                key = (rank["report"]["code"], rank["report"]["fightID"])
                k += 1
                if key in taken:
                    continue
                taken.add(key)
                got += 1
                picked += 1
                # file name, report, fight, healer, boss, HPS, percentile
                print(f"top-{slug(enc['name'])}-{key[0]}-{key[1]}-{slug(rank['name'].split()[0])}.json\t{key[0]}\t{key[1]}\t{rank['name']}\t{enc['name']}\t{rank['amount']:.0f}\t{100 - 100 * (k - 1) / len(ranks):.0f}")
        print(f"{enc['name']}: {picked} fights of {len(ranks)} ranked", file=sys.stderr)
PY
	[[ -s $list ]] || { echo "no rankings found" >&2; exit 1; }
	# Ones that left the top: deleted. New ones: exported.
	# Only the bosses this run ranked: --zones for one raid leaves the others' fights alone.
	bosses=$(cut -f1 "$list" | sed -E 's/^(top-[a-z0-9]+)-.*/\1-/' | sort -u)
	for old in "$fights"/top-*.json; do
		[[ -e $old ]] || continue
		base=$(basename "$old")
		grep -qxF "$(sed -E 's/^(top-[a-z0-9]+)-.*/\1-/' <<<"$base")" <<<"$bosses" || continue
		cut -f1 "$list" | grep -qxF "$base" || { echo "dropped $base"; rm -f "$old"; }
	done
	bin=$(mktemp -d)
	(cd "$repo" && go build -o "$bin/wcl_timeline" ./tools/wcl_timeline)
	added=0 failed=0
	while IFS=$'\t' read -r file code fight name boss hps pct; do
		[[ -e $fights/$file ]] && continue
		if "$bin/wcl_timeline" -fight "$fight" -healer "$name" -o "$fights/$file" "$code" >/dev/null 2>"$bin/err"; then
			echo "added $file ($boss, $name, $hps HPS, percentile $pct)"
			added=$((added + 1))
		else
			echo "skipped $file: $(tail -1 "$bin/err")" >&2
			rm -f "$fights/$file"
			failed=$((failed + 1))
		fi
	done <"$list"
	rm -rf "$bin"
	echo "top fights: $(ls "$fights"/top-*.json 2>/dev/null | wc -l) on disk, $added added, $failed skipped"
	;;
refresh)
	while IFS=$'\t' read -r report healer; do
		[[ -n $report ]] && export_report "$report" "$healer"
	done <"$sources"
	;;
list)
	echo "sources ($sources):"
	sed 's/^/  /' "$sources"
	echo "fights ($fights):"
	compgen -G "$fights/*.json" >/dev/null || exit 0
	python3 -I - "$fights"/*.json <<'PY'
import json, os, sys
for path in sys.argv[1:]:
    d = json.load(open(path))
    healer = next((p["name"] for p in d["players"] if p["id"] == d["replacedPlayer"]), "?")
    print(f"  {os.path.basename(path):40} {d['name'][:30]:30} {d['duration']:4.0f}s  {len(d['players']):2} players  healer {healer}")
PY
	;;
gear)
	[[ $# -eq 1 ]] || { echo "usage: $0 gear <character>" >&2; exit 2; }
	read_gear "$1"
	;;
update)
	[[ $# -ge 1 ]] || { echo "usage: $0 update <character> [run options]" >&2; exit 2; }
	char=$1
	shift
	read_gear "$char"
	"$0" run --gear "$char" "$@"
	result=$(ls -t "$results"/*.txt | grep -v -- -compare- | head -1)
	addon="$wtf/../Interface/AddOns/PawnSpec"
	[[ -d $addon ]] || { echo "no PawnSpec addon at $addon" >&2; exit 1; }
	python3 -I - "$result" "$char" "$data/simweights.json" "$addon/PawnSpecSimWeights.lua" <<'PY'
import json, os, re, sys, time
result, char, store, lua = sys.argv[1:]
text = open(result, encoding="utf-8").read()
m = re.search(r"PAWN (\( Pawn: v1: .*\))", text)
if not m:
    sys.exit(f"no Pawn scale in {result}: did the run fail?")
name = char.split("-")[0]
scale = re.sub(r'"[^"]*"', f'"Resto Shaman (sim, {name})"', m.group(1), count=1)
fights = len(re.findall(r"^#   ", text, re.M))
damage = re.search(r"healer takes damage: (\w+)", text).group(1)
entries = json.load(open(store)) if os.path.exists(store) else {}
entries[char] = {"scale": scale, "spec": 3, "made": time.strftime("%Y-%m-%d %H:%M"),
                 "note": f"{fights} fights, damage taken {damage}, {os.path.basename(result)}"}
json.dump(entries, open(store, "w"), indent=1, ensure_ascii=False)
q = lambda v: '"' + str(v).replace("\\", "\\\\").replace('"', '\\"') + '"'
out = ["-- Written by tools/resto_weights.sh update in wowsims-forever; edits here are overwritten.",
       "-- [character] = { scale = Pawn scale tag, spec = Pawn spec id, made = when, note = what it was run on }",
       "PawnSpecSimWeights = {"]
for key, e in sorted(entries.items()):
    out.append(f"    [{q(key)}] = {{ scale = {q(e['scale'])}, spec = {e['spec']}, made = {q(e['made'])}, note = {q(e['note'])} }},")
out.append("}")
open(lua, "w", encoding="utf-8").write("\n".join(out) + "\n")
print(f"wrote {lua}:\n  {scale}\n/reload in game to import it")
PY
	;;
auto)
	[[ $# -eq 1 ]] || { echo "usage: $0 auto <character>" >&2; exit 2; }
	char=$1
	# The gear and the fights: new gear or newly added fights both call for a run.
	last=$data/auto-$char.last
	changed() {
		read_gear "$char"
		hash=$(cat "$gears/$char.gear.json" "$fights"/*.json | sha256sum | cut -c1-64)
		! [[ -f $last && $(cat "$last") == "$hash" ]]
	}
	# Not while the game runs: wait for it to close, then read the gear again (logging out saves it once more,
	# while this unit is still active, so the watcher would not start it again). Unless asked in game: PawnSpec's
	# "Sim now" button (or /pspec sim) saves a newer simNow than the last one seen, which runs it right away, even
	# on unchanged gear and fights.
	wow_running() { pgrep -x 'Wow(Classic)?(-64)?\.exe' >/dev/null || pgrep -f '_forever_/Wow\.exe' >/dev/null; }
	asked=$data/auto-$char.simnow
	sim_asked() {
		local sv now
		sv=$(find "$wtf/Account" -ipath "*/$char/SavedVariables/PawnSpec.lua" 2>/dev/null | head -1)
		now=$(grep -oP '\["simNow"\] = \K[0-9]+' "$sv" 2>/dev/null | head -1)
		[[ -n $now && $now -gt $(cat "$asked" 2>/dev/null || echo 0) ]] || return 1
		echo "$now" >"$asked"
	}
	force=0
	sim_asked && force=1
	if ! changed && ((!force)); then
		echo "gear and fights unchanged since the last auto run: nothing to do"
		exit 0
	fi
	if ((!force)) && wow_running; then
		echo "waiting for World of Warcraft to close (or Sim now in PawnSpec)"
		while wow_running; do
			sim_asked && { force=1; break; }
			sleep 30
		done
		if ! changed && ((!force)); then
			echo "gear and fights unchanged since the last auto run: nothing to do"
			exit 0
		fi
	fi
	# One notification, replaced as the run goes: percent of the fights' seconds done, and time left.
	nid=0
	notify() { # <title> <body> [percent]
		command -v notify-send >/dev/null || return 0
		local args=(-a "resto weights" -p -r "$nid")
		[[ -n ${3:-} ]] && args+=(-h "int:value:$3")
		nid=$(notify-send "${args[@]}" "$1" "$2" 2>/dev/null) || nid=0
	}
	total=$(python3 -I -c 'import json,sys; print(int(sum(json.load(open(f))["duration"] for f in sys.argv[1:])))' "$fights"/*.json)
	count=$(ls "$fights"/*.json | wc -l)
	notify "Sim started: 0%" "$count fights for $char, low priority." 0
	start=$(date +%s) done=0 n=0
	status=$data/auto-$char.status
	set +o pipefail
	"$0" update "$char" --iters "${AUTO_ITERS:-1000}" 2>&1 | tee "$status" | while IFS= read -r line; do
		echo "$line"
		# A fight line of the run: "  <file>.json <boss> <secs> ..." or "  <file>.json left out: ...".
		[[ $line =~ ^\ \ ([^ ]+\.json)\  ]] || continue
		secs=$(python3 -I -c 'import json,sys; print(int(json.load(open(sys.argv[1]))["duration"]))' "$fights/${BASH_REMATCH[1]}" 2>/dev/null || echo 0)
		done=$((done + secs)) n=$((n + 1))
		pct=$((100 * done / total))
		el=$(($(date +%s) - start))
		left=$((el * (total - done) / (done > 0 ? done : 1) / 60))
		notify "Sim running: $pct%" "$n of $count fights, about $left min left." "$pct"
	done
	set -o pipefail
	if grep -q "^wrote " "$status"; then
		echo "$hash" >"$last"
		notify "Sim weights ready: 100%" "/reload (or Load new weights in PawnSpec) to update your Pawn scale." 100
	else
		notify "Sim failed" "See: journalctl --user -u resto-weights@$char"
		exit 1
	fi
	;;
compare)
	damage=0 iters=1000 only='*.json' char='' slot='' picks=()
	while [[ $# -gt 0 ]]; do
		case $1 in
		--with-damage) damage=1 ;;
		--iters) iters=$2; shift ;;
		--only) only=$2; shift ;;
		--gear) char=$2; shift ;;
		*) if [[ -z $slot ]]; then slot=$1; else picks+=("$1"); fi ;;
		esac
		shift
	done
	[[ -n $char && -n $slot && ${#picks[@]} -gt 0 ]] || { echo "usage: $0 compare --gear <character> <slot> <item id[:enchant]>..." >&2; exit 2; }
	[[ -f $gears/$char.gear.json ]] || read_gear "$char"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	cp "$gears/$char.gear.json" "$tmp/worn.gear.json"
	list="$tmp/worn"
	for pick in "${picks[@]}"; do
		python3 -I - "$gears/$char.gear.json" "$slot" "$pick" "$tmp/$slot-${pick%%:*}.gear.json" "$repo/assets/database/db.json" <<'PY' || exit 1
import json, sys
src, slot, pick, out, db = sys.argv[1:]
slots = "head neck shoulder back chest wrist hands waist legs feet finger1 finger2 trinket1 trinket2 mainhand offhand ranged".split()
if slot not in slots:
    sys.exit(f"unknown slot {slot}; one of: {' '.join(slots)}")
gear = json.load(open(src))
i = slots.index(slot)
old = gear["items"][i]
item_id, _, enchant = pick.partition(":")
new = {"id": int(item_id)}
ench = int(enchant) if enchant else old.get("enchant", 0)
if ench:
    new["enchant"] = ench
gear["items"][i] = new
names = {it["id"]: it.get("name", "?") for it in json.load(open(db))["items"]}
if new["id"] not in names:
    sys.exit(f"item {new['id']} is not in the sim's database")
print(f"  {slot}: {names.get(old.get('id'), 'empty')} -> {names[new['id']]} {new}", file=sys.stderr)
json.dump(gear, open(out, "w"), indent=1)
PY
		list+=",$tmp/$slot-${pick%%:*}"
	done
	out=$results/$(date +%Y-%m-%d_%H%M%S)-compare-$slot.txt
	{
		echo "# gear compare, $(date -Iseconds), $char, slot $slot: ${picks[*]}"
		echo "# commit $(git -C "$repo" rev-parse --short HEAD)$(git -C "$repo" diff --quiet || echo ' (uncommitted changes)')"
		echo "# healer takes damage: $([[ $damage == 1 ]] && echo yes || echo no), iterations $iters, seed 101"
		echo "# gear: $(sha256sum "$gears/$char.gear.json" | cut -c1-12)"
	} >"$out"
	env=(SCRATCH_TIMELINES="$fights/$only" SCRATCH_ITERS="$iters" SCRATCH_GEARS="$list")
	[[ $damage == 1 ]] && env+=(SCRATCH_WITH_DAMAGE=1)
	(cd "$repo" && env "${env[@]}" go test -tags=with_db,scratch ./sim/shaman/restoration \
		-run 'TestReplayGearCompare$' -v -count=1 -timeout 600m) 2>&1 |
		grep -E '^  |FAIL|panic|_test.go' | tee -a "$out"
	echo "saved: $out"
	;;
run)
	damage=0 iters=3000 only='*.json' char='' cons=1 solo=0
	while [[ $# -gt 0 ]]; do
		case $1 in
		--gear) char=$2; shift ;;
		--with-damage) damage=1 ;;
		--no-consumables) cons=0 ;;
		--solo) solo=1 ;;
		--iters) iters=$2; shift ;;
		--only) only=$2; shift ;;
		*) echo "unknown option $1" >&2; exit 2 ;;
		esac
		shift
	done
	compgen -G "$fights/$only" >/dev/null || { echo "no fights match $fights/$only; add some first" >&2; exit 1; }
	if [[ -n $char && ! -f $gears/$char.gear.json ]]; then read_gear "$char"; fi
	out=$results/$(date +%Y-%m-%d_%H%M%S).txt
	{
		echo "# resto stat weights, $(date -Iseconds)"
		echo "# commit $(git -C "$repo" rev-parse --short HEAD)$(git -C "$repo" diff --quiet || echo ' (uncommitted changes)')"
		echo "# healer takes damage: $([[ $damage == 1 ]] && echo yes || echo no), iterations $iters, seed 101," \
			"PAWN_HASTE=${PAWN_HASTE:-5} PAWN_STAMINA=${PAWN_STAMINA:-0.5}"
		echo "# consumables: $([[ $cons == 1 ]] && echo "the test build's" || echo none)"
		echo "# other healers: $([[ $solo == 1 ]] && echo "logged heals" || echo "simulated (priests, Holy Paladins, resto shamans)")"
		echo "# gear: ${char:-Restoration P1 BiS preset}$([[ -n $char ]] && echo " $(sha256sum "$gears/$char.gear.json" | cut -c1-12)")"
		echo "# fights:"
		for f in "$fights"/$only; do echo "#   $(basename "$f") $(sha256sum "$f" | cut -c1-12)"; done
	} >"$out"
	env=(SCRATCH_TIMELINES="$fights/$only" SCRATCH_ITERS="$iters")
	[[ $damage == 1 ]] || env+=(SCRATCH_NO_HEALER_HITS=1)
	[[ $cons == 1 ]] || env+=(SCRATCH_NO_CONSUMABLES=1)
	[[ $solo == 0 ]] || env+=(SCRATCH_SOLO_HEALER=1)
	[[ -n $char ]] && env+=(SCRATCH_GEAR="$gears/$char")
	(cd "$repo" && env "${env[@]}" go test -tags=with_db,scratch ./sim/shaman/restoration \
		-run 'TestReplayStatWeightsAllFights$' -v -count=1 -timeout 600m) 2>&1 |
		grep -E '^  |FAIL|panic|_test.go' | tee -a "$out"
	echo "saved: $out"
	;;
*)
	sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
