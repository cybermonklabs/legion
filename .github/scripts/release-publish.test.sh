#!/usr/bin/env bash
set -euo pipefail

part=${1:-all}
[[ $# -le 1 && $part =~ ^(all|reservation|publication|workflows)$ ]] || {
  echo 'usage: release-publish.test.sh [reservation|publication|workflows]' >&2
  exit 2
}
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/package" "$work/held" "$work/changed" "$work/releases"
printf '{"name":"example","version":"1.2.3"}\n' > "$work/package/package.json"
tar -czf "$work/example.tgz" -C "$work" package
printf 'Both unreleased fragments\n' > "$work/notes"
printf 'new archive\n' > "$work/package/provider"
tar -czf "$work/new.tar.gz" -C "$work" package
printf 'published bytes\n' > "$work/package/provider"
tar -czf "$work/held/old.tar.gz" -C "$work" package
printf 'different rebuilt bytes\n' > "$work/package/provider"
tar -czf "$work/old.tar.gz" -C "$work" package
cp "$work/old.tar.gz" "$work/changed/new.tar.gz"
old_sha=$(sha256sum < "$work/held/old.tar.gz")
new_sha=$(sha256sum < "$work/new.tar.gz")
printf '%s  old.tar.gz\n%s  new.tar.gz\n' "${old_sha%% *}" "${new_sha%% *}" > "$work/held/SHA256SUMS"

origin=$work/origin.git checkout=$work/checkout
git init -q -b main "$checkout"
git -C "$checkout" config user.name 'Release fixture'
git -C "$checkout" config user.email fixture@example.invalid
mkdir -p "$checkout/.github/workflows"
commit() {
  printf '%s\n' "$1" > "$checkout/.github/workflows/release.yaml"
  printf '%s\n' "$2" > "$checkout/source"
  git -C "$checkout" add -A
  git -C "$checkout" commit -q -m "$2"
  git -C "$checkout" rev-parse HEAD
}
other=$(commit 'name: Release' 'an earlier source')
sha=$(commit 'name: Release' 'the release source')
unrelated=$(commit 'name: Release' 'a later source')
drifted=$(commit 'name: Release again' 'a later workflow')
git -C "$checkout" tag -a annotated-source -m source "$sha"
git -C "$checkout" tag -a annotated-other -m other "$other"
annotated=$(git -C "$checkout" rev-parse annotated-source)
annotated_other=$(git -C "$checkout" rev-parse annotated-other)
git clone -q --bare "$checkout" "$origin"
git -C "$checkout" remote add origin "$origin"

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
origin() { git -C "$ORIGIN" "$@"; }
refuse() { printf 'gh: %s\n' "$1" >&2; exit 1; }
drifts() {
  [ "$(origin rev-parse "$1:.github/workflows")" != "$(origin rev-parse refs/heads/main:.github/workflows)" ]
}
[ -n "$GH_TOKEN" ] || refuse 'Bad credentials (HTTP 401)'
if [ -n "${FAULT:-}" ] && [[ "$*" == $FAULT ]]; then
  if [ -n "${FAULT_ERROR:-}" ]; then printf '%s\n' "$FAULT_ERROR" >&2; exit 1; fi
  printf '%s\n' "$FAULT_BODY"
  exit
fi
method=GET requested=''
declare -A field=()
if [ "$1" = api ]; then
  for ((i = 3; i < $#; i += 2)); do
    value=$((i + 1))
    value=${!value}
    case ${!i} in
      --method) requested=$value ;;
      -f) field[${value%%=*}]=${value#*=}; method=POST ;;
      *) exit 2 ;;
    esac
  done
fi
method=${requested:-$method}
case "$1 $2" in
  'api repos/example/project/git/refs')
    ref=${field[ref]} source=${field[sha]}
    [[ $method == POST && $ref == refs/tags/* ]] || exit 2
    origin cat-file -e "$source^{commit}" 2>/dev/null || refuse 'Object does not exist (HTTP 422)'
    [ -z "${RACE:-}" ] || origin update-ref "$ref" "$RACE"
    if origin show-ref --verify --quiet "$ref"; then refuse 'Reference already exists (HTTP 422)'; fi
    if drifts "$source"; then refuse 'Resource not accessible by integration (HTTP 403)'; fi
    case ${CREATED:-} in
      absent) ;;
      moved) origin update-ref "$ref" "$OTHER" ;;
      *) origin update-ref "$ref" "$source" ;;
    esac
    printf 'tag %s %s\n' "${ref#refs/tags/}" "$source" >> "$EFFECTS"
    [ "${CREATED:-}" != unreadable ] || mv "$ORIGIN" "$ORIGIN.away"
    case ${CREATED:-} in
      invalid-json) printf '{'; exit 0 ;;
      wrong-ref) ref=refs/tags/another ;;
      wrong-type) printf '{"ref":"%s","object":{"type":"tag","sha":"%s"}}\n' "$ref" "$source"; exit 0 ;;
      wrong-sha) source=$OTHER ;;
    esac
    printf '{"ref":"%s","object":{"type":"commit","sha":"%s"}}\n' "$ref" "$source" ;;
  'api repos/example/project/git/ref/heads/main')
    [ "$method" = GET ] || exit 2
    printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}\n' "$(origin rev-parse refs/heads/main)" ;;
  'api repos/example/project/contents/.github')
    [ "$method" = GET ] || exit 2
    origin cat-file -e "${field[ref]}:.github" 2>/dev/null || refuse 'No commit found for the ref (HTTP 404)'
    origin ls-tree "${field[ref]}:.github" | jq -Rn '[inputs
      | capture("^[0-9]+ (?<type>[a-z]+) (?<sha>[0-9a-f]+)\\t(?<name>.+)$")
      | {name, path: (".github/" + .name), sha, type: (if .type == "tree" then "dir" else "file" end)}]' ;;
  'api repos/example/project/releases/tags/'*)
    tag=${2##*/}
    [ -z "${VANISH:-}" ] || origin update-ref -d "refs/tags/$tag"
    [ -d "$RELEASES/$tag" ] || refuse 'Not Found (HTTP 404)'
    (cd "$RELEASES/$tag" && ls -A) |
      jq -Rn --argjson draft "${DRAFT:-false}" '{draft: $draft, assets: [inputs | {name: .}]}' ;;
  'release download')
    mkdir -p "$7"
    for ((i = 9; i <= $#; i += 2)); do cp "$RELEASES/$5/${!i}" "$7/" || exit 2; done ;;
  'release upload')
    for asset in "${@:6}"; do
      [ ! -e "$RELEASES/$5/${asset##*/}" ] || refuse 'asset under the same name already exists'
    done
    for asset in "${@:6}"; do
      cp "$asset" "$RELEASES/$5/" || exit 2
      printf 'upload %s %s\n' "$5" "${asset##*/}" >> "$EFFECTS"
    done ;;
  'release create')
    tag=$3 target=${PLANTED_TARGET:-} verify=false notes='' assets=()
    shift 3
    while [ "$#" -gt 0 ]; do
      case $1 in
        --verify-tag) verify=true; shift ;;
        --target) target=$2; shift 2 ;;
        --notes-file) notes=$2; shift 2 ;;
        --repo | --title) shift 2 ;;
        -*) exit 2 ;;
        *) assets+=("$1"); shift ;;
      esac
    done
    if [ -n "$target" ] && drifts "$target"; then refuse 'Resource not accessible by integration (HTTP 403)'; fi
    if ! origin show-ref --verify --quiet "refs/tags/$tag"; then
      if $verify; then refuse 'the tag does not exist, aborting due to --verify-tag'; fi
      origin update-ref "refs/tags/$tag" "${target:-refs/heads/main}"
    fi
    mkdir "$RELEASES/$tag" || refuse 'Release.tag_name already exists (HTTP 422)'
    cp "${assets[@]}" "$RELEASES/$tag/" && cp "$notes" "$RELEASES/$tag.notes" || exit 2
    printf 'release %s %s\n' "$tag" "$(origin rev-parse "refs/tags/$tag^{commit}")" >> "$EFFECTS" ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/npm" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CALLS"
