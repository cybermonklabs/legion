#!/usr/bin/env bash
# Tests for `worker-image-keep-tag.sh`: non-release runs keep any image the commit's tag names;
# only release builds verify main's attestation and the release version before keeping it.
# (.github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names).
#
# Each case runs the real script with a stand-in `docker` and a stand-in `gh` first on PATH.
#
# The stand-in docker answers `docker buildx imagetools inspect --format <format> <ref>` as buildx
# does: the digest read of the case's tag with the case's digest on stdout, or with the case's
# refusal on stderr and exit 1; and the labels read of the image by that digest, the same way, with
# the case's labels. The refusals are buildx's own words as release-push.test.sh records them for
# release-envoy-listener.yaml's Determine latest step (buildx v0.38.1):
# `ERROR: <image>:<tag>: not found` for a tag the registry does not hold, `unexpected status from
# HEAD request to <url>: 503 Service Unavailable` for a registry that fails, and
# `failed to authorize: ... 404 Not Found` for a token endpoint's 404.
#
# The stand-in gh holds the attestations the case gives for the image, one line each:
# `<initiator>|<signer identity>|<source ref>|<source digest>|<runner>`. It answers the
# attestations read as GitHub does, with `gh api --include`'s status line: 404 where it holds
# none, else 200. It decides `gh attestation verify` as cli/cli v2.106.0 does, from the flags it
# is given (pkg/cmd/attestation): it skips an attestation no user made (api/client.go); Sigstore
# refuses one whose signer is not --cert-identity's or whose runner is not GitHub-hosted under
# --deny-self-hosted-runners (verification/sigstore.go); and the policy refuses one whose source
# digest or source ref is not --source-digest's or --source-ref's (verification/extensions.go).
# With no terminal gh prints only its last line, so the stand-in prints `Error: no attestations
# found`, `Error: verifying with issuer "sigstore.dev"` or the last attestation's
# `Error: expected <field> to be <want>, got <have>`, and nothing when one passes.
# A case can also make either read fail instead (LIST_FAULT, VERIFY_FAULT).
#
# Any other call of either stand-in is refused with exit 2. Every call is recorded, so a case says
# what the script read and with which flags.
#
# The cases:
#   1. no tag (buildx's not-found line): exit 0, no digest written, nothing else read;
#   2. a non-release run in the interval before attestation: keeps the digest, writes kept=true,
#      and reads no attestations or labels;
#   3. a release over an unattested tag: builds and moves the tag without reading labels;
#   4. a release over a main-attested tag with its own version label: keeps the digest and marker;
#   5. a release over a tag attested under other terms: builds and moves the tag;
#   6. a release over a main-attested tag with another version label: builds and moves the tag;
#   7. a failed attestations read, or an unclassified verify error: exit 1 and no output keys;
#   8. any other refusal of the tag read: exit 1 and no output keys;
#   9. a digest that is not sha256:<64 hex>: exit 1 and nothing else read;
#  10. a release build's refused labels read, and invalid labels JSON: exit 1;
#  11. an empty input: exit 1 and no read.
#
# NO CASE REACHES THE NETWORK: every case is the stand-ins and the script.
#
# Run from anywhere: .github/scripts/worker-image-keep-tag.test.sh
# CI runs it as //.github/scripts:worker_image_keep_tag_test, in a test leg of ci.yaml.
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

repo=cybermonklabs/legion
image=ghcr.io/cybermonklabs/legion-worker
built_sha=b7563a8277b6f7c0f422231635dc920d5f053ce0
tag="$image:sha-b7563a8277b6"
released=sha256:76ac0d93baf93fe25cc6ca88cc8546e0f0e4ef0cc95bc053ffd0b59a4c4e8457
dispatched=sha256:92dd09e49ef26dd923786ef2ae175bf5b4d3b51a3df8c42acacfad0a1b17abe2
# Another commit, which an image main attested for it was not built from.
other_sha=a0cbcf0fde5ac203a00f6d768b640f6591987774
signer="https://github.com/$repo/.github/workflows/worker-image.yaml"

