#!/usr/bin/env bash
set -euo pipefail

tool=${1:?usage: tools.test.sh <tool> [<row file>]}
runfiles=${TEST_SRCDIR:?tools.test.sh runs under bazel test}
fail() {
  echo "tools.test.sh $tool: $*" >&2
  exit 1
}

version=
if [ "$#" -ge 2 ]; then
  read -r _ version _ <"$runfiles/$2" || fail "cannot read the row file $2"
  [ -n "$version" ] || fail "the row file $2 names no version"
fi

declared() {
  local found
  found=$(command -v "$1") || fail "PATH answers nothing for $1"
  case $found in
    "$runfiles"/*) printf '%s\n' "$found" ;;
    *) fail "PATH answers $found for $1, which is no runfile under $runfiles" ;;
  esac
}

prints() {
  local after='($|[[:space:],)+])' wanted out pattern
  if [ "$1" = --commit ]; then
    after='-[0-9a-f]{40}($|[[:space:]])'
    shift
  fi
  wanted=$1
  shift
  out=$("$@" 2>&1) || fail "$* exited $?: $out"
  pattern="(^|[^0-9.])${wanted//./\\.}${after}"
  if [[ $out =~ $pattern ]]; then
    echo "tools.test.sh $tool: $* printed: $out"
  else
    fail "$* printed '$out', which does not name $wanted"
  fi
}

names() {
  local value=${!1:-} found
  [ -n "$value" ] || fail "$1 is unset"
  found=$(declared "$2") || exit 1
  [ "$value" = "$found" ] || fail "$1 is '$value', not $found"
}

release=$version
case $tool in
  actionlint) declared actionlint >/dev/null && prints "$release" actionlint -version ;;
  bazel) declared bazel >/dev/null && prints "$release" bazel --version ;;
  cc)
    case ${CC:-} in "$runfiles"/*) ;; *) fail "CC does not name a runfile: ${CC:-unset}" ;; esac
    printf 'int main(void) { return 0; }\n' >"$TEST_TMPDIR/main.c"
    "$CC" "$TEST_TMPDIR/main.c" -o "$TEST_TMPDIR/main"
    "$TEST_TMPDIR/main"
    ;;
  changie) declared changie >/dev/null && prints "$release" changie --version ;;
  crane) declared crane >/dev/null && prints "$release" crane version ;;
  docker_compose_2_12_2)
    case ${DOCKER_COMPOSE_2_12_2:-} in "$runfiles"/*) ;; *) fail "DOCKER_COMPOSE_2_12_2 is '${DOCKER_COMPOSE_2_12_2:-}', which is no runfile" ;; esac
    prints "$release" "$DOCKER_COMPOSE_2_12_2" version --short
    ;;
  git)
    names LEGION_TEST_GIT git
    git init -q --bare "$TEST_TMPDIR/remote"
    git -c protocol.file.allow=always clone -q --no-local "$TEST_TMPDIR/remote" "$TEST_TMPDIR/clone"
    [ "$(git -C "$TEST_TMPDIR/clone" rev-parse --is-inside-work-tree)" = true ] ||
      fail "the declared Git did not create a working tree"
    ;;
  lean)
    declared lean >/dev/null && declared lake >/dev/null
    prints "$release" lean --version
    prints "$release" lake --version
    ;;
  claude)
    names LEGION_TEST_CLAUDE claude
    prints "$release" claude --version
    ;;
  codex)
    names LEGION_TEST_CODEX codex
    prints "$release" codex --version
    ;;
  gh)
    names LEGION_TEST_GH gh
    prints "$release" gh --version
    ;;
  helm) declared helm >/dev/null && prints "v$release" helm version --short ;;
  jj) declared jj >/dev/null && prints --commit "$release" jj --version ;;
  jq) declared jq >/dev/null && prints "$release" jq --version ;;
  omp)
    names LEGION_TEST_OMP omp
    prints "${version%%-*}" omp --version
    ;;
  pulumi)
    declared pulumi >/dev/null
    export PULUMI_SKIP_UPDATE_CHECK=true
    prints "v$release" pulumi version
    ;;
  pyyaml)
    case ${PYTHONPATH:-} in "$runfiles"/*) ;; *) fail "PYTHONPATH is '${PYTHONPATH:-}', which is no runfile directory" ;; esac
    imported=$(python3 -c 'import yaml; print(yaml.__file__, yaml.__version__)') || fail "python3 could not import yaml with PYTHONPATH=$PYTHONPATH"
    read -r file got <<<"$imported"
    case $file in "$PYTHONPATH"/yaml/*) ;; *) fail "python3 imported yaml from $file, outside PYTHONPATH=$PYTHONPATH" ;; esac
    [ "$got" = "$release" ] || fail "python3 imported yaml $got, and the row pins $release"
    loaded=$(python3 -c 'import yaml; print(yaml.safe_load("a: [1, 2]"))') || fail "yaml.safe_load failed"
    [ "$loaded" = "{'a': [1, 2]}" ] || fail "yaml.safe_load read 'a: [1, 2]' as $loaded"
    echo "tools.test.sh $tool: python3 imports yaml $got from $file"
    ;;
  quint)
    declared quint >/dev/null
    prints "$release" quint --version
    [ "$#" -ge 3 ] || fail "no evaluator row file"
    read -r _ evaluator _ <"$runfiles/$3" || fail "cannot read the evaluator row file $3"
    [ -n "${QUINT_HOME:-}" ] || fail "QUINT_HOME is unset"
    case $QUINT_HOME in "$runfiles"/*) ;; *) fail "QUINT_HOME is $QUINT_HOME, which is no runfile directory" ;; esac
    [ -x "$QUINT_HOME/rust-evaluator-v$evaluator/quint_evaluator" ] || fail "QUINT_HOME holds no executable rust-evaluator-v$evaluator/quint_evaluator"
    model=$TEST_TMPDIR/control.qnt
    printf 'module control {\n  var n: int\n  action init = n'"'"' = 0\n  action step = n'"'"' = n + 1\n}\n' > "$model"
    out=$(cd "$TEST_TMPDIR" && quint run --backend=rust --max-samples=1 --max-steps=2 --verbosity=1 "$model" 2>&1) ||
      fail "quint run on the Rust backend failed with QUINT_HOME holding rust-evaluator-v$evaluator, the evaluator its row pins: $out"
    case $out in *"Fetching Rust evaluator"*) fail "Quint tried to fetch an evaluator, QUINT_HOME holding rust-evaluator-v$evaluator, the one its row pins: $out" ;; esac
    echo "tools.test.sh $tool: quint run on the Rust backend with rust-evaluator-v$evaluator passed: $out"
    ;;
  prepush_strace)
    case ${LEGION_PREPUSH_STRACE:-} in
      "$runfiles"/*) ;;
      *) fail "LEGION_PREPUSH_STRACE does not name a runfile: ${LEGION_PREPUSH_STRACE:-unset}" ;;
    esac
    "$LEGION_PREPUSH_STRACE" -f -s 65535 -v -qq -e trace=execve -o "$TEST_TMPDIR/trace" /bin/true
    grep -F 'execve("/bin/true"' "$TEST_TMPDIR/trace" ||
      fail "the declared recorder did not capture /bin/true"
    ;;
  shellcheck) declared shellcheck >/dev/null && prints "$release" shellcheck --version ;;
  shfmt)
    case ${LEGION_TEST_SHFMT:-} in "$runfiles"/*) ;; *) fail "LEGION_TEST_SHFMT is '${LEGION_TEST_SHFMT:-}', which is no runfile" ;; esac
    prints "v$release" "$LEGION_TEST_SHFMT" --version
    tree=$(echo 'echo control' | "$LEGION_TEST_SHFMT" --to-json -ln bash 2>&1) || fail "shfmt --to-json failed: $tree"
    [[ $tree =~ \"Type\":[[:space:]]*\"File\" ]] || fail "shfmt --to-json printed '$tree', which is no File syntax tree"
    echo "tools.test.sh $tool: shfmt --to-json prints a File syntax tree"
    ;;
  squawk) declared squawk >/dev/null && prints "$release" squawk --version ;;
  tmux)
    names LEGION_TEST_TMUX tmux
    out=$(tmux -V 2>&1) || fail "tmux -V failed: $out"
    [[ $out =~ ^tmux\ [0-9]+\.[0-9]+ ]] || fail "tmux -V printed '$out', which names no release"
    echo "tools.test.sh $tool: tmux -V printed: $out"
    sockets=$(mktemp -d /tmp/tool-tmux.XXXXXX)
    trap 'tmux -S "$sockets/s" kill-server 2>/dev/null; rm -rf -- "$sockets"' EXIT
    tmux -u -S "$sockets/s" -f /dev/null new-session -d -s control sleep 30 || fail "tmux could not start a detached session"
    for _ in $(seq 50); do
      panes=$(tmux -S "$sockets/s" list-panes -a -F '#{session_name} #{pane_current_command}') || fail "tmux list-panes failed"
      [ "$panes" = "control sleep" ] && break
      sleep 0.1
    done
    [ "$panes" = "control sleep" ] || fail "the server's panes are '$panes', not the one session running sleep"
    echo "tools.test.sh $tool: a detached session runs its command: $panes"
    ;;
  uv)
    names LEGION_TEST_UV uv
    prints "$release" uv --version
    ;;
  watchman)
    found=$(declared watchman) || exit 1
    read -r _ _ pinned <"$runfiles/$2" || fail "cannot read the row file $2"
    got=$(sha256sum "$found") || fail "cannot read $found"
    got=${got%% *}
    [ "$got" = "$pinned" ] || fail "$found has sha256 $got, and its row pins $pinned"
    out=$(watchman --version 2>&1) || fail "watchman --version exited $?: $out"
    [[ $out =~ ^[0-9]{8}\.[0-9]{6}\.[0-9]+$ ]] || fail "watchman --version printed '$out', which is no YYYYMMDD.HHMMSS.N stamp"
    echo "tools.test.sh $tool: $found is the sha256 its row pins, $got, and watchman --version printed: $out"
    ;;
  nats_servers)
    for variable in TESTNATS_SERVER_2_10_29 TESTNATS_SERVER_2_15_4; do
      server=${!variable:-}
      case $server in "$runfiles"/*) ;; *) fail "$variable is '$server', which is no runfile" ;; esac
      wanted=${variable#TESTNATS_SERVER_}
      prints "v${wanted//_/.}" "$server" --version
    done
    ;;
  source_tree | source_tree_git)
    tree=${LEGION_TEST_CHECKOUT:-}
    [ "$tree" = "$TEST_TMPDIR/checkout" ] || fail "LEGION_TEST_CHECKOUT is '$tree', not $TEST_TMPDIR/checkout"
    [ -d "$tree" ] || fail "LEGION_TEST_CHECKOUT, $tree, is no directory"
    links=$(cd "$tree" && find . -path ./.git -prune -o -type l -print)
    [ -z "$links" ] || fail "the tree holds links, not real files: $links"
    want=$(cd "$runfiles/_main" && find -L . -type f | LC_ALL=C sort)
    got=$(cd "$tree" && find . -path ./.git -prune -o -type f -print | LC_ALL=C sort)
    [ -n "$want" ] || fail "the runfiles' main tree lists no file: the comparison would see nothing"
    [ "$got" = "$want" ] || fail "the tree's files differ from the runfiles' main tree:"$'\n'"$(diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") || true)"
    cmp -s "$tree/bazel/tools/tools.test.sh" "$runfiles/_main/bazel/tools/tools.test.sh" ||
      fail "the tree's bazel/tools/tools.test.sh is not the runfile's bytes"
    [ ! -e "$runfiles/_main/bazel/tools/BUILD.bazel" ] || fail "bazel/tools/BUILD.bazel is a runfile, so its absence from the tree proves nothing"
    [ ! -e "$tree/bazel/tools/BUILD.bazel" ] || fail "the tree holds bazel/tools/BUILD.bazel, which the target does not declare"
    ran=$(bash "$runfiles/_main/bazel/sh/checkout.sh" -- pwd -P) || fail "bazel/sh/checkout.sh failed: $ran"
    [ "$ran" = "$(cd "$tree" && pwd -P)" ] || fail "bazel/sh/checkout.sh ran from $ran, not from the tree $tree"
    if [ "$tool" = source_tree ]; then
      [ ! -e "$tree/.git" ] || fail "the source_tree tree is a git repository"
    else
      [ "$(git -C "$tree" rev-list --count HEAD)" = 1 ] || fail "the tree's history is not one commit"
      stamp=$(git -C "$tree" log -1 --format='%an <%ae> %at | %cn <%ce> %ct')
      [ "$stamp" = "source-tree <source-tree@example.invalid> 946684800 | source-tree <source-tree@example.invalid> 946684800" ] ||
        fail "the tree's commit is not by the fixed author and date: $stamp"
      tracked=$(git -C "$tree" ls-files | sed 's|^|./|' | LC_ALL=C sort)
      [ "$tracked" = "$want" ] || fail "the commit does not track exactly the tree's files:"$'\n'"$(diff <(printf '%s\n' "$want") <(printf '%s\n' "$tracked") || true)"
      changed=$(git -C "$tree" status --porcelain)
      [ -z "$changed" ] || fail "the tree has changes its commit does not hold: $changed"
    fi
    echo "tools.test.sh $tool: the tree holds the $(printf '%s\n' "$want" | wc -l) declared files as real files, and checkout.sh runs there"
    ;;
  go)
    go_link=$(declared go) || exit 1
    pinned=$(sed -n 's/^go //p' go.work)
    prints "go$pinned" go version
    sdk=$(realpath "$go_link")
    sdk=${sdk%/*/*}
    copy=${go_link%/*/*}
    files=0 missing=0 first=
    while IFS= read -r file; do
      files=$((files + 1))
      [ -e "$copy/$file" ] && continue
      missing=$((missing + 1))
      first=${first:-$sdk/$file}
    done < <(cd "$sdk" && find src -type f -not -path '*/testdata/*' | LC_ALL=C sort)
    [ "$files" -gt 0 ] || fail "the SDK $sdk holds no file under src/ outside testdata"
    [ "$missing" -eq 0 ] || fail "$missing of the $files files of $sdk/src outside testdata are not in the runfiles' copy $copy, the first $first"
    echo "tools.test.sh $tool: each of the $files files of $sdk/src outside testdata is in the runfiles' copy $copy"
    [ "$(go env GOPROXY)" = "file://${LEGION_GO_PROXY:-}" ] || fail "go env GOPROXY is $(go env GOPROXY), not the declared tree file://${LEGION_GO_PROXY:-}"
    case $LEGION_GO_PROXY in "$runfiles"/*) ;; *) fail "LEGION_GO_PROXY is $LEGION_GO_PROXY, which is no runfile" ;; esac
    for variable in GOMODCACHE GOCACHE GOPATH; do
      value=$(go env "$variable")
      case $value in "$TEST_TMPDIR"/*) ;; *) fail "go env $variable is $value, outside this test's TEST_TMPDIR" ;; esac
    done
    [ "$(go env GOTOOLCHAIN)" = local ] || fail "go env GOTOOLCHAIN is $(go env GOTOOLCHAIN), not local"
    go mod download || fail "go mod download of the workspace failed against the declared tree"
    (cd packages/envoy && GOWORK=off go mod download) || fail "go mod download of packages/envoy alone failed against the declared tree"
    for release in v2.10.29; do
      (cd "$TEST_TMPDIR" && GOWORK=off go mod download "github.com/nats-io/nats-server/v2@$release") ||
        fail "nats-server $release did not download from the declared tree"
    done
    zips=$(find "$(go env GOMODCACHE)/cache/download" -name '*.zip' | wc -l)
    [ "$zips" -gt 0 ] || fail "go mod download left no module zip in $(go env GOMODCACHE): it read nothing"
    echo "tools.test.sh $tool: the workspace's modules downloaded from the declared tree: $zips zips"
    if out=$(go mod download example.com/declared-tree-lacks-this@v1.0.0 2>&1); then
      fail "a module the declared tree lacks downloaded: $out"
    fi
    case $out in
      *"$LEGION_GO_PROXY"*) echo "tools.test.sh $tool: a module the tree lacks is refused: $out" ;;
      *) fail "a module the tree lacks failed without naming the tree: $out" ;;
    esac
    ;;
  gofmt)
    declared gofmt >/dev/null
    printf 'package p\nfunc f(){return}\n' >"$TEST_TMPDIR/unformatted.go"
    printf 'package p\n\nfunc f() { return }\n' >"$TEST_TMPDIR/formatted.go"
    listed=$(cd "$TEST_TMPDIR" && gofmt -l unformatted.go formatted.go) || fail "gofmt -l failed: $listed"
    [ "$listed" = unformatted.go ] || fail "gofmt -l listed '$listed', want unformatted.go alone"
    echo "tools.test.sh $tool: gofmt -l lists the unformatted file alone"
    ;;
  *) fail "no control for this tool" ;;
esac
echo "tools.test.sh $tool: passed"
