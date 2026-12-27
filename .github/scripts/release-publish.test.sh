#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/package"
printf '{"name":"example","version":"1.2.3"}\n' > "$work/package/package.json"
tar -czf "$work/example.tgz" -C "$work" package
printf 'Both unreleased fragments\n' > "$work/notes"
provider=envoy-infra-aws-v1.2.3-infra8591.1
mkdir -p "$work/held"
printf 'new archive\n' > "$work/package/provider"
tar -czf "$work/new.tar.gz" -C "$work" package
cp "$work/new.tar.gz" "$work/new-original.tar.gz"
printf 'published bytes\n' > "$work/package/provider"
tar -czf "$work/held/old.tar.gz" -C "$work" package
printf 'different rebuilt bytes\n' > "$work/package/provider"
tar -czf "$work/old.tar.gz" -C "$work" package
old_sha=$(sha256sum < "$work/held/old.tar.gz")
new_sha=$(sha256sum < "$work/new.tar.gz")
printf '%s  old.tar.gz\n%s  new.tar.gz\n' "${old_sha%% *}" "${new_sha%% *}" > "$work/held/SHA256SUMS"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2" in
  'api repos/example/project/git/refs')
    case $STATE in
      reserve-missing) tag=legion-v1.2.3 ;;
      missing) tag=widget-v1.2.3 ;;
      provider-missing) tag=$PROVIDER ;;
      tag-race) echo 'gh: Reference already exists (HTTP 422)' >&2; exit 1 ;;
      *) exit 2 ;;
    esac
    [ "$*" = "api repos/example/project/git/refs --method POST -f ref=refs/tags/$tag -f sha=$GITHUB_SHA" ] ;;
  'api repos/example/project/releases/tags/widget-v1.2.3')
    if [ "${3:-}" = --jq ] && [[ "$STATE" =~ ^(published|incomplete)$ ]]; then
      echo false
      exit
    fi
    case "$STATE" in
      published) printf '{"draft":false,"assets":[{"name":"example.tgz"}]}\n' ;;
      incomplete) printf '{"draft":false,"assets":[]}\n' ;;
      missing|tag-race) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
      offline) echo 'gh: Service Unavailable (HTTP 503)' >&2; exit 1 ;;
    esac ;;
  "api repos/example/project/releases/tags/$PROVIDER")
    case "$STATE" in
      provider-missing) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
      provider-no-sums) printf '{"draft":false,"assets":[{"name":"old.tar.gz"}]}\n' ;;
      provider-partial|provider-mismatch) printf '{"draft":false,"assets":[{"name":"old.tar.gz"},{"name":"SHA256SUMS"}]}\n' ;;
    esac ;;
  'release download')
    mkdir -p "$7"
    for ((i=9; i<=$#; i+=2)); do cp "$HELD/${!i}" "$7/"; done ;;
  'release upload')
    [ "$5" = "$PROVIDER" ] || exit 2
    for asset in "${@:6}"; do
      if [ "${asset##*/}" = SHA256SUMS ]; then cp "$asset" "$COPIED_SUMS"; fi
    done ;;
  'release create')
    if [ "$3" = "$PROVIDER" ]; then
      for asset in "${@:4}"; do
        if [ "${asset##*/}" = SHA256SUMS ]; then cp "$asset" "$COPIED_SUMS"; fi
      done
    fi ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
[ "$1" = ls-remote ] || exit 2
case $STATE in published|incomplete) printf '%s\trefs/tags/widget-v1.2.3\n' "$GITHUB_SHA" ;; esac
case $STATE in
  reserve-same) printf '%s\trefs/tags/legion-v1.2.3\n' "$GITHUB_SHA" ;;
  reserve-other) printf '%040d\trefs/tags/legion-v1.2.3\n' 1 ;;
esac
case $STATE in provider-*)
  [ "$STATE" = provider-missing ] || printf '%s\trefs/tags/%s\n' "$GITHUB_SHA" "$PROVIDER"
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2" in
  'view --json')
    case "$STATE" in
      published|different)
        case "$5" in
          version) echo '"1.2.3"' ;;
          dist.integrity)
            if [ "$STATE" = published ]; then printf '"%s"\n' "$INTEGRITY"; else echo '"sha512-different"'; fi ;;
          *) exit 2 ;;
        esac ;;
      missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
      offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
    esac ;;
  'publish --ignore-scripts') ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/leak-check" <<'SH'
#!/usr/bin/env bash
cat >/dev/null
SH
chmod +x "$work/bin/"*
sha=8888888888888888888888888888888888888888
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"
run() {
  local script=$1
  shift
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project GITHUB_SHA="$sha" \
    RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-check" STATE="$state" CALLS="$work/calls" INTEGRITY="$integrity" \
    PROVIDER="$provider" HELD="$work/held" COPIED_SUMS="$work/copied-sums" \
    bash "$script_dir/$script" "$@"
}
for state in missing published offline; do
  : > "$work/calls"
  case $state in
    missing|published)
      run release-publish-npm.sh example 1.2.3 "$work/example.tgz"
      run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz" ;;
    offline)
      ! run release-publish-npm.sh example 1.2.3 "$work/example.tgz" || exit 1
      ! run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz" || exit 1 ;;
  esac
  if [ "$state" = missing ]; then
    grep -Fx "publish --ignore-scripts --access public --provenance $work/example.tgz" "$work/calls"
    mapfile -t writes < <(grep -E '^(api repos/example/project/git/refs |release create )' "$work/calls")
    [ "${#writes[@]}" -eq 2 ]
    [ "${writes[0]}" = "api repos/example/project/git/refs --method POST -f ref=refs/tags/widget-v1.2.3 -f sha=$sha" ]
    [ "${writes[1]}" = "release create widget-v1.2.3 --repo example/project --verify-tag --target $sha --title widget-v1.2.3 --notes-file $work/notes $work/example.tgz" ]
  else
    ! grep -qE '^(release create|publish) ' "$work/calls" || exit 1
  fi
