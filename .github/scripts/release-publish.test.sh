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
      reserve-plugin) tag=pi-envoy-v1.2.3 ;;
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
state=reserve-plugin
: > "$work/calls"
run release-create.sh --reserve pi-envoy-v1.2.3
grep -Fx "api repos/example/project/git/refs --method POST -f ref=refs/tags/pi-envoy-v1.2.3 -f sha=$sha" "$work/calls"
echo 'PASS: image version reservation creates only a missing Git tag and never moves it'
printf '%s\n' 'PASS: publishing uses standard commands and only adds missing provider assets'

python3 - "$script_dir/../workflows" "$work" <<'PY'
from pathlib import Path
import fnmatch
import hashlib
import subprocess
import json
import os
import re
import shutil
import sys
import tarfile

import yaml

workflows, work = map(Path, sys.argv[1:])
for filename, step_name, directory, assets in (
    ("worker-image.yaml", "Publish Legion", "assets", {"legion-linux-amd64.tar.gz"}),
    ("release-envoy-listener.yaml", "Publish the Listener archives and Dispatch grant",
     "assets", {"legion-envoy-amd64.tar.gz", "agent-secrets-amd64.tar.gz", "dispatch-grant.json"}),
    ("release-envoy-infra.yaml", "Publish the Pulumi component",
     "infra-assets", {"envoy-infra-linux-amd64.tar.gz"}),
):
    root = work / filename
    target = root / directory
    target.mkdir(parents=True)
    for asset in assets:
        (target / asset).write_text(asset)
    steps = yaml.safe_load((workflows / filename).read_text())["jobs"]["publish"]["steps"]
    [publish] = [step["run"] for step in steps if step.get("name") == step_name]
    [checksum] = [line for line in publish.splitlines() if "sha256sum" in line and "SHA256SUMS" in line]
    subprocess.run(["bash", "-e", "-c", checksum], cwd=root, check=True)
    names = [row.split(maxsplit=1)[1] for row in (target / "SHA256SUMS").read_text().splitlines()]
    assert len(names) == len(assets) and set(names) == assets, (filename, names)
    subprocess.run(["sha256sum", "--check", "SHA256SUMS"], cwd=target, check=True)
print("PASS: every publisher checksums the assets by bare name")


