#!/usr/bin/env bash
# card.sh <product commit>: pushes product + newest driver + my schedule, with a workflow that runs it on 2.1.358
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; D=/legion/scratch/tmp/infra8612.qSP3vY/merge
P=$(git -C $W rev-parse "$1^{commit}"); B=scratch/INFRA-8612-tester-card-${P:0:8}
BASE=bcba0cb075ff26b6df2b0906d8777c59999e84fa
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
G=$(git -C $W rev-parse --absolute-git-dir)
export GIT_INDEX_FILE=$T/card.index; rm -f "$GIT_INDEX_FILE"
git -C $W read-tree "$P"
(cd $D && git --git-dir="$G" --work-tree="$D" add -A -- ':(glob)scripts/e2e/**/host-records*' ':(glob)scripts/e2e/testdata/host-records-claude/**')
L=scripts/e2e/lib; mkdir -p $T/card
git -C $W show ":$L/host-records-options.ts" > $T/card/options.ts; git -C $W show ":$L/host-records-scenarios.ts" > $T/card/scenarios.ts
python3 - <<'P2'
T='/legion/scratch/tmp/tester/card/'
def sub(f,a,b):
    s=open(T+f).read(); assert s.count(a)==1,(f,a,s.count(a)); open(T+f,'w').write(s.replace(a,b))
sub('options.ts','  { case: "upgrade", name: "keeper-blank-line"','  {\n    case: "upgrade",\n    name: "card-in-a-turn",\n    placement: ["local"],\n    base: true,\n    claude: "2.1.326",\n  },\n  { case: "upgrade", name: "keeper-blank-line"')
sub('scenarios.ts','import { pastedCards } from "./host-records-pasted-cards";','import { cardsInATurn } from "./host-records-card-in-a-turn";\nimport { pastedCards } from "./host-records-pasted-cards";')
sub('scenarios.ts','        case "waiting-message":','        case "card-in-a-turn":\n          await cardsInATurn(this, host);\n          break;\n        case "waiting-message":')
P2
put() { git -C $W update-index --add --cacheinfo "100644,$(git -C $W hash-object -w "$1"),$2"; }
put $T/card/options.ts $L/host-records-options.ts; put $T/card/scenarios.ts $L/host-records-scenarios.ts
put $T/host-records-card-in-a-turn.ts $L/host-records-card-in-a-turn.ts
C1=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$P" -m "test(e2e): cards that today's release showed in a turn, on Claude Code 2.1.358 (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
python3 - "$C1" "$B" "$BASE" <<'P3'
import sys,re
c,b,base=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/gh/tester.yaml').read()
s=s[:s.index('\n  mutants:')]+'\n'
i=s.index('        include:\n'); j=s.index('    env:\n      BASE:')
s=s[:i]+"        include:\n          - { name: card-in-a-turn, ref: '%s', host: claude, cases: 'upgrade/card-in-a-turn' }\n"%c+s[j:]
s=re.sub(r"BASE: '[0-9a-f]{40}'","BASE: '%s'"%base,s); s=s.replace('scratch/INFRA-8612-tester-gh',b).replace('3859ec58894f6330482b84972589cb4519ca97be',c)
s=s.replace('--host "$HOST_KIND"','--host "$HOST_KIND" --claude-version 2.1.358')
s=s.replace('timeout-minutes: 90','timeout-minutes: 60')
open('/legion/scratch/tmp/tester/card/wf.yaml','w').write(s)
P3
put $T/card/wf.yaml .github/workflows/tester-schedules.yaml
C2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$C1" -m "ci(e2e): run one tester's schedule (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; echo "$C1 $C2 $B base $BASE"
git -C $W push -f origin "$C2:refs/heads/$B" 2>&1 | tail -1; date -u +%T