done
state=tag-race
: > "$work/calls"
if run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz"; then exit 1; fi
grep -F "api repos/example/project/git/refs --method POST -f ref=refs/tags/widget-v1.2.3 -f sha=$sha" "$work/calls"
! grep -q '^release create ' "$work/calls" || exit 1
state=different
: > "$work/calls"
! run release-publish-npm.sh example 1.2.3 "$work/example.tgz" || exit 1
! grep -q '^publish ' "$work/calls" || exit 1
state=incomplete
: > "$work/calls"
! run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz" || exit 1
! grep -q '^release create ' "$work/calls" || exit 1
state='provider-partial'
: > "$work/calls"
run release-create.sh --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
grep -Fx "release upload --repo example/project $provider $work/new.tar.gz" "$work/calls"
state='provider-mismatch'
: > "$work/calls"
cp "$work/old.tar.gz" "$work/new.tar.gz"
if out=$(run release-create.sh --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz" 2>&1); then
  exit 1
fi
grep -Fx "Release $provider has a different or missing checksum for new.tar.gz; no assets were uploaded." <<< "$out"
! grep -q '^release upload ' "$work/calls" || exit 1
cp "$work/new-original.tar.gz" "$work/new.tar.gz"
state='provider-no-sums'
: > "$work/calls"
run release-create.sh --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
cmp "$work/held/SHA256SUMS" "$work/copied-sums"
# A failed archive upload must leave no public checksum for an archive that never arrived.
mapfile -t uploads < <(grep '^release upload ' "$work/calls")
[ "${#uploads[@]}" -eq 2 ]
[ "${uploads[0]}" = "release upload --repo example/project $provider $work/new.tar.gz" ]
[[ ${uploads[1]} == "release upload --repo example/project $provider "*"/SHA256SUMS" ]]
! grep -q -E '^(release create|release upload.*(clobber|old.tar.gz))' "$work/calls" || exit 1
state='provider-missing'
: > "$work/calls"
run release-create.sh --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
grep -qF "release create $provider --repo example/project --verify-tag --target $sha" "$work/calls"
(cd "$work" && sha256sum -- old.tar.gz new.tar.gz) | cmp - "$work/copied-sums"
for state in reserve-missing reserve-same reserve-other; do
  : > "$work/calls"
  case "$state" in
    reserve-missing)
      run release-create.sh --reserve legion-v1.2.3
      grep -Fx "api repos/example/project/git/refs --method POST -f ref=refs/tags/legion-v1.2.3 -f sha=$sha" "$work/calls"
      [ "$(wc -l < "$work/calls")" -eq 1 ] ;;
    reserve-same)
      run release-create.sh --reserve legion-v1.2.3
      [ ! -s "$work/calls" ] ;;
    reserve-other)
      if run release-create.sh --reserve legion-v1.2.3; then exit 1; fi
      [ ! -s "$work/calls" ] ;;
  esac
done
echo 'PASS: image version reservation creates only a missing Git tag and never moves it'
printf '%s\n' 'PASS: publishing uses standard commands and only adds missing provider assets'

python3 - "$script_dir/../workflows" "$work" <<'PY'
from pathlib import Path
import fnmatch
import hashlib
import re
import subprocess
import json
import os
import shutil
import sys
import tarfile

import yaml

workflows, work = map(Path, sys.argv[1:])


def asset_checksums():
    """Every publisher checksums the assets by bare name."""
    for filename, step_name, directory, assets in (
        ("worker-image.yaml", "Publish Legion", "assets", {"legion-linux-amd64.tar.gz"}),
        ("release-envoy-listener.yaml", "Publish the Listener archives and Dispatch grant",
         "assets", {"legion-envoy-amd64.tar.gz", "agent-secrets-amd64.tar.gz", "dispatch-grant.json",
                    "dispatch-requirements.json"}),
        ("release-envoy-infra.yaml", "Publish the Pulumi component",
         "infra-assets", {"envoy-infra-linux-amd64.tar.gz"}),
    ):
        root = work / filename
        target = root / directory
        target.mkdir(parents=True)
        for asset in assets:
            (target / asset).write_text(asset)
        steps = publish_steps(filename)
        [publish] = [step["run"] for step in steps if step.get("name") == step_name]
        [checksum] = [line for line in publish.splitlines() if "sha256sum" in line and "SHA256SUMS" in line]
        subprocess.run(["bash", "-e", "-c", checksum], cwd=root, check=True)
        names = sorted(row.split(maxsplit=1)[1] for row in (target / "SHA256SUMS").read_text().splitlines())
        assert names == sorted(assets), f"{filename} checksums {names}, not {sorted(assets)}"
        subprocess.run(["sha256sum", "--check", "SHA256SUMS"], cwd=target, check=True)


