#!/usr/bin/env bash
set -euo pipefail

script=$(realpath "$(dirname "$0")/stage-preview.sh")
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/activity-stage.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
export XDG_STATE_HOME="$work/state"
export PATH="$work/bin:$PATH"

mkdir "$work/bin"
git init -q "$work/source"
cd "$work/source"
printf 'published\n' > source.txt
git add source.txt
git -c user.name=Test -c user.email=test@example.invalid -c commit.gpgsign=false commit --quiet -m fixture
git branch INFRA-9398/activity-v4
expected=$(git rev-parse HEAD)
git clone -q --bare "$work/source" "$work/remote"
git remote add origin "$work/remote"
printf 'unpublished\n' > source.txt
printf 'untracked\n' > local.txt

cat > "$work/bin/bazelisk" <<'BAZEL'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == *"//packages/activity:preview"* ]]
[[ $(cat source.txt) == published && ! -e local.txt ]]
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
  printf 'fixture\n' > "$artifact/$name"
done
BAZEL
chmod +x "$work/bin/bazelisk"

[[ $(bash "$script" "$expected") == "$expected" ]]
release="$XDG_STATE_HOME/legion-activity-preview/releases/$expected"
[[ $(cat "$release/REVISION") == "$expected" && -x "$release/activity-server" ]]
[[ $(cat source.txt) == unpublished && -e local.txt ]]
[[ ! -e "$XDG_STATE_HOME/legion-activity-preview/current" ]]

# A branch with no merge has no second parent. It must not stage a substitute.
if bash "$script" "$expected" --merged-pr "$expected"; then
  printf 'Staging a nonexistent second parent succeeded.\n' >&2
  exit 1
fi
git checkout -q -b reviewed "$expected"
git -c user.name=Test -c user.email=test@example.invalid -c commit.gpgsign=false commit --quiet --allow-empty -m reviewed
reviewed=$(git rev-parse HEAD)
git checkout -q INFRA-9398/activity-v4
git -c user.name=Test -c user.email=test@example.invalid -c commit.gpgsign=false merge --quiet --no-ff reviewed -m merge
merged=$(git rev-parse HEAD)
git push -q origin INFRA-9398/activity-v4
[[ $merged != "$reviewed" && $(bash "$script" "$merged" --merged-pr "$reviewed") == "$reviewed" ]]
[[ $(bash "$script" "$merged") == "$merged" ]]
[[ $(cat "$XDG_STATE_HOME/legion-activity-preview/releases/$reviewed/REVISION") == "$reviewed" ]]
if bash "$script" "$expected" || bash "$script" "$merged" --merged-pr "$expected"; then
  printf 'Staging accepted a moved tip or a different reviewed revision.\n' >&2
  exit 1
fi
printf '# changed\n' >> "$XDG_STATE_HOME/legion-activity-preview/releases/$merged/activity-server"
if bash "$script" "$merged"; then
  printf 'Staging reused an executable that did not match the build record.\n' >&2
  exit 1
fi
printf 'PASS: staged exact pushed revisions and rejected a moved tip, wrong merge parent, and changed artifact\n'
