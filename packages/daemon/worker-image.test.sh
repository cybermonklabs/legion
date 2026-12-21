#!/usr/bin/env bash
# Exercise the harness in a directory with no Git checkout and no Docker configuration.
set -euo pipefail
src=$(realpath "$(dirname "${BASH_SOURCE[0]}")/worker-image.sh")
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-image-test.XXXXXXXX")
trap 'rm -rf "$scratch"' EXIT
mkdir -p "$scratch/tree/bazel/images" "$scratch/runfiles" "$scratch/bin"
cd "$scratch/tree"
cat > bazel/images/build-offline.sh <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$@" > "$TEST_TMPDIR/build.args"
printf '%s\n' "$LEGION_CONTRACT_ORDER" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" > "$TEST_TMPDIR/build.stamp"
test -d "$DOCKER_CONFIG"
test -z "${DOCKER_CONTEXT-}${BUILDX_BUILDER-}"
printf '%s\n' "$2" > "$TEST_TMPDIR/image"
exit "${BUILD_STATUS:-0}"
EOF
cat > "$scratch/bin/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$1 $2" in
  'image inspect') test -f "$TEST_TMPDIR/image" && test "$3" = "$(cat "$TEST_TMPDIR/image")" ;;
  'image rm') test "$3" = "$(cat "$TEST_TMPDIR/image")"; rm "$TEST_TMPDIR/image" ;;
  *) exit 64 ;;
esac
EOF
chmod +x "$scratch/bin/docker"
export PATH="$scratch/bin:$PATH" TEST_TMPDIR="$scratch" TEST_SRCDIR="$scratch/runfiles"
export WORKER_CONTRACT_ORDER_FILE=stamp WORKER_VENDOR_MARKER=vendor/worker-tools/mise.tar.gz
export WORKER_BUN_INSTALL=bun/install.tar WORKER_CODEGRAPH_PLUGIN_INSTALL=plugin/install.tar WORKER_CODEGRAPH_CLI_INSTALL=cli/install.tar
export DOCKER_CONTEXT=host-builder BUILDX_BUILDER=host-builder DOCKER_CONFIG="$scratch/unused"
export PI_LEGION_VERSION=1.2.3 PI_ENVOY_VERSION=4.5.6
args=(--file packages/daemon/docker/worker.Dockerfile --build-arg LEGION_CONTRACT_ORDER .)

# A bad or absent declared stamp must stop before build-offline.sh runs.
for stamp in '' 'unstamped' 'v1:A,,B' $'v1:A\nv1:B'; do
  printf '%s\n' "$stamp" > "$TEST_SRCDIR/$WORKER_CONTRACT_ORDER_FILE"
  status=0
  bash "$src" "${args[@]}" > "$scratch/output" 2>&1 || status=$?
  test "$status" = 1
  grep -Fq 'expected LEGION_CONTRACT_ORDER' "$scratch/output"
  test ! -e "$scratch/build.args"
done

# A stamp of zero entries is still a stamp, and so is one whose order is not lexical.
for stamp in 'v1:' 'v1:B,A'; do
  printf '%s\n' "$stamp" > "$TEST_SRCDIR/$WORKER_CONTRACT_ORDER_FILE"
  bash "$src" "${args[@]}"
  test ! -e "$scratch/image"
  diff -u <(printf '%s\n' "$stamp" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION") "$scratch/build.stamp"
  mapfile -t seen < "$scratch/build.args"
  test "${seen[0]}" = --tag
  [[ ${seen[1]} == legion-worker:test-?* ]]
  diff -u <(printf '%s\n' "${args[@]}") <(printf '%s\n' "${seen[@]:2}")
done

status=0
BUILD_STATUS=7 bash "$src" "${args[@]}" || status=$?
test "$status" = 7
test ! -e "$scratch/image"
echo 'worker-image.test.sh: declared stamps, builder isolation and cleanup passed'
