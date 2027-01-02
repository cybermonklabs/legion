# timed.sh <commit> <out prefix> <test name> <label>...: run, then print the time of one test
C=$1; out=$2; T=$3; shift 3; bash $TMPDIR/real/part.sh $C $out "$@"
mkdir -p $out.d; gcloud storage cat "$(grep -ao 'gs://[^ ,]*/artifacts.tar.gz' $out.log $out.out | sed 's/^[^:]*://' | tail -1)" | tar -xzO --wildcards '*/test.log' > $out.d/all.log 2>/dev/null
grep -aE -- "--- [A-Z]+: $T( |/)" $out.d/all.log | cut -c1-160
