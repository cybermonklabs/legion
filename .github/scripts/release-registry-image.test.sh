#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

retry_corpus() (
  # shellcheck source=/dev/null
  source <(sed -n '/^registry_retry_lines() {$/,/^}$/p' "$root/release-publish-index.sh")
  local_templates=(
    '+|buildx|publish sha256:0001 to @REF@: failed commit on ref "index-sha256:0001": failed to do request: Put "@URL@": read tcp 192.0.2.1:33100->192.0.2.2:443: read: connection reset by peer'
    '+|buildx|copy sha256:0001 from @REF@ to @REF@: failed commit on ref "config-sha256:0001": failed to do request: Put "@URL@": EOF'
    '+|skopeo|copying image 1/2 from manifest list: writing blob: Put "@URL@": EOF'
    '+|skopeo|copying image 1/2 from manifest list: checking whether a blob exists in @REF@: Get "@URL@": dial tcp 192.0.2.2:443: i/o timeout'
    '+|skopeo|copying image 1/2 from manifest list: checking whether a blob exists in @REF@: Get "@URL@": net/http: TLS handshake timeout'
    '+|skopeo|copying image 1/2 from manifest list: checking whether a blob exists in @REF@: Get "@URL@": dial tcp 192.0.2.2:443: connect: connection refused'
    '+|buildx|httpReadSeeker: failed open: failed to do request: Get "@URL@": unexpected EOF'
    '+|buildx|httpReadSeeker: failed open: failed to do request: Get "@URL@": context deadline exceeded (Client.Timeout exceeded while awaiting headers)'
    '+|skopeo|copying image 1/2 from manifest list: accessing @REF@: Get "@URL@": dial tcp 192.0.2.2:443: i/o timeout (Client.Timeout exceeded while awaiting headers)'
    '+|buildx|httpReadSeeker: failed open: failed to do request: Get "@URL@": context deadline exceeded (Client.Timeout or context cancellation while reading body)'
    '+|buildx|failed commit on ref "index-sha256:0001": unexpected status from PUT request to @URL@: 500 Internal Server Error'
    '+|buildx|failed commit on ref "index-sha256:0001": unexpected status from PUT request to @URL@: 429 Too Many Requests'
    '+|skopeo|copying image 1/2 from manifest list: writing blob: uploading layer to @REF@: received unexpected HTTP status: 429 Too Many Requests'
    '+|skopeo|copying image 1/2 from manifest list: writing manifest to @REF@: received unexpected HTTP status: 503 Service Unavailable'
    '+|skopeo-index|Put "@URL@": read tcp 192.0.2.1:33100->192.0.2.2:443: read: connection reset by peer'
    '+|skopeo-index|Put "@URL@": EOF'
    '+|skopeo-index|uploading manifest to @REF@: received unexpected HTTP status: 503 Service Unavailable'
    '-|skopeo-index|uploading manifest to @REF@: received unexpected HTTP status: 403 Forbidden: Get "@URL@": EOF'
    '-|skopeo-index|uploading manifest to @REF@: unknown: connection reset by peer'
    '+|skopeo-index|uploading manifest to @REF@: StatusCode: 429, "rate limited"'
    '-|skopeo-index|annotation from @REF@: Get "@URL@": EOF while reading metadata'
    '-|buildx|publish sha256:0001 to @REF@: failed commit on ref "index-sha256:0001": unexpected status from PUT request to @URL@: 404 Not Found: Get "@URL@": EOF'
    '-|buildx|publish sha256:0001 to @REF@: failed commit on ref "index-sha256:0001": unexpected status from PUT request to @URL@: 418'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: invalid status code from registry 401 (Unauthorized): Get "@URL@": EOF'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: error parsing HTTP 422 response body: unexpected EOF'
    '+|skopeo|copying image 1/2 from manifest list: accessing @REF@: toomanyrequests: rate limit exceeded'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: unknown: Get "@URL@": EOF'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: Get "@URL@": tls: failed to verify certificate: x509: certificate signed by unknown authority'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: reading annotation @PAST@'
    '-|buildx|httpReadSeeker: failed open: reading annotation @PAST@'
    '+|buildx|httpReadSeeker: failed open: context was denied earlier: Get "@URL@": EOF'
    '+|skopeo|copying image 1/2 from manifest list: accessing @REF@: failed to do request: @PAST@ Get "@URL@": EOF'
    '-|buildx|copying layer: @REF@'
    '-|skopeo|copying image 1/2 from manifest list: accessing @REF@: Get "@URL@": connection reset by peer while decoding metadata'
    '-|buildx|fetch metadata for @REF@: response body contains 503 Service Unavailable'
  )
  codes=(DENIED UNAUTHORIZED MANIFEST_UNKNOWN NAME_UNKNOWN BLOB_UNKNOWN NAME_INVALID TAG_INVALID MANIFEST_INVALID UNSUPPORTED
         BLOB_UPLOAD_UNKNOWN BLOB_UPLOAD_INVALID DIGEST_INVALID MANIFEST_BLOB_UNKNOWN SIZE_INVALID)
  for code in "${codes[@]}"; do
    readable=${code,,}
    readable=${readable//_/ }
    local_templates+=("-|buildx|failed to copy @REF@: $code: Get \"@URL@\": EOF")
    local_templates+=("-|skopeo|copying image 1/2 from manifest list: accessing @REF@: $readable: Get \"@URL@\": EOF")
  done
  names=(ordinary "${codes[@]}" connection-reset-by-peer i-o-timeout tls-handshake-timeout connection-refused
         unexpected-eof eof use-of-closed-network-connection context-deadline-exceeded client.timeout-exceeded
         temporary-failure-in-name-resolution server-misbehaving toomanyrequests x509 429 503)
  for template in "${local_templates[@]}"; do
    IFS='|' read -r decision client body <<< "$template"
    for name in "${names[@]}"; do
      for ref in "proof/${name,,}:latest" "proof/ordinary:$name"; do
        ref="registry.example:5000/$ref"
        url="https://registry.example:5000/v2/${ref#*/}"
        line=${body//@REF@/$ref}
        line=${line//@URL@/$url}
        for past in '' '"DENIED: earlier connection refused"' '"Get \"https://example.invalid/v2/\": EOF"'; do
          if [[ $body == *@PAST@* ]]; then
            error=${line//@PAST@/${past:-\"\"}}
          else
            error="${past:+earlier error $past: }$line"
          fi
          if [[ $client == skopeo-index ]]; then
            error="Uploading manifest list failed, attempted the following formats: application/vnd.oci.image.index.v1+json($error)"
          fi
          if [[ $client == skopeo* ]]; then
            error=${error//\\/\\\\}
            error=${error//\"/\\\"}
            error="time=\"2026-12-28T12:39:00Z\" level=fatal msg=\"$error\""
          else
            error="ERROR: $error"
          fi
          printf '%s\n' "$error" >> "$work/corpus"
          printf '%s\t%s\n' "$decision" "$error" >> "$work/want"
        done
      done
    done
  done
  registry_retry_lines "$work/corpus" > "$work/retries"
  awk '
    FILENAME == ARGV[1] { retry[$0] = 1; next }
    {
      want = substr($0, 1, 1) == "+"
      line = substr($0, 3)
      if ((line in retry) != want && ++disagreements <= 6)
        printf "expected %s: %s\n", (want ? "retry" : "stop"), line
      cases++
    }
    END {
      printf "registry retry corpus: %d cases, %d disagreements\n", cases, disagreements
      exit (cases == 0 || disagreements != 0)
    }
  ' "$work/retries" "$work/want"
)
if [ "${1:-}" = --retry-corpus ]; then
  retry_corpus
  exit
fi

cat > "$work/docker" <<'SH'
#!/usr/bin/env bash
[ "$*" = "buildx imagetools inspect --format {{.Manifest.Digest}} $REF" ] || exit 2
case "$STATE" in
  signed|unsigned) echo "$DIGEST" ;;
  missing) printf 'ERROR: %s: not found' "$REF" >&2; exit 1 ;;
  other) printf '%s' "$DIAGNOSTIC" >&2; exit 9 ;;
esac
SH
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
[ "$*" = "attestation verify oci://${REF%:*}@$DIGEST --repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $GITHUB_SHA --deny-self-hosted-runners" ] || exit 2
[ "$STATE" = signed ] || exit 1
printf called > "$VERIFIED"
SH
chmod +x "$work/"{gh,docker}
run() {
  local ref=ghcr.io/example/worker:1.2.3
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA=8888888888888888888888888888888888888888 REF="$ref" \
    DIGEST=sha256:4444444444444444444444444444444444444444444444444444444444444444 \
    STATE="$1" VERIFIED="$work/verified" "$root/release-registry-image.sh" "$ref" worker-image.yaml "${@:2}"
}
status=0
run missing > "$work/output" 2>"$work/error" || status=$?
if [ "$status" != 0 ] || [ -s "$work/output" ] || [ -s "$work/error" ]; then
  printf 'FAIL: missing image without a final newline must exit 0 with no output (exit %s)\n' "$status" >&2
  exit 1
fi
[ ! -e "$work/verified" ]
echo 'PASS: missing image without a final newline exits 0 and emits no output'
message=$'  ::notice::registry response\nERROR: failed to fetch anonymous token: 404 Not Found ##[notice]fixture'
previous_token=
for ending in '' $'\n'; do
  status=0
  DIAGNOSTIC="$message$ending" run other > "$work/output" 2>"$work/error" || status=$?
  [ "$status" = 1 ] && [ ! -s "$work/output" ] && [ ! -e "$work/verified" ] || exit 1
  IFS= read -r pause < "$work/error"
  token=${pause#::stop-commands::}
  if [[ "$token" = "$pause" || ! "$token" =~ ^[0-9a-f-]{16,}$ || "$token" = "$previous_token" ]]; then
    echo 'FAIL: registry inspection diagnostics did not start with a fresh command pause' >&2
    exit 1
  fi
  printf '%s\n%s\n::%s::\n' "$pause" "$message$ending" "$token" | cmp -s - "$work/error" || {
    echo 'FAIL: registry inspection diagnostic bytes or stderr resume line changed' >&2
    exit 1
  }
  previous_token=$token
done
echo 'PASS: registry inspection failures keep stderr as data and exit 1'
if run unsigned > "$work/output"; then exit 1; fi
[ ! -s "$work/output" ]
actual=sha256:4444444444444444444444444444444444444444444444444444444444444444
wrong=sha256:5555555555555555555555555555555555555555555555555555555555555555
if run unsigned "$actual"; then exit 1; fi
result=$(run unsigned "$actual" --allow-unsigned)
grep -qx 'signed=false' <<< "$result"
grep -qx 'digest=sha256:4444444444444444444444444444444444444444444444444444444444444444' <<< "$result"
if run signed "$wrong" 2>"$work/error"; then exit 1; fi
grep -Fx "ghcr.io/example/worker:1.2.3 holds digest $actual; expected $wrong." "$work/error"
result=$(run signed)
grep -qx 'signed=true' <<< "$result"
grep -qx 'digest=sha256:4444444444444444444444444444444444444444444444444444444444444444' <<< "$result"
[ -e "$work/verified" ]
echo 'PASS: a retagged or unreadable image is not reused'

image=ghcr.io/example/envoy
sha=8888888888888888888888888888888888888888
a="sha256:$(printf '%064d' 1)"
b="sha256:$(printf '%064d' 2)"
mkdir -p "$work/layout"
printf '{"manifests":[{"digest":"%s"}]}\n' "$a" > "$work/layout/index.json"
tar cf "$work/a.oci.tar" -C "$work/layout" index.json
printf '{"manifests":[{"digest":"%s"}]}\n' "$b" > "$work/layout/index.json"
tar cf "$work/b.oci.tar" -C "$work/layout" index.json
manifest='{"schemaVersion":2,"test":"fixed Buildx index bytes"}'
expected=$(printf '%s' "$manifest" | sha256sum)
expected="sha256:${expected%% *}"
cat > "$work/docker" <<'SH'
#!/usr/bin/env bash
case "$1 $2 $3" in
  'buildx imagetools inspect')
    case ${!#} in
      "$REF")
        if [ "$STATE" = missing ]; then
          printf 'ERROR: %s: not found\n' "$REF" >&2
          exit 1
        fi ;;
      "$IMAGE@$DIGEST")
        [ -s "$CALLS" ] || exit 2
        if [ "${FLAKY:-}" = inspect-reset ]; then
          printf 'inspect\n' >> "$CALLS.inspects"
          if [ "$(<"$CALLS.inspects")" = inspect ]; then
            printf 'ERROR: %s: not found\n' "$IMAGE@$DIGEST" >&2
            exit 1
          fi
        fi ;;
      *) exit 2 ;;
    esac
    printf '%s\n' "$DIGEST" ;;
  'buildx imagetools create')
    [[ "$*" == *"$IMAGE@$A $IMAGE@$B" ]] || exit 2
    if [ -n "${FLAKY:-}" ]; then
      step=${4#--}
      tries=0
      [ -s "$CALLS.tries-$step" ] && tries=$(<"$CALLS.tries-$step")
      tries=$((tries + 1))
      printf '%s\n' "$tries" > "$CALLS.tries-$step"
      if [ "$tries" -eq 1 ]; then
        case "$FLAKY $step" in
          'dry-run-reset dry-run') printf 'ERROR: %s: not found\n' "$IMAGE@$A" >&2; exit 1 ;;
          'create-reset tag') printf 'ERROR: %s: not found\n' "$IMAGE@$B" >&2; exit 1 ;;
          'dry-run-missing dry-run') printf 'ERROR: %s@sha256:%064d: not found\n' "$IMAGE" 3 >&2; exit 1 ;;
          'index-write-reset tag')
            printf 'ERROR: publish %s to %s: failed commit on ref "index-%s": failed to do request: Put "https://%s/v2/%s/manifests/%s": readfrom tcp 192.0.2.10:43548->192.0.2.20:443: write tcp 192.0.2.10:43548->192.0.2.20:443: use of closed network connection\n' "$DIGEST" "$IMAGE@$DIGEST" "$DIGEST" "${IMAGE%%/*}" "${IMAGE#*/}" "$DIGEST" >&2
            exit 1 ;;
          'index-write-busy tag')
            printf 'ERROR: unexpected status from PUT request to https://%s/v2/%s/manifests/%s: 503 Service Unavailable\nunknown: temporarily unavailable\n' "${IMAGE%%/*}" "${IMAGE#*/}" "$DIGEST" >&2
            exit 1 ;;
          'index-write-eof tag')
            printf 'ERROR: failed to copy: failed to do request: Put "https://%s/v2/%s/blobs/uploads/4c3d2e1f-6a7b-4c8d-9e0f-1a2b3c4d5e6f?digest=%s": EOF\n' "${IMAGE%%/*}" "${IMAGE#*/}" "$B" >&2
            exit 1 ;;
          'dry-run-eof-text dry-run')
            printf 'ERROR: %s: failed to decode manifest: EOF\n' "$IMAGE@$A" >&2
            printf 'ERROR: reading annotation "org.opencontainers.image.revision": EOF\n' >&2
            printf 'ERROR: EOF reached before the "manifests" field of %s\n' "$IMAGE@$B" >&2
            exit 1 ;;
        esac
      fi
    fi
    case $4 in
      --dry-run) printf '%s\n' "$MANIFEST" ;;
      --tag)
        [[ $5 == "$IMAGE@$DIGEST" ]] || exit 3
        printf 'index\n' >> "$CALLS" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
