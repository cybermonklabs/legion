# apply.py <tree root>: steps-write-admits, on a tree that holds #20252
import os,sys,re
R=sys.argv[1]; D='packages/envoy/internal/dispatch/'
def ed(p,*pairs):
    q=os.path.join(R,D,p); s=open(q).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a[:80]); s=s.replace(a,b)
    open(q,'w').write(s)
M='	// kept for one release: steps-write-admits\n'; I='	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"\n'
ed('api/access/project_gated_steps.go',
 (M+'	Steps *[]string    `json:"steps" required:"true" enum:"decisions,criteria,spec"`','	Steps *[]string    `json:"steps" required:"true" enum:"criteria,spec"`'),
 ('	'+M+'		if step != inboxsql.RetiredDecisionsStep && !slices.Contains(','		if !slices.Contains('),
 (M+'	steps = core.GatedStepsWithout(steps)\n',''),(I,''))
ed('api/core/issue_design_gates.go',(M+'	Step       string `json:"step" enum:"decisions,criteria,spec"`','	Step       string `json:"step" enum:"criteria,spec"`'))
ed('api/issues/issue_design_gates.go',
 (M+'	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`','	Step       string `json:"step" enum:"criteria,spec" required:"true"`'),
 ('	'+M+'		if gate.Step != inboxsql.RetiredDecisionsStep && !slices.Contains(','		if !slices.Contains('),
 (M+'	gates = slices.DeleteFunc(gates, func(gate core.IssueDesignGate) bool { return gate.Step == inboxsql.RetiredDecisionsStep })\n',''),(I,''))
ed('inbox/inboxsql/gates.go',('''// RetiredDecisionsStep is a removed design-gate step, a root issue's decisions document. No row
// holds it. The writes that admit and drop it name it, so it goes with the last of those.
//
// kept for one release: steps-write-admits
const RetiredDecisionsStep = "decisions"

''',''))
ed('api/apitest/testserver/routes_v2_tour_projects.go',('"gated_steps": []string{"decisions", "spec"},','"gated_steps": []string{"criteria", "spec"},'))
os.remove(os.path.join(R,D,'api/core/project_gated_steps.go'))
p=os.path.join(R,D,'api/tests/projects/project_gated_steps_test.go'); s=open(p).read()
a='		{why: "a list naming the plan",'; assert s.count(a)==1
s=s.replace(a,'		{why: "a list naming the decisions beside the spec", body: map[string]any{"steps": []string{"decisions", "spec"}, "actor": apitest.SessionActor()}},\n'+a)
i=s.index('// The `decisions` step is gone, and a page of the release'); j=s.index('func TestNoProjectReadOrEventCarriesARankOrder'); s=s[:i]+s[j:]; open(p,'w').write(s)
p=os.path.join(R,D,'api/tests/issuestate/issue_design_gate_publish_test.go'); s=open(p).read()
i=s.index('// A daemon may still publish a gate of the retired `decisions` step'); k=s.index('\n}\n',i)+3
s=s[:i]+'''func TestADesignGatesPublishOfAnUnknownStepStoresNoneOfTheSet(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler := rig.Handler
	apitest.CreateAdviceProject(t, handler, "DROW")
	spec := "# Design\\n\\nThe design, as approved.\\n"
	issue := testserver.CreateAdviceIssue(t, handler, "DROW", "Gated on its spec", &spec)
	specOnly := []core.IssueDesignGateForTest{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
	publishDesignGates(t, rig, issue.Key, specOnly)
	response := rig.Serve(rig.DesignGatesRequest(t, issue.Key, map[string]any{"gates": []core.IssueDesignGateForTest{
		{Step: "decisions", ArtifactID: issue.PrimaryArtifactID},
		{Step: model.GatedStepCriteria, ArtifactID: issue.PrimaryArtifactID},
	}}))
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_ISSUE" {
		t.Fatalf("a publish of the decisions step answered %d %s, want 400 INVALID_ISSUE", response.Code, response.Body.String())
	}
	if recorded := testserver.RecordedDesignGates(t, handler, issue.Key); !slices.Equal(recorded, specOnly) {
		t.Fatalf("a refused publish left the gates %v, want %v", recorded, specOnly)
	}
}
'''+s[k:]; open(p,'w').write(s)
print('applied')