case "$1 $2" in
  'view --json')
    case "$STATE" in
      published) printf '"%s"\n' "$INTEGRITY" ;;
      different) echo '"sha512-different"' ;;
      missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
      offline) echo '{"error":{"code":"E503"}}'; exit 1 ;;
    esac ;;
  'publish --ignore-scripts')
    [[ " $* " == *' --access public '* && " $* " == *' --provenance '* ]] || exit 2
    printf 'npm %s\n' "${!#}" >> "$EFFECTS" ;;
  *) exit 2 ;;
esac
SH
cat > "$work/bin/leak-check" <<'SH'
#!/usr/bin/env bash
cat >/dev/null
[ -z "${GH_TOKEN:-}" ]
SH
chmod +x "$work/bin/"*
integrity="sha512-$(openssl dgst -sha512 -binary "$work/example.tgz" | openssl base64 -A)"

out='' rc=0
: > "$work/err"
set -E
trap 'echo "FAIL: line $LINENO${FUNCNAME:+ called from line ${BASH_LINENO[0]}}: exit $rc, stdout: $out" >&2; cat "$work/err" >&2' ERR
attempt() {
  local script=$1
  shift
  : > "$work/calls"
  : > "$work/effects"
  rc=0
  out=$(trap - ERR; cd "$checkout" && env PATH="$work/bin:$PATH" GH_TOKEN="${token-fixture}" GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-check" INTEGRITY="$integrity" OTHER="$other" \
    ORIGIN="$origin" RELEASES="$work/releases" CALLS="$work/calls" EFFECTS="$work/effects" \
    bash "$script_dir/$script" "$@" 2> "$work/err") || rc=$?
}
reserve() { attempt release-create.sh --reserve "$1"; }
publish() { attempt release-create.sh "$@"; }
publish_npm() { attempt release-publish-npm.sh example 1.2.3 "$work/example.tgz"; }
main_at() { git -C "$origin" update-ref refs/heads/main "$1"; }
number=0
new_tags() {
  number=$((number + 1))
  tag=legion-v2.0.$number provider=envoy-infra-aws-v2.0.$number-infra8591.1
  if [ "$#" -gt 0 ]; then
    git -C "$origin" update-ref "refs/tags/$tag" "$1"
    git -C "$origin" update-ref "refs/tags/$provider" "$1"
  fi
}
tag_is() { [ "$(git -C "$origin" show-ref --verify --hash "refs/tags/$1")" = "$2" ]; }
no_tag() { ! git -C "$origin" show-ref --verify --quiet "refs/tags/$1"; }
succeeded() { [ "$rc" -eq 0 ]; }
reserved() { [ "$rc $out" = '0 state=reserved' ]; }
deferred() { [ "$rc $out" = '0 state=deferred' ]; }
refused() { [ "$rc" -ne 0 ] && [ -z "$out" ]; }
effects() { [ "$(<"$work/effects")" = "$1" ]; }
calls() { [ "$(wc -l < "$work/calls")" -eq "$1" ]; }
said() { grep -qF -- "$1" "$work/err"; }

if [[ $part =~ ^(all|reservation)$ ]]; then
  for family in legion-v legion-envoy-v pi-envoy-v pi-legion-v claude-envoy-v envoy-infra-v envoy-infra-aws-v; do
    mode=() suffix=''
    if [ "$family" = envoy-infra-aws-v ]; then mode=(--provider) suffix=-infra8591.1; fi
    early=${family}1.2.3$suffix late=${family}1.2.4$suffix
    main_at "$unrelated"
    reserve "$early"
    reserved
    effects "tag $early $sha"
    tag_is "$early" "$sha"

    main_at "$drifted"
    publish "${mode[@]}" "$early" "$work/notes" "$work/new.tar.gz"
    succeeded
    effects "release $early $sha"
    tag_is "$early" "$sha"

    reserve "$late"
    said '(HTTP 403)'
    if [ "$family" = envoy-infra-aws-v ]; then
      refused
      said packages/envoy/infra/aws-provider/
      said .github/envoy-infra-targets.json
      said .github/workflows/aws-provider.yaml
    else
      deferred
    fi
    effects ''
    no_tag "$late"
    publish "${mode[@]}" "$late" "$work/notes" "$work/new.tar.gz"
    refused
    calls 0
  done
  echo 'PASS: an early reservation publishes after workflow drift; a late one defers, or fails for the provider'

  for object in "$sha" "$annotated" "$other" "$annotated_other"; do
    new_tags "$object"
    for name in "$tag" "$provider"; do
      reserve "$name"
      case $object in
        "$sha" | "$annotated") reserved ;;
        *) refused; said "$other" ;;
      esac
      calls 0
      tag_is "$name" "$object"
    done
  done
  sha=$unrelated reserve envoy-infra-aws-v1.2.3-infra8591.1
  refused
  said "$sha"
  main_at "$unrelated"
  new_tags
  git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
  reserve "$tag"
  reserved
  tag_is "$tag" "$sha"
  new_tags "$sha"
  git -C "$origin" update-ref "refs/heads/refs/tags/$tag" "$other"
  reserve "$tag"
  reserved
  calls 0
  new_tags "$other"
  git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
  reserve "$tag"
  refused
  tag_is "$tag" "$other"
  for name in widget-v1.2.3 legion-v01.2.3 pi-envoy-v1.02.3 pi-legion-v1.2.03 claude-envoy-v1.2 envoy-infra-v1.2.3-rc.1 \
    envoy-infra-aws-v1.2.3 envoy-infra-aws-v1.2.3-infra8591.0 envoy-infra-aws-v1.2.3-infra8591.01 \
    legion-v1.2.3/x $'legion-v1.2.3\n'; do
    reserve "$name"
    refused
    calls 0
  done
  echo 'PASS: only the exact tag of a known family at this source counts as reserved, and no tag moves'

  for object in "$sha" "$annotated" "$other"; do
    new_tags
    RACE=$object reserve "$tag"
    if [ "$object" = "$other" ]; then refused; said "$other"; else reserved; fi
    calls 1
    tag_is "$tag" "$object"
  done
  for created in absent moved unreadable; do
    new_tags
    CREATED=$created reserve "$tag"
    refused
    calls 1
    if [ "$created" = unreadable ]; then mv "$origin.away" "$origin"; fi
  done
  for created in invalid-json wrong-ref wrong-type wrong-sha; do
    new_tags
    CREATED=$created reserve "$tag"
    refused
    calls 1
    tag_is "$tag" "$sha"
  done
  new_tags
  sha=8888888888888888888888888888888888888888 reserve "$tag"
  refused
  mv "$origin" "$origin.away"
  reserve "$tag"
  mv "$origin.away" "$origin"
  refused
  calls 0
  echo 'PASS: a create race or a created tag is accepted only after an exact read of this source'

  for main in "$sha" "$unrelated"; do
    main_at "$main"
    FAULT='api */git/refs *' FAULT_ERROR='gh: workflow files changed (HTTP 403)' reserve "$tag"
    refused
  done
  main_at "$drifted"
  for error in 'gh: Bad credentials (HTTP 401)' 'gh: Not Found (HTTP 404)' 'gh: Validation Failed (HTTP 422)' \
    'gh: Too Many Requests (HTTP 429)' 'gh: proxy got (HTTP 403) upstream (HTTP 502)' 'gh: HTTP 403' \
    'error connecting to api.github.com'; do
    FAULT='api */git/refs *' FAULT_ERROR=$error reserve "$tag"
    refused
    calls 1
  done
  token='' reserve "$tag"
  refused
  main_read='api */git/ref/heads/main' source_read="api */contents/.github *$sha" drift_read="api */contents/.github *$drifted"
  FAULT=$main_read FAULT_ERROR='gh: Bad credentials (HTTP 401)' reserve "$tag"
  refused
  FAULT=$source_read FAULT_ERROR='gh: No commit found for the ref (HTTP 404)' reserve "$tag"
  refused
  FAULT=$drift_read FAULT_ERROR='gh: Service Unavailable (HTTP 503)' reserve "$tag"
  refused
  for body in '{' '{"message":"Not Found"}' '{"ref":"refs/heads/main","object":{"type":"commit","sha":"main"}}' \
    '{"ref":"refs/heads/main","object":{"type":"tag","sha":"'"$drifted"'"}}' \
    '{"ref":"refs/heads/main-old","object":{"type":"commit","sha":"'"$drifted"'"}}'; do
    FAULT=$main_read FAULT_BODY=$body reserve "$tag"
    refused
  done
  entry='{"name":"workflows","path":".github/workflows","type":"dir","sha":"'"$other"'"}'
  FAULT=$drift_read FAULT_BODY="[$entry]" reserve "$tag"
  deferred
  for body in '{' '{"message":"Not Found"}' '[]' "[$entry,$entry]" "[${entry/$other/changed}]" "[${entry/dir/file}]"; do
    FAULT=$drift_read FAULT_BODY=$body reserve "$tag"
    refused
  done
  no_tag "$tag"
  echo 'PASS: only a 403 with two complete, different workflow trees defers a reservation'
