#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; D=/legion/scratch/tmp/infra8612.qSP3vY/merge
B=scratch/INFRA-8612-tester-bridge-answers; NEW=$(git -C $W rev-parse '6928b557^{commit}')
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
G=$(git -C $W rev-parse --absolute-git-dir); L=scripts/e2e/lib; mkdir -p $T/bans
export GIT_INDEX_FILE=$T/bans.index; rm -f "$GIT_INDEX_FILE"
put() { git -C $W update-index --add --cacheinfo "100644,$(git -C $W hash-object -w "$1"),$2"; }
git -C $W read-tree "$NEW"
(cd $D && git --git-dir="$G" --work-tree="$D" add -A -- ':(glob)scripts/e2e/**/host-records*' ':(glob)scripts/e2e/testdata/host-records-claude/**')
git -C $W show ":$L/host-records-claude-answers.ts" > $T/bans/a.ts
python3 - <<'P'
p='/legion/scratch/tmp/tester/bans/a.ts'; s=open(p).read(); a='scenarios.host(dir, selection.placement === "local")'
assert s.count(a)==1; open(p,'w').write(s.replace(a,'scenarios.host(\n      dir,\n      selection.placement === "local" && process.env.TESTER_BRIDGE !== "1"\n    )'))
P
put $T/bans/a.ts $L/host-records-claude-answers.ts
C1=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$NEW" -m "test(e2e): the answer schedules through the pod's bridge (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
python3 - "$C1" "$B" <<'P'
import sys,re
c,b=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/gh/tester.yaml').read()
s=s[:s.index('\n  mutants:')]+'\n'
i=s.index('        include:\n'); j=s.index('    env:\n      BASE:')
s=s[:i]+"        include:\n          - { name: not-taken, ref: '%s', host: claude, cases: 'handled/answer-not-taken' }\n          - { name: waits, ref: '%s', host: claude, cases: 'handled/answer-waits' }\n"%(c,c)+s[j:]
s=s.replace("    env:\n      BASE:","    env:\n      TESTER_BRIDGE: '1'\n      BASE:").replace('scratch/INFRA-8612-tester-gh',b).replace('3859ec58894f6330482b84972589cb4519ca97be',c)
open('/legion/scratch/tmp/tester/bans/wf.yaml','w').write(s)
P
put $T/bans/wf.yaml .github/workflows/tester-schedules.yaml
C2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$C1" -m "ci(e2e): run the answer schedules through the bridge (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; echo "$C1 $C2"; git -C $W push -f origin "$C2:refs/heads/$B" 2>&1 | tail -1; date -u +%T
