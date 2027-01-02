# usage: run.sh <searches at once> < lines "<name> <build> [name=value ...]": each search on a database of its own
set -eu
cd "$(dirname "$0")"; env | grep -iE "dsn|postgres|pghost" | sed -E 's#:[^:@/]*@#:***@#' || true
A=${LEGION_TEST_PG_DSN:?}; B="${A%/*}"; export PGOPTIONS="-c check_function_bodies=off"; export TMPDIR=${TMPDIR:-/tmp}
command -v uvx > /dev/null || { python3 -m pip install -q --user uv || curl -LsSf https://astral.sh/uv/install.sh | sh; export PATH="$HOME/.local/bin:$PATH"; }
psql "$A" -Atc "select version()"; for r in "dispatch_app noinherit" "dispatch_open noinherit" "dispatch_reader" "dispatch_row_limited"; do psql "$A" -qc "create role $r" || true; done
psql "$A" -qc "create database r4_base"; psql "$B/r4_base" -v ON_ERROR_STOP=1 -qf base.sql > /dev/null
psql "$B/r4_base" -Atc "select count(*) || ' tables' from pg_tables where schemaname = 'public'"
for b in old new fix prev refuse repeat plain v828; do psql "$A" -qc "create database b_$b template r4_base"
  for f in 20270102040900_base_tip_pushes 20270102041000_repository_base_places 20270102041100_window_followed; do psql "$B/b_$b" -v ON_ERROR_STOP=1 -q1f $b-$f.sql; done; done
uvx -q --python pypy3.11 --with psycopg python -c "import sys; print(sys.version)"
mkdir -p /work/out/orders
while read -r n b rest; do [ -n "$n" ] || continue; d=$b; case "$rest" in *source=*) d=${rest#*source=}; d=${d%% *};; esac; psql "$A" -qc "create database s_$(echo $n | tr A-Z- a-z_) template b_$d" < /dev/null; echo "$n $b $rest"; done > list
one() { read -r n b rest <<< "$1"; timeout ${LIMIT:-5000} uvx -q --python pypy3.11 --with psycopg python explore.py "$B/s_$(echo $n | tr A-Z- a-z_)" $b $rest > /work/out/orders/$n 2>&1 && s=0 || s=$?; echo "exit $s" >> /work/out/orders/$n
  echo "===== $n: $b $rest"; cut -c1-240 /work/out/orders/$n; }
export -f one; export B
xargs -d '\n' -P "$1" -I{} bash -c 'one "$1"' _ {} < list
