#!/usr/bin/env bash
# Bootstrap Bazel for the macOS quality proof after checking out the source head.
# Use the runner's yq and stock Bash 3.2, never ci-tools.sh or setup-bazel.
# Run through bash from the checkout root. GitHub Actions supplies the paths below.
set -euo pipefail

case "$(uname -s)/$(uname -m)" in
  Darwin/x86_64)
    bazelisk_row=bazelisk-darwin
    bazel_row=bazel-darwin
    ;;
  Darwin/arm64 | Darwin/aarch64)
    bazelisk_row=bazelisk-darwin-aarch64
    bazel_row=bazel-darwin-aarch64
    ;;
  *)
    echo "::error::bootstrap-bazel-macos: this host has no supported macOS bootstrap rows" >&2
    exit 1
    ;;
esac

manifest=$GITHUB_WORKSPACE/.github/ci-tools.yaml
row_field() {
  ROW=$1 KEY=$2 yq -er '
    (.tools + .pins)[] | select(.name == strenv(ROW)) | .[strenv(KEY)]
  ' "$manifest"
}

version=$(row_field "$bazel_row" version)
pinned=$(tr -d '[:space:]' < "$GITHUB_WORKSPACE/.bazelversion")
if [ "$pinned" != "$version" ]; then
  echo "::error::bootstrap-bazel-macos: .bazelversion pins $pinned but $bazel_row pins $version" >&2
  exit 1
fi
bazel_digest=$(row_field "$bazel_row" digest)
bin=$RUNNER_TEMP/bazel-bin
mkdir -p "$bin"

if ROW=$bazelisk_row yq -e '
  (.tools + .pins)[] | select(.name == strenv(ROW))
' "$manifest" > /dev/null; then
  launcher_version=$(row_field "$bazelisk_row" version)
  launcher_digest=$(row_field "$bazelisk_row" digest)
  url=$(row_field "$bazelisk_row" primary)
  max_time=$(row_field "$bazelisk_row" max_time)
  curl --fail --location --silent --show-error --max-time "$max_time" --output "$bin/bazel" "$url"
  printf '%s  %s\n' "$launcher_digest" "$bin/bazel" | shasum -a 256 -c -
  chmod +x "$bin/bazel"
  echo "bootstrap-bazel-macos: Bazelisk $launcher_version from $bazelisk_row, sha256 $launcher_digest"
else
  launcher=$(command -v bazelisk)
  ln -s "$launcher" "$bin/bazel"
  echo "bootstrap-bazel-macos: no $bazelisk_row row, using runner Bazelisk at $launcher"
fi

# Use Bazelisk's own cache and checksum enforcement. Do not seed its private cache layout.
# USE_BAZEL_VERSION prevents a runner setting from overriding the checked-out pin.
export BAZELISK_HOME=$RUNNER_TEMP/bazelisk
export BAZELISK_VERIFY_SHA256=$bazel_digest
export USE_BAZEL_VERSION=$version
export BUN_INSTALL_CACHE_DIR=/tmp/legion-bazel/bun-cache
{
  echo "BAZELISK_HOME=$BAZELISK_HOME"
  echo "BAZELISK_VERIFY_SHA256=$BAZELISK_VERIFY_SHA256"
  echo "USE_BAZEL_VERSION=$USE_BAZEL_VERSION"
  echo "BUN_INSTALL_CACHE_DIR=$BUN_INSTALL_CACHE_DIR"
} >> "$GITHUB_ENV"
echo "$bin" >> "$GITHUB_PATH"
echo "bootstrap-bazel-macos: Bazel $version from $bazel_row, sha256 $bazel_digest"
# `version` records Bazelisk's actual version and runs only the digest-checked Bazel.
"$bin/bazel" version
