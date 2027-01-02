# mg14/join.sh: mg13/join2 joined with #22458's join 2ebd1003; only migrations_written_once_test.go may conflict, and it keeps the lines of both
cd /legion/scratch/tmp/sc; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
A=$(cat mg13/join2); B=2ebd1003528025ff0a32b25f8afb87c87ba690f2; F=packages/envoy/internal/dispatch/store/migrations_written_once_test.go; P=packages/envoy/internal/dispatch/store/migrations
$L cat-file -e $B 2>/dev/null || $L fetch -q --no-write-fetch-head origin $B:refs/scratch-impl10/j22458 || exit 1
$L log -1 --format='%H %cI %an %s%nparents %P' $B; echo "bases: $($L merge-base --all $A $B | tr '\n' ' ')"
$L merge-tree --write-tree --name-only --messages $A $B > mg14/mt; echo "merge exit $?"; sed -n '2,/^$/p' mg14/mt; grep CONFLICT mg14/mt
[ "$(sed -n '2,/^$/p' mg14/mt | grep -c .)" = 1 ] && [ "$(sed -n 2p mg14/mt)" = "$F" ] || { echo "not that one file"; exit 1; }
T=$(sed -n 1p mg14/mt); $L cat-file blob $T:$F > mg14/once.conflict; grep -n -A30 '^<<<<<<< ' mg14/once.conflict | cut -c1-220
