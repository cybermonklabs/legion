#!/usr/bin/env bash
set -euo pipefail
scripts=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
workflow=$scripts/../workflows/worker-image.yaml
digest=sha256:$(printf '%064d' 1)
other=sha256:$(printf '%064d' 2)

admission() {
  local held_present=$1 scan_outcome=$2 scanned_digest=$3 cancelled=${4:-false}
  jq -n --arg digest "$digest" --arg scan "$scan_outcome" --arg scanned "$scanned_digest" \
    --arg present "$held_present" --argjson cancelled "$cancelled" \
    --argjson conditions "$(yq -o=json '.jobs.publish_worker.steps | map(select(.id == "held" or .id == "worker_attest_source" or .id == "worker" or .id == "worker_version") | {(.id): .if}) | .[]' "$workflow" | jq -s add)" '
    {cancelled:$cancelled, conditions:$conditions,context:{env:{PI_ENVOY_STATE:"reserved",PI_LEGION_STATE:"reserved",
      CLAUDE_STATE:"reserved",WORKER_DIGEST:$digest},steps:{
      legion_assets:{outcome:"success"}, pi_envoy:{outcome:"success"}, pi_legion:{outcome:"success"},
      claude_package:{outcome:"failure"}, codex_package:{outcome:"failure"},
      source:{outcome:"success",outputs:{current:"true",pi_envoy:"true",pi_legion:"true",claude:"true"}},
      held:{outcome:"success",outputs:{present:$present,digest:(if $present == "true" then $digest else "" end)}},
      worker_layout:{outcome:"success"}, worker_attest:{outcome:"success"},
      worker_source:{outcome:"success", outputs:{current:"true",release_state:"missing"}},
      worker_bundle_names:{outcome:$scan,outputs:{digest:$scanned}}
    }}}' | bun --no-install "$scripts/worker-bindings.mjs" --evaluate
}

result=$(admission false success "$digest")
jq -e '.held and .worker_attest_source and .worker' <<< "$result" >/dev/null || {
  printf 'A failed npm archive step suppressed an independently verified worker: %s\n' "$result" >&2
  exit 1
}
for held_present in false true; do
  for finding in 'failure:' 'skipped:' "success:$other"; do
    result=$(admission "$held_present" "${finding%%:*}" "${finding#*:}")
    jq -e '.held and (.worker_attest_source | not) and (.worker | not)' <<< "$result" >/dev/null
  done
  result=$(admission "$held_present" success "$digest" true)
  jq -e 'all(.[]; not)' <<< "$result" >/dev/null
  result=$(admission "$held_present" success "$digest")
  jq -e --arg held "$held_present" '.worker and (.worker_attest_source == ($held == "false"))' <<< "$result" >/dev/null
done
printf 'Independent package step, selected-digest refusal and cancellation controls passed.\n'

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/repo/.github/scripts" "$work/temp"
mkdir -p "$work/repo/packages/claude-envoy/dist"
printf 'fixture checkout decoy\n' > "$work/repo/packages/claude-envoy/dist/envoy-channel.js"

fixture_failure() {
  local status=$1 line=$2 verdict=none directory_output=no digest_output=no copy_count=0
  if [[ -s $work/log ]]; then verdict=diagnostic; fi
  if [[ -f $work/output ]]; then
    if grep -q '^directory=' "$work/output"; then directory_output=yes; fi
    if grep -q '^digest=' "$work/output"; then digest_output=yes; fi
  fi
  if [[ -f $work/calls ]]; then copy_count=$(grep -c '^cp ' "$work/calls" || :); fi
  printf 'Bundle fixture failed at line %s, case=%s stage=%s shell_exit=%s command_exit=%s copied=%s directory=%s digest=%s diagnostic=%s\n' \
    "$line" "${mode:-setup}" "${phase:-setup}" "$status" "${rc:-unset}" "$copy_count" "$directory_output" "$digest_output" "$verdict" >&2
  return "$status"
}
trap 'fixture_failure "$?" "$LINENO"' ERR
cp "$scripts"/release-registry-image.sh "$work/repo/.github/scripts/"
chmod +x "$work/repo/.github/scripts/"*.sh
config=sha256:$(printf '%064d' 3)
layer=sha256:$(printf '%064d' 4)
foreign=sha256:$(printf '%064d' 9)
container=$(printf '%064d' 5)
image=ghcr.io/example/project-worker
jq -cn --arg config "$config" --arg layer "$layer" '
  {schemaVersion:2,mediaType:"application/vnd.oci.image.manifest.v1+json",
   config:{digest:$config},layers:[{digest:$layer}]}' > "$work/manifest"
