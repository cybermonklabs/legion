set -eu
S=$TMPDIR/impl10588.n5Bp; W=$LEGION_WORKSPACE
build() { (cd "$1/packages/envoy" && CGO_ENABLED=0 go build -tags testhooks -o "$S/bin/$2" ./cmd/dispatch) && echo "$2 built"; }
build "$W" dispatch-after
build "$TMPDIR/parent10588" dispatch-before
(cd "$TMPDIR/parent10588/packages/dispatch" && bun run build:web > $S/build-before.log 2>&1; echo "before web: $?")
date -u +%H:%M
