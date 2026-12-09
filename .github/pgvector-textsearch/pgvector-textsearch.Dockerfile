# The pinned pgvector image with pg_textsearch 1.5.1 preloaded: the Postgres of every CI service
# and test container (.github/ci-images.yaml's pgvector-textsearch row).
# Native candidates build both architectures before merge; pgvector-textsearch-publish.yaml
# calls ci-image-build.yaml to publish from main. Each FROM resolves the pinned index natively.
#
# The builder contains the toolchain. The final image keeps only the base, the extension
# files, their license and the preload setting. initdb copies postgresql.conf.sample into each
# new cluster. A server that overrides shared_preload_libraries with `-c` must include
# pg_textsearch.
#
# The commit below is packages/daemon/docker/worker.Dockerfile's ARG PG_TEXTSEARCH_COMMIT copied
# across, as .github/docker/browser.Dockerfile holds it too.

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 AS builder

# Original compiler archives retain their maintainer scripts. Apt reads no upstream sources
# or indexes, and BuildKit gives the install and compile no network.
# Extract the exact server headers instead of installing the development package's LLVM closure.
ARG DEBIAN_FRONTEND=noninteractive
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
WORKDIR /src/pg_textsearch
RUN --network=none --mount=type=bind,from=pgvector_textsearch_inputs,source=.,target=/tmp/pgvector-textsearch-inputs \
    set -eux; \
    cd /tmp/pgvector-textsearch-inputs; \
    test ! -s manifest.sha256; \
    sha256sum --check --strict build-manifest.sha256; \
    printf '%s  %s\n' "$PGDG_KEY_SHA256" apt.postgresql.org.asc | sha256sum --check --strict; \
    printf '%s  %s\n' 445a546810cbc17e15d05ff8a391f1b693eab382a2ef6efbf72e1c37fa0c48d0 \
      "sources/pg_textsearch-${PG_TEXTSEARCH_COMMIT}.tar.gz" | sha256sum --check --strict; \
    test "$(dpkg-deb --field headers-deb/postgresql-server-dev-18_*.deb Version)" = "$PG_VERSION"; \
    install -d /tmp/empty-lists/partial /tmp/pg-headers; \
    apt-get install -y --no-install-recommends \
      -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=- \
      -o Dir::State::Lists=/tmp/empty-lists /tmp/pgvector-textsearch-inputs/build-debs/*.deb; \
    dpkg-deb --extract headers-deb/postgresql-server-dev-18_*.deb /tmp/pg-headers; \
    tar -xzf "sources/pg_textsearch-${PG_TEXTSEARCH_COMMIT}.tar.gz" \
      -C /src/pg_textsearch --strip-components=1; \
    cd /src/pg_textsearch; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
      includedir_server=/tmp/pg-headers/usr/include/postgresql/18/server; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
      includedir_server=/tmp/pg-headers/usr/include/postgresql/18/server install DESTDIR=/install

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11

COPY --from=builder /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=builder /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
# The PostgreSQL License asks that its notice go with every copy; this image is public.
COPY --from=builder /src/pg_textsearch/LICENSE /usr/share/doc/pg_textsearch/copyright

# initdb copies this sample into each new cluster. Appending follows the base image's symlink.
RUN --network=none <<'SH'
set -eu
sample=/usr/share/postgresql/18/postgresql.conf.sample
preload="shared_preload_libraries = 'pg_textsearch'"
printf '\n%s\n' "$preload" >> "$sample"

grep -Eq "^default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*$" /usr/share/postgresql/18/extension/pg_textsearch.control \
    || { echo 'pg_textsearch.control: expected default_version 1.5.1' >&2; exit 1; }
test -f /usr/lib/postgresql/18/lib/pg_textsearch.so \
    || { echo 'pg_textsearch.so: missing from pkglibdir' >&2; exit 1; }
grep -Fxq "$preload" "$sample" \
    || { echo 'postgresql.conf.sample: missing pg_textsearch in shared_preload_libraries' >&2; exit 1; }

scratch=$(mktemp -d)
trap 'gosu postgres pg_ctl -D "$scratch/data" -m immediate -w stop >/dev/null 2>&1 || true; rm -rf "$scratch"' EXIT
chown postgres:postgres "$scratch"
gosu postgres initdb -D "$scratch/data"
# Do not override shared_preload_libraries: the smoke test must read the copied sample.
gosu postgres pg_ctl -D "$scratch/data" -l "$scratch/postgres.log" -o "-c listen_addresses='' -k $scratch" -w start \
    || { cat "$scratch/postgres.log" || true; echo 'pg_textsearch: PostgreSQL failed to start' >&2; exit 1; }
query() {
    gosu postgres psql -XAt -v ON_ERROR_STOP=1 -h "$scratch" -d postgres -c "$1"
}
loaded=$(query 'SHOW shared_preload_libraries')
[ "$loaded" = pg_textsearch ] \
    || { echo "shared_preload_libraries: expected pg_textsearch, got '$loaded'" >&2; exit 1; }
version=$(query "SELECT default_version FROM pg_available_extensions WHERE name = 'pg_textsearch'")
[ "$version" = 1.5.1 ] \
    || { echo "pg_available_extensions: expected pg_textsearch 1.5.1, got '$version'" >&2; exit 1; }
query 'CREATE EXTENSION pg_textsearch'
gosu postgres pg_ctl -D "$scratch/data" -m fast -w stop
rm -rf "$scratch"
trap - EXIT
SH