def test_image_tags():
    import gzip
    import io
    import tarfile

    listener = yaml.safe_load((workflows / "release-envoy-listener.yaml").read_text())
    assert "publish_test_images" in listener["jobs"], "release workflow cannot publish test images"
    [step] = [s for s in listener["jobs"]["publish_test_images"]["steps"] if s.get("name") == "Publish test images"]
    [intent] = [s for s in listener["jobs"]["test_intent"]["steps"] if s.get("id") == "request"]
    [preflight] = [s for s in listener["jobs"]["publish_test_images"]["steps"] if s.get("id") == "preflight"]
    repo, sha = "example/project", "7" * 40
    root = work / "test-images"
    (root / "oci").mkdir(parents=True)
    names = ("envoy-amd64", "envoy-arm64", "loadtest-amd64", "loadtest-arm64", "worker")
    blobs = {}

    def descriptor(media_type, data):
        content = data if isinstance(data, bytes) else json.dumps(data).encode()
        checksum = hashlib.sha256(content).hexdigest()
        blobs["blobs/sha256/" + checksum] = content
        return {"size": len(content), "digest": "sha256:" + checksum,
                "mediaType": "application/vnd.oci.image." + media_type}

    data = bytes(1024)
    layer = descriptor("layer.v1.tar+gzip", gzip.compress(data, mtime=0))
    config = descriptor("config.v1+json", {
        "os": "linux", "architecture": "amd64",
        "rootfs": {"type": "layers", "diff_ids": ["sha256:" + hashlib.sha256(data).hexdigest()]},
    })
    manifest = descriptor("manifest.v1+json", {
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": config, "layers": [layer],
    })
    digest = manifest["digest"]
    blobs["index.json"] = json.dumps({"schemaVersion": 2, "manifests": [manifest]}).encode()
    blobs["oci-layout"] = b'{"imageLayoutVersion":"1.0.0"}'

    def pack(path, missing=None):
        with tarfile.open(path, "w") as archive:
            for name, content in blobs.items():
                if name == missing:
                    continue
                info = tarfile.TarInfo(name)
                info.size = len(content)
                archive.addfile(info, io.BytesIO(content))

    pack(root / "complete.tar")
    for name in names:
        shutil.copyfile(root / "complete.tar", root / "oci" / f"{name}.oci.tar")
    for command in ("docker", "skopeo"):
        binary = work / "bin" / command
        binary.write_text("""#!/bin/bash
if [[ ${0##*/} == skopeo && ${!#} == oci:* ]]; then
  [[ $1 == copy && $2 == --all && $3 == --preserve-digests && $4 == --digestfile && $6 == oci-archive:* ]] || exit 2
  cmp -s "$RUNNER_TEMP/complete.tar" "${6#oci-archive:}" || exit 18
  printf '%s' "$DIGEST" > "$5"
  exit
fi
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
    gh = root / "gh"
    gh.write_text("""#!/bin/bash
test "$*" = 'api --paginate repos/example/project/actions/runs/23/artifacts?per_page=100' || exit 2
printf '%s\\n' "$ARTIFACTS"
""")
    gh.chmod(0o755)
    output = root / "output"

    def request(*artifacts):
        output.write_text("")
        env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}", GITHUB_REPOSITORY=repo,
                   GITHUB_OUTPUT=str(output), RUN_ID="23", ATTEMPT="2",
                   ARTIFACTS=json.dumps({"artifacts": [{"name": name, "expired": False} for name in artifacts]}))
        subprocess.run(["bash", "-eo", "pipefail", "-c", intent["run"]], cwd=root, env=env, check=True)
        return dict(line.split("=", 1) for line in output.read_text().splitlines())["selection"]

    def run(head, worker_digest=digest, selection="all"):
        calls.write_text("")
        summary.write_text("")
        env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}", CALLS=str(calls),
                   DIGEST=digest, WORKER_DIGEST=worker_digest, RUNNER_TEMP=str(root),
                   GITHUB_STEP_SUMMARY=str(summary), GITHUB_REPOSITORY=repo, HEAD_SHA=head,
                   SELECTION=selection, GITHUB_OUTPUT=str(output))
        for current in (preflight, step):
            result = subprocess.run(["bash", "-eo", "pipefail", "-c", current["run"]], cwd=root,
                                    env=env, capture_output=True, text=True)
            if result.returncode:
                break
        return result

    assert run("latest").returncode != 0 and not calls.read_text(), calls.read_text()
    for artifacts in ((), ("worker-oci", "envoy-image-oci-amd64"), ("test-publication-1-all",),
                      ("test-publication-2-other",)):
        selection = request(*artifacts)
        assert selection == "none", artifacts
        assert run(sha, selection=selection).returncode != 0 and not calls.read_text()
    for name in names:
        archive = root / "oci" / f"{name}.oci.tar"
        archive.rename(root / "missing")
        assert run(sha).returncode != 0 and not calls.read_text(), (name, calls.read_text())
        (root / "missing").rename(archive)
    last = root / "oci/worker.oci.tar"
    for part in (manifest, config, layer):
        pack(last, part["digest"].replace("sha256:", "blobs/sha256/"))
        result = run(sha, selection=request("test-publication-2-all"))
        assert result.returncode == 18 and not calls.read_text(), (part, result, calls.read_text())
    pack(last)
    print("PASS: a rejected final manifest, config or layer stops the full set before any registry write")
    for selected, count, excluded in (("worker", 1, "/envoy"), ("listener", 4, "-worker")):
        result = run(sha, selection=request(f"test-publication-2-{selected}"))
        assert result.returncode == 0 and calls.read_text().count("skopeo copy ") == count, result
        assert excluded not in calls.read_text(), calls.read_text()
    print("PASS: no publication intent or incomplete archive set makes zero writes; test families opt in separately")
    result = run(sha, selection=request("test-publication-2-all"))
    assert result.returncode == 0, result
    log = calls.read_text().splitlines()
    listener, loadtest, worker = ("ghcr.io/example/project/envoy", "ghcr.io/example/project/loadtest",
                                  "ghcr.io/example/project-worker")
    copies = [line for line in log if line.startswith("skopeo ")]
    assert len(copies) == len(names), copies
    for name, dest in zip(names, (f"{listener}@{digest}", f"{listener}@{digest}", f"{loadtest}@{digest}",
                                  f"{loadtest}@{digest}", f"{worker}:test-{sha}")):
        assert any(line.endswith(f"oci:{root}/{name}-oci docker://{dest}")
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
    jobs = yaml.safe_load((workflows / "release-ordered.yaml").read_text())["jobs"]
    assert "worker_publish" not in jobs, "npm and the worker still wait on separate runners"
    publish = jobs["publish"]
    assert publish["uses"] == "./.github/workflows/worker-image.yaml"
    assert "!cancelled()" in publish["if"], "a failed build must not skip unrelated npm publications"
    workflow = (workflows / "worker-image.yaml").read_text()
    reads = set(re.findall(r"fromJSON\(inputs\.builds\)\.([a-z_]+)\.", workflow))
    assert reads and reads <= set(publish["needs"]), reads
    worker = yaml.safe_load(workflow)["jobs"]["publish"]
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
    root = work / "npm-fence"
    scripts = root / ".github/scripts"
    scripts.mkdir(parents=True)
    journal = root / "writes"
    for name, body in (
        ("release-create.sh", '#!/bin/bash\nprintf "git %s\\n" "$*" >> "$WRITES"\n[[ $1 != --reserve || $RESERVE != refused ]]\n'),
        ("release-publish-npm.sh", '#!/bin/bash\nprintf "npm %s\\n" "$*" >> "$WRITES"\n'),
    ):
        script = scripts / name
        script.write_text(body)
        script.chmod(0o755)
    env = dict(os.environ, GITHUB_WORKSPACE=str(root), RUNNER_TEMP=str(root),
               WRITES=str(journal), PI_ENVOY="1.2.3", PI_LEGION="1.2.3", CLAUDE="1.2.3")
    for package in ("pi_envoy", "pi_legion", "claude_reservation"):
        step = by_id[package]["run"]
        journal.write_text("")
        blocked = subprocess.run(["bash", "-e", "-c", step], env=env | {"RESERVE": "refused"})
        assert blocked.returncode and "npm " not in journal.read_text(), (package, journal.read_text())
        journal.write_text("")
        subprocess.run(["bash", "-e", "-c", step], env=env | {"RESERVE": "accepted"}, check=True)
        writes = journal.read_text().splitlines()
        assert writes[0].startswith("git --reserve "), (package, writes)
        if package.startswith("pi_"):
            assert writes[1].startswith("npm "), (package, writes)
        else:
            for bundled in ("claude", "codex"):
                assert "steps.claude_reservation.outcome == 'success'" in by_id[bundled]["if"]
    assert "steps.claude_names.outcome == 'success'" in worker_condition
    assert all(f"steps.{step}." not in worker_condition for step in ("claude", "codex", "claude_release"))
    for name in ("pi_envoy", "pi_legion"):
        assert jobs[f"{name}_build"]["outputs"]["resolved_version"] == "${{ steps.version.outputs.version || steps.version.outputs.previous }}"
    assert order.index("worker_pair") < order.index("worker_layout") < order.index("worker_attest") < order.index("worker")
    assert order.index("worker") < order.index("legion_pair") < order.index("legion_attest")
    assert "steps.validated.outcome == 'success'" in by_id["worker_registry"]["if"]
    assert "steps.worker_archive.outcome == 'success'" in by_id["worker_layout"]["if"]
    assert "steps.worker_layout.outcome == 'success'" in by_id["worker_attest"]["if"]
    assert "steps.worker_attest.outcome == 'success'" in by_id["worker_reservation"]["if"]
    assert "steps.worker_reservation.outcome == 'success'" in by_id["worker"]["if"]
    assert "steps.worker.outcome == 'success'" in by_id["legion_pair"]["if"]
    [release] = [step for step in steps if step.get("name") == "Publish Legion"]
    assert "steps.legion_attest.outcome == 'success'" in release["if"]
    assert "steps.legion_release.outcome == 'success'" in by_id["worker_version"]["if"]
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
test "$1 $2 $3 $4" = "--complete-worker $WORKER_IMAGE $LEGION $RELEASE_DIGEST"
test -e "$GITHUB_WORKSPACE/released"
printf 'ready %s\\n' "$RELEASE_DIGEST" >> "$CALLS"
''')
    command(scripts, "release-create.sh", '''
if [ "$1" = --reserve ]; then
  test "$2" = "legion-v$LEGION"
  printf 'reserve %s\\n' "$2" >> "$CALLS"
else
  test "$1" = "legion-v$LEGION"
  grep -Fx "$(printf '`%s@%s`' "$WORKER_IMAGE" "$RELEASE_DIGEST")" "$2" >/dev/null
  touch "$GITHUB_WORKSPACE/released"
  printf 'released %s\\n' "$RELEASE_DIGEST" >> "$CALLS"
fi
''')
    env = dict(os.environ, PATH=f"{tools}:{os.environ['PATH']}", RUNNER_TEMP=str(root), GITHUB_WORKSPACE=str(root),
               GITHUB_SHA=sha, WORKER_IMAGE=image, WORKER_DIGEST=digest, RELEASE_DIGEST=digest, LEGION=version,
               GITHUB_OUTPUT=str(root / "outputs"), HELD_DIGEST="", CALLS=str(calls))

    def step(name, held=""):
        result = subprocess.run(["bash", "-e", "-c", steps[name]["run"]],
                                env=env | {"HELD_DIGEST": held},
                                cwd=root, capture_output=True, text=True)
        return result

    assert step("worker_version").returncode != 0
    assert not calls.exists()
    assert step("worker_reservation").returncode == 0
    assert step("worker").returncode == 0
    assets = root / "assets"
    assets.mkdir()
    (assets / "legion-linux-amd64.tar.gz").write_bytes(b"release fixture")
    assert step("legion_release").returncode == 0
    assert step("worker_version").returncode == 0
    commit_write = f"copy {local} docker://{image}:sha-{sha[:12]}"
    assert calls.read_text().splitlines() == [
        f"reserve legion-v{version}", commit_write, f"released {digest}", f"ready {digest}",
    ]
    calls.write_text("")
    assert step("worker", held=digest).returncode == 0
    assert not calls.read_text()
    assert f"digest={digest}" in (root / "outputs").read_text()
    print("PASS: worker version tags follow the completed release and reuse its held digest")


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


def publisher_inputs():
    [check] = [step["run"] for step in publish_steps("worker-image.yaml") if step.get("id") == "validated"]
    jobs = yaml.safe_load((workflows / "release-ordered.yaml").read_text())["jobs"]
    builds = {name: {"result": "success", "outputs": {}} for name in jobs["publish"]["needs"]}
    builds["source"]["outputs"] = {"current": "true"}
    builds["plan_legion"]["outputs"] = {"skip": "true", "previous": "35.4.1", "notes": "false"}
    for name in ("legion_build", "worker_image"):
        builds[name]["result"] = "skipped"
    for name in ("pi_envoy_build", "pi_legion_build", "claude_envoy_build"):
        builds[name]["outputs"] = {"skip": "true", "notes": "false", "resolved_version": "1.2.3"}

    def validate(ok, payload):
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", check],
                                env=dict(os.environ, GITHUB_REPOSITORY="example/project", BUILDS=json.dumps(payload)),
                                capture_output=True, text=True)
        assert (result.returncode == 0) == ok, (payload, result)

    validate(True, builds)
    builds["plan_legion"]["outputs"]["version"] = ""
    validate(True, builds)
    validate(False, {})
    validate(False, builds | {"worker_image": {"result": "success", "outputs": {}}})
    pair = {"pi_legion_version": "1.2.3", "pi_envoy_version": "1.2.3"}
    builds["plan_legion"]["outputs"].update(pair, skip="false", version="35.4.2")
    builds["legion_build"] = {"result": "success", "outputs": dict(pair, version="35.4.2", notes="false")}
    builds["worker_image"] = {"result": "success", "outputs": dict(pair, image="ghcr.io/example/project-worker",
                                                                    version="35.4.2", digest="sha256:" + "3" * 64)}
    builds["pi_legion_build"]["outputs"].update(skip="false", version="1.2.3")
    validate(True, builds)
    for name, job in builds.items():
        validate(False, {key: value for key, value in builds.items() if key != name})
        for field in job["outputs"]:
            if field == "resolved_version" and name == "claude_envoy_build":
                continue
            outputs = {key: value for key, value in job["outputs"].items() if key != field}
            validate(False, builds | {name: job | {"outputs": outputs}})
    validate(False, builds | {"worker_image": {"result": "success",
                   "outputs": builds["worker_image"]["outputs"] | {"image": "ghcr.io/other/project-worker"}}})
    for name in ("worker_image", "legion_build"):
        for field in (*pair, "version"):
            other = builds[name]["outputs"] | {field: "9.9.9"}
            validate(False, builds | {name: builds[name] | {"outputs": other}})
    print("PASS: skips may omit version; required version, image, source and plugin proofs fail closed")


def worker_cache():
    steps = yaml.safe_load((workflows / "release-ordered.yaml").read_text())["jobs"]["worker_image"]["steps"]
    [read_version] = [step for step in steps if step.get("id") == "image"]
    [export] = [step["with"] for step in steps if step.get("with", {}).get("outputs", "").startswith("type=oci,")]
    assert export.get("cache-to") == "type=inline" and "worker.oci.tar" in export["outputs"]
    assert export["cache-from"] == "${{ steps.image.outputs.cache_from }}"
    assert export["labels"].count("dev.legion.omp-version=") == 1
    root = work / "worker-cache"
    scripts = root / ".github/scripts"
    scripts.mkdir(parents=True)
    shutil.copy2(workflows.parent / "scripts/repo-paths.sh", scripts)
    (root / ".omp-pin").write_text("github:example/omp@1.2.3\n")
    docker = root / "docker"
    docker.write_text("""#!/bin/bash
test "$*" = "buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/example/project-worker:1.2.3" || exit 2
printf '%s\\n' "$PREVIOUS_DIGEST"
""")
    docker.chmod(0o755)
    output = root / "output"
    env = dict(os.environ, GITHUB_REPOSITORY="example/project", GITHUB_SHA="5" * 40,
               GITHUB_OUTPUT=str(output), PREVIOUS="1.2.3", VERSION="1.2.4",
               PATH=str(root) + ":" + os.environ["PATH"])
    for digest in ("sha256:" + "7" * 64, "registry did not return a digest"):
        output.write_text("")
        subprocess.run(["bash", "-e", "-c", read_version["run"]], cwd=root,
                       env=env | {"PREVIOUS_DIGEST": digest}, check=True)
        lines = output.read_text().splitlines()
        if digest.startswith("sha256:"):
            assert f"cache_from=type=registry,ref=ghcr.io/example/project-worker@{digest}" in lines, lines
        else:
            assert not any(line.startswith("cache_from=") for line in lines), lines
    print("PASS: the worker imports cache by published digest and builds when it cannot resolve the cache")


errors = []
for check in (combined_publication, worker_tags, latest_tag, writer_archive, worker_cache, publisher_inputs):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: npm releases precede signing, an older Listener release cannot move latest,"
      " and the legion-envoy release checksums merge-bot-check's archive for each Listener arch")
PY
