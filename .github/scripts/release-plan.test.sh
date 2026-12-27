#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/repo/widget/.changes/unreleased"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[[ "$1" == api && "$2" == repos/example/project/releases/tags/* && "$3" == --jq ]] || exit 2
tag=${2##*/}
case $(awk -v tag="$tag" '$1 == tag { print $2 }' "$RELEASE_TAGS") in
  public) echo public ;;
  draft) echo unpublished ;;
  *) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
SH
chmod +x "$work/bin/gh"
cd "$work/repo"
git init -q -b main
git config user.name Release
git config user.email release@example.invalid
git config commit.gpgsign false
git config tag.gpgSign false
cat > widget/.changie.yaml <<'YAML'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
changeFormat: '- {{.Body}}'
kinds:
  - label: Added
    auto: minor
  - label: Fixed
    auto: patch
YAML
git add widget
git commit -qm initial
git tag widget-v1.0.0
printf 'kind: Fixed\nbody: Retain this fragment from the earlier push\n' > widget/.changes/unreleased/older.yaml
git add widget
git commit -qm 'fix: first push'
git tag widget-v1.0.1
printf 'kind: Added\nbody: Include this fragment from the newer push\n' > widget/.changes/unreleased/newer.yaml
git add widget
git commit -qm 'feat: second push'
printf '%s\n' 'widget-v1.0.0 public' > "$work/releases"
plan() {
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$root/release-plan.sh" widget-v widget "$work/notes.md" -- widget
}
result=$(plan)
grep -qx 'version=1.1.0' <<< "$result"
grep -qx -- '- Retain this fragment from the earlier push' "$work/notes.md"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
printf '%s\n' 'widget-v1.0.1 draft' >> "$work/releases"
result=$(plan)
grep -qx 'previous=1.0.0' <<< "$result"
grep -qx -- '- Retain this fragment from the earlier push' "$work/notes.md"
printf '%s\n' 'widget-v1.0.0 public' 'widget-v1.0.1 public' > "$work/releases"
result=$(plan)
grep -qx 'previous=1.0.1' <<< "$result"
! grep -qF 'Retain this fragment from the earlier push' "$work/notes.md" || exit 1
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
[[ "$*" = 'view --json --prefer-online example version' ]] || exit 2
echo '"1.1.0"'
SH
chmod +x "$work/bin/npm"
result=$(
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --npm example -- widget
)
grep -qx 'version=1.1.1' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"

# The first push wrote its image's Git tag but did not publish its release.
git tag widget-v1.1.0
result=$(plan)
grep -qx 'version=1.1.0' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
result=$(
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$root/release-plan.sh" widget-v widget "$work/notes.md" --npm example -- widget
)
grep -qx 'version=1.1.0' <<< "$result"
echo 'PASS: a retry keeps the npm version reserved for its own source'

printf 'kind: Fixed\nbody: Preserve the fragment from the next push too\n' > widget/.changes/unreleased/next.yaml
git add widget
git commit -qm 'fix: next push after the interrupted release'
result=$(plan)
grep -qx 'version=1.1.1' <<< "$result"
grep -qx 'previous=1.0.1' <<< "$result"
grep -qx -- '- Include this fragment from the newer push' "$work/notes.md"
grep -qx -- '- Preserve the fragment from the next push too' "$work/notes.md"
echo 'PASS: only public releases bound the version and notes'

mkdir -p "$work/repo/worker"
printf 'original tool\n' > worker/tool
git add worker
git commit -qm 'chore: baseline worker'
git tag legion-v2.0.0
printf '%s\n' 'legion-v2.0.0 public' > "$work/releases"
release_tools="$work/release-tools"
mkdir "$release_tools"
cp "$root/release-plan.sh" "$root/release-bump.sh" "$release_tools"
cat > "$release_tools/worker-inputs.py" <<'PY'
import subprocess
import sys

diff = subprocess.check_output(["git", "diff", "--name-only", *sys.argv[1:], "--", "worker/"])
print("changed=true" if diff else "changed=false")
PY
worker_plan() {
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project RELEASE_TAGS="$work/releases" \
    bash "$release_tools/release-plan.sh" legion-v widget "$work/notes.md" --worker-inputs -- widget
}
printf 'unrelated\n' > NOTES.md
git add NOTES.md
git commit -qm 'docs: update notes'
result=$(worker_plan)
grep -qx 'skip=true' <<< "$result"