def test_image_tags():
    import io
    import tarfile

    listener = yaml.safe_load((workflows / "release-envoy-listener.yaml").read_text())
    assert "publish_test_images" in listener["jobs"], "release workflow cannot publish test images"
    [step] = [s for s in listener["jobs"]["publish_test_images"]["steps"] if s.get("name") == "Publish test images"]
    repo, sha, digest = "example/project", "7" * 40, "sha256:" + "8" * 64
    root = work / "test-images"
    (root / "oci").mkdir(parents=True)
    names = ("envoy-amd64", "envoy-arm64", "loadtest-amd64", "loadtest-arm64", "worker")
    for name in names:
        index = json.dumps({"manifests": [{"digest": digest}]}).encode()
        info = tarfile.TarInfo("index.json")
        info.size = len(index)
        with tarfile.open(root / "oci" / f"{name}.oci.tar", "w") as archive:
            archive.addfile(info, io.BytesIO(index))
    for command in ("docker", "skopeo"):
        binary = work / "bin" / command
        binary.write_text("""#!/bin/bash
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${0##*/}" = docker ]; then
  case "$*" in
    *'ghcr.io/example/project-worker@sha256:'*) echo 'worker manifest not found by digest' >&2; exit 1 ;;
    *'inspect '*'ghcr.io/example/project-worker:test-'*) printf '%s\\n' "$WORKER_DIGEST" ;;
    'buildx imagetools inspect '*) printf '%s\\n' "$DIGEST" ;;
  esac
fi
""")
        binary.chmod(0o755)
    calls, summary = root / "calls", root / "summary"

    def run(head, worker_digest=digest):
        calls.write_text("")
        summary.write_text("")
        env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}", CALLS=str(calls),
                   DIGEST=digest, WORKER_DIGEST=worker_digest, RUNNER_TEMP=str(root),
                   GITHUB_STEP_SUMMARY=str(summary), GITHUB_REPOSITORY=repo, HEAD_SHA=head)
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=root,
                              env=env, capture_output=True, text=True)

    assert run("latest").returncode != 0 and not calls.read_text(), calls.read_text()
    result = run(sha)
    assert result.returncode == 0, result
    log = calls.read_text().splitlines()
    listener, loadtest, worker = ("ghcr.io/example/project/envoy", "ghcr.io/example/project/loadtest",
                                  "ghcr.io/example/project-worker")
    copies = [line for line in log if line.startswith("skopeo ")]
    assert len(copies) == len(names), copies
    for name, dest in zip(names, (f"{listener}@{digest}", f"{listener}@{digest}", f"{loadtest}@{digest}",
                                  f"{loadtest}@{digest}", f"{worker}:test-{sha}")):
        assert any(line.endswith(f"oci-archive:{root}/oci/{name}.oci.tar docker://{dest}")
                   for line in copies), copies
    writes = [line.split() for line in log if line.startswith("docker buildx imagetools create ")]
    assert len(writes) == 2, writes
    assert {words[words.index("--tag") + 1] for words in writes} == {
        f"{listener}:test-{sha}", f"{loadtest}:test-{sha}"
    }, writes
    assert all(f"`{image}@{digest}`" in summary.read_text() for image in (listener, loadtest, worker))
    wrong = run(sha, "sha256:" + "9" * 64)
    assert wrong.returncode != 0 and f"{worker}:test-{sha} holds digest" in wrong.stderr, wrong


test_image_tags()
print("PASS: branch image tags name the selected commit; the worker tag uses the local archive")

def publish_steps(name):
    return yaml.safe_load((workflows / name).read_text())["jobs"]["publish"]["steps"]


def combined_publication():
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    assert "worker_publish" not in jobs, "npm and the worker still wait on separate runners"
    publish = jobs["publish"]
    assert publish["uses"] == "./.github/workflows/worker-image.yaml"
    assert set(publish["needs"]) == {"worker_image", "legion_build", "pi_envoy_build", "pi_legion_build", "claude_envoy_build"}
    assert "!cancelled()" in publish["if"], "a failed build must not skip unrelated npm publications"
    worker = yaml.safe_load((workflows / "worker-image.yaml").read_text())["jobs"]["publish"]
    assert worker["environment"]["name"] == "release"
    steps = worker["steps"]
    by_id = {step["id"]: step for step in steps if "id" in step}
    order = [step.get("id") for step in steps]
    [claude_release] = [step for step in steps if step.get("name") == "Publish the Claude and Codex Envoy release"]
    for package in ("pi_envoy", "pi_legion", "claude", "codex"):
        assert order.index(package) < order.index("worker_pair")
        condition = by_id[package]["if"]
        assert "!cancelled()" in condition and ".worker_image." not in condition and ".legion_build." not in condition, condition
        if package.startswith("pi_"):
            assert f"steps.{package}.outcome == 'success'" in by_id["worker_pair"]["if"]
        else:
            assert f"steps.{package}.outcome == 'success'" in claude_release["if"]
    worker_condition = by_id["worker_pair"]["if"]
    assert "steps.claude_names.outcome == 'success'" in worker_condition
    assert all(f"steps.{step}." not in worker_condition for step in ("claude", "codex", "claude_release"))
    for name in ("pi_envoy", "pi_legion"):
        assert jobs[f"{name}_build"]["outputs"]["resolved_version"] == "${{ steps.version.outputs.version || steps.version.outputs.previous }}"
    assert order.index("worker_pair") < order.index("worker_layout") < order.index("worker_attest") < order.index("worker")
    assert order.index("worker") < order.index("legion_pair") < order.index("legion_attest")
    assert "steps.worker_pair.outcome == 'success'" in by_id["worker_registry"]["if"]
    assert "steps.worker_archive.outcome == 'success'" in by_id["worker_layout"]["if"]
    assert "steps.worker_layout.outcome == 'success'" in by_id["worker_attest"]["if"]
    assert "steps.worker_attest.outcome == 'success'" in by_id["worker"]["if"]
    assert "steps.worker.outcome == 'success'" in by_id["legion_pair"]["if"]
    [release] = [step for step in steps if step.get("name") == "Publish Legion"]
    assert "steps.legion_attest.outcome == 'success'" in release["if"]
    assert not any("sleep " in step.get("run", "") or "wait_for_npm" in step.get("run", "") for step in steps)

    env = dict(os.environ, ACCEPTED_PI_ENVOY="1.0.1", ACCEPTED_PI_LEGION="2.0.1",
               LEGION_PI_ENVOY="1.0.1", LEGION_PI_LEGION="2.0.1",
               WORKER_PI_ENVOY="1.0.1", WORKER_PI_LEGION="2.0.1")
    for step, key, name, want in (
        ("worker_pair", "WORKER_PI_ENVOY", "worker_image", "1.0.1"),
        ("legion_pair", "LEGION_PI_LEGION", "legion_build", "2.0.1"),
    ):
        body = by_id[step]["run"]
        result = subprocess.run(["bash", "-e", "-c", body], env=env | {key: "9.9.9"},
                                capture_output=True, text=True)
        assert result.returncode and all(value in result.stderr for value in (name, want, "9.9.9")), result
        subprocess.run(["bash", "-e", "-c", body], env=env, check=True)



