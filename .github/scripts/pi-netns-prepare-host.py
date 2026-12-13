#!/usr/bin/env python3
"""Materialize one scratch host executor without starting it or changing version control."""
import argparse
import copy
import json
from pathlib import Path
import subprocess
import sys

sys.dont_write_bytecode = True
import yaml
from pi_netns_protocol import CONTROLS, HOST_PREFIX, HOST_TARGETS, REF, require
from workflow_paths import UniqueKeyLoader

PRODUCT = "811107cbd1ef3981e69eb592aabb8405725cb032"
SCRATCH = "982bf6d09464cee1c346b1710e491d4f31907079"
MATCHED_BASE = "9e78cb990a2efe948a5a6f99921e11fcb0d1f243"
COORDINATES = frozenset((
    "DATABASE_URL", "LEGION_TEST_PG_DSN", "LEGION_E2E_PG_DSN", "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL", "DISPATCH_PG_STAT_DATABASE_URL", "LEGION_TEST_NATS_URL",
    "LEGION_TEST_NATS_MONITOR_URL", "DISPATCH_E2E_FILE_STORE_ENDPOINT", "DISPATCH_E2E_FILE_STORE_BUCKET"))
SERVICE_READERS = ("postgres-service-settings.sh", "pg-connection-ceiling.sh", "postgres-roundtrips.sh")
OUTSIDE_STALL = ("//packages/envoy/scripts:count_filters", "//packages/envoy/scripts:count_filters_typecheck")


def original(root, revision, path):
    return subprocess.run(["git", "show", revision + ":" + path], cwd=root,
                          check=True, capture_output=True).stdout.decode()


def document(raw):
    value = yaml.load(raw, Loader=UniqueKeyLoader)
    if True in value:
        value["on"] = value.pop(True)
    return value


def source_steps(job, source, caller, unit):
    services = job.get("services", {})
    for name in ("postgres", "pg-stat-statements", "nats", "seaweedfs", "file-store"):
        services.pop(name, None)
    if not services:
        job.pop("services", None)
    job.pop("outputs", None)
    environment = job.setdefault("env", {})
    for key in list(environment):
        if key in COORDINATES or key.startswith("CONFIGURED_GROUP"):
            del environment[key]
    environment["CONFIGURED_GROUP"] = caller + "/" + unit
    kept = []
    for step in job["steps"]:
        use = step.get("uses", "")
        run = step.get("run", "")
        if use == "./.github/actions/ci-ok-report" or step.get("id") == "memory-guard-plan":
            continue
        if any(reader in run for reader in SERVICE_READERS) or "job.services." in run:
            continue
        if use == "./.github/actions/bazel-test" and step.get("with", {}).get("unit") != unit:
            continue
        for key in COORDINATES:
            step.get("env", {}).pop(key, None)
        if use == "./.github/actions/go-cpu-report":
            step.get("with", {}).pop("postgres", None)
        if use == "./.github/actions/bazel-test":
            step.get("with", {}).pop("bazel", None)
        if not step.get("env"):
            step.pop("env", None)
        if not step.get("with"):
            step.pop("with", None)
        kept.append(step)
    job["steps"] = kept


def prepare(root, source, *, base_control=False):
    root = Path(root).resolve()
    require(source in HOST_TARGETS, "unapproved-host-source")
    require(not base_control or source in ("sessions-script", "pi-envoy"), "unapproved-base-control")
    revision = MATCHED_BASE if base_control else PRODUCT
    catalog = json.loads(original(root, revision, ".github/ci/configurations.json"))
    candidates = [row for row in catalog["configurations"] if row["name"] == source]
    require(len(candidates) == 1, "missing-source-configuration")
    configuration = candidates[0]
    caller, unit = configuration["pattern_sets"][0]["from"].split("/")
    executor = configuration["executor"]
    workflow_path = executor["workflow"]
    workflow = document(original(root, revision, workflow_path))
    retained = {executor["job"]}
    if source.startswith("dispatch-browser-"):
        retained.add("dashboard")
    require(set(workflow["jobs"]) >= retained, "missing-source-executor")
    workflow["jobs"] = {key: value for key, value in workflow["jobs"].items() if key in retained}
    for key, job in workflow["jobs"].items():
        if key == executor["job"]:
            source_steps(job, source, caller, unit)
        if "needs" in job:
            needs = job["needs"]
            require(all(name in retained for name in ([needs] if isinstance(needs, str) else needs)),
                    "unretained-source-dependency")
    router = document(original(root, SCRATCH, ".github/workflows/ci.yaml"))
    product_router = document(original(root, revision, ".github/workflows/ci.yaml"))
    caller_job = copy.deepcopy(product_router["jobs"][caller])
    condition = caller_job["if"]
    if source == "dispatch-browser-pr-ask-card":
        condition = condition.replace("needs.changes.outputs.pull_request == 'true' || github.event_name == 'schedule'",
                                      "needs.changes.outputs.pull_request == 'true' || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'")
    caller_job["if"] = condition
    changes = router["jobs"]["changes"]
    reference = ("refs/heads/scratch/infra-8856-own-servers-base-" if base_control else HOST_PREFIX) + source
    scope = next(step for step in changes["steps"] if step.get("id") == "scope")
    scope["run"] = scope["run"].replace(REF, reference)
    if base_control:
        configuration["flags"] += CONTROLS
    else:
        guard = changes["if"].removeprefix("${{").removesuffix("}}").strip()
        changes["if"] = "${{ github.event_name == 'workflow_dispatch' && inputs.namespace-prototype && (" + guard + ") }}"
    output = {"daemon-go": "daemon_go_tests"}.get(caller, caller.replace("-", "_"))
    consumed = {output, "bazel_units"}
    if caller == "daemon-go":
        consumed.update(("pull_request", "pull_request_legs"))
    changes["outputs"] = {key: value for key, value in changes["outputs"].items() if key in consumed}
    if not base_control:
        changes["outputs"][output] = "${{ steps.select.outputs." + output + " }}"
    router["jobs"] = {"changes": changes, caller: caller_job}
    catalog["configurations"] = [configuration]
    written = {
        ".github/workflows/ci.yaml": yaml.safe_dump(router, sort_keys=False, width=100000),
        workflow_path: yaml.safe_dump(workflow, sort_keys=False, width=100000),
        ".github/ci/configurations.json": json.dumps(catalog, indent=2) + "\n",
        ".github/ci/pull-request-held-back.json": "{}\n",
    }
    for relative, content in written.items():
        (root / relative).write_text(content)
    return {"source": source, "source_revision": revision, "ref": reference,
            "excluded_labels": list(OUTSIDE_STALL) if source == "envoy-session-stall" else [],
            "base_control": base_control, "paths": sorted(written), "caller": caller,
            "unit": unit, "executor": executor, "labels": list(HOST_TARGETS[source]),
            "dispatch_inputs": {"namespace-prototype": not base_control},
            "runtime_exercised": False, "ownership_proven": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True)
    parser.add_argument("--source", choices=tuple(HOST_TARGETS), required=True)
    parser.add_argument("--base-control", action="store_true")
    args = parser.parse_args()
    print(json.dumps(prepare(args.root, args.source, base_control=args.base_control), indent=2))


if __name__ == "__main__":
    main()
