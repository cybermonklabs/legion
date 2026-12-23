#!/usr/bin/env bash
# Tests for module-proxy.sh's check of a tree's module files around the download, with a stand-in
# go: in workspace mode a download that changes a go.mod, go.work or go.sum is refused, and in
# released mode it is only reported; a download that changes nothing keeps its pinned zip. Released
# mode downloads only the modules go.work uses, and workspace mode every module of its tree. In sums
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
# changes a module file. module-proxy.sh calls it at the tree's root (go.work) and in each module's
# directory. Like a real go 1.24 with GOTOOLCHAIN=local, it refuses a go.mod whose go line is
# 1.99, a newer go than its own. `go list -m -f {{.Dir}}` prints the directory of each `use` line
# of the go.work there, as go prints a workspace's modules.
# `go mod download -- <module>@<version>...` writes the zip, go.mod and info of each version it
# names, and `go list -m -json -- <module>@<version>...` the go.mod and info alone; each refuses
# versions named without the -- that ends go's options. Each refuses to run where the go.sum is not
# the case's sums ($MODULE_PROXY_TEST_SUMS), since go would not hold the files to them there.
mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ "$*" = "list -m -f {{.Dir}}" ]; then
  sed -n 's|^use \./\(.*\)$|\1|p' go.work | while IFS= read -r dir; do printf '%s\n' "$PWD/$dir"; done
  exit 0
fi
zip=yes named=no
case "$*" in
"mod download")
  if [ -f go.mod ] && grep -qx 'go 1.99' go.mod; then
    echo "go: go.mod requires go >= 1.99 (running go 1.24; GOTOOLCHAIN=local)" >&2
    exit 1
  fi
  versions=(example.com/m@v1.0.0)
  ;;
"mod download -- "*)
  shift 3
  versions=("$@") named=yes
  ;;
"list -m -json -- "*)
  shift 4
  versions=("$@") named=yes zip=no
  ;;
*)
  echo "stand-in go: unexpected arguments: $*" >&2
  exit 2
  ;;
esac
if [ "$named" = yes ] && ! cmp -s go.sum "${MODULE_PROXY_TEST_SUMS:-/dev/null}"; then
  echo "stand-in go: named versions fetched where the go.sum is not the case's sums" >&2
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

# run <name> <mode> <want exit> <want text or ""> <edit> [<unused module>]: a fresh tree of go.work,
# go.work.sum, mod/go.mod and mod/go.sum, whose sums pin example.com/m v1.0.0, downloaded with
# <edit>. With <unused module>, the tree also holds that directory's go.mod, which go.work does not
# use and whose go line is 1.99, as a release's packages/envoy/infra/frontdoor-tailscale/servetest
# is.
run() {
  local name=$1 mode=$2 want=$3 text=$4 unused=${6:-} status=0 out case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
  if [ -n "$unused" ]; then
    mkdir -p "$case_dir/tree/$unused"
    printf 'module example.com/unused\n\ngo 1.99\n' > "$case_dir/tree/$unused/go.mod"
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
run "released: a module go.work does not use is not downloaded, so its newer go line stops nothing" released 0 \
  "" "" mod/servetest
run "workspace: every module of the tree is downloaded, so go refuses the newer go line" workspace 1 \
  "requires go >= 1.99" "" mod/servetest

# run_sums <name> <sums> <want> <unwanted>: a tree whose one file is sub/go.sum holding <sums>, which
# the stand-in go requires as the go.sum of the directory it fetches named versions in, downloaded
# in sums mode: the proxy tree holds each path of <want> and none of <unwanted>.
run_sums() {
  local name=$1 sums=$2 want=$3 unwanted=$4 status=0 out case_dir path missing=""
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/sub"
  printf '%b' "$sums" > "$case_dir/tree/sub/go.sum"
  out=$(MODULE_PROXY_TEST_SUMS="$case_dir/tree/sub/go.sum" TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" \
    "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test sums 2>&1) || status=$?
  for path in $want; do
    [ -f "$case_dir/out/$path" ] || missing="$missing $path"
  done
  for path in $unwanted; do
    [ ! -e "$case_dir/out/$path" ] || missing="$missing !$path"
  done
  if [ "$status" != 0 ] || [ ! -d "$case_dir/out" ]; then
    echo "FAIL: $name: exit $status, want 0 and a tree; output: $out"
    failures=$((failures + 1))
  elif [ -n "$missing" ]; then
    echo "FAIL: $name: the tree holds $(cd "$case_dir/out" && find . -type f | LC_ALL=C sort | tr '\n' ' '), against$missing; output: $out"
    failures=$((failures + 1))
  else
    echo "ok: $name (exit $status)"
  fi
}

# example.com/t v1.0.0 is named by its go.mod line alone.
run_sums "sums: each version the sums name is fetched, and only the go.mod of one they name by it alone" \
  'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/t v1.0.0/go.mod h1:ghi=\n' \
  "example.com/m/@v/v1.0.0.zip example.com/m/@v/v1.0.0.mod example.com/t/@v/v1.0.0.mod" "example.com/t/@v/v1.0.0.zip"
run_sums "sums: go.mod lines alone fetch no zip, and the tree holds their go.mod files" \
  'example.com/t v1.0.0/go.mod h1:ghi=\n' "example.com/t/@v/v1.0.0.mod" "example.com/t/@v/v1.0.0.zip"

# A sums line whose first field starts with - would reach go as a flag: the script refuses it, naming
# the line, and writes no tree.
case_dir=$(mktemp -d "$work/case.XXXXXX")
mkdir -p "$case_dir/tree/sub"
printf 'example.com/m v1.0.0 h1:abc=\n-modfile=other v1.0.0 h1:def=\n' > "$case_dir/tree/sub/go.sum"
status=0
out=$(MODULE_PROXY_TEST_SUMS="$case_dir/tree/sub/go.sum" TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" \
  "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test sums 2>&1) || status=$?
if [ "$status" != 1 ] || [[ $out != *"no go.sum line"*"-modfile=other v1.0.0 h1:def="* ]] || [ -e "$case_dir/out" ]; then
  echo "FAIL: sums: a line whose module starts with - is refused: exit $status, want 1 naming the line and no tree; output: $out"
  failures=$((failures + 1))
else
  echo "ok: sums: a line whose module starts with - is refused (exit $status)"
fi

[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
