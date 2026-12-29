package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type planHolder struct{ issue, run string }

type planHolderRig struct {
	taskWorkflowRig
	plan      model.Artifact
	architect tourCaller
	teams     http.Handler
}

func newPlanHolderRig(t *testing.T, text string) planHolderRig {
	t.Helper()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	plan := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", text)
	selected := uploadIssueDocument(t, source.handler, source.issue.Key, "workflow.md", ":::plan_task{#work}\nCarry out the work.\n:::\n")
	wantStatus(t, "select the workflow document by version", source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{graphTask("work")}}), http.StatusOK)
	return planHolderRig{taskWorkflowRig: source, plan: plan, architect: source.worker(t, "session-architect"), teams: source.handler}
}

func (rig planHolderRig) callOfTeam(t *testing.T, path string, caller tourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	rig.teams.ServeHTTP(response, rig.requestFor(t, http.MethodPost, path, caller, body))
	return response
}

func (rig planHolderRig) team(t *testing.T, title string) planHolder {
	t.Helper()
	return rig.activate(t, createProjectIssue(t, rig.handler, legionProjectOf(rig.issue.Key), title, "Team scope"))
}

func (rig planHolderRig) activate(t *testing.T, issue string) planHolder {
	t.Helper()
	return planHolder{issue: issue, run: activateTaskTeam(t, taskWorkflowRig{routeTour: rig.routeTour, issue: tourIssue{Key: issue}, daemon: rig.daemon})}
}

func (rig planHolderRig) teamThatATakeLocksFirst(t *testing.T) planHolder {
	t.Helper()
	for _, title := range []string{
		"Weathered copper kettle", "Migrating geese at dusk", "Bicycle pump repair", "Volcanic soil sample", "Orchestra seating chart",
		"Lighthouse paint order", "Frozen dumpling recipe", "Satellite antenna bolts", "Origami crane lesson", "Harbour tide tables",
	} {
		issue := createProjectIssue(t, rig.handler, legionProjectOf(rig.issue.Key), title, "Team scope")
		var first bool
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `select hashtext($1) < hashtext($2)`,
			store.IssueOwner(issue).LockKey(), store.IssueOwner(rig.issue.Key).LockKey()).Scan(&first); err != nil {
			t.Fatalf("read the order in which owner_lock takes %s and %s: %v", issue, rig.issue.Key, err)
		}
		if first {
			return rig.activate(t, issue)
		}
	}
	t.Fatalf("owner_lock takes %s before each issue that this test made: give it more titles", rig.issue.Key)
	return planHolder{}
}

func (rig planHolderRig) take(t *testing.T, holder planHolder) string {
	t.Helper()
	workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source workflow",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
		t.Fatalf("no plan task in the source workflow: %+v", workflow)
	}
	return decodeBody[taskTakeResult](t, wantStatus(t, "take the source plan for "+holder.issue, rig.callOfTeam(t, "/tasks/@plan/take", rig.daemon,
		outsideTaskTakeBody(holder.issue, holder.run, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)).Attempt
}

func (rig planHolderRig) giveBack(t *testing.T, holder planHolder, attempt string) {
	t.Helper()
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "close the plan attempt of "+holder.issue, rig.callOfTeam(t, "/tasks/@plan/release/close", tourPerson("alice"),
		map[string]any{"team_run": holder.run, "attempt": attempt}), http.StatusOK))
	wantStatus(t, "give the plan of "+holder.issue+" back", rig.callOfTeam(t, "/tasks/@plan/release/open", tourPerson("alice"),
		map[string]any{"team_run": holder.run, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
}

func (rig planHolderRig) hold(t *testing.T, issue string) pgx.Tx {
	t.Helper()
	held, err := rig.database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatalf("hold issue %s: %v", issue, err)
	}
	testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
	return held
}

func commitHeld(t *testing.T, held pgx.Tx) {
	t.Helper()
	if err := held.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("let the held issue go: %v", err)
	}
}

func (rig planHolderRig) send(t *testing.T, method, path string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := rig.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: path}}, tourRequest{As: rig.architect, Body: body}, "")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(request) }()
	return answered
}

func (rig planHolderRig) upload(t *testing.T, text string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.send(t, http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/artifacts", map[string]any{
		"name": "plan.md", "content": text + "\n", "precondition": uploadBase(t, rig.handler, rig.plan.ID),
	})
}

func (rig planHolderRig) awaitInMemory(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	if response, early := storetest.AwaitWriterInMemory(t, rig.database, what, answered); early {
		t.Fatalf("%s answered while the issue of the plan's holder was busy: %d %s", what, response.Code, response.Body.String())
	}
}