SH
cat > "$work/skopeo" <<'SH'
#!/usr/bin/env bash
[[ "$1 $2 $3" = 'copy --all --preserve-digests' ]] || exit 2
shift 3
format=auto
if [[ "$1 $2" = '--format oci' ]]; then
  format=oci
  shift 2
fi
[[ "$*" == "oci-archive:$ARCHIVE_A docker://$IMAGE@$A" ||
   "$*" == "oci-archive:$ARCHIVE_B docker://$IMAGE@$B" ]] || exit 2
printf 'call\n' >> "$CALLS.calls"
if [ -n "${FLAKY:-}" ]; then
  leg=a
  [[ "$*" == *"$ARCHIVE_B"* ]] && leg=b
  tries=0
  [ -s "$CALLS.tries-$leg" ] && tries=$(<"$CALLS.tries-$leg")
  tries=$((tries + 1))
  printf '%s\n' "$tries" > "$CALLS.tries-$leg"
  if [ "$FLAKY" = permanent ]; then
    printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: reading manifest sha256:0001 in ghcr.io/example/envoy: manifest unknown"' >&2
    exit 1
  fi
  if [ "$FLAKY" = unauthorized ]; then
    printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob at destination: pinging container registry ghcr.io: invalid status code from registry 401 (Unauthorized)"' >&2
    exit 1
  fi
  if [ "$FLAKY" = certificate ]; then
    printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: pinging container registry ghcr.io: Get \"https://ghcr.io/v2/\": tls: failed to verify certificate: x509: certificate signed by unknown authority"' >&2
    exit 1
  fi
  if [ "$FLAKY" = line ]; then
    printf '%s\n' "$STUB_LINE" >&2
    exit 1
  fi
  upload_error=
  case "$FLAKY" in
    source-index-reset) upload_error='Put \"https://ghcr.io/v2/example/envoy/manifests/sha256:0001\": read tcp 192.0.2.1:33100->192.0.2.2:443: read: connection reset by peer' ;;
    source-index-denied) upload_error='uploading manifest to ghcr.io/example/envoy: received unexpected HTTP status: 403 Forbidden: Get \"https://example.invalid/config\": EOF' ;;
    source-index-unknown) upload_error='uploading manifest to ghcr.io/example/envoy: unknown: connection reset by peer' ;;
  esac
  if [ "$tries" -eq 1 ] && [ -n "$upload_error" ]; then
    if [ "$format" = oci ]; then
      printf 'level=fatal msg="Uploading manifest list failed, attempted the following formats: application/vnd.oci.image.index.v1+json(%s)"\n' "$upload_error" >&2
    else
      printf '%s\n' 'level=fatal msg="Manifest list must be converted to type \"application/vnd.docker.distribution.manifest.list.v2+json\" to be written to destination, but we cannot modify it: \"Instructed to preserve digests\""' >&2
    fi
    exit 1
  fi
  if [ "$FLAKY" = busy ] && [ "$tries" -eq 1 ]; then
    if [ "$leg" = a ]; then
      printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: writing manifest: uploading manifest sha256:0001 to ghcr.io/example/envoy: received unexpected HTTP status: 503 Service Unavailable"' >&2
    else
      printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: checking whether a blob sha256:6fc2 exists in ghcr.io/example/envoy: received unexpected HTTP status: 429 Too Many Requests"' >&2
    fi
    exit 1
  fi
  if [ "$FLAKY" = once ] && [ "$tries" -eq 1 ]; then
    printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: pinging container registry ghcr.io: Get \"https://ghcr.io/v2/\": EOF"' >&2
    exit 1
  fi
  if [ "$FLAKY" = always ] || { [ "$FLAKY" = second ] && [ "$leg" = b ]; }; then
    printf '%s\n' 'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob at destination: pinging container registry ghcr.io: Get \"https://ghcr.io/v2/\": net/http: TLS handshake timeout"' >&2
    exit 1
  fi
