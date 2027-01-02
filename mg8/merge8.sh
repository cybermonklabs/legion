# mg8/merge8.sh <main commit>: merges main into mg8/fix with merge8.py for the conflicts; writes head19
set -eu
S=/legion/scratch/tmp/sc; cd $S; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_0=core.packedGitLimit GIT_CONFIG_VALUE_0=64m GIT_CONFIG_KEY_1=pack.threads GIT_CONFIG_VALUE_1=1 GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m
M=$1; N=$(cat mg8/fix); H=7359e4be59ae97e7d09f454a14551596194feff7; T=$(head -1 mg8/mt)
rm -rf mg8/r; python3 -I mg8/merge8.py $T $M $H; [ -f mg8/extra.py ] && python3 -I mg8/extra.py $T $M $H; gofmt -l $(find mg8/r -name '*.go')
export GIT_INDEX_FILE=$S/mg8/index; rm -f $GIT_INDEX_FILE; git read-tree $T
while read -r f; do printf '0 0000000000000000000000000000000000000000\t%s\n' "$f"; done < mg8/gone | git update-index --index-info
(cd mg8/r; find . -type f | sed 's#^\./##' | while read -r f; do printf '100644 %s 0\t%s\n' "$(git hash-object -w --stdin < "$f")" "$f"; done) | git update-index --index-info
W=$(git write-tree); if git grep --threads=1 -nE '^(<<<<<<<|>>>>>>>) ' $W -- packages docs/site .github bazel tools scripts skills | head -3 | grep .; then echo markers left; exit 1; fi
C=$(git commit-tree $W -p $N -p $M -F mg8/msg8); echo $C > head19; echo "head $C"; git diff --shortstat $M $C; git diff --shortstat 06232b21f0fac1133f23dd5b5c31075214e0d76d $H
