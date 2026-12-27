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
import re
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
    import hashlib
    import io
    import tarfile

    listener = yaml.safe_load((workflows / "release-envoy-listener.yaml").read_text())
    steps = listener["jobs"]["publish_test_images"]["steps"]
    [source] = [s["run"] for s in steps if s.get("id") == "source"]
    [recipe_step] = [s for s in steps if s.get("id") == "recipes"]
    [publish_step] = [s for s in steps if s.get("name") == "Publish only commit-tagged test images"]
    publish = publish_step["run"]
    repo = "example/project"
    sha = "1f3c11ddba500baf7e6fb54fa53c941ff1936b91"
    old = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"
    current = "b20773220d2e17ffa9ad8a0d576d1c478bf95008"
    digest = "sha256:" + "8" * 64
    postgres_digest = "sha256:" + "6" * 64
    index_digest = "sha256:" + hashlib.sha256(b"fixture index").hexdigest()
    root = work / "test-images"
    archives = {
        "worker": [("worker-oci/worker.oci.tar", "index.json")],
        "ci": [("nats-hub-oci/nats-hub.oci.tar", "./index.json")],
        "postgres-fixture": [("postgres-fixture-oci/postgres-fixture.oci.tar", "./index.json")],
        **{
            image: [(f"{artifact}-{arch}/{archive}-{arch}.oci.tar", "index.json") for arch in ("amd64", "arm64")]
            for image, artifact, archive in (
                ("envoy", "envoy-image-oci", "envoy"),
                ("loadtest", "loadtest-oci", "loadtest"),
                ("envoy-merge-window", "merge-window-image-oci", "envoy-merge-window"),
                ("envoy-intake-receiver", "intake-receiver-image-oci", "envoy-intake-receiver"),
            )
        },
    }
    for image, entries in archives.items():
        for archive, member in entries:
            path = root / "oci" / archive
            path.parent.mkdir(parents=True)
            entry_digest = postgres_digest if image == "postgres-fixture" else digest
            index = json.dumps({"manifests": [{"digest": entry_digest}]}).encode()
            info = tarfile.TarInfo(member)
            info.size = len(index)
            with tarfile.open(path, "w") as image_archive:
                image_archive.addfile(info, io.BytesIO(index))
    bazel, images, old_images, postgres_tree, blob = [digit * 40 for digit in "12345"]
    old_bazel = "6" * 40
    packages, envoy, docker, old_docker, loadtest = [digit * 40 for digit in "789ab"]
    git_trees = {
        sha: [("bazel", "tree", bazel), ("packages", "tree", packages)],
        old: [("bazel", "tree", old_bazel), ("packages", "tree", "c" * 40)],
        current: [("bazel", "tree", old_bazel), ("packages", "tree", packages)],
        bazel: [("images", "tree", images)],
        old_bazel: [("images", "tree", old_images)],
        images: [("postgres", "tree", postgres_tree)],
        old_images: [("nats-hub", "tree", "0" * 40)],
        postgres_tree: [("BUILD.bazel", "blob", blob)],
        packages: [("envoy", "tree", envoy)],
        envoy: [("docker", "tree", docker)],
        docker: [("loadtest.Dockerfile", "blob", loadtest)],
        "c" * 40: [("envoy", "tree", "d" * 40)],
        "d" * 40: [("docker", "tree", old_docker)],
        old_docker: [("envoy.Dockerfile", "blob", "e" * 40)],
    }
    curl = work / "bin" / "curl"
    curl.write_text(f"""#!/usr/bin/env python3
import json
import os
import sys

trees = {git_trees!r}
base = os.environ["GITHUB_API_URL"] + "/repos/" + os.environ["GITHUB_REPOSITORY"] + "/git/trees/"
url = sys.argv[-1]
assert url.startswith(base), url
sha = url.removeprefix(base)
if sha not in trees or os.environ.get("UNAVAILABLE_TREE") == sha:
    sys.exit(22)
print(json.dumps({{"sha": sha, "truncated": os.environ.get("TRUNCATED_TREE") == sha,
                  "tree": [{{"path": path, "type": kind, "sha": digest}} for path, kind, digest in trees[sha]]}}))
""")
    curl.chmod(0o755)
    for command in ("docker", "skopeo"):
        binary = work / "bin" / command
        binary.write_text("""#!/bin/bash
if [ "${0##*/}" = skopeo ]; then
  if [ "$1" = inspect ]; then
    [ "$2" = --raw ] && [ "$3" = "oci:$RUNNER_TEMP/postgres-fixture-checked:fixture" ] || exit 90
    printf '%s\\n' '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}'
    exit 0
  fi
  if [ "$1" = --override-os ]; then
    [[ $2 = linux && $3 = --override-arch && $5 = inspect && $6 = --config &&
       $7 = "oci:$RUNNER_TEMP/postgres-fixture-checked:fixture" ]] || exit 92
    arch=$4
    if [[ $arch = "${WRONG_CONFIG_FOR:-}" ]]; then arch=amd64; fi
    printf '{"os":"linux","architecture":"%s"}\\n' "$arch"
    exit 0
  fi
  if [[ ${*: -1} = oci:* ]]; then
    [ "$5" = --digestfile ] && [ "$7" = "oci-archive:$RUNNER_TEMP/oci/postgres-fixture-oci/postgres-fixture.oci.tar" ] || exit 91
    printf '%s\\n' "${LOCAL_FIXTURE_DIGEST:-$POSTGRES_DIGEST}" > "$6"
    exit "${LOCAL_FIXTURE_COPY_RC:-0}"
  fi
fi
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${0##*/}" = docker ]; then
  case "$*" in
    'buildx imagetools create --dry-run '*) printf '%s\\n' 'fixture index' ;;
    *'inspect '*'ghcr.io/example/project-worker:test-'*) printf '%s\\n' "$WORKER_DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/ci:test-'*) printf '%s\\n' "$DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/postgres-fixture:test-'*) printf '%s\\n' "$POSTGRES_DIGEST" ;;
    'buildx imagetools inspect '*) printf '%s\\n' "$INDEX_DIGEST" ;;
  esac
fi
""")
        binary.chmod(0o755)
    calls, summary, output = (root / name for name in ("calls", "summary", "output"))
    env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}", CALLS=str(calls),
               DIGEST=digest, INDEX_DIGEST=index_digest, WORKER_DIGEST=digest, RUNNER_TEMP=str(root),
               POSTGRES_DIGEST=postgres_digest,
               GITHUB_STEP_SUMMARY=str(summary), GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY=repo,
               GITHUB_API_URL="https://api.example.com", BUILD_URL="https://example.com/build/123")

    def run(script, **overrides):
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", script], cwd=root,
                              env=dict(env, **overrides), capture_output=True, text=True)

    for branch, title in (("Main", f"Test images · {sha}"), ("main", "Test images · latest")):
        assert run(source, BUILD_BRANCH=branch, BUILD_TITLE=title).returncode != 0
        assert not output.exists() and not calls.exists()
    result = run(source, BUILD_BRANCH="main", BUILD_TITLE=f"Test images · {sha} · request")
    assert result.returncode == 0, result
    selected = output.read_text().strip().removeprefix("commit=")
    assert selected == sha, selected

    def recipe_requirements(commit, **overrides):
        output.unlink(missing_ok=True)
        calls.unlink(missing_ok=True)
        result = run(recipe_step["run"], RELEASE_SHA=commit, **overrides)
        if result.returncode != 0:
            assert not output.exists() and not calls.exists(), result
            return None
        results = dict(line.split("=", 1) for line in output.read_text().splitlines())
        step_outputs = {"source": {"commit": commit}, recipe_step["id"]: results}
        inputs = {}
        for name, expression in publish_step["env"].items():
            step, key = re.fullmatch(r"\$\{\{\s*steps\.(\w+)\.outputs\.(\w+)\s*\}\}", expression).groups()
            inputs[name] = step_outputs[step][key]
        return inputs

    required = recipe_requirements(selected)
    current_required = recipe_requirements(current)
    old_required = recipe_requirements(old)
    assert required == {"RELEASE_SHA": selected, "POSTGRES_REQUIRED": "true", "LOADTEST_REQUIRED": "true"}
    assert current_required == {"RELEASE_SHA": current, "POSTGRES_REQUIRED": "false", "LOADTEST_REQUIRED": "true"}
    assert old_required == {"RELEASE_SHA": old, "POSTGRES_REQUIRED": "false", "LOADTEST_REQUIRED": "false"}
    assert recipe_requirements("f" * 40) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=images) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=docker) is None
    assert recipe_requirements(selected, UNAVAILABLE_TREE=docker) is None

    def assert_published(images, commit=selected, requirements=required):
        calls.unlink(missing_ok=True)
        summary.unlink(missing_ok=True)
        result = run(publish, **requirements)
        assert result.returncode == 0, result.stderr
        log = calls.read_text().splitlines()
        copies = [line for line in log if line.startswith("skopeo ")]
        assert len(copies) == sum(len(archives[name]) for name in images), copies
        tags = set()
        for name in images:
            entries = archives[name]
            image = f"ghcr.io/{repo}{'-' if name == 'worker' else '/'}{name}"
            tag = f"{image}:test-{commit}"
            archived = postgres_digest if name == "postgres-fixture" else digest
            stored = index_digest if len(entries) > 1 else archived
            if len(entries) > 1:
                tags.add(tag)
            for archive, _ in entries:
                dest = f"{image}@{digest}" if len(entries) > 1 else tag
                source_ref = (f"oci:{root}/postgres-fixture-checked:fixture" if name == "postgres-fixture"
                              else f"oci-archive:{root}/oci/{archive}")
                assert any(line.endswith(f"{source_ref} docker://{dest}") for line in copies), copies
            assert f"`{tag}` → `{image}@{stored}`" in summary.read_text()
        writes = [line.split() for line in log if line.startswith("docker buildx imagetools create --tag ")]
        assert len(writes) == len(tags) and {words[5] for words in writes} == tags, writes

    assert_published(archives)
    assert_published(archives.keys() - {"postgres-fixture"}, current, current_required)
    assert_published(archives.keys() - {"loadtest", "postgres-fixture"}, old, old_required)
    amd64, arm64 = [(root / "oci" / archive).parent for archive, _ in archives["loadtest"]]
    for missing in ((amd64, arm64), (amd64,), (arm64,)):
        for artifact in missing:
            artifact.rename(work / artifact.name)
        calls.unlink(missing_ok=True)
        rejected = run(publish, **current_required)
        assert rejected.returncode != 0, ("required loadtest archives missing", missing, rejected)
        assert missing[0].name in rejected.stderr and not calls.exists(), rejected
        for artifact in missing:
            (work / artifact.name).rename(artifact)
    postgres = root / "oci" / archives["postgres-fixture"][0][0]

    def assert_no_writes(**overrides):
        calls.unlink(missing_ok=True)
        rejected = run(publish, **dict(required, **overrides))
        assert rejected.returncode != 0 and not calls.exists(), rejected
        return rejected

    assert_no_writes(LOADTEST_REQUIRED="")
    assert_no_writes(LOCAL_FIXTURE_COPY_RC="45")
    assert_no_writes(LOCAL_FIXTURE_DIGEST=digest)
    assert_no_writes(WRONG_CONFIG_FOR="arm64")
    postgres.write_bytes(b"not a tar archive")
    assert_no_writes()
    postgres.unlink()
    assert postgres.name in assert_no_writes().stderr
    postgres.parent.rmdir()
    assert postgres.name in assert_no_writes().stderr
    for artifact in (amd64, arm64):
        shutil.rmtree(artifact)
    assert_published(archives.keys() - {"loadtest", "postgres-fixture"}, old, old_required)
    wrong = run(publish, **old_required, WORKER_DIGEST="sha256:" + "9" * 64)
    assert wrong.returncode != 0 and f"test-{old} holds digest" in wrong.stderr, wrong


