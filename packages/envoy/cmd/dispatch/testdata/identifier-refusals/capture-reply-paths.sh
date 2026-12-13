#!/usr/bin/env bash
set -euo pipefail

W_COMMIT="6cece6d2631cdcae657df24b08c873a9acc6e08d"
B_COMMIT="9e78cb990a2efe948a5a6f99921e11fcb0d1f243"

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
REPO_ROOT=$(cd "$SCRIPT_DIR/../../../../../.." && pwd -P)

if [[ -z "${RT_SECOND_ROOT:-}" || ! -d "$RT_SECOND_ROOT/packages/envoy" ]]; then
  echo "capture-reply-paths: RT_SECOND_ROOT must point to W checkout ($W_COMMIT)" >&2
  exit 1
fi

actual_w=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)
if [[ "$actual_w" != "$W_COMMIT" ]]; then
  echo "capture-reply-paths: RT_SECOND_ROOT HEAD=$actual_w, want exact W=$W_COMMIT" >&2
  exit 1
fi

checkout_head=$(git -C "$REPO_ROOT" rev-parse HEAD)

WORK=$(mktemp -d "${TMPDIR:-/tmp}/l3242-capture-reply.XXXXXX")
cleanup() {
  rm -rf "$WORK"
}
trap cleanup EXIT

OUT_DIR="${CAPTURE_OUTPUT:-$WORK/out}"
mkdir -p "$OUT_DIR/raw" "$OUT_DIR/logs" "$WORK/bin" "$WORK/driver"

sha256_file() {
  sha256sum "$1" | awk '{print $1}'
}

now_ms() {
  date +%s%3N
}

restore_or_build_bin() {
  local store_name="$1"
  local dest="$2"
  local src_dir="$3"
  local pkg="$4"
  local ldflags="$5"
  local build_log="$6"
  local label="$7"

  local t0 t1 dur bin_sha
  t0=$(now_ms)
  if [[ -n "${RT_STORE:-}" && -x "${RT_STORE}" ]]; then
    if "$RT_STORE" get "$store_name" "$dest" >/dev/null 2>&1; then
      chmod 0755 "$dest"
      t1=$(now_ms)
      dur=$((t1 - t0))
      bin_sha=$(sha256_file "$dest")
      printf '{"label":"%s","artifact":"%s","sha256":"%s","reused":true,"build_ms":%d}\n' \
        "$label" "$store_name" "$bin_sha" "$dur" >>"$WORK/build-timings.jsonl"
      echo "capture-reply-paths: reused $label from RT_STORE $store_name sha256=$bin_sha (${dur}ms)"
      return 0
    fi
  fi

  if [[ -n "$ldflags" ]]; then
    (cd "$src_dir/packages/envoy" && CGO_ENABLED=0 go build -ldflags "$ldflags" -o "$dest" "$pkg") >"$build_log" 2>&1
  else
    (cd "$src_dir/packages/envoy" && CGO_ENABLED=0 go build -o "$dest" "$pkg") >"$build_log" 2>&1
  fi
  chmod 0755 "$dest"
  t1=$(now_ms)
  dur=$((t1 - t0))
  bin_sha=$(sha256_file "$dest")

  if [[ -n "${RT_STORE:-}" && -x "${RT_STORE}" ]]; then
    "$RT_STORE" put "$dest" "$store_name" >"$WORK/rt-store-put.log" 2>&1 || true
  fi
  printf '{"label":"%s","artifact":"%s","sha256":"%s","reused":false,"build_ms":%d}\n' \
    "$label" "$store_name" "$bin_sha" "$dur" >>"$WORK/build-timings.jsonl"
  echo "capture-reply-paths: built $label artifact=$store_name sha256=$bin_sha (${dur}ms)"
}

: >"$WORK/build-timings.jsonl"

W_LISTENER_LDFLAGS="-X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
W_DISPATCH_LDFLAGS="-X main.buildCommit=$W_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$W_COMMIT"
B_LISTENER_LDFLAGS="-X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"
B_DISPATCH_LDFLAGS="-X main.buildCommit=$B_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$B_COMMIT"

