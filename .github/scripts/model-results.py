#!/usr/bin/env python3
"""Typed results for native model steps. No manifest, selection or checker schedule lives here."""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.parse
import xml.etree.ElementTree as ET

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("model_process", HERE / "model-process.py")
process = importlib.util.module_from_spec(spec)
spec.loader.exec_module(process)


def identity():
    return {key: os.environ.get(key, "") for key in ("MODEL_RUN", "MODEL_COMMIT", "MODEL_ROW")}


def result(verdict, kind, observation=""):
    return dict(identity(), verdict=verdict, result_kind=kind, observation=observation)


def emit(value):
    if os.environ.get("MODEL_RESULT"):
        process.atomic(os.environ["MODEL_RESULT"], value)
    if os.environ.get("GITHUB_OUTPUT"):
        with open(os.environ["GITHUB_OUTPUT"], "a") as stream:
            for key in ("verdict", "result_kind", "observation"):
                stream.write(key + "=" + value.get(key, "") + "\n")
    print("model-results: " + json.dumps(value))
    return 0 if value["verdict"] == "pass" else 1


def require(paths):
    if not paths:
        raise ValueError("no unpatched baseline or component result was supplied")
    for path in paths:
        value = process.load(os.path.expandvars(path))
        if value is None or any(value.get(k) != v for k, v in identity().items()):
            raise ValueError("missing or different-run baseline: " + path)
        if value.get("verdict") != "pass":
            raise ValueError("unpatched baseline or component did not pass: " + path)


def require_env():
    paths = json.loads(os.environ.get("MODEL_BASELINES", "[]"))
    require(paths)


def aggregate(paths):
    try:
        require(paths)
        return emit(result("pass", "aggregate"))
    except (ValueError, OSError) as error:
        print("model-results: " + str(error), file=sys.stderr)
        return emit(result("none", "baseline"))


def server_command(heap, command):
    """Own the exact server process, its working directory and every descendant."""
    launcher = Path(os.environ["QUINT_HOME"]) / ("apalache-dist-" + os.environ["APALACHE_VERSION"]) / "apalache/bin/apalache-mc"
    with socket.socket() as reservation:
        reservation.bind(("127.0.0.1", 0))
        port = reservation.getsockname()[1]
    work = Path(os.environ.get("MODEL_APALACHE_WORK") or tempfile.mkdtemp(prefix="model-apalache-", dir=os.environ.get("RUNNER_TEMP")))
    work.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, JVM_ARGS="-Xmx" + heap)
    with (work / "server.log").open("wb") as log:
        server = subprocess.Popen([str(launcher), "server", "--port=" + str(port)], cwd=work, env=env, stdout=log, stderr=log)
        try:
            while True:
                if server.poll() is not None:
                    raise ValueError("owned Apalache server exited before accepting a connection")
                try:
                    with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                        break
                except OSError:
                    time.sleep(0.05)
            print("model-results: owned Apalache pid=" + str(server.pid) + " heap=" + heap + " port=" + str(port), file=sys.stderr)
            return subprocess.call(command + ["--server-endpoint=localhost:" + str(port)])
        finally:
            server.terminate()
            try:
                server.wait(timeout=0.2)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait()
            print("model-results: owned Apalache pid=" + str(server.pid) + " stopped", file=sys.stderr)


def decode_apalache(value, code, prop, steps):
    if value.get("stage") != "verifying" or value.get("invariants") != [prop]:
        return "none", "incomplete_output", False
    if value.get("status") == "ok" and code == 0:
        return "hold", "bounded", False
    trace = value.get("trace", [])
    if (value.get("status") == "violation" and value.get("message") == "found a counterexample"
            and code != 0 and isinstance(trace, list) and 0 < len(trace) <= steps + 1):
        return "violation", "property", True
    return "none", "deadlock" if value.get("message") == "reached a deadlock" else "incomplete_output", False


