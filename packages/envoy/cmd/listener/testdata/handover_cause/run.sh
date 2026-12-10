#!/usr/bin/env bash
# packages/envoy/cmd/listener/testdata/handover_cause/run.sh <work dir> <go test -run pattern>
#
# Runs cmd/listener's hand-over cause read (handover_cause_test.go) against nats-server v2.15.1
# carrying the forced-order hooks (internal/testnats/testdata/hooked/v2.15.1, as
# scripts/forced-order.sh applies them) and, on top, this directory's consumer.patch: the points
# that report a pull consumer's pull requests, naks and redelivery attempts with its redelivery
# queue and waiting requests.
#
# The hooked copy of nats-server and a copy of the workspace file that replaces nats-server with
# it are made in <work dir> on the first call and reused by every later call naming the same
# directory, so go's build cache serves every run after the first. The caller makes the directory
# and removes it. Each call is one go test -count=1 -v of the tests the pattern names, built with
# -tags 'odatrace handovercause' and no -race.
set -euo pipefail

[ $# -eq 2 ] || {
  echo "usage: run.sh <work dir> <go test -run pattern>" >&2
  exit 2
}
work="$(cd "$1" && pwd)"
pattern="$2"
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(cd "$here/../../../.." && pwd)"
hooked="$envoy/internal/testnats/testdata/hooked"
nats_server='github.com/nats-io/nats-server/v2'
version=2.15.1

if [ ! -f "$work/go.work" ]; then
  source_dir="$(cd "$work" && GOWORK=off go list -m -json "$nats_server@v$version" | jq -r '.Dir // empty')"
  [ -n "$source_dir" ] && [ -d "$source_dir" ] || {
    echo "run.sh: no source of $nats_server@v$version in the module cache" >&2
    exit 1
  }
  cp -R "$source_dir" "$work/nats-server"
  chmod -R u+w "$work/nats-server"
  patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$work/nats-server" <"$hooked/v$version/server.patch"
  cp "$hooked/zz_measure.go" "$hooked/v$version/zz_measure_write.go" "$work/nats-server/server/"
  patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$work/nats-server" <"$here/consumer.patch"
  workspace="$(cd "$envoy" && go env GOWORK)"
  workspace_dir="$(dirname "$workspace")"
  cp "$workspace" "$work/go.work.tmp"
  [ ! -f "$workspace.sum" ] || cp "$workspace.sum" "$work/go.work.sum"
  go work edit -json "$workspace" | jq -j '.Use[].DiskPath + "\u0000"' | while IFS= read -r -d '' use; do
    go work edit -dropuse="$use" -use="$(cd "$workspace_dir" && cd "$use" && pwd)" "$work/go.work.tmp"
  done
  go work edit -replace="$nats_server=$work/nats-server" "$work/go.work.tmp"
  mv "$work/go.work.tmp" "$work/go.work"
fi

cd "$envoy"
GOWORK="$work/go.work" go test -tags 'odatrace handovercause' -count=1 -v -timeout 5m -run "$pattern" ./cmd/listener
