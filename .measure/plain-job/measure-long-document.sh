#!/usr/bin/env bash
# Times the first version of a document and the edit of one paragraph, this tree against main, and names what each
# function costs, on the Job's PostgreSQL.
#
# LONG_DOCUMENT_CASES and LONG_DOCUMENT_SIDES take a part of it: LONG_DOCUMENT_CASES=create-23-blocks LONG_DOCUMENT_SIDES=ours.
# LONG_DOCUMENT_SECONDS bounds the whole run. What does not fit is named as skipped. LONG_DOCUMENT_TEST and
# LONG_DOCUMENT_OVERLAY name another test file and another overlay of Go, for a run beside the tree.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
base=53ab665b07f374d5a33b1f8710e45983bddced9c
source=${LONG_DOCUMENT_TEST:-$root/.measure/long-document/write_costs_test.go}
cases=${LONG_DOCUMENT_CASES:-create-1000-blocks edit-1000-blocks-809kb create-23-blocks create-169-blocks edit-75-blocks-58kb}
sides=${LONG_DOCUMENT_SIDES:-ours main}
bound=${LONG_DOCUMENT_SECONDS:-1620}
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
work=$(mktemp -d "$TMPDIR/long-document.XXXXXX")
declare -A tree=([ours]=$root [main]=$work/main)

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
psql "$DATABASE_URL" -At -F= -c "select name, current_setting(name) from pg_settings where name in ('fsync','full_page_writes','synchronous_commit','shared_buffers','jit','max_parallel_workers_per_gather','plan_cache_mode') order by 1" | paste -sd' ' | sed 's/^/SETTINGS /'

counting() { psql "$DATABASE_URL" -qAt -c "alter system $1" -c 'select pg_reload_conf()' >/dev/null; }
finish() {
  counting 'reset track_functions'
  [ ! -e "$work/main/.git" ] || git -C "$root" worktree remove --force "$work/main"
}
trap finish EXIT

case " $sides " in *" main "*)
  git -C "$root" fetch -q --depth 1 origin "$base" || exit 1
  git -C "$root" worktree add -q --detach "${tree[main]}" "$base" || exit 1 ;;
esac
echo "OURS $(git -C "$root" rev-parse HEAD) MAIN $base CPUS $(nproc)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}

# take <side> <kind> <case>: one process, whose JSON lines go to <kind>.jsonl with the side before them.
take() {
  local side=$1 kind=$2 name=$3 log="$work/$1-$2-$3.log" left=$((bound - SECONDS)) began=$SECONDS
  if [ "$left" -lt 30 ]; then echo "SKIPPED $kind $side $name: the ${bound}s of this run are spent"; return 1; fi
  (cd "${tree[$side]}/packages/envoy/internal/dispatch/api" && DISPATCH_WRITE_COSTS=$name DISPATCH_WRITE_COSTS_VARIANTS=as-built \
    GOMAXPROCS=6 timeout -k 10 "$left" "$work/$side.test" -test.run='^TestOrdinaryWriteCosts$' -test.count=1 -test.v -test.timeout=30m) >"$log" 2>&1
  grep '^{"case":' "$log" | sed "s/^/$side\t/" >>"$work/$kind.jsonl"
  # A process can fail after its test has passed, by the index check that reports at its end. Its numbers hold.
  if grep -q '^--- PASS: TestOrdinaryWriteCosts ' "$log"; then
    echo "RAN $kind $side $name in $((SECONDS - began))s, load $(cut -d' ' -f1 /proc/loadavg)"
  else
    echo "FAILED $kind $side $name:"; grep -vE '^\{"case":|level=INFO|cloned from' "$log" | tail -n 30 | cut -c1-600; return 1
  fi
}

# check: one short request of ours has to give each kind of number that the evaluation reads, before the long cases spend
# the run.
check() {
  counting "set track_functions = 'all'"
  DISPATCH_WRITE_COSTS_BY_FUNCTION=1 take ours check create-23-blocks || return 1
  local field
  for field in median_ms statements self_ms inserted statement; do
    grep -q "\"$field\":" "$work/check.jsonl" || { echo "the short request gave no $field"; return 1; }
  done
  echo "CHECKED after ${SECONDS}s"
}

for side in $sides; do
  package=${tree[$side]}/packages/envoy/internal/dispatch/api
  printf '{"Replace":{"%s":"%s"}}\n' "$package/write_costs_test.go" "$source" >"$work/$side.overlay"
  (cd "${tree[$side]}/packages/envoy" && timeout "$((bound - SECONDS))" go test -c -vet=off -overlay "${LONG_DOCUMENT_OVERLAY:-$work/$side.overlay}" -o "$work/$side.test" ./internal/dispatch/api) || { echo "$side did not compile within the ${bound}s of this run"; exit 1; }
  echo "BUILT $side after ${SECONDS}s"
  [ "$side" != ours ] || check || exit 1
done

: >"$work/timed.jsonl"; : >"$work/counted.jsonl"
status=0
counting 'reset track_functions'
for name in $cases; do for side in $sides; do take "$side" timed "$name" || status=1; done; done
counting "set track_functions = 'all'"
export DISPATCH_WRITE_COSTS_BY_FUNCTION=1
for name in $cases; do case " $sides " in *" ours "*) take ours counted "$name" || status=1 ;; esac; done
if [[ " $sides " == *" main "* && " $cases " == *" create-1000-blocks "* ]]; then
  take main counted create-1000-blocks || echo "main's cost by function is missing, and no case needs it"
