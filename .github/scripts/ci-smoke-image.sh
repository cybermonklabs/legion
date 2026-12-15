#!/usr/bin/env bash
# ci-smoke-image.sh produce|consume: share one real Bazel-built listener image within a CI run.
# Producer: on x86_64 after checkout, setup-bazel and download of ci-targets to
# $RUNNER_TEMP/ci-targets, run `produce`. It validates the selection, queries its tests' inherited
# image variables, and writes needed=true or needed=false to GITHUB_OUTPUT when that is set.
# Upload $RUNNER_TEMP/ci-smoke-image as ci-smoke-image (overwrite on a repeated producer). With
# no image needed it holds no-image.json; otherwise it holds image.tar and manifest.json. A consumer
# needing an image downloads that artifact to the same path before ci-leg.sh prepare.
# The producer tests //packages/envoy:smoke_image without cached test results, saves the Docker
# image tagged legion-envoy-smoke:$GITHUB_SHA, and records run, attempt, head, ID and archive digest.
# A failed-only rerun may reuse an earlier attempt of the same run and head. The consumer checks
# those facts, the archive checksum and the loaded tag's ID and linux/amd64 platform.
# GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_SHA and RUNNER_TEMP are required on both sides.
set -euo pipefail
shopt -s inherit_errexit

fail() { echo "::error::ci-smoke-image: $*" >&2; exit 1; }
[ "$#" = 1 ] && { [ "$1" = produce ] || [ "$1" = consume ]; } || {
  echo 'usage: ci-smoke-image.sh produce|consume' >&2
  exit 2
}
: "${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
: "${GITHUB_RUN_ID:?GITHUB_RUN_ID must name the run}"
: "${GITHUB_RUN_ATTEMPT:?GITHUB_RUN_ATTEMPT must name the attempt}"
: "${GITHUB_SHA:?GITHUB_SHA must name the tested commit}"
[[ $GITHUB_RUN_ID =~ ^[1-9][0-9]*$ ]] || fail 'invalid run ID'
[[ $GITHUB_RUN_ATTEMPT =~ ^[1-9][0-9]{0,8}$ ]] || fail 'invalid run attempt'
[[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]] || fail 'invalid head SHA'
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.."
# Bazel records its client environment in build events.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
artifact=$RUNNER_TEMP/ci-smoke-image
archive=$artifact/image.tar
manifest=$artifact/manifest.json
tag=legion-envoy-smoke:$GITHUB_SHA

image_identity() {
  docker image inspect --format '{{.Id}} {{.Os}}/{{.Architecture}}' "$tag"
}