func (rig planHolderRig) requireUploaded(t *testing.T, text string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, "upload the plan as its holder", testwait.Receive(t, "the upload of the plan to answer", answered), http.StatusCreated)
	if stored := storedDocumentText(t, rig.database, rig.plan.ID); !strings.Contains(stored, text) {
		t.Errorf("the stored plan after the upload = %q, want it to hold %q", stored, text)
	}
}

func TestAPlanHoldersWritesWaitForTheHoldersIssueWithNoConnection(t *testing.T) {
	t.Parallel()
	const replaced, rejected, deleted = "The paragraph to replace.", "Words to reject.", "Words to delete."
	rig := newPlanHolderRig(t, strings.Join([]string{"The original plan.", replaced, rejected, deleted}, "\n\n"))
	documents := routedDocuments(t, rig.served)
	insertion := func(mark, author, words string) map[string]any {
		writeBrowserMark(t, rig.database, documents, rig.plan.ID, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: mark, Attrs: browserSuggestionAttrs(mark, author, "insert"),
		}, words)
		return map[string]any{
			"body": "Add these words.", "anchor": map[string]string{"artifact": rig.plan.Slug, "mark_id": mark},
			"suggestion": map[string]string{"replace_with": words},
		}
	}
	comments := "/api/v1/issues/" + rig.issue.Key + "/comments"
	replacement := createThreadComment(t, rig.handler, rig.issue.Key, map[string]any{
		"body": "Use the revised phrase.", "anchor": map[string]string{"artifact": rig.plan.Slug, "quote": replaced},
		"suggestion": map[string]string{"replace_with": "The suggested paragraph."},
	}, "alice").ID
	toReject := createThreadComment(t, rig.handler, rig.issue.Key, insertion("reject-insertion", "user:alice", rejected), "alice").ID
	toDelete := decodeBody[model.Comment](t, wantStatus(t, "suggest words as the architect", testwait.Receive(t, "the architect's suggestion",
		rig.send(t, http.MethodPost, comments, insertion("delete-insertion", "session:session-architect", deleted))), http.StatusCreated)).ID
	holder := rig.team(t, "The plan's holder")
	rig.take(t, holder)

	document := "/api/v1/artifacts/" + rig.plan.ID
	for _, test := range []struct {
		name, method, path string
		body               map[string]any
		status             int
		stored             string
	}{
		{"the accept of a suggestion", http.MethodPost, "/api/v1/comments/" + replacement + "/accept", nil, http.StatusOK, "The suggested paragraph."},
		{"the reject of an insertion", http.MethodPost, "/api/v1/comments/" + toReject + "/reject", nil, http.StatusOK, ""},
		{"the delete of an insertion", http.MethodDelete, "/api/v1/comments/" + toDelete, nil, http.StatusOK, ""},
		{"an edit", http.MethodPost, document + "/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "An edit."}},
		}, http.StatusOK, "An edit."},
		{"a named version", http.MethodPost, document + "/versions", map[string]any{"summary": "A version"}, http.StatusCreated, ""},
		{"an upload", http.MethodPost, "/api/v1/issues/" + rig.issue.Key + "/artifacts", map[string]any{
			"name": "plan.md", "content": "An uploaded plan.\n",
		}, http.StatusCreated, "An uploaded plan."},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := test.body
			if test.name == "an upload" {
				body = withFields(body, map[string]any{"precondition": uploadBase(t, rig.handler, rig.plan.ID)})
			}
			held := rig.hold(t, holder.issue)
			answered := rig.send(t, test.method, test.path, body)
			rig.awaitInMemory(t, test.name, answered)
			testwait.Until(t, "only the transaction that holds the holder's issue to use a connection", func() (int32, bool) {
				used := rig.database.Pool.Stat().AcquiredConns()
				return used, used == 1
			})
			commitHeld(t, held)
			wantStatus(t, test.name, testwait.Receive(t, test.name+" to answer once the holder's issue is free", answered), test.status)
			if stored := storedDocumentText(t, rig.database, rig.plan.ID); test.stored != "" && strings.Count(stored, test.stored) != 1 {
				t.Errorf("the stored plan after %s = %q, want %q in it once", test.name, stored, test.stored)
			}
		})
	}
}

