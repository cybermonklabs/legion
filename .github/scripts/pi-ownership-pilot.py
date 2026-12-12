#!/usr/bin/env python3
"""Scratch one-target admission and provenance, not a replacement native selector.

The native planner enumerates first. Only the admitted copy is published or listed.
Frozen capture-2 history fields describe the recipe; pilot-context.json binds the
current source and instrumentation separately. No receipt here proves execution.
"""
import argparse
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import time

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
SOURCE = "fa97284d3b8ba1e49bb800afb7435f6073af7cc4"
PREPARATION_MERGE = "cd3e64d25d3440a33f7dfe43e0e90c16ef7dc50f"
LABEL = "//packages/pi-legion:bun_test"
CAPTURE_SHA256 = "f06285a8275b46f0f7b79cb1d50f8cd65fe1f36a54cefc089ee05403abd0b222"
PLAN = "dispatch://INFRA-8856/artifact/plan-md@v23"
OWNER_PLAN = "dispatch://INFRA-8856/artifact/plan-md@v24"
HEADER_AUTHORITY = "dispatch://INFRA-8856/comment/e251dc10-2baa-4f93-be2b-610f38d5fa26"
INITIAL_CAPTURE = "4c712ebd0612d97c607f25f692b3aa0e05eb5bff"
REQUESTED = {"pi-legion": {"pi-legion": [1]}}
CONTROLS = ["--nocache_test_results", "--noremote_accept_cached",
            "--noremote_upload_local_results", "--remote_download_outputs=all"]


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def capture():
    path = HERE / "own-servers-capture.py"
    if digest(path.read_bytes()) != CAPTURE_SHA256:
        raise ValueError("frozen capture-2 bytes changed")
    spec = importlib.util.spec_from_file_location("pi_pilot_capture", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    module.manifest(module.DEFAULT_EXPECTED)
    return module


def require_pilot(module):
    if module.require_scratch():
        raise ValueError("Pi pilot requires empty as-pull-request-labels, not []")
    inputs = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text()).get("inputs") or {}
    if inputs.get("migration-base") or inputs.get("formal-models-models") or inputs.get("round-trips", "default") != "default":
        raise ValueError("Pi pilot refuses unrelated dispatch overrides")


def admit(args):
    module = capture()
    require_pilot(module)
    original_path = Path(args.unmasked).resolve()
    raw = original_path.read_bytes()
    original = json.loads(raw)
    if (original.get("schema") != 1 or original.get("selection_complete") is not True
            or original.get("placement_error") or original.get("outputs", {}).get("planner_failed") != "false"
            or original.get("event") != "workflow_dispatch" or original.get("profile") != "full"
            or original.get("head") != os.environ["GITHUB_SHA"]
            or original.get("run_id") != os.environ["GITHUB_RUN_ID"]
            or original.get("run_attempt") != os.environ["GITHUB_RUN_ATTEMPT"]):
        raise ValueError("native enumeration is incomplete or belongs to another run")
    plan = copy.deepcopy(original)
    out = Path(args.out).resolve()
    if out.exists():
        raise ValueError("admitted plan already exists")
    out.parent.mkdir(parents=True, exist_ok=True)
    facts, found, seen = {}, [], set()
    for entry in plan["entries"]:
        selected = (entry["caller"], entry["unit"], entry["leg"]) == ("pi-legion", "pi-legion", 1)
        if selected:
            if (entry["workflow"] != ".github/workflows/ci-job-pi-legion.yaml"
                    or entry["job"] != "pi-legion" or entry["deadline_minutes"] != 40
                    or len(entry["groups"]) != 1):
                raise ValueError("Pi source executor changed")
            found.append(entry["entry"])
        entry["selected"] = selected
        for group in entry["groups"]:
            name = group["labels_file"]
            relative = Path(name)
            if relative.is_absolute() or ".." in relative.parts or name in seen:
                raise ValueError("unsafe or repeated native labels file")
            seen.add(name)
            body = (original_path.parent / relative).read_bytes()
            labels = body.decode().splitlines()
            if (digest(body) != group["labels_sha256"] or len(labels) != group["count"]
                    or labels != sorted(set(labels))):
                raise ValueError("native enumeration labels disagree with their digest/count")
            facts[name] = {"sha256": digest(body), "bytes": len(body), "labels": labels}
            if selected and (LABEL not in labels or group["execution"] != "bazel" or group["command"] != "test"):
                raise ValueError("native configured Pi group does not contain the target")
            admitted = (LABEL + "\n").encode() if selected else b""
            group.update(labels_sha256=digest(admitted), count=1 if selected else 0)
            path = out.parent / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as handle:
                handle.write(admitted)
            path.chmod(0o444)
    if len(found) != 1:
        raise ValueError("native enumeration must discover exactly one Pi leg 1")
    outputs = plan["outputs"]
    for key, value in outputs.items():
        if value in ("true", "false"):
            outputs[key] = "false"
    outputs.update(pi_legion="true", planner_failed="false", held_back="{}", pull_request_legs="{}",
                   bazel_units=json.dumps(REQUESTED, separators=(",", ":")))
    plan["requested"] = REQUESTED
    module.write_json(out, plan)
    out.chmod(0o444)
    module.write_json(out.parent / "pilot-admission.json", {
        "schema": 2, "scope": [LABEL], "source_head": SOURCE, "plan": PLAN, "owner_plan": OWNER_PLAN,
        "admitted_plan_sha256": digest(out.read_bytes()), "entry": found[0], "requested": REQUESTED,
        "unmasked_plan_sha256": digest(raw), "unmasked_enumeration": original,
        "unmasked_label_files": facts, "unmasked_outputs": Path(args.outputs).read_text(),
        "frozen_recipe_origin": {"capture_sha256": CAPTURE_SHA256,
                                  "preparation_base": module.PREPARATION_BASE, "plan_sha256": module.PLAN_SHA256},
        "claim": "scratch admission only; not native execution, all-27 or daily proof",
    })
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.writelines(f"{key}={value}\n" for key, value in outputs.items())
    return 0


