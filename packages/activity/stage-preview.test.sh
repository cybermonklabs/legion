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
git push -q origin INFRA-9398/activity-v4 "$reviewed:refs/heads/z/refs/heads/INFRA-9398/activity-v4"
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
printf 'PASS: staged exact pushed commits from one workspace and refused unpushed commits, other branches, changed releases, tags, replacements and changed archives\n'
