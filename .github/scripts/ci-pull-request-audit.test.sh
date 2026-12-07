#!/usr/bin/env bash
# Tests for `ci-pull-request-audit.py`, the read-only audit of a window of pull_request runs of
# ci.yaml by the pair, attempt and head-history rules of INFRA-7843's c-7844-production (plan
# #same-head):
#   - its --self-test passes every case, each case one production negative of #same-head, and
#     makes no API call;
#   - its --recount of the captures of testdata/ci-pull-request-audit (README.md there says how
#     each was read) makes no API call and gives what the README says they show, and a copy of the
#     captures with one fact changed gives the failure or the unresolved comparison that fact makes;
#   - each case's negative control: a copy of the script with the one text the case guards replaced
#     (mutant, below), on which the self-test fails that case.
# Every run of the script has a stand-in `gh` first on PATH that records its call and exits 3, so a
# recorded call is an API call the mode made.
#
# Run from anywhere: .github/scripts/ci-pull-request-audit.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

audit=$script_dir/ci-pull-request-audit.py
captures=$script_dir/testdata/ci-pull-request-audit
mkdir -p "$work/bin"
printf '%s\n' '#!/usr/bin/env bash' 'printf "gh %s\n" "$*" >> "$AUDIT_GH_CALLS"' 'exit 3' > "$work/bin/gh"
chmod +x "$work/bin/gh"

# run_audit <script> <argument>...: sets status, out and calls (the gh calls it made).
run_audit() {
  local script=$1
  shift
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" AUDIT_GH_CALLS="$work/calls" PYTHONDONTWRITEBYTECODE=1 python3 "$script" "$@" 2>&1)
  status=$?
  set -e
  calls=$(<"$work/calls")
}
# report <jq filter>: the filter over the last recount's report.json.
report() { jq -c "$1" "$work/out/report.json" 2> /dev/null || echo unread; }

echo "case: --self-test passes every case and makes no API call"
run_audit "$audit" --self-test
check "exits 0" "$(is "$status" 0)"
check "every case passes" "$(contains "$out" '^Results: [0-9][0-9]* passed, 0 failed$')"
check "makes no gh call" "$(is "$calls" "")"

echo "case: --recount of the captures makes no API call and gives what they show"
rm -rf "$work/out"
run_audit "$audit" --recount "$captures" --out "$work/out"
check "exits 0, verdict pass" "$([ "$status" -eq 0 ] && [ "$(report .verdict)" = '"pass"' ] && echo true || echo false)"
check "makes no gh call" "$(is "$calls" "")"
check "judges the two cancel steps of #7347, both success and neither exempt" \
  "$(is "$(report '[."cancel steps"[] | [.run, .conclusion, .exempt]]')" '[[47597819278,"success",false],[47607201023,"success",false]]')"
check "finds no eligible older attempt, and says the window holds no opportunity" \
  "$(is "$(report '[.counts.pairs, .counts.opportunities, ."no opportunity"]')" '[0,0,true]')"
check "counts the two runs at dd99f581 of #7357 as one same-head event that met a live earlier attempt" \
  "$(is "$(report '[."same-head events"[] | [.earlier, .later, .earlier_live]]')" '[[47592403213,47592439740,true]]')"
check "judges no duplicate work there, as the earlier run started no work job" "$(is "$(report '."duplicate work"')" '[]')"
check "lists run 47592403213's cancel, which no recorded request names, as unattributed" \
  "$(is "$(report '[.unattributed[] | .run]')" '[47592403213]')"
check "writes report.md beside it" "$(contains "$(cat "$work/out/report.md" 2> /dev/null)" 'Verdict: \*\*pass\*\*')"

# captures_copy <name>: a copy of the captures under $work/<name>, echoed; -L, so a write to the copy
# never reaches a runfile the copy would link to.
captures_copy() {
  rm -rf "${work:?}/$1"
  cp -rL "$captures" "$work/$1"
  echo "$work/$1"
}

echo "case: the recount of a copy whose cancel job's token held Actions: read fails, naming the step"
# The one fact changed: the permissions block of run 47607201023's changelog-fragments job.
copy=$(captures_copy no-write)
sed -i 's/^\(.\{0,40\}Z\) Actions: write$/\1 Actions: read/' "$copy/job-logs/145948430060.txt"
rm -rf "$work/out"
run_audit "$audit" --recount "$copy" --out "$work/out"
check "exits 1, verdict fail" "$([ "$status" -eq 1 ] && [ "$(report .verdict)" = '"fail"' ] && echo true || echo false)"
check "names the permissions of run 47607201023's cancel step, and no other failure" \
  "$(is "$(report '[.failures[] | [.check, .run]]')" '[["permissions",47607201023]]')"

