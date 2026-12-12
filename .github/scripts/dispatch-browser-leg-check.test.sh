#!/usr/bin/env bash
# Tests for dispatch-browser-leg-check.sh, the two checks each shard and alone leg of
# .github/workflows/dispatch-browser.yaml makes at its end: mode own (the leg's own blob report
# and row lists artifacts, its printed count and its blob's rows) and mode rows (every owed shard
# leg's row lists, compared through packages/dispatch/e2e/tools/leg-rows.ts). Beside them, the
# B rows run the real suite scripts and hold that a failed row fails its leg.
#
# The fixtures are answers of the real system, kept under
# .github/scripts/testdata/dispatch-browser-leg-check/ and trimmed with jq to the fields the
# scripts read; each case changes one field of one of them.
# The jobs' name fields use shard-share/alone-share in place of shard/alone: these captures
# predate the matrix jobs' renaming. All other captured fields are unchanged.
#
# - F1, jobs-46179591750-attempt-1.json and jobs-46179591750-attempt-2.json: run 46179591750 of
#   ci.yaml, a pull request labelled full-ci that ran dispatch-browser and dispatch-browser-pr
#   together, 122 jobs, read with GET repos/cybermonklabs/legion/actions/runs/46179591750/attempts/N/jobs?per_page=30&page=P
#   for pages 1 to 5 at attempts 1 and 2, on 2026-12-04T13:24:09Z, through curl with the broker's
#   GITHUB_READ, one page a request, kept as the array the paginated slurped read gives.
# - F2, jobs-42468236584-attempt-6.json: run 42468236584, the same route at attempt 6, pages 1
#   and 2, read at the same time the same way.
# - F3, artifacts-46179591750-per-page-60.json: GET repos/cybermonklabs/legion/actions/runs/46179591750/artifacts?per_page=60&page=P,
#   pages 1 and 2 (60 and 40 artifacts), read on 2026-12-04T13:24:09Z the same way.
# - F4, report-shard-1.zip, report-shard-1-short.zip, report-alone-webkit-alone.zip and
#   report-shard-1-failed.zip: Playwright 1.64.1 blob reports, written in a scratch directory
#   holding only @playwright/test 1.64.1 (bun add @playwright/test@1.64.1) by
#   PLAYWRIGHT_BLOB_OUTPUT_DIR="$PWD/blob" PLAYWRIGHT_BLOB_OUTPUT_NAME=NAME.zip bunx playwright test --config three.config.ts --reporter=list,blob
#   (two.config.ts for the short one, failed.config.ts for the failed one), on 2026-12-04.
# - F5, jobs-47334100254-attempt-1-in-progress.json: run 47334100254 of ci.yaml, attempt 1, read
#   on 2026-12-04T13:24:17Z, and jobs-47337160464-attempt-1-queued.json: run 47337160464 of
#   ci.yaml, attempt 1, read on 2026-12-04T13:33:05Z, both with the route of F1, every page,
#   found by listing GET repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?status=in_progress&per_page=30
#   (and status=queued).
#
# Each own and rows case stages a fixture root of its own: .github/scripts holding a copy of the
# script under test, of dispatch-browser-run-reads.sh and gh-read.sh, and a stand-in fetch that
# records each artifact name it is handed and copies the files the case staged; the workflow
# file copied from this tree; and bin/ with a stand-in gh, the real yq, bun and bunx. PATH is that
# bin/ and a mirror of this host's PATH without gh and yq, so no case reaches the network and a
# tool taken out of bin/ is gone. A tree without the script under test still runs every case:
# the drive records a failed run and the case's checks fail by name.
#
# The drive sets the script's visibility window, DISPATCH_BROWSER_LEG_CHECK_VISIBILITY_SECONDS, to
# $visibility, which new_fx sets to 0, so a case decides on its first read of each list. A case of
# the window sets 3 after new_fx: its first read then has two seconds at least to end before the
# window's one re-read, at its close.
#
# Run from anywhere: .github/scripts/dispatch-browser-leg-check.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
data="$script_dir/testdata/dispatch-browser-leg-check"
leg_check="$script_dir/dispatch-browser-leg-check.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

f1a1="$data/jobs-46179591750-attempt-1.json"
f1a2="$data/jobs-46179591750-attempt-2.json"
f2a6="$data/jobs-42468236584-attempt-6.json"
f3="$data/artifacts-46179591750-per-page-60.json"
f5run="$data/jobs-47334100254-attempt-1-in-progress.json"
f5queued="$data/jobs-47337160464-attempt-1-queued.json"
real_yq=$(type -P yq) || { echo "dispatch-browser-leg-check.test.sh needs yq on PATH" >&2; exit 1; }
real_bun=$(type -P bun) || { echo "dispatch-browser-leg-check.test.sh needs bun on PATH" >&2; exit 1; }
real_bunx=$(type -P bunx) || { echo "dispatch-browser-leg-check.test.sh needs bunx on PATH" >&2; exit 1; }

# The mirror of PATH without gh and yq: one link per command name, the first on PATH.
sys="$work/sys"
mkdir -p "$sys"
IFS=: read -r -a path_dirs <<<"$PATH"
for d in "${path_dirs[@]}"; do
  [ -d "$d" ] || continue
  find "$d" -maxdepth 1 \( -type f -o -type l \) -perm -u+x -printf '%f\n' 2>/dev/null |
    while IFS= read -r n; do
      case $n in gh | yq) continue ;; esac
      [ -e "$sys/$n" ] || [ -L "$sys/$n" ] || ln -s "$d/$n" "$sys/$n"
    done
done

# The stand-in gh: --version, the rate_limit read of gh-read.sh (answered 0, no budget spent),
# the jobs route (the case's jobs, paged by the route's per_page) and the artifacts route (the
# pages the fixture holds). It records each api call in gh/calls and refuses a route on demand.
# An artifact that gh/unlisted.json maps to N is left out of the first N answers of the artifacts
# route, as GitHub's list leaves out an upload that has just finalized.
cat > "$work/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
fx=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
if [ "${1:-}" = --version ]; then
  echo "gh version 2.98.0 (stand-in)"
  exit 0
fi
if [ "${1:-}" = api ] && [ "${2:-}" = rate_limit ]; then
  echo 0
  exit 0
fi
printf '%s\n' "$*" >> "$fx/gh/calls"
route=${*: -1}
paginate=false
slurp=false
for a in "$@"; do
  case $a in --paginate) paginate=true ;; --slurp) slurp=true ;; esac
done
case $route in
  */jobs\?*)
    if [ -f "$fx/gh/refuse-jobs" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    per=$(sed -n 's/.*[?&]per_page=\([0-9][0-9]*\).*/\1/p' <<<"$route")
    jq -c --argjson per "${per:-30}" '[.[].jobs[]] | length as $t
      | [range(0; [$t, 1] | max; $per) as $at | {total_count: $t, jobs: .[$at:$at + $per]}]' \
      "$fx/gh/jobs.json" > "$fx/gh/pages"
    ;;
  */artifacts\?*)
    if [ -f "$fx/gh/refuse-artifacts" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    if [ -f "$fx/gh/first-page-only" ]; then pages='.[:1]'; else pages='.'; fi
    read_no=$(grep -c '/artifacts?' "$fx/gh/calls")
    jq -c --argjson k "$read_no" --slurpfile unlisted "$fx/gh/unlisted.json" \
      "map(.artifacts |= map(select((\$unlisted[0][.name] // 0) < \$k))) | $pages" \
      "$fx/gh/artifacts.json" > "$fx/gh/pages"
    ;;
  *)
    echo "stand-in gh: no answer for $*" >&2
    exit 1
    ;;
