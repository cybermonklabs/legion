#!/usr/bin/env bash
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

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
"mod download all")
  versions=(example.com/m@v1.0.0 example.com/graph@v1.0.0)
  ;;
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

run_sums "sums: each version the sums name is fetched, and only the go.mod of one they name by it alone" \
  'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/t v1.0.0/go.mod h1:ghi=\n' \
  "example.com/m/@v/v1.0.0.zip example.com/m/@v/v1.0.0.mod example.com/t/@v/v1.0.0.mod" "example.com/t/@v/v1.0.0.zip"
run_sums "sums: go.mod lines alone fetch no zip, and the tree holds their go.mod files" \
  'example.com/t v1.0.0/go.mod h1:ghi=\n' "example.com/t/@v/v1.0.0.mod" "example.com/t/@v/v1.0.0.zip"
run_sums "sums: an empty go.sum writes an empty tree" '' "" "example.com"

run_graph_reuse() {
  local case_dir prefix log
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  prefix=example.com/m/@v/v1.0.0
  mkdir -p "$case_dir/tree" "$case_dir/base/${prefix%/*}"
  printf 'use ./mod\n' > "$case_dir/tree/go.work"
  printf 'zip\n' > "$case_dir/base/$prefix.zip"
  printf 'different module metadata\n' > "$case_dir/base/$prefix.mod"
  printf '{"Version":"v1.0.0"}\n' > "$case_dir/base/$prefix.info"
  printf 'workspace-only version\n' > "$case_dir/base/${prefix%/*}/v9.0.0.mod"
  if ! log=$(TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
    "$case_dir/tree" "$case_dir/out" module_proxy_test graph "" "" "$case_dir/base" 2>&1); then
    printf 'FAIL: graph proxy generation: %s\n' "$log"
    return 1
  fi
  if [ -f "$case_dir/out/$prefix.zip" ] || [ -f "$case_dir/out/modules/$prefix.zip" ]; then
    echo "FAIL: the graph proxy wrote the shared zip again"
    return 1
  fi
  mv -- "$case_dir/out/modules/$prefix.mod" "$case_dir/graph.mod"
  ln -s -- "$case_dir/graph.mod" "$case_dir/out/modules/$prefix.mod"
  chmod a-w "$case_dir/out/modules/${prefix%/*}"
  if ! bash "$PWD/bazel/go/graph-proxy-view.sh" "$case_dir/out" "$case_dir/base" "$case_dir/view"; then
    echo "FAIL: graph proxy view could not be built"
    return 1
  fi
  if ! [ "$case_dir/base/$prefix.zip" -ef "$case_dir/view/$prefix.zip" ] ||
    ! [ "$case_dir/base/$prefix.info" -ef "$case_dir/view/$prefix.info" ] ||
    [ -e "$case_dir/view/${prefix%/*}/v9.0.0.mod" ] ||
    [ "$(cat "$case_dir/view/$prefix.mod")" != 'module example.com/m' ] ||
    [ "$(cat "$case_dir/view/example.com/graph/@v/v1.0.0.zip")" != 'zip' ]; then
    echo "FAIL: the graph view lost a shared, differing or graph-only file, or exposed a workspace-only file"
    return 1
  fi
  echo "ok: graph proxy reuses equal files without changing its visible module paths"
}

run_graph_reuse || failures=$((failures + 1))

[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