# attested <source digest> [<ref>] [<runner>] [<initiator>]: an attestation this workflow signed
# in a run started on <ref> (refs/heads/main by default).
attested() {
  local ref=${2:-refs/heads/main}
  printf '%s|%s@%s|%s|%s|%s' "${4:-user}" "$signer" "$ref" "$ref" "$1" "${3:-github-hosted}"
}
main_attested=$(attested "$built_sha")

# labels <revision> <version>: the labels the build step writes, with the Dockerfile's source.
labels() {
  printf '{"org.opencontainers.image.revision":"%s","org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.version":"%s"}' "$1" "$2"
}

digest_read="buildx imagetools inspect --format {{.Manifest.Digest}} $tag"
version_tag="$image:27.0.0"
version_read="buildx imagetools inspect --format {{.Manifest.Digest}} $version_tag"
labels_read() { printf 'buildx imagetools inspect --format {{json .Image.Config.Labels}} %s' "$image@$1"; }
list_read() {
  printf 'gh [api][--method][GET][--include][repos/%s/attestations/%s][-f][per_page=1][-f][predicate_type=https://slsa.dev/provenance/v1]' "$repo" "$1"
}
verify_call() {
  printf 'gh [attestation][verify][oci://%s@%s][--repo][%s][--source-digest][%s][--cert-identity][%s@refs/heads/main][--source-ref][refs/heads/main][--deny-self-hosted-runners]' \
    "$image" "$1" "$repo" "$built_sha" "$signer"
}
# reads <digest> [verify]: the calls of a release case whose version tag the registry does not
# hold, which reads the commit's tag and then the attestations of <digest>, and verifies them with
# `verify`.
reads() {
  printf '%s\n%s\n%s' "$version_read" "$digest_read" "$(list_read "$1")"
  [ -z "${2:-}" ] || printf '\n%s' "$(verify_call "$1")"
}

mkdir -p "$work/bin"
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
# `docker buildx imagetools inspect --format <format> <ref>`: the digest read of STAND_IN_TAG is
# answered from TAG_ANSWER, that of STAND_IN_VERSION_TAG from VERSION_TAG_ANSWER, and the labels
# read of STAND_IN_IMAGE@STAND_IN_DIGEST from LABELS_ANSWER.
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
    "{{.Manifest.Digest}}|$STAND_IN_VERSION_TAG") answer "$VERSION_TAG_ANSWER" "$*" ;;
    "{{json .Image.Config.Labels}}|$STAND_IN_IMAGE@$STAND_IN_DIGEST") answer "$LABELS_ANSWER" "$*" ;;
  esac
fi
echo "stand-in docker: unexpected call: $*" >&2
exit 2
SH
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
# The attestations read of STAND_IN_DIGEST in STAND_IN_REPO, and `gh attestation verify` of
# STAND_IN_IMAGE@STAND_IN_DIGEST, from ATTESTATIONS (the test's header says how). LIST_FAULT
# answers the read with that status line instead, or with no answer for `net`; VERIFY_FAULT makes
# the verify print that error and exit 1.
{ printf 'gh '; printf '[%s]' "$@"; printf '\n'; } >> "$STAND_IN_CALLS"
url="https://api.github.com/repos/$STAND_IN_REPO/attestations/$STAND_IN_DIGEST"
refuse() { printf '\nError: %s\n' "$1" >&2; exit 1; }
if [ "$*" = "api --method GET --include repos/$STAND_IN_REPO/attestations/$STAND_IN_DIGEST -f per_page=1 -f predicate_type=https://slsa.dev/provenance/v1" ]; then
  case $LIST_FAULT in
    "") ;;
    net)
      echo "Get \"$url?per_page=1&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1\": dial tcp: lookup api.github.com: i/o timeout" >&2
      exit 1 ;;
    *)
      printf 'HTTP/2.0 %s\nContent-Type: application/json; charset=utf-8\r\n\r\n{"message":"%s"}' "$LIST_FAULT" "${LIST_FAULT#* }"
      echo "gh: ${LIST_FAULT#* } (HTTP ${LIST_FAULT%% *})" >&2
      exit 1 ;;
  esac
  if [ -z "$ATTESTATIONS" ]; then
    printf 'HTTP/2.0 404 Not Found\nContent-Type: application/json; charset=utf-8\r\n\r\n{"message":"Not Found","status":"404"}'
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
  fi
  printf 'HTTP/2.0 200 OK\nContent-Type: application/json; charset=utf-8\r\n\r\n{"attestations":[{"bundle_url":"https://example.invalid/bundle","initiator":"user"}]}'
  exit 0
