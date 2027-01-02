#!/usr/bin/env bash
# Run the actual workflow steps, replacing only the external transports.
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
flows=$scripts/../workflows
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/.github/scripts" "$work/assets"
cd "$work"
cp "$scripts/repo-paths.sh" .github/scripts/
cp "$scripts/release-worker-tip.sh" .github/scripts/
cp "$scripts/release-current-source.sh" .github/scripts/
cp "$scripts/release-legion-artifacts.sh" .github/scripts/
cp "$scripts/release-package-notes.sh" .github/scripts/
worker=$(yq -o=json '.jobs.publish_worker' "$flows/worker-image.yaml")

jobs=$(yq -o=json '.jobs' "$flows/release.yaml")
jq -e --argjson stable_signer "$(jq -c .concurrency <<< "$worker")" '
  .legion_build.strategy["fail-fast"] == false and
  .legion_build.name == "legion_build (${{ matrix.target }})" and
  any(.legion_build.steps[]; (.uses // "" | startswith("actions/upload-artifact@")) and
    .with.path == "${{ runner.temp }}/${{ steps.archive.outputs.name }}" and .with.archive == false and
    (.if == null) and
    (.with | has("overwrite") | not)) and
  .repair_worker_alias.permissions == {attestations:"read",contents:"read",packages:"write"} and
  $stable_signer == {group:"release-publish-legion","cancel-in-progress":false,queue:"max"} and
  .repair_worker_alias.concurrency == $stable_signer and
  .plan_and_reserve.concurrency == {group:"release-production","cancel-in-progress":false,queue:"max"} and
  .publish.concurrency == .plan_and_reserve.concurrency and
  .publish.uses == "./.github/workflows/worker-image.yaml" and
  .repair_worker_alias.environment.name == "release" and
  (.repair_worker_alias | has("secrets") | not)
' <<< "$jobs" > /dev/null
yq -o=json '.jobs' "$flows/release-envoy-listener.yaml" | jq -e '
  .report_worker_timeout.permissions == {actions:"read",contents:"read"} and
  .report_worker_timeout.steps[0].with.ref == "${{ github.workflow_sha }}"
' > /dev/null

step() { jq -er --arg id "$1" '.steps[] | select(.id == $id) | .run' <<< "$worker"; }
refuse() {
  if "$@" >"$work/stdout" 2>"$work/stderr"; then echo "Expected refusal: $1" >&2; exit 1; fi
}
git init -q -b main
git config user.name Fixture
git config user.email fixture@example.invalid
git remote add origin .
git commit -qm 'preflight source' --allow-empty
checked_tip=$(git rev-parse HEAD)
sha=$(printf '7%.0s' {1..40})
digest=sha256:$(printf '8%.0s' {1..64})
image=ghcr.io/example/project-worker
common=(PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$work" RUNNER_TEMP="$work" GITHUB_OUTPUT="$work/output"
  GITHUB_REPOSITORY=example/project GITHUB_SHA="$sha" GITHUB_STEP_SUMMARY="$work/summary" CALLS="$work/calls"
  WORKER_IMAGE="$image" WORKER_DIGEST="$digest" RELEASE_DIGEST="$digest" LEGION=35.4.2 PI_ENVOY=1.2.3 PI_LEGION=1.2.3 CLAUDE=1.2.3
  CHECKED_TIP="$checked_tip"
  REGISTRY_SCRIPT="$scripts/release-registry-image.sh" GITHUB_SERVER_URL=https://github.com)
execute() { local script=$1; shift; env "${common[@]}" "$@" bash -eo pipefail -c "$script"; }

mkdir -p plugins/packages/{pi-envoy,pi-legion} plugins/.github/scripts
cp "$scripts"/release-{plan,bump}.sh plugins/.github/scripts/
git -C plugins init -q -b main
plugin_commit() {
  git -C plugins add -A
  git -C plugins -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm "$1"
}
echo base > plugins/packages/pi-envoy/index.ts
echo base > plugins/packages/pi-legion/index.ts
plugin_commit initial
git -C plugins tag pi-envoy-v1.0.0
git -C plugins remote add origin .
git -C plugins tag pi-legion-v2.0.0
echo changed > plugins/packages/pi-envoy/index.ts
plugin_commit 'fix: change one embedded plugin'
cat > bin/gh <<'SH'
#!/bin/bash
if [[ $1 == api && $2 == graphql && $* == *'r0: release('* ]]; then
  echo '{"data":{"repository":{"r0":{"isDraft":false,"isPrerelease":false}}}}'
else
  test "$1" = api && test "$3" = --jq || exit 2
  echo public
fi
SH
cat > bin/npm <<'SH'
#!/bin/bash
[[ $1 == view ]] || exit 2
echo '"1.0.0"'
SH
chmod +x bin/gh bin/npm
for name in pi-envoy pi-legion; do
  (cd plugins && execute '.github/scripts/release-plan.sh "$NAME-v" "packages/$NAME" /dev/null --npm "@sjawhar/$NAME" -- "packages/$NAME/"' NAME="$name") > "$name"
done
grep -qx 'resolved_version=1.0.1' pi-envoy
grep -qx 'resolved_version=2.0.0' pi-legion

cat > bin/published-fixture <<'SH'
#!/usr/bin/env bash
set -euo pipefail
tag=$1 notes=$2
shift 2
release_id=${tag##*.}
asset_id=$((release_id * 100))
mkdir -p "$RUNNER_TEMP/published-assets"
for asset; do
  name=${asset##*/}
  sum=$(sha256sum < "$asset")
  asset_id=$((asset_id + 1))
  cp -- "$asset" "$RUNNER_TEMP/published-assets/$asset_id"
  jq -cn --arg name "$name" --arg digest "sha256:${sum%% *}" --argjson id "$asset_id" \
    --argjson size "$(wc -c < "$asset")" '{id:$id,name:$name,digest:$digest,size:$size,state:"uploaded"}'
done | jq -cs --arg tag "$tag" --argjson id "$release_id" --rawfile body "$notes" \
  --arg published "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{id:$id,tag_name:$tag,body:$body,draft:false,prerelease:false,published_at:$published,assets:.}'
SH
chmod +x bin/published-fixture

cat > .github/scripts/release-create.sh <<'SH'
#!/bin/bash
set -eu
if [[ $1 == --reserve ]]; then
  printf '%s\n' "$2" >> reserved
  if [[ ${3:-} == --object-file ]]; then printf '%s\n' "$GITHUB_SHA" > "$4"; fi
  echo state=reserved
elif [[ $1 == --worker-draft ]]; then
  test "$2" = "legion-v$LEGION"
  grep -Fx "\`$WORKER_IMAGE@$RELEASE_DIGEST\`" "$3" >/dev/null
  cp "$3" "$RUNNER_TEMP/fixture-draft-notes"
  printf 'draft_id=441\n' > "$RUNNER_TEMP/worker-draft-receipt.json"
  printf 'draft_id=441\n'
elif [[ $1 == legion-v* ]]; then
  test "$1" = "legion-v$LEGION"
  grep -Fx "\`$WORKER_IMAGE@$RELEASE_DIGEST\`" "$2" >/dev/null
  if [[ -n ${SIGNER_CONTROL:-} ]]; then
    if [[ -f candidate-release.json ]]; then
      jq -e '.draft == false and .prerelease == false' candidate-release.json >/dev/null
    fi
    published-fixture "$@" > candidate-release.json
  fi
  touch released
  echo "released $RELEASE_DIGEST" >> "$CALLS"
elif [[ $1 == pi-envoy-v* ]]; then
  [[ $1 == pi-envoy-v1.0.1 && -s $3 ]]
  echo "release $1" >> independent-writes
else
  exit 2
fi
SH
cp "$scripts/release-worker-draft.sh" .github/scripts/release-worker-draft-guard.sh
cat > .github/scripts/release-worker-draft.sh <<'SH'
#!/bin/bash
set -eu
if [[ $1 == guard-unpublished ]]; then
  exec "$(dirname "$0")/release-worker-draft-guard.sh" "$@"
fi
[[ $1 == finish && $2 == "legion-v$LEGION" && $3 == 441 ]]
exec "$(dirname "$0")/release-create.sh" "$2" "$RUNNER_TEMP/fixture-draft-notes" "${@:4}"
SH
cat > .github/scripts/release-publish-npm.sh <<'SH'
#!/bin/bash
set -eu
[[ $1 == @sjawhar/pi-envoy && $2 == 1.0.1 && -s $3 ]]
echo "npm $1@$2" >> independent-writes
SH
cat > .github/scripts/release-registry-image.sh <<'SH'
#!/bin/bash
set -eu
if [[ -n ${SIGNER_CONTROL:-} ]]; then exec "$REGISTRY_SCRIPT" "$@"; fi
if [[ $1 != --complete-worker || $# != 4 || $2 == --verify-existing ]]; then exec "$REGISTRY_SCRIPT" "$@"; fi
test "$*" = "--complete-worker $WORKER_IMAGE $LEGION $RELEASE_DIGEST"
test -f released
echo "ready $RELEASE_DIGEST" >> "$CALLS"
SH
chmod +x .github/scripts/*.sh

cat > bin/skopeo <<'SH'
#!/bin/bash
set -eu
if [[ $1 == inspect ]]; then
  [[ $* == "inspect --config docker://$WORKER_IMAGE@$HELD" ]]
  echo "$CONFIG"
  exit 0
fi
if [[ ${!#} == oci:* ]]; then
  [[ $1 == copy && $2 == --all && $3 == --preserve-digests && $4 == --digestfile && $6 == oci-archive:* ]]
  cmp -s "$RUNNER_TEMP/complete.tar" "${6#oci-archive:}" || exit 18
  tar -xOf "${6#oci-archive:}" index.json | jq -er '.manifests[0].digest' > "$5"
else
  test "$1 $2 $3" = 'copy --all --preserve-digests'
  echo "copy $4 $5" >> "$CALLS"
  if [[ -n ${REGISTRY_STATE:-} ]]; then
    if [[ $4 == oci:* ]]; then
      printf '%s\n' "$WORKER_DIGEST" > "$REGISTRY_STATE/${5##*:}"
    else
      printf '%s\n' "${4##*@}" > "$REGISTRY_STATE/${5##*:}"
    fi
  fi
fi
SH
cat > bin/docker <<'SH'
#!/bin/bash
set -eu
case "$*" in
  'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/example/project-worker:1.2.3')
    if [[ -n ${REGISTRY_STATE:-} && -f $REGISTRY_STATE/1.2.3 ]]; then
      cat "$REGISTRY_STATE/1.2.3"
      exit
    fi
    if [[ $PREVIOUS_DIGEST == missing ]]; then
      echo "ERROR: ${!#}: not found" >&2
      exit 1
    fi
    echo "$PREVIOUS_DIGEST" ;;
  'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/example/project-worker:1.2.4')
    if [[ ! -f $REGISTRY_STATE/1.2.4 ]]; then
      echo "ERROR: ${!#}: not found" >&2
      exit 1
    fi
    cat "$REGISTRY_STATE/1.2.4" ;;
  "buildx imagetools inspect --format {{.Manifest.Digest}} $WORKER_IMAGE:sha-${GITHUB_SHA::12}") echo "$HELD" ;;
  "buildx imagetools inspect --format {{.Manifest.Digest}} $WORKER_IMAGE@${HELD:-$WORKER_DIGEST}") echo "${HELD:-$WORKER_DIGEST}" ;;
  *) exit 2 ;;
esac
SH
cat > bin/gh <<'SH'
#!/bin/bash
set -eu
case "$*" in
  'api repos/example/project/releases/tags/legion-v1.2.3') cat "$RUNNER_TEMP/release.json" ;;
  'api repos/example/project/releases/tags/legion-v1.2.3 --jq '*) jq -r "$4" "$RUNNER_TEMP/release.json" ;;
  'api repos/example/project/releases/tags/legion-v1.2.4 --jq '*)
    if [[ -f $RUNNER_TEMP/candidate-release.json ]]; then jq -r "$4" "$RUNNER_TEMP/candidate-release.json"
    else echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi ;;
  'api repos/example/project/releases/tags/legion-v1.2.4') cat "$RUNNER_TEMP/candidate-release.json" ;;
  'api repos/example/project/releases/tags/legion-v35.4.2 --jq '*)
    echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  'api repos/example/project') echo '{"full_name":"example/project","permissions":{"push":true}}' ;;
  'api --paginate --slurp repos/example/project/releases?per_page=100') echo '[[]]' ;;
  'api --method GET -H Accept: application/octet-stream repos/example/project/releases/assets/'*)
    asset=${!#}
    cat "$RUNNER_TEMP/published-assets/${asset##*/}" ;;
  'attestation verify oci://'*) test "$1 $2 $3" = "attestation verify oci://$WORKER_IMAGE@${HELD:-$WORKER_DIGEST}" && [[ $SIGNED == true ]] ;;
  'attestation verify '*' --format json')
    source=$RELEASE_SOURCE
    if [[ -n ${SIGNER_CONTROL:-} && $LEGION == 1.2.4 ]]; then source=$GITHUB_SHA; fi
    name=${3##*/}
    [[ $SIGNED == true && ${*:4} == "--repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $source --deny-self-hosted-runners --signer-digest $source --format json" ]] || exit 2
    cmp -s "$3" "$RUNNER_TEMP/assets/$name" || exit 1
    sum=$(sha256sum < "$3")
    jq -cn --arg name "$name" --arg sha "${sum%% *}" \
      '[{verificationResult:{statement:{subject:[{name:$name,digest:{sha256:$sha}}]}}}]' ;;
  'attestation verify '*)
    source=$RELEASE_SOURCE
    binding=$RUNNER_TEMP/previous-binding.json
    if [[ -n ${SIGNER_CONTROL:-} && $LEGION == 1.2.4 ]]; then
      source=$GITHUB_SHA
      binding=$REGISTRY_STATE/attested-binding.json
    fi
    [[ $SIGNED == true && ${*:4} == "--repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $source --deny-self-hosted-runners --signer-digest $source" ]] &&
      cmp -- "$binding" "$3" ;;
  *) exit 2 ;;
esac
SH
chmod +x bin/*
mkdir -p layout/blobs/sha256
printf '{"manifests":[{"digest":"%s"}]}\n' "$digest" > layout/index.json
for part in "${digest#*:}" config layer; do echo "$part" > "layout/blobs/sha256/$part"; done
tar -cf complete.tar -C layout index.json blobs
: > calls
refuse execute "$(step worker_layout)"
cp complete.tar worker.oci.tar
refuse execute "$(step worker_layout)" WORKER_DIGEST="sha256:$(printf '9%.0s' {1..64})"
grep -qF "Worker archive has digest $digest" stderr
execute "$(step worker_layout)"
[[ ! -s calls ]]
refuse execute "$(step worker_version)"
[[ ! -s calls ]]

cat > .github/scripts/release-build-legion.sh <<'SH'
#!/usr/bin/env bash
set -eu
[[ $1 == build ]]
printf 'archive from %s\n' "$2" > "assets/legion-${2/\//-}.tar.gz"
SH
chmod +x .github/scripts/release-build-legion.sh
build_archive=$(jq -er '.legion_build.steps[] | select(.id == "archive") | .run' <<< "$jobs")
origin_step=$(jq -er '.legion_build.steps[] | select(.id == "origin") | .run' <<< "$jobs")
archive_key=$(printf '%064d' 1)
for platform in amd64 arm64; do
  : > output
  execute "$build_archive" TARGET="linux/$platform" ARCHIVE_KEY="$archive_key" GITHUB_RUN_ATTEMPT=1
  name="legion-assets-$archive_key-1-linux-$platform.tar.gz"
  grep -Fxq "name=$name" output
  sum=$(sha256sum < "$name")
  id=91
  if [[ $platform == arm64 ]]; then id=92; fi
  : > output
  execute "$origin_step" TARGET="linux/$platform" ARCHIVE_KEY="$archive_key" ARCHIVE_NAME="$name" \
    GITHUB_RUN_ID=42 GITHUB_RUN_ATTEMPT=1 ARTIFACT_ID="$id" ARTIFACT_DIGEST="${sum%% *}"
  sed -n 's/^origin=//p' output > "$platform.origin"
done
cp "legion-assets-$archive_key-1-linux-amd64.tar.gz" successful-sibling
release_plan=$(jq -cn --arg key "$archive_key" '{legion_archive_key:$key,legion_targets:["linux/amd64","linux/arm64"]}')
matrix=$(jq -cn --rawfile amd amd64.origin --rawfile arm arm64.origin '{linux_amd64:$amd,linux_arm64:$arm}')
: > output
execute "$(step select_legion_assets)" PLAN="$release_plan" MATRIX_OUTPUTS="$matrix" GITHUB_RUN_ID=42 GITHUB_RUN_ATTEMPT=2
grep -Fxq ids=91,92 output
origins=$(sed -n 's/^origins=//p' output)
download=$(sed -n 's/^directory=//p' output)
rmdir assets
for platform in amd64 arm64; do
  name="legion-assets-$archive_key-1-linux-$platform.tar.gz"
  mkdir "$download/$name"
  if [[ $platform == arm64 ]]; then
    refuse execute "$(step legion_assets)" ARCHIVE_ORIGINS="$origins" ARCHIVE_DOWNLOAD="$download"
    grep -qF 'did not return one file for linux/arm64' stderr
    test ! -e assets && test ! -s calls
  fi
  mv -- "$name" "$download/$name/$name"
done
execute "$(step legion_assets)" ARCHIVE_ORIGINS="$origins" ARCHIVE_DOWNLOAD="$download"
git tag legion-v35.4.2 "$checked_tip"
git commit -qm 'advance main after preflight' --allow-empty
refuse execute "$(step worker)" GITHUB_SHA="$checked_tip" WORKER_TAG_OBJECT="$checked_tip" HELD_DIGEST=
test ! -s calls
common+=(CHECKED_TIP="$(git rev-parse HEAD)")
cmp successful-sibling assets/legion-linux-amd64.tar.gz
execute "$(step worker)" GITHUB_SHA="$checked_tip" WORKER_TAG_OBJECT="$checked_tip" HELD_DIGEST=
refuse execute "$(step worker_release_binding)" GITHUB_SHA="$sha"
execute "$(step worker_release_binding)" GITHUB_SHA="$checked_tip"
jq -e --arg source "$checked_tip" --arg image "$image" --arg digest "$digest" \
  '. == {kind:"legion-worker-release/v1",ref:"refs/tags/legion-v35.4.2",tag_object:$source,source:$source,image:$image,digest:$digest}' \
  worker-release-binding.json >/dev/null
test "$(jq -er '.steps[] | select(.id=="worker_release_attest") | .with."subject-path"' <<< "$worker")" \
  = '${{ runner.temp }}/worker-release-binding.json'
mkdir -p notes/legion-notes
printf '## Changelog\n\n  ## Worker image\n\n`decoy`\n' > notes/legion-notes/release-notes.md
release_inputs=(GITHUB_SHA="$checked_tip" WORKER_TAG_OBJECT="$checked_tip" WORKER_RELEASE_KEY="$checked_tip"
  PLAN="$(jq -cn --arg source "$checked_tip" '{legion:{tag_object:$source,notice_baseline:"initial"}}')")
notes_sum=$(sha256sum < notes/legion-notes/release-notes.md)
draft_notes_inputs=(HAS_NOTES=true NOTES_DIGEST="${notes_sum%% *}")
refuse execute "$(step legion_draft_body)" "${draft_notes_inputs[@]}" RELEASE_DIGEST=invalid
cp notes/legion-notes/release-notes.md trusted-release-notes.md
printf 'substituted notes\n' > notes/legion-notes/release-notes.md
refuse execute "$(step legion_draft_body)" "${draft_notes_inputs[@]}"
cp trusted-release-notes.md notes/legion-notes/release-notes.md
execute "$(step legion_draft_body)" HAS_NOTES=false NOTES_DIGEST=
grep -Fxq '## Worker image' worker-release.md
if grep -Fq '## Changelog' worker-release.md; then exit 1; fi
: > output
execute "$(step legion_draft_body)" "${draft_notes_inputs[@]}"
release_inputs+=(BODY_DIGEST="$(sed -n 's/^digest=//p' output)")
refuse execute "$(step legion_release)" "${release_inputs[@]}" CHECKED_TIP="$checked_tip"
test ! -f released
execute "$(step legion_release)" "${release_inputs[@]}"
execute "$(step legion_finish)" "${release_inputs[@]}" DRAFT_ID=441
execute "$(step worker_version)"

printf '%s\n' "copy oci:$work/worker-oci docker://$image:sha-${checked_tip:0:12}" "released $digest" "ready $digest" | cmp - calls
grep -qF legion-linux-amd64.tar.gz assets/SHA256SUMS
grep -qF legion-linux-arm64.tar.gz assets/SHA256SUMS
echo 'PASS: release waits for the failed archive and publishes with the retained sibling and recovered worker'

: > calls
: > output
held_labels='{"org.opencontainers.image.version":"35.4.2","dev.legion.pi-envoy-version":"1.0.1","dev.legion.pi-legion-version":"2.0.0","dev.legion.pi-dispatch-version":"1.0.0"}'
read_held() {
  execute "$(step held)" CONFIG="$(jq -nc --argjson labels "$1" '{config:{Labels:$labels}}')" \
    SIGNED="$2" HELD="$digest" WORKER_DIGEST="sha256:$(printf '9%.0s' {1..64})" \
    ACCEPTED_PI_ENVOY=1.0.1 ACCEPTED_PI_LEGION=2.0.0 ACCEPTED_PI_DISPATCH=1.0.0
}
for key in org.opencontainers.image.version dev.legion.pi-envoy-version dev.legion.pi-legion-version dev.legion.pi-dispatch-version; do
  refuse read_held "$(jq --arg key "$key" '.[$key]="9.9.9"' <<< "$held_labels")" true
  test ! -s output
done
refuse read_held "$held_labels" false
test ! -s output
read_held "$held_labels" true
grep -qx 'present=true' output
execute "$(step worker)" GITHUB_SHA="$checked_tip" WORKER_TAG_OBJECT="$checked_tip" \
  HELD_DIGEST="$(awk -F= '$1 == "digest" {print $2}' output)"
[[ ! -s calls ]]
grep -qxF "digest=$digest" output
echo 'PASS: worker version tags follow the completed release and reuse its held digest'

printf '%s\n' '{"legion":["linux/amd64"]}' > .github/go-release-targets.json
git add .github/go-release-targets.json
git commit -qm 'published archive inventory'
git tag -a -m 'previous worker' legion-v1.2.3
mkdir -p .github/workflows
cp "$flows/worker-image.yaml" .github/workflows/
git add .github/workflows/worker-image.yaml
git commit -qm 'install the digest-bound worker signer'
mkdir old-assets
cp assets/legion-linux-amd64.tar.gz old-assets/
(cd old-assets && sha256sum -- *.tar.gz > SHA256SUMS)
execute 'published-fixture legion-v1.2.3 worker-release.md old-assets/* > release.json'
read_alias=$(jq -er '.worker_repair_check.steps[] | select(.id=="alias") | .run' <<< "$jobs")
repair=$(jq -er '.repair_worker_alias.steps[-1].run' <<< "$jobs")
# The manually dispatched repair step has no CHECKED_TIP input.
execute_repair() { execute $'unset CHECKED_TIP\n'"$repair" "$@"; }
execute "$read_alias" PREVIOUS=1.2.3 PREVIOUS_DIGEST=missing GITHUB_OUTPUT="$work/legacy-probe"
grep -qx 'missing=false' legacy-probe
refuse execute "$(step repaired)" PREVIOUS=1.2.3 PREVIOUS_DIGEST=missing
test ! -s calls
execute "$(step repaired)" CHECKED_TIP="$(git rev-parse HEAD)" PREVIOUS=1.2.3 PREVIOUS_DIGEST=missing
refuse execute_repair VERSION=1.2.3 PREVIOUS_DIGEST=missing
grep -Fq 'The original signer of legion-v1.2.3 does not bind releases' stderr
test ! -s calls
echo 'PASS: the actual automatic and manual repair steps leave a late legacy alias alone'
git tag -af -m 'previous worker with release proof' legion-v1.2.3
previous=$(git rev-parse 'legion-v1.2.3^{commit}')
previous_object=$(git rev-parse refs/tags/legion-v1.2.3)
test "$previous_object" != "$previous"
common+=(RELEASE_SOURCE="$previous")
execute "$(step worker_release_binding)" GITHUB_SHA="$previous" LEGION=1.2.3
mv worker-release-binding.json previous-binding.json
printf '%s\n' '{"legion":["linux/amd64","linux/arm64"]}' > .github/go-release-targets.json
git add .github/go-release-targets.json
git commit -qm 'new release source with two archive targets'
head=$(git rev-parse HEAD)
unrelated=$(git commit-tree 'HEAD^{tree}' -m 'same files on a separate history')
read_image=$(jq -er '.worker_image.steps[] | select(.id=="image") | .run' <<< "$jobs")
echo github:example/omp@1.2.3 > .omp-pin

execute "$read_image" RELEASE_SHA="$sha" VERSION=1.2.4
grep -qxF 'omp_version=1.2.3' output
grep -qxF 'label=1.2.4' output
read_cache=$(jq -er '.worker_image.steps[] | select(.id=="cache") | .run' <<< "$jobs")

alias_probe() {
  execute "$read_alias" PREVIOUS=1.2.3 PREVIOUS_DIGEST="$1"
}
: > output
alias_probe "$digest"
grep -qx 'missing=false' output
refuse alias_probe invalid
: > output
alias_probe missing
grep -qx 'missing=true' output
test "$previous" = "$(git rev-parse 'legion-v1.2.3^{commit}')"
mkdir timeline
git tag legion-v1.2.4 "$head"
timeline() {
  : > timeline/writes
  rm -f timeline/1.2.4 timeline/attested-binding.json
  execute 'bun --no-install "$DRIVER" "$WORKFLOWS"' \
    DRIVER="$scripts/worker-bindings.mjs" WORKFLOWS="$flows" SIGNER_CONTROL="$1" \
    GITHUB_SHA="$head" GITHUB_REF=refs/heads/main GITHUB_EVENT_NAME=push CHECKED_TIP="$head" \
    WORKER_RELEASE_KEY="$head" LEGION=1.2.4 LEGION_STATE=reserved PREVIOUS=1.2.3 PREVIOUS_DIGEST=missing \
    HELD="$digest" SIGNED=true HELD_DIGEST="" REGISTRY_STATE="$work/timeline" CALLS="$work/timeline/writes" \
    PLAN="$(jq -cn --arg source "$head" '{legion:{tag_object:$source,notes:"false"}}')" "${@:2}"
}
timeline_failed=0
git commit -qm 'move main between the two signer guards' --allow-empty
timeline stale || timeline_failed=1
git update-ref refs/heads/main "$head"
for state in draft prerelease; do
  rm -f timeline/1.2.3
  jq -cn --arg state "$state" '{tag_name:"legion-v1.2.4",draft:($state=="draft"),prerelease:($state=="prerelease")}' \
    > candidate-release.json
  timeline "$state" || timeline_failed=1
done
rm candidate-release.json
for transition in late-prerelease before-commit before-archives before-binding before-release before-alias healthy; do
  timeline "$transition" PREVIOUS=0.0.0 || timeline_failed=1
  rm -f candidate-release.json
done
public_plan=$(jq -cn --arg object "$previous_object" '{legion:{tag_object:$object}}')
git tag -af -m 'same source, different reservation' legion-v1.2.3 "$previous" >/dev/null
replacement=$(git rev-parse refs/tags/legion-v1.2.3)
test "$replacement" != "$previous_object"
test "$(git rev-parse 'legion-v1.2.3^{commit}')" = "$previous"
timeline public-retag GITHUB_SHA="$previous" WORKER_RELEASE_KEY="$previous" LEGION=1.2.3 PREVIOUS=0.0.0 \
  PLAN="$public_plan" || timeline_failed=1
git update-ref refs/tags/legion-v1.2.3 "$previous_object" "$replacement"
timeline public GITHUB_SHA="$previous" WORKER_RELEASE_KEY="$previous" LEGION=1.2.3 PREVIOUS=0.0.0 \
  PLAN="$public_plan" || timeline_failed=1
# The timeline and common source controls both report their red cases in the same run.
git clone -q --depth 1 --no-tags "file://$work" shallow
test "$(git -C shallow rev-parse --is-shallow-repository)" = true
if git -C shallow cat-file -e "$previous^{commit}" 2>/dev/null; then
  echo 'FAIL: the shallow repair checkout already has the previous release commit' >&2
  exit 1
fi
mkdir -p shallow/.github/scripts
cp "$scripts"/{repo-paths,release-registry-image,release-worker-tip}.sh shallow/.github/scripts/
: > calls
mkdir shallow-alias-state
(cd shallow && execute "$(step repaired)" GITHUB_WORKSPACE="$work/shallow" GITHUB_SHA="$head" CHECKED_TIP="$head" \
  PREVIOUS=1.2.3 PREVIOUS_DIGEST=missing HELD="$digest" SIGNED=true REGISTRY_STATE="$work/shallow-alias-state")
test "$(git -C shallow rev-parse HEAD)" = "$head"
printf '%s\n' "copy docker://$image@$digest docker://$image:1.2.3" | cmp - calls
echo 'PASS: a repair-only shallow checkout fetches the exact release source and copies the signed worker digest'

# Restore an older tag after a successor release and another advance of main.
test "$(git rev-parse legion-v1.2.4)" = "$head"
git commit -qm 'advance beyond the successor' --allow-empty
advanced=$(git rev-parse HEAD)
mkdir aliases
printf '%s\n' 'sha256:5555555555555555555555555555555555555555555555555555555555555555' > expected-newer-alias
cp expected-newer-alias aliases/1.2.4
: > calls
guard=$(jq -er '.repair_worker_alias.steps[0].run' <<< "$jobs")
caller=(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
  GITHUB_WORKFLOW_REF='example/project/.github/workflows/release.yaml@refs/heads/main')
refuse execute "$guard" "${caller[@]}" VERSION=invalid
refuse execute "$guard" "${caller[@]}" VERSION=1.2.3 GITHUB_REF=refs/heads/MAIN
execute "$guard" "${caller[@]}" VERSION=1.2.3
execute_repair GITHUB_WORKSPACE="$work/shallow" GITHUB_SHA="$advanced" \
  VERSION=1.2.3 PREVIOUS_DIGEST=missing HELD="$digest" SIGNED=true REGISTRY_STATE="$work/aliases"
printf '%s\n' "copy docker://$image@$digest docker://$image:1.2.3" | cmp - calls
grep -qxF "$digest" aliases/1.2.3
execute_repair GITHUB_WORKSPACE="$work/shallow" GITHUB_SHA="$advanced" \
  VERSION=1.2.3 PREVIOUS_DIGEST=missing HELD="$digest" SIGNED=true REGISTRY_STATE="$work/aliases"
printf '%s\n' "copy docker://$image@$digest docker://$image:1.2.3" | cmp - calls
cp expected-newer-alias aliases/1.2.3
refuse execute_repair GITHUB_WORKSPACE="$work/shallow" GITHUB_SHA="$advanced" \
  VERSION=1.2.3 PREVIOUS_DIGEST=missing HELD="$digest" SIGNED=true REGISTRY_STATE="$work/aliases"
cmp aliases/1.2.3 expected-newer-alias
printf '%s\n' "copy docker://$image@$digest docker://$image:1.2.3" | cmp - calls
cmp aliases/1.2.4 expected-newer-alias
echo 'PASS: restoring the exact older version does not rebuild or touch the successor tag'
: > output
execute "$read_cache" IMAGE="$image" PREVIOUS_DIGEST="$digest" PREVIOUS=1.2.3 SIGNED=true GITHUB_SHA="$unrelated"
cp output cold-unrelated
for previous in "$digest" invalid "sha256:$(printf '6%.0s' {1..64})" unsigned; do
  : > output
  signed=true
  if [[ $previous == unsigned ]]; then signed=false; previous=$digest; fi
  execute "$read_cache" IMAGE="$image" PREVIOUS_DIGEST="$previous" PREVIOUS=1.2.3 SIGNED="$signed" GITHUB_SHA="$head"
  if [[ $previous == "$digest" && $signed == true ]]; then
    cp output warm
  else
    cp output "cold-$previous-$signed"
  fi
done

cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
case "$*" in
  'api repos/{owner}/{repo}/actions/runs/23')
    if [[ ${ATTEMPT_SWITCH:-} == before && -e $RETRY/seen ]]; then
      jq '.run_attempt += 1' "$RETRY/run"
    else
      cat "$RETRY/run"
    fi
    touch "$RETRY/seen" ;;
  'api repos/{owner}/{repo}/commits/main --jq .sha') git rev-parse main ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/attempts/'[12]'/jobs?per_page=100' | \
  'api --paginate --slurp repos/example/project/actions/runs/23/jobs?filter=all&per_page=100')
    jq --arg mode "${INVENTORY:-}" --arg call "$*" '
      def row($id; $name; $result): {id:$id,run_id:23,run_attempt:.run_attempt,head_sha:.head_sha,
        name:$name,status:"completed",conclusion:$result,
        started_at:"2026-12-28T01:00:00Z",completed_at:"2026-12-28T01:01:00Z"};
      if .run_attempt == 1 then
        [row(77; "worker_image"; "success"),row(78; "infra_build"; "failure"),row(79; "envoy_archive_build"; "failure")]
      else
        [row(177; "worker_image"; "success"),row(178; "infra_build"; "success"),row(179; "envoy_archive_build"; "failure")]
      end |
      if $mode == "omitted" and ($call | contains("/attempts/")) then .[:-1] else . end |
      if $mode == "duplicate" then . + [.[1] | .id=99] else . end |
      [{total_count:length,jobs:.}]' "$RETRY/run" ;;
  'api --method POST repos/example/project/actions/jobs/'*'/rerun')
    if [[ ${ATTEMPT_SWITCH:-} == after ]]; then
      printf '%s\n' "$*" >> "$RETRY/rejected"
      echo 'Only jobs from the current attempt can be re-run (HTTP 403)' >&2
      exit 1
    fi
    printf '%s\n' "$*" >> "$RETRY/writes" ;;
  'run rerun 23 --failed') echo unsafe-batch >> "$RETRY/writes" ;;
  'api repos/example/project/releases/tags/legion-v35.4.2 --jq '* | \
  'api repos/example/project/releases/tags/legion-v1.2.4 --jq '*)
    echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  'api repos/example/project') echo '{"full_name":"example/project","permissions":{"push":true}}' ;;
  'api --paginate --slurp repos/example/project/releases?per_page=100') echo '[[]]' ;;
  *) exit 2 ;;
esac
SH
retry() {
  env PATH="$work/bin:$PATH" RETRY="$work" bash "$scripts/release-retry.sh" 23 "$@"
}
run_record() {
  jq -n --arg sha "$1" --arg event "$2" --arg conclusion "${3:-failure}" \
    '{id:23,run_attempt:1,head_sha:$sha,head_branch:"main",path:".github/workflows/release.yaml",event:$event,status:"completed",
      conclusion:$conclusion,repository:{full_name:"example/project"},head_repository:{full_name:"example/project"}}' > "$work/run"
}
run_record "$(git rev-parse HEAD)" push
if retry; then exit 1; fi
mkdir -p .github/scripts
cp "$scripts"/{release-job-inventory,release-retry,release-worker-timeout}.sh .github/scripts/
git add .github/scripts/{release-job-inventory,release-retry,release-worker-timeout}.sh
git commit -qm 'install the retry gate'
if retry; then exit 1; fi
run_record "$(git rev-parse HEAD)" workflow_dispatch
if retry; then exit 1; fi
run_record "$(git rev-parse HEAD)" push cancelled
if retry; then exit 1; fi
test ! -e "$work/writes"
run_record "$(git rev-parse HEAD)" push
retry > retry-list
grep -qx $'78\tinfra_build' retry-list
grep -qx $'79\tenvoy_archive_build' retry-list
test ! -e writes
INVENTORY=omitted refuse retry 78
INVENTORY=duplicate refuse retry 78
rm seen
ATTEMPT_SWITCH=before refuse retry 78
test ! -e writes && test ! -e rejected
ATTEMPT_SWITCH=after refuse retry 78
test ! -e writes
test "$(< rejected)" = 'api --method POST repos/example/project/actions/jobs/78/rerun'
refuse retry 77
retry 78
test "$(< writes)" = 'api --method POST repos/example/project/actions/jobs/78/rerun'
jq '.run_attempt = 2' run > next-run
mv next-run run
refuse retry 79
retry > retry-list
grep -qx $'179\tenvoy_archive_build' retry-list
test "$(wc -l < writes)" -eq 1
retry 179
test "$(< writes)" = $'api --method POST repos/example/project/actions/jobs/78/rerun\napi --method POST repos/example/project/actions/jobs/179/rerun'
echo 'PASS: ordinary retries require a current failed job ID and independent failures remain selectable in the next attempt'

(
  mkdir -p bootstrap
  cd bootstrap
  mkdir -p .github/{scripts,workflows} tools/worker-release bin
  cp "$scripts/release-worker-notices.sh" .github/scripts/
  cp "$scripts/../release-version-args.json" .github/
  cp "$scripts"/../../tools/worker-release/{release-args.jq,release-workflow.jq,release-workflow.yq} tools/worker-release/
  printf 'go 1.27.3\n' > tools/go.mod
  printf 'jobs: {}\n' > .github/workflows/release.yaml
  git init -qb main
  git remote add origin .
  git add .
  git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm 'shared release inputs'
  source=$(git rev-parse HEAD)
  manual=$(yq -er '.jobs.worker_image.steps[] | select(.id == "version") | .run' "$flows/release.yaml")
  cat > .github/scripts/release-plan.sh <<'SH'
#!/bin/bash
set -eu
[[ $1 == legion-v && $# -gt 3 ]]
echo version=1.0.0
SH
  chmod +x .github/scripts/release-plan.sh
  GITHUB_WORKSPACE="$PWD" RUNNER_TEMP="$PWD" GITHUB_OUTPUT="$PWD/manual-plan" bash -eo pipefail -c "$manual"
  grep -Fxq version=1.0.0 manual-plan
  mv tools/worker-release/release-args.jq held-release-args.jq
  : > manual-plan
  GITHUB_WORKSPACE="$PWD" RUNNER_TEMP="$PWD" GITHUB_OUTPUT="$PWD/manual-plan" refuse bash -eo pipefail -c "$manual"
  test ! -s manual-plan
  grep -Fq 'release-args.jq' "$work/stderr"
  mv held-release-args.jq tools/worker-release/release-args.jq
  setup=$(yq -er '.runs.steps[] | select(has("run")) | .run' "$flows/../actions/setup-worker-release/action.yml")
  cat > bin/go <<'SH'
#!/bin/bash
set -eu
[[ $GOTOOLCHAIN == go1.27.3 ]]
echo entered >> go-started
exec sleep 20
SH
  chmod +x bin/go
  for location in 'dispatch-grant-backfill.yaml plan_releases 15' 'worker-image.yaml freshness 5'; do
    read -r workflow job ceiling <<< "$location"
    [[ $(yq -er ".jobs.$job.timeout-minutes" "$flows/$workflow") == "$ceiling" ]]
    budget=$(yq -er ".jobs.$job.env.WORKER_RELEASE_SECONDS" "$flows/$workflow")
    [[ $budget =~ ^[0-9]+$ ]] && (( budget + 30 < ceiling * 60 ))
    IFS=. read -r start _ < /proc/uptime
    printf '%s\n' "$((start - budget + 7))" > worker-release-start
    rc=0
    PATH="$PWD/bin:$PATH" WORKER_RELEASE_SECONDS="$budget" \
      RUNNER_TEMP="$PWD" GITHUB_PATH="$PWD/setup-path" timeout 9s bash -eo pipefail -c "$setup" || rc=$?
    IFS=. read -r stop _ < /proc/uptime
    (( rc == 124 && stop - start < 8 ))
    test ! -s setup-path
    WORKER_SETUP=failure .github/scripts/release-worker-notices.sh proof "$source" > "$work/expired-proof"
    grep -Fxq tip=unavailable "$work/expired-proof"
  done
  test "$(wc -l < go-started)" = 2
  for yaml in 'jobs: []' 'jobs: {publish: {steps: scalar}}' \
    'jobs: {publish: {steps: [{run: {}}]}}' 'jobs: {publish: {}, publish: {}}'; do
    printf '%s\n' "$yaml" > .github/workflows/release.yaml
    git add .github/workflows
    git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm 'malformed shared workflow'
    refuse worker-release proof "$source"
    test ! -s "$work/stdout"
    WORKER_SETUP=failure refuse .github/scripts/release-worker-notices.sh proof "$source"
    test ! -s "$work/stdout"
  done
  printf 'jobs: {}\n' > .github/workflows/release.yaml
  git add .github/workflows
  git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm 'restore valid shared workflow'
  mkdir no-yq
  for tool in bash dirname git git-upload-pack jq timeout; do
    ln -s "$(command -v "$tool")" "no-yq/$tool"
  done
  PATH="$PWD/no-yq" WORKER_SETUP=failure refuse .github/scripts/release-worker-notices.sh proof "$source"
  test ! -s "$work/stdout"
  grep -Fq 'yq: command not found' "$work/stderr"
  WORKER_SETUP=cancelled refuse .github/scripts/release-worker-notices.sh proof "$source"
  test ! -s "$work/stdout"
)
echo 'PASS: timed setup defers only worker proof, malformed shared inputs and cancellation refuse proof'

mkdir -p tools/worker-release
cp "$scripts"/../../tools/worker-release/{release-args.jq,release-workflow.jq,release-workflow.yq} tools/worker-release/
cp "$scripts/release-worker-notices.sh" .github/scripts/
cp "$scripts/../release-version-args.json" .github/
printf 'jobs: {}\n' > .github/workflows/release.yaml
git add .github/workflows/release.yaml .github/release-version-args.json tools/worker-release
git commit -qm 'record trusted shared inputs for the writer'

real_git=$(command -v git)
cat > bin/git <<'SH'
#!/bin/bash
set -eu
if [[ ${BREAK_WORKER_TIP:-false} == true && $* == "ls-remote --exit-code origin refs/heads/main" ]]; then
  echo 'fixture: worker tip lookup failed' >&2
  exit 2
fi
exec "$REAL_GIT" "$@"
SH
chmod +x bin/git
bindings_failed=0
PATH="$work/bin:$PATH" REAL_GIT="$real_git" GITHUB_REPOSITORY=example/project GIT_ALLOW_PROTOCOL=file \
  bun --no-install "$scripts/worker-bindings.mjs" "$flows" "$image@$digest" || bindings_failed=1
test "$timeline_failed$bindings_failed" = 00
