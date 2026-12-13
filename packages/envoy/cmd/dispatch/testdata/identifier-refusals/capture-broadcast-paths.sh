#!/usr/bin/env bash
set -euo pipefail

W_COMMIT="6cece6d2631cdcae657df24b08c873a9acc6e08d"
B_COMMIT="9e78cb990a2efe948a5a6f99921e11fcb0d1f243"

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
REPO_ROOT=$(cd "$SCRIPT_DIR/../../../../../.." && pwd -P)

if [[ -z "${RT_SECOND_ROOT:-}" || ! -d "$RT_SECOND_ROOT/packages/envoy" ]]; then
  echo "capture-broadcast-paths: RT_SECOND_ROOT must hold W ($W_COMMIT); pass --second-ref $W_COMMIT" >&2
  exit 2
fi

actual_w=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)
if [[ "$actual_w" != "$W_COMMIT" ]]; then
  echo "capture-broadcast-paths: RT_SECOND_ROOT HEAD=$actual_w, want $W_COMMIT" >&2
  exit 2
fi

checkout_head=$(git -C "$REPO_ROOT" rev-parse HEAD)

WORK=$(mktemp -d "${TMPDIR:-/tmp}/l3242-capture-broadcast.XXXXXX")
cleanup() {
  rm -rf "$WORK"
}
trap cleanup EXIT

OUT_DIR="${CAPTURE_OUTPUT:-$WORK/out}"
mkdir -p "$OUT_DIR/raw" "$OUT_DIR/logs" "$OUT_DIR/provenance" "$WORK/bin" "$WORK/driver"

# Check out B at its exact commit so go version -m embeds B's own vcs.revision with vcs.modified=false rather than the capture branch commit.
B_SRC="$WORK/b-src"
git init -q "$B_SRC"
git -C "$B_SRC" remote add origin https://github.com/cybermonklabs/legion.git
git -C "$B_SRC" fetch --depth 1 -q origin "$B_COMMIT"
git -C "$B_SRC" checkout -q --detach FETCH_HEAD
actual_b=$(git -C "$B_SRC" rev-parse HEAD)
if [[ "$actual_b" != "$B_COMMIT" ]]; then
  echo "capture-broadcast-paths: B checkout HEAD=$actual_b, want $B_COMMIT" >&2
  exit 2
fi

sha256_file() {
  sha256sum "$1" | awk '{print $1}'
}

now_ms() {
  date +%s%3N
}

build_fresh_bin() {
  local artifact="$1"
  local dest="$2"
  local src_dir="$3"
  local pkg="$4"
  local ldflags="$5"
  local build_log="$6"
  local label="$7"

  local t0 t1 dur bin_sha
  t0=$(now_ms)
  if [[ -n "$ldflags" ]]; then
    (cd "$src_dir/packages/envoy" && CGO_ENABLED=0 go build -ldflags "$ldflags" -o "$dest" "$pkg") >"$build_log" 2>&1
  else
    (cd "$src_dir/packages/envoy" && CGO_ENABLED=0 go build -o "$dest" "$pkg") >"$build_log" 2>&1
  fi
  chmod 0755 "$dest"
  t1=$(now_ms)
  dur=$((t1 - t0))
  bin_sha=$(sha256_file "$dest")
  printf '{"label":"%s","artifact":"%s","sha256":"%s","reused":false,"build_ms":%d}\n' \
    "$label" "$artifact" "$bin_sha" "$dur" >>"$WORK/build-timings.jsonl"
  echo "capture-broadcast-paths: built $label artifact=$artifact sha256=$bin_sha (${dur}ms)"
}

: >"$WORK/build-timings.jsonl"

W_LISTENER_LDFLAGS="-X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
W_DISPATCH_LDFLAGS="-X main.buildCommit=$W_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
B_LISTENER_LDFLAGS="-X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"
B_DISPATCH_LDFLAGS="-X main.buildCommit=$B_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"

build_fresh_bin "bins/tools/natsd-$B_COMMIT" "$WORK/bin/natsd" "$B_SRC" "./internal/testnats/cmd/natsd" "" "$OUT_DIR/logs/build-natsd.log" "natsd"
build_fresh_bin "bins/tools/fixturebuckets-$B_COMMIT" "$WORK/bin/fixturebuckets" "$B_SRC" "./internal/testnats/cmd/fixturebuckets" "" "$OUT_DIR/logs/build-fixturebuckets.log" "fixturebuckets"
build_fresh_bin "bins/tools/dev-oidc-issuer-$B_COMMIT" "$WORK/bin/dev-oidc-issuer" "$B_SRC" "./cmd/dev-oidc-issuer" "" "$OUT_DIR/logs/build-issuer.log" "dev-oidc-issuer"
build_fresh_bin "bins/w/envoy-listener-$W_COMMIT" "$WORK/bin/w-listener" "$RT_SECOND_ROOT" "./cmd/listener" "$W_LISTENER_LDFLAGS" "$OUT_DIR/logs/build-w-listener.log" "w-listener"
build_fresh_bin "bins/w/envoy-dispatch-$W_COMMIT" "$WORK/bin/w-dispatch" "$RT_SECOND_ROOT" "./cmd/dispatch" "$W_DISPATCH_LDFLAGS" "$OUT_DIR/logs/build-w-dispatch.log" "w-dispatch"
build_fresh_bin "bins/b/envoy-listener-$B_COMMIT" "$WORK/bin/b-listener" "$B_SRC" "./cmd/listener" "$B_LISTENER_LDFLAGS" "$OUT_DIR/logs/build-b-listener.log" "b-listener"
build_fresh_bin "bins/b/envoy-dispatch-$B_COMMIT" "$WORK/bin/b-dispatch" "$B_SRC" "./cmd/dispatch" "$B_DISPATCH_LDFLAGS" "$OUT_DIR/logs/build-b-dispatch.log" "b-dispatch"

