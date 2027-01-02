unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; N=$(cat fin12); W=$(cat w2c); mkdir -p w2/m
git --git-dir=$G merge-tree --write-tree --name-only $N $W > w2/m/mt.out; echo "exit $?"; cat w2/m/mt.out | cut -c1-160
T=$(head -1 w2/m/mt.out); for f in row_security_classes.go row_security_edges.go README.md testdata/lock_form_migrations.txt; do git --git-dir=$G show $T:$P/$f > w2/m/$(basename $f); done
git --git-dir=$G diff $(cat fin11) $W -- $P/row_security_classes.go | grep -E '^[-+]' | cut -c1-200
grep -nE '^(<<<<<<<|=======|>>>>>>>)' w2/m/*.go w2/m/README.md w2/m/*.txt | head -20
