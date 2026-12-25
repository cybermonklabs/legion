#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ ! ${1:-} =~ ^[0-9a-f]{40}$ ]] ||
   { (($# != 1)) && [[ $# != 3 || $2 != --merged-pr || ! ${3:-} =~ ^[0-9a-f]{40}$ ]]; }; then
  printf 'Usage: bash packages/activity/stage-preview.sh <integration-SHA> [--merged-pr <reviewed-SHA>]\n' >&2
  exit 2
fi

ref=refs/heads/INFRA-9398/activity-v4
remote=$(git ls-remote --exit-code --refs origin "$ref")
IFS=$'\t' read -r revision remote_ref <<< "$remote"
if [[ ! $revision =~ ^[0-9a-f]{40}$ || $remote_ref != "$ref" ]]; then
  printf 'Cannot resolve the preview branch on origin.\n' >&2
  exit 1
fi
if [[ $revision != "$1" ]]; then
  printf 'The integration tip moved. Expected %s, found %s.\n' "$1" "$revision" >&2
  exit 1
fi

git fetch --no-tags origin "$revision" >&2
if [[ ${2:-} == --merged-pr ]]; then
  if ! revision=$(git rev-parse --verify "$revision^2" 2>/dev/null) || [[ $revision != "$3" ]]; then
    printf 'The integration tip does not have the expected reviewed revision as its second parent.\n' >&2
    exit 1
  fi
fi

state=${XDG_STATE_HOME:-$HOME/.local/state}/legion-activity-preview
releases=$state/releases
mkdir -p "$releases"
exec 9>"$releases/.stage.lock"
flock 9
check_artifact() {
  [[ -x "$1/activity-server" && -s "$1/web/index.html" &&
     -s "$1/activity-preview.sh" && -s "$1/legion-activity-preview.service" ]]
}

release=$releases/$revision
if [[ -d "$release" ]]; then
  if ! check_artifact "$release" || [[ $(cat "$release/REVISION") != "$revision" ]] ||
     ! (cd "$release" && sha256sum --strict --check --quiet SHA256SUMS); then
    printf 'The staged release does not match its build record: %s\n' "$release" >&2
    exit 1
  fi
  printf '%s\n' "$revision"
  exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/activity-build.XXXXXX")
staged=
trap 'rm -rf -- "$work"; if [[ -n "$staged" ]]; then rm -rf -- "$staged"; fi' EXIT
# A build from the checkout can include ignored files that match a source glob.
git archive "$revision" | tar -x -C "$work"
(cd "$work" && bazelisk --batch build --symlink_prefix="$work/.preview-bazel-" //packages/activity:preview) >&2
artifact=$work/.preview-bazel-bin/packages/activity/preview
staged=$(mktemp -d "$releases/.staged.XXXXXX")
cp -RL "$artifact/." "$staged/"
if ! check_artifact "$staged"; then
  printf 'The preview build did not produce a complete release.\\n' >&2
  exit 1
fi
printf '%s\n' "$revision" > "$staged/REVISION"
(cd "$staged" && find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
mv -T -- "$staged" "$release"
staged=
printf '%s\n' "$revision"
