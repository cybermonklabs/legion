#!/usr/bin/env bash
set -euo pipefail

W_COMMIT="6cece6d2631cdcae657df24b08c873a9acc6e08d"
B_COMMIT="9e78cb990a2efe948a5a6f99921e11fcb0d1f243"
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
REPO_ROOT=$(cd "$SCRIPT_DIR/../../../../../.." && pwd -P)

if [[ -z "${RT_SECOND_ROOT:-}" || ! -d "$RT_SECOND_ROOT/packages/envoy" ]]; then
  echo "capture-v1-agents-etag: RT_SECOND_ROOT must hold W; pass --second-ref $W_COMMIT" >&2
  exit 2
fi
actual_w=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)
if [[ "$actual_w" != "$W_COMMIT" ]]; then
  echo "capture-v1-agents-etag: W checkout mismatch" >&2
  exit 2
fi
checkout_head=$(git -C "$REPO_ROOT" rev-parse HEAD)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/l3242-capture-etag.XXXXXX")
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT
OUT_DIR="${CAPTURE_OUTPUT:-$WORK/out}"
mkdir -p "$OUT_DIR/raw" "$OUT_DIR/logs" "$OUT_DIR/provenance" "$WORK/bin" "$WORK/driver"
umask 077

# An independent checkout makes B's embedded VCS identity describe B rather than the capture branch.
B_SRC="$WORK/b-src"
git init -q "$B_SRC"
git -C "$B_SRC" remote add origin https://github.com/cybermonklabs/legion.git
git -C "$B_SRC" fetch --depth 1 -q origin "$B_COMMIT"
git -C "$B_SRC" checkout -q --detach FETCH_HEAD
actual_b=$(git -C "$B_SRC" rev-parse HEAD)
if [[ "$actual_b" != "$B_COMMIT" ]]; then
  echo "capture-v1-agents-etag: B checkout mismatch" >&2
  exit 2
fi
sha256_file() { sha256sum "$1" | cut -d ' ' -f 1; }
build_bin() {
  local label="$1" src="$2" pkg="$3" ldflags="$4"
  local dest="$WORK/bin/$label" log="$OUT_DIR/logs/build-$label.log" t0 t1 sum
  t0=$(date +%s%3N)
  (cd "$src/packages/envoy" && CGO_ENABLED=0 go build -ldflags "$ldflags" -o "$dest" "$pkg") >"$log" 2>&1
  t1=$(date +%s%3N)
  sum=$(sha256_file "$dest")
  printf '{"label":"%s","sha256":"%s","reused":false,"build_ms":%d}\n' "$label" "$sum" "$((t1-t0))" >>"$WORK/build-timings.jsonl"
  echo "capture-v1-agents-etag: built $label sha256=$sum build_ms=$((t1-t0))"
}
: >"$WORK/build-timings.jsonl"
build_bin natsd "$B_SRC" ./internal/testnats/cmd/natsd ""
build_bin fixturebuckets "$B_SRC" ./internal/testnats/cmd/fixturebuckets ""
build_bin issuer "$B_SRC" ./cmd/dev-oidc-issuer ""
build_bin w-listener "$RT_SECOND_ROOT" ./cmd/listener "-X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
build_bin w-dispatch "$RT_SECOND_ROOT" ./cmd/dispatch "-X main.buildCommit=$W_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
build_bin b-listener "$B_SRC" ./cmd/listener "-X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"
build_bin b-dispatch "$B_SRC" ./cmd/dispatch "-X main.buildCommit=$B_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"
{
  for name in natsd fixturebuckets issuer w-listener w-dispatch b-listener b-dispatch; do
    echo "=== $name size=$(stat -c %s "$WORK/bin/$name") sha256=$(sha256_file "$WORK/bin/$name") ==="
    go version -m "$WORK/bin/$name"
  done
} >"$OUT_DIR/provenance/go-version-m.txt"
for pair in "W:$RT_SECOND_ROOT" "B:$B_SRC"; do
  name="${pair%%:*}"
  src="${pair#*:}"
  mkdir -p "$OUT_DIR/provenance/source/$name"
  for path in conditional_reads.go routes_shapes.go routes_table.go server.go agents.go inbox.go inbox_counts.go credential_requests.go agent_tokens.go broker_token.go route_api_v1_agents+get.go route_api_v1_inbox+get.go route_api_v1_credential-requests+get.go route_api_v2_agents_states+get.go route_api_v2_me_asks_by-session+get.go route_api_v2_me_asks_waiting-count+get.go 'route_api_v2_projects_{key}_asks_waiting-count+get.go'; do
    if [[ -f "$src/packages/envoy/internal/dispatch/api/$path" ]]; then
      cp "$src/packages/envoy/internal/dispatch/api/$path" "$OUT_DIR/provenance/source/$name/$path"
    fi
  done
  git -C "$src" show --no-patch --format=fuller HEAD >"$OUT_DIR/provenance/source/$name/commit.txt"