fi
if [ "$#" -ge 3 ] && [ "$1 $2 $3" = "attestation verify oci://$STAND_IN_IMAGE@$STAND_IN_DIGEST" ]; then
  shift 3
  [ -z "$VERIFY_FAULT" ] || refuse "$VERIFY_FAULT"
  identity="" source_ref="" source_digest="" hosted_only=false
  while [ "$#" -gt 0 ]; do
    case $1 in
      --repo) [ "$2" = "$STAND_IN_REPO" ] || { echo "stand-in gh: no attestations of $2" >&2; exit 2; }; shift 2 ;;
      --cert-identity) identity=$2; shift 2 ;;
      --source-ref) source_ref=$2; shift 2 ;;
      --source-digest) source_digest=$2; shift 2 ;;
      --deny-self-hosted-runners) hosted_only=true; shift ;;
      *) echo "stand-in gh: unexpected flag $1" >&2; exit 2 ;;
    esac
  done
  [ -n "$ATTESTATIONS" ] || refuse "HTTP 404: Not Found ($url?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)"
  users=0 signed=0 last=""
  while IFS='|' read -r initiator san ref digest runner; do
    [ "$initiator" = user ] || continue
    users=$((users + 1))
    if [ -n "$identity" ] && [ "$san" != "$identity" ]; then continue; fi
    if $hosted_only && [ "$runner" != github-hosted ]; then continue; fi
    signed=$((signed + 1))
    if [ -n "$source_digest" ] && [ "$digest" != "$source_digest" ]; then
      last="expected SourceRepositoryDigest to be $source_digest, got $digest"
      continue
    fi
    if [ -n "$source_ref" ] && [ "$ref" != "$source_ref" ]; then
      last="expected SourceRepositoryRef to be $source_ref, got $ref"
      continue
    fi
    exit 0
  done <<<"$ATTESTATIONS"
  [ "$users" -gt 0 ] || refuse "no attestations found"
  [ "$signed" -gt 0 ] || refuse 'verifying with issuer "sigstore.dev"'
  refuse "$last"
fi
echo "stand-in gh: unexpected call: $*" >&2
exit 2
SH
chmod +x "$work/bin/docker" "$work/bin/gh"

# keep <release_version> <tag answer> <attestations> [<labels answer>] [<version tag answer>]: runs
# the script as the step runs it, with the stand-ins first on PATH and $list_fault and
# $verify_fault as their faults. The registry holds no version tag unless <version tag answer>
# says otherwise. It leaves the exit status in $rc, what the script printed (stdout and stderr) in
# $out, what it wrote to $GITHUB_OUTPUT in $written and the stand-ins' calls in $calls.
list_fault=""
verify_fault=""
keep() {
  local digest="" version_answer=${5:-"err:ERROR: $version_tag: not found"}
  case $2 in out:*) digest=${2#out:} ;; esac
  case $version_answer in out:*) digest=${version_answer#out:} ;; esac
  : > "$work/output"
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="$tag" BUILT_SHA="$built_sha" \
    RELEASE_VERSION="$1" GITHUB_REPOSITORY="$repo" GITHUB_SERVER_URL=https://github.com \
    GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" STAND_IN_TAG="$tag" \
    STAND_IN_VERSION_TAG="$version_tag" VERSION_TAG_ANSWER="$version_answer" \
    STAND_IN_IMAGE="$image" STAND_IN_REPO="$repo" STAND_IN_DIGEST="$digest" TAG_ANSWER="$2" \
    ATTESTATIONS="$3" LABELS_ANSWER="${4:-}" LIST_FAULT="$list_fault" VERIFY_FAULT="$verify_fault" \
    "$keep_script" 2>&1)
  rc=$?
  set -e
  written=$(<"$work/output")
  calls=$(<"$work/calls")
}
# Each row checks the exit status, every output key and every tool call, in order.
result() {
  check "$1" "$(is "$rc|$written|$calls" "$2|$3|$4")"
}

