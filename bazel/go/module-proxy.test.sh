#!/usr/bin/env bash
# Tests for module-proxy.sh's check of a tree's module files around the download, with a stand-in
# go: in workspace mode a download that changes a go.mod, go.work or go.sum is refused, and in
# released mode it is only reported; a download that changes nothing keeps its pinned zip; and a
# module whose go line is above the SDK's VERSION fails the workspace download, as go refuses it,
# and is skipped in released mode. Run by //bazel/go:module_proxy_test from the harness's copy of
# the runfiles' main tree.
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

# The stand-in go: `go mod download` refuses a go.mod in the directory it was called in whose go
# line is above its SDK's VERSION (go1.24.0), as go with GOTOOLCHAIN=local does; otherwise it writes
# example.com/m v1.0.0 into the module cache, as a real download would, then runs
# $MODULE_PROXY_TEST_EDIT in that directory, where a case changes a module file. module-proxy.sh
# calls it at the tree's root (go.work) and in each module's directory.
mkdir -p "$work/sdk/bin"
printf 'go1.24.0\ntime 2026-01-01T00:00:00Z\n' > "$work/sdk/VERSION"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
[ "$*" = "mod download" ] || { echo "stand-in go: unexpected arguments: $*" >&2; exit 2; }
need=$(awk '$1 == "go" { print $2; exit }' go.mod 2>/dev/null || true)
if [ -n "$need" ] && [ "$(printf '%s\n1.24.0\n' "$need" | sort -V | tail -n 1)" != 1.24.0 ]; then
  echo "go: go.mod requires go >= $need (running go 1.24.0; GOTOOLCHAIN=local)" >&2
  exit 1
fi
at=$GOMODCACHE/cache/download/example.com/m/@v
mkdir -p "$at"
printf 'zip\n' > "$at/v1.0.0.zip"
printf 'module example.com/m\n' > "$at/v1.0.0.mod"
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' > "$at/v1.0.0.info"
if [ -n "${MODULE_PROXY_TEST_EDIT:-}" ]; then
  bash -c "$MODULE_PROXY_TEST_EDIT"
fi
GO
chmod +x "$work/sdk/bin/go"

# run <name> <mode> <want exit> <want text or ""> <edit> [<setup>]: a fresh tree of go.work,
# go.work.sum, mod/go.mod and mod/go.sum, whose sums pin example.com/m v1.0.0, to which <setup>,
# run in the tree, may add files, downloaded with <edit>.
run() {
  local name=$1 mode=$2 want=$3 text=$4 status=0 out case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
  if [ -n "${6:-}" ]; then
    (cd "$case_dir/tree" && bash -c "$6")
  fi
  out=$(MODULE_PROXY_TEST_EDIT=$5 TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
    "$case_dir/tree" "$case_dir/out" module_proxy_test "$mode" 2>&1) || status=$?
  if [ "$status" != "$want" ]; then
    echo "FAIL: $name: exit $status, want $want; output: $out"
    failures=$((failures + 1))
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: exit $status as wanted, but the output does not name '$text': $out"
    failures=$((failures + 1))
  elif [ "$want" = 0 ] && [ ! -f "$case_dir/out/example.com/m/@v/v1.0.0.zip" ]; then
    echo "FAIL: $name: exit 0, but the proxy tree holds no example.com/m v1.0.0 zip"
    failures=$((failures + 1))
  else
    echo "ok: $name (exit $status)"
  fi
}

run "workspace: a download that changes no module file keeps the pinned zip" workspace 0 "" ""
run "workspace: a download that changes a module's go.mod is refused, naming it" workspace 1 \
  "./mod/go.mod" '[ ! -f go.mod ] || printf "require example.com/n v1.0.0\n" >> go.mod'
run "workspace: a download that changes go.work is refused, naming it" workspace 1 \
  "./go.work" '[ ! -f go.work ] || printf "use ./other\n" >> go.work'
run "workspace: a download that adds a sum is refused, naming the file" workspace 1 \
  "./go.work.sum" '[ ! -f go.work.sum ] || printf "example.com/n v1.0.0 h1:x=\n" >> go.work.sum'
run "released: a download that changes a module's go.mod is reported, and the pinned zip kept" released 0 \
  "wrote the module files above" '[ ! -f go.mod ] || printf "require example.com/n v1.0.0\n" >> go.mod'
newer='mkdir -p newer && printf "module example.com/newer\n\ngo 1.24.1\n" > newer/go.mod'
run "workspace: a module whose go line is above the SDK's fails the download, naming the go it needs" workspace 1 \
  "requires go >= 1.24.1" "" "$newer"
run "released: a module whose go line is above the SDK's is skipped, naming it, and the pinned zip kept" released 0 \
  "skipped ./newer, whose go.mod requires go 1.24.1, above this download's go 1.24.0" "" "$newer"
[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
