# mg15/pairs.sh <numbers...>: which members clash with #21551 when each lands by itself, in both orders (the first as one squashed commit on main)
cd /legion/scratch/tmp/sc; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=16m GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
L="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c core.packedGitLimit=48m -c core.packedGitWindowSize=4m -c core.deltaBaseCacheLimit=16m"; H=$(cat head24)
R=; for n in "$@"; do R="$R refs/pull/$n/head:refs/scratch-impl10/pull-$n"; done
$L fetch -q --no-write-fetch-head origin +refs/heads/main:refs/scratch-impl10/main-now $R || exit 1; M=$($L rev-parse refs/scratch-impl10/main-now); echo "main $M"
mt() { $L merge-tree --write-tree --name-only --no-messages "$1" "$2" > mg15/pair.out; local rc=$?; [ $rc -gt 1 ] && echo "error $rc" && return; [ $rc = 0 ] && echo clean || echo "CLASH: $(sed 1d mg15/pair.out | grep . | sed 's#.*/##' | tr '\n' ' ')"; }
T=$($L merge-tree --write-tree --name-only --no-messages $M $H); rc=$?; echo "#21551 on main: exit $rc"; echo "$T" | sed 1d | head; [ $rc = 0 ] || exit 2; LM=$($L commit-tree $T -p $M -m mine); echo $LM > mg15/landed-mine
for n in "$@"; do P=refs/scratch-impl10/pull-$n; a=$(mt $LM $P); b=-
  if $L merge-tree --write-tree --name-only --no-messages $M $P > mg15/pair.main; then LP=$($L commit-tree $(sed -n 1p mg15/pair.main) -p $M -m theirs); b=$(mt $LP $H); else b="their head clashes with main: $(sed 1d mg15/pair.main | grep . | sed 's#.*/##' | head -4 | tr '\n' ' ')"; fi
  echo "#$n | after me: $a | before me: $b"; done
