# mg9/try.sh <main commit>: a trial merge of main into head19, and main's new uses of what the branch removed
set -eu; S=/legion/scratch/tmp/sc; cd $S; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
M=$1; N=$(cat head19); O=$(cat main19); echo $M > main20
git cat-file -e $M^{commit} 2>/dev/null || git fetch --no-tags --no-write-fetch-head origin $M 2>&1 | tail -2
git merge-base --is-ancestor 1fa43df4aa $M && echo "holds 1fa43df4aa"
git merge-tree --write-tree --name-only --messages $N $M > mg9/mt || true
sed -n '2,/^$/p' mg9/mt | grep . | sort > mg9/conflicts || true
echo "main $M, $(git log --oneline $O..$M | wc -l) commits"; echo "conflicts:"; cat mg9/conflicts
K='spec_source|spec-source|SpecSource|specSource|component_facts|ComponentFacts|CheckSourceAccess|SourceAccessError|DriveSpecRepo|startArchitectureGitHub'
echo "## main's added lines on what the branch removed"
git diff -U0 --no-renames -G"$K|architecture_sources" $O $M | grep -E "^(\+\+\+|\+.*($K|architecture_sources))" | cut -c1-260
echo "## both sides"; git diff --name-only $O $M | sort > mg9/main.files; git diff --name-only $O $N | sort > mg9/mine.files; comm -12 mg9/main.files mg9/mine.files
echo "## migrations"; git diff --name-only --diff-filter=A $O $M -- packages/envoy/internal/dispatch/store/migrations
