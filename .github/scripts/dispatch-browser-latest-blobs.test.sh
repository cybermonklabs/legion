#!/usr/bin/env bash
# Tests for `dispatch-browser-latest-blobs.sh`: the merge job of dispatch-browser.yaml must judge
# a re-run on the attempt that ran, so each case builds a download directory of real directories
# and files - the two shapes `actions/download-artifact` leaves without `merge-multiple`, a
# directory named for each artifact when several match and the one artifact's own files when
# one does - and reads what the script wrote.
#
# The file contents stand in for the Playwright blob zips: this script picks files, it does not
# read them, so a line of text per file is what tells one attempt's copy from another's. That a
# real merge of two attempts' blobs turns on which copy won is proved against Playwright itself,
# in the pull request that added this script.
#
# NO CASE REACHES THE NETWORK OR PLAYWRIGHT: each one is directories, files and the script.
#
# Run from anywhere: .github/scripts/dispatch-browser-latest-blobs.test.sh
# CI runs it as //.github/scripts:dispatch_browser_latest_blobs_test, in a test leg of ci.yaml.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
select_script="$script_dir/dispatch-browser-latest-blobs.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: an empty download directory and an empty output directory for one case. Echoes
# the case's root, which holds `down` and `out`. A repeated name is refused here rather than
# surfacing as one case reading another's files.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "two cases named $1" >&2
    return 1
  fi
  mkdir -p "$root/down" "$root/out"
  echo "$root"
}

# artifact <dir> <leg> <mark>: what one leg's upload holds. A shard leg shard-<k> holds its
# manifest, rows/shard-<k>.targets, naming the one group it ran here, full-shard-<k>0, and that
# group's blob report and row count; an alone leg holds its blob report and row count, named for
# the leg. <mark> is written into the blob report and the count, so the output says which
# attempt's copy arrived.
artifact() {
  local name=$2
  mkdir -p "$1/blob-report" "$1/rows"
  case "$2" in
    shard-*)
      name="full-shard-${2#shard-}0"
      printf '%s\n' "$name" > "$1/rows/$2.targets"
      ;;
  esac
  printf '%s\n' "$3" > "$1/blob-report/report-$name.zip"
  printf '%s\n' "$3" > "$1/rows/$name.txt"
}

# leg <root> <leg> <attempt> <mark>: the artifact one leg's upload leaves at one attempt - a
# directory named for the artifact, holding what `artifact` writes. The artifact's name starts
# with $caller, the id of the job that calls dispatch-browser.yaml.
caller=dispatch-browser
leg() {
  artifact "$1/down/$caller-blob-$2-$3" "$2" "$4"
}

# lone_leg <root> <leg> <mark>: the same artifact when it is the only one the download matched,
# which actions/download-artifact extracts into the download directory itself and not into a
# directory named for it (the script's head names the note that cites the action's source), so
# its blob-report/ and rows/ sit at the top.
lone_leg() {
  artifact "$1/down" "$2" "$3"
}

run_select() {
  set +e
  out=$("$select_script" "$1/down" "$1/out" "$caller" 2>&1)
  status=$?
  set -e
}

held() {
  if [ -f "$1/out/$2" ]; then cat "$1/out/$2"; else echo absent; fi
}

echo "case: the newest attempt of a leg wins"
root=$(fixture newest-wins)
leg "$root" shard-1 1 first-attempt
leg "$root" shard-1 2 second-attempt
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "the output holds attempt 2's blob" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" second-attempt)"
check "and attempt 2's rows" "$(is "$(held "$root" rows/full-shard-10.txt)" second-attempt)"
check "and the leg's manifest" "$(is "$(held "$root" rows/shard-1.targets)" full-shard-10)"
check "and nothing of attempt 1" "$(is "$(grep -rl first-attempt "$root/out" | wc -l)" 0)"
check "says which attempt it took" "$(contains "$out" '^shard-1: attempt 2, passing over attempt(s) 1$')"

