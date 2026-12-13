#!/usr/bin/env python3
"""Frozen scratch runtime capture: admission, metadata and browser receipts only.

Offline inventory and future native-case/key/ownership/order readers live outside the checkout.
Freeze this file and the receipt/reporter instrumentation identically on B/H and H/S.
"""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import platform
import re
import shlex
import signal
import subprocess
import sys
import time

sys.dont_write_bytecode = True
CAPTURE_VERSION = "infra-8856-baseline-capture-2"
MANIFEST_SHA256 = "fe90c1d237f6a5aed6a8e037160b982fdf59de6bba175d6a68e4369773e7ef04"
REF_PREFIX = "refs/heads/scratch/infra-8856-baseline-"
PREPARATION_BASE = "449fbfe9a056ab3d513a3bc5388ada8561d7f325"
PLAN_SHA256 = "162397235a13476776221046aff9ec1e5bb38b8db396345718b8a0f1800c4851"
HERE = Path(__file__).resolve()
DEFAULT_EXPECTED = HERE.with_name("targets.json") if HERE.with_name("targets.json").is_file() else HERE.with_name("own-servers-targets.json")
ASK = "//packages/dispatch:e2e_ask_card"
STALL_NAMES = (
    "ci_results", "ci_report", "comment_mention", "ci_result_refusal_log",
    "design_gate_advice", "dispatch_keyed_resend", "moved_approval_advice",
    "typed_block_insert", "retired_document_read", "result_role",
)
ROUTES = {
    "docs/site": ["//docs/site:build"],
    "envoy-go/skips": ["//packages/envoy/scripts:database_skips_test"],
    "envoy-go/natslive-plain": ["//packages/envoy/scripts:callout_check_stack_test"],
    "daemon-go/legs": ["//scripts:stage1_skeleton_test"],
    "sessions-script/sessions-script": ["//scripts/sessions:bun_test"],
    "envoy-client/envoy-client": ["//packages/envoy-client:bun_test", "//packages/envoy-client:bun_test_long"],
    "envoy-session-stall/envoy-session-stall": ["//packages/envoy-client:bun_test_" + name for name in STALL_NAMES],
    "pi-envoy/pi-envoy": ["//packages/pi-envoy:bun_test"],
    "pi-legion/pi-legion": ["//packages/pi-legion:bun_test", "//packages/pi-legion:bun_test_score"],
    "dispatch-browser/alone": ["//packages/dispatch:e2e_" + name for name in (
        "chromium_alone", "chromium_bus", "firefox_alone", "webkit_alone")],
    "dispatch-browser/multiprocess": ["//packages/dispatch:e2e_multiprocess"],
    "dispatch-browser/embedder": ["//packages/dispatch:e2e_embedder"],
}


def digest(data):
    return hashlib.sha256(data).hexdigest()


def write_json(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("x") as handle:
        json.dump(value, handle, indent=2, sort_keys=True)
        handle.write("\n")

def value_record(value):
    """Diagnostics never carry raw environment or argument values, including empty ones."""
    if value is None:
        return {"present": False, "sha256": None, "bytes": None}
    raw = os.fsencode(value)
    return {"present": True, "sha256": digest(raw), "bytes": len(raw)}


def argument_records(words):
    """Keep every word and its position, without publishing credential-bearing argv."""
    records = []
    test_env_value = False
    for position, word in enumerate(words):
        record = {"carrier": "argv", "position": position, "type": "argument",
                  **value_record(word)}
        option = re.match(r"^(--[A-Za-z_][A-Za-z_0-9-]*)(?:=|$)", word)
        if option:
            record.update(type="option", option=option[1])
        if word.startswith("--test_env=") or test_env_value:
            payload = word[len("--test_env="):] if word.startswith("--test_env=") else word
            name, equals, value = payload.partition("=")
            if not re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]*", name):
                raise ValueError(f"invalid test_env identity at argv position {position}")
            record.update(type="test_env", name=name,
                          source="literal" if equals else "runner",
                          value=value_record(value if equals else os.environ.get(name)))
        elif match := re.match(r"^([A-Za-z_][A-Za-z_0-9]*)=(.*)$", word, re.S):
            record.update(type="environment-assignment", name=match[1], value=value_record(match[2]))
        records.append(record)
        test_env_value = word == "--test_env"
    if test_env_value:
        raise ValueError("test_env option has no following argument")
    return {"count": len(words), "records": records,
            "ordered_sha256": digest(json.dumps(words, ensure_ascii=True, separators=(",", ":")).encode())}


