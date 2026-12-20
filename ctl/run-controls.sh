#!/usr/bin/env bash
# Runs each control of INFRA-6758 t-header-sidebar's rows on the checkout it is in: applies one
# patch, runs the rows that control is for, records the result, and puts the tree back.
# Scratch: lives on a scratch branch only, never merged.
set -u
cd packages/dispatch
bun install --frozen-lockfile >/dev/null
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
out=/work/out
mkdir -p "$out"
summary="$out/controls.txt"
: >"$summary"
run() {
  local name="$1" kind="$2" grep="$3"
  git -C ../.. apply "ctl/$name.patch" || { echo "$name: patch did not apply" >>"$summary"; return; }
  local log="$out/$name.log"
  if [ "$kind" = stub ]; then
    bun run e2e:stub -- e2e/issue-header-sidebar.stub.e2e.ts ${grep:+-g "$grep"} --reporter=line >"$log" 2>&1
  else
    bun run e2e -- e2e/issue-header-sidebar.e2e.ts --project=chromium ${grep:+-g "$grep"} --reporter=line >"$log" 2>&1
  fi
  local code=$?
  echo "$name: exit $code; $(grep -E '^ +[0-9]+ (passed|failed)' "$log" | tr -s ' ' | tr '\n' ';')" >>"$summary"
  grep -E '^ +Error: ' "$log" | sort | uniq -c | sed "s/^/  $name /" >>"$summary"
  git -C ../.. checkout -q -- packages
}
run c1 stub "1440 and 1024"
run c2 stub "1440 and 1024"
run c3 stub "1440 and 1024"
run c4 stub ""
run c4m stub "1440 and 1024"
run c5 stub "1440 and 1024"
run c9 stub ""
run c32a stub "1440 and 1024"
run c32b stub "1440 and 1024"
run c34 stub "1440 and 1024"
run c12a stub ""
run c12b stub ""
run c6 real "write each control"
run c7 real "write each control"
run c8 real "write each control"
run cwl-head real "word list"
run cwl-ctl real "word list"
cat "$summary"
