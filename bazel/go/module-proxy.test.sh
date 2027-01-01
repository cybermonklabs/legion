#!/usr/bin/env bash
set -uo pipefail

script=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
check=$PWD/bazel/go/check-go-mod-tidy.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0

mkdir -p "$work/sdk/bin"
cat > "$work/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ "${XDG_CONFIG_HOME:-}" != "$HOME/.config" ] || [ "$(cat "$XDG_CONFIG_HOME/go/telemetry/mode" 2>/dev/null)" != off ]; then
  echo "stand-in go: go $* ran with no telemetry mode file under the scratch HOME (XDG_CONFIG_HOME=${XDG_CONFIG_HOME:-unset}, HOME=$HOME)" >&2
  exit 2
fi
if [ -n "${MODULE_PROXY_TEST_DIRS:-}" ] && [ ! -e "$MODULE_PROXY_TEST_DIRS" ]; then
  (cd "$GOMODCACHE" 2>/dev/null && find . -path ./cache -prune -o -type d -name '*@*' -print | LC_ALL=C sort) > "$MODULE_PROXY_TEST_DIRS" || true
fi
if [ -n "${MODULE_PROXY_TEST_FAIL:-}" ] && [ "$*" = "mod download" ]; then
  tries=$(($(cat "$MODULE_PROXY_TEST_TRIES" 2>/dev/null || echo 0) + 1))
  echo "$tries" > "$MODULE_PROXY_TEST_TRIES"
  if [ "$tries" -le "${MODULE_PROXY_TEST_FAIL%%:*}" ]; then
    printf '%b\n' "${MODULE_PROXY_TEST_FAIL#*:}" >&2
    exit 1
  fi
fi
if [ "$*" = "list -m -f {{.Dir}}" ]; then
  sed -n 's|^use \./\(.*\)$|\1|p' go.work | while IFS= read -r dir; do printf '%s\n' "$PWD/$dir"; done
  exit 0
fi
if [ -n "${GRAPH_TEST_EDIT:-}" ]; then
  command=$* bash -euc "$GRAPH_TEST_EDIT"
fi
zip=yes named=no
case "$*" in
"work init "*)
  printf 'use %s\n' "$3" > go.work
  exit 0
  ;;
"mod download all")
  grep -qxF "use ${MODULE_PROXY_TEST_ROOT:-}" "$GOWORK" || {
    echo "stand-in go: the whole graph downloaded for no workspace over the root module" >&2
    exit 2
  }
  versions=(example.com/m@v1.0.0 example.com/graph@v1.0.0)
  ;;
"mod download")
  if [ -f go.mod ] && grep -qx 'go 1.99' go.mod; then
    echo "go: go.mod requires go >= 1.99 (running go 1.24; GOTOOLCHAIN=local)" >&2
    exit 1
  fi
  versions=(example.com/m@v1.0.0)
  ;;
"mod tidy -diff")
  exit 0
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
  [ "$zip" = no ] || { printf 'zip\n' > "$at/$v.zip" && printf 'h1:x=\n' > "$at/$v.ziphash"; }
  : > "$at/$v.lock"
  printf 'module %s\n' "$module" > "$at/$v.mod"
  printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}\n' "$v" > "$at/$v.info"
done
if [ -n "${MODULE_PROXY_TEST_EDIT:-}" ]; then
  bash -c "$MODULE_PROXY_TEST_EDIT"
fi
GO
chmod +x "$work/sdk/bin/go"