func TestWritesThatLockAPlanAndItsHolderInCrossedOrderBothEnd(t *testing.T) {
	t.Parallel()
	rig := newPlanHolderRig(t, "The original plan.")
	holder := rig.teamThatATakeLocksFirst(t)
	rig.take(t, holder)
	for _, test := range []struct {
		name  string
		other bool
	}{{"in one process", false}, {"in two processes, where the other write waits with its lock", true}} {
		t.Run(test.name, func(t *testing.T) {
			begin := rig.database.Pool.BeginInTurn
			if test.other {
				pool := storetest.Reopened(t, rig.database, func(*pgxpool.Config) {}).Pool
				begin = func(ctx context.Context, locks func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
					tx, err := pool.Begin(ctx)
					if err != nil {
						return nil, err
					}
					if err := locks(ctx, tx); err != nil {
						_ = tx.Rollback(ctx)
						return nil, err
					}
					return tx, nil
				}
			}
			holds, proceed := make(chan struct{}), make(chan struct{})
			reach, let := sync.OnceFunc(func() { close(holds) }), sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, let)
			reverse := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() {
				reverse <- func() error {
					tx, err := begin(ctx, func(ctx context.Context, tx pgx.Tx) error {
						if err := store.LockOwner(ctx, tx, store.IssueOwner(holder.issue)); err != nil {
							return err
						}
						reach()
						<-proceed
						return store.LockOwner(ctx, tx, store.IssueOwner(rig.issue.Key))
					})
					if err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
			}()
			testwait.Receive(t, "the reverse write to hold the holder's issue", holds)
			text := "The holder revises the plan " + test.name + "."
			answered := rig.upload(t, text)
			if test.other {
				if response, early, _ := storetest.AwaitOwnerLockWaiter(t, rig.database, "the upload", answered); early {
					t.Fatalf("the upload answered while the holder's issue was busy: %d %s", response.Code, response.Body.String())
				}
			} else {
				rig.awaitInMemory(t, "the upload", answered)
			}
			let()
			if err := testwait.Receive(t, "the write that locks the holder's issue first to end", reverse); err != nil {
				t.Errorf("the write that locks the holder's issue first and the plan's issue second: %v", err)
			}
			rig.requireUploaded(t, text, answered)
		})
	}
}

func TestAPlanUploadFollowsTheHolderThatItFindsAfterItsWait(t *testing.T) {
	t.Parallel()
	rig := newPlanHolderRig(t, "The original plan.")
	rig.teams, _ = oneConnectionHandler(t, rig.served.deps)
	first, next := rig.team(t, "Weathered copper kettle"), rig.team(t, "Migrating geese at dusk")
	attempt := rig.take(t, first)

	t.Run("to the issue of a new holder", func(t *testing.T) {
		const text = "Written for the new holder."
		heldFirst := rig.hold(t, first.issue)
		answered := rig.upload(t, text)
		rig.awaitInMemory(t, "the upload", answered)
		rig.giveBack(t, first, attempt)
		attempt = rig.take(t, next)
		heldNext := rig.hold(t, next.issue)
		commitHeld(t, heldFirst)
		rig.awaitInMemory(t, "the upload", answered)
		commitHeld(t, heldNext)
		rig.requireUploaded(t, text, answered)
	})

	refused := func(t *testing.T, text, code string, status int, change func(t *testing.T, held pgx.Tx)) {
		t.Helper()
		before := uploadedVersionCount(t, rig.database, rig.plan.ID)
		held := rig.hold(t, next.issue)
		answered := rig.upload(t, text)
		rig.awaitInMemory(t, "the upload", answered)
		change(t, held)
		commitHeld(t, held)
		response := testwait.Receive(t, "the upload to answer once the holder's issue is free", answered)
		if refusal := decodeBody[apiErrorBody](t, response); response.Code != status || refusal.Code != code {
			t.Errorf("the upload got %d %+v, want %d %s", response.Code, refusal, status, code)
		}
		if after := uploadedVersionCount(t, rig.database, rig.plan.ID); after != before {
			t.Errorf("the refused upload left %d versions of the plan, want the %d before it", after, before)
		}
		if stored := storedDocumentText(t, rig.database, rig.plan.ID); strings.Contains(stored, text) {
			t.Errorf("the stored plan after the refused upload = %q, want it without %q", stored, text)
		}
	}

	t.Run("and is refused where the holder gave the plan back", func(t *testing.T) {
		refused(t, "Written after the plan went back.", "STATE_STALE", http.StatusConflict, func(t *testing.T, _ pgx.Tx) {
			rig.giveBack(t, next, attempt)
		})
	})

	t.Run("and is refused where another session became the holder's architect", func(t *testing.T) {
		rig.take(t, next)
		refused(t, "Written by an architect who was replaced.", "ROLE_HOLDER_FORBIDDEN", http.StatusForbidden, func(t *testing.T, held pgx.Tx) {
			if _, err := held.Exec(testwait.Context(t), `update issue_role_session_holders set session = 'session-architect-new'
				where issue_key = $1 and role = 'architect'`, next.issue); err != nil {
				t.Fatalf("replace the architect of the plan's holder: %v", err)
			}
		})
	})
}