fi
printf 'leg\n' >> "$CALLS.legs"
SH
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
[[ "$STATE" = signed ]]
SH
cat > "$work/sleep" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "$CALLS.sleeps"
SH
chmod +x "$work/"{docker,gh,skopeo,sleep}
publish_index() {
  local archive_b=${3:-"$work/b.oci.tar"}
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" REF="$image:$sha" DIGEST="$2" STATE="$1" \
    IMAGE="$image" A="$a" B="$b" MANIFEST="$manifest" CALLS="$work/index-writes" \
    ARCHIVE_A="$work/a.oci.tar" ARCHIVE_B="$archive_b" \
    FLAKY="${FLAKY:-}" STUB_LINE="${STUB_LINE:-}" RELEASE_REGISTRY_RETRY_DELAY="${DELAY-0}" \
    "$root/release-publish-index.sh" "$image" "$work/a.oci.tar" "$archive_b"
}
fresh() {
  : > "$work/index-writes"
  : > "$work/index-writes.legs"
  rm -f "$work/index-writes".{tries-a,tries-b,tries-dry-run,tries-tag,sleeps,inspects}
}
result=$(publish_index missing "$expected")
grep -qx 'signed=false' <<< "$result"
[ "$(<"$work/index-writes")" = index ]
[ "$(<"$work/index-writes.legs")" = $'leg\nleg' ]
fresh
if result=$(publish_index missing "$expected" "$work/missing-arm64.oci.tar" 2>"$work/missing-arm64.log"); then
  echo 'publisher accepted a missing ARM64 archive' >&2
  exit 1