echo "case: a leg the re-run did not run keeps its earlier attempt"
# `gh run rerun --failed` re-runs the failed legs alone, so a leg that was green has no artifact
# at the new attempt. Dropping it would merge a report short of that leg's rows.
root=$(fixture rerun-failed-only)
leg "$root" shard-1 1 shard-1-first
leg "$root" shard-1 2 shard-1-second
leg "$root" shard-2 1 shard-2-first
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "the re-run leg is at attempt 2" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" shard-1-second)"
check "the leg not re-run keeps attempt 1's blob" "$(is "$(held "$root" blob-report/report-full-shard-20.zip)" shard-2-first)"
check "and attempt 1's rows" "$(is "$(held "$root" rows/full-shard-20.txt)" shard-2-first)"
check "and its manifest" "$(is "$(held "$root" rows/shard-2.targets)" full-shard-20)"
check "which it says it took" "$(contains "$out" '^shard-2: attempt 1$')"

echo "case: attempt 10 beats attempt 9"
# The attempts are compared as numbers. Read as text, attempt 10 would sort below attempt 9 and
# the tenth run of a lane would be judged on the ninth's rows.
root=$(fixture attempt-ten)
leg "$root" shard-1 9 ninth
leg "$root" shard-1 10 tenth
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "the output holds attempt 10's blob" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" tenth)"
check "says it passed over attempt 9" "$(contains "$out" '^shard-1: attempt 10, passing over attempt(s) 9$')"

echo "case: every leg shape reads"
# A shard leg's name ends with its number and an alone leg's with its project, so the digits at
# the end of the artifact name are the attempt in both.
root=$(fixture leg-shapes)
leg "$root" shard-3 1 shard-3-blob
leg "$root" alone-webkit-alone 1 webkit-blob
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "the shard leg is selected" "$(is "$(held "$root" blob-report/report-full-shard-30.zip)" shard-3-blob)"
check "the alone leg is selected" "$(is "$(held "$root" blob-report/report-alone-webkit-alone.zip)" webkit-blob)"
check "and named with its attempt" "$(contains "$out" '^alone-webkit-alone: attempt 1$')"

echo "case: a directory whose name does not read fails"
# A name ending in anything but digits carries no attempt, so which of two copies of a leg is
# the newer cannot be read from it. The whole step fails rather than merge a set it cannot
# order: a blob dropped quietly is a merged report short of a leg's rows, which reads as a
# shorter suite and not as an error.
root=$(fixture name-unreadable)
leg "$root" shard-1 1 shard-1-first
mkdir -p "$root/down/dispatch-browser-blob-shard-1-retry/blob-report"
run_select "$root"
check "fails" "$(is "$status" 1)"
check "names the directory" "$(contains "$out" 'down/dispatch-browser-blob-shard-1-retry is not a leg')"
check "says what the name must be" "$(contains "$out" 'dispatch-browser-blob-<leg>-<attempt>')"
check "and what to do about it" "$(contains "$out" 'narrow the download step.s pattern')"
check "and merges nothing" "$(is "$(grep -rl shard-1-first "$root/out" | wc -l)" 0)"

root=$(fixture name-no-leg)
mkdir -p "$root/down/dispatch-browser-blob-2/blob-report"
run_select "$root"
check "a name with an attempt and no leg fails too" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'down/dispatch-browser-blob-2 is not a leg')"

root=$(fixture name-not-a-directory)
printf 'stray\n' > "$root/down/dispatch-browser-blob-shard-1-1"
run_select "$root"
check "a file where a directory was expected fails too" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'down/dispatch-browser-blob-shard-1-1 is not a leg')"

echo "case: one artifact, which the download extracts into the download directory itself"
# How many artifacts the download's pattern matches, over every attempt of the run, is the
# run's: one leg that uploaded a blob on one attempt makes one, and with one match
# actions/download-artifact leaves no directory named for it. Read as an entry's name,
# blob-report/ is no leg's artifact, and the step failed a merge job that had a blob to merge.
root=$(fixture one-artifact)
lone_leg "$root" shard-1 lone
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "prints no error" "$(is "$(contains "$out" '::error::')" false)"
check "the output holds that artifact's blob" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" lone)"
check "and its rows" "$(is "$(held "$root" rows/full-shard-10.txt)" lone)"
check "and its manifest" "$(is "$(held "$root" rows/shard-1.targets)" full-shard-10)"
check "and no other file" "$(is "$(find "$root/out" -type f | wc -l)" 3)"
check "says which layout it read" \
  "$(contains "$out" 'holds blob-report/ and rows/ at its top, which is how actions/download-artifact extracts an artifact when exactly one matched')"
