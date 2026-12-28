#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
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
  local ref=${TEST_REF:-ghcr.io/example/worker:1.2.3}
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA=8888888888888888888888888888888888888888 REF="$ref" \
    DIGEST=sha256:4444444444444444444444444444444444444444444444444444444444444444 \
    STATE="$1" VERIFIED="$work/verified" "$root/release-registry-image.sh" "$ref" "${TEST_SIGNER:-worker-image.yaml}" "${@:2}"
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

dist=ghcr.io/example/project-dist:1.2.3
result=$(TEST_REF="$dist" run signed "$actual")
grep -qx 'signed=true' <<< "$result"
if TEST_REF="$dist" TEST_SIGNER=release.yaml run signed "$actual"; then exit 1; fi
echo 'PASS: a distribution retry requires the worker-image signer and GitHub Actions issuer'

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
      "$IMAGE@$DIGEST") [ -s "$CALLS" ] || exit 2 ;;
      *) exit 2 ;;
    esac
    printf '%s\n' "$DIGEST" ;;
  'buildx imagetools create')
    [[ "$*" == *"$IMAGE@$A $IMAGE@$B" ]] || exit 2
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
[[ "$*" == "copy --all --preserve-digests oci-archive:$ARCHIVE_A docker://$IMAGE@$A" ||
   "$*" == "copy --all --preserve-digests oci-archive:$ARCHIVE_B docker://$IMAGE@$B" ]] || exit 2
printf 'leg\n' >> "$CALLS.legs"
SH
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
[[ "$STATE" = signed ]]
SH
chmod +x "$work/"{docker,gh,skopeo}
publish_index() {
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" REF="$image:$sha" DIGEST="$2" STATE="$1" \
    IMAGE="$image" A="$a" B="$b" MANIFEST="$manifest" CALLS="$work/index-writes" \
    ARCHIVE_A="$work/a.oci.tar" ARCHIVE_B="$work/b.oci.tar" \
    "$root/release-publish-index.sh" "$image" "$work/a.oci.tar" "$work/b.oci.tar"
}
result=$(publish_index missing "$expected")
grep -qx 'signed=false' <<< "$result"
[ "$(<"$work/index-writes")" = index ]
[ "$(<"$work/index-writes.legs")" = $'leg\nleg' ]
: > "$work/index-writes"
: > "$work/index-writes.legs"
if publish_index unsigned "$expected"; then exit 1; fi
[ ! -s "$work/index-writes" ] && [ ! -s "$work/index-writes.legs" ]
result=$(publish_index signed "$expected")
grep -qx 'signed=true' <<< "$result"
echo 'PASS: adding a new index writes only its digest; an unsigned commit tag is refused'
