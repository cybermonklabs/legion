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
# - a variable the tool sets names that same runfile (LEGION_TEST_OMP for omp);
# - for go: go is the release go.work's go line names, its modules come from the declared tree
#   (GOPROXY=file://...), every module of the workspace and the nats-server releases
#   forced-order.sh hooks download from that tree, and a module the tree lacks fails to
#   download, so no network source stands behind it; its caches are this test's own;
# - for nats_servers: each TESTNATS_SERVER_<version> is a runfile that prints that version;
# - for quint: QUINT_HOME holds the evaluator its second row file pins, and a simulation on the
#   Rust backend runs on it;
# - for tlc: JAVA_HOME and APALACHE_HOME are runfile directories, the JRE prints the release its row
#   file names and Apalache the one its second row file names, both on that JRE, and TLC from
#   Apalache's jar checks a two-state specification to its end.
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
# or a space: jj prints 0.46.0-sami.20261209-063922-<commit>.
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
  jj) declared jj >/dev/null && prints --commit "$release" jj --version ;;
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
  tlc)
    [ "$#" -ge 3 ] || fail "no Apalache row file"
    read -r _ apalache _ <"$runfiles/$3" || fail "cannot read the Apalache row file $3"
    for variable in JAVA_HOME APALACHE_HOME; do
      value=${!variable:-}
      case $value in "$runfiles"/*) ;; *) fail "$variable is '$value', which is no runfile directory" ;; esac
    done
    prints "$release" "$JAVA_HOME/bin/java" -version
    # apalache-mc runs the java PATH finds, which quint-check.sh makes the declared JRE's.
    PATH="$JAVA_HOME/bin:$PATH" prints "$apalache" "$APALACHE_HOME/bin/apalache-mc" version
    spec=$TEST_TMPDIR/tlc
    mkdir -p "$spec/meta"
    printf -- '---- MODULE Control ----\nEXTENDS Naturals\nVARIABLE n\nInit == n = 0\nNext == n < 1 /\\ n'"'"' = n + 1\nSmall == n <= 1\n====\n' >"$spec/Control.tla"
    printf 'INIT Init\nNEXT Next\nINVARIANT Small\n' >"$spec/Control.cfg"
    out=$(cd "$spec" && "$JAVA_HOME/bin/java" -cp "$APALACHE_HOME/lib/apalache.jar" tlc2.TLC -deadlock -workers 1 -metadir "$spec/meta" Control 2>&1) ||
      fail "TLC from $APALACHE_HOME/lib/apalache.jar did not check a two-state specification: $out"
    case $out in *"2 distinct states found"*) ;; *) fail "TLC checked the two-state specification without counting its 2 distinct states: $out" ;; esac
    echo "tools.test.sh $tool: TLC from Apalache's jar checked the two-state specification: 2 distinct states"
    ;;
  shellcheck) declared shellcheck >/dev/null && prints "$release" shellcheck --version ;;
  squawk) declared squawk >/dev/null && prints "$release" squawk --version ;;
  nats_servers)
    for variable in TESTNATS_SERVER_2_10_29 TESTNATS_SERVER_2_15_1 TESTNATS_SERVER_2_15_3; do
      server=${!variable:-}
      case $server in "$runfiles"/*) ;; *) fail "$variable is '$server', which is no runfile" ;; esac
      wanted=${variable#TESTNATS_SERVER_}
      prints "v${wanted//_/.}" "$server" --version
    done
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
    # The releases forced-order.sh builds a hooked copy of, downloaded as it downloads them: from
    # a directory with no go.mod, with no workspace.
    for release in v2.15.3 v2.10.29; do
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
  *) fail "no control for this tool" ;;
esac
echo "tools.test.sh $tool: passed"
