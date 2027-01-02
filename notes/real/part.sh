# part.sh <commit> <out prefix> <label>...: these targets alone in one job
C=$1; out=$2; shift 2; L=(); for l in "$@"; do L+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref $C "${L[@]}" --out $out.log > $out.out 2>&1; echo "exit $?"
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $out.out | head -1
grep -aE "^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | cut -c1-170
grep -a -- '--- FAIL' $out.log | sort -u | cut -c1-200 | sed -n 1,40p
