#!/usr/bin/env bash
# The runner of the Bun test targets (bazel/bun/defs.bzl): runs a command in a copy of the files
# the target declares, so a file it does not declare is not there and the read fails.
#
# A copy and not the runfiles tree: Bun resolves a module to its real path, and a runfiles entry
# is a link into the source tree, so in the runfiles tree every import reads the checkout and the
# sandbox holds nothing. The copy's real paths stay in $TEST_TMPDIR/ws.
#
# Usage (the macros write it):
#   runner.sh <bun> <@bun_deps package.json, or -> <directory> [option...] -- <command...>
# The first two are runfiles paths; `-` runs with no install (no node_modules). The directory is
# the one, from the root, the command runs in. A command whose first word is `bun` runs the
# pinned Bun. Options:
#   --junit               append Bun's JUnit reporter, writing Bazel's $XML_OUTPUT_FILE, to the
#                         command (one `bun test`, or a `bun run` of a script that is one `bun
#                         test`: Bun gives the flags to the script's last command), as
#                         .github/scripts/bun_test_run.py appends it in CI's steps today
#   --check PATH          once the command has passed, run PATH (a runfiles path, as the Bun's)
#                         over that report, `PATH $XML_OUTPUT_FILE`, from the command's directory
#                         with the command's environment; the test fails with the check's status
#                         when the check fails, and the check never runs after a failed command.
#                         Takes --junit
#   --tmpdir-left-empty   fail when the command leaves anything in its own $TMPDIR
#   --output-file PATH    keep this file, relative to the command's directory, in Bazel's
#                         $TEST_UNDECLARED_OUTPUTS_DIR after the command, pass or fail; repeatable
#   --checkout            run in the checkout itself, with no copy and no install: for a target
#                         tagged no-sandbox that reads git's index of the whole tree (its data is
#                         //:tree), which no copy holds; the checkout is where //:bazel_pins'
#                         .bazelversion runfile links to
#   --sources PATH        PATH (a runfiles path) lists the main repository's source files among the
#                         target's data (bazel/bun/defs.bzl's _source_files): the checkout's files
#                         the target declares, which the runner reads where it would otherwise ask
#                         the checkout, since no sandbox shows the checkout
#   --git-index           make the copy a git repository whose index holds each copied file that
#                         --sources lists, as a clean checkout's index holds each source file and
#                         no file a build writes: for tests that ask git which files the checkout
#                         tracks (`git ls-files`), where a copy is no repository. Takes --sources
#   --store-in-copy       put the install's store (node_modules/.bun) inside the copy, hard-linked
#                         where the filesystem allows it and copied where it does not, in place of
#                         the one link to it: for tests that hold what a build reads to paths
#                         inside the repository's root, which a store outside the copy is not
# $BUN_RUNNER_BEFORE, when set, is a bash script that runs from the copy's root before the
# command, with the same environment: a step a target's tests need first (a build in the copy).
# BUN_RUNNER_RUNFILE_ONLY_<name> names a declared rlocationpath consumed from TEST_SRCDIR,
# not the copy. Its _main path is omitted from the copy unless it is, or holds, a source file the
# target declares (--sources, which such a target takes), in which case the runner refuses the
# action.
set -euo pipefail

