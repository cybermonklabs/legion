#!/usr/bin/env bash
# //bazel/postgres:server keeps its dynamic shared memory in files of its own cluster directory
# (pg_server.sh runs initdb with dynamic_shared_memory_type=mmap), not in the host's /dev/shm: the
# server reports mmap, its cluster's pg_dynshmem directory holds a segment, and a parallel HNSW
# build whose one segment is larger than 64 MiB succeeds. A server on the default, posix, fails the
# first check on any host; where /dev/shm is 64 MiB, as a Kubernetes container's is, its build
# fails too, with "could not resize shared memory segment" (SQLSTATE 53100).
#
# The harness runs psql, the file beside bin/postgres in the runfiles (POSTGRES, as pg_server.sh
# finds initdb), against the service's URL (DISPATCH_TEST_DATABASE_URL).
set -euo pipefail
url=${DISPATCH_TEST_DATABASE_URL:?server-dsm.test.sh: the postgres service gives DISPATCH_TEST_DATABASE_URL}
postgres=${POSTGRES:?server-dsm.test.sh: POSTGRES names bin/postgres in the runfiles}
psql=
for candidate in "${RUNFILES_DIR:-}/$postgres" "${TEST_SRCDIR:-}/$postgres"; do
  if [ -x "$(dirname -- "$candidate")/psql" ]; then
    psql=$(dirname -- "$candidate")/psql
    break
  fi
done
[ -n "$psql" ] || { echo "server-dsm.test.sh: no psql beside $postgres in the runfiles" >&2; exit 1; }

kind=$("$psql" "$url" -Atqc 'show dynamic_shared_memory_type')
if [ "$kind" != mmap ]; then
  echo "server-dsm.test.sh: the server's dynamic_shared_memory_type is '$kind', want mmap" >&2
  exit 1
fi
echo "the server's dynamic_shared_memory_type is mmap"

# The server's control segment lives as long as the server, in the configured kind.
segments=$("$psql" "$url" -Atqc "select count(*) from pg_ls_dir('pg_dynshmem')")
if [ "$segments" -lt 1 ]; then
  echo "server-dsm.test.sh: the cluster's pg_dynshmem holds no segment" >&2
  exit 1
fi
echo "the cluster's pg_dynshmem holds $segments segment(s)"

# 16000 rows whose 1792-byte padding stays in the heap, about 31 MB, so the planner asks for
# parallel workers. pgvector then keeps the graph in one segment of about maintenance_work_mem:
# 61 MiB at the default 64MB, which an idle server's 64 MiB /dev/shm still holds, and about 125 MiB
# at 128MB, which it does not. DEBUG1 carries pgvector's line naming the workers it launched.
build=$("$psql" "$url" -Xq -v ON_ERROR_STOP=1 \
  -c "create extension if not exists vector" \
  -c "create table dsm_build (id integer primary key, embedding vector(3), padding text) with (autovacuum_enabled=false)" \
  -c "alter table dsm_build alter column padding set storage plain" \
  -c "insert into dsm_build select i, '[1,0,0]', repeat(md5(i::text), 56) from generate_series(1, 16000) i" \
  -c "set maintenance_work_mem = '128MB'" \
  -c "set client_min_messages = debug1" \
  -c "create index dsm_build_hnsw on dsm_build using hnsw (embedding vector_cosine_ops)" \
  -c "reset client_min_messages" \
  -c "drop table dsm_build" 2>&1) || {
  echo "server-dsm.test.sh: the HNSW build failed: $build" >&2
  exit 1
}
case $build in
  *'using '[1-9]*' parallel workers'*)
    echo "a parallel HNSW build with a segment of about 125 MiB succeeds: $(grep -o 'using [0-9]* parallel workers' <<<"$build")"
    ;;
  *)
    echo "server-dsm.test.sh: the HNSW build launched no parallel worker, so it made no large segment: $build" >&2
    exit 1
    ;;
esac