printf 'package test\n' > widget/widget_test.go
git add widget/widget_test.go
git commit -qm 'fix: correct the daemon test fixture'
result=$(worker_plan)
grep -qx 'skip=true' <<< "$result"
echo 'PASS: an excluded daemon test does not release the worker, even in a fix commit'

printf 'changed tool\n' > worker/tool
git add worker/tool
git commit -qm 'chore: install a different worker tool'
tool_source=$(git rev-parse HEAD)
printf 'more unrelated work\n' >> NOTES.md
git add NOTES.md
git commit -qm 'docs: publish new notes'
result=$(worker_plan)
grep -qx 'version=2.0.1' <<< "$result"
grep -qx 'previous=2.0.0' <<< "$result"

git remote add origin "$work/repo"
newer=$(git rev-parse main)
source_is_current() {
  env GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$1" \
    bash "$root/release-current-source.sh" legion-v
}
test "$(source_is_current "$tool_source")" = current=true
test "$(source_is_current "$newer")" = current=true

git tag legion-envoy-v7.0.1
printf '%s\n' 'legion-envoy-v7.0.1 public' >> "$work/releases"
test "$(source_is_current "$tool_source")" = current=true

git tag pi-envoy-v2.0.1
test "$(source_is_current "$tool_source")" = current=true
test "$(GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$tool_source" \
  bash "$root/release-current-source.sh" pi-envoy-v)" = current=false
echo 'PASS: a newer npm reservation fences its own package and leaves the worker eligible'

git tag legion-v2.0.1
test "$(source_is_current "$tool_source")" = current=false
test "$(source_is_current "$newer")" = current=true
git switch --detach --quiet "$tool_source"
result=$(worker_plan)
grep -qx 'version=2.0.2' <<< "$result"
grep -qx 'previous=2.0.0' <<< "$result"
echo 'PASS: a newer reservation fences older publication without counting as shipped inputs'
printf '%s\n' 'legion-v2.0.0 public' 'legion-v2.0.1 public' > "$work/releases"
result=$(worker_plan)
grep -qx 'skip=true' <<< "$result"
grep -qx 'previous=2.0.1' <<< "$result"
echo 'PASS: only changed worker inputs require a patch, and older sources cannot advance a released worker'

git switch --quiet main
git tag legion-v2.3.0
printf 'another change\n' >> worker/tool
git commit -qam 'chore: change the worker again'
result=$(worker_plan)
grep -qx 'version=2.3.1' <<< "$result"
grep -qx 'previous=2.0.1' <<< "$result"
echo 'PASS: a new source advances beyond a higher interrupted reservation without moving the notes boundary'

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
case "$*" in
  'api repos/{owner}/{repo}/actions/runs/23') cat "$RETRY/run" ;;
  'api repos/{owner}/{repo}/commits/main --jq .sha') git rev-parse main ;;
  'run rerun 23 --failed') echo retry >> "$RETRY/writes" ;;
  *) exit 2 ;;
esac
SH
retry() {
  env PATH="$work/bin:$PATH" RETRY="$work" bash "$root/release-retry.sh" 23
}
run_record() {
  jq -n --arg sha "$1" --arg event "$2" \
    '{head_sha:$sha,head_branch:"main",path:".github/workflows/release.yaml",event:$event,status:"completed",conclusion:"failure"}' > "$work/run"
}
run_record "$(git rev-parse HEAD)" push
if retry; then exit 1; fi
mkdir -p .github/scripts
cp "$root/release-retry.sh" .github/scripts/
git add .github/scripts
git commit -qm 'install the retry gate'
if retry; then exit 1; fi
run_record "$(git rev-parse HEAD)" workflow_dispatch
if retry; then exit 1; fi
test ! -e "$work/writes"
run_record "$(git rev-parse HEAD)" push
retry
test "$(<"$work/writes")" = retry
echo 'PASS: only failed jobs of the post-cutover main push are eligible for retry'

test "$(source_is_current "$tool_source")" = current=false
git remote set-url origin "$work/no-such-repo"
if source_is_current "$tool_source"; then
  echo 'A failed main read must not admit a release.' >&2
  exit 1
fi
echo 'PASS: newer work can enter the release lock before earlier work without admitting the earlier source'
