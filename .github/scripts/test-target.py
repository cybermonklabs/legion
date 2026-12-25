#!/usr/bin/env python3
import argparse
import json
import re
import shutil
import subprocess
import sys
import xml.etree.ElementTree as ET
from pathlib import Path
from urllib.parse import unquote, urlsplit


SHA = re.compile(r"[0-9a-f]{40}")
LABEL = re.compile(r"//[A-Za-z0-9_./-]*:[A-Za-z0-9_./+-]+")


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def git(checkout, *args):
    return subprocess.check_output(["git", "-C", str(checkout), *args], text=True).strip()


def exact_labels(value):
    labels = value.split()
    if not labels or len(set(labels)) != len(labels):
        raise ValueError("labels must be a nonempty list without duplicates")
    for label in labels:
        if not LABEL.fullmatch(label):
            raise ValueError(f"not an exact main-repository Bazel label: {label}")
        package, target = label[2:].split(":")
        if (
            target in {"all", "all-targets"}
            or "..." in label
            or any(part in {".", "..", ""} for part in (package.split("/") if package else []) + target.split("/"))
        ):
            raise ValueError(f"target patterns and noncanonical labels are not allowed: {label}")
    return labels


def prepare(args):
    args.output.mkdir(parents=True, exist_ok=True)
    write_json(args.output / "inputs.json", {
        "workflow_sha": args.workflow_sha, "tested_sha": args.tested_sha,
        "labels": args.labels, "request_id": args.request_id,
    })
    for name, sha in (("workflow_sha", args.workflow_sha), ("tested_sha", args.tested_sha)):
        if not SHA.fullmatch(sha):
            raise ValueError(f"{name} must be a full 40-character lowercase commit SHA")
    actual = git(args.workflow_checkout, "rev-parse", "HEAD")
    write_json(args.output / "commits.json", {
        "workflow_sha": actual, "requested_tested_sha": args.tested_sha,
    })
    if actual != args.workflow_sha:
        raise ValueError(f"workflow HEAD {actual} does not match workflow_sha {args.workflow_sha}")
    labels = exact_labels(args.labels)
    write_json(args.output / "request.json", {
        "workflow_sha": actual, "tested_sha": args.tested_sha,
        "labels": labels, "request_id": args.request_id,
    })
    (args.output / "labels.txt").write_text("".join(label + "\n" for label in labels))


def request_at(output):
    return json.loads((output / "request.json").read_text())


def check_checkout(checkout, output, request):
    actual = git(checkout, "rev-parse", "HEAD")
    write_json(output / "commits.json", {
        "workflow_sha": request["workflow_sha"], "tested_sha": actual,
        "requested_tested_sha": request["tested_sha"],
    })
    if actual != request["tested_sha"]:
        raise ValueError(f"tested HEAD {actual} does not match tested_sha {request['tested_sha']}")
    if git(checkout, "status", "--porcelain", "--untracked-files=no"):
        raise ValueError("tested checkout has changes to tracked inputs")


def check(args):
    check_checkout(args.tested_checkout, args.output, request_at(args.output))


