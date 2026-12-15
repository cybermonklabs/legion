#!/usr/bin/env bash
# Contract tests for the per-run smoke image producer and consumer. Docker and Bazel are
# stand-ins here; CI also runs the producer against the real //packages/envoy:smoke_image target.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/runner"
head_sha=0123456789abcdef0123456789abcdef01234567
image_id=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
cat > "$work/bin/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$LOG"
printf 'image=%s\n' "${ENVOY_SMOKE_IMAGE:-unset}" >> "$LOG"
[ -z "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-}" ] && [ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ] || exit 99
if [ "$1" = query ]; then
  query_file=${2#--query_file=}
  cat "$query_file" >> "$LOG"
  [ "${FAIL_QUERY:-0}" = 0 ] || exit 1
  [ "${NEED_IMAGE:-true}" != true ] || echo //packages/envoy/internal/smoke:smoke_test
  exit 0
fi
exit "${FAIL_BAZEL:-0}"
STUB
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf 'docker %s\n' "$*" >> "$LOG"
case "$1 $2" in
  'image inspect') printf '%s\n' "${INSPECT_ID:-$IMAGE_ID} ${INSPECT_PLATFORM:-linux/amd64}" ;;
  'image save') printf 'image archive\n' > "$4" ;;
  'image load') [ "${FAIL_LOAD:-0}" = 0 ] || exit 1; echo "Loaded image: ${LOAD_TAG:-legion-envoy-smoke:$GITHUB_SHA}" ;;
  *) exit 2 ;;
esac
STUB
chmod +x "$work/bin/bazel" "$work/bin/docker"
mkdir -p "$work/runner/ci-targets/parts"
export PATH="$work/bin:$PATH" RUNNER_TEMP="$work/runner" GITHUB_SHA="$head_sha" GITHUB_RUN_ID=4711 GITHUB_RUN_ATTEMPT=1
export IMAGE_ID="$image_id" LOG="$work/log" ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret ACTIONS_ID_TOKEN_REQUEST_URL=secret
export GITHUB_OUTPUT="$work/output"
jq -n --arg head "$head_sha" '{run_id:"4711", run_attempt:"1", head_sha:$head, complete:true,
  legs:{"test-arm64":{"1":{labels:[]}}, "test-browser":{"1":{labels:[]}},
    "test-x86_64":{"1":{labels:["//packages/envoy/internal/smoke:smoke_test"]}}}}' > "$RUNNER_TEMP/ci-targets/selection.json"
: > "$RUNNER_TEMP/ci-targets/parts/test-arm64-1.txt"
: > "$RUNNER_TEMP/ci-targets/parts/test-browser-1.txt"
printf '%s\n' //packages/envoy/internal/smoke:smoke_test > "$RUNNER_TEMP/ci-targets/parts/test-x86_64-1.txt"
script="$script_dir/ci-smoke-image.sh"
run() {
  status=0
  output=$(bash "$script" "$@" 2>&1) || status=$?
}
NEED_IMAGE=false run produce
check 'an image-free selection succeeds' "$(is "$status" 0)"
check 'an image-free selection records a no-image marker' "$(is "$(test -s "$RUNNER_TEMP/ci-smoke-image/no-image.json" && echo yes || echo no)" yes)"
check 'an image-free selection outputs needed=false' "$(contains "$(cat "$GITHUB_OUTPUT")" 'needed=false')"
check 'an image-free selection runs no image build' "$(is "$(grep -c '^test ' "$LOG" || true)" 0)"
FAIL_QUERY=1 run produce
check 'a failed inheritor query fails rather than declaring no image' "$(is "$status" 1)"
printf '%s\n' //other:wrong > "$RUNNER_TEMP/ci-targets/parts/test-x86_64-1.txt"
run produce
check 'a mismatched selection part is refused' "$(is "$status" 1)"
printf '%s\n' //packages/envoy/internal/smoke:smoke_test > "$RUNNER_TEMP/ci-targets/parts/test-x86_64-1.txt"
cp "$RUNNER_TEMP/ci-targets/selection.json" "$work/selection"
jq '.head_sha = "ffffffffffffffffffffffffffffffffffffffff"' "$work/selection" > "$RUNNER_TEMP/ci-targets/selection.json"
run produce
check 'a selection of another head is refused' "$(is "$status" 1)"
jq '.complete = false' "$work/selection" > "$RUNNER_TEMP/ci-targets/selection.json"
run produce
check 'an incomplete selection is refused' "$(is "$status" 1)"
cp "$work/selection" "$RUNNER_TEMP/ci-targets/selection.json"
run produce
check 'producer succeeds' "$(is "$status" 0)"
check 'query includes the selected label and both image variables' \
  "$(is "$(contains "$(cat "$LOG")" '//packages/envoy/internal/smoke:smoke_test') $(contains "$(cat "$LOG")" ENVOY_SMOKE_IMAGE) $(contains "$(cat "$LOG")" ENVOY_SMOKE_HELD_PORT_IMAGE)" 'true true true')"