test_image_tags()
print("PASS: branch image tags name the selected commit, with or without optional image archives")


def test_postgres_fixture_source():
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    jobs = release["jobs"]
    job = jobs["postgres_fixture_test"]
    assert job["if"] == "github.event_name == 'workflow_dispatch'"
    assert job["needs"] == "image_source"
    assert job["env"]["RELEASE_SHA"] == "${{ needs.image_source.outputs.commit }}"
    assert job["permissions"] == {"contents": "read"} and job["cache-mode"] == "read"
    assert "postgres_fixture_test" not in jobs["infra_publish"]["needs"]
    steps = job["steps"]
    [checkout] = [s for s in steps if s.get("uses", "").startswith("actions/checkout@")]
    [probe] = [s for s in steps if s.get("id") == "postgres_recipe"]
    [setup] = [s for s in steps if s.get("uses") == "./.github/actions/setup-bazel"]
    [build] = [s for s in steps if s.get("name") == "Test and archive the PostgreSQL fixture"]
    [upload] = [s for s in steps if s.get("uses", "").startswith("actions/upload-artifact@")]
    assert checkout["with"] == {"ref": "${{ env.RELEASE_SHA }}", "persist-credentials": False}
    assert steps.index(checkout) < steps.index(probe) < steps.index(setup) < steps.index(build) < steps.index(upload)
    for step in (setup, build, upload):
        assert step["if"] == "steps.postgres_recipe.outputs.present == 'true'"
        assert not step.get("continue-on-error")
    assert upload["with"]["name"] == "postgres-fixture-oci"
    assert upload["with"]["if-no-files-found"] == "error"

    source = work / "postgres-source"
    recipe = source / "bazel/images/postgres/BUILD.bazel"
    recipe.parent.mkdir(parents=True)
    output = work / "postgres-recipe-output"
    for present in ("false", "true"):
        if present == "true":
            recipe.touch()
        output.unlink(missing_ok=True)
        subprocess.run(["bash", "-eo", "pipefail", "-c", probe["run"]], cwd=source,
                       env=dict(os.environ, GITHUB_OUTPUT=str(output)), check=True)
        assert output.read_text() == f"present={present}\n"