echo "case: the recount of a copy without a cancel job's log is unresolved, not passed"
copy=$(captures_copy no-log)
rm "$copy/job-logs/145918846439.txt"
rm -rf "$work/out"
run_audit "$audit" --recount "$copy" --out "$work/out"
check "exits 1, verdict unresolved, naming run 47597819278's permissions" \
  "$([ "$status" -eq 1 ] && [ "$(report .verdict)" = '"unresolved"' ] \
    && [ "$(report '[.unresolved[] | [.check, .run]]')" = '[["permissions",47597819278]]' ] && echo true || echo false)"

echo "case: the recount of a copy whose earlier run at dd99f581 did work and succeeded fails the later run's work"
# The earlier run's attempt read as success, with its lint job ended success: the later run's
# changes read found it ended success, and both started a work job.
copy=$(captures_copy duplicate)
jq '.conclusion = "success"' "$captures/attempts/47592403213-1.json" > "$copy/attempts/47592403213-1.json"
jq 'map(if .name == "lint" then .conclusion = "success" else . end)' "$captures/jobs/47592403213-1.json" > "$copy/jobs/47592403213-1.json"
rm -rf "$work/out"
run_audit "$audit" --recount "$copy" --out "$work/out"
check "the later run's work is unresolved, not passed, while its changes log is not read (none was captured)" \
  "$([ "$status" -eq 1 ] && [ "$(report '[."duplicate work"[] | .verdict]')" = '["unresolved"]' ] && echo true || echo false)"
changes_job=$(jq -r '.[] | select(.name == "changes") | .id' "$captures/jobs/47592439740-1.json")
printf '2026-12-06T01:46:10.0000000Z no other run of this pull request at its head does or did this run'"'"'s work\n' > "$copy/job-logs/$changes_job.txt"
rm -rf "$work/out"
run_audit "$audit" --recount "$copy" --out "$work/out"
check "  and fails once its changes log, which holds no refused-read warning, is read" \
  "$([ "$status" -eq 1 ] && [ "$(report '[.failures[] | [.check, .earlier, .later]]')" = '[["duplicate work",47592403213,47592439740]]' ] \
    && echo true || echo false)"

echo "case: a usage error makes no API call"
run_audit "$audit" --recount "$captures"
check "--recount without --out exits 2" "$(is "$status" 2)"
run_audit "$audit" --repo cybermonklabs/legion --start 2026-12-06 --end 2026-12-07T00:00:00Z --out "$work/live"
check "a start that is no RFC 3339 UTC time exits 2" "$(is "$status" 2)"
check "  and neither makes a gh call" "$(is "$calls" "")"

# mutant <name> <text> <replacement>: the script with <text> replaced by <replacement>, as
# $work/mutants/<name>.py; a <text> the script does not hold exactly once leaves no copy, and the
# reason in $work/mutants/<name>.why.
mkdir -p "$work/mutants"
mutant() {
  python3 - "$audit" "$work/mutants/$1.py" "$2" "$3" 2> "$work/mutants/$1.why" <<'PY' || rm -f "$work/mutants/$1.py"
import sys

source, target, text, replacement = sys.argv[1:]
body = open(source, encoding="utf-8").read()
if body.count(text) != 1:
    sys.exit(f"the script holds {text!r} {body.count(text)} times, not once")
open(target, "w", encoding="utf-8").write(body.replace(text, replacement))
PY
}
# fails_case <mutant> <case>: the self-test of the mutant fails that case, and exits 1.
fails_case() {
  if [ ! -e "$work/mutants/$1.py" ]; then
    echo "    control $1 has no copy: $(cat "$work/mutants/$1.why")" >&2
    echo false
    return 0
  fi
  run_audit "$work/mutants/$1.py" --self-test
  [ "$status" -eq 1 ] && grep -Fq -- "  FAIL: $2 (" <<<"$out" && echo true || echo false
}

