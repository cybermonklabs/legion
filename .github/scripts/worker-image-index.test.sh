#!/usr/bin/env bash
# Tests for `worker-image-index.sh`: the worker image's index holds exactly the two images the legs
# pushed, each under its own platform, before the build job records it
# (.github/ci-notes/ci-job-worker-image.md#why-each-architecture-builds-on-a-runner-of-its-own).
#
# Each case runs the real script with a stand-in `docker` first on PATH. The stand-in answers
# `docker buildx imagetools create --metadata-file <file> --tag <tag> <ref>...` by writing the
# case's metadata to <file>, or with the case's refusal on stderr and exit 1, and
# `docker buildx imagetools inspect --raw <image>@<digest>` of the digest that metadata names with
# the case's index, or with its refusal. Any other call is refused with exit 2. Every call is
# recorded, so a case says what the script pushed and read.
#
# The cases:
#   1. both legs' digests: one push of the two by digest under the tag, one read back by the index's
#      digest, and digest=<index> written;
#   2. a leg's artifact missing, or holding no sha256:<64 hex>: exit 1, nothing pushed or read;
#   3. a refused push: exit 1, nothing read or written;
#   4. a push whose metadata names no sha256:<64 hex>: exit 1, nothing read or written;
#   5. an index read back with the images swapped, one image missing, a third platform or a
#      refused read: exit 1, nothing written;
#   6. an empty input: exit 1, no call.
#
# NO CASE REACHES THE NETWORK: every case is the stand-in and the script.
#
# Run from anywhere: .github/scripts/worker-image-index.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
index_script="$script_dir/worker-image-index.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

image=ghcr.io/cybermonklabs/legion-worker
tag="$image:sha-b7563a8277b6"
amd64=sha256:aa0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a
arm64=sha256:049bef498eca568213ceea298e0548f7c0fdf95aa5fd4e5e69688b8fc4b723a4
index=sha256:56f488060ad42f1391cb295dc8505c51372684fd48ef2845462b681b9298a9c3

# manifests <platform> <digest>...: the raw index buildx reads back, holding those images.
manifests() {
  local entries="" sep=""
  while [ "$#" -gt 0 ]; do
    entries+="$sep{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"$2\",\"size\":610,\"platform\":{\"architecture\":\"${1#linux/}\",\"os\":\"linux\"}}"
    sep=","
    shift 2
  done
  printf '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[%s]}' "$entries"
}
good_index=$(manifests linux/amd64 "$amd64" linux/arm64 "$arm64")
create_call="buildx imagetools create --metadata-file $work/temp/index-metadata.json --tag $tag $image@$amd64 $image@$arm64"
inspect_call="buildx imagetools inspect --raw $image@$index"

mkdir -p "$work/bin"
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
# CREATE_ANSWER: `meta:<json>` writes the metadata file, `err:<text>` refuses. INSPECT_ANSWER:
# `out:<json>` prints the index, `err:<text>` refuses.
printf '%s\n' "$*" >> "$STAND_IN_CALLS"
if [ "$1 $2 $3 $4" = "buildx imagetools create --metadata-file" ]; then
  case $CREATE_ANSWER in
    meta:*) printf '%s\n' "${CREATE_ANSWER#meta:}" > "$5"; exit 0 ;;
    err:*) printf '%s\n' "${CREATE_ANSWER#err:}" >&2; exit 1 ;;
  esac
fi
if [ "$#" -eq 5 ] && [ "$1 $2 $3 $4" = "buildx imagetools inspect --raw" ]; then
  case $INSPECT_ANSWER in
    out:*) printf '%s\n' "${INSPECT_ANSWER#out:}"; exit 0 ;;
    err:*) printf '%s\n' "${INSPECT_ANSWER#err:}" >&2; exit 1 ;;
  esac
fi
echo "stand-in docker: unexpected call: $*" >&2
exit 2
SH
chmod +x "$work/bin/docker"

