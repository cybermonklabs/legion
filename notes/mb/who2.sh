unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; M=refs/impl7/main4; S=packages/envoy/internal/dispatch/store
for f in README.md retired_indexes_test.go row_security_classes.go row_security_migrations.go; do
  echo "######## $f"
  timeout 50 $G log --no-merges --format='%h %s' $M..$B -- $S/$f | cut -c1-120
done
echo; sed -n '1128,1140p' $D/x.README.md | cut -c1-260; echo ----; sed -n '83,92p' $D/x.retired_indexes_test.go | cut -c1-260; echo ----; sed -n '235,262p' $D/x.row_security_classes.go | cut -c1-230; echo ----; sed -n '338,352p' $D/x.row_security_migrations.go | cut -c1-200
