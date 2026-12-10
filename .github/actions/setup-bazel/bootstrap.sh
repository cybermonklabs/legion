#!/usr/bin/env bash
# Source this file, then call:
#   setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir> <with bazel-diff> <reuse verified cache>
# or its two parts, as .github/actions/setup-bazel does to write its CI files between them:
#   setup_bazel_install_bazel <checkout root> <bin dir> <bazelisk cache dir> <reuse verified cache>
#   setup_bazel_install_diff <bin dir> <reuse verified cache>
# Pass absolute paths to caller-owned directories; with bazel-diff and reuse are true or false.
# With reuse false, every row is fetched on every call and overwrites what an earlier call left,
# as .github/actions/setup-bazel does; with reuse true, a cached executable that matches its row
# is kept and only an absent one is fetched, for a local caller.
# The rows are Linux binaries, so a host whose kernel is not Linux is refused before any fetch.
# The checkout supplies .bazelversion, ci-tools.sh and its manifest. CI_TOOLS_MANIFEST and
# the transport seams of ci-tools.sh remain available for fixture tests.
# Sourcing defines functions only. setup_bazel_install_bazel exports PATH, BAZELISK_HOME and
# BAZELISK_VERIFY_SHA256 in this shell and sets two results: setup_bazel_summary, the versions it
# installed as setup_bazel_install's line says them, and setup_bazel_diff_row, the bazel-diff row
# of this host's machine, which setup_bazel_install_diff installs. None of them changes shell
# options or writes CI files or ~/.bazelrc. The caller checks the return status before using any
# installed tool.

# With reuse, a cached executable must still match its row. A mismatch refuses the bootstrap,
# rather than hiding changed bytes behind a fresh download. Only absent entries are fetched.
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
    echo 'setup-bazel: usage: setup_bazel_install <checkout root> <bin dir> <bazelisk cache dir> <with bazel-diff> <reuse verified cache>' >&2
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
    echo 'setup-bazel: usage: setup_bazel_install_bazel <checkout root> <bin dir> <bazelisk cache dir> <reuse verified cache>' >&2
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
    echo "::error::setup-bazel: the bazelisk, bazel and bazel-diff rows of .github/ci-tools.yaml are Linux binaries, and this host's kernel is $kernel" >&2
    return 1
  fi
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
  # Read each row once in this shell: ci-tools.sh keeps a row it read for the rest of the
  # process, and a read inside a command substitution would be lost with its subshell.
  ci_tools_field "$bazel_row" version >/dev/null || return 1
  # Otherwise bazelisk would pass the seeded binary over for another version's download.
  version=$(ci_tools_field "$bazel_row" version) || return 1
  pinned=$(tr -d '[:space:]' < "$checkout/.bazelversion") || return 1
  if [ "$pinned" != "$version" ]; then
    echo "::error::setup-bazel: .bazelversion pins $pinned and the $bazel_row row of .github/ci-tools.yaml is $version; move the two together" >&2
    return 1
  fi
  digest=$(ci_tools_digest "$bazel_row") || return 1
  ci_tools_field "$bazelisk_row" version >/dev/null || return 1
  bazelisk_version=$(ci_tools_field "$bazelisk_row" version) || return 1

  mkdir -p -- "$bin" "$home/downloads/sha256/$digest/bin" \
    "$home/downloads/metadata/bazelbuild" || return 1
  setup_bazel__install_row "$bazelisk_row" "$bin/bazel" "$reuse" || return 1
  setup_bazel__install_row "$bazel_row" "$home/downloads/sha256/$digest/bin/bazel" "$reuse" || return 1
  # bazelisk v1.31.0's downloadBazelIfNecessary reads this metadata file for the digest,
  # then downloads/sha256/<digest>/bin/bazel. Seed both so no Bazel download is needed.
  # A concurrent reader must see a complete digest, never an in-place truncation. mktemp makes
  # the staged file 0600; the published one is 0644, as a plain write under the runner's umask
  # made it.
  metadata="$home/downloads/metadata/bazelbuild/bazel-$version-linux-$bazel_machine"
  metadata_stage=$(mktemp "$metadata.XXXXXX") || return 1
  if ! printf '%s' "$digest" > "$metadata_stage" || ! chmod 0644 -- "$metadata_stage" ||
    ! mv -fT -- "$metadata_stage" "$metadata"; then
    rm -f -- "$metadata_stage"
    return 1
  fi
  export BAZELISK_HOME="$home"
  # A download bazelisk makes despite the seeded cache must match the same Bazel row.
  export BAZELISK_VERIFY_SHA256="$digest"
  export PATH="$bin:$PATH"
  setup_bazel_summary="bazelisk $bazelisk_version as bazel, Bazel $version from its row"
  setup_bazel_diff_row=$bazel_diff_row
}

setup_bazel_install_diff() {
  if [ "$#" -ne 2 ] || [ -z "${setup_bazel_diff_row:-}" ]; then
    echo 'setup-bazel: usage: setup_bazel_install_diff <bin dir> <reuse verified cache>, after setup_bazel_install_bazel succeeded' >&2
    return 2
  fi
  setup_bazel__install_row "$setup_bazel_diff_row" "$1/bazel-diff" "$2"
}