def worker_tags():
    steps = {step["id"]: step for step in publish_steps("worker-image.yaml") if "id" in step}
    root = work / "worker-tags"
    tools = root / "tools"
    scripts = root / ".github" / "scripts"
    tools.mkdir(parents=True)
    scripts.mkdir(parents=True)
    calls = root / "calls"
    image = "ghcr.io/example/worker"
    digest = "sha256:" + "a" * 64
    sha = "1" * 40
    version = "35.4.1"
    local = f"oci:{root}/worker-oci"

    def command(directory, name, body):
        path = directory / name
        path.write_text("#!/bin/bash\nset -eu\n" + body)
        path.chmod(0o755)

    command(tools, "docker", 'echo "manifest $WORKER_DIGEST not found by digest" >&2\nexit 1\n')
    command(tools, "skopeo", '''
test "$#" = 5
test "$1 $2 $3" = "copy --all --preserve-digests"
printf 'copy %s %s\\n' "$4" "$5" >> "$CALLS"
''')
    command(scripts, "release-registry-image.sh", '''
test "$1 $2 $3" = "$WORKER_IMAGE:$LEGION worker-image.yaml $WORKER_DIGEST"
if [ "$VERSION_HELD" = true ]; then echo "digest=$WORKER_DIGEST"; fi
''')
    command(scripts, "release-create.sh", '''
test "$1 $2" = "--reserve legion-v$LEGION"
printf 'reserve %s\\n' "$2" >> "$CALLS"
''')
    env = dict(os.environ, PATH=f"{tools}:{os.environ['PATH']}", RUNNER_TEMP=str(root), GITHUB_WORKSPACE=str(root),
               GITHUB_SHA=sha, WORKER_IMAGE=image, WORKER_DIGEST=digest, LEGION=version, CALLS=str(calls))

    def step(name, present="", version_held=""):
        result = subprocess.run(["bash", "-e", "-c", steps[name]["run"]],
                                env=env | {"PRESENT": present, "VERSION_HELD": version_held},
                                capture_output=True, text=True)
        assert result.returncode == 0, (name, result.stderr)

    step("worker")
    step("worker_version")
    commit_write = f"copy {local} docker://{image}:sha-{sha[:12]}"
    reserve = f"reserve legion-v{version}"
    version_dest = f"docker://{image}:{version}"
    assert calls.read_text().splitlines() == [commit_write, reserve, f"copy {local} {version_dest}"]

    calls.write_text("")
    step("worker", present="true")
    step("worker_version", present="true")
    step("worker_version", present="true", version_held="true")
    assert calls.read_text().splitlines() == [reserve, f"copy docker://{image}@{digest} {version_dest}", reserve]
    print("PASS: new worker tags use local image bytes without a registry digest read")


