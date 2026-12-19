#!/usr/bin/env bash
# Tests for module-proxy.sh's check of a tree's module files around the download, with a stand-in
# go: in workspace mode a download that changes a go.mod, go.work or go.sum is refused, and in
# released mode it is only reported; a download that changes nothing keeps its pinned zip. Also
# its reach and dropped uses: each module's own download keeps a module only GOWORK=off reads, and
# workspace-only omits it; a use go.work names and the tree lacks fails the download unless it is
# dropped, and the drop is no change the check refuses; an unknown reach is refused. Run by
# //bazel/go:module_proxy_test from the harness's copy of the runfiles' main tree.
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

# The stand-in go. `go mod download` writes example.com/m v1.0.0 into the module cache, as a real
# download would, and with GOWORK=off also example.com/own v1.0.0, a module only that module's own
# requirements reach; in workspace mode it fails, as go does, on a use of go.work whose go.mod the
# tree lacks. Then it runs $MODULE_PROXY_TEST_EDIT in the directory it was called in, where a case
# changes a module file. module-proxy.sh calls it at the tree's root (go.work) and, for each
# module's own download, in mod/. `go work edit -dropuse=<dir> <go.work>` deletes that use's line.
mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ "$#" = 4 ] && [ "$1 $2" = "work edit" ] && [[ $3 == -dropuse=* ]]; then
  grep -vxF "use ${3#-dropuse=}" "$4" > "$4.new"
  mv "$4.new" "$4"
  exit 0
fi
[ "$*" = "mod download" ] || { echo "stand-in go: unexpected arguments: $*" >&2; exit 2; }
if [ "${GOWORK:-}" != off ] && [ -f go.work ]; then
  while read -r word dir; do
    if [ "$word" = use ] && [ ! -f "$dir/go.mod" ]; then
      echo "go: cannot load module $dir listed in go.work file: open $dir/go.mod: no such file or directory" >&2
      exit 1
    fi
  done < go.work
fi
modules=(m)
[ "${GOWORK:-}" != off ] || modules+=(own)
for module in "${modules[@]}"; do
  at=$GOMODCACHE/cache/download/example.com/$module/@v
  mkdir -p "$at"
  printf 'zip\n' > "$at/v1.0.0.zip"
  printf 'module example.com/%s\n' "$module" > "$at/v1.0.0.mod"
  printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' > "$at/v1.0.0.info"
done
if [ -n "${MODULE_PROXY_TEST_EDIT:-}" ]; then
  bash -c "$MODULE_PROXY_TEST_EDIT"
fi
GO
chmod +x "$work/sdk/bin/go"

# run <name> <mode> <want exit> <want text or ""> <edit> [<argument>...]: a fresh tree of go.work,
# go.work.sum, mod/go.mod and mod/go.sum, whose sums pin example.com/m and example.com/own v1.0.0,
# downloaded with <edit> and with each <argument> after <mode>. $MODULE_PROXY_TEST_USE, where a
# case sets it, is one more use of go.work. The case's tree stays at $case_dir for holds.
run() {
  local name=$1 mode=$2 want=$3 text=$4 edit=$5 status=0 out
  shift 5
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  [ -z "${MODULE_PROXY_TEST_USE:-}" ] || printf 'use %s\n' "$MODULE_PROXY_TEST_USE" >> "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/own v1.0.0 h1:ghi=\nexample.com/own v1.0.0/go.mod h1:jkl=\n' > "$case_dir/tree/mod/go.sum"
  out=$(MODULE_PROXY_TEST_EDIT=$edit TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
    "$case_dir/tree" "$case_dir/out" module_proxy_test "$mode" "$@" 2>&1) || status=$?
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

# holds <name> <module> <kept or omitted>: whether the last case's proxy tree holds the v1.0.0 zip
# of example.com/<module>.
holds() {
  local name=$1 module=$2 want=$3 got=omitted
  [ ! -f "$case_dir/out/example.com/$module/@v/v1.0.0.zip" ] || got=kept
  if [ "$got" != "$want" ]; then
    echo "FAIL: $name: the proxy tree $got example.com/$module v1.0.0, want it $want"
    failures=$((failures + 1))
  else
    echo "ok: $name"
  fi
}

run "workspace: a download that changes no module file keeps the pinned zip" workspace 0 "" ""
holds "each-module: each module's own download keeps a module only GOWORK=off reads" own kept
run "workspace: a download that changes a module's go.mod is refused, naming it" workspace 1 \
  "./mod/go.mod" '[ ! -f go.mod ] || printf "require example.com/n v1.0.0\n" >> go.mod'
run "workspace: a download that changes go.work is refused, naming it" workspace 1 \
  "./go.work" '[ ! -f go.work ] || printf "use ./other\n" >> go.work'
run "workspace: a download that adds a sum is refused, naming the file" workspace 1 \
  "./go.work.sum" '[ ! -f go.work.sum ] || printf "example.com/n v1.0.0 h1:x=\n" >> go.work.sum'
run "released: a download that changes a module's go.mod is reported, and the pinned zip kept" released 0 \
  "wrote the module files above" '[ ! -f go.mod ] || printf "require example.com/n v1.0.0\n" >> go.mod'
run "workspace-only: the workspace's download alone" workspace 0 "" "" workspace-only
holds "workspace-only: a module only GOWORK=off reads is omitted" own omitted
MODULE_PROXY_TEST_USE=./gone run "a use of go.work the tree lacks fails the download, naming it" \
  workspace 1 "./gone/go.mod" ""
MODULE_PROXY_TEST_USE=./gone run "a dropped use is left out of the download, and its edit of go.work is not refused" \
  workspace 0 "" "" workspace-only ./gone
holds "a dropped use: workspace-only still omits a module only GOWORK=off reads" own omitted
run "an unknown reach is refused, naming it" workspace 2 "reach is each-module or workspace-only, not all" "" all
[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