fi

RECEIPTS=$receipts CASES=$cases SIDES=$sides python3 - "$work/timed.jsonl" "$work/counted.jsonl" <<'PY' || status=1
import json, os, sys
from collections import defaultdict

LIMIT = {"create-1000-blocks": 2000}
cases, sides = os.environ["CASES"].split(), os.environ["SIDES"].split()

def lines(path):
    for line in open(path):
        side, encoded = line.rstrip("\n").split("\t", 1)
        yield side, json.loads(encoded)

timed, repeats = {}, defaultdict(list)
for side, line in lines(sys.argv[1]):
    if "median_ms" in line: timed[side, line["case"]] = line
    elif "elapsed_ms" in line: repeats[side, line["case"]].append(line)

print("\nTIME of the whole request in ms: the median of five, with the least and the most")
print(f"{'case':<26}" + "".join(f"{side + ' median':>14}{'min':>9}{'max':>9}" for side in sides) + f"{'ratio':>8}  statements, nodes, tuples of ours")
for case in cases:
    cells, medians = "", {}
    for side in sides:
        line = timed.get((side, case))
        medians[side] = line and line["median_ms"]
        cells += f"{line['median_ms']:>14.0f}{line['min_ms']:>9.0f}{line['max_ms']:>9.0f}" if line else f"{'missing':>14}{'':>18}"
    ratio = f"{medians['ours'] / medians['main']:>8.2f}" if medians.get("ours") and medians.get("main") else f"{'':>8}"
    last = repeats[("ours", case)][-1] if repeats[("ours", case)] else None
    print(f"{case:<26}{cells}{ratio}  " + (f"{last['statements']}, {last['graph_nodes']}, {last['graph_tuples']}" if last else ""))
broken = []
for case, limit in LIMIT.items():
    line = timed.get(("ours", case))
    if not line: continue
    print(f"LIMIT {case}: {line['median_ms']:.0f} ms of {limit} ms, {'held' if line['median_ms'] <= limit else 'NOT HELD'}")
    if line["median_ms"] > limit: broken.append(f"{case} takes {line['median_ms']:.0f} ms, and its limit is {limit} ms")

counted = defaultdict(lambda: {"functions": [], "tables": [], "statements": [], "elapsed": None})
for side, line in lines(sys.argv[2]):
    held = counted[side, line["case"]]
    if "function" in line: held["functions"].append(line)
    elif "table" in line: held["tables"].append(line)
    elif "statement" in line: held["statements"].append(line)
    elif "elapsed_ms" in line: held["elapsed"] = line["elapsed_ms"]

def kind(name):
    name = name.split("(")[0]
    for ending, group in (("_row_security_stamp", "stamps"), ("_row_security_propagate", "propagations")):
        if name.endswith(ending): return group
    return "other functions"

for (side, case), held in counted.items():
    functions = sorted(held["functions"], key=lambda f: -f.get("self_ms", 0))
    print(f"\n==== COST {side} {case}: one request, {held['elapsed'] or 0:.0f} ms while the server counts its functions")
    groups = defaultdict(lambda: [0, 0, 0.0])
    for f in functions:
        group = groups[kind(f["function"])]
        group[0] += 1; group[1] += f.get("calls", 0); group[2] += f.get("self_ms", 0)
    for name, (number, calls, own) in sorted(groups.items(), key=lambda g: -g[1][2]):
        print(f"GROUP {name}: {own:.1f} ms of their own in {calls} calls of {number} functions")
    print(f"{'own ms':>10}{'all ms':>10}{'calls':>8}{'us/call':>9}  function")
    for f in functions[:45]:
        calls = f.get("calls", 0)
        print(f"{f.get('self_ms', 0):>10.1f}{f.get('total_ms', 0):>10.1f}{calls:>8}{1000 * f.get('self_ms', 0) / max(calls, 1):>9.0f}  {f['function'][:130]}")
    print(f"{'inserted':>10}{'updated':>10}{'deleted':>8}  table")
    for t in sorted(held["tables"], key=lambda t: -(t.get("inserted", 0) + t.get("updated", 0) + t.get("deleted", 0)))[:30]:
        print(f"{t.get('inserted', 0):>10}{t.get('updated', 0):>10}{t.get('deleted', 0):>8}  {t['table']}")
    print(f"{'ms':>10}{'times':>8}  statement, with the triggers that it fires")
    for s in sorted(held["statements"], key=lambda s: -s["total_ms"])[:20]:
        print(f"{s['total_ms']:>10.1f}{s['calls']:>8}  {s['statement'][:330]}")

def receipt(name, good):
    if good: open(os.environ["RECEIPTS"], "a").write(name + "\n")
    else: print(f"MISSING {name}: not every case of it has its numbers")
    return good

creates, edits = [c for c in cases if c.startswith("create")], [c for c in cases if c.startswith("edit")]
good = all([
    receipt("create", all((side, case) in timed for side in sides for case in creates)),
    receipt("edit", all((side, case) in timed for side in sides for case in edits)),
    receipt("functions", "ours" not in sides or all(counted["ours", case]["functions"] for case in cases)),
])
for fault in broken: print(f"BROKEN {fault}")
sys.exit(0 if good and not broken else 1)
PY
echo "DONE after ${SECONDS}s, logs in $work"
exit "$status"
