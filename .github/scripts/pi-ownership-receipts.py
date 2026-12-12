#!/usr/bin/env python3
"""Scratch evidence checks for one Client invocation; not the all-27 ownership reader.

Docker inventory hashes argv, environment and host mount sources in place. Raw
container events, native logs and service lifecycle receipts remain available.
Exact process survival is checked by the sourced process-tree.sh, not here.
"""
import argparse
from collections import Counter, defaultdict
import hashlib
import importlib.util
import ipaddress
import json
import os
from pathlib import Path
import re
import select
import signal
import subprocess
import sys
import time
from urllib.parse import unquote, urlparse

sys.dont_write_bytecode = True
from bun_test_record import EXIT, MARKER, PATTERN, beside, read_exit, read_run

HERE = Path(__file__).resolve().parent
LABEL = "//packages/envoy-client:bun_test"
REQUIRED_ROWS = (
    ("packages/envoy-client/src/__tests__/nats-auth.test.ts",
     "natsAuthOptions against a real NATS > with no seed, connects to a server that asks for no credential"),
    ("packages/envoy-client/src/__tests__/nats-auth.test.ts",
     "natsAuthOptions against a real NATS > with the user's seed, from the file (which wins) or the variable, connects to a server that requires it"),
    ("packages/envoy-client/src/__tests__/nats-auth.test.ts",
     "natsAuthOptions against a real NATS > with no seed, is refused by a server that requires one"),
    ("packages/envoy-client/src/__tests__/session-reply-grant.test.ts",
     "a session's replies under its own grant > answers a frame and a probe asked on its own reply prefix, and nothing else gets out"),
)
OIDC_REQUEST_NAMES = ("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL")
canary_spec = importlib.util.spec_from_file_location("pi_canary", HERE / "pi-ownership-canary.py")
canary = importlib.util.module_from_spec(canary_spec)
canary_spec.loader.exec_module(canary)


def save(path, value):
    Path(path).write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def hashed(value):
    raw = os.fsencode(value)
    return {"sha256": hashlib.sha256(raw).hexdigest(), "bytes": len(raw)}


