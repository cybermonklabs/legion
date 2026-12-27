#!/usr/bin/env bash
# Run the actual workflow steps, replacing only the external transports.
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
flows=$scripts/../workflows
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/.github/scripts" "$work/oci" "$work/assets"
cd "$work"
cp "$scripts/repo-paths.sh" .github/scripts/
worker=$(yq -o=json '.jobs.publish' "$flows/worker-image.yaml")
ordered=$(yq -o=json '.jobs' "$flows/release-ordered.yaml")
listener=$(yq -o=json '.jobs' "$flows/release-envoy-listener.yaml")
step() { jq -er --arg id "$1" '.steps[] | select(.id == $id) | .run' <<< "$worker"; }
refuse() {
  if "$@" >"$work/stdout" 2>"$work/stderr"; then echo "Expected refusal: $1" >&2; exit 1; fi
}
sha=$(printf '7%.0s' {1..40})
digest=sha256:$(printf '8%.0s' {1..64})
image=ghcr.io/example/project-worker
common=(PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$work" RUNNER_TEMP="$work" GITHUB_OUTPUT="$work/output"
  GITHUB_REPOSITORY=example/project GITHUB_SHA="$sha" GITHUB_STEP_SUMMARY="$work/summary" CALLS="$work/calls"
  WORKER_IMAGE="$image" WORKER_DIGEST="$digest" RELEASE_DIGEST="$digest" LEGION=35.4.2 PI_ENVOY=1.2.3 PI_LEGION=1.2.3 CLAUDE=1.2.3
  REGISTRY_SCRIPT="$scripts/release-registry-image.sh" GITHUB_SERVER_URL=https://github.com)
execute() { local script=$1; shift; env "${common[@]}" "$@" bash -eo pipefail -c "$script"; }

validate=$(step validated)
empty=$(jq -cn --argjson jobs "$ordered" '
  $jobs.publish.needs | map({key:.,value:{result:"success",outputs:{skip:"true",notes:"false",resolved_version:"1.2.3"}}}) | from_entries |
  .source.outputs={current:"true"} | .plan_legion.outputs={skip:"true",previous:"35.4.1",notes:"false"} |
  .legion_build={result:"skipped",outputs:{}} | .worker_image=.legion_build | del(.claude_envoy_build.outputs.resolved_version)')
execute "$validate" BUILDS="$empty"
execute "$validate" BUILDS="$(jq '.plan_legion.outputs.version=""' <<< "$empty")"
refuse execute "$validate" BUILDS='{}'
refuse execute "$validate" BUILDS="$(jq '.worker_image.result="success"' <<< "$empty")"
full=$(jq -c --arg digest "$digest" --arg image "$image" '
  {version:"35.4.2",pi_legion_version:"1.2.3",pi_envoy_version:"1.2.3"} as $pair |
  .plan_legion.outputs += ($pair + {skip:"false"}) |
  .legion_build={result:"success",outputs:($pair + {notes:"false"})} |
  .worker_image={result:"success",outputs:($pair + {image:$image,digest:$digest})} |
  .pi_legion_build.outputs += {skip:"false",version:"1.2.3"}' <<< "$empty")
execute "$validate" BUILDS="$full"
jq -c '
  . as $all | (keys[] as $key | del(.[$key]), (.[$key].outputs | keys[]) as $field | $all | del(.[$key].outputs[$field])),
  (.worker_image.outputs.image="ghcr.io/other/project-worker"),
  (("worker_image", "legion_build") as $key | ("pi_legion_version","pi_envoy_version","version") as $field | .[$key].outputs[$field]="9.9.9")' <<< "$full" > mutations
[[ -s mutations ]]
while IFS= read -r mutation; do refuse execute "$validate" BUILDS="$mutation"; done < mutations
echo 'PASS: skips may omit version; required version, image, source and plugin proofs fail closed'

# Mutating the build output must not bypass the linked-pair check or publication gates.
pair=(ACCEPTED_PI_ENVOY=1.0.1 ACCEPTED_PI_LEGION=2.0.1 WORKER_PI_ENVOY=1.0.1 WORKER_PI_LEGION=2.0.1 LEGION_PI_ENVOY=1.0.1 LEGION_PI_LEGION=2.0.1)
for id in worker_pair legion_pair; do
  broken=WORKER_PI_ENVOY
  if [[ $id == legion_pair ]]; then broken=LEGION_PI_LEGION; fi
  command=$(step "$id")
  refuse execute "$command" "${pair[@]}" "$broken=9.9.9"
  grep -q '9.9.9' stderr
  execute "$command" "${pair[@]}"
done
mkdir -p plugins/pi-envoy plugins/pi-legion
git -C plugins init -q -b main
plugin_commit() {
  git -C plugins add -A
  git -C plugins -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm "$1"
}
echo base > plugins/pi-envoy/index.ts
echo base > plugins/pi-legion/index.ts
plugin_commit initial
git -C plugins tag pi-envoy-v1.0.0
git -C plugins tag pi-legion-v2.0.0
echo changed > plugins/pi-envoy/index.ts
plugin_commit 'fix: change one embedded plugin'
cat > bin/gh <<'SH'
#!/bin/bash
test "$1" = api && test "$3" = --jq || exit 2
echo public
SH
cat > bin/npm <<'SH'
#!/bin/bash
[[ $1 == view ]] || exit 2
echo '"1.0.0"'
SH
chmod +x bin/gh bin/npm
plugin_version() {
  (cd plugins && env PATH="$work/bin:$PATH" GITHUB_REPOSITORY=example/project \
    bash "$scripts/release-plan.sh" "$1-v" "$1" /dev/null --npm "$1" -- "$1/")
}
envoy=$(plugin_version pi-envoy)
legion=$(plugin_version pi-legion)
grep -qx 'skip=false' <<< "$envoy"
grep -qx 'skip=true' <<< "$legion"
pi_envoy=$(awk -F= '$1=="resolved_version" {print $2}' <<< "$envoy")
pi_legion=$(awk -F= '$1=="resolved_version" {print $2}' <<< "$legion")
execute "$(step worker_pair)" ACCEPTED_PI_ENVOY="$pi_envoy" ACCEPTED_PI_LEGION="$pi_legion" \
  WORKER_PI_ENVOY=1.0.1 WORKER_PI_LEGION=2.0.0
execute "$(step legion_pair)" ACCEPTED_PI_ENVOY="$pi_envoy" ACCEPTED_PI_LEGION="$pi_legion" \
  LEGION_PI_ENVOY=1.0.1 LEGION_PI_LEGION=2.0.0
echo 'PASS: the worker and archive consume the built plugin version and previous skipped version'

cat > .github/scripts/release-publish-npm.sh <<'SH'
#!/bin/bash
echo "npm $*" >> "$CALLS"
SH
cat > .github/scripts/release-create.sh <<'SH'
#!/bin/bash
set -eu
if [[ $1 == --reserve ]]; then
  printf 'reserve %s\n' "$2" >> "$CALLS"
  [[ ${RESERVE:-} != refused ]]
elif [[ $1 == legion-v* ]]; then
  test "$1" = "legion-v$LEGION"
  grep -Fx "\`$WORKER_IMAGE@$RELEASE_DIGEST\`" "$2" >/dev/null
  touch released
  echo "released $RELEASE_DIGEST" >> "$CALLS"
fi
SH
cat > .github/scripts/release-registry-image.sh <<'SH'
#!/bin/bash
set -eu
if [[ $1 != --complete-worker ]]; then exec "$REGISTRY_SCRIPT" "$@"; fi
test "$*" = "--complete-worker $WORKER_IMAGE $LEGION $RELEASE_DIGEST"
test -f released
echo "ready $RELEASE_DIGEST" >> "$CALLS"
SH
chmod +x .github/scripts/*.sh
for id in pi_envoy pi_legion claude_reservation worker_reservation; do
  command=$(step "$id")
  : > calls
  refuse execute "$command" RESERVE=refused
  [[ $(<calls) == reserve\ * && $(wc -l < calls) == 1 ]]
  : > calls
  execute "$command" RESERVE=accepted
  mapfile -t writes < calls
  [[ ${writes[0]} == reserve\ * ]]
  if [[ $id == pi_* ]]; then [[ ${writes[1]} == npm\ * ]]; fi
done
printf '%s\n' 'PASS: npm reservation precedes publication and refuses conflicting tags'

cat > bin/skopeo <<'SH'
#!/bin/bash
set -eu
if [[ ${!#} == oci:* ]]; then
  [[ $1 == copy && $2 == --all && $3 == --preserve-digests && $4 == --digestfile && $6 == oci-archive:* ]]
  cmp -s "$RUNNER_TEMP/complete.tar" "${6#oci-archive:}" || exit 18
  tar -xOf "${6#oci-archive:}" index.json | jq -er '.manifests[0].digest' > "$5"
else
  test "$1 $2 $3" = 'copy --all --preserve-digests'
  echo "copy $4 $5" >> "$CALLS"
fi
SH
cat > bin/docker <<'SH'
#!/bin/bash
set -eu
case "$*" in
  'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/example/project-worker:1.2.3') echo "$PREVIOUS_DIGEST" ;;
  'buildx imagetools inspect '*-worker:test-*) echo "${STORED:-$WORKER_DIGEST}" ;;
  'buildx imagetools inspect '*) echo "$WORKER_DIGEST" ;;
  'buildx imagetools create '*) echo "$*" >> "$CALLS" ;;
  *) exit 2 ;;
esac
SH
cat > bin/gh <<'SH'
#!/bin/bash
set -eu
case "$*" in
  'api repos/example/project/releases/tags/legion-v1.2.3') cat "$RUNNER_TEMP/release.json" ;;
  'attestation verify '*) test "$1 $2 $3" = "attestation verify oci://$WORKER_IMAGE@$WORKER_DIGEST" && [[ $SIGNED == true ]] ;;
  'api repos/example/project/actions/runs/23') printf '%s\n' "$RUN_DATA" ;;
  'api --paginate repos/example/project/actions/runs/23/artifacts?per_page=100')
    echo '{"artifacts":[{"name":"test-publication-2-all","expired":false}]}' ;;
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
execute "$(step worker_reservation)"
execute "$(step worker)" HELD_DIGEST=
printf 'fixture\n' > assets/legion-linux-amd64.tar.gz
mkdir -p notes/legion-notes
printf '## Changelog\n\n  ## Worker image\n\n`decoy`\n' > notes/legion-notes/release-notes.md
refuse execute "$(step legion_release)" RELEASE_DIGEST=invalid
test ! -f released
execute "$(step legion_release)"
execute "$(step worker_version)"
printf '%s\n' 'reserve legion-v35.4.2' "copy oci:$work/worker-oci docker://$image:sha-${sha:0:12}" "released $digest" "ready $digest" | cmp - calls
: > calls
: > output
execute "$(step worker)" HELD_DIGEST="$digest"
[[ ! -s calls ]]
grep -qxF "digest=$digest" output
echo 'PASS: worker version tags follow the completed release and reuse its held digest'

cat > bin/git <<'SH'
#!/bin/bash
case "$*" in
  'ls-remote origin '*) printf '%s\trefs/tags/legion-v1.2.3\n' "$GITHUB_SHA" ;;
  '--no-replace-objects cat-file blob '*) echo '{"legion":["linux/amd64"]}' ;;
  'merge-base --is-ancestor '*) exit 0 ;;
  *) exit 2 ;;
esac
SH
chmod +x bin/git
jq -n --rawfile body worker-release.md '{tag_name:"legion-v1.2.3",body:$body,draft:false,prerelease:false,
  published_at:"published",assets:(["SHA256SUMS","legion-linux-amd64.tar.gz"]|map({name:.,size:1,state:"uploaded"}))}' > release.json
read_image=$(jq -er '.worker_image.steps[] | select(.id=="image") | .run' <<< "$ordered")
echo github:example/omp@1.2.3 > .omp-pin
for previous in "$digest" invalid "sha256:$(printf '6%.0s' {1..64})" unsigned; do
  : > output
  signed=true
  if [[ $previous == unsigned ]]; then signed=false; previous=$digest; fi
  execute "$read_image" PREVIOUS_DIGEST="$previous" PREVIOUS=1.2.3 VERSION=1.2.4 SIGNED="$signed"
  grep -qxF 'omp_version=1.2.3' output
  grep -qxF 'label=1.2.4' output
  if [[ $previous == "$digest" && $signed == true ]]; then
    grep -qxF "cache_from=type=registry,ref=$image@$digest" output
  elif grep -q '^cache_from=' output; then exit 1; fi
done
rm bin/git
echo 'PASS: only an attested release feeds the cache; moved and forged images leave the build cold'

request=$(jq -er '.test_intent.steps[] | select(.id=="request") | .run' <<< "$listener")
preflight=$(jq -er '.publish_test_images.steps[] | select(.id=="preflight") | .run' <<< "$listener")
publish=$(jq -er '.publish_test_images.steps[] | select(.name=="Publish test images") | .run' <<< "$listener")
mkdir -p origin/.github/workflows
git -C origin init -q -b main
cp "$flows/release.yaml" origin/.github/workflows/
commit_source() {
  git -C origin add -A
  git -C origin -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm 'release test'
  git -C origin rev-parse HEAD
}
trusted=$(commit_source)
echo 'branch' > origin/README
sha=$(commit_source)
echo '# different issuer' >> origin/.github/workflows/release.yaml
forged=$(commit_source)
git -C origin config uploadpack.allowFilter true
branch() {
  local title=$1 head=${2:-$sha} selected run
  : > calls; : > output; : > summary
  run=$(jq -cn --arg sha "$head" --arg title "$title" \
    '{id:23,run_attempt:2,event:"workflow_dispatch",path:".github/workflows/release.yaml",
      head_repository:{full_name:"example/project"},head_branch:"feature",
      head_sha:$sha,display_title:$title,status:"completed",conclusion:"success"}' |
    jq -c "${4:-.}") || return
  execute "$request" GITHUB_SHA="$trusted" HEAD_SHA="$head" RUN_ID=23 ATTEMPT=2 RUN_DATA="$run" \
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$work/origin.insteadOf" \
    GIT_CONFIG_VALUE_0="https://github.com/example/project.git" || return
  selected=$(<output)
  execute "$preflight" SELECTION="${selected#selection=}" HEAD_SHA="$head" || return
  execute "$publish" SELECTION="${selected#selection=}" HEAD_SHA="$head" STORED="${3:-}" || return
}
names=(envoy-amd64 envoy-arm64 loadtest-amd64 loadtest-arm64 worker)
for name in "${names[@]}"; do cp complete.tar "oci/$name.oci.tar"; done
all='Release Packages [all] test-key (test)'
worker_title='Release Packages [worker] - (test)'
for title in '' 'Release Packages [none] - (test)' 'Release Packages [none] Release Packages [worker] - (test)' \
    'Release Packages [worker] abc' 'Release Packages [other] abc (test)' "$all extra" \
    'test-publication-2-all'; do
  refuse branch "$title"
  [[ ! -s calls ]]
done
refuse branch "$all" "$forged"
[[ ! -s calls ]]
refuse branch "$all" latest
[[ ! -s calls ]]
for change in '.run_attempt=3' 'del(.run_attempt)' 'del(.head_sha)' 'del(.display_title)' \
  '.id=24' '.conclusion="failure"' '.head_branch="main"' '.path=".github/workflows/other.yaml"' \
  '.head_repository.full_name="elsewhere/project"' '.event="push"' '.head_sha="0000000000000000000000000000000000000000"'; do
  refuse branch "$all" "$sha" '' "$change"
  [[ ! -s calls ]]
done
echo 'PASS: unchecked issuers, forged artifacts, stale attempts and malformed titles cannot authorize registry writes'
for name in "${names[@]}"; do
  mv "oci/$name.oci.tar" absent
  refuse branch "$all"
  [[ ! -s calls ]]
  mv absent "oci/$name.oci.tar"
done
for part in "${digest#*:}" config layer; do
  tar -cf oci/worker.oci.tar --exclude="blobs/sha256/$part" -C layout index.json blobs
  if branch "$all"; then exit 1; else test "$?" -eq 18; fi
  [[ ! -s calls ]]
done
cp complete.tar oci/worker.oci.tar
branch "$worker_title"
[[ $(wc -l < calls) == 1 ]]
grep -qxF "copy oci:$work/worker-oci docker://$image:test-$sha" calls
branch 'Release Packages [listener] 00000000-0000-4000-8000-000000000042 (test)'
[[ $(wc -l < calls) == 6 ]]
if grep -qF -- '-worker' calls; then exit 1; fi
branch "$all"
[[ $(wc -l < calls) == 7 ]]
for family in envoy loadtest; do
  dest="ghcr.io/example/project/$family"
  for arch in amd64 arm64; do grep -qxF "copy oci:$work/$family-$arch-oci docker://$dest@$digest" calls; done
  grep -qF -- "--tag $dest:test-$sha " calls
  grep -qF "$dest@$digest" summary
done
grep -qF "$image@$digest" summary
refuse branch "$worker_title" "$sha" "sha256:$(printf '9%.0s' {1..64})"
grep -qF 'holds digest' stderr
echo 'PASS: opt-in test image families, no intent and incomplete archives, wrong worker digest'
