set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
dir=$1; name=$2
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
rows='postgres://dispatch@127.0.0.1:55432/'$name'?sslmode=disable'
cd "$dir/checkout" && git switch -q -C trial origin/main && git clean -fdq
psql "$server" -Xqc "create database $name template template0"
mkdir -p "$dir/driver"
cp packages/envoy/internal/dispatch/store/cmd/baseline/release-driver.go.txt "$dir/driver/main.go"
mkdir packages/envoy/internal/dispatch/store/cmd/zzdriver && cp "$dir/driver/main.go" packages/envoy/internal/dispatch/store/cmd/zzdriver/
go -C packages/envoy build -o "$dir/driver/driver" ./internal/dispatch/store/cmd/zzdriver || exit 9
go -C packages/envoy build -o "$dir/driver/baseline" ./internal/dispatch/store/cmd/baseline || exit 9
rm -r packages/envoy/internal/dispatch/store/cmd/zzdriver
echo "$rows" | "$dir/driver/driver" || exit 9
psql "$rows" -Xq -c "COPY (SELECT version, name, checksum, applied_checksum FROM schema_migrations ORDER BY version) TO STDOUT" > "$dir/rows.tsv"
wc -l "$dir/rows.tsv"
date -u +%T
"$dir/driver/baseline" cut --database-url "$server" --recorded production="$dir/rows.tsv" > "$dir/cut.out" 2>&1; echo "cut exit $?"
date -u +%T
git status --porcelain