def verify(args):
    file, main, init, step, prop, steps, heap, timeout, expected, allow = args
    with tempfile.TemporaryDirectory(prefix="model-verify-", dir=os.environ.get("RUNNER_TEMP")) as temporary:
        work = Path(temporary)
        config = work / "apalache.json"
        config.write_text('{"checker":{"no-deadlock":true}}\n')
        raw = work / "result.json"
        receipt = work / "process.json"
        command = [os.environ.get("QUINT", "quint"), "verify", "--backend=apalache", "--main", main,
                   "--init", init, "--step", step, "--max-steps", steps, "--apalache-config", str(config),
                   "--apalache-version", os.environ["APALACHE_VERSION"], "--out", str(raw), str(Path(file).resolve()), "--invariant=" + prop]
        env = dict(os.environ, MODEL_APALACHE_WORK=str(work / "backend"))
        invocation = [sys.executable, str(HERE / "model-process.py"), "--timeout", timeout, "--result", str(receipt),
                      "--save", str(raw), "--", sys.executable, str(__file__), "server", heap, *command]
        code = subprocess.call(invocation, env=env)
        receipt_value = process.load(receipt, {})
        if receipt_value.get("reason") != "completed":
            value = result("none", receipt_value.get("reason", "infrastructure"))
        else:
            actual, kind, violated = decode_apalache(process.load(raw, {}), code, prop, int(steps))
            if actual == "none":
                value = result("none", kind)
            else:
                value = result("pass" if actual == expected or allow else "fail", kind,
                               ("observed" if violated else "not_observed") if allow else "")
        # Preserve the bounded backend's profile/work directory outside the invocation scratch.
        if os.environ.get("MODEL_ARTIFACTS"):
            import shutil
            target = Path(os.environ["MODEL_ARTIFACTS"]) / os.environ.get("MODEL_STEP_ID", "verify")
            target.mkdir(parents=True, exist_ok=True)
            if (work / "backend").exists():
                shutil.copytree(work / "backend", target / "backend", dirs_exist_ok=True)
            if raw.exists():
                shutil.copyfile(raw, target / "result.json")
        process.atomic(os.environ["MODEL_VERIFY_RESULT"], value)
        return 0 if value["verdict"] == "pass" else 1


def bep_outputs(path, target):
    """The BEP status, test.xml and test.log of the one test attempt of target in a complete BEP file.

    The paths come from this invocation's own testResult event, never from bazel-testlogs, which
    .bazelrc's --symlink_prefix=/ leaves out of the workspace. None where no test of target ran.
    """
    events = [json.loads(line) for line in Path(path).read_text().splitlines() if line.strip()]
    if not events or not all(isinstance(event, dict) for event in events) or events[-1].get("lastMessage") is not True:
        raise ValueError("the Build Event Protocol file is not complete to its last message")
    attempts = []
    for event in events:
        test = (event.get("id") or {}).get("testResult")
        if test is None:
            continue
        label = test.get("label", "")
        if label[label.find("//"):] != target:
            raise LookupError("the invocation reported a test of another target: " + label)
        # An announced attempt that never ran (an `aborted` event, after a build failure) ran no test.
        if "testResult" in event:
            attempts.append(event["testResult"])
    if not attempts:
        return None
    if len(attempts) != 1:
        raise ValueError("expected one test attempt of " + target + ", the invocation reported " + str(len(attempts)))
    attempt = attempts[0]
    if attempt.get("cachedLocally") or attempt.get("executionInfo", {}).get("cachedRemotely"):
        raise ValueError("the invocation reused a cached test result of " + target)
    outputs = {output.get("name"): output.get("uri", "") for output in attempt.get("testActionOutput", [])}
    paths = []
    for name in ("test.xml", "test.log"):
        uri = urllib.parse.urlsplit(outputs.get(name, ""))
        if uri.scheme != "file" or not uri.path:
            raise ValueError("the test attempt of " + target + " names no local " + name)
        paths.append(Path(urllib.parse.unquote(uri.path)))
    return attempt.get("status", ""), paths[0], paths[1]


# The line prefix modelreplay.Replay writes for each disagreement a failing comparison names
# (packages/envoy/modelreplay/itf.go, DisagreementPrefix).
DISAGREEMENT = "model disagreement: "


def intended(records, wanted):
    """Whether one disagreement has every wanted fact. Only reach can list comma-separated values."""
    return any(all(record.get(name) == value or
                   (name == "reach" and isinstance(record.get(name), str) and value in record[name].split(","))
                   for name, value in wanted.items()) for record in records)


