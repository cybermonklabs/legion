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
          name) printf '"%s"\n' "$4" ;;
          dist.integrity)
            if [ "$STATE" = published ]; then printf '"%s"\n' "$INTEGRITY"; else echo '"sha512-different"'; fi ;;
          *) exit 2 ;;
        esac ;;
      missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
      offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
      crashed) echo 'npm error a failure with no JSON answer' >&2; exit 1 ;;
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
# Whether a package exists on npm: E404 alone answers false, and every other failure, one with no
# JSON answer included, answers nothing and fails.
for state in missing published offline crashed; do
  : > "$work/calls"
  set +e
  answer=$(run release-npm-package-exists.sh example 2>"$work/exists.err")
  rc=$?
  set -e
  case $state in
    missing) [ "$rc|$answer" = '0|false' ] ;;
    published) [ "$rc|$answer" = '0|true' ] ;;
    *)
      [ "$rc|$answer" = '1|' ]
      grep -qF 'so whether it exists is unknown' "$work/exists.err" ;;
  esac
  [ "$(<"$work/calls")" = 'view --json --prefer-online example name' ]
done
if run release-npm-package-exists.sh > /dev/null 2>&1; then exit 1; fi
echo 'PASS: a package reads as absent from npm only on E404 for its name'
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

python3 - "$script_dir/../workflows" "$work" "$script_dir" <<'PY'
from pathlib import Path
import subprocess
import json
import os
import sys

import yaml

workflows, work, scripts_dir = map(Path, sys.argv[1:])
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

def publish_steps(name):
    return yaml.safe_load((workflows / name).read_text())["jobs"]["publish"]["steps"]


def combined_publication():
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    assert "worker_publish" not in jobs, "npm and the worker still wait on separate runners"
    publish = jobs["publish"]
    assert publish["uses"] == "./.github/workflows/worker-image.yaml"
    assert set(publish["needs"]) == {"worker_image", "legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build"}
    assert "!cancelled()" in publish["if"], "a failed build must not skip unrelated npm publications"
    worker = yaml.safe_load((workflows / "worker-image.yaml").read_text())["jobs"]["publish"]
    assert worker["environment"]["name"] == "release"
    steps = worker["steps"]
    by_id = {step["id"]: step for step in steps if "id" in step}
    order = [step.get("id") for step in steps]
    for package in ("pi_envoy", "pi_legion", "claude", "codex"):
        assert order.index(package) < order.index("worker_pair")
        condition = by_id[package]["if"]
        assert "!cancelled()" in condition and ".worker_image." not in condition and ".legion_build." not in condition, condition
        if package.startswith("pi_"):
            assert f"steps.{package}.outcome == 'success'" in by_id["worker_pair"]["if"]
        else:
            assert f"steps.{package}.outcome == 'success'" in by_id["claude_release"]["if"]
    assert "steps.claude_release.outcome == 'success'" in by_id["worker_pair"]["if"]
    # The worker and Legion release whatever Pi Dispatch's publish does.
    pi_dispatch = by_id["pi_dispatch"]["if"]
    assert "!cancelled()" in pi_dispatch and ".worker_image." not in pi_dispatch and ".legion_build." not in pi_dispatch, pi_dispatch
    for step in ("worker_pair", "legion_pair"):
        assert "pi_dispatch" not in by_id[step]["if"] and "PI_DISPATCH" not in by_id[step]["run"], by_id[step]
    for name in ("pi_envoy", "pi_legion", "pi_dispatch"):
        assert jobs[f"{name}_build"]["outputs"]["resolved_version"] == "${{ steps.version.outputs.version || steps.version.outputs.previous }}"
    assert order.index("worker_pair") < order.index("worker_push") < order.index("worker_attest") < order.index("worker")
    assert order.index("worker") < order.index("legion_pair") < order.index("legion_attest")
    assert "steps.worker_pair.outcome == 'success'" in by_id["worker_registry"]["if"]
    assert "steps.worker_archive.outcome == 'success'" in by_id["worker_push"]["if"]
    assert "steps.worker_push.outcome == 'success'" in by_id["worker_attest"]["if"]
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


def pi_dispatch_first_version():
    """Publish Pi Dispatch publishes and creates the release only once npm knows the package: on
    E404 it says so and exits 0 having written nothing, and on any other npm failure it fails."""
    [step] = [s for s in publish_steps("worker-image.yaml") if s.get("name") == "Publish Pi Dispatch"]
    workspace = work / "pi-dispatch-workspace"
    scripts = workspace / ".github/scripts"
    scripts.mkdir(parents=True)
    (scripts / "release-npm-package-exists.sh").symlink_to((scripts_dir / "release-npm-package-exists.sh").resolve())
    calls = work / "pi-dispatch-calls"
    for name in ("release-publish-npm.sh", "release-create.sh"):
        (scripts / name).write_text(f'#!/usr/bin/env bash\nprintf \'%s\\n\' "{name} $*" >> "$CALLS"\n')
        (scripts / name).chmod(0o755)
    temp = work / "pi-dispatch-temp"
    tarball = temp / "packages/pi-dispatch-tarball/sjawhar-pi-dispatch-1.2.3.tgz"
    tarball.parent.mkdir(parents=True)
    tarball.write_text("packed")
    notes = temp / "notes/pi-dispatch-notes/release-notes.md"
    view = "view --json --prefer-online @sjawhar/pi-dispatch name"
    for state in ("missing", "published", "offline"):
        calls.write_text("")
        env = dict(os.environ, PATH=f"{work}/bin:{os.environ['PATH']}", GITHUB_WORKSPACE=str(workspace),
                   RUNNER_TEMP=str(temp), PI_DISPATCH="1.2.3", STATE=state, CALLS=str(calls))
        result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], env=env,
                                capture_output=True, text=True)
        written = calls.read_text().splitlines()
        if state == "missing":
            assert result.returncode == 0 and written == [view], (result, written)
            assert "::notice::" in result.stdout and "published by hand" in result.stdout and "1.2.3" in result.stdout, result
        elif state == "published":
            assert result.returncode == 0, result
            assert written == [view, f"release-publish-npm.sh @sjawhar/pi-dispatch 1.2.3 {tarball}",
                               f"release-create.sh pi-dispatch-v1.2.3 {notes} {tarball}"], written
        else:
            assert result.returncode != 0 and written == [view], (result, written)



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
for check in (combined_publication, pi_dispatch_first_version, latest_tag):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: npm releases precede signing, and an older Listener release cannot move latest")
PY
