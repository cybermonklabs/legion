#!/usr/bin/env bash
# usage: postgres18.sh <dest> <checkout>: the PostgreSQL 18 tree of bazel/postgres/extensions.bzl, by its own checksums
set -Eeuo pipefail
dest=$1 pins=$2/bazel/postgres/extensions.bzl
pin() { sed -n '/"x86_64": struct(/,/^    ),/p' "$pins" | sed -n "s/^ *$1 = \"\([0-9a-f]\{64\}\)\",$/\1/p"; }
version=$(grep -oE '18\.[0-9]+\.[0-9]+' "$pins" | sort -u); [ "$(wc -w <<<"$version")" = 1 ] || { echo "extensions.bzl names no one PostgreSQL 18 version: $version" >&2; exit 1; }
base=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p
get() {
  [[ $3 =~ ^[0-9a-f]{64}$ ]] || { echo "no checksum for $1" >&2; exit 1; }
  curl -fsSL --retry 3 --max-time 180 -o "$dest/$1" "$2"
  echo "$3  $dest/$1" | sha256sum -c -
}
mkdir -p "$dest"
get postgresql.tar.gz "https://github.com/theseus-rs/postgresql-binaries/releases/download/$version/postgresql-$version-x86_64-unknown-linux-gnu.tar.gz" "$(pin postgresql_sha256)"
get pgvector.deb "$base/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb" "$(pin pgvector_sha256)"
get textsearch.deb "$base/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb" "$(pin pg_textsearch_sha256)"
tar -xzf "$dest/postgresql.tar.gz" -C "$dest" --strip-components=1
for deb in pgvector textsearch; do
  dpkg-deb -x "$dest/$deb.deb" "$dest/$deb"
  cp "$dest/$deb"/usr/lib/postgresql/18/lib/*.so "$dest/lib/"
  cp "$dest/$deb"/usr/share/postgresql/18/extension/* "$dest/share/extension/"
done
"$dest/bin/postgres" --version
