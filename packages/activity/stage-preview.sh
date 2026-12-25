#!/usr/bin/env bash
# Build the preview artifact of one pushed commit and save it as a release.
# Usage: bash packages/activity/stage-preview.sh <full commit hash> [<branch on origin>]
# The commit must be the tip of the branch on origin or an older commit of it. The default branch
# is the integration branch. The build reads `git archive` of the commit, so local edits and
# untracked files never reach the artifact.
set -euo pipefail
umask 077

commit=${1:-}
branch=${2:-INFRA-9398/activity-v4}
if (($# < 1 || $# > 2)) || [[ ! $commit =~ ^[0-9a-f]{40}$ ]] ||
   [[ ! $branch =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]]; then
  printf 'Usage: bash packages/activity/stage-preview.sh <full commit hash> [<branch on origin>]\n' >&2
  exit 2
fi

ref=refs/heads/$branch
remote=$(git ls-remote --exit-code --refs origin "$ref")
IFS=$'\t' read -r tip remote_ref <<< "$remote"
if [[ ! $tip =~ ^[0-9a-f]{40}$ || $remote_ref != "$ref" ]]; then
  printf 'Cannot resolve %s on origin.\n' "$branch" >&2
  exit 1
fi
git fetch --no-tags origin "$tip" >&2
if ! git merge-base --is-ancestor "$commit" "$tip" 2>/dev/null; then
  printf '%s is not a commit of %s on origin (tip %s).\n' "$commit" "$branch" "$tip" >&2
  exit 1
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

release=$releases/$commit
if [[ -d "$release" ]]; then
  if ! check_artifact "$release" || [[ $(cat "$release/REVISION") != "$commit" ]] ||
     ! (cd "$release" && sha256sum --strict --check --quiet SHA256SUMS); then
    printf 'The staged release does not match its build record: %s\n' "$release" >&2
    exit 1
  fi
  printf '%s\n' "$commit"
  exit 0
fi

# One workspace path for every build, so Bazel reuses one output base instead of making one per
# build. The lock above keeps builds from sharing it at the same time.
workspace=$state/build/workspace
staged=
trap 'if [[ -n "$staged" ]]; then rm -rf -- "$staged"; fi' EXIT
rm -rf -- "$workspace"
mkdir -p "$workspace"
git archive "$commit" | tar -x -C "$workspace"
(cd "$workspace" && bazelisk --batch build --jobs=4 --symlink_prefix="$state/build/out-" //packages/activity:preview) >&2
artifact=$state/build/out-bin/packages/activity/preview
staged=$(mktemp -d "$releases/.staged.XXXXXX")
cp -RL "$artifact/." "$staged/"
if ! check_artifact "$staged"; then
  printf 'The preview build did not produce a complete release.\n' >&2
  exit 1
fi
printf '%s\n' "$commit" > "$staged/REVISION"
(cd "$staged" && find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
mv -T -- "$staged" "$release"
staged=
printf '%s\n' "$commit"
