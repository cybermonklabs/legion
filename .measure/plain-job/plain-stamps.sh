#!/usr/bin/env bash
# Puts the short way of the stamps and the new lock function on the tree, on top of the rule for second projects. It
# renders the store's stages, leaves the change as a patch, runs the tests that it touches, and times the first version of
# a long document before and after.
#
# PLAIN_OUT is the folder that gets the patches and the logs. PLAIN_STEPS takes a part: before, render, tests, after. A tree
# without the rule for second projects gets it first, and then before times that.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
packs=$(dirname "$(readlink -f "$0")"); pack=$packs/plain-stamps
out=${PLAIN_OUT:-${1:-$TMPDIR/plain-stamps-out}}; mkdir -p "$out"
steps=${PLAIN_STEPS:-before render tests after}
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
work=$(mktemp -d "$TMPDIR/plain-stamps.XXXXXX")
envoy=$root/packages/envoy; store=$envoy/internal/dispatch/store
finish() { rm -f "$store/zz_render_test.go" "$root/.plain-stamps-tests.tsv"; rm -rf "$work"; }
trap finish EXIT

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
echo "TREE $(git -C "$root" rev-parse HEAD) CPUS $(nproc)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL LEGION_TEST_PG_DSN=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}

# render <name>: writes every stage of the store until a pass changes nothing, and the change since the last call as a patch.
render() {
  go -C "$envoy" test -c -vet=off -o "$work/delivery.test" ./internal/dispatch/delivery || return 1
  (cd "$envoy/internal/dispatch/delivery" && "$work/delivery.test" -test.run '^TestTheItemClaimMigrationIsItsRenderers$' -update-item-claims) >"$out/$1-items.log" 2>&1 || { tail -30 "$out/$1-items.log"; return 1; }
  # A stage reads the files of the stages before it, some from the binary's own copy. So the second pass is built anew.
  local pass built
  for pass in 1 2; do
    cp "$pack/zz_render_test.go.txt" "$store/zz_render_test.go"
    go -C "$envoy" test -c -vet=off -o "$work/store.test" ./internal/dispatch/store; built=$?
    rm -f "$store/zz_render_test.go"
    [ "$built" = 0 ] || return 1
    (cd "$store" && "$work/store.test" -test.v -test.run '^TestZZRender$') >"$out/$1-render-$pass.log" 2>&1 || { tail -30 "$out/$1-render-$pass.log"; return 1; }
    echo "RENDER $1 $pass: $(grep -cE 'CHANGED|STALE' "$out/$1-render-$pass.log") files"
  done
  sed -nE 's/.*: ((CHANGED|STALE) .*)/\1/p' "$out/$1-render-1.log"
  ! grep -qE 'CHANGED|STALE' "$out/$1-render-2.log" || { echo "the second pass of $1 still changes a file"; return 1; }
  local held=${last_tree:-$(git -C "$root" rev-parse HEAD)}
  git -C "$root" add -A packages/envoy && last_tree=$(git -C "$root" write-tree) || return 1
  git -C "$root" diff --binary "$held" "$last_tree" -- packages/envoy >"$out/$1.patch"
  echo "PATCH $1: $(wc -c <"$out/$1.patch") bytes, $(git -C "$root" diff --name-only "$held" "$last_tree" -- packages/envoy | wc -l) files"
}

# timed <name> <cases> <sides>
timed() {
  LONG_DOCUMENT_CASES=$2 LONG_DOCUMENT_SIDES=$3 LONG_DOCUMENT_TEST=$packs/long-document/write_costs_test.go LEGION_E2E_CASE_RECEIPTS=/dev/null \
    bash "$packs/measure-long-document.sh" >"$out/$1-long-document.txt" 2>&1
  echo "TIMED $1 (exit $?)"
  sed -n '/^TIME /,/^LIMIT\|^$/p' "$out/$1-long-document.txt"
  grep -E 'graph_tuples_row_security_stamp|dispatch_lock_graph_inputs|block_refs_row_security_stamp|graph_nodes_row_security_stamp|^==== COST|FAILED|SKIPPED' "$out/$1-long-document.txt" | cut -c1-120
}

status=0 last_tree=
if [ ! -e "$store/row_security_second_projects.go" ]; then
  bash "$packs/second-projects/apply.sh" "$envoy" && render second-projects || exit 1
fi
case " $steps " in *" before "*) timed before "create-1000-blocks create-169-blocks" ours ;; esac
case " $steps " in *" render "*)
  python3 "$pack/plain.py" "$envoy" && render plain-stamps || exit 1
  echo render >>"$receipts" ;;
esac
case " $steps " in *" tests "*)
  cp "$pack/tests.tsv" "$root/.plain-stamps-tests.tsv"
  LISTED_TESTS=.plain-stamps-tests.tsv bash "$packs/run-listed-go-tests.sh" || status=1
  rm -f "$root/.plain-stamps-tests.tsv" ;;
esac
case " $steps " in *" after "*)
  timed after "create-1000-blocks create-169-blocks create-23-blocks edit-1000-blocks-809kb" "ours main"
  python3 - "$out/after-long-document.txt" <<'PY' && echo limits >>"$receipts" || status=1
import re, sys
# The approved limits, and the aims that the change was made for. Only a limit can fail.
cases = {"create-1000-blocks": (2000, 1500), "create-169-blocks": (500, 250)}
text, held = open(sys.argv[1]).read(), True
for case, (limit, aim) in cases.items():
    row = re.search(rf"^{case} +([0-9]+) +([0-9]+) +([0-9]+) ", text, re.M)
    median, slowest = (int(row[1]), int(row[3])) if row else (None, None)
    good = row is not None and median <= limit
    print(f"LIMIT {case}: median {median} ms of {limit} ms, {'held' if good else 'NOT HELD'}")
    if row: print(f"  slowest round {slowest} ms; five rounds are too few for a p95; aim {aim} ms, {'reached' if median <= aim else 'not reached'}")
    held = held and good
sys.exit(0 if held else 1)
PY
  ;;
esac
exit "$status"