fi
grep -Fq 'missing-arm64.oci.tar' "$work/missing-arm64.log"
if ! [[ -z "$result" && ! -s "$work/index-writes" && ! -s "$work/index-writes.legs" ]]; then
  echo 'publisher wrote output or registry artifacts before detecting the missing ARM64 archive' >&2
  exit 1
fi
echo 'PASS: a missing second platform archive stops before registry writes'
: > "$work/index-writes"
: > "$work/index-writes.legs"
if publish_index unsigned "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ] && [ ! -s "$work/index-writes.legs" ]
result=$(publish_index signed "$expected")
grep -qx 'signed=true' <<< "$result"
echo 'PASS: adding a new index writes only its digest; an unsigned commit tag is refused'
: > "$work/index-writes"
: > "$work/index-writes.legs"
result=$(FLAKY=once publish_index missing "$expected")
grep -qx 'signed=false' <<< "$result"
[ "$(<"$work/index-writes")" = index ]
[ "$(<"$work/index-writes.legs")" = $'leg\nleg' ]
[ "$(<"$work/index-writes.tries-a")" = 2 ]
[ "$(<"$work/index-writes.tries-b")" = 2 ]
: > "$work/index-writes"
: > "$work/index-writes.legs"
rm -f "$work/index-writes.tries-a" "$work/index-writes.tries-b"
if FLAKY=always publish_index missing "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ]
[ ! -s "$work/index-writes.legs" ]
[ "$(<"$work/index-writes.tries-a")" = 3 ]
[ ! -e "$work/index-writes.tries-b" ]
echo 'PASS: a transient registry error on a copy is retried; three failures stop the publish before the index'
rm -f "$work/index-writes.tries-a"
if FLAKY=permanent publish_index missing "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ]
[ ! -s "$work/index-writes.legs" ]
[ "$(<"$work/index-writes.tries-a")" = 1 ]
[ ! -e "$work/index-writes.tries-b" ]
rm -f "$work/index-writes.tries-a"
if FLAKY=unauthorized publish_index missing "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ]
[ ! -s "$work/index-writes.legs" ]
[ "$(<"$work/index-writes.tries-a")" = 1 ]
rm -f "$work/index-writes.tries-a"
if FLAKY=second publish_index missing "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ]
[ "$(<"$work/index-writes.legs")" = leg ]
[ "$(<"$work/index-writes.tries-a")" = 1 ]
[ "$(<"$work/index-writes.tries-b")" = 3 ]
: > "$work/index-writes.legs"
rm -f "$work/index-writes.tries-a" "$work/index-writes.tries-b"
: > "$work/index-writes.calls"
for delay in 08x 121; do
  if DELAY=$delay publish_index missing "$expected"; then exit 1; fi