# run_index <amd64 file text|-> <arm64 file text|-> <create answer> <inspect answer>: runs the
# script as the step runs it, a leg's file left out where its text is `-`. It leaves the exit status
# in $rc, the output in $out, what it wrote to $GITHUB_OUTPUT in $written and the calls in $calls.
run_index() {
  rm -rf "$work/temp"
  mkdir -p "$work/temp/digests"
  [ "$1" = - ] || printf '%s\n' "$1" > "$work/temp/digests/digest-amd64"
  [ "$2" = - ] || printf '%s\n' "$2" > "$work/temp/digests/digest-arm64"
  : > "$work/output"
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="$tag" RUNNER_TEMP="$work/temp" \
    GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" CREATE_ANSWER="$3" \
    INSPECT_ANSWER="$4" "$index_script" 2>&1)
  rc=$?
  set -e
  written=$(<"$work/output")
  calls=$(<"$work/calls")
}
result() {
  check "$1" "$(is "$rc|$written|$calls" "$2|$3|$4")"
}
metadata="meta:{\"containerimage.descriptor\":{\"mediaType\":\"application/vnd.oci.image.index.v1+json\",\"digest\":\"$index\",\"size\":1609}}"

echo "case 1: both legs' digests"
run_index "$amd64" "$arm64" "$metadata" "out:$good_index"
result "index: exit 0, digest written, one push and one read back" \
  0 "digest=$index" "$create_call"$'\n'"$inspect_call"
check "index: names both images" "$(contains "$out" "linux/amd64 $image@$amd64 and linux/arm64 $image@$arm64")"

echo "case 2: a missing or invalid leg digest"
run_index "$amd64" - "$metadata" "out:$good_index"
result "no arm64 artifact: exit 1, no call" 1 "" ""
check "no arm64 artifact: names the leg" "$(contains "$out" '^::error::no digest of the linux/arm64 image')"
for text in "" "sha256:${amd64:7:63}" "$(tr a-f A-F <<<"$amd64")" "$amd64 trailing"; do
  run_index "$text" "$arm64" "$metadata" "out:$good_index"
  result "amd64 artifact '$text': exit 1, no call" 1 "" ""
done

echo "case 3: a refused push"
run_index "$amd64" "$arm64" "err:ERROR: failed to push $tag: 403 Forbidden" "out:$good_index"
result "refused push: exit 1, nothing read or written" 1 "" "$create_call"
check "refused push: buildx's words and one error" \
  "$(is "$(contains "$out" '403 Forbidden')|$(contains "$out" '^::error::buildx imagetools create did not push')" 'true|true')"

echo "case 4: metadata that names no digest"
for answer in 'meta:{}' 'meta:{"containerimage.descriptor":{"digest":"sha256:short"}}' 'meta:not json'; do
  run_index "$amd64" "$arm64" "$answer" "out:$good_index"
  result "metadata '${answer#meta:}': exit 1, nothing read or written" 1 "" "$create_call"
done

echo "case 5: an index read back that is not the legs' two images"
read_back() {
  run_index "$amd64" "$arm64" "$metadata" "$2"
  result "$1: exit 1, nothing written" 1 "" "$create_call"$'\n'"$inspect_call"
  check "$1: an error annotation" "$(contains "$out" '^::error::')"
}
read_back "images swapped" "out:$(manifests linux/amd64 "$arm64" linux/arm64 "$amd64")"
read_back "the arm64 image missing" "out:$(manifests linux/amd64 "$amd64")"
read_back "a third platform" "out:$(manifests linux/amd64 "$amd64" linux/arm64 "$arm64" linux/riscv64 "$index")"
read_back "a single manifest" 'out:{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}'
read_back "a refused read" "err:ERROR: unexpected status from GET request: 503 Service Unavailable"

echo "case 6: an empty input"
: > "$work/output"
: > "$work/calls"
set +e
out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="" RUNNER_TEMP="$work/temp" GITHUB_OUTPUT="$work/output" \
  STAND_IN_CALLS="$work/calls" "$index_script" 2>&1)
rc=$?
set -e
written=$(<"$work/output")
calls=$(<"$work/calls")
result "empty TAG: exit 1, no output keys or tool calls" 1 "" ""

summary "worker-image-index.sh: the index of the legs' two images"
