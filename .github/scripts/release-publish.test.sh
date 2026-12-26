#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
unset OMP_SESSION_ID PI_SESSION_FILE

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
  'api repos/example/project/releases/tags/widget-v1.2.3')
    case "$STATE" in
      published) printf '{"draft":false,"assets":[{"name":"example.tgz"}]}\n' ;;
      incomplete) printf '{"draft":false,"assets":[]}\n' ;;
      missing) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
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
git init -q -b main "$work/repo"
git -C "$work/repo" config user.name "publication fixture"
git -C "$work/repo" config user.email "publication-fixture@example.invalid"
git -C "$work/repo" commit -q --allow-empty -m "release source"
sha=$(git -C "$work/repo" rev-parse HEAD)
git -C "$work/repo" commit -q --allow-empty -m "another source"
other_sha=$(git -C "$work/repo" rev-parse HEAD)
git clone -q --bare "$work/repo" "$work/origin.git"
git -C "$work/repo" remote add origin "$work/origin.git"
git -C "$work/origin.git" config user.name "publication fixture"
git -C "$work/origin.git" config user.email "publication-fixture@example.invalid"
for tag in widget-v1.2.3 "$provider"; do
  git -C "$work/origin.git" update-ref "refs/tags/$tag" "$sha"
  git -C "$work/repo" tag "$tag" "$sha"
done
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"
run() (
  local script=$1
  shift
  cd "$work/repo"
  env -u DEPLOY_KEY -u GIT_SSH_COMMAND PATH="$work/bin:$PATH" \
    GITHUB_REPOSITORY=example/project GITHUB_SHA="$sha" \
    RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-check" STATE="$state" CALLS="$work/calls" INTEGRITY="$integrity" \
    PROVIDER="$provider" HELD="$work/held" COPIED_SUMS="$work/copied-sums" \
    bash "$script_dir/$script" "$@"
)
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
    mapfile -t writes < <(grep '^release create ' "$work/calls")
    [ "${#writes[@]}" -eq 1 ]
    [ "${writes[0]}" = "release create widget-v1.2.3 --repo example/project --verify-tag --target $sha --title widget-v1.2.3 --notes-file $work/notes $work/example.tgz" ]
  else
    ! grep -qE '^(release create|publish) ' "$work/calls" || exit 1
  fi
done
for tag in widget-v1.2.3 "$provider"; do
  if [ "$tag" = "$provider" ]; then
    args=(--provider "$tag" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz")
    states=(provider-missing provider-partial)
  else
    args=("$tag" "$work/notes" "$work/example.tgz")
    states=(missing published)
  fi
  for kind in missing lightweight annotated; do
    git -C "$work/origin.git" update-ref -d "refs/tags/$tag"
    case $kind in
      lightweight) git -C "$work/origin.git" update-ref "refs/tags/$tag" "$other_sha" ;;
      annotated) git -C "$work/origin.git" tag -a "$tag" "$other_sha" -m "wrong source" ;;
    esac
    held=$(git -C "$work/origin.git" rev-parse -q --verify "refs/tags/$tag" || echo none)
    for state in "${states[@]}"; do
      : > "$work/calls"
      if run release-create.sh "${args[@]}"; then
        printf 'FAIL: %s remote tag allowed %s publication of %s\n' "$kind" "$state" "$tag" >&2
        exit 1
      fi
      [ ! -s "$work/calls" ]
      [ "$(git -C "$work/origin.git" rev-parse -q --verify "refs/tags/$tag" || echo none)" = "$held" ]
    done
  done
  git -C "$work/origin.git" update-ref -d "refs/tags/$tag"
  git -C "$work/origin.git" tag -a "$tag" "$sha" -m "reserved source"
done
state=published
: > "$work/calls"
annotated=$(git -C "$work/origin.git" rev-parse refs/tags/widget-v1.2.3)
run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz"
! grep -q '^release ' "$work/calls" || exit 1
[ "$(git -C "$work/origin.git" rev-parse refs/tags/widget-v1.2.3)" = "$annotated" ]
git -C "$work/repo" remote set-url origin "$work/unreachable.git"
: > "$work/calls"
if run release-create.sh widget-v1.2.3 "$work/notes" "$work/example.tgz"; then exit 1; fi
[ ! -s "$work/calls" ]
git -C "$work/repo" remote set-url origin "$work/origin.git"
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


