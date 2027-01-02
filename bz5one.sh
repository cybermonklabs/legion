set -u; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m GIT_CONFIG_KEY_3=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_3=16m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
cd /legion/scratch/tmp/sc; n=$1; C=$2; shift 2
args=(); for l in "$@"; do case $l in //*) args+=(--bazel "$l");; *) args+=("$l");; esac; done
case $n in [prqcsx]1[0-9]*) args+=(--cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi);; esac
for try in 1 2 3 4; do
  "$LEGION_REMOTE_TEST" --ref "$C" "${args[@]}" --out "$n.txt" --tail 60 --title "INFRA-10507 $n" > "$n.log" 2>&1; rc=$?
  [ $rc = 70 ] && ! grep -q 'attempt 1: pod' "$n.log" && grep -qE 'refused the Job|cannot get credentials' "$n.log" || break
  cp "$n.log" "$n.log.try$try"; sleep 30
done
echo "$n exit $rc after $try"
grep -E '^(//|FAIL|--- FAIL|Executed|ERROR)|gs://|FAILED|not tested' "$n.txt" | sort -u | cut -c1-240 | tail -60