esac
jq -c --argjson all "$paginate" --argjson slurp "$slurp" \
  'if $all then . else .[:1] end | if $slurp then . else .[] end' "$fx/gh/pages"
GH

cat > "$work/fetch" <<'FETCH'
#!/usr/bin/env bash
set -euo pipefail
fx=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
out=$1
name=$2
printf '%s\n' "$name" >> "$fx/fetch-calls"
if [ -f "$fx/fetch-fail/$name" ]; then
  echo "stand-in fetch: refused $name" >&2
  exit 1
fi
if [ ! -d "$fx/artifacts/$name" ]; then
  echo "stand-in fetch: no files staged for $name" >&2
  exit 1
fi
mkdir -p "$out"
cp -R "$fx/artifacts/$name/." "$out/"
FETCH

cat > "$work/bunx" <<'BUNX'
#!/usr/bin/env bash
set -euo pipefail
fx=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
printf '%s\n' "$*" >> "$fx/bunx-calls"
seen=false
for a in "$@"; do
  if [ "$a" = merge-reports ]; then seen=true; continue; fi
  if [ "$seen" = true ] && [ -d "$a" ]; then
    {
      echo "dir $a"
      find "$a" -mindepth 1 -maxdepth 1 -printf 'entry %f\n'
      find "$a" -mindepth 1 -maxdepth 1 -type f -exec sha256sum {} + | sed 's/ .*//; s/^/sha /'
    } >> "$fx/merge-dirs"
  fi
done
exec "$(cat "$fx/real-bunx")" "$@"
BUNX
chmod +x "$work/gh" "$work/fetch" "$work/bunx"

# new_fx: a fresh fixture root in $fx, answering F1 attempt 1 and F3 until the case says else.
new_fx() {
  fx=$(mktemp -d "$work/fx.XXXXXX")
  mkdir -p "$fx/.github/scripts" "$fx/.github/workflows" "$fx/bin" "$fx/gh" "$fx/artifacts" \
    "$fx/fetch-fail" "$fx/tmp" "$fx/lists" "$fx/runner-temp/leg-report/rows" \
    "$fx/runner-temp/leg-report/blob-report"
  if [ -f "$leg_check" ]; then cp "$leg_check" "$fx/.github/scripts/"; fi
  cp "$script_dir/dispatch-browser-run-reads.sh" "$script_dir/gh-read.sh" "$fx/.github/scripts/"
  cp "$work/fetch" "$fx/.github/scripts/dispatch-browser-fetch-artifact.sh"
  cp "$repo/.github/workflows/dispatch-browser.yaml" "$fx/.github/workflows/"
  cp "$work/gh" "$fx/bin/gh"
  ln -s "$real_yq" "$fx/bin/yq"
  ln -s "$real_bun" "$fx/bin/bun"
  ln -s "$real_bunx" "$fx/bin/bunx"
  printf '%s\n' "$real_bunx" > "$fx/real-bunx"
  : > "$fx/gh/calls"
  : > "$fx/fetch-calls"
  : > "$fx/bunx-calls"
  : > "$fx/merge-dirs"
  cp "$f1a1" "$fx/gh/jobs.json"
  cp "$f3" "$fx/gh/artifacts.json"
  echo '{}' > "$fx/gh/unlisted.json"
  visibility=0
}
use_bunx_wrapper() { rm -f "$fx/bin/bunx"; cp "$work/bunx" "$fx/bin/bunx"; }

# jq over a fixture file in place.
jq_in() {
  local file=$1
  shift
  jq "$@" "$file" > "$file.new"
  mv "$file.new" "$file"
}
# rows_from_blob <leg-attempt>...: a -rows- entry made from this caller's blob entry of that leg
# and attempt, its name changed, on the same page.
rows_from_blob() {
  local la
  for la in "$@"; do
    jq_in "$fx/gh/artifacts.json" --arg b "dispatch-browser-blob-$la" --arg r "dispatch-browser-rows-$la" \
      'map(.artifacts += [.artifacts[] | select(.name == $b) | .name = $r])'
  done
}
drop_artifact() { jq_in "$fx/gh/artifacts.json" --arg n "$1" 'map(.artifacts |= map(select(.name != $n)))'; }
# add_artifact <name> <created_at> <id>: an entry on the first page.
add_artifact() {
  jq_in "$fx/gh/artifacts.json" --arg n "$1" --arg c "$2" --argjson id "$3" \
    '.[0].artifacts += [{id: $id, name: $n, created_at: $c, expired: false}]'
}
# unlist <name> <reads>: the artifacts answer leaves <name> out of its first <reads> reads.
unlist() { jq_in "$fx/gh/unlisted.json" --arg n "$1" --argjson r "$2" '.[$n] = $r'; }
# set_job <job name> <jq update>: changes one job of this attempt's answer.
set_job() { jq_in "$fx/gh/jobs.json" --arg n "$1" "map(.jobs |= map(if .name == \$n then $2 else . end))"; }
drop_job() { jq_in "$fx/gh/jobs.json" --arg n "$1" 'map(.jobs |= map(select(.name != $n)))'; }
in_progress='.status = "in_progress" | .conclusion = null | .completed_at = null'

row() { printf '["chromium","e2e/file-%s.e2e.ts","row %s"]\n' "$1" "$1"; }
# good_lists <legs>: one selection of 2 x legs rows, each leg running its two, in $fx/lists.
good_lists() {
  local legs=$1 n k
  : > "$fx/lists/selection"
  for ((k = 1; k <= 2 * legs; k++)); do row "$k" >> "$fx/lists/selection"; done
  for ((n = 1; n <= legs; n++)); do
    cp "$fx/lists/selection" "$fx/lists/shard-$n.selection.jsonl"
    { row $((2 * n - 1)); row $((2 * n)); } > "$fx/lists/shard-$n.ran.jsonl"
  done
}
# stage_rows <job> <n> <attempt>: the files the rows artifact of that leg and attempt holds.
stage_rows() {
  local dir="$fx/artifacts/$1-rows-shard-$2-$3"
  mkdir -p "$dir"
  cp -R "$fx/lists/shard-$2.selection.jsonl" "$fx/lists/shard-$2.ran.jsonl" "$dir/"
  wc -l < "$fx/lists/shard-$2.ran.jsonl" | tr -d ' ' > "$dir/shard-$2.txt"
}
# own_leg <leg> <count> <zip>: this leg's count file and blob report.
own_leg() {
  printf '%s\n' "$2" > "$fx/runner-temp/leg-report/rows/$1.txt"
  cp "$data/$3" "$fx/runner-temp/leg-report/blob-report/report-$1.zip"
}
# this_shard <job> <n> <attempt>: this leg's rows directory as shard (n)'s suite leaves it, holding
# what that leg's rows artifact of that attempt holds, which names this leg to the rows mode.
this_shard() { cp -R "$fx/artifacts/$1-rows-shard-$2-$3/." "$fx/runner-temp/leg-report/rows/"; }

