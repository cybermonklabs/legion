#!/usr/bin/env bash
# The runner of the Bun test targets (bazel/bun/defs.bzl): runs a command in a copy of the files
# the target declares, so a file it does not declare is not there and the read fails.
#
# A copy and not the runfiles tree: Bun resolves a module to its real path, and a runfiles entry
# is a link into the source tree, so in the runfiles tree every import reads the checkout and the
# sandbox holds nothing. The copy's real paths stay in $TEST_TMPDIR/ws.
#
# Usage (the macros write it):
#   runner.sh <bun> <@bun_deps workspaces.txt, or -> <directory> [option...] -- <command...>
# The first two are runfiles paths; `-` runs with no install (no node_modules). The directory is
# the one, from the root, the command runs in. A command whose first word is `bun` runs the
# pinned Bun. Options:
#   --junit               run one capped `bun test` command and retain its JUnit report
#   --case-cap-checker CHECK SCRIPT PRELOAD
#                         runfiles for the checker, resolved package script (or -), and the
#                         native case cap preload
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
#   --git-index PATH      make the copy a git repository whose index holds each path the runfiles
#                         file PATH lists that the copy holds: the target's declared source files
#                         (bazel/bun/defs.bzl's <name>_tracked), for tests that ask git which files
#                         the checkout tracks (`git ls-files`), where a copy is no repository, and
#                         for a $BUN_RUNNER_BEFORE that commits the copy (git add writes each file's
#                         object). The checkout's own index is never read
#   --git-index-ids       with --git-index, index each file by its object id and stat data alone
#                         and write no object (git update-index --add --info-only): what git reads
#                         from the index and the copy's files (ls-files, ls-files -s, a work-tree
#                         grep, status, diff-files) works; what reads a blob back (show, cat-file,
#                         diff of a changed file in any form, grep --cached, which exits 1 as for
#                         no match, stash, write-tree, a commit) fails. For a target that only
#                         lists or greps a large tree, where git add's compressed object of each
#                         file is the setup's largest cost (INFRA-7852)
#   --runfile-kinds PATH  the runfiles file PATH lists, a line each, `<rlocationpath>\t<kind>` of
#                         each file a BUN_RUNNER_RUNFILE_ONLY_ variable names, its kind `source` or
#                         `generated` as Bazel's File.is_source gave it (bazel/bun/defs.bzl's
#                         <name>_runfile_kinds)
#   --store-in-copy       put the install's store (node_modules/.bun) inside the copy, hard-linked
#                         where the filesystem allows it and copied where it does not, in place of
#                         the one link to it: for tests that hold what a build reads to paths
#                         inside the repository's root, which a store outside the copy is not
#   --overlay PATH        a declared directory (a runfiles path under _main/, as the Bun's) whose
#                         files are each at their path from the root: copy them onto the copy's
#                         root, in place of the directory itself, before the install and
#                         $BUN_RUNNER_BEFORE; repeatable. A browser spec group's inputs
#                         (packages/dispatch/e2e/import-closure.bzl) are such a directory
# $BUN_RUNNER_BEFORE, when set, is a bash script that runs from the copy's root before the
# command, with the same environment: a step a target's tests need first (a build in the copy).
# BUN_RUNNER_RUNFILE_ONLY_<name> names a declared rlocationpath consumed from TEST_SRCDIR,
# not the copy: a file a Bazel action wrote. Its _main path is omitted from the copy. One that
# --runfile-kinds lists as a source file, which the copy would then hide, is refused, and so is one
# it does not list, however the runfiles tree holds the file (a link or a real file).
set -euo pipefail