run() {
  local name=$1 mode=$2 want=$3 text=$4 unused=${6:-} fails=${7:-} runs_wanted=${8:-} absent=${9:-}
  local at="module-proxy.test.sh:${BASH_LINENO[-2]}" status=0 out case_dir runs
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
  : > "$case_dir/tree/go.work.sum"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$case_dir/tree/mod/go.sum"
  if [ -n "$fails" ]; then
    mkdir -p "$case_dir/tree/other"
    printf 'example.com/m v1.0.0 h1:xyz=\nexample.com/m v1.0.0/go.mod h1:uvw=\n' > "$case_dir/tree/other/go.sum"
  fi
  if [ -n "$unused" ]; then
    mkdir -p "$case_dir/tree/$unused"
    printf 'module example.com/unused\n\ngo 1.99\n' > "$case_dir/tree/$unused/go.mod"
  fi
  out=$(GO_MODULE_PROXY_RETRY_WAIT=0 MODULE_PROXY_TEST_FAIL=$fails MODULE_PROXY_TEST_TRIES="$case_dir/tries" \
    MODULE_PROXY_TEST_EDIT=$5 TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
    "$case_dir/tree" "$case_dir/out" module_proxy_test "$mode" 2>&1) || status=$?
  runs=$(cat "$case_dir/tries" 2>/dev/null || echo 0)
  if [ "$status" != "$want" ]; then
    echo "FAIL: $at: $name: exit $status, want $want; output: $out"
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    echo "FAIL: $at: $name: exit $status as wanted, but the output does not name '$text': $out"
  elif [ -n "$absent" ] && [[ $out == *"$absent"* ]]; then
    echo "FAIL: $at: $name: the output names '$absent', which it must not: $out"
  elif [ -n "$runs_wanted" ] && [ "$runs" != "$runs_wanted" ]; then
    echo "FAIL: $at: $name: go mod download ran $runs times, want $runs_wanted; output: $out"
  elif [ "$want" = 0 ] && [ ! -f "$case_dir/out/example.com/m/@v/v1.0.0.zip" ]; then
    echo "FAIL: $at: $name: exit 0, but the proxy tree holds no example.com/m v1.0.0 zip"
  else
    echo "ok: $name (exit $status)"
    return
  fi
  failures=$((failures + 1))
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

run_fetch() {
  run "$1" "${7:-workspace}" "$3" "$4" "" "" "$2" "$5" "${6:-}"
}

break_text='go: example.com/m@v1.0.0: read "https://proxy.golang.org/example.com/m/@v/v1.0.0.zip": stream error: stream ID 4241; INTERNAL_ERROR; received from peer'
run_fetch "fetch: a read the network breaks off is tried again, and the pinned zip kept" "1:$break_text" 0 \
  "go mod download broke off on the network on try 1 of 3; trying again" 3
run_fetch "fetch: a read that ends in a plain EOF is tried again" \
  '1:go: example.com/m@v1.0.0: Get "https://proxy.golang.org/example.com/m/@v/v1.0.0.zip": EOF' 0 \
  "go mod download broke off on the network on try 1 of 3; trying again" 3
run_fetch "fetch: a dial the network cannot reach is tried again" \
  '1:go: example.com/m@v1.0.0: Get "https://proxy.golang.org/example.com/m/@v/v1.0.0.zip": dial tcp 142.250.0.141:443: connect: network is unreachable' 0 \
  "go mod download broke off on the network on try 1 of 3; trying again" 3
run_fetch "fetch: a read that breaks off on every try fails after the third" "9:$break_text" 1 \
  "go mod download failed on try 3 of 3" 3
run_fetch "fetch: in released mode a read the network breaks off is tried again too" "1:$break_text" 0 \
  "go mod download broke off on the network on try 1 of 3; trying again" 3 "" released
run_fetch "fetch: a checksum mismatch beside a network break is not tried again, and names only the pin go refused" \
  "9:$break_text"'\nverifying example.com/m@v1.0.0: checksum mismatch\n\tdownloaded: h1:xyz=\n\tgo.sum:     h1:abc=\n\nSECURITY ERROR' 1 \
  "mod/go.sum:1: go refused this pin of example.com/m v1.0.0: its download does not match" 1 "other/go.sum:1"
run_fetch "fetch: a go.mod checksum mismatch beside a network break names only the go.mod pin go refused" \
  "9:$break_text"'\nverifying example.com/m@v1.0.0/go.mod: checksum mismatch\n\tdownloaded: h1:uvw=\n\t/tmp/w/mod/go.sum:     h1:def=\n\nSECURITY ERROR' 1 \
  "mod/go.sum:2: go refused this pin of example.com/m v1.0.0/go.mod: its download does not match" 1 "other/go.sum:2"
run_fetch "fetch: a missing module version is not tried again" \
  '9:go: example.com/m@v1.0.0: reading https://proxy.golang.org/example.com/m/@v/v1.0.0.zip: 404 Not Found' 1 \
  "404 Not Found" 1
run_fetch "fetch: a go.mod that ends inside a string is not tried again" \
  '9:go: errors parsing go.mod:\nmod/go.mod:5:9: unexpected EOF in string' 1 \
  "unexpected EOF in string" 1

run_graph() {
  local name=$1 want=$2 text=$3 edit=$4 status=0 out case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree" "$case_dir/skeleton/a"
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\n' > "$case_dir/tree/go.sum"
  printf 'module example.com/use\n' > "$case_dir/skeleton/go.mod"
  printf 'package a\n' > "$case_dir/skeleton/a/a.go"
  chmod -R a-w "$case_dir/skeleton"
  out=$(
    exec 2>&1
    GRAPH_TEST_EDIT=$edit TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
      "$case_dir/tree" "$case_dir/out" module_proxy_test graph "$case_dir/skeleton" || exit
    bash "$check" "$case_dir/out" || exit 3
  ) || status=$?
  if [ "$status" != "$want" ] || [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: exit $status, want $want and '$text'; output: $out"
    failures=$((failures + 1))
  else
    echo "ok: $name (exit $status)"
  fi
}

# shellcheck disable=SC2016
{
  run_graph "graph: a tidy module passes, and tidy reads the committed go.mod beside the skeleton's sources, in no workspace" 0 "" \
    '[ "$command" = "mod tidy -diff" ] && [ "$GOWORK:$(cat a/a.go)" = "off:package a" ] && grep -q "^require example.com/m" go.mod'
  run_graph "graph: a module that is not tidy is refused with its diff" 3 $'-require example.com/n v1.0.0\ngo mod tidy would change' \
    'echo "-require example.com/n v1.0.0"; exit 1'
  run_graph "graph: a tidy that fails with no diff fails the action" 1 "go mod tidy -diff failed with no diff" 'exit 1'
}

run_sums() {
  local name=$1 sums=$2 want=$3 unwanted=$4 other=${5:-} status=0 out case_dir path missing=""
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/sub"
  printf '%b' "$sums" > "$case_dir/tree/sub/go.sum"
  if [ -n "$other" ]; then
    mkdir -p "$case_dir/tree/other"
    printf '%b' "$other" > "$case_dir/tree/other/go.sum"
  fi
  (cd "$case_dir/tree" && find . -name go.sum -print0 | xargs -0 cat) > "$case_dir/sums"
  out=$(MODULE_PROXY_TEST_SUMS="$case_dir/sums" TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" \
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
run_sums "sums: two go.sum files fetch every version either names, the one they share included" \
  'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/t v1.0.0 h1:ghi=\n' \
  "example.com/m/@v/v1.0.0.zip example.com/t/@v/v1.0.0.zip example.com/t/@v/v1.1.0.zip example.com/t/@v/v1.1.0.mod" "" \
  'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\nexample.com/t v1.1.0 h1:jkl=\n'

for root in yes no; do
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/tree/mod"
  at=$case_dir/tree
  [ "$root" = yes ] || at=$case_dir/tree/mod
  printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$at/go.mod"
  printf 'example.com/m v1.0.0 h1:abc=\nexample.com/m v1.0.0/go.mod h1:def=\n' > "$at/go.sum"
  status=0 held=no
  out=$(MODULE_PROXY_TEST_ROOT="$case_dir/tree" TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" \
    "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test workspace 2>&1) || status=$?
  [ ! -f "$case_dir/out/example.com/graph/@v/v1.0.0.zip" ] || held=yes
  if [ "$status" != 0 ] || [ "$held" != "$root" ]; then
    echo "FAIL: workspace: a module that only the graph of a root module names, root module $root: exit $status, held $held; output: $out"
    failures=$((failures + 1))
  else
    echo "ok: workspace: a module that only the graph of a root module names, root module $root: held $held"
  fi
done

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

case_dir=$(mktemp -d "$work/case.XXXXXX")
mkdir -p "$case_dir/tree/sub"
printf 'example.com/Upper v1.0.0-RC h1:abc=\nexample.com/m v1.0.0 h1:def=\nexample.com/t v1.0.0/go.mod h1:ghi=\n' > "$case_dir/tree/sub/go.sum"
status=0
out=$(MODULE_PROXY_TEST_SUMS="$case_dir/tree/sub/go.sum" MODULE_PROXY_TEST_DIRS="$case_dir/dirs" TMPDIR="$case_dir" \
  bash "$script" "$work/sdk/bin/go" "$pinned" "$case_dir/tree" "$case_dir/out" module_proxy_test sums 2>&1) || status=$?
dirs=$(tr '\n' ' ' < "$case_dir/dirs" 2>/dev/null)
tree=$(cd "$case_dir/out" 2>/dev/null && find . -type f | LC_ALL=C sort | tr '\n' ' ')
info=$(cat "$case_dir/out/example.com/m/@v/v1.0.0.info" 2>/dev/null)
want_tree="./example.com/Upper/@v/v1.0.0-RC.info ./example.com/Upper/@v/v1.0.0-RC.mod ./example.com/Upper/@v/v1.0.0-RC.zip ./example.com/m/@v/v1.0.0.info ./example.com/m/@v/v1.0.0.mod ./example.com/m/@v/v1.0.0.zip ./example.com/t/@v/v1.0.0.info ./example.com/t/@v/v1.0.0.mod "
if [ "$status" != 0 ] || [ "$dirs" != "./example.com/!upper@v1.0.0-!r!c ./example.com/m@v1.0.0 " ] ||
  [ "$tree" != "$want_tree" ] || [ "$info" != '{"Version":"v1.0.0"}' ]; then
  echo "FAIL: each zip the sums pin has its empty module directory, its name escaped as go's, before go runs, and the tree holds only .mod, .zip and .info: exit $status; directories: $dirs; tree: $tree; info: $info; output: $out"
  failures=$((failures + 1))
else
  echo "ok: each zip the sums pin has its empty module directory before go runs, and the tree holds only .mod, .zip and .info (exit $status)"
fi

case_dir=$(mktemp -d "$work/case.XXXXXX")
mkdir -p "$case_dir/tree/mod"
printf 'go 1.24\n\nuse ./mod\n' > "$case_dir/tree/go.work"
: > "$case_dir/tree/go.work.sum"
printf 'module example.com/use\n\ngo 1.24\n\nrequire example.com/m v1.0.0\n' > "$case_dir/tree/mod/go.mod"
printf 'example.com/m v1.0.0 h1:abc=\n%s/abs v1.0.0 h1:x=\nexample.com/m v1.0.0/../../../../escape h1:y=\nexample.com/../up v1.0.0 h1:z=\n' "$case_dir" > "$case_dir/tree/mod/go.sum"
status=0
out=$(MODULE_PROXY_TEST_DIRS="$case_dir/dirs" TMPDIR="$case_dir" bash "$script" "$work/sdk/bin/go" "$pinned" \
  "$case_dir/tree" "$case_dir/out" module_proxy_test released 2>&1) || status=$?
made=$(cd "$case_dir" && find . -maxdepth 1 \( -name 'abs@*' -o -name escape -o -name 'up@*' \) | tr '\n' ' ')
dirs=$(tr '\n' ' ' < "$case_dir/dirs" 2>/dev/null)
if [ "$status" != 0 ] || [ -n "$made" ] || [ "$dirs" != "./example.com/m@v1.0.0 " ]; then
  echo "FAIL: a sums line whose module or version leaves the module cache makes no directory: exit $status; made: $made; directories: $dirs; output: $out"
  failures=$((failures + 1))
else
  echo "ok: a sums line whose module or version leaves the module cache makes no directory (exit $status)"
fi

[ "$failures" = 0 ] || { echo "module-proxy.test.sh: $failures case(s) failed"; exit 1; }
echo "module-proxy.test.sh: every case passed"
