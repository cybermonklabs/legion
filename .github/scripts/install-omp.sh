#!/usr/bin/env bash
# Installs the Oh My Pi build .omp-pin pins (`github:<owner>/<repo>@<version>`), held to
# `packages/daemon/docker/worker.Dockerfile#ARG OMP_SHA256`, and exports LEGION_TEST_OMP via
# $GITHUB_ENV. Fetches through ci-tools.sh's ci_tools_curl (120 s of new attempts, 60 s per
# attempt; permanent 4xx stops after one request; wrong digest refuses after one download)
# and ci_tools_github_url (CI_TOOLS_GITHUB_BASE seam for tests).
#
# Run from the repository root: .github/scripts/install-omp.sh
# CI runs it through .github/actions/install-omp.
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/ci-tools.sh"

dockerfile=packages/daemon/docker/worker.Dockerfile
pin=$(<.omp-pin)
# Each part of the pin — owner, repository, version — is one or more of [A-Za-z0-9._-] and
# holds no `..`, so no part can be a path of its own or climb out of the one it stands in.
part='[A-Za-z0-9._-]+'
if ! [[ $pin =~ ^github:($part)/($part)@($part)$ ]] || [[ $pin == *..* ]]; then
  echo "::error file=.omp-pin::install-omp: .omp-pin holds '$pin', which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..', so no release archive can be named" >&2
  exit 1
fi
owner=${BASH_REMATCH[1]}
repo=${BASH_REMATCH[2]}
tag=v${BASH_REMATCH[3]}
digest=$(sed -n 's/^ARG OMP_SHA256=//p' "$dockerfile")
if ! [[ $digest =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error file=$dockerfile::install-omp: $dockerfile holds no ARG OMP_SHA256=<64 hex>, the sha256 of the archive $pin names (it read '$digest')" >&2
  exit 1
fi
dir="$RUNNER_TEMP/omp"
archive="$RUNNER_TEMP/omp.tar.gz"
rm -rf "$dir" "$archive"
mkdir -p "$dir"
started=$(date +%s)
url=$(ci_tools_github_url "https://github.com/${owner}/${repo}/releases/download/${tag}/omp-${tag}-linux-x64.tar.gz")
if ! ci_tools_curl "$archive" 60 "$url"; then
  echo "::error::install-omp: the release archive of $pin did not download, so nothing is installed" >&2
  rm -f "$archive"
  exit 1
fi
got=$(sha256sum "$archive")
got=${got%% *}
if [ "$got" != "$digest" ]; then
  echo "::error file=$dockerfile::install-omp: the archive of $pin has sha256 $got, and ARG OMP_SHA256 of $dockerfile pins $digest, so it is refused and nothing is installed" >&2
  rm -f "$archive"
  exit 1
fi
tar -xzf "$archive" -C "$dir" --strip-components=1 --no-same-owner
rm -f "$archive"
omp="$dir/bin/omp"
"$omp" --version
echo "installed $pin (sha256 $got) in $(($(date +%s) - started))s"
echo "LEGION_TEST_OMP=$omp" >> "$GITHUB_ENV"
