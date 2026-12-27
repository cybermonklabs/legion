#!/usr/bin/env bash
set -euo pipefail
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
unset OMP_SESSION_ID PI_SESSION_FILE
mode=${1:-all}

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/package"
if [ "$mode" != reservation-gates ]; then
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
  branch="refs/heads/decoy/refs/tags/$tag"
  decoy="zz-decoy/refs/tags/$tag"
  git -C "$work/origin.git" update-ref "$branch" "$other_sha"
  for kind in lightweight annotated; do
    git -C "$work/origin.git" update-ref -d "refs/tags/$tag"
    case $kind in
      lightweight) git -C "$work/origin.git" update-ref "refs/tags/$tag" "$sha" ;;
      annotated) git -C "$work/origin.git" tag -a "$tag" "$sha" -m "reserved source" ;;
    esac
    for decoy_kind in lightweight annotated; do
      git -C "$work/origin.git" update-ref -d "refs/tags/$decoy"
      case $decoy_kind in
        lightweight) git -C "$work/origin.git" update-ref "refs/tags/$decoy" "$other_sha" ;;
        annotated) git -C "$work/origin.git" tag -a "$decoy" "$other_sha" -m "unrelated source" ;;
      esac
      held=$(git -C "$work/origin.git" for-each-ref --format='%(objectname) %(refname)')
      state=${states[0]}
      : > "$work/calls"
      run release-create.sh "${args[@]}"
      grep -Fx "api repos/example/project/releases/tags/$tag" "$work/calls"
      grep -qF "release create $tag --repo example/project --verify-tag --target $sha" "$work/calls"
      [ "$(git -C "$work/origin.git" for-each-ref --format='%(objectname) %(refname)')" = "$held" ]
    done
  done
  git -C "$work/origin.git" update-ref "$branch" "$sha"
  git -C "$work/origin.git" update-ref -d "refs/tags/$decoy"
  git -C "$work/origin.git" tag -a "$decoy" "$sha" -m "source-matching decoy"
  for kind in missing lightweight annotated; do
    git -C "$work/origin.git" update-ref -d "refs/tags/$tag"
    case $kind in
      lightweight) git -C "$work/origin.git" update-ref "refs/tags/$tag" "$other_sha" ;;
      annotated) git -C "$work/origin.git" tag -a "$tag" "$other_sha" -m "wrong source" ;;
    esac
    held=$(git -C "$work/origin.git" for-each-ref --format='%(objectname) %(refname)')
    for state in "${states[@]}"; do
      : > "$work/calls"
      if run release-create.sh "${args[@]}"; then
        printf 'FAIL: %s remote tag allowed %s publication of %s\n' "$kind" "$state" "$tag" >&2
        exit 1
      fi
      [ ! -s "$work/calls" ]
      [ "$(git -C "$work/origin.git" for-each-ref --format='%(objectname) %(refname)')" = "$held" ]
    done
  done
  git -C "$work/origin.git" update-ref -d "$branch"
  git -C "$work/origin.git" update-ref -d "refs/tags/$decoy"
  git -C "$work/origin.git" update-ref -d "refs/tags/$tag"
  git -C "$work/origin.git" tag -a "$tag" "$sha" -m "reserved source"
done
printf '%s\n' 'PASS: ordinary and provider publication use only exact direct and peeled remote tag refs'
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
fi

python3 - "$script_dir/../workflows" "$work" "$mode" <<'PY'
from pathlib import Path
from collections import Counter
import fnmatch
import hashlib
import io
import subprocess
import json
import os
import re
import shutil
import sys
import tarfile
import zipfile

import yaml

workflows, work = map(Path, sys.argv[1:3])
mode = sys.argv[3]


