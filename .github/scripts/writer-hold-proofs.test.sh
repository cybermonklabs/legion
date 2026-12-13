#!/usr/bin/env bash
# Test writer_hold_proofs.py's policy and CLI with synthetic retained native evidence, and its
# online run selection through a stand-in for the gh CLI.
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
from contextlib import redirect_stderr, redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import sys
import xml.etree.ElementTree as ET

sys.path.insert(0, sys.argv[1])
import writer_hold_proofs as hold


# What each check requires, written out here rather than read from the reader's constants, so
# that a row dropped from one of those constants fails a case below.
CHECKS = ("writer-hold", "runtime-exclusion", "streams-operator-made")
WRITER = "//packages/envoy/infra/writerhold:writerhold_test"
WRAPPER = "//packages/envoy/infra/writerhold:writerhold_buckets_2153_race_test"
DRIVER = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"
WRITER_TARGETS = (WRITER, WRAPPER, "//packages/envoy/infra/buckets:buckets_test",
                  "//packages/envoy/infra/writerhold/holdnative:holdnative_test")
SHARDS = {WRITER: 4, WRAPPER: 4}
ERROR_PATH_TESTS = (
    "TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold",
    "TestHoldStopsWhenAServerRestartIsSkipped",
    "TestHoldStopsWhenAStreamBarrierIsSkipped",
    "TestHoldRunsNoCallbackAfterAFailedProof",
    "TestHoldStopsOnAnAllowedServerOriginatedWrite",
)
RUNTIME_ROWS = ("TestRuntimeExclusion",) + tuple(
    f"TestRuntimeExclusion/{version}/{case}" for version in ("2.15.1", "2.15.3") for case in (
        "existing-client", "new-client", "reconnect", "new-ordinary-credential",
        "operator-auth-only", "queued-work", "server-originated-write", "unknown-row",
        "unenforcing-replica", "incomplete-restart", "unsupported-topology", "release", "abort"))
FORCED_WRITER_ROWS = (
    "TestForcedOrderHoldACreateAcrossTheRestart",
    "TestForcedOrderHoldAKVWriteAcrossTheRestart",
    "TestForcedOrderHoldBucketBarrierAcrossTheRestart",
    "TestForcedOrderHoldBucketBarrierWithinOneTerm",
    "TestForcedOrderHoldBucketBarrierLeaderChange",
)
CENSUS_ROW = "TestForcedOrderCensusBarrier"
FORCED = ["packages/envoy/scripts/forced-order.sh", "-C", "packages/envoy/infra", "-noskip"]
FORCED_COMMANDS = {
    "linked": FORCED + ["./writerhold/", "./streams/"],
    "2.15.3": FORCED + ["-server", "2.15.3", "./writerhold/", "./streams/"],
    "2.10.29": FORCED + ["-server", "2.10.29", "./writerhold/", "./streams/"],
}

IDENTITY = {"label": DRIVER, "configuration": {"id": "runtime-config"},
            "run": 1, "attempt": 1, "shard": 1}
COORDINATES = f"{DRIVER}: expected one unsharded result in run 1 attempt 1, found "
SHARDING = f"{DRIVER}: summary shardCount is "
RACE = "canonical Bazel command does not establish rules_go race=true:"


def judge_case(description, identities, *, shard_count=1, race="true", refusal=None):
    options = ([] if race is None else
               [{"optionName": "@@rules_go+//go/config:race", "optionValue": race}])
    events = [
        {"structuredCommandLine": {"commandLineLabel": "canonical", "sections": [
            {"optionList": {"option": options}},
        ]}},
        {"id": {"testSummary": {"label": DRIVER}},
         "testSummary": {"shardCount": shard_count}},
    ]
    results = {DRIVER: [(identity, {"status": "PASSED"}) for identity in identities]}
    report = {"reasons": []}
    policy = hold.judge_leg_policy(events, results, (DRIVER,), report)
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
WRITER_LABELS = sorted(WRITER_TARGETS + ("//.github/ci/jobs:envoy-infra-hold_steps",))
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


