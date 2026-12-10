#!/usr/bin/env bash
# Tests for `worker-image-keep-tag.sh`, the step of worker-image.yaml's build job that reads the
# built commit's sha- tag before the build, and keeps the image it names only where a run on main
# attested it as built from that commit
# (.github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names).
#
# Each case runs the real script with a stand-in `docker` and a stand-in `gh` first on PATH.
#
# The stand-in docker answers `docker buildx imagetools inspect --format <format> <ref>` as buildx
# does: the digest read of the case's tag with the case's digest on stdout, or with the case's
# refusal on stderr and exit 1; and the labels read of the image by that digest, the same way, with
# the case's labels. The refusals are buildx's own words as release-push.test.sh records them for
# release-envoy-listener.yaml's Determine latest step (buildx v0.38.1, 2026-11-21):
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
# `Error: expected <field> to be <want>, got <have>`, and nothing when one passes. Those words are
# what gh v2.98.0 printed on 2026-12-10 for this repository's 92dd09e4 (attested off main) and,
# with another commit as --source-digest, for 76ac0d93. A case can also make either read fail
# instead (LIST_FAULT, VERIFY_FAULT).
#
# Any other call of either stand-in is refused with exit 2. Every call is recorded, so a case says
# what the script read and with which flags.
#
# `released` is the image the legion-v27.0.0 release named under the tag, which run 48644803840
# found there, and `dispatched` another build of the same commit, which differs since the build is
# not reproducible.
#
# The cases:
#   1. no tag (buildx's not-found line): exit 0, no digest written, nothing else read;
#   2. a tag whose image no run on main attested for the commit: none at all, only a branch's
#      dispatch, a run of another branch calling worker-image.yaml@main, a self-hosted runner, or
#      none a user made: exit 0, no digest written, and the tag moves;
#   3. an image main attested for another commit (refused on --source-digest): the tag moves;
#   4. run 48644803840's case, the image main attested for the commit: kept, its digest written,
#      with exactly the consumers' flags and BUILT_SHA as --source-digest; also beside a branch's
#      attestation;
#   5. a release build: its version label kept; another version label, one with a newline, and no
#      main attestation (a rerun after a publish that failed before worker_image_attest) move it;
#   6. a failed attestations read, or a verify that fails for any other reason: exit 1, no digest
#      written, gh's words printed, never read as "build";
#   7. any other refusal of the tag read (a 503, a token endpoint's 404, the not-found line of
#      another tag): exit 1, buildx's words printed, never read as no tag;
#   8. a digest that is not sha256:<64 hex>: exit 1 and nothing else read;
#   9. a release build's refused labels read, and labels that are no JSON object: exit 1;
#  10. an empty input: exit 1 and no read.
#
# NO CASE REACHES THE NETWORK: every case is the stand-ins and the script.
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
branch_attested=$(attested "$built_sha" refs/heads/infra-1464)

# labels <revision> <version>: the labels the build step writes, with the Dockerfile's source.
labels() {
  printf '{"org.opencontainers.image.revision":"%s","org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.version":"%s"}' "$1" "$2"
}

digest_read="buildx imagetools inspect --format {{.Manifest.Digest}} $tag"
labels_read() { printf 'buildx imagetools inspect --format {{json .Image.Config.Labels}} %s' "$image@$1"; }
list_read() {
  printf 'gh [api][--method][GET][--include][repos/%s/attestations/%s][-f][per_page=1][-f][predicate_type=https://slsa.dev/provenance/v1]' "$repo" "$1"
}
verify_call() {
  printf 'gh [attestation][verify][oci://%s@%s][--repo][%s][--source-digest][%s][--cert-identity][%s@refs/heads/main][--source-ref][refs/heads/main][--deny-self-hosted-runners]' \
    "$image" "$1" "$repo" "$built_sha" "$signer"
}
# reads <digest> [verify]: the calls of a case that reads the attestations of <digest>, and
# verifies them with `verify`.
reads() {
  printf '%s\n%s' "$digest_read" "$(list_read "$1")"
  [ -z "${2:-}" ] || printf '\n%s' "$(verify_call "$1")"
}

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

# keep <release_version> <tag answer> <attestations> [<labels answer>]: runs the script as the step
# runs it, with the stand-ins first on PATH and $list_fault and $verify_fault as their faults. It
# leaves the exit status in $rc, what the script printed (stdout and stderr) in $out, what it wrote
# to $GITHUB_OUTPUT in $written and the stand-ins' calls in $calls.
list_fault=""
verify_fault=""
keep() {
  local digest=""
  case $2 in out:*) digest=${2#out:} ;; esac
  : > "$work/output"
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="$tag" BUILT_SHA="$built_sha" \
    RELEASE_VERSION="$1" GITHUB_REPOSITORY="$repo" GITHUB_SERVER_URL=https://github.com \
    GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" STAND_IN_TAG="$tag" \
    STAND_IN_IMAGE="$image" STAND_IN_REPO="$repo" STAND_IN_DIGEST="$digest" TAG_ANSWER="$2" \
    ATTESTATIONS="$3" LABELS_ANSWER="${4:-}" LIST_FAULT="$list_fault" VERIFY_FAULT="$verify_fault" \
    "$keep_script" 2>&1)
  rc=$?
  set -e
  written=$(<"$work/output")
  calls=$(<"$work/calls")
}
# moves <digest> <why>: the line the script prints where it builds and moves the tag.
moves() { printf '%s names %s, %s: this run builds, probes and pushes its own image, and moves %s to it.' "$tag" "$image@$1" "$2" "$tag"; }
not_main="which no run of worker-image.yaml on main attested as built from $built_sha (gh's words are above)"