{
  for pair in \
    "w-listener:$WORK/bin/w-listener" \
    "w-dispatch:$WORK/bin/w-dispatch" \
    "b-listener:$WORK/bin/b-listener" \
    "b-dispatch:$WORK/bin/b-dispatch"; do
    name="${pair%%:*}"
    path="${pair#*:}"
    echo "=== $name size=$(stat -c %s "$path") sha256=$(sha256_file "$path") ==="
    go version -m "$path"
  done
} >"$OUT_DIR/provenance/go-version-m.txt"

cp "$SCRIPT_DIR/capture-broadcast-paths.go.txt" "$WORK/driver/main.go"
t0=$(now_ms)
(cd "$REPO_ROOT/packages/envoy" && go build -o "$WORK/bin/capture-broadcast-paths" "$WORK/driver/main.go") >"$OUT_DIR/logs/build-driver.log" 2>&1 || {
  cat "$OUT_DIR/logs/build-driver.log" >&2
  exit 1
}
t1=$(now_ms)
echo "capture-broadcast-paths: built driver sha256=$(sha256_file "$WORK/bin/capture-broadcast-paths") ($((t1 - t0))ms)"

status=0
"$WORK/bin/capture-broadcast-paths" \
  -out "$OUT_DIR" \
  -w-commit "$W_COMMIT" \
  -b-commit "$B_COMMIT" \
  -w-checkout-head "$actual_w" \
  -b-checkout-head "$actual_b" \
  -checkout-head "$checkout_head" \
  -natsd "$WORK/bin/natsd" \
  -fixturebuckets "$WORK/bin/fixturebuckets" \
  -issuer "$WORK/bin/dev-oidc-issuer" \
  -w-listener "$WORK/bin/w-listener" \
  -w-dispatch "$WORK/bin/w-dispatch" \
  -b-listener "$WORK/bin/b-listener" \
  -b-dispatch "$WORK/bin/b-dispatch" \
  -build-timings "$WORK/build-timings.jsonl" \
  -pg-url "${DISPATCH_TEST_DATABASE_URL:-}" \
  -rt-store-key "${RT_STORE_KEY:-}" || status=$?

tar -czf "$WORK/capture-broadcast-paths.tar.gz" -C "$OUT_DIR" .
archive_sha=$(sha256_file "$WORK/capture-broadcast-paths.tar.gz")
archive_bytes=$(stat -c %s "$WORK/capture-broadcast-paths.tar.gz")
manifest_sha=$(sha256_file "$OUT_DIR/manifest-broadcast-paths.json")
run_label=$(date -u +%Y%m%dT%H%M%SZ)
stored_name="captures/broadcast-paths/capture-broadcast-paths-$run_label.tar.gz"

if [[ -n "${RT_STORE:-}" && -x "${RT_STORE}" ]]; then
  "$RT_STORE" put "$WORK/capture-broadcast-paths.tar.gz" "$stored_name"
  "$RT_STORE" put "$OUT_DIR/manifest-broadcast-paths.json" "captures/broadcast-paths/manifest-broadcast-paths-$run_label.json"
  "$RT_STORE" put "$OUT_DIR/provenance/go-version-m.txt" "captures/broadcast-paths/go-version-m-$run_label.txt"
fi
if [[ -n "${RT_ARTIFACTS:-}" && -d "${RT_ARTIFACTS}" ]]; then
  cp "$WORK/capture-broadcast-paths.tar.gz" "$RT_ARTIFACTS/capture-broadcast-paths.tar.gz"
  cp "$OUT_DIR/manifest-broadcast-paths.json" "$RT_ARTIFACTS/manifest-broadcast-paths.json"
  cp "$OUT_DIR/provenance/go-version-m.txt" "$RT_ARTIFACTS/go-version-m.txt"
fi

echo "capture-broadcast-paths: stored_as=$stored_name"
echo "capture-broadcast-paths: manifest sha256=$manifest_sha archive sha256=$archive_sha bytes=$archive_bytes driver_exit=$status"
exit "$status"
