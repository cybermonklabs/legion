import re,json
W='/legion/scratch/tmp/i10462/c-board/'
def rd(p): return open(W+p).read()
def wr(p,s): open(W+p,'w').write(s)
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def res(p,outs):
    s=rd(p); n=[0]
    def f(m):
        o=outs[n[0]]; n[0]+=1
        return m[1] if o=='O' else m[3] if o=='T' else o
    s=H.sub(f,s); assert n[0]==len(outs),(p,n[0],len(outs)); assert '<<<<<<<' not in s and '>>>>>>>' not in s,p
    wr(p,s)
def put(p,a,b,c=1):
    s=rd(p); assert s.count(a)==c,(p,a[:80],s.count(a)); wr(p,s.replace(a,b))
if __name__=='__main__':
    C='packages/contracts/'
    s=rd(C+'scripts/gen-go-daemon-state.ts')
    m=H.search(s)
    s=s[:m.start()]+s[m.end():]
    a='  },\n  },\n  WaitDetail: {'
    assert s.count(a)==1
    wr(C+'scripts/gen-go-daemon-state.ts',s.replace(a,'  },\n  WaitDetail: {'))
    res(C+'src/dispatch-api-live.ts',['import type { LegionIssueResponse } from "./dispatch-api.generated";\n','','export type DeliveryLiveBody = LegionIssueResponse;\n'])
    T=C+'src/live.test.ts'
    s=rd(T)
    s=H.sub(lambda m:m[1],s)
    wr(T,s)
    put(T,'''import legionAfter from "../fixtures/live/legion_after.json";
import legionDelta from "../fixtures/live/legion_delta.json";
import legionSnapshot from "../fixtures/live/legion_snapshot.json";
''','''import legionIssueAfter from "../fixtures/live/legion_issue_after.json";
import legionIssueDelta from "../fixtures/live/legion_issue_delta.json";
import legionIssueSnapshot from "../fixtures/live/legion_issue_snapshot.json";
''')
    s=rd(T)
    i=s.index('const LEGION_BOARD_KEYS'); 
    tail=s[i:]
    print(s[i-400:i+1500])
