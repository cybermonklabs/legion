package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func askerRowsOf(t *testing.T, h *harness, issue, selected string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select `+selected+` from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	return held
}

func askerRowsWhole(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person, operation)::text`)
}

func standingAsker(t *testing.T, h *harness, asker record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker)
		if err == nil && !recorded {
			err = fmt.Errorf("an asker of %s already stands at sequence %d", asker.Issue, asker.ReadingSeq)
		}
		return err
	}); err != nil {
		t.Fatalf("record the asker of another route's write: %v", err)
	}
}

func applyEcho(t *testing.T, h *harness, id string, echo intake.DispatchIssue) intake.DispatchIssue {
	t.Helper()
	seen := &factRecorder{}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", id, echo, seen); err != nil {
		t.Fatalf("apply the echo %s of %s: %v", id, echo.Key, err)
	}
	facts := seen.recorded()
	if len(facts) != 1 {
		t.Fatalf("the handlers saw %d facts for the echo %s, want one", len(facts), id)
	}
	return facts[0].(intake.DispatchIssue)
}

func TestAnAcceptanceRecordsItsRequestWithNoAsker(t *testing.T) {
	t.Parallel()
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	var during []string
	var sent string
	statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, _ int) (dispatch.Issue, bool, error) {
		during, sent = askerRowsWhole(t, h, "LEGION-208"), write.Key
		return dispatch.Issue{}, false, nil
	}
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{fmt.Sprintf(`(7,retro,"","",%s)`, sent)}; !slices.Equal(during, want) {
		t.Fatalf("the rows of LEGION-208 while the acceptance went = %q, want its own under its key, %q", during, want)
	}
	if echo := applyEcho(t, h, "acceptance-echo",
		intake.DispatchIssue{Key: "LEGION-208", Seq: 8, Type: "issue.updated", Status: "retro", DaemonActor: true}); echo.Requester != "" {
		t.Fatalf("the acceptance's event reached the handlers as %+v, want it with no asker", echo)
	}
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after its event = %q, want none", left)
	}

	h, _, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after Dispatch refused the acceptance = %q, want none", left)
	}
}

const writeBackIssue = "LEGION-208"

func TestOnlyARefusalThatSettlesTheWriteBackDropsItsRow(t *testing.T) {
	t.Parallel()
	const priorKey = "legion:write_back:LEGION-208:earlier"
	for _, tc := range []struct {
		name                  string
		status                int
		code                  string
		retry, replay, noEcho bool
		keep                  bool
	}{
		{name: "first refusal", status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "new refusal of a retried write", status: http.StatusConflict, code: dispatch.ParentStatusConflict, retry: true, keep: true},
		{name: "replayed refusal of a retried write", status: http.StatusConflict, code: dispatch.ParentStatusConflict, retry: true, replay: true},
		{name: "key names another request", status: http.StatusUnprocessableEntity, code: dispatch.IdempotencyKeyReused, keep: true},
		{name: "refusal does not echo the key", status: http.StatusNotFound, code: "NOT_FOUND", noEcho: true, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, remote := newSignOffWriteBackHarness(t, func(w http.ResponseWriter, r *http.Request) {
				if key := r.Header.Get(dispatch.IdempotencyKeyHeader); tc.retry && key != priorKey {
					t.Errorf("the rollback uses key %q, want the standing write's key %q", key, priorKey)
				}
				if tc.noEcho {
					w.Header().Del(dispatch.IdempotencyKeyHeader)
				}
				if tc.replay {
					w.Header().Set(dispatch.IdempotencyReplayedHeader, "?1")
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":%q,"error":"Dispatch could not restore the status"}`, tc.code)
			}, nil)
			standingAsker(t, h, record.OwnWriteAsker{Issue: writeBackIssue, ReadingSeq: 4, Status: "backlog", Requester: claim.RoleController,
				Operation: "legion:outbox:4"})
			standingAsker(t, h, record.OwnWriteAsker{Issue: "LEGION-207", ReadingSeq: 3, Status: "backlog", Operation: "legion:outbox:3"})
			if tc.retry {
				standingAsker(t, h, record.OwnWriteAsker{Issue: writeBackIssue, ReadingSeq: 8, Status: "needs_review", Requester: claim.RoleArchitect,
					Operation: priorKey})
			}

			message := refused(t, signOffOf(t, h), http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
			want := "writing needs_review back failed"
			if tc.keep {
				want = "it may have landed"
			}
			if !strings.Contains(message, want) || !strings.Contains(message, tc.code) {
				t.Errorf("the sign-off's refusal = %q, want %q and %s", message, want, tc.code)
			}
			setBackQueued(t, h, writeBackIssue, "retro", "needs_review", 7)
			if issue, err := remote.IssueRow(t.Context(), writeBackIssue); err != nil || issue.Status != "retro" || issue.LastSeq != 8 {
				t.Fatalf("Dispatch shows %s at %d (%v), want the sign-off's retro at 8", issue.Status, issue.LastSeq, err)
			}
			wantRows := []string{`(4,backlog,controller)`, `(7,retro,"")`}
			if tc.keep {
				wantRows = append(wantRows, `(8,needs_review,architect)`)
			}
			if got := askerRowsOf(t, h, writeBackIssue, `row(reading_seq, status, requester)::text`); !slices.Equal(got, wantRows) {
				t.Fatalf("the status writes of %s = %q, want %q", writeBackIssue, got, wantRows)
			}
			if tc.retry && tc.keep {
				if got := askerRowsOf(t, h, writeBackIssue, `row(reading_seq, operation)::text`); !slices.Contains(got, "(8,"+priorKey+")") {
					t.Errorf("the retried write's key is missing after the fresh refusal: %q", got)
				}
			}
			if got, want := askerRowsOf(t, h, "LEGION-207", `row(reading_seq, status, operation)::text`), []string{`(3,backlog,legion:outbox:3)`}; !slices.Equal(got, want) {
				t.Errorf("another issue's status writes = %q, want %q", got, want)
			}
		})
	}
}

