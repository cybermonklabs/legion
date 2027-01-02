set -uo pipefail
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
git fetch --quiet --filter=blob:none origin main '+refs/tags/legion-v*:refs/tags/legion-v*' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
echo "HEAD $(git rev-parse HEAD)"
newest=$(git tag -l 'legion-v*' --merged HEAD --sort=-v:refname | head -1); echo "NEWEST RELEASE IN THE HEAD $newest"
[ -n "$newest" ] || exit 1
main=$(git merge-base HEAD origin/main); echo "MAIN WITHOUT THIS CHANGE $main"
git diff --name-only $main HEAD -- packages/envoy/internal/dispatch/store/migrations packages/daemon/internal/store/migrations
bad=0
printf '%s' "$ZT" | base64 -d | tar xz -C /tmp
cp /tmp/zt_gates4_test.go packages/daemon/internal/daemon/zt_gates_test.go
R=$PWD; list=
for tag in legion-v49.0.0 $newest; do
  d=/work/tmp/old/$tag; git worktree add --detach --quiet $d $tag || exit 1
  cp /tmp/zt_old_child_test.go $d/packages/daemon/internal/daemon/zt_old_child_test.go
  (cd $d/packages/daemon && go test -c -o $d/daemon.test ./internal/daemon) > /tmp/old-$tag.log 2>&1; rc=$?
  echo "OLD DAEMON $tag $(git -C $d rev-parse HEAD) compile rc=$rc"; [ $rc = 0 ] || { tail -20 /tmp/old-$tag.log; exit 1; }
  ls $d/packages/daemon/internal/store/migrations | tail -1
  list="$list$d,"
done
export ZT_OLD=${list%,}
if [ ! -f packages/dispatch/web/dist/index.html ]; then mkdir -p packages/dispatch/web/dist; echo '<!doctype html><title>zt</title>' > packages/dispatch/web/dist/index.html; fi
run() { name=$1; shift; echo "=== RUN-SET $name"; (cd packages/daemon && env "$@" go test ./internal/daemon -v -count=1 -timeout 25m -run '^TestZTOldDaemons$' > /tmp/$name.log 2>&1); rc=$?; case $name in control-*) [ $rc != 0 ] || bad=1;; *) [ $rc = 0 ] || bad=1;; esac; echo "RUN-SET $name exit=$rc"; grep -E 'zt_gates_test|_test.go:[0-9]+:|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic|SKIP|#)|\.go:[0-9]+:[0-9]+:' /tmp/$name.log | cut -c1-900 | head -220; }
run old-daemons ZT_CONTROL=
run old-first ZT_CONTROL=old-first
run control-every-gate-old ZT_CONTROL=every-gate-old
echo "SUMMARY bad=$bad"; exit $bad