def safe_aquery(value):
    """Keep the action structure; hash each argv word and environment value in place."""
    if isinstance(value, list):
        return [safe_aquery(item) for item in value]
    if not isinstance(value, dict):
        return value
    output = {}
    for name, item in value.items():
        if name == "arguments":
            output[name] = argument_records(item)
        elif name == "environmentVariables":
            output[name] = [
                {"carrier": "action-environment", "position": position, "name": entry["name"],
                 "value_field_present": "value" in entry,
                 "value": value_record(entry.get("value", ""))}
                for position, entry in enumerate(item)
            ]
        else:
            output[name] = safe_aquery(item)
    return output



def manifest(path):
    raw = Path(path).read_bytes()
    if digest(raw) != MANIFEST_SHA256:
        raise ValueError(f"{path}: immutable manifest SHA-256 differs from {MANIFEST_SHA256}")
    entries = json.loads(raw)
    labels = [entry["label"] for entry in entries]
    if len(labels) != 27 or len(set(labels)) != 27:
        raise ValueError("manifest must hold exactly 27 unique labels")
    if set(labels) != {ASK} | {label for labels in ROUTES.values() for label in labels}:
        raise ValueError("scratch route table differs from the immutable manifest")
    return entries


def coverage(root):
    sys.path[:0] = [str(root / "bazel"), str(root / ".github/scripts")]
    spec = importlib.util.spec_from_file_location("own_servers_coverage", root / "bazel/coverage-list.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def require_scratch():
    if os.environ.get("GITHUB_EVENT_NAME") != "workflow_dispatch" or not os.environ.get("GITHUB_REF", "").startswith(REF_PREFIX):
        raise ValueError(f"capture requires workflow_dispatch of {REF_PREFIX}*")
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    inputs = event.get("inputs") or {}
    if str(inputs.get("every-job", "false")).lower() != "false":
        raise ValueError("scratch capture refuses every-job=true")
    if inputs.get("two-builds-previous") or str(inputs.get("formal-models-deep", "false")).lower() == "true":
        raise ValueError("scratch capture refuses unrelated alone modes")
    labels = inputs.get("as-pull-request-labels") or ""
    if labels and json.loads(labels) != []:
        raise ValueError("scratch capture accepts only empty labels or [] (ask-card alone)")
    return bool(labels)


def admit(args):
    ask = require_scratch()
    root = Path.cwd()
    manifest(args.expected)
    reader = coverage(root)
    units = reader.load_units(reader.Checkout(root), None)
    for route in ROUTES:
        job, unit = route.split("/", 1)
        if unit not in units.get(job, {}):
            raise ValueError(f"configured route {route} is absent from workflow units")
    selected = {} if ask else ROUTES
    reached = Path(os.environ["RUNNER_TEMP"]) / "bazel-reached"
    listed = {}
    for job, job_units in units.items():
        for unit, entry in job_units.items():
            labels = sorted(selected.get(f"{job}/{unit}", []))
            folder = reached / job
            folder.mkdir(parents=True, exist_ok=True)
            # The existing leg verb consumes these explicit files without a second split.
            # Keep all original leg files, including empty legs: missing files fail open.
            count = entry["legs"]
            used = min(count, len(labels))
            for leg in range(1, count + 1):
                share = []
                if leg <= used:
                    size, extra = divmod(len(labels), used)
                    start = (leg - 1) * size + min(leg - 1, extra)
                    share = labels[start:start + size + (leg <= extra)]
                (folder / f"{unit}.{leg}.txt").write_text("".join(label + "\n" for label in share))
                if share:
                    listed.setdefault(job, {}).setdefault(unit, []).append(leg)
    if ask:
        jobs = ["dispatch-browser-pr"]
    else:
        jobs = sorted({route.split("/")[0] for route in ROUTES})
    values = {"bazel_units": json.dumps(listed, separators=(",", ":")), "jobs": json.dumps(jobs),
              "pull_request": "true" if ask else "", "dispatch_browser_pr": "true" if ask else "false",
              "selector_failed": "false"}
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        for name, value in values.items():
            output.write(f"{name}={value}\n")
    write_json(reached / "scratch-admission.json", {"event": os.environ["GITHUB_EVENT_NAME"],
               "ref": os.environ["GITHUB_REF"], "commit": os.environ["GITHUB_SHA"],
               "expected_sha256": MANIFEST_SHA256,
               "capture": {"version": CAPTURE_VERSION, "sha256": digest(HERE.read_bytes())},
               "jobs": jobs, "units": listed, "native": [ASK] if ask else [],
               "labels": [ASK] if ask else sorted(label for labels in ROUTES.values() for label in labels),
               "preparation_base": PREPARATION_BASE, "plan_sha256": PLAN_SHA256,
               "evidence_scope": "native-baseline-only; not daily rehearsal or scheduled-main proof",
               "workflow_mode": "ci.yaml is intentionally replaced on this scratch branch; no fail-open plan/answer runs"})
    return 0


def git_fact(root, *words):
    done = subprocess.run(["git", *words], cwd=root, capture_output=True)
    return {"argv": argument_records(["git", *words]), "exit": done.returncode,
            "stdout": done.stdout.decode("utf-8", "surrogateescape"),
            "stderr": {"sha256": digest(done.stderr), "bytes": len(done.stderr)}}


def metadata(args):
    require_scratch()
    root = Path.cwd()
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    reader = coverage(root)
    given = args.flags[1:] if args.flags[:1] == ["--"] else args.flags
    options = reader.Checkout(root).expand(given)
    startup = shlex.split(os.environ.get("STARTUP_FLAGS", ""))
    aquery_options = [option for option in options
                      if option.startswith(("--test_env=", "--@", "--run_under=", "--test_timeout=", "--test_filter="))]
    effective = {}
    option_records = argument_records(options)
    for record in option_records["records"]:
        if record["type"] == "test_env":
            effective[record["name"]] = record
    runner = {}
    for name in sorted(set(effective) | {"GITHUB_WORKSPACE", "RUNNER_TEMP", "PATH", "GITHUB_JOB", "GITHUB_ACTION"}):
        carrier = effective.get(name)
        runner[name] = {"supplied_by_test_env": carrier is not None,
                        "effective": carrier["value"] if carrier else value_record(None),
                        "expanded_option_position": carrier["position"] if carrier else None,
                        "source": carrier["source"] if carrier else "not-supplied",
                        "runner": value_record(os.environ.get(name))}
    manifest(args.expected)
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    facts = {}
    for name, command in {
        "head": ["rev-parse", "HEAD"], "parents": ["show", "-s", "--format=%H%n%P%n%ct%n%cI%n%D", "HEAD"],
        "symbolic_ref": ["symbolic-ref", "-q", "HEAD"], "shallow": ["rev-parse", "--is-shallow-repository"],
        "refs": ["show-ref", "--head"], "history": ["log", "-n", "200", "--format=%H %P %ct %D", "HEAD"],
        "count": ["rev-list", "--count", "HEAD"], "describe": ["describe", "--always", "--dirty", "--tags"],
        "status": ["status", "--porcelain=v2", "-z", "--untracked-files=all"],
        "diff_index": ["diff-index", "--raw", "HEAD"],
    }.items():
        facts[name] = git_fact(root, *command)
    for name, command in {"index_sha256": ["ls-files", "--stage", "-z"], "diff_sha256": ["diff", "--binary", "HEAD"]}.items():
        done = subprocess.run(["git", *command], cwd=root, capture_output=True)
        facts[name] = {"argv": argument_records(["git", *command]), "exit": done.returncode,
                       "bytes": len(done.stdout), "sha256": digest(done.stdout),
                       "stderr": {"sha256": digest(done.stderr), "bytes": len(done.stderr)}}
    files = sorted(set([args.workflow, ".github/ci-images.yaml", ".github/ci-tools.yaml", ".bazelrc",
                        ".github/workflows/ci.yaml", ".github/scripts/own-servers-capture.py",
                        ".github/scripts/bun_test_run.py", ".github/scripts/bun_test_record.py",
                        "bazel/bun/runner.sh", "scripts/e2e/stage1-skeleton.sh",
                        "packages/dispatch/e2e/playwright.config.ts"]))
    receipt = {"schema": 2, "captured_before_test_ns": time.time_ns(),
               "command": argument_records(sys.argv),
               "capture": {"version": CAPTURE_VERSION, "sha256": digest(HERE.read_bytes())},
               "preparation_base": PREPARATION_BASE, "plan_sha256": PLAN_SHA256,
               "evidence_scope": "native-baseline-only; not daily rehearsal or scheduled-main proof",
               "expected_sha256": digest(Path(args.expected).read_bytes()),
               "identity": {name: os.environ.get(name) for name in (
                   "GITHUB_SHA", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB", "GITHUB_ACTION", "RUNNER_OS", "RUNNER_ARCH")},
               "event_sha256": digest(Path(os.environ["GITHUB_EVENT_PATH"]).read_bytes()),
               "event": {key: ({name: {"type": type(value).__name__,
                                      **value_record(json.dumps(value, ensure_ascii=True, separators=(",", ":")))}
                                for name, value in (event.get(key) or {}).items()}
                               if key == "inputs" else event.get(key))
                         for key in ("ref", "before", "after", "inputs", "merge_group")},
               "runtime_id": os.environ.get("LEGION_TEST_RUNTIME_ID"), "test_env": runner,
               "aquery_format": "jsonproto structure with ordered hashed argv/environment diagnostics",
               "workflow_hashes": {file: digest((root / file).read_bytes()) for file in files},
               "git": facts, "platform": {"system": platform.system(), "machine": platform.machine()},
               "flags": argument_records(given), "expanded_options": option_records}
    receipt["runner_environment"] = {name: value_record(value) for name, value in sorted(os.environ.items())}
    receipt["startup_flags"] = argument_records(startup)
    receipt["bazel_invocation"] = (argument_records(
        ["bazel", *startup, args.bazel_command, "--config=ci", *given])
        if args.targets else None)
    receipt["aquery_option_positions"] = [
        position for position, option in enumerate(options) if option in aquery_options]
    receipt["aquery_scope"] = "Configured declaration diagnostics, not a complete execution/key proof"
    # This is independent of both aquery and the execution log and exists even if either fails.
    write_json(out / "metadata.json", receipt)
    if args.targets:
        labels = Path(args.targets).read_text().split()
        expected = {entry["label"] for entry in manifest(args.expected)}
        if not labels or not set(labels) <= expected or len(set(labels)) != len(labels):
            raise ValueError("capture targets are not a nonempty unique LIST subset")
        expression = "set(" + " ".join(labels) + ")"
        commands = {
            "query-build.txt": ["bazel", *shlex.split(os.environ.get("STARTUP_FLAGS", "")), "query", "--output=build", expression],
            "query-rules.jsonl": ["bazel", *shlex.split(os.environ.get("STARTUP_FLAGS", "")), "query", "--output=streamed_jsonproto", expression],
            "aquery.json": ["bazel", *shlex.split(os.environ.get("STARTUP_FLAGS", "")), "aquery",
                            "--config=ci", *aquery_options, "--output=jsonproto",
                            'mnemonic("TestRunner", ' + expression + ')'],
        }
        exit_code = 0
        for filename, command in commands.items():
            done = subprocess.run(command, capture_output=True)
            write_json(out / (filename + ".command.json"),
                       {"argv": argument_records(command), "exit": done.returncode,
                        "stdout": {"sha256": digest(done.stdout), "bytes": len(done.stdout)},
                        "stderr": {"sha256": digest(done.stderr), "bytes": len(done.stderr)}})
            if filename == "aquery.json":
                if done.returncode == 0:
                    write_json(out / filename, safe_aquery(json.loads(done.stdout)))
            else:
                with (out / filename).open("xb") as stdout:
                    stdout.write(done.stdout)
            if done.returncode and exit_code == 0:
                exit_code = done.returncode
        return exit_code
    return 0


def browser_reporters(path, required, native_prefix, additions, config_source):
    """Record the resolved native array/options from genuine JSON, never synthesize them."""
    record = {"json": path.name, "capture_version": CAPTURE_VERSION,
              "config_source": config_source, "required": required, "errors": []}
    try:
        raw = path.read_bytes()
        document = json.loads(raw)
        reporters = document["config"]["reporter"]
        if not isinstance(reporters, list) or not reporters or any(
                not isinstance(entry, list) or not 1 <= len(entry) <= 2 or not isinstance(entry[0], str)
                for entry in reporters):
            raise ValueError("invalid reporter array")
    except (OSError, ValueError, KeyError, TypeError):
        record["errors"].append("missing-or-invalid-native-json-reporter-array")
        return record
    # CLI reporter paths are cwd-relative; the JSON holds Playwright's resolved absolute paths.
    names = [str(Path(entry[0]).resolve()) if "/" in entry[0] else entry[0] for entry in reporters]
    record.update(json_sha256=digest(raw), resolved=reporters)
    record["errors"].extend("missing-reporter:" + name for name in required if name not in names)
    if native_prefix is not None and names[:len(native_prefix)] != native_prefix:
        record["errors"].append("native-cli-reporter-order-differs")
    if names[-len(additions):] != additions:
        record["errors"].append("native-additional-reporter-order-differs")
    return record


def browser(args):
    if not os.environ.get("TEST_TARGET"):
        require_scratch()
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        raise ValueError("browser capture requires the unchanged native command after --")
    base = os.environ.get("TEST_UNDECLARED_OUTPUTS_DIR") or str(Path(os.environ["RUNNER_TEMP"]) / "own-servers-native")
    parent = Path(base).resolve() / "browser"
    for attempt in range(1, 100):
        directory = parent / (args.name if attempt == 1 else f"{args.name}-attempt-{attempt}")
        try:
            directory.mkdir(parents=True, exist_ok=False)
            break
        except FileExistsError:
            continue
    else:
        raise ValueError(f"too many capture directories for {args.name}")
    # Inspect the package script only to identify its original config/reporter arguments.
    # The executed native command stays byte-for-byte intact, including any --reporter.
    words = list(command)
    for index in range(len(command) - 2):
        if command[index:index + 2] == ["bun", "run"]:
            script = json.loads(Path("package.json").read_text())["scripts"][command[index + 2]]
            words = shlex.split(script) + command[index + 3:]
            break
    config = Path("e2e/playwright.config.ts")
    native = None
    original_additions = []
    for index, word in enumerate(words):
        if word in ("--config", "-c"):
            config = Path(words[index + 1])
        elif word.startswith("--config="):
            config = Path(word.split("=", 1)[1])
        elif word == "--reporter" or word.startswith("--reporter="):
            native = (words[index + 1] if word == "--reporter" else word.split("=", 1)[1]).split(",")
        elif word == "--add-reporter" or word.startswith("--add-reporter="):
            original_additions = (words[index + 1] if word == "--add-reporter" else word.split("=", 1)[1]).split(",")
    config = config.resolve()
    source = {"path": str(config), "sha256": digest(config.read_bytes())}
    required = ["list", str(Path("e2e/failure-reporter.ts").resolve()),
                str(Path("e2e/shard-reporter.ts").resolve())]
    if os.environ.get("E2E_MEASURE_FILE"):
        required.append(str(Path("e2e/measure-reporter.ts").resolve()))
    native_names = None if native is None else [
        str(Path(name).resolve()) if "/" in name else name for name in native]
    additions = list(original_additions)
    if native_names is not None:
        present = native_names + [str(Path(name).resolve()) if "/" in name else name for name in additions]
        additions.extend(name for name in required if name not in present)
    additions.append("json")
    resolved_additions = [str(Path(name).resolve()) if "/" in name else name for name in additions]
    required = list(dict.fromkeys(required + (native_names or []) + resolved_additions))
    needs_dash = any(command[index:index + 2] == ["bun", "run"] for index in range(len(command) - 1)) and "--" not in command
    prefix = ["--"] if needs_dash else []
    output_dir = str((Path("e2e/test-results") / args.name).resolve()) if args.name in ("previous-build", "ordinary", "oidc") else None
    extra = [*prefix, "--add-reporter=" + ",".join(additions)]
    if output_dir:
        extra.extend(["--output", output_dir])
    listing_command = [*command, *extra, "--list"]
    execution_command = [*command, *extra]
    write_json(directory / "command.json", {"argv": argument_records(command),
               "listing_argv": argument_records(listing_command),
               "executed_argv": argument_records(execution_command), "cwd": os.getcwd(), "start_ns": time.time_ns(),
               "label": os.environ.get("TEST_TARGET", ASK if args.name == "ask-card" else None),
               "capture_attempt": attempt, "native_reporter_override": native,
               "additional_reporters": additions, "config_source": source, "output_dir": output_dir,
               "capture": {"version": CAPTURE_VERSION, "sha256": digest(HERE.read_bytes())},
               "run": os.environ.get("TEST_RUN_NUMBER"), "shard": os.environ.get("TEST_SHARD_INDEX"),
               "attempt": os.environ.get("TEST_ATTEMPT")})
    if any(name in os.environ for name in ("PLAYWRIGHT_JSON_OUTPUT_FILE", "PLAYWRIGHT_JSON_OUTPUT_DIR")):
        raise ValueError("JSON file/directory environment overrides conflict with independent capture paths")
    listing_env = dict(os.environ, PLAYWRIGHT_JSON_OUTPUT_NAME=str(directory / "listing.json"))
    with (directory / "listing.log").open("xb") as stdout, (directory / "listing.stderr").open("xb") as stderr:
        listing = subprocess.run(listing_command, env=listing_env, stdout=stdout, stderr=stderr)
    write_json(directory / "listing.exit.json", {"status": listing.returncode, "end_ns": time.time_ns()})
    listing_reporters = browser_reporters(directory / "listing.json", required, native_names, resolved_additions, source)
    write_json(directory / "listing-reporters.json", listing_reporters)
    env = dict(os.environ, PLAYWRIGHT_JSON_OUTPUT_NAME=str(directory / "report.json"))
    with (directory / "execution.log").open("xb") as log:
        child = subprocess.Popen(execution_command, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        def forward(signum, _frame):
            child.send_signal(signum)
        for signum in (signal.SIGTERM, signal.SIGINT):
            signal.signal(signum, forward)
        while chunk := child.stdout.read(65536):
            log.write(chunk)
            log.flush()
            sys.stdout.buffer.write(chunk)
            sys.stdout.buffer.flush()
        status = child.wait()
    status = 128 - status if status < 0 else status
    write_json(directory / "execution.exit.json", {"status": status, "end_ns": time.time_ns()})
    execution_reporters = browser_reporters(directory / "report.json", required, native_names, resolved_additions, source)
    write_json(directory / "execution-reporters.json", execution_reporters)
    errors = [*listing_reporters["errors"], *execution_reporters["errors"]]
    if listing_reporters.get("resolved") != execution_reporters.get("resolved"):
        errors.append("listing-execution-reporter-arrays-differ")
    write_json(directory / "capture-status.json",
               {"status": "fail" if errors or listing.returncode else "unparsed",
                "errors": errors, "listing_status": listing.returncode, "native_status": status,
                "detail": "Reporter protocol checked; native cases remain unparsed and have no proof verdict."})
    # Keep the native status in execution.exit.json; missing capture evidence fails the scratch step.
    return status or (1 if errors or listing.returncode else 0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    admission = sub.add_parser("admit", help="write scratch-only exact LIST reached files for existing units")
    admission.add_argument("--expected", default=str(DEFAULT_EXPECTED))
    admission.set_defaults(function=admit)
    meta = sub.add_parser("metadata", help="write independent pre-test receipts and configured aquery/query artifacts")
    meta.add_argument("--expected", default=str(DEFAULT_EXPECTED))
    meta.add_argument("--out", required=True)
    meta.add_argument("--workflow", required=True)
    meta.add_argument("--targets")
    meta.add_argument("--bazel-command", choices=("test", "build"), default="test")
    meta.add_argument("flags", nargs=argparse.REMAINDER)
    meta.set_defaults(function=metadata)
    capture = sub.add_parser("browser", help="capture real listing and every native execution attempt without parsing")
    capture.add_argument("--name", required=True, choices=(
        "previous-build", "ordinary", "oidc", "embedder", "ask-card",
        "chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone"))
    capture.add_argument("command", nargs=argparse.REMAINDER)
    capture.set_defaults(function=browser)
    args = parser.parse_args()
    try:
        return args.function(args)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        # Exception text may include a command or an environment value.
        print(f"own-servers-capture: {type(error).__name__}; capture incomplete", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
