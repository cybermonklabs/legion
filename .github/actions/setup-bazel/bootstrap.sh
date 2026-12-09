#!/usr/bin/env bash
# Source this file, then call:
#   setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir> <with bazel-diff>
# Pass absolute paths to caller-owned directories; the last argument is true or false.
# It is the one install of bazelisk and Bazel: the first step of .github/actions/setup-bazel and
# bazel/prepush.sh both call it, on Linux (x86_64, aarch64 or arm64) and on Darwin (x86_64,
# aarch64 or arm64). bazel-diff has Linux rows alone, so asking for it on Darwin is refused.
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
  local system machine bazelisk_row bazel_row bazel_diff_row='' bazel_os bazel_machine
  local version pinned digest bazelisk_version metadata metadata_stage
  # Keep both reads on the supplied checkout, even when this file was sourced elsewhere.
  local CI_TOOLS_MANIFEST=${CI_TOOLS_MANIFEST:-$checkout/.github/ci-tools.yaml}
  # shellcheck source=.github/scripts/ci-tools.sh
  . "$checkout/.github/scripts/ci-tools.sh" || return 1

  # The rows by name, one assignment each, so a reader of the manifest finds each row read
  # here (.github/scripts/tool-fallback-row-call-sites.sh, which fails a row nothing reads).
  system=$(uname -s) || return 1
  machine=$(uname -m) || return 1
  case "$system/$machine" in
    Linux/x86_64)
      bazelisk_row=bazelisk
      bazel_row=bazel
      bazel_diff_row=bazel-diff
      bazel_os=linux
      bazel_machine=x86_64
      ;;
    Linux/aarch64 | Linux/arm64)
      bazelisk_row=bazelisk-aarch64
      bazel_row=bazel-aarch64
      bazel_diff_row=bazel-diff-aarch64
      bazel_os=linux
      bazel_machine=arm64
      ;;
    Darwin/x86_64)
      bazelisk_row=bazelisk-darwin
      bazel_row=bazel-darwin
      bazel_os=darwin
      bazel_machine=x86_64
      ;;
    Darwin/aarch64 | Darwin/arm64)
      bazelisk_row=bazelisk-darwin-aarch64
      bazel_row=bazel-darwin-aarch64
      bazel_os=darwin
      bazel_machine=arm64
      ;;
    *)
      echo "::error::setup-bazel: no bazelisk or bazel row for $system on $machine" >&2
      return 1
      ;;
  esac
  if [ "$with_bazel_diff" = true ] && [ -z "$bazel_diff_row" ]; then
    echo "::error::setup-bazel: bazel-diff has no row for $system on $machine" >&2
    return 1
  fi
  # The Bazel bazelisk runs is the one .bazelversion names, read where bazelisk reads it: the
  # checkout's root. The selected row must be that version, or bazelisk would pass the seeded
  # binary over for another version's download (.github/scripts/check-ci-tools.sh refuses
  # that tree too).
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
  # bazelisk v1.31.0's downloadBazelIfNecessary (core/core.go) reads
  # downloads/metadata/bazelbuild/bazel-<version>-<os>-<machine> for that release's digest,
  # then runs downloads/sha256/<digest>/bin/bazel. Seed both so no Bazel download is needed.
  # The staged digest replaces the file in one rename in its own directory, so a concurrent
  # reader sees a complete digest, never an in-place truncation. Darwin's mv has no GNU -T, and
  # mv without it moves a file into a directory of the target's name rather than refusing it,
  # so that move is found after the rename, on every platform, and undone and refused.
  metadata="$home/downloads/metadata/bazelbuild/bazel-$version-$bazel_os-$bazel_machine"
  metadata_stage=$(mktemp "$metadata.XXXXXX") || return 1
  if ! printf '%s' "$digest" > "$metadata_stage" ||
    ! mv -f -- "$metadata_stage" "$metadata"; then
    rm -f -- "$metadata_stage"
    return 1
  fi
  if [ -d "$metadata" ]; then
    rm -f -- "$metadata/${metadata_stage##*/}"
    echo "::error::setup-bazel: $metadata is a directory, and bazelisk reads Bazel $version's digest from a file of that name; remove the directory" >&2
    return 1
  fi
  export BAZELISK_HOME="$home"
  # A download bazelisk makes despite the seeded cache must match the same Bazel row.
  export BAZELISK_VERIFY_SHA256="$digest"
  export PATH="$bin:$PATH"
  echo "setup-bazel: bazelisk $bazelisk_version as bazel, Bazel $version from its row"
}
