#!/usr/bin/env bash
# Tests for module-proxy.sh's check of a tree's module files around the download, with a stand-in
# go: in workspace mode a download that changes a go.mod, go.work or go.sum is refused, and in
# released mode it is only reported; a download that changes nothing keeps its pinned zip. In sums
# mode the download fetches each module version the sums name. Run by //bazel/go:module_proxy_test
# from the harness's copy of the runfiles' main tree.
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

# The stand-in go: `go mod download` writes example.com/m v1.0.0 into the module cache, as a real
# download would, then runs $MODULE_PROXY_TEST_EDIT in the directory it was called in, where a case
# changes a module file. module-proxy.sh calls it at the tree's root (go.work) and in mod/.
# `go mod download <module>@<version>...` writes the zip, go.mod and info of each version it names,
# and `go list -m -json <module>@<version>...` the go.mod and info alone; each refuses to run
# outside a module whose go.sum holds the sums, where go would not hold the files to them.
mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
zip=yes named=no
case "$*" in
"mod download") versions=(example.com/m@v1.0.0) ;;
"mod download "*)
  shift 2
  versions=("$@") named=yes
  ;;
"list -m -json "*)
  shift 3
  versions=("$@") named=yes zip=no
  ;;
*)
  echo "stand-in go: unexpected arguments: $*" >&2
  exit 2
  ;;
esac
if [ "$named" = yes ] && ! grep -q '^example.com/t v1.0.0/go.mod ' go.sum 2>/dev/null; then
  echo "stand-in go: named versions fetched outside a module that holds the sums" >&2
  exit 2
fi
for version in "${versions[@]}"; do
  module=${version%@*} v=${version#*@}
  at=$GOMODCACHE/cache/download/$module/@v
  mkdir -p "$at"
  [ "$zip" = no ] || printf 'zip\n' > "$at/$v.zip"
  printf 'module %s\n' "$module" > "$at/$v.mod"
  printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}\n' "$v" > "$at/$v.info"
done
if [ -n "${MODULE_PROXY_TEST_EDIT:-}" ]; then
  bash -c "$MODULE_PROXY_TEST_EDIT"
fi
GO
chmod +x "$work/sdk/bin/go"

# run <name> <mode> <want exit> <want text or ""> <edit>: a fresh tree of go.work, go.work.sum,
# mod/go.mod and mod/go.sum, whose sums pin example.com/m v1.0.0, downloaded with <edit>.
run() {
  local name=$1 mode=$2 want=$3 text=$4 status=0 out case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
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

# sums: the go.sum names example.com/m v1.0.0 by its zip and its go.mod, and example.com/t v1.0.0,
# which the tree's go.mod does not require, by its go.mod alone. The tree holds m's zip and both
# go.mod files, and no zip of t.
name="sums: each version the sums name is fetched, and only the go.mod of one they name by it alone"
case_dir=$(mktemp -d "$work/case.XXXXXX")
mkdir -p "$case_dir/tree"
printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/go.mod"
printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/t v1.0.0/go.mod h1:ghi=\n' > "$case_dir/tree/go.sum"
status=0
out=$(TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test sums 2>&1) || status=$?
at=$case_dir/out/example.com
if [ "$status" != 0 ]; then
  echo "FAIL: $name: exit $status, want 0; output: $out"
  failures=$((failures + 1))
elif [ ! -f "$at/m/@v/v1.0.0.zip" ] || [ ! -f "$at/m/@v/v1.0.0.mod" ] || [ ! -f "$at/t/@v/v1.0.0.mod" ] || [ -e "$at/t/@v/v1.0.0.zip" ]; then
  echo "FAIL: $name: the tree holds $(cd "$case_dir/out" && find . -type f | LC_ALL=C sort | tr '\n' ' '); output: $out"
  failures=$((failures + 1))
else
  echo "ok: $name (exit $status)"
fi

[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