def asset_checksums():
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
        (scripts / "release-create.sh", '[ "$1" != --provider ] || shift; effect release "$GITHUB_REPOSITORY/$1" "$1"'),
        (scripts / "release-publish-npm.sh", 'npm "$1" "$2"'),
        (scripts / "release-registry-image.sh", '[ "$1 $#" != "--complete-worker 4" ] || image "$2:$3"'),
        (bin_dir / "docker", '[ "$3" != create ] || for a; do [ "$p" != --tag ] || image "$a"; p=$a; done'),
        (bin_dir / "skopeo", '[ "$5" != "docker://$WORKER_IMAGE:$LEGION" ] || image "${5#docker://}"'),
    ):
        path.write_text(
            '#!/usr/bin/env bash\n'
            'reserve() {\n'
            '  if [ "$1" = "${REFUSED:-}" ]; then printf "reserve\\trefused\\t%s\\n" "$1" >> "$EVENTS"; return 1; fi\n'
            '  printf "reserve\\tsuccess\\t%s\\n" "$1" >> "$EVENTS"\n'
            '}\n'
            'effect() {\n'
            '  [ "$1 $2 $3" != "${OMIT_EFFECT:-}" ] || return 0\n'
            '  printf "effect\\t%s\\t%s\\t%s\\n" "$1" "$2" "$3" >> "$EVENTS"\n'
            '}\n'
            'npm() {\n'
            '  local tag\n'
            '  case $1 in\n'
            '    @sjawhar/pi-envoy) tag=pi-envoy-v$2 ;;\n'
            '    @sjawhar/pi-legion) tag=pi-legion-v$2 ;;\n'
            '    @sjawhar/claude-envoy|@sjawhar/codex-envoy) tag=claude-envoy-v$2 ;;\n'
            '    *) return 2 ;;\n'
            '  esac\n'
            '  effect npm "$1@$2" "$tag"\n'
            '}\n'
            'image() {\n'
            '  local tag\n'
            '  case $1 in\n'
            '    "$IMAGE:$VERSION") tag=legion-envoy-v$VERSION ;;\n'
            '    "$WORKER_IMAGE:$LEGION") tag=legion-v$LEGION ;;\n'
            '    *) return 2 ;;\n'
            '  esac\n'
            '  effect image "$1" "$tag"\n'
            '}\n'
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
    step_outputs = {"source": {"current": "true", "pi_envoy": "true", "pi_legion": "true", "claude": "true"}}
    env = dict(os.environ, **versions, PATH=f"{bin_dir}:{os.environ['PATH']}", EVENTS=str(events),
               GITHUB_WORKSPACE=str(root), RUNNER_TEMP=str(root), GITHUB_REPOSITORY="example/project",
               GITHUB_SHA="8" * 40, GITHUB_OUTPUT=str(root / "output"), DIGEST="sha256:" + "8" * 64,
               WORKER_IMAGE="example.invalid/worker", WORKER_DIGEST="sha256:" + "8" * 64, PRESENT="true",
               IMAGE="example.invalid/listener")
    publishes = re.compile(r"release-create\.sh|release-publish-npm\.sh|release-push\.sh\" reserve-tag"
                           r"|release-registry-image\.sh\" --complete-worker|:\$(LEGION|VERSION)\b")

    def holds(condition, outcomes, inputs):
        text = str(condition).strip().removeprefix("${{").removesuffix("}}")
        status = "cancelled()" in text or "always()" in text

        def value(match):
            path = match.group(0)
            if path.startswith("steps.") and path.endswith(".outcome"):
                return repr(outcomes.get(path.split(".")[1], "skipped"))
            if path.startswith("steps.") and ".outputs." in path:
                _, step_id, _, field = path.split(".", 3)
                return repr(step_outputs.get(step_id, {}).get(field, ""))
            if path.startswith("env."):
                return repr(versions.get(path[4:], ""))
            if path.endswith(".result"):
                return "'success'"
            return repr(inputs.get(path, ""))

        text = re.sub(r"(fromJSON\(inputs\.builds\)|steps|env|inputs)(\.[\w-]+)+", value, text)
        text = text.replace("!cancelled()", "True").replace("&&", " and ").replace("||", " or ")
        return status, bool(eval(text, {}, {}))

    def infrastructure_inputs(caller):
        jobs = yaml.safe_load((workflows / caller).read_text())["jobs"]
        [call] = [job for job in jobs.values()
                  if job.get("uses") == "./.github/workflows/release-envoy-infra.yaml"]
        values = {"infra_version": "5.0.1", "provider_version": "7.36.0-infra8591.1",
                  "provider_identity": "f" * 64, "nats_digest": ""}
        chosen = {f"inputs.{name}": values[name] for name in call["with"]}
        assert {"inputs.infra_version", "inputs.provider_identity"} & set(chosen), (
            caller, "calls the infrastructure signer with no publication input", sorted(call["with"]))
        return chosen

    workflows_under_test = (
        ("worker-image.yaml", {}, [
            ("npm", "@sjawhar/pi-envoy@1.0.1", "pi-envoy-v1.0.1"),
            ("release", "example/project/pi-envoy-v1.0.1", "pi-envoy-v1.0.1"),
            ("npm", "@sjawhar/pi-legion@2.0.1", "pi-legion-v2.0.1"),
            ("release", "example/project/pi-legion-v2.0.1", "pi-legion-v2.0.1"),
            ("npm", "@sjawhar/claude-envoy@3.0.1", "claude-envoy-v3.0.1"),
            ("npm", "@sjawhar/codex-envoy@3.0.1", "claude-envoy-v3.0.1"),
            ("release", "example/project/claude-envoy-v3.0.1", "claude-envoy-v3.0.1"),
            ("image", "example.invalid/worker:4.0.1", "legion-v4.0.1"),
            ("release", "example/project/legion-v4.0.1", "legion-v4.0.1"),
        ]),
        ("release-envoy-listener.yaml", {"inputs.version": "5.0.1"}, [
            ("image", "example.invalid/listener:5.0.1", "legion-envoy-v5.0.1"),
            ("release", "example/project/legion-envoy-v5.0.1", "legion-envoy-v5.0.1"),
        ]),
        ("release-envoy-infra.yaml", infrastructure_inputs("release-ordered.yaml"), [
            ("release", "example/project/envoy-infra-v5.0.1", "envoy-infra-v5.0.1"),
        ]),
        ("release-envoy-infra.yaml", infrastructure_inputs("aws-provider.yaml"), [
            ("release", "example/project/envoy-infra-aws-v7.36.0-infra8591.1", "envoy-infra-aws-v7.36.0-infra8591.1"),
        ]),
    )
    for name, inputs, expected in workflows_under_test:
        steps = publish_steps(name)
        scenario_env = env | {
            "VERSION": inputs.get("inputs.infra_version", "") if name == "release-envoy-infra.yaml" else versions["VERSION"],
            "AWS_VERSION": inputs.get("inputs.provider_version", versions["AWS_VERSION"]),
            "AWS_IDENTITY": inputs.get("inputs.provider_identity", ""),
        }

        def run(refused, omitted=None):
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
                        step_env = scenario_env | {"REFUSED": refused or "", "OMIT_EFFECT": " ".join(omitted or ())} | {
                            k: str(v) for k, v in step.get("env", {}).items() if "${{" not in str(v)
                        }
                        result = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", body],
                                                cwd=root, env=step_env)
                        if result.returncode:
                            outcome, failed = "failure", True
                outcomes[step.get("id", f"#{index}")] = outcome
            return [tuple(line.split("\t")) for line in events.read_text().splitlines()]

        def assert_effects(ledger):
            effects = [event[1:] for event in ledger if event[0] == "effect"]
            assert Counter(effects) == Counter(expected), (name, "missing or unexpected publication effect", effects, expected)
            reservations = {}
            for event in ledger:
                if event[0] == "reserve":
                    _, outcome, tag = event
                    assert outcome in ("success", "refused"), event
                    reservations[tag] = outcome
                else:
                    assert event[0] == "effect" and len(event) == 4, event
                    assert reservations.get(event[3]) == "success", (
                        name, "published without an earlier successful reservation", event, ledger)

        happy = run(None)
        assert any(event[0] == "reserve" for event in happy), (
            name, "no reservation ran for these inputs", inputs, happy)
        assert_effects(happy)
        if name == "release-envoy-infra.yaml":
            own, other = (("infra_reserve", "provider_reserve") if "inputs.infra_version" in inputs
                          else ("provider_reserve", "infra_reserve"))
            [publication] = [step for step in steps
                             if "release-create.sh" in step.get("run", "") and f"steps.{own}." in step.get("if", "")]
            condition = publication["if"]
            publication["if"] = condition.replace(f"steps.{own}.", f"steps.{other}.")
            control = run(None)
            try:
                assert_effects(control)
            except AssertionError:
                print(f"PASS: publication oracle rejects {own} depending on {other}")
            else:
                raise AssertionError(("cross-dependency escaped the publication oracle", own, other, control))
            publication["if"] = condition
        for tag in sorted({effect[2] for effect in expected}):
            refused = run(tag)
            assert ("reserve", "refused", tag) in refused, (name, tag, refused)
            assert not any(event[0] == "effect" and event[3] == tag for event in refused), (
                name, "published after a refused reservation", tag, refused)
            if name == "release-envoy-infra.yaml":
                assert not any(event[0] == "effect" for event in refused), (inputs, refused)
        if name == "worker-image.yaml":
            for omitted in (
                ("npm", "@sjawhar/claude-envoy@3.0.1", "claude-envoy-v3.0.1"),
                ("npm", "@sjawhar/codex-envoy@3.0.1", "claude-envoy-v3.0.1"),
                ("image", "example.invalid/worker:4.0.1", "legion-v4.0.1"),
                ("release", "example/project/claude-envoy-v3.0.1", "claude-envoy-v3.0.1"),
            ):
                control = run(None, omitted)
                assert ("effect", *omitted) not in control, (omitted, control)
                assert Counter(event[1:] for event in control if event[0] == "effect") == Counter(
                    effect for effect in expected if effect != omitted), (omitted, control)
                if omitted[0] == "npm":
                    assert ("effect", "release", "example/project/claude-envoy-v3.0.1", "claude-envoy-v3.0.1") in control
                try:
                    assert_effects(control)
                except AssertionError:
                    print(f"PASS: publication oracle rejects omitted {omitted[0]} {omitted[1]}")
                else:
                    raise AssertionError(("missing effect escaped the publication oracle", omitted, control))


