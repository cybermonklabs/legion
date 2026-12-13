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
#   --tmpdir-left-empty   fail when the command leaves anything in its own $TMPDIR
#   --output-file PATH    keep this file, relative to the command's directory, in Bazel's
#                         $TEST_UNDECLARED_OUTPUTS_DIR after the command, pass or fail; repeatable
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
deps_manifest=$2
directory=$3
shift 3
junit=false
tmpdir_left_empty=false
checkout=false
git_index=false
store_in_copy=false
output_files=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case "$1" in
    --junit) junit=true ;;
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
    --git-index) git_index=true ;;
    --store-in-copy) store_in_copy=true ;;
    *) echo "runner.sh: unknown option $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$#" -gt 1 ] || { echo "runner.sh: no command after --" >&2; exit 2; }
shift

if [ "$checkout" = true ]; then
  [ "$deps_manifest" = - ] || { echo "runner.sh: --checkout runs with the checkout's own node_modules, so with no install" >&2; exit 2; }
  ws=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
else
  ws="$TEST_TMPDIR/ws"
  mkdir -p "$ws"
  cp -RL "$TEST_SRCDIR/_main/." "$ws/"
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

command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
if [ "$junit" = true ]; then
  command+=(--reporter=junit "--reporter-outfile=$XML_OUTPUT_FILE")
fi

prototype_namespace_matches() {
  local dropin=$1 namespace=$2 expected
  [[ ${dropin##*/} =~ ^90-pi-netns-pi-netns-private-[A-Za-z0-9_-]+-net-([1-9][0-9]*)-pid-([1-9][0-9]*)\.conf$ ]] || return 1
  [ "${BASH_REMATCH[1]}" = "$namespace" ] || return 1
  expected="NetworkNamespacePath=/proc/${BASH_REMATCH[2]}/ns/net"
  [ -f "$dropin" ] && [ ! -L "$dropin" ] && [ -r "$dropin" ] || return 1
  [ "$(stat -c %u -- "$dropin")" = 0 ] || return 1
  [[ $(<"$dropin") == $'[Service]\n'"$expected"$'\nPrivateMounts=no' ]]
}

cd "$ws/$directory"
status=0
prototype_namespace=false
own_namespace=$(readlink /proc/self/ns/net 2>/dev/null || true)
own_namespace=${own_namespace#net:[}
own_namespace=${own_namespace%]}
for dropin in /run/systemd/system/docker.service.d/90-pi-netns-pi-netns-private-*-net-*-pid-*.conf; do
  if prototype_namespace_matches "$dropin" "$own_namespace"; then
    prototype_namespace=true
  fi
done
# Scratch-only entry witness. The child records itself immediately before exec;
# exec preserves its PID/start ticks/netns, cwd, groups, environment and argv.
if [ "$prototype_namespace" = true ] && [ "${TEST_TARGET:-}" = //packages/pi-envoy:bun_test ] && [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] && [ -d /proc/self/ns ]; then
  (
    child=$BASHPID
    IFS= read -r stat <"/proc/$child/stat"
    read -r -a fields <<<"${stat##*) }"
    netns=$(readlink "/proc/$child/ns/net")
    netns=${netns#net:[}
    netns=${netns%]}
    argv_hash=$(printf '%s\0' "${command[@]}" | sha256sum)
    env_hash=$(env -0 | sha256sum)
    cwd_hash=$(printf '%s' "$PWD" | sha256sum)
    groups=
    while read -r key value; do
      if [ "$key" = Groups: ]; then
        read -r -a group_ids <<<"$value"
        printf -v groups '%s,' "${group_ids[@]}"
        groups=${groups%,}
        break
      fi
    done <"/proc/$child/status"
    printf '{"prototype_only":true,"ownership_proven":false,"pid":%s,"start_ticks":%s,"netns":%s,"uid":%s,"gid":%s,"groups":[%s],"argv_sha256":"%s","env_sha256":"%s","cwd_sha256":"%s"}\n' \
      "$child" "${fields[19]}" "$netns" "$(id -u)" "$(id -g)" "$groups" "${argv_hash%% *}" "${env_hash%% *}" "${cwd_hash%% *}" \
      >"$TEST_UNDECLARED_OUTPUTS_DIR/netns-test-entry.json"
    exec "${command[@]}"
  ) || status=$?
else
  "${command[@]}" || status=$?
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