def run(args):
    request = request_at(args.output)
    check_checkout(args.tested_checkout, args.output, request)
    # A suite or alias can hide additional targets behind an apparently exact label.
    for label in request["labels"]:
        query = subprocess.run(
            ["bazel", "query", "--config=ci", "--lockfile_mode=error", "--output=label_kind", label],
            cwd=args.tested_checkout, text=True, capture_output=True,
        )
        with (args.output / "bazel.log").open("a") as log:
            log.write(query.stdout + query.stderr)
        sys.stdout.write(query.stdout)
        sys.stderr.write(query.stderr)
        if query.returncode:
            raise ValueError(f"bazel query failed for {label} (exit {query.returncode})")
        kind = query.stdout.split()
        if len(kind) != 3 or not kind[0].endswith("_test") or kind[1:] != ["rule", label]:
            raise ValueError(f"{label} is not a single Bazel test rule; suites and aliases are not accepted")
    logs = subprocess.check_output(
        ["bazel", "info", "--config=ci", "bazel-testlogs"], cwd=args.tested_checkout, text=True,
    )
    (args.output / "testlogs-path").write_text(logs.strip() + "\n")
    command = [
        "bazel", "test", "--config=ci",
        f"--build_metadata=COMMIT_SHA={request['tested_sha']}",
        f"--build_metadata=WORKFLOW_COMMIT_SHA={request['workflow_sha']}",
        "--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion",
        f"--build_event_json_file={args.output / 'bep.json'}",
        # Collection must read actual local reports, not bytestream URIs or lazy remote outputs.
        "--build_event_json_file_path_conversion=false",
        "--remote_download_outputs=all",
        *request["labels"],
    ]
    write_json(args.output / "command.json", command)
    with (args.output / "bazel.log").open("ab") as log:
        process = subprocess.Popen(command, cwd=args.tested_checkout, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        with process.stdout:
            while chunk := process.stdout.read1(65536):
                log.write(chunk)
                log.flush()
                sys.stdout.buffer.write(chunk)
                sys.stdout.buffer.flush()
        status = process.wait()
    (args.output / "bazel-exit-code").write_text(f"{status}\n")
    if status:
        raise ValueError(f"bazel test exited {status}; evidence remains in {args.output}")


def case_count(path):
    root = ET.parse(path).getroot()
    if root.tag not in {"testsuites", "testsuite"}:
        raise ValueError("test.xml has no JUnit test suite")
    cases = list(root.iter("testcase"))
    if not cases:
        raise ValueError("test.xml has no test cases")
    for node in root.iter():
        if node.tag in {"skipped", "failure", "error"}:
            raise ValueError(f"test.xml contains a {node.tag} case")
        if node.tag in {"testsuite", "testsuites"}:
            for attribute in ("skipped", "disabled", "failures", "errors"):
                if int(node.get(attribute, "0")) != 0:
                    raise ValueError(f"test.xml reports {attribute} cases")
            if "tests" in node.attrib and int(node.attrib["tests"]) != len(list(node.iter("testcase"))):
                raise ValueError("test.xml case count does not match its declared tests")
        if node.tag == "testcase":
            if not node.get("name"):
                raise ValueError("test.xml contains an unnamed case")
            if node.get("status", "run") not in {"run", "passed"} or node.get("result", "completed") not in {"completed", "passed"}:
                raise ValueError("test.xml contains a case that did not run")
    return len(cases)


def collect(args):
    request = request_at(args.output)
    errors = []
    counts = {}
    summaries = {}
    results = {}
    metadata = {}
    finished = False
    last_message = False
    try:
        check_checkout(args.tested_checkout, args.output, request)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        errors.append(str(error))
    try:
        logs = Path((args.output / "testlogs-path").read_text().strip()).resolve()
    except OSError as error:
        errors.append(f"missing Bazel testlogs path: {error}")
        logs = None
    try:
        if (args.output / "bazel-exit-code").read_text().strip() != "0":
            errors.append("Bazel did not exit successfully")
        if not (args.output / "bazel.log").is_file():
            errors.append("missing full Bazel console log")
    except OSError as error:
        errors.append(f"missing Bazel command result: {error}")
    try:
        with (args.output / "bep.json").open() as stream:
            for line in stream:
                try:
                    event = json.loads(line)
                except json.JSONDecodeError as error:
                    errors.append(f"incomplete or malformed BEP: {error}")
                    break
                identity = event.get("id", {})
                last_message = event.get("lastMessage", False)
                if "aborted" in event:
                    errors.append(f"Bazel aborted an event: {json.dumps(identity)}")
                if "patternSkipped" in identity:
                    errors.append("Bazel skipped a requested pattern")
                if "buildMetadata" in event:
                    metadata.update(event["buildMetadata"].get("metadata", {}))
                if "finished" in event:
                    finished = event["finished"].get("exitCode", {}).get("code", 0) == 0
                if "testSummary" in identity:
                    label = identity["testSummary"]["label"]
                    if label in summaries:
                        errors.append(f"duplicate summary for {label}")
                    summaries[label] = event.get("testSummary", {})
                if "testResult" in identity:
                    result_id = identity["testResult"]
                    label = result_id["label"]
                    results.setdefault(label, []).append((result_id, event.get("testResult", {})))
    except OSError as error:
        errors.append(f"missing BEP: {error}")
    if not finished or not last_message:
        errors.append("BEP has no successful, complete buildFinished stream")
    for key, expected in (("COMMIT_SHA", request["tested_sha"]), ("WORKFLOW_COMMIT_SHA", request["workflow_sha"])):
        if metadata.get(key) != expected:
            errors.append(f"BEP {key} does not match the request")
    requested = set(request["labels"])
    for label in (summaries.keys() | results.keys()) - requested:
        errors.append(f"unrequested test result: {label}")
    for label in request["labels"]:
        summary = summaries.get(label, {})
        attempts = results.get(label, [])
        if summary.get("overallStatus") != "PASSED":
            errors.append(f"{label}: missing or non-passing test summary")
        if not attempts or summary.get("totalRunCount") != len(attempts):
            errors.append(f"{label}: missing test attempts")
        package, target = label[2:].split(":")
        seen = set()
        for identity, result in attempts:
            numbers = tuple(identity.get(key) for key in ("run", "shard", "attempt"))
            if not all(type(number) is int and number >= 1 for number in numbers) or numbers in seen:
                errors.append(f"{label}: invalid or duplicate run/shard/attempt")
                continue
            seen.add(numbers)
            if result.get("status") != "PASSED":
                errors.append(f"{label}: attempt status is {result.get('status', 'missing')}")
            if result.get("executionInfo", {}).get("strategy") == "remote":
                errors.append(f"{label}: test executed remotely")
            run_number, shard, attempt = numbers
            destination = args.output / "test-reports" / package / target / f"run-{run_number}-shard-{shard}-attempt-{attempt}"
            outputs = {}
            for item in result.get("testActionOutput", []):
                if item.get("name") in {"test.log", "test.xml"}:
                    if item["name"] in outputs:
                        errors.append(f"{label}: duplicate {item['name']}")
                    outputs[item["name"]] = item.get("uri", "")
            for name in ("test.log", "test.xml"):
                try:
                    uri = urlsplit(outputs.get(name, ""))
                    source = Path(unquote(uri.path)).resolve()
                    expected_root = (logs / package / target).resolve() if logs else None
                    if (
                        uri.scheme != "file" or uri.netloc or uri.query or uri.fragment
                        or expected_root is None or not expected_root.is_relative_to(logs)
                        or not source.is_relative_to(expected_root) or not source.is_file()
                    ):
                        raise ValueError(f"missing or nonlocal {name}")
                    destination.mkdir(parents=True, exist_ok=True)
                    report = destination / name
                    shutil.copyfile(source, report)
                    if name == "test.xml":
                        counts[label] = counts.get(label, 0) + case_count(report)
                except (OSError, ValueError, ET.ParseError) as error:
                    errors.append(f"{label} run/shard/attempt {numbers}: {error}")
        try:
            runs = int(summary.get("runCount", 1))
            shards = max(1, int(summary.get("shardCount", 1)))
            if runs < 1 or {(run, shard) for run, shard, _ in seen} != {(r, s) for r in range(1, runs + 1) for s in range(1, shards + 1)}:
                errors.append(f"{label}: missing run or shard results")
        except (TypeError, ValueError):
            errors.append(f"{label}: invalid run or shard count")
    write_json(args.output / "proof.json", {
        "workflow_sha": request["workflow_sha"], "tested_sha": request["tested_sha"],
        "request_id": request["request_id"], "labels": request["labels"],
        "cases": counts, "errors": errors,
    })
    if errors:
        raise ValueError("\n".join(errors))
    print(f"Verified complete, passing case evidence for {len(request['labels'])} exact test labels.")


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    prepare_parser = commands.add_parser("prepare")
    prepare_parser.add_argument("--workflow-checkout", type=Path, required=True)
    prepare_parser.add_argument("--workflow-sha", required=True)
    prepare_parser.add_argument("--tested-sha", required=True)
    prepare_parser.add_argument("--labels", required=True)
    prepare_parser.add_argument("--request-id", default="")
    for name in ("check", "run", "collect"):
        command = commands.add_parser(name)
        command.add_argument("--tested-checkout", type=Path, required=True)
    for command in (prepare_parser, *[commands.choices[name] for name in ("check", "run", "collect")]):
        command.add_argument("--output", type=lambda value: Path(value).resolve(), required=True)
    args = parser.parse_args()
    try:
        {"prepare": prepare, "check": check, "run": run, "collect": collect}[args.command](args)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"test-target: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