check 'producer emits needed=true' "$(contains "$(cat "$GITHUB_OUTPUT")" 'needed=true')"
check 'producer executes the real image target without cached test results' "$(contains "$(cat "$LOG")" 'test --config=ci --nocache_test_results --test_timeout=1200 --test_env=ENVOY_SMOKE_IMAGE //packages/envoy:smoke_image')"
check 'producer passes the head-specific tag into Bazel' "$(contains "$(cat "$LOG")" "image=legion-envoy-smoke:$head_sha")"
check 'producer exports an archive' "$(is "$(test -s "$RUNNER_TEMP/ci-smoke-image/image.tar" && echo yes || echo no)" yes)"
check 'producer writes run and image metadata' "$(is "$(jq -r '.run_id + " " + .head_sha + " " + .image_id' "$RUNNER_TEMP/ci-smoke-image/manifest.json")" "4711 $head_sha $image_id")"
run consume
check 'consumer accepts the produced image' "$(is "$status" 0)"
check 'consumer loads the archive' "$(contains "$(cat "$LOG")" "docker image load --input $RUNNER_TEMP/ci-smoke-image/image.tar")"
GITHUB_RUN_ATTEMPT=2 run consume
check 'failed-only rerun accepts an earlier attempt of the same run' "$(is "$status" 0)"
GITHUB_RUN_ID=4712 run consume
check 'consumer refuses another run' "$(is "$status" 1)"
GITHUB_SHA=ffffffffffffffffffffffffffffffffffffffff run consume
check 'consumer refuses another head' "$(is "$status" 1)"
jq '.tag = "legion-envoy-smoke:wrong"' "$RUNNER_TEMP/ci-smoke-image/manifest.json" > "$work/changed"
cp "$work/changed" "$RUNNER_TEMP/ci-smoke-image/manifest.json"
run consume
check 'consumer refuses a manifest naming the wrong tag' "$(is "$status" 1)"
run produce
jq '.run_attempt = "2"' "$RUNNER_TEMP/ci-smoke-image/manifest.json" > "$work/changed"
cp "$work/changed" "$RUNNER_TEMP/ci-smoke-image/manifest.json"
run consume
check 'consumer refuses a later attempt' "$(is "$status" 1)"
run produce
printf 'corrupt\n' >> "$RUNNER_TEMP/ci-smoke-image/image.tar"
run consume
check 'consumer refuses damaged archive' "$(is "$status" 1)"
check 'checksum failure names the archive' "$(contains "$output" 'checksum differs')"
run produce
INSPECT_ID=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb run consume
check 'consumer refuses a different loaded image even when a tag already exists' "$(is "$status" 1)"
check 'wrong image failure names the identity mismatch' "$(contains "$output" 'wrong ID or platform')"
LOAD_TAG=legion-envoy-smoke:wrong run consume
check 'consumer refuses an archive which does not load the expected tag' "$(is "$status" 1)"
check 'wrong tag failure names the missing tag' "$(contains "$output" 'did not load the expected tag')"
FAIL_LOAD=1 run consume
check 'consumer refuses a failed load' "$(is "$status" 1)"
rm "$RUNNER_TEMP/ci-smoke-image/image.tar"
run consume
check 'consumer refuses a missing archive' "$(is "$status" 1)"
rm "$RUNNER_TEMP/ci-smoke-image/manifest.json"
run consume
check 'consumer refuses a missing manifest' "$(is "$status" 1)"
run produce
FAIL_BAZEL=1 run produce
check 'producer refuses a failed Bazel image test' "$(is "$status" 1)"
check 'producer leaves no valid manifest after a failed build' "$(is "$(test -e "$RUNNER_TEMP/ci-smoke-image/manifest.json" && echo yes || echo no)" no)"
INSPECT_PLATFORM=linux/arm64 run produce
check 'producer refuses an image of another architecture' "$(is "$status" 1)"
summary 'ci-smoke-image builds once and validates the per-run archive before use'
