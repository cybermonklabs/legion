# INFRA-8446 round 4's infra Job at the final head: packages/envoy/infra builds apart from its parent
# module and imports internal/bus from this tree (packages/envoy/AGENTS.md).
STORE_PREFIX=infra
head=@FINAL_HEAD@
begin "$head"
log=$art/logs/infra-build.log
start=$SECONDS
{
	printf 'i8446: in packages/envoy/infra: go build -p 2 ./...\n'
	(cd packages/envoy/infra && go build -p 2 ./...)
} >"$log" 2>&1
code=$?
store "$log"
[ "$code" = 0 ] || misses=$((misses + 1))
record "cd packages/envoy/infra && go build -p 2 ./..." "$code" "$((SECONDS - start))" "$(grep -c . "$log") log lines; last: $(tail -n 1 "$log")"
tail -n 40 "$log"
verdict
