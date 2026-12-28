package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func outsideAskMarks(t *testing.T, rig outsideRig, document string) []string {
	t.Helper()
	peer := connectBrowserPeer(t, rig.documents, document)
	defer peer.closeAndWait(t)
	tree, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the document a browser opens: %v", err)
	}
	marked := []string{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if slices.ContainsFunc(node.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "dispatchAsk" }) {
			marked = append(marked, node.Text)
		}
		return true
	})
	return marked
}

func outsideVersionsOf(t testing.TB, handler http.Handler, document string) int {
	t.Helper()
	return len(outsideRead[struct {
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}](t, handler, "/api/v1/artifacts/"+document).Versions)
}

func lateFailure(t *testing.T, database *store.Store, table, condition string) (attempts func() int, end func()) {
	t.Helper()
	seedExec(t, database, "a failure at the commit of a write to "+table, `
		create sequence dispatch_test_late_failures;
		create function dispatch_test_fail_late() returns trigger language plpgsql as $$
		begin
			perform nextval('dispatch_test_late_failures');
			raise exception 'dispatch test: the commit fails';
		end $$;
		create constraint trigger dispatch_test_fail_late after insert on `+table+`
		deferrable initially deferred for each row when (`+condition+`) execute function dispatch_test_fail_late();`)
	attempts = func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from dispatch_test_late_failures`).Scan(&count); err != nil {
			t.Fatalf("count the failed commits: %v", err)
		}
		return count
	}
	return attempts, func() {
		t.Helper()
		seedExec(t, database, "the failure ended", `drop trigger dispatch_test_fail_late on `+table)
	}
}

func TestAnAskWhoseWriteFailsAtTheEndLeavesNothingOfItself(t *testing.T) {
	t.Parallel()
	session := outsideSession("session-write-fails-late")
	for _, failure := range []struct{ name, table, condition string }{
		{"with its event", "events", "new.type = 'ask.opened'"},
		{"with its node", "graph_nodes", "new.kind = 'ask'"},
		{"with its follower", "graph_tuples", "new.from_kind = 'ask' and new.kind = 'followed_by'"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			handler := withDeadline(t, rig.handler)
			const spec = "The quick brown fox.\n"
			anchored := createOutsideIssue(t, handler, "LATE", "An anchored question", spec)
			approved := createOutsideIssue(t, handler, "LATE", "An approval request", spec)
			written := createOutsideIssue(t, handler, "LATE", "A question block", spec)
			for _, issue := range []outsideIssue{anchored, approved, written} {
				rig.settle(t, issue.Spec)
			}
			ask := func() *httptest.ResponseRecorder {
				return session.send(t, handler, http.MethodPost, "/api/v2/issues/"+anchored.Key+"/asks", map[string]any{
					"question": "Why brown?", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
				})
			}
			request := func() *httptest.ResponseRecorder {
				return session.send(t, handler, http.MethodPost, approvalRequestsAt("v1", approved.Spec), map[string]any{"summary": "As it stands."})
			}
			before := map[string]int{}
			for _, issue := range []outsideIssue{anchored, approved} {
				before[issue.Key] = len(outsideEventsOf(t, handler, issue.Key))
			}

			attempts, end := lateFailure(t, rig.database, failure.table, failure.condition)
			for what, send := range map[string]func() *httptest.ResponseRecorder{"the anchored question": ask, "the approval request": request} {
				failed := attempts()
				requireOutsideRefusal(t, what+" whose commit fails", send(), http.StatusInternalServerError, "INTERNAL")
				if attempts() == failed {
					t.Fatalf("%s reached no failing commit, so this proves nothing", what)
				}
			}
			failed := attempts()
			session.must(t, handler, http.MethodPost, "/api/v2/artifacts/"+written.Spec+"/edits",
				outsideInsert(outsideAskBlock("late", "Which way?\n\n- Left: West.\n- Right: East.")), http.StatusOK)
			rig.documents.SettleNow(written.Spec)
			testwait.Until(t, "the settlement of the question block to reach its failing commit (the failed commits)", func() (int, bool) {
				count := attempts()
				return count, count > failed
			})

			for _, issue := range []outsideIssue{anchored, approved, written} {
				if asks := outsideAsksOf(t, handler, issue.Key, "all"); len(asks) != 0 {
					t.Errorf("%s holds the asks %s after the failed write, want none", issue.Key, outsideJSON(t, asks))
				}
				if opened := outsideEventsOfType(outsideEventsOf(t, handler, issue.Key), "ask.opened"); len(opened) != 0 {
					t.Errorf("%s holds %d ask.opened after the failed write, want none", issue.Key, len(opened))
				}
			}
			for _, issue := range []outsideIssue{anchored, approved} {
				if events := len(outsideEventsOf(t, handler, issue.Key)); events != before[issue.Key] {
					t.Errorf("the failed write appended %d events to %s, want none", events-before[issue.Key], issue.Key)
				}
			}
			if marks := outsideAskMarks(t, rig, anchored.Spec); len(marks) != 0 {
				t.Errorf("the failed question left its mark on %q", marks)
			}
			if versions := outsideVersionsOf(t, handler, anchored.Spec); versions != 1 {
				t.Errorf("the failed question left the document at %d versions, want 1", versions)
			}
			if approval := readApproval(t, handler, approved.Spec).Approval; approval == nil || approval.State != "draft" {
				t.Errorf("the failed request left the approval %+v, want a draft", approval)
			}

			end()
			for what, send := range map[string]func() *httptest.ResponseRecorder{"the anchored question": ask, "the approval request": request} {
				if again := send(); again.Code != http.StatusCreated {
					t.Fatalf("%s sent again: status=%d body=%s, want 201", what, again.Code, again.Body.String())
				}
			}
			rig.settle(t, written.Spec)
			for _, issue := range []outsideIssue{anchored, approved, written} {
				asks := outsideAsksOf(t, handler, issue.Key, "open")
				if len(asks) != 1 || asks[0].Author != session.actor() || !slices.Equal(asks[0].followers(), []string{session.session}) {
					t.Fatalf("%s holds the open asks %s, want the session's one, which the session follows", issue.Key, outsideJSON(t, asks))
				}
				if edges := outsideReferences(t, handler, asks[0], "followed_by"); !slices.Equal(edges, []string{"followed_by session " + session.session}) {
					t.Errorf("the graph states the followers %v of the ask of %s, want the session", edges, issue.Key)
				}
				if opened := outsideEventsOfType(outsideEventsOf(t, handler, issue.Key), "ask.opened"); len(opened) != 1 || opened[0].Payload.ID != asks[0].ID {
					t.Errorf("%s holds the ask.opened %+v, want one, of its ask", issue.Key, opened)
				}
			}
			if marks := outsideAskMarks(t, rig, anchored.Spec); !slices.Equal(marks, []string{"brown"}) {
				t.Errorf("the question sent again marks %q, want its quote", marks)
			}
		})
	}
}
