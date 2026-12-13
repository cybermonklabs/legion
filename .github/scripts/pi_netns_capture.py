#!/usr/bin/env python3
"""Host-ownership pre-test metadata producer reusing frozen capture2 encoders.

This producer runs only on authorized host-ownership workflow_dispatch refs and
never invokes capture2.metadata or claims baseline capture provenance.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import platform
import shlex
import subprocess
import sys
import time

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from pi_netns_protocol import HOST_PREFIX, HOST_TARGETS, REF, authorized_ref, require  # noqa: E402

PRODUCER_NAME = "infra-8856-host-ownership"
PRODUCER_VERSION = 1
EVIDENCE_SCOPE = "ownership-rehearsal"
FROZEN_CAPTURE_SHA256 = "f06285a8275b46f0f7b79cb1d50f8cd65fe1f36a54cefc089ee05403abd0b222"


def load_frozen_capture():
    path = HERE / "own-servers-capture.py"
    raw = path.read_bytes()
    require(len(raw) > 0, "missing-frozen-capture-library")
    import hashlib
    actual = hashlib.sha256(raw).hexdigest()
    require(actual == FROZEN_CAPTURE_SHA256, "frozen-capture-library-hash-mismatch")
    spec = importlib.util.spec_from_file_location("own_servers_frozen_capture", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module, actual


def write_private_json(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(descriptor, "w") as handle:
        json.dump(value, handle, indent=2, sort_keys=True)
        handle.write("\n")


def require_host_ownership_ref(env):
    reference = env.get("GITHUB_REF", "")
    require(env.get("GITHUB_EVENT_NAME") == "workflow_dispatch" and
            authorized_ref(reference) and reference != REF and
            reference.startswith(HOST_PREFIX) and
            reference.removeprefix(HOST_PREFIX) in HOST_TARGETS,
            "unauthorized-host-capture-ref")
    return reference


def write_metadata(args):
    capture, frozen_sha256 = load_frozen_capture()
    require_host_ownership_ref(os.environ)
    root = Path(args.root).resolve() if args.root else Path.cwd().resolve()
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    os.chmod(out, 0o700)
    reader = capture.coverage(root)
    given = args.flags[1:] if args.flags[:1] == ["--"] else list(args.flags)
    options = reader.Checkout(root).expand(given)
    startup = list(args.startup_flag) if args.startup_flag else shlex.split(os.environ.get("STARTUP_FLAGS", ""))
    aquery_options = [option for option in options
                      if option.startswith(("--test_env=", "--@", "--run_under=", "--test_timeout=", "--test_filter=",
                                            "--test_strategy=", "--spawn_strategy="))]
    option_records = capture.argument_records(options)
    effective = {record["name"]: record for record in option_records["records"] if record["type"] == "test_env"}
    runner = {}
    for name in sorted(set(effective) | {"GITHUB_WORKSPACE", "RUNNER_TEMP", "PATH", "GITHUB_JOB", "GITHUB_ACTION"}):
        carrier = effective.get(name)
        runner[name] = {
            "supplied_by_test_env": carrier is not None,
            "effective": carrier["value"] if carrier else capture.value_record(None),
            "expanded_option_position": carrier["position"] if carrier else None,
            "source": carrier["source"] if carrier else "not-supplied",
            "runner": capture.value_record(os.environ.get(name)),
        }
    expected_path = Path(args.expected).resolve()
    expected_entries = capture.manifest(expected_path)
    event_path = Path(os.environ["GITHUB_EVENT_PATH"])
    event_raw = event_path.read_bytes()
    event = json.loads(event_raw)
    facts = {}
    for name, command in {
        "head": ["rev-parse", "HEAD"], "parents": ["show", "-s", "--format=%H%n%P%n%ct%n%cI%n%D", "HEAD"],
        "symbolic_ref": ["symbolic-ref", "-q", "HEAD"], "shallow": ["rev-parse", "--is-shallow-repository"],
        "refs": ["show-ref", "--head"], "history": ["log", "-n", "200", "--format=%H %P %ct %D", "HEAD"],
        "count": ["rev-list", "--count", "HEAD"], "describe": ["describe", "--always", "--dirty", "--tags"],
        "status": ["status", "--porcelain=v2", "-z", "--untracked-files=all"],
        "diff_index": ["diff-index", "--raw", "HEAD"],
    }.items():
        facts[name] = capture.git_fact(root, *command)
    for name, command in {"index_sha256": ["ls-files", "--stage", "-z"], "diff_sha256": ["diff", "--binary", "HEAD"]}.items():
        done = subprocess.run(["git", *command], cwd=root, capture_output=True)
        facts[name] = {
            "argv": capture.argument_records(["git", *command]), "exit": done.returncode,
            "bytes": len(done.stdout), "sha256": capture.digest(done.stdout),
            "stderr": {"sha256": capture.digest(done.stderr), "bytes": len(done.stderr)},
        }
    files = sorted({
        args.workflow, ".github/ci-images.yaml", ".github/ci-tools.yaml", ".bazelrc",
        ".github/workflows/ci.yaml", ".github/scripts/own-servers-capture.py",
        ".github/scripts/pi_netns_capture.py", ".github/scripts/pi_netns_protocol.py",
        ".github/scripts/pi-netns-prototype.py", ".github/scripts/bun_test_run.py",
        ".github/scripts/bun_test_record.py", "bazel/bun/runner.sh",
        "scripts/e2e/stage1-skeleton.sh", "packages/dispatch/e2e/playwright.config.ts",
    })
    source_sha256 = capture.digest(Path(__file__).resolve().read_bytes())
    receipt = {
        "schema": 2,
        "producer": {
            "name": PRODUCER_NAME,
            "version": PRODUCER_VERSION,
            "source_path": ".github/scripts/pi_netns_capture.py",
            "source_sha256": source_sha256,
            "frozen_library_path": ".github/scripts/own-servers-capture.py",
            "frozen_library_sha256": frozen_sha256,
        },
        "evidence_scope": EVIDENCE_SCOPE,
        "capture_metadata_invoked": False,
        "capture_role": "encoder-library-only",
        "capture": {"version": capture.CAPTURE_VERSION, "sha256": frozen_sha256},
        "preparation_base": os.environ["GITHUB_SHA"],
        "encoder_library_basis": capture.PREPARATION_BASE,
        "captured_before_test_ns": time.time_ns(),
        "command": capture.argument_records(sys.argv),
        "expected_sha256": capture.digest(expected_path.read_bytes()),
        "identity": {name: os.environ.get(name) for name in (
            "GITHUB_SHA", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_RUN_ID",
            "GITHUB_RUN_ATTEMPT", "GITHUB_JOB", "GITHUB_ACTION", "RUNNER_OS", "RUNNER_ARCH")},
        "event_sha256": capture.digest(event_raw),
        "event": {
            key: ({name: {"type": type(value).__name__,
                          **capture.value_record(json.dumps(value, ensure_ascii=True, separators=(",", ":")))}
                   for name, value in (event.get(key) or {}).items()}
                  if key == "inputs" else event.get(key))
            for key in ("ref", "before", "after", "inputs", "merge_group")
        },
        "runtime_id": os.environ.get("LEGION_TEST_RUNTIME_ID"),
        "test_env": runner,
        "aquery_format": "jsonproto structure with ordered hashed argv/environment diagnostics",
        "workflow_hashes": {file: capture.digest((root / file).read_bytes()) for file in files},
        "git": facts,
        "platform": {"system": platform.system(), "machine": platform.machine()},
        "flags": capture.argument_records(given),
        "expanded_options": option_records,
        "runner_environment": {name: capture.value_record(value) for name, value in sorted(os.environ.items())},
        "startup_flags": capture.argument_records(startup),
        "bazel_invocation": (capture.argument_records(
            [args.bazel, *startup, args.bazel_command, "--config=ci", *given]) if args.targets else None),
        "aquery_option_positions": [position for position, option in enumerate(options) if option in aquery_options],
        "aquery_scope": "Configured declaration diagnostics, not a complete execution/key proof",
    }
    write_private_json(out / "metadata.json", receipt)
    if args.targets and not args.skip_aquery:
        labels = Path(args.targets).read_text().split()
        expected = {entry["label"] for entry in expected_entries}
        require(bool(labels) and set(labels) <= expected and len(set(labels)) == len(labels),
                "capture-targets-not-list-subset")
        expression = "set(" + " ".join(labels) + ")"
        command = [args.bazel, *startup, "aquery", "--config=ci", *aquery_options,
                   "--output=jsonproto", 'mnemonic("TestRunner", ' + expression + ')']
        done = subprocess.run(command, cwd=root, capture_output=True)
        write_private_json(out / "aquery.json.command.json", {
            "argv": capture.argument_records(command), "exit": done.returncode,
            "stdout": {"sha256": capture.digest(done.stdout), "bytes": len(done.stdout)},
            "stderr": {"sha256": capture.digest(done.stderr), "bytes": len(done.stderr)},
        })
        if done.returncode == 0:
            write_private_json(out / "aquery.json", capture.safe_aquery(json.loads(done.stdout)))
        return done.returncode
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--expected", default=str(HERE / "own-servers-targets.json"))
    parser.add_argument("--root")
    parser.add_argument("--out", required=True)
    parser.add_argument("--workflow", required=True)
    parser.add_argument("--targets")
    parser.add_argument("--bazel", default="bazel")
    parser.add_argument("--bazel-command", choices=("test", "build"), default="test")
    parser.add_argument("--startup-flag", action="append", default=[])
    parser.add_argument("--skip-aquery", action="store_true")
    parser.add_argument("flags", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    try:
        return write_metadata(args)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"pi_netns_capture: {type(error).__name__}; metadata incomplete", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
