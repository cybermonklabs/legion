#!/usr/bin/env python3
"""Scratch two-unit caller mask, preparation argv and actual capture provenance.

The unchanged capture-2 module's base/plan fields describe its recipe origin, not
this pilot. pilot-context.json identifies this pilot separately. No check or CI
result is implied by creating a context or an admission preflight receipt.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import time

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
SOURCE = "5e296b465f8ac82f83b630cda09297891c09283f"
LABEL = "//packages/pi-legion:bun_test"
CAPTURE_SHA256 = "f06285a8275b46f0f7b79cb1d50f8cd65fe1f36a54cefc089ee05403abd0b222"
PLAN = "dispatch://INFRA-8856/artifact/plan-md@v21"
OWNER_PLAN = "dispatch://INFRA-8856/artifact/plan-md@v22"
HEADER_AUTHORITY = "dispatch://INFRA-8856/comment/e251dc10-2baa-4f93-be2b-610f38d5fa26"
INITIAL_CAPTURE = "4c712ebd0612d97c607f25f692b3aa0e05eb5bff"
TEXT_LABELS = (
    "//tools/bazelci/runtimeinputs:runtimeinputs_test",
    "//tools/bazelci/cmd/runtime-inputs:runtime-inputs_test",
    "//tools/bazelci/inputidentity:inputidentity_test",
)
ADMITTED = {"pi-legion/pi-legion.1.txt": [LABEL], "text-checks/text-checks.1.txt": list(TEXT_LABELS)}


def require_text(args):
    require_pilot(capture())
    if Path(args.targets).read_text() != "".join(label + "\n" for label in TEXT_LABELS):
        raise ValueError("text leg requires exactly the three complete runtime targets in fixed order")
    return 0


def capture():
    import hashlib
    path = HERE / "own-servers-capture.py"
    if hashlib.sha256(path.read_bytes()).hexdigest() != CAPTURE_SHA256:
        raise ValueError("frozen capture-2 bytes changed")
    spec = importlib.util.spec_from_file_location("pi_pilot_capture", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def require_pilot(module):
    if module.require_scratch():
        raise ValueError("Pi pilot requires empty as-pull-request-labels, not []")
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    inputs = event.get("inputs") or {}
    if inputs.get("migration-base") or inputs.get("formal-models-models") or inputs.get("round-trips", "default") != "default":
        raise ValueError("Pi pilot refuses unrelated dispatch overrides")


def admit(args):
    module = capture()
    require_pilot(module)
    reached = Path(os.environ["RUNNER_TEMP"]) / "bazel-reached"
    reached.mkdir(parents=True, exist_ok=True)
    # Shared admission discovers and creates EVERY unit/leg before this output mask.
    destination = os.environ["GITHUB_OUTPUT"]
    origin = reached / "capture-2-unmasked.outputs"
    with origin.open("x"):
        pass
    try:
        os.environ["GITHUB_OUTPUT"] = str(origin)
        module.admit(argparse.Namespace(expected=str(module.DEFAULT_EXPECTED)))
    finally:
        os.environ["GITHUB_OUTPUT"] = destination
    if not all((reached / name).is_file() for name in ADMITTED):
        raise ValueError("shared admission did not discover both existing leg-1 files")
    files = sorted(reached.rglob("*.txt"))
    for path in files:
        path.write_text("".join(label + "\n" for label in ADMITTED.get(str(path.relative_to(reached)), [])))
    import yaml
    workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yaml").read_text())
    values = {name: "false" for name in workflow["jobs"]["changes"]["outputs"]}
    values.update(jobs='["pi-legion","text-checks"]',
                  bazel_units='{"pi-legion":{"pi-legion":[1]},"text-checks":{"text-checks":[1]}}',
                  pi_legion="true", text_checks="true", pull_request="", dispatch_browser_pr="false",
                  selector_failed="false", ref_is_main="false", base="")
    with open(destination, "a") as output:
        output.writelines(f"{name}={value}\n" for name, value in values.items())
    module.write_json(reached / "pilot-admission.json", {
        "schema": 1, "scope": "Pi native pilot plus three full runtime targets; not all-27 or daily proof",
        "preflight_only": os.environ.get("PI_OWNERSHIP_PREFLIGHT_ONLY") == "true",
        "identity": {name: os.environ.get(name) for name in (
            "GITHUB_EVENT_NAME", "GITHUB_REF", "GITHUB_SHA", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT")},
        "source_head": SOURCE, "plan": PLAN, "owner_plan": OWNER_PLAN,
        "header_authority": HEADER_AUTHORITY, "initial_capture": INITIAL_CAPTURE,
        "jobs": ["pi-legion", "text-checks"],
        "bazel_units": {"pi-legion": {"pi-legion": [1]}, "text-checks": {"text-checks": [1]}},
        "labels": [LABEL, *TEXT_LABELS], "outputs": values,
        "reached_files": {str(path.relative_to(reached)): {
            "bytes": path.stat().st_size, "sha256": module.digest(path.read_bytes())} for path in files},
        "frozen_recipe_origin": {"capture_sha256": CAPTURE_SHA256,
            "preparation_base": module.PREPARATION_BASE, "plan_sha256": module.PLAN_SHA256,
            "unmasked_receipt": "scratch-admission.json", "unmasked_outputs": origin.name},
    })
    return 0


def preflight(args):
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=False)
    event = out / "preflight-only-event.json"
    event.write_text(json.dumps({"ref": "scratch/infra-8856-baseline-pi-ownership-preflight-only",
                                "inputs": {"every-job": "false", "as-pull-request-labels": ""}}) + "\n")
    os.environ.update(PI_OWNERSHIP_PREFLIGHT_ONLY="true", RUNNER_TEMP=str(out),
                      GITHUB_OUTPUT=str(out / "preflight-only.outputs"), GITHUB_EVENT_PATH=str(event),
                      GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_SHA="preflight-only-not-a-CI-commit",
                      GITHUB_REF="refs/heads/scratch/infra-8856-baseline-pi-ownership-preflight-only",
                      GITHUB_RUN_ID="preflight-only", GITHUB_RUN_ATTEMPT="preflight-only")
    admit(args)
    receipt = json.loads((out / "bazel-reached/pilot-admission.json").read_text())
    nonempty = [name for name, fact in receipt["reached_files"].items() if fact["bytes"]]
    if nonempty != sorted(ADMITTED):
        raise ValueError("preflight mask contains another nonempty reached file")
    print(json.dumps({"preflight_only": True, "outputs": receipt["outputs"],
                      "nonempty_files": nonempty, "receipt": str(out / "bazel-reached/pilot-admission.json")}, indent=2))
    return 0


def preparation(args):
    module = capture()
    require_pilot(module)
    out = Path(args.out).resolve()
    given = args.flags[1:] if args.flags[:1] == ["--"] else args.flags
    targets = out.parent / "targets.txt"
    if targets.read_text() != LABEL + "\n":
        raise ValueError("pilot requires exactly the main Pi label")
    options = module.coverage(ROOT).Checkout(ROOT).expand(given)
    # Keep every effective test option. Only diagnostic destinations change for preparation.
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
        "configuration_policy": "repository test options, then original caller flags and action extras; same environment",
    })
    return 0


def context(args):
    module = capture()
    require_pilot(module)
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    if head != os.environ["GITHUB_SHA"] or head == SOURCE:
        raise ValueError("pilot needs its actual committed instrumented head")
    subprocess.run(["git", "cat-file", "-e", SOURCE + "^{commit}"], cwd=ROOT, check=True,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    patch = subprocess.check_output(["git", "diff", "--binary", "--full-index", SOURCE, head], cwd=ROOT)
    if not patch:
        raise ValueError("source-to-instrumented patch is empty")
    (out / "source-to-instrumented.patch").write_bytes(patch)
    names = subprocess.check_output(["git", "diff", "--name-only", "-z", SOURCE, head], cwd=ROOT).split(b"\0")
    files = [os.fsdecode(name) for name in names if name]
    module.write_json(out / "pilot-context.json", {
        "schema": 1, "created_ns": time.time_ns(), "source_head": SOURCE,
        "instrumented_commit": head, "instrumented_ref": os.environ["GITHUB_REF"], "plan": PLAN,
        "scratch_patch": {"file": "source-to-instrumented.patch", "sha256": module.digest(patch), "bytes": len(patch),
                          "recipe": ["git", "diff", "--binary", "--full-index", SOURCE, head]},
        "instrumentation_hashes": {file: module.digest((ROOT / file).read_bytes()) for file in files},
        "selected_jobs": ["pi-legion", "text-checks"], "admitted": ADMITTED,
        "owner_plan": OWNER_PLAN, "header_authority": HEADER_AUTHORITY, "initial_capture": INITIAL_CAPTURE,
        "frozen_recipe_origin": {"capture_sha256": CAPTURE_SHA256, "version": module.CAPTURE_VERSION,
                                  "preparation_base": module.PREPARATION_BASE, "plan_sha256": module.PLAN_SHA256},
        "actual_metadata": "../pre-test/metadata.json",
        "claim": "preparation context only; native execution and ownership are separate receipts",
    })
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True)
    sub.add_parser("admit").set_defaults(function=admit)
    text = sub.add_parser("require-text")
    text.add_argument("--targets", required=True)
    text.set_defaults(function=require_text)
    fixture = sub.add_parser("admission-preflight")
    fixture.add_argument("--out", required=True)
    fixture.set_defaults(function=preflight)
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