fi

if [[ $part =~ ^(all|publication)$ ]]; then
  main_at "$drifted"
  STATE=missing publish_npm
  succeeded
  effects "npm $work/example.tgz"
  STATE=published publish_npm
  succeeded
  effects ''
  for state in different offline; do
    STATE=$state publish_npm
    [ "$rc" -ne 0 ]
    effects ''
  done

  new_tags "$sha"
  PLANTED_TARGET=$sha publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  said '(HTTP 403)'
  effects ''
  FAULT='api */releases/tags/*' FAULT_ERROR='gh: Service Unavailable (HTTP 503)' \
    publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  effects ''
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects "release $tag $sha"
  cmp "$work/notes" "$work/releases/$tag.notes"
  cmp "$work/example.tgz" "$work/releases/$tag/example.tgz"
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects ''
  DRAFT=true publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  effects ''
  publish "$tag" "$work/notes" "$work/example.tgz" "$work/new.tar.gz"
  refused
  effects ''

  new_tags "$annotated"
  publish "$tag" "$work/notes" "$work/example.tgz"
  succeeded
  effects "release $tag $sha"
  tag_is "$tag" "$annotated"
  for object in '' "$other" "$annotated_other"; do
    new_tags ${object:+"$object"}
    if [ -z "$object" ]; then
      git -C "$origin" update-ref "refs/tags/nested/refs/tags/$tag" "$annotated"
      git -C "$origin" update-ref "refs/heads/refs/tags/$provider" "$sha"
    fi
    publish "$tag" "$work/notes" "$work/example.tgz"
    refused
    calls 0
    publish --provider "$provider" "$work/notes" "$work/new.tar.gz"
    refused
    calls 0
  done
  new_tags "$sha"
  VANISH=true publish "$tag" "$work/notes" "$work/example.tgz"
  refused
  effects ''
  no_tag "$tag"
  echo 'PASS: publication needs the exact existing tag, names no commit and never creates a tag'

  new_tags "$sha"
  mkdir "$work/releases/$provider"
  cp "$work/held/old.tar.gz" "$work/held/SHA256SUMS" "$work/releases/$provider/"
  publish --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/changed/new.tar.gz"
  refused
  said 'checksum for new.tar.gz'
  effects ''
  publish --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "upload $provider new.tar.gz"
  cmp "$work/held/old.tar.gz" "$work/releases/$provider/old.tar.gz"
  cmp "$work/held/SHA256SUMS" "$work/releases/$provider/SHA256SUMS"
  publish --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects ''

  new_tags "$sha"
  mkdir "$work/releases/$provider"
  cp "$work/held/old.tar.gz" "$work/releases/$provider/"
  publish --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "upload $provider new.tar.gz"$'\n'"upload $provider SHA256SUMS"
  cmp "$work/held/old.tar.gz" "$work/releases/$provider/old.tar.gz"
  cmp "$work/held/SHA256SUMS" "$work/releases/$provider/SHA256SUMS"

  new_tags "$sha"
  publish --provider "$provider" "$work/notes" "$work/old.tar.gz" "$work/new.tar.gz"
  succeeded
  effects "release $provider $sha"
  (cd "$work" && sha256sum -- old.tar.gz new.tar.gz) | cmp - "$work/releases/$provider/SHA256SUMS"
  echo 'PASS: a provider release gains only its missing files, archives before checksums'
fi

trap - ERR
[[ $part =~ ^(all|workflows)$ ]] || exit 0

python3 - "$script_dir/../workflows" "$work" <<'PY'
from pathlib import Path
from collections import Counter
import ast
import copy
import fnmatch
import hashlib
import subprocess
import json
import os
import shutil
import sys
import tarfile
import re
import shlex
import io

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