def event_fields(number=6707, repository="cybermonklabs/legion", event="pull_request"):
    """ci.yaml's event-fields.json: the event, GITHUB_SHA and the event's pull request."""
    pull = {"number": number, "draft": False,
            "head": {"sha": HEAD, "repo": {"full_name": repository}},
            "base": {"sha": BASE_SHA, "repo": {"full_name": "cybermonklabs/legion"}}}
    return {"event_name": event, "ref": f"refs/pull/{number}/merge", "sha": MERGE,
            "selects_as_pull_request": event == "pull_request",
            "pull_request": pull if event == "pull_request" else None,
            "merge_group": None, "inputs": None}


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
    dump(artifact("event-fields") / "event-fields.json", event_fields())
    plan = {"schema": 1, "head": MERGE, "ci_base_sha": BASE_SHA, "run_id": RUN, "run_attempt": "1",
            "selection_complete": True, "profile": "pull-request", "placement_error": "",
            "outputs": {"planner_failed": "false"}, "entries": [], "requested": {}}
    selections = [("writer-hold", leg, [label]) for leg, label in enumerate(WRITER_LABELS, 1)]
    selections.append((hold.RUNTIME_UNIT, 1, [DRIVER]))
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
            names = (RUNTIME_ROWS if label == DRIVER else
                     ERROR_PATH_TESTS if label in (WRITER, WRAPPER) else ("TestOther",))
            shards = SHARDS.get(label, 1)
            for shard in range(1, shards + 1):
                selected = [name for index, name in enumerate(names) if index % shards == shard - 1]
                relative = Path("testlogs") / label[2:].replace(":", "/") / f"shard_{shard}_of_{shards}"
                target = directory / relative
                target.mkdir(parents=True)
                suites = ET.Element("testsuites")
                suite = ET.SubElement(suites, "testsuite")
                for name in (["wrapper_receipt"] if label == WRAPPER else selected or ["TestOtherShard"]):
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
    for index, (profile, argv) in enumerate(FORCED_COMMANDS.items()):
        filename = f"forced-order-TEST0{index}.jsonl"
        events = [{"Time": NOW, "Action": "output", "Package": hold.WRITER_PACKAGE, "Output": profile + "\n"}]
        for package, names in ((hold.WRITER_PACKAGE, FORCED_WRITER_ROWS), (hold.STREAMS_PACKAGE, (CENSUS_ROW,))):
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
for check in CHECKS:
    cli_case(f"{check}: all five writer legs and separate producers pass only as parser evidence", BASE, check)


def listed(identifier):
    """A ci.yaml pull_request run at HEAD as the runs API lists it."""
    return {"id": identifier, "head_sha": HEAD, "path": hold.WORKFLOW, "event": "pull_request"}


def stand_in_gh(runs, artifacts):
    """A gh CLI that lists runs at HEAD, serves BASE as run RUN, and serves any other run only the
    artifact directories that artifacts maps (run id, artifact name) to."""
    api = f"repos/{hold.REPOSITORY}/"
    slurp = ("api", "--paginate", "--slurp")
    responses = {
        slurp + (api + f"actions/workflows/ci.yaml/runs?head_sha={HEAD}&event=pull_request&per_page=100",):
            json.dumps([{"workflow_runs": runs}]),
        ("api", api + f"actions/runs/{RUN}"): (BASE / "run.json").read_text(),
        slurp + (api + f"actions/runs/{RUN}/jobs?filter=latest&per_page=100",):
            json.dumps([{"jobs": json.loads((BASE / "jobs.json").read_text())}]),
        slurp + (api + f"actions/runs/{RUN}/artifacts?per_page=100",):
            json.dumps([{"artifacts": json.loads((BASE / "artifacts.json").read_text())}]),
        ("api", api + f"commits/{MERGE}?per_page=1"): (BASE / "merge-commit.json").read_text(),
    }

    def gh(*arguments):
        if arguments in responses:
            return responses[arguments]
        if arguments[:2] == ("run", "download") and arguments[3:5] == ("-R", hold.REPOSITORY):
            identifier, name, destination = arguments[2], arguments[6], arguments[8]
            source = BASE / name if identifier == RUN else artifacts.get((identifier, name))
            if source is not None and source.is_dir():
                shutil.copytree(source, destination)
                return ""
        raise hold.ci.Refused(f"gh {' '.join(arguments)} exited 1: no such run or artifact")
    return gh


