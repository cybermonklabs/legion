#!/usr/bin/env bash
set -euo pipefail
mode=${1:?red or green}
source=${2:?exact source}
head=$(git rev-parse HEAD)
git fetch --deepen=6 --filter=blob:none --no-tags origin "$head"
seed=$(git rev-parse HEAD~3)
fault=$(git rev-parse HEAD~2)
[[ $(git rev-parse "$seed^") == "$source" ]]
[[ $mode == red || $mode == green ]]
printf 'mode=%s source=%s seed=%s fault=%s head=%s\n' "$mode" "$source" "$seed" "$fault" "$head"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
node_modules/.bin/biome --version
scripts/node_modules/@biomejs/biome/bin/biome --version

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin"
export CHECKED_DIFF_REAL_GIT=$(command -v git)
export CHECKED_DIFF_TRACE="$scratch/git.log"
export CHECKED_DIFF_SEED=$seed
cat > "$scratch/bin/git" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ ${1-} == diff && ${2-} == --name-only ]]; then
  case ${3-} in
    --relative)
      [[ $# == 5 && $4 == --diff-filter=ACMR && $5 == "$CHECKED_DIFF_SEED...HEAD" ]] || exit 97
      shape=old
      ;;
    -z)
      [[ $# == 10 && $4 == --no-renames && $5 == --diff-filter=ACMT && $6 == "$CHECKED_DIFF_SEED" &&
        $7 == HEAD && $8 == -- && $9 == packages/dispatch/web/src && ${10} == packages/proof-editor/src &&
        ${GIT_NO_LAZY_FETCH-} == 1 ]] || exit 97
      shape=new
      ;;
    *) exit 97 ;;
  esac
  action=forward
  if [[ $CHECKED_DIFF_MODE == fail ]]; then action=exit-128; fi
  {
    printf 'matched shape=%s action=%s GIT_NO_LAZY_FETCH=%s argv:' "$shape" "$action" "${GIT_NO_LAZY_FETCH-unset}"
    printf ' %q' "$@"
    printf '\n'
  } >> "$CHECKED_DIFF_TRACE"
  if [[ $action == exit-128 ]]; then
    printf '%s\n' 'fatal: checked-diff control refused to enumerate names' >&2
    exit 128
  fi
fi
exec "$CHECKED_DIFF_REAL_GIT" "$@"
SH
chmod +x "$scratch/bin/git"

checker=.github/scripts/check-biome-tree.sh
run() {
  local label=$1
  shift
  : > "$CHECKED_DIFF_TRACE"
  status=0
  "$@" > "$scratch/$label.log" 2>&1 || status=$?
  printf '\ncase=%s exit=%s\n' "$label" "$status"
  grep -E '^Checked |^check-biome-tree:|^fatal: checked-diff|/-checked diff proof\.css:|design/spacing|fs/io|checked-diff-(seed|delete)\.css' "$scratch/$label.log" || :
  cat "$CHECKED_DIFF_TRACE"
}
require() {
  if ! "$@"; then
    printf 'assertion failed:' >&2; printf ' %q' "$@" >&2; printf '\n' >&2
    exit 1
  fi
}
run injected env -u CI_COMPARISON_KIND LEGION_BASE_SHA="$seed" PATH="$scratch/bin:$PATH" CHECKED_DIFF_MODE=fail "$checker" --design
if [[ $mode == red ]]; then
  require grep -Fq 'matched shape=old action=exit-128' "$CHECKED_DIFF_TRACE"
  require test "$status" -eq 0
  require grep -Fq "design lint not applicable (base=$seed, files=0)" "$scratch/injected.log"
  echo 'Observed regression: failing Git diff looked like an empty verified scope.'
  exit 0
