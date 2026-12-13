#!/usr/bin/env bash
# Source this file, then call setup_bazel_install <checkout> <bin> <bazelisk cache> <with diff> <reuse>.
# The split calls let the action keep its Go exports before an optional diff download fails.
setup_bazel__install_row() {
  local row=$1 binary=$2 reuse=$3
  if [ "$reuse" = true ] && { [ -e "$binary" ] || [ -L "$binary" ]; }; then
    ci_tools_verify "$row" "$binary" 'the setup-bazel cache' || return 1
  else
    ci_tools_fetch "$row" "$binary" || return 1
  fi
  chmod +x -- "$binary"
}

setup_bazel_install() {
  if [ "$#" -ne 5 ]; then
    echo 'setup-bazel: usage: setup_bazel_install <checkout> <bin> <bazelisk cache> <with diff> <reuse>' >&2
    return 2
  fi
  setup_bazel_install_bazel "$1" "$2" "$3" "$5" || return 1
  if [ "$4" = true ]; then
    setup_bazel_install_diff "$2" "$5" || return 1
  fi
  echo "setup-bazel: $setup_bazel_summary"
}

setup_bazel_install_bazel() {
  if [ "$#" -ne 4 ]; then
    echo 'setup-bazel: usage: setup_bazel_install_bazel <checkout> <bin> <bazelisk cache> <reuse>' >&2
    return 2
  fi
  local checkout=$1 bin=$2 home=$3 reuse=$4
  local kernel machine bazelisk_row bazel_row bazel_diff_row bazel_machine
  local version pinned digest bazelisk_version metadata metadata_stage
  setup_bazel_summary=''
  setup_bazel_diff_row=''
  # shellcheck source=.github/scripts/ci-tools.sh
  . "$checkout/.github/scripts/ci-tools.sh" || return 1
  kernel=$(uname -s) || return 1
  if [ "$kernel" != Linux ]; then
    echo "::error::setup-bazel: the bazelisk, bazel and bazel-diff rows are Linux binaries, and this host's kernel is $kernel" >&2
    return 1
  fi
  # The tool-row census reads literal assignments from the installer.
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
  # ci-tools caches a row in the calling shell, not a command-substitution subshell.
  ci_tools_field "$bazel_row" version >/dev/null || return 1
  version=$(ci_tools_field "$bazel_row" version) || return 1
  pinned=$(tr -d '[:space:]' < "$checkout/.bazelversion") || return 1
  if [ "$pinned" != "$version" ]; then
    echo "::error::setup-bazel: .bazelversion pins $pinned and the $bazel_row row of .github/ci-tools.yaml is $version; move the two together" >&2
    return 1
  fi
  digest=$(ci_tools_digest "$bazel_row") || return 1
  ci_tools_field "$bazelisk_row" version >/dev/null || return 1
  bazelisk_version=$(ci_tools_field "$bazelisk_row" version) || return 1
  mkdir -p -- "$bin" "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild" || return 1
  setup_bazel__install_row "$bazelisk_row" "$bin/bazel" "$reuse" || return 1
  setup_bazel__install_row "$bazel_row" "$home/downloads/sha256/$digest/bin/bazel" "$reuse" || return 1
  # Atomic publication keeps an existing reader on its complete old inode.
  metadata="$home/downloads/metadata/bazelbuild/bazel-$version-linux-$bazel_machine"
  metadata_stage=$(mktemp "$metadata.XXXXXX") || return 1
  if ! printf '%s' "$digest" > "$metadata_stage" || ! chmod 0644 -- "$metadata_stage" ||
    ! mv -fT -- "$metadata_stage" "$metadata"; then
    rm -f -- "$metadata_stage"
    return 1
  fi
  export BAZELISK_HOME="$home" BAZELISK_VERIFY_SHA256="$digest" PATH="$bin:$PATH"
  setup_bazel_summary="bazelisk $bazelisk_version as bazel, Bazel $version from its row"
  setup_bazel_diff_row=$bazel_diff_row
}

setup_bazel_install_diff() {
  if [ "$#" -ne 2 ] || [ -z "${setup_bazel_diff_row:-}" ]; then
    echo 'setup-bazel: setup_bazel_install_diff <bin> <reuse> requires a successful setup_bazel_install_bazel' >&2
    return 2
  fi
  setup_bazel__install_row "$setup_bazel_diff_row" "$1/bazel-diff" "$2"
}
