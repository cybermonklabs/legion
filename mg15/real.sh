# mg15/real.sh: the real merge of main into #21551 with the solution of mg13/join2, as one merge commit; stops at a conflict; pushes nothing
cd /legion/scratch/tmp/sc; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
H=$(cat head24); J=$(cat mg13/join2); X=$(cat mg13/group); S=packages/envoy/internal/dispatch/store; P=$S/migrations
$L fetch -q --no-write-fetch-head origin refs/heads/main:refs/scratch-impl10/main-now refs/heads/legion/INFRA-10507.sources-components:refs/scratch-impl10/pr-now || exit 1
M=${MAIN:-$($L rev-parse refs/scratch-impl10/main-now)}; [ "$($L rev-parse refs/scratch-impl10/pr-now)" = "$H" ] || { echo "the pull request's head moved"; exit 1; }
$L log -1 --format='main %H %cI %s' $M
$L log --since=2027-01-02T08:00:00Z --format=%s $M > mg15/main-log; W=; for n in $(cat mg15/members); do grep -q "(#$n)" mg15/main-log || W="$W #$n"; done
[ -z "$W" ] && echo "every member is on main" || { echo "not on main yet:$W"; [ "${1:-}" = anyway ] || exit 3; }
echo "== the group's files that main holds otherwise"; $L diff-tree -r --name-only $($L merge-base $X $M) $X | sort > mg15/group-files; $L diff-tree -r --name-only $X $M | sort > mg15/main-after; comm -12 mg15/group-files mg15/main-after > mg15/otherwise; wc -l < mg15/otherwise
$L merge-tree --write-tree --name-only --messages --merge-base=$X $J $M > mg15/mt; rc=$?; echo "merge exit $rc"; T=$(sed -n 1p mg15/mt); [ $rc = 0 ] || { grep CONFLICT mg15/mt; T=$(python3 -I mg15/lists.py $T $M) || exit 2; echo "solved: $T; gofmt [$(gofmt -l mg15/once.go 2>&1)]"; }
echo "== my own lines that differ from the reviewed join"; bash mg15/mylines.sh $M $T | cut -c1-260; echo "files: $(grep -c '^diff --git' mg15/reviewed.diff) reviewed, $(grep -c '^diff --git' mg15/now.diff) now"
echo "== equal migration numbers: [$($L ls-tree --name-only $T:$P | grep '\.up\.sql' | cut -c1-14 | sort | uniq -d | tr '\n' ' ')]"
echo "== readers in the merged tree"; $L grep -nE 'enabled=true commit=|specSourceCommand|listSpecSources|dispatch_spec_source' $T -- packages plugins | cut -c1-200 | head
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $J)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $J)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$($L commit-tree $T -p $H -p $M < mg15/msg); echo $C > mg15/merge; echo $M > mg15/main; echo "merge $C"; $L log -1 --format='%P%n%B' $C