func TestALandedWriteBackReportsItsRecordPreparationFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{name: "event log read fails", err: errors.New("read Dispatch events: Dispatch is starting"), code: "DISPATCH_FAILED"},
		{name: "repository read fails", err: errors.New("read the repository: GitHub answered 502"), code: "DISPATCH_FAILED"},
		{name: "preparation asks to retry later", err: &intake.RetryLater{After: time.Second, Waiting: true,
			Err: errors.New("an earlier write's event is not applied yet")}, code: "STATUS_APPLY_BACKOFF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, remote := newSignOffWriteBackHarness(t, nil, func(_ context.Context, fact intake.DispatchIssue) (intake.DispatchIssue, error) {
				if fact.Key != writeBackIssue || fact.Status != "needs_review" || fact.Seq != 9 ||
					fact.Delivered == nil || fact.Delivered.Seq != 9 || !fact.Delivered.DaemonActor {
					t.Errorf("preparation received %+v (event %+v), want the daemon's restored needs_review at 9", fact, fact.Delivered)
				}
				return fact, tc.err
			})
			refused(t, signOffOf(t, h), http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
			if issue, err := remote.IssueRow(t.Context(), writeBackIssue); err != nil || issue.Status != "needs_review" || issue.LastSeq != 9 {
				t.Fatalf("Dispatch shows %s at %d (%v), want needs_review restored at 9", issue.Status, issue.LastSeq, err)
			}
			line := oneStatusLine(t, h, "api: an acceptance's status was written back in Dispatch, but the record did not take the write; the event of the acceptance's own write may still reach it")
			wantLineNames(t, line, map[string]string{"level": "WARN", "issue": writeBackIssue, "act": "sign_off", "status": "needs_review", "code": tc.code})
			if !strings.Contains(line["reason"], tc.err.Error()) {
				t.Errorf("the rollback warning's reason = %q, want the preparation error %q", line["reason"], tc.err)
			}
			if got, want := askerRowsOf(t, h, writeBackIssue, `row(reading_seq, status, requester, landed_seq)::text`),
				[]string{`(7,retro,"",0)`, `(8,needs_review,architect,9)`}; !slices.Equal(got, want) {
				t.Errorf("the sign-off's status writes = %q, want the landed rollback kept for its Dispatch event: %q", got, want)
			}
			var recordedSeq int64
			if err := h.store.Pool().QueryRow(t.Context(), "select last_dispatch_seq from issues where key = $1", writeBackIssue).Scan(&recordedSeq); err != nil || recordedSeq != 7 {
				t.Errorf("the daemon last took Dispatch at %d (%v), want 7: preparation failed before applying the rollback", recordedSeq, err)
			}
			if rows := outboxRowsOf(t, h, writeBackIssue); rows != 0 {
				t.Errorf("the outbox holds %d rows after the rollback landed, want none", rows)
			}
		})
	}
}

