#!/usr/bin/env bash
set -euo pipefail
# Read the proposed pins as data with the target's loader. For a Bazel upgrade, verify
# the pinned bytes against the release publisher before inventory reads the new graph.
source "$GITHUB_WORKSPACE/.github/scripts/ci-tools.sh"
reader="$GITHUB_WORKSPACE/.github/actions/setup-bazel"
target_bazel="$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin/bazel"
binary=$target_bazel
export PYTHONSAFEPATH=1
if ! cmp -s .bazelversion "$GITHUB_WORKSPACE/.bazelversion" ||
   ! cmp -s .github/ci-tools.yaml "$GITHUB_WORKSPACE/.github/ci-tools.yaml"; then
  export CI_TOOLS_MANIFEST="$PWD/.github/ci-tools.yaml"
  case "$(uname -m)" in
    x86_64) row=bazel; machine=x86_64 ;;
    aarch64 | arm64) row=bazel-aarch64; machine=arm64 ;;
    *) echo '::error::No Bazel pin for this runner architecture.'; exit 1 ;;
  esac
  version=$(ci_tools_field "$row" version)
  if [[ ! "$version" =~ ^[0-9][A-Za-z0-9._-]*$ || "$version" != "$(tr -d '[:space:]' < .bazelversion)" ]]; then
    echo '::error::The pull request must pin the same Bazel version in .bazelversion and .github/ci-tools.yaml.'
    exit 1
  fi
  digest=$(ci_tools_digest "$row")
  [[ "$digest" =~ ^[a-f0-9]{64}$ ]]
  binary="$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel"
  mkdir -p "$(dirname "$binary")"
  if [[ "$version" != "$USE_BAZEL_VERSION" || "$digest" != "$BAZELISK_VERIFY_SHA256" ]]; then
    asset="bazel-$version-linux-$machine"
    release="$(curl --fail --silent --show-error --location --max-time 30 \
      "https://releases.bazel.build/$version/release/$asset.sha256")"
    if [[ "${release%%[[:space:]]*}" != "$digest" ]]; then
      echo '::error::The proposed Bazel checksum does not match the official release.'
      exit 1
    fi
    ci_tools_fetch "$row" "$binary"
    chmod +x "$binary"
  fi
  [[ "$(sha256sum "$binary" | cut -d' ' -f1)" == "$digest" ]]
fi
[[ -x "$target_bazel" && -x "$binary" ]]
printf 'BAZEL=%s\nLEGION_TARGET_BAZEL=%s\n' "$binary" "$target_bazel" >> "$GITHUB_ENV"
head_go=$(bash "$reader/go-version.sh" "$PWD/go.work")
target_go=$(bash "$reader/go-version.sh")
if [[ "$head_go" != "$target_go" ]]; then
  printf 'LEGION_BUILD_GO_VERSION=%s\n' "$head_go" >> "$GITHUB_ENV"
fi