diagnostics() {
  local line
  while IFS= read -r line; do
    check "$1: tool diagnostic '$line' printed" "$(has_line "$out" "$line")"
  done <<<"$2"
  check "$1: error annotation present" "$(contains "$out" '^::error::')"
}

echo "case 1: no tag"
keep "" "err:ERROR: $tag: not found" ""
result "no tag: exit 0, no output keys, only the digest read" 0 "" "$digest_read"
keep "" $'err:buildx diagnostic\n'"ERROR: $tag: not found" ""
result "not-found after a diagnostic: exit 0, no output keys, only the digest read" 0 "" "$digest_read"

echo "case 2: non-release run before attestation"
keep "" "out:$released" ""
result "interval: exit 0, digest and kept=true, no gh or labels read" \
  0 "digest=$released"$'\nkept=true' "$digest_read"

echo "case 3: release over an unattested tag"
keep 27.0.0 "out:$released" "" "out:$(labels "$built_sha" 27.0.0)"
result "unattested release: exit 0, no output keys, list but no verify or labels read" \
  0 "" "$(reads "$released")"

echo "case 4: release over a main-attested tag with the matching version"
keep 27.0.0 "out:$released" "$main_attested" "out:$(labels "$built_sha" 27.0.0)"
result "matching release: exit 0, digest and kept=true, consumers' verify flags then labels by digest" \
  0 "digest=$released"$'\nkept=true' "$(reads "$released" verify)"$'\n'"$(labels_read "$released")"

echo "case 5: release over a tag attested under other terms"
keep 27.0.0 "out:$dispatched" "$(attested "$built_sha" refs/heads/infra-1464)"
result "branch signer: exit 0, no output keys, verify but no labels read" \
  0 "" "$(reads "$dispatched" verify)"
keep 27.0.0 "out:$dispatched" "user|$signer@refs/heads/main|refs/heads/infra-1464|$built_sha|github-hosted"
result "branch source ref: exit 0, no output keys, verify but no labels read" \
  0 "" "$(reads "$dispatched" verify)"
keep 27.0.0 "out:$dispatched" "$(attested "$built_sha" refs/heads/main self-hosted)"
result "self-hosted signer: exit 0, no output keys, verify but no labels read" \
  0 "" "$(reads "$dispatched" verify)"
keep 27.0.0 "out:$dispatched" "$(attested "$built_sha" refs/heads/main github-hosted github)"
result "no user attestation: exit 0, no output keys, verify but no labels read" \
  0 "" "$(reads "$dispatched" verify)"
keep 27.0.0 "out:$released" "$(attested "$other_sha")"
result "another source commit: exit 0, no output keys, verify but no labels read" \
  0 "" "$(reads "$released" verify)"

echo "case 6: release over a main-attested tag with another version"
keep 27.0.0 "out:$dispatched" "$main_attested" "out:$(labels "$built_sha" sha-b7563a8277b6)"
result "other version: exit 0, no output keys, verify then labels by digest" \
  0 "" "$(reads "$dispatched" verify)"$'\n'"$(labels_read "$dispatched")"
keep 27.0.0 "out:$dispatched" "$main_attested" 'out:{"org.opencontainers.image.version":"27.0.0\n::stop-commands::x\r::add-mask::y"}'
result "version with newline and CR: exit 0, no output keys, verify then labels by digest" \
  0 "" "$(reads "$dispatched" verify)"$'\n'"$(labels_read "$dispatched")"
check "version text starts no workflow command" "$(is "$(contains "$out" '^::')" false)"
check "version text contains no literal CR" "$(is "$(contains "$out" $'\r')" false)"
keep 27.0.0 "out:$dispatched" "$main_attested" "out:$(labels "$other_sha" 27.0.0)"
result "this release's version on another commit's image: exit 0, no output keys, verify then labels by digest" \
  0 "" "$(reads "$dispatched" verify)"$'\n'"$(labels_read "$dispatched")"