func newSignOffWriteBackHarness(t *testing.T, refuseRollback http.HandlerFunc, prepare func(context.Context, intake.DispatchIssue) (intake.DispatchIssue, error)) (*harness, *dispatch.HTTPClient) {
	t.Helper()
	h := newHarness(t)
	var mu sync.Mutex
	issue := struct {
		Key     string `json:"key"`
		Status  string `json:"status"`
		LastSeq int64  `json:"last_seq"`
	}{Key: writeBackIssue, Status: "needs_review", LastSeq: 7}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+writeBackIssue && r.URL.RawQuery == "exclude=artifacts":
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/issues/"+writeBackIssue:
			var patch struct {
				Status        string `json:"status"`
				Sequence      int64  `json:"expected_sequence"`
				CheckChildren bool   `json:"refuse_open_foreign_children"`
			}
			key := r.Header.Get(dispatch.IdempotencyKeyHeader)
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || patch.Sequence != issue.LastSeq || key == "" ||
				!(issue.Status == "needs_review" && patch.Status == "retro" && patch.CheckChildren ||
					issue.Status == "retro" && patch.Status == "needs_review" && !patch.CheckChildren) {
				t.Errorf("unexpected Dispatch status PATCH: %+v, key %q, when the issue shows %+v (%v)", patch, key, issue, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
			if patch.Status == "needs_review" {
				var storedKey string
				err := h.store.Pool().QueryRow(r.Context(),
					"select operation from own_write_askers where issue = $1 and reading_seq = $2", writeBackIssue, patch.Sequence).Scan(&storedKey)
				if err != nil || storedKey != key {
					t.Errorf("the rollback's recorded key at send = %q (%v), want its request key %q", storedKey, err, key)
				}
				if refuseRollback != nil {
					refuseRollback(w, r)
					return
				}
			}
			issue.Status = patch.Status
			issue.LastSeq++
		default:
			t.Errorf("unexpected Dispatch call %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(issue); err != nil {
			t.Errorf("send the Dispatch issue: %v", err)
		}
	}))
	t.Cleanup(remote.Close)

	client := dispatch.New(remote.URL, DaemonAPIVersion(), remote.Client().Transport)
	log := slog.New(slog.NewTextHandler(h.serverLog, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject}, log, workflowtest.Core)
	seedTree(t, h, writeBackIssue)
	setIssue(t, h, writeBackIssue, func(issue *record.Issue) { issue.Phase = phase.Accepting })
	recordSaw(t, h, writeBackIssue, "needs_review", "needs_review", 7)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: client,
		Acceptance: engine, PrepareRepository: prepare, Log: log,
		AfterSignOffStatusWrite: func(_ context.Context, parent string) {
			recordtest.Seed(t, h.store.Pool(), record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: parent, Project: testProject, Title: "LEGION-209", Parent: &parent, Generation: 1, Status: "in_progress"}, phase.Planning)
		},
	}).Handler
	return h, client
}
