#!/usr/bin/env bash
# Tests for `worker-image-keep-tag.sh`, the step of worker-image.yaml's build job that reads the
# built commit's sha- tag before the build, and keeps the image it names where the build must not
# move the tag (.github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names).
#
# Each case runs the real script with a stand-in `docker` first on PATH. The stand-in answers
# `docker buildx imagetools inspect --format <format> <ref>` as buildx does: the digest read of the
# case's tag with the case's digest on stdout, or with the case's refusal on stderr and exit 1; and
# the labels read of the image by that digest, the same way, with the case's labels. Any other
# call, a read of another reference among them, is refused with exit 2. Every call is recorded,
# so a case says what the script read. The refusals are buildx's own words as
# release-push.test.sh records them for release-envoy-listener.yaml's Determine latest step
# (buildx v0.38.1, 2026-11-21): `ERROR: <image>:<tag>: not found` for a tag the registry does not
# hold, `unexpected status from HEAD request to <url>: 503 Service Unavailable` for a registry
# that fails, and `failed to authorize: ... 404 Not Found` for a token endpoint's 404.
#
# `released` is the image a release names under the tag, and `dispatched` another build of the
# same commit, which differs since the build is not reproducible.
#
# The cases:
#   1. no tag (buildx's not-found line): exit 0, no digest written, no labels read;
#   2. a tag and no legion_version (a dispatch): the image kept, its digest written; also where the
#      image is a dispatch's, and for a call off main whose legion_version is not its version label;
#   3. a tag whose version label is the release run's version: the image kept;
#   4. a tag whose version label is not the release run's version: exit 0, no digest written;
#   5. a kept image whose revision label is not the built commit: exit 1 and one line naming both;
#      also an image with no labels, and a release run's image of the same version;
#   6. any other refusal of the tag read (a 503, a token endpoint's 404, the not-found line of
#      another tag): exit 1, buildx's words printed, never read as no tag;
#   7. a digest that is not sha256:<64 hex>: exit 1 and no labels read;
#   8. a refused labels read, and labels that are no JSON object: exit 1;
#   9. an empty input: exit 1 and no read.
#
# Negative controls, run when this was written, each on a copy of the script: the loose match
# `grep -Eqi 'manifest unknown|name unknown|not found'` in place of the exact last line fails
# case 6's token 404 and its other tag's line, and reading every refusal as no tag fails its 503
# too (each exits 0 as no tag); without the revision check case 5 fails (each exits 0 and writes
# the digest); a release build read from LEGION_VERSION alone fails case 2's call off main (exit
# 0 and no digest); with no release check case 4 fails (the image kept); without the digest's
# pattern case 7 fails (each reads the labels); and the labels read by TAG, not by the digest,
# fails cases 2 and 3.
#
# NO CASE REACHES THE NETWORK: every case is the stand-in docker and the script.
#
# Run from anywhere: .github/scripts/worker-image-keep-tag.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
keep_script="$script_dir/worker-image-keep-tag.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# has_line <text> <line>: true/false for check; whether one line of the text is exactly <line>.
has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

image=ghcr.io/cybermonklabs/legion-worker
built_sha=b7563a8277b6f7c0f422231635dc920d5f053ce0
tag="$image:sha-b7563a8277b6"
released=sha256:76ac0d93baf93fe25cc6ca88cc8546e0f0e4ef0cc95bc053ffd0b59a4c4e8457
dispatched=sha256:92dd09e49ef26dd923786ef2ae175bf5b4d3b51a3df8c42acacfad0a1b17abe2
# Another commit, whose image the tag must not hand on.
other_sha=a0cbcf0fde5ac203a00f6d768b640f6591987774

# labels <revision> <version>: the labels the build step writes, with the Dockerfile's source.
labels() {
  printf '{"org.opencontainers.image.revision":"%s","org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.version":"%s"}' "$1" "$2"
}

digest_read="buildx imagetools inspect --format {{.Manifest.Digest}} $tag"
labels_read() { printf 'buildx imagetools inspect --format {{json .Image.Config.Labels}} %s' "$image@$1"; }

