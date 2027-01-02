unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; M=refs/impl7/main4; S=packages/envoy/internal/dispatch/store
T=$(head -1 $D/onmain)
for f in README.md retired_indexes_test.go row_security_classes.go row_security_migrations.go; do
  echo "######## $f"
  timeout 50 $G log --first-parent --format='%h %s' $M..$B -- $S/$f | cut -c1-110
  $G show $T:$S/$f > $D/x.$f
  grep -n '^<<<<<<<\|^=======\|^>>>>>>>\||||||||' $D/x.$f | cut -c1-90
done
echo "base order"; $G log --first-parent --format='%h %s' $M..$B | cut -c1-90 | head -70
