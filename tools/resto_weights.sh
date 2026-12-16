#!/usr/bin/env bash
# Resto shaman stat weights from Warcraft Logs boss kills, replayed in the sim.
#
#   tools/resto_weights.sh add <report link or code> <healer name>
#       Exports every boss kill the healer was in and records the pair in sources.txt.
#   tools/resto_weights.sh refresh
#       Exports every report in sources.txt again (after a tool change, or on a new machine).
#   tools/resto_weights.sh list
#       The sources and the fights on disk.
#   tools/resto_weights.sh run [--with-damage] [--iters N] [--only GLOB]
#       Stat weights on every exported fight, combined by fight length, and a Pawn scale. The healer takes
#       no damage unless --with-damage (then Stamina, armor and resistances are weighed too). The output is
#       saved in results/ with the commit, settings and fight list, so a run can be compared or repeated.
#
# Data lives in $RESTO_WEIGHTS_DIR (default ~/.local/share/wowsims-forever/replays): sources.txt, fights/,
# results/. Warcraft Logs credentials: ~/.config/warcraftlogs/credentials (see tools/wcl_timeline).
# Haste and Stamina in the Pawn scale are set by hand: PAWN_HASTE (per 1%, default 5), PAWN_STAMINA (0.5).
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
data=${RESTO_WEIGHTS_DIR:-$HOME/.local/share/wowsims-forever/replays}
sources=$data/sources.txt
fights=$data/fights
results=$data/results
mkdir -p "$fights" "$results"
touch "$sources"

export_report() { # <report> <healer>
	(cd "$repo" && go run ./tools/wcl_timeline -healer "$2" -kills "$fights" "$1")
}

cmd=${1:-}
shift || true
case "$cmd" in
add)
	[[ $# -eq 2 ]] || { echo "usage: $0 add <report link or code> <healer name>" >&2; exit 2; }
	export_report "$1" "$2"
	# One line per report and healer: "<report>\t<healer>".
	if ! grep -qxF "$1"$'\t'"$2" "$sources"; then
		printf '%s\t%s\n' "$1" "$2" >>"$sources"
	fi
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
run)
	damage=0 iters=3000 only='*.json'
	while [[ $# -gt 0 ]]; do
		case $1 in
		--with-damage) damage=1 ;;
		--iters) iters=$2; shift ;;
		--only) only=$2; shift ;;
		*) echo "unknown option $1" >&2; exit 2 ;;
		esac
		shift
	done
	compgen -G "$fights/$only" >/dev/null || { echo "no fights match $fights/$only; add some first" >&2; exit 1; }
	out=$results/$(date +%Y-%m-%d_%H%M%S).txt
	{
		echo "# resto stat weights, $(date -Iseconds)"
		echo "# commit $(git -C "$repo" rev-parse --short HEAD)$(git -C "$repo" diff --quiet || echo ' (uncommitted changes)')"
		echo "# healer takes damage: $([[ $damage == 1 ]] && echo yes || echo no), iterations $iters, seed 101," \
			"PAWN_HASTE=${PAWN_HASTE:-5} PAWN_STAMINA=${PAWN_STAMINA:-0.5}"
		echo "# fights:"
		for f in "$fights"/$only; do echo "#   $(basename "$f") $(sha256sum "$f" | cut -c1-12)"; done
	} >"$out"
	env=(SCRATCH_TIMELINES="$fights/$only" SCRATCH_ITERS="$iters")
	[[ $damage == 1 ]] || env+=(SCRATCH_NO_HEALER_HITS=1)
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