release = yaml.safe_load((workflows / "release.yaml").read_text())
families = {
    "legion": ("legion-v", "11.2.3", "10.1.2", "LEGION_VERSION_ARGS"),
    "legion_envoy": ("legion-envoy-v", "22.3.4", "21.2.3", "LEGION_ENVOY_VERSION_ARGS"),
    "pi_envoy": ("pi-envoy-v", "33.4.5", "32.3.4", "PI_ENVOY_VERSION_ARGS"),
    "pi_legion": ("pi-legion-v", "44.5.6", "43.4.5", "PI_LEGION_VERSION_ARGS"),
    "claude_envoy": ("claude-envoy-v", "55.6.7", "54.5.6", "CLAUDE_ENVOY_VERSION_ARGS"),
    "envoy_infra": ("envoy-infra-v", "66.7.8", "65.6.7", None),
}
source_sha, image_digest = "8" * 40, "sha256:" + "9" * 64
provider_version, provider_identity = "7.36.0-infra8591.1", "f" * 64
provider_tag = f"envoy-infra-aws-v{provider_version}"
effects = {
    "pi_envoy": [("npm", "@sjawhar/pi-envoy", "33.4.5"), ("release", "pi-envoy-v33.4.5")],
    "pi_legion": [("npm", "@sjawhar/pi-legion", "44.5.6"), ("release", "pi-legion-v44.5.6")],
    "claude_npm": [("npm", "@sjawhar/claude-envoy", "55.6.7")],
    "codex_npm": [("npm", "@sjawhar/codex-envoy", "55.6.7")],
    "claude_release": [("release", "claude-envoy-v55.6.7")],
    "worker": [("image", "example.invalid/worker:sha-888888888888")],
    "worker_version": [("image", "example.invalid/worker:11.2.3")],
    "legion_release": [("release", "legion-v11.2.3")],
    "listener": [(kind, f"example.invalid/listener{part}{commit}") for part in ("", "-merge-window", "-intake-receiver")
                 for kind, commit in (("index", ""), ("image", f":{source_sha}"))],
    "listener_version": [("image", "example.invalid/listener:22.3.4"), ("release", "legion-envoy-v22.3.4"),
                         ("pin", "legion-envoy-v22.3.4")],
    "infra": [("release", "envoy-infra-v66.7.8")],
    "nats": [("image", f"ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-{source_sha}")],
    "provider": [("release", provider_tag)],
}
claude = ("claude_npm", "codex_npm", "claude_release")
plugins = ("pi_envoy", "pi_legion", *claude)
legion = ("worker_version", "legion_release")
envoy = ("listener", "listener_version")


def holds(condition, context, successful=True, cancelled=False):
    text = str(condition).strip().removeprefix("${{").removesuffix("}}").strip()
    words = {"&&": " and ", "||": " or ", "true": "True", "false": "False", "always()": "True",
             "!cancelled()": str(not cancelled), "success()": str(successful)}

    def value(match):
        path = match.group(0)
        if path in words:
            return words[path]
        if path.startswith("'"):
            return path
        if path == "toJSON(needs)":
            return repr(json.dumps(context["needs"]))
        current = context
        if path.startswith("fromJSON(inputs.builds)."):
            current, path = json.loads(context["inputs"]["builds"]), path.split(").", 1)[1]
        for part in path.split("."):
            current = current.get(part, "") if isinstance(current, dict) else ""
        return repr(current)

    python = re.sub(
        r"'[^']*'|&&|\|\||always\(\)|!cancelled\(\)|success\(\)|toJSON\(needs\)|\b(?:true|false)\b|"
        r"(?:fromJSON\(inputs\.builds\)|steps|env|inputs|needs|github|runner|matrix|secrets)(?:\.[\w-]+)+",
        value, text,
    )
    tree = ast.parse(python, mode="eval")
    permitted = (ast.Expression, ast.Constant, ast.BoolOp, ast.And, ast.Or, ast.Compare, ast.Eq, ast.NotEq)
    assert all(isinstance(node, permitted) for node in ast.walk(tree)), ("unsupported workflow expression", condition)
    return bool(re.search(r"(?:always|cancelled|success)\(\)", text)), eval(python, {"__builtins__": {}}, {})


def rendered(value, context):
    if not isinstance(value, str):
        return value
    if re.fullmatch(r"\$\{\{(?:(?!\}\}).)*\}\}", value, re.S):
        return holds(value, context)[1]
    return re.sub(r"\$\{\{.*?\}\}", lambda match: str(holds(match.group(0), context)[1]), value, flags=re.S)


def packed(name, content):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz" if name.startswith("package/") else "w") as archive:
        member = tarfile.TarInfo(name)
        data = json.dumps(content).encode()
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue()


def oci(digest):
    return packed("index.json", {"manifests": [{"digest": digest}]})


