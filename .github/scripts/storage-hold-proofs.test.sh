#!/usr/bin/env bash
# Test storage_hold_proofs.py through its CLI with synthetic retained evidence.
# Fixtures cover the declared populations, not live CI proof. No case runs Go or Bazel
# or reaches the network. Run from anywhere: bash .github/scripts/storage-hold-proofs.test.sh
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
import storage_hold_proofs as reader

SCRIPT = Path(sys.argv[1]) / "storage_hold_proofs.py"
WORK = Path(sys.argv[2])
HEAD = "a" * 40
# A pull_request run's GITHUB_SHA is GitHub's test merge of HEAD into BASE_SHA. CI stamps that merge
# commit on the configured plan and each Bazel invocation; the run, its jobs and its artifacts carry
# HEAD, and the reader writes go-legs-source.json at HEAD. OTHER is a commit that is neither.
BASE_SHA = "c" * 40
MERGE = "d" * 40
OTHER = "b" * 40
START = "2026-12-12T00:00:00Z"
END = "2026-12-12T00:01:00Z"
NOW = "2026-12-12T00:00:20Z"
RUN = 9
NATIVE_FILE = Path("go-test-events-1103/database-skips-synthetic.jsonl")
UNRELATED = reader.MODULE + "/parserfixture"


def dump(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True) + "\n")


def merge_record(sha=MERGE, parents=(BASE_SHA, HEAD)):
    """GitHub's record of a commit, as repos/<repo>/commits/<sha> answers, cut to what the reader reads."""
    return {"sha": sha, "parents": [{"sha": parent} for parent in parents]}


def job(name, identifier, *, attempt=2, step=None):
    return {"id": identifier, "name": name, "head_sha": HEAD, "run_id": RUN,
            "run_attempt": attempt, "status": "completed", "conclusion": "success",
            "check_run_url": f"https://api.github.com/repos/{reader.hold.REPOSITORY}/check-runs/{identifier + 1000}",
            "started_at": START, "completed_at": END,
            "steps": [] if step is None else [{"name": step, "status": "completed", "conclusion": "success",
                                               "started_at": START, "completed_at": END}]}


