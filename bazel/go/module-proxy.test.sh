#!/usr/bin/env bash
# Tests for module-proxy.sh, with a stand-in go: in workspace mode a download that changes a
# go.mod, go.work or go.sum is refused, and in released mode it is only reported; a download that
# changes nothing keeps its pinned zip; in workspace mode every module of the tree gets its own
# download, one go.work does not use among them, while in released mode only the modules go.work
# uses do, so a module outside it that asks a newer go than the SDK fails no released tree, and one
# go.work uses still fails it. Run by //bazel/go:module_proxy_test from the harness's copy of the
# runfiles' main tree.
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

# The stand-in go, at version 1.24 with GOTOOLCHAIN=local. `go work edit -json` lists go.work's
# `use` lines as Use entries, as go does. `go mod download` refuses, as go does, a module whose
# go.mod asks a newer go; else it writes example.com/m v1.0.0 into the module cache, as a real
# download would, then runs $MODULE_PROXY_TEST_EDIT in the directory it was called in, where a case
# changes a module file. module-proxy.sh calls it at the tree's root (go.work) and in each module;
# each module download with no workspace names its directory in $MODULE_PROXY_TEST_LOG.
mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ "$*" = "work edit -json" ]; then
  printf '{\n\t"Go": "1.24",\n\t"Use": [\n'
  sed -n 's/^use \(.*\)$/\t\t{\n\t\t\t"DiskPath": "\1"\n\t\t},/p' go.work
  printf '\t]\n}\n'
  exit 0
fi
[ "$*" = "mod download" ] || { echo "stand-in go: unexpected arguments: $*" >&2; exit 2; }
if [ "${GOWORK:-}" = off ]; then
  printf '%s\n' "${PWD##*/}" >> "$MODULE_PROXY_TEST_LOG"
  asked=$(sed -n 's/^go \(.*\)$/\1/p' go.mod)
  if [ "$(printf '%s\n' "$asked" 1.24 | sort -V | tail -n 1)" != 1.24 ]; then
    echo "go: go.mod requires go >= $asked (running go 1.24; GOTOOLCHAIN=local)" >&2
    exit 1
  fi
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

# run <name> <mode> <want exit> <want text or ""> <edit> [<layout> [<want modules>]]: a fresh tree
# of go.work, go.work.sum, mod/go.mod and mod/go.sum, whose sums pin example.com/m v1.0.0,
# downloaded with <edit>. <layout> outside adds outside/go.mod, a module go.work does not use, which
# asks go 99.0, and outside-current the same asking the SDK's go 1.24; newer makes mod/go.mod,
# which go.work uses, ask go 99.0. <want modules>, where given, is the space-separated list of the
# module directories whose own download ran, in order.
run() {
  local name=$1 mode=$2 want=$3 text=$4 layout=${6:-} modules=${7:-} asks=1.24 status=0 out case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  [ "$layout" != newer ] || asks=99.0
  printf 'module example.com/use\n\ngo %s\n\nrequire example.com/m v1.0.0\n' "$asks" > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
  case $layout in
  outside | outside-current)
    mkdir -p "$case_dir/tree/outside"
    asks=99.0
    [ "$layout" = outside ] || asks=1.24
    printf 'module example.com/outside\n\ngo %s\n' "$asks" > "$case_dir/tree/outside/go.mod"
    ;;
  esac
  : > "$case_dir/downloads"
  out=$(MODULE_PROXY_TEST_EDIT=$5 MODULE_PROXY_TEST_LOG="$case_dir/downloads" TMPDIR="$case_dir" bash "$script" \
    "$work/sdk/bin/go" "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test "$mode" 2>&1) || status=$?
  if [ "$status" != "$want" ]; then
    echo "FAIL: $name: exit $status, want $want; output: $out"
    failures=$((failures + 1))
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: exit $status as wanted, but the output does not name '$text': $out"
    failures=$((failures + 1))
  elif [ "$want" = 0 ] && [ ! -f "$case_dir/out/example.com/m/@v/v1.0.0.zip" ]; then
    echo "FAIL: $name: exit 0, but the proxy tree holds no example.com/m v1.0.0 zip"
    failures=$((failures + 1))
  elif [ -n "$modules" ] && [ "$(paste -sd ' ' "$case_dir/downloads")" != "$modules" ]; then
    echo "FAIL: $name: the modules' own downloads ran in '$(paste -sd ' ' "$case_dir/downloads")', want '$modules'"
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
run "released: a module go.work does not use, which asks a newer go than the SDK, is not downloaded" \
  released 0 "" "" outside "mod"
run "workspace: a module go.work does not use is downloaded, as each module the caller names is" \
  workspace 0 "" "" outside-current "mod outside"
run "released: a module the workspace uses that asks a newer go than the SDK still fails, naming it" \
  released 1 "go.mod requires go >= 99.0" "" newer
[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
