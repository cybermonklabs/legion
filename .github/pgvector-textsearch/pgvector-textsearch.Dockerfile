# The pinned pgvector image with pg_textsearch 1.5.1 preloaded: the Postgres of every CI service
# and test container (.github/ci-images.yaml's pgvector-textsearch row). The
# pgvector-textsearch-image job of image-publish.yaml calls ci-image-build.yaml to publish it, for
# linux/amd64 and linux/arm64, since CI's jobs run on runners of both. The base is a
# multi-platform index, so each FROM below resolves to the base of the platform the leg builds.
#
# The builder contains the toolchain. The final image keeps only the base, the extension
# files, their license and the preload setting. initdb copies postgresql.conf.sample into each
# new cluster. A server that overrides shared_preload_libraries with `-c` must include
# pg_textsearch.
#
# Every RUN runs with no network: the builder installs the archives of apt/builder.<arch>.lock and
# compiles the pg_textsearch source archive sources.lock names, files that
# .github/workflows/ci-image-build.yaml prepares and checks against their SHA-256 before the build,
# and that each RUN checks again. A locked set takes no Debian or PGDG fix until it is relocked, and
# the weekly relock covers no CI recipe: relock it in a pull request, on a runner of each
# architecture, by deleting apt/builder.<arch>.lock and running `.github/scripts/apt-lock.sh` in the
# request's own base, with the checkout read-only at /src, and PGDG's signing key and the host's CA
# bundle mounted, since the base has no curl and no ca-certificates:
#   docker run --rm --platform linux/<arch> -v "$PWD:/src:ro" \
#     -v "$PWD/.github/pgvector-textsearch/apt:/out" -v <ACCC4CF8.asc>:/etc/apt/keyrings/pgdg.asc:ro \
#     -v /etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro \
#     ghcr.io/cybermonklabs/legion/ci@<linux/<arch> digest of the base's index> \
#     sh /src/.github/scripts/apt-lock.sh /src/.github/pgvector-textsearch/apt/builder.request \
#     <arch> <index digest> <linux/<arch> digest> /out
# then commit the lock it writes and publish the image (.github/ci-images.yaml's header).
#
# The commit of sources.lock's archive is packages/daemon/docker/worker.Dockerfile's
# ARG PG_TEXTSEARCH_COMMIT copied across, as .github/docker/browser.Dockerfile holds it too.

# The prepared files and the installer of the build's own checkout: ci-image-build.yaml's build
# step passes them as the build context of this name, which replaces this empty stage.
FROM scratch AS image-inputs

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 AS builder

# The C toolchain and the server headers at the base server's own version (apt/builder.request
# says why); with_llvm=no below skips PGXS's clang bitcode.
RUN --network=none \
    --mount=type=bind,from=image-inputs,target=/image-inputs \
    --mount=type=bind,source=apt,target=/apt-locks \
    sh /image-inputs/apt-install-locked.sh --offline /image-inputs /apt-locks builder

WORKDIR /src/pg_textsearch
# v1.5.1: the archive of the commit its annotated tag points to, so a moved tag cannot change the
# source.
RUN --network=none \
    --mount=type=bind,from=image-inputs,target=/image-inputs \
    --mount=type=bind,source=sources.lock,target=/sources.lock \
    set -eu; \
    . /image-inputs/apt-lock-lib.sh; \
    rows=$(apt_source_rows /sources.lock); \
    printf '%s\n' "$rows" | awk '{ print $1, $2 }' | apt_check_files /image-inputs; \
    tar -xzf /image-inputs/pg_textsearch-fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz --strip-components=1; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config install with_llvm=no DESTDIR=/install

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
