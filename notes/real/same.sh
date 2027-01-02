set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
dir=$TMPDIR/real/two; name=real_two
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
rows='postgres://dispatch@127.0.0.1:55432/'$name'?sslmode=disable'
head=/legion/scratch/tmp/tmp.fpYWUuXOW2/next-cut
cd "$dir/checkout" && git switch -q -C trial origin/main && git clean -fdq
mkdir -p "$dir/driver"
go -C "$head/packages/envoy" build -o "$dir/driver/baseline" ./internal/dispatch/store/cmd/baseline || exit 9
if [ ! -s "$dir/rows.tsv" ]; then
  psql "$server" -Xqc "create database $name template template0"
  mkdir packages/envoy/internal/dispatch/store/cmd/zzdriver && cp packages/envoy/internal/dispatch/store/cmd/baseline/release-driver.go.txt packages/envoy/internal/dispatch/store/cmd/zzdriver/main.go
  go -C packages/envoy build -o "$dir/driver/driver" ./internal/dispatch/store/cmd/zzdriver || exit 9
  rm -r packages/envoy/internal/dispatch/store/cmd/zzdriver
  echo "$rows" | "$dir/driver/driver" || exit 9
  psql "$rows" -Xq -c "COPY (SELECT version, name, checksum, applied_checksum FROM schema_migrations ORDER BY version) TO STDOUT" > "$dir/rows.tsv"
fi
wc -l "$dir/rows.tsv"; date -u +%T
"$dir/driver/baseline" cut --database-url "$server" --recorded production="$dir/rows.tsv" > "$dir/cut.out" 2>&1; echo "cut exit $?"; date -u +%T
git status --porcelain
made=$(ls -t packages/envoy/internal/dispatch/store/migrations/*_baseline.up.sql | head -1)
git show a3b77741789a1b7689286f9e30a02631f0334ce0:packages/envoy/internal/dispatch/store/migrations/20270102052021_baseline.up.sql > "$dir/wanted.sql" 2>/dev/null || git -C "$LEGION_WORKSPACE" show a3b77741789a1b7689286f9e30a02631f0334ce0:packages/envoy/internal/dispatch/store/migrations/20270102052021_baseline.up.sql > "$dir/wanted.sql"
echo "$made"; sha256sum "$made" "$dir/wanted.sql"; cmp "$made" "$dir/wanted.sql" && echo SAME
