#!/usr/bin/env bash
set -euo pipefail

version=2.6.4-legion.1
tag=bazel-remote-v$version
registry=ghcr.io/cybermonklabs/legion/ci
arches=(amd64 arm64)
declare -Ar archives=(
  [amd64]=3d4ca6468ed366a2b088e1c186ff44919cbf40c8919e4e0ce95087e07ec31a10
  [arm64]=cf1ab40e0dd25434a21701fd4dfeab5e780152ac0f6d047bf72b01f794d36e5b
)
declare -Ar binaries=(
  [amd64]=8755b1ed79feff969ce537f1af3dd9c2b1cd76e42ca872af2c4441edef00e67a
  [arm64]=a8680032873844519a71ab980f31e08698c5c5b94ac95294b53bd653244b8e96
)

name() { printf 'bazel-remote-%s-linux-%s\n' "$version" "$1"; }
check() { printf '%s  %s\n' "$1" "$2" | sha256sum --check --strict; }
check_dir() {
  local arch asset
  for arch in "${arches[@]}"; do
    asset=$(name "$arch")
    check "${archives[$arch]}" "$asset.tar.gz"
    check "${binaries[$arch]}" "$asset"
  done
}

prepare() (
  mkdir -- "$2"
  local arch asset
  for arch in "${arches[@]}"; do
    asset=$(name "$arch")
    # Check the reviewed archive before interpreting a single byte of tar data.
    check "${archives[$arch]}" "$1/$asset.tar.gz"
    install -m 0644 -- "$1/$asset.tar.gz" "$2/$asset.tar.gz"
    tar -xOf "$2/$asset.tar.gz" -- "$asset" > "$2/$asset"
    check "${binaries[$arch]}" "$2/$asset"
  done
  cd -- "$2"
  sha256sum -- *.tar.gz > SHA256SUMS
)

install_oras() {
  local file
  file=$(mktemp)
  curl -fsSL --max-time 120 --output "$file" \
    https://github.com/oras-project/oras/releases/download/v1.3.0/oras_1.3.0_linux_amd64.tar.gz
  check 6cdc692f929100feb08aa8de584d02f7bcc30ec7d88bc2adc2054d782db57c64 "$file"
  tar -xOf "$file" -- oras > "$1"
  rm -f -- "$file"
  chmod 0755 -- "$1"
}

reserve() {
  local ref=refs/tags/$tag held direct peeled
  [[ $GITHUB_REPOSITORY == cybermonklabs/legion && $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]]
  [[ $(git rev-parse --verify HEAD) == "$GITHUB_SHA" ]]
  held=$(git ls-remote origin "$ref" "$ref^{}")
  if [[ -z $held ]]; then
    gh api "repos/$GITHUB_REPOSITORY/git/refs" --method POST \
      -f "ref=$ref" -f "sha=$GITHUB_SHA" >/dev/null
    held=$(git ls-remote origin "$ref" "$ref^{}")
  fi
  direct=$(awk -v ref="$ref" '$2 == ref {print $1}' <<< "$held")
  peeled=$(awk -v ref="$ref^{}" '$2 == ref {print $1}' <<< "$held")
  if [[ ! $direct =~ ^[0-9a-f]{40}$ || ${peeled:-$direct} != "$GITHUB_SHA" ]]; then
    printf 'The exact tag %s does not refer to the build source. No assets published.\n' "$tag" >&2
    exit 1
  fi
}

check_manifest() {
  local manifest=$1 arch=$2
  jq -e --arg archive "sha256:${archives[$arch]}" --arg binary "sha256:${binaries[$arch]}" \
    '(.layers | map(.digest) | sort) == ([$archive, $binary] | sort)' <<< "$manifest" >/dev/null
}

mirror() (
  local oras=$2 arch asset ref manifest tags
  cd -- "$1"
  check_dir
  tags=$("$oras" repo tags "$registry")
  # Check every existing tag before sending any bytes. A wrong tag is never replaced.
  for arch in "${arches[@]}"; do
    ref=tool-bazel-remote-$arch-$version-${binaries[$arch]:0:8}
    if grep -Fxq -- "$ref" <<< "$tags"; then
      manifest=$("$oras" manifest fetch "$registry:$ref")
      check_manifest "$manifest" "$arch"
    fi
  done
  for arch in "${arches[@]}"; do
    asset=$(name "$arch")
    ref=tool-bazel-remote-$arch-$version-${binaries[$arch]:0:8}
    if ! grep -Fxq -- "$ref" <<< "$tags"; then
      "$oras" push "$registry:$ref" \
        "$asset:application/octet-stream" "$asset.tar.gz:application/vnd.oci.image.layer.v1.tar+gzip"
    fi
  done
  for arch in "${arches[@]}"; do
    "$oras" blob fetch --descriptor "$registry@sha256:${binaries[$arch]}" >/dev/null
    "$oras" blob fetch --descriptor "$registry@sha256:${archives[$arch]}" >/dev/null
  done
)

read_back() (
  local oras=$1 arch asset read
  read=$(mktemp -d)
  trap 'rm -rf -- "$read"' EXIT
  # The mirror must be readable without the publisher Docker login.
  printf '{"auths":{}}\n' > "$read/auth.json"
  cd -- "$read"
  curl -fsSL --retry 3 --max-time 120 --output SHA256SUMS \
    "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/releases/download/$tag/SHA256SUMS"
  for arch in "${arches[@]}"; do
    printf '%s  %s.tar.gz\n' "${archives[$arch]}" "$(name "$arch")"
  done > expected-sums
  cmp -- expected-sums SHA256SUMS
  for arch in "${arches[@]}"; do
    asset=$(name "$arch")
    curl -fsSL --retry 3 --max-time 120 --output "$asset.tar.gz" \
      "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/releases/download/$tag/$asset.tar.gz"
    check "${archives[$arch]}" "$asset.tar.gz"
    tar -xOf "$asset.tar.gz" -- "$asset" > "$asset"
    check "${binaries[$arch]}" "$asset"
    "$oras" blob fetch --registry-config "$read/auth.json" --output "$asset.mirror" \
      "$registry@sha256:${binaries[$arch]}"
    check "${binaries[$arch]}" "$asset.mirror"
    "$oras" blob fetch --registry-config "$read/auth.json" --output "$asset.mirror.tar.gz" \
      "$registry@sha256:${archives[$arch]}"
    check "${archives[$arch]}" "$asset.mirror.tar.gz"
    for subject in "$asset.tar.gz" "$asset.mirror"; do
      gh attestation verify "$subject" --repo "$GITHUB_REPOSITORY" \
        --signer-workflow "$GITHUB_REPOSITORY/.github/workflows/worker-image.yaml" \
        --cert-identity "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/worker-image.yaml@refs/heads/main" \
        --source-ref refs/heads/main --source-digest "$GITHUB_SHA" --deny-self-hosted-runners
    done
  done
)

case ${1:-} in
  prepare)           [[ $# == 3 ]]; prepare "$2" "$3" ;;
  install-oras)      [[ $# == 2 ]]; install_oras "$2" ;;
  reserve)           [[ $# == 1 ]]; reserve ;;
  mirror)            [[ $# == 3 ]]; mirror "$2" "$3" ;;
  read-back)         [[ $# == 2 ]]; read_back "$2" ;;
  *)                 exit 2 ;;
esac
