#!/usr/bin/env bash
# make.sh: #14615 at its head with the packed Claude Code and Codex, and the control listener that forgets a message as it ends
set -euo pipefail
T=/legion/scratch/tmp/tester/l14615; W=/legion/workspaces/cybermonklabs/legion/infra-8612; H=${1:?head of 14615}; R=654cd0dc1da167ab3a2a9d8b56cbcfc3e100ad38
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'; F=packages/envoy/internal/session/known_expiry_rule.go; export GIT_INDEX_FILE=$T/index
rm -f $GIT_INDEX_FILE; git -C $W show $H:$F > $T/rule.go; python3 - <<'P'
p='/legion/scratch/tmp/tester/l14615/rule.go'; s=open(p).read(); a='func (e *KnownExpiry) Lose(next ExpiryCandidate) {\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,a+"\tif next.Sequence > 0 {\n\t\treturn // the tester's control: a message is forgotten as it ends\n\t}\n"))
P
git -C $W read-tree $H; git -C $W update-index --cacheinfo "100644,$(git -C $W hash-object -w $T/rule.go),$F"
C=$(git -C $W commit-tree $(git -C $W write-tree) -p $H -m "test(envoy): control listener that forgets a message as it ends (INFRA-8612, scratch)"$'\n\n'"$TR"); echo "control $C"
git -C $W show $R:.github/workflows/e2e.yaml > $T/wf.yaml; git -C $W show $R:scripts/e2e/host-records-tester.sh > $T/tester.sh; grep -c 'orders' $T/tester.sh || true
python3 - $H $C <<'P'
import sys,re
h,c=sys.argv[1:]; p='/legion/scratch/tmp/tester/l14615/wf.yaml'; s=open(p).read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:60]); s=s.replace(a,b)
i=s.index('on:\n  workflow_dispatch:'); j=s.index('# The jobs clone'); s="name: 'INFRA-8612 #14615 with the packed hosts · %s'\non:\n  push:\n    branches: ['scratch/INFRA-8612-tester-14615']\n\n"%h[:12]+s[j:]
r("    if: ${{ inputs.script == 'host-records-tester' }}\n","    name: ${{ matrix.name }}\n    strategy:\n      fail-fast: false\n      matrix:\n        include:\n"+''.join("          - { name: '%s', runs: '%s' }\n"%(n,'new=%s old=%s %s'%(h,c,x)) for n,x in [
 ('claude-loss','new:claude:tester:restart new:claude:tester:reconnect'),
 ('claude-control','old:claude:tester:restart'),
 ('codex-third','new:codex:tester:second-third')]))
r("          TESTER_RUNS: ${{ inputs.go_test }}\n","          TESTER_RUNS: ${{ matrix.runs }}\n"); r("tester-${{ github.run_id }}-${{ github.run_attempt }}","tester-${{ matrix.name }}")
open(p,'w').write(s)
P
rm -f $GIT_INDEX_FILE; git -C $W read-tree $R
git -C $W update-index --cacheinfo "100644,$(git -C $W hash-object -w $T/wf.yaml),.github/workflows/e2e.yaml"
git -C $W update-index --cacheinfo "100755,$(git -C $W hash-object -w $T/stack.sh),scripts/e2e/lib/host-records-stack.sh"
git -C $W update-index --cacheinfo "100644,$(git -C $W hash-object -w $T/cases.ts),scripts/e2e/lib/host-records-tester.ts"
P=$(git -C $W commit-tree $(git -C $W write-tree) -p $R -m "ci(e2e): the packed hosts against #14615 at ${H:0:12} (INFRA-8612 tester, scratch)"$'\n\n'"$TR"); echo "run $P"; unset GIT_INDEX_FILE
git -C $W push -f origin "$C:refs/heads/scratch/INFRA-8612-tester-14615-control" 2>&1 | tail -1; git -C $W push -f origin "$P:refs/heads/scratch/INFRA-8612-tester-14615" 2>&1 | tail -1; date -u +%T
