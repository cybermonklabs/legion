#!/usr/bin/env bash
# Tests for `ci-pull-request-audit.py`, the read-only audit of a window of pull_request runs of
# ci.yaml by the pair, attempt and head-history rules in its module docstring:
#   - its --self-test passes every case, each case one production negative, and makes no API call;
#   - its --recount of the captures of testdata/ci-pull-request-audit (README.md there says how
#     each was read) makes no API call and preserves their partial findings, but cannot pass
#     completeness without source-supplied population.json; a changed fact still changes its comparison;
#   - its ownership recount passes a complete control and leaves a known initial run unresolved
#     when its head repository does not belong to its mapped pull request, without API calls;
#   - each case's negative control: a copy of the script with the one text the case guards replaced
#     (mutant, below), on which the self-test fails that case;
#   - 24 derived-* live-acquisition cases use a serving stand-in `gh` first on PATH that records
#     every GET, then recount the saved answers to judge refused reads, missing inputs and query
#     coverage; derived-window-total-mismatch and derived-window-exactly-1000 also fail on a copy
#     of the script whose run reader ignores total_count.
# The self-test, recount and broken-copy runs put a stand-in `gh` first on PATH that records its
# call and exits 3, so a recorded call is an API call those modes must not make.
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
self_test_out=$out
check "exits 0" "$(is "$status" 0)"
check "every case passes" "$(contains "$out" '^Results: [0-9][0-9]* passed, 0 failed$')"
check "makes no gh call" "$(is "$calls" "")"

echo "case: --recount of legacy captures preserves findings but leaves population completeness unresolved"
rm -rf "$work/out"
run_audit "$audit" --recount "$captures" --out "$work/out"
check "exits 1, verdict unresolved because the captured population inventory is absent" \
  "$([ "$status" -eq 1 ] && [ "$(report .verdict)" = '"unresolved"' ] \
    && [ "$(report '[.unresolved[].check]')" = '["population"]' ] && echo true || echo false)"
check "makes no gh call" "$(is "$calls" "")"
check "judges the two cancel steps of #7347, both success and neither exempt" \
  "$(is "$(report '[."cancel steps"[] | [.run, .conclusion, .exempt]]')" '[[47597819278,"success",false],[47607201023,"success",false]]')"
check "finds no eligible older attempt among the recorded runs, with no opportunity in those partial findings" \
  "$(is "$(report '[.counts.pairs, .counts.opportunities, ."no opportunity"]')" '[0,0,true]')"
check "counts the two runs at dd99f581 of #7357 as one same-head event that met a live earlier attempt" \
  "$(is "$(report '[."same-head events"[] | [.earlier, .later, .earlier_live]]')" '[[47592403213,47592439740,true]]')"
check "judges no duplicate work there, as the earlier run started no work job" "$(is "$(report '."duplicate work"')" '[]')"
check "lists run 47592403213's cancel, which no recorded request names, as unattributed" \
  "$(is "$(report '[.unattributed[] | .run]')" '[47592403213]')"
check "writes report.md with the unresolved verdict beside it" "$(contains "$(cat "$work/out/report.md" 2> /dev/null)" 'Verdict: \*\*unresolved\*\*')"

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
    && [ "$(report '[.unresolved[] | [.check, .run]]')" = '[["population",null],["permissions",47597819278]]' ] && echo true || echo false)"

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

echo "case: a known initial run listed under a PR it does not belong to remains unresolved in --recount"
# Complete synthetic acquisition evidence, not an inventory fabricated for the legacy captures.
# The negative differs only in the known run's head repository; its ID is still in the branch list.
PYTHONDONTWRITEBYTECODE=1 python3 - "$audit" "$work/owned-member" "$work/foreign-member" <<'PY'
import importlib.util
import sys

spec = importlib.util.spec_from_file_location("audit", sys.argv[1])
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)
case = audit.Case()
case.run(91, audit.H0, 10)
case.attempt(91, 10, 100, "success", cancel=("success", 20, 30), log=[])

def save(out):
    reader = audit.Reader(out)
    for key, value in case.raw().files.items():
        reader.keep(key, value)

save(sys.argv[2])
case.runs[0]["head_repository"]["full_name"] = "example/foreign"
save(sys.argv[3])
PY
rm -rf "$work/out"
run_audit "$audit" --recount "$work/owned-member/raw" --out "$work/out"
check "the complete ownership control passes and judges its cancel step without an API call" \
  "$([ "$status" -eq 0 ] && [ "$(report '[.verdict, [."cancel steps"[].run]]')" = '["pass",[91]]' ] \
    && [ -z "$calls" ] && echo true || echo false)"
