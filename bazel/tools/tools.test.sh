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
# - for pyyaml: PYTHONPATH names a runfile directory, and python3 imports yaml from it, at the
#   release its row file names, whether or not the host holds a yaml of its own;
# - for go: go is the release go.work's go line names, its modules come from the declared tree
#   (GOPROXY=file://...), every module of the workspace and the nats-server releases
#   forced-order.sh hooks download from that tree, and a module the tree lacks fails to
#   download, so no network source stands behind it; its caches are this test's own;
# - for git, curl, openssl, flock, ssh_keygen and ssh: each is the pinned Alpine release, run by the
#   repository's musl loader, and does the work the repository's tests ask of it: git initializes
#   a repository from its own templates, commits, applies a patch, lists tracked and untracked
#   files, reads a commit's parent and diffs two commits, starts its own helper programs from its
#   declared exec path (git-remote-https, which loads libcurl and OpenSSL), and reads no system
#   configuration; curl reads a file URL and reaches TLS; openssl writes random bytes, a SHA-256
#   and an RSA key; flock takes, refuses and releases an exclusive lock; ssh-keygen writes an
#   ed25519 key and reads its public half back; ssh names its release and the pinned OpenSSL it
#   loads, and runs its transport against a ProxyCommand peer that sends a banner and a bad packet;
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
# - for prepush_strace: LEGION_PREPUSH_STRACE is a runfile that prints the version its source.json
#   (the second argument) pins, and that records the execve of a trivial run with the push rig's
#   own flags (prepush_rig_test.go's prepushRecorderArgs);
# - for tmux: `tmux -V` names a release, and a server it starts holds a detached session whose pane
#   runs the command it was given;
# - for cc: CC and CXX name the runfile zig-cc.sh and LEGION_ZIG the runfile Zig, cgo is on, CC is
#   the pinned clang for this CPU's glibc 2.28, and with a host gcc, cc and clang that fail planted
#   first on PATH, CC compiles, links and runs a threaded C program, searches no header directory
#   but Zig's lib/ and links no host file.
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

