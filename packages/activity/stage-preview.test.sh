#!/usr/bin/env bash
set -euo pipefail

script=$(realpath "$(dirname "$0")/stage-preview.sh")
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/activity-stage.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
export XDG_STATE_HOME="$work/state"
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
printf '%s\n' "$PWD" >> "$XDG_STATE_HOME/workspaces"
for arg; do
  case "$arg" in
    --symlink_prefix=*) prefix=${arg#*=} ;;
  esac
done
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
# Every build ran in one workspace, so Bazel reuses one output base.
[[ $(sort -u "$XDG_STATE_HOME/workspaces" | wc -l) == 1 && $(wc -l < "$XDG_STATE_HOME/workspaces") == 3 ]]

refuse 'a commit that was never pushed' "$unpushed"
refuse 'a commit that was never pushed, named with a branch' "$unpushed" local-only
refuse 'a commit of another branch' "$reviewed"
refuse 'a short commit name' "${expected:0:12}"
refuse 'a branch name that is an option' "$expected" --upload-pack=touch
printf '# changed\n' >> "$releases/$expected/activity-server"
refuse 'an executable that does not match the build record' "$expected"
[[ ! -e "$releases/$unpushed" ]]
printf 'PASS: staged exact pushed commits from one workspace and refused unpushed commits, other branches and changed artifacts\n'