mkdir -p "$work/bin"
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
# `docker buildx imagetools inspect --format <format> <ref>`: the digest read of STAND_IN_TAG is
# answered from TAG_ANSWER, the labels read of STAND_IN_IMAGE@STAND_IN_DIGEST from LABELS_ANSWER.
# `out:<text>` prints the text, `err:<text>` prints it on stderr and exits 1, as buildx refuses.
printf '%s\n' "$*" >> "$STAND_IN_CALLS"
answer() {
  case $1 in
    out:*) printf '%s\n' "${1#out:}"; exit 0 ;;
    err:*) printf '%s\n' "${1#err:}" >&2; exit 1 ;;
  esac
  echo "stand-in docker: the case gives no answer to: $2" >&2
  exit 2
}
if [ "$#" -eq 6 ] && [ "$1 $2 $3 $4" = "buildx imagetools inspect --format" ]; then
  case "$5|$6" in
    "{{.Manifest.Digest}}|$STAND_IN_TAG") answer "$TAG_ANSWER" "$*" ;;
    "{{json .Image.Config.Labels}}|$STAND_IN_IMAGE@$STAND_IN_DIGEST") answer "$LABELS_ANSWER" "$*" ;;
  esac
fi
echo "stand-in docker: unexpected call: $*" >&2
exit 2
SH
chmod +x "$work/bin/docker"

# keep <legion_version> <version_label> <tag answer> [<labels answer>]: runs the script as the
# step runs it, with the stand-in docker first on PATH. It leaves the exit status in $rc, what the
# script printed (stdout and stderr) in $out, what it wrote to $GITHUB_OUTPUT in $written and the
# stand-in's calls in $calls.
keep() {
  local digest=""
  case $3 in out:*) digest=${3#out:} ;; esac
  : > "$work/output"
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="$tag" BUILT_SHA="$built_sha" \
    VERSION_LABEL="$2" LEGION_VERSION="$1" GITHUB_OUTPUT="$work/output" \
    STAND_IN_CALLS="$work/calls" STAND_IN_TAG="$tag" STAND_IN_IMAGE="$image" \
    STAND_IN_DIGEST="$digest" TAG_ANSWER="$3" LABELS_ANSWER="${4:-}" "$keep_script" 2>&1)
  rc=$?
  set -e
  written=$(<"$work/output")
  calls=$(<"$work/calls")
}

echo "case 1: no tag"
keep "" sha-b7563a8277b6 "err:ERROR: $tag: not found"
check "buildx's not-found line for the tag: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and it says the run builds" "$(has_line "$out" "The registry holds no $tag: this run builds, probes and pushes it.")"
check "  and it reads no labels" "$(is "$calls" "$digest_read")"
keep 27.0.0 27.0.0 "err:ERROR: $tag: not found"
check "a release run with no tag: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
keep "" sha-b7563a8277b6 $'err:buildx diagnostic\n'"ERROR: $tag: not found"
check "the exact not-found line after a diagnostic: exit 0 and no digest written" "$(is "$rc|$written" "0|")"

echo "case 2: a tag and no legion_version, as on every dispatch"
keep "" sha-b7563a8277b6 "out:$released" "out:$(labels "$built_sha" 27.0.0)"
check "the released image under the tag: exit 0 and its digest written" "$(is "$rc|$written" "0|digest=$released")"
check "  and it names the tag and the digest it keeps" \
  "$(has_line "$out" "::notice title=Worker image tag kept::$tag already names $image@$released (revision label $built_sha, version label 27.0.0): this run keeps that image, and builds and pushes nothing")"
check "  and it reads the labels by that digest" "$(is "$calls" "$digest_read"$'\n'"$(labels_read "$released")")"
keep "" sha-b7563a8277b6 "out:$dispatched" "out:$(labels "$built_sha" sha-b7563a8277b6)"
check "a dispatch's image under the tag: kept too" "$(is "$rc|$written" "0|digest=$dispatched")"
keep 27.0.1 sha-b7563a8277b6 "out:$released" "out:$(labels "$built_sha" 27.0.0)"
check "a call off main, whose version label is not its legion_version, is no release build: kept" \
  "$(is "$rc|$written" "0|digest=$released")"

echo "case 3: a tag whose version label is the release run's version"
keep 27.0.0 27.0.0 "out:$released" "out:$(labels "$built_sha" 27.0.0)"
check "the release rerun keeps the image: exit 0 and its digest written" "$(is "$rc|$written" "0|digest=$released")"
check "  and it reads the labels by that digest" "$(is "$calls" "$digest_read"$'\n'"$(labels_read "$released")")"

