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
import subprocess
import json
import os
import sys

import yaml

workflows, work = map(Path, sys.argv[1:])
for filename, step_name, directory, assets in (
    ("release.yaml", "Publish Legion", "assets", {"legion-linux-amd64.tar.gz"}),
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

def publish_steps(name):
    return yaml.safe_load((workflows / name).read_text())["jobs"]["publish"]["steps"]


def plugin_pair():
    steps = publish_steps("release.yaml")
    [pair] = [step for step in steps if step.get("id") == "legion_pair"]
    [assets] = [step for step in steps if step.get("id") == "legion_assets"]
    assert "steps.legion_pair.outcome == 'success'" in assets["if"]
    env = dict(os.environ, ACCEPTED_PI_ENVOY="1.0.1", ACCEPTED_PI_LEGION="2.0.1",
               LEGION_PI_ENVOY="1.0.1", LEGION_PI_LEGION="2.0.1",
               WORKER_PI_ENVOY="1.0.1", WORKER_PI_LEGION="2.0.1")
    for key, name, want in (
        ("WORKER_PI_ENVOY", "worker_image", "1.0.1"),
        ("LEGION_PI_LEGION", "legion_build", "2.0.1"),
    ):
        result = subprocess.run(["bash", "-e", "-c", pair["run"]], env=env | {key: "9.9.9"},
                                capture_output=True, text=True)
        assert result.returncode and all(value in result.stderr for value in (name, want, "9.9.9")), result
    subprocess.run(["bash", "-e", "-c", pair["run"]], env=env, check=True)

def worker_publication():
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    root_steps = jobs["publish"]["steps"]
    root_ids = [step.get("id") for step in root_steps]
    assert root_ids.index("pi_envoy") < root_ids.index("worker")
    assert root_ids.index("pi_legion") < root_ids.index("worker")
    assert "worker_publish" not in jobs["publish"]["needs"]

    steps = publish_steps("worker-image.yaml")
    gate = next((step for step in steps if step.get("id") == "public_plugins"), None)
    assert gate is not None, "the worker signer can publish without checking the embedded npm versions"
    before = steps[:steps.index(gate)]
    assert not any(step.get("uses", "").startswith(("docker/login-action@", "actions/attest-build-provenance@")) for step in before)
    assert not any("skopeo" in step.get("run", "") or "imagetools create" in step.get("run", "") for step in before)
    writes = [step for step in steps if step.get("uses", "").startswith("actions/attest-build-provenance@")
              or "skopeo copy" in step.get("run", "") or "imagetools create" in step.get("run", "")]
    # These conditions keep GitHub's implicit success() check. A gate failure must block all writes.
    assert len(writes) == 3 and all(step["if"] == "steps.held.outputs.present != 'true'" for step in writes)
    assert set(jobs["worker_publish"]["needs"]) == {"worker_image", "pi_envoy_build", "pi_legion_build"}
    assert "if" not in jobs["worker_publish"], "worker publication must not depend on a changed package version"
    for name in ("pi_envoy", "pi_legion"):
        job = jobs[f"{name}_build"]
        assert not job.get("if"), "the version planner must run even when the package does not change"
        assert job["outputs"]["resolved_version"] == "${{ steps.version.outputs.version || steps.version.outputs.previous }}"
        assert jobs["worker_publish"]["with"][name.replace("_", "-")] == "${{ needs." + name + "_build.outputs.resolved_version }}"
        assert jobs["worker_publish"]["with"]["worker-" + name.replace("_", "-")] == (
            "${{ needs.worker_image.outputs." + name + "_version }}")

    bin_dir = work / "npm-bin"
    bin_dir.mkdir()
    curl = bin_dir / "curl"
    curl.write_text("""#!/bin/bash
set -eu
[[ $1 == --silent && $2 == --show-error && $3 == --max-time && $4 -gt 0 && $4 -le 300 ]]
echo "$9" >> "$HTTP_REQUESTS"
case "$9" in
  'https://registry.npmjs.org/@sjawhar%2fpi-envoy/1.0.1')
    printf '%s' '{"name":"@sjawhar/pi-envoy","version":"1.0.1"}' > "$6" ;;
  'https://registry.npmjs.org/@sjawhar%2fpi-legion/2.0.1')
    if [[ $MODE == missing || ( $MODE == delayed && ! -e "$HTTP_REQUESTS.waited" ) ]]; then
      printf 404; exit
    fi
    if [[ $MODE == wrong ]]; then
      printf '%s' '{"name":"@sjawhar/pi-legion","version":"2.0.2"}' > "$6"
    else
      printf '%s' '{"name":"@sjawhar/pi-legion","version":"2.0.1"}' > "$6"
    fi ;;
  *) exit 2 ;;
esac
printf 200
""")
    curl.chmod(0o755)
    bash_env = work / "simulate-registry-wait"
    bash_env.write_text('sleep() { touch "$HTTP_REQUESTS.waited"; (( SECONDS += $1 )); }\n')
    calls = work / "npm-http-requests"
    env = dict(os.environ, PATH=str(bin_dir) + ":" + os.environ["PATH"], BASH_ENV=str(bash_env),
               HTTP_REQUESTS=str(calls), PI_ENVOY="1.0.1", PI_LEGION="2.0.1",
               WORKER_PI_ENVOY="1.0.1", WORKER_PI_LEGION="2.0.1")
    def run(mode, **overrides):
        calls.write_text("")
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", gate["run"]],
                              env=env | {"MODE": mode} | overrides, capture_output=True, text=True)

    mismatch = run("public", WORKER_PI_ENVOY="1.0.2")
    assert mismatch.returncode == 1 and "1.0.2" in mismatch.stderr and "1.0.1" in mismatch.stderr
    assert not calls.read_text(), "a mismatched worker must not reach the registry"
    missing = run("missing")
    assert missing.returncode == 1 and "Timed out waiting for @sjawhar/pi-legion@2.0.1" in missing.stderr, missing
    assert "https://registry.npmjs.org/@sjawhar%2fpi-legion/2.0.1" in calls.read_text()
    wrong = run("wrong")
    assert wrong.returncode == 1 and "@sjawhar/pi-legion@2.0.1" in wrong.stderr, wrong
    for mode, reads in (("public", 2), ("delayed", 3)):
        (work / "npm-http-requests.waited").unlink(missing_ok=True)
        result = run(mode)
        assert result.returncode == 0 and len(calls.read_text().splitlines()) == reads, (result, calls.read_text())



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


errors = []
for check in (plugin_pair, worker_publication, latest_tag):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: the worker requires the public plugin pair, and an older Listener release cannot move latest")
PY