check "and names the files it took" \
  "$(contains "$out" 'taken whole: blob-report/report-full-shard-10.zip, rows/full-shard-10.txt, rows/shard-1.targets\.$')"
lone_out=$root/out
root=$(fixture one-artifact-named)
leg "$root" shard-1 1 lone
run_select "$root"
check "the same artifact in a directory named for it writes the same files" \
  "$(diff -r "$lone_out" "$root/out" > /dev/null && echo true || echo false)"

echo "case: a lone artifact that holds no blob report keeps its rows"
# A leg whose browser step wrote its manifest and row count and no blob uploads rows/ alone. Read
# in either layout, rows/ is copied and the blob directory stays empty.
root=$(fixture one-artifact-rows-only)
mkdir -p "$root/down/rows"
printf 'full-shard-20\n' > "$root/down/rows/shard-2.targets"
printf 'rows-only\n' > "$root/down/rows/full-shard-20.txt"
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "copies its rows" "$(is "$(held "$root" rows/full-shard-20.txt)" rows-only)"
check "and its manifest" "$(is "$(held "$root" rows/shard-2.targets)" full-shard-20)"
check "and no blob" "$(is "$(find "$root/out/blob-report" -mindepth 1 | wc -l)" 0)"
check "and says it found rows/ alone" "$(contains "$out" 'down holds rows/ at its top')"

echo "case: beside a lone artifact's two directories, any other entry fails"
# A leg's artifact holds blob-report/ and rows/ and nothing else, and when several artifacts
# match none of them is extracted at the top. So an entry beside those two is a layout this
# step does not know, and it fails rather than merge around it.
root=$(fixture one-artifact-stray)
lone_leg "$root" shard-1 lone
printf 'stray\n' > "$root/down/notes.txt"
mkdir -p "$root/down/dispatch-browser-blob-shard-2-1/blob-report"
run_select "$root"
check "fails" "$(is "$status" 1)"
check "names the stray file" "$(contains "$out" 'down/notes.txt is not part of a leg.s blob report')"
check "and the stray directory" \
  "$(contains "$out" 'down/dispatch-browser-blob-shard-2-1 is not part of a leg.s blob report')"
check "and merges nothing" "$(is "$(find "$root/out" -type f | wc -l)" 0)"

root=$(fixture one-artifact-blob-file)
printf 'stray\n' > "$root/down/blob-report"
run_select "$root"
check "a blob-report that is a file and not a directory fails too" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'down/blob-report is not part of a leg.s blob report')"

echo "case: an empty download directory writes empty output and does not fail"
# The merge step after this one fails when there is nothing to merge, and the merge job's first
# reading names the legs that owed a blob, which is what says why.
root=$(fixture download-empty)
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "says so in one line" "$(contains "$out" 'No leg.s blob artifact was downloaded into')"
check "writes the blob directory" "$(is "$(find "$root/out/blob-report" -mindepth 1 | wc -l)" 0)"
check "writes the rows directory" "$(is "$(find "$root/out/rows" -mindepth 1 | wc -l)" 0)"

root=$(fixture download-absent)
rmdir "$root/down"
run_select "$root"
check "an absent download directory is the same" "$(is "$status" 0)"
check "and the output directories are written" "$(is "$(find "$root/out" -type d | wc -l)" 3)"

