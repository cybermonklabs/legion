set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
dir=$1; wait=$2
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
cd "$dir/checkout" && git switch -q -C trial origin/main && git clean -fdq
left() { psql "$server" -XAtc "select datname from pg_database where datname like 'baseline%' order by 1"; }
echo "before: $(left | tr '\n' ' ')"
"$dir/driver/baseline" cut --database-url "$server" --recorded production="$dir/rows.tsv" > "$dir/ctrlc.out" 2>&1 & pid=$!
sleep "$wait"
echo "while it runs: $(left | tr '\n' ' ')"
kill -INT $pid; date -u +%T; wait $pid; echo "cut exit $?"; date -u +%T
echo "after: $(left | tr '\n' ' ')"
git status --porcelain
tail -6 "$dir/ctrlc.out" | cut -c1-500
