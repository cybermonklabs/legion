unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
J=ed1379684a4c20c3f5e916f4dc684222f7fc1c73; B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; T=22525e23fb; M=refs/impl7/main4
mt() { timeout 100 $G merge-tree --write-tree --name-only --messages "$@"; }
echo "== my solved change on main"; mt --merge-base=$B $M $J > $D/onmain; echo "exit $?"; sed -n '2,60p' $D/onmain | grep -v '^Auto-merging' | cut -c1-200
echo "== my solved change on 22525e23fb"; mt --merge-base=$B $T $J > $D/ontrain; echo "exit $?"; sed -n '2,60p' $D/ontrain | grep -v '^Auto-merging' | cut -c1-200
echo "== members that are not in the trees"
for n in 20832 21327 21854 21983 22268 22573 22750 22765 22935 23076 23310; do
  mt $M refs/impl7/m/$n > $D/m.$n; e=$?; echo "$n on main: exit $e $(sed -n '2,20p' $D/m.$n | grep -v '^Auto-merging\|^$' | cut -c1-120 | tr '\n' ' ')"
done
date -u +%H:%M:%S