test_postgres_fixture_source()
print("PASS: the selected checkout controls fixture applicability and only dispatch can build its test artifact")


def test_loadtest_recipe():
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    job = release["jobs"]["loadtest_image_build"]
    steps = job["steps"]
    [selected, tools] = [s for s in steps if s.get("uses", "").startswith("actions/checkout@")]
    [probe] = [s for s in steps if s.get("id") == "loadtest_recipe"]
    [setup] = [s for s in steps if s.get("uses", "").startswith("docker/setup-buildx-action@")]
    [build] = [s for s in steps if s.get("uses", "").startswith("docker/build-push-action@")]
    [smoke] = [s for s in steps if s.get("name") == "Check the loadtest image at runtime"]
    [upload] = [s for s in steps if s.get("uses", "").startswith("actions/upload-artifact@")]
    assert selected["with"]["ref"] == "${{ env.RELEASE_SHA }}"
    assert job["env"]["RELEASE_SHA"] == "${{ needs.image_source.outputs.commit }}"
    assert steps.index(selected) < steps.index(probe) < steps.index(setup) < steps.index(build)
    assert steps.index(build) < steps.index(tools) < steps.index(smoke) < steps.index(upload)
    assert tools["with"]["ref"] == "${{ github.workflow_sha }}", tools
    for step in (setup, build, tools, smoke, upload):
        assert step.get("if") == "steps.loadtest_recipe.outputs.present == 'true'", step
        assert not step.get("continue-on-error"), step
    assert not job.get("continue-on-error")
    assert upload["with"]["if-no-files-found"] == "error"

    root = work / "loadtest-source"
    recipe = root / "packages/envoy/docker/loadtest.Dockerfile"
    recipe.parent.mkdir(parents=True)
    assert build["with"]["file"] == "${{ env.LOADTEST_DOCKERFILE }}"
    output = work / "loadtest-recipe-output"
    env = dict(os.environ, LOADTEST_DOCKERFILE=job["env"]["LOADTEST_DOCKERFILE"], GITHUB_OUTPUT=str(output))
    for present in ("false", "true"):
        if present == "true":
            recipe.touch()
        output.unlink(missing_ok=True)
        subprocess.run(["bash", "-eo", "pipefail", "-c", probe["run"]], cwd=root, env=env, check=True)
        assert output.read_text() == f"present={present}\n"