def go_check(args):
    """Bazel's compiled-action cache is real. A selected comparison must actually finish.

    A planted code fault (expected `violation`) names the disagreement it must cause as name=value words, and only a
    complete failure of the test with a disagreement record of every one of those facts detects it.
    """
    expected, target, test, parallel, *words = args
    wanted = {}
    for word in words:
        name, equals, value = word.partition("=")
        if not name or not equals or not value:
            raise ValueError("an intended disagreement is name=value words, not " + repr(word))
        wanted[name] = value
    if expected == "violation" and not wanted:
        raise ValueError("a Go code fault names no intended disagreement, so any failure of the test would detect it")
    try:
        if os.environ.get("MODEL_BASELINES"):
            require_env()
    except (ValueError, OSError) as error:
        print(str(error), file=sys.stderr)
        return emit(result("none", "baseline"))
    command = ["bazel", "test", "--config=ci", "--test_env=QUINT_HOME", "--test_output=all",
               "--test_arg=-test.run=^" + test + "$", "--test_arg=-test.v=test2json", "--test_arg=-test.count=1"]
    if parallel != "0":
        command += ["--test_arg=-test.parallel=" + parallel]
    # The leg's executor owns one trace directory, so its baseline and faults decode one trace set.
    traces = os.environ.get("LEGION_TEST_MODEL_TRACE_CACHE", "")
    if traces:
        if not os.path.isabs(traces):
            print("model-results: LEGION_TEST_MODEL_TRACE_CACHE is not an absolute path: " + traces, file=sys.stderr)
            return emit(result("none", "infrastructure"))
        Path(traces).mkdir(parents=True, exist_ok=True)
        command += ["--test_env=LEGION_TEST_MODEL_TRACE_CACHE=" + traces, "--sandbox_writable_path=" + traces]
    with tempfile.TemporaryDirectory(prefix="model-go-", dir=os.environ.get("RUNNER_TEMP")) as temporary:
        receipt = Path(temporary) / "process.json"
        bep = Path(temporary) / "bep.json"
        command += ["--build_event_json_file=" + str(bep), target]
        code = subprocess.call([sys.executable, str(HERE / "model-process.py"), "--timeout", "600", "--result", str(receipt), "--", *command])
        status = process.load(receipt, {})
        if status.get("reason") != "completed":
            return emit(result("none", status.get("reason", "infrastructure")))
        try:
            outputs = bep_outputs(bep, target)
        except LookupError as error:
            print("model-results: " + str(error), file=sys.stderr)
            return emit(result("none", "wrong_target"))
        except (OSError, ValueError) as error:
            print("model-results: " + str(error), file=sys.stderr)
            return emit(result("none", "incomplete_output"))
        if outputs is None:
            print("model-results: bazel exited " + str(code) + " and ran no test of " + target, file=sys.stderr)
            return emit(result("none", "build"))
        state, xml, log = outputs
        if state not in ("PASSED", "FAILED"):
            print("model-results: the test attempt of " + target + " ended " + (state or "with no status"), file=sys.stderr)
            return emit(result("none", "timeout" if state == "TIMEOUT" else "incomplete_output"))
        try:
            document = ET.parse(xml)
            text = log.read_text(errors="replace")
        except (OSError, ET.ParseError) as error:
            print("model-results: " + str(error), file=sys.stderr)
            return emit(result("none", "incomplete_output"))
    cases = [case for case in document.iter("testcase") if case.get("name") == test]
    records = []
    for line in text.splitlines():
        _, found, record = line.partition(DISAGREEMENT)
        if found:
            try:
                value = json.loads(record)
            except json.JSONDecodeError:
                continue
            if (isinstance(value, dict) and all(isinstance(value.get(name), str) and value[name]
                                               for name in ("test", "state", "action", "kind"))
                    and value["state"].isdigit() and (value["test"] == test or value["test"].startswith(test + "/"))):
                records.append(value)
    observed = expected == "violation" and intended(records, wanted)
    # Stopping at the intended disagreement can leave the replay's final coverage counts short.
    # Only those count.require messages are exempt. An unavailable trace or comparison still refuses.
    unavailable = (r"model replay unavailable:|start lean model |write to model:|read from model:|model could not parse case "
                   r"|fatal error:|panic:|read Dispatch's records:|the replay cannot start|SQLSTATE|dial tcp"
                   r"|connection (?:refused|reset|closed)|database.*unavailable|could not compare:")
    if observed:
        unavailable += r"(?! the replay (?:compared|drove|agreed on) no )"
    if len(cases) != 1 or cases[0].find("skipped") is not None or re.search(unavailable, text):
        return emit(result("none", "unavailable_comparison"))
    failed = cases[0].find("failure") is not None or cases[0].find("error") is not None
    frame = re.search(r"(?m)^\x16--- (FAIL|PASS): " + re.escape(test) + r" \(", text)
    package_end = re.search(r"(?m)^\x16(PASS|FAIL)\s*$", text)
    if (not frame or not package_end or (frame[1] == "FAIL") != failed or (package_end[1] == "FAIL") != failed
            or (state == "FAILED") != failed):
        return emit(result("none", "incomplete_output"))
    if code not in (0, 3) or (code == 0) == failed:
        return emit(result("none", "build"))
    actual = "violation" if failed else "hold"
    if actual == "violation" and expected == "violation" and not observed:
        print("model-results: the comparison failed without the intended disagreement " + json.dumps(wanted, sort_keys=True)
              + "; it named " + (json.dumps(records, sort_keys=True) if records else "none"), file=sys.stderr)
        return emit(result("fail", "unintended_failure"))
    return emit(result("pass" if actual == expected else "fail", "comparison"))