done
[ ! -s "$work/index-writes.calls" ]
[ ! -s "$work/index-writes" ]
echo 'PASS: an error that is not a transient registry error (a missing manifest, a 401 on the registry ping) is not retried; three failures on the second leg stop the publish before the index; a delay that is not whole seconds up to 120 is refused before any copy'
fresh
if FLAKY=certificate publish_index missing "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ]
[ ! -s "$work/index-writes.legs" ]
[ "$(<"$work/index-writes.tries-a")" = 1 ]
echo 'PASS: a registry certificate that fails verification on the ping is not retried'
fresh
result=$(FLAKY=index-write-reset publish_index missing "$expected")
grep -qx "digest=$expected" <<< "$result"
[ "$(<"$work/index-writes.tries-tag")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a connection closed during the index write is retried'
fresh
result=$(FLAKY=dry-run-reset publish_index missing "$expected")
grep -qx "digest=$expected" <<< "$result"
[ "$(<"$work/index-writes.tries-dry-run")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a source this run copied that the dry run reads as not found is retried'
fresh
result=$(FLAKY=create-reset publish_index missing "$expected")
grep -qx "digest=$expected" <<< "$result"
[ "$(<"$work/index-writes.tries-tag")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a source this run copied that the index write reads as not found is retried'
fresh
result=$(FLAKY=inspect-reset publish_index missing "$expected")
[ "$result" = "$(printf 'digest=%s\nsigned=false\n' "$expected")" ]
[ "$(<"$work/index-writes.inspects")" = $'inspect\ninspect' ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: the final read retries a not found for the index this run wrote'
fresh
result=$(FLAKY=source-index-reset publish_index missing "$expected")
[ "$result" = "$(printf 'digest=%s\nsigned=false\n' "$expected")" ]
[ "$(<"$work/index-writes.tries-a")" = 2 ]
[ "$(<"$work/index-writes.tries-b")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a reset during a source index upload is retried'
for response in source-index-denied source-index-unknown; do
  fresh
  if FLAKY=$response publish_index missing "$expected" > "$work/output"; then exit 1; fi
  [ ! -s "$work/output" ]
  [ "$(<"$work/index-writes.tries-a")" = 1 ]
  [ ! -e "$work/index-writes.tries-b" ]
  [ ! -s "$work/index-writes" ]
done
echo 'PASS: a rejected source index upload stops on the first attempt, including an unknown registry error code'
fresh
if FLAKY=dry-run-missing publish_index missing "$expected"; then exit 1; fi
[ "$(<"$work/index-writes.tries-dry-run")" = 1 ]
[ ! -s "$work/index-writes" ]
echo 'PASS: a not found for a reference this run did not copy is not retried'
fresh
result=$(FLAKY=busy publish_index missing "$expected")
grep -qx "digest=$expected" <<< "$result"
[ "$(<"$work/index-writes.tries-a")" = 2 ]
[ "$(<"$work/index-writes.tries-b")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a 503 or a 429 from the registry is retried'
fresh
if DELAY='' FLAKY=always publish_index missing "$expected"; then exit 1; fi
[ "$(<"$work/index-writes.sleeps")" = $'15\n30' ]
fresh
DELAY=120 FLAKY=once publish_index missing "$expected" > /dev/null
[ "$(<"$work/index-writes.sleeps")" = $'120\n120' ]
echo 'PASS: an empty delay waits 15 s and then 30 s; a delay of 120 s is accepted'
fresh
result=$(FLAKY=index-write-eof publish_index missing "$expected")
grep -qx "digest=$expected" <<< "$result"
[ "$(<"$work/index-writes.tries-tag")" = 2 ]
[ "$(<"$work/index-writes")" = index ]
echo 'PASS: a registry request that ends on EOF during the index write is retried'
fresh
if FLAKY=dry-run-eof-text publish_index missing "$expected"; then exit 1; fi
[ "$(<"$work/index-writes.tries-dry-run")" = 1 ]
[ ! -s "$work/index-writes" ]
echo 'PASS: an EOF that does not end a request error is not retried'
fresh
proof_denial='time="2026-12-28T10:59:51Z" level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:b35ce9aa055c44216d8eb4e50dcc2c3438697d227a2665987ed603661525b68d at destination: pinging container registry 127.0.0.1:42415: denied: decoding annotation \"Get \"https://example.invalid/config\": EOF\" near manifests"'
if FLAKY=line STUB_LINE=$proof_denial publish_index missing "$expected"; then exit 1; fi
[ "$(<"$work/index-writes.tries-a")" = 1 ]
[ ! -s "$work/index-writes.legs" ]
[ ! -s "$work/index-writes" ]
echo 'PASS: a 403 denial that quotes a request-shaped EOF before more text is not retried'
for line in \
  'time="2026-12-28T10:58:48Z" level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:b35ce9aa055c44216d8eb4e50dcc2c3438697d227a2665987ed603661525b68d at destination: pinging container registry 127.0.0.1:42415: denied: decoding annotation \"Get \\\"https://example.invalid/config\\\": EOF\" near manifests"' \
  'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: pinging container registry ghcr.io: decoding annotation \"Get \"https://example.invalid/config\": EOF\" near manifests"' \
  'ERROR: decoding annotation "Get "https://example.invalid/config": EOF" near manifests' \
  'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: pinging container registry ghcr.io: denied: Get \"https://example.invalid/config\": EOF"' \
  'ERROR: unexpected status from HEAD request to https://ghcr.io/v2/example/envoy/manifests/sha256:0001: 403 Forbidden: Get "https://example.invalid/config": EOF' \
  'ERROR: MANIFEST_UNKNOWN: Get "https://example.invalid/config": EOF' \
  'ERROR: decoding annotation "Get "https://example.invalid/config\": EOF' \
  'level=fatal msg="copying image 1/2 from manifest list: trying to reuse blob sha256:6fc2 at destination: pinging container registry ghcr.io: decoding annotation \"Get \"https://example.invalid/config\\\": EOF"'; do
  fresh
  if FLAKY=line STUB_LINE=$line publish_index missing "$expected"; then exit 1; fi
  [ "$(<"$work/index-writes.tries-a")" = 1 ]
  [ ! -s "$work/index-writes" ]
done
echo 'PASS: a request-shaped EOF before more text, or in a line that carries a registry answer, is not retried'
fresh
response=$'ERROR: unexpected status from PUT request to https://ghcr.io/v2/example/envoy/manifests/sha256:0001: 404 Not Found\nunknown: connection reset by peer'
if FLAKY=line STUB_LINE=$response publish_index missing "$expected"; then exit 1; fi
[ "$(<"$work/index-writes.tries-a")" = 1 ]
[ ! -s "$work/index-writes" ]
echo 'PASS: an HTTP 404 stops the command when a second line of the response resembles a transport error'
fresh
result=$(FLAKY=index-write-busy publish_index missing "$expected")
[ "$result" = "$(printf 'digest=%s\nsigned=false\n' "$expected")" ]
[ "$(<"$work/index-writes.tries-tag")" = 2 ]
echo 'PASS: a Buildx HTTP 503 retries even when a second line says unknown'
retry_corpus

worker=ghcr.io/example/worker
published_body=$(printf "Release notes\n\n## Worker image\n\n\`%s@%s\`" "$worker" "$actual")
archives=(legion-darwin-amd64.tar.gz legion-darwin-arm64.tar.gz legion-linux-amd64.tar.gz legion-linux-arm64.tar.gz)
mkdir "$work/release-assets"
for name in "${archives[@]}"; do printf 'Archive fixture %s\n' "$name" > "$work/release-assets/$name"; done
release_fixture() (
  cd "$work/release-assets"
  sha256sum -- "$@" > SHA256SUMS
  local name sum id=100
  for name in SHA256SUMS "$@"; do
    sum=$(sha256sum < "$name")
    jq -cn --arg name "$name" --arg digest "sha256:${sum%% *}" --argjson id "$((id += 1))" \
      --argjson size "$(wc -c < "$name")" '{id:$id,name:$name,digest:$digest,size:$size,state:"uploaded"}'
  done | jq -cs --arg body "$published_body" '{
    id: 41, tag_name:"legion-v1.2.3", draft:false, prerelease:false, published_at:"2024-01-01T00:00:00Z", body:$body, assets:.
  }'
)
release_fixture "${archives[@]}" > "$work/published"
printf '%s\n' '{"legion":["linux/amd64","linux/arm64","darwin/amd64","darwin/arm64"]}' > "$work/platforms"
cat > "$work/docker" <<'SH'
#!/usr/bin/env bash
ref=${!#}
[ "$*" = "buildx imagetools inspect --format {{.Manifest.Digest}} $ref" ] || exit 2
case "$ref" in
  "$IMAGE:1.2.3") path="$WORK/alias" ;;
  "$IMAGE@$DIGEST") path="$WORK/source" ;;
  *) exit 2 ;;
esac
if [ -f "$path" ]; then
  cat "$path"
else
  printf 'ERROR: %s: not found\n' "$ref" >&2
  exit 1
fi
SH
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
case "$*" in
  'api repos/example/project/releases/tags/legion-v1.2.3')
    printf 'release\n' >> "$WORK/github-calls"
    if [ ! -f "$WORK/release" ]; then
      echo 'gh: Not Found (HTTP 404)' >&2
      exit 1
    fi
    cat "$WORK/release" ;;
  'api --method GET -H Accept: application/octet-stream repos/example/project/releases/assets/'*)
    asset=${!#}
    name=$(jq -er --argjson id "${asset##*/}" '.assets[] | select(.id == $id) | .name' "$WORK/release") || exit 1
    cat "$WORK/release-assets/$name" ;;
  "attestation verify oci://$IMAGE@$DIGEST --repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $TAG_COMMIT --deny-self-hosted-runners")
    printf 'attestation\n' >> "$WORK/github-calls"
    [ "$SOURCE_SIGNED" = true ] || exit 1
    if [[ ${TAG_RACE:-no} == yes ]]; then touch "$WORK/tag-race"; fi
    if [[ ${RELEASE_RACE:-no} == yes ]]; then
      jq '.draft = true' "$WORK/release" > "$WORK/draft"
      mv "$WORK/draft" "$WORK/release"
    fi
    case "${RACE_WITH:-}" in
      push) env -u RACE_WITH "$REGISTRY_SCRIPT" --complete-worker "$IMAGE" 1.2.3 "$DIGEST" ;;
      repair) env -u RACE_WITH "$REGISTRY_SCRIPT" --complete-worker --verify-existing "$IMAGE" 1.2.3 ;;
      conflict) printf '%s\n' "$CONFLICT_DIGEST" > "$WORK/alias" ;;
    esac ;;
  'attestation verify '*' --format json')
    name=${3##*/}
    [[ $name == legion-*.tar.gz && $SIGNED_ARCHIVES != false &&
       ${*:4} == "--repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $TAG_COMMIT --deny-self-hosted-runners --signer-digest $TAG_COMMIT --format json" ]] || exit 2
    cmp -s "$3" <(printf 'Archive fixture %s\n' "$name") || exit 1
    sum=$(sha256sum < "$3")
    jq -cn --arg name "${ARCHIVE_SUBJECT:-$name}" --arg sha "${sum%% *}" \
      '[{verificationResult:{statement:{subject:[{name:$name,digest:{sha256:$sha}}]}}}]'
    if [[ ${ASSET_RACE:-no} == yes ]]; then
      jq '.assets[0].id += 1000' "$WORK/release" > "$WORK/release.next"
      mv "$WORK/release.next" "$WORK/release"
    fi ;;
  'attestation verify '*)
    [[ -f $3 && ${*:4} == "--repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --cert-oidc-issuer https://token.actions.githubusercontent.com --source-ref refs/heads/main --source-digest $TAG_COMMIT --deny-self-hosted-runners --signer-digest $TAG_COMMIT" ]] || exit 2
    printf 'release binding\n' >> "$WORK/github-calls"
    [[ ${BINDING_SIGNED:-yes} == yes ]] || exit 1
    expected_object=$TAG_COMMIT
    if [[ $TAG_COMMIT != "$GITHUB_SHA" ]]; then expected_object=$(printf '%040d' 1); fi
    jq -e --arg image "$IMAGE" --arg digest "${BINDING_DIGEST:-$DIGEST}" \
      --arg source "${BINDING_SOURCE:-$TAG_COMMIT}" --arg ref "${BINDING_REF:-refs/tags/legion-v1.2.3}" \
      --arg object "$expected_object" \
      '. == {kind:"legion-worker-release/v1",ref:$ref,tag_object:$object,source:$source,image:$image,digest:$digest}' "$3" >/dev/null ;;
  *) exit 2 ;;