echo "case: each case of the self-test fails on its negative control, a copy of the script without what the case holds"
controls=(
  "cancelled-by-anyone@@a later head's successful cancel step cannot erase an earlier cancel step's failure@@        if accepted and conclusion == \"cancelled\":@@        if conclusion == \"cancelled\":"
  "latest-conclusion@@a correct cancel of target attempt 1 passes when attempt 2 later succeeds@@        conclusion = (a_attempt or {}).get(\"conclusion\")@@        conclusion = other.get(\"conclusion\")"
  "runner-jobs-alone@@a broken list that omits an older attempt whose queued jobs another actor cancels later fails@@for job in jobs if job.get(\"conclusion\") != \"skipped\"]@@for job in jobs if job.get(\"conclusion\") != \"skipped\" and job.get(\"runner_id\")]"
  "no-exempt@@a cancel step cancelled with its own job and attempt is exempt@@        if exempt:
            return
@@"
  "skipped-exempt@@a cancel step skipped in an attempt that did not end cancelled fails@@    exempt = step.get(\"conclusion\") in (\"cancelled\", \"skipped\") and@@    exempt = step.get(\"conclusion\") == \"skipped\" or step.get(\"conclusion\") == \"cancelled\" and"
  "job-conclusion@@a failed cancel step inside a successful job fails@@        if step.get(\"conclusion\") != \"success\":@@        if job.get(\"conclusion\") != \"success\":"
  "cancelled-step-exempt@@a cancel step concluded cancelled in an attempt that ended success fails@@    exempt = step.get(\"conclusion\") in (\"cancelled\", \"skipped\") and@@    exempt = step.get(\"conclusion\") == \"cancelled\" or"
  "no-permission-check@@a cancel step of a branch pull request whose token lacks Actions: write fails@@            elif \"Actions: write\" not in scopes:@@            elif False:"
  "fork-checked@@a fork's cancel step is held to no Actions: write@@        if not fork:@@        if True:"
  "no-same-second-pair@@an older attempt begun in the cancel step's second that outlived it is unresolved@@        elif second(begun) == second(s_start) or same_created:@@        elif False:"
  "strict-read-alone@@an earlier attempt begun in the later changes read's second, whose choice decides it, is unresolved@@        if loose[0] != strict[0]:@@        if False:"
  "final-head@@an older-head cancel passes when a later force-push returns to that head@@        head, why = head_at(intervals, complete, moment)@@        head, why = pull[\"head\"][\"sha\"], None"
  "no-current-head@@an accepted request that names a run at the then-current head fails@@        if verdicts == {True}:@@        if False:"
  "gaps-ignored@@a request the activity records do not reach is unresolved@@        if record[\"after\"] != current:
            return intervals, False
@@"
  "every-event@@a cancelled workflow_dispatch run is neither a safety failure nor an unattributed cancel@@                run.get(\"event\") == \"pull_request\"
                and moment >= created@@                moment >= created"
  "cancelled-ignored@@a second run's work after a close cancelled the earlier attempt passes@@            if conclusion == \"cancelled\":
                return \"pass\", f\"attempt {k} of the earlier run ended cancelled\"
@@"
  "no-duplicate-check@@a second run's work after the earlier attempt ended success fails@@                if not any(j is not None and started_work(j) for _, _, j in x_attempts):@@                if True:"
  "latest-earlier-attempt@@a later re-run of the earlier run cannot replace the attempt begun at the later changes read@@            k, attempt = begun[-1]@@            k, attempt = x_attempts[-1][:2]"
  "no-warning-read@@a second run's work beside the warning of a refused same-head read passes@@            if warned:
                return \"pass\", \"the later changes log holds the warning of a refused same-head read\"
@@"
  "any-answer-accepted@@a request answered already ended whose target outlived the step fails@@request[\"accepted\"] = bool(request[\"code\"]) and request[\"code\"].startswith(\"2\") and \"cancelled\" in request[\"outcome\"]@@request[\"accepted\"] = True"
  "no-accepted-request@@a cancel of a live older run that GitHub accepted and that ended cancelled passes@@        accepted = bool(log) and any(@@        accepted = False and any("
)
named=()
for control in "${controls[@]}"; do
  name=${control%%@@*} rest=${control#*@@}
  case_name=${rest%%@@*} rest=${rest#*@@}
  text=${rest%%@@*} replacement=${rest#*@@}
  named+=("$case_name")
  mutant "$name" "$text" "$replacement"
  check "$name fails: $case_name" "$(fails_case "$name" "$case_name")"
done
run_audit "$audit" --self-test
check "every case of the self-test has a control above" \
  "$(is "$(sed -n 's/^  PASS: \(.*\) ([^()]*)$/\1/p' <<<"$out" | sort)" "$(printf '%s\n' "${named[@]}" | sort)")"

summary "ci-pull-request-audit.py judges every pair, attempt and head-history rule with no API call in --recount and --self-test"
