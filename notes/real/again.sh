set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
dir=$1; name=$2
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
cd "$dir/checkout" && git switch -q -C trial origin/main && git clean -fdq && git log --oneline -1
go -C packages/envoy build -o "$dir/driver/baseline" ./internal/dispatch/store/cmd/baseline || exit 9
date -u +%T
"$dir/driver/baseline" cut --database-url "$server" --recorded production="$dir/rows.tsv" > "$dir/cut.out" 2>&1; echo "cut exit $?"
date -u +%T
git status --porcelain