if [ "$1" = produce ]; then
  mkdir -p "$artifact"
  # A failed or image-free producer must not leave an earlier image artifact behind.
  rm -f "$manifest" "$archive" "$artifact/no-image.json"
  selection=$RUNNER_TEMP/ci-targets/selection.json
  [ -s "$selection" ] || fail "missing selection manifest $selection"
  jq -e -s --arg run "$GITHUB_RUN_ID" --arg head "$GITHUB_SHA" '
    length == 1 and (.[0] | type == "object" and .complete == true
      and .run_id == $run and .head_sha == $head
      and (.run_attempt | type == "string" and test("^[1-9][0-9]{0,8}$"))
      and (.legs | type == "object" and
        (keys | sort) == ["test-arm64", "test-browser", "test-x86_64"] and
        all(to_entries[]; .value | type == "object" and length > 0 and
          all(to_entries[]; (.key | test("^[1-9][0-9]*$")) and
            (.value.labels | type == "array" and all(.[]; type == "string" and startswith("//")))))))' \
    "$selection" > /dev/null || fail 'malformed selection or selection from another run or head'
  selection_attempt=$(jq -r '.run_attempt' "$selection")
  ((selection_attempt <= GITHUB_RUN_ATTEMPT)) || fail 'selection is from a later attempt'
  while IFS=$'\t' read -r job leg; do
    part=$RUNNER_TEMP/ci-targets/parts/$job-$leg.txt
    [ -f "$part" ] || fail "missing selection part $part"
    listed=$(jq -r --arg job "$job" --arg leg "$leg" '.legs[$job][$leg].labels[]' "$selection")
    [ "$listed" = "$(< "$part")" ] || fail "selection differs from part $part"
  done < <(jq -r '.legs | to_entries[] | .key as $job | .value | keys[] | [$job, .] | @tsv' "$selection")
  labels=$(jq -r '[.legs[][] | .labels[]] | unique[] | @json' "$selection" | paste -sd ' ' -)
  query=$RUNNER_TEMP/ci-smoke-image.query
  printf '%s\n' "attr(env_inherit, \"\\bENVOY_SMOKE_IMAGE\\b\", set($labels)) + attr(env_inherit, \"\\bENVOY_SMOKE_HELD_PORT_IMAGE\\b\", set($labels))" > "$query"
  readers=$(bazel query --query_file="$query" --output=label) || fail 'querying selected image readers failed'
  if [ -z "$readers" ]; then
    jq -n --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg head "$GITHUB_SHA" \
      '{run_id:$run, run_attempt:$attempt, head_sha:$head, needed:false}' > "$artifact/no-image.json"
    [ -z "${GITHUB_OUTPUT:-}" ] || printf 'needed=false\n' >> "$GITHUB_OUTPUT"
    echo 'ci-smoke-image: no selected test inherits a smoke image'
    exit 0
  fi
  export ENVOY_SMOKE_IMAGE=$tag
  bazel test --config=ci --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image ||
    fail 'the Bazel smoke image test failed'
  identity=$(image_identity) || fail "the built image $tag is missing"
  [[ $identity =~ ^(sha256:[0-9a-f]{64})\ linux/amd64$ ]] || fail "the built image $tag is not a linux/amd64 image with a valid ID"
  image_id=${BASH_REMATCH[1]}
  docker image save --output "$archive" "$tag" || fail "saving the image $tag failed"
  [ -s "$archive" ] || fail 'the image archive is empty'
  digest=$(sha256sum < "$archive")
  digest=${digest%% *}
  jq -n --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg head "$GITHUB_SHA" \
    --arg tag "$tag" --arg image "$image_id" --arg digest "$digest" \
    '{run_id:$run, run_attempt:$attempt, head_sha:$head, tag:$tag, image_id:$image, archive_sha256:$digest}' > "$manifest"
  [ -z "${GITHUB_OUTPUT:-}" ] || printf 'needed=true\n' >> "$GITHUB_OUTPUT"
else
  [ -s "$manifest" ] || fail "missing image manifest $manifest"
  [ -s "$archive" ] || fail "missing image archive $archive"
  jq -e -s --arg run "$GITHUB_RUN_ID" --arg head "$GITHUB_SHA" --arg tag "$tag" '
    length == 1 and (.[0] | type == "object" and .run_id == $run and .head_sha == $head and .tag == $tag
      and (.run_attempt | type == "string" and test("^[1-9][0-9]{0,8}$"))
      and (.image_id | type == "string" and test("^sha256:[0-9a-f]{64}$"))
      and (.archive_sha256 | type == "string" and test("^[0-9a-f]{64}$")))' "$manifest" > /dev/null ||
    fail 'malformed image manifest or image from another run or head'
  attempt=$(jq -r '.run_attempt' "$manifest")
  ((attempt <= GITHUB_RUN_ATTEMPT)) || fail 'image manifest is from a later attempt'
  expected_id=$(jq -r '.image_id' "$manifest")
  expected_digest=$(jq -r '.archive_sha256' "$manifest")
  digest=$(sha256sum < "$archive")
  [ "${digest%% *}" = "$expected_digest" ] || fail 'image archive checksum differs from its manifest'
  loaded=$(docker image load --input "$archive") || fail 'loading the image archive failed'
  grep -Fxq "Loaded image: $tag" <<<"$loaded" || fail "the archive did not load the expected tag $tag"
  identity=$(image_identity) || fail "the loaded image $tag is missing"
  [ "$identity" = "$expected_id linux/amd64" ] || fail "the loaded image $tag has the wrong ID or platform"
fi