fixture_program = r'''#!/usr/bin/env bash
set -euo pipefail
event() { printf '%s' "$1" >> "$EVENTS"; shift; printf '\t%s' "$@" >> "$EVENTS"; printf '\n' >> "$EVENTS"; }
index_digest() { tar -xOf "$1" index.json | jq -er '.manifests[0].digest'; }
program=${0##*/}
if [ -n "${DEPLOY_KEY+x}" ] && [ "$program ${1:-}" != 'release-push.sh push-pin' ]; then
  event exposed "$program"
  exit 1
fi
case $program in
  release-plan.sh)
    printf '%q ' "$@" >> "$EVENTS.plans"
    printf '\n' >> "$EVENTS.plans"
    while IFS='|' read -r prefix version previous skip tag; do
      [ "$prefix" = "$1" ] || continue
      notes=false
      if [ "$skip" = false ]; then
        notes=true
        printf 'Frozen %s notes: %s\n' "$prefix" "$version" > "$3"
      fi
      printf 'version=%s\nprevious=%s\nskip=%s\nnotes=%s\ntag=%s\n' "$version" "$previous" "$skip" "$notes" "$tag"
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  go)
    case " $* " in
      *' -deps '*) printf '%s/fixture-dependency/%s-%s\n' "$PWD" "$GOOS" "$GOARCH" ;;
      *' -m '*) printf '%s/packages/envoy/infra/go.mod\n' "$PWD" ;;
      *' env GOWORK '*) printf '%s/go.work\n' "$PWD" ;;
      *) exit 2 ;;
    esac ;;
  release-create.sh)
    if [ "$1" = --reserve ]; then
      event reserve "$2"
      while IFS='|' read -r tag status answer; do
        [ "$tag" = "$2" ] || continue
        printf '%b' "$answer"
        exit "$status"
      done <<< "$FIXTURE_ANSWERS"
      echo state=reserved
      exit 0
    fi
    [ "$1" != --provider ] || shift
    [ "$#" -gt 2 ]
    for asset in "${@:3}"; do [ -f "$asset" ]; done
    cp "$2" "$EVENTS.$1.md"
    event release "$1" ;;
  release-publish-npm.sh)
    tar -xOf "$3" package/package.json |
      jq -e --arg name "$1" --arg version "$2" '. == {name: $name, version: $version}' > /dev/null
    event npm "$1" "$2" ;;
  release-push.sh)
    case $1 in
      push-pin) [ -n "$DEPLOY_KEY" ]; event pin "$2" ;;
      aws-provider-decision) printf 'action=%s\n' "$FIXTURE_ACTION" ;;
      no-credential) ;;
      *) exit 2 ;;
    esac ;;
  release-build-legion.sh)
    event consume legion "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    mkdir -p assets
    echo legion > assets/legion-linux-amd64.tar.gz ;;
  release-smoke-legion.sh) event consume legion-smoke "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION" ;;
  release-pi-envoy-version.sh | release-pi-legion-version.sh | release-claude-envoy-version.sh | \
    release-claude-envoy-check-packed.sh | release-codex-envoy-check-packed.sh)
    event consume "$program" "$VERSION" ;;
  release-build-agent-secrets.sh)
    event consume agent-secrets "$TAG"
    mkdir agent-secrets-assets
    echo agent-secrets > agent-secrets-assets/agent-secrets-amd64.tar.gz ;;
  release-build-envoy-infra.sh)
    event consume envoy-infra "$VERSION"
    mkdir assets
    echo infra > assets/envoy-infra-linux-amd64.tar.gz ;;
  repo-paths.sh)
    case $1 in
      worker_image) echo example.invalid/worker ;;
      envoy_image) echo example.invalid/listener ;;
      *) exit 2 ;;
    esac ;;
  release-registry-image.sh) ;;
  release-publish-index.sh)
    event index "$1"
    printf 'digest=%s\nsigned=false\n' "$FIXTURE_DIGEST" ;;
  skopeo)
    [ "$1 $2 $3" = 'copy --all --preserve-digests' ]
    if [ "$4" = --digestfile ]; then
      index_digest "${6#oci-archive:}" > "$5"
    else
      [[ $5 == docker://* ]]
      if [[ $4 == oci-archive:* ]]; then index_digest "${4#oci-archive:}" > "$EVENTS.pushed"; fi
      event image "${5#docker://}"
    fi ;;
  docker)
    case "$1 $2 $3 $4" in
      'buildx imagetools create --tag') event image "$5" ;;
      'buildx imagetools inspect --raw')
        printf '{"annotations":{"org.opencontainers.image.revision":"%s"}}\n' "$GITHUB_SHA" ;;
      'buildx imagetools inspect --format') cat "$EVENTS.pushed" ;;
      *) exit 2 ;;
    esac ;;
  gh)
    case "$1 $2" in
      "api repos/$GITHUB_REPOSITORY/releases/tags/$FIXTURE_PROVIDER_TAG") echo false ;;
      'attestation verify') exit 1 ;;
      *) exit 2 ;;
    esac ;;
  git) [ "$1 $2" = 'merge-base --is-ancestor' ] ;;
  build.sh)
    action=$1 name=pulumi-resource-$FIXTURE_PROVIDER_NAME
    shift
    if [ "$action" = identity ]; then
      printf 'version=%s\nidentity=%s\n' "${FIXTURE_PROVIDER_NAME#aws-v}" "$FIXTURE_IDENTITY"
      exit 0
    fi
    event provider "$action"
    declare -A option=()
    while [ "$#" -gt 0 ]; do option[$1]=$2; shift 2; done
    [ "$action" = prepare ] || [ -s "${option[--source-archive]}" ]
    [ "$action" = verify ] || mkdir -p "${option[--output-dir]}"
    case $action in
      prepare) echo source > "${option[--output-dir]}/$name-source.tar.gz" ;;
      build)
        target=${option[--target]/\//-}
        mkdir -p "${option[--work-dir]}/records"
        echo binary > "${option[--output-dir]}/$name-$target.tar.gz"
        printf '{"target":"%s"}\n' "$target" > "${option[--work-dir]}/records/$target.json" ;;
      verify)
        [ -s "${option[--archive]}" ]
        [ "$FIXTURE_SCHEMA" = same ] ;;
      record)
        [ -s "${option[--records]}/linux-amd64.json" ]
        printf '{"identity":"%s"}\n' "$FIXTURE_RECORDED" > "${option[--output-dir]}/$name-build.json" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
'''
cases = (work / "workflow-cases").resolve()
seed = cases / "seed"


def seed_workspace():
    scripts = seed / "repo/.github/scripts"
    provider = seed / "repo/packages/envoy/infra/aws-provider"
    for directory in (scripts, provider, seed / "bin", seed / "temp/codex-envoy-tarball"):
        directory.mkdir(parents=True)
    for path in [scripts / f"release-{name}.sh" for name in (
        "plan", "create", "publish-npm", "push", "build-legion", "smoke-legion", "pi-envoy-version", "pi-legion-version",
        "claude-envoy-version", "claude-envoy-check-packed", "codex-envoy-check-packed", "build-agent-secrets",
        "build-envoy-infra", "publish-index", "registry-image",
    )] + [scripts / "repo-paths.sh", provider / "build.sh"] + [
        seed / "bin" / name for name in ("go", "docker", "skopeo", "gh", "git")
    ]:
        path.write_text(fixture_program)
        path.chmod(0o755)
    shutil.copy(workflows.parent / "scripts/release-plan-envoy-infra.sh", scripts)
    shutil.copy(workflows.parent / "envoy-infra-targets.json", scripts.parent)
    (provider / "pins.json").write_text(json.dumps({"version": provider_version}))
    (provider.parent / "go.mod").touch()
    (seed / "repo/go.work").touch()
    (seed / "repo/.omp-pin").write_text("omp@1.2.3\n")
    for path, package, family in (
        ("repo/packages/pi-envoy", "pi-envoy", "pi_envoy"), ("repo/packages/pi-legion", "pi-legion", "pi_legion"),
        ("repo/packages/claude-envoy", "claude-envoy", "claude_envoy"),
        ("temp/codex-envoy-tarball", "codex-envoy", "claude_envoy"),
    ):
        (seed / path).mkdir(exist_ok=True)
        (seed / path / f"sjawhar-{package}.tgz").write_bytes(
            packed("package/package.json", {"name": f"@sjawhar/{package}", "version": families[family][1]}))
    for name in ("legion-envoy-amd64", "merge-bot-check-amd64"):
        (seed / f"repo/packages/envoy/{name}.tar.gz").write_text(name)
    (seed / "temp/dispatch-grant.json").write_text("{}")
    for name in ("worker", "envoy-amd64", "envoy-merge-window-amd64", "envoy-intake-receiver-amd64", "loadtest-amd64", "nats-hub"):
        (seed / f"temp/{name}.oci.tar").write_bytes(oci(image_digest))


