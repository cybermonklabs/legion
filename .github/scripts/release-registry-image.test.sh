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
  missing) echo "ERROR: $REF: not found" >&2; exit 1 ;;
  other) echo 'ERROR: failed to fetch anonymous token: 404 Not Found' >&2; exit 1 ;;
esac
SH
cat > "$work/gh" <<'SH'
#!/usr/bin/env bash
[ "$*" = "attestation verify oci://${REF%:*}@$DIGEST --repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --source-ref refs/heads/main --source-digest $GITHUB_SHA --deny-self-hosted-runners" ] || exit 2
[ "$STATE" = signed ] || exit 1
printf called > "$VERIFIED"
SH
chmod +x "$work/"{gh,docker}
run() {
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA=8888888888888888888888888888888888888888 REF=ghcr.io/example/worker:1.2.3 \
    DIGEST=sha256:4444444444444444444444444444444444444444444444444444444444444444 \
    STATE="$1" VERIFIED="$work/verified" "$root/release-registry-image.sh" ghcr.io/example/worker:1.2.3 worker-image.yaml "${@:2}"
}
[ -z "$(run missing)" ]
[ ! -e "$work/verified" ]
if run other > "$work/output"; then exit 1; fi
[ ! -s "$work/output" ]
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

worker=ghcr.io/example/worker
published_body=$(printf "Release notes\n\n## Worker image\n\n\`%s@%s\`" "$worker" "$actual")
jq -n --arg body "$published_body" '{
  tag_name: "legion-v1.2.3", draft: false, prerelease: false, published_at: "2024-01-01T00:00:00Z", body: $body,
  assets: ["SHA256SUMS", "legion-linux-amd64.tar.gz", "legion-linux-arm64.tar.gz",
           "legion-darwin-amd64.tar.gz", "legion-darwin-arm64.tar.gz"]
          | map({name: ., state: "uploaded", size: 100})
}' > "$work/published"
printf '%s\n' '{"legion":["linux/amd64","linux/arm64","darwin/amd64","darwin/arm64"]}' > "$work/platforms"
cat > "$work/docker" <<'SH'
#!/usr/bin/env bash
ref=${!#}
[ "$*" = "buildx imagetools inspect --format {{.Manifest.Digest}} $ref" ] || exit 2
case "$ref" in
  "$IMAGE:1.2.3") path="$WORK/alias" ;;
  "$IMAGE:sha-${TAG_COMMIT::12}") path="$WORK/source" ;;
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
  "attestation verify oci://$IMAGE@$DIGEST --repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --source-ref refs/heads/main --source-digest $TAG_COMMIT --deny-self-hosted-runners")
    printf 'attestation\n' >> "$WORK/github-calls"
    [ "$SOURCE_SIGNED" = true ] ;;
  *) exit 2 ;;
esac
SH
cat > "$work/git" <<'SH'
#!/usr/bin/env bash
if [[ $* == "merge-base --is-ancestor $TAG_COMMIT $GITHUB_SHA" ]]; then
  test "${ANCESTOR:-yes}" = yes
  exit
fi
if [[ "$*" == "--no-replace-objects cat-file blob $TAG_COMMIT:.github/go-release-targets.json" ]]; then
  cat "$WORK/platforms"
  exit
fi
[[ "$*" == 'ls-remote origin refs/tags/legion-v1.2.3 refs/tags/legion-v1.2.3^{}' ]] || exit 2
printf 'tag\n' >> "$WORK/github-calls"
[ "$TAG_COMMIT" != missing ] || exit 0
if [ "$TAG_COMMIT" != "$GITHUB_SHA" ]; then
  printf '%040d\trefs/tags/legion-v1.2.3\n' 1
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
  env PATH="$work:$PATH" GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=example/project \
    GITHUB_SHA="$sha" WORK="$work" IMAGE="$worker" DIGEST="$actual" \
    TAG_COMMIT="${TAG_COMMIT:-$sha}" SOURCE_SIGNED="${SOURCE_SIGNED:-true}" \
    "$root/release-registry-image.sh" --complete-worker "$worker" 1.2.3 "$@"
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
    GITHUB_SHA="$sha" WORK="$work" IMAGE="$worker" DIGEST="$actual" \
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
[ "$(<"$work/github-calls")" = $'release\ntag\nattestation' ]
echo 'PASS: recovery copies the published digest only from its attested release commit'

rm "$work/alias"
jq '.assets |= map(select(.name != "legion-darwin-arm64.tar.gz"))' "$work/published" > "$work/release"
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
