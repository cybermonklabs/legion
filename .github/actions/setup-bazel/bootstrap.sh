#!/usr/bin/env bash
# Source this file, then call:
#   setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir> <with bazel-diff>
# Pass absolute paths to caller-owned directories; the last argument is true or false.
# The checkout supplies .bazelversion, ci-tools.sh and its manifest. CI_TOOLS_MANIFEST and
# the transport seams of ci-tools.sh remain available for fixture tests.
# Sourcing defines functions only. Installation exports PATH, BAZELISK_HOME and
# BAZELISK_VERIFY_SHA256 in this shell, without changing shell options or writing CI files
# or ~/.bazelrc. The caller checks the return status before using any installed tool.

# A cached executable must still match its row. A mismatch refuses the bootstrap, rather
# than hiding changed bytes behind a fresh download. Only absent entries are fetched.
setup_bazel__install_row() {
  local row=$1 binary=$2
  if [ -e "$binary" ] || [ -L "$binary" ]; then
    ci_tools_verify "$row" "$binary" 'the setup-bazel cache' || return 1
  else
    ci_tools_fetch "$row" "$binary" || return 1
  fi
  chmod +x -- "$binary"
}

setup_bazel_install() {
  if [ "$#" -ne 4 ]; then
    echo 'setup-bazel: usage: setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir> <with bazel-diff>' >&2
    return 2
  fi
  local checkout=$1 bin=$2 home=$3 with_bazel_diff=$4
  local machine bazelisk_row bazel_row bazel_diff_row bazel_machine
  local version pinned digest bazelisk_version metadata metadata_stage
  # Keep both reads on the supplied checkout, even when this file was sourced elsewhere.
  local CI_TOOLS_MANIFEST=${CI_TOOLS_MANIFEST:-$checkout/.github/ci-tools.yaml}
  # shellcheck source=.github/scripts/ci-tools.sh
  . "$checkout/.github/scripts/ci-tools.sh" || return 1

  # Literal row assignments keep tool-fallback-row-call-sites.sh's discovery authoritative.
  machine=$(uname -m) || return 1
  case "$machine" in
    x86_64)
      bazelisk_row=bazelisk
      bazel_row=bazel
      bazel_diff_row=bazel-diff
      bazel_machine=x86_64
      ;;
    aarch64 | arm64)
      bazelisk_row=bazelisk-aarch64
      bazel_row=bazel-aarch64
      bazel_diff_row=bazel-diff-aarch64
      bazel_machine=arm64
      ;;
    *)
      echo "::error::setup-bazel: .github/ci-tools.yaml holds no bazelisk or bazel row for a $machine runner" >&2
      return 1
      ;;
  esac
  # Otherwise bazelisk would pass the seeded binary over for another version's download.
  version=$(ci_tools_field "$bazel_row" version) || return 1
  pinned=$(tr -d '[:space:]' < "$checkout/.bazelversion") || return 1
  if [ "$pinned" != "$version" ]; then
    echo "::error::setup-bazel: .bazelversion pins $pinned and the $bazel_row row of .github/ci-tools.yaml is $version; move the two together" >&2
    return 1
  fi
  digest=$(ci_tools_digest "$bazel_row") || return 1
  bazelisk_version=$(ci_tools_field "$bazelisk_row" version) || return 1

  mkdir -p -- "$bin" "$home/downloads/sha256/$digest/bin" \
    "$home/downloads/metadata/bazelbuild" || return 1
  setup_bazel__install_row "$bazelisk_row" "$bin/bazel" || return 1
  setup_bazel__install_row "$bazel_row" "$home/downloads/sha256/$digest/bin/bazel" || return 1
  if [ "$with_bazel_diff" = true ]; then
    setup_bazel__install_row "$bazel_diff_row" "$bin/bazel-diff" || return 1
  fi
  # bazelisk v1.31.0's downloadBazelIfNecessary reads this metadata file for the digest,
  # then downloads/sha256/<digest>/bin/bazel. Seed both so no Bazel download is needed.
  # A concurrent reader must see a complete digest, never an in-place truncation.
  metadata="$home/downloads/metadata/bazelbuild/bazel-$version-linux-$bazel_machine"
  metadata_stage=$(mktemp "$metadata.XXXXXX") || return 1
  if ! printf '%s' "$digest" > "$metadata_stage" ||
    ! mv -fT -- "$metadata_stage" "$metadata"; then
    rm -f -- "$metadata_stage"
    return 1
  fi
  export BAZELISK_HOME="$home"
  # A download bazelisk makes despite the seeded cache must match the same Bazel row.
  export BAZELISK_VERIFY_SHA256="$digest"
  export PATH="$bin:$PATH"
  echo "setup-bazel: bazelisk $bazelisk_version as bazel, Bazel $version from its row"
}