esac
SH
cat > "$work/git" <<'SH'
#!/usr/bin/env bash
if [[ $* == "merge-base --is-ancestor $TAG_COMMIT $GITHUB_SHA" ]]; then
  test "${ANCESTOR:-yes}" = yes
  exit
fi
if [[ "$*" == "--no-replace-objects cat-file -e $TAG_COMMIT^{commit}" ]]; then
  exit 0
fi
if [[ "$*" == "--no-replace-objects cat-file blob $TAG_COMMIT:.github/go-release-targets.json" ]]; then
  cat "$WORK/platforms"
  exit
fi
if [[ $* == "--no-replace-objects ls-tree $TAG_COMMIT -- .github/workflows/worker-image.yaml" ]]; then
  printf '100644 blob %040d\t.github/workflows/worker-image.yaml\n' 1
  exit
fi
if [[ $* == "--no-replace-objects cat-file blob $TAG_COMMIT:.github/workflows/worker-image.yaml" ]]; then
  if [[ ${LEGACY_SOURCE:-no} == yes ]]; then
    echo '      - id: worker_version'
  else
    echo '      - id: worker_release_attest'
  fi
  exit
fi
[[ "$*" == 'ls-remote origin refs/tags/legion-v1.2.3 refs/tags/legion-v1.2.3^{}' ]] || exit 2
printf 'tag\n' >> "$WORK/github-calls"
[ "$TAG_COMMIT" != missing ] || exit 0
if [[ -f $WORK/tag-race ]]; then
  printf '%040d\trefs/tags/legion-v1.2.3\n' 2
  exit
fi
if [ "$TAG_COMMIT" != "$GITHUB_SHA" ]; then
  printf '%040d\trefs/tags/legion-v1.2.3\n' "${TAG_OBJECT_NUMBER:-1}"
  printf '%s\trefs/tags/legion-v1.2.3^{}\n' "$TAG_COMMIT"
else
  printf '%s\t%s\n' "$TAG_COMMIT" "${TAG_REF:-refs/tags/legion-v1.2.3}"
fi
SH
cat > "$work/skopeo" <<'SH'
#!/usr/bin/env bash
[ "$*" = "copy --all --preserve-digests docker://$IMAGE@$DIGEST docker://$IMAGE:1.2.3" ] || exit 2
printf 'copy\n' >> "$WORK/copies"
printf '%s\n' "$DIGEST" > "$WORK/alias"
SH
chmod +x "$work/git"
run_complete() {
  local -a options=()
  if [[ ${1:-} == --verify-existing ]]; then options+=("$1"); shift; fi
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" WORK="$work" IMAGE="$worker" DIGEST="$actual" \
    TAG_COMMIT="${TAG_COMMIT:-$sha}" SOURCE_SIGNED="${SOURCE_SIGNED:-true}" \
    SIGNED_ARCHIVES="${SIGNED_ARCHIVES:-true}" \
    REGISTRY_SCRIPT="$root/release-registry-image.sh" CONFLICT_DIGEST="$wrong" \
    "$root/release-registry-image.sh" "${REGISTRY_MODE:---complete-worker}" "${options[@]}" "$worker" 1.2.3 "$@"
}
require_complete_failure() {
  if run_complete "$@"; then
    echo 'FAIL: worker completion accepted an invalid release or image' >&2
    exit 1
  fi
}