def audit_bep(out, phase):
    """Inspect every client_env carrier, retaining names only, never values or raw records."""
    relative, expected_command = (
        ("preparation/preparation-bep.json", "build") if phase == "preparation" else ("bep.json", "test"))
    path = out / relative
    receipt_path = out / "ownership" / f"{phase}-bep-environment.json"
    receipt_path.parent.mkdir(parents=True, exist_ok=True)
    if not path.is_file():
        try:
            previous = json.loads(receipt_path.read_text())
        except (OSError, ValueError):
            previous = {}
        if previous.get("unsafe_bep_withheld") is True:
            # Keep the original name-only failure when a later finish/EXIT rechecks it.
            return previous, []
    events, records, errors = [], [], []
    incomplete = False

    def invalid(reason):
        nonlocal incomplete
        incomplete = True
        errors.append(reason)

    def environment(payload, event_index, carrier):
        if not isinstance(payload, str):
            invalid("malformed-client-env-payload")
            return
        name = payload.partition("=")[0]
        if not re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]*", name):
            invalid("malformed-client-env-name")
            return
        records.append({"event_index": event_index, "carrier": carrier, "name": name})

    def arguments(words, event_index, carrier):
        pending = False
        for word in words:
            if not isinstance(word, str):
                if pending:
                    invalid("missing-client-env-argument")
                    pending = False
                continue
            if pending:
                environment(word, event_index, carrier)
                pending = False
            elif word == "--client_env":
                pending = True
            elif word.startswith("--client_env="):
                environment(word[len("--client_env="):], event_index, carrier)
            elif word.startswith("--client_env "):
                environment(word[len("--client_env "):].lstrip(), event_index, carrier)
        if pending:
            invalid("missing-client-env-argument")

    def walk(value, event_index):
        if isinstance(value, list):
            # Covers unstructured args, optionsParsed argv and structured chunk lists.
            arguments(value, event_index, "argument-list")
            for item in value:
                if isinstance(item, (dict, list)):
                    walk(item, event_index)
        elif isinstance(value, dict):
            if value.get("optionName") in ("client_env", "--client_env"):
                environment(value.get("optionValue", ""), event_index, "structured-option")
            combined = value.get("combinedForm")
            if isinstance(combined, str):
                arguments([combined], event_index, "structured-combined-form")
            for key, item in value.items():
                if key in ("client_env", "clientEnv"):
                    payloads = item if isinstance(item, list) else [item]
                    for payload in payloads:
                        environment(payload, event_index, "client-env-field")
                elif isinstance(item, (dict, list)):
                    walk(item, event_index)

    try:
        with path.open() as source:
            for index, line in enumerate(source):
                if not line.strip():
                    continue
                try:
                    event = json.loads(line)
                except ValueError:
                    # JSON exception text can contain the offending input. Never publish it.
                    invalid("malformed-bep-json")
                    continue
                if not isinstance(event, dict):
                    invalid("malformed-bep-event")
                    continue
                events.append(event)
                walk(event, index)
    except (OSError, UnicodeError):
        invalid("missing-or-unreadable-bep")

    # Match the repository's BEP completeness convention, for build as well as test.
    if not events or events[-1].get("lastMessage") is not True:
        invalid("missing-terminal-bep-event")
    posted, announced = set(), set()
    for event in events:
        identity, children = event.get("id"), event.get("children", [])
        if not isinstance(identity, dict) or not isinstance(children, list):
            invalid("malformed-bep-event-identities")
            continue
        key = json.dumps(identity, sort_keys=True, separators=(",", ":"))
        if key in posted:
            invalid("duplicate-bep-event")
        posted.add(key)
        for child in children:
            if not isinstance(child, dict):
                invalid("malformed-announced-bep-event")
                continue
            announced.add(json.dumps(child, sort_keys=True, separators=(",", ":")))
        if "aborted" in event:
            invalid("aborted-bep-event")
    if announced - posted:
        invalid("missing-announced-bep-event")
    started = [event["started"] for event in events if "started" in event]
    finished = [event["finished"] for event in events if "finished" in event]
    if (len(started) != 1 or not isinstance(started[0], dict)
            or started[0].get("command") != expected_command):
        invalid("missing-or-wrong-bep-invocation")
    if (len(finished) != 1 or not isinstance(finished[0], dict)
            or not isinstance(finished[0].get("exitCode"), dict)):
        invalid("missing-bep-finish")
    elif finished[0]["exitCode"].get("code", 0) != 0:
        errors.append("failed-bep-invocation")
    if not records:
        invalid("missing-client-environment-records")
    present = sorted({record["name"] for record in records} & set(OIDC_REQUEST_NAMES))
    if present:
        errors.append("forbidden-oidc-request-name-present")
    receipt = {
        "phase": phase, "bep": relative, "expected_command": expected_command,
        "complete": not incomplete, "client_environment_names": records,
        "absent": {name: False if name in present else (None if incomplete else True)
                   for name in OIDC_REQUEST_NAMES},
        "errors": sorted(set(errors)), "unsafe_bep_withheld": False,
    }
    unsafe = bool(present) or bool(set(errors) & {
        "malformed-client-env-payload", "malformed-client-env-name", "missing-client-env-argument",
        "malformed-bep-json", "malformed-bep-event", "missing-or-unreadable-bep",
        "missing-client-environment-records",
    })
    if unsafe and path.is_file():
        # Never let normal artifact retention publish an unsafe/unauditable client environment.
        # This is withholding failed evidence, not editing or substituting a passing BEP.
        try:
            path.unlink()
            receipt["unsafe_bep_withheld"] = True
        except OSError:
            receipt["errors"].append("failed-to-withhold-unsafe-bep")
    save(receipt_path, receipt)
    return receipt, events


def environment_receipts(args):
    out = Path(args.out)
    phases = ("preparation", "measured") if args.phase == "all" else (args.phase,)
    failed = False
    for phase in phases:
        receipt, _ = audit_bep(out, phase)
        failed = bool(receipt["errors"]) or failed
    return 1 if failed else 0


def require_pidfd(args):
    receipt = {"available": False, "errors": []}
    descriptor = None
    try:
        if not callable(getattr(os, "pidfd_open", None)) or not callable(getattr(signal, "pidfd_send_signal", None)):
            raise RuntimeError("pidfd-api-unavailable")
        # A non-signaling capability check, before any restricted test can start.
        descriptor = os.pidfd_open(os.getpid(), 0)
        receipt["available"] = True
    except (OSError, RuntimeError) as error:
        receipt["errors"].append("pidfd-unavailable")
        if isinstance(error, OSError):
            receipt["errno"] = error.errno
    finally:
        if descriptor is not None:
            os.close(descriptor)
    save(Path(args.out) / "pidfd-support.json", receipt)
    return 0 if receipt["available"] else 1