def reservation_gates():
    root = work / "gates"
    scripts = root / ".github/scripts"
    scripts.mkdir(parents=True)
    bin_dir = root / "bin"
    bin_dir.mkdir()
    for path, event in (
        (scripts / "release-push.sh", 'reserve "$2"'),
        (scripts / "release-create.sh", '[ "$1" != --provider ] || shift; release "$1"'),
        (scripts / "release-publish-npm.sh", 'npm "$1" "$2"'),
        (scripts / "release-registry-image.sh", ""),
        (bin_dir / "docker", '[ "$3" != create ] || for a; do [ "$p" != --tag ] || image "$a"; p=$a; done'),
        (bin_dir / "skopeo", ""),
    ):
        path.write_text(
            '#!/usr/bin/env bash\n'
            'reserve() { echo "reserve $1" >> "$EVENTS"; [ "$1" != "${REFUSED:-}" ]; }\n'
            'release() { echo "publish $1" >> "$EVENTS"; }\n'
            'npm() { local name=${1#@sjawhar/}; echo "publish ${name/codex/claude}-v$2" >> "$EVENTS"; }\n'
            'image() { case $1 in */listener:$VERSION) echo "publish legion-envoy-v$VERSION" ;;\n'
            '  */worker:$LEGION) echo "publish legion-v$LEGION" ;; esac >> "$EVENTS"; }\n'
            'p=\n'
            f'{event}\n'
        )
        path.chmod(0o755)
    (root / "assets").mkdir()
    (root / "assets/legion-linux-amd64.tar.gz").write_text("legion")
    (root / "assets/dispatch-grant.json").write_text("grant")
    (root / "infra-assets").mkdir()
    (root / "infra-assets/envoy-infra-linux-amd64.tar.gz").write_text("infra")
    events = root / "events"
    versions = {"PI_ENVOY": "1.0.1", "PI_LEGION": "2.0.1", "CLAUDE": "3.0.1", "LEGION": "4.0.1",
                "VERSION": "5.0.1", "AWS_VERSION": "7.36.0-infra8591.1", "ACCEPTED_PI_ENVOY": "1.0.1", "ACCEPTED_PI_LEGION": "2.0.1"}
    env = dict(os.environ, **versions, PATH=f"{bin_dir}:{os.environ['PATH']}", EVENTS=str(events),
               GITHUB_WORKSPACE=str(root), RUNNER_TEMP=str(root), GITHUB_REPOSITORY="example/project",
               GITHUB_SHA="8" * 40, GITHUB_OUTPUT=str(root / "output"), DIGEST="sha256:" + "8" * 64,
               WORKER_IMAGE="example.invalid/worker", WORKER_DIGEST="sha256:" + "8" * 64, PRESENT="true",
               IMAGE="example.invalid/listener")
    publishes = re.compile(r"release-create\.sh|release-publish-npm\.sh|release-push\.sh\" reserve-tag|:\$(LEGION|VERSION)\b")

    def holds(condition, outcomes, inputs):
        text = str(condition).strip().removeprefix("${{").removesuffix("}}")
        status = "cancelled()" in text or "always()" in text

        def value(match):
            path = match.group(0)
            if path.startswith("steps.") and path.endswith(".outcome"):
                return repr(outcomes.get(path.split(".")[1], "skipped"))
            if path.startswith("env."):
                return repr(versions.get(path[4:], ""))
            if path.endswith(".result"):
                return "'success'"
            return repr(inputs.get(path, ""))

        text = re.sub(r"(fromJSON\(inputs\.builds\)|steps|env|inputs)(\.[\w-]+)+", value, text)
        text = text.replace("!cancelled()", "True").replace("&&", " and ").replace("||", " or ")
        return status, bool(eval(text, {}, {}))

    workflows_under_test = (
        ("worker-image.yaml", {}, {"pi-envoy-v1.0.1", "pi-legion-v2.0.1", "claude-envoy-v3.0.1", "legion-v4.0.1"}),
        ("release-envoy-listener.yaml", {"inputs.version": "5.0.1"}, {"legion-envoy-v5.0.1"}),
        ("release-envoy-infra.yaml", {"inputs.infra_version": "5.0.1", "inputs.provider_identity": "f" * 64},
         {"envoy-infra-v5.0.1", "envoy-infra-aws-v7.36.0-infra8591.1"}),
    )
    for name, inputs, expected in workflows_under_test:
        steps = publish_steps(name)

        def run(refused):
            events.write_text("")
            outcomes, failed = {}, False
            for index, step in enumerate(steps):
                condition = step.get("if")
                status, met = holds(condition, outcomes, inputs) if condition is not None else (False, True)
                if not met or (failed and not status):
                    outcome = "skipped"
                else:
                    outcome = "success"
                    body = step.get("run", "")
                    if publishes.search(body):
                        step_env = env | {"REFUSED": refused or ""} | {
                            k: str(v) for k, v in step.get("env", {}).items() if "${{" not in str(v)
                        }
                        result = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", body],
                                                cwd=root, env=step_env)
                        if result.returncode:
                            outcome, failed = "failure", True
                outcomes[step.get("id", f"#{index}")] = outcome
            return events.read_text().splitlines()

        happy = run(None)
        published = [line.split()[1] for line in happy if line.startswith("publish ")]
        assert set(published) == expected, (name, happy)
        for position, line in enumerate(happy):
            if line.startswith("publish "):
                assert f"reserve {line.split()[1]}" in happy[:position], (name, "published before reservation", line, happy)
        for tag in sorted(set(published)):
            refused = run(tag)
            assert f"publish {tag}" not in refused, (name, "published after a refused reservation", tag, refused)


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


errors = []
for check in (reservation_gates, combined_publication, latest_tag, writer_archive):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: npm releases precede signing, an older Listener release cannot move latest,"
      " and the legion-envoy release checksums merge-bot-check's archive for each Listener arch")
PY
