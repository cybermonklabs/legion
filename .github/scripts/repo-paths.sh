#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

repository=${GITHUB_REPOSITORY:-cybermonklabs/legion}
if [[ ! $repository =~ ^[^/[:space:]]+/[^/[:space:]]+$ ]]; then
  echo "repo-paths.sh: GITHUB_REPOSITORY is '$repository', which is not <owner>/<name>" >&2
  exit 1
fi
owner=${repository%%/*}
name=${repository#*/}

keys=(
  worker_image
  envoy_image
  frontdoor_tailscale_image
  plugin_download_url
  repository_url
  docs_site
  docs_base
  docs_edit_base
)
# shellcheck disable=SC2016 # the literal ${VERSION} is Pulumi's placeholder, substituted by Pulumi
values=(
  "ghcr.io/${repository}-worker"
  "ghcr.io/${repository}/envoy"
  "ghcr.io/${repository}/frontdoor-tailscale"
  "https://github.com/${repository}/releases/download/envoy-infra-v"'${VERSION}'
  "https://github.com/${repository}"
  "https://${owner,,}.github.io"
  "/${name}"
  "https://github.com/${repository}/edit/main/docs/site/"
)

if [ $# -gt 1 ]; then
  echo "repo-paths.sh: takes one key or none, got $#: $*" >&2
  echo "repo-paths.sh: known keys: ${keys[*]}" >&2
  exit 1
fi

if [ $# -eq 1 ]; then
  for index in "${!keys[@]}"; do
    if [ "${keys[index]}" = "$1" ]; then
      printf '%s\n' "${values[index]}"
      exit 0
    fi
  done
  echo "repo-paths.sh: unknown key '$1'" >&2
  echo "repo-paths.sh: known keys: ${keys[*]}" >&2
  exit 1
fi

for index in "${!keys[@]}"; do
  printf '%s=%s\n' "${keys[index]}" "${values[index]}"
done
