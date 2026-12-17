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
# - for pyyaml: PYTHONPATH names a runfile directory, and python3 imports yaml from it, at the
#   release its row file names, whether or not the host holds a yaml of its own;
# - for go: go is the release go.work's go line names, its modules come from the declared tree
#   (GOPROXY=file://...), every module of the workspace and the nats-server releases
#   forced-order.sh hooks download from that tree, and a module the tree lacks fails to
#   download, so no network source stands behind it; its caches are this test's own, the module
#   cache empty before its downloads, and /tmp/legion-go-modcache wherever LEGION_TEST_SANDBOX
#   is set, as CI sets it; harness.sh's copy of the main runfiles holds no entry of the shared
#   build cache; the C compiler the cache is keyed on is this test's (bazel/go/cc-id.sh); and its
#   GOCACHE, seeded from that cache, serves net/http (and pgxpool, where the module cache is that
#   path) with no compile, while the same build with other flags compiles;
# - for gofmt: gofmt is the declared runfile, lists a file it would change and leaves a formatted
#   one unlisted;
# - for nats_servers: each TESTNATS_SERVER_<version> is a runfile that prints that version;
# - for clustered_hub: each CLUSTERED_HUB_<program> is a runfile; helm, nats-server and the
#   exporter print the releases their row files (the second to fourth arguments) pin, and the
#   reloader, which nack publishes no binary of, the release its go.mod (the fifth) pins;
# - for model_tools: QUINT, QUINT_HOME, JAVA_HOME and the row variables name runfiles; Quint and
#   Java print the releases their rows pin, and QUINT_HOME holds the evaluator and Apalache's jar at
#   the versions their rows pin, where Quint and the models command look for them;
# - for quint: QUINT_HOME holds the evaluator its second row file pins, and a simulation on the
#   Rust backend runs on it;
# - for go_licenses: GO_LICENSES is a runfile that runs, and its build information names the
#   release of github.com/google/go-licenses/v2 its go.mod (the second argument) pins, since
#   go-licenses prints no version;
# - for golangci_lint: golangci-lint is the declared runfile, and `version --short` prints the
#   release its go.mod (the second argument) pins;
# - for shfmt: shfmt is the declared runfile, SOURCE_SCAN_SHFMT names it, and `--version` prints
#   the release of mvdan.cc/sh/v3 its go.mod (the second argument) pins;
# - for prepush_strace: LEGION_PREPUSH_STRACE is a runfile that prints the version its source.json
#   (the second argument) pins, and that records the execve of a trivial run with the push rig's
#   own flags (prepush_rig_test.go's prepushRecorderArgs).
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