check "another commit's image: it says why it builds, the label shown as JSON" \
  "$(has_line "$out" "$tag names $image@$dispatched, whose revision label is \"$other_sha\", not this build's commit $built_sha: this run builds, probes and pushes its own image, and moves the commit's tag to it.")"
keep 27.0.0 "out:$dispatched" "$main_attested" 'out:{"org.opencontainers.image.revision":"'"$built_sha"'","org.opencontainers.image.version":"27.0.0\n"}'
result "this release's version with a newline after it: exit 0, no output keys, a build of its own" \
  0 "" "$(reads "$dispatched" verify)"$'\n'"$(labels_read "$dispatched")"
check "a version with a newline after it: it says why it builds, the label shown as JSON" \
  "$(has_line "$out" "$tag names $image@$dispatched, whose version label is \"27.0.0\\n\", not this release's 27.0.0: this run builds, probes and pushes its own image, and moves the commit's tag to it.")"
# A NUL byte after the version: a shell variable cannot hold one, so a comparison in the shell
# reads the label as this release's version. The comparison is jq's, as version-tag's is, so the
# image is not kept and version-tag never refuses an image this step kept.
keep 27.0.0 "out:$dispatched" "$main_attested" 'out:{"org.opencontainers.image.revision":"'"$built_sha"'","org.opencontainers.image.version":"27.0.0\u0000"}'
result "this release's version with a NUL byte after it: exit 0, no output keys, a build of its own" \
  0 "" "$(reads "$dispatched" verify)"$'\n'"$(labels_read "$dispatched")"
check "a version with a NUL byte after it: it says why it builds, the label shown as JSON" \
  "$(has_line "$out" "$tag names $image@$dispatched, whose version label is \"27.0.0\\u0000\", not this release's 27.0.0: this run builds, probes and pushes its own image, and moves the commit's tag to it.")"

echo "case 7: failed attestation reads and unclassified verify errors"
for list_fault in "503 Service Unavailable" "403 Forbidden" net; do
  keep 27.0.0 "out:$released" "$main_attested"
  result "attestations read $list_fault: exit 1, no output keys, no verify or labels read" \
    1 "" "$(reads "$released")"
  case $list_fault in
    net)
      answer="Get \"https://api.github.com/repos/$repo/attestations/$released?per_page=1&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1\": dial tcp: lookup api.github.com: i/o timeout" ;;
    *) answer="gh: ${list_fault#* } (HTTP ${list_fault%% *})" ;;
  esac
  diagnostics "attestations read $list_fault" "$answer"
done
list_fault=""
for verify_fault in \
  "HTTP 503: Service Unavailable (https://api.github.com/repos/$repo/attestations/$released?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)" \
  "HTTP 404: Not Found (https://api.github.com/repos/$repo/attestations/$released?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)" \
  "failed to choose verifier based on provided bundle issuer: public good verifier is not available (initialization may have failed)" \
  "error creating Sigstore verifier: no valid Sigstore verifiers could be initialized" \
  "failed to fetch bundle with URL: request to fetch bundle from URL failed: EOF"; do
  keep 27.0.0 "out:$released" "$main_attested"
  result "verify error $verify_fault: exit 1, no output keys, no labels read" \
    1 "" "$(reads "$released" verify)"
  diagnostics "verify error" "Error: $verify_fault"
done
verify_fault=""

echo "case 8: tag read errors other than not found"
for answer in \
  "ERROR: unexpected status from HEAD request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/sha-b7563a8277b6: 503 Service Unavailable" \
  "ERROR: failed to authorize: failed to fetch anonymous token: unexpected status from GET request to https://ghcr.io/token?scope=repository%3Acybermonklabs%2Flegion-worker%3Apull&service=ghcr.io: 404 Not Found" \
  "ERROR: $image:sha-000000000000: not found" \
  "ERROR: $tag: not found"$'\n'"ERROR: a later request failed"; do
  keep "" "err:$answer" ""
  result "tag read $answer: exit 1, no output keys, only the digest read" 1 "" "$digest_read"
  diagnostics "tag read" "$answer"