def pidfd_stop(args):
    """Signal one descriptor-bound process, without STOP or a numeric-PID fallback."""
    receipt = {"pid": args.pid, "incarnation": args.incarnation, "method": "pidfd",
               "identity_matched": False, "signals": [], "exited": False, "stage": "open", "errors": [],
               "term_timeout_ms": args.term_timeout_ms}
    descriptor = None
    try:
        if (args.pid in (0, 1, os.getpid(), os.getppid())
                or not re.fullmatch(rf"{args.pid}:[0-9]+", args.incarnation)
                or not 1000 <= args.term_timeout_ms <= 30000):
            raise ValueError("invalid-recorded-child")
        descriptor = os.pidfd_open(args.pid, 0)
        watcher = select.poll()
        watcher.register(descriptor, select.POLLIN)

        def exited(milliseconds):
            events = watcher.poll(milliseconds)
            if any(mask & (select.POLLERR | select.POLLNVAL) for _, mask in events):
                raise RuntimeError("pidfd-poll-failed")
            return any(mask & (select.POLLIN | select.POLLHUP) for _, mask in events)

        receipt["exited"] = exited(0)
        if not receipt["exited"]:
            receipt["stage"] = "incarnation-check"
            # Hold the pidfd FIRST, then use the existing exact-process reader. If
            # the PID changes after this check, signals still name the old pidfd.
            # The target must also still be a direct child of this helper's shell.
            checked = subprocess.run(
                ["bash", "--noprofile", "--norc", "-c",
                 'source "$1"; incarnation_pid "$2" && [ "$(proc_parent "$3")" = "$4" ]',
                 "pidfd-incarnation", str(HERE.parent.parent / "scripts/e2e/lib/process-tree.sh"),
                 args.incarnation, str(args.pid), str(os.getppid())],
                capture_output=True, text=True, timeout=2,
            )
            receipt["identity_matched"] = checked.returncode == 0 and checked.stdout.strip() == str(args.pid)
            if receipt["identity_matched"]:
                for number in (signal.SIGTERM, signal.SIGKILL):
                    receipt["stage"] = number.name
                    try:
                        signal.pidfd_send_signal(descriptor, number, None, 0)
                        receipt["signals"].append(number.name)
                    except ProcessLookupError:
                        # A process that exited after verification cannot redirect the fd.
                        pass
                    if exited(args.term_timeout_ms if number == signal.SIGTERM else 1000):
                        receipt["exited"] = True
                        break
            else:
                receipt["exited"] = exited(0)
                if not receipt["exited"]:
                    receipt["errors"].append("recorded-child-identity-mismatch")
        if not receipt["exited"]:
            receipt["errors"].append("recorded-child-exit-not-confirmed")
    except ProcessLookupError:
        receipt["exited"] = True
    except (OSError, ValueError, RuntimeError, AttributeError, subprocess.SubprocessError) as error:
        receipt["errors"].append("pidfd-operation-failed")
        receipt["error_type"] = type(error).__name__
        if isinstance(error, OSError):
            receipt["errno"] = error.errno
    finally:
        if descriptor is not None:
            os.close(descriptor)
    save(Path(args.out) / "pidfd-test-shutdown.json", receipt)
    return 0 if receipt["exited"] and not receipt["errors"] else 1


def run(argv):
    return subprocess.run(argv, capture_output=True, text=True, timeout=20, check=True).stdout


def inventory(container, image, image_record):
    value = json.loads(run(["docker", "inspect", container]))[0]
    config, host = value["Config"], value["HostConfig"]
    kind = ("proof-canary" if canary.is_canary(value, image, image_record)
            else "prohibited-or-unclassified-container")
    return {"id": value["Id"], "kind": kind, "image": config["Image"], "image_id": value["Image"],
            "network_mode": host["NetworkMode"], "cpu_nanos": host["NanoCpus"], "memory": host["Memory"],
            "read_only": host["ReadonlyRootfs"], "init": host.get("Init"), "user": config.get("User"),
            "argv": [hashed(word) for word in [*(config.get("Entrypoint") or []), *(config.get("Cmd") or [])]],
            "env": [{"name": word.partition("=")[0], "value": hashed(word.partition("=")[2])} for word in config.get("Env") or []],
            "mounts": [{"destination": mount["Destination"], "source": hashed(mount.get("Source", "")),
                        "type": mount["Type"], "rw": mount["RW"]} for mount in value.get("Mounts", [])],
            "state": {key: value["State"].get(key) for key in ("Status", "Running", "ExitCode", "OOMKilled", "StartedAt", "FinishedAt")}}