def bind(args):
    module = capture()
    require_pilot(module)
    out = Path(args.out).resolve()
    words = args.flags[1:] if args.flags[:1] == ["--"] else args.flags
    at = words.index("test")
    startup, flags = words[:at], words[at + 1:]
    if flags[:1] != ["--config=ci"] or (out / "targets.txt").read_text() != LABEL + "\n":
        raise ValueError("hook did not receive the native Pi test invocation")
    identity = json.loads((out / "invocation.json").read_text())
    selection = json.loads((out / "selection.json").read_text())
    if (identity["head"] != os.environ["GITHUB_SHA"] or identity["entry"] != selection["entry"]
            or identity["plan_sha256"] != selection["selection"] or selection["labels"] != [LABEL]
            or identity["run_id"] != os.environ["GITHUB_RUN_ID"]
            or identity["run_attempt"] != os.environ["GITHUB_RUN_ATTEMPT"]):
        raise ValueError("native hook invocation identity disagrees with selection")
    client = Path(os.environ["PI_OWNERSHIP_REAL_BAZEL"])
    with client.open("rb") as binary:
        client_sha256 = hashlib.file_digest(binary, "sha256").hexdigest()
    if client_sha256 != os.environ["BAZELISK_VERIFY_SHA256"]:
        raise ValueError("actual Bazel client differs from setup-bazel's verified bytes")
    proof = out / "ownership"
    proof.mkdir(parents=True, exist_ok=True)
    module.write_json(proof / "native-invocation.json", {
        "schema": 1, "native": identity, "validated_argv": module.argument_records(words),
        "measured_argv": module.argument_records([*words, *CONTROLS]),
        "pilot_controls": CONTROLS, "startup_flags": module.argument_records(startup),
        "bazel_client": {"path": str(client), "sha256": client_sha256,
                         "authority": "actual setup-bazel BAZELISK_HOME/BAZELISK_VERIFY_SHA256"},
        "environment": {name: module.value_record(value) for name, value in sorted(os.environ.items())},
        "boundary": "bazel-shards --bazel executable hook; no reconstructed membership or native command",
    })
    print(shlex.join(startup))
    return 0