# drive <run id> <run attempt> <argument>...: the script under test from the fixture root.
drive() {
  local run=$1 attempt=$2
  shift 2
  set +e
  if [ -f "$fx/.github/scripts/dispatch-browser-leg-check.sh" ]; then
    out=$(cd "$fx" && env -u GITHUB_STEP_SUMMARY -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES \
      PATH="$fx/bin:$sys" TMPDIR="$fx/tmp" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID="$run" \
      GITHUB_RUN_ATTEMPT="$attempt" RUNNER_TEMP="$fx/runner-temp" GITHUB_WORKSPACE="$repo" \
      DISPATCH_BROWSER_LEG_CHECK_VISIBILITY_SECONDS="$visibility" GH_RETRY_SECONDS=0 \
      "$fx/.github/scripts/dispatch-browser-leg-check.sh" "$@" 2>&1)
    status=$?
  else
    out="dispatch-browser-leg-check.test.sh: this tree holds no dispatch-browser-leg-check.sh, so this drive ran nothing"
    status=127
  fi
  set -e
  if [ "$status" -ne 0 ] && [ "$status" -ne 1 ]; then echo "    (drive exited $status: ${out%%$'\n'*})"; fi
}
own() { drive 46179591750 "$1" own "$2" dispatch-browser; }
rows() { drive "${2:-46179591750}" "$1" rows "${3:-dispatch-browser}"; }

errors() { grep -c '::error' <<<"$out" || true; }
gh_calls() { grep -c . "$fx/gh/calls" || true; }
jobs_reads() { grep -c '/jobs?' "$fx/gh/calls" || true; }
artifact_reads() { grep -c '/artifacts?' "$fx/gh/calls" || true; }
fetches() { grep -c . "$fx/fetch-calls" || true; }
blob_file() { echo "$fx/runner-temp/leg-report/blob-report/report-$1.zip"; }
count_file() { echo "$fx/runner-temp/leg-report/rows/$1.txt"; }
compared() { grep -c '^using dispatch-browser[a-z-]*-rows-shard-' <<<"$out" || true; }
leg_rows_ran() { contains "$out" 'title=dispatch-browser leg rows'; }
re() { sed 's/[][\.*^$()]/\\&/g' <<<"$1"; }
# waited_at_least <regex> <seconds>: whether the one line of $out that <regex> matches says the leg
# waited that many seconds or more.
waited_at_least() {
  local s
  s=$(grep -- "$1" <<<"$out" | sed -n 's/.* after waiting \([0-9][0-9]*\) s.*/\1/p' || true)
  [[ $s =~ ^[0-9]+$ ]] && [ "$s" -ge "$2" ] && echo true || echo false
}

# complete_f1a1: F1 attempt 1 and F3, with a rows artifact for each leg, made from its
# blob entry, and six complete lists that agree.
complete_f1a1() {
  local n
  new_fx
  good_lists 6
  for n in 1 2 3 4 5 6; do
    rows_from_blob "shard-$n-1"
    stage_rows dispatch-browser "$n" 1
  done
}
# f1a2_base: F1 attempt 2 with shard (4) set back to before its upload, the five others carried
# with attempt 1's artifacts and lists; shard (4)'s attempt-1 artifact listed, its attempt-2 not.
f1a2_base() {
  local n
  new_fx
  cp "$f1a2" "$fx/gh/jobs.json"
  set_job 'dispatch-browser / shard-share (4)' "$in_progress"
  good_lists 6
  for n in 1 2 3 4 5 6; do
    rows_from_blob "shard-$n-1"
    stage_rows dispatch-browser "$n" 1
  done
  stage_rows dispatch-browser 4 2
}

# ---------------------------------------------------------------------------------------------
echo "case: O1 a complete shard leg passes and prints both counts"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1.zip
own 1 shard-1
check "exits 0" "$(is "$status" 0)"
check "prints the blob's rows against the printed count" \
  "$(contains "$out" "^leg shard-1: read $(re "$(blob_file shard-1)") (3 rows) against $(re "$(count_file shard-1)") (3 printed)")"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "reads this run's artifacts, every page" \
  "$(contains "$(cat "$fx/gh/calls")" '--paginate --slurp repos/o/r/actions/runs/46179591750/artifacts?per_page=100')"

echo "case: O2 a blob one row short of the printed count fails and names both counts"
complete_f1a1
own_leg shard-1 3 report-shard-1-short.zip
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "names both counts" \
  "$(contains "$out" "^::error::leg shard-1 blob report $(re "$(blob_file shard-1)") holds 2 rows, against 3 printed in $(re "$(count_file shard-1)")")"
rows 1
check "while the six lists are complete and agree: the comparison passes" "$(is "$status" 0)"
check "and compares six" "$(is "$(compared)" 6)"

echo "case: O3 the list holds this leg's blob of attempt 1 only, on attempt 2"
new_fx
add_artifact dispatch-browser-rows-shard-1-2 2026-11-28T20:05:00Z 15279900001
own_leg shard-1 3 report-shard-1.zip
own 2 shard-1
check "fails" "$(is "$status" 1)"
check "names the blob artifact of attempt 2" \
  "$(contains "$out" '^::error::leg shard-1 is missing its blob report artifact dispatch-browser-blob-shard-1-2 in run 46179591750 attempt 2')"
check "and not the rows artifact, which is listed" "$(is "$(contains "$out" 'missing its row lists artifact')" false)"

echo "case: O4 the rows artifact of this attempt is absent"
new_fx
own_leg shard-1 3 report-shard-1.zip
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" '^::error::leg shard-1 is missing its row lists artifact dispatch-browser-rows-shard-1-1 in run 46179591750 attempt 1')"
check "and not the blob artifact, which is listed" "$(is "$(contains "$out" 'missing its blob report artifact')" false)"

echo "case: O5 both artifacts absent"
new_fx
drop_artifact dispatch-browser-blob-shard-1-1
own_leg shard-1 3 report-shard-1.zip
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "names the blob artifact" "$(contains "$out" 'missing its blob report artifact dispatch-browser-blob-shard-1-1 ')"
check "and the rows artifact" "$(contains "$out" 'missing its row lists artifact dispatch-browser-rows-shard-1-1 ')"

echo "case: O6 the count file absent, empty or not a whole number"
for count in absent empty 3x; do
  new_fx
  rows_from_blob shard-1-1
  own_leg shard-1 3 report-shard-1.zip
  case $count in
    absent) rm "$(count_file shard-1)" ;;
    empty) : > "$(count_file shard-1)" ;;
    *) printf '%s\n' "$count" > "$(count_file shard-1)" ;;
  esac
  own 1 shard-1
  check "$count: fails" "$(is "$status" 1)"
  check "$count: cannot read its own count back" \
    "$(contains "$out" "^::error::leg shard-1 cannot read its own count back from $(re "$(count_file shard-1)")")"
done

echo "case: O7 a blob that is not a zip"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1.zip
echo "not a zip" > "$(blob_file shard-1)"
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "names the blob" "$(contains "$out" "^::error::leg shard-1 cannot read its blob report $(re "$(blob_file shard-1)")")"