def collect(args):
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    started = time.time_ns()
    source_inputs = json.loads(run(["bash", str(HERE.parent.parent / "packages/pi-legion/scripts/skill-scenarios/rig.sh"), "judge-inputs"]))
    if source_inputs["images"]["judge"] != args.image:
        raise ValueError("canary image differs from source-owned image")
    image_record = json.loads(run(["docker", "image", "inspect", args.image]))[0]
    save(out / "canary-image.json", {
        "source": "packages/pi-legion/scripts/skill-scenarios/rig.sh judge-inputs",
        "source_sha256": hashlib.sha256((HERE.parent.parent / "packages/pi-legion/scripts/skill-scenarios/rig.sh").read_bytes()).hexdigest(),
        "image": args.image, "id": image_record["Id"],
        "environment": [hashed(word) for word in image_record["Config"].get("Env") or []],
    })
    errors, observations = [], []
    event_file = (out / "docker-events.jsonl").open("x")
    journal = (out / "docker-inventory.jsonl").open("x")
    stderr = (out / "docker-events.stderr").open("x")
    child = subprocess.Popen(["docker", "events", "--since", str(started // 1000000000),
                              "--filter", "type=container", "--format", "{{json .}}"],
                             stdout=subprocess.PIPE, stderr=stderr, text=True)
    stopped = False

    def stop(_signum, _frame):
        nonlocal stopped
        stopped = True
        if child.poll() is None:
            child.terminate()

    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, stop)

    def snapshot(container, phase):
        try:
            row = inventory(container, args.image, image_record)
            journal.write(json.dumps({"phase": phase, "observed_ns": time.time_ns(), **row}) + "\n")
            journal.flush()
            observations.append(row)
        except (OSError, ValueError, KeyError, subprocess.SubprocessError):
            errors.append(f"{phase}: inspect unavailable for exact ID {container}")

    try:
        for container in run(["docker", "ps", "--all", "--quiet", "--no-trunc"]).split():
            snapshot(container, "before")
        save(out / "docker-collector.ready", {"pid": os.getpid(), "events_pid": child.pid, "started_ns": started})
        for line in child.stdout:
            event = json.loads(line)
            if event.get("timeNano", 0) < started:
                continue
            event_file.write(line)
            event_file.flush()
            if event.get("Action", event.get("status")) == "create":
                snapshot(event.get("id") or event["Actor"]["ID"], "create")
        if not stopped:
            errors.append("Docker event stream ended before the target interval closed")
    except (OSError, ValueError, KeyError, subprocess.SubprocessError):
        errors.append("Docker event collection failed")
    finally:
        if child.poll() is None:
            child.terminate()
        try:
            child.wait(timeout=5)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()
            errors.append("Docker event client required forced termination")
        try:
            for container in run(["docker", "ps", "--all", "--quiet", "--no-trunc"]).split():
                snapshot(container, "after")
        except (OSError, subprocess.SubprocessError):
            errors.append("final Docker inventory unavailable")
        for row in observations:
            if row["kind"] == "prohibited-or-unclassified-container":
                errors.append("prohibited or unclassified container: " + row["id"])
        journal.close()
        event_file.close()
        stderr.close()
        save(out / "docker-collector-status.json", {"errors": errors, "started_ns": started,
                                                   "ended_ns": time.time_ns(), "stopped_by_owner": stopped})
    return 1 if errors else 0


def file_uri(uri):
    parsed = urlparse(uri)
    if parsed.scheme != "file" or parsed.netloc:
        raise ValueError("native test output is not an actual local file URI")
    return Path(unquote(parsed.path))


def loopback_endpoint(value):
    if not isinstance(value, str):
        return False
    host, separator, port = value.rpartition(":")
    try:
        return (separator == ":" and ipaddress.IPv4Address(host).is_loopback
                and re.fullmatch(r"[1-9][0-9]{0,4}", port) is not None and int(port) <= 65535)
    except ipaddress.AddressValueError:
        return False


