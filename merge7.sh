# merge7.sh <main commit>: merges main into the branch head of head16, with merge7.py for the conflicts; writes head17
set -eu
S=/legion/scratch/tmp/sc; cd $S; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
M=$1; N=$(cat head16); git merge-tree --write-tree --name-only --messages $N $M > mt17 || true
T=$(head -1 mt17); sed -n '2,/^$/p' mt17 | grep . | sort > mg7/conflicts; cat mg7/conflicts
rm -rf mg7/r; python3 -I merge7.py $T $M; gofmt -l $(find mg7/r -name '*.go')
export GIT_INDEX_FILE=$S/mg7/index; rm -f $GIT_INDEX_FILE; git read-tree $T
(cd mg7/r; find . -type f | sed 's#^\./##' | while read -r f; do echo "100644 $(git hash-object -w --stdin < "$f") 0	$f"; done) | git update-index --index-info
W=$(git write-tree); if git grep --threads=1 -nE '^(<<<<<<<|>>>>>>>) ' $W -- packages docs/site .github bazel tools scripts skills | head -3 | grep .; then echo markers left; exit 1; fi
C=$(git commit-tree $W -p $N -p $M -F msg7); echo $C > head17; echo "head $C"; git diff --stat=150 $M $C | tail -90
