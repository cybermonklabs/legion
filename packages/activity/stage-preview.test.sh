#!/usr/bin/env bash
set -euo pipefail

script=$(realpath "$(dirname "$0")/stage-preview.sh")
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/activity-stage.XXXXXX")
# A failed check can leave a background staging and its held build running: stop them first.
background=()
finish() {
  local pid
  if [[ -s $work/state/bazel.pid ]]; then background+=("$(<"$work/state/bazel.pid")"); fi
  for pid in "${background[@]}"; do kill -KILL "$pid" 2>/dev/null || true; done
  rm -rf -- "$work"
}
trap finish EXIT
export XDG_STATE_HOME="$work/state"
# Builds run in a fresh directory under this root, which stands in for /dev/shm.
export ACTIVITY_PREVIEW_BUILD_ROOT="$work/memory"
mkdir -p "$ACTIVITY_PREVIEW_BUILD_ROOT"
export PATH="$work/bin:$PATH"
commit() {
  git -c user.name=Test -c user.email=test@example.invalid -c commit.gpgsign=false commit --quiet "$@"
}
refuse() {
  local reason=$1
  shift
  if bash "$script" "$@" > /dev/null 2>&1; then
    printf 'FAIL: staging accepted %s\n' "$reason" >&2
    exit 1
  fi
}

mkdir "$work/bin"
git init -q "$work/source"
cd "$work/source"
printf 'first\n' > source.txt
git add source.txt
commit -m first
first=$(git rev-parse HEAD)
printf 'published\n' > source.txt
commit -am second
expected=$(git rev-parse HEAD)
git branch INFRA-9398/activity-v4
git checkout -q -b review
printf 'reviewed\n' > source.txt
commit -am reviewed
reviewed=$(git rev-parse HEAD)
git checkout -q INFRA-9398/activity-v4
git clone -q --bare "$work/source" "$work/remote"
git remote add origin "$work/remote"
git checkout -q -b local-only
printf 'local\n' > source.txt
commit -am local
unpushed=$(git rev-parse HEAD)
git checkout -q INFRA-9398/activity-v4
printf 'unpublished\n' > source.txt
printf 'untracked\n' > local.txt