class WorkflowRun:
    plans = {}

    def __init__(self, name, document=release, *, skipped=(), deferred=(), unplanned=(), answers=None, failures=(),
                 event="push", ref="refs/heads/main", cancel_after=None, plant=None, action="", schema="same",
                 recorded=provider_identity):
        self.name, self.document, self.failures, self.plant = name, document, failures, plant or {}
        self.event, self.ref, self.cancel_after, self.cancelled = event, ref, cancel_after, False
        self.root = cases / name
        self.root.mkdir()
        self.events, self.planned = self.root / "events", self.root / "events.plans"
        self.events.touch()
        self.planned.touch()
        self.results, self.artifacts = {}, {}
        rows = [f"{prefix}|{'' if family in skipped else version}|{previous}|{str(family in skipped).lower()}|"
                f"{'' if family in skipped else prefix + version}"
                for family, (prefix, version, previous, _) in families.items() if family not in unplanned]
        replies = {"".join(families[family][:2]): (0, "state=deferred") for family in deferred} | (answers or {})
        self.base = {key: value for key, value in os.environ.items()
                     if not re.match(r"(GIT|GH|GITHUB|OMP|PI|JJ|LEGION|SSH|ACTIONS|DEPLOY)_", key)} | dict(
            PATH=f"{seed / 'bin'}:{os.environ['PATH']}", EVENTS=str(self.events), FIXTURE_PLANS="\n".join(rows),
            FIXTURE_ANSWERS="\n".join(f"{tag}|{status}|{answer}" for tag, (status, answer) in replies.items()),
            FIXTURE_DIGEST=image_digest, FIXTURE_ACTION=action, FIXTURE_SCHEMA=schema, FIXTURE_RECORDED=recorded,
            FIXTURE_IDENTITY=provider_identity, FIXTURE_PROVIDER_NAME=f"aws-v{provider_version}",
            FIXTURE_PROVIDER_TAG=provider_tag, GITHUB_SHA=source_sha, GITHUB_EVENT_NAME=event, GITHUB_REF=ref,
            GITHUB_REPOSITORY="example/project", GITHUB_SERVER_URL="https://github.example.invalid",
            GITHUB_WORKFLOW_REF="example/project/.github/workflows/release.yaml@refs/heads/main",
        )
        for job in document["jobs"]:
            self.results[job] = self.job(job)
            self.cancelled |= job == cancel_after

    def ledger(self, *kinds):
        rows = [tuple(line.split("\t")) for line in self.events.read_text().splitlines()]
        return [row for row in rows if not kinds or row[0] in kinds]

    def record(self, *row):
        with self.events.open("a") as stream:
            stream.write("\t".join(row) + "\n")

    def context(self, name, document, job, inputs=None):
        needs = job.get("needs", [])
        context = dict(
            needs={need: self.results[need] for need in ([needs] if isinstance(needs, str) else needs)},
            steps={}, inputs=inputs or {}, env={}, runner=dict(temp=str(self.root / name / "temp")),
            github=dict(event_name=self.event, ref=self.ref, sha=source_sha, token="fixture-token",
                        repository="example/project", actor="fixture"),
            matrix=dict(arch="amd64", target="linux/amd64", name="linux-amd64"),
            secrets=dict(PRIVATE_NAME_TERMS="fixture-term", DEPLOY_KEY="fixture-key"),
        )
        for values in (document.get("env", {}), job.get("env", {})):
            context["env"] |= {key: rendered(value, context) for key, value in values.items()}
        return context

    def succeeded(self, name):
        needs = self.document["jobs"][name].get("needs", [])
        return all(self.results[need]["result"] == "success" and self.succeeded(need)
                   for need in ([needs] if isinstance(needs, str) else needs))

    def met(self, item, context, successful):
        successful = successful and not self.cancelled
        status, value = holds(item.get("if", "success()"), context, successful, self.cancelled)
        return bool(value) and (status or successful)

    def job(self, name):
        job = self.document["jobs"][name]
        context = self.context(name, self.document, job)
        if not self.met(job, context, self.succeeded(name)):
            return dict(result="skipped", outputs={})
        if name in self.failures:
            return dict(result="failure", outputs={})
        if "uses" in job:
            called = yaml.safe_load((workflows / Path(job["uses"]).name).read_text())
            inputs = {key: value.get("default", "") for key, value in called[True]["workflow_call"]["inputs"].items()}
            inputs |= {key: rendered(value, context) for key, value in job["with"].items()}
            publisher = called["jobs"]["publish"]
            context = self.context(name, called, publisher, inputs)
            if not self.met(publisher, context, True):
                return dict(result="skipped", outputs={})
            return dict(result=self.steps(name, publisher, context, "publisher"), outputs={})
        kind = "control" if name in ("plan_releases", "reserve_releases", "targets", "reserve") else "build"
        key = self.ref, self.base["FIXTURE_PLANS"]
        if name == "plan_releases" and key in self.plans:
            result, self.artifacts, planned = copy.deepcopy(self.plans[key])
            self.planned.write_text(planned)
            return result
        result = self.steps(name, job, context, kind)
        result = dict(result=result, outputs={key: rendered(value, context) for key, value in job.get("outputs", {}).items()})
        if name == "plan_releases":
            self.plans[key] = copy.deepcopy((result, self.artifacts, self.planned.read_text()))
        return result

    def steps(self, name, job, context, kind):
        repo, temp = self.root / name / "repo", Path(context["runner"]["temp"])
        repo.mkdir(parents=True)
        temp.mkdir()
        for entry in (seed / "repo").iterdir():
            if kind != "publisher":
                (repo / entry.name).symlink_to(entry)
            elif entry.name == ".github":
                shutil.copytree(entry, repo / entry.name)
        if kind == "build":
            for entry in (seed / "temp").iterdir():
                (temp / entry.name).symlink_to(entry)
        failed = False
        for index, step in enumerate(job["steps"]):
            key = step.get("id", step.get("name", f"#{index}"))
            outcome, outputs = "skipped", {}
            if self.met(step, context, not failed):
                done = f"{name}:{key}" not in self.failures
                if done:
                    done, outputs = self.step(name, key, step, context, kind, repo, temp)
                outcome = "success" if done else "failure"
                failed |= not done
            context["steps"][key] = dict(outcome=outcome, outputs=outputs)
        return "failure" if failed else "success"

    def step(self, name, key, step, context, kind, repo, temp):
        options = {option: rendered(value, context) for option, value in step.get("with", {}).items()}
        action = step.get("uses", "").split("@")[0]
        if action == "actions/upload-artifact":
            path = repo / options["path"]
            parent = path if path.is_dir() else path.parent
            files = {str(file.relative_to(parent)): file.read_bytes()
                     for file in parent.glob("**/*" if path.is_dir() else path.name) if file.is_file()}
            assert files, (self.name, name, "uploads no file", options)
            self.artifacts[options["name"]] = files
        elif action in ("actions/download-artifact", "./.github/actions/private-names-release-notes"):
            pattern = options.get("name", options.get("pattern", options.get("artifact")))
            found = [artifact for artifact in self.artifacts if fnmatch.fnmatchcase(artifact, pattern)]
            if action == "actions/download-artifact":
                for artifact in found:
                    files = self.artifacts[artifact]
                    for file, content in self.plant.get(artifact, dict)(files).items():
                        target = repo / options.get("path", ".") / file
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes(content)
            return bool(found), {}
        elif action == "actions/attest-build-provenance":
            self.record("attest", options.get("subject-name", options.get("subject-path")))
        elif action == "docker/build-push-action" and name == "worker_image":
            self.record("worker-input", *options["build-args"].splitlines(), *options["labels"].splitlines())
        elif key == "archive" and name == "nats_hub_build":
            return True, {"digest": image_digest}
        elif "run" in step and (kind != "build" or re.search(
            r"scripts/(release-(plan|build|smoke|\w+-\w+-(version|check-packed))|repo-paths)|aws-provider/(build\.sh|pins\.json)"
            r"|worker\.oci\.tar", step["run"],
        )) and key != "go":
            values = context["env"] | {name: rendered(value, context) for name, value in step.get("env", {}).items()}
            values = {name: str(value).lower() if isinstance(value, bool) else value for name, value in values.items()}
            output = temp / "github-output"
            output.write_text("")
            strict = ["-o", "pipefail"] if step.get("shell") == "bash" else []
            result = subprocess.run(
                ["bash", "--noprofile", "--norc", "-e", *strict, "-c", step["run"]], cwd=repo, capture_output=True, text=True,
                env=self.base | dict(GITHUB_WORKSPACE=str(repo), RUNNER_TEMP=str(temp), GITHUB_OUTPUT=str(output),
                                     GITHUB_STEP_SUMMARY=str(self.root / f"{name}.summary")) | values)
            if result.returncode:
                self.record("failure", name, key, repr(result.stderr))
            return result.returncode == 0, dict(line.split("=", 1) for line in output.read_text().splitlines())
        return True, {}

    def published(self, *groups):
        wanted = Counter(effect for group in groups for effect in effects[group])
        seen = Counter(self.ledger("npm", "release", "image", "index", "pin"))
        assert seen == wanted, (self.name, "missing", wanted - seen, "unexpected", seen - wanted, self.ledger("failure"))
        assert not self.ledger("exposed"), (self.name, self.ledger("exposed"))


