unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; M=refs/impl7/main4; J=ed1379684a4c20c3f5e916f4dc684222f7fc1c73
export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x@x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x@x
for n in 20832 21327 21854 21983 22268 22573 22750 22765 22935 23076 23310; do
  H=refs/impl7/m/$n; a=
  for c in 10eeba8d86c f4741b8e50d ad744428750 2e209d7fffd a7f43170aeb; do $G merge-base --is-ancestor $c $H && a="$a $c"; done
  t=$(timeout 60 $G merge-tree --write-tree --name-only $M $H); e=$?; t=$(head -1 <<<"$t")
  l=$($G commit-tree $t -p $M -m $n); echo $l > $D/land.$n
  y=$(timeout 60 $G merge-tree --write-tree --name-only --merge-base=$B $l $J); f=$?
  echo "$n lands exit $e; holds:$a; mine on it exit $f: $(sed -n '2,20p' <<<"$y" | sed '/^$/,$d' | sed 's#.*/##' | tr '\n' ' ')"
done
date -u +%H:%M:%S