echo "case: a failed listing is not an empty download"
mkdir "$work/fail-bin"
for tool in ls find; do
  printf '#!/usr/bin/env bash\nexit 42\n' > "$work/fail-bin/$tool"
  chmod +x "$work/fail-bin/$tool"
  root=$(fixture "$tool-failed")
  leg "$root" shard-1 1 present
  set +e
  stdout=$(PATH="$work/fail-bin:$PATH" "$select_script" "$root/down" "$root/out" "$caller" 2>"$root/err")
  status=$?
  set -e
  check "$tool failure prints no selection (got $status|$stdout)" "$(is "$status|$stdout" '1|')"
  check "$tool failure names the download directory" "$(contains "$(<"$root/err")" "could not list $root/down")"
  rm "$work/fail-bin/$tool"
done

echo "case: each listing of a lone artifact must succeed"
cat > "$work/fail-bin/find" <<'FIND'
#!/usr/bin/env bash
[ "$1" != "$FAIL_LIST" ] || exit 42
exec "$REAL_FIND" "$@"
FIND
chmod +x "$work/fail-bin/find"
for listing in down out; do
  root=$(fixture "lone-$listing-failed")
  lone_leg "$root" shard-1 present
  if [ "$listing" = down ]; then
    printf 'stray\n' > "$root/down/notes.txt"
    fail_list="$root/down"
  else
    fail_list=blob-report
  fi
  set +e
  stdout=$(REAL_FIND="$(type -P find)" FAIL_LIST="$fail_list" PATH="$work/fail-bin:$PATH" \
    "$select_script" "$root/down" "$root/out" "$caller" 2>"$root/err")
  status=$?
  set -e
  check "lone $listing failure prints no selection (got $status|$stdout)" "$(is "$status|$stdout" '1|')"
  check "lone $listing failure names the unread directory" "$(contains "$(<"$root/err")" "could not list $root/$listing")"
  if [ "$listing" = down ]; then
    check "an unread download is not copied" "$(is "$(held "$root" notes.txt)" absent)"
  fi
done
rm "$work/fail-bin/find"

echo "case: the rows file travels with its blob"
# A group's rows are the count its log printed, which reading one holds against the merged
# report. Taking one attempt's blob beside another's rows would report a mismatch that never
# happened.
root=$(fixture rows-travel)
leg "$root" shard-1 1 first-attempt
leg "$root" shard-1 2 second-attempt
leg "$root" shard-2 2 shard-2-second
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "each selected leg's blob and rows are the one attempt's" \
  "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" "$(held "$root" rows/full-shard-10.txt)")"
check "for every leg" \
  "$(is "$(held "$root" blob-report/report-full-shard-20.zip)" "$(held "$root" rows/full-shard-20.txt)")"
check "and the output holds each leg's blob, count and manifest, and no more" \
  "$(is "$(find "$root/out" -type f | wc -l)" 6)"

echo "case: another caller's artifacts read under its own id"
# Every artifact name starts with the caller's id, so a caller other than the nightly's
# dispatch-browser reads its own: a caller with the id dispatch-browser-pr has its merge job read
# dispatch-browser-pr-blob-<leg>-<attempt>.
caller=dispatch-browser-pr
root=$(fixture prefixed-caller)
leg "$root" shard-1 1 first-attempt
leg "$root" shard-1 2 second-attempt
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "the output holds attempt 2's blob" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" second-attempt)"
check "says which attempt it took" "$(contains "$out" '^shard-1: attempt 2, passing over attempt(s) 1$')"
caller=dispatch-browser

echo "case: the other caller's artifact is refused, never merged"
# The download step's pattern takes only this caller's artifacts. One of the other caller's that
# reached the directory anyway would merge that caller's rows into this one's report, so it fails
# by name, as any name that does not read does.
root=$(fixture other-caller)
leg "$root" shard-1 1 this-caller
caller=dispatch-browser-pr leg "$root" shard-1 1 other-caller
run_select "$root"
check "fails" "$(is "$status" 1)"
check "names the other caller's directory" "$(contains "$out" 'down/dispatch-browser-pr-blob-shard-1-1 is not a leg')"
check "and merges nothing" "$(is "$(find "$root/out" -type f | wc -l)" 0)"

root=$(fixture other-caller-reversed)
leg "$root" shard-1 1 other-caller
caller=dispatch-browser-pr
run_select "$root"
check "dispatch-browser-pr refuses dispatch-browser's artifact too" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'down/dispatch-browser-blob-shard-1-1 is not a leg')"
caller=dispatch-browser