echo "case: O8 an alone leg passes with no rows artifact, and fails with no blob artifact"
new_fx
own_leg alone-webkit-alone 3 report-alone-webkit-alone.zip
own 1 alone-webkit-alone
check "passes with no rows artifact" "$(is "$status" 0)"
check "naming no rows artifact" "$(is "$(contains "$out" 'row lists artifact')" false)"
drop_artifact dispatch-browser-blob-alone-webkit-alone-1
own 1 alone-webkit-alone
check "fails with no blob artifact" "$(is "$status" 1)"
check "naming it" \
  "$(contains "$out" '^::error::leg alone-webkit-alone is missing its blob report artifact dispatch-browser-blob-alone-webkit-alone-1 in run 46179591750 attempt 1')"

echo "case: O9 the artifacts read refused at each attempt of the ladder"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1.zip
touch "$fx/gh/refuse-artifacts"
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "with the failed-read line" \
  "$(contains "$out" "^::error::this run's artifacts could not be read: of GET repos/o/r/actions/runs/46179591750/artifacts?per_page=100, attempt 3, which decided the failure, answered HTTP 502; the ladder made 3 attempts, all on run attempt 1")"
check "which says it is not a failed row" \
  "$(contains "$out" 'This error is a failed read of the artifacts API, not a failed browser row')"
check "after three attempts" "$(is "$(gh_calls)" 3)"
check "and prints no other ::error:: line" "$(is "$(errors)" 1)"

echo "case: O10 another caller's artifacts of the same leg present and this caller's absent"
new_fx
drop_artifact dispatch-browser-blob-shard-1-1
add_artifact dispatch-browser-pr-rows-shard-1-1 2026-11-28T19:28:25Z 15277422395
own_leg shard-1 3 report-shard-1.zip
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "naming this caller's blob artifact" "$(contains "$out" 'missing its blob report artifact dispatch-browser-blob-shard-1-1 ')"
check "and this caller's rows artifact" "$(contains "$out" 'missing its row lists artifact dispatch-browser-rows-shard-1-1 ')"

echo "case: O11 a flaky row and a skipped row count once each"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1.zip
own 1 shard-1
check "passes" "$(is "$status" 0)"
check "reading 3 rows against 3 printed" "$(contains "$out" '(3 rows) against .* (3 printed)')"

echo "case: O12 the directory handed to merge-reports holds this leg's one zip"
new_fx
use_bunx_wrapper
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1.zip
# Another zip beside the leg's own, so a script that handed the blob directory over would read it.
cp "$data/report-shard-1.zip" "$fx/runner-temp/leg-report/blob-report/report-shard-2.zip"
own 1 shard-1
check "passes" "$(is "$status" 0)"
check "hands merge-reports one directory" "$(is "$(grep -c '^dir ' "$fx/merge-dirs" || true)" 1)"
check "holding one entry" "$(is "$(grep -c '^entry ' "$fx/merge-dirs" || true)" 1)"
check "which is this leg's zip" \
  "$(is "$(sed -n 's/^sha //p' "$fx/merge-dirs")" "$(sha256sum "$data/report-shard-1.zip" | sed 's/ .*//')")"
check "and not the blob report directory itself" \
  "$(is "$(grep -c "^dir $(re "$fx/runner-temp/leg-report/blob-report")/*\$" "$fx/merge-dirs" || true)" 0)"

echo "case: O13 gh --version or yq --version that does not run"
for tool in gh yq; do
  new_fx
  use_bunx_wrapper
  rows_from_blob shard-1-1
  own_leg shard-1 3 report-shard-1.zip
  rm -f "$fx/bin/$tool"
  mkdir "$fx/bin/$tool"
  own 1 shard-1
  check "$tool: fails" "$(is "$status" 1)"
  check "$tool: names the tool" \
    "$(contains "$out" "^::error::dispatch-browser-leg-check.sh cannot run $tool (--version failed): check container.volumes in .github/workflows/dispatch-browser.yaml")"
  check "$tool: makes no gh api call" "$(is "$(gh_calls)" 0)"
  check "$tool: fetches nothing and runs no bunx" "$(is "$(fetches)$(grep -c . "$fx/bunx-calls" || true)" 00)"
done

echo "case: O14 shard (2)'s own blob is on page 2 of F3"
new_fx
rows_from_blob shard-2-1
own_leg shard-2 3 report-shard-1.zip
own 1 shard-2
check "passes" "$(is "$status" 0)"
check "having asked for every page" "$(contains "$(cat "$fx/gh/calls")" '--paginate --slurp')"
touch "$fx/gh/first-page-only"
own 1 shard-2
check "fails when the stand-in answers page 1 alone" "$(is "$status" 1)"
check "naming the blob artifact on page 2" "$(contains "$out" 'missing its blob report artifact dispatch-browser-blob-shard-2-1 ')"

echo "case: O15 a blob with a row that failed on each attempt, beside a count of 3"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 3 report-shard-1-failed.zip
own 1 shard-1
check "passes" "$(is "$status" 0)"
check "reading 3 rows" "$(contains "$out" '(3 rows) against .* (3 printed)')"

echo "case: O16 a blob with more rows than the leg printed"
new_fx
rows_from_blob shard-1-1
own_leg shard-1 2 report-shard-1.zip
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "naming both counts" \
  "$(contains "$out" "^::error::leg shard-1 blob report $(re "$(blob_file shard-1)") holds 3 rows, against 2 printed in $(re "$(count_file shard-1)")")"

echo "case: own passes when its rows artifact is listed only from the second read, saying it waited"
new_fx
rows_from_blob shard-1-1
unlist dispatch-browser-rows-shard-1-1 1
own_leg shard-1 3 report-shard-1.zip
visibility=3
own 1 shard-1
check "passes" "$(is "$status" 0)"
check "having read the list twice" "$(is "$(artifact_reads)" 2)"
check "naming the artifact before it reads again" \
  "$(contains "$out" "^leg shard-1 waits for dispatch-browser-rows-shard-1-1 to be listed: reading this run's artifacts again")"
check "and saying how long it waited for it" \
  "$(waited_at_least '^leg shard-1: dispatch-browser-rows-shard-1-1 listed after waiting' "$visibility")"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: own fails naming its rows artifact that no read of the window lists, saying how long it waited"
new_fx
rows_from_blob shard-1-1
unlist dispatch-browser-rows-shard-1-1 99
own_leg shard-1 3 report-shard-1.zip
visibility=3
own 1 shard-1
check "fails" "$(is "$status" 1)"
check "naming the artifact" \
  "$(contains "$out" '^::error::leg shard-1 is missing its row lists artifact dispatch-browser-rows-shard-1-1 in run 46179591750 attempt 1')"
check "having read the list again" "$(is "$(artifact_reads)" 2)"
check "saying it waited the whole window" \
  "$(waited_at_least '^::error::leg shard-1 is missing its row lists artifact' "$visibility")"
check "and not naming the blob artifact, listed from the first read" \
  "$(is "$(contains "$out" 'blob report artifact')" false)"