def compile_key(args):
    source, main, init, step, invariant, *semantics = args
    digest = hashlib.sha256()
    # A module may import another file in its directory. Every sibling is an input,
    # including an untracked module in an interactive check.
    for path in sorted(Path(source).resolve().parent.rglob("*.qnt")):
        digest.update(str(path.relative_to(Path(source).resolve().parent)).encode() + b"\0" + path.read_bytes())
    digest.update(json.dumps([main, init, step, invariant, os.environ.get("APALACHE_VERSION"),
                             os.environ.get("QUINT_VERSION"), os.environ.get("MODEL_COMMIT"), *semantics]).encode())
    print(digest.hexdigest())


def patched(args):
    patch, separator, *command = args
    if separator != "--" or not command:
        raise ValueError("patched takes PATCH -- COMMAND")
    try:
        require_env()
    except (ValueError, OSError) as error:
        print(str(error), file=sys.stderr)
        return emit(result("none", "baseline"))
    if os.environ.get("MODEL_PATCH_APPLIED") == patch:
        subprocess.run(["git", "apply", "-R", "--check", patch], check=True)
        return subprocess.call(command)
    subprocess.run(["git", "apply", "--check", patch], check=True)
    subprocess.run(["git", "apply", patch], check=True)
    try:
        return subprocess.call(command)
    finally:
        subprocess.run(["git", "apply", "-R", patch], check=True)


def main():
    mode, *args = sys.argv[1:]
    if mode == "record":
        path, verdict, kind, observation, seed = args
        value = result(verdict, kind, observation)
        if seed:
            value["seed"] = seed
        process.atomic(path, value)
        return 0
    if mode == "require-env":
        require_env()
        return 0
    if mode == "aggregate":
        return aggregate(args)
    if mode == "verify":
        return verify(args)
    if mode == "server":
        return server_command(args[0], args[1:])
    if mode == "go":
        return go_check(args)
    if mode == "compile-key":
        return compile_key(args)
    if mode == "seed":
        store = os.environ.get("MODEL_CHECKPOINT_DIR")
        step = os.environ.get("MODEL_STEP_ID", "")
        path = Path(store) / "seeds" / (step + ".json") if store else None
        value = process.load(path) if path else None
        if value is None:
            value = "0x" + os.urandom(8).hex()
            if path:
                process.atomic(path, value)
        print(value)
        return 0
    if mode == "patched":
        return patched(args)
    raise ValueError("unknown mode: " + mode)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ValueError, KeyError, OSError, json.JSONDecodeError, subprocess.CalledProcessError) as error:
        print("model-results: " + str(error), file=sys.stderr)
        if len(sys.argv) > 1 and sys.argv[1] != "server":
            emit(result("none", "infrastructure"))
        sys.exit(1)
