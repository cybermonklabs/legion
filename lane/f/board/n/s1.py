P='packages/'
def desc(t,m):
    return hunk(t,lambda a,b:b.replace('the Legion board, ',''))
n=[0]
def probe(t,m):
    def f(a,b):
        n[0]+=1
        return 'import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts";\nimport { applyDelta, applyRevs } from "../web/src/api/applyDelta";\n' if n[0]==1 else ''
    return hunk(t,f)
def delta(t,m):
    return hunk(t,lambda a,b:''.join(f'import {v} from "../../../../contracts/fixtures/live/legion_issue_{v}.json";\n' for v in('after','delta','snapshot')))
def gates(t,m):
    return hunk(t,lambda a,b:b.replace('"core.readLegionBoardSetting", ',''))
SOLVE={P+'contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json':desc,P+'dispatch/e2e/delivery-live-probe.ts':probe,
P+'dispatch/web/src/api/applyDelta.test.ts':delta,P+'envoy/internal/dispatch/api/tests/access/auth_gates_test.go':gates}
T='packages/envoy/internal/dispatch/api/tests/'
def hub(t,m):
    return hunk(t,lambda a,b:a+'\trig.Notices.StopWaker()\n')
def parts(t,m):
    t=hunk(t,lambda a,b:''); a='    ),\n    ),\n    "ci_failures_test"'
    assert t.count(a)==1
    return t.replace(a,'    ),\n    "ci_failures_test"')
SOLVE[T+'delivery/delivery_live_hub_test.go']=hub
SOLVE[T+'parts.bzl']=parts