# ---------------------------------------------------------------------------------------------
# B: the real suite scripts from a fixture root, under a stand-in bunx (and visual-run.sh) that
# prints the list reporter's count line and exits the case's status.
new_b() {
  b=$(mktemp -d "$work/b.XXXXXX")
  mkdir -p "$b/bin" "$b/.github/scripts" "$b/packages/dispatch/e2e" "$b/rt"
  printf '#!/usr/bin/env bash\necho "Running 3 tests using 4 workers"\nexit %s\n' "$1" > "$b/bin/bunx"
  printf '#!/usr/bin/env bash\necho "Running 3 tests using 1 worker"\nexit %s\n' "$1" > "$b/packages/dispatch/e2e/visual-run.sh"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$b/.github/scripts/dispatch-browser-samples.sh"
  chmod +x "$b/bin/bunx" "$b/packages/dispatch/e2e/visual-run.sh" "$b/.github/scripts/dispatch-browser-samples.sh"
}
suite() {
  set +e
  out=$(cd "$b/packages/dispatch" && PATH="$b/bin:$PATH" RUNNER_TEMP="$b/rt" GITHUB_WORKSPACE="$b" \
    "$script_dir/$1" "${@:2}" 2>&1)
  status=$?
  set -e
}

echo "case: B1 the shard suite with a failed row"
new_b 1
suite dispatch-browser-shard-suite.sh 1 full 100 6
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "and still writes the count, 3" "$(is "$(cat "$b/rt/leg-report/rows/shard-1.txt" 2>/dev/null || true)" 3)"

echo "case: B2 the shard suite with no failed row"
new_b 0
suite dispatch-browser-shard-suite.sh 1 full 100 6
check "exits 0" "$(is "$status" 0)"

echo "case: B3 the alone suite with a failed row"
new_b 1
suite dispatch-browser-alone-suite.sh webkit-alone 100
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "and still writes the count, 3" \
  "$(is "$(cat "$b/rt/leg-report/rows/alone-webkit-alone.txt" 2>/dev/null || true)" 3)"

echo "case: B4 the alone suite with no failed row"
new_b 0
suite dispatch-browser-alone-suite.sh webkit-alone 100
check "exits 0" "$(is "$status" 0)"

echo "case: B5 the visual suite whose visual-run.sh exits 1"
new_b 1
suite dispatch-browser-visual-suite.sh 100
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"

echo "case: B6 the visual suite whose visual-run.sh exits 0"
new_b 0
suite dispatch-browser-visual-suite.sh 100
check "exits 0" "$(is "$status" 0)"

# ---------------------------------------------------------------------------------------------
echo "case: C1 six complete lists that agree"
complete_f1a1
rows 1
check "passes" "$(is "$status" 0)"
check "prints leg-rows.ts's notice with the row count" \
  "$(contains "$out" 'the 6 shard legs read one selection of 12 rows and ran each of them on exactly one leg')"
check "names shard (2)'s artifact, id and attempt" \
  "$(contains "$out" '^using dispatch-browser-rows-shard-2-1 (id 15277392990, attempt 1)')"
check "and shard (4)'s" "$(contains "$out" '^using dispatch-browser-rows-shard-4-1 (id 15277622214, attempt 1)')"
c1_fetches=$(cat "$fx/fetch-calls")

echo "case: C10 the stand-in fetch is handed -rows- names alone"
check "six names" "$(is "$(grep -c . <<<"$c1_fetches" || true)" 6)"
check "each a -rows- name of this caller" \
  "$(is "$(grep -cv '^dispatch-browser-rows-shard-[1-6]-1$' <<<"$c1_fetches" || true)" 0)"
check "never a -blob- name" "$(is "$(grep -c -- '-blob-' <<<"$c1_fetches" || true)" 0)"

echo "case: C2 two legs ran row A, no leg ran row B"
complete_f1a1
{ row 1; row 3; } > "$fx/lists/shard-2.ran.jsonl"
stage_rows dispatch-browser 2 1
rows 1
check "fails" "$(is "$status" 1)"
check "naming A on two legs" "$(contains "$out" 'row 1 (on shard-1, shard-2)')"
check "and B on no leg" "$(contains "$out" 'rows of the selection ran on no leg: \[chromium\] › e2e/file-4.e2e.ts › row 4')"

echo "case: C3 a selection of 1,617 rows whose last file is on no leg"
complete_f1a1
seq 1 1616 | awk '{ printf "[\"chromium\",\"e2e/file-%d.e2e.ts\",\"row %d\"]\n", $1, $1 }' > "$fx/lists/selection"
printf '%s\n' '["chromium","e2e/last.e2e.ts","row 1617"]' >> "$fx/lists/selection"
for n in 1 2 3 4 5 6; do
  cp "$fx/lists/selection" "$fx/lists/shard-$n.selection.jsonl"
  awk -v n="$n" 'NR <= 1616 && (NR - 1) % 6 == n - 1' "$fx/lists/selection" > "$fx/lists/shard-$n.ran.jsonl"
  rm -rf "$fx/artifacts/dispatch-browser-rows-shard-$n-1"
  stage_rows dispatch-browser "$n" 1
done
check "the legs ran 1,616 of the 1,617" \
  "$(is "$(cat "$fx"/lists/shard-*.ran.jsonl | sort -u | wc -l | tr -d ' ')/$(wc -l < "$fx/lists/selection" | tr -d ' ')" 1616/1617)"
rows 1
check "fails" "$(is "$status" 1)"
check "naming the row of the last file" \
  "$(contains "$out" '1 rows of the selection ran on no leg: \[chromium\] › e2e/last.e2e.ts › row 1617')"

echo "case: C4 two legs that read different selections"
complete_f1a1
head -n 11 "$fx/lists/selection" > "$fx/lists/shard-2.selection.jsonl"
stage_rows dispatch-browser 2 1
rows 1
check "fails" "$(is "$status" 1)"
check "naming the two selections" "$(contains "$out" 'shard-2 read a selection of 11 rows and shard-1 one of 12')"

echo "case: C5 a row outside the selection"
complete_f1a1
row 99 >> "$fx/lists/shard-3.ran.jsonl"
stage_rows dispatch-browser 3 1
rows 1
check "fails" "$(is "$status" 1)"
check "naming it" "$(contains "$out" '1 rows ran that the selection does not hold: \[chromium\] › e2e/file-99.e2e.ts › row 99')"

echo "case: C6 a rows artifact holding one of its two lists, and one whose list is a directory"
complete_f1a1
rm "$fx/artifacts/dispatch-browser-rows-shard-3-1/shard-3.ran.jsonl"
rows 1
check "one list: fails" "$(is "$status" 1)"
check "one list: names the leg and the file" "$(contains "$out" 'shard-3 wrote no row list (.*shard-3.ran.jsonl absent)')"
complete_f1a1
rm "$fx/artifacts/dispatch-browser-rows-shard-3-1/shard-3.ran.jsonl"
mkdir "$fx/artifacts/dispatch-browser-rows-shard-3-1/shard-3.ran.jsonl"
rows 1
check "a directory: fails" "$(is "$status" 1)"
check "a directory: names the leg and the file" "$(contains "$out" 'shard-3 could not read row list .*shard-3.ran.jsonl: ')"
check "a directory: no stack trace" "$(is "$(contains "$out" '^ *at ')" false)"

echo "case: C7 the download of one artifact fails"
complete_f1a1
touch "$fx/fetch-fail/dispatch-browser-rows-shard-4-1"
rows 1
check "fails" "$(is "$status" 1)"
check "naming the artifact" "$(contains "$out" '^::error::failed to download rows artifact dispatch-browser-rows-shard-4-1')"

