#!/usr/bin/env bash
# The runner of the Bun test targets (bazel/bun/defs.bzl): runs a command in a copy of the files
# the target declares, so a file it does not declare is not there and the read fails.
#
# A copy and not the runfiles tree: Bun resolves a module to its real path, and a runfiles entry
# is a link into the source tree, so in the runfiles tree every import reads the checkout and the
# sandbox holds nothing. The copy's real paths stay in $TEST_TMPDIR/ws.
#
# Usage (the macros write it):
#   runner.sh <bun> <@bun_deps install_fields.json, or -> <directory> [option...] -- <command...>
# The first two are runfiles paths; `-` runs with no install (no node_modules). The directory is
# the one, from the root, the command runs in. A command whose first word is `bun` runs the
# pinned Bun. Options:
#   --junit               run the command (one `bun test`, or a `bun run` of a script that is one
#                         `bun test`) under .github/scripts/bun_test_run.py, which appends Bun's
#                         JUnit reporter (Bun gives the flags to a script's last command), exits
#                         with Bun's status where Bun exits non-zero, and where Bun exits 0 exits
#                         1 when the run breaks a clause of .github/scripts/bun_test_record.py's
#                         rule: no report (Bun 1.4.4 writes none after a test calls process.exit),
#                         a report that is not whole, or a hook or worker entry that failed. The
#                         runner exits with the wrapper's status, and copies the report Bun wrote
#                         to Bazel's $XML_OUTPUT_FILE: where the wrapper exited 0, it exits 1 when
#                         that report is missing or the copy fails.
#                         The target holds the two scripts (//bazel/bun:bun_test_run).
#   --tmpdir-left-empty   fail when the command leaves anything in its own $TMPDIR
#   --checkout            run in the checkout itself, with no copy and no install: for a target
#                         tagged no-sandbox that reads git's index of the whole tree (its data is
#                         //:tree), which no copy holds; the checkout is where //:bazel_pins'
#                         .bazelrc runfile links to
#   --git-index           make the copy a git repository whose index holds each copied file that
#                         the checkout's own index holds: for tests that ask git which files the
#                         checkout tracks (`git ls-files`), where a copy is no repository
#   --store-in-copy       put the install's store (node_modules/.bun) inside the copy, hard-linked
#                         where the filesystem allows it and copied where it does not, in place of
#                         the one link to it: for tests that hold what a build reads to paths
#                         inside the repository's root, which a store outside the copy is not
# $BUN_RUNNER_BEFORE, when set, is a bash script that runs from the copy's root before the
# command, with the same environment: a step a target's tests need first (a build in the copy).
set -euo pipefail

bun="$TEST_SRCDIR/$1"
deps_fields=$2
directory=$3
shift 3
junit=false
tmpdir_left_empty=false
checkout=false
git_index=false
store_in_copy=false
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case "$1" in
    --junit) junit=true ;;
    --tmpdir-left-empty) tmpdir_left_empty=true ;;
    --checkout) checkout=true ;;
    --git-index) git_index=true ;;
    --store-in-copy) store_in_copy=true ;;
    *) echo "runner.sh: unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$#" -gt 1 ] || { echo "runner.sh: no command after --" >&2; exit 2; }
shift

if [ "$checkout" = true ]; then
  [ "$deps_fields" = - ] || { echo "runner.sh: --checkout runs with the checkout's own node_modules, so with no install" >&2; exit 2; }
  ws=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  cp -RL "$TEST_SRCDIR/_main/." "$ws/"
  # A workspace manifest the target holds only through its read fields
  # (bun_manifest_fields of bazel/bun/defs.bzl: package_fields.json beside the package.json it is
  # written from) takes that manifest's place, where bun install's links, Bun's resolution and
  # bundler, tsc and the dashboard's notices read it. Where the target holds the manifest whole
  # (its own workspace's, or one WHOLE_MANIFEST_READS of .github/scripts/ci-bazel-jobs.test.sh
  # names), the whole one stays.
  while IFS= read -r -d '' fields; do
    if [ -e "${fields%/*}/package.json" ]; then
      rm -f -- "$fields"
    else
      mv -- "$fields" "${fields%/*}/package.json"
    fi
  done < <(find "$ws" -name package_fields.json -type f -print0)
fi

if [ "$git_index" = true ]; then
  # The checkout is where the .bazelrc runfile links to; its index is read, never written.
  tracked_by=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
  git -C "$ws" init -q
  git -C "$tracked_by" ls-files -z |
    (cd "$ws" && while IFS= read -r -d '' path; do
      if [ -e "$path" ] || [ -L "$path" ]; then printf '%s\0' "$path"; fi
    done) |
    git -C "$ws" add -f --pathspec-from-file=- --pathspec-file-nul
fi

# node_modules of the install (bazel/bun/repositories.bzl). Its links are relative: those into
# the store (node_modules/.bun) reach the install through the one link below, and the links of
# workspace packages land on the copy, which holds a workspace's files only where the target
# declares them.
if [ "$deps_fields" != - ]; then
  deps=$(dirname "$(readlink -f "$TEST_SRCDIR/$deps_fields")")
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
cd "$ws/$directory"
status=0
if [ "$junit" = true ]; then
  # The wrapper and the module of the rule it imports from beside it are the copy's real files
  # (the checkout's, with --checkout), not links into the checkout. The command's first word stays
  # `bun`, the one word the wrapper takes there, and the wrapper starts it by name, which PATH
  # resolves to the pinned Bun. The wrapper writes its record under RUNNER_TEMP, at the working
  # directory's path from GITHUB_WORKSPACE, and refuses a record another run left there: so
  # RUNNER_TEMP is a new directory of this run's own, outside the copy (and its git index) and
  # outside TMPDIR, which --tmpdir-left-empty reads.
  runner_temp=$(mktemp -d "$TEST_TMPDIR/runner-temp.XXXXXX")
  # The run's name, which the wrapper takes first and which names its report.
  name='test'
  GITHUB_WORKSPACE=$ws RUNNER_TEMP=$runner_temp \
    python3 "$ws/.github/scripts/bun_test_run.py" "$name" "${command[@]}" || status=$?
  # The wrapper exits 0 only where Bun wrote the report, so a report the runner does not find
  # there, or cannot copy, fails the target. The path holds a copy of
  # .github/scripts/bun_test_record.py's REPORTS_DIR and REPORT, which the runner's cases of
  # .github/scripts/bun_test_reports.test.sh hold to the wrapper's.
  report=$runner_temp/bun-test-reports/$directory/$name.xml
  if [ -f "$report" ]; then
    cp -- "$report" "$XML_OUTPUT_FILE" || [ "$status" -ne 0 ] || status=1
  elif [ "$status" -eq 0 ]; then
    echo "runner.sh: bun_test_run.py exited 0, and its report is not at $report" >&2
    status=1
  fi
else
  [ "${command[0]}" = bun ] && command[0]=$bun
  "${command[@]}" || status=$?
fi

if [ "$tmpdir_left_empty" = true ] && [ -n "$(ls -A "$TMPDIR/")" ]; then
  echo "runner.sh: the command left these in its TMPDIR ($TMPDIR):" >&2
  ls -A "$TMPDIR/" >&2
  [ "$status" -ne 0 ] || status=1
fi
exit "$status"
