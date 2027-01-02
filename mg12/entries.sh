# mg12/entries.sh: on the join, takes the spec sources out of the group's three changelog entries (mg12/join2)
cd /legion/scratch/tmp/sc; L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
J=$(cat mg12/join); F=.changes/unreleased/INFRA-10470-me-and-spec-sources-Changed-20270102-020000.yaml
cat > mg12/entry.yaml <<'Y'
kind: Changed
body: |-
  The `dispatch` command asks `GET /api/v2/me` who its credential acts for. What the command prints
  stays the same.
time: 2027-01-02T02:00:00Z
custom:
  Issue: INFRA-10470
Y
B=$($L hash-object -w mg12/entry.yaml); export GIT_INDEX_FILE=$PWD/mg12/index2; rm -f mg12/index2; $L read-tree $J
for p in packages/claude-envoy packages/pi-envoy plugins/pi-dispatch; do $L update-index --cacheinfo 100644,$B,$p/$F; done; T=$($L write-tree); unset GIT_INDEX_FILE; rm -f mg12/index2
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $J)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $J)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$( (printf 'INFRA-10507: the unreleased entries of the dispatch command no longer name the spec sources\n\nThe command spec-source and the setting spec-sources leave in the same release.\n\nLegion-Role: implementer\n'; $L log -1 --format='%(trailers:key=Omp-Session)' $J | grep .) | $L commit-tree $T -p $J); echo $K > mg12/join2; echo "join2 $K"; $L diff --stat $J $K | cut -c1-150
$L push origin $K:refs/heads/scratch/infra-10507-sources-components-n26 2>&1 | tail -1
