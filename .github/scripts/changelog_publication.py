import json
import subprocess
import sys
from collections import Counter
from pathlib import Path

from workflow_conditions import condition_text


WORKFLOW_DIRECTORY = Path(".github/workflows")
PLAN_WORKFLOW = "dispatch-grant-backfill.yaml"
PUBLISHER_WORKFLOWS = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")


def changelog_inventory(registry):
    return {family: entry["changelog"] for family, entry in registry.items() if "changelog" in entry}


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def notes_downloads(workflows):
    return Counter(
        step["with"]["name"]
        for workflow in workflows
        for job in workflow["jobs"].values()
        for step in job.get("steps", [])
        if step.get("uses", "").startswith("actions/download-artifact@") and "name" in step.get("with", {})
    )


def publisher_artifacts(workflow, inventory, publisher_workflows):
    families = inventory | {"envoy_infra": {"package": "packages/envoy/infra", "prefix": "envoy-infra-v"}}
    plan = workflow["jobs"]["plan_releases"]
    reserve = workflow["jobs"]["reserve_releases"]
    trigger = workflow.get("on", workflow.get(True, {}))
    exported = {key: field["value"] for key, field in trigger["workflow_call"]["outputs"].items()}
    for stage, outputs, suffix, source in (
        ("plan notes", plan["outputs"], "_notes", "steps.plan.outputs"),
        ("reserve state", reserve["outputs"], "_state", "steps.reserve.outputs"),
        ("reusable workflow state", exported, "_state", "jobs.reserve_releases.outputs"),
    ):
        declared = {key.removesuffix(suffix) for key in outputs if key.endswith(suffix)}
        for family in sorted(families.keys() - declared):
            package = families[family]["package"]
            raise ValueError(f"release family {family} for {package} is missing {stage} family coverage")
        extra = declared - families.keys()
        require(not extra, f"{', '.join(sorted(extra))} has no changelog inventory entry for {stage} family coverage")
        for family in families:
            output = family + suffix
            require(condition_text(outputs[output]) == f"{source}.{output}", f"release family {family} has a disconnected {stage} output")
    require(condition_text(plan["outputs"].get("plan")) == "steps.plan.outputs.plan", "plan job does not export its planned releases")
    require(condition_text(reserve["outputs"].get("plan")) == "steps.reserve.outputs.plan", "reserve job does not export its reserved releases")
    require(condition_text(exported.get("plan")) == "jobs.reserve_releases.outputs.plan", "reusable workflow does not export the reserved releases")

    downloads = notes_downloads(publisher_workflows)
    artifacts = {}
    for family, entry in families.items():
        detail = f"release family {family} for {entry['package']}"
        uploads = [
            step for step in plan["steps"]
            if step.get("uses", "").startswith("actions/upload-artifact@")
            and condition_text(step.get("if")) == f"steps.plan.outputs.{family}_notes == 'true'"
        ]
        require(len(uploads) == 1, f"{detail} needs one notes upload in the plan job")
        [upload] = uploads
        options = upload.get("with", {})
        notes_path = "${{ runner.temp }}/release-notes/" + family + "/release-notes.md"
        require(options.get("path") == notes_path, f"{detail} has the wrong notes path")
        require(options.get("if-no-files-found") == "error", f"{detail} must refuse a missing notes file")
        artifact = options.get("name")
        require(isinstance(artifact, str) and downloads[artifact] == 1 and artifact not in artifacts.values(),
                f"{detail} needs a unique notes artifact downloaded by one publisher")
        artifacts[family] = artifact
    return artifacts


def load_workflow(path):
    result = subprocess.run(["yq", "-o=json", ".", path], check=True, stdout=subprocess.PIPE, text=True)
    return json.loads(result.stdout)


def check_checkout(root):
    workflow_directory = root / WORKFLOW_DIRECTORY
    inventory = changelog_inventory(json.loads((root / ".github/release-version-args.json").read_text()))
    plan = load_workflow(workflow_directory / PLAN_WORKFLOW)
    publishers = [load_workflow(workflow_directory / name) for name in PUBLISHER_WORKFLOWS]
    publisher_artifacts(plan, inventory, publishers)
    publisher = Path(__file__).with_name("release-create.sh")
    for family, entry in inventory.items():
        prefix = entry["prefix"]
        result = subprocess.run(["bash", publisher, "--classify-automatic-tag", prefix + "0.0.0"],
                                capture_output=True, text=True)
        require(result.returncode == 0 and result.stdout == f"{family}\t{prefix}\n",
                f"release family {family} for {entry['package']} has prefix {prefix!r}, "
                "which does not match the publisher's tag prefix for that family")


if __name__ == "__main__":
    try:
        check_checkout(Path(sys.argv[1]))
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: {error}")