done

echo "case 9: invalid digests"
for answer in "sha256:$(tr a-f A-F <<<"${released#sha256:}")" "${released%?}" "$released " ""; do
  keep "" "out:$answer" ""
  result "digest '$answer': exit 1, no output keys, only the digest read" 1 "" "$digest_read"
done

echo "case 10: refused labels read and invalid labels JSON"
answer="ERROR: unexpected status from GET request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$released: 503 Service Unavailable"
keep 27.0.0 "out:$released" "$main_attested" "err:$answer"
result "labels read error: exit 1, no output keys, verify then labels by digest" \
  1 "" "$(reads "$released" verify)"$'\n'"$(labels_read "$released")"
diagnostics "labels read" "$answer"
for answer in "not json" '["org.opencontainers.image.version"]'; do
  keep 27.0.0 "out:$released" "$main_attested" "out:$answer"
  result "labels '$answer': exit 1, no output keys, verify then labels by digest" \
    1 "" "$(reads "$released" verify)"$'\n'"$(labels_read "$released")"
  check "labels '$answer': error annotation in one line" \
    "$(is "$(wc -l <<<"$out")|$(contains "$out" '^::error::')" '1|true')"
done

echo "case 12: a release over its own version tag"
# The registry holds the release's version tag, which worker_image_release wrote on an attested
# image: the release keeps that image whatever the commit's tag names since, as after a dispatch
# that pushed the commit's tag beside the release's build.
version_reads() {
  printf '%s\n%s' "$version_read" "$(list_read "$1")"
  [ -z "${2:-}" ] || printf '\n%s' "$(verify_call "$1")"
}
keep 27.0.0 "out:$dispatched" "$main_attested" "out:$(labels "$built_sha" 27.0.0)" "out:$released"
result "version tag on the release's image: exit 0, its digest and kept=true, the commit's tag never read" \
  0 "digest=$released"$'\nkept=true' "$(version_reads "$released" verify)"$'\n'"$(labels_read "$released")"
# An image the version tag names that does not hold up: the build makes its own and pushes the
# commit's tag, which is the only tag it pushes. The release's version tag stays where it is until
# worker_image_release moves it, and only onto a digest whose attestation that job verified.
keep 27.0.0 "out:$dispatched" "" "" "out:$released"
result "version tag on an image with no attestation: exit 0, no output keys, and a build of its own" \
  0 "" "$(version_reads "$released")"
check "version tag on an image with no attestation: it says the build moves the commit's tag alone" \
  "$(has_line "$out" "$version_tag names $image@$released, which has no provenance attestation in $repo: this run builds, probes and pushes its own image, and moves the commit's tag to it. The release's version tag is moved only by worker_image_release, on a digest whose attestation it verified.")"
keep 27.0.0 "out:$dispatched" "$main_attested" "out:$(labels "$other_sha" 27.0.0)" "out:$released"
result "version tag on an image of another commit: exit 0, no output keys, the same build" \
  0 "" "$(version_reads "$released" verify)"$'\n'"$(labels_read "$released")"
answer="ERROR: unexpected status from HEAD request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/27.0.0: 503 Service Unavailable"
keep 27.0.0 "out:$released" "$main_attested" "" "err:$answer"
result "version tag read $answer: exit 1, no output keys, only that read" 1 "" "$version_read"
diagnostics "version tag read" "$answer"
keep "" "out:$released" "" "" "out:$dispatched"
result "a run that is no release never reads a version tag" 0 "digest=$released"$'\nkept=true' "$digest_read"

echo "case 11: an empty input"
: > "$work/output"
: > "$work/calls"
set +e
out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="" BUILT_SHA="$built_sha" GITHUB_REPOSITORY="$repo" \
  GITHUB_SERVER_URL=https://github.com GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" \
  "$keep_script" 2>&1)
rc=$?
set -e
written=$(<"$work/output")
calls=$(<"$work/calls")
result "empty TAG: exit 1, no output keys or tool calls" 1 "" ""

summary "worker-image-keep-tag.sh: existing-tag ownership and the built-versus-kept boundary"