def preparation(args):
    module = capture()
    require_pilot(module)
    out = Path(args.out).resolve()
    given = args.flags[1:] if args.flags[:1] == ["--"] else args.flags
    if (out.parent / "targets.txt").read_text() != LABEL + "\n":
        raise ValueError("pilot requires exactly the main Pi label")
    options = module.coverage(ROOT).Checkout(ROOT).expand(given)
    warm = []
    for option in options:
        if option.startswith("--build_event_json_file="):
            option = f"--build_event_json_file={out}/preparation-bep.json"
        elif option.startswith("--execution_log_compact_file="):
            option = f"--execution_log_compact_file={out}/preparation-execution-log.binpb.zst"
        warm.append(option)
    out.mkdir(parents=True, exist_ok=True)
    (out / "prebuild.options.nul").write_bytes(b"".join(os.fsencode(word) + b"\0" for word in warm))
    module.write_json(out / "argv-parity.json", {
        "schema": 1, "labels": [LABEL], "expansion": "bazel/coverage-list.py:Checkout.expand",
        "test_options": module.argument_records(options), "prebuild_options": module.argument_records(warm),
        "startup_flags": module.argument_records(args.startup),
        "diagnostics_only_replacements": [i for i, pair in enumerate(zip(options, warm)) if pair[0] != pair[1]],
        "prebuild_command": "build", "measured_command": "test", "configuration": "ci",
        "configuration_policy": "effective repository test options and ordered native invocation; same environment",
    })
    return 0


def context(args):
    module = capture()
    require_pilot(module)
    out = Path(args.out).resolve()
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    if head != os.environ["GITHUB_SHA"] or head == SOURCE:
        raise ValueError("pilot needs its actual committed instrumented head")
    subprocess.run(["git", "cat-file", "-e", SOURCE + "^{commit}"], cwd=ROOT, check=True)
    patch = subprocess.check_output(["git", "diff", "--binary", "--full-index", SOURCE, head], cwd=ROOT)
    if not patch:
        raise ValueError("source-to-instrumented patch is empty")
    (out / "source-to-instrumented.patch").write_bytes(patch)
    names = subprocess.check_output(["git", "diff", "--name-only", "-z", SOURCE, head], cwd=ROOT).split(b"\0")
    files = [os.fsdecode(name) for name in names if name]
    module.write_json(out / "pilot-context.json", {
        "schema": 2, "created_ns": time.time_ns(), "source_head": SOURCE,
        "preparation_merge": PREPARATION_MERGE, "instrumented_commit": head,
        "instrumented_ref": os.environ["GITHUB_REF"], "plan": PLAN, "owner_plan": OWNER_PLAN,
        "identity": {name: os.environ.get(name) for name in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB", "GITHUB_ACTION")},
        "scratch_patch": {"file": "source-to-instrumented.patch", "sha256": digest(patch), "bytes": len(patch),
                          "recipe": ["git", "diff", "--binary", "--full-index", SOURCE, head]},
        "instrumentation_hashes": {file: digest((ROOT / file).read_bytes()) for file in files},
        "selected_jobs": ["pi-legion"], "requested": REQUESTED, "labels": [LABEL],
        "header_authority": HEADER_AUTHORITY, "initial_capture": INITIAL_CAPTURE,
        "frozen_recipe_origin": {"capture_sha256": CAPTURE_SHA256, "version": module.CAPTURE_VERSION,
                                  "preparation_base": module.PREPARATION_BASE, "plan_sha256": module.PLAN_SHA256},
        "native_invocation": "native-invocation.json", "actual_metadata": "../pre-test/metadata.json",
        "claim": "current source binding only; native ownership, keys, all-27 and daily proofs remain separate",
    })
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    admission = sub.add_parser("admit")
    admission.add_argument("--unmasked", required=True)
    admission.add_argument("--outputs", required=True)
    admission.add_argument("--out", required=True)
    admission.set_defaults(function=admit)
    invocation = sub.add_parser("bind-invocation")
    invocation.add_argument("--out", required=True)
    invocation.add_argument("flags", nargs=argparse.REMAINDER)
    invocation.set_defaults(function=bind)
    warm = sub.add_parser("prepare-argv")
    warm.add_argument("--out", required=True)
    warm.add_argument("--startup", action="append", default=[])
    warm.add_argument("flags", nargs=argparse.REMAINDER)
    warm.set_defaults(function=preparation)
    identity = sub.add_parser("context")
    identity.add_argument("--out", required=True)
    identity.set_defaults(function=context)
    args = parser.parse_args()
    try:
        os.chdir(ROOT)
        return args.function(args)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        print(f"pi-ownership-pilot: {type(error).__name__}; incomplete pilot evidence", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