cp "$work/published" "$work/release"
run_cache() {
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" WORK="$work" IMAGE="$worker" DIGEST="${CACHE_DIGEST:-$actual}" \
    TAG_COMMIT=9999999999999999999999999999999999999999 SOURCE_SIGNED="${SOURCE_SIGNED:-true}" \
    ANCESTOR="${ANCESTOR:-yes}" "$root/release-registry-image.sh" --worker-cache "$worker" 1.2.3
}
printf '%s\n' "$actual" > "$work/alias"
test "$(run_cache)" = "type=registry,ref=$worker@$actual"
grep -Fxq attestation "$work/github-calls"
test -z "$(SOURCE_SIGNED=false run_cache)"
test -z "$(ANCESTOR=no run_cache)"
printf '%s\n' "$wrong" > "$work/alias"
test -z "$(run_cache)"
printf '%s\n' "$actual" > "$work/alias"
jq --arg wrong "$wrong" '.body |= sub("sha256:[0-9a-f]+";$wrong)' "$work/published" > "$work/release"
test -z "$(run_cache)"
rm "$work/alias" "$work/release"
test -z "$(run_cache)"
test ! -s "$work/copies"
echo 'PASS: only the attested public release digest supplies cache, and failed reads remain cold'

validation_failed=0
jq --arg wrong "$wrong" '.body |= sub("sha256:[0-9a-f]+";$wrong)' "$work/published" > "$work/release"
printf '%s\n' "$wrong" > "$work/alias"
cache=$(CACHE_DIGEST="$wrong" BINDING_DIGEST="$actual" run_cache)
printf 'Same-source digest without exact release binding: %s\n' "${cache:-cold}"
[[ -z $cache ]] || validation_failed=1
cp "$work/published" "$work/release"
printf '%s\n' "$actual" > "$work/alias"
[[ -z $(BINDING_SIGNED=no run_cache) ]] || validation_failed=1
[[ $(LEGACY_SOURCE=yes BINDING_SIGNED=no run_cache) == "type=registry,ref=$worker@$actual" ]] || validation_failed=1
rm "$work/alias"
jq '.body = "Release notes without a worker record"' "$work/published" > "$work/release"
probe=$(REGISTRY_MODE=--worker-missing run_complete)
printf 'Probe without a worker record: %s\n' "$probe"
[[ $probe == missing=false ]] || validation_failed=1
test "$validation_failed" = 0
rm "$work/release"

printf '## Changelog\n\n  ## Worker image\n\n`%s@%s`\n\n# WORKER IMAGE #\n' "$worker" "$wrong" > "$work/notes"
"$root/release-registry-image.sh" --worker-notes "$worker" "$actual" "$work/notes" > "$work/prepared"
grep -Fq "$wrong" "$work/prepared"
jq --rawfile body "$work/prepared" '.body = $body' "$work/published" > "$work/release"
if "$root/release-registry-image.sh" --worker-notes "$worker" 'sha256:short' "$work/notes" > "$work/rejected"; then exit 1; fi
test ! -s "$work/rejected"
printf '%s\n' "$actual" > "$work/source"
run_complete "$actual"
[ "$(<"$work/alias")" = "$actual" ]
run_complete "$actual"
[ "$(<"$work/copies")" = copy ]
printf '%s\n' "$wrong" > "$work/alias"
: > "$work/github-calls"
require_complete_failure "$actual"
[ "$(<"$work/alias")" = "$wrong" ]
[ ! -s "$work/github-calls" ]
printf '%s\n' "$actual" > "$work/alias"
[ "$(<"$work/copies")" = copy ]
echo 'PASS: publishing a version alias preserves the digest and is idempotent'
echo 'PASS: changelog headings and a decoy digest cannot replace the validated worker record'

rm "$work/release"
run_complete
[ ! -s "$work/github-calls" ]
[ "$(<"$work/copies")" = copy ]
rm "$work/alias"
require_complete_failure
[ ! -e "$work/alias" ]
for filter in '.draft = true' '.prerelease = true' '.published_at = null' '.tag_name = "legion-v1.2.4"' \
    '.assets |= map(select(.name != "legion-linux-arm64.tar.gz"))' '.assets[0].state = "starter"'; do
  jq "$filter" "$work/published" > "$work/release"
  require_complete_failure "$actual"
  [ ! -e "$work/alias" ]
done

for body in '## Worker image' "## Worker image"$'\n'"\`$worker@$actual\`" \
    "## Worker image"$'\n\n'"$worker@$actual" \
    "## Worker image"$'\n\n'"\`ghcr.io/example/other@$actual\`" \
    "$published_body"$'\n'"\`$worker@$wrong\`" \
    "$published_body"$'\n\n'"$published_body"; do
  jq --arg body "$body" '.body = $body' "$work/published" > "$work/release"
  require_complete_failure
  [ ! -e "$work/alias" ]
done
jq '.body = "Legacy release notes"' "$work/published" > "$work/release"
run_complete
[ ! -e "$work/alias" ]
require_complete_failure "$actual"
echo 'PASS: a missing, unpublished, incomplete, or malformed release cannot create an alias'

cp "$work/published" "$work/release"
require_complete_failure "$wrong"
TAG_COMMIT=9999999999999999999999999999999999999999 require_complete_failure "$actual"
TAG_COMMIT=missing require_complete_failure
TAG_REF=refs/heads/refs/tags/legion-v1.2.3 require_complete_failure
mv "$work/source" "$work/source-held"
require_complete_failure
printf '%s\n' "$wrong" > "$work/source"
require_complete_failure
mv "$work/source-held" "$work/source"
SOURCE_SIGNED=false require_complete_failure
[ ! -e "$work/alias" ]
[ "$(<"$work/copies")" = copy ]

: > "$work/github-calls"
TAG_COMMIT=9999999999999999999999999999999999999999 run_complete
[ "$(<"$work/alias")" = "$actual" ]
[ "$(<"$work/copies")" = $'copy\ncopy' ]
[[ $(<"$work/github-calls") == $'release\ntag\nrelease binding\nattestation\nrelease\ntag' ]]
echo 'PASS: recovery copies the immutable digest verified against the released commit'

rm "$work/alias"
release_fixture legion-darwin-amd64.tar.gz legion-linux-amd64.tar.gz legion-linux-arm64.tar.gz > "$work/release"
printf '%s\n' '{"legion":["linux/amd64","linux/arm64","darwin/amd64"]}' > "$work/platforms"
TAG_COMMIT=9999999999999999999999999999999999999999 run_complete
[ "$(<"$work/alias")" = "$actual" ]
[ "$(<"$work/copies")" = $'copy\ncopy\ncopy' ]
rm "$work/alias"
printf '%s\n' '{"legion":["linux/amd64","linux/ppc64le"]}' > "$work/platforms"
TAG_COMMIT=9999999999999999999999999999999999999999 require_complete_failure
[ ! -e "$work/alias" ]
[ "$(<"$work/copies")" = $'copy\ncopy\ncopy' ]
echo 'PASS: recovery checks each archive required by the released commit'

