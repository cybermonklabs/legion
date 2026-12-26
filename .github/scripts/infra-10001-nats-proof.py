#!/usr/bin/env python3
"""Collect and qualify the single scratch NATS wrapper invocation."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import zipfile
from urllib.parse import unquote, urlsplit


TARGET = "//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test"
CASE = "TestTheHubHoldsTheAdmittedUsersCappedExpiry"
ROOT = Path(os.environ["PROOF_DIR"])
WORKSPACE = Path(os.environ["GITHUB_WORKSPACE"])


def save_json(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def collect():
    errors = []
    index = {}
    copied_outputs = []
    state = Path(os.environ["RUNNER_TEMP"]) / "ci-build-and-test"
    if state.is_dir():
        shutil.copytree(state, ROOT / "bazel-state", dirs_exist_ok=True)
    before = Path(os.environ["RUNNER_TEMP"]) / "oom-kills-before"
    if before.is_file():
        shutil.copyfile(before, ROOT / "oom-kills-before")
    docker = Path(os.environ["RUNNER_TEMP"]) / "legion-test-docker"
    for name in ("dockerd.log", "containerd.log", "daemon.json", "containerd.toml", "dockerd.pid"):
        source = docker / name
        if source.is_file():
            shutil.copyfile(source, ROOT / ("docker-" + name))
    for arguments, name in (
        (["git", "rev-parse", "HEAD"], "source-head-after.txt"),
        (["git", "rev-parse", "HEAD^{tree}"], "source-tree-after.txt"),
        (["git", "status", "--porcelain=v1", "--untracked-files=all"], "source-status-after-test.txt"),
        (["git", "diff", "--binary", "HEAD"], "source-after-test.patch"),
    ):
        result = subprocess.run(arguments, cwd=WORKSPACE, capture_output=True, check=False)
        (ROOT / name).write_bytes(result.stdout)
        if result.returncode:
            errors.append(f"{' '.join(arguments)} exited {result.returncode}: {result.stderr.decode(errors='replace')}")
    logs_file = ROOT / "testlogs-path"
    target_logs = None
    if logs_file.is_file():
        target_logs = (
            Path(logs_file.read_text().strip())
            / "packages/envoy/internal/cipher/natscallout/natscallout_natslive_test"
        ).resolve()
        if target_logs.is_dir():
            shutil.copytree(target_logs, ROOT / "target-testlogs", dirs_exist_ok=True)
    bep = ROOT / "bep.json"
    if bep.is_file():
        with bep.open(encoding="utf-8") as events:
            for number, line in enumerate(events, 1):
                try:
                    event = json.loads(line)
                except ValueError as error:
                    errors.append(f"BEP line {number}: {error}")
                    break
                identity = event.get("id", {}).get("testResult")
                result = event.get("testResult")
                if not identity or not result:
                    continue
                if identity.get("label", "").removeprefix("@@") != TARGET:
                    continue
                for output in result.get("testActionOutput", []):
                    uri = output.get("uri", "")
                    parsed = urlsplit(uri)
                    if parsed.scheme != "file" or parsed.netloc:
                        errors.append(f"Expected an executed local report, received {uri!r}")
                        continue
                    source = Path(unquote(parsed.path)).resolve()
                    if target_logs is None or not source.is_relative_to(target_logs) or not source.is_file():
                        errors.append(f"Report unavailable beneath the exact target's testlogs: {uri!r}")
                        continue
                    destination = ROOT / "target-testlogs" / source.relative_to(target_logs)
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(source, destination)
                    relative = destination.relative_to(ROOT).as_posix()
                    copied_outputs.append(dict(uri=uri, path=relative, name=output.get("name")))
                    if output.get("name") == "test.xml":
                        index[uri] = relative
    save_json(ROOT / "test-xml-index.json", index)
    save_json(ROOT / "collected-outputs.json", copied_outputs)
    save_json(ROOT / "collection-errors.json", errors)
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Collected {len(copied_outputs)} BEP outputs and {len(index)} exact XML report(s).")
    return int(bool(errors))


def qualify():
    record = json.loads((ROOT / "ci-failed-targets.json").read_text())
    identity = json.loads((ROOT / "source-identity.json").read_text())
    run_id = "/".join(os.environ[key] for key in (
        "GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"
    ))

    def require(condition, reason):
        if not condition:
            raise ValueError(reason)

    require(record.get("version") == 1, "Unsupported result-reader version")
    require(record.get("producer") == "github-actions" and record.get("run_id") == run_id,
            "The result record belongs to another producer or run")
    require(record.get("head_sha") == identity["source_sha"] == os.environ["TESTED_SHA"],
            "The result record does not name the checked first-parent source")
    require(record.get("base_sha") == identity["comparison_base"], "Comparison-base identity differs")
    require(record.get("command") == "test" and record.get("termination") == "exited"
            and record.get("exit_code") == 0 and record.get("event_file") == "complete",
            "Bazel did not exit successfully with a complete, attested test event stream")
    require((ROOT / "bazel-state/test.exit").read_text().strip() == "0",
            "The independent Bazel process exit was not zero")
    require((ROOT / "test-step.exit").read_text().strip() == "0"
            and (ROOT / "test-log-tee.exit").read_text().strip() == "0",
            "The Bazel step or its complete log collection failed")
    require((ROOT / "source-head-after.txt").read_text().strip() == identity["source_sha"]
            and (ROOT / "source-tree-after.txt").read_text().strip() == identity["source_tree"]
            and not (ROOT / "source-after-test.patch").read_bytes(),
            "The checked source identity or tracked files changed during the proof")
    require(json.loads((ROOT / "collection-errors.json").read_text()) == [],
            "Exact-report collection recorded an error")
    summaries = record.get("test_summaries", [])
    require(record.get("tests_judged") == 1 and len(summaries) == 1
            and summaries[0].get("label") == TARGET and summaries[0].get("status") == "PASSED"
            and not record.get("failed_targets") and not record.get("unjudged_targets"),
            "The event stream does not judge exactly the requested target as passing")
    attempts = record.get("test_attempts", [])
    require(len(attempts) == 1, "Expected one executed attempt, not no execution or a retry")
    attempt = attempts[0]
    require(attempt.get("label") == TARGET and attempt.get("configuration") == summaries[0].get("configuration")
            and tuple(attempt.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1)
            and attempt.get("status") == "PASSED" and attempt.get("cached") is False
            and attempt.get("case_evidence") == "reported_cases" and not attempt.get("case_signals"),
            "The attempt was cached, retried, skipped, empty, unjudged, or failed")
    xml = (ROOT / attempt["xml_path"]).resolve()
    require(xml.is_relative_to(ROOT.resolve()) and xml.is_file(), "The exact attempt's XML is missing")
    outputs = json.loads((ROOT / "collected-outputs.json").read_text())
    log_uri = attempt.get("outputs", {}).get("test.log")
    logs = [row for row in outputs if row.get("uri") == log_uri and row.get("name") == "test.log"]
    require(len(logs) == 1, "The exact attempt's complete test.log is missing or ambiguous")
    log = ROOT / logs[0]["path"]
    require(log.is_file() and log.stat().st_size > 0, "The exact test log is empty")
    declaration = ROOT / "required-cases.json"
    save_json(declaration, {TARGET: [CASE]})
    environment = dict(os.environ, GO_TEST_WRAP_TESTV="1", TEST_TARGET=TARGET, XML_OUTPUT_FILE=str(xml))
    case_records = []
    for row in outputs:
        path = ROOT / row["path"]
        if path.name == "outputs.zip" and path.is_file():
            with zipfile.ZipFile(path) as outputs_zip:
                for name in outputs_zip.namelist():
                    member = Path(name)
                    if member.parent.as_posix() == "casecap" and member.match("go-*.jsonl"):
                        case_records.append((f"{row['path']}:{name}", outputs_zip.read(name)))
        elif path.parent.name == "casecap" and path.match("go-*.jsonl") and path.is_file():
            case_records.append((row["path"], path.read_bytes()))
    if not case_records:
        for path in (ROOT / "target-testlogs").glob("**/casecap/go-*.jsonl"):
            case_records.append((path.relative_to(ROOT).as_posix(), path.read_bytes()))
        for archive in (ROOT / "target-testlogs").glob("**/outputs.zip"):
            with zipfile.ZipFile(archive) as outputs_zip:
                for name in outputs_zip.namelist():
                    member = Path(name)
                    if member.parent.as_posix() == "casecap" and member.match("go-*.jsonl"):
                        case_records.append((
                            f"{archive.relative_to(ROOT).as_posix()}:{name}",
                            outputs_zip.read(name),
                        ))
    require(len(case_records) == 1, "Expected the public wrapper's single Go case-cap record")
    record_path, record_bytes = case_records[0]
    (ROOT / "go-case-record.jsonl").write_bytes(record_bytes)
    case_rows = [json.loads(line) for line in record_bytes.splitlines()]
    require(case_rows and case_rows[-1] == {"complete": True},
            "The Go converter did not finish its framed case record")
    named_case = [row for row in case_rows[:-1] if row.get("case") == CASE]
    require(len(named_case) == 1 and named_case[0].get("status") == "pass",
            "The Go converter did not observe the required case start and finish as passing")
    subprocess.run([
        "bash", str(WORKSPACE / "bazel/go/required-cases-check.sh"),
        "--name", "infra-10001-nats-image-proof", "--cases", str(declaration), "--", str(log)
    ], cwd=WORKSPACE, env=environment, check=True)
    save_json(ROOT / "qualified-proof.json", dict(
        source_sha=identity["source_sha"], source_tree=identity["source_tree"],
        workflow_head=identity["workflow_head"], run_id=run_id,
        target=TARGET, case=CASE, cached=False, run=1, shard=1, attempt=1,
        xml=xml.relative_to(ROOT.resolve()).as_posix(), log=logs[0]["path"],
        case_record=record_path,
        evidence_boundary="A passing uncached public wrapper from checked source reaches its loader only after with-tools.sh joins the test-docker.sh closed cgroup; environment strings alone are not admission evidence."
    ))
    print(f"Qualified {TARGET}: uncached first-attempt pass with required case {CASE}.")
    return 0


if __name__ == "__main__":
    try:
        if sys.argv[1:] == ["collect"]:
            result = collect()
        elif sys.argv[1:] == ["qualify"]:
            result = qualify()
        else:
            raise ValueError("usage: infra-10001-nats-proof.py collect|qualify")
    except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as error:
        print(f"infra-10001-nats-proof: {error}", file=sys.stderr)
        result = 1
    sys.exit(result)
