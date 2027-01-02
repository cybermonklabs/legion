# lock.sh <out file of the launch> <command...>: the architect's launch lock around one launch; given back when the Job stands or the launch ends
L=/legion/scratch/tmp/launching-10507; O=$1; shift
[ -e /legion/scratch/tmp/m23/lock.ended ] && { rm -f "$O"; exec "$@"; }
if [ "${AFTER_NEXT:-}" = 1 ]; then
  a=$(stat -c %i $L 2>/dev/null); free=0; n=0
  while [ $n -lt 120 ]; do n=$((n+1)); b=$(stat -c %i $L 2>/dev/null); if [ -z "$b" ]; then free=$((free+1)); [ $free -ge 5 ] && break; else [ $free -gt 0 ] && break; [ "$b" != "$a" ] && break; fi; find $L -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; sleep 5; done
fi
while [ "${PATIENT:-}" = 1 ]; do free=0; while [ $free -lt 18 ]; do if [ -d $L ]; then free=0; find $L -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; else free=$((free+1)); fi; sleep 5; done; mkdir $L 2>/dev/null && break; done
until [ "${PATIENT:-}" = 1 ] || mkdir $L 2>/dev/null; do find $L -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; sleep 5; done
echo "$(date -u +%H:%M:%S) lock taken"; rm -f "$O" /legion/scratch/tmp/m23/lock.released; B=$(date +%s)
( until grep -q 'job builds/legion-rt-' "$O" 2>/dev/null; do sleep 2; kill -0 $$ 2>/dev/null || break; [ $(( $(date +%s) - B )) -lt 900 ] && touch -c $L; done; rmdir $L 2>/dev/null; date -u +%H:%M:%S > /legion/scratch/tmp/m23/lock.released ) & W=$!
"$@"; E=$?; kill -0 $W 2>/dev/null && { kill $W; rmdir $L 2>/dev/null; echo "launch ended with no Job seen: lock given back"; }
exit $E
