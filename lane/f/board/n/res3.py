import re,json
A='packages/envoy/internal/dispatch/api/'
def sub(p,*prs):
    s=open(p).read()
    for a,b in prs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
sub(A+'tests/delivery/delivery_live_hub_events_test.go',
 ('the open board shows the event.','the open view shows the event.'),
 ('	apitest.SeedLegionBoards(t, handler, database, clock.Now(), "HUB")\n	gate :=','	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")\n	gate :='),
 ('openBoard(t, rig)','openIssue(t, rig)'),
 ('"select id, created_at, type, issue_key"','"select id, created_at, type, case when"'),
 ('''	patchHubIssue(t, handler, "HUB-4", map[string]any{"title": "What no notice announced"})
	unannounced := apitest.EventHead(t, database)
''','''	unannounced := changeHub(t, rig, "What no notice announced")
'''),
 ('''	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the second read", delta.Set["columns"], map[string]string{"HUB-4": "What no notice announced"})
	landsOnBoard(t, rig, snapshot.Body, delta)
''','''	requireReadFailure(t, "the issue after the second read", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "What no notice announced")
'''))
sub(A+'tests/delivery/delivery_live_hub_read_test.go',('	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n','	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n	"github.com/sjawhar/envoy/internal/dispatch/legion"\n'))
for n in ('snapshot','delta','after'):
    p='packages/contracts/fixtures/live/legion_issue_%s.json'%n
    s=open(p).read(); s2=re.sub(r'^  "seq": "4[12]",$','  "seq": "0",',s,flags=re.M); s2=re.sub(r'^  "changed_at": "[^"]*",$','  "changed_at": null,',s2,flags=re.M)
    assert s!=s2; json.loads(s2); open(p,'w').write(s2)