done
cp "$SCRIPT_DIR/capture-v1-agents-etag.go.txt" "$WORK/driver/main.go"
(cd "$REPO_ROOT/packages/envoy" && go build -o "$WORK/bin/capture-v1-agents-etag" "$WORK/driver/main.go") >"$OUT_DIR/logs/build-driver.log" 2>&1
cp "$SCRIPT_DIR/capture-v1-agents-etag.go.txt" "$OUT_DIR/provenance/"
cp "$SCRIPT_DIR/capture-v1-agents-etag.sh" "$OUT_DIR/provenance/"
status=0
"$WORK/bin/capture-v1-agents-etag" \
  -out "$OUT_DIR" -pg-url "${DISPATCH_TEST_DATABASE_URL:-}" \
  -w-commit "$W_COMMIT" -b-commit "$B_COMMIT" \
  -w-checkout-head "$actual_w" -b-checkout-head "$actual_b" -checkout-head "$checkout_head" \
  -natsd "$WORK/bin/natsd" -fixturebuckets "$WORK/bin/fixturebuckets" -issuer "$WORK/bin/issuer" \
  -w-listener "$WORK/bin/w-listener" -w-dispatch "$WORK/bin/w-dispatch" \
  -b-listener "$WORK/bin/b-listener" -b-dispatch "$WORK/bin/b-dispatch" \
  -build-timings "$WORK/build-timings.jsonl" -rt-store-key "${RT_STORE_KEY:-}" || status=$?

tar -czf "$WORK/capture-v1-agents-etag.tar.gz" -C "$OUT_DIR" .
archive_sha=$(sha256_file "$WORK/capture-v1-agents-etag.tar.gz")
archive_bytes=$(stat -c %s "$WORK/capture-v1-agents-etag.tar.gz")
manifest_sha=$(sha256_file "$OUT_DIR/manifest-v1-agents-etag.json")
run_label=$(date -u +%Y%m%dT%H%M%SZ)
stored_name="captures/v1-agents-etag/capture-v1-agents-etag-$run_label.tar.gz"
if [[ -n "${RT_STORE:-}" && -x "$RT_STORE" ]]; then
  "$RT_STORE" put "$WORK/capture-v1-agents-etag.tar.gz" "$stored_name"
  "$RT_STORE" put "$OUT_DIR/manifest-v1-agents-etag.json" "captures/v1-agents-etag/manifest-v1-agents-etag-$run_label.json"
  "$RT_STORE" put "$OUT_DIR/provenance/go-version-m.txt" "captures/v1-agents-etag/go-version-m-$run_label.txt"
fi
if [[ -n "${RT_ARTIFACTS:-}" && -d "$RT_ARTIFACTS" ]]; then
  cp "$WORK/capture-v1-agents-etag.tar.gz" "$RT_ARTIFACTS/"
  cp "$OUT_DIR/manifest-v1-agents-etag.json" "$RT_ARTIFACTS/"
  cp "$OUT_DIR/provenance/go-version-m.txt" "$RT_ARTIFACTS/"
fi
echo "capture-v1-agents-etag: stored_as=$stored_name"
echo "capture-v1-agents-etag: manifest_sha256=$manifest_sha archive_sha256=$archive_sha bytes=$archive_bytes driver_exit=$status"
exit "$status"