cat > "$work/bin/bazelisk" <<'BAZEL'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == *"build"*"//packages/activity:preview"* ]]
[[ $(cat source.txt) != unpublished && ! -e local.txt ]]
for arg; do
  case "$arg" in
    --symlink_prefix=*) prefix=${arg#*=} ;;
    --output_user_root=*) root=${arg#*=} ;;
  esac
done
# The workspace, the Bazel output root and the output links all live in one build directory
# under the build root, so no build writes to persistent disk.
build=$(dirname -- "$PWD")
[[ $(dirname -- "$build") == "$ACTIVITY_PREVIEW_BUILD_ROOT" ]]
[[ ${root:?} == "$build"/* && ${prefix:?} == "$build"/* ]]
printf '%s\n' "$build" >> "$XDG_STATE_HOME/workspaces"
# The build holds none of the staging's locks: its open descriptors, for the test to read.
ls -l "/proc/$$/fd" > "$XDG_STATE_HOME/bazel.fds"
# A test holds the build while BUILD_GATE names a file that does not exist.
if [[ -n ${BUILD_GATE:-} ]]; then
  printf '%s\n' "$$" > "$XDG_STATE_HOME/bazel.pid"
  while [[ ! -e $BUILD_GATE ]]; do sleep 0.1; done
fi
artifact=${prefix:?}bin/packages/activity/preview
mkdir -p "$artifact/web"
printf '#!/bin/sh\n' > "$artifact/activity-server"
chmod +x "$artifact/activity-server"
for name in web/index.html activity-preview.sh legion-activity-preview.service; do
  cat source.txt > "$artifact/$name"
done
BAZEL
chmod +x "$work/bin/bazelisk"

releases="$XDG_STATE_HOME/legion-activity-preview/releases"
[[ $(bash "$script" "$expected") == "$expected" ]]
[[ $(cat "$releases/$expected/REVISION") == "$expected" && -x "$releases/$expected/activity-server" ]]
[[ $(cat "$releases/$expected/web/index.html") == published ]]
[[ $(cat source.txt) == unpublished && -e local.txt ]]
[[ ! -e "$XDG_STATE_HOME/legion-activity-preview/current" ]]

# An older commit of the pushed branch is the rollback artifact.
[[ $(bash "$script" "$first") == "$first" ]]
[[ $(cat "$releases/$first/web/index.html") == first ]]
# A pushed pull request head is staged from its own branch.
[[ $(bash "$script" "$reviewed" review) == "$reviewed" ]]
[[ $(cat "$releases/$reviewed/web/index.html") == reviewed ]]
# Each build ran in its own build directory, and staging removed it.
[[ $(sort -u "$XDG_STATE_HOME/workspaces" | wc -l) == 3 && $(wc -l < "$XDG_STATE_HOME/workspaces") == 3 ]]
[[ -z $(find "$ACTIVITY_PREVIEW_BUILD_ROOT" -mindepth 1 -print -quit) ]]

refuse 'a commit that was never pushed' "$unpushed"
refuse 'a commit that was never pushed, named with a branch' "$unpushed" local-only
refuse 'a commit of another branch' "$reviewed"
refuse 'a short commit name' "${expected:0:12}"
# A branch whose name is an option is refused, even when the remote has a branch of that name.
git push -q origin "$expected:refs/heads/--upload-pack=touch"
refuse 'a branch name that is an option' "$expected" --upload-pack=touch
printf '# changed\n' >> "$releases/$expected/activity-server"
refuse 'an executable that does not match the build record' "$expected"
[[ ! -e "$releases/$unpushed" ]]

# A saved release with an extra file or a link is refused when it is reused.
printf 'extra\n' > "$releases/$first/web/extra.js"
refuse 'a saved release with an extra file' "$first"
rm -f -- "$releases/$first/web/extra.js"
ln -s /etc/passwd "$releases/$first/web/linked"
refuse 'a saved release that holds a link' "$first"
rm -f -- "$releases/$first/web/linked"
[[ $(bash "$script" "$first") == "$first" ]]

# An annotated tag of a pushed commit is not a commit.
git -c user.name=Test -c user.email=test@example.invalid tag -a -m tag annotated "$expected"
refuse 'an annotated tag' "$(git rev-parse annotated)"

# Two more pushed commits, and a branch on the remote whose name ends with the branch's ref.
git checkout -q INFRA-9398/activity-v4
git checkout -q -- source.txt
printf 'third\n' > source.txt
commit -am third
third=$(git rev-parse HEAD)
printf 'fourth\n' > source.txt
commit -am fourth
fourth=$(git rev-parse HEAD)
# The decoy sorts before the branch, so taking the first line that ls-remote prints would build it.
git push -q origin INFRA-9398/activity-v4 "$reviewed:refs/heads/A/refs/heads/INFRA-9398/activity-v4"
printf 'unpublished\n' > source.txt

# A local replacement object must not change what is built for a pushed commit.
git replace "$third" "$reviewed"
[[ $(bash "$script" "$third") == "$third" ]]
[[ $(cat "$releases/$third/web/index.html") == third ]]
git replace -d "$third" > /dev/null

# Local attributes that drop a file from the archive make staging refuse before any build.
builds=$(wc -l < "$XDG_STATE_HOME/workspaces")
printf 'source.txt export-ignore\n' >> "$(git rev-parse --git-dir)/info/attributes"
refuse 'an archive that differs from the commit' "$fourth"
[[ ! -e "$releases/$fourth" && $(wc -l < "$XDG_STATE_HOME/workspaces") == "$builds" ]]
rm -f -- "$(git rev-parse --git-dir)/info/attributes"
# Local attributes that change a file's bytes in the archive are refused too.
printf 'source.txt text eol=crlf\n' >> "$(git rev-parse --git-dir)/info/attributes"
refuse 'an archive whose file bytes differ from the commit' "$fourth"
[[ ! -e "$releases/$fourth" && $(wc -l < "$XDG_STATE_HOME/workspaces") == "$builds" ]]
rm -f -- "$(git rev-parse --git-dir)/info/attributes"
[[ $(bash "$script" "$fourth") == "$fourth" ]]
[[ $(cat "$releases/$fourth/web/index.html") == fourth ]]
[[ -z $(find "$ACTIVITY_PREVIEW_BUILD_ROOT" -mindepth 1 -print -quit) ]]

# Once a release is active, staging keeps the active and the previous release and the one it
# staged, and removes the others.
printf '%s\n%s\n' "$expected" "$first" > "$XDG_STATE_HOME/legion-activity-preview/current"
[[ $(bash "$script" "$third") == "$third" ]]
[[ $(find "$releases" -mindepth 1 -maxdepth 1 -type d ! -name '.*' -printf '%f\n' | sort) == \
  "$(printf '%s\n' "$expected" "$first" "$third" | sort)" ]]
# A new build prunes the same way.
[[ $(bash "$script" "$fourth") == "$fourth" ]]
[[ $(find "$releases" -mindepth 1 -maxdepth 1 -type d ! -name '.*' -printf '%f\n' | sort) == \
  "$(printf '%s\n' "$expected" "$first" "$fourth" | sort)" ]]
# A malformed record of the active release stops pruning: no release is removed.
before=$(find "$releases" -mindepth 1 -maxdepth 1 -type d ! -name '.*' | sort)
printf 'not-a-commit\n' > "$XDG_STATE_HOME/legion-activity-preview/current"
[[ $(bash "$script" "$first") == "$first" ]]
[[ $(find "$releases" -mindepth 1 -maxdepth 1 -type d ! -name '.*' | sort) == "$before" ]]
# So does a record whose active release is not staged.
printf '%s\n%s\n' 0123456789abcdef0123456789abcdef01234567 "$first" > "$XDG_STATE_HOME/legion-activity-preview/current"
[[ $(bash "$script" "$first") == "$first" ]]
[[ $(find "$releases" -mindepth 1 -maxdepth 1 -type d ! -name '.*' | sort) == "$before" ]]
printf '%s\n%s\n' "$expected" "$first" > "$XDG_STATE_HOME/legion-activity-preview/current"

# A local graft must not make an unpushed commit look pushed.
printf '%s %s\n' "$expected" "$unpushed" > "$(git rev-parse --git-common-dir)/info/grafts"
refuse 'an unpushed commit grafted onto the branch' "$unpushed"
rm -f -- "$(git rev-parse --git-common-dir)/info/grafts"

state_dir="$XDG_STATE_HOME/legion-activity-preview"
wait_for() {
  local i
  for ((i = 0; i < 200; i++)); do
    if "$1"; then return 0; fi
    sleep 0.1
  done
  printf 'FAIL: timed out waiting for %s\n' "$2" >&2
  exit 1
}
build_started() { [[ -s $XDG_STATE_HOME/bazel.pid ]]; }
orphan_ended() { ! kill -0 "$orphan" 2>/dev/null; }
holds_lock() {
  grep -qE "(legion-activity-preview|\.stage\.lock|legion-activity-stage\.[^/]*)$" "$XDG_STATE_HOME/bazel.fds"
}

# A build holds no lock of the state directory: an activation or a rollback takes the lock while
# a staging builds. The staging records its release only after the activation ends.
gate="$work/gate"
rm -f -- "$XDG_STATE_HOME/bazel.pid"
BUILD_GATE=$gate bash "$script" "$third" > "$work/staged.out" 2>&1 &
staging=$!
background+=("$staging")
wait_for build_started 'the build to start'
if holds_lock; then
  printf 'FAIL: the build inherited a lock descriptor:\n%s\n' "$(cat "$XDG_STATE_HOME/bazel.fds")" >&2
  exit 1
fi
exec {held}<"$state_dir"
if ! flock -n "$held"; then
  printf 'FAIL: an activation waited for a staging that builds\n' >&2
  exit 1
fi
: > "$gate"
sleep 1
if [[ -e $releases/$third ]]; then
  printf 'FAIL: staging recorded a release while an activation held the state directory\n' >&2
  exit 1
fi
exec {held}<&-
wait "$staging"
[[ $(tail -n 1 "$work/staged.out") == "$third" && -d "$releases/$third" ]]

# A staging killed during its build leaves no lock held, though its build still runs. The next
# staging removes its build directory and a half-copied release, and keeps a build directory
# whose staging still runs.
rm -f -- "$gate" "$XDG_STATE_HOME/bazel.pid"
BUILD_GATE=$gate bash "$script" "$reviewed" review > /dev/null 2>&1 &
killed=$!
background+=("$killed")
wait_for build_started 'the build to start'
kill -KILL "$killed"
wait "$killed" || true
orphan=$(<"$XDG_STATE_HOME/bazel.pid")
kill -0 "$orphan"
for lock in "$state_dir" "$state_dir/.stage.lock"; do
  if ! flock -n "$lock" true; then
    printf 'FAIL: the build of a killed staging held %s\n' "$lock" >&2
    exit 1
  fi
done
kill "$orphan"
wait_for orphan_ended 'the build to end'
mapfile -t leftover < <(find "$ACTIVITY_PREVIEW_BUILD_ROOT" -mindepth 1 -maxdepth 1)
[[ ${#leftover[@]} == 1 ]]
mkdir -- "$releases/.staged.killed"
live="$ACTIVITY_PREVIEW_BUILD_ROOT/legion-activity-stage.live"
mkdir -- "$live"
exec {live_lock}<"$live"
flock "$live_lock"
[[ $(bash "$script" "$first") == "$first" ]]
if [[ -e ${leftover[0]} || -e $releases/.staged.killed || ! -d $live ]]; then
  printf 'FAIL: staging left a killed build or removed a live one\n' >&2
  exit 1
fi
exec {live_lock}<&-
rmdir -- "$live"
printf 'PASS: staged exact pushed commits in memory-backed build directories, pruned old releases and refused unpushed commits, other branches, changed releases, tags, replacements and changed archives; a build holds no lock, and a killed staging leaves nothing behind\n'