def validate_lifecycles(lifecycle, timings):
    errors, groups, fixtures = [], defaultdict(list), set()
    for row in lifecycle:
        if not isinstance(row, dict):
            errors.append("malformed service lifecycle row")
            continue
        identity = row.get("incarnation")
        if not isinstance(identity, str) or not re.fullmatch(r"[1-9][0-9]*:[0-9]+", identity):
            errors.append("malformed recorded service incarnation")
            continue
        if (row.get("label") != LABEL or type(row.get("pid")) is not int
                or not isinstance(row.get("start_ticks"), str)
                or identity != f"{row.get('pid')}:{row.get('start_ticks')}"
                or not isinstance(row.get("sha256"), str) or not re.fullmatch(r"[0-9a-f]{64}", row["sha256"])
                or not isinstance(row.get("executable"), str) or not row["executable"].startswith("/")
                or not isinstance(row.get("state_root"), str) or not row["state_root"].startswith("/")):
            errors.append("invalid service ownership identity")
        groups[identity].append(row)
    topology = Counter()
    for identity, rows in groups.items():
        first = rows[0]
        fixture = first.get("fixture")
        native = fixture is not None
        topology[(first.get("service"), first.get("mode"), native)] += 1
        if [row.get("part") for row in rows] != ["launch", "healthy", "stop"]:
            errors.append("incomplete lifecycle: " + identity)
            continue
        launch, healthy, stop = rows
        stable = ("service", "label", "mode", "pid", "start_ticks", "incarnation", "executable", "sha256", "state_root", "fixture")
        if any(any(row.get(key) != first.get(key) for key in stable) for row in rows):
            errors.append("service identity changed inside one incarnation")
        if launch.get("readiness") != "pending" or any(row.get("readiness") != "passed" for row in (healthy, stop)):
            errors.append("native readiness was not completed")
        # bazel/nats/nats_server.sh exits 143 on TERM after stopping and reaping its child.
        # The native fixture helper reports a normal stop with wrapper status 0.
        wrapper_statuses = (0,) if native else (0, 143)
        if (type(stop.get("wrapper_exit_code")) is not int or stop["wrapper_exit_code"] not in wrapper_statuses
                or type(stop.get("exit_code")) is not int or stop["exit_code"] != 0):
            errors.append("native stop failed or has no terminal status")
        endpoints = ("endpoint", "client", "monitor")
        if native:
            if (not isinstance(fixture, str) or not re.fullmatch(r"legion-nats-test-[0-9a-f-]{36}", fixture)
                    or fixture in fixtures):
                errors.append("missing or repeated native fixture name")
            if isinstance(fixture, str):
                fixtures.add(fixture)
            if any(key not in launch or launch[key] is not None for key in endpoints):
                errors.append("native launch endpoints must be typed null before binding")
        for key in endpoints:
            if (not loopback_endpoint(healthy.get(key)) or healthy.get(key) != stop.get(key)
                    or (not native and launch.get(key) != healthy.get(key))):
                errors.append("unclaimed, non-loopback or changed service endpoint")
        if healthy.get("endpoint") != healthy.get("client") or healthy.get("client") == healthy.get("monitor"):
            errors.append("client and monitor endpoint bindings disagree")
        launches = [row for row in timings if isinstance(row, dict) and row.get("incarnation") == identity and row.get("part") == "launch"]
        if len(launches) != 1 or any(launches[0].get(key) != launch.get(key) for key in (*stable, *endpoints)):
            errors.append("start receipt does not bind the actual launch")
        if not native:
            for part in ("start", "healthy"):
                matching = [row for row in timings if isinstance(row, dict) and row.get("pid") == first["pid"] and row.get("part") == part]
                if (len(matching) != 1 or type(matching[0].get("seconds")) not in (int, float)
                        or matching[0]["seconds"] < 0 or matching[0].get("client") != healthy.get("client")
                        or matching[0].get("monitor") != healthy.get("monitor")):
                    errors.append("macro native readiness timing is incomplete")
    if topology != Counter({("nats", "jetstream", True): 3}):
        errors.append("service receipts must cover exactly three distinct native JetStream fixtures and no macro server")
    return errors


def validate_native_rows(rows):
    errors = []
    if (not rows or not any(row["status"] == "pass" for row in rows)
            or any(row["status"] not in ("pass", "skip") for row in rows)):
        errors.append("native report is empty, failed or incomplete")
    for file, name in REQUIRED_ROWS:
        matching = [row for row in rows if Path(row["file"]).as_posix() == file and row["name"] == name]
        if len(matching) != 1 or matching[0]["status"] != "pass":
            errors.append("required native auth/grant row did not pass exactly once: " + name)
    return errors