rm -rf "$work/out"
run_audit "$audit" --recount "$work/foreign-member/raw" --out "$work/out"
check "exits 1 with an unresolved population finding naming PR 1 and run 91 instead of a passing empty judge" \
  "$([ "$status" -eq 1 ] \
    && [ "$(report '[.verdict, .counts."cancel steps", .counts.pairs, .counts."same-head events", [.unresolved[] | [.check, .pull, .run]], .failures]')" \
      = '["unresolved",0,0,0,[["population",1,91]],[]]' ] && echo true || echo false)"
check "the ownership-mismatch recount makes no API call" "$(is "$calls" "")"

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
  exact_copy "$audit" "$work/mutants/$1.py" "$2" "$3" 2> "$work/mutants/$1.why" || rm -f "$work/mutants/$1.py"
  if [ -e "$work/mutants/$1.py" ] && cmp -s "$audit" "$work/mutants/$1.py"; then
    echo "its copy of ci-pull-request-audit.py changes nothing" > "$work/mutants/$1.why"
    rm -f "$work/mutants/$1.py"
  fi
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
  "every-event@@a cancelled workflow_dispatch run is neither a safety failure nor an unattributed cancel@@            run.get(\"event\") == \"pull_request\"
            and moment >= created@@            moment >= created"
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
out=$self_test_out
check "every case of the self-test has a control above" \
  "$(is "$(sed -n 's/^  PASS: \(.*\) ([^()]*)$/\1/p' <<<"$out" | sort)" "$(printf '%s\n' "${named[@]}" | sort)")"

# These cases use the live CLI and real list-runs page envelopes, not a second acquisition
# implementation. The stand-in filters case-owned rows by the API's inclusive created bounds,
# applies gh's requested jq expression, and records the windows and pages it actually serves.
cat > "$work/acquisition.py" <<'PY'
#!/usr/bin/env python3
import copy
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from datetime import datetime, timedelta
from urllib.parse import parse_qs, urlsplit


