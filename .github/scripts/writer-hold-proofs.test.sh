#!/usr/bin/env bash
# Test writer_hold_proofs.py's policy and CLI with synthetic retained native evidence.
# No case runs Go or Bazel, reads live CI artifacts or reaches the network.
# Run from anywhere: bash .github/scripts/writer-hold-proofs.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export PYTHONDONTWRITEBYTECODE=1

cases=$(python3 - "$script_dir" "$work" <<'PY'
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import xml.etree.ElementTree as ET

sys.path.insert(0, sys.argv[1])
import writer_hold_proofs as hold


IDENTITY = {"label": hold.DRIVER, "configuration": {"id": "runtime-config"},
            "run": 1, "attempt": 1, "shard": 1}
COORDINATES = f"{hold.DRIVER}: expected one unsharded result in run 1 attempt 1, found "
SHARDING = f"{hold.DRIVER}: expected no Bazel sharding, found summary shardCount "
RACE = "canonical Bazel command does not establish rules_go race=true:"


def judge_case(description, identities, *, shard_count=1, race="true", refusal=None):
    options = ([] if race is None else
               [{"optionName": "@@rules_go+//go/config:race", "optionValue": race}])
    events = [
        {"structuredCommandLine": {"commandLineLabel": "canonical", "sections": [
            {"optionList": {"option": options}},
        ]}},
        {"id": {"testSummary": {"label": hold.DRIVER}},
         "testSummary": {"shardCount": shard_count}},
    ]
    results = {hold.DRIVER: [(identity, {"status": "PASSED"}) for identity in identities]}
    report = {"reasons": []}
    policy = hold.judge_leg_policy(events, results, (hold.DRIVER,), report)
    reasons = report["reasons"]
    passed = (not reasons if refusal is None else
              len(reasons) == 1 and refusal in reasons[0])
    passed = passed and policy == {"race_options": options, "required_shards": {}}
    if not passed:
        print(f"    {description}: expected refusal {refusal!r}; "
              f"got {json.dumps({'report': report, 'policy': policy}, sort_keys=True)}",
              file=sys.stderr)
    print(f"{description}\t{str(passed).lower()}")


judge_case("a real unsharded driver result at run 1 attempt 1 shard 1 is accepted", [IDENTITY])

for field in ("run", "attempt", "shard"):
    for value in (0, 2, None, True, "1", 1.0):
        identity = dict(IDENTITY, **{field: value})
        judge_case(f"driver {field}={value!r} is refused", [identity], refusal=COORDINATES)
    identity = dict(IDENTITY)
    del identity[field]
    judge_case(f"a missing driver {field} is refused", [identity], refusal=COORDINATES)

judge_case("duplicate driver results are refused", [IDENTITY, dict(IDENTITY)], refusal=COORDINATES)
judge_case("an empty driver result list is refused", [], refusal=COORDINATES)
for field in ("run", "attempt", "shard"):
    judge_case(f"an additional driver {field} 2 result is refused",
               [IDENTITY, dict(IDENTITY, **{field: 2})], refusal=COORDINATES)

for count in (0, 2, 4, True, "1", 1.0):
    judge_case(f"driver summary shardCount={count!r} is refused", [IDENTITY],
               shard_count=count, refusal=SHARDING)

judge_case("a driver result without race=true is refused", [IDENTITY], race="false", refusal=RACE)
judge_case("a driver result without a race option is refused", [IDENTITY], race=None, refusal=RACE)


WORK = Path(sys.argv[2])
SCRIPT = Path(sys.argv[1]) / "writer_hold_proofs.py"
HEAD = "a" * 40
# A pull_request run's GITHUB_SHA is GitHub's test merge of HEAD into BASE_SHA. CI stamps that
# merge commit on the configured plan and each Bazel invocation, and HEAD on the forced-order
# manifest. OTHER is a commit that is neither.
BASE_SHA = "c" * 40
MERGE = "d" * 40
OTHER = "b" * 40
RUN = "9"
WORKFLOW = ".github/workflows/ci-job-envoy-infra-go.yaml"
NOW = "2026-12-12T00:00:20Z"
START = "2026-12-12T00:00:00Z"
END = "2026-12-12T00:01:00Z"
WRITER_LABELS = sorted(hold.CHECKS["writer-hold"]["units"]["writer-hold"]
                       + ("//.github/ci/jobs:envoy-infra-hold_steps",))
WRITER_ARTIFACT = hold.ci.artifact_prefix(hold.BAZEL_JOB + "/writer-hold")
RUNTIME_ARTIFACT = hold.ci.artifact_prefix(hold.BAZEL_JOB + "/" + hold.RUNTIME_UNIT) + "-1"


def dump(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True) + "\n")