echo "case 1: no tag"
keep "" "err:ERROR: $tag: not found" ""
check "buildx's not-found line for the tag: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and it says the run builds" "$(has_line "$out" "The registry holds no $tag: this run builds, probes and pushes it.")"
check "  and it reads nothing else" "$(is "$calls" "$digest_read")"
keep "" $'err:buildx diagnostic\n'"ERROR: $tag: not found" ""
check "the exact not-found line after a diagnostic: exit 0 and no digest written" "$(is "$rc|$written" "0|")"

echo "case 2: a tag whose image no run on main attested for the commit"
keep "" "out:$dispatched" ""
check "no attestation at all: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and it says the run moves the tag, and why" \
  "$(has_line "$out" "$(moves "$dispatched" "which has no provenance attestation in $repo")")"
check "  and it verifies nothing" "$(is "$calls" "$(reads "$dispatched")")"
keep "" "out:$dispatched" "$branch_attested"
check "attested only by a branch's dispatch: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and gh's words printed, then that the run moves the tag" \
  "$(is "$(has_line "$out" 'Error: verifying with issuer "sigstore.dev"')|$(has_line "$out" "$(moves "$dispatched" "$not_main")")" "true|true")"
keep "" "out:$dispatched" "user|$signer@refs/heads/main|refs/heads/infra-1464|$built_sha|github-hosted"
check "attested by a run of another branch that called worker-image.yaml@main: the tag moves" \
  "$(is "$rc|$written|$(has_line "$out" 'Error: expected SourceRepositoryRef to be refs/heads/main, got refs/heads/infra-1464')" "0||true")"
keep "" "out:$dispatched" "$(attested "$built_sha" refs/heads/main self-hosted)"
check "attested on main from a self-hosted runner: the tag moves" "$(is "$rc|$written" "0|")"
keep "" "out:$dispatched" "$(attested "$built_sha" refs/heads/main github-hosted github)"
check "holding only attestations no user made: the tag moves" \
  "$(is "$rc|$written|$(has_line "$out" 'Error: no attestations found')" "0||true")"

echo "case 3: an image main attested for another commit"
keep "" "out:$released" "$(attested "$other_sha")"
check "refused on --source-digest: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and gh's words name both commits" \
  "$(has_line "$out" "Error: expected SourceRepositoryDigest to be $built_sha, got $other_sha")"
check "  and it says the run moves the tag" "$(has_line "$out" "$(moves "$released" "$not_main")")"

echo "case 4: run 48644803840's case, the image main attested for the commit"
keep "" "out:$released" "$main_attested"
check "the released image under the tag: exit 0 and its digest written" "$(is "$rc|$written" "0|digest=$released")"
check "  and it names the tag and the digest it keeps" \
  "$(has_line "$out" "::notice title=Worker image tag kept::$tag already names $image@$released, which a run of worker-image.yaml on main attested as built from $built_sha: this run keeps that image, and builds and pushes nothing")"
check "  and it verifies with exactly the consumers' flags, BUILT_SHA as --source-digest, reading no labels" \
  "$(is "$calls" "$(reads "$released" verify)")"
keep "" "out:$released" "$main_attested"$'\n'"$branch_attested"
check "main's attestation beside a later branch's: kept" "$(is "$rc|$written" "0|digest=$released")"

echo "case 5: a release build"
keep 27.0.0 "out:$released" "$main_attested" "out:$(labels "$built_sha" 27.0.0)"
check "the release's own version label: exit 0 and its digest written" "$(is "$rc|$written" "0|digest=$released")"
check "  and it names that label" \
  "$(contains "$out" "^::notice title=Worker image tag kept::.*attested as built from $built_sha, with this release's version label 27.0.0: ")"
check "  and it reads the labels by the digest, after the verify" \
  "$(is "$calls" "$(reads "$released" verify)"$'\n'"$(labels_read "$released")")"
keep 27.0.0 "out:$dispatched" "$main_attested" "out:$(labels "$built_sha" sha-b7563a8277b6)"
check "a main dispatch's image, attested and labelled sha-<short>: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and it says the run moves the tag" \
  "$(has_line "$out" "$(moves "$dispatched" "whose version label is sha-b7563a8277b6, not this release's 27.0.0")")"