for manifest in '{"legion":[]}' '{"legion":["linux/amd64\n"]}' '{"legion":["linux/amd64"]} {"legion":["linux/arm64"]}'; do
  printf '%s\n' "$manifest" > "$work/platforms"
  TAG_COMMIT=9999999999999999999999999999999999999999 require_complete_failure
  [ ! -e "$work/alias" ]
  [ "$(<"$work/copies")" = $'copy\ncopy\ncopy' ]
done
echo 'PASS: recovery refuses a malformed released platform list'

printf '{"legion":["linux/am\0d64"]}\n' > "$work/platforms"
TAG_COMMIT=9999999999999999999999999999999999999999 require_complete_failure
[ ! -e "$work/alias" ]
[ "$(<"$work/copies")" = $'copy\ncopy\ncopy' ]
rm "$work/platforms"
TAG_COMMIT=9999999999999999999999999999999999999999 require_complete_failure
[ ! -e "$work/alias" ]
[ "$(<"$work/copies")" = $'copy\ncopy\ncopy' ]
echo 'PASS: recovery refuses an unreadable or invalid raw platform manifest'

release_fixture legion-linux-amd64.tar.gz > "$work/release"
printf '%s\n' '{"legion":["linux/amd64"]}' > "$work/platforms"
printf '%s\n' "$wrong" > "$work/successor-alias"
for first_to_copy in push repair; do
  : > "$work/copies"
  if [[ $first_to_copy == push ]]; then
    RACE_WITH=push run_complete --verify-existing
  else
    RACE_WITH=repair run_complete "$actual"
  fi
  [[ $(<"$work/copies") == copy && $(<"$work/alias") == "$actual" ]]
  run_complete --verify-existing
  [[ $(<"$work/copies") == copy ]]
  rm "$work/alias"
done
: > "$work/copies"
RACE_WITH=conflict require_complete_failure --verify-existing
[[ $(<"$work/alias") == "$wrong" && ! -s $work/copies ]]
require_complete_failure --verify-existing
[[ $(<"$work/alias") == "$wrong" && $(<"$work/successor-alias") == "$wrong" && ! -s $work/copies ]]
echo 'PASS: the push signer and exact repair race to the same digest, and exact repair refuses a conflicting alias'

release_fixture legion-linux-amd64.tar.gz | jq --arg published "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '.published_at = $published' > "$work/release"
legacy_failed=0
for mode in automatic manual; do
  rm -f "$work/alias"
  : > "$work/copies"
  options=()
  expected=0
  if [[ $mode == manual ]]; then options=(--verify-existing); expected=1; fi
  status=0
  LEGACY_SOURCE=yes run_complete "${options[@]}" || status=$?
  printf 'Legacy %s repair exit=%s copies=%s\n' "$mode" "$status" "$(wc -l < "$work/copies")"
  if [[ $status != "$expected" || -e $work/alias || -s $work/copies ]]; then legacy_failed=1; fi
done
test "$legacy_failed" = 0
echo 'PASS: a legacy release published after cutover stays ineligible at both repair entry points'
[[ $(LEGACY_SOURCE=yes REGISTRY_MODE=--worker-missing run_complete) == missing=false ]]
[[ $(REGISTRY_MODE=--worker-missing run_complete) == missing=true ]]
echo 'PASS: the read-only probe declines a legacy alias and selects an eligible missing alias'

for evidence in missing wrong-tag wrong-source wrong-digest original-tag-object; do
  case "$evidence" in
    missing) BINDING_SIGNED=no require_complete_failure --verify-existing ;;
    wrong-tag) BINDING_REF=refs/tags/legion-v1.2.4 require_complete_failure --verify-existing ;;
    wrong-source) BINDING_SOURCE=9999999999999999999999999999999999999999 require_complete_failure --verify-existing ;;
    wrong-digest) BINDING_DIGEST=$wrong require_complete_failure --verify-existing ;;
    original-tag-object) TAG_COMMIT=9999999999999999999999999999999999999999 TAG_OBJECT_NUMBER=2 require_complete_failure --verify-existing ;;
  esac
  [[ ! -s $work/copies && ! -e $work/alias ]]
  printf 'PASS: %s evidence cannot authorize repair\n' "$evidence"
done
cp "$work/release" "$work/exact-release"
jq --arg wrong "$wrong" '.assets[0].digest = $wrong' "$work/exact-release" > "$work/release"
require_complete_failure --verify-existing 2> "$work/checksum-refusal"
grep -Fq 'SHA256SUMS differs from its published digest or size' "$work/checksum-refusal"
cp "$work/release-assets/SHA256SUMS" "$work/exact-sums"
printf '%s  legion-linux-amd64.tar.gz\n' "${wrong#sha256:}" > "$work/release-assets/SHA256SUMS"
sum=$(sha256sum < "$work/release-assets/SHA256SUMS")
jq --arg digest "sha256:${sum%% *}" '.assets[0].digest = $digest' "$work/exact-release" > "$work/release"
require_complete_failure --verify-existing 2> "$work/manifest-refusal"
grep -Fq 'SHA256SUMS does not match its required archives' "$work/manifest-refusal"
cp "$work/exact-sums" "$work/release-assets/SHA256SUMS"
cp "$work/exact-release" "$work/release"
SIGNED_ARCHIVES=false require_complete_failure --verify-existing
ARCHIVE_SUBJECT=legion-linux-arm64.tar.gz require_complete_failure --verify-existing
ASSET_RACE=yes require_complete_failure --verify-existing 2> "$work/asset-refusal"
grep -Fq 'assets changed during worker alias verification' "$work/asset-refusal"
cp "$work/exact-release" "$work/release"
[[ ! -s $work/copies && ! -e $work/alias ]]
echo 'PASS: invalid checksum bytes, missing or wrong archive provenance and late asset changes cannot create a version tag'
TAG_RACE=yes require_complete_failure --verify-existing 2> "$work/tag-refusal"
grep -Fq 'changed during worker alias verification' "$work/tag-refusal"
[[ ! -s $work/copies && ! -e $work/alias ]]
rm "$work/tag-race"
RELEASE_RACE=yes require_complete_failure --verify-existing 2> "$work/release-refusal"
grep -Fq 'is not a published regular release' "$work/release-refusal"
[[ ! -s $work/copies && ! -e $work/alias ]]
echo 'PASS: a changed tag or unpublished release cannot authorize the final copy'