def read_native_recording(report, declared_bun):
    errors = []
    marker = json.loads(beside(report, MARKER).read_text())
    if not isinstance(marker, dict):
        raise ValueError("native pre-launch receipt is not an object")
    if (marker.get("schema") != 1 or marker.get("capture_version") != "infra-8856-baseline-capture-2"
            or marker.get("label") != LABEL
            or marker.get("recorder_sha256") != hashlib.sha256((HERE / "bun_test_run.py").read_bytes()).hexdigest()):
        errors.append("native pre-launch receipt identity differs")
    executable = marker.get("executable")
    if (not isinstance(declared_bun, dict) or declared_bun.get("target") != "@bun//:bun"
            or not isinstance(declared_bun.get("path"), str) or not Path(declared_bun["path"]).is_absolute()
            or not isinstance(declared_bun.get("sha256"), str)
            or not re.fullmatch(r"[0-9a-f]{64}", declared_bun["sha256"])
            or type(declared_bun.get("bytes")) is not int or declared_bun["bytes"] <= 0):
        errors.append("declared Bun executable evidence is missing or malformed")
    elif (not isinstance(executable, dict)
            or set(executable) != {"argv0", "resolved_path", "sha256", "bytes", "error_type"}
            or executable.get("error_type") is not None
            or executable.get("resolved_path") != hashed(declared_bun["path"])
            or executable.get("sha256") != declared_bun["sha256"]
            or type(executable.get("bytes")) is not int or executable["bytes"] != declared_bun["bytes"]):
        errors.append("native Bun executable observation is missing, malformed or differs from declared Bun")
    native = marker.get("native_argv")
    expected_script = [
        {"carrier": "argv", "position": position, "type": "argument", "present": True, **hashed(word)}
        for position, word in ((1, "run"), (2, "test:main"))
    ]
    if not isinstance(native, list) or len(native) != 3 or native[1:] != expected_script:
        errors.append("native recording did not run the complete unchanged test:main command")
    if (not isinstance(executable, dict) or not isinstance(executable.get("argv0"), dict)
            or not isinstance(executable["argv0"].get("sha256"), str)
            or not re.fullmatch(r"[0-9a-f]{64}", executable["argv0"]["sha256"])
            or type(executable["argv0"].get("bytes")) is not int or executable["argv0"]["bytes"] <= 0
            or not isinstance(native, list) or not native
            or native[0] != {"carrier": "argv", "position": 0, "type": "argument", "present": True, **executable["argv0"]}):
        errors.append("native argv[0] is not bound to its executable observation")
    expected_reporter = [
        {"carrier": "argv", "position": position, "type": "argument", "present": True, **hashed(word)}
        for position, word in ((3, "--reporter=junit"), (4, f"--reporter-outfile={report}"))
    ]
    if not isinstance(native, list) or marker.get("executed_argv") != [*native, *expected_reporter]:
        errors.append("native executed command or JUnit reporter differs")
    ended, _ = read_exit(beside(report, EXIT))
    if ended is None or ended["status"] != 0 or ended["errors"] != 0:
        errors.append("native Bun exit or error summary is nonzero or unknown")
    rows, reasons = read_run(report, "packages/envoy-client/test.xml")
    errors.extend(reasons)
    if beside(report, PATTERN).exists():
        errors.append("native report is filtered")
    errors.extend(validate_native_rows(rows))
    return rows, errors

