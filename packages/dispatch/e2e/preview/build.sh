#!/usr/bin/env bash
set -euo pipefail
: "${COMMIT:?}" "${PREVIEW_BUCKET:?}" "${ARCHIVE_PREFIX:?}"
R=/work/legion
T=$R/.preview
TAILSCALE_VERSION=1.106.6
TAILSCALE_SHA256=c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7
step() { echo "PREVIEW-STEP $1 $(date -u +%FT%TZ)"; }
cd "$R"
[ "$(git rev-parse HEAD)" = "$COMMIT" ] || { echo "PREVIEW-FAILED the checkout is $(git rev-parse HEAD), not $COMMIT"; exit 1; }
mkdir -p "$T/bin" /work/dl

step tools
bun_version=$(tr -d '[:space:]' < .bun-version)
bun_digest=$(python3 -c 'import sys, yaml
rows = yaml.safe_load(open(".github/ci-tools.yaml"))
rows = rows["tools"] if isinstance(rows, dict) else rows
row = next(r for r in rows if r["name"] == "bun-linux-x64")
assert row["version"] == sys.argv[1], (row["version"], sys.argv[1])
print(row["digest"])' "$bun_version")
curl -fsSL --retry 3 -o /work/dl/bun.zip "https://github.com/oven-sh/bun/releases/download/bun-v$bun_version/bun-linux-x64.zip"
unzip -q -o /work/dl/bun.zip -d /work/dl
install -m 0755 /work/dl/bun-linux-x64/bun "$T/bin/bun"
echo "$bun_digest  $T/bin/bun" | sha256sum --check --strict
go_version=$(awk '$1 == "go" { print $2; exit }' packages/envoy/go.mod)
go_file="go$go_version.linux-amd64.tar.gz"
go_digest=$(curl -fsSL --retry 3 'https://go.dev/dl/?mode=json&include=all' |
  jq -r --arg f "$go_file" '[.[].files[] | select(.filename == $f) | .sha256][0] // empty')
[ -n "$go_digest" ] || { echo "PREVIEW-FAILED go.dev lists no $go_file"; exit 1; }
curl -fsSL --retry 3 -o "/work/dl/$go_file" "https://go.dev/dl/$go_file"
echo "$go_digest  /work/dl/$go_file" | sha256sum --check --strict
tar -C /work -xzf "/work/dl/$go_file"
ts_file="tailscale_${TAILSCALE_VERSION}_amd64.tgz"
curl -fsSL --retry 3 -o "/work/dl/$ts_file" "https://pkgs.tailscale.com/stable/$ts_file"
echo "$TAILSCALE_SHA256  /work/dl/$ts_file" | sha256sum --check --strict
tar -C /work/dl -xzf "/work/dl/$ts_file"
install -m 0755 "/work/dl/tailscale_${TAILSCALE_VERSION}_amd64/tailscale" "/work/dl/tailscale_${TAILSCALE_VERSION}_amd64/tailscaled" "$T/bin/"
export PATH="$T/bin:/work/go/bin:$PATH" GOPATH=/work/gopath GOCACHE=/work/gocache GOTOOLCHAIN=local

step install
bun install --frozen-lockfile
step contracts
(cd packages/contracts && bun run build)
step web
(cd packages/dispatch && bun run build:web)
[ -s packages/dispatch/web/dist/index.html ] || { echo "PREVIEW-FAILED the web build wrote no index.html"; exit 1; }
step server
(cd packages/envoy && go build -tags testhooks -ldflags "-X main.buildCommit=$COMMIT" -o "$T/bin/dispatch-server" ./cmd/dispatchd)

step archive
archive=/work/runtime.tar.zst
tar -C /work --exclude=legion/.git --zstd -cf "$archive" legion
sha256=$(sha256sum "$archive" | cut -d' ' -f1)
bytes=$(stat -c %s "$archive")
object="$ARCHIVE_PREFIX/$HOSTNAME/runtime.tar.zst"
encoded_object=$(jq -rn --arg object "$object" '$object | @uri')
token=$(curl -fsS -H 'Metadata-Flavor: Google' \
  http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
generation=$(curl -fsS --retry 3 -X POST -T "$archive" -H @/dev/fd/3 -H 'Content-Type: application/zstd' \
  "https://storage.googleapis.com/upload/storage/v1/b/$PREVIEW_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$encoded_object" \
  3<<< "Authorization: Bearer $token" | jq -er '.generation | strings | select(test("^[1-9][0-9]*\\z"))')
unset token
jq -nc --arg commit "$COMMIT" --arg object "gs://$PREVIEW_BUCKET/$object" --arg generation "$generation" \
  --arg sha256 "$sha256" --argjson bytes "$bytes" --arg at "$(date -u +%FT%TZ)" \
  '{commit: $commit, object: $object, generation: $generation, sha256: $sha256, bytes: $bytes, built_at: $at}' |
  sed 's/^/PREVIEW-BUILT /'
