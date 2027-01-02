set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
dir=$1
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
cd "$dir/checkout" && git status --porcelain | head -3
made=$(ls -t packages/envoy/internal/dispatch/store/migrations/*_baseline.up.sql | sort | tail -1)
grep -ac "^COMMENT ON" "$made"
cp "$made" "$dir/kept.sql"
grep -av "^COMMENT ON COLUMN public.comments.note" "$dir/kept.sql" > "$made"
git diff --stat
go -C packages/envoy build -o "$dir/driver/without-comment" ./internal/dispatch/store/cmd/baseline || exit 9
"$dir/driver/without-comment" prove --database-url "$server" --repo "$dir/checkout" > "$dir/nocomment.out" 2>&1; echo "prove exit $?"
cp "$dir/kept.sql" "$made"; git status --porcelain
grep -a "FAILED" -A6 "$dir/nocomment.out" | cut -c1-400