echo "case 4: a tag whose version label is not the release run's version"
keep 27.0.0 27.0.0 "out:$dispatched" "out:$(labels "$built_sha" sha-b7563a8277b6)"
check "a dispatch's image under the release's tag: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and it says the run builds and moves the tag" \
  "$(has_line "$out" "$tag names $image@$dispatched, whose version label is 'sha-b7563a8277b6', not this release's 27.0.0: this run builds, probes and pushes its own image, and moves $tag to it.")"

echo "case 5: a kept image whose revision label is not the built commit"
keep "" sha-b7563a8277b6 "out:$released" "out:$(labels "$other_sha" sha-b7563a8277b6)"
check "exit 1 and no digest written" "$(is "$rc|$written" "1|")"
check "  in one line" "$(is "$(wc -l <<<"$out")" 1)"
check "  that names both commits" "$(contains "$out" "^::error::.*'$other_sha', not the built commit $built_sha")"
keep "" sha-b7563a8277b6 "out:$released" "out:null"
check "an image with no labels: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
check "  naming an empty revision label" "$(contains "$out" "^::error::.*revision label is '', not the built commit $built_sha")"
keep 27.0.0 27.0.0 "out:$released" "out:$(labels "$other_sha" 27.0.0)"
check "a release run's image of the same version: exit 1 too" "$(is "$rc|$written" "1|")"

echo "case 6: any other refusal of the tag read fails, and is never read as no tag"
refused() {
  check "$1: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  and buildx's words printed" "$(has_line "$out" "$2")"
  check "  and never read as no tag" "$(is "$(contains "$out" 'holds no')" false)"
}
answer="ERROR: unexpected status from HEAD request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/sha-b7563a8277b6: 503 Service Unavailable"
keep "" sha-b7563a8277b6 "err:$answer"
refused "a 503" "$answer"
answer="ERROR: failed to authorize: failed to fetch anonymous token: unexpected status from GET request to https://ghcr.io/token?scope=repository%3Acybermonklabs%2Flegion-worker%3Apull&service=ghcr.io: 404 Not Found"
keep "" sha-b7563a8277b6 "err:$answer"
refused "a token endpoint's 404" "$answer"
answer="ERROR: $image:sha-000000000000: not found"
keep "" sha-b7563a8277b6 "err:$answer"
refused "the not-found line of another tag" "$answer"
answer="ERROR: $tag: not found"$'\n'"ERROR: a later request failed"
keep "" sha-b7563a8277b6 "err:$answer"
refused "the exact not-found line followed by another error" "$answer"

echo "case 7: a digest that is not sha256:<64 hex>"
for answer in "sha256:$(tr a-f A-F <<<"${released#sha256:}")" "${released%?}" "$released " ""; do
  keep "" sha-b7563a8277b6 "out:$answer" "out:$(labels "$built_sha" 27.0.0)"
  check "'$answer': exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  and no labels read" "$(is "$calls" "$digest_read")"
done

echo "case 8: a refused labels read, and labels that are no JSON object"
answer="ERROR: unexpected status from GET request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$released: 503 Service Unavailable"
keep "" sha-b7563a8277b6 "out:$released" "err:$answer"
check "a refused labels read: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
check "  and buildx's words printed" "$(contains "$out" "503 Service Unavailable$")"
for answer in "not json" '["org.opencontainers.image.revision"]'; do
  keep "" sha-b7563a8277b6 "out:$released" "out:$answer"
  check "labels '$answer': exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  in one line" "$(is "$(wc -l <<<"$out")" 1)"
done

echo "case 9: an empty input"
: > "$work/output"
: > "$work/calls"
set +e
out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="" BUILT_SHA="$built_sha" \
  VERSION_LABEL=sha-b7563a8277b6 GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" \
  "$keep_script" 2>&1)
rc=$?
set -e
check "an empty TAG: exit 1 naming it" "$(is "$rc|$out" "1|::error::worker-image-keep-tag.sh needs TAG, which is empty")"
check "  and no read" "$(is "$(<"$work/calls")" "")"

summary "worker-image-keep-tag.sh: the tag read before the worker image's build"
