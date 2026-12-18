#!/usr/bin/env bash
# Tests for quality-report-post.sh, the post of the quality-report check run from a pull request
# run's artifact. Each case writes the artifact's files and the workflow_run event's run id,
# attempt and head, and runs the real script, and the real post-check-run.sh it posts with, with a
# stand-in `gh` first on PATH that records each check run posted.
#
# The negative controls: an artifact whose provenance names another run, another attempt or
# another head, one with no provenance, and one whose provenance is not an object each fail the
# step by name and post nothing. The positive case posts exactly one check run, on the event's
# head, with the external id quality-report:<run id> and the report's own conclusion and summary.
#
# Run from anywhere: .github/scripts/quality-report-post.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\$*" in
  *"--method POST repos/o/r/check-runs"*)
    n=\$(find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l)
    body=
    while [ \$# -gt 0 ]; do
      case \$1 in --input) body=\$2 ;; esac
      shift
    done
    cp "\$body" "$work/posted.\$n.json"
    echo "https://github.com/o/r/runs/\$n" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

head_sha=0123456789abcdef0123456789abcdef01234567
other_sha=89abcdef0123456789abcdef0123456789abcdef

posted() { find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l | tr -d ' '; }
field() { jq -r "$1" "$work/posted.0.json"; }

# artifact <provenance JSON or - for none> [conclusion]: a fresh artifact directory.
artifact() {
  rm -rf "$work/report" "$work"/posted.*.json "$work/calls"
  mkdir "$work/report"
  if [ "$1" != - ]; then printf '%s\n' "$1" > "$work/report/provenance.json"; fi
  if [ -n "${2:-}" ]; then printf '%s\n' "$2" > "$work/report/conclusion"; fi
  printf '## Quality report\n\nrows\n' > "$work/report/check-summary.md"
  echo '{}' > "$work/report/report.json"
}

# post: runs the script for run 41, attempt 2, at head_sha; sets out and status.
post() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
    REPORT_DIR="$work/report" RUN_ID=41 RUN_ATTEMPT=2 HEAD_SHA=$head_sha \
    DETAILS_URL=https://github.com/o/r/actions/runs/41 \
    "$script_dir/quality-report-post.sh" 2>&1)
  status=$?
  set -e
}

echo "case: the artifact of the event's own run, attempt and head is posted"
artifact "{\"run_id\": \"41\", \"run_attempt\": \"2\", \"head_sha\": \"$head_sha\"}" neutral
post
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "named quality-report" "$(is "$(field .name)" quality-report)"
check "on the event's head" "$(is "$(field .head_sha)" "$head_sha")"
check "with the external id quality-report:<run id>" "$(is "$(field .external_id)" quality-report:41)"
check "with the report's conclusion" "$(is "$(field .conclusion)" neutral)"
check "with the report's summary" "$(contains "$(field .output.summary)" '## Quality report')"
check "linking the triggering run" "$(is "$(field .details_url)" https://github.com/o/r/actions/runs/41)"
check "with the neutral title" "$(is "$(field .output.title)" 'No new finding, and a tool did not read some changed files')"

echo "case: numeric provenance also posts a neutral report"
artifact "{\"run_id\": 41, \"run_attempt\": 2, \"head_sha\": \"$head_sha\"}" neutral
post
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the neutral conclusion" "$(is "$(field .conclusion)" neutral)"

echo "case: a run id and an attempt written as numbers are the same run"
artifact "{\"run_id\": 41, \"run_attempt\": 2, \"head_sha\": \"$head_sha\"}" success
post
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the success conclusion" "$(is "$(field .conclusion)" success)"
check "with the success title" "$(is "$(field .output.title)" 'No finding the base does not have')"

echo "case: a report that left no conclusion is posted as failure"
artifact "{\"run_id\": \"41\", \"run_attempt\": \"2\", \"head_sha\": \"$head_sha\"}"
post
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the failure conclusion" "$(is "$(field .conclusion)" failure)"
check "with the failure title" "$(is "$(field .output.title)" 'A finding the base does not have, a tool that could not run, ran out of time or could not read its input, a path with no class, or a report that did not finish')"

echo "case: a report that concluded failure, as a new finding or a tool that could not run makes it, is posted as failure"
artifact "{\"run_id\": \"41\", \"run_attempt\": \"2\", \"head_sha\": \"$head_sha\"}" failure
post
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the failure conclusion" "$(is "$(field .conclusion)" failure)"
check "with a title that names a new finding and a tool that could not run" "$(contains "$(field .output.title)" 'A finding the base does not have, a tool that could not run')"

echo "case: refused: the artifact names another run"
artifact "{\"run_id\": \"40\", \"run_attempt\": \"2\", \"head_sha\": \"$head_sha\"}" success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names both runs" "$(contains "$out" "the artifact names run '40', and the event's run is 41")"

echo "case: refused: the artifact names another attempt of the run"
artifact "{\"run_id\": \"41\", \"run_attempt\": \"1\", \"head_sha\": \"$head_sha\"}" success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names both attempts" "$(contains "$out" "the artifact names attempt '1' of run 41, and the event's attempt is 2")"

echo "case: refused: the artifact names another head"
artifact "{\"run_id\": \"41\", \"run_attempt\": \"2\", \"head_sha\": \"$other_sha\"}" success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names both heads" "$(contains "$out" "the artifact names head '$other_sha', and the event's head is $head_sha")"

echo "case: refused: the artifact holds no provenance"
artifact - success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says so" "$(contains "$out" 'the artifact holds no provenance.json')"

echo "case: refused: the provenance is not an object"
artifact '["41", "2"]' success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says so" "$(contains "$out" 'provenance.json is not a JSON object')"

echo "case: refused: the provenance leaves a field out"
artifact '{"run_id": "41", "run_attempt": "2"}' success
post
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the missing head" "$(contains "$out" "the artifact names head 'none'")"

summary "quality-report-post.sh"
