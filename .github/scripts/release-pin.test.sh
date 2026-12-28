#!/usr/bin/env bash
# release-push.sh push-pin in the publish job's own checkout: one commit without its files, then
# main's history without its folders, which release-current-source.sh fetches.
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

pins=packages/envoy/scripts/dispatch-build-pins.txt
lock=packages/envoy/scripts/dispatch-release-go-modules.lock
source="$work/source"
origin="$work/origin.git"
mkdir -p "$source/${pins%/*}" "$source/aside" "$source/moving" "$work/bin"
git init -q -b main "$source"
git -C "$source" config user.name "pin fixture"
git -C "$source" config user.email "pin-fixture@example.com"

commit_file() {
  printf '%s\n' "$2" > "$source/$1"
  git -C "$source" add -A
  git -C "$source" commit -qm "$3"
  git -C "$source" rev-parse HEAD
}
printf 'moving 0\n' > "$source/moving/file"
git -C "$source" commit -q --allow-empty -m 'previously pinned release'
printf 'PREVIOUS_RELEASE_COMMIT=%s\n' "$(git -C "$source" rev-parse HEAD)" > "$source/$pins"
cat > "$source/MODULE.bazel" <<'MODULE'
dispatch_release_sources.release(
    name = "previous",
    pin = "PREVIOUS_RELEASE_COMMIT",
)
MODULE
: > "$source/$lock"
older=$(commit_file aside/file 'aside 0' 'the older release')
release=$(commit_file aside/file 'aside 1' 'the release')
guarded=$(commit_file aside/file 'aside 2' 'main when the guard reads it')
later=$(commit_file moving/file 'moving 1' 'main after the guard, and the later release')
git -C "$source" tag legion-envoy-v9.9.1 "$older"
git -C "$source" tag legion-envoy-v9.9.2 "$release"
git clone -q --bare "$source" "$origin"
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowAnySHA1InWant true
# A delta would hide a missing folder: git fetches its base from origin, with the folders under it.
git -C "$origin" config pack.window 0

pin_of() {
  local target digest body
  target=$(git -C "$source" rev-parse "$1^{commit}")
  body=$(printf 'commit %s\nfile %064d example.com/module/@v/v1.0.0.mod\n' "$target" 0)
  digest=$(printf '%s\n' "$body" | sha256sum)
  printf 'digest %s\n%s\n' "${digest%% *}" "$body" > "$work/$target.lock"
  (cd "$source" && env -u DEPLOY_KEY -u GITHUB_SHA "$script_dir/release-push.sh" pin-commit "$1" "$work/$target.lock")
}
older_pin=$(pin_of legion-envoy-v9.9.1)
release_pin=$(pin_of legion-envoy-v9.9.2)
git -C "$source" tag legion-envoy-v9.9.3 "$later"
later_pin=$(pin_of legion-envoy-v9.9.3)
git -C "$source" push -q "$origin" "$older_pin:refs/heads/keep/older" "$later_pin:refs/heads/keep/later"

printf '#!/bin/sh\necho "gh was asked: $*" >&2\nexit 1\n' > "$work/bin/gh"
printf '#!/bin/sh\ncat > /dev/null\n' > "$work/bin/leak-engine"
cat > "$work/bin/origin-upload-pack" <<'UPLOAD'
#!/bin/sh
if [ -n "$(find "$TMPDIR" -type f -name key)" ]; then echo key; else echo no-key; fi >> "$ORIGIN_READS"
exec git-upload-pack "$@"
UPLOAD
chmod +x "$work"/bin/*
cat > "$origin/hooks/pre-receive" <<'HOOK'
#!/bin/sh
find "$TMPDIR" -type f -name key -printf '%m\n' > "$PUSH_KEY"
HOOK
chmod +x "$origin/hooks/pre-receive"

# job <main at the guard> <main at push-pin> <release-pin's head, or none>: run the guard and
# push-pin as the publish job does. The later release's tag appears with main's move to it.
# unpackLimit makes git keep each answer as a pack and check it whole, as it does by default for an
# answer of 100 objects or more.
job() {
  local job="$work/job"
  rm -rf "$job" "$work/tmp" && mkdir "$work/tmp"
  : > "$work/origin-reads"
  : > "$work/push-key"
  git -C "$origin" update-ref refs/heads/main "$1"
  git -C "$origin" update-ref -d refs/tags/legion-envoy-v9.9.3
  git -C "$origin" update-ref -d refs/heads/release-pin
  [ "$3" = none ] || git -C "$origin" update-ref refs/heads/release-pin "$3"
  git init -q "$job"
  git -C "$job" config fetch.unpackLimit 1
  git -C "$job" remote add origin "file://$origin"
  git -C "$job" config remote.origin.uploadpack "$work/bin/origin-upload-pack"
  local run=(env -C "$job" TMPDIR="$work/tmp" ORIGIN_READS="$work/origin-reads" PUSH_KEY="$work/push-key"
    PATH="$work/bin:$PATH" GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_REPOSITORY=example/repo
    GITHUB_SHA="$release")
  "${run[@]}" git fetch -q --no-tags --filter=blob:none --depth=1 origin "$release"
  "${run[@]}" git checkout -q --detach FETCH_HEAD
  guard=$("${run[@]}" GH_TOKEN=token "$script_dir/release-current-source.sh" legion-envoy-v --tag legion-envoy-v9.9.2 2>&1) ||
    guard="failed: $guard"
  check "the guard accepts the release, and the job lacks the folders of the main it fetched" \
    "$(is "$guard|$(GIT_NO_LAZY_FETCH=1 git -C "$job" cat-file -e "$1^{tree}" 2> /dev/null || echo lacks)" "current=true|lacks")"
  git -C "$origin" update-ref refs/heads/main "$2"
  [ "$2" != "$later" ] || git -C "$origin" update-ref refs/tags/legion-envoy-v9.9.3 "$later"
  rc=0
  out=$("${run[@]}" DEPLOY_KEY=fixture-key RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine" \
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$origin.insteadOf" GIT_CONFIG_VALUE_0=git@github.com:example/repo.git \
    "$script_dir/release-push.sh" push-pin legion-envoy-v9.9.2 "$work/$release.lock" 2>&1) || rc=$?
  head=$(git -C "$origin" rev-parse -q --verify refs/heads/release-pin || echo none)
  [ "$rc" = 0 ] || printf '%s\n' "$out" | sed 's/^/    push-pin: /'
}

echo "Case: main moves after the guard's fetch, and a folder changed between the release and that fetch"
job "$guarded" "$later" none
check "push-pin exits 0 and release-pin holds the release's pin" "$(is "$rc|$head" "0|$release_pin")"
check "the deploy key is there for the push, owner-only, and never while origin is read" \
  "$(is "$(sort -u "$work/origin-reads")|$(<"$work/push-key")|$(find "$work/tmp" -mindepth 1 | wc -l)" "no-key|600|0")"

echo "Case: release-pin holds an older release's pin, whose folders the job lacks"
job "$guarded" "$guarded" "$older_pin"
check "push-pin exits 0 and moves release-pin to the release's pin" "$(is "$rc|$head" "0|$release_pin")"

echo "Case: release-pin holds a later release's pin"
job "$guarded" "$later" "$later_pin"
check "push-pin exits 0 with a notice, leaves release-pin and writes no key" \
  "$(is "$rc|$(contains "$out" "^::notice::release-pin already pins $later, ")|$head|$(<"$work/push-key")|$(sort -u "$work/origin-reads")" "0|true|$later_pin||no-key")"

summary "push-pin in the publish job's checkout"