def online_case(description, runs, artifacts=(), arguments=(), refusal=None, refused_runs=()):
    """Run the reader's CLI online on the stand-in gh. A case passes when the reader proves
    writer-hold from run RUN, or with refusal, refuses naming it; and its refused_runs holds one
    entry for each of refused_runs, in order, that begins with it."""
    hold.gh = stand_in_gh(runs, dict(artifacts))
    evidence = WORK / f"online-{len(list(WORK.glob('online-*')))}"
    sys.argv = [str(SCRIPT), "writer-hold", "--head", HEAD, "--evidence", str(evidence), *arguments]
    stdout, stderr = io.StringIO(), io.StringIO()
    with redirect_stdout(stdout), redirect_stderr(stderr):
        code = hold.main()
    try:
        report = json.loads(stdout.getvalue())
        listed_runs = report["refused_runs"]
        passed = (len(listed_runs) == len(refused_runs)
                  and all(entry.startswith(expected) for entry, expected in zip(listed_runs, refused_runs))
                  and (code == 0 and report["state"] == "proven" and report["live_ci_proof"] is True
                       and str(report["run_id"]) == RUN and not report["reasons"]
                       if refusal is None else
                       code == 1 and report["state"] == "refused"
                       and any(refusal in reason for reason in report["reasons"])))
    except (ValueError, KeyError, TypeError):
        passed = False
    if not passed:
        print(f"    {description}: {code}\n{stdout.getvalue()}\n{stderr.getvalue()}", file=sys.stderr)
    print(f"{description}\t{str(passed).lower()}")


OTHER_PULL = WORK / "gh-event-fields-6708"
dump(OTHER_PULL / "event-fields.json", event_fields(number=6708))
FORK = WORK / "gh-event-fields-fork"
dump(FORK / "event-fields.json", event_fields(repository="someone/legion"))

online_case("online: pull request 6707's one run at the head is proven", [listed(9)])
# Red first: the reader took the newest pull_request run at the head, whichever pull request ran it.
online_case("online: a newer run at the head whose event-fields names pull request 6708 is refused, "
            "and pull request 6707's run is proven", [listed(9), listed(10)],
            [(("10", "event-fields"), OTHER_PULL)],
            refused_runs=["run 10: event-fields names a 'pull_request' event of pull request 6708 "
                          "with head repository 'cybermonklabs/legion', not pull request 6707"])
online_case("online: --run naming pull request 6708's run refuses, naming that pull request",
            [listed(9), listed(10)], [(("10", "event-fields"), OTHER_PULL)], ("--run", "10"),
            refusal="is one of pull request 6707: run 10: event-fields names a 'pull_request' event "
                    "of pull request 6708", refused_runs=["run 10: "])
online_case("online: a newer run with no event-fields artifact is refused as missing, and pull "
            "request 6707's run is proven", [listed(9), listed(11)],
            refused_runs=["run 11: event-fields artifact is missing or unreadable"])
online_case("online: the only run at the head, from another head repository, refuses", [listed(12)],
            [(("12", "event-fields"), FORK)],
            refusal="pull request 6707 with head repository 'someone/legion', not pull request 6707 "
                    "with head repository cybermonklabs/legion", refused_runs=["run 12: "])


def variant(name):
    folder = WORK / name
    shutil.copytree(BASE, folder)
    return folder


# Every mode reads the run's own record of its event and refuses one of any other pull request.
for slug, description, fields, refusal in (
    ("event-fields-6708", "event-fields naming pull request 6708 refuses", event_fields(number=6708),
     "event-fields names a 'pull_request' event of pull request 6708 with head repository "
     "'cybermonklabs/legion', not pull request 6707 with head repository cybermonklabs/legion"),
    ("event-fields-fork", "event-fields naming another head repository refuses",
     event_fields(repository="someone/legion"),
     "pull request 6707 with head repository 'someone/legion', not pull request 6707"),
    ("event-fields-merge-group", "event-fields of a merge_group event refuses",
     event_fields(event="merge_group"), "event-fields names a 'merge_group' event of no pull request"),
):
    folder = variant(slug)
    dump(folder / "event-fields/event-fields.json", fields)
    for check in CHECKS:
        cli_case(f"{check}: {description}", folder, check, refusal, only=True)

folder = variant("event-fields-unreadable")
(folder / "event-fields/event-fields.json").write_text("{\n")
cli_case("an event-fields.json that is not JSON refuses", folder,
         refusal="event-fields artifact is missing or unreadable", only=True)

folder = variant("event-fields-missing")
shutil.rmtree(folder / "event-fields")
change_json(folder / "artifacts.json", lambda artifacts: artifacts.remove(
    next(artifact for artifact in artifacts if artifact["name"] == "event-fields")))
