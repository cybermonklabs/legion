import re
C=re.compile(r'<<<<<<< ours\n(.*?)=======\n(.*?)>>>>>>> theirs\n',re.S)
A='packages/envoy/internal/dispatch/api/'
def conf(p,*picks):
    s=open(p).read(); ms=C.findall(s); assert len(ms)==len(picks),(p,len(ms),len(picks))
    it=iter(picks)
    def f(m):
        k=next(it); return k(m.group(1),m.group(2)) if callable(k) else k
    s=C.sub(f,s); open(p,'w').write(s)
ours=lambda o,t:o
theirs=lambda o,t:t
conf('packages/envoy/dispatchwire/live/frames.go','''// DeliveryLiveView is one view a page shows of what Dispatch recorded of Legion. A legion_issue view
// names its Issue and nothing else, which is all GET /api/v2/issues/{key}?include=legion reads for it.
// No view names a Project: a view that carries one is refused.
''')
conf(A+'access/live_subscriptions.go',lambda o,t:o.split('\t\tif kind ==')[0])
conf(A+'apitest/testserver/delivery_live_hub.go','\treturn apitest.LegionIssueBody(t, handler, shape.Issue)\n')
conf(A+'core/delivery_live_diff.go','func (e deliveryLiveEncoded) snapshot(sub string) DeliveryLiveSnapshot {\n')
conf(A+'core/delivery_live_hub_intake.go','')
conf(A+'core/delivery_live_hub.go',lambda o,t:o.replace('\tVisible     []string\n',''),'','',
 lambda o,t:t.replace('reader.viewer.Sees','viewer.Sees'))
conf(A+'core/delivery_live_hub_worker.go','\tbody  deliveryLiveEncoded\n\ttimes deliveryRecomputeTimes\n\tmarks map[string]int\n','\t\tview.body = &read.body\n','',
 '\tbody, err := spec.classes().read(h, ctx, spec)\n\tread.times.read = time.Since(started)\n',theirs)
