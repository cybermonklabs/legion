# The pinned pgvector image with pg_textsearch 1.5.1 preloaded: the Postgres of every CI service
# and test container (.github/ci-images.yaml's pgvector-textsearch row). The
# pgvector-textsearch-image job in ci.yaml calls ci-image-build.yaml to publish it, for linux/amd64
# and linux/arm64, since CI's jobs run on runners of both. The base is a multi-platform index,
# so each FROM below resolves to the base of the platform the leg builds.
#
# The builder contains the toolchain. The final image keeps only the base, the extension
# files, their license and the preload setting. initdb copies postgresql.conf.sample into each
# new cluster. A server that overrides shared_preload_libraries with `-c` must include
# pg_textsearch.
#
# The commit below is packages/daemon/docker/worker.Dockerfile's ARG PG_TEXTSEARCH_COMMIT copied
# across, as .github/docker/browser.Dockerfile holds it too.

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11 AS builder

# The base's pgdg source provides postgresql-server-dev-18; with_llvm=no skips PGXS's clang bitcode.
# The headers are the base server's own version ($PG_VERSION): a module built against an older
# minor release works on a newer server, not the reverse. When pgdg drops that version, this build
# fails and the base row moves.
# The index read and the package set retry through the inline retry() of
# packages/daemon/docker/worker.Dockerfile's paragraph THE INLINE retry(), on the bounds
# .github/docker/browser.Dockerfile gives the same reads: 120 s for the index read and 300 s for
# the package set. The index read carries `-o APT::Update::Error-Mode=any`, so a failed index read
# fails the attempt instead of warning past it, and both apt calls carry `-o Debug::pkgAcquire::Worker=1`,
# whose line for each failed URL holds its status (worker.Dockerfile's paragraph on apt-get update
# says why). `rm -rf` fetches nothing and stays bare.
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 build-essential postgresql-server-dev-18="$PG_VERSION" git ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src/pg_textsearch
# v1.5.1, the commit its annotated tag points to. Fetch the commit directly so a moved tag cannot
# change the source. The fetch retries as browser.Dockerfile's fetch of the same commit does, under
# its 60 s bound; checkout and compilation stay outside the retry.
RUN permanent='^fatal: repository [^ ]+ not found$|^fatal: unable to access [^ ]+: The requested URL returned error: (401|403|404|410)$|^fatal: (Authentication failed for|could not read (Username|Password) for) |^fatal: remote error: upload-pack: not our ref [0-9a-f]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && git init \
    && retry 60 "pg_textsearch source" git fetch --depth 1 https://github.com/timescale/pg_textsearch.git fa142d049d08eac45a263f5abc250c8877ae076e \
    && git checkout --detach FETCH_HEAD \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config install with_llvm=no DESTDIR=/install

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11

COPY --from=builder /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=builder /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
# The PostgreSQL License asks that its notice go with every copy; this image is public.
COPY --from=builder /src/pg_textsearch/LICENSE /usr/share/doc/pg_textsearch/copyright

# initdb copies this sample into each new cluster. Appending follows the base image's symlink.
RUN <<'SH'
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
