package handle

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestResolveArchitectFromWorkRecord(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/TEST-2/work-record" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{
			"issue_key":"TEST-2","mode":"a2","run_epoch":5,"mode_epoch":2,"record_revision":24,
			"architect_kind":"child","custodian":"prior-session",
			"obligations":[
				{"obligation_id":"open-ask","kind":"ask_answer","source_id":"ask-1","state":"open"},
				{"obligation_id":"decided-report","kind":"report","source_id":"report-1","state":"decided"}
			],
			"delivery_set":{"record_revision":20,"verification_version":1,"delivers":"repository",
				"pull_requests":[{"repo":"example/widgets","number":17,"task_id":"build","carrier_issue":"TEST-2"}]},
			"sub_owner_of":[{"parent_issue":"TEST-1","task_id":"component","request_id":"1494c83a-cac2-4353-b228-ca237830e649"}]
		}`)
	}))
	t.Cleanup(server.Close)
	resolver := Resolver{base: server.URL, client: *server.Client()}
	got, err := resolver.Resolve(t.Context(), runtime.SessionStart{
		Issue: "TEST-2", Role: "architect", Mode: "a2", RunEpoch: 5, ModeEpoch: 2, Architect: true,
	})
	if err != nil || got.IssueKey != "TEST-2" || got.Role != "architect" || got.RunEpoch != 5 || got.ModeEpoch != 2 {
		t.Fatalf("Resolve = %+v, %v; want the current architect work", got, err)
	}
	architect := got.Architect
	if architect == nil || architect.Kind != "child" || architect.RecordRevision != 24 {
		t.Fatalf("architect work = %+v; want child at revision 24", architect)
	}
	if len(architect.Obligations) != 1 || architect.Obligations[0].ObligationID != "open-ask" {
		t.Fatalf("obligations = %+v; want only the open ask", architect.Obligations)
	}
	if set := architect.DeliverySet; set == nil || len(set.PullRequests) != 1 || set.PullRequests[0].Number != 17 {
		t.Fatalf("delivery set = %+v; want the binding for pull request 17", set)
	}
	if owned := architect.SubOwnerOf; len(owned) != 1 || owned[0].ParentIssue != "TEST-1" ||
		owned[0].TaskID != "component" || owned[0].RequestID != "1494c83a-cac2-4353-b228-ca237830e649" {
		t.Fatalf("sub-owner requests = %+v; want the original parent, task and request", owned)
	}
}
