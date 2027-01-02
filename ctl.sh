# ctl.sh <run name> <predecessor log>: the negative control at scratch-head, once the predecessor is staged
set -u; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; S=/legion/scratch/tmp/sc; cd $S; G=/legion/repos/github.com/cybermonklabs/legion/.git
export GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
for i in $(seq 1400); do grep -q 'placed the Job\|exit ' $2 2>/dev/null && break; sleep 5; done
N=$(cat scratch-head); K=$(bash control.sh $N | tail -1); [ ${#K} = 40 ] || exit 1; echo "head $N, control $K"
R=refs/heads/scratch/infra-10507-sources-components-$1
for i in 1 2 3 4 5 6; do git --git-dir=$G push --force origin $K:$R 2>&1 | tail -1; [ "$(git --git-dir=$G ls-remote origin $R | cut -f1)" = $K ] && break; sleep 20; done
bash bz.sh $1 $K //packages/envoy/cmd/dispatch:control_component_times_test --two-builds-previous legion-envoy-v102.3.0