# The row file a tool's control takes second; a tool built from its module takes its go.mod there,
# and the push recorder its source.json.
version=
if [ "$#" -ge 2 ] && [[ $2 != */go.mod && $2 != */source.json ]]; then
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
    # The import as the tree checks make it, with the host's site directories still on sys.path
    # after PYTHONPATH: yaml must come from the declared directory, not from a python3-yaml there.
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
  uv)
    names LEGION_TEST_UV uv
    prints "$release" uv --version
    ;;
  nats_servers)
    for variable in TESTNATS_SERVER_2_10_29 TESTNATS_SERVER_2_15_1 TESTNATS_SERVER_2_15_3; do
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
  clustered_hub)
    [ "$#" -ge 5 ] || fail "want the helm, nats-server and exporter row files and the reloader's go.mod"
    for variable in CLUSTERED_HUB_HELM CLUSTERED_HUB_NATS_SERVER CLUSTERED_HUB_EXPORTER CLUSTERED_HUB_RELOADER; do
      case ${!variable:-} in "$runfiles"/*) ;; *) fail "$variable is '${!variable:-}', which is no runfile" ;; esac
    done
    read -r _ nats_server _ <"$runfiles/$3" || fail "cannot read the row file $3"
    read -r _ exporter _ <"$runfiles/$4" || fail "cannot read the row file $4"
    reloader=$(sed -n 's|^[[:space:]]*github\.com/nats-io/nack v\([^[:space:]]*\).*|\1|p' "$runfiles/$5")
    [ -n "$reloader" ] || fail "$5 pins no github.com/nats-io/nack"
    prints "v$release" "$CLUSTERED_HUB_HELM" version --short
    prints "v$nats_server" "$CLUSTERED_HUB_NATS_SERVER" --version
    prints "$exporter" "$CLUSTERED_HUB_EXPORTER" -version
    prints "$reloader" "$CLUSTERED_HUB_RELOADER" -version
    ;;
  model_tools)
    [ "$#" -ge 5 ] || fail "want the quint, evaluator, Apalache and Temurin row files"
    for variable in QUINT QUINT_HOME JAVA_HOME QUINT_ROW QUINT_EVALUATOR_ROW APALACHE_ROW; do
      case ${!variable:-} in "$runfiles"/*) ;; *) fail "$variable is '${!variable:-}', which is no runfile" ;; esac
    done
    names QUINT quint
    read -r _ evaluator _ <"$runfiles/$3" || fail "cannot read the evaluator row file $3"
    read -r _ apalache _ <"$runfiles/$4" || fail "cannot read the Apalache row file $4"
    read -r _ java _ <"$runfiles/$5" || fail "cannot read the Temurin row file $5"
    prints "$release" quint --version
    [ -x "$QUINT_HOME/rust-evaluator-v$evaluator/quint_evaluator" ] || fail "QUINT_HOME holds no executable rust-evaluator-v$evaluator/quint_evaluator"
    [ -f "$QUINT_HOME/apalache-dist-$apalache/apalache/lib/apalache.jar" ] || fail "QUINT_HOME holds no apalache-dist-$apalache/apalache/lib/apalache.jar"
    [ -x "$QUINT_HOME/apalache-dist-$apalache/apalache/bin/apalache-mc" ] || fail "QUINT_HOME holds no executable apalache-dist-$apalache/apalache/bin/apalache-mc"
    prints "$java" "$JAVA_HOME/bin/java" -version
    ;;
  go)
    declared go >/dev/null
    pinned=$(sed -n 's/^go //p' go.work)
    prints "go$pinned" go version
    [ "$(go env GOPROXY)" = "file://${LEGION_GO_PROXY:-}" ] || fail "go env GOPROXY is $(go env GOPROXY), not the declared tree file://${LEGION_GO_PROXY:-}"
    case $LEGION_GO_PROXY in "$runfiles"/*) ;; *) fail "LEGION_GO_PROXY is $LEGION_GO_PROXY, which is no runfile" ;; esac
    for variable in GOCACHE GOPATH; do
      value=$(go env "$variable")
      case $value in "$TEST_TMPDIR"/*) ;; *) fail "go env $variable is $value, outside this test's TEST_TMPDIR" ;; esac
    done
    # The module cache is /tmp/legion-go-modcache, the one the shared build cache was built with,
    # where this test's /tmp is its own, else under TEST_TMPDIR (with-tools.sh); either way it
    # holds nothing before this test's own downloads.
    modcache=$(go env GOMODCACHE)
    case $modcache in
      /tmp/legion-go-modcache | "$TEST_TMPDIR"/*) ;;
      *) fail "go env GOMODCACHE is $modcache, neither /tmp/legion-go-modcache nor under this test's TEST_TMPDIR" ;;
    esac
    held=$(ls -A "$modcache")
    [ -z "$held" ] || fail "the module cache $modcache held files before this test's downloads, so they may not come from the declared tree: $held"
    echo "tools.test.sh $tool: the module cache is $modcache, empty before this test's downloads"
    # CI sets LEGION_TEST_SANDBOX for every test (.github/actions/setup-bazel/sandbox-rc.sh), whose
    # linux-sandbox gives it a /tmp of its own. There the module cache must be the shared cache's,
    # whatever with-tools.sh's detection chose, or every module package loses its hit.
    sandboxed=${LEGION_TEST_SANDBOX:-}
    if [ -n "$sandboxed" ] && [ "$modcache" != /tmp/legion-go-modcache ]; then
      fail "LEGION_TEST_SANDBOX is $sandboxed, and the module cache is $modcache, not /tmp/legion-go-modcache: with-tools.sh did not see this test's /tmp as its own, so the shared build cache serves no module package"
    fi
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
    zips=$(find "$modcache/cache/download" -name '*.zip' | wc -l)
    [ "$zips" -gt 0 ] || fail "go mod download left no module zip in $modcache: it read nothing"
    echo "tools.test.sh $tool: the workspace's modules downloaded from the declared tree: $zips zips"
    # A module the tree lacks: go asks the tree alone and fails, naming it.
    if out=$(go mod download example.com/declared-tree-lacks-this@v1.0.0 2>&1); then
      fail "a module the declared tree lacks downloaded: $out"
    fi
    case $out in
      *"$LEGION_GO_PROXY"*) echo "tools.test.sh $tool: a module the tree lacks is refused: $out" ;;
      *) fail "a module the tree lacks failed without naming the tree: $out" ;;
    esac
    case $LEGION_GO_CACHE in "$runfiles"/*) ;; *) fail "LEGION_GO_CACHE is $LEGION_GO_CACHE, which is no runfile" ;; esac
    # The shared build cache is outside the main repository's runfiles, so bazel/sh/harness.sh's copy
    # of them, this test's working directory, holds none of its entries.
    entry=$(find -L "$LEGION_GO_CACHE" -name '*-d' -print -quit)
    [ -n "$entry" ] || fail "the shared build cache $LEGION_GO_CACHE holds no entry"
    copied=$(find . -name "${entry##*/}" -print -quit)
    [ -z "$copied" ] || fail "harness.sh copied the shared build cache into its tree: $copied"
    echo "tools.test.sh $tool: harness.sh's tree holds no entry of the shared build cache"
    # The cache is keyed on the C compiler it was built with, the one go keys each cgo package by:
    # the identity bazel/go/cc-id.sh prints (LEGION_GO_CC_ID_SCRIPT), which @go_build_cache wrote
    # into LEGION_GO_CC_ID.
    keyed=$(cat "$LEGION_GO_CC_ID")
    here=$(bash "$LEGION_GO_CC_ID_SCRIPT") || fail "cc-id.sh failed here: $here"
    [ -n "$keyed" ] && [ "$keyed" = "$here" ] ||
      fail "the shared build cache was keyed on the C compiler '$keyed' ($LEGION_GO_CC_ID), and this test's is '$here': its cgo packages compile here again"
    echo "tools.test.sh $tool: the shared build cache is keyed on this test's C compiler: ${here%%$'\n'*}"
    # The shared build cache serves the standard library, and, where the module cache is the one it
    # was built with, always so under LEGION_TEST_SANDBOX, a package of another module the
    # workspace imports: go -x prints each compile it runs, and runs none. The same build with other
    # compiler flags, which the cache holds no entry for, compiles: the check sees a compile.
    served=net/http
    if [ -n "$sandboxed" ] || [ "$modcache" = /tmp/legion-go-modcache ]; then
      served="$served github.com/jackc/pgx/v5/pgxpool"
    fi
    for package in $served; do
      out=$(go build -x "$package" 2>&1) || fail "go build $package failed: $out"
      compiles=$(grep -c '/compile ' <<<"$out" || true)
      [ "$compiles" -eq 0 ] || fail "go build $package compiled $compiles packages, which the shared build cache holds; a C compiler, SDK or module that differs from the cache's would cause it: $out"
    done
    out=$(go build -x -gcflags=-N net/http 2>&1) || fail "go build -gcflags=-N net/http failed: $out"
    grep -q '/compile ' <<<"$out" || fail "go build -gcflags=-N net/http compiled nothing, so the check above cannot see a compile: $out"
    echo "tools.test.sh $tool: the shared build cache serves $served, and a build with other flags compiles"
    ;;
  gofmt)
    declared gofmt >/dev/null
    printf 'package p\nfunc f(){return}\n' >"$TEST_TMPDIR/unformatted.go"
    printf 'package p\n\nfunc f() { return }\n' >"$TEST_TMPDIR/formatted.go"
    listed=$(cd "$TEST_TMPDIR" && gofmt -l unformatted.go formatted.go) || fail "gofmt -l failed: $listed"
    [ "$listed" = unformatted.go ] || fail "gofmt -l listed '$listed', want unformatted.go alone"
    echo "tools.test.sh $tool: gofmt -l lists the unformatted file alone"
    ;;
  go_licenses)
    [ "$#" -ge 2 ] || fail "want the go.mod go-licenses is built from"
    case ${GO_LICENSES:-} in "$runfiles"/*) ;; *) fail "GO_LICENSES is '${GO_LICENSES:-}', which is no runfile" ;; esac
    pinned=$(sed -n 's|^[[:space:]]*github\.com/google/go-licenses/v2 \(v[^[:space:]]*\).*|\1|p' "$runfiles/$2")
    [ -n "$pinned" ] || fail "$2 pins no github.com/google/go-licenses/v2"
    # The build information `go version -m` reads: a line `mod <module> <version> [<sum>]` for the
    # module the binary's main package is in, or `dep <module> <version> <sum>` for one it links,
    # as scripts/go-third-party-notices.sh reads it. go-licenses has no version command.
    line=$(printf '(mod|dep)\tgithub\\.com/google/go-licenses/v2\t%s(\t|$)' "${pinned//./\\.}")
    grep -aqE "$line" "$GO_LICENSES" ||
      fail "$GO_LICENSES links no github.com/google/go-licenses/v2 $pinned, the release $2 pins"
    # `help`, not --help: main's flag.Parse takes --help and prints klog's flags alone.
    out=$("$GO_LICENSES" help 2>&1) || fail "$GO_LICENSES help exited $?: $out"
    case $out in
      *report*) echo "tools.test.sh $tool: go-licenses $pinned runs: $out" ;;
      *) fail "$GO_LICENSES help names no report command: $out" ;;
    esac
    ;;
  golangci_lint)
    [ "$#" -ge 2 ] || fail "want the go.mod golangci-lint is built from"
    declared golangci-lint >/dev/null
    pinned=$(sed -n 's|^[[:space:]]*github\.com/golangci/golangci-lint/v2 v\([^[:space:]]*\).*|\1|p' "$runfiles/$2")
    [ -n "$pinned" ] || fail "$2 pins no github.com/golangci/golangci-lint/v2"
    prints "$pinned" golangci-lint version --short
    ;;
  shfmt)
    [ "$#" -ge 2 ] || fail "want the go.mod shfmt is built from"
    names SOURCE_SCAN_SHFMT shfmt
    pinned=$(sed -n 's|^[[:space:]]*mvdan\.cc/sh/v3 \(v[^[:space:]]*\).*|\1|p' "$runfiles/$2")
    [ -n "$pinned" ] || fail "$2 pins no mvdan.cc/sh/v3"
    prints "$pinned" shfmt --version
    ;;
  prepush_strace)
    [ "$#" -ge 2 ] || fail "want the source.json the recorder is built from"
    recorder=${LEGION_PREPUSH_STRACE:-}
    case $recorder in "$runfiles"/*) ;; *) fail "LEGION_PREPUSH_STRACE is '$recorder', which is no runfile" ;; esac
    pinned=$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$runfiles/$2")
    [ -n "$pinned" ] || fail "$2 pins no version"
    prints "$pinned" "$recorder" -V
    # The rig's flags over sh running true: the trace holds the execve of /bin/true, which sh makes
    # after the recorder starts it, so the recorder follows a child as a push's checks need.
    trace=$TEST_TMPDIR/control.trace
    out=$("$recorder" -f -qq -v -e trace=execve -e signal=none -s 65535 -o "$trace" /bin/sh -c '/bin/true; exit 0' 2>&1) ||
      fail "the recorder could not trace /bin/sh -c '/bin/true; exit 0': $out"
    grep -q '^[0-9]\+ \+execve("/bin/true", \["/bin/true"\]' "$trace" ||
      fail "the trace holds no execve of /bin/true by sh's child: $(cat "$trace")"
    echo "tools.test.sh $tool: the recorder traced sh's child: $(grep -c execve "$trace") execve lines"
    ;;
  *) fail "no control for this tool" ;;
esac
echo "tools.test.sh $tool: passed"
