set -u; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m GIT_CONFIG_KEY_3=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_3=16m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
n=$1; C=$2; shift 2
for try in 1 2 3; do
  "$LEGION_REMOTE_TEST" --ref "$C" --two-builds-previous legion-envoy-v106.0.1 "$@" --out "$n.txt" --tail 60 --title "INFRA-10507 tester-10 $n" > "$n.log" 2>&1; rc=$?
  [ $rc = 70 ] && ! grep -q 'attempt 1: pod' "$n.log" && grep -qE 'refused the Job|cannot get credentials' "$n.log" || break
  cp "$n.log" "$n.log.try$try"; sleep 30
done
echo "$n exit $rc after $try"; date -u +%H:%M:%S
tail -40 "$n.log" | cut -c1-300
