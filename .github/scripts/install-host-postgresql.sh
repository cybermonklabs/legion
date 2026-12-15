#!/usr/bin/env bash
# Installs the host PostgreSQL 18, pgvector and pg_textsearch that the launcher's TestPGDisk tests
# run, as the test-x86_64 step "Install PostgreSQL 18, pgvector and pg_textsearch" does
# (.github/workflows/ci.yaml), from the repository's root on an Ubuntu runner with sudo.
#
# PostgreSQL 18 and pgvector come from apt.postgresql.org, whose signing key must be the one
# packages/daemon/docker/worker.Dockerfile pins (ARG PGDG_KEY_SHA256). pg_textsearch is built at
# the commit the same file pins (ARG PG_TEXTSEARCH_COMMIT), against the server headers of the
# installed PostgreSQL version and without LLVM, then installed; packages/daemon/docker/legion-testpg
# check is the final check. Why it avoids the LLVM dependency chain:
# .github/ci-notes/ci-job-daemon-go.md#why-the-postgresql-installer-avoids-the-llvm-dependency-chain
#
# Exits non-zero, with an ::error naming the Dockerfile, when a pin is missing or malformed or the
# key is not the pinned one, and with the failing command's status otherwise.
set -euo pipefail

dockerfile=packages/daemon/docker/worker.Dockerfile
sha256=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$dockerfile")
[[ $sha256 =~ ^[0-9a-f]{64}$ ]] || { echo "::error file=$dockerfile::$dockerfile holds no ARG PGDG_KEY_SHA256=<64 hex> (it read '$sha256')" >&2; exit 1; }
textsearch_commit=$(sed -n 's/^ARG PG_TEXTSEARCH_COMMIT=//p' "$dockerfile")
[[ $textsearch_commit =~ ^[0-9a-fA-F]{40}$ ]] || { echo "::error file=$dockerfile::$dockerfile holds no ARG PG_TEXTSEARCH_COMMIT=<40 hex> (it read '$textsearch_commit')" >&2; exit 1; }

sudo install -d -m 0755 /etc/apt/keyrings /etc/postgresql-common
sudo curl -fsSL --retry 3 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
echo "$sha256  /etc/apt/keyrings/pgdg.asc" | sha256sum --check --strict || { echo "::error file=$dockerfile::apt.postgresql.org's signing key is not the one ARG PGDG_KEY_SHA256 pins" >&2; exit 1; }
echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" | sudo tee /etc/apt/sources.list.d/pgdg.list
echo 'create_main_cluster = false' | sudo tee -a /etc/postgresql-common/createcluster.conf
sudo apt-get update
sudo apt-get install -y --no-install-recommends postgresql-18 postgresql-18-pgvector libpq-dev build-essential

source_dir=$(mktemp -d)
trap 'rm -rf -- "$source_dir"' EXIT
(
  cd "$source_dir"
  apt-get download "postgresql-server-dev-18=$(dpkg-query -W -f='${Version}' postgresql-18)"
  dpkg-deb --extract postgresql-server-dev-18_*.deb "$source_dir/headers"
  git init
  git fetch --depth 1 https://github.com/timescale/pg_textsearch.git "$textsearch_commit"
  git checkout --detach FETCH_HEAD
  # The build directory is random, and Debian's CFLAGS hold -g, so the debug info would record it
  # and pg_textsearch.so's bytes would differ on every run; LEGION_RUNNER_TOOLS hashes them
  # (.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence). The prefix map
  # keeps the debug info and drops the directory's name.
  prefix_map="-ffile-prefix-map=$source_dir=."
  make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no includedir_server="$source_dir/headers/usr/include/postgresql/18/server" COPT="$prefix_map"
  sudo make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no includedir_server="$source_dir/headers/usr/include/postgresql/18/server" COPT="$prefix_map" install
)
bash packages/daemon/docker/legion-testpg check