def frozen_plan():
    replaced = b'#!/bin/sh\nprintf "replaced\\t%s\\n" "$1" >> "$EVENTS"\n'
    run = WorkflowRun("all-reserved", plant={
        "nats-hub-oci": lambda files: files | {".github/scripts/release-create.sh": replaced}})
    run.published(*plugins, "worker", *legion, *envoy, "infra", "nats")
    assert not run.ledger("replaced"), "a downloaded artifact replaced the trusted release helper"
    assert run.ledger("reserve") == [("reserve", prefix + version) for prefix, version, _, _ in families.values()]

    calls = [shlex.split(line) for line in run.planned.read_text().splitlines()]
    assert Counter(call[0] for call in calls) == Counter(prefix for prefix, *_ in families.values()), calls
    inputs = {call[0]: call[3:] for call in calls}
    for prefix, _, _, arguments in families.values():
        if arguments:
            assert inputs[prefix] == release["env"][arguments].split(), (prefix, inputs[prefix])
    assert {f"fixture-dependency/{target}/" for target in (
        "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")} <= set(inputs["envoy-infra-v"]), inputs["envoy-infra-v"]

    assert Counter(row[1:] for row in run.ledger("consume")) == Counter([
        ("legion", "11.2.3", "33.4.5", "44.5.6"), ("legion-smoke", "11.2.3", "33.4.5", "44.5.6"),
        ("release-pi-envoy-version.sh", "33.4.5"), ("release-pi-legion-version.sh", "44.5.6"),
        ("release-claude-envoy-version.sh", "55.6.7"), ("release-claude-envoy-check-packed.sh", "55.6.7"),
        ("release-codex-envoy-check-packed.sh", "55.6.7"), ("agent-secrets", "legion-envoy-v22.3.4"), ("envoy-infra", "66.7.8"),
    ]), run.ledger("consume")
    [worker] = run.ledger("worker-input")
    assert {"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "org.opencontainers.image.version=11.2.3"} <= set(worker), worker
    for prefix, version, _, _ in families.values():
        notes = (run.root / f"events.{prefix}{version}.md").read_text()
        assert notes.startswith(f"Frozen {prefix} notes: {version}\n"), (prefix, notes)
    assert provider_tag in (run.root / "events.envoy-infra-v66.7.8.md").read_text()
    assert image_digest in (run.root / "events.legion-v11.2.3.md").read_text()

    rows = run.ledger()
    order = [max(map(rows.index, run.ledger("npm")))] + [rows.index(row) for row in (
        ("attest", "example.invalid/worker"), *effects["worker"], *effects["worker_version"],
        ("attest", "assets/*.tar.gz"), *effects["legion_release"])]
    assert order == sorted(order), rows
    print("PASS: one frozen plan of six families reaches every build and publisher, npm precedes signing,"
          " and no artifact replaces a release helper")


def reservation_states():
    for name, options, groups in (
        ("pi-envoy-deferred", dict(deferred=["pi_envoy"]), ("pi_legion", *claude, *envoy, "infra", "nats")),
        ("pi-legion-deferred", dict(deferred=["pi_legion"]), ("pi_envoy", *claude, *envoy, "infra", "nats")),
        ("claude-deferred", dict(deferred=["claude_envoy"]), ("pi_envoy", "pi_legion", *envoy, "infra", "nats")),
        ("legion-deferred", dict(deferred=["legion"]), (*plugins, *envoy, "infra", "nats")),
        ("mixed-deferred", dict(deferred=["legion_envoy", "envoy_infra"]), (*plugins, "worker", *legion, "nats")),
        ("all-deferred", dict(deferred=list(families)), ("nats",)),
        ("pi-envoy-skipped", dict(skipped=["pi_envoy"]),
         ("pi_legion", *claude, "worker", *legion, *envoy, "infra", "nats")),
        ("skipped-beside-deferred", dict(skipped=["legion"], deferred=["pi_legion"]),
         ("pi_envoy", *claude, *envoy, "infra", "nats")),
        ("all-skipped", dict(skipped=list(families)), ("worker", "listener", "nats")),
    ):
        run = WorkflowRun(name, **options)
        run.published(*groups)
        states = {family: "skipped" if family in options.get("skipped", ()) else
                  "deferred" if family in options.get("deferred", ()) else "reserved" for family in families}
        assert run.results["reserve_releases"] == dict(result="success", outputs=states), run.results["reserve_releases"]
        ready = {family for family in families if states[family] != "deferred"}
        reserved = {family for family in families if states[family] == "reserved"}
        embedded = {"pi_envoy", "pi_legion", "claude_envoy"}
        started = {job for job, result in run.results.items() if result["result"] != "skipped"}
        assert started == {"plan_releases", "reserve_releases", "nats_hub_build", "infra_publish", "publish"} | {
            job for job, allowed in (
                ("pi_envoy_build", "pi_envoy" in reserved), ("pi_legion_build", "pi_legion" in reserved),
                ("claude_envoy_build", "claude_envoy" in reserved), ("envoy_archive_build", "legion_envoy" in reserved),
                ("infra_build", "envoy_infra" in reserved), ("legion_build", "legion" in reserved and embedded <= ready),
                ("worker_image", embedded | {"legion"} <= ready), ("envoy_image_build", "legion_envoy" in ready),
                ("merge_window_docker", "legion_envoy" in ready), ("intake_receiver_docker", "legion_envoy" in ready),
                ("envoy_publish", "legion_envoy" in ready),
            ) if allowed}, (name, started)
        summary = run.root / "reserve_releases.summary"
        headings = [line for line in summary.read_text().splitlines() if line.startswith("### ")] if summary.exists() else []
        assert headings == [f"### {families[family][0].removesuffix('-v')}" for family in families
                            if states[family] == "deferred"], (name, headings)
        if name == "pi-envoy-skipped":
            assert ("consume", "legion", "11.2.3", "32.3.4", "44.5.6") in run.ledger("consume"), run.ledger("consume")
            [worker] = run.ledger("worker-input")
            assert "PI_ENVOY_VERSION=32.3.4" in worker, worker
    print("PASS: a deferred family publishes nothing and authorizes no embedding; a skipped one supplies its public version")


def stopped_batches():
    tag = "pi-envoy-v33.4.5"
    for name, options in (
        ("plan-failed", dict(unplanned=["claude_envoy"])),
        ("reservation-refused", dict(answers={tag: (1, "")})),
        ("reservation-refused-after-state", dict(answers={tag: (1, "state=reserved\\n")})),
        ("reservation-silent", dict(answers={tag: (0, "")})),
        ("reservation-unknown", dict(answers={tag: (0, "state=skipped\\n")})),
        ("reservation-repeated", dict(answers={tag: (0, "state=reserved\\nstate=reserved\\n")})),
        ("reservation-refused-beside-deferred", dict(deferred=["legion"], answers={tag: (1, "")})),
        ("cancelled-before-reservation", dict(cancel_after="plan_releases")),
        ("cancelled-after-reservation", dict(cancel_after="reserve_releases")),
        ("wrong-ref", dict(ref="refs/heads/MAIN")),
    ):
        run = WorkflowRun(name, **options)
        run.published()
        started = {job for job, result in run.results.items() if result["result"] != "skipped"}
        assert started <= {"plan_releases", "reserve_releases"}, (name, started)
    print("PASS: a failed plan, a refused or unrecognized reservation and a cancellation start no build or publisher")


def production_failures():
    rest = (*envoy, "infra", "nats")
    wrong = {"worker-oci": lambda _: {"worker.oci.tar": oci("sha256:" + "0" * 64)}}
    for name, options, groups in (
        ("pi-envoy-build", dict(failures=["pi_envoy_build"]), ("pi_legion", *claude, *rest)),
        ("claude-build", dict(failures=["claude_envoy_build"]), ("pi_envoy", "pi_legion", *rest)),
        ("worker-and-archive-builds", dict(failures=["worker_image", "envoy_archive_build"]), (*plugins, "infra", "nats")),
        ("legion-and-receiver-builds", dict(failures=["legion_build", "intake_receiver_docker"]),
         (*plugins, "worker", "infra", "nats")),
        ("infra-build", dict(failures=["infra_build"]), (*plugins, "worker", *legion, *envoy, "nats")),
        ("nats-build", dict(failures=["nats_hub_build"]), (*plugins, "worker", *legion, *envoy, "infra")),
        ("claude-npm", dict(failures=["publish:claude"]),
         ("pi_envoy", "pi_legion", "codex_npm", "worker", *legion, *rest)),
        ("pi-legion-names", dict(failures=["publish:pi_legion_names"]), ("pi_envoy", *claude, *rest)),
        ("worker-attestation", dict(failures=["publish:worker_attest"]), (*plugins, *rest)),
        ("worker-digest", dict(plant=wrong), (*plugins, *rest)),
        ("legion-attestation", dict(failures=["publish:legion_attest"]), (*plugins, "worker", "worker_version", *rest)),
        ("nats-digest", dict(plant={"nats-hub-oci": lambda _: {"nats-hub.oci.tar": oci("sha256:" + "0" * 64)}}),
         (*plugins, "worker", *legion, *envoy, "nats")),
        ("infra-notes", dict(plant={"envoy-infra-notes": lambda _: {"other.md": b"unplanned"}}),
         (*plugins, "worker", *legion, *envoy, "nats")),
    ):
        WorkflowRun(f"failed-{name}", **options).published(*groups)
    print("PASS: a failed build, scan, attestation or digest check withholds only what depends on it")


def manual_images():
    run = WorkflowRun("manual-branch", event="workflow_dispatch", ref="refs/heads/topic")
    run.published()
    assert not run.ledger("reserve"), run.ledger("reserve")
    assert {job: result["result"] for job, result in run.results.items() if result["result"] != "skipped"} == dict.fromkeys(
        ("worker_image", "envoy_image_build", "loadtest_image_build"), "success"), run.results
    assert {"worker-oci", "envoy-image-oci-amd64", "loadtest-oci-amd64"} <= set(run.artifacts), set(run.artifacts)
    [worker] = run.ledger("worker-input")
    assert {"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6"} <= set(worker), worker
    run = WorkflowRun("manual-main", event="workflow_dispatch")
    run.published()
    assert {result["result"] for result in run.results.values()} == {"skipped"}, run.results
    print("PASS: a manual branch run builds its images without a plan or reservation and publishes nothing")


def provider_publication():
    document = yaml.safe_load((workflows / "aws-provider.yaml").read_text())
    stages = ["prepare", "build", "verify", "record"]
    for name, options, reserved, reached, groups in (
        ("build", dict(action="build"), True, 4, ("provider",)),
        ("finish", dict(action="finish"), False, 4, ("provider",)),
        ("none", dict(action="none"), False, 0, ()),
        ("decision-failed", dict(action="build", failures=["targets:release"]), False, 0, ()),
        ("refused", dict(action="build", answers={provider_tag: (1, "")}), True, 0, ()),
        ("deferred", dict(action="build", answers={provider_tag: (0, "state=deferred\\n")}), True, 0, ()),
        ("silent", dict(action="build", answers={provider_tag: (0, "")}), True, 0, ()),
        ("build-failed", dict(action="finish", failures=["build"]), False, 1, ()),
        ("schema", dict(action="build", schema="changed"), True, 3, ()),
        ("finish-schema", dict(action="finish", schema="changed"), False, 3, ()),
        ("cancelled", dict(action="finish", cancel_after="verify"), False, 3, ()),
        ("identity", dict(action="build", recorded="0" * 64), True, 4, ()),
    ):
        run = WorkflowRun(f"provider-{name}", document, **options)
        run.published(*groups)
        assert run.ledger("reserve") == [("reserve", provider_tag)] * reserved, (name, run.ledger("reserve"))
        assert [stage for _, stage in run.ledger("provider")] == stages[:reached], (name, run.ledger("provider", "failure"))
    print("PASS: the provider reserves before it builds, finishes without a second reservation,"
          " and publishes only a verified build of the pinned identity")


def combined_publication():
    steps = {step["id"]: step for step in publish_steps("worker-image.yaml") if "id" in step}
    env = dict(os.environ, ACCEPTED_PI_ENVOY="1.0.1", ACCEPTED_PI_LEGION="2.0.1",
               LEGION_PI_ENVOY="1.0.1", LEGION_PI_LEGION="2.0.1",
               WORKER_PI_ENVOY="1.0.1", WORKER_PI_LEGION="2.0.1")
    for step, key, name, want in (
        ("worker_pair", "WORKER_PI_ENVOY", "worker_image", "1.0.1"),
        ("legion_pair", "LEGION_PI_LEGION", "legion_build", "2.0.1"),
    ):
        body = steps[step]["run"]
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
    version_dest = f"docker://{image}:{version}"
    assert calls.read_text().splitlines() == [commit_write, f"copy {local} {version_dest}"]

    calls.write_text("")
    step("worker", present="true")
    step("worker_version", present="true")
    step("worker_version", present="true", version_held="true")
    assert calls.read_text().splitlines() == [f"copy docker://{image}@{digest} {version_dest}"]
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
seed_workspace()
for check in (frozen_plan, reservation_states, stopped_batches, production_failures, manual_images, provider_publication,
              combined_publication, worker_tags, latest_tag, writer_archive):
    try:
        check()
    except (AssertionError, ValueError) as error:
        errors.append((check.__name__, str(error)))
assert not errors, errors
print("PASS: mismatched plugin versions stop the worker and Legion, an older Listener release cannot move latest,"
      " and the legion-envoy release checksums merge-bot-check's archive for each Listener arch")
PY