# quint_simulates <evaluator row file>: quint is the declared runfile and prints the release its row
# names, QUINT_HOME is a runfile directory holding the evaluator the row file pins, and a simulation
# on the Rust backend runs that evaluator; Quint would fetch one it cannot find.
quint_simulates() {
  local evaluator model out
  declared quint >/dev/null
  prints "$release" quint --version
  read -r _ evaluator _ <"$runfiles/$1" || fail "cannot read the evaluator row file $1"
  [ -n "${QUINT_HOME:-}" ] || fail "QUINT_HOME is unset"
  case $QUINT_HOME in "$runfiles"/*) ;; *) fail "QUINT_HOME is $QUINT_HOME, which is no runfile directory" ;; esac
  [ -x "$QUINT_HOME/rust-evaluator-v$evaluator/quint_evaluator" ] || fail "QUINT_HOME holds no executable rust-evaluator-v$evaluator/quint_evaluator"
  model=$TEST_TMPDIR/control.qnt
  printf 'module control {\n  var n: int\n  action init = n'"'"' = 0\n  action step = n'"'"' = n + 1\n}\n' > "$model"
  out=$(cd "$TEST_TMPDIR" && quint run --backend=rust --max-samples=1 --max-steps=2 --verbosity=1 "$model" 2>&1) ||
    fail "quint run on the Rust backend failed with QUINT_HOME holding rust-evaluator-v$evaluator, the evaluator its row pins: $out"
  case $out in *"Fetching Rust evaluator"*) fail "Quint tried to fetch an evaluator, QUINT_HOME holding rust-evaluator-v$evaluator, the one its row pins: $out" ;; esac
  echo "tools.test.sh $tool: quint run on the Rust backend with rust-evaluator-v$evaluator passed: $out"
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
    [ "$#" -ge 3 ] || fail "no evaluator row file"
    quint_simulates "$3"
    ;;
  shellcheck) declared shellcheck >/dev/null && prints "$release" shellcheck --version ;;
  squawk) declared squawk >/dev/null && prints "$release" squawk --version ;;
  tmux)
    names LEGION_TEST_TMUX tmux
    out=$(tmux -V 2>&1) || fail "tmux -V failed: $out"
    [[ $out =~ ^tmux\ [0-9]+\.[0-9]+ ]] || fail "tmux -V printed '$out', which names no release"
    echo "tools.test.sh $tool: tmux -V printed: $out"
    # A socket path holds at most 107 bytes, which $TEST_TMPDIR can pass: the server's goes under
    # the sandbox's own /tmp.
    sockets=$(mktemp -d /tmp/tool-tmux.XXXXXX)
    trap 'tmux -S "$sockets/s" kill-server 2>/dev/null; rm -rf -- "$sockets"' EXIT
    tmux -u -S "$sockets/s" -f /dev/null new-session -d -s control 'sleep 30' || fail "tmux could not start a detached session"
    # The pane's shell execs the command, so for a moment the pane may still name the shell.
    for _ in $(seq 50); do
      panes=$(tmux -S "$sockets/s" list-panes -a -F '#{session_name} #{pane_current_command}') || fail "tmux list-panes failed"
      [ "$panes" = "control sleep" ] && break
      sleep 0.1
    done
    [ "$panes" = "control sleep" ] || fail "the server's panes are '$panes', not the one session running sleep"
    echo "tools.test.sh $tool: a detached session runs its command: $panes"
    ;;
  cc)
    for variable in CC CXX LEGION_ZIG; do
      case ${!variable:-} in "$runfiles"/*) ;; *) fail "$variable is '${!variable:-}', which is no runfile" ;; esac
    done
    [ "${CC##*/}" = zig-cc.sh ] || fail "CC is $CC, not the runfile zig-cc.sh"
    [ "$CXX" = "$CC" ] || fail "CXX is $CXX, not CC's $CC"
    [ "${CGO_ENABLED:-}" = 1 ] || fail "CGO_ENABLED is '${CGO_ENABLED:-}', not 1"
    out=$("$LEGION_ZIG" version 2>&1) || fail "zig version failed: $out"
    [[ $out =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "zig version printed '$out', which names no release"
    echo "tools.test.sh $tool: zig version printed: $out"
    prints 22.1.8 "$CC" --version
    target=$("$CC" --version | sed -n 's/^Target: //p')
    case $target in "$(uname -m)"-unknown-linux*-gnu2.28*) ;; *) fail "CC targets '$target', not this CPU's glibc 2.28" ;; esac
    host=$TEST_TMPDIR/host-bin
    mkdir -p "$host"
    for name in gcc cc clang; do
      printf '#!/bin/sh\necho "%s $*" >>%q\nexit 1\n' "$name" "$TEST_TMPDIR/host-compiler-calls" >"$host/$name"
      chmod +x "$host/$name"
    done
    printf '#include <pthread.h>\n#include <stdio.h>\nint main(void) { printf("%%d\\n", pthread_self() != 0); return 0; }\n' >"$TEST_TMPDIR/probe.c"
    out=$(PATH="$host:$PATH" "$CC" -v "$TEST_TMPDIR/probe.c" -o "$TEST_TMPDIR/probe" 2>&1) || fail "CC could not compile and link a threaded C program: $out"
    [ ! -e "$TEST_TMPDIR/host-compiler-calls" ] || fail "a host C compiler ran: $(cat "$TEST_TMPDIR/host-compiler-calls")"
    ran=$("$TEST_TMPDIR/probe") || fail "the program CC built failed to run"
    [ "$ran" = 1 ] || fail "the program CC built printed '$ran', not 1"
    lib=$(dirname "$(readlink -f "$LEGION_ZIG")")/lib
    listing=$("$CC" -E -v -x c /dev/null -o /dev/null 2>&1) || fail "CC -E -v failed: $listing"
    searched=$(sed -n '/^#include <...> search starts here:$/,/^End of search list\.$/p' <<<"$listing" | sed '1d;$d')
    [ -n "$searched" ] || fail "CC -E -v listed no header directory: the check would see nothing"
    while read -r directory; do
      case $directory in "$lib"/*) ;; *) fail "CC searches $directory for headers, outside Zig's $lib" ;; esac
    done <<<"$searched"
    linked=$(printf '%s\n' "$out" | grep -E '^(ld\.lld|"?[^ ]*ld\.lld"?) ' || true)
    [ -n "$linked" ] || fail "CC -v printed no linker command: the check would see nothing: $out"
    read -ra words <<<"$linked"
    for i in "${!words[@]}"; do
      case ${words[i]} in
        /usr/* | /lib/* | /lib64/* | -L/usr* | -L/lib*)
          [ "${words[i - 1]}" = --dynamic-linker ] || fail "the link reads the host file ${words[i]}: $linked"
          ;;
      esac
    done
    echo "tools.test.sh $tool: CC built and ran a threaded C program from Zig's headers ($(wc -l <<<"$searched") directories) and stubs, with no host compiler"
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
  git)
    found=$(declared git)
    prints 2.49.1 git --version
    exec_path=$(git --exec-path)
    case $exec_path in *alpine_tools_linux_*/exec) ;; *) fail "git --exec-path is $exec_path, not the declared repository's exec" ;; esac
    [ -x "$exec_path/git-remote-https" ] || fail "the declared exec path $exec_path holds no git-remote-https"
    system=$(git config --list --show-scope | awk '$1 == "system"')
    [ -z "$system" ] || fail "git read a system configuration: $system"
    repo=$TEST_TMPDIR/repo
    git init -q -b main "$repo"
    [ -f "$repo/.git/hooks/pre-commit.sample" ] || fail "git init did not copy the pinned templates (no hooks/pre-commit.sample)"
    export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
    printf 'before\n' > "$repo/file"
    git -C "$repo" add file
    git -C "$repo" commit -q -m before
    base=$(git -C "$repo" rev-parse HEAD)
    printf '%s\n' '--- a/file' '+++ b/file' '@@ -1 +1 @@' '-before' '+after' > "$TEST_TMPDIR/change.patch"
    git -C "$repo" apply --check "$TEST_TMPDIR/change.patch"
    git -C "$repo" apply "$TEST_TMPDIR/change.patch"
    [ "$(<"$repo/file")" = after ] || fail "git apply did not change the file"
    printf 'new\n' > "$repo/untracked"
    [ "$(git -C "$repo" ls-files --cached --others --exclude-standard | LC_ALL=C sort | tr '\n' ' ')" = "file untracked " ] ||
      fail "git ls-files --cached --others did not list the tracked and the untracked file"
    git -C "$repo" commit -q -am after
    [ "$(git -C "$repo" rev-parse --verify 'HEAD^1^{commit}')" = "$base" ] || fail "git rev-parse did not read HEAD's first parent"
    [ "$(git -C "$repo" diff --name-only --no-renames "$base" HEAD -- file)" = file ] || fail "git diff did not name the changed file"
    [ "$(git -C "$repo" ls-tree --name-only HEAD -- file)" = file ] || fail "git ls-tree did not name the file"
    # A helper Git starts from its exec path: git-remote-https, with libcurl and OpenSSL. Nothing
    # listens on port 1, so it reaches curl's connect and fails there, not at its loader.
    if out=$(git ls-remote https://127.0.0.1:1/none.git 2>&1); then fail "git ls-remote reached a server on port 1: $out"; fi
    case $out in
      *"Failed to connect"* | *"Could not connect"* | *"Couldn't connect"*) echo "tools.test.sh git: git-remote-https ran and failed to connect: $out" ;;
      *) fail "git-remote-https did not reach its connect: $out" ;;
    esac
    echo "tools.test.sh git: $found ran init, commit, apply, ls-files, rev-parse, diff and ls-tree"
    ;;
  curl)
    found=$(declared curl)
    prints 8.14.1 curl --version
    printf 'declared curl\n' > "$TEST_TMPDIR/curl-source"
    [ "$(curl -fsS "file://$TEST_TMPDIR/curl-source")" = "declared curl" ] ||
      fail "curl did not read the file URL"
    # TLS: nothing listens on port 1, so curl fails to connect (exit 7), past its library load.
    status=0
    curl -fsS --max-time 10 https://127.0.0.1:1/ 2>/dev/null || status=$?
    [ "$status" = 7 ] || fail "curl https://127.0.0.1:1/ exited $status, not 7 (failed to connect)"
    echo "tools.test.sh curl: $found read a file URL and reached a TLS connect"
    ;;
  openssl)
    found=$(declared openssl)
    prints 3.5.10 openssl version
    random=$(openssl rand -hex 16)
    [[ $random =~ ^[0-9a-f]{32}$ ]] || fail "openssl rand did not return 16 bytes of hex"
    digest=$(printf 'abc' | openssl dgst -sha256 -r)
    [ "${digest%% *}" = ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad ] || fail "openssl dgst -sha256 of abc gave $digest"
    key=$(openssl genrsa 2048 2>/dev/null) || fail "openssl genrsa 2048 failed"
    [[ $key == "-----BEGIN PRIVATE KEY-----"* ]] || fail "openssl genrsa did not write a private key"
    printf '%s\n' "$key" | openssl rsa -check -noout >/dev/null 2>&1 || fail "the key openssl genrsa wrote does not check"
    echo "tools.test.sh openssl: $found wrote random bytes, a SHA-256 and an RSA key"
    ;;
  flock)
    found=$(declared flock)
    prints 2.41.6 flock --version
    exec 9>"$TEST_TMPDIR/lock"
    flock -n 9 || fail "flock could not take an unlocked file"
    if flock -n "$TEST_TMPDIR/lock" true; then fail "flock took an already held lock"; fi
    flock -u 9
    flock -n "$TEST_TMPDIR/lock" true || fail "flock could not take a released lock"
    echo "tools.test.sh flock: $found took, refused and released a lock"
    ;;
  ssh_keygen)
    found=$(declared ssh-keygen)
    # The key release-push.test.sh writes, then its public half read back from the private one.
    ssh-keygen -q -t ed25519 -N '' -C tools-test -f "$TEST_TMPDIR/deploy" || fail "ssh-keygen could not write an ed25519 key"
    [[ $(<"$TEST_TMPDIR/deploy.pub") == "ssh-ed25519 "*" tools-test" ]] || fail "ssh-keygen wrote no ed25519 public key: $(<"$TEST_TMPDIR/deploy.pub")"
    read -r kind key _ <"$TEST_TMPDIR/deploy.pub"
    # -y prints the type and key, and the comment the private key carries.
    derived=$(ssh-keygen -y -f "$TEST_TMPDIR/deploy") || fail "ssh-keygen -y could not read the private key"
    read -r derived_kind derived_key _ <<<"$derived"
    [ "$derived_kind $derived_key" = "$kind $key" ] || fail "ssh-keygen -y read back '$derived', not the public key $kind $key"
    echo "tools.test.sh ssh_keygen: $found wrote an ed25519 key and read its public half back"
    ;;
  ssh)
    found=$(declared ssh)
    # -V names OpenSSH's release (Alpine's 10.0_p1-r12 carries the 10.0p2 fix release) and the
    # OpenSSL release it loaded: the pinned libcrypto3.
    prints 10.0p2 ssh -V
    prints 3.5.10 ssh -V
    # The connection release-push.sh's push-tag makes, with no network: a ProxyCommand peer that
    # sends an SSH banner, then a packet whose length field is impossible, and keeps reading until
    # ssh hangs up. ssh reads the banner, starts its key exchange and gives up on the packet, so it
    # ran its transport against the peer it was given.
    peer=$TEST_TMPDIR/ssh-peer
    printf '%s\n' '#!/bin/sh' "printf 'SSH-2.0-control\\r\\n\\377\\377\\377\\377\\377\\377\\377\\377'" 'exec cat >/dev/null' >"$peer"
    chmod +x "$peer"
    set +e
    out=$(ssh -F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=yes \
      -o UserKnownHostsFile=/dev/null -o GlobalKnownHostsFile=/dev/null \
      -o "ProxyCommand=$peer" control.invalid true 2>&1)
    rc=$?
    set -e
    [ "$rc" = 255 ] || fail "ssh through a peer that sends a bad packet exited $rc, not 255: $out"
    [[ $out == *"UNKNOWN port 65535"* ]] || fail "ssh through its ProxyCommand peer printed '$out', which names no connection to that peer"
    [[ $out != *"Broken pipe"* ]] || fail "the ProxyCommand peer hung up before ssh read its packet: $out"
    echo "tools.test.sh ssh: $found loaded OpenSSL 3.5.10 and gave up on its peer's bad packet: $out"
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
    for variable in GOMODCACHE GOCACHE GOPATH; do
      value=$(go env "$variable")
      case $value in "$TEST_TMPDIR"/*) ;; *) fail "go env $variable is $value, outside this test's TEST_TMPDIR" ;; esac
    done
    [ "$(go env GOTOOLCHAIN)" = local ] || fail "go env GOTOOLCHAIN is $(go env GOTOOLCHAIN), not local"
    # Every module of the workspace, and of one module built alone, comes from the tree.
    go mod download || fail "go mod download of the workspace failed against the declared tree"
    (cd packages/envoy && GOWORK=off go mod download) || fail "go mod download of packages/envoy alone failed against the declared tree"
    # The release forced-order.sh builds a hooked copy of that no module links.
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