def latest_tag():
    steps = publish_steps("release-envoy-listener.yaml")
    [step] = [s for s in steps if s.get("name") == "Advance the latest Listener image"]
    repo = work / "latest"
    repo.mkdir()
    def git(*args):
        return subprocess.check_output(["git", "-C", str(repo), *args], text=True).strip()
    git("init", "-q", "-b", "main")
    git("config", "user.name", "Release fixture")
    git("config", "user.email", "fixture@example.invalid")
    for subject in ("old", "new"):
        git("-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", subject)
    new, old = git("rev-parse", "HEAD"), git("rev-parse", "HEAD^")
    git("update-ref", "refs/remotes/origin/main", new)
    docker = repo / "bin/docker"
    docker.parent.mkdir()
    docker.write_text("""#!/bin/bash
case "$3" in
  inspect)
    if [ "$4" = --format ]; then printf '%s\\n' "$DIGEST"; exit; fi
    case "$HELD" in
      missing) echo "ERROR: $IMAGE:latest: not found" >&2; exit 1 ;;
      offline) echo "registry read failed" >&2; exit 1 ;;
      *) printf '%s\\n' "$HELD" ;;
    esac ;;
  create) printf '%s\\n' "$*" >> "$TAG_WRITES" ;;
  *) exit 2 ;;
esac
""")
    docker.chmod(0o755)
    tag_writes = work / "tag-writes"
    def run(candidate, held):
        tag_writes.write_text("")
        env = dict(os.environ, PATH=str(docker.parent) + ":" + os.environ["PATH"],
                   IMAGE="example.invalid/listener", DIGEST="sha256:" + "8" * 64,
                   RUNNER_TEMP=str(work), GITHUB_SHA=candidate, HELD=held, TAG_WRITES=str(tag_writes))
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], cwd=repo,
                              env=env, capture_output=True, text=True)
    def manifest(sha):
        return json.dumps({"annotations": {"org.opencontainers.image.revision": sha}})
    later = run(old, manifest(new))
    assert later.returncode == 0 and not tag_writes.read_text(), (later, tag_writes.read_text())
    assert run(new, manifest(new)).returncode == 0 and not tag_writes.read_text()
    for held in ("offline", manifest("0" * 40)):
        assert run(new, held).returncode and not tag_writes.read_text()
    for held in ("missing", manifest(old)):
        assert run(new, held).returncode == 0 and len(tag_writes.read_text().splitlines()) == 1


def writer_archive():
    """Each Listener arch builds merge-bot-check, and the legion-envoy release publishes and checksums its archive."""
    job = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]["envoy_image_build"]
    rows = job["strategy"]["matrix"]["include"]
    arches = sorted(row["arch"] for row in rows)
    assert arches == ["amd64", "arm64"], arches
    for row in rows:
        assert row["runner"].endswith("-arm") == (row["arch"] == "arm64"), row
    steps = job["steps"]
    [build] = [step for step in steps if "./cmd/merge-bot-check" in step.get("run", "")]
    assert build.get("working-directory") == "packages/envoy", build
    assert build.get("env") == {"SHA": "${{ env.RELEASE_SHA }}", "GOOS": "linux",
                                "GOARCH": "${{ matrix.arch }}", "CGO_ENABLED": "0"}, build.get("env")
    [upload] = [step for step in steps if step.get("uses", "").startswith("actions/upload-artifact@")
                and "merge-bot-check" in step["with"]["path"]]
    assert upload["with"].get("if-no-files-found") == "error", upload
    assert "if" not in build and "if" not in upload, (build, upload)
    assert steps.index(build) < steps.index(upload)
    listener = publish_steps("release-envoy-listener.yaml")
    [download] = [step for step in listener if step.get("uses", "").startswith("actions/download-artifact@")
                  and step.get("with", {}).get("path") == "assets" and "pattern" in step["with"]]
    assert download["with"].get("merge-multiple") is True, download
    [publish] = [step["run"] for step in listener
                 if step.get("name") == "Publish the Listener archives and Dispatch grant"]

    root = work / "writer"
    envoy = root / "packages/envoy"
    envoy.mkdir(parents=True)
    notices = root / "scripts/go-third-party-notices.sh"
    notices.parent.mkdir()
    notices.write_text('#!/bin/sh\nset -eu\n[ "$#" -eq 2 ] || exit 3\n[ "$2" = ./cmd/merge-bot-check ] || exit 3\n'
                       'printf "notices of %s\\n" "$2" > "$1"\n')
    notices.chmod(0o755)
    go = root / "bin/go"
    go.parent.mkdir()
    go.write_text(r"""#!/bin/bash
set -eu
case "$1" in
  build)
    printf '%s %s %s %s\n' "$GOOS" "$GOARCH" "$CGO_ENABLED" "$*" >> "$GO_CALLS"
    out='' ldflags='' last=''
    while [ "$#" -gt 0 ]; do
      case "$1" in -o) out=$2 ;; -ldflags) ldflags=$2 ;; esac
      last=$1
      shift
    done
    [ "$last" = ./cmd/merge-bot-check ] || exit 3
    [ -n "$out" ] || exit 3
    cat > "$out" <<EOF
#!/bin/sh
printf '%s %s\n' $GOARCH "\$*" >> "\$SMOKE_CALLS"
case "\$*" in
  'failed-targets --help'|'executed-inputs --help') echo usage >&2 ;;
  *) exit 2 ;;
esac
EOF
    chmod +x "$out"
    printf '%s\n' "$ldflags" > "$out.ldflags" ;;
  version)
    [ "$2" = -m ] || exit 3
    printf '%s: go1\n\tbuild\t-ldflags="%s"\n' "$3" "$(cat "$3.ldflags")" ;;
  *) exit 2 ;;
esac
""")
    go.chmod(0o755)
    calls, smoke = root / "go-calls", root / "smoke-calls"
    sha = "0123456789abcdef" * 2 + "01234567"
    archives, names = {}, set()
    for arch in arches:
        env = dict(os.environ, PATH=f"{go.parent}:{os.environ['PATH']}", GO_CALLS=str(calls),
                   SMOKE_CALLS=str(smoke), SHA=sha, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
        subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", build["run"]],
                       cwd=envoy, env=env, check=True)
        name = upload["with"]["name"].replace("${{ matrix.arch }}", arch)
        path = upload["with"]["path"].replace("${{ matrix.arch }}", arch)
        assert "${{" not in name + path, (name, path)
        assert fnmatch.fnmatchcase(name, download["with"]["pattern"]), (name, download["with"])
        names.add(name)
        archive = root / path
        assert archive.name == f"merge-bot-check-{arch}.tar.gz", archive
        with tarfile.open(archive) as tar:
            members = {member.name: member for member in tar.getmembers()}
            assert set(members) == {"merge-bot-check", "THIRD_PARTY_NOTICES"}, sorted(members)
            assert members["merge-bot-check"].mode & 0o111, oct(members["merge-bot-check"].mode)
            assert f"'%s %s\\n' {arch} " in tar.extractfile("merge-bot-check").read().decode()
            notice = tar.extractfile("THIRD_PARTY_NOTICES").read()
            assert notice == b"notices of ./cmd/merge-bot-check\n", notice
        archives[arch] = archive
    assert len(names) == len(arches), names
    built = calls.read_text().splitlines()
    assert len(built) == len(arches), built
    for arch, line in zip(arches, built):
        assert line.startswith(f"linux {arch} 0 build ") and f"buildversion.commit={sha}" in line, line
    ran = smoke.read_text().splitlines()
    assert ran == [f"{arch} {command} --help" for arch in arches
                   for command in ("failed-targets", "executed-inputs")], ran

    published = root / "publish"
    assets = published / "assets"
    assets.mkdir(parents=True)
    for archive in archives.values():
        shutil.copy(archive, assets)
    for other in ("legion-envoy-amd64.tar.gz", "dispatch-grant.json"):
        (assets / other).write_text(other)
    (published / "requirements").mkdir()
    (published / "requirements/dispatch-requirements.json").write_text("dispatch-requirements.json")
    create = published / ".github/scripts/release-create.sh"
    create.parent.mkdir(parents=True)
    create.write_text('#!/bin/sh\nprintf "%s\\n" "$@" > "$CREATE_CALLS"\n')
    create.chmod(0o755)
    created = root / "create-calls"
    env = dict(os.environ, GITHUB_WORKSPACE=str(published), VERSION="1.2.3", CREATE_CALLS=str(created))
    subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", publish],
                   cwd=published, env=env, check=True)
    args = created.read_text().splitlines()
    assert args[:2] == ["legion-envoy-v1.2.3", f"{published}/notes/release-notes.md"], args
    for asset in ("SHA256SUMS", *(archive.name for archive in archives.values())):
        assert f"assets/{asset}" in args[2:], (asset, args)
    rows = {name: digest for digest, name in
            (row.split(maxsplit=1) for row in (assets / "SHA256SUMS").read_text().splitlines())}
    for archive in archives.values():
        assert rows.get(archive.name) == hashlib.sha256(archive.read_bytes()).hexdigest(), (archive.name, rows)
    subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=assets, check=True)


