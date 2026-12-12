#!/usr/bin/env bash
# Test storage_hold_proofs.py through its CLI with synthetic retained evidence.
# Fixtures cover the declared populations, not live CI proof. No case runs Go or Bazel
# or reaches the network. Run from anywhere: bash .github/scripts/storage-hold-proofs.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
work=$(mktemp -d "${TMPDIR:-/legion/scratch/tmp}/storage-hold-proofs-test.XXXXXX")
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
START = "2026-12-12T00:00:00Z"
END = "2026-12-12T00:01:00Z"
NOW = "2026-12-12T00:00:20Z"
RUN = 9
NATIVE_FILE = Path("go-test-events-1103/database-skips-synthetic.jsonl")
UNRELATED = reader.MODULE + "/parserfixture"


def dump(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True) + "\n")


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
                             "event": "pull_request", "run_attempt": 2})
    # JSON is valid YAML. All required native packages share one unsplit envoy-go leg.
    dump(folder / "go-legs.yaml", {"packages/envoy": {"envoy-go": {1: sorted(spec["native"])}}})
    dump(folder / "go-legs-source.json", {"head": HEAD, "path": reader.CONFIG,
         "sha256": hashlib.sha256((folder / "go-legs.yaml").read_bytes()).hexdigest()})
    writer = job(reader.BAZEL_JOBS[reader.WRITER_UNIT], 100)
    infra = job(reader.BAZEL_JOBS[reader.INFRA_UNIT], 101)
    changes = job("changes", 102, attempt=1)
    native = job("envoy-go / envoy-go (leg 1)", 103, step=reader.NATIVE_STEP)
    dump(folder / "jobs.json", [writer, infra, changes, native])
    artifacts = []

    def artifact(name, producer):
        artifacts.append({"id": 10000 + len(artifacts), "name": name, "expired": False,
                          "created_at": producer["completed_at"], "workflow_run": {"id": RUN, "head_sha": HEAD}})
        directory = folder / name
        directory.mkdir(parents=True)
        return directory

    configured = artifact("configured-plan", changes)
    plan = {"schema": 1, "head": HEAD, "run_id": str(RUN), "run_attempt": "1",
            "selection_complete": True, "profile": "pull-request", "placement_error": "",
            "outputs": {"planner_failed": "false"}, "entries": [], "requested": {}}
    units = {reader.WRITER_UNIT: (reader.HR, reader.W, reader.W151),
             reader.INFRA_UNIT: tuple(label for label in spec["xml"] if label not in (reader.HR, reader.W))}
    for unit, labels in units.items():
        caller, name = unit.split("/")
        workflow = (".github/workflows/ci-job-envoy-infra-hold.yaml" if unit == reader.WRITER_UNIT
                    else ".github/workflows/ci-job-envoy-infra-go.yaml")
        relative = f"{caller}/{name}.1.txt"
        path = configured / relative
        path.parent.mkdir(parents=True)
        path.write_text("\n".join(sorted(labels)) + "\n")
        plan["entries"].append({"entry": f"{workflow}#{caller}", "caller": caller, "unit": name,
            "leg": 1, "workflow": workflow, "selected": True, "groups": [
                {"configuration": caller, "execution": "bazel", "command": "test",
                 "labels_file": relative, "labels_sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
                 "count": len(labels)}]})
        plan["requested"].setdefault(caller, {})[name] = [1]
    dump(configured / "configured-plan.json", plan)
    digest = hashlib.sha256((configured / "configured-plan.json").read_bytes()).hexdigest()
    for entry, (unit, labels) in zip(plan["entries"], units.items()):
        directory = artifact(reader.ci.artifact_prefix(unit) + "-1", writer if unit == reader.WRITER_UNIT else infra)
        dump(directory / "invocation.json", {"head": HEAD, "run_id": str(RUN), "plan_run_attempt": "1",
             "run_attempt": "2", "plan_sha256": digest, "workflow": entry["workflow"],
             "entry": entry["entry"], "configuration": entry["groups"][0]["configuration"]})
        (directory / "targets.txt").write_text("\n".join(sorted(labels)) + "\n")
        events = [{"id": {"started": {}}, "started": {"command": "test"}},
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
                (target / "test.log").write_text("\n".join(lines) + "\n")
                identity = {"label": label, "configuration": {"id": "race-config"}, "run": 1, "attempt": 1, "shard": shard}
                events.append({"id": {"testResult": identity}, "testResult": {"status": "PASSED", "testActionOutput": [
                    {"name": name, "uri": "file:///ci/" + str(relative / name)} for name in ("test.xml", "test.log")]}})
            events.append({"id": {"testSummary": {"label": label}}, "testSummary": {
                "overallStatus": "PASSED", "totalRunCount": shards, "shardCount": shards}})
        events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True})
        (directory / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
    artifact(NATIVE_FILE.parent.name, native)
    events = [{"Time": NOW, "Action": "pass", "Package": reader.MODULE + "/" + package,
               **({"Test": name} if name else {})}
              for package, names in spec["native"].items() for name in ("",) + names]
    events.append({"Time": NOW, "Action": "pass", "Package": UNRELATED})
    (folder / NATIVE_FILE).write_text("".join(json.dumps(event) + "\n" for event in events))
    dump(folder / "artifacts.json", artifacts)


def cache_hit(folder, unit, label, hit):
    """Mark each Bazel result of label in unit's leg 1 as served from Bazel's cache."""
    bep = folder / (reader.ci.artifact_prefix(unit) + "-1") / "bep.json"
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    for event in events:
        if event["id"].get("testResult", {}).get("label") == label:
            event["testResult"].update(hit)
    bep.write_text("".join(json.dumps(event) + "\n" for event in events))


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
    case(f"{check}: integer plan legs pass only as an offline parser check", check, ["--offline", base],
         "parser-passed", 0, lambda report: report["reasons"] == []
         and report["evidence_kind"] == "offline-parser-check"
         and all(unit["planned_legs"] == [1] and "1" in unit["legs"] for unit in report["units"].values())
         and all(not population["missing"] for population in report["populations"])
         and all(population["files"] == [{"file": str(NATIVE_FILE), "events": event_count}]
                 for population in report["populations"] if population["kind"] == "native-go-events"))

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

occupied = WORK / "occupied"
dump(occupied / "verdict.json", {"preserve": "existing verdict"})
(occupied / "keep.txt").write_text("existing evidence\n")
contents = {path.name: path.read_bytes() for path in occupied.iterdir()}
case("a nonempty evidence directory returns a JSON refusal without overwriting", "lower",
     ["--head", HEAD, "--evidence", occupied, "--checkout", WORK / "no-checkout"], "refused", 1,
     lambda report: report["evidence_dir"] == str(occupied)
     and any("--evidence must be a new or empty directory" in reason for reason in report["reasons"])
     and contents == {path.name: path.read_bytes() for path in occupied.iterdir()})
PY
)

while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<< "$cases"

summary "storage_hold_proofs.py parser verdicts, named populations and native event validation"
