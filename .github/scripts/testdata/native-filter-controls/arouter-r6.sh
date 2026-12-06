#!/usr/bin/env bash
# a-base's and a-ci-ok's router-test runs at a head H (round 6: the head's harness holds R8's sibling
# cases and their controls itself, since #6394 took CI_OK_SELECTED_BY out of ci.yaml, so only a-ci-ok's two
# ci.yaml copies run here), each in a detached worktree of H of its own
# making: the router harness at the head, three copies that add a sibling's outputs on R8's terms
# (the R8 copy, daemon_live crossed with lane:agent_harness, kind under full-ci), the dashed
# agent-harness copy, and a-ci-ok's two copies (every output true on merge_group; envoy_go lifted
# by 97c620377c's go-envoy-held labels). The tester's ev4/abase2.sh, abase3.sh and acick.sh, with
# their paths made arguments. Round 6: the held terms are lane-only (main's #6614), and a copy whose
# daemon_live full-ci alone turns on is a control.
# Usage: arouter-r6.sh <head sha> <filters file the head computes> <out dir> <repository>
H=$1 F=$2 o=$3 R=$4
mkdir -p "$o"
cd -- "$R" || exit 1
w=$(mktemp -d "$TMPDIR/arouter-wt.XXXXXX")
git worktree add -q --detach "$w/t" "$H" || exit 1
cd "$w/t" || exit 1
CI=.github/workflows/ci.yaml
# The filters a copy that adds the three outputs needs: the head's, plus one filter for each.
python3 - "$F" "$o/filters-r8.yaml" "$o/filters-r8-dashed.yaml" <<'PY'
import sys, yaml
src, r8, dashed = sys.argv[1:]
body = open(src).read().rstrip("\n") + "\n"
d = yaml.safe_load(body)
pats = d["daemon_go_tests"]
def add(names):
    return body + "".join(f"{n}:\n" + "".join(f"  - '{p}'\n" for p in pats) for n in names)
open(r8, "w").write(add(["daemon_live", "agent_harness", "kind"]))
open(dashed, "w").write(add(["daemon_live", "agent-harness", "kind"]))
PY
run() { # run <name> <filters>
  local t0=$SECONDS
  CI_FILTERS_FILE=$2 nice -n 10 bash .github/scripts/ci-router-outputs.test.sh > "$o/$1.out" 2>&1
  echo "== $1: exit $? in $((SECONDS - t0)) s: $(grep -E '^Results:' "$o/$1.out" | tail -1); tracebacks $(grep -c Traceback "$o/$1.out")"
  grep -E '^\s*FAIL' "$o/$1.out" | head -8
  git checkout -q -- "$CI"
}
held() { # held <output> <label>
  printf "      %s: \${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, '%s')) && steps.filter.outputs.%s || 'false' }}" "$1" "$2" "$1"
}
held_fullci() { # held_fullci <output>: lifted by full-ci alone, as before main's #6614
  printf "      %s: \${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'full-ci')) && steps.filter.outputs.%s || 'false' }}" "$1" "$1"
}
kind_r8="      kind: \${{ steps.scope.outputs.every_job && 'true' || github.event_name != 'pull_request' && steps.filter.outputs.kind || 'false' }}"
kind_fullci="      kind: \${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || contains(github.event.pull_request.labels.*.name, 'full-ci')) && steps.filter.outputs.kind || 'false' }}"
copy() { # copy <output lines> [dashed]
  ADD="$1" DASHED="${2:-}" python3 - "$CI" <<'PY'
import os, sys
p = sys.argv[1]
s = open(p).read()
anchor = "      go_notices: ${{ steps.scope.outputs.every_job && 'true' || steps.filter.outputs.go_notices }}\n"
assert s.count(anchor) == 1, "anchor"
s = s.replace(anchor, anchor + os.environ['ADD'] + '\n')
sel = '    {\n      "typecheck": "typecheck",\n'
assert s.count(sel) == 1, "CI_OK_SELECTED_BY"
ah = "agent-harness" if os.environ["DASHED"] else "agent_harness"
s = s.replace(sel, sel + f'      "daemon-live": "daemon_live",\n      "agent-harness": "{ah}",\n      "kind": "kind",\n')
for job, out in (('daemon-live', 'daemon_live'), ('agent-harness', ah), ('kind', 'kind')):
    s = s.rstrip('\n') + f"\n\n  {job}:\n    needs: changes\n    if: needs.changes.outputs.{out} == 'true'\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo {job}\n"
open(p, 'w').write(s)
PY
}
python3 - "$CI" <<'PY'
import sys
p = sys.argv[1]; s = open(p).read()
old = "steps.scope.outputs.every_job && 'true'"
print(f"every output true on merge_group: {s.count(old)} terms changed")
open(p, 'w').write(s.replace(old, "(steps.scope.outputs.every_job || github.event_name == 'merge_group') && 'true'"))
PY
run every-output-on-merge-group "$F"
python3 - "$CI" <<'PY'
import re, sys
p = sys.argv[1]; s = open(p).read()
labels = ['full-ci', 'lane:envoy_go', 'lane:envoy_go_race', 'lane:envoy_go_race_api', 'lane:envoy_go_race_docs',
          'lane:envoy_go_claim_model', 'lane:dispatch_memory', 'lane:dispatch_multiprocess', 'lane:dispatch_two_builds', 'lane:envoy_smoke']
any_label = ' || '.join(f"contains(github.event.pull_request.labels.*.name, '{l}')" for l in labels)
line = re.search(r"^      envoy_go: .*$", s, re.M).group(0)
new = "      envoy_go: ${{ steps.scope.outputs.every_job && 'true' || (github.event_name != 'pull_request' || " + any_label + ") && steps.filter.outputs.envoy_go || 'false' }}"
open(p, 'w').write(s.replace(line + "\n", new + "\n", 1))
PY
run envoy-go-97c-labels "$F"
git status --short
cd / && git -C "$R" worktree remove --force "$w/t" && rmdir "$w"
echo "done $(date -u +%FT%TZ)"