def fixture(folder, check):
    spec = reader.CHECKS[check]
    dump(folder / "request.json", {"repository": reader.hold.REPOSITORY, "check": check,
                                 "head": HEAD, "run_id": str(RUN)})
    dump(folder / "run.json", {"id": RUN, "head_sha": HEAD, "path": reader.hold.WORKFLOW,
                             "event": "pull_request", "run_attempt": 2, "status": "completed"})
    dump(folder / "merge-commit.json", merge_record())
    # JSON is valid YAML. All required native packages share one unsplit envoy-go leg.
    dump(folder / "go-legs.yaml", {"packages/envoy": {"envoy-go": {1: sorted(spec["native"])}}})
    dump(folder / "go-legs-source.json", {"head": HEAD, "path": reader.CONFIG,
         "sha256": hashlib.sha256((folder / "go-legs.yaml").read_bytes()).hexdigest()})
    writers = {leg: job(reader.hold.JOB_PREFIX + str(leg) + ")", 110 + leg) for leg in (2, 4, 5)}
    for leg, producer in writers.items():
        producer.update(started_at=f"2026-12-12T00:{leg:02d}:00Z",
                        completed_at=f"2026-12-12T00:{leg:02d}:59Z")
    infra = job(reader.INFRA_JOB, 101)
    changes = job("changes", 102, attempt=1)
    native = job("envoy-go / envoy-go (leg 1)", 103, step=reader.NATIVE_STEP)
    dump(folder / "jobs.json", [*writers.values(), infra, changes, native])
    artifacts = []

    def artifact(name, producer):
        artifacts.append({"id": 10000 + len(artifacts), "name": name, "expired": False,
                          "created_at": producer["completed_at"], "workflow_run": {"id": RUN, "head_sha": HEAD}})
        directory = folder / name
        directory.mkdir(parents=True)
        return directory

    configured = artifact("configured-plan", changes)
    plan = {"schema": 1, "head": MERGE, "ci_base_sha": BASE_SHA, "run_id": str(RUN), "run_attempt": "1",
            "selection_complete": True, "profile": "pull-request", "placement_error": "",
            "outputs": {"planner_failed": "false"}, "entries": [], "requested": {}}
    selections = [(reader.WRITER_UNIT, 2, (reader.HR,)),
                  (reader.WRITER_UNIT, 4, (reader.W151,)),
                  (reader.WRITER_UNIT, 5, (reader.W,)),
                  (reader.INFRA_UNIT, 1, tuple(label for label in spec["xml"] if label not in (reader.HR, reader.W)))]
    workflow = ".github/workflows/ci-job-envoy-infra-go.yaml"
    for unit, leg, labels in selections:
        caller, name = unit.split("/")
        configuration = caller + "-" + name if unit == reader.WRITER_UNIT else caller
        relative = f"{caller}/{name}.{leg}.txt"
        path = configured / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("\n".join(sorted(labels)) + "\n")
        plan["entries"].append({"entry": configuration + f"-{leg}", "caller": caller, "unit": name,
            "leg": leg, "workflow": workflow, "job": caller,
            "matrix": {"leg": leg} if unit == reader.WRITER_UNIT else {}, "selected": True, "groups": [
                {"configuration": configuration, "execution": "bazel", "command": "test",
                 "labels_file": relative, "labels_sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
                 "count": len(labels)}]})
        plan["requested"].setdefault(caller, {}).setdefault(name, []).append(leg)
    dump(configured / "configured-plan.json", plan)
    digest = hashlib.sha256((configured / "configured-plan.json").read_bytes()).hexdigest()
    for entry, (unit, leg, labels) in zip(plan["entries"], selections):
        producer = writers[leg] if unit == reader.WRITER_UNIT else infra
        directory = artifact(reader.ci.artifact_prefix(unit) + f"-{leg}", producer)
        dump(directory / "invocation.json", {"head": MERGE, "run_id": str(RUN), "plan_run_attempt": "1",
             "run_attempt": "2", "plan_sha256": digest, "workflow": entry["workflow"],
             "entry": entry["entry"], "configuration": entry["groups"][0]["configuration"]})
        (directory / "targets.txt").write_text("\n".join(sorted(labels)) + "\n")
        events = [{"id": {"started": {}}, "started": {"command": "test", "startTime": producer["started_at"]}},
            {"id": {"structuredCommandLine": {}}, "structuredCommandLine": {
                "commandLineLabel": "canonical", "sections": [{"optionList": {"option": [
                    {"optionName": "@rules_go//go/config:race", "optionValue": "true"}]}}]}}]
        for label in labels:
            names = spec["wrapper"] if label == reader.W151 else spec["xml"][label]
            shards = 4 if label in (reader.W, reader.W151) else 1
            parents = sorted({name.split("/")[0] for name in names})
            for shard in range(1, shards + 1):
                selected = [name for name in names if parents.index(name.split("/")[0]) % shards == shard - 1]
                relative = Path("testlogs") / label[2:].replace(":", "/") / f"shard_{shard}_of_{shards}"
                target = directory / relative
                target.mkdir(parents=True)
                suites = ET.Element("testsuites")
                suite = ET.SubElement(suites, "testsuite")
                for name in (["wrapper_receipt"] if label == reader.W151 else selected or ["TestOtherShard"]):
                    ET.SubElement(suite, "testcase", name=name)
                ET.ElementTree(suites).write(target / "test.xml", encoding="unicode")
                lines = [f"    --- PASS: {name} (0.00s)" for name in selected]
                lines += ["PASS", f"ok  {reader.hold.WRITER_PACKAGE} 0.001s"] if label == reader.W151 else ["PASS"]
                if label == reader.W151:
                    lines += [f"--- PASS: {name} (0.01s)" for name in (
                        "TestRestoreVerificationFailureKeepsWritersHeld",
                        "TestRestoreVerificationFailureCannotBeClearedByWaiting",
                    )]
                    lines += ["PASS", f"ok  {reader.hold.WRITER_PACKAGE}/heldstore 0.01s"]
                (target / "test.log").write_text("\n".join(lines) + "\n")
                identity = {"label": label, "configuration": {"id": "race-config"}, "run": 1, "attempt": 1, "shard": shard}
                events.append({"id": {"testResult": identity}, "testResult": {"status": "PASSED",
                    "testAttemptStart": producer["started_at"], "testAttemptDuration": "0.01s",
                    "testActionOutput": [{"name": name, "uri": "file:///ci/" + str(relative / name)}
                                         for name in ("test.xml", "test.log")]}})
            events.append({"id": {"testSummary": {"label": label}}, "testSummary": {
                "overallStatus": "PASSED", "totalRunCount": shards, "shardCount": shards}})
        events.append({"id": {"buildFinished": {}}, "finished": {
            "finishTime": producer["completed_at"], "exitCode": {"code": 0}}, "lastMessage": True})
        (directory / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
    artifact(NATIVE_FILE.parent.name, native)
    events = [{"Time": NOW, "Action": "pass", "Package": reader.MODULE + "/" + package,
               **({"Test": name} if name else {})}
              for package, names in spec["native"].items() for name in ("",) + names]
    events.append({"Time": NOW, "Action": "pass", "Package": UNRELATED})
    (folder / NATIVE_FILE).write_text("".join(json.dumps(event) + "\n" for event in events))
    dump(folder / "artifacts.json", artifacts)


def cache_hit(folder, unit, label, hit):
    """Mark each Bazel result of label in its actual selected leg as cached."""
    matches = [path.parent / "bep.json" for path in folder.glob(reader.ci.artifact_prefix(unit) + "-*/targets.txt")
               if label in path.read_text().splitlines()]
    assert len(matches) == 1
    bep = matches[0]
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    for event in events:
        if event["id"].get("testResult", {}).get("label") == label:
            event["testResult"].update(hit)
    bep.write_text("".join(json.dumps(event) + "\n" for event in events))


def duplicate_target(folder):
    path = folder / "configured-plan/configured-plan.json"
    plan = json.loads(path.read_text())
    entry = next(entry for entry in plan["entries"] if entry["unit"] == "writer-hold" and entry["leg"] == 5)
    group = entry["groups"][0]
    labels_file = path.parent / group["labels_file"]
    labels = sorted(labels_file.read_text().splitlines() + [reader.HR])
    labels_file.write_text("\n".join(labels) + "\n")
    group.update(count=len(labels), labels_sha256=hashlib.sha256(labels_file.read_bytes()).hexdigest())
    dump(path, plan)
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    for invocation in folder.glob("bazel-bep-*/invocation.json"):
        value = json.loads(invocation.read_text())
        value["plan_sha256"] = digest
        dump(invocation, value)
    prefix = reader.ci.artifact_prefix(reader.WRITER_UNIT)
    source, destination = folder / f"{prefix}-2", folder / f"{prefix}-5"
    (destination / "targets.txt").write_text("\n".join(labels) + "\n")
    incoming = [json.loads(line) for line in (source / "bep.json").read_text().splitlines()]
    path = destination / "bep.json"
    events = [json.loads(line) for line in path.read_text().splitlines()]
    events[-1:-1] = [event for event in incoming if "testResult" in event or "testSummary" in event]
    path.write_text("".join(json.dumps(event) + "\n" for event in events))
    shutil.copytree(source / "testlogs", destination / "testlogs", dirs_exist_ok=True)


def receipt_heads(folder):
    """The commit the configured plan carries, those the Bazel invocations carry, and those the run,
    its jobs, its artifacts and go-legs-source.json carry."""
    def read(name):
        return json.loads((folder / name).read_text())
    others = {read("run.json")["head_sha"], read("go-legs-source.json")["head"]}
    others.update(job["head_sha"] for job in read("jobs.json"))
    others.update(item["workflow_run"]["head_sha"] for item in read("artifacts.json"))
    return (read("configured-plan/configured-plan.json")["head"],
            {json.loads(path.read_text())["head"] for path in folder.glob("bazel-bep-*/invocation.json")},
            others)


def case(description, check, arguments, state, status, predicate):
    completed = subprocess.run([sys.executable, str(SCRIPT), check, *map(str, arguments)],
                               capture_output=True, text=True, check=False)
    try:
        report = json.loads(completed.stdout)
        passed = (completed.returncode == status and report["state"] == state
                  and report["ci_proof"] is False and predicate(report))
    except (ValueError, KeyError, TypeError):
        passed = False
    if not passed:
        print(f"    {description}: expected {state}, exit {status}; got exit {completed.returncode}:\n"
              f"{completed.stdout}\n{completed.stderr}", file=sys.stderr)
    print(f"{description}\t{str(passed).lower()}")


for check in ("topology", "lower"):
    base = WORK / check
    fixture(base, check)
    event_count = 1 + sum(1 + len(names) for names in reader.CHECKS[check]["native"].values())
    case(f"{check}: all selected matrix legs pass only as an offline parser check", check, ["--offline", base],
         "parser-passed", 0, lambda report: report["reasons"] == []
         and report["evidence_kind"] == "offline-parser-check"
         and report["units"][reader.WRITER_UNIT]["planned_legs"] == [2, 4, 5]
         and set(report["units"][reader.WRITER_UNIT]["legs"]) == {"2", "4", "5"}
         and len({leg["job_id"] for leg in report["units"][reader.WRITER_UNIT]["legs"].values()}) == 3
         and report["units"][reader.INFRA_UNIT]["planned_legs"] == [1]
         and all(not population["missing"] for population in report["populations"])
         and all(population["files"] == [{"file": str(NATIVE_FILE), "events": event_count}]
                 for population in report["populations"] if population["kind"] == "native-go-events"))

    # A live pull_request run's receipts: the configured plan and the invocations carry the run's
    # test merge commit, unlike its head_sha, which every other receipt carries.
    print(f"{check}: the fixture's plan and invocations carry the test merge commit and its other receipts "
          "the head_sha\t" + str(receipt_heads(base) == (MERGE, {MERGE}, {HEAD})).lower())
    case(f"{check}: a plan and invocations at the run's test merge commit, unlike its head_sha, pass",
         check, ["--offline", base], "parser-passed", 0,
         lambda report: report["reasons"] == [] and report["head"] == HEAD and report["merge_commit"] == MERGE
         and set(report["units"][reader.WRITER_UNIT]["legs"]) == {"2", "4", "5"}
         and set(report["units"][reader.INFRA_UNIT]["legs"]) == {"1"})

    # The reader proves the merge commit from GitHub's record of it in merge-commit.json: that record
    # names the plan's head and exactly two parents, the plan's ci_base_sha and then the run's head_sha.
    # Without that proof it reads no configured plan and no leg.
    for slug, description, record, refusal in (
        ("merge-first-parent", "a merge commit whose first parent is not the plan's ci_base_sha refuses",
         merge_record(parents=(OTHER, HEAD)),
         f"first parent '{OTHER}' is not the configured plan's ci_base_sha {BASE_SHA}"),
        ("merge-second-parent", "a merge commit whose second parent is not the run's head_sha refuses",
         merge_record(parents=(BASE_SHA, OTHER)), f"second parent '{OTHER}' is not the run's head_sha {HEAD}"),
        ("merge-record-missing", "a missing merge commit record refuses",
         None, "merge-commit.json: missing or malformed commit record"),
    ):
        folder = WORK / f"{check}-{slug}"
        shutil.copytree(base, folder)
        if record is None:
            (folder / "merge-commit.json").unlink()
        else:
            dump(folder / "merge-commit.json", record)
        case(f"{check}: {description}", check, ["--offline", folder], "refused", 1,
             lambda report: any(reason.startswith("test merge commit: ") and refusal in reason
                                for reason in report["reasons"])
             and report["merge_commit"] is None
             and all(not unit["legs"] for unit in report["units"].values()))

    folder = WORK / f"{check}-invocation-at-head"
    shutil.copytree(base, folder)
    leg5 = reader.ci.artifact_prefix(reader.WRITER_UNIT) + "-5"
    path = folder / leg5 / "invocation.json"
    dump(path, {**json.loads(path.read_text()), "head": HEAD})
    case(f"{check}: a leg invocation at the run's head_sha, not the test merge commit, refuses", check,
         ["--offline", folder], "refused", 1,
         lambda report: any(reason.startswith(leg5 + ": ")
                            and "native evidence belongs to another run, head" in reason
                            for reason in report["reasons"])
         and report["merge_commit"] == MERGE
         and set(report["units"][reader.WRITER_UNIT]["legs"]) == {"2", "4"})

    missing = WORK / f"{check}-missing-test"
    shutil.copytree(base, missing)
    xml = next(missing.glob("bazel-bep-*/testlogs/**/heldroute_test/**/test.xml"))
    tree = ET.parse(xml)
    required = "TestHeldTopologyRoute" if check == "topology" else "TestHeldLowerRoute"
    suite = tree.getroot().find("testsuite")
    suite.remove(next(row for row in suite if row.get("name") == required))
    tree.write(xml, encoding="unicode")
    case(f"{check}: an absent required named test refuses", check, ["--offline", missing], "refused", 1,
         lambda report: any(required in reason and "expected one pass" in reason for reason in report["reasons"]))

    for defect, event, refusal in (
        ("malformed", {"Time": NOW, "Action": 7, "Package": UNRELATED}, "event has no Package or Action"),
        ("invalid-time", {"Time": "invalid", "Action": "pass", "Package": UNRELATED}, "invalid event or step time"),
        ("out-of-step", {"Time": "2026-12-12T00:02:00Z", "Action": "pass", "Package": UNRELATED}, "event is outside"),
    ):
        folder = WORK / f"{check}-{defect}"
        shutil.copytree(base, folder)
        with (folder / NATIVE_FILE).open("a") as stream:
            stream.write(json.dumps(event) + "\n")
        case(f"{check}: an unrelated {defect} event refuses", check, ["--offline", folder], "refused", 1,
             lambda report: any(refusal in reason for reason in report["reasons"])
             and all(population["files"] == [{"file": str(NATIVE_FILE), "events": event_count + 1}]
                     for population in report["populations"] if population["kind"] == "native-go-events"))

    empty = WORK / f"{check}-empty-events"
    shutil.copytree(base, empty)
    (empty / NATIVE_FILE).write_text(" \n\n")
    case(f"{check}: an empty native file refuses and keeps its file evidence", check, ["--offline", empty],
         "refused", 1, lambda report: any("empty native events file" in reason for reason in report["reasons"])
         and all(population["files"] == [{"file": str(NATIVE_FILE), "events": 0}]
                 for population in report["populations"] if population["kind"] == "native-go-events"))

    # envoy-infra-build's cache hits count; a writer-hold result counts only when executed.
    for execution, hit in (("reused-local", {"cachedLocally": True}),
                           ("reused-remote", {"executionInfo": {"cachedRemotely": True}})):
        folder = WORK / f"{check}-infra-{execution}"
        shutil.copytree(base, folder)
        cache_hit(folder, reader.INFRA_UNIT, reader.S, hit)
        case(f"{check}: a {execution} envoy-infra-build result passes as an offline parser check", check,
             ["--offline", folder], "parser-passed", 0, lambda report: report["reasons"] == []
             and [row["execution"] for row in report["units"][reader.INFRA_UNIT]["legs"]["1"]["results"]
                  if row["id"]["label"] == reader.S] == [execution])

        folder = WORK / f"{check}-writer-{execution}"
        shutil.copytree(base, folder)
        cache_hit(folder, reader.WRITER_UNIT, reader.HR, hit)
        case(f"{check}: a {execution} writer-hold result refuses", check, ["--offline", folder], "refused", 1,
             lambda report: report["reasons"] == [f"{reader.HR} shard 1 run 1 attempt 1: {execution}, not executed"])

    for defect, mutate, refusal in (
        ("missing-producer", lambda jobs: jobs.pop(2), "expected one job"),
        ("duplicate-producer", lambda jobs: jobs.append(dict(jobs[2])), "expected one job"),
        ("duplicate-id", lambda jobs: jobs[2].update(id=jobs[1]["id"]), "duplicate producer"),
        ("wrong-head", lambda jobs: jobs[2].update(head_sha="b" * 40), "another head or run"),
        ("wrong-run", lambda jobs: jobs[2].update(run_id=10), "another head or run"),
        ("wrong-attempt", lambda jobs: jobs[2].update(run_attempt=1), "job run_attempt"),
        ("skipped-producer", lambda jobs: jobs[2].update(conclusion="skipped"), "expected completed/success"),
    ):
        folder = WORK / f"{check}-{defect}"
        shutil.copytree(base, folder)
        path = folder / "jobs.json"
        jobs = json.loads(path.read_text())
        mutate(jobs)
        dump(path, jobs)
        case(f"{check}: {defect} refuses", check, ["--offline", folder], "refused", 1,
             lambda report: any(refusal in reason for reason in report["reasons"]))

    for leg in (2, 4, 5):
        folder = WORK / f"{check}-missing-leg-{leg}"
        shutil.copytree(base, folder)
        shutil.rmtree(folder / (reader.ci.artifact_prefix(reader.WRITER_UNIT) + f"-{leg}"))
        case(f"{check}: every selected artifact is mandatory, leg {leg}", check,
             ["--offline", folder], "refused", 1,
             lambda report: any("missing downloaded artifact" in reason for reason in report["reasons"]))

    for defect, timestamp in (("outside-producer", "2026-12-12T00:09:00Z"),
                              ("borrowed-from-leg-4", "2026-12-12T00:04:59Z")):
        folder = WORK / f"{check}-{defect}"
        shutil.copytree(base, folder)
        path = folder / "artifacts.json"
        artifacts = json.loads(path.read_text())
        next(item for item in artifacts if item["name"].endswith("writer-hold-5"))["created_at"] = timestamp
        dump(path, artifacts)
        case(f"{check}: {defect} artifact refuses", check, ["--offline", folder], "refused", 1,
             lambda report: any("outside exact job/attempt" in reason for reason in report["reasons"]))

    for field, value, refusal in (
        ("head", "b" * 40, "another run, head"),
        ("run_id", "10", "another run, head"),
        ("run_attempt", "1", "differs from producer job attempt"),
        ("entry", "envoy-infra-hold-writer-hold-4", "another run, head"),
    ):
        folder = WORK / f"{check}-invocation-{field}"
        shutil.copytree(base, folder)
        path = folder / (reader.ci.artifact_prefix(reader.WRITER_UNIT) + "-5") / "invocation.json"
        value_object = json.loads(path.read_text())
        value_object[field] = value
        dump(path, value_object)
        case(f"{check}: wrong invocation {field} refuses", check, ["--offline", folder], "refused", 1,
             lambda report: any(refusal in reason for reason in report["reasons"]))

    for defect in ("duplicate-row", "skipped-row", "borrowed-result"):
        folder = WORK / f"{check}-{defect}"
        shutil.copytree(base, folder)
        if defect == "borrowed-result":
            path = folder / (reader.ci.artifact_prefix(reader.WRITER_UNIT) + "-5") / "bep.json"
            events = [json.loads(line) for line in path.read_text().splitlines()]
            for event in events:
                if "testResult" in event:
                    event["testResult"]["testAttemptStart"] = "2026-12-12T00:04:20Z"
            path.write_text("".join(json.dumps(event) + "\n" for event in events))
            refusal = "outside its invocation"
        else:
            path = next(folder.glob("bazel-bep-*/testlogs/**/heldroute_test/**/test.xml"))
            tree = ET.parse(path)
            suite = tree.getroot().find("testsuite")
            if defect == "duplicate-row":
                suite.append(ET.fromstring(ET.tostring(suite[0])))
                refusal = "repeated testcase"
            else:
                ET.SubElement(suite[0], "skipped")
                refusal = "skipped testcase"
            tree.write(path, encoding="unicode")
        case(f"{check}: {defect} refuses", check, ["--offline", folder], "refused", 1,
             lambda report: any(refusal in reason for reason in report["reasons"]))

    folder = WORK / f"{check}-duplicate-target"
    shutil.copytree(base, folder)
    duplicate_target(folder)
    case(f"{check}: a target cannot acquire a second occurrence in a sibling leg", check,
         ["--offline", folder], "refused", 1,
         lambda report: any("targets repeat across selected legs" in reason for reason in report["reasons"]))

occupied = WORK / "occupied"
dump(occupied / "verdict.json", {"preserve": "existing verdict"})
(occupied / "keep.txt").write_text("existing evidence\n")
contents = {path.name: path.read_bytes() for path in occupied.iterdir()}
case("a nonempty evidence directory returns a JSON refusal without overwriting", "lower",
     ["--head", HEAD, "--evidence", occupied, "--checkout", WORK / "no-checkout"], "refused", 1,
     lambda report: report["evidence_dir"] == str(occupied.resolve())
     and any("--evidence must be a new or empty directory" in reason for reason in report["reasons"])
     and contents == {path.name: path.read_bytes() for path in occupied.iterdir()})
PY
)

while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<< "$cases"

summary "storage_hold_proofs.py parser verdicts, named populations and native event validation"