echo "case: C8 the jobs read, or the artifacts read, refused at each attempt of the ladder"
complete_f1a1
touch "$fx/gh/refuse-jobs"
rows 1
check "jobs: fails" "$(is "$status" 1)"
check "jobs: with the failed-read line" "$(contains "$out" "^::error::this run's jobs could not be read")"
check "jobs: not a failed row" "$(contains "$out" 'not a failed browser row')"
check "jobs: fetches nothing" "$(is "$(fetches)" 0)"
complete_f1a1
touch "$fx/gh/refuse-artifacts"
rows 1
check "artifacts: fails" "$(is "$status" 1)"
check "artifacts: with the failed-read line" "$(contains "$out" "^::error::this run's artifacts could not be read")"
check "artifacts: not a failed row" "$(contains "$out" 'This error is a failed read of the artifacts API, not a failed browser row')"
check "artifacts: fetches nothing" "$(is "$(fetches)" 0)"

echo "case: C9 another caller's -rows- artifacts present: not read"
complete_f1a1
for n in 1 2 3 4 5 6; do
  add_artifact "dispatch-browser-pr-rows-shard-$n-1" 2026-11-28T19:40:00Z $((900000 + n))
done
rows 1
check "passes" "$(is "$status" 0)"
check "fetches none of them" "$(is "$(grep -c 'dispatch-browser-pr-' "$fx/fetch-calls" || true)" 0)"

echo "case: C11 one leg's ran list holds row A twice"
complete_f1a1
{ row 3; row 3; row 4; } > "$fx/lists/shard-2.ran.jsonl"
stage_rows dispatch-browser 2 1
rows 1
check "fails" "$(is "$status" 1)"
check "naming A and that leg" \
  "$(contains "$out" '1 rows ran more than once on one leg: \[chromium\] › e2e/file-3.e2e.ts › row 3 (on shard-2)')"

echo "case: C12 six rows artifacts, and the jobs list without shard (6)"
complete_f1a1
drop_job 'dispatch-browser / shard-share (6)'
row 3 >> "$fx/lists/shard-6.ran.jsonl"
stage_rows dispatch-browser 6 1
rows 1
check "fails" "$(is "$status" 1)"
check "naming shard (6)" \
  "$(contains "$out" "^::error::shard (6) is in dispatch-browser.yaml's shard matrix but absent from this attempt's jobs list (failed read of the jobs)")"
check "and compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

# unexpanded_shard_job <caller> <conclusion>: dispatch-browser's six shard legs taken out of this
# attempt's jobs, and <caller>'s shard job listed once, completed with <conclusion>, under its
# unexpanded name, as run 48922118415 attempt 1 lists the full caller's shard job that its `if:`
# skipped on a pull request: `dispatch-browser / shard-share (${{ matrix.shard }})`, completed,
# skipped, and no `dispatch-browser / shard-share (<n>)`.
unexpanded_shard_job() {
  local n
  for n in 1 2 3 4 5 6; do drop_job "dispatch-browser / shard-share ($n)"; done
  jq_in "$fx/gh/jobs.json" --arg n "$1 / shard-share (\${{ matrix.shard }})" --arg c "$2" \
    '.[0].jobs += [{id: 999903, name: $n, status: "completed", conclusion: $c,
      started_at: "2026-11-28T19:11:08Z", completed_at: "2026-11-28T19:11:08Z",
      created_at: "2026-11-28T19:11:08Z", run_attempt: 1}]'
}
absent_errors() {
  grep -c "^::error::shard ([1-6]) is in dispatch-browser.yaml's shard matrix but absent from this attempt's jobs list (failed read of the jobs)$" <<<"$out" || true
}

echo "case: C13 the caller's whole shard job skipped, listed once under its unexpanded name"
complete_f1a1
unexpanded_shard_job dispatch-browser skipped
rows 1
check "exits 0" "$(is "$status" 0)"
check "saying in a ::notice:: that the shard job was skipped whole and nothing is compared" \
  "$(contains "$out" "^::notice::this attempt's jobs list holds "'dispatch-browser / shard-share (\${{ matrix.shard }})'" skipped, not expanded into legs: dispatch-browser skipped its whole shard job, so no shard leg is owed and this step compares nothing$")"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "reads the jobs once and no artifacts" "$(is "$(jobs_reads)/$(artifact_reads)" 1/0)"
check "and compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: C14 the unexpanded shard job of this caller ended failure, with no leg listed"
complete_f1a1
unexpanded_shard_job dispatch-browser failure
rows 1
check "fails" "$(is "$status" 1)"
check "naming each of the six legs absent from the jobs list" "$(is "$(absent_errors)" 6)"
check "and no notice that the shard job was skipped" \
  "$(is "$(contains "$out" 'skipped its whole shard job')" false)"
check "and compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: C15 another caller's unexpanded shard job skipped, and this caller's legs absent"
complete_f1a1
unexpanded_shard_job dispatch-browser-pr skipped
rows 1
check "fails" "$(is "$status" 1)"
check "naming each of the six legs absent from the jobs list" "$(is "$(absent_errors)" 6)"
check "and no notice that the shard job was skipped" \
  "$(is "$(contains "$out" 'skipped its whole shard job')" false)"
check "and compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

# ---------------------------------------------------------------------------------------------
echo "case: S1 six shard legs owed, each with a fresh rows artifact"
complete_f1a1
rows 1
check "passes" "$(is "$status" 0)"
check "compares the six" "$(is "$(compared)" 6)"

echo "case: S2 five fresh, shard (3) none, its job in_progress"
complete_f1a1
set_job 'dispatch-browser / shard-share (3)' "$in_progress"
drop_artifact dispatch-browser-rows-shard-3-1
rows 1
check "exits 0" "$(is "$status" 0)"
check "names shard (3) and its artifact" "$(contains "$out" '::notice::.*shard (3).*dispatch-browser-rows-shard-3-1')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S3 only shard (6) uploaded, the five others in_progress"
complete_f1a1
for n in 1 2 3 4 5; do
  set_job "dispatch-browser / shard-share ($n)" "$in_progress"
  drop_artifact "dispatch-browser-rows-shard-$n-1"
done
rows 1
check "exits 0" "$(is "$status" 0)"
for n in 1 2 3 4 5; do
  check "names shard ($n)" "$(contains "$out" "::notice::.*shard ($n)")"
done
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S4 all six uploaded, shard (6) first and the alone leg last"
complete_f1a1
jq_in "$fx/gh/artifacts.json" 'map(.artifacts |= map(if .name == "dispatch-browser-rows-shard-6-1" then .created_at = "2026-11-28T19:23:00Z" else . end))'
rows 1
check "the alone leg's comparison compares the six" "$(is "$status/$(compared)" 0/6)"

echo "case: S5 F5's shape, two legs in_progress, all six uploaded"
s5_fx() {
  local n
  new_fx
  cp "$f5run" "$fx/gh/jobs.json"
  echo '[{"total_count": 0, "artifacts": []}]' > "$fx/gh/artifacts.json"
  good_lists 6
  for n in 1 2 3 4 5 6; do
    add_artifact "dispatch-browser-pr-rows-shard-$n-1" 2026-12-04T13:24:1${n}Z $((960000 + n))
    stage_rows dispatch-browser-pr "$n" 1
  done
}
s5_fx
rows 1 47334100254 dispatch-browser-pr
first_status=$status first_using=$(grep '^using ' <<<"$out" || true)
rows 1 47334100254 dispatch-browser-pr
check "both pass" "$(is "$first_status/$status" 0/0)"
check "both compare the same six artifact ids" \
  "$(is "$(grep -c . <<<"$first_using" || true)/$(is "$first_using" "$(grep '^using ' <<<"$out" || true)")" 6/true)"
