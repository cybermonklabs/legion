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


def go_check(args):
    """Bazel's compiled-action cache is real. A selected comparison must actually finish."""
    expected, target, test, parallel = args
    try:
        if os.environ.get("MODEL_BASELINES"):
            require_env()
    except (ValueError, OSError) as error:
        print(str(error), file=sys.stderr)
        return emit(result("none", "baseline"))
    logdir = Path("bazel-testlogs") / target.removeprefix("//").replace(":", "/")
    xml = logdir / "test.xml"
    log = logdir / "test.log"
    for path in (xml, log):
        path.unlink(missing_ok=True)
    command = ["bazel", "test", "--config=ci", "--test_env=QUINT_HOME", "--test_output=all",
               "--test_arg=-test.run=^" + test + "$", "--test_arg=-test.v=test2json", "--test_arg=-test.count=1"]
    if parallel != "0":
        command += ["--test_arg=-test.parallel=" + parallel]
    command.append(target)
    with tempfile.TemporaryDirectory(prefix="model-go-", dir=os.environ.get("RUNNER_TEMP")) as temporary:
        receipt = Path(temporary) / "process.json"
        code = subprocess.call([sys.executable, str(HERE / "model-process.py"), "--timeout", "600", "--result", str(receipt), "--", *command])
        status = process.load(receipt, {})
        if status.get("reason") != "completed":
            return emit(result("none", status.get("reason", "infrastructure")))
    try:
        document = ET.parse(xml)
        text = log.read_text(errors="replace")
    except (OSError, ET.ParseError):
        return emit(result("none", "build"))
    cases = [case for case in document.iter("testcase") if case.get("name") == test]
    if (len(cases) != 1 or cases[0].find("skipped") is not None
            or re.search(r"model replay unavailable:|start lean model |write to model:|read from model:|model could not parse case |fatal error:|panic:|could not compare:|read Dispatch's records:|the replay cannot start|SQLSTATE|dial tcp|connection (?:refused|reset|closed)|database.*unavailable", text)):
        return emit(result("none", "unavailable_comparison"))
    failed = cases[0].find("failure") is not None or cases[0].find("error") is not None
    frame = re.search(r"(?m)^\x16--- (FAIL|PASS): " + re.escape(test) + r" \(", text)
    package_end = re.search(r"(?m)^\x16(PASS|FAIL)\s*$", text)
    if not frame or not package_end or (frame[1] == "FAIL") != failed or (package_end[1] == "FAIL") != failed:
        return emit(result("none", "incomplete_output"))
    if code not in (0, 3) or (code == 0) == failed:
        return emit(result("none", "build"))
    actual = "violation" if failed else "hold"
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
