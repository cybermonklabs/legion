#!/usr/bin/env bash
# Fetches apt.postgresql.org's signing key through ci-tools.sh's ci_tools_curl (120 s of new
# attempts, 30 s per attempt; permanent 4xx stops after one request), verifies it against
# `packages/daemon/docker/worker.Dockerfile#ARG PGDG_KEY_SHA256`, and only then installs it into
# /etc/apt/keyrings/pgdg.asc. Uses ci_tools__seamed_url (CI_TOOLS_URL_BASE seam for tests).
#
# Run from the repository root: .github/scripts/install-pgdg-key.sh
# CI runs it in ci-job-daemon-go.yaml's "Install PostgreSQL 18 and pgvector" step.
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/ci-tools.sh"

dockerfile=packages/daemon/docker/worker.Dockerfile
sha256=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$dockerfile")
if ! [[ $sha256 =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error file=$dockerfile::$dockerfile holds no ARG PGDG_KEY_SHA256=<64 hex>, the SHA-256 of apt.postgresql.org's signing key (it read '$sha256')" >&2
  exit 1
fi

tmp=$(mktemp)
trap 'rm -f -- "$tmp"' EXIT

url=$(ci_tools__seamed_url "https://www.postgresql.org/media/keys/ACCC4CF8.asc")
if ! ci_tools_curl "$tmp" 30 "$url"; then
  echo "::error file=$dockerfile::apt.postgresql.org's signing key did not download from $url, so nothing is installed" >&2
  exit 1
fi

if ! printf '%s  %s\n' "$sha256" "$tmp" | sha256sum --check --strict; then
  echo "::error file=$dockerfile::apt.postgresql.org's signing key is not the one ARG PGDG_KEY_SHA256 of $dockerfile pins, so apt reads nothing it signs" >&2
  exit 1
fi

sudo install -d -m 0755 /etc/apt/keyrings /etc/postgresql-common
sudo install -m 0644 "$tmp" /etc/apt/keyrings/pgdg.asc
