#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; D=/legion/scratch/tmp/infra8612.qSP3vY/merge
BASE=bcba0cb075ff26b6df2b0906d8777c59999e84fa; B=scratch/INFRA-8612-tester-bstop
NEW=$(git -C $W rev-parse '6928b557^{commit}')
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
G=$(git -C $W rev-parse --absolute-git-dir); L=scripts/e2e/lib; mkdir -p $T/bstop
export GIT_INDEX_FILE=$T/bstop.index
put() { git -C $W update-index --add --cacheinfo "100644,$(git -C $W hash-object -w "$1"),$2"; }
make() {
  rm -f "$GIT_INDEX_FILE"; git -C $W read-tree "$1"
  (cd $D && git --git-dir="$G" --work-tree="$D" add -A -- ':(glob)scripts/e2e/**/host-records*' ':(glob)scripts/e2e/testdata/host-records-claude/**')
  git -C $W show ":$L/host-records-options.ts" > $T/bstop/options.ts; git -C $W show ":$L/host-records-scenarios.ts" > $T/bstop/scenarios.ts
  python3 - <<'P'
T='/legion/scratch/tmp/tester/bstop/'
def sub(f,a,b):
    s=open(T+f).read(); assert s.count(a)==1,(f,a,s.count(a)); open(T+f,'w').write(s.replace(a,b))
sub('options.ts','  { case: "stop", name: "stop-unechoed"','  { case: "stop", name: "released-plugin-stop", placement: ["local"], base: true },\n  { case: "stop", name: "stop-unechoed"')
sub('scenarios.ts','import { pastedCards } from "./host-records-pasted-cards";','import { pastedCards } from "./host-records-pasted-cards";\nimport { releasedPluginStop } from "./host-records-released-plugin-stop";')
sub('scenarios.ts','        case "waiting-message":','        case "released-plugin-stop":\n          await releasedPluginStop(this, host);\n          break;\n        case "waiting-message":')
P
  put $T/bstop/options.ts $L/host-records-options.ts; put $T/bstop/scenarios.ts $L/host-records-scenarios.ts
  put $T/host-records-released-plugin-stop.ts $L/host-records-released-plugin-stop.ts
  git -C $W commit-tree "$(git -C $W write-tree)" -p "$1" -m "test(e2e): a Stop with the released plugin behind this bridge (INFRA-8612 tester, scratch)"$'\n\n'"$TR"
}
NEW1=$(make $NEW); OLD1=$NEW1
python3 - "$NEW1" "$OLD1" "$B" "$BASE" <<'P'
import sys,re
STEP='''      - name: Build the released bridge beside the programs of this commit
        if: matrix.bridge == 'released'
        run: |
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          git worktree add --detach "$RUNNER_TEMP/released" "$BASE" >/dev/null 2>&1
          go -C "$RUNNER_TEMP/released/packages/daemon" build -o "$b/legion" ./cmd/legion
          sha256sum "$b"/*
'''
new,old,b,base=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/gh/tester.yaml').read()
s=s[:s.index('\n  mutants:')]+'\n'
i=s.index('        include:\n'); j=s.index('    env:\n      BASE:')
s=s[:i]+"        include:\n          - { name: new-bridge, bridge: '', ref: '%s', host: claude, cases: 'stop/released-plugin-stop' }\n          - { name: todays-bridge, bridge: released, ref: '%s', host: claude, cases: 'stop/released-plugin-stop' }\n"%(new,old)+s[j:]
s=re.sub(r"BASE: '[0-9a-f]{40}'","BASE: '%s'"%base,s); s=s.replace('scratch/INFRA-8612-tester-gh',b).replace('3859ec58894f6330482b84972589cb4519ca97be',new)
s=s.replace('      - name: Drive the packed hosts\n',STEP+'      - name: Drive the packed hosts\n',1)
s=s.replace('[ "${c%%/*}" = upgrade ] && base=$BASE','base=$BASE').replace('timeout-minutes: 90','timeout-minutes: 60')
open('/legion/scratch/tmp/tester/bstop/wf.yaml','w').write(s)
P
put $T/bstop/wf.yaml .github/workflows/tester-schedules.yaml
C2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$NEW1" -m "ci(e2e): run the tester's Stop schedule on two bridges (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; echo "new $NEW1 old $OLD1 wf $C2"
git -C $W push -f origin "$C2:refs/heads/$B" 2>&1 | tail -1; date -u +%T