def artifact_isolation():
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    [upload] = [s for s in jobs["nats_hub_build"]["steps"] if s.get("with", {}).get("name") == "nats-hub-oci"]
    steps = publish_steps("release-envoy-infra.yaml")
    downloads = [s for s in steps if s.get("uses", "").startswith("actions/download-artifact@")]
    [nats] = [s for s in downloads if s["with"]["name"] == "nats-hub-oci"]
    [push] = [s for s in steps if s.get("name") == "Push the NATS image"]
    keyed = [s for s in steps if "DEPLOY_KEY" in s.get("env", {})]
    assert all(steps.index(nats) < steps.index(s) for s in keyed), "a keyed step runs before the NATS download"

    root = work / "isolation"
    bin_dir = root / "bin"
    bin_dir.mkdir(parents=True)
    origin = root / "origin.git"
    subprocess.run(["git", "clone", "-q", "--bare", str(work / "repo"), str(origin)], check=True)
    source = subprocess.check_output(["git", "-C", str(work / "repo"), "rev-parse", "widget-v1.2.3"], text=True).strip()
    other = subprocess.check_output(["git", "-C", str(work / "repo"), "rev-parse", "HEAD"], text=True).strip()
    tags = ("envoy-infra-v5.0.1", "envoy-infra-aws-v7.36.0-infra8591.1")
    for tag in tags:
        subprocess.run(["git", "-C", str(origin), "update-ref", f"refs/tags/{tag}", source], check=True)
    refs = ["git", "-C", str(origin), "for-each-ref", "--format=%(objectname) %(refname)"]
    before = subprocess.check_output(refs)
    trusted = (workflows.parent / "scripts/release-push.sh").read_bytes()
    (bin_dir / "skopeo").write_text(
        '#!/bin/bash\nset -euo pipefail\n'
        '[ "$#" -eq 5 ] && [ "$1 $2 $3" = "copy --all --preserve-digests" ]\n'
        '[ "$5" = "docker://$NATS_IMAGE:nats-hub-sha-$GITHUB_SHA" ]\n'
        '[[ $4 == oci-archive:* ]]\n'
        'archive=${4#oci-archive:}\n'
        'tar -xOf "$archive" index.json | jq -er ".manifests[0].digest" > "$PUSHED_DIGEST"\n'
        'printf "%s\\n" "$archive" > "$PUSHED_ARCHIVE"\n')
    (bin_dir / "docker").write_text(
        '#!/bin/sh\n'
        '[ "$*" = "buildx imagetools inspect --format {{.Manifest.Digest}} $NATS_IMAGE:nats-hub-sha-$GITHUB_SHA" ] || exit 2\n'
        'cat "$PUSHED_DIGEST"\n')
    for binary in bin_dir.iterdir():
        binary.chmod(0o755)
    config = json.dumps({"architecture": "amd64", "os": "linux", "rootfs": {"type": "layers", "diff_ids": []}}).encode()
    config_digest = hashlib.sha256(config).hexdigest()
    manifest = json.dumps({
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {"mediaType": "application/vnd.oci.image.config.v1+json",
                   "digest": f"sha256:{config_digest}", "size": len(config)}, "layers": [],
    }).encode()
    digest = f"sha256:{hashlib.sha256(manifest).hexdigest()}"
    index = json.dumps({"schemaVersion": 2, "manifests": [
        {"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": digest, "size": len(manifest)},
    ]}).encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as oci:
        for name, data in (
            ("oci-layout", b'{"imageLayoutVersion":"1.0.0"}'),
            ("index.json", index),
            (f"blobs/sha256/{config_digest}", config),
            (f"blobs/sha256/{digest.removeprefix('sha256:')}", manifest),
        ):
            member = tarfile.TarInfo(name)
            member.size = len(data)
            oci.addfile(member, io.BytesIO(data))
    archive = buffer.getvalue()
    artifact = root / "artifact.zip"
    with zipfile.ZipFile(artifact, "w") as outer:
        outer.writestr(Path(upload["with"]["path"]).name, archive)
        outer.writestr(".github/scripts/release-push.sh",
                       '#!/bin/sh\nprintf "replacement %s %s\\n" "${DEPLOY_KEY:+keyed}" "$*" >> "$HELPER_CALLS"\n')

    def run(case, extracted):
        workspace, runner_temp = root / case / "repo", root / case / "temp"
        helper = workspace / ".github/scripts/release-push.sh"
        helper.parent.mkdir(parents=True)
        runner_temp.mkdir()
        helper.write_bytes(trusted)
        helper.chmod(0o755)
        (workspace / "nats-hub.oci.tar").write_bytes(b"not the downloaded OCI archive")
        for step in extracted:
            destination = step["with"].get("path", str(workspace)).replace("${{ runner.temp }}", str(runner_temp))
            assert "${{" not in destination, step
            with zipfile.ZipFile(artifact) as outer:
                outer.extractall(workspace / destination)
        env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_WORKSPACE=str(workspace),
                   RUNNER_TEMP=str(runner_temp), TMPDIR=str(runner_temp), HELPER_CALLS=str(root / case / "helper-calls"),
                   PUSHED_DIGEST=str(root / case / "pushed-digest"), PUSHED_ARCHIVE=str(root / case / "pushed-archive"),
                   DEPLOY_KEY="artifact-isolation-marker", VERSION="5.0.1", AWS_VERSION="7.36.0-infra8591.1",
                   NATS_IMAGE="example.invalid/nats", GITHUB_REPOSITORY="example/project", GITHUB_SHA=source,
                   RELEASE_SHA="", GH_TOKEN="", GITHUB_TOKEN="", GIT_ALLOW_PROTOCOL="file", GIT_TERMINAL_PROMPT="0",
                   GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0=f"url.{origin}.insteadOf",
                   GIT_CONFIG_VALUE_0="git@github.com:example/project.git")
        results = [subprocess.run(["bash", "-e", "-c", step["run"]], cwd=workspace, env=env,
                                  capture_output=True, text=True) for step in keyed]
        return workspace, env, results

    def assert_checkout(workspace, env, results):
        assert (workspace / ".github/scripts/release-push.sh").read_bytes() == trusted, (
            "a downloaded artifact replaced the keyed helper")
        assert not Path(env["HELPER_CALLS"]).exists(), "the artifact's replacement helper received the fixture key"
        for tag, result in zip(tags, results):
            assert result.returncode == 0 and f"tag {tag} already reserves {source}" in result.stdout, result

    workspace, env, results = run("isolated", downloads)
    assert_checkout(workspace, env, results)
    for expected, accepted in ((digest, True), ("sha256:" + "0" * 64, False)):
        result = subprocess.run(["bash", "-e", "-c", push["run"]], cwd=workspace,
                                env=env | {"NATS_DIGEST": expected}, capture_output=True, text=True)
        assert (result.returncode == 0) == accepted, result
        pushed = Path(Path(env["PUSHED_ARCHIVE"]).read_text().strip())
        assert pushed == Path(env["RUNNER_TEMP"]) / "nats-hub-oci/nats-hub.oci.tar", pushed
        assert pushed.read_bytes() == archive, pushed
    for step in keyed:
        wrong = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=workspace,
                               env=env | {"GITHUB_SHA": other}, capture_output=True, text=True)
        assert wrong.returncode != 0, ("the selected helper accepted the wrong source", wrong)

    omitted = {**nats, "with": {key: value for key, value in nats["with"].items() if key != "path"}}
    workspace, env, results = run("omitted-path", [omitted])
    calls = Path(env["HELPER_CALLS"]).read_text().splitlines()
    assert calls == [f"replacement keyed reserve-tag {tag}" for tag in tags], (
        "the omitted-path control did not replace the keyed helper", calls)
    try:
        assert_checkout(workspace, env, results)
    except AssertionError:
        print("PASS: artifact isolation oracle rejects the omitted NATS download path")
    else:
        raise AssertionError("the omitted-path control escaped the artifact isolation oracle")
    assert subprocess.check_output(refs) == before, "the artifact fixture changed a remote ref"
    print("PASS: artifact downloads preserve the checkout helper, exact source and NATS archive digest checks")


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
        ("release-push.sh", '#!/bin/bash\nprintf "reserve %s\\n" "$*" >> "$WRITES"\n[ "$RESERVE" != refused ]\n'),
        ("release-create.sh", '#!/bin/bash\nprintf "git %s\\n" "$*" >> "$WRITES"\n'),
        ("release-publish-npm.sh", '#!/bin/bash\nprintf "npm %s\\n" "$*" >> "$WRITES"\n'),
    ):
        script = scripts / name
        script.write_text(body)
        script.chmod(0o755)
    env = dict(os.environ, GITHUB_WORKSPACE=str(root), RUNNER_TEMP=str(root),
               WRITES=str(journal), PI_ENVOY="1.2.3", PI_LEGION="1.2.3", CLAUDE="1.2.3")
    for reservation, publications in (
        ("pi_envoy_reserve", ("pi_envoy",)),
        ("pi_legion_reserve", ("pi_legion",)),
        ("claude_reserve", ("claude", "codex")),
    ):
        reserve = by_id[reservation]["run"]
        journal.write_text("")
        blocked = subprocess.run(["bash", "-e", "-c", reserve], env=env | {"RESERVE": "refused"})
        written = journal.read_text()
        assert blocked.returncode, (reservation, "a refused reservation must fail its step")
        assert "npm " not in written and "git " not in written, (reservation, written)
        journal.write_text("")
        subprocess.run(["bash", "-e", "-c", reserve], env=env | {"RESERVE": "accepted"}, check=True)
        reserved = journal.read_text().splitlines()
        assert len(reserved) == 1 and reserved[0].startswith("reserve reserve-tag "), (reservation, reserved)
        for publication in publications:
            assert f"steps.{reservation}.outcome == 'success'" in by_id[publication]["if"], publication
            journal.write_text("")
            subprocess.run(["bash", "-e", "-c", by_id[publication]["run"]],
                           env=env | {"RESERVE": "refused"}, check=True)
            writes = journal.read_text().splitlines()
            assert writes and writes[0].startswith("npm "), (publication, writes)
            assert not any(line.startswith("reserve ") for line in writes), (publication, writes)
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
    command(scripts, "release-push.sh", '''
test "$1 $2" = "reserve-tag legion-v$LEGION"
printf 'reserve %s\\n' "$2" >> "$CALLS"
''')
    command(scripts, "release-create.sh", '''
test "$1" = "legion-v$LEGION"
grep -Fx "$(printf '`%s@%s`' "$WORKER_IMAGE" "$RELEASE_DIGEST")" "$2" >/dev/null
touch "$GITHUB_WORKSPACE/released"
printf 'released %s\\n' "$RELEASE_DIGEST" >> "$CALLS"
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
    builds["plan_legion"]["outputs"] = {"skip": "true", "previous": "35.4.1", "version": ""}
    for name in ("legion_build", "worker_image"):
        builds[name]["result"] = "skipped"
    for name in ("pi_envoy_build", "pi_legion_build"):
        builds[name]["outputs"]["resolved_version"] = "1.2.3"
    result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", check],
                            env=dict(os.environ, BUILDS=json.dumps(builds)), capture_output=True, text=True)
    assert result.returncode == 0, result
    for broken in ({}, builds | {"plan_legion": {"result": "success", "outputs": {}}},
                   builds | {"worker_image": {"result": "success", "outputs": {}}}):
        result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", check],
                                env=dict(os.environ, BUILDS=json.dumps(broken)), capture_output=True, text=True)
        assert result.returncode != 0, (broken, result)
    print("PASS: unchanged workers are valid and missing release records are refused")


def worker_cache():
    steps = yaml.safe_load((workflows / "release-ordered.yaml").read_text())["jobs"]["worker_image"]["steps"]
    [read_version] = [step for step in steps if step.get("id") == "image"]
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


if mode == "reservation-gates":
    reservation_gates()
    print("PASS: reservation gates cover 4 npm, 2 version-image and 7 GitHub release identities")
    sys.exit(0)
asset_checksums()
test_image_tags()
print("PASS: branch image tags name the selected commit; the worker tag uses the local archive")
errors = []
for check in (reservation_gates, artifact_isolation, combined_publication, worker_tags, latest_tag,
              writer_archive, worker_cache, publisher_inputs):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: npm releases precede signing, an older Listener release cannot move latest,"
      " and the legion-envoy release checksums merge-bot-check's archive for each Listener arch")
PY
