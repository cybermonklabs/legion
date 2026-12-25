#!/usr/bin/env python3
import errno
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import traceback

HERE = Path(__file__).resolve().parent
FILES = ("validate_fixture.py", "test_launcher.py", "external_sampler.py", "analyze_external.py")


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def read_ledger(directory):
    runs = list(directory.glob("validation-*/root-ns"))
    require(len(runs) == 1, "Expected one lifecycle-only Linux-sandbox validation directory")
    case = runs[0]
    text = (case / "test.jsonl").read_text()
    lines = text.splitlines(keepends=True)
    require(lines and all(line.endswith("\n") for line in lines), "Lifecycle raw ledger is missing or truncated")
    events = [json.loads(line) for line in lines]
    done = [event for event in events if event["kind"] == "launcher_done"]
    require(len(done) == 1, "Expected exactly one launcher_done event")
    launchers = [event for event in events if event["kind"] == "launcher"]
    require(len(launchers) == 1, "Expected exactly one authenticated launcher")
    launcher = launchers[0]
    require(launcher["pid_namespace"] != os.readlink("/proc/self/ns/pid"), "Lifecycle launcher did not enter the sandbox PID namespace")
    probe = launcher["socket_preflight"]
    require(probe["directory_create_errno"] == errno.EROFS and probe["directory_mount_readonly"] is True,
            "Lifecycle supervisor socket directory was not genuinely readonly")
    require(launcher["sender_credentials"]["pid"] == launcher["process"]["pid"]
            and launcher["sender_credentials"]["uid"] == os.getuid(), "Launcher credentials do not match the observed host identity")
    roots = [event for event in events if event["kind"] == "root"]
    require(len(roots) == 1, "Expected exactly one registered root")
    root = roots[0]["process"]
    root_identity = [root["pid"], root["start_ticks"]]
    waits = [event for event in events if event["kind"] == "branch_wait"]
    require(events[-1]["kind"] == "summary", "Missing final lifecycle summary")
    return case, events, done[0], root_identity, waits


def inspect(directory, old, returncode):
    case, events, done, root_identity, waits = read_ledger(directory)
    require(done["root_exit"] == 2, "Launcher did not preserve root exit 2")
    if old:
        require(returncode == 1, "Old launcher did not fail through the lifecycle fixture's assertion")
        require(done["children_none"] is False and done["branch_count"] == 1,
                "Old launcher did not show the precise outstanding-child/one-branch defect")
        sent = [event for event in waits if event.get("source") != "external_wait4"]
        require(len(sent) == 1 and sent[0]["host_identity"] == root_identity and sent[0]["exitcode"] == 2,
                "Old launcher did not emit exactly the root's terminal branch")
        require(done["monotonic_ns"] >= sent[0]["monotonic_ns"], "Old launcher_done preceded root wait4")
        require(events[-1]["accounting_complete"] is False and events[-1]["root_exit"] == 2,
                "Old launcher's final raw summary did not preserve the incomplete root-exit-2 result")
        require(any(event["kind"] == "accounting_gap" and event["reason"] ==
                    "launcher exited with outstanding descendants; final branch coverage is unproven"
                    for event in events), "Missing precise outstanding-descendant rejection")
        return {"status": "expected_failure_observed", "validator_exit": returncode,
                "raw": str(case / "test.jsonl"), "launcher_done": done}
    require(returncode == 0, "Corrected launcher lifecycle validation failed or timed out")
    require(done["children_none"] is True and done["branch_count"] == 2, "Corrected launcher did not drain both branches")
    require(len(waits) == 2 and all(event.get("source") != "external_wait4" for event in waits),
            "Corrected launcher lacks two owned terminal branch records")
    identities = {tuple(event["host_identity"]) for event in waits}
    require(len(identities) == 2 and tuple(root_identity) in identities, "Terminal branches are not disjoint root/child identities")
    root_wait = next(event for event in waits if event["host_identity"] == root_identity)
    child_wait = next(event for event in waits if event["host_identity"] != root_identity)
    require(root_wait["exitcode"] == 2 and child_wait["exitcode"] == 0, "Unexpected root/child terminal exit")
    controller = json.loads((case / "state" / "adopted-driver.json").read_text())
    require(controller["root_identity"] == root_identity and controller["child_identity"] == child_wait["host_identity"],
            "Independent controller identities differ from terminal branches")
    require(root_wait["monotonic_ns"] < controller["release_adopted_ns"] < child_wait["monotonic_ns"]
            <= done["monotonic_ns"] <= controller["runner_exit_observed_ns"], "Root-before-child controller ordering failed")
    require(controller["runner_exit"] == 2, "Sandbox did not preserve root exit 2")
    require(events[-1]["accounting_complete"] is True and events[-1]["root_exit"] == 2,
            "Corrected raw ledger is not complete")
    analysis = json.loads((case / "analysis.json").read_text())
    require(analysis["accounting_complete"] is True and analysis["root_exit"] == 2, "Corrected analysis is not complete")
    require("ADOPTED_EXIT_CHECKS_PASSED" in (directory / "validator.stdout").read_text(), "Missing corrected fixture pass marker")
    return {"status": "pass", "validator_exit": returncode, "raw": str(case / "test.jsonl"),
            "launcher_done": done, "controller": controller}


