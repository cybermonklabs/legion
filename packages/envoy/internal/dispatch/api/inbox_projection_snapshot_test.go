package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestMeInboxProjectsApprovalActorsWithItsSnapshotGrants(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	issue := rig.issue(t, brokerTestProject, "Readable snapshot approval", map[string]any{"spec": "# Spec\n\nReadable specification."})
	hiddenIssue := rig.issue(t, privateTestProject, "Private approval session", nil)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, snapshotReader, "full", privateTestProject)
	const writer = "inbox-private-requester"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "inbox-private-session", []string{privateTestProject}
	rig.broker.Says(writer, answer)
	owner := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	requested := rig.send(t, writer, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "request approval from a foreign private session", requested, http.StatusCreated)
	opened := decodeBody[struct {
		Ask      *model.Ask             `json:"ask"`
		Approval model.ArtifactApproval `json:"approval"`
	}](t, requested)
	if opened.Ask == nil || opened.Approval.RequestedBy == nil || opened.Approval.RequestedBy.Kind != "session" ||
		opened.Approval.RequestedBy.Project == nil || *opened.Approval.RequestedBy.Project != privateTestProject {
		t.Fatalf("approval request did not record its foreign session: %s", requested.Body)
	}
	actor := *opened.Approval.RequestedBy
	const renewer = "inbox-private-renewer"
	renewing := liveNamedToken(rig.caller.jkt)
	renewing.Session, renewing.Projects = "inbox-private-renewing-session", []string{privateTestProject}
	rig.broker.Says(renewer, renewing)
	renewed := rig.send(t, renewer, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "renew approval before the snapshot cut", renewed, http.StatusOK)
	if got := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, renewed).Ask.ID; got != opened.Ask.ID {
		t.Fatalf("renewal replaced the snapshot approval: %s", renewed.Body)
	}
	artifact := decodeBody[model.Artifact](t, rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+owner.PrimaryArtifactID, nil))
	reason := "Name the rollback path."
	var review model.ArtifactReview
	accessWrite(t, rig.database, "record the stored session review", func(tx pgx.Tx) error {
		var err error
		review, _, err = writeReviewInTx(t.Context(), tx, rig.deps.Events, artifact, 1, "changes_requested", docs.ReviewKindPerson, actor, &reason, nil)
		return err
	})
	cut := cutAfterSettling(t, rig.database, func() {
		awaitSettledDocuments(t, rig.database)
		safeHorizon(t, rig.served)
	})
	stored := func() string {
		t.Helper()
		var raw string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'review', (select actor from artifact_reviews where id = $1::text::uuid),
				'request', (select author from asks where id = $2::text::uuid),
				'events', (select jsonb_agg(jsonb_build_object('actor', actor, 'payload', payload) order by id)
					from events where issue_key = $3))::text
		`, review.ID, opened.Ask.ID, issue).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := stored()
	setAccess := func(grant bool) {
		t.Helper()
		accessWrite(t, rig.database, "change the approval reader's private-project access", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			if grant {
				_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, snapshotReader, by)
				return err
			}
			_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, snapshotReader, by)
			return err
		})
	}
	for _, atCut := range []bool{false, true} {
		for _, trees := range []bool{false, true} {
			target := "/api/v2/me/inbox?waiting_on=anyone&issue=" + issue
			if atCut {
				target = withAsOf(t, target, cut)
			}
			get := func() *httptest.ResponseRecorder {
				t.Helper()
				request := withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), snapshotReader)
				if trees {
					request.Header.Set(displayTreesHeader, "1")
				}
				response := rig.serve(request)
				requireTaken(t, "read the snapshot approval Inbox", response, http.StatusOK)
				return response
			}
			assertGate := func(response *httptest.ResponseRecorder, want model.Actor) {
				t.Helper()
				body := decodeBody[struct {
					Items []struct {
						Ask *struct {
							ID           string                          `json:"id"`
							Issue        *inboxIssue                     `json:"issue"`
							ApprovalGate []displaymodel.ApprovalGateLine `json:"approval_gate"`
							Author       model.Actor                     `json:"author"`
							Thread       struct {
								Followers []model.AskFollower `json:"followers"`
							} `json:"thread"`
						} `json:"ask"`
					} `json:"items"`
				}](t, response)
				for _, entry := range body.Items {
					if entry.Ask == nil || entry.Ask.ID != opened.Ask.ID {
						continue
					}
					if entry.Ask.Issue == nil || entry.Ask.Issue.Key != issue {
						t.Fatalf("snapshot Inbox lost the readable issue: %s", response.Body)
					}
					if !reflect.DeepEqual(entry.Ask.Author, want) {
						t.Fatalf("snapshot approval author=%+v want=%+v: %s", entry.Ask.Author, want, response.Body)
					}
					for _, session := range []string{actor.ID, renewing.Session} {
						follows := false
						for _, follower := range entry.Ask.Thread.Followers {
							follows = follows || follower.SessionID == session
						}
						if follows != (want.Kind == "session") {
							t.Fatalf("snapshot approval follower %s visible=%t want=%t", session, follows, want.Kind == "session")
						}
					}
					if want.Kind == "system" {
						for _, hidden := range []string{actor.ID, renewing.Session, privateTestProject} {
							if strings.Contains(response.Body.String(), hidden) {
								t.Fatalf("snapshot approval response disclosed %q: %s", hidden, response.Body)
							}
						}
					}
					for _, line := range entry.Ask.ApprovalGate {
						if line.ArtifactID == nil || *line.ArtifactID != owner.PrimaryArtifactID || line.Approval == nil {
							continue
						}
						approval := line.Approval
						if approval.RequestedBy == nil || !reflect.DeepEqual(*approval.RequestedBy, want) ||
							approval.By == nil || !reflect.DeepEqual(*approval.By, want) {
							t.Fatalf("cut=%t trees=%t: requester=%+v reviewer=%+v want=%+v: %s", atCut, trees, approval.RequestedBy, approval.By, want, response.Body)
						}
						if approval.State != "awaiting" || approval.AskID == nil || *approval.AskID != opened.Ask.ID ||
							approval.Version == nil || *approval.Version != 1 || approval.Reason == nil || *approval.Reason != reason {
							t.Fatalf("snapshot projection changed the approval facts: %s", response.Body)
						}
						if trees != (len(approval.ReasonTree) != 0) {
							t.Fatalf("cut=%t trees=%t: approval reason tree=%s", atCut, trees, approval.ReasonTree)
						}
						if atCut && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
							t.Fatalf("historical approval read changed its cut: %s", response.Header())
						}
						return
					}
					t.Fatalf("snapshot Inbox lost the readable gate: %s", response.Body)
				}
				t.Fatalf("snapshot Inbox lost the readable ask: %s", response.Body)
			}
			setAccess(true)
			requireTaken(t, "read the foreign session's issue before revoke", dispatchRequest(t, rig.handler, http.MethodGet,
				"/api/v1/issues/"+hiddenIssue, nil, snapshotReader), http.StatusOK)
			assertGate(get(), actor)
			awaitBackgroundWrites(t, rig.served)
			hook.act = func() { setAccess(false) }
			hook.ran.Store(false)
			hook.armed.Store(true)
			response := get()
			if !hook.ran.Load() {
				t.Fatal("Inbox did not reach the ordinary-viewer late-revoke boundary")
			}
			assertGate(response, model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID})
			requireTaken(t, "hide the foreign session's issue after revoke", dispatchRequest(t, rig.handler, http.MethodGet,
				"/api/v1/issues/"+hiddenIssue, nil, snapshotReader), http.StatusNotFound)
		}
	}
	if after := stored(); after != before {
		t.Fatalf("snapshot response projection changed stored actors: before=%s after=%s", before, after)
	}
}