test_loadtest_recipe()
print("PASS: the selected checkout controls loadtest, and the workflow revision supplies its smoke test")


def test_intake_judge_source():
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    job = release["jobs"]["intake_receiver_docker"]
    steps = job["steps"]
    checkouts = [s for s in steps if s.get("uses", "").startswith("actions/checkout@")]
    by_ref = {s["with"]["ref"]: s["with"] for s in checkouts}
    assert by_ref.keys() == {"${{ env.RELEASE_SHA }}", "${{ github.workflow_sha }}"}, by_ref
    source, judge = by_ref["${{ env.RELEASE_SHA }}"], by_ref["${{ github.workflow_sha }}"]
    assert all(s["persist-credentials"] is False for s in (source, judge))
    assert job["permissions"] == {"contents": "read"}
    source_root, judge_root = Path(source["path"]), Path(judge["path"])
    assert not source_root.is_relative_to(judge_root) and not judge_root.is_relative_to(source_root)
    assert judge["sparse-checkout-cone-mode"] is False
    assert set(judge["sparse-checkout"].split()) >= {
        "/.github/ci-tools.yaml",
        "/.github/scripts/ci-tools.sh",
        "/packages/envoy/go.mod",
        "/packages/envoy/go.sum",
        "/packages/envoy/intake_inventory_test.go",
        "/packages/envoy/internal/testimage/",
    }
    [go] = [s for s in steps if s.get("uses", "").startswith("actions/setup-go@")]
    assert Path(go["with"]["go-version-file"]) == judge_root / "packages/envoy/go.mod"
    [check] = [s for s in steps if s.get("name") == "Check the receiver image archive"]
    assert Path(check["working-directory"]) == judge_root
    assert "if" not in check and not check.get("continue-on-error")
    assert "docker run --rm \"$INTAKE_RECEIVER_IMAGE\" --help" in check["run"]
    smoke, export = [s for s in steps if s.get("uses", "").startswith("docker/build-push-action@")]
    for build in (smoke, export):
        assert Path(build["with"]["context"]) == source_root
        assert Path(build["with"]["file"]) == source_root / "packages/envoy/docker/intake-receiver.Dockerfile"
    [upload] = [s for s in steps if s.get("uses", "").startswith("actions/upload-artifact@")]
    assert steps.index(smoke) < steps.index(check) < steps.index(export) < steps.index(upload)
    assert "if" not in upload and not job.get("continue-on-error")


