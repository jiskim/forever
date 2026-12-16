#!/usr/bin/env bash
# Runs tools/resto_weights.sh auto <character> by itself whenever PawnSpec saves that character's data (every
# /reload or logout); it sims only when the gear changed. At the lowest CPU and disk priority, so the game
# never waits for it. Also a weekly timer that refreshes the top fights (resto_weights.sh top), then runs auto, so
# the weights follow the new fights.
#
#   tools/resto_weights-watch.sh install <character>    e.g. Selydah-Yheal
#   tools/resto_weights-watch.sh remove <character>
#   tools/resto_weights-watch.sh status <character>
#
# Logs: journalctl --user -u resto-weights@<character>
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
wtf=${WOW_WTF:-/mnt/data_ssd/Games/battlenet/drive_c/Program Files (x86)/World of Warcraft/_forever_/WTF}
units=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
cmd=${1:-}
char=${2:-}
[[ -n $cmd && -n $char ]] || { sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }

case $cmd in
install)
	saved=$(find "$wtf/Account" -ipath "*/$char/SavedVariables" -type d 2>/dev/null | head -1)
	[[ -n $saved ]] || { echo "no SavedVariables folder for '$char' under $wtf" >&2; exit 1; }
	mkdir -p "$units"
	cat >"$units/resto-weights@.service" <<EOF
[Unit]
Description=Resto shaman sim weights for %i's saved gear

[Service]
Type=oneshot
ExecStart=$repo/tools/resto_weights.sh auto %i
Environment=PATH=/usr/local/bin:/usr/bin:/bin:%h/go/bin
# Lowest priority: only CPU time and disk access nothing else wants.
Nice=19
CPUSchedulingPolicy=idle
IOSchedulingClass=idle
CPUWeight=1
IOWeight=1
# And off the game's cores: two of them (with their second threads), since a sim thread beside a game
# thread on one core, or every core busy, slows the game whatever the priority. RESTO_CPUS to change.
CPUAffinity=${RESTO_CPUS:-4 5 10 11}
Environment=GOMAXPROCS=4
EOF
	cat >"$units/resto-weights@$char.path" <<EOF
[Unit]
Description=Watch PawnSpec's saved data for $char

[Path]
PathChanged=$saved/PawnSpec.lua
Unit=resto-weights@$char.service

[Install]
WantedBy=default.target
EOF
	cat >"$units/resto-weights-top@.service" <<EOF
[Unit]
Description=Refresh the top resto shaman fights, then %i's sim weights

[Service]
Type=oneshot
ExecStart=$repo/tools/resto_weights.sh top
ExecStart=$repo/tools/resto_weights.sh auto %i
Environment=PATH=/usr/local/bin:/usr/bin:/bin:%h/go/bin
Nice=19
CPUSchedulingPolicy=idle
IOSchedulingClass=idle
CPUWeight=1
IOWeight=1
# And off the game's cores: two of them (with their second threads), since a sim thread beside a game
# thread on one core, or every core busy, slows the game whatever the priority. RESTO_CPUS to change.
CPUAffinity=${RESTO_CPUS:-4 5 10 11}
Environment=GOMAXPROCS=4
EOF
	cat >"$units/resto-weights-top@$char.timer" <<EOF
[Unit]
Description=Weekly refresh of the top resto shaman fights for $char

[Timer]
OnCalendar=Tue 06:00
Persistent=true
RandomizedDelaySec=1h

[Install]
WantedBy=timers.target
EOF
	systemctl --user daemon-reload
	systemctl --user enable --now "resto-weights@$char.path" "resto-weights-top@$char.timer"
	echo "watching $saved/PawnSpec.lua; top fights refreshed weekly"
	;;
remove)
	systemctl --user disable --now "resto-weights@$char.path" "resto-weights-top@$char.timer" || true
	rm -f "$units/resto-weights@$char.path" "$units/resto-weights-top@$char.timer"
	systemctl --user daemon-reload
	;;
status)
	systemctl --user --no-pager status "resto-weights@$char.path" "resto-weights@$char.service" "resto-weights-top@$char.timer" || true
	;;
*)
	echo "unknown command $cmd" >&2
	exit 2
	;;
esac
