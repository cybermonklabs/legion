# fastbuild.sh <commit> [package to vet ...]: build in the worktree, say so at once, then vet
set -u
S=$1; shift; T=$TMPDIR/join/legion
export GOFLAGS=-p=3
exec 9>$TMPDIR/rec/build.lock; flock 9
git -C $T checkout -q --detach $S || exit 9
cd $T/packages/envoy; echo "tree $(git rev-parse HEAD) $(date -u +%T)"
go build ./... ; echo "build exit $? $(date -u +%T)"
if [ $# -gt 0 ]; then go vet -tags testhooks "$@"; echo "vet exit $? $(date -u +%T)"; fi
