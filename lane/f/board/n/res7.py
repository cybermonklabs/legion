import re
B='packages/envoy/internal/dispatch/api/core/bridge_shared_testhooks.go'
s=open(B).read()
for n in ('DeliveryLiveClassesOutForTest','DeliveryLiveClassesWholeForTest','DeliveryLiveEncodedKindForTest'):
    m=re.search(r'^func '+n+r'\([^\n]*\n\n',s,re.M); assert m,n; s=s[:m.start()]+s[m.end():]
open(B,'w').write(s)
P='packages/dispatch/e2e/delivery-live-probe.ts'
s=open(P).read()
for l in ('import { REQUEST_DEADLINE_MS } from "../web/src/api/client";\n','import { readUntilSilent } from "./silence-read";\n'):
    assert s.count(l)==1,l; s=s.replace(l,'')
open(P,'w').write(s)
