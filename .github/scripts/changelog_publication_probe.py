import hashlib
import json
import os
import shutil
import subprocess
import tempfile
from pathlib import Path


PLAN_RENDERER = r'''#!/bin/bash
set -euo pipefail
prefix=$1
package=$2
file=$3
printf '%s\t%s\t%s\n' "$prefix" "$package" "$file" >> "$RENDERED"
printf 'Notes for %s\n\nFixture: %s\n' "$prefix" "$package" > "$file"
printf 'skip=false\nsuperseded=false\nversion=1.2.3\nprevious=1.2.2\ntag=%s1.2.3\nnotes=true\nresolved_version=1.2.3\n' "$prefix"
'''
RESERVATION_RECORDER = r'''#!/bin/bash
set -euo pipefail
[ "$#" -eq 2 ] && [ "$1" = --reserve ] || exit 1
printf '%s\t%s\n' "$1" "$2" >> "$RESERVATIONS"
echo state=reserved
'''
GO_RESPONDER = r'''#!/bin/bash
set -euo pipefail
[ "$1" = -C ] && [ "$2" = packages/envoy/infra ] || exit 1
shift 2
case "$*" in
  'list -deps -f {{with .Module}}{{if .Main}}{{$.Dir}}{{end}}{{end}} ./cmd/...')
    [ "$#" -eq 5 ] && [ "$CGO_ENABLED" = 0 ] && [ -n "$GOOS" ] && [ -n "$GOARCH" ] || exit 1
    printf '%s/packages/envoy/infra/cmd/fixture\n' "$GITHUB_WORKSPACE" ;;
  'list -m -f {{.GoMod}}')
    [ "$#" -eq 4 ] || exit 1
    printf '%s/packages/envoy/infra/go.mod\n' "$GITHUB_WORKSPACE" ;;
  'env GOWORK')
    [ "$#" -eq 2 ] || exit 1
    printf '%s/go.work\n' "$GITHUB_WORKSPACE" ;;
  *) exit 1 ;;
esac
'''


def executable(path, content):
    path.write_text(content, encoding="utf-8")
    path.chmod(0o700)


def outputs(path):
    pairs = [line.split("=", 1) for line in path.read_text().splitlines()]
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("release planning fixture received a duplicate step output")
    return result