object=$(sha256sum -- "$work/manifest")
image_digest=sha256:${object%% *}

cat > "$work/bin/skopeo" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  inspect)
    [[ $# == 3 && $2 == --raw && $3 == "$EXPECTED_SOURCE" ]]
    shopt -s nullglob
    folders=("$RUNNER_TEMP"/worker-installed.*)
    [[ ${#folders[@]} == 1 ]]
    printf 'worker-inspection:%s\n' "${folders[0]##*.}" > "$IMAGE_REF"
    if [[ $MODE == occupied ]]; then printf '%s\n' "$FOREIGN" > "$IMAGE_ID"; fi
    cat "$FIXTURE_MANIFEST" ;;
  copy)
    [[ $# == 3 && $2 == "$EXPECTED_SOURCE" && $3 == "docker-daemon:$(<"$IMAGE_REF")" ]]
    loaded=$CONFIG
    if [[ $MODE == config ]]; then loaded=$FOREIGN; fi
    printf '%s\n' "$loaded" > "$IMAGE_ID"
    printf 'load %s %s\n' "${3#docker-daemon:}" "$loaded" >> "$CALLS" ;;
  *) exit 65 ;;
esac
SH
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CALLS"
case "$1 ${2:-}" in
  'image ls')
    [[ $* == "image ls --quiet --filter reference=$(<"$IMAGE_REF")" ]]
    if [[ -f $IMAGE_ID ]]; then cat "$IMAGE_ID"; fi ;;
  'image inspect')
    [[ $3 == --format && $4 == '{{.Id}}' && $5 == "$(<"$IMAGE_REF")" && -f $IMAGE_ID ]]
    cat "$IMAGE_ID" ;;
  'create --pull=never')
    [[ $* == "create --pull=never --network=none --read-only --entrypoint /bin/false $CONFIG" ]]
    printf '%s\n' "$CONTAINER" ;;
  'container inspect')
    [[ $3 == --format && $4 == '{{.Image}} {{len .Mounts}}' && $5 == "$CONTAINER" ]]
    printf '%s 0\n' "$CONFIG" ;;
  "cp $CONTAINER:/opt/legion/claude-envoy")
    [[ ! -e $3 ]]
    mkdir -p "$3/dist" "$3/legion/roles/fixture/superpowers/skills"
    echo 'fixture role server' > "$3/legion/codex-role-server.js"
    echo 'fixture channel' > "$3/dist/envoy-channel.js"
    ;;
  "cp $CONTAINER:/opt/legion/codex-envoy")
    [[ ! -e $3 ]]
    [[ $MODE != missing ]] || exit 1
    mkdir -p "$3/dist" "$3/bin"
    echo 'fixture dispatch' > "$3/bin/dispatch"
    case $MODE in
      symlink) ln -s /etc/passwd "$3/dist/index.js" ;;
      empty) touch "$3/dist/index.js" ;;
      *) echo 'fixture channel' > "$3/dist/index.js" ;;
    esac ;;
  'rm -v')
    [[ $3 == "$CONTAINER" ]]
    if [[ $MODE == replaced ]]; then printf '%s\n' "$FOREIGN" > "$IMAGE_ID"; fi ;;
  'image rm')
    [[ $# == 3 && $3 == "$(<"$IMAGE_REF")" && -f $IMAGE_ID ]]
    printf 'removed %s %s\n' "$3" "$(<"$IMAGE_ID")" >> "$CALLS"
    rm -- "$IMAGE_ID" ;;
  *) printf 'Forbidden image operation: %s\n' "$1" >&2; exit 65 ;;
esac
SH
chmod +x "$work/bin/"*
extract=$(yq -er '.jobs.publish_worker.steps[] | select(.id == "worker_bundles") | .run' "$workflow")
scan=$(yq -er '.jobs.publish_worker.steps[] | select(.id == "worker_bundle_names") | .run' "$workflow")
common=(GITHUB_WORKSPACE="$work/repo" RUNNER_TEMP="$work/temp" GITHUB_OUTPUT="$work/output"
  PATH="$work/bin:$PATH" CONFIG="$config" CONTAINER="$container" CALLS="$work/calls"
  FOREIGN="$foreign" IMAGE_REF="$work/image-ref" IMAGE_ID="$work/image-id"
  FIXTURE_MANIFEST="$work/manifest" GITHUB_EVENT_NAME=push)
ownership_failed=0
for mode in config missing empty symlink digest occupied replaced substitution removed clean held; do
  : > "$work/output"
  : > "$work/calls"
  rm -f -- "$work/image-ref" "$work/image-id"
  case_temp="$work/temp/$mode"
  mkdir "$case_temp"
  expected_source="oci:$case_temp/worker-oci"
  held=false held_digest='' worker_digest=$image_digest
  case $mode in
    digest) worker_digest=$other ;;
    held) held=true; held_digest=$image_digest; worker_digest=$other; expected_source="docker://$image@$held_digest" ;;
  esac
  rc=0
  phase=extract
  env "${common[@]}" RUNNER_TEMP="$case_temp" MODE="$mode" EXPECTED_SOURCE="$expected_source" \
    HELD_PRESENT="$held" HELD_DIGEST="$held_digest" WORKER_DIGEST="$worker_digest" WORKER_IMAGE="$image" \
    bash -eo pipefail -c "$extract" > "$work/log" 2>&1 || rc=$?
  tag=$(<"$work/image-ref")
  loads=$(grep -c '^load ' "$work/calls" || :)
  removals=$(grep -c '^image rm ' "$work/calls" || :)
  remaining=none
  if [[ -f $work/image-id ]]; then remaining=$(<"$work/image-id"); fi
  printf 'Installed inspection case=%s tag=%s expected_id=%s exit=%s loads=%s remove_requests=%s remaining=%s\n' \
    "$mode" "$tag" "$config" "$rc" "$loads" "$removals" "$remaining"
  if grep -Eq '^(run|start|container start) ' "$work/calls"; then ownership_failed=1; fi
  case $mode in
    digest)
      [[ $loads == 0 && $removals == 0 && $remaining == none ]] || ownership_failed=1 ;;
    occupied)
      [[ $rc == 1 && ! -s $work/output && $loads == 0 && $removals == 0 && $remaining == "$foreign" ]] ||
        ownership_failed=1
      continue ;;
    config|replaced)
      [[ $loads == 1 && $removals == 0 && $remaining == "$foreign" ]] || ownership_failed=1 ;;
    *)
      [[ $loads == 1 && $removals == 1 && $remaining == none ]] &&
        grep -Fxq "load $tag $config" "$work/calls" && grep -Fxq "removed $tag $config" "$work/calls" ||
        ownership_failed=1 ;;
  esac
  case $mode in
    config|missing|empty|symlink|digest)
      [[ $rc == 1 && ! -s $work/output ]]
      if [[ $mode == digest || $mode == config ]]; then
        if grep -q '^create ' "$work/calls"; then fixture_failure 1 "$LINENO" || exit 1; fi
      else
        grep -Fxq "rm -v $container" "$work/calls"
      fi
      printf 'Installed bundle extraction refused %s.\n' "$mode"
      continue ;;
  esac
  [[ $rc == 0 ]]
  grep -Fxq "digest=$image_digest" "$work/output"
  grep -Fxq "rm -v $container" "$work/calls"
  bundles=$(sed -n 's/^directory=//p' "$work/output")
  : > "$work/output"
  rc=0
  phase=verify
  selected=$image_digest
  if [[ $mode == substitution ]]; then selected=$other; fi
  if [[ $mode == removed ]]; then mv "$bundles/codex-envoy" "$case_temp/removed"; fi
  (cd -- "$work/repo" &&
    env "${common[@]}" RUNNER_TEMP="$case_temp" BUNDLES="$bundles" BUNDLE_DIGEST="$image_digest" SELECTED_DIGEST="$selected" \
      bash -eo pipefail -c "$scan") > "$work/log" 2>&1 || rc=$?
  case $mode in
    substitution|removed)
      [[ $rc == 1 && ! -s $work/output ]]
      printf 'Rejected a changed bundle input %s.\n' "$mode" ;;
    *)
      [[ $rc == 0 ]]
      grep -Fxq "digest=$image_digest" "$work/output"
      printf 'Verifier accepted the selected %s image digest.\n' "$mode" ;;
  esac
  if [[ $mode != substitution ]]; then [[ ! -e $bundles ]]; fi
done
[[ $ownership_failed == 0 ]]