def dispatch_requirements():
    """Each image that main pushes carries its own Dispatch requirements, a release ships that same file, and a fault in
    them withholds the envoy image's tags and its release, and no other product's."""
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    job = jobs.get("dispatch_requirements_build", {})
    build = job.get("steps", [])
    listener = publish_steps("release-envoy-listener.yaml")
    kept = "requirements/dispatch-requirements.json"

    def one(steps, what, wanted):
        found = [step for step in steps if wanted(step)]
        assert len(found) == 1, f"{len(found)} steps {what}, not 1"
        return found[0]

    def artifact(action):
        return lambda step: (step.get("uses", "").startswith(f"actions/{action}-artifact@")
                             and step["with"].get("name") == "dispatch-requirements")

    render = one(build, "render the Dispatch requirements", lambda step: "./cmd/dispatch-requirements " in step.get("run", ""))
    go = one(build, "set up Go", lambda step: step.get("uses", "").startswith("actions/setup-go@"))
    upload = one(build, "hand over the Dispatch requirements", artifact("upload"))
    download = one(listener, "take the Dispatch requirements", artifact("download"))
    bind = one(listener, "bind the Dispatch requirements to the published image",
               lambda step: step.get("name") == "Bind the Dispatch requirements to the published image")
    attest = one(listener, "attest the Dispatch requirements to the published image",
                 lambda step: step.get("with", {}).get("predicate-path") == kept)
    built = one(listener, "check that the Dispatch requirements were built",
                lambda step: step.get("name") == "Check that this push built its Dispatch requirements")
    others = one(listener, "tag the other images",
                 lambda step: step.get("name") == "Tag the attested merge-window and intake-receiver indexes")
    tag = one(listener, "tag the Listener image", lambda step: step.get("name") == "Tag the attested Listener index")
    for step in (go, render, upload, others, built, download, bind, attest, tag):
        assert "if" not in step, f"a push without a version skips {step.get('name', step.get('uses'))}"
        assert "continue-on-error" not in step, f"a push goes on without {step.get('name', step.get('uses'))}"
    assert job.get("if") == jobs["envoy_archive_build"]["if"] and "needs" not in job, "a push can skip the job that builds the Dispatch requirements"
    checkout = one(build, "check out the pushed commit", lambda step: step.get("uses", "").startswith("actions/checkout@"))
    assert checkout["with"]["ref"] == "${{ github.sha }}", f"the list is built from {checkout['with']['ref']}, and names the pushed commit"
    assert build.index(checkout) < build.index(go) < build.index(render) < build.index(upload)
    assert './cmd/dispatch-requirements "$GITHUB_SHA" "$RUNNER_TEMP/dispatch-requirements.json"' in render["run"], render
    assert upload["with"]["path"] == "${{ runner.temp }}/dispatch-requirements.json", upload
    caller = jobs["envoy_publish"]
    users = [name for name, job in jobs.items() if "dispatch_requirements_build" in job.get("needs", [])]
    assert users == ["envoy_publish"], f"{users} wait for the Dispatch requirements, not the Listener's publisher alone"
    assert "always()" in caller["if"] and not re.search(
        r"\b(success|failure)\(\)|needs\.\*|\(needs\)|dispatch_requirements_build", caller["if"]), (
        f"a failed render of the Dispatch requirements holds back the other images: {caller['if']}")
    assert caller["with"]["dispatch_requirements"] == "${{ needs.dispatch_requirements_build.result == 'success' }}", caller["with"]
    signed = [one(listener, f"attest the {name} image", lambda step, name=name: step.get("with", {}).get("subject-name")
                  == "${{ steps.image.outputs.name }}-" + name) for name in ("merge-window", "intake-receiver")]
    assert max(map(listener.index, signed)) < listener.index(others)
    assert (listener.index(others) < listener.index(built) < listener.index(download) < listener.index(bind)
            < listener.index(attest) < listener.index(tag))
    early = [step.get("name") for step in listener[:listener.index(attest)]
             if re.search(r"imagetools create|skopeo copy|:\$\{?GITHUB_SHA", step.get("run", "")) and step is not others]
    assert not early, f"{early} can tag the Listener image before its requirements are attested"
    # release-registry-image.test.sh runs this script and refuses every write but to a digest. It reads only the first
    # --tag of a command, so this list guards the rest. Neither sees a write that hides its own failure.
    index_script = (workflows.parent / "scripts/release-publish-index.sh").read_text()
    assert re.findall(r"(?<![\w-])(?:--tag|-t)[\s=]+(\S+)", index_script) == ['"$image@$digest"'], (
        "release-publish-index.sh tags an image by more than its digest, before its requirements are attested")
    assert download["with"]["path"] == "requirements", download
    assert bind["env"]["DIGEST"] == "${{ steps.listener.outputs.digest }}", bind["env"]
    assert attest["uses"].startswith("actions/attest-build-provenance@"), attest
    assert attest["with"] == {
        "subject-name": "${{ steps.image.outputs.name }}", "subject-digest": "${{ steps.listener.outputs.digest }}",
        "predicate-type": "https://github.com/cybermonklabs/legion/dispatch-requirements/v1", "predicate-path": kept}, attest
    released = one(listener, "attest the released Dispatch requirements",
                   lambda step: kept in step.get("with", {}).get("subject-path", "").split())
    publish = one(listener, "publish the release",
                  lambda step: step.get("name") == "Publish the Listener archives and Dispatch grant")
    assert listener.index(attest) < listener.index(released) < listener.index(publish)
    assert released["if"] == publish["if"], (released["if"], publish["if"])
    assert "continue-on-error" not in released, released

    root = work / "requirements"
    assets = root / "assets"
    assets.mkdir(parents=True)
    (root / "requirements").mkdir()
    document = root / kept
    docker = root / "bin/docker"
    docker.parent.mkdir()
    docker.write_text('#!/bin/bash\ncase "$*" in\n'
                      '  "buildx imagetools inspect --raw $IMAGE@$DIGEST") printf %s "$INDEX" ;;\n'
                      '  "buildx imagetools create --tag "*) printf \'%s %s\\n\' "$5" "$6" >> "$TAGS" ;;\n'
                      '  *) exit 3 ;;\nesac\n')
    docker.chmod(0o755)
    image = "ghcr.io/example/project/envoy"
    amd64, arm64 = "sha256:" + "4" * 64, "sha256:" + "5" * 64

    def index_of(*platforms):
        return json.dumps({"schemaVersion": 2, "manifests": [
            {"digest": digest, "platform": {"os": system, "architecture": arch}} for system, arch, digest in platforms]})

    def digest_of(index):
        return "sha256:" + hashlib.sha256(index.encode()).hexdigest()

    index = index_of(("linux", "amd64", amd64), ("unknown", "unknown", "sha256:" + "6" * 64), ("linux", "arm64", arm64))
    unnamed = index_of(("unknown", "unknown", "sha256:" + "6" * 64))
    commit, digest = "1" * 40, digest_of(index)
    programs = [{"program": name, "unset": [], "needs": [{"act": "publish", "subject": "example.>"}]}
                for name in ("envoy-dispatch", "envoy-listener")]

    def altered(**change):
        return [programs[0], {**programs[1], **change}]

    def run(declared=commit, built=commit, published=digest, stored=index, named=programs, schema=1):
        unbound = json.dumps({"schema": schema, "source_commit": declared, "programs": named})
        document.write_text(unbound)
        env = dict(os.environ, PATH=f"{docker.parent}:{os.environ['PATH']}", GITHUB_SHA=built, IMAGE=image,
                   DIGEST=published, INDEX=stored, RUNNER_TEMP=str(root))
        result = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", bind["run"]],
                                cwd=root, env=env, capture_output=True, text=True)
        return result, unbound

    other = index_of(("linux", "amd64", arm64), ("linux", "arm64", amd64))
    for case, faults in {
        "another commit's requirements": {"declared": "3" * 40},
        "a build of another commit": {"built": "3" * 40},
        "another image's digest": {"published": digest_of(other)},
        "another image's index": {"stored": other},
        "another schema": {"schema": 2},
        "no digest": {"published": ""},
        "an index of no platform": {"published": digest_of(unnamed), "stored": unnamed},
        "requirements of no program": {"named": []},
        "requirements of one program": {"named": programs[:1]},
        "programs that are no list": {"named": {"first": programs[0], "second": programs[1]}},
        "a program of no needs": {"named": altered(needs=[])},
        "a program whose needs are missing": {"named": altered(needs=None)},
        "a program whose settings are missing": {"named": altered(unset=None)},
        "a need of an unknown act": {"named": altered(needs=[{"act": "request", "subject": "example.>"}])},
        "a need of no subject": {"named": altered(needs=[{"act": "publish"}])},
        "a need of an unknown sign-in": {"named": altered(needs=[{"act": "publish", "subject": "example.>", "sign_in": "other"}])},
    }.items():
        result, unbound = run(**faults)
        assert result.returncode not in (0, 127) and document.read_text() == unbound, f"the release accepts {case}: {result}"

    result, _ = run()
    assert result.returncode == 0, result
    bound = json.loads(document.read_text())
    assert bound["image"] == {"repository": image, "digest": digest, "platforms": [
        {"platform": "linux/amd64", "digest": amd64}, {"platform": "linux/arm64", "digest": arm64}]}, bound
    assert bound["source_commit"] == commit and bound["programs"] == programs, bound

    window, intake = "sha256:" + "7" * 64, "sha256:" + "8" * 64

    def tags(fault, held=()):
        """What the publisher tags, each with its source, from its first commit tag to its last, stopping where a step
        fails. held names the images that an earlier attempt tagged."""
        values = {"steps.image.outputs.name": image, "steps.listener.outputs.digest": digest,
                  "steps.merge_window.outputs.digest": window, "steps.intake.outputs.digest": intake,
                  **{f"steps.{name}.outputs.signed": str(name in held).lower() for name in ("listener", "merge_window", "intake")},
                  "inputs.dispatch_requirements": str(fault != "the render failed").lower()}
        document.unlink(missing_ok=True)
        written = root / "tags"
        written.write_text("")
        for step in listener[listener.index(others):listener.index(tag) + 1]:
            if step is download:
                if fault == "the artifact is missing":
                    break
                named = "3" * 40 if fault == "the document names another commit" else commit
                document.write_text(json.dumps({"schema": 1, "source_commit": named, "programs": programs}))
            elif step is attest:
                if fault == "the attestation fails":
                    break
            else:
                env = dict(os.environ, PATH=f"{docker.parent}:{os.environ['PATH']}", GITHUB_SHA=commit, INDEX=index,
                           RUNNER_TEMP=str(root), TAGS=str(written),
                           **{name: values[value[4:-3]] for name, value in step["env"].items()})
                if subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step["run"]],
                                  cwd=root, env=env, capture_output=True).returncode != 0:
                    break
        return set(written.read_text().splitlines())

    apart = {f"{image}-merge-window:{commit} {image}-merge-window@{window}",
             f"{image}-intake-receiver:{commit} {image}-intake-receiver@{intake}"}
    whole = {f"{image}:{commit} {image}@{digest}"}
    for fault in ("the render failed", "the artifact is missing", "the document names another commit",
                  "the attestation fails"):
        assert tags(fault) == apart, f"when {fault}, the push tags {sorted(tags(fault))}, not {sorted(apart)}"
    assert tags("nothing is wrong") == apart | whole, tags("nothing is wrong")
    first = ("merge_window", "intake")
    assert tags("nothing is wrong", held=first) == whole, "a second attempt tags again what the first one tagged"
    for fault in ("nothing is wrong", "the render failed"):
        assert not tags(fault, held=(*first, "listener")), f"a whole second attempt where {fault} tags an image again"
    result, _ = run()
    assert result.returncode == 0, result

    shipped = document.read_bytes()
    for other_asset in ("legion-envoy-amd64.tar.gz", "dispatch-grant.json"):
        (assets / other_asset).write_text(other_asset)
    create = root / ".github/scripts/release-create.sh"
    create.parent.mkdir(parents=True)
    create.write_text('#!/bin/sh\nmkdir "$RELEASED"\nshift 2\ncp -- "$@" "$RELEASED"\n')
    create.chmod(0o755)
    shipped_to = root / "released"
    env = dict(os.environ, GITHUB_WORKSPACE=str(root), VERSION="1.2.3", RELEASED=str(shipped_to))
    subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", publish["run"]],
                   cwd=root, env=env, check=True)
    assert (shipped_to / "dispatch-requirements.json").read_bytes() == shipped
    assert (shipped_to / "dispatch-grant.json").read_text() == "dispatch-grant.json"
    subprocess.run(["sha256sum", "--check", "--quiet", "SHA256SUMS"], cwd=shipped_to, check=True)


errors = []
for check in (asset_checksums, combined_publication, worker_tags, latest_tag, writer_archive, dispatch_requirements):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: every publisher checksums the assets by bare name, npm releases precede signing,"
      " an older Listener release cannot move latest,"
      " the legion-envoy release checksums merge-bot-check's archive for each Listener arch,"
      " and each image that main pushes carries the Dispatch requirements of its own commit and digest")
PY