echo "case: a leg name holding a space is one leg"
# This script never sees the merge job's capture: a leg reaches it as the tail of an artifact
# directory name, which dispatch-browser.yaml builds from the project alone
# (`dispatch-browser-blob-alone-<project>-<attempt>`). So a project named with a space arrives
# here as one leg holding a space. Read with word splitting, as this loop was, that name becomes
# two legs, neither with a blob or a row count of its own.
root=$(fixture leg-with-space)
leg "$root" "alone-chromium hidpi" 1 spaced
leg "$root" shard-1 1 plain
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "selects two legs, not three" "$(contains "$out" 'Selected 2 leg(s)')"
check "and names the spaced leg whole" "$(contains "$out" 'alone-chromium hidpi: attempt 1')"
check "its blob lands under its own name" \
  "$(is "$(held "$root" 'blob-report/report-alone-chromium hidpi.zip')" spaced)"
check "and its rows travel with it" \
  "$(is "$(held "$root" 'rows/alone-chromium hidpi.txt')" spaced)"

echo "case: a call that names no directories"
set +e
out=$("$select_script" 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "says what it takes" "$(contains "$out" '<download-dir> <out-dir> <job>')"

echo "case: a call that names the directories and no caller"
root=$(fixture no-caller)
leg "$root" shard-1 1 lone
set +e
out=$("$select_script" "$root/down" "$root/out" 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "says what it takes" "$(contains "$out" '<download-dir> <out-dir> <job>')"
check "and merges nothing" "$(is "$(find "$root/out" -type f 2>/dev/null | wc -l)" 0)"

echo "case: a leg's several groups travel with its latest attempt"
root=$(fixture groups-retry)
leg "$root" shard-1 1 old
leg "$root" shard-1 2 new
leg "$root" shard-2 1 other
for attempt in 1 2; do
  dir="$root/down/dispatch-browser-blob-shard-1-$attempt"
  printf '%s\n' "seven-$attempt" > "$dir/blob-report/report-full-shard-7.zip"
  printf '%s\n' "split-$attempt" > "$dir/blob-report/report-full-shard-301.zip"
  printf '%s\n' full-shard-10 full-shard-7 full-shard-301 > "$dir/rows/shard-1.targets"
done
run_select "$root"
check "exits 0" "$(is "$status" 0)"
check "takes attempt 2's report of group 7" "$(is "$(held "$root" blob-report/report-full-shard-7.zip)" seven-2)"
check "and of group 301" "$(is "$(held "$root" blob-report/report-full-shard-301.zip)" split-2)"
check "and of group 10" "$(is "$(held "$root" blob-report/report-full-shard-10.zip)" new)"
check "and the leg's manifest, naming its three groups" \
  "$(is "$(held "$root" rows/shard-1.targets)" "$(printf '%s\n' full-shard-10 full-shard-7 full-shard-301)")"
check "while the other leg keeps its own group" "$(is "$(held "$root" blob-report/report-full-shard-20.zip)" other)"

echo "case: two selected legs cannot overwrite one group's report"
# Each group runs on one leg, so one group's report in two legs' artifacts is a fault: whichever
# copy landed last would hide the other's rows.
root=$(fixture group-collision)
leg "$root" shard-1 1 first
leg "$root" shard-2 1 second
printf 'first\n' > "$root/down/dispatch-browser-blob-shard-1-1/blob-report/report-full-shard-7.zip"
printf 'second\n' > "$root/down/dispatch-browser-blob-shard-2-1/blob-report/report-full-shard-7.zip"
run_select "$root"
check "fails" "$(is "$status" 1)"
check "names the report both legs supplied" \
  "$(contains "$out" '::error::multiple selected legs supplied blob-report/report-full-shard-7.zip; refusing to overwrite it')"
check "and leaves the first leg's copy as it was" "$(is "$(held "$root" blob-report/report-full-shard-7.zip)" first)"

summary "dispatch-browser-latest-blobs.sh"