def run(tools_path, work, artifacts):
    require(os.environ.get("GITHUB_ACTIONS") == "true", "Run only in the authorized GitHub job")
    verdict = {"status": "inconclusive", "process_only": True, "registry_workload_run": False, "cases": {}}
    try:
        require(tools_path.is_file(), "Mechanism attempt did not retain installed sandbox tools.json; lifecycle not run")
        tools = json.loads(tools_path.read_text())
        sandbox = Path(tools["linux-sandbox"]["path"]).resolve(strict=True)
        require(sandbox.is_file() and os.access(sandbox, os.X_OK), "Installed pinned sandbox is missing")
        require(digest(sandbox) == tools["linux-sandbox"]["sha256"], "Installed sandbox hash changed")
        verdict["linux-sandbox"] = tools["linux-sandbox"]
        source = HERE / "lifecycle"
        verdict["source_hashes"] = {name: digest(source / name) for name in FILES + ("old_test_launcher.py",)}
        require(verdict["source_hashes"]["test_launcher.py"] != verdict["source_hashes"]["old_test_launcher.py"],
                "Old and corrected launchers are identical")
        environment = os.environ.copy()
        environment["PYTHONDONTWRITEBYTECODE"] = "1"
        environment.pop("PYTHONOPTIMIZE", None)
        for name in ("new", "old"):
            directory = work / name
            directory.mkdir()
            for filename in FILES:
                copied = "old_test_launcher.py" if name == "old" and filename == "test_launcher.py" else filename
                shutil.copy2(source / copied, directory / filename)
            command = [sys.executable, str(directory / "validate_fixture.py"), "--lifecycle-only", "--linux-sandbox", str(sandbox)]
            save(directory / "argv.json", {"argv": command, "cwd": str(directory), "sandbox_sha256": digest(sandbox)})
            with (directory / "validator.stdout").open("wb") as stdout, (directory / "validator.stderr").open("wb") as stderr:
                try:
                    result = subprocess.run(command, cwd=directory, env=environment, stdout=stdout,
                                            stderr=stderr, timeout=35, check=False)
                    returncode = result.returncode
                except subprocess.TimeoutExpired:
                    returncode = None
            save(directory / "exit.json", {"returncode": returncode, "timed_out": returncode is None})
            try:
                verdict["cases"][name] = inspect(directory, name == "old", returncode)
            except Exception as error:
                verdict["cases"][name] = {"status": "inconclusive", "validator_exit": returncode, "error": str(error)}
                traceback.print_exc()
        if (verdict["cases"]["new"]["status"] == "pass"
                and verdict["cases"]["old"]["status"] == "expected_failure_observed"):
            verdict["status"] = "pass"
    except Exception as error:
        verdict["error"] = str(error)
        traceback.print_exc()
    finally:
        save(work / "verdict.json", verdict)
        shutil.copytree(work, artifacts / "lifecycle", copy_function=shutil.copy2, symlinks=True)
        print(json.dumps(verdict, indent=2, sort_keys=True))
    return 0 if verdict["status"] == "pass" else 2


if __name__ == "__main__":
    require(len(sys.argv) == 4, "Usage: lifecycle.py TOOLS_JSON WORK ARTIFACTS")
    sys.exit(run(Path(sys.argv[1]), Path(sys.argv[2]).resolve(strict=True), Path(sys.argv[3]).resolve(strict=True)))
