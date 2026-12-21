#!/usr/bin/env bash
# tools.test.sh <tool> [<row file>...]: the control of one tool of bazel/tools/defs.bzl, run by
# //bazel/tools:tool_<tool>_test under with-tools.sh (tool_harness_test), from the harness's copy
# of the runfiles' main tree.
#
# It fails unless:
# - each program the tool puts on PATH is what PATH answers for its name, and that is a runfile of
#   this test: a program of that name first on the PATH the test was given (a host go, a planted
#   one that exits 1) answers nothing;
# - the program runs, and prints the release its row file (the repository's ci_tools_row.txt,
#   `<name> <version> <digest>`) names, exactly: a version that is a prefix of the printed one
#   (3.20.2 of 3.20.20, or of 3.20.2-rc.1) does not match. Oh My Pi alone is compared by its
#   release up to the first `-`, since the fork prints its upstream release (omp/18.18.6 for
#   18.18.6-sami.<date>);
# - for watchman, which prints a stamp of the commit it was built from (YYYYMMDD.HHMMSS.N) and not
#   its release, whose date need not be the release's (v2026.11.30.00 was built from a commit of
#   2026-11-29): the program is the bytes its row file's digest names, and it prints a stamp of
#   that shape;
# - a variable the tool sets names that same runfile (LEGION_TEST_OMP for omp);
# - for pyyaml: python3 is the declared runfile and the CPython release its second row file names,
#   PYTHONPATH names a runfile directory, and python3 imports yaml from it, at the release its row
#   file names, whether or not the host holds a yaml of its own, with the libyaml binding of that
#   directory, whose CSafeLoader parses;
# - for go: go is the release go.work's go line names, its modules come from the declared tree
#   (GOPROXY=file://...), every module of the workspace and the nats-server releases
#   forced-order.sh hooks download from that tree, and a module the tree lacks fails to
#   download, so no network source stands behind it; its caches are this test's own;
# - for go_sdk: go is the release go.work's go line names, no module tree is declared, go env
#   GOROOT is the declared SDK, and GOTOOLCHAIN is local: a module asking for a newer Go fails
#   naming GOTOOLCHAIN=local instead of fetching another release;
# - for gofmt: gofmt is the declared runfile, lists a file it would change and leaves a formatted
#   one unlisted;
# - for nats_servers: each TESTNATS_SERVER_<version> is a runfile that prints that version;
# - for ip: `ip -V` names an iproute2 release, and `ip -o link show lo` lists the sandbox's
#   loopback, so the declared ip and the libraries it was unpacked with answer netlink;
# - for quint: QUINT_HOME holds the evaluator its second row file pins, and a simulation on the
#   Rust backend runs on it;
# - for strace: `strace -V` names a release, and `strace -f` of a shell records the write of its
#   child, so the declared strace traces (on amd64, with the libunwind it was unpacked with);
# - for tmux: `tmux -V` names a release, and a server it starts holds a detached session whose pane
#   runs the command it was given;
# - for weed: `weed version` names a SeaweedFS release;
# - for wget: `wget --version` names a GNU Wget release, so the declared wget and the libraries it
#   was unpacked with load.
# For source_tree and source_tree_git it fails unless LEGION_TEST_CHECKOUT is
# $TEST_TMPDIR/checkout, a tree of real files holding each file of the runfiles' main tree and no
# other (so not this package's BUILD.bazel, which the test does not declare), from which
# bazel/sh/checkout.sh runs, not from the live checkout; for source_tree it is no git repository,
# and for source_tree_git it is one of one commit by the fixed author and date, which tracks every
# file of the tree and leaves none changed.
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