bun="$TEST_SRCDIR/$1"
deps_manifest=$2
directory=$3
shift 3
junit=false
check=
tmpdir_left_empty=false
checkout=false
git_index=false
sources=
store_in_copy=false
output_files=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case "$1" in
    --junit) junit=true ;;
    --check)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --check needs a runfiles path" >&2; exit 2; }
      shift
      check=$TEST_SRCDIR/$1
      ;;
    --tmpdir-left-empty) tmpdir_left_empty=true ;;
    --output-file)
      [ "$#" -gt 1 ] || { echo "runner.sh: --output-file needs a path" >&2; exit 2; }
      shift
      if [[ -z "$1" || "$1" = /* || "/$1/" = */../* ]]; then
        printf 'runner.sh: --output-file needs a relative file path with no .. component: %s\n' "$1" >&2
        exit 2
      fi
      output_files+=("$1")
      ;;
    --checkout) checkout=true ;;
    --sources)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --sources needs a runfiles path" >&2; exit 2; }
      shift
      sources=$TEST_SRCDIR/$1
      ;;
    --git-index) git_index=true ;;
    --store-in-copy) store_in_copy=true ;;
    *) echo "runner.sh: unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$#" -gt 1 ] || { echo "runner.sh: no command after --" >&2; exit 2; }
if [ -n "$check" ] && [ "$junit" != true ]; then
  echo "runner.sh: --check reads the run's JUnit report, so it takes --junit" >&2
  exit 2
fi
if [ "$git_index" = true ] && [ -z "$sources" ]; then
  echo "runner.sh: --git-index adds the files --sources lists, so it takes --sources" >&2
  exit 2
fi
shift

checkout_root() {
  # readlink -e fails on a missing runfile, where -f would answer the runfiles tree itself.
  local pins
  pins=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || { echo "runner.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  dirname "$pins"
}

if [ "$checkout" = true ]; then
  [ "$deps_manifest" = - ] || { echo "runner.sh: --checkout runs with the checkout's own node_modules, so with no install" >&2; exit 2; }
  ws=$(checkout_root)
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  # These declared executable runfiles are read through TEST_SRCDIR, not from the checkout.
  # Copying them into the synthetic Git tree makes every tree_key hash their large contents.
  # Refuse one that is, or holds, a source file the target declares, rather than conceal that
  # file from the copied tree.
  excludes=()
  runfile_only=()
  while IFS= read -r name; do runfile_only+=("$name"); done < <(compgen -A variable BUN_RUNNER_RUNFILE_ONLY_ || true)
  for name in "${runfile_only[@]}"; do
    value=${!name:-}
    case "$value" in
      _main/*)
        relative=${value#_main/}
        if [[ -z "$relative" || "/$relative/" = */../* || "/$relative/" = */./* ]]; then
          echo "runner.sh: invalid $name runfile path: $value" >&2
          exit 2
        fi
        [ -n "$sources" ] || { echo "runner.sh: $name names a runfile kept out of the copy, which takes --sources to check it is no source file" >&2; exit 2; }
        if awk -v path="$relative" '$0 == path || index($0, path "/") == 1 { found = 1; exit } END { exit !found }' "$sources"; then
          echo "runner.sh: $name collides with checkout path $relative" >&2
          exit 2
        fi
        excludes+=("--exclude=./$relative")
        ;;
    esac
  done
  if [ "${#excludes[@]}" = 0 ]; then
    cp -RL "$TEST_SRCDIR/_main/." "$ws/"
  else
    tar --dereference --no-wildcards "${excludes[@]}" -C "$TEST_SRCDIR/_main" -cf - . |
      tar -C "$ws" -xf -
  fi
fi

if [ "$git_index" = true ]; then
  git -C "$ws" init -q
  (cd "$ws" && while IFS= read -r path; do
    if [ -e "$path" ] || [ -L "$path" ]; then printf '%s\0' "$path"; fi
  done) < "$sources" |
    git -C "$ws" add -f --pathspec-from-file=- --pathspec-file-nul
fi

# node_modules of the install (bazel/bun/repositories.bzl), which the target's runfiles hold, each
# of its files and links (@bun_deps//:install). Its links are relative: those into the store
# (node_modules/.bun) reach the install through the one link below, and the links of workspace
# packages land on the copy, which holds a workspace's files only where the target declares them.
# The hermetic sandbox hard-links each declared file into the runfiles and makes each declared link
# again, so the runfiles hold the install's own tree. A runfiles tree of links (a target outside
# that sandbox) links each file, package.json among them, to the same file in the install's
# repository: there the runner reads the install where those links lead, one tree of files and
# relative links, so a program that resolves a module's real path (Bun, omp's extension loader)
# finds each module of the store at one path, and a store copied into the copy holds files.
if [ "$deps_manifest" != - ]; then
  deps=$(dirname "$TEST_SRCDIR/$deps_manifest")
  if [ -L "$deps/package.json" ]; then
    deps=$(dirname "$(readlink -f "$deps/package.json")")
  fi
  mkdir -p "$ws/node_modules"
  if [ "$store_in_copy" = true ]; then
    cp -al "$deps/node_modules/.bun" "$ws/node_modules/.bun" 2>/dev/null || {
      rm -rf "$ws/node_modules/.bun"
      cp -a "$deps/node_modules/.bun" "$ws/node_modules/.bun"
    }
  else
    ln -s "$deps/node_modules/.bun" "$ws/node_modules/.bun"
  fi
  for entry in "$deps"/node_modules/* "$deps"/node_modules/.[!.]*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    [ "$(basename "$entry")" = .bun ] && continue
    cp -a "$entry" "$ws/node_modules/"
  done
  while IFS= read -r workspace; do
    [ -d "$deps/$workspace/node_modules" ] || continue
    mkdir -p "$ws/$workspace"
    cp -a "$deps/$workspace/node_modules" "$ws/$workspace/"
  done < "$deps/workspaces.txt"
fi

export HOME="$TEST_TMPDIR/home"
# TMPDIR is a short directory of this run's own under /tmp, as CI's steps run with the runner's
# /tmp: a Unix socket's path holds at most 107 bytes, and $TEST_TMPDIR's path alone can pass that;
# and it is a directory, not a link, since scripts that resolve their paths (pwd -P) must name
# the path the tests name. The sandbox's /tmp is the run's own; the directory goes when the
# runner ends.
mkdir -p "$HOME"
TMPDIR=$(mktemp -d /tmp/bun-test.XXXXXX)
trap 'rm -rf -- "$TMPDIR"' EXIT
export TMPDIR
# Playwright keeps its transform cache at /tmp/playwright-transform-cache-<uid> on Linux, whatever
# TMPDIR says, and each write there first deletes its path's entries; the targets Bazel runs at
# once outside the sandbox read each other's half-written entries (ENOENT in a listing), so each
# run keeps its own.
export PWTEST_CACHE_DIR="$TMPDIR/playwright-transform-cache"
export BUN_INSTALL_CACHE_DIR="$TEST_TMPDIR/bun-cache"
export DO_NOT_TRACK=1
export NO_COLOR=1
# A package script or a test that runs `bun` or `bunx` runs this Bun, the one .bun-version pins:
# Bun reads its name off argv[0], so a link named bunx is `bun x`.
mkdir -p "$TEST_TMPDIR/bin"
ln -s "$bun" "$TEST_TMPDIR/bin/bun"
ln -s "$bun" "$TEST_TMPDIR/bin/bunx"
# The rest of PATH is the one the test started with, less its relative entries: Bazel's
# test-setup.sh puts `.` first on it (for a test at the top of the tree), and a relative entry
# names whichever directory a process is in, so the command would run what its own directory
# holds. The PATH a CI step runs with has none, and the skill scenarios' rig refuses a pane PATH
# that holds one (packages/pi-legion/scripts/skill-scenarios/controller-p0-world-check.ts).
absolute=$TEST_TMPDIR/bin
IFS=: read -ra entries <<<"$PATH"
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]]; then absolute+=":$entry"; fi
done
PATH=$absolute
export PATH

if [ -n "${BUN_RUNNER_BEFORE:-}" ]; then
  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")
fi

command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  command+=(--reporter=junit "--reporter-outfile=$XML_OUTPUT_FILE")
fi

cd "$ws/$directory"
command_status() {
  # A trapped signal ends a wait early, with 128 plus its number, while the command may still run.
  # Once the command has exited, bash gives its status to the next wait, then forgets it (127).
  local got last
  while :; do
    got=0
    wait "$command_pid" || got=$?
    [ "$got" -gt 128 ] || break
    kill -0 "$command_pid" 2>/dev/null && continue
    last=0
    wait "$command_pid" || last=$?
    [ "$last" -eq 127 ] || got=$last
    break
  done
  status=$got
}
# Bazel stops a test (its timeout, a cancelled build) by signalling the test's main process, this
# runner, and linux-sandbox then stops whatever is left in the sandbox. So the signal goes on to the
# command, and the runner waits for it: a command that cleans up on TERM, INT or HUP (the browser
# groups' runner keeps its diagnostics) finishes before the run ends, and the run keeps its status.
# The command starts with the default INT and QUIT: bash ignores both in a job it runs in the
# background, and a shell the command runs cannot trap a signal ignored when it started. perl sets
# them back (POSIX sigaction, kept across exec) on Linux and macOS alike; GNU env's
# --default-signal is not in macOS's env, and `set -m` would put the command in a process group of
# its own, which a process-group kill (processwrapper-sandbox's timeout) would then miss.
perl -e '$SIG{INT} = $SIG{QUIT} = "DEFAULT"; exec { $ARGV[0] } @ARGV or die "runner.sh: cannot run $ARGV[0]: $!\n"' -- "${command[@]}" &
command_pid=$!
for signal in TERM INT HUP; do
  # shellcheck disable=SC2064 # The trap names this run's command and signal now.
  trap "kill -$signal $command_pid 2>/dev/null || true" "$signal"
done
command_status
trap - TERM INT HUP

if [ "$status" -eq 0 ] && [ -n "$check" ]; then
  "$check" "$XML_OUTPUT_FILE" || status=$?
  if [ "$status" -ne 0 ]; then
    echo "runner.sh: the command passed, and its check $check failed (status $status) over $XML_OUTPUT_FILE" >&2
  fi
fi

for output_file in "${output_files[@]}"; do
  if [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    echo "runner.sh: --output-file requires TEST_UNDECLARED_OUTPUTS_DIR" >&2
  elif [ ! -f "$output_file" ] || [ ! -r "$output_file" ]; then
    printf 'runner.sh: requested output file is missing or unreadable: %s\n' "$output_file" >&2
  elif ! mkdir -p -- "$(dirname -- "$TEST_UNDECLARED_OUTPUTS_DIR/$output_file")" ||
    ! cp -T -- "$output_file" "$TEST_UNDECLARED_OUTPUTS_DIR/$output_file"; then
    printf 'runner.sh: could not retain output file: %s\n' "$output_file" >&2
  else
    continue
  fi
  [ "$status" -ne 0 ] || status=1
done

if [ "$tmpdir_left_empty" = true ] && [ -n "$(ls -A "$TMPDIR/")" ]; then
  echo "runner.sh: the command left these in its TMPDIR ($TMPDIR):" >&2
  ls -A "$TMPDIR/" >&2
  [ "$status" -ne 0 ] || status=1
fi
exit "$status"