test_intake_judge_source()
print("PASS: the intake judge and its tools come from the workflow revision; both builds use only selected source")


def test_worker_notice_source():
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    worker = release["jobs"]["worker_image"]
    test_worker = release["jobs"]["worker_image_test"]
    steps = worker["steps"]
    assert test_worker["steps"] == steps
    checkouts = {s["with"]["ref"]: s["with"] for s in steps if s.get("uses", "").startswith("actions/checkout@")}
    assert checkouts.keys() == {"${{ github.workflow_sha }}", "${{ env.RELEASE_SHA }}"}, checkouts
    trusted, source = checkouts["${{ github.workflow_sha }}"], checkouts["${{ env.RELEASE_SHA }}"]
    assert "path" not in trusted and source["path"] == ".release-source"
    assert all(job["defaults"]["run"]["working-directory"] == source["path"] for job in (worker, test_worker))
    assert all(s["persist-credentials"] is False for s in (trusted, source))
    assert worker["permissions"] == test_worker["permissions"] == {"contents": "read"}
    [notices] = [s for s in steps if s.get("uses") == "./.github/actions/worker-notice-sources"]
    [build] = [s for s in steps if s.get("uses", "").startswith("docker/build-push-action@")]
    assert "if" not in notices and steps.index(notices) < steps.index(build)
    assert notices["with"]["source-directory"] == build["with"]["context"] == source["path"]
    assert build["with"]["file"] == ".release-source/packages/daemon/docker/worker.Dockerfile"
    assert build["with"]["build-contexts"] == "${{ steps.worker_notices.outputs.build-contexts }}"

    action = yaml.safe_load((workflows.parent / "actions/worker-notice-sources/action.yml").read_text())
    [probe] = [s for s in action["runs"]["steps"] if s.get("id") == "recipe"]
    [stage] = [s for s in action["runs"]["steps"] if s.get("id") == "stage"]
    assert stage["if"] == "steps.recipe.outputs.mode == 'staged'" and not stage.get("continue-on-error")
    assert stage["working-directory"] == "${{ inputs.source-directory }}"
    assert action["outputs"]["build-contexts"]["value"] == "${{ steps.stage.outputs.build-contexts }}"
    fixture = work / "worker-source"
    dockerfile = fixture / "packages/daemon/docker/worker.Dockerfile"
    dockerfile.parent.mkdir(parents=True)
    notices_copy = "COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES\n"
    for name, recipe, want in (
        ("inline", "FROM scratch AS notices\nRUN assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES\n", "inline"),
        ("staged", "FROM scratch AS notices\nCOPY --from=worker-notice-sources / /in/\n", "staged"),
        ("missing-notices", "", None),
    ):
        dockerfile.write_text(recipe + (notices_copy if want else "FROM scratch\n"))
        output = work / f"worker-recipe-{name}"
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", probe["run"]], cwd=fixture,
                                env=dict(os.environ, GITHUB_OUTPUT=str(output)), capture_output=True, text=True)
        if want:
            assert result.returncode == 0 and output.read_text() == f"mode={want}\n", result
        else:
            assert result.returncode != 0 and not output.exists(), result