keep 27.0.0 "out:$dispatched" "$main_attested" 'out:{"org.opencontainers.image.version":"27.0.0\n::stop-commands::x\r::add-mask::y"}'
check "a version label holding a newline and a CR: exit 0 and no digest written" "$(is "$rc|$written" "0|")"
check "  and no line it prints starts with '::'" "$(is "$(contains "$out" '^::')" false)"
check "  and it prints the label escaped, on its one line" \
  "$(has_line "$out" "$(moves "$dispatched" "whose version label is \$'27.0.0\\n::stop-commands::x\\r::add-mask::y', not this release's 27.0.0")")"
keep 27.0.0 "out:$released" "" "out:$(labels "$built_sha" 27.0.0)"
check "an image of the release's version no attest job attested: the tag moves, and no labels read" \
  "$(is "$rc|$written|$calls" "0||$(reads "$released")")"

echo "case 6: a failed attestations read, or a verify that fails for another reason"
failed() {
  check "$1: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  and gh's words printed" "$(has_line "$out" "$2")"
  check "  and never read as a reason to build" "$(is "$(contains "$out" 'this run builds')" false)"
}
for list_fault in "503 Service Unavailable" "403 Forbidden"; do
  keep "" "out:$released" "$main_attested"
  failed "the attestations read answered $list_fault" "gh: ${list_fault#* } (HTTP ${list_fault%% *})"
  check "  and no verify" "$(is "$calls" "$(reads "$released")")"
done
list_fault=net
keep "" "out:$released" "$main_attested"
failed "no answer to the attestations read" \
  "Get \"https://api.github.com/repos/$repo/attestations/$released?per_page=1&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1\": dial tcp: lookup api.github.com: i/o timeout"
list_fault=""
for verify_fault in \
  "HTTP 503: Service Unavailable (https://api.github.com/repos/$repo/attestations/$released?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)" \
  "HTTP 404: Not Found (https://api.github.com/repos/$repo/attestations/$released?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1)" \
  "failed to choose verifier based on provided bundle issuer: public good verifier is not available (initialization may have failed)" \
  "error creating Sigstore verifier: no valid Sigstore verifiers could be initialized" \
  "failed to fetch bundle with URL: request to fetch bundle from URL failed: EOF"; do
  keep "" "out:$released" "$main_attested"
  failed "a verify that fails with '${verify_fault%%:*}…'" "Error: $verify_fault"
done
verify_fault=""

echo "case 7: any other refusal of the tag read fails, and is never read as no tag"
refused() {
  check "$1: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  and buildx's words printed" "$(has_line "$out" "$2")"
  check "  and never read as no tag" "$(is "$(contains "$out" 'holds no')" false)"
}
answer="ERROR: unexpected status from HEAD request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/sha-b7563a8277b6: 503 Service Unavailable"
keep "" "err:$answer" ""
refused "a 503" "$answer"
answer="ERROR: failed to authorize: failed to fetch anonymous token: unexpected status from GET request to https://ghcr.io/token?scope=repository%3Acybermonklabs%2Flegion-worker%3Apull&service=ghcr.io: 404 Not Found"
keep "" "err:$answer" ""
refused "a token endpoint's 404" "$answer"
answer="ERROR: $image:sha-000000000000: not found"
keep "" "err:$answer" ""
refused "the not-found line of another tag" "$answer"
answer="ERROR: $tag: not found"$'\n'"ERROR: a later request failed"
keep "" "err:$answer" ""
refused "the exact not-found line followed by another error" "$answer"

echo "case 8: a digest that is not sha256:<64 hex>"
for answer in "sha256:$(tr a-f A-F <<<"${released#sha256:}")" "${released%?}" "$released " ""; do
  keep "" "out:$answer" "$main_attested"
  check "'$answer': exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  and nothing else read" "$(is "$calls" "$digest_read")"
done

echo "case 9: a release build's refused labels read, and labels that are no JSON object"
answer="ERROR: unexpected status from GET request to https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$released: 503 Service Unavailable"
keep 27.0.0 "out:$released" "$main_attested" "err:$answer"
check "a refused labels read: exit 1 and no digest written" "$(is "$rc|$written" "1|")"
check "  and buildx's words printed" "$(has_line "$out" "$answer")"
for answer in "not json" '["org.opencontainers.image.version"]'; do
  keep 27.0.0 "out:$released" "$main_attested" "out:$answer"
  check "labels '$answer': exit 1 and no digest written" "$(is "$rc|$written" "1|")"
  check "  in one line" "$(is "$(wc -l <<<"$out")" 1)"
done

echo "case 10: an empty input"
: > "$work/output"
: > "$work/calls"
set +e
out=$(PATH="$work/bin:$PATH" IMAGE="$image" TAG="" BUILT_SHA="$built_sha" GITHUB_REPOSITORY="$repo" \
  GITHUB_SERVER_URL=https://github.com GITHUB_OUTPUT="$work/output" STAND_IN_CALLS="$work/calls" \
  "$keep_script" 2>&1)
rc=$?
set -e
check "an empty TAG: exit 1 naming it" "$(is "$rc|$out" "1|::error::worker-image-keep-tag.sh needs TAG, which is empty")"
check "  and no read" "$(is "$(<"$work/calls")" "")"

summary "worker-image-keep-tag.sh: the tag read and the attestation check before the worker image's build"
