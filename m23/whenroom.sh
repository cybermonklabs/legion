# whenroom.sh <name> <command...>: starts the launch once the pod's anonymous memory is under 10.8 GiB in two reads; gives up after WAIT seconds (900)
N=$1; shift; E=$(( $(date +%s) + ${WAIT:-900} )); ok=0; low=99999
while :; do
  a=$(awk '/AnonPages/{print int($2/1024)}' /proc/meminfo); [ "$a" -lt "$low" ] && low=$a
  if [ "$a" -lt 11060 ]; then ok=$((ok+1)); else ok=0; fi
  [ $ok -ge 2 ] && break
  [ "$(date +%s)" -ge $E ] && { echo "$(date -u +%H:%M:%S) $N not launched: never under 11060 MB, lowest $low MB"; exit 75; }
  sleep 5
done
echo "$(date -u +%H:%M:%S) $N launches at $a MB"; exec "$@"