test_worker_notice_source()
print("PASS: the selected worker recipe keeps its notice route, with a separate trusted preparation action")


def test_worker_notice_bazel():
    actions = workflows.parent / "actions"
    setup_dir = actions / "setup-bazel"
    install = next(s["run"] for s in yaml.safe_load((setup_dir / "action.yml").read_text())["runs"]["steps"]
                   if "BAZELISK_VERIFY_SHA256" in s.get("run", ""))
    notices = yaml.safe_load((actions / "worker-notice-sources/action.yml").read_text())
    setup = next(s for s in notices["runs"]["steps"] if s.get("uses") == "./.github/actions/setup-bazel")
    stage = next(s["run"] for s in notices["runs"]["steps"] if s.get("id") == "stage")
    fixture = work / "notice-bazel"
    commands = fixture / "commands"
    commands.mkdir(parents=True)
    fetch = commands / "curl"
    fetch.write_text("""#!/usr/bin/env python3
import os
import pathlib
import sys

url = sys.argv[-1]
with open(os.environ["FETCH_LOG"], "a") as log:
    print(url, file=log)
source = pathlib.Path(os.environ["ASSETS"]) / url.rsplit("/", 1)[-1]
if not source.is_file():
    sys.exit(22)
if "-o" in sys.argv:
    pathlib.Path(sys.argv[sys.argv.index("-o") + 1]).write_bytes(source.read_bytes())
else:
    sys.stdout.buffer.write(source.read_bytes())
""")
    fetch.chmod(0o755)
    assets = fixture / "assets"
    assets.mkdir()
    launcher = assets / "bazelisk"
    launcher.write_text('''#!/usr/bin/env bash
printf 'wrapper\\n' >> "$BUILDS"
exec "$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin/bazel" "$@"
''')
    digests = {}
    for version in ("8.9.0", "8.8.0"):
        asset = assets / f"bazel-{version}"
        asset.write_text(f'''#!/usr/bin/env bash
set -euo pipefail
printf '%s %s\\n' '{version}' "$PWD" >> "$BUILDS"
[[ $1 == build && ${{*: -1}} == //bazel/images:worker_notice_sources ]]
prefix=${{2#--symlink_prefix=}}
mkdir -p "${{prefix}}bin/bazel/images"
tar -cf "${{prefix}}bin/bazel/images/worker-notice-sources.tar" notice
''')
        digests[version] = hashlib.sha256(asset.read_bytes()).hexdigest()
    alternate = assets / "bazel-8.8.0-linux-x86_64"
    machine = commands / "uname"
    machine.write_text("#!/bin/sh\nprintf '%s\\n' x86_64\n")
    machine.chmod(0o755)

    def manifest(directory, version, digest, origin, *, extra=None, binary=None):
        rows = [
            {"name": name, "version": pinned, "digest": digest, "max_time": 30,
             "primary_source": "github-release", "primary": f"https://{origin}/{asset}",
             "primary_member": "", "primary_digest": ""}
            for name, pinned, digest, asset in (
                ("bazelisk", "1.31.0", hashlib.sha256(launcher.read_bytes()).hexdigest(), "bazelisk"),
                ("bazel", version, digest, binary or f"bazel-{version}"),
            )
        ]
        rows[-1] = {**(extra or {}), **rows[-1]}
        (directory / ".github/ci-tools.yaml").write_text(yaml.safe_dump({"tools": rows}, sort_keys=False))

    root = fixture / "workflow"
    selected = root / ".release-source"
    trusted_setup = root / ".github/actions/setup-bazel"
    trusted_setup.mkdir(parents=True)
    (root / ".github/scripts").mkdir()
    (selected / ".github/scripts").mkdir(parents=True)
    shutil.copyfile(workflows.parent / "scripts/ci-tools.sh", root / ".github/scripts/ci-tools.sh")
    for helper in ("home-rc.sh", "downloader.cfg"):
        shutil.copyfile(setup_dir / helper, trusted_setup / helper)
    manifest(root, "8.9.0", digests["8.9.0"], "github.com/example/tools")
    (root / ".bazelversion").write_text("8.9.0\n")
    (selected / "notice").write_text("selected notice\n")
    (selected / "yaml.py").write_text("raise RuntimeError('imported selected code')\n")
    rogue = assets / "rogue-bazel"
    rogue.write_text('#!/bin/sh\ntouch "$GITHUB_WORKSPACE/rogue-ran"\nexit 91\n')
    manifest(selected, "8.9.0", hashlib.sha256(rogue.read_bytes()).hexdigest(), "github.com/other", binary=rogue.name)
    plan = selected / ".github/scripts/release-plan.sh"
    plan.write_text('''#!/bin/sh
printf 'CI_TOOLS_MANIFEST=%s/.github/ci-tools.yaml\\n' "$PWD" >> "$GITHUB_ENV"
''')
    plan.chmod(0o755)
    job_env, job_path, fetch_log = (root / filename for filename in ("env", "path", "fetches"))
    env = dict(os.environ, HOME=str(root), RUNNER_TEMP=str(root), GITHUB_ACTION_PATH=str(trusted_setup),
               GITHUB_WORKSPACE=str(root), GITHUB_ENV=str(job_env), GITHUB_PATH=str(job_path),
               WITH_BAZEL_DIFF="false", PATH=f"{commands}:{os.environ['PATH']}", ASSETS=str(assets),
               FETCH_LOG=str(fetch_log), CI_TOOLS_MANIFEST=str(selected / ".github/ci-tools.yaml"),
               CI_TOOLS_AR_GHCR="", CI_TOOLS_AR_NPM="")
    env.pop("PYTHONSAFEPATH", None)
    job = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]["worker_image_test"]
    for step in job["steps"]:
        if step.get("id") == "worker_notices":
            break
        if step.get("id") == "version":
            subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], cwd=selected, check=True,
                           env=dict(env, GITHUB_OUTPUT=str(root / "plan-output"), LEGION_VERSION_ARGS=""))
    if job_env.exists():
        env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    install_env = {k: v.replace("${{ github.workspace }}", str(root)) for k, v in setup.get("env", {}).items()}
    subprocess.run(["bash", "-eo", "pipefail", "-c", install], cwd=root, env=dict(env, **install_env), check=True)
    env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    env["PATH"] = job_path.read_text().strip() + ":" + env["PATH"]
    env["GITHUB_ACTION_PATH"] = str(actions / "worker-notice-sources")
    cache = Path(env["BAZELISK_HOME"])
    assert not (root / "plan-output").exists(), "selected release plan ran before trusted setup"
    assert not any("github.com/other/" in url for url in fetch_log.read_text().splitlines())

    for name, event, version, defect in (
        ("push", "push", "8.9.0", ""),
        ("same", "workflow_dispatch", "8.9.0", ""),
        ("same-pin-other-manifest", "workflow_dispatch", "8.9.0", ""),
        ("different", "workflow_dispatch", "8.8.0", ""),
        ("bad-pin", "workflow_dispatch", "8.8.0", "pin"),
        ("bad-digest-only", "workflow_dispatch", "8.9.0", "digest"),
        ("shadowed-digest", "workflow_dispatch", "8.9.0", "shadow"),
        ("multiline-digest", "workflow_dispatch", "8.9.0", "multiline"),
        ("bad-checksum", "workflow_dispatch", "8.8.0", "checksum"),
        ("bad-binary", "workflow_dispatch", "8.8.0", "binary"),
    ):
        temp = fixture / name
        temp.mkdir()
        (temp / cache.relative_to(root)).symlink_to(cache, target_is_directory=True)
        output, builds = temp / "out", temp / "builds"
        fetch_log.unlink(missing_ok=True)
        (selected / ".bazelversion").write_text(f"{version}\n")
        if name == "same":
            shutil.copyfile(root / ".github/ci-tools.yaml", selected / ".github/ci-tools.yaml")
        else:
            pinned = "8.9.0" if defect == "pin" else version
            digest = "0" * 64 if defect in ("digest", "shadow") or event == "push" else digests[pinned]
            if defect == "multiline":
                digest += "\ntrailing data"
            extra = {"digest_of": f"description\ndigest\t{digests[pinned]}"} if defect == "shadow" else None
            manifest(selected, pinned, digest, "selected.invalid", extra=extra)
        asset = f"bazel-{version}-linux-x86_64"
        checksum = "0" * 64 if defect == "checksum" else digests[version]
        (assets / f"{asset}.sha256").write_text(f"{checksum}  {asset}\n")
        alternate.write_bytes((assets / ("bazel-8.9.0" if defect == "binary" else "bazel-8.8.0")).read_bytes())
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", stage], cwd=selected,
                                env=dict(env, GITHUB_EVENT_NAME=event, RUNNER_TEMP=str(temp),
                                         GITHUB_OUTPUT=str(output), BUILDS=str(builds)),
                                capture_output=True, text=True)
        fetches = fetch_log.read_text().splitlines() if fetch_log.exists() else []
        release = f"https://releases.bazel.build/{version}/release/{asset}"
        if defect:
            assert result.returncode == 1 and "::error::" in result.stderr, result
            assert not output.exists() and not builds.exists(), result
            expected = [] if defect in ("pin", "multiline") else [release + ".sha256"]
            if defect == "binary":
                expected.append(release)
            assert fetches == expected, fetches
            continue
        assert result.returncode == 0, result.stderr
        assert fetches == ([release + ".sha256", release] if version == "8.8.0" else []), fetches
        expected_build = [f"{version} {selected}"]
        if event == "push":
            expected_build.insert(0, "wrapper")
        assert builds.read_text().splitlines() == expected_build
        context = output.read_text().strip().partition("worker-notice-sources=")[2]
        assert context and (Path(context) / "notice").read_text() == "selected notice\n"
    assert not (root / "rogue-ran").exists()


