#!/usr/bin/env bash
# Install PostgreSQL 18's native pg_dump and pg_restore from apt.postgresql.org. Read the SHA-256
# of its signing key from packages/daemon/docker/worker.Dockerfile's ARG PGDG_KEY_SHA256, verify
# the fetched key before apt reads any index it signs, and write the source list explicitly.
# Check both clients in /usr/lib/postgresql/18/bin print 18: the tests take that pair where PATH's
# pg_wrapper runs the runner image's older client. No PostgreSQL server is installed here.
set -euo pipefail

dockerfile=packages/daemon/docker/worker.Dockerfile
sha256=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$dockerfile")
if ! [[ $sha256 =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error file=$dockerfile::$dockerfile holds no ARG PGDG_KEY_SHA256=<64 hex>, the SHA-256 of apt.postgresql.org's signing key (it read '$sha256')" >&2
  exit 1
fi
sudo install -d -m 0755 /etc/apt/keyrings
sudo curl -fsSL --retry 3 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
if ! echo "$sha256  /etc/apt/keyrings/pgdg.asc" | sha256sum --check --strict; then
  echo "::error file=$dockerfile::apt.postgresql.org's signing key is not the one ARG PGDG_KEY_SHA256 of $dockerfile pins, so apt reads nothing it signs" >&2
  exit 1
fi
echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" | sudo tee /etc/apt/sources.list.d/pgdg.list
sudo apt-get update
sudo apt-get install -y --no-install-recommends postgresql-client-18
for tool in pg_dump pg_restore; do
  version=$("/usr/lib/postgresql/18/bin/$tool" --version)
  echo "$version"
  if ! [[ $version =~ \(PostgreSQL\)\ 18\. ]]; then
    echo "::error::/usr/lib/postgresql/18/bin/$tool is '$version', not 18, the major of the service the restore tests dump" >&2
    exit 1
  fi
done
