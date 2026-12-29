import json
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from tempfile import TemporaryDirectory
from uuid import uuid4

from workflow_conditions import condition_text


WORKFLOW_DIRECTORY = Path(".github/workflows")
PLAN_WORKFLOW = "release-plan-reserve.yaml"
PUBLISHER_WORKFLOWS = ("worker-image.yaml", "release-envoy-listener.yaml", "release-envoy-infra.yaml")
PLAN_VERSION = re.compile(
    r"\$\{\{\s*fromJSON\(fromJSON\(inputs\.builds\)\.plan_and_reserve\.outputs\.plan\)"
    r"\.([a-z_][a-z_0-9]*)\.version\s*\}\}"
)
RELEASE_SCRIPT = "release-create.sh"


def changelog_inventory(registry):
    return {family: entry["changelog"] for family, entry in registry.items() if "changelog" in entry}


def require(condition, detail):
    if not condition:
        raise ValueError(detail)


def notes_downloads(workflows):
    downloads = defaultdict(list)
    for workflow_index, workflow in enumerate(workflows):
        for job_name, job in workflow["jobs"].items():
            for index, step in enumerate(job.get("steps", [])):
                options = step.get("with", {})
                if step.get("uses", "").startswith("actions/download-artifact@") and "name" in options:
                    downloads[options["name"]].append((workflow_index, job_name, index))
    return downloads


def fixture_environment(job, step, versions, version):
    inputs = {
        "version": version,
        "infra_version": version,
        "infra_notes": "true",
        "provider_version": "1.0.0",
    }
    values = {
        **{f"inputs.{name}": value for name, value in inputs.items()},
        "fromJSON(inputs.builds).worker_image.outputs.image": "example.invalid/project/worker",
        "fromJSON(inputs.builds).worker_image.outputs.digest": "sha256:" + "0" * 64,
    }
    env = {}
    for name, value in (job.get("env", {}) | step.get("env", {})).items():
        if not isinstance(value, str):
            continue
        if match := PLAN_VERSION.fullmatch(value):
            env[name] = versions.get(match[1], "")
        elif value.startswith("${{") and value.endswith("}}"):
            expression = value[3:-2].strip()
            if expression in values:
                env[name] = values[expression]
    return env


def replay_publications(job, job_name, downloads, versions, notes):
    # Replay the notes-present release steps in an empty workspace. Only the
    # release boundary and the unrelated npm calls are replaced by local stubs.
    with TemporaryDirectory(prefix="changelog-publish-") as scratch:
        root = Path(scratch).resolve()
        workspace, runner, captures = (root / name for name in ("workspace", "runner", "captures"))
        scripts = workspace / ".github/scripts"
        scripts.mkdir(parents=True)
        runner.mkdir()
        captures.mkdir()
        for name, body in {
            RELEASE_SCRIPT: (
                'capture=$(mktemp -d "$CAPTURES/release.XXXXXXXX")\n'
                'printf "%s" "$1" > "$capture/tag"\n'
                'cp -- "$2" "$capture/notes"\n'
            ),
            "release-publish-npm.sh": ":\n",
            "release-npm-package-exists.sh": "printf 'true\\n'\n",
        }.items():
            script = scripts / name
            script.write_text(f"#!/bin/bash\nset -eu\n{body}")
            script.chmod(0o700)
        for directory in ("assets", "infra-assets"):
            assets = workspace / directory
            assets.mkdir()
            (assets / "fixture.tar.gz").write_bytes(b"fixture\n")
        (workspace / "assets/dispatch-grant.json").write_text("{}\n")
        env = {
            "CAPTURES": str(captures),
            "GITHUB_REPOSITORY": "example/project",
            "GITHUB_SHA": "a" * 40,
            "GITHUB_WORKSPACE": str(workspace),
            "HOME": str(root),
            "PATH": "/usr/bin:/bin",
            "RUNNER_TEMP": str(runner),
        }
        version = versions[next(iter(downloads.values()))] if len(downloads) == 1 else ""
        destinations = {}
        for index, step in enumerate(job["steps"]):
            if index in downloads:
                family = downloads[index]
                path = step["with"].get("path") or "."
                path = path.replace("${{ runner.temp }}", str(runner))
                path = path.replace("${{ github.workspace }}", str(workspace))
                destination = (workspace / path).resolve() / "release-notes.md"
                require(destination.is_relative_to(root), f"release family {family} has a notes download path outside the replay workspace")
                if destination in destinations:
                    other = destinations[destination]
                    raise ValueError(f"release families {other} and {family} share a notes download path")
                destinations[destination] = family
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.write_bytes(notes[family])
            run = step.get("run", "")
            if RELEASE_SCRIPT not in run:
                continue
            defaults = job.get("defaults", {}).get("run", {})
            directory = (workspace / step.get("working-directory", defaults.get("working-directory", "."))).resolve()
            require(directory.is_relative_to(workspace), f"publisher {job_name} runs outside the replay workspace")
            result = subprocess.run(
                ["bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", run],
                cwd=directory, env=env | fixture_environment(job, step, versions, version),
                capture_output=True, timeout=10,
            )
            require(result.returncode == 0, f"publisher {job_name}: {step.get('name', index)} failed in the notes replay")
        return [(call.joinpath("tag").read_text(), call.joinpath("notes").read_bytes()) for call in captures.iterdir()]


def check_notes_publication(workflows, by_job, families):
    versions = {family: f"1.2.{index}" for index, family in enumerate(sorted(families))}
    notes = {family: f"# Release notes\n\nFixture {uuid4()}\n".encode() for family in families}
    for (workflow_index, job_name), downloads in by_job.items():
        calls = replay_publications(workflows[workflow_index]["jobs"][job_name], job_name, downloads, versions, notes)
        for family in downloads.values():
            tag = families[family]["prefix"] + versions[family]
            matched = [body for published, body in calls if published == tag]
            detail = f"release family {family} has a notes download path that does not deliver its notes to {tag}"
            require(len(matched) == 1 and matched[0].count(notes[family]) == 1, detail)
            require(sum(body.count(notes[family]) for _, body in calls) == 1,
                    f"release family {family} has a notes download path that also delivers its notes to another release")


def publisher_artifacts(workflow, inventory, publisher_workflows):
    publisher_workflows = tuple(publisher_workflows)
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

    by_job = defaultdict(dict)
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
        require(isinstance(artifact, str) and len(downloads[artifact]) == 1 and artifact not in artifacts.values(),
                f"{detail} needs a unique notes artifact downloaded by one publisher")
        (workflow_index, job_name, index), = downloads[artifact]
        by_job[workflow_index, job_name][index] = family
        artifacts[family] = artifact
    check_notes_publication(publisher_workflows, by_job, families)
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


if __name__ == "__main__":
    try:
        check_checkout(Path(sys.argv[1]))
    except (AttributeError, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"::error::{WORKFLOW_DIRECTORY / PLAN_WORKFLOW}: {error}")