def services(args):
    out = Path(args.out)
    proof = out / "ownership"
    errors, identities, native_rows, lifecycle, results = [], {}, [], [], []
    try:
        audit, events = audit_bep(out, "measured")
        errors.extend(audit["errors"])
        if not audit["complete"] or any(value is not True for value in audit["absent"].values()):
            raise ValueError("measured BEP client-environment audit is incomplete or unsafe")
        results = [event for event in events if "testResult" in event.get("id", {})]
        if len(results) != 1 or results[0]["id"]["testResult"]["label"] != LABEL:
            raise ValueError("BEP must hold exactly one result of the selected label")
        result = results[0]["testResult"]
        execution = result.get("executionInfo") or {}
        if result.get("cachedLocally") or execution.get("cachedRemotely") or "cache" in execution.get("strategy", "").lower():
            errors.append("test result reuse is not execution evidence")
        if result.get("status") != "PASSED" or execution.get("strategy") not in ("local", "standalone"):
            errors.append("test did not pass in the local execution mode covered by the canaries")
        finished = [event["finished"] for event in events if "finished" in event]
        if (len(finished) != 1 or "exitCode" not in finished[0]
                or finished[0]["exitCode"].get("code", 0) != 0
                or not any(event.get("lastMessage") for event in events)):
            errors.append("BEP is incomplete or the invocation failed")
        logs = [file_uri(item["uri"]) for item in result.get("testActionOutput", []) if item.get("name") == "test.log"]
        if len(logs) != 1 or not logs[0].is_file() or not logs[0].stat().st_size:
            raise ValueError("missing complete native test log")
        directory = logs[0].parent
        lifecycle, timings = [], []
        for filename, rows in (("services-lifecycle.jsonl", lifecycle), ("services-start.jsonl", timings)):
            paths = sorted(directory.rglob(filename))
            if not paths:
                errors.append("missing " + filename)
            with (proof / filename).open("x") as copy:
                for path in paths:
                    try:
                        text = path.read_text()
                    except (OSError, UnicodeError):
                        errors.append("unreadable " + filename)
                        continue
                    copy.write(text)
                    for line in text.splitlines():
                        try:
                            rows.append(json.loads(line))
                        except ValueError:
                            errors.append("malformed " + filename + " row")
        # Retain every usable identity even if another field fails validation.
        for row in [*timings, *lifecycle]:
            if isinstance(row, dict) and isinstance(row.get("incarnation"), str) and re.fullmatch(r"[1-9][0-9]*:[0-9]+", row["incarnation"]):
                identities[row["incarnation"]] = row
        errors.extend(validate_lifecycles(lifecycle, timings))
        expected = json.loads((proof / "declared-natsd.json").read_text())
        for row in identities.values():
            executable = Path(row.get("executable", ""))
            executable_sha256 = None
            if executable.is_absolute() and executable.is_file():
                with executable.open("rb") as binary:
                    executable_sha256 = hashlib.file_digest(binary, "sha256").hexdigest()
            if executable_sha256 != expected["sha256"] or row.get("sha256") != expected["sha256"]:
                errors.append("service executable differs from declared native natsd")
            if row.get("fixture"):
                fixture = row["fixture"]
                recorded = list(directory.rglob(f"{fixture}.receipt.json"))
                native_log = list(directory.rglob(f"{fixture}.log"))
                launches = [item for item in lifecycle if isinstance(item, dict)
                            and item.get("incarnation") == row["incarnation"] and item.get("part") == "launch"]
                if (len(recorded) != 1 or len(native_log) != 1 or len(launches) != 1 or not native_log[0].stat().st_size
                        or Path(row["state_root"]).exists()):
                    errors.append("native fixture log, launch receipt or state removal is incomplete")
                else:
                    recorded_launch = json.loads(recorded[0].read_text())
                    if recorded_launch != {key: value for key, value in launches[0].items() if key not in ("part", "readiness")}:
                        # The retained launch receipt is still pre-bind, unlike healthy/stop.
                        errors.append("native fixture launch recording changed")
        reports = list(directory.rglob("bun/packages/envoy-client/test.xml"))
        if len(reports) != 1:
            raise ValueError("missing or ambiguous Bun capture report")
        report = reports[0]
        declared_bun = json.loads((proof / "declared-bun.json").read_text())
        native_rows, reasons = read_native_recording(report, declared_bun)
        errors.extend(reasons)
        save(proof / "native-recording.json", {
            "report": str(report), "rows": len(native_rows),
            "files": {str(path): {"sha256": hashlib.sha256(path.read_bytes()).hexdigest(), "bytes": path.stat().st_size}
                      for path in (report, beside(report, MARKER), beside(report, EXIT))},
        })
        save(proof / "recording-sources.json", {
            name: hashlib.sha256((HERE.parent.parent / name).read_bytes()).hexdigest()
            for name in (
                "packages/envoy-client/BUILD.bazel", "packages/envoy-client/package.json",
                "packages/envoy-client/src/__tests__/nats-auth.test.ts",
                "packages/envoy-client/src/__tests__/session-reply-grant.test.ts",
                "packages/envoy-client/test/nats-server.ts", "packages/envoy-client/test/envoy-stack.ts",
                "packages/envoy/internal/testnats/cmd/natsd/BUILD.bazel", "scripts/e2e/lib/process-tree.sh",
                "bazel/bun/defs.bzl", "bazel/bun/runner.sh",
                ".github/scripts/bun_test_run.py", ".github/scripts/bun_test_record.py",
                ".github/scripts/pi-ownership-receipts.py",
                ".github/scripts/own-servers-capture.py",
                "tools/bazelci/testdata/own-servers/own-servers-targets.json",
            )
        })
    except (OSError, ValueError, KeyError, TypeError) as error:
        errors.append(str(error))
    with (proof / "service-identities.tsv").open("x") as output:
        for identity in sorted(identities):
            output.write(identity + "\n")
    save(proof / "native-cases.json", native_rows)
    save(proof / "execution-results.json", results)
    save(proof / "service-receipt-status.json", {"errors": errors, "identities": sorted(identities)})
    return 1 if errors else 0


def rules(raw):
    # Counters and save timestamps are retained raw, but are not rule definitions.
    return [re.sub(r"\[[0-9]+:[0-9]+\]", "[counters]", line) for line in raw.splitlines() if line and not line.startswith("#")]