bun="$TEST_SRCDIR/$1"
deps_manifest=$2
directory=$3
shift 3
junit=false
check=
case_checker=
case_script=
case_preload=
caps=
tmpdir_left_empty=false
checkout=false
git_index=
git_index_ids=false
runfile_kinds=
store_in_copy=false
output_files=()
overlays=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case "$1" in
    --junit) junit=true ;;
    --case-cap-checker)
      [ "$#" -gt 3 ] || { echo "runner.sh: --case-cap-checker needs three runfiles" >&2; exit 2; }
      case_checker=$TEST_SRCDIR/$2
      if [ "$3" != - ]; then case_script=$TEST_SRCDIR/$3; fi
      case_preload=$TEST_SRCDIR/$4
      shift 3
      ;;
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
    --git-index)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --git-index needs a runfiles path" >&2; exit 2; }
      shift
      git_index=$TEST_SRCDIR/$1
      ;;
    --git-index-ids) git_index_ids=true ;;
    --runfile-kinds)
      [ "$#" -gt 1 ] && [ -n "$2" ] || { echo "runner.sh: --runfile-kinds needs a runfiles path" >&2; exit 2; }
      shift
      runfile_kinds=$TEST_SRCDIR/$1
      ;;
    --store-in-copy) store_in_copy=true ;;
    --overlay)
      [ "$#" -gt 1 ] || { echo "runner.sh: --overlay needs a runfiles path" >&2; exit 2; }
      shift
      relative=${1#_main/}
      if [[ "$1" != _main/* || -z "$relative" || "/$relative/" = */../* || "/$relative/" = */./* ]]; then
        printf 'runner.sh: --overlay needs a runfiles path under _main/ with no . or .. component: %s\n' "$1" >&2
        exit 2
      fi
      [ -d "$TEST_SRCDIR/$1" ] || { echo "runner.sh: --overlay $1 is no directory of the runfiles" >&2; exit 2; }
      overlays+=("$relative")
      ;;
    *) echo "runner.sh: unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$#" -gt 1 ] || { echo "runner.sh: no command after --" >&2; exit 2; }
if [ -n "$check" ] && [ "$junit" != true ]; then
  echo "runner.sh: --check reads the run's JUnit report, so it takes --junit" >&2
  exit 2
fi
if [ "$junit" = true ]; then
  [[ -x "$case_checker" && -f "$case_preload" && -f "${case_preload%/*}/case-table-title.ts" &&
     -n "${LEGION_CASE_CAP_TARGET:-}" ]] ||
    { echo "runner.sh: Bun case-cap instrumentation runfiles or public label missing" >&2; exit 2; }
  case ${LEGION_CASE_CAPS:-} in
    default) caps=default ;;
    ''|/*|../*|*/../*|*/..) echo "runner.sh: invalid case-cap fragment runfile" >&2; exit 2 ;;
    *) caps=$TEST_SRCDIR/$LEGION_CASE_CAPS
       [ -f "$caps" ] || { echo "runner.sh: missing case-cap fragment $caps" >&2; exit 2; } ;;
  esac
fi
if [ "$git_index_ids" = true ] && [ -z "$git_index" ]; then
  echo "runner.sh: --git-index-ids says how --git-index indexes the copy, so it takes --git-index" >&2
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
  [ "${#overlays[@]}" = 0 ] || { echo "runner.sh: --checkout runs in the checkout, which --overlay would write into" >&2; exit 2; }
  ws=$(checkout_root)
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  # These declared runfiles are read through TEST_SRCDIR, not from the copy: copying them into the
  # synthetic Git tree makes every tree_key hash their large contents. Each must be a file an
  # action wrote, by the kind Bazel gave it (--runfile-kinds), whatever the runfiles tree makes of
  # it: a source file, which leaving it out would hide from the copy, is refused.
  excludes=()
  if [ "$junit" = true ]; then
    for path in "$case_checker" "$case_script" "$case_preload" "${case_preload%/*}/case-table-title.ts" "$caps"; do
      if [[ "$path" == "$TEST_SRCDIR/_main/"* ]]; then
        excludes+=("--exclude=./${path#"$TEST_SRCDIR/_main/"}")
      fi
    done
  fi
  for path in "${LEGION_GO_RIG_CASE_CAPS:-}" "${LEGION_GO_RIG_CASE_CHECK:-}"; do
    [[ "$path" != _main/* ]] || excludes+=("--exclude=./${path#_main/}")
  done
  runfile_only=()
  while IFS= read -r name; do runfile_only+=("$name"); done < <(compgen -A variable BUN_RUNNER_RUNFILE_ONLY_ || true)
  declare -A kind_of=()
  if [ "${#runfile_only[@]}" -gt 0 ]; then
    [ -n "$runfile_kinds" ] || { echo "runner.sh: ${runfile_only[*]} name runfile-only files, and no --runfile-kinds says what kind each is" >&2; exit 2; }
    [ -f "$runfile_kinds" ] || { echo "runner.sh: --runfile-kinds: no list at $runfile_kinds" >&2; exit 2; }
    while IFS=$'\t' read -r path kind; do kind_of[$path]=$kind; done < "$runfile_kinds"
  fi
  for name in "${runfile_only[@]}"; do
    value=${!name:-}
    case "$value" in
      _main/*)
        relative=${value#_main/}
        if [[ -z "$relative" || "/$relative/" = */../* || "/$relative/" = */./* ]]; then
          echo "runner.sh: invalid $name runfile path: $value" >&2
          exit 2
        fi
        case ${kind_of[$value]:-} in
          generated) ;;
          source)
            echo "runner.sh: $name names $relative, a source file the copy would then not hold" >&2
            exit 2
            ;;
          *)
            echo "runner.sh: $name names $relative, which --runfile-kinds does not list, so whether it is a source file is not known" >&2
            exit 2
            ;;
        esac
        excludes+=("--exclude=./$relative")
        ;;
    esac
  done
  for relative in "${overlays[@]}"; do excludes+=("--exclude=./$relative"); done
  if [ "${#excludes[@]}" = 0 ]; then
    cp -RL "$TEST_SRCDIR/_main/." "$ws/"
  else
    tar --dereference --no-wildcards "${excludes[@]}" -C "$TEST_SRCDIR/_main" -cf - . |
      tar -C "$ws" -xf -
  fi
  # A build output is read-only: the copies take default modes, and -f replaces a read-only file
  # the copy holds already, so the steps after this one can write beside them.
  for relative in "${overlays[@]}"; do
    cp -RLf --no-preserve=mode "$TEST_SRCDIR/_main/$relative/." "$ws/"
  done
fi

if [ -n "$git_index" ]; then
  [ -f "$git_index" ] || { echo "runner.sh: --git-index: no list at $git_index" >&2; exit 2; }
  # A linked worktree's .git is a file naming the checkout's own git directory: `git init` here
  # would reinitialize that repository and the index below would be the checkout's. //:all_files
  # leaves it out; a copy that holds one anyway is refused.
  if [ -e "$ws/.git" ] || [ -L "$ws/.git" ]; then
    echo "runner.sh: --git-index: the copy holds .git, which would make it the checkout's own repository" >&2
    exit 2
  fi
  git -C "$ws" init -q
  tr '\n' '\0' < "$git_index" |
    (cd "$ws" && while IFS= read -r -d '' path; do
      if [ -e "$path" ] || [ -L "$path" ]; then printf '%s\0' "$path"; fi
    done) |
    if [ "$git_index_ids" = true ]; then
      git -C "$ws" update-index --add --info-only -z --stdin
    else
      git -C "$ws" add -f --pathspec-from-file=- --pathspec-file-nul
    fi
fi

# node_modules of the install (bazel/bun/repositories.bzl). Its links are relative: those into
# the store (node_modules/.bun) reach the install through the one link below, and the links of
# workspace packages land on the copy, which holds a workspace's files only where the target
# declares them.
if [ "$deps_manifest" != - ]; then
  deps=$(dirname "$(readlink -f "$TEST_SRCDIR/$deps_manifest")")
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

capped_command() {
  local script literal_bun blackhole arg timeout=5000 explicit=false
  local -a launch=("$bun") words script_lines
  [ "$1" = bun ] || { echo "runner.sh: expected bun test" >&2; return 2; }
  case "${2:-}" in
    test)
      shift 2 ;;
    run)
      if [ ! -f "$case_script" ] || ! mapfile -t script_lines < "$case_script" ||
        [ "${#script_lines[@]}" -ne 2 ] || [ "${script_lines[0]}" != "${3:-}" ]; then
        printf 'runner.sh: missing declared command for package script %s\n' "${3:-}" >&2
        return 2
      fi
      script=${script_lines[1]}
      blackhole='bash e2e/__tests__/with-blackhole-network.sh '
      if [[ "$script" == "$blackhole"* ]]; then
        launch=(bash e2e/__tests__/with-blackhole-network.sh "$bun")
        script=${script#"$blackhole"}
      fi
      literal_bun="^[[:blank:]]*bun[[:blank:]]+test([[:blank:]]+[^[:space:];&|<>()\`\\$'\"\\\\]+)*[[:blank:]]*$"
      [[ "$script" =~ $literal_bun ]] ||
        { printf 'runner.sh: package script %s is not one literal bun test command\n' "$3" >&2; return 2; }
      shift 3
      IFS=$' \t' read -r -a words <<< "$script"
      set -- "${words[@]:2}" "$@"
      ;;
    *) echo "runner.sh: expected bun test or bun run <test script>" >&2; return 2 ;;
  esac
  command=("${launch[@]}" test)
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case "${arg%%=*}" in
      --retry|--rerun-each|--reporter|--reporter-outfile|--dots|--test-worker|--config|-c|--cwd|--)
        printf 'runner.sh: %s is not allowed in a capped Bun run\n' "$arg" >&2
        return 2 ;;
      --timeout)
        if [[ "$arg" == *=* ]]; then timeout=${arg#*=}
        else timeout=${1:-}; if [ "$#" -gt 0 ]; then shift; fi
        fi
        [[ "$timeout" =~ ^[1-9][0-9]{0,9}$ ]] && ((timeout < 4294967296)) ||
          { printf 'runner.sh: --timeout must be a positive integer literal, got %s\n' "$timeout" >&2; return 2; }
        explicit=true ;;
      -t|--test-name-pattern|--preload|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay)
        command+=("$arg")
        if [[ "$arg" != *=* ]]; then
          [ "$#" -gt 0 ] || { printf 'runner.sh: %s requires a value\n' "$arg" >&2; return 2; }
          command+=("$1")
          shift
        fi ;;
      *) command+=("$arg") ;;
    esac
  done
  if ((timeout > 60000)); then timeout=60000; fi
  if [ "$explicit" = true ]; then command+=("--timeout=$timeout"); fi
  printf -v default '%d.%03d' "$((timeout / 1000))" "$((timeout % 1000))"
}

cd "$ws/$directory"
command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  report=$TEST_TMPDIR/bun-case-cap-report.xml
  if [ -e "$report" ] || [ -L "$report" ]; then
    echo "runner.sh: private Bun report path is not fresh" >&2
    exit 2
  fi
  capped_command "$@" || exit $?
  command+=(--preload "$case_preload" --reporter=junit "--reporter-outfile=$report")
  export LEGION_BUN_CAP_FILE="$caps" LEGION_BUN_CAP_ROOT="$ws"
fi

status=0
if [ "$junit" = true ]; then
  XML_OUTPUT_FILE="$report" "${command[@]}" || status=$?
  if [ "$status" -eq 0 ]; then
    "$case_checker" --runner bun --target "$LEGION_CASE_CAP_TARGET" --caps "$caps" \
      --bun-directory "$directory" --bun-default "$default" --records "$report" || status=$?
  fi
  if [ -f "$report" ] && ! mv -fT -- "$report" "$XML_OUTPUT_FILE"; then
    echo "runner.sh: could not retain Bun's report at $XML_OUTPUT_FILE" >&2
    [ "$status" -ne 0 ] || status=2
  fi
else
  "${command[@]}" || status=$?
fi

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