s5_fx
{ row 1; row 3; } > "$fx/lists/shard-2.ran.jsonl"
stage_rows dispatch-browser-pr 2 1
rows 1 47334100254 dispatch-browser-pr
first_status=$status first_errors=$(grep '::error' <<<"$out" || true)
rows 1 47334100254 dispatch-browser-pr
check "with C2's lists both fail" "$(is "$first_status/$status" 1/1)"
check "with the same text" \
  "$(is "$([ -n "$first_errors" ] && is "$first_errors" "$(grep '::error' <<<"$out" || true)")" true)"

echo "case: S6 F1 attempt 2 with shard (4) set back to before its upload"
f1a2_base
rows 2
check "exits 0" "$(is "$status" 0)"
check "names shard (4)" "$(contains "$out" '::notice::.*shard (4).*dispatch-browser-rows-shard-4-2')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S7 as S6, with shard (4)'s attempt-2 artifact"
f1a2_base
rows_from_blob shard-4-2
rows 2
check "passes" "$(is "$status" 0)"
check "compares attempt 2 of shard (4)" "$(contains "$out" '^using dispatch-browser-rows-shard-4-2 (id 15279041334, attempt 2)')"
check "and attempt 1 of the five" "$(is "$(grep -c '^using dispatch-browser-rows-shard-[12356]-1 (id [0-9]*, attempt 1)' <<<"$out" || true)" 5)"

echo "case: S8 attempt 2, shard (2) and shard (5) run again, only shard (2) uploaded"
f1a2_base
rows_from_blob shard-4-2
set_job 'dispatch-browser / shard-share (4)' '.status = "completed" | .conclusion = "success"'
set_job 'dispatch-browser / shard-share (2)' '.started_at = "2026-11-28T19:53:30Z"'
set_job 'dispatch-browser / shard-share (5)' "$in_progress | .started_at = \"2026-11-28T19:53:31Z\""
add_artifact dispatch-browser-rows-shard-2-2 2026-11-28T20:03:00Z 15279300001
stage_rows dispatch-browser 2 2
rows 2
check "exits 0" "$(is "$status" 0)"
check "names shard (5)" "$(contains "$out" '::notice::.*shard (5)')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S9 attempt 2, shard (5) runs again and never uploads"
f1a2_base
rows_from_blob shard-4-2
set_job 'dispatch-browser / shard-share (4)' '.status = "completed" | .conclusion = "success"'
set_job 'dispatch-browser / shard-share (5)' "$in_progress | .started_at = \"2026-11-28T19:53:31Z\""
for leg in one two; do
  rows 2
  check "leg $leg: exits 0 naming shard (5)" "$(is "$status/$(contains "$out" '::notice::.*shard (5)')" 0/true)"
  check "leg $leg: compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"
done

echo "case: S10 the jobs list over five pages (F1), the artifacts list over two (F3)"
complete_f1a1
rows 1
check "passes" "$(is "$status" 0)"
check "reads every page of both" \
  "$(is "$(grep -c -- '--paginate --slurp' "$fx/gh/calls" || true)" 2)"
check "finds the artifact on page 2" "$(contains "$out" '^using dispatch-browser-rows-shard-2-1 ')"
check "and owes the six" "$(is "$(compared)" 6)"

echo "case: S11 the listing does not hold this leg's own rows artifact yet"
complete_f1a1
set_job 'dispatch-browser / shard-share (3)' "$in_progress"
drop_artifact dispatch-browser-rows-shard-3-1
this_shard dispatch-browser 3 1
rows 1
check "names itself among the legs not uploaded" "$(is "$status/$(contains "$out" '::notice::.*shard (3)')" 0/true)"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S12 shard legs skipped in the jobs list"
new_fx
good_lists 4
for n in 1 2 3 4; do
  rows_from_blob "shard-$n-1"
  stage_rows dispatch-browser "$n" 1
done
set_job 'dispatch-browser / shard-share (5)' '.conclusion = "skipped"'
set_job 'dispatch-browser / shard-share (6)' '.conclusion = "skipped"'
rows 1
check "owes nothing for them: compares four" "$(is "$status/$(compared)" 0/4)"
check "and leg-rows.ts reads four legs" "$(contains "$out" 'the 4 shard legs read one selection of 8 rows')"
for n in 1 2 3 4; do set_job "dispatch-browser / shard-share ($n)" '.conclusion = "skipped"'; done
rows 1
check "all skipped: exits 0" "$(is "$status" 0)"
check "all skipped: says none is owed" "$(contains "$out" '^::notice::no shard legs are owed for dispatch-browser')"

echo "case: S13 F5's queued run: shard (3) queued, an artifact of an earlier attempt"
new_fx
cp "$f5queued" "$fx/gh/jobs.json"
echo '[{"total_count": 0, "artifacts": []}]' > "$fx/gh/artifacts.json"
good_lists 6
for n in 1 2 4 5 6; do
  set_job "dispatch-browser / shard-share ($n)" '.status = "completed" | .conclusion = "success" | .started_at = "2026-12-04T13:00:00Z"'
done
for n in 1 2 3 4 5 6; do
  add_artifact "dispatch-browser-rows-shard-$n-1" 2026-12-04T13:40:0${n}Z $((970000 + n))
  stage_rows dispatch-browser "$n" 1
done
rows 2 47337160464
check "exits 0" "$(is "$status" 0)"
check "names shard (3)" "$(contains "$out" '::notice::.*shard (3).*dispatch-browser-rows-shard-3-2')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S14 shard (3) queued in the jobs read, all six artifacts of this attempt listed"
new_fx
cp "$f5queued" "$fx/gh/jobs.json"
echo '[{"total_count": 0, "artifacts": []}]' > "$fx/gh/artifacts.json"
good_lists 6
for n in 1 2 3 4 5 6; do
  add_artifact "dispatch-browser-rows-shard-$n-1" 2026-12-04T13:50:0${n}Z $((980000 + n))
  stage_rows dispatch-browser "$n" 1
done
rows 1 47337160464
check "compares the six" "$(is "$status/$(compared)" 0/6)"
check "including shard (3)'s" "$(contains "$out" '^using dispatch-browser-rows-shard-3-1 (id 980003, attempt 1)')"

echo "case: S15 as S7, with no rows artifact of shard (1), carried completed success"
f1a2_base
rows_from_blob shard-4-2
drop_artifact dispatch-browser-rows-shard-1-1
rows 2
check "fails" "$(is "$status" 1)"
check "naming shard (1), its conclusion and its artifact" \
  "$(contains "$out" '^::error::shard (1) ended completed (conclusion: success) with no usable rows artifact .*dispatch-browser-rows-shard-1-1')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S16 attempt 1, five fresh, shard (3) completed failure with no rows artifact"
complete_f1a1
set_job 'dispatch-browser / shard-share (3)' '.conclusion = "failure"'
drop_artifact dispatch-browser-rows-shard-3-1
rows 1
check "exits 0" "$(is "$status" 0)"
check "naming shard (3), failure and its artifact in a ::notice::" \
  "$(contains "$out" '^::notice::shard (3) ended completed (conclusion: failure) with no usable rows artifact (expected dispatch-browser-rows-shard-3-1)')"