# declared <program>: the path PATH answers for <program>, which must be a runfile.
declared() {
  local found
  found=$(command -v "$1") || fail "PATH answers nothing for $1"
  case $found in
    "$runfiles"/*) printf '%s\n' "$found" ;;
    *) fail "PATH answers $found for $1, which is no runfile under $runfiles" ;;
  esac
}

# prints [--commit] <wanted> <command...>: the command exits 0 and its output names <wanted> as a
# whole version. Before it stands no digit or dot; after it, the end, a space, `,`, `)` or a `+` of
# build metadata (helm's v3.20.2+g8fb76d6): so 3.20.2 matches neither 3.20.20 nor 3.20.2-rc.1.
# With --commit (jj alone), after it stand a `-` and a commit hash of 40 hex digits, then the end
# or a space: jj prints the row's version, then `-` and the commit its release was built from.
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

# names <variable> <program>: the variable is set, and holds the runfile PATH answers for the
# program.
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
  changie) declared changie >/dev/null && prints "$release" changie --version ;;
  crane) declared crane >/dev/null && prints "$release" crane version ;;
  docker_compose_2_12_2)
    case ${DOCKER_COMPOSE_2_12_2:-} in "$runfiles"/*) ;; *) fail "DOCKER_COMPOSE_2_12_2 is '${DOCKER_COMPOSE_2_12_2:-}', which is no runfile" ;; esac
    prints "$release" "$DOCKER_COMPOSE_2_12_2" version --short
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
  helm) declared helm >/dev/null && prints "v$release" helm version --short ;;
  ip)
    declared ip >/dev/null
    out=$(ip -V 2>&1) || fail "ip -V failed: $out"
    [[ $out =~ iproute2-[0-9]+\.[0-9]+ ]] || fail "ip -V printed '$out', which names no iproute2 release"
    links=$(ip -o link show lo 2>&1) || fail "ip -o link show lo failed: $links"
    [[ $links == *" lo: "* ]] || fail "ip -o link show lo printed '$links', which names no lo"
    echo "tools.test.sh $tool: ip -V printed: $out; ip -o link show lo printed: $links"
    ;;
  jj) declared jj >/dev/null && prints --commit "$release" jj --version ;;
  jq) declared jq >/dev/null && prints "$release" jq --version ;;
  omp)
    names LEGION_TEST_OMP omp
    # The fork prints the upstream release it is built from: omp/18.18.6 for 18.18.6-sami.<date>.
    prints "${version%%-*}" omp --version
    ;;
  pulumi)
    declared pulumi >/dev/null
    export PULUMI_SKIP_UPDATE_CHECK=true
    prints "v$release" pulumi version
    ;;
  pyyaml)
    case ${PYTHONPATH:-} in "$runfiles"/*) ;; *) fail "PYTHONPATH is '${PYTHONPATH:-}', which is no runfile directory" ;; esac
    # The interpreter: the declared python3, the CPython release its row names, so the binding below
    # is built for the python3 every test of the tool runs, whatever the runner's python3 is.
    declared python3 >/dev/null
    [ "$#" -ge 3 ] || fail "no cpython row file"
    read -r _ interpreter _ <"$runfiles/$3" || fail "cannot read the cpython row file $3"
    prints "$interpreter" python3 --version
    # The import as the tree checks make it, with the host's site directories still on sys.path
    # after PYTHONPATH: yaml must come from the declared directory, not from a python3-yaml there.
    imported=$(python3 -c 'import yaml; print(yaml.__file__, yaml.__version__)') || fail "python3 could not import yaml with PYTHONPATH=$PYTHONPATH"
    read -r file got <<<"$imported"
    case $file in "$PYTHONPATH"/yaml/*) ;; *) fail "python3 imported yaml from $file, outside PYTHONPATH=$PYTHONPATH" ;; esac
    [ "$got" = "$release" ] || fail "python3 imported yaml $got, and the row pins $release"
    loaded=$(python3 -c 'import yaml; print(yaml.safe_load("a: [1, 2]"))') || fail "yaml.safe_load failed"
    [ "$loaded" = "{'a': [1, 2]}" ] || fail "yaml.safe_load read 'a: [1, 2]' as $loaded"
    # The binding: yaml._yaml loads from the declared directory, built for this python3, and its
    # CSafeLoader parses what the Python loader does.
    binding=$(python3 -c 'import yaml, yaml._yaml as c; print(yaml.__with_libyaml__, c.__file__, yaml.load("a: [1, 2]", Loader=yaml.CSafeLoader))' 2>&1) ||
      fail "python3 $(python3 -c 'import sys; print(sys.version.split()[0])') could not load the declared libyaml binding: $binding"
    case $binding in "True $PYTHONPATH/yaml/_yaml."*".so {'a': [1, 2]}") ;; *) fail "the libyaml binding answered '$binding', not one loaded from $PYTHONPATH/yaml whose CSafeLoader reads 'a: [1, 2]'" ;; esac
    echo "tools.test.sh $tool: python3 imports yaml $got from $file, with the libyaml binding ${binding#True }"
    ;;
  quint)
    declared quint >/dev/null
    prints "$release" quint --version
    [ "$#" -ge 3 ] || fail "no evaluator row file"
    read -r _ evaluator _ <"$runfiles/$3" || fail "cannot read the evaluator row file $3"
    [ -n "${QUINT_HOME:-}" ] || fail "QUINT_HOME is unset"
    case $QUINT_HOME in "$runfiles"/*) ;; *) fail "QUINT_HOME is $QUINT_HOME, which is no runfile directory" ;; esac
    [ -x "$QUINT_HOME/rust-evaluator-v$evaluator/quint_evaluator" ] || fail "QUINT_HOME holds no executable rust-evaluator-v$evaluator/quint_evaluator"
    # A simulation on the Rust backend runs that evaluator; Quint would fetch one it cannot find.
    model=$TEST_TMPDIR/control.qnt
    printf 'module control {\n  var n: int\n  action init = n'"'"' = 0\n  action step = n'"'"' = n + 1\n}\n' > "$model"
    out=$(cd "$TEST_TMPDIR" && quint run --backend=rust --max-samples=1 --max-steps=2 --verbosity=1 "$model" 2>&1) ||
      fail "quint run on the Rust backend failed with QUINT_HOME holding rust-evaluator-v$evaluator, the evaluator its row pins: $out"
    case $out in *"Fetching Rust evaluator"*) fail "Quint tried to fetch an evaluator, QUINT_HOME holding rust-evaluator-v$evaluator, the one its row pins: $out" ;; esac
    echo "tools.test.sh $tool: quint run on the Rust backend with rust-evaluator-v$evaluator passed: $out"
    ;;
  shellcheck) declared shellcheck >/dev/null && prints "$release" shellcheck --version ;;
  squawk) declared squawk >/dev/null && prints "$release" squawk --version ;;
  strace)
    declared strace >/dev/null
    out=$(strace -V 2>&1) || fail "strace -V failed: $out"
    [[ ${out%%$'\n'*} =~ ^strace\ --\ version\ [0-9]+\.[0-9]+ ]] || fail "strace -V printed '${out%%$'\n'*}', which names no strace release"
    echo "tools.test.sh $tool: strace -V printed: ${out%%$'\n'*}"
    # It traces: a child's write is in the trace, so ptrace works here (and, on amd64, the libunwind
    # strace was unpacked with loads), not only its version line.
    trace=$TEST_TMPDIR/strace.log
    strace -f -qq -e trace=write -o "$trace" sh -c 'echo tools-strace-control >/dev/null' || fail "strace -f of sh failed: $(cat "$trace" 2>/dev/null)"
    grep -q 'write(1, "tools-strace-control\\n"' "$trace" || fail "the trace holds no write of the child's line: $(cat "$trace")"
    echo "tools.test.sh $tool: strace -f traced the child's write: $(grep -m1 'tools-strace-control' "$trace")"
    ;;
  tmux)
    names LEGION_TEST_TMUX tmux
    out=$(tmux -V 2>&1) || fail "tmux -V failed: $out"
    [[ $out =~ ^tmux\ [0-9]+\.[0-9]+ ]] || fail "tmux -V printed '$out', which names no release"
    echo "tools.test.sh $tool: tmux -V printed: $out"
    # A socket path holds at most 107 bytes, which $TEST_TMPDIR can pass: the server's goes under
    # the sandbox's own /tmp.
    sockets=$(mktemp -d /tmp/tool-tmux.XXXXXX)
    trap 'tmux -S "$sockets/s" kill-server 2>/dev/null; rm -rf -- "$sockets"' EXIT
    # The command as two words, which tmux runs itself rather than through the default shell: a
    # host's /bin/sh that does not exec its last command left the pane naming `sh` for good.
    tmux -u -S "$sockets/s" -f /dev/null new-session -d -s control sleep 30 || fail "tmux could not start a detached session"
    # The pane names the program once tmux has started it, so for a moment it may name none yet.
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
  weed)
    declared weed >/dev/null
    out=$(weed version 2>&1) || fail "weed version failed: $out"
    [[ $out =~ version\ [^\ ]+\ [0-9]+\.[0-9]+ ]] || fail "weed version printed '$out', which names no release"
    echo "tools.test.sh $tool: weed version printed: $out"
    ;;
  wget)
    declared wget >/dev/null
    out=$(wget --version 2>&1) || fail "wget --version failed: $out"
    [[ ${out%%$'\n'*} =~ ^GNU\ Wget\ [0-9]+\.[0-9]+ ]] || fail "wget --version printed '${out%%$'\n'*}', which names no GNU Wget release"
    echo "tools.test.sh $tool: wget --version printed: ${out%%$'\n'*}"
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
    # A file of this package the target does not declare: no runfile, so not in the tree either.
    [ ! -e "$runfiles/_main/bazel/tools/BUILD.bazel" ] || fail "bazel/tools/BUILD.bazel is a runfile, so its absence from the tree proves nothing"
    [ ! -e "$tree/bazel/tools/BUILD.bazel" ] || fail "the tree holds bazel/tools/BUILD.bazel, which the target does not declare"
    ran=$(bash "$runfiles/_main/bazel/sh/checkout.sh" -- pwd -P) || fail "bazel/sh/checkout.sh failed: $ran"
    [ "$ran" = "$(cd "$tree" && pwd -P)" ] || fail "bazel/sh/checkout.sh ran from $ran, not from the tree $tree"
    if [ "$tool" = source_tree ]; then
      [ ! -e "$tree/.git" ] || fail "the source_tree tree is a git repository"
    else
      [ "$(git -C "$tree" rev-list --count HEAD)" = 1 ] || fail "the tree's history is not one commit"
      # 946684800 is 2000-01-01T00:00:00Z, the date with-tools.sh fixes.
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
    declared go >/dev/null
    pinned=$(sed -n 's/^go //p' go.work)
    prints "go$pinned" go version
    [ "$(go env GOPROXY)" = "file://${LEGION_GO_PROXY:-}" ] || fail "go env GOPROXY is $(go env GOPROXY), not the declared tree file://${LEGION_GO_PROXY:-}"
    case $LEGION_GO_PROXY in "$runfiles"/*) ;; *) fail "LEGION_GO_PROXY is $LEGION_GO_PROXY, which is no runfile" ;; esac
    for variable in GOMODCACHE GOCACHE GOPATH; do
      value=$(go env "$variable")
      case $value in "$TEST_TMPDIR"/*) ;; *) fail "go env $variable is $value, outside this test's TEST_TMPDIR" ;; esac
    done
    [ "$(go env GOTOOLCHAIN)" = local ] || fail "go env GOTOOLCHAIN is $(go env GOTOOLCHAIN), not local"
    # Every module of the workspace, and of one module built alone, comes from the tree.
    go mod download || fail "go mod download of the workspace failed against the declared tree"
    (cd packages/envoy && GOWORK=off go mod download) || fail "go mod download of packages/envoy alone failed against the declared tree"
    # The release forced-order.sh builds a hooked copy of that no module links, downloaded as it
    # downloads it: from a directory with no go.mod, with no workspace.
    for release in v2.10.29; do
      (cd "$TEST_TMPDIR" && GOWORK=off go mod download "github.com/nats-io/nats-server/v2@$release") ||
        fail "nats-server $release did not download from the declared tree"
    done
    zips=$(find "$(go env GOMODCACHE)/cache/download" -name '*.zip' | wc -l)
    [ "$zips" -gt 0 ] || fail "go mod download left no module zip in $(go env GOMODCACHE): it read nothing"
    echo "tools.test.sh $tool: the workspace's modules downloaded from the declared tree: $zips zips"
    # A module the tree lacks: go asks the tree alone and fails, naming it.
    if out=$(go mod download example.com/declared-tree-lacks-this@v1.0.0 2>&1); then
      fail "a module the declared tree lacks downloaded: $out"
    fi
    case $out in
      *"$LEGION_GO_PROXY"*) echo "tools.test.sh $tool: a module the tree lacks is refused: $out" ;;
      *) fail "a module the tree lacks failed without naming the tree: $out" ;;
    esac
    ;;
  go_sdk)
    declared go >/dev/null
    pinned=$(sed -n 's/^go //p' go.work)
    prints "go$pinned" go version
    [ -z "${LEGION_GO_PROXY:-}" ] || fail "LEGION_GO_PROXY is $LEGION_GO_PROXY: go_sdk declares no module tree"
    [ "$(go env GOROOT)/bin/go" -ef "$(command -v go)" ] || fail "go env GOROOT is $(go env GOROOT), not the declared SDK of $(command -v go)"
    echo "tools.test.sh $tool: go env GOROOT is the declared SDK: $(go env GOROOT)"
    [ "$(go env GOTOOLCHAIN)" = local ] || fail "go env GOTOOLCHAIN is $(go env GOTOOLCHAIN), not local"
    newer=$TEST_TMPDIR/newer-go
    mkdir -p "$newer" && printf 'module example.com/newer\n\ngo 1.999\n' >"$newer/go.mod" && printf 'package newer\n' >"$newer/newer.go"
    if out=$(cd "$newer" && GOWORK=off go list ./... 2>&1); then
      fail "a module asking for go 1.999 listed with go$pinned: $out"
    fi
    case $out in
      *"GOTOOLCHAIN=local"*) echo "tools.test.sh $tool: a module asking for a newer Go is refused: $out" ;;
      *) fail "a module asking for go 1.999 failed without naming GOTOOLCHAIN=local: $out" ;;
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