cli_case("a run with no event-fields artifact refuses", folder,
         refusal="needed artifact 'event-fields': expected one, found 0", only=True)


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
for check in CHECKS:
    cli_case(f"{check}: a plan and invocations at the run's test merge commit, unlike its head_sha, pass",
             BASE, check)

# GitHub's record of the merge commit in merge-commit.json names the plan's head and exactly two
# parents, the run's head_sha second. Its first parent must be the plan's ci_base_sha, which the
# changes job took from that same parent: a consistency check between two records of one merge.
FIRST_PARENT = "differs from the configured plan's ci_base_sha"
for slug, description, record, checks, refusal in (
    ("merge-second-parent", "a merge commit whose second parent is another commit refuses",
     merge_record(parents=(BASE_SHA, OTHER)), CHECKS,
     f"second parent '{OTHER}' is not the run's head_sha {HEAD}"),
    ("merge-first-parent", "a merge commit whose first parent is not the plan's ci_base_sha refuses",
     merge_record(parents=(OTHER, HEAD)), CHECKS, f"first parent '{OTHER}' {FIRST_PARENT} {BASE_SHA}"),
    ("merge-swapped-parents", "a merge commit with the head as its first parent refuses",
     merge_record(parents=(HEAD, BASE_SHA)), ("writer-hold",), f"first parent '{HEAD}' {FIRST_PARENT} {BASE_SHA}"),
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
for check in CHECKS:
    cli_case(f"{check}: a plan whose ci_base_sha is not the merge commit's first parent refuses", folder, check,
             refusal=f"first parent '{BASE_SHA}' {FIRST_PARENT} {OTHER}", only=True)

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
for check in CHECKS:
    cli_case(f"{check}: a plan and invocations at the run's head_sha refuse", folder, check,
             refusal="expected two parents", only=True)

folder = variant("invocation-at-head")
change_json(folder / f"{WRITER_ARTIFACT}-1/invocation.json", lambda item: item.update(head=HEAD))
for check in CHECKS:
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
for check in CHECKS:
    cli_case(f"{check}: producers of attempt 2 refuse when the run's current attempt is 3", folder, check,
             refusal="earlier than the current run attempt")

folder = variant("leg-producer-two-attempts")
change_json(folder / "jobs.json", lambda jobs: jobs[5].update(run_attempt=1))
change_json(folder / f"{WRITER_ARTIFACT}-5/invocation.json", lambda item: item.update(run_attempt="1"))
for check in CHECKS:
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
    labels = sorted(path.read_text().splitlines() + [WRITER])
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

for check, label in (("writer-hold", WRITER), ("runtime-exclusion", DRIVER)):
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

# Each pinned requirement on its own: evidence that lacks one target or row refuses, naming it.
for leg, target in enumerate(WRITER_LABELS, 1):
    if target not in WRITER_TARGETS:
        continue

    def unplan(plan):
        next(entry for entry in plan["entries"]
             if entry["unit"] == "writer-hold" and entry["leg"] == leg)["selected"] = False
        plan["requested"][hold.BAZEL_JOB]["writer-hold"].remove(leg)

    folder = variant(f"writer-hold-leg-{leg}-unplanned")
    change_plan(folder, unplan)
    cli_case(f"writer-hold: a plan that does not select {target} refuses", folder,
             refusal=f"writer-hold: configured plan omits required targets: {target}")


def report_holding(folder, label, kind, text):
    """The test.xml or test.log of one of label's shards in folder whose text holds text."""
    return next(path for path in folder.glob(f"bazel-bep-*/testlogs/{label[2:].replace(':', '/')}/*/{kind}")
                if text in path.read_text())


for name in ERROR_PATH_TESTS:
    folder = variant("writer-xml-without-" + name)
    path = report_holding(folder, WRITER, "test.xml", f'"{name}"')
    tree = ET.parse(path)
    next(case for case in tree.getroot().iter("testcase") if case.get("name") == name).set("name", "TestOtherShard")
    tree.write(path, encoding="unicode")
    for check in ("writer-hold", "runtime-exclusion"):
        cli_case(f"{check}: the native writer's test.xml without {name} refuses", folder, check,
                 refusal=f"{WRITER}: required xml row {name}:", only=True)
    folder = variant("wrapper-log-without-" + name)
    path = report_holding(folder, WRAPPER, "test.log", f"--- PASS: {name} ")
    path.write_text(path.read_text().replace(f"--- PASS: {name} (0.01s)\n", ""))
    cli_case(f"writer-hold: the 2.15.3 wrapper's test.log without {name} refuses", folder,
             refusal=f"{WRAPPER}: required logs row {name}:", only=True)

for index, required in enumerate(RUNTIME_ROWS):
    folder = variant(f"runtime-required-{index}")
    path = next((folder / RUNTIME_ARTIFACT).glob("testlogs/**/test.xml"))
    tree = ET.parse(path)
    suite = tree.getroot().find("testsuite")
    suite.remove(next(row for row in suite if row.get("name") == required))
    tree.write(path, encoding="unicode")
    cli_case("every runtime version/case is mandatory: " + required, folder, "runtime-exclusion",
             refusal="required xml row " + required + ":")

for profile in FORCED_COMMANDS:
    folder = variant("missing-forced-" + profile)
    manifest = folder / "go-test-events-1107/writer-hold-forced-order.json"
    change_json(manifest, lambda item: item["invocations"].remove(
        next(row for row in item["invocations"] if row["profile"] == profile)))
    cli_case("each forced profile is mandatory: " + profile, folder, refusal="exactly three invocations")

folder = variant("duplicate-forced-profile")
change_json(folder / "go-test-events-1107/writer-hold-forced-order.json", lambda item:
            item["invocations"][1].update(profile="linked"))
cli_case("a duplicated forced profile refuses", folder, refusal="duplicate profile")

for profile in FORCED_COMMANDS:
    folder = variant("forced-exit-code-" + profile)
    change_json(folder / "go-test-events-1107/writer-hold-forced-order.json", lambda item: next(
        receipt for receipt in item["invocations"] if receipt["profile"] == profile).update(exit_code=1))
    cli_case("forced " + profile + ": a non-zero exit_code refuses", folder, refusal="child exit_code is not 0")


def rewrite_forced(folder, profile, function):
    """Replace profile's forced-order events with function's result and give its receipt the new digest."""
    path = folder / f"go-test-events-1107/forced-order-TEST0{list(FORCED_COMMANDS).index(profile)}.jsonl"
    events = function([json.loads(line) for line in path.read_text().splitlines()])
    body = "".join(json.dumps(event) + "\n" for event in events).encode()
    path.write_bytes(body)
    change_json(path.parent / "writer-hold-forced-order.json", lambda item: next(
        receipt for receipt in item["invocations"] if receipt["profile"] == profile
    )["events"][0].update(sha256=hashlib.sha256(body).hexdigest()))


def forced_defect(defect):
    def mutate(events):
        terminal = next(event for event in events if event.get("Test") == FORCED_WRITER_ROWS[0]
                        and event["Action"] == "pass")
        if defect == "missing-row":
            return [event for event in events if event.get("Test") != FORCED_WRITER_ROWS[0]]
        if defect == "duplicate-row":
            return events + [dict(terminal)]
        if defect in ("skip", "fail"):
            terminal["Action"] = defect
        else:
            terminal["Cached"] = True
        return events
    return mutate


for profile in FORCED_COMMANDS:
    for defect, refusal in (("missing-row", "expected one pass and no fail/skip"),
                            ("duplicate-row", "expected one run and pass"),
                            ("skip", "has a skip event"), ("fail", "has a fail event"),
                            ("cached", "cached Go events")):
        folder = variant("forced-" + profile + "-" + defect)
        rewrite_forced(folder, profile, forced_defect(defect))
        cli_case("forced " + profile + ": " + defect + " refuses", folder, refusal=refusal)

for check, package, name in ([("writer-hold", hold.WRITER_PACKAGE, name) for name in FORCED_WRITER_ROWS]
                             + [("streams-operator-made", hold.STREAMS_PACKAGE, CENSUS_ROW)]):
    folder = variant("forced-linked-without-" + name)
    rewrite_forced(folder, "linked", lambda events: [event for event in events if event.get("Test") != name])
    cli_case(f"{check}: linked forced-order events without {name} refuse", folder, check,
             refusal=f"forced-order linked {package}/{name}: expected one pass")
PY
)

while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<< "$cases"

summary "writer_hold_proofs.py policy, per-leg producer provenance, run selection and CLI refusals"
