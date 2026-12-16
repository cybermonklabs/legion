#!/usr/bin/env bash
# Harness for bazel/go/module-proxy.sh, this repository's one Go module downloader, over a
# stand-in go that downloads a fixed module (and, when asked, an unpinned one) into the module
# cache and, when asked, rewrites one module file of the tree:
#   workspace, tidy      the tree's files unchanged and every zip pinned: exits 0 with the proxy tree;
#   workspace, rewrite   a download that rewrites a go.mod, a go.work or a go.sum is refused, naming
#                        the file;
#   workspace, unpinned  a zip no sums file pins is refused;
#   released, rewrite    over a released commit's tree a rewritten file is reported and the run
#                        goes on;
#   released, unpinned   over a released commit's tree an unpinned zip is dropped, the pinned one
#                        kept;
#   mode                 a mode other than workspace or released is a usage error.
#
# Run from anywhere: bash bazel/go/module-proxy.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
downloader=$script_dir/module-proxy.sh
pinned=$script_dir/../tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/module-proxy-test.XXXXXX")
trap 'chmod -R u+w "$work" 2> /dev/null; rm -rf "$work"' EXIT

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -qF -- "$2" <<< "$1" && echo true || echo false; }

# The stand-in go: `go mod download` writes example.com/m v1.0.0 into the module cache, and
# example.com/x v0.1.0 with STANDIN_UNPINNED set, and appends a line to $STANDIN_TREE/$STANDIN_REWRITE
# when that names a file.
mkdir -p "$work/goroot/bin"
cat > "$work/goroot/bin/go" << 'GO'
#!/usr/bin/env bash
set -euo pipefail
[ "$1 $2" = "mod download" ] || { echo "stand-in go: $*" >&2; exit 2; }
put() {
  local dir=$GOMODCACHE/cache/download/$1/@v
  mkdir -p "$dir"
  printf 'zip of %s\n' "$1" > "$dir/$2.zip"
  printf 'module %s\n' "$1" > "$dir/$2.mod"
  printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}\n' "$2" > "$dir/$2.info"
}
put example.com/m v1.0.0
[ -z "${STANDIN_UNPINNED:-}" ] || put example.com/x v0.1.0
[ -z "${STANDIN_REWRITE:-}" ] || printf '// rewritten by the download\n' >> "$STANDIN_TREE/$STANDIN_REWRITE"
GO
chmod +x "$work/goroot/bin/go"

# run <name> <mode> [VAR=value]...: a fresh tree (go.work and go.work.sum at its root, one module
# in mod/ with its go.mod and a go.sum pinning example.com/m v1.0.0), then the downloader over it.
run() {
  local name=$1 mode=$2
  shift 2
  tree=$work/$name/tree
  out=$work/$name/out
  mkdir -p "$tree/mod"
  printf 'go 1.27\n\nuse ./mod\n' > "$tree/go.work"
  : > "$tree/go.work.sum"
  printf 'module example.com/mod\n\ngo 1.27\n\nrequire example.com/m v1.0.0\n' > "$tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:pinned=\nexample.com/m v1.0.0/go.mod h1:pinnedmod=\n' > "$tree/mod/go.sum"
  status=0
  output=$(env STANDIN_TREE="$tree" "$@" TMPDIR="$work" \
    bash "$downloader" "$work/goroot/bin/go" "$pinned" "$tree" "$out" module-proxy-test "$mode" 2>&1) || status=$?
}

echo "case: workspace mode, a download that leaves the tree's files as they were"
run tidy workspace
check "exits 0" "$(is "$status" 0)"
check "keeps the pinned zip and its .mod" \
  "$( [ -f "$out/example.com/m/@v/v1.0.0.zip" ] && [ -f "$out/example.com/m/@v/v1.0.0.mod" ] && echo true || echo false)"
check "writes each .info as its version alone" "$(is "$(cat "$out/example.com/m/@v/v1.0.0.info")" '{"Version":"v1.0.0"}')"

for file in mod/go.mod go.work mod/go.sum go.work.sum; do
  echo "case: workspace mode, a download that rewrites $file"
  run "rewrite-${file//\//-}" workspace STANDIN_REWRITE="$file"
  check "exits 1" "$(is "$status" 1)"
  check "refuses it, naming the module files" "$(contains "$output" 'module-proxy-test: go mod download added or changed the module files above')"
  check "the diff names $file" "$(contains "$output" "./$file")"
  check "writes no proxy tree" "$( [ ! -e "$out" ] && echo true || echo false)"
done

echo "case: workspace mode, a zip no sums file pins"
run unpinned-workspace workspace STANDIN_UNPINNED=1
check "exits 1" "$(is "$status" 1)"
check "names the module" "$(contains "$output" 'example.com/x v0.1.0 was downloaded, and no checked-in go.sum or go.work.sum holds its h1: line')"

echo "case: released mode, a download that rewrites the module's go.mod"
run rewrite-released released STANDIN_REWRITE=mod/go.mod
check "exits 0" "$(is "$status" 0)"
check "reports the rewrite" "$(contains "$output" 'module-proxy-test: go mod download rewrote the module files above; this tree is a released commit')"
check "keeps the pinned zip" "$( [ -f "$out/example.com/m/@v/v1.0.0.zip" ] && echo true || echo false)"

echo "case: released mode, a zip no sums file pins"
run unpinned-released released STANDIN_UNPINNED=1
check "exits 0" "$(is "$status" 0)"
check "drops the unpinned zip and says so" \
  "$( [ ! -e "$out/example.com/x/@v/v0.1.0.zip" ] && is "$(contains "$output" 'dropped 1 zips of modules')" true || echo false)"
check "keeps the pinned zip" "$( [ -f "$out/example.com/m/@v/v1.0.0.zip" ] && echo true || echo false)"

echo "case: a mode that is neither workspace nor released"
run other-mode tidy-up
check "exits 2, naming the modes" "$( [ "$status" = 2 ] && is "$(contains "$output" 'mode is workspace or released, not tidy-up')" true || echo false)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
echo "module-proxy.test.sh: every case passed"