test_worker_notice_bazel()
print("PASS: staged notices run the verified Bazel for the selected checkout and preserve the push toolchain")

def test_listener_smoke_source():
    release = yaml.safe_load((workflows / "release.yaml").read_text())
    job = release["jobs"]["envoy_image_test"]
    [test] = [s for s in job["steps"] if s.get("name") == "Container smoke test (testcontainers)"]
    commands = work / "listener-bin"
    commands.mkdir()
    go = commands / "go"
    go.write_text('#!/bin/sh\nprintf "%s\\n" "$GITHUB_SHA" "$*"\n')
    go.chmod(0o755)
    selected, event = "7" * 40, "8" * 40
    result = subprocess.run(["bash", "-e", "-c", test["run"]], capture_output=True, text=True, check=True,
                            env=dict(os.environ, RELEASE_SHA=selected, GITHUB_SHA=event,
                                     PATH=f"{commands}:{os.environ['PATH']}"))
    assert result.stdout.splitlines() == [selected, "test -tags smoke -v -timeout 5m ./internal/smoke/"], result


test_listener_smoke_source()
print("PASS: the Listener smoke test checks the selected build revision, not the dispatch event revision")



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
    jobs = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]
    job = jobs["envoy_image_build"]
    test_job = jobs["envoy_image_test"]
    assert job.get("if") == "github.event_name == 'push'", job
    assert test_job.get("if") == "github.event_name == 'workflow_dispatch'", test_job
    assert test_job["steps"] == job["steps"], test_job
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
    assert build.get("if") == upload.get("if") == "github.event_name == 'push'", (build, upload)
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
