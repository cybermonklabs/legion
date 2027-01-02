# keep.sh: saves the solvers and the edit programs on INFRA-10462/scratch-command-solvers
D=/tmp/cmdr2.q7Ot; export GIT_INDEX_FILE=$D/idx.keep; rm -f $GIT_INDEX_FILE
G="git -C $D/r.git"
for f in $D/solvers/*.py $D/mk.py $D/pick.py $D/joinsolve.py $D/ongroup.sh $D/res.py $D/keep.sh $D/inventory.sh $D/c1.py $D/c1.map $D/c1.msg $D/conv2.py $D/conv3.py $D/n2.map $D/n2.msg $D/testpaths.txt $D/body-command-as-of.md $D/c1/* $D/n2/*; do
  [ -f "$f" ] || continue
  n=${f#$D/}; printf '100644 %s\tcommand/%s\n' "$($G hash-object -w "$f")" "$n"
done | $G update-index --add --index-info
t=$($G write-tree); c=$($G commit-tree "$t" -m "Scratch: the solvers and edit programs of the command's pull requests

Omp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369
Legion-Role: implementer")
$G push -q -f origin "$c:refs/heads/INFRA-10462/scratch-command-solvers" 2>&1 | grep -v '^remote' ; echo "kept $c"