restore_or_build_bin "bins/tools/natsd-$B_COMMIT" "$WORK/bin/natsd" "$REPO_ROOT" "./internal/testnats/cmd/natsd" "" "$OUT_DIR/logs/build-natsd.log" "natsd"
restore_or_build_bin "bins/tools/fixturebuckets-$B_COMMIT" "$WORK/bin/fixturebuckets" "$REPO_ROOT" "./internal/testnats/cmd/fixturebuckets" "" "$OUT_DIR/logs/build-fixturebuckets.log" "fixturebuckets"
restore_or_build_bin "bins/tools/dev-oidc-issuer-$B_COMMIT" "$WORK/bin/dev-oidc-issuer" "$REPO_ROOT" "./cmd/dev-oidc-issuer" "" "$OUT_DIR/logs/build-issuer.log" "dev-oidc-issuer"
restore_or_build_bin "bins/w/envoy-listener-$W_COMMIT" "$WORK/bin/w-listener" "$RT_SECOND_ROOT" "./cmd/listener" "$W_LISTENER_LDFLAGS" "$OUT_DIR/logs/build-w-listener.log" "w-listener"
restore_or_build_bin "bins/w/envoy-dispatch-$W_COMMIT" "$WORK/bin/w-dispatch" "$RT_SECOND_ROOT" "./cmd/dispatch" "$W_DISPATCH_LDFLAGS" "$OUT_DIR/logs/build-w-dispatch.log" "w-dispatch"
restore_or_build_bin "bins/b/envoy-listener-$B_COMMIT" "$WORK/bin/b-listener" "$REPO_ROOT" "./cmd/listener" "$B_LISTENER_LDFLAGS" "$OUT_DIR/logs/build-b-listener.log" "b-listener"
restore_or_build_bin "bins/b/envoy-dispatch-$B_COMMIT" "$WORK/bin/b-dispatch" "$REPO_ROOT" "./cmd/dispatch" "$B_DISPATCH_LDFLAGS" "$OUT_DIR/logs/build-b-dispatch.log" "b-dispatch"

cp "$SCRIPT_DIR/capture-reply-paths.go.txt" "$WORK/driver/main.go"
t0=$(now_ms)
(cd "$REPO_ROOT/packages/envoy" && go build -o "$WORK/bin/capture-reply-paths" "$WORK/driver/main.go") >"$OUT_DIR/logs/build-driver.log" 2>&1 || {
  cat "$OUT_DIR/logs/build-driver.log" >&2
  exit 1
}
t1=$(now_ms)
echo "capture-reply-paths: built driver sha256=$(sha256_file "$WORK/bin/capture-reply-paths") ($((t1 - t0))ms)"

status=0
"$WORK/bin/capture-reply-paths" \
  -out "$OUT_DIR" \
  -w-commit "$W_COMMIT" \
  -b-commit "$B_COMMIT" \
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
  -rt-store-key "${RT_STORE_KEY:-}" \
  -cases "${CAPTURE_CASES:-}" || status=$?

tar -czf "$WORK/capture-reply-paths.tar.gz" -C "$OUT_DIR" .
archive_sha=$(sha256_file "$WORK/capture-reply-paths.tar.gz")
run_label=$(date -u +%Y%m%dT%H%M%SZ)
if [[ -n "${RT_STORE:-}" && -x "${RT_STORE}" ]]; then
  "$RT_STORE" put "$WORK/capture-reply-paths.tar.gz" "captures/reply-paths/capture-reply-paths-$run_label.tar.gz" || true
fi
echo "capture-reply-paths: cases=${CAPTURE_CASES:-all} stored_as=captures/reply-paths/capture-reply-paths-$run_label.tar.gz"
echo "capture-reply-paths: manifest sha256=$(sha256_file "$OUT_DIR/manifest-reply-paths.json") archive sha256=$archive_sha bytes=$(stat -c %s "$WORK/capture-reply-paths.tar.gz") driver_exit=$status"
echo "capture-reply-paths: archive base64 begin"
base64 -w 0 "$WORK/capture-reply-paths.tar.gz"
echo
echo "capture-reply-paths: archive base64 end"
exit "$status"
