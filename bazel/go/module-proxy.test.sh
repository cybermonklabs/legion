#!/usr/bin/env bash
# Tests for module-proxy.sh's check of a tree's module files around the download, with a stand-in
# go: in workspace mode a download that changes a go.mod, go.work or go.sum is refused, and in
# released mode it is only reported; a download that changes nothing keeps its pinned zip. In
# workspace mode alone it also loads go work sync's graph in a copy of the tree, requiring each
# module a go.sum pins, and keeps each zip go.work.sum pins. Run by //bazel/go:module_proxy_test
# from the harness's copy of the runfiles' main tree.
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

# The stand-in go logs each call as <directory>|<arguments> to $MODULE_PROXY_TEST_LOG. `go mod
# download` writes example.com/m v1.0.0 into the module cache, as a real download would, then runs
# $MODULE_PROXY_TEST_EDIT in the directory it was called in, where a case changes a module file;
# module-proxy.sh calls it at the tree's root (go.work) and in mod/. `go mod download <module@version>...`
# writes those. The sync's `go list -m` answers the one module and the one workspace module, mod/.
mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
printf '%s|%s\n' "$PWD" "$*" >> "$MODULE_PROXY_TEST_LOG"
module() {
  local at=$GOMODCACHE/cache/download/$1/@v
  mkdir -p "$at"
  printf 'zip\n' > "$at/$2.zip"
  printf 'module %s\n' "$1" > "$at/$2.mod"
  printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}\n' "$2" > "$at/$2.info"
}
case "$*" in
"mod download")
  module example.com/m v1.0.0
  if [ -n "${MODULE_PROXY_TEST_EDIT:-}" ]; then
    bash -c "$MODULE_PROXY_TEST_EDIT"
  fi
  ;;
"mod download "*)
  shift 2
  for arg; do module "${arg%@*}" "${arg#*@}"; done
  ;;
"list -m -f {{if .Version}}{{.Path}} {{.Version}}{{end}} all") echo "example.com/m v1.0.0" ;;
"list -m -f {{.Dir}}") echo "$PWD/mod" ;;
"mod edit -require="* | "get go@"*) ;;
*)
  echo "stand-in go: unexpected arguments: $*" >&2
  exit 2
  ;;
esac
GO
chmod +x "$work/sdk/bin/go"

# run <name> <mode> <want exit> <want text or ""> <edit> [<go.work.sum>]: a fresh tree of go.work,
# go.work.sum (empty unless given), mod/go.mod and mod/go.sum, whose sums pin example.com/m v1.0.0,
# downloaded with <edit>. It returns 1 where the case failed, and leaves the case's directory, with
# the stand-in's log go.log, in $case_dir.
run() {
  local name=$1 mode=$2 want=$3 text=$4 status=0 out
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  printf '%s' "${6:-}" > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
  out=$(MODULE_PROXY_TEST_LOG="$case_dir/go.log" MODULE_PROXY_TEST_EDIT=$5 TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
    "$case_dir/tree" "$case_dir/out" module_proxy_test "$mode" 2>&1) || status=$?
  if [ "$status" != "$want" ]; then
    fail "$name: exit $status, want $want; output: $out"
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    fail "$name: exit $status as wanted, but the output does not name '$text': $out"
  elif [ "$want" = 0 ] && [ ! -f "$case_dir/out/example.com/m/@v/v1.0.0.zip" ]; then
    fail "$name: exit 0, but the proxy tree holds no example.com/m v1.0.0 zip"
  else
    echo "ok: $name (exit $status)"
  fi
}

fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
  return 1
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
work_sum=$'example.com/w v1.0.0 h1:ghi=\nexample.com/w v1.0.0/go.mod h1:jkl=\n'
name="workspace: go work sync's graph loads in a copy, requiring the module go.sum pins, and go.work.sum's zip is kept"
if run "$name" workspace 0 "" "" "$work_sum"; then
  missing=()
  grep -q '/sync/mod|mod edit -require=example.com/m@v1.0.0$' "$case_dir/go.log" ||
    missing+=("no go mod edit -require=example.com/m@v1.0.0 in the copy's mod/")
  grep -q '/sync/mod|get go@1.24$' "$case_dir/go.log" || missing+=("no go get go@1.24 in the copy's mod/")
  ! grep -q "^$case_dir/tree.*|\(mod edit\|get\) " "$case_dir/go.log" || missing+=("the sync's edit ran in the tree itself")
  [ -f "$case_dir/out/example.com/w/@v/v1.0.0.zip" ] ||
    missing+=("the proxy tree holds no zip of example.com/w v1.0.0, which go.work.sum pins")
  [ "${#missing[@]}" = 0 ] || fail "$name: $(IFS=';'; echo "${missing[*]}"); go's calls: $(cat "$case_dir/go.log")"
fi
name="released: neither go work sync's graph nor go.work.sum's zips are loaded"
if run "$name" released 0 "" "" "$work_sum"; then
  missing=()
  ! grep -q '|list -m\||mod edit\||get go@\||mod download example.com/w@' "$case_dir/go.log" ||
    missing+=("released mode ran a step of workspace mode alone")
  [ ! -e "$case_dir/out/example.com/w" ] || missing+=("the proxy tree holds example.com/w, which only go.work.sum pins")
  [ "${#missing[@]}" = 0 ] || fail "$name: $(IFS=';'; echo "${missing[*]}"); go's calls: $(cat "$case_dir/go.log")"
fi
[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