def run_helpers(root, inventory, require):
    with tempfile.TemporaryDirectory(prefix="release-publication-") as directory:
        work = Path(directory)
        fixture = work / "checkout"
        github = fixture / ".github"
        scripts = github / "scripts"
        scripts.mkdir(parents=True)
        bin_dir = work / "bin"
        bin_dir.mkdir()
        temporary = work / "runner"
        temporary.mkdir()
        for name in ("release-version-args.json", "go-release-targets.json", "envoy-infra-targets.json"):
            shutil.copyfile(root / ".github" / name, github / name)
        for name in ("release-plan-publications.sh", "release-reserve-plan.sh", "release-plan-envoy-infra.sh",
                     "release-push.sh", "changelog-families.jq", "release-version-args.jq"):
            shutil.copy(root / ".github/scripts" / name, scripts / name)
        module = fixture / "packages/envoy/infra"
        module.mkdir(parents=True)
        (module / "go.mod").touch()
        (fixture / "go.work").touch()
        executable(scripts / "release-plan.sh", PLAN_RENDERER)
        executable(scripts / "release-create.sh", RESERVATION_RECORDER)
        executable(bin_dir / "go", GO_RESPONDER)
        render_trace = work / "rendered"
        reserve_trace = work / "reserved"
        render_trace.touch()
        reserve_trace.touch()
        plan_file = work / "plan-output"
        reserved_file = work / "reserve-output"
        env = {
            "PATH": str(bin_dir) + os.pathsep + os.environ["PATH"],
            "GITHUB_WORKSPACE": str(fixture), "RUNNER_TEMP": str(temporary),
            "GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_REPOSITORY": "example/project",
            "GITHUB_WORKFLOW_REF": "example/project/.github/workflows/release.yaml@refs/heads/main",
            "GITHUB_OUTPUT": str(plan_file), "GITHUB_STEP_SUMMARY": str(work / "summary"),
            "RENDERED": str(render_trace), "RESERVATIONS": str(reserve_trace),
            "CONTRACT_ORDER": "v1:20260101000000,20260202000000",
        }
        subprocess.run([scripts / "release-plan-publications.sh"], cwd=fixture, env=env, check=True, capture_output=True, timeout=60)
        plan_outputs = outputs(plan_file)
        plan = json.loads(plan_outputs["plan"])
        rendered = render_trace.read_text().splitlines()
        for family in inventory:
            require(family in plan.get("families", []) and family in plan,
                    f"release family {family} is missing from the rendered publication plan")
        require(plan.get("families") == list(inventory) and
                set(plan) == {"families", "legion_targets", "infra_targets", "contract_order", *inventory},
                "the rendered publication plan has a duplicate, unordered or unknown release family")
        targets = json.loads((github / "go-release-targets.json").read_text())["legion"]
        require(plan["legion_targets"] == targets, "the publication plan has different Legion targets")
        infra_targets = json.loads((github / "envoy-infra-targets.json").read_text())["envoy-infra"]
        require(plan["infra_targets"] == infra_targets, "the publication plan has different envoy-infra targets")
        require(plan["contract_order"] == env["CONTRACT_ORDER"], "the publication plan has a different contract order")
        for family, entry in inventory.items():
            prefix, package = entry["prefix"], entry["package"]
            tag = prefix + "1.2.3"
            note = temporary / "release-notes" / family / "release-notes.md"
            require(rendered.count(f"{prefix}\t{package}\t{note}") == 1,
                    f"release family {family} needs one render from the inventory")
            data = f"Notes for {prefix}\n\nFixture: {package}\n".encode()
            require(note.read_bytes() == data, f"release family {family} did not stage the rendered notes file")
            expected = {
                "family": family, "tag_prefix": prefix, "tag": tag, "version": "1.2.3",
                "notes": "true", "skip": "false", "superseded": "false", "notes_artifact": entry["notes_artifact"],
                "notes_sha256": hashlib.sha256(data).hexdigest(),
            }
            require({key: plan[family].get(key) for key in expected} == expected and plan_outputs.get(f"{family}_notes") == "true",
                    f"release family {family} did not export its rendered notes and tag")
        require(len(rendered) == len(inventory), "the publication plan rendered an unexpected family")
        env.update(PLAN=plan_outputs["plan"], GITHUB_OUTPUT=str(reserved_file))
        subprocess.run([scripts / "release-reserve-plan.sh"], cwd=fixture, env=env, check=True, capture_output=True, timeout=60)
        reserved_outputs = outputs(reserved_file)
        reserved = json.loads(reserved_outputs["plan"])
        calls = reserve_trace.read_text().splitlines()
        expected_calls = []
        for family, entry in inventory.items():
            call = "--reserve\t" + entry["prefix"] + "1.2.3"
            expected_calls.append(call)
            require(calls.count(call) == 1, f"release family {family} needs one reservation from the plan")
            require(reserved_outputs.get(f"{family}_state") == "reserved" and
                    reserved.get(family) == {**plan[family], "state": "reserved"},
                    f"release family {family} lost its plan or state after reservation")
        require(calls == expected_calls, "the planner reserved an unexpected or out of order release tag")
        expected_plan = {**plan, **{family: {**plan[family], "state": "reserved"} for family in inventory},
                         "legion_embed_ready": True, "worker_any_reserved": True}
        require(reserved == expected_plan and reserved_outputs.get("worker_any_reserved") == "true",
                "the reservation step lost the publication plan or readiness outputs")
