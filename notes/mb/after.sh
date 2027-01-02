unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; M=refs/impl7/main4; J=ed1379684a4c20c3f5e916f4dc684222f7fc1c73
export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x@x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x@x
mt() { timeout 60 $G merge-tree --write-tree --name-only "$@"; }
K=$(cat $D/land.23076)
t=$(mt $K refs/impl7/m/22573); echo "22573 after 23076: exit $?"; K2=$($G commit-tree $(head -1 <<<"$t") -p $K -m 22573)
y=$(mt --merge-base=$B $K2 $J); echo "mine after both: exit $?"; X=$($G commit-tree $(head -1 <<<"$y") -p $K2 -m mine); echo $K > $D/k1; echo $K2 > $D/k2; echo $X > $D/x1; echo "x $X"
echo "mine without 22573:"; y=$(mt --merge-base=$B $K $J); echo "exit $?"
C=$X; 
for n in 20832 21327 21854 21983 22268 22750 22765 22935 23310; do
  z=$(mt $K2 refs/impl7/m/$n); e=$?; w=$(mt $X refs/impl7/m/$n); f=$?
  echo "$n: without mine exit $e [$(sed -n '2,20p' <<<"$z" | sed '/^$/,$d' | sed 's#.*/##' | tr '\n' ' ')] after mine exit $f [$(sed -n '2,20p' <<<"$w" | sed '/^$/,$d' | sed 's#.*/##' | tr '\n' ' ')]"
done
echo "what stands on the tested join and not in x, in the files of my change"
$G diff --stat=150 $X $J -- $($G diff --name-only $B $J) | cut -c1-150
date -u +%H:%M:%S
