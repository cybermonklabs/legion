#!/bin/sh
# The toolchain: every toolchain command runs as the runtime user from the image PATH, with TMPDIR,
# COREPACK_HOME, XDG_CONFIG_HOME, CLOUDSDK_CONFIG and AZURE_CONFIG_DIR in scratch (go, gofmt and
# gopls write Go telemetry counters under the user config directory on every run). `go version`
# alone would pass with a GOROOT go cannot find, so GOROOT must resolve to /opt/go; cgo's default,
# read with CGO_ENABLED removed from the environment, comes only from /opt/go/go.env's line, and so
# does GOPROXY's, through which the warm module cache reaches a role. The cache holds no `@v/list`
# and no `@latest` file, which would answer every version query of every repository with the
# image's pins (the fall-through to proxy.golang.org happens on an error alone), and it is the
# runtime user's and writable, so a role can add a module. Several tools take no --version: gofmt
# formats a line from stdin; pyright answers for pyright-langserver;
# socat answers -V, its version line printed alone; ssh-keygen fingerprints a throwaway key; nc
# takes -h, and is checked under the name the alternatives system installs; dig prints its version
# on stdout; bzip2 writes its version and licence to stderr, kept in a file, so its exit status is
# not hidden by a pipe; busybox's help names its version. yq takes --version, not -v, mikefarah's
# verbose flag. `gcloud --version`, `bq version` and `az version` keep their configuration in
# scratch (`az version` fetches the newest versions on every call: packages/daemon/docker/azure-cli/az
# says when), and the SDK's two installation properties read back through gcloud, from a
# configuration directory that sets neither. agent-browser finds its skill files in its own
# directory's parent. The PostgreSQL sample must preload pg_textsearch, since initdb copies it into
# every cluster that names no preload of its own. legion-testpg runs for real: it initdbs a cluster in
# scratch, starts it, and as the DSN's non-superuser makes a database from template1, checks both
# extensions and the preload, repeats pg_textsearch's CREATE EXTENSION IF NOT EXISTS as a migration
# would, sets session_replication_role to replica (the SET grant `ensure` gives) and names a TOAST
# table (the USAGE grant on pg_toast `ensure` gives template1); then it stops the server, makes its
# log mode 000 as a role that remounts its view of the bound log can, and requires `ensure` to put
# the log back to mode 600 and serve the DSN. corepack's pnpm and yarn are 31-corepack.sh's.
    set -eu; \
    scratch="$(mktemp -d)"; \
    export TMPDIR="$scratch" COREPACK_HOME="$scratch/corepack" XDG_CONFIG_HOME="$scratch/config" \
      CLOUDSDK_CONFIG="$scratch/gcloud" AZURE_CONFIG_DIR="$scratch/azure"; \
    uv --version; uvx --version; node --version; npm --version; npx --version; corepack --version; \
    aws --version; kubectl version --client; yq --version; \
    gcloud --version; bq version; az version; \
    test "$(gcloud config get-value core/custom_ca_certs_file 2>/dev/null)" = /etc/ssl/certs/ca-certificates.crt; \
    test "$(gcloud config get-value component_manager/disable_update_check 2>/dev/null)" = true; \
    go version; goroot="$(go env GOROOT)"; echo "GOROOT: $goroot"; test "$goroot" = /opt/go; gcc --version; \
    test "$(env -u CGO_ENABLED go env CGO_ENABLED)" = 0; \
    test "$(env -u GOPROXY go env GOPROXY)" = 'file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'; \
    modcache=/home/legion/go/pkg/mod/cache/download; \
    test -z "$(find "$modcache" \( -path '*/@v/list' -o -name '@latest' \) -print -quit)"; \
    test "$(stat -c '%U' "$modcache")" = legion; test -w "$modcache"; \
    printf 'go module cache: %s modules\n' "$(find "$modcache" -name '*.zip' | wc -l)"; \
    printf 'package main\n' | gofmt; gopls version; \
    typescript-language-server --version; tsc --version; pyright --version; \
    python3 --version; python3 -c 'import yaml'; curl --version; wget --version; jq --version; chromium --version; \
    test ! -e /usr/bin/chromium; \
    agent-browser --version; ab_core="$(agent-browser skills path core)"; echo "agent-browser skills path core: $ab_core"; \
    test "$ab_core" = /opt/agent-browser/skill-data/core; \
    socat -V > "$scratch/socat-V"; sed -n '/^socat version/p' "$scratch/socat-V"; \
    tmux -V; busybox --help > "$scratch/busybox-help"; sed -n 1p "$scratch/busybox-help"; \
    ssh-keygen -q -t ed25519 -N '' -f "$scratch/probe-key"; ssh-keygen -l -f "$scratch/probe-key.pub"; \
    flock --version; \
    psql --version; redis-cli --version; sqlite3 --version; nc -h; dig -v; unzip -v; \
    xz --version; pigz --version; zstd --version; bzip2 --version 2> "$scratch/bzip2-version" || { cat "$scratch/bzip2-version" >&2; exit 1; }; sed -n 1p "$scratch/bzip2-version"; \
    grep -Fx "shared_preload_libraries = 'pg_textsearch'" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    grep -Fx "pg_textsearch.compress_segments = off" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    legion-testpg check; \
    probe_dsn='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    psql -X -q "$probe_dsn" -c 'set session_replication_role = replica'; \
    psql -X -q "$probe_dsn" -c 'create database probe'; \
    probe_db_dsn='postgres://legion_test@127.0.0.1:5433/probe?sslmode=disable'; \
    psql -X -tAq "$probe_db_dsn" -c "select extname from pg_extension where extname = 'vector'" | grep -qx vector; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show shared_preload_libraries')" = pg_textsearch; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show pg_textsearch.compress_segments')" = off; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select extversion from pg_extension where extname = 'pg_textsearch'")" = 1.5.1; \
    psql -X -q -v ON_ERROR_STOP=1 "$probe_db_dsn" -c 'create extension if not exists pg_textsearch'; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select has_schema_privilege('pg_toast', 'USAGE')")" = t; \
    psql -X -q "$probe_dsn" -c 'drop database probe with (force)'; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    chmod 000 "$scratch/testpg/server.log"; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    test "$(stat -c %a "$scratch/testpg/server.log")" = 600; \
    test "$(psql -X -tAq "$probe_dsn" -c 'select 1')" = 1; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    rm -rf "$scratch"
