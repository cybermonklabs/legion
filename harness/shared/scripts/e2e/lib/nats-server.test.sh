#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$here/nats-server.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/nats-server-module.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT
export GOWORK=off GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOFLAGS='-mod=readonly -buildvcs=false' CGO_ENABLED=0

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

case_module() (
  local layout=$1 repo=$work/$1 envoy module_file before
  envoy=$repo/packages/envoy
  mkdir -p "$envoy" "$repo/natssrc" "$repo/bin"
  printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$repo/natssrc/go.mod"
  cat >"$repo/natssrc/main.go" <<'EOF'
package main

func main() { println("fixture nats-server v2.15.4") }
EOF
  case $layout in
    nested)
      module_file=$envoy/go.mod
      cat >"$module_file" <<'EOF'
module github.com/sjawhar/envoy

go 1.21

require (
	github.com/nats-io/nats-server/v2 v2.15.4
)

replace github.com/nats-io/nats-server/v2 => ../../natssrc
EOF
      ;;
    root)
      module_file=$repo/go.mod
      cat >"$module_file" <<'EOF'
module github.com/cybermonklabs/legion

go 1.21

require github.com/nats-io/nats-server/v2 v2.15.4

replace github.com/nats-io/nats-server/v2 => ./natssrc
EOF
      ;;
    *) fail "unknown layout: $layout" ;;
  esac
  [[ $(go -C "$envoy" env GOMOD) == "$module_file" ]] || fail "$layout fixture has the wrong module root"
  before=$(sha256sum <"$module_file")
  build_nats_server "$envoy" v2.15.4 "$repo/bin/nats-server"
  [[ $("$repo/bin/nats-server" --version 2>&1) == 'fixture nats-server v2.15.4' ]] ||
    fail "$layout did not build the selected NATS dependency"
  [[ $(sha256sum <"$module_file") == "$before" ]] || fail "$layout build changed module metadata"

  if build_nats_server "$envoy" v2.10.29 "$repo/bin/wrong-version" >"$repo/refused.log" 2>&1; then
    fail "$layout built a NATS version other than its dependency"
  fi
  [[ ! -e $repo/bin/wrong-version ]] || fail "$layout wrote a binary for the refused version"

  go -C "$envoy" mod edit -droprequire=github.com/nats-io/nats-server/v2
  if build_nats_server "$envoy" v2.15.4 "$repo/bin/missing-requirement" >"$repo/missing.log" 2>&1; then
    fail "$layout built NATS with no required version"
  fi
  [[ ! -e $repo/bin/missing-requirement ]] || fail "$layout wrote a binary without a NATS requirement"
)

failed=0
case ${1:-all} in
  all | nested | root) ;;
  *) fail "unknown case: $1" ;;
esac
for layout in nested root; do
  [[ ${1:-all} == all || $1 == "$layout" ]] || continue
  set +e
  (set -e; case_module "$layout") >"$work/output" 2>&1
  status=$?
  set -e
  if ((status)); then
    printf 'FAIL: %s NATS module (exit %s)\n' "$layout" "$status" >&2
    cat "$work/output" >&2
    failed=1
  else
    printf 'PASS: %s NATS build, wrong-version refusal and missing requirement\n' "$layout"
  fi
done
exit "$failed"
