# mg13/carry.sh <ref>: carries the join (mg12/join, mg12/join2) from the old group to the group at <ref>; makes mg13/join and mg13/join2
cd /legion/scratch/tmp/sc; REF=$1; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"
O=$(cat mg12/group); H=$(cat head24); J=$(cat mg12/join); J2=$(cat mg12/join2)
$L fetch -q --no-write-fetch-head origin $REF:refs/scratch-impl10/g5b || exit 1; X=$($L rev-parse refs/scratch-impl10/g5b); echo $X > mg13/group; echo "group $X: $($L log -1 --format='%cI %s' $X | cut -c1-120)"
$L merge-tree --write-tree --name-only --messages --merge-base=$O $J $X > mg13/mt; echo "carry exit $?"
python3 -I mg13/solve3.py || exit 1; T=$(cat mg13/tree); T2=$(cat mg13/tree2)
echo "== my files against the group that are not in my change, and the other way"; $L diff-tree -r --name-only $X $T | sort > mg13/vs-group; comm -3 <(cut -f2 mg12/mine | sort) mg13/vs-group
echo "== my part differs from the old join's in"; while read -r f; do a=$($L diff-tree -p $O $J -- "$f" | grep '^[-+]' | grep -v '^\(---\|+++\)' | md5sum); b=$($L diff-tree -p $X $T -- "$f" | grep '^[-+]' | grep -v '^\(---\|+++\)' | md5sum); [ "$a" = "$b" ] || echo "$f"; done < mg13/vs-group
P=packages/envoy/internal/dispatch/store/migrations; echo "== left markers or leftovers"; $L grep -nE '^(<<<<<<<|>>>>>>>) ' $T -- packages | head; $L grep -nE 'enabled=true|specSourceCommand|listSpecSources|"architecture-sources", "' $T -- packages/envoy/internal/dispatch/api packages/envoy/cmd/dispatch packages/envoy-client/src | cut -c42-230 | head -20
echo "== equal migration numbers: $($L ls-tree --name-only $T:$P | grep '\.up\.sql' | cut -c1-14 | sort | uniq -d | tr '\n' ' ')"
echo "== migrations new in this group"; $L diff-tree -r --name-status $O $X -- $P | sed 's#packages/.*/##' | grep -v down.sql
$L diff-tree -r -p -U0 $O $X > mg13/groups.diff; echo "== its new lines about my subject"; awk '/^\+\+\+ /{f=substr($0,7)} /^\+[^+]/{print f": "substr($0,2)}' mg13/groups.diff | grep -iE 'spec[-_ ]?sources?\b|SpecSource|component_facts|architecture_sources|recordComponentFacts|DeleteOrphanComponentFacts|(function|trigger)[^:]*(component|architecture)' | cut -c1-230 | head -40
export GIT_AUTHOR_NAME="$($L log -1 --format=%an $J)" GIT_AUTHOR_EMAIL="$($L log -1 --format=%ae $J)"; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$($L log -1 --format=%B $J | sed 's/group g0102-5$/group g0102-5b/' | $L commit-tree $T -p $H -p $X); K2=$($L log -1 --format=%B $J2 | $L commit-tree $T2 -p $K); echo $K > mg13/join; echo $K2 > mg13/join2; echo "join $K, with the entries $K2"; $L diff --stat $K $K2 | tail -1
$L push origin +$K2:refs/heads/scratch/infra-10507-sources-components-n27 2>&1 | tail -1