def moment(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


def serve():
    config = json.loads(Path(os.environ["AUDIT_LIVE_CONFIG"]).read_text())
    args = sys.argv[1:]
    route = next(arg for arg in args if arg.startswith("repos/"))
    parsed = urlsplit(route)
    query = parse_qs(parsed.query)
    path = parsed.path
    created = query.get("created", [None])[0]
    branch = query.get("branch", [None])[0]
    stage, payload, pages = None, None, None
    record = {"route": route, "args": args, "created": created, "branch": branch}
    refused = False
    if path.endswith("/actions/workflows/ci.yaml/runs"):
        stage = "branch-runs" if branch is not None else "initial-list"
        rows = config["branches"].get(branch, []) if branch is not None else config["initial"]
        selected = rows
        if created:
            lower, upper = (moment(value) for value in created.split(".."))
            selected = [row for row in rows if lower <= moment(row["created_at"]) <= upper]
        total = len(selected)
        scenario = config["scenario"] if stage == config["target"] else ""
        if scenario == "total-mismatch" and selected:
            total += 1
        if scenario == "exactly-1000" and selected and len(selected) < len(rows):
            refused = True
        listed = selected[:1000]
        if scenario == "duplicate-page" and selected:
            total = 2
            pages = [{"total_count": total, "workflow_runs": [selected[0]]}] * 2
        else:
            size = int(query.get("per_page", ["100"])[0])
            pages = [{"total_count": total, "workflow_runs": listed[index:index + size]}
                     for index in range(0, len(listed), size)]
            if not pages:
                pages = [{"total_count": total, "workflow_runs": []}]
        if "--paginate" not in args:
            page = int(query.get("page", ["1"])[0])
            pages = pages[page - 1:page]
        record.update(total_count=total, ids=[row["id"] for page in pages for row in page["workflow_runs"]])
    elif re.search(r"/pulls/\d+$", path):
        stage = "direct-pull"
        payload = config["files"].get(f"pulls/{path.rsplit('/', 1)[1]}.json")
    elif path.endswith("/pulls"):
        stage = "branch-resolution"
        head = query["head"][0].split(":", 1)[1]
        payload = [pull for key, pull in config["files"].items()
                   if key.startswith("pulls/") and pull["head"]["ref"] == head]
    elif path.endswith("/activity"):
        stage = "activity"
        ref = query["ref"][0].removeprefix("refs/heads/")
        pull = next(pull for key, pull in config["files"].items()
                    if key.startswith("pulls/") and pull["head"]["ref"] == ref)
        payload = config["files"].get(f"activity/{pull['number']}.json")
    elif match := re.search(r"/actions/runs/(\d+)/attempts/(\d+)(/jobs)?$", path):
        run, attempt, jobs = match.groups()
        stage = "jobs" if jobs else "attempt"
        payload = config["files"].get(f"{'jobs' if jobs else 'attempts'}/{run}-{attempt}.json")
        if jobs and payload is not None:
            payload = {"total_count": len(payload), "jobs": payload}
        if config.get("refuse_attempt") and (int(run), int(attempt)) != tuple(config["refuse_attempt"]):
            stage = None
    elif match := re.search(r"/actions/jobs/(\d+)/logs$", path):
        stage = "required-log"
        payload = config["files"].get(f"job-logs/{match[1]}.txt")
    else:
        record["unexpected"] = True
        refused = True
    refused = refused or stage == config.get("refuse") or (pages is None and payload is None)
    record.update(stage=stage, refused=refused)
    with Path(os.environ["AUDIT_GH_CALLS"]).open("a") as calls:
        calls.write(json.dumps(record) + "\n")
    if refused:
        print(f"case-owned refusal: {stage}: {route}", file=sys.stderr)
        return 3
    if stage == "required-log":
        print(payload, end="")
        return 0
    if pages is None:
        pages = [payload]
    if stage in ("initial-list", "branch-runs"):
        pages = [{"total_count": page["total_count"],
                  "workflow_runs": [dict(config["run_template"], **row) for row in page["workflow_runs"]]}
                 for page in pages]
    jq = args[args.index("--jq") + 1] if "--jq" in args else None
    if jq:
        result = subprocess.run(["jq", "-c", jq], input="".join(json.dumps(page) + "\n" for page in pages),
                                text=True, capture_output=True)
        print(result.stdout, end="")
        print(result.stderr, end="", file=sys.stderr)
        return result.returncode
    for page in pages:
        print(json.dumps(page))
    return 0


def load(path):
    try:
        return json.loads(path.read_text())
    except FileNotFoundError:
        return None


def main():
    audit_path, capture_path, root, name = sys.argv[1:]
    root = Path(root) / name
    root.mkdir(parents=True)
    spec = importlib.util.spec_from_file_location("audit", audit_path)
    audit = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(audit)
    capture = load(Path(capture_path))
    template = capture["workflow_runs"][0]

    stage_case = name.startswith("derived-stage-")
    fork = name == "derived-stage-required-log-refused"
    case = audit.Case(fork=fork)
    case.files["meta.json"].update(start=audit.at(0), end=audit.at(1024))
    case.files["pulls/1.json"]["created_at"] = audit.at(-1024)
    case.run(11, audit.H0, 101)
    log = [audit.decided(10, 2, audit.H1, -100, "spared: the head reads disagree")] if name == "derived-stage-jobs-refused" else []
    case.attempt(11, 101, 200, "success", cancel=("success", 110, 130), log=log)
    rows = [copy.deepcopy(run) for run in case.runs]
    config = {"files": case.files, "initial": rows, "branches": {"topic": rows},
              # Store one captured template instead of copying its metadata into every derived
              # row; serve restores the full response shape before gh's jq.
              "run_template": template, "scenario": "", "target": "", "refuse": ""}
    bad_run = 22
    scope, scenario = "", ""
    if stage_case:
        refused = {
            "derived-stage-initial-list-refused": "initial-list",
            "derived-stage-branch-resolution-refused": "branch-resolution",
            "derived-stage-direct-pull-refused": "direct-pull",
            "derived-stage-branch-runs-refused": "branch-runs",
            "derived-stage-activity-refused": "activity",
            "derived-stage-attempt-refused": "attempt",
            "derived-stage-jobs-refused": "jobs",
            "derived-stage-required-log-refused": "required-log",
        }
        config["refuse"] = refused.get(name, "")
        if name == "derived-stage-branch-resolution-refused":
            config["initial"][0]["pull_requests"] = []
        if name == "derived-stage-unaccounted-window-run":
            config["branches"]["topic"] = []
        if name == "derived-stage-empty-versus-missing-runs":
            config["initial"] = []
            config["branches"]["topic"] = []
        if name == "derived-stage-jobs-refused":
            # This history is deliberately acquired: attempt 2 overlaps the window. The local
            # pair can pass on a permitted reason, but a failed required GET must still surface.
            case.push(-200, audit.H0, audit.H1)
            case.push(100, audit.H1, audit.H0)
            case.run(10, audit.H1, -100)
            case.attempt(10, -100, -50, "success")
            case.attempt(10, 10, 500, "success")
            config["branches"]["topic"] = [copy.deepcopy(run) for run in case.runs]
            config["refuse_attempt"] = [10, 2]
    else:
        _, scope, scenario = name.split("-", 2)
        config["target"] = "initial-list" if scope == "window" else "branch-runs"
        config["scenario"] = scenario
        if scenario in ("exactly-1000", "split-complete", "indivisible-cap", "split-boundary"):
            filler_count = 999
            if scenario == "indivisible-cap":
                filler_count = 1001
            if scenario == "split-boundary" and scope == "branch":
                filler_count = 1024
            fillers = []
            for index in range(filler_count):
                row = copy.deepcopy(rows[0])
                row["id"] = 10000 + index
                row["head_sha"] = audit.H2
                created = -1024 + index if scope == "branch" else 200 + index % 600
                if scenario == "indivisible-cap":
                    created = -4 if scope == "branch" else 101
                for field in ("created_at", "run_started_at", "updated_at"):
                    row[field] = audit.at(created)
                if scope == "window":
                    row["pull_requests"] = []
                    row["head_branch"] = "retired"
                fillers.append(row)
            population = rows + fillers
            if scenario in ("split-complete", "split-boundary"):
                bad = audit.Case()
                bad.next_job = 2000
                bad.files["pulls/1.json"]["created_at"] = audit.at(-1024)
                bad.push(500, audit.H0, audit.H1)
                bad.run(bad_run, audit.H1, 512)
                bad.attempt(bad_run, 512, 900, "success", cancel=("failure", 522, 542), log=[])
                if scope == "window":
                    pull = bad.files.pop("pulls/1.json")
                    pull["number"], pull["head"]["ref"] = 2, "bad"
                    bad.files["pulls/2.json"] = pull
                    bad.files["activity/2.json"] = bad.files.pop("activity/1.json")
                    bad.files["runs/2.json"] = bad.files.pop("runs/1.json")
                    for record in bad.files["activity/2.json"]:
                        record["ref"] = "refs/heads/bad"
                    for run in bad.runs:
                        run["head_branch"], run["pull_requests"] = "bad", [{"number": 2}]
                    config["branches"]["bad"] = [copy.deepcopy(run) for run in bad.runs]
                for key, value in bad.files.items():
                    if not key.startswith(("meta.", "runs/")):
                        case.files[key] = value
                population += [copy.deepcopy(run) for run in bad.runs]
            if scenario == "split-boundary" and scope == "window":
                guards = []
                for run_id, offset in ((31, 0), (32, 1024)):
                    row = copy.deepcopy(fillers[0])
                    row["id"] = run_id
                    for field in ("created_at", "run_started_at", "updated_at"):
                        row[field] = audit.at(offset)
                    guards.append(row)
                population = [guards[0]] + population + [guards[1]]
            if scope == "window":
                config["initial"] = population
            else:
                config["branches"]["topic"] = population
        elif scenario not in ("total-mismatch", "duplicate-page"):
            raise AssertionError(f"unknown acquisition case: {name}")

    config_path = root / "responses.json"
    config_path.write_text(json.dumps(config))
    bin_dir = root / "bin"
    bin_dir.mkdir()
    gh = bin_dir / "gh"
    gh.write_bytes(Path(__file__).read_bytes())
    gh.chmod(0o755)
    calls_path = root / "calls.jsonl"
    env = dict(os.environ, PATH=str(bin_dir) + os.pathsep + os.environ["PATH"],
               AUDIT_LIVE_CONFIG=str(config_path), AUDIT_GH_CALLS=str(calls_path),
               PYTHONDONTWRITEBYTECODE="1")

    def cli(*args):
        return subprocess.run([sys.executable, audit_path, *args], text=True, capture_output=True, env=env)

    live_dir = root / "live"
    live = cli("--repo", audit.REPO, "--start", audit.at(0), "--end", audit.at(1024), "--out", str(live_dir))
    live_report = load(live_dir / "report.json")
    calls = [json.loads(line) for line in calls_path.read_text().splitlines()]
    raw = live_dir / "raw"
    control = None
    if name == "derived-stage-empty-versus-missing-runs":
        empty = audit.Case()
        reader = audit.Reader(live_dir)
        for key, value in empty.files.items():
            if key != "meta.json":
                reader.keep(key, value)
        control = cli("--recount", str(raw), "--out", str(root / "empty"))
        (raw / "runs/1.json").unlink()
    if name == "derived-stage-missing-branch-runs":
        (raw / "runs/1.json").unlink()
    if name == "derived-stage-missing-initial-inventory":
        (raw / "population.json").unlink(missing_ok=True)
    recounted = cli("--recount", str(raw), "--out", str(root / "recount"))
    report = load(root / "recount/report.json")
    for label, process, result in (("live", live, live_report), ("recount", recounted, report)):
        print(f"    {label}: exit {process.returncode}; " + json.dumps(
            {key: (result or {}).get(key) for key in ("verdict", "failures", "unresolved")}, sort_keys=True))
        if "Traceback" in process.stderr:
            print(process.stderr)
    listing_calls = [call for call in calls if call["created"] is not None]
    for call in listing_calls:
        print("    requested window: " + json.dumps(
            {key: call.get(key) for key in ("stage", "branch", "created", "total_count", "refused")}, sort_keys=True))
    assert calls and not any(call.get("unexpected") for call in calls), "the live CLI made an unexpected GET"
    assert not any("Traceback" in process.stderr for process in (live, recounted)), "a Python error is not an audit refusal"
    assert all(call["args"][:3] == ["api", "-X", "GET"] for call in calls), "a live call was not a GET"
    if config["refuse"]:
        assert any(call["stage"] == config["refuse"] and call["refused"] for call in calls), "the selected required GET was not exercised"
    if control is not None:
        empty_report = load(root / "empty/report.json")
        assert control.returncode == 0 and empty_report["verdict"] == "pass" and empty_report["no opportunity"], \
            "an explicitly recorded empty list must remain a genuine no-opportunity control"
    if scenario in ("split-complete", "split-boundary"):
        for process, result in ((live, live_report), (recounted, report)):
            assert process.returncode == 1 and result and result["verdict"] == "fail" and any(
                finding["check"] == "cancel step" and finding.get("run") == bad_run for finding in result["failures"]
            ), "the complete split must expose the omitted run's failed cancel step"
        leaves = sorted({tuple(call["created"].split("..")) for call in listing_calls
                         if call["stage"] == config["target"] and not call["refused"]
                         and call["total_count"] < 1000 and len(set(call["ids"])) == call["total_count"]})
        assert leaves, "no complete, uncapped leaf listing was acquired"
        assert all(moment(left[1]) + timedelta(seconds=1) == moment(right[0])
                   for left, right in zip(leaves, leaves[1:])), "leaf API windows have a gap or share a second"
        if scope == "window":
            assert leaves[0][0] == audit.at(0) and moment(leaves[-1][1]) + timedelta(seconds=1) == moment(audit.at(1024)), \
                "the acquired leaves do not cover exactly the half-open measurement window"
            if scenario == "split-boundary":
                assert any(lower == audit.at(512) for lower, _ in leaves), "the midpoint run was not on a queried split boundary"
                acquired = {run_id for call in listing_calls if call["stage"] == config["target"] for run_id in call["ids"]}
                assert 31 in acquired and 32 not in acquired, "the live reader lost the inclusive start or included the exclusive end"
        else:
            assert leaves[0][0] == case.files["pulls/1.json"]["created_at"], "branch history lost its pull-request creation bound"
            saved = load(raw / "runs/1.json")
            expected = {row["id"] for row in config["branches"]["topic"]}
            assert {row["id"] for row in saved} == expected and len(saved) == len(expected), "branch history lost or duplicated a run"
            if scenario == "split-boundary":
                boundary = {lower for lower, _ in leaves[1:]}
                assert any(row["created_at"] in boundary for row in saved), "no saved run exercised a branch split boundary"
    else:
        if name not in ("derived-stage-empty-versus-missing-runs", "derived-stage-missing-branch-runs",
                        "derived-stage-missing-initial-inventory"):
            assert live.returncode in (1, 2) and (live_report is None or live_report["verdict"] != "pass"), \
                "a refused, incomplete or capped acquisition produced a passing live audit"
        assert recounted.returncode == 1 and report and report["verdict"] == "unresolved", \
            "the saved refused, missing or incomplete input produced a passing recount"
        if scenario == "exactly-1000":
            assert any(call["stage"] == config["target"] and call["refused"] for call in listing_calls), \
                "exactly 1,000 rows were accepted without trying the refused child window"
        if config["refuse"]:
            refused = load(raw / "refused.json")
            assert refused and any(entry["route"] in json.dumps(report["unresolved"]) for entry in refused), \
                "the report did not surface the recorded refused route"


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "api":
        sys.exit(serve())
    try:
        main()
    except AssertionError as error:
        print(f"    {error}")
        sys.exit(1)
PY

acquisition_cases=(
  derived-stage-initial-list-refused
  derived-stage-branch-resolution-refused
  derived-stage-direct-pull-refused
  derived-stage-branch-runs-refused
  derived-stage-missing-branch-runs
  derived-stage-empty-versus-missing-runs
  derived-stage-unaccounted-window-run
  derived-stage-missing-initial-inventory
  derived-stage-activity-refused
  derived-stage-attempt-refused
  derived-stage-jobs-refused
  derived-stage-required-log-refused
  derived-window-total-mismatch
  derived-window-exactly-1000
  derived-window-split-complete
  derived-window-indivisible-cap
  derived-window-duplicate-page
  derived-window-split-boundary
  derived-branch-total-mismatch
  derived-branch-exactly-1000
  derived-branch-split-complete
  derived-branch-indivisible-cap
  derived-branch-duplicate-page
  derived-branch-split-boundary
)
for acquisition_case in "${acquisition_cases[@]}"; do
  echo "case: $acquisition_case"
  if PYTHONDONTWRITEBYTECODE=1 python3 "$work/acquisition.py" "$audit" \
    "$captures/listing/ci-audit-run-list.json" "$work/acquisition" "$acquisition_case"; then
    check "$acquisition_case" true
  else
    check "$acquisition_case" false
  fi
done

# ignore-total-count: Reader.runs asks for no total_count; it lists each window whole and takes the
# distinct runs it was served as that window's count, complete. Each case below fails on it by the
# case's own assertion, which the output names.
counted_window=$(cat <<'PY'
            counted = self.api(route(1), jq=".total_count")
            total = counted[0] if counted and len(counted) == 1 else None
            entry["total_count"] = total
            if type(total) is not int or total < 0:
                return []
            if total >= 1000 and upper - lower > timedelta(seconds=1):
                middle = lower + timedelta(seconds=int((upper - lower).total_seconds()) // 2)
                return window(lower, middle, index) + window(middle, upper, index)
            listed = self.api(route(100), jq=f".workflow_runs[] | {RUN_FIELDS}", paginate=True) if total else []
            if listed is None:
                return []
            unique = {run["id"]: run for run in listed}
            entry.update(listed_count=len(unique), run_ids=list(unique),
                         complete=total < 1000 and len(unique) == total)
PY
)
served_window=$(cat <<'PY'
            listed = self.api(route(100), jq=f".workflow_runs[] | {RUN_FIELDS}", paginate=True)
            if listed is None:
                return []
            unique = {run["id"]: run for run in listed}
            entry.update(total_count=len(unique), listed_count=len(unique), run_ids=list(unique), complete=True)
PY
)
mutant ignore-total-count "$counted_window" "$served_window"
# fails_acquisition <mutant> <case> <assertion>: the acquisition case run over the mutant exits 1
# on its assertion <assertion>, not on a Python error or a missing copy.
fails_acquisition() {
  local output status
  if [ ! -e "$work/mutants/$1.py" ]; then
    echo "    control $1 has no copy: $(cat "$work/mutants/$1.why")" >&2
    echo false
    return 0
  fi
  if output=$(PYTHONDONTWRITEBYTECODE=1 python3 "$work/acquisition.py" "$work/mutants/$1.py" \
    "$captures/listing/ci-audit-run-list.json" "$work/acquisition-$1" "$2"); then
    echo false
    return 0
  else
    status=$?
  fi
  printf '%s\n' "$output" >&2
  all_true "$(is "$status" 1)" "$(has_text "$output" "    $3")"
}
echo "case: the window acquisition cases fail on a copy of the reader that ignores total_count"
check "ignore-total-count fails: derived-window-total-mismatch" \
  "$(fails_acquisition ignore-total-count derived-window-total-mismatch 'a refused, incomplete or capped acquisition produced a passing live audit')"
check "ignore-total-count fails: derived-window-exactly-1000" \
  "$(fails_acquisition ignore-total-count derived-window-exactly-1000 'exactly 1,000 rows were accepted without trying the refused child window')"

summary "ci-pull-request-audit.py judges every pair, attempt and head-history rule with no API call in --recount and --self-test"