def change_json(path, function):
    value = json.loads(path.read_text())
    function(value)
    dump(path, value)


def job(name, identifier, attempt=2):
    return {"name": name, "id": identifier, "head_sha": HEAD, "run_id": int(RUN),
            "run_attempt": attempt, "status": "completed", "conclusion": "success",
            "started_at": START, "completed_at": END, "steps": [],
            "check_run_url": f"https://api.github.com/check-runs/{identifier + 1000}"}


def fixture(folder):
    dump(folder / "run.json", {"head_sha": HEAD, "id": int(RUN), "run_attempt": 2,
         "path": hold.WORKFLOW, "event": "pull_request", "status": "completed"})
    dump(folder / "merge-commit.json", {"sha": MERGE, "parents": [{"sha": BASE_SHA}, {"sha": HEAD}]})
    changes = job("changes", 100, 1)
    writers = [job(hold.JOB_PREFIX + str(leg) + ")", 100 + leg) for leg in range(1, 6)]
    runtime = job(hold.JOB_PREFIX + hold.RUNTIME_UNIT + ")", 106)
    forced = job(hold.FORCED_JOB, 107)
    forced["steps"] = [{"name": hold.FORCED_STEP, "started_at": START, "completed_at": END,
                       "status": "completed", "conclusion": "success"}]
    dump(folder / "jobs.json", [changes, *writers, runtime, forced])
    artifacts = []

    def artifact(name):
        artifacts.append({"name": name, "id": 10000 + len(artifacts), "expired": False,
                          "created_at": END, "workflow_run": {"id": int(RUN), "head_sha": HEAD}})
        directory = folder / name
        directory.mkdir(parents=True)
        return directory

    configured = artifact("configured-plan")
    plan = {"schema": 1, "head": MERGE, "ci_base_sha": BASE_SHA, "run_id": RUN, "run_attempt": "1",
            "selection_complete": True, "profile": "pull-request", "placement_error": "",
            "outputs": {"planner_failed": "false"}, "entries": [], "requested": {}}
    selections = [("writer-hold", leg, [label]) for leg, label in enumerate(WRITER_LABELS, 1)]
    selections.append((hold.RUNTIME_UNIT, 1, [hold.DRIVER]))
    for unit, leg, labels in selections:
        configuration = hold.BAZEL_JOB + "-" + unit
        relative = f"configured-plan-labels/{configuration}-{leg}.txt"
        path = configured / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("\n".join(labels) + "\n")
        plan["entries"].append({"entry": configuration + f"-{leg}",
            "caller": hold.BAZEL_JOB, "unit": unit, "leg": leg, "workflow": WORKFLOW,
            "job": hold.BAZEL_JOB, "matrix": {"leg": hold.RUNTIME_UNIT if unit == hold.RUNTIME_UNIT else leg},
            "selected": True, "groups": [{"configuration": configuration, "execution": "bazel",
                "command": "test", "labels_file": relative, "labels_sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
                "count": len(labels)}]})
        plan["requested"].setdefault(hold.BAZEL_JOB, {}).setdefault(unit, []).append(leg)
    dump(configured / "configured-plan.json", plan)
    digest = hashlib.sha256((configured / "configured-plan.json").read_bytes()).hexdigest()
    for entry, (unit, leg, labels) in zip(plan["entries"], selections):
        directory = artifact(hold.ci.artifact_prefix(hold.BAZEL_JOB + "/" + unit) + f"-{leg}")
        dump(directory / "invocation.json", {"head": MERGE, "run_id": RUN, "plan_run_attempt": "1",
             "run_attempt": "2", "plan_sha256": digest, "workflow": WORKFLOW,
             "entry": entry["entry"], "configuration": entry["groups"][0]["configuration"]})
        (directory / "targets.txt").write_text("\n".join(labels) + "\n")
        events = [{"id": {"started": {}}, "started": {"command": "test", "startTime": START}},
            {"id": {"structuredCommandLine": {}}, "structuredCommandLine": {
                "commandLineLabel": "canonical", "sections": [{"optionList": {"option": [
                    {"optionName": "@rules_go//go/config:race", "optionValue": "true"}]}}]}}]
        for label in labels:
            names = (hold.CHECKS["runtime-exclusion"]["xml"][hold.DRIVER] if label == hold.DRIVER else
                     hold.ERROR_PATH_TESTS if label in (hold.WRITER, hold.WRAPPER) else ("TestOther",))
            shards = hold.REQUIRED_SHARDS.get(label, 1)
            for shard in range(1, shards + 1):
                selected = [name for index, name in enumerate(names) if index % shards == shard - 1]
                relative = Path("testlogs") / label[2:].replace(":", "/") / f"shard_{shard}_of_{shards}"
                target = directory / relative
                target.mkdir(parents=True)
                suites = ET.Element("testsuites")
                suite = ET.SubElement(suites, "testsuite")
                for name in (["wrapper_receipt"] if label == hold.WRAPPER else selected or ["TestOtherShard"]):
                    ET.SubElement(suite, "testcase", name=name)
                ET.ElementTree(suites).write(target / "test.xml", encoding="unicode")
                (target / "test.log").write_text("".join(f"--- PASS: {name} (0.01s)\n" for name in selected) + "PASS\n")
                identity = {"label": label, "configuration": {"id": "race-config"},
                            "run": 1, "attempt": 1, "shard": shard}
                events.append({"id": {"testResult": identity}, "testResult": {"status": "PASSED",
                    "testAttemptStart": NOW, "testAttemptDuration": "0.01s",
                    "testActionOutput": [{"name": name, "uri": "file:///ci/" + str(relative / name)}
                                         for name in ("test.xml", "test.log")]}})
            events.append({"id": {"testSummary": {"label": label}}, "testSummary": {
                "overallStatus": "PASSED", "totalRunCount": shards, "shardCount": shards}})
        events.append({"id": {"buildFinished": {}}, "finished": {
            "finishTime": END, "exitCode": {"code": 0}}, "lastMessage": True})
        (directory / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
    directory = artifact("go-test-events-1107")
    manifest = {"schema": 1, "head": HEAD, "run_id": RUN, "run_attempt": "2", "invocations": []}
    for index, (profile, argv) in enumerate(hold.FORCED_STEPS.items()):
        filename = f"forced-order-TEST0{index}.jsonl"
        events = [{"Time": NOW, "Action": "output", "Package": hold.WRITER_PACKAGE, "Output": profile + "\n"}]
        for package, names in ((hold.WRITER_PACKAGE, hold.FORCED_WRITER_TESTS),
                               (hold.STREAMS_PACKAGE, ("TestForcedOrderCensusBarrier",))):
            events.append({"Time": NOW, "Action": "start", "Package": package})
            for name in names:
                events.extend({"Time": NOW, "Action": action, "Package": package, "Test": name}
                              for action in ("run", "pass"))
            events.append({"Time": NOW, "Action": "pass", "Package": package})
        body = "".join(json.dumps(event) + "\n" for event in events).encode()
        (directory / filename).write_bytes(body)
        manifest["invocations"].append({"profile": profile, "argv": argv, "started_at": START,
            "completed_at": END, "exit_code": 0, "events": [{"file": filename, "sha256": hashlib.sha256(body).hexdigest()}]})
    dump(directory / "writer-hold-forced-order.json", manifest)
    dump(folder / "artifacts.json", artifacts)


def cli_case(description, folder, check="writer-hold", refusal=None, only=False):
    """A refusal case passes when some reason names the refusal, or with only, when every one does."""
    completed = subprocess.run([sys.executable, str(SCRIPT), check, "--offline", str(folder)],
                               capture_output=True, text=True, check=False)
    try:
        report = json.loads(completed.stdout)
        named = [refusal in reason for reason in report["reasons"]] if refusal is not None else []
        passed = (completed.returncode == (0 if refusal is None else 1)
                  and report["state"] == ("parser-passed" if refusal is None else "refused")
                  and report["live_ci_proof"] is False
                  and (not report["reasons"] if refusal is None else
                       bool(named) and (all(named) if only else any(named))))
    except (ValueError, KeyError, TypeError):
        passed = False
    if not passed:
        print(f"    {description}: {completed.returncode}\n{completed.stdout}\n{completed.stderr}", file=sys.stderr)
    print(f"{description}\t{str(passed).lower()}")


BASE = WORK / "base"
fixture(BASE)
for check in hold.CHECKS:
    cli_case(f"{check}: all five writer legs and separate producers pass only as parser evidence", BASE, check)


def variant(name):
    folder = WORK / name
    shutil.copytree(BASE, folder)
    return folder


def change_plan(folder, function):
    """Rewrite the configured plan and give every invocation its new digest."""
    path = folder / "configured-plan/configured-plan.json"
    change_json(path, function)
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    for invocation in folder.glob("bazel-bep-*/invocation.json"):
        change_json(invocation, lambda item: item.update(plan_sha256=digest))


def merge_record(sha=MERGE, parents=(BASE_SHA, HEAD)):
    return {"sha": sha, "parents": [{"sha": parent} for parent in parents]}


def receipt_heads(folder):
    """The commits the configured plan, the Bazel invocations and the forced-order manifest carry."""
    return (json.loads((folder / "configured-plan/configured-plan.json").read_text())["head"],
            {json.loads(path.read_text())["head"] for path in folder.glob("bazel-bep-*/invocation.json")},
            json.loads((folder / "go-test-events-1107/writer-hold-forced-order.json").read_text())["head"])


# A live pull_request run's receipts: the plan and the invocations carry the run's test merge
# commit, unlike its head_sha, and the forced-order manifest carries the head.
print("the fixture's plan and invocations carry the test merge commit and its manifest the head_sha\t"
      + str(receipt_heads(BASE) == (MERGE, {MERGE}, HEAD)).lower())
for check in hold.CHECKS:
    cli_case(f"{check}: a plan and invocations at the run's test merge commit, unlike its head_sha, pass",
             BASE, check)

# The reader proves the merge commit from GitHub's record of it in merge-commit.json: that record
# names the plan's head and exactly two parents, the plan's ci_base_sha and then the run's head_sha.
for slug, description, record, checks, refusal in (
    ("merge-second-parent", "a merge commit whose second parent is another commit refuses",
     merge_record(parents=(BASE_SHA, OTHER)), hold.CHECKS,
     f"second parent '{OTHER}' is not the run's head_sha {HEAD}"),
    ("merge-first-parent", "a merge commit whose first parent is not the plan's ci_base_sha refuses",
     merge_record(parents=(OTHER, HEAD)), hold.CHECKS,
     f"first parent '{OTHER}' is not the configured plan's ci_base_sha {BASE_SHA}"),
    ("merge-swapped-parents", "a merge commit with the head as its first parent refuses",
     merge_record(parents=(HEAD, BASE_SHA)), ("writer-hold",),
     f"first parent '{HEAD}' is not the configured plan's ci_base_sha {BASE_SHA}"),
    ("merge-one-parent", "a commit with one parent refuses",
     merge_record(parents=(HEAD,)), ("writer-hold",), "expected two parents"),
    ("merge-three-parents", "a commit with three parents refuses",
     merge_record(parents=(BASE_SHA, HEAD, OTHER)), ("writer-hold",), "expected two parents"),
    ("merge-another-commit", "a commit record naming another sha than the plan's head refuses",
     merge_record(sha=OTHER), ("writer-hold",),
     f"records commit '{OTHER}', not the configured plan's head {MERGE}"),
    ("merge-no-parents", "a commit record without parents refuses",
     {"sha": MERGE}, ("writer-hold",), "merge-commit.json: missing or malformed commit record"),
):
    folder = variant(slug)
    dump(folder / "merge-commit.json", record)
    for check in checks:
        cli_case(f"{check}: {description}", folder, check, refusal, only=True)

folder = variant("merge-record-missing")
(folder / "merge-commit.json").unlink()
cli_case("a missing merge commit record refuses", folder,
         refusal="merge-commit.json: missing or malformed commit record", only=True)

folder = variant("merge-record-malformed")
(folder / "merge-commit.json").write_text("{\n")
cli_case("a merge commit record that is not JSON refuses", folder,
         refusal="merge-commit.json: missing or malformed commit record", only=True)

folder = variant("plan-another-base")
change_plan(folder, lambda plan: plan.update(ci_base_sha=OTHER))
for check in hold.CHECKS:
    cli_case(f"{check}: a plan whose ci_base_sha is not the merge commit's first parent refuses", folder, check,
             refusal=f"first parent '{BASE_SHA}' is not the configured plan's ci_base_sha {OTHER}", only=True)

folder = variant("plan-without-base")
change_plan(folder, lambda plan: plan.pop("ci_base_sha"))
cli_case("a plan without a 40-hex ci_base_sha refuses", folder,
         refusal="configured plan: ci_base_sha must contain 40 lowercase hexadecimal digits", only=True)

# Receipts stamped with the run's head_sha, which no pull_request run's GITHUB_SHA is: that commit
# is no merge of the head into the base.
folder = variant("plan-and-invocations-at-head")
change_plan(folder, lambda plan: plan.update(head=HEAD))
for invocation in folder.glob("bazel-bep-*/invocation.json"):
    change_json(invocation, lambda item: item.update(head=HEAD))
dump(folder / "merge-commit.json", merge_record(sha=HEAD, parents=(BASE_SHA,)))
for check in hold.CHECKS:
    cli_case(f"{check}: a plan and invocations at the run's head_sha refuse", folder, check,
             refusal="expected two parents", only=True)

folder = variant("invocation-at-head")
change_json(folder / f"{WRITER_ARTIFACT}-1/invocation.json", lambda item: item.update(head=HEAD))
for check in hold.CHECKS:
    cli_case(f"{check}: a leg invocation at the run's head_sha, not the test merge commit, refuses",
             folder, check, refusal="native evidence belongs to another run, head", only=True)

folder = variant("manifest-at-merge-commit")
change_json(folder / "go-test-events-1107/writer-hold-forced-order.json", lambda item: item.update(head=MERGE))
for check in ("writer-hold", "streams-operator-made"):
    cli_case(f"{check}: a forced-order manifest at the test merge commit, not the head_sha, refuses",
             folder, check, refusal="forced-order manifest belongs to another schema, head", only=True)

for defect, mutate, refusal in (
    ("missing-producer", lambda jobs: jobs.pop(5), "expected one job"),
    ("duplicate-producer", lambda jobs: jobs.append(dict(jobs[5])), "expected one job"),
    ("borrowed-producer-id", lambda jobs: jobs[5].update(id=jobs[4]["id"]), "duplicate producer"),
    ("wrong-head", lambda jobs: jobs[5].update(head_sha="b" * 40), "another head or run"),
    ("wrong-run", lambda jobs: jobs[5].update(run_id=10), "another head or run"),
    ("future-attempt", lambda jobs: jobs[5].update(run_attempt=4), "later than"),
    ("skipped-producer", lambda jobs: jobs[5].update(conclusion="skipped"), "expected completed/success"),
    ("outside-producer", lambda jobs: jobs[5].update(completed_at="2026-12-12T00:00:30Z"), "outside exact job/attempt"),
):
    folder = variant(defect)
    change_json(folder / "jobs.json", mutate)
    cli_case(defect, folder, refusal=refusal)

# A rerun of failed jobs leaves the jobs it did not rerun at their earlier attempt. The configured
# plan may come from that earlier attempt (the fixture's changes job is at attempt 1); a proof's
# producers may not.
folder = variant("producers-before-current-attempt")
change_json(folder / "run.json", lambda run: run.update(run_attempt=3))
for check in hold.CHECKS:
    cli_case(f"{check}: producers of attempt 2 refuse when the run's current attempt is 3", folder, check,
             refusal="earlier than the current run attempt")

folder = variant("leg-producer-two-attempts")
change_json(folder / "jobs.json", lambda jobs: jobs[5].update(run_attempt=1))
change_json(folder / f"{WRITER_ARTIFACT}-5/invocation.json", lambda item: item.update(run_attempt="1"))
for check in hold.CHECKS:
    cli_case(f"{check}: one leg's producer and invocation from attempt 1 beside attempt 2 refuse",
             folder, check, refusal="earlier than the current run attempt")

folder = variant("forced-producer-two-attempts")
change_json(folder / "jobs.json", lambda jobs: jobs[7].update(run_attempt=1))
change_json(folder / "go-test-events-1107/writer-hold-forced-order.json",
            lambda item: item.update(run_attempt="1"))
for check in ("writer-hold", "streams-operator-made"):
    cli_case(f"{check}: the forced-order producer and receipt from attempt 1 beside attempt 2 refuse",
             folder, check, refusal="earlier than the current run attempt")

folder = variant("missing-artifact")
shutil.rmtree(folder / f"{WRITER_ARTIFACT}-5")
cli_case("a missing selected leg artifact refuses", folder, refusal="missing downloaded artifact")

for field, value, refusal in (("head", "b" * 40, "another run, head"),
                               ("run_id", "10", "another run, head"),
                               ("run_attempt", "1", "differs from producer job attempt"),
                               ("entry", "envoy-infra-hold-writer-hold-4", "another run, head")):
    folder = variant("invocation-" + field)
    change_json(folder / f"{WRITER_ARTIFACT}-5/invocation.json", lambda item: item.update({field: value}))
    cli_case("wrong invocation " + field, folder, refusal=refusal)


def change_bep(folder, artifact, function):
    path = folder / artifact / "bep.json"
    events = [json.loads(line) for line in path.read_text().splitlines()]
    function(events)
    path.write_text("".join(json.dumps(event) + "\n" for event in events))


def duplicate_target(folder):
    configured = folder / "configured-plan/configured-plan.json"
    plan = json.loads(configured.read_text())
    entry = plan["entries"][0]
    group = entry["groups"][0]
    path = configured.parent / group["labels_file"]
    labels = sorted(path.read_text().splitlines() + [hold.WRITER])
    path.write_text("\n".join(labels) + "\n")
    group.update(count=len(labels), labels_sha256=hashlib.sha256(path.read_bytes()).hexdigest())
    dump(configured, plan)
    digest = hashlib.sha256(configured.read_bytes()).hexdigest()
    for invocation in folder.glob("bazel-bep-*/invocation.json"):
        change_json(invocation, lambda item: item.update(plan_sha256=digest))
    destination = folder / f"{WRITER_ARTIFACT}-1"
    (destination / "targets.txt").write_text("\n".join(labels) + "\n")
    source = folder / f"{WRITER_ARTIFACT}-5"
    rows = [json.loads(line) for line in (source / "bep.json").read_text().splitlines()]
    change_bep(folder, f"{WRITER_ARTIFACT}-1", lambda events: events.__setitem__(
        slice(-1, -1), [row for row in rows if "testResult" in row or "testSummary" in row]))
    shutil.copytree(source / "testlogs", destination / "testlogs", dirs_exist_ok=True)


folder = variant("duplicate-target-across-legs")
duplicate_target(folder)
cli_case("a target cannot acquire another occurrence in a sibling leg", folder,
         refusal="configured target repeats across unit/legs")

folder = variant("report-of-another-target")
change_bep(folder, f"{WRITER_ARTIFACT}-2", lambda events: [
    output.update(uri="file:///ci/testlogs/packages/envoy/infra/writerhold/holdnative/"
                      "holdnative_test/shard_1_of_1/test.log")
    for event in events if "testResult" in event
    for output in event["testResult"]["testActionOutput"] if output["name"] == "test.log"])
cli_case("a test.log under another target's testlogs refuses", folder,
         refusal="not a distinct report of this target/result")


for defect, update, refusal in (
    ("cached-local", {"cachedLocally": True}, "not executed"),
    ("cached-remote", {"executionInfo": {"cachedRemotely": True}}, "not executed"),
    ("borrowed-result-window", {"testAttemptStart": "2026-12-11T00:00:00Z"}, "outside its invocation"),
):
    folder = variant(defect)
    change_bep(folder, f"{WRITER_ARTIFACT}-5", lambda events: [
        event["testResult"].update(update) for event in events if "testResult" in event])
    cli_case(defect, folder, refusal=refusal)

# A FAILED Bazel target, in each form its native BEP carries: an attempt's result, the target's
# summary and the invocation's exit code (3: the build passed and a test failed).
for defect, mutate, refusal in (
    ("failed-result", lambda events: [event["testResult"].update(status="FAILED")
                                      for event in events if "testResult" in event],
     "a test result is not PASSED"),
    ("failed-summary", lambda events: [event["testSummary"].update(overallStatus="FAILED")
                                       for event in events if "testSummary" in event],
     "terminal summary is not PASSED"),
    ("failed-exit-code", lambda events: events[-1]["finished"]["exitCode"].update(code=3),
     "did not finish successfully"),
):
    folder = variant(defect)
    change_bep(folder, f"{WRITER_ARTIFACT}-5", mutate)
    cli_case(defect, folder, refusal=refusal)

folder = variant("borrowed-invocation-window")
change_bep(folder, f"{WRITER_ARTIFACT}-5", lambda events:
           events[0]["started"].update(startTime="2026-12-11T00:00:00Z"))
cli_case("an invocation from outside its actual producer refuses", folder, refusal="outside its exact producer interval")

for check, label in (("writer-hold", hold.WRITER), ("runtime-exclusion", hold.DRIVER)):
    for defect in ("missing", "duplicate", "skipped", "failure"):
        folder = variant(check + "-row-" + defect)
        path = next(path for path in folder.glob("bazel-bep-*/testlogs/**/test.xml")
                    if label[2:].replace(":", "/") + "/" in str(path))
        tree = ET.parse(path)
        suite = tree.getroot().find("testsuite")
        row = suite[0]
        if defect == "missing":
            suite.remove(row)
        elif defect == "duplicate":
            suite.append(ET.fromstring(ET.tostring(row)))
        else:
            ET.SubElement(row, defect)
        tree.write(path, encoding="unicode")
        cli_case(f"{check}: {defect} required row refuses", folder, check,
                 "repeated testcase" if defect == "duplicate" else
                 f"{defect} testcase" if defect in ("skipped", "failure") else "required xml row")

for profile in hold.FORCED_STEPS:
    folder = variant("missing-forced-" + profile)
    manifest = folder / "go-test-events-1107/writer-hold-forced-order.json"
    change_json(manifest, lambda item: item["invocations"].remove(
        next(row for row in item["invocations"] if row["profile"] == profile)))
    cli_case("each forced profile is mandatory: " + profile, folder, refusal="exactly three invocations")

folder = variant("duplicate-forced-profile")
change_json(folder / "go-test-events-1107/writer-hold-forced-order.json", lambda item:
            item["invocations"][1].update(profile="linked"))
cli_case("a duplicated forced profile refuses", folder, refusal="duplicate profile")

for profile in hold.FORCED_STEPS:
    folder = variant("forced-exit-code-" + profile)
    change_json(folder / "go-test-events-1107/writer-hold-forced-order.json", lambda item: next(
        receipt for receipt in item["invocations"] if receipt["profile"] == profile).update(exit_code=1))
    cli_case("forced " + profile + ": a non-zero exit_code refuses", folder, refusal="child exit_code is not 0")

for index, required in enumerate(hold.CHECKS["runtime-exclusion"]["xml"][hold.DRIVER]):
    folder = variant(f"runtime-required-{index}")
    path = next((folder / RUNTIME_ARTIFACT).glob("testlogs/**/test.xml"))
    tree = ET.parse(path)
    suite = tree.getroot().find("testsuite")
    suite.remove(next(row for row in suite if row.get("name") == required))
    tree.write(path, encoding="unicode")
    cli_case("every runtime version/case is mandatory: " + required, folder, "runtime-exclusion",
             refusal="required xml row " + required + ":")

for index, profile in enumerate(hold.FORCED_STEPS):
    for defect in ("missing-row", "duplicate-row", "skip", "fail", "cached"):
        folder = variant("forced-" + profile + "-" + defect)
        path = folder / f"go-test-events-1107/forced-order-TEST0{index}.jsonl"
        events = [json.loads(line) for line in path.read_text().splitlines()]
        terminal = next(event for event in events if event.get("Test") == hold.FORCED_WRITER_TESTS[0]
                        and event["Action"] == "pass")
        if defect == "missing-row":
            events = [event for event in events if event.get("Test") != hold.FORCED_WRITER_TESTS[0]]
            refusal = "expected one pass and no fail/skip"
        elif defect == "duplicate-row":
            events.append(dict(terminal))
            refusal = "expected one run and pass"
        elif defect in ("skip", "fail"):
            terminal["Action"] = defect
            refusal = f"has a {defect} event"
        else:
            terminal["Cached"] = True
            refusal = "cached Go events"
        body = "".join(json.dumps(event) + "\n" for event in events).encode()
        path.write_bytes(body)
        change_json(path.parent / "writer-hold-forced-order.json", lambda item: next(
            receipt for receipt in item["invocations"] if receipt["profile"] == profile
        )["events"][0].update(sha256=hashlib.sha256(body).hexdigest()))
        cli_case("forced " + profile + ": " + defect + " refuses", folder, refusal=refusal)
PY
)

while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<< "$cases"

summary "writer_hold_proofs.py policy, per-leg producer provenance and CLI refusals"