check "which says its own result decides the call" \
  "$(contains "$out" "^::notice::shard (3) .*shard (3)'s own result decides the call")"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S16b attempt 2, shard (1) carried success and shard (3) run again failure, neither with lists"
f1a2_base
rows_from_blob shard-4-2
drop_artifact dispatch-browser-rows-shard-1-1
set_job 'dispatch-browser / shard-share (3)' '.conclusion = "failure" | .started_at = "2026-11-28T19:53:30Z"'
rows 2
check "fails" "$(is "$status" 1)"
check "naming shard (1) in the one ::error::" \
  "$(is "$(errors)/$(contains "$out" '^::error::shard (1) ended completed (conclusion: success) with no usable rows artifact .*dispatch-browser-rows-shard-1-1')" 1/true)"
check "and shard (3) in a ::notice::, with the artifact of either attempt" \
  "$(contains "$out" '^::notice::shard (3) ended completed (conclusion: failure) with no usable rows artifact (expected dispatch-browser-rows-shard-3-2, or dispatch-browser-rows-shard-3-1 created at or after 2026-11-28T19:53:30Z)')"
check "compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S17 attempt 2, shard (5) in_progress and shard (1) carried with no rows artifact"
f1a2_base
set_job 'dispatch-browser / shard-share (4)' '.status = "completed" | .conclusion = "success" | .started_at = "2026-11-28T19:22:02Z"'
set_job 'dispatch-browser / shard-share (5)' "$in_progress | .started_at = \"2026-11-28T19:53:31Z\""
drop_artifact dispatch-browser-rows-shard-1-1
rows 2
check "fails" "$(is "$status" 1)"
check "naming shard (1) in an ::error::" "$(contains "$out" '^::error::shard (1) ended completed (conclusion: success)')"
check "and shard (5) too" "$(contains "$out" 'shard (5)')"

echo "case: S18 F2's attempt 6, shard (1) carried forward with its rows artifact of attempt 1"
# Run 42468236584 ran the four shard legs dispatch-browser.yaml held then, so this case's copy of
# the workflow holds those four. At attempt 6, shard (1) carries attempt 1's started_at,
# 2026-11-08T09:41:30Z, and shards (2) to (4) upload at attempt 6.
# f2_fx <created_at>: F2 attempt 6, shard (1)'s attempt-1 rows artifact made at <created_at>.
f2_fx() {
  local n
  new_fx
  cp "$f2a6" "$fx/gh/jobs.json"
  yq -i '.jobs.shard.strategy.matrix.shard = [1, 2, 3, 4]' "$fx/.github/workflows/dispatch-browser.yaml"
  echo '[{"total_count": 0, "artifacts": []}]' > "$fx/gh/artifacts.json"
  good_lists 4
  add_artifact dispatch-browser-rows-shard-1-1 "$1" 990001
  stage_rows dispatch-browser 1 1
  for n in 2 3 4; do
    add_artifact "dispatch-browser-rows-shard-$n-6" 2026-11-08T12:57:1${n}Z $((990000 + n))
    stage_rows dispatch-browser "$n" 6
  done
}
f2_fx 2026-11-08T09:51:10Z
rows 6 42468236584
check "made after that started_at: passes" "$(is "$status" 0)"
check "counting shard (1)'s artifact of attempt 1 as uploaded" \
  "$(contains "$out" '^using dispatch-browser-rows-shard-1-1 (id 990001, attempt 1)')"
check "and attempt 6 of the three others" \
  "$(is "$(grep -c '^using dispatch-browser-rows-shard-[234]-6 (id [0-9]*, attempt 6)' <<<"$out" || true)" 3)"
check "comparing the four" "$(is "$(compared)" 4)"
f2_fx 2026-11-08T09:41:29Z
rows 6 42468236584
check "made one second before that started_at: fails" "$(is "$status" 1)"
check "naming shard (1), its conclusion and the started_at its artifact must follow" \
  "$(contains "$out" '^::error::shard (1) ended completed (conclusion: success) with no usable rows artifact (expected dispatch-browser-rows-shard-1-6, or one of dispatch-browser-rows-shard-1-1, .* created at or after 2026-11-08T09:41:30Z)')"
check "and no other leg" "$(is "$(errors)" 1)"
check "comparing nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"

echo "case: S19 current main shard-share/alone-share names under approval prefix and ask-card"
complete_f1a1
jq_in "$fx/gh/jobs.json" 'map(.jobs |= map(.name |= ("approval / " + .)))'
jq_in "$fx/gh/jobs.json" '.[0].jobs += [{"id": 999901, "name": "approval / dispatch-browser / ask-card", "status": "completed", "conclusion": "success", "started_at": "2026-11-28T19:22:00Z"}]'
rows 1
check "compares all six shard-share legs under nested approval prefix" "$(is "$status/$(compared)" 0/6)"
own_leg alone-webkit-alone 3 report-alone-webkit-alone.zip
own 1 alone-webkit-alone
check "own check passes for alone-share leg" "$(is "$status" 0)"

echo "case: rows compares once this leg's own rows artifact is listed, from the second read"
complete_f1a1
set_job 'dispatch-browser / shard-share (3)' "$in_progress"
unlist dispatch-browser-rows-shard-3-1 1
this_shard dispatch-browser 3 1
visibility=3
rows 1
check "passes" "$(is "$status" 0)"
check "comparing the six" "$(is "$(compared)" 6)"
check "having read the jobs and the artifacts twice" "$(is "$(jobs_reads)/$(artifact_reads)" 2/2)"
check "naming its own artifact before it reads again" \
  "$(contains "$out" "^rows: waiting for this leg's own dispatch-browser-rows-shard-3-1 to be listed")"

echo "case: rows waits for a completed-success leg's rows artifact, and not for an open leg's"
complete_f1a1
unlist dispatch-browser-rows-shard-2-1 1
visibility=3
rows 1
check "listed from the second read: compares the six and passes" "$(is "$status/$(compared)" 0/6)"
check "listed from the second read: names shard (2) before it reads again" \
  "$(contains "$out" '^rows: waiting for a rows artifact of shard (2), completed (conclusion: success) to be listed')"
complete_f1a1
unlist dispatch-browser-rows-shard-2-1 99
visibility=3
rows 1
check "never listed: fails" "$(is "$status" 1)"
check "never listed: naming shard (2) as without the window" \
  "$(contains "$out" '^::error::shard (2) ended completed (conclusion: success) with no usable rows artifact (expected dispatch-browser-rows-shard-2-1)')"
check "never listed: saying it waited the whole window" \
  "$(waited_at_least '^::error::shard (2) ended completed' "$visibility")"
check "never listed: compares nothing" "$(is "$(fetches)/$(leg_rows_ran)" 0/false)"
complete_f1a1
set_job 'dispatch-browser / shard-share (5)' "$in_progress"
drop_artifact dispatch-browser-rows-shard-5-1
visibility=3
rows 1
check "an open leg's absent: exits 0 naming shard (5)" \
  "$(is "$status/$(contains "$out" '::notice::.*shard (5)')" 0/true)"
check "an open leg's absent: reads the jobs and the artifacts once" \
  "$(is "$(jobs_reads)/$(artifact_reads)" 1/1)"

summary "dispatch-browser-leg-check.sh checks each leg and compares the legs' row lists"
