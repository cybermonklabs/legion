#!/usr/bin/env bash
# install-postgresql-client.sh: installs postgresql-client-18 from apt.postgresql.org and checks
# that the pg_dump and pg_restore in /usr/lib/postgresql/18/bin each print 18. Run from the
# repository root, on an Ubuntu runner with sudo: .github/scripts/install-postgresql-client.sh
#
# internal/dispatch/api's TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce dumps a
# database of the job's Postgres service with pg_dump -Fc and restores it with pg_restore, and fails
# where neither PATH nor a /usr/lib/postgresql/<major>/bin directory gives both of the service's
# major or later, since pg_dump N dumps servers up to N (packages/envoy/deploy/scripts/autodeploy.sh).
# The service is PostgreSQL 18 (the pgvector-textsearch row of .github/ci-images.yaml), and the
# runner image's own client is older: PATH gives pg_dump 16 after postgresql-client-18 installs,
# since postgresql-common's pg_wrapper, which /usr/bin/pg_dump is, runs the image's own client 16.
# The test takes the two from /usr/lib/postgresql/18/bin where PATH's are older
# (requireR3RestoreTools), so the check that the two there each print 18 is this script's verdict
# that the test runs those.
#
# It holds apt.postgresql.org's signing key to the SHA-256 the worker image pins, read from
# `packages/daemon/docker/worker.Dockerfile#ARG PGDG_KEY_SHA256`, before apt reads one index that
# key signs, and writes the source list itself. ci-leg.sh prepare runs it where the leg's part holds
# //packages/envoy/internal/dispatch/api:api_group2_test, the target whose group of
# packages/envoy/internal/dispatch/api/test_groups.bzl holds the test, within 5 minutes.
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
    echo "::error::/usr/lib/postgresql/18/bin/$tool is '$version', not 18, the major of the service the API's restore test dumps" >&2
    exit 1
  fi
done
