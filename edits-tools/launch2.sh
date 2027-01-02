head=$1; script=$2; out=$3; deadline=${4:-3600}; log=${out%.log}-launch.log
for try in 1 2 3 4 5; do
  "$LEGION_REMOTE_TEST" --ref "$head" --deadline "$deadline" --out "$out" --sh "$(cat "$script")" > "$log" 2>&1; code=$?
  echo "try $try exit $code"; tail -4 "$log" | cut -c1-400
  grep -q 'job builds/' "$log" && break
  grep -q 'was killed\|Killed\|cannot get credentials' "$log" || break
  perl -e 'select(undef,undef,undef,30)'
done