fi
require grep -Fq 'matched shape=new action=exit-128 GIT_NO_LAZY_FETCH=1' "$CHECKED_DIFF_TRACE"
require test "$status" -eq 2
require grep -Fq 'fatal: checked-diff control refused to enumerate names' "$scratch/injected.log"
require grep -Fq "could not list changed design files from base $seed (git diff exited 128)" "$scratch/injected.log"
if grep -q 'design lint not applicable' "$scratch/injected.log"; then exit 1; fi

old_path=packages/proof-editor/src/checked-diff-seed.css
deleted_path=packages/proof-editor/src/checked-diff-delete.css
new_path='packages/proof-editor/src/-checked diff proof.css'
printf 'Added and deleted paths in the same committed comparison:\n'
changes=$(git diff --name-status --no-renames "$seed" "$fault" -- packages/proof-editor/src)
printf '%s\n' "$changes"
[[ $changes == $'A\t'"$new_path"$'\nD\t'"$deleted_path"$'\nD\t'"$old_path" ]]
old_blob=$(git rev-parse "$seed:$old_path")
require_missing_old_blob() {
  git rev-list --objects --missing=print "$seed" -- "$old_path" > "$scratch/seed-objects"
  require grep -Fx "?$old_blob" "$scratch/seed-objects"
}
echo 'Deleted seed blob must be missing before the check:'
require_missing_old_blob
run changed env -u CI_COMPARISON_KIND LEGION_BASE_SHA="$seed" PATH="$scratch/bin:$PATH" CHECKED_DIFF_MODE=forward "$checker" --design
require grep -Fq 'matched shape=new action=forward GIT_NO_LAZY_FETCH=1' "$CHECKED_DIFF_TRACE"
require test "$(wc -l < "$CHECKED_DIFF_TRACE")" -eq 1
require test "$status" -eq 1
require grep -Fq "$new_path:3:" "$scratch/changed.log"
require grep -Fq 'design/spacing' "$scratch/changed.log"
require grep -Fq "design lint base=$seed, files=1" "$scratch/changed.log"
if grep -F -e "$old_path" -e "$deleted_path" -e 'fs/io' "$scratch/changed.log"; then exit 1; fi
echo 'Deleted seed blob must still be missing after the check:'
require_missing_old_blob
echo 'Independent rename detection, after the no-fetch check:'
renames=$(git diff --name-status -M "$seed" "$fault" -- packages/proof-editor/src)
printf '%s\n' "$renames"
require grep -Fxq $'D\t'"$deleted_path" <<< "$renames"
require grep -Eq '^R[0-9]+[[:space:]]' <<< "$renames"
require grep -Fq $'\t'"$old_path"$'\t'"$new_path" <<< "$renames"

run empty env -u CI_COMPARISON_KIND LEGION_BASE_SHA="$head" "$checker" --design
require test "$status" -eq 0
require grep -Fq "design lint not applicable (base=$head, files=0)" "$scratch/empty.log"
run filtered env -u CI_COMPARISON_KIND LEGION_BASE_SHA="$fault" "$checker" --design
require test "$status" -eq 0
require grep -Fq "design lint not applicable (base=$fault, files=0)" "$scratch/filtered.log"
run disabled env -u LEGION_BASE_SHA CI_COMPARISON_KIND=none PATH="$scratch/bin:$PATH" CHECKED_DIFF_MODE=fail "$checker" --design
require test "$status" -eq 0
require test ! -s "$CHECKED_DIFF_TRACE"
require grep -Fq 'design lint not applicable (base=none, files=0)' "$scratch/disabled.log"
run unavailable env -u CI_COMPARISON_KIND LEGION_BASE_SHA=0000000000000000000000000000000000000001 "$checker" --design
require test "$status" -eq 2
require grep -Fq 'names no commit this checkout holds' "$scratch/unavailable.log"
run missing env -u CI_COMPARISON_KIND -u LEGION_BASE_SHA "$checker" --design
require test "$status" -eq 2
require grep -Fq 'requires LEGION_BASE_SHA' "$scratch/missing.log"
echo 'All checked-diff controls matched.'
