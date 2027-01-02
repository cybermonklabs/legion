# mg9/merge9.sh <main commit>: merges main into head19 with merge9.py for the conflicts; writes head20
set -eu
S=/legion/scratch/tmp/sc; cd $S; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
M=$1; N=$(cat head19); O=$(cat main19); T=$(head -1 mg9/mt)
rm -rf mg9/r; python3 -I mg9/merge9.py $T $M $N $O; gofmt -l $(find mg9/r -name '*.go')
export GIT_INDEX_FILE=$S/mg9/index; rm -f $GIT_INDEX_FILE; git read-tree $T
while read -r f; do printf '0 0000000000000000000000000000000000000000\t%s\n' "$f"; done < mg9/gone | git update-index --index-info
(cd mg9/r; find . -type f | sed 's#^\./##' | while read -r f; do printf '100644 %s 0\t%s\n' "$(git hash-object -w --stdin < "$f")" "$f"; done) | git update-index --index-info
W=$(git write-tree); if git grep --threads=1 -nE '^(<<<<<<<|>>>>>>>) ' $W -- packages docs/site .github bazel tools scripts skills | head -3 | grep .; then echo markers left; exit 1; fi
C=$(git commit-tree $W -p $N -p $M -F mg9/msg9); echo $C > head20; echo "head $C"; git diff --shortstat $M $C; git diff --shortstat $O $N