def finish(args):
    out = Path(args.out)
    proof = out / "ownership"
    errors = []
    for phase in ("preparation", "measured"):
        audit, _ = audit_bep(out, phase)
        errors.extend(f"{phase}: {reason}" for reason in audit["errors"])
    try:
        if args.status:
            errors.append("native Bazel invocation was nonzero")
        if args.interval_status:
            errors.append("restriction, collector, receipt or cleanup operation failed")
        for name in ("service-receipt-status.json", "docker-collector-status.json"):
            errors.extend(json.loads((proof / name).read_text())["errors"])
        for family in (4, 6):
            if rules((proof / f"before.v{family}.rules").read_text()) != rules((proof / f"after.v{family}.rules").read_text()):
                errors.append(f"IPv{family} rules were not restored exactly")
        restoration = json.loads((proof / "restoration.json").read_text())
        if any(restoration.get(name) != 0 for name in ("ipv4_status", "ipv6_status", "snapshot_status")):
            errors.append("firewall restoration failed")
        identities = (proof / "service-identities.tsv").read_text().splitlines()
        survival = [line.split("\t") for line in (proof / "service-survival.tsv").read_text().splitlines()]
        if [row[0] for row in survival] != identities or any(row[1] != "gone" for row in survival):
            errors.append("service incarnation survives or has no exact-process observation")
        events = [json.loads(line) for line in (proof / "docker-events.jsonl").read_text().splitlines()]
        creates = {event.get("id") or event["Actor"]["ID"] for event in events if event.get("Action", event.get("status")) == "create"}
        inventory_rows = [json.loads(line) for line in (proof / "docker-inventory.jsonl").read_text().splitlines()]
        inspected = {row["id"] for row in inventory_rows if row["phase"] == "create"}
        if creates != inspected or not creates:
            errors.append("Docker event inventory is incomplete")
        canaries = {row["id"] for row in inventory_rows if row["kind"] == "proof-canary"}
        declared_ids = (proof / "canaries/canary-ids.txt").read_text().splitlines()
        destroyed = {event.get("id") or event["Actor"]["ID"] for event in events if event.get("Action", event.get("status")) == "destroy"}
        if (len(declared_ids) != len(set(declared_ids)) or set(declared_ids) != canaries
                or creates != canaries or not canaries <= destroyed
                or any(row["phase"] in ("before", "after") for row in inventory_rows)
                or any(row["kind"] != "proof-canary" for row in inventory_rows)):
            errors.append("unexpected service/container or incomplete proof-canary cleanup; no Client judges are allowed")
        for phase in ("before", "during"):
            control = json.loads((proof / "canaries" / f"{phase}.json").read_text())
            errors.extend(control["errors"])
        if not (out / "execution-log.binpb.zst").is_file() or not (out / "execution-log.binpb.zst").stat().st_size:
            errors.append("missing compact execution log; it was not read by this helper")
    except (OSError, ValueError, KeyError, IndexError) as error:
        errors.append(str(error))
    save(proof / "pilot-status.json", {"schema": 1, "native_bazel_status": args.status, "errors": errors,
                                     "scope": [LABEL], "status": "fail" if errors else "complete-pilot-evidence",
                                     "not_an_all_27_or_daily_verdict": True})
    return 1 if errors else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    collector = sub.add_parser("collect-docker")
    collector.add_argument("--image", required=True)
    collector.set_defaults(function=collect)
    check = sub.add_parser("services")
    check.set_defaults(function=services)
    environment_parser = sub.add_parser("bep-environment")
    environment_parser.add_argument("--phase", choices=("preparation", "measured", "all"), required=True)
    environment_parser.set_defaults(function=environment_receipts)
    support = sub.add_parser("require-pidfd")
    support.set_defaults(function=require_pidfd)
    stopper = sub.add_parser("pidfd-stop")
    stopper.add_argument("--pid", type=int, required=True)
    stopper.add_argument("--incarnation", required=True)
    stopper.add_argument("--term-timeout-ms", type=int, default=1000)
    stopper.set_defaults(function=pidfd_stop)
    final = sub.add_parser("finish")
    final.add_argument("--status", type=int, required=True)
    final.add_argument("--interval-status", type=int, required=True)
    final.set_defaults(function=finish)
    for command_parser in (collector, check, environment_parser, support, stopper, final):
        command_parser.add_argument("--out", required=True)
    args = parser.parse_args()
    return args.function(args)


if __name__ == "__main__":
    sys.exit(main())
