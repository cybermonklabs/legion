#!/usr/bin/env bash
# Exercise the dispatch, context and digest handoff without Docker or a registry.
set -euo pipefail
PYTHONDONTWRITEBYTECODE=1 python3 - "$(dirname "${BASH_SOURCE[0]}")" <<'PY'
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

import yaml

scripts = pathlib.Path(sys.argv[1]).resolve()
sys.path.insert(0, str(scripts))
from workflow_expressions import Evaluator, interpolate, runs

workflow = yaml.safe_load((scripts.parent / "workflows/worker-image.yaml").read_text())
jobs = workflow["jobs"]
assert "pod_wish" in jobs, "Worker Image has no replay image job"
replay = jobs["pod_wish"]
assert replay["runs-on"] == "ubuntu-24.04"
for event, ref, commit, publish, want in (
    ("workflow_dispatch", "refs/heads/main", "a" * 40, True, True),
    ("workflow_dispatch", "refs/heads/main", "a" * 40, False, False),
    ("workflow_dispatch", "refs/heads/main", "", True, False),
    ("workflow_dispatch", "refs/heads/topic", "a" * 40, True, False),
    ("push", "refs/heads/main", "", True, False),
    ("pull_request", "refs/pull/1/merge", "a" * 40, True, False),
):
    inputs = {"publish": publish, "pod_wish_commit": commit, "attest_digest": ""}
    ctx = Evaluator({"github": {"event_name": event, "ref": ref}, "inputs": inputs})
    assert runs(replay, ctx, "pod_wish") == want, (event, ref, commit, publish)
    assert runs(jobs["build"], ctx, "build") == (not commit)

steps = {step["id"]: step for step in replay["steps"] if "id" in step}
scenario = pathlib.Path("packages/pi-legion/scripts/skill-scenarios")
with tempfile.TemporaryDirectory(prefix="pod-wish-workflow-") as temporary:
    temp = pathlib.Path(temporary)
    checkout = temp / "checkout"
    runner = temp / "runner"
    runner.mkdir()
    output = temp / "output"
    env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null",
               GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.invalid",
               GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.invalid",
               GITHUB_OUTPUT=str(output), RUNNER_TEMP=str(runner),
               GITHUB_STEP_SUMMARY=str(temp / "summary"),
               GITHUB_REPOSITORY="example/legion")
    checkout.mkdir()
    def git(*args):
        return subprocess.check_output(["git", *args], cwd=checkout, env=env, text=True).strip()

    git("init", "-q", "-b", "main", "--template=")
    (checkout / scenario).mkdir(parents=True)
    shutil.copyfile(scripts.parent.parent / scenario / "pod-wish-image.sh", checkout / scenario / "pod-wish-image.sh")
    (checkout / scenario / "pod-wish-job.sh").write_text("#!/bin/bash\n")
    recipe = checkout / scenario / "pod-wish.Dockerfile"
    recipe.write_text("FROM scratch AS release\n")
    git("add", ".")
    git("commit", "-qm", "release")
    commit = git("rev-parse", "HEAD")
    git("switch", "-qc", "topic")
    git("commit", "-qm", "topic", "--allow-empty")
    topic = git("rev-parse", "HEAD")
    git("switch", "-q", "main")
    git("merge", "-q", "--no-ff", "topic", "-m", "merge topic")
    recipe.write_text("FROM scratch AS newer\n")
    git("commit", "-qam", "newer main")
    env["GITHUB_SHA"] = git("rev-parse", "HEAD")

    options = steps["build"]["with"]
    ctx = Evaluator({"runner": {"temp": str(runner)}, "inputs": {"pod_wish_commit": commit}})
    context = pathlib.Path(interpolate(options["context"], ctx))
    dockerfile = pathlib.Path(interpolate(options["file"], ctx))
    assert context.is_relative_to(runner) and not context.is_relative_to(checkout)
    for rejected in ("main", topic):
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", steps["context"]["run"]],
                                cwd=checkout, env=dict(env, RELEASE_COMMIT=rejected), capture_output=True)
        assert result.returncode != 0 and not context.exists(), result
    env["RELEASE_COMMIT"] = commit
    subprocess.run(["bash", "-eo", "pipefail", "-c", steps["context"]["run"]],
                   cwd=checkout, env=env, check=True)
    assert dockerfile.parent == context and dockerfile.read_text() == "FROM scratch AS release\n"
    assert git("-C", str(context / "source.git"), "rev-parse", "HEAD") == commit
    assert git("-C", str(context / "source.git"), "rev-list", "--count", "HEAD") == "1"
    assert interpolate(options["build-args"], ctx).strip() == f"RELEASE_COMMIT={commit}"
    assert options["platforms"] == "linux/amd64" and options["push"] is True

    digest = "sha256:" + "d" * 64
    repo = "ghcr.io/example/legion-worker"
    record = steps["record"]
    command = ["bash", "-eo", "pipefail", "-c", record["run"]]
    bad = subprocess.run(command, env=dict(env, DIGEST="", IMAGE=repo), capture_output=True)
    manifest = runner / "pod-wish-image.json"
    assert bad.returncode != 0 and not manifest.exists(), bad
    subprocess.run(command, env=dict(env, DIGEST=digest, IMAGE=repo), check=True)
    assert json.loads(manifest.read_text()) == {"revision": commit, "digest": digest, "ref": f"{repo}@{digest}"}
    attest = jobs["pod_wish_attest"]
    assert attest["needs"] == "pod_wish" and attest["permissions"] == jobs["attest"]["permissions"]
    signed = attest["steps"][0]["with"]
    attestation_inputs = Evaluator({"needs": {"pod_wish": {"outputs": {
        "image": repo, "digest": digest, "revision": commit,
    }}}})
    assert interpolate(signed["subject-name"], attestation_inputs) == repo
    assert interpolate(signed["subject-digest"], attestation_inputs) == digest
    assert json.loads(interpolate(signed["predicate"], attestation_inputs)) == {"revision": commit}
print("PASS: main-only replay dispatch, exact shallow context, and digest handoff")
PY
