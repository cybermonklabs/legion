#!/usr/bin/env bash
# Install PostgreSQL 18's server programs, initdb and postgres, from apt.postgresql.org, for the
# servers of their own that the tests of packages/envoy/internal/cipher/store/storetest start
# (ownServer). Run from the repository root with STORETEST_POSTGRES_BIN set. It takes no argument.
#
# The runner image carries PostgreSQL 16, below the floor of 17 that storetest's serverFloor holds,
# and Ubuntu noble carries no later major. The script holds apt.postgresql.org's signing key to the
# SHA-256 that ARG PGDG_KEY_SHA256 of packages/daemon/docker/worker.Dockerfile pins before apt
# reads one index the key signs, and writes the source list itself. It sets
# create_main_cluster = false before the install, so apt creates and starts no cluster, which would
# take a port beside the job's Postgres services. It installs postgresql-18 with no recommended
# package and builds no extension. Leg 2 sets STORETEST_POSTGRES_BIN to /usr/lib/postgresql/18/bin
# for this script and the native tests. The script checks that both programs there print 18.
# The tests select only that directory and refuse an invalid pair without discovery fallback.
# This script changes no PATH and writes nothing a later step inherits.
set -euo pipefail

bin=${STORETEST_POSTGRES_BIN:?set STORETEST_POSTGRES_BIN to the installed PostgreSQL 18 server directory}

dockerfile=packages/daemon/docker/worker.Dockerfile
sha256=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$dockerfile")
if ! [[ $sha256 =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error file=$dockerfile::$dockerfile holds no ARG PGDG_KEY_SHA256=<64 hex>, the SHA-256 of apt.postgresql.org's signing key (it read '$sha256')" >&2
  exit 1
fi
sudo install -d -m 0755 /etc/apt/keyrings /etc/postgresql-common
sudo curl -fsSL --retry 3 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
if ! echo "$sha256  /etc/apt/keyrings/pgdg.asc" | sha256sum --check --strict; then
  echo "::error file=$dockerfile::apt.postgresql.org's signing key is not the one ARG PGDG_KEY_SHA256 of $dockerfile pins, so apt reads nothing it signs" >&2
  exit 1
fi
echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" | sudo tee /etc/apt/sources.list.d/pgdg.list
echo 'create_main_cluster = false' | sudo tee -a /etc/postgresql-common/createcluster.conf
sudo apt-get update
sudo apt-get install -y --no-install-recommends postgresql-18
for program in initdb postgres; do
  version=$("$bin/$program" --version)
  echo "$version"
  if ! [[ $version =~ \(PostgreSQL\)\ 18\. ]]; then
    echo "::error::$bin/$program is '$version', not 18, the major this step installs for storetest's own servers" >&2
    exit 1
  fi
done
