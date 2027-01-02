#!/usr/bin/env bash
# all.sh: build both versions, seed once, then run every case on the old and the new build in turn
set -euo pipefail
P=/work/tmp/p; cd $P; mkdir -p bin out
say() { echo "## $(date -u +%T) $*"; }
for x in "before $RT_SECOND_ROOT" "after $LEGION_TREE"; do set -- $x
  (cd $2/packages/envoy && CGO_ENABLED=0 go build -tags testhooks -o $P/bin/dispatch-$1 ./cmd/dispatch); say "$1 server $(git -C $2 rev-parse HEAD)"
  (cd $2/packages/dispatch && bun run build:web > $P/out/web-$1.log 2>&1) || { tail -20 $P/out/web-$1.log; exit 1; }; say "$1 web"
done
db() { printf '%s' "$LEGION_TEST_PG_DSN" | sed -E "s#/[^/?]*(\?|\$)#/$1\1#"; }
seed=$(db proof_seed); psql "$LEGION_TEST_PG_DSN" -qc "create database proof_seed"
bash stack.sh up after proof_seed
base=http://127.0.0.1:$(sed -nE "s/^export DISPATCH_E2E_PORT=['\"]?([0-9]+).*/\1/p" current.env)
bun seed.ts $base > out/seed.log 2>&1 & pid=$!
for _ in $(seq 1 600); do n=$(psql "$seed" -Atc "select count(*) from issues where project_key='CORE'" 2>/dev/null || echo 0); [ ${n:-0} -ge 380 ] && break; kill -0 $pid 2>/dev/null || { tail -5 out/seed.log; exit 1; }; sleep 0.5; done
kill $pid 2>/dev/null || true; wait $pid 2>/dev/null || true
psql "$seed" -qf fill.sql > out/fill.log; psql "$seed" -qf spread.sql >> out/fill.log; bun extras.ts $base >> out/seed.log 2>&1; bash stack.sh down
say "seeded: $(psql "$seed" -Atc "select string_agg(k, ', ') from (select project_key || ' ' || count(*) filter (where status <> 'done') || ' open ' || count(*) filter (where status = 'done') || ' done' as k from issues where project_key in ('CORE','LEAN','ROCQ') group by project_key order by 1) x")"

for c in search closed races; do
  awk -v c=$c '{ for (i = 3; i <= NF; i++) if ($i == c) found = 1 } END { exit !found }' <<<"${CASES:-}" || continue
  python3 -I mutate.py $LEGION_TREE $c
  cp -r $LEGION_TREE/packages/dispatch/web/dist $P/dist-head
  (cd $LEGION_TREE/packages/dispatch && bun run build:web > $P/out/web-$c.log 2>&1) || { tail -20 $P/out/web-$c.log; exit 1; }
  cp -r $LEGION_TREE/packages/dispatch/web/dist $P/dist-$c; rm -rf $LEGION_TREE/packages/dispatch/web/dist; mv $P/dist-head $LEGION_TREE/packages/dispatch/web/dist
  git -C $LEGION_TREE checkout -q -- .; say "control $c web"
done

while read -r round kind builds; do for b in ${builds:-before after}; do bash run.sh $round $b $kind < /dev/null || say "no stack for $b $kind"; done; case $kind in series|trial|lasts) python3 -I series.py out $kind || true ;; esac; done <<<"${CASES:-1 changes
2 changes
1 rest
1 agent
1 long
1 picker}"
say summary; python3 -I summary.py out/changes-*.json out/long-*.json out/list-*.json out/list20-*.json || true
