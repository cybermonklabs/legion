package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestOutboxReadsOnlyTheNewestPersonApprovedVerification(t *testing.T) {
	t.Parallel()
	const document = "verification-md"
	const branch = "legion/LEGION-208.a"
	const historyPath = "/api/v1/artifacts/" + document + "/reviews"
	const humanApprovals = `{"version":2,"state":"approved","kind":"person","actor":{"kind":"user","id":"alice"}},
		{"version":1,"state":"approved","kind":"person","actor":{"kind":"user","id":"alice"}}`
	const sessionApproval = `{"version":3,"state":"approved","kind":"person","actor":{"kind":"session","id":"ses_agent"}}`
	verification := dispatch.Artifact{ID: document, Slug: dispatch.VerificationSlug, Kind: "doc", Role: dispatch.ArtifactRoleVerification, LatestVersion: 4}
	for _, tc := range []struct {
		name        string
		artifact    dispatch.Artifact
		history     string
		wantNotices int
	}{
		{name: "person approved v2 before the plan took effect", artifact: verification, history: "[" + humanApprovals + "," + sessionApproval + "]", wantNotices: 1},
		{name: "only a session approved", artifact: verification, history: "[" + sessionApproval + "]"},
		{name: "no Verification document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := taskBranchIssue
			issue.Phase = phase.Admitted
			putOutboxIssue(t, pool, records, issue)
			engine := workflow.New(records, workflow.Config{Project: issue.Project}, quietLogger(), workflowtest.Core)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s: %v, refusal %+v", id, err, result.Refusal)
				}
			}
			approval := intake.DispatchArtifact{Key: issue.Key, ArtifactID: document, Kind: intake.DispatchArtifactApproved,
				Version: 2, Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: 2}}
			if tc.wantNotices > 0 {
				apply("approval before plan is in force", approval)
			}
			apply("give plan after reading the clean version", intake.PlanGiven{
				Issue: issue.Key, Generation: issue.Generation, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect),
				Plan: stepplan.Plan{ArtifactID: "plan-md", Version: 1, Tasks: []stepplan.Task{
					{ID: "a", Steps: []stepplan.Step{{Role: "implementer", Key: "a"}}, Text: "Implement the input."},
					{ID: "b", Needs: []string{"a"}, Steps: []stepplan.Step{{Role: "implementer", Key: "b"}}, Text: "Ship it."},
				}},
				VerificationBranches: []stepplan.CheckBranches{{Check: "scope", Branches: "main"}},
			})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != historyPath || tc.history == "" {
					t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.history)
			}))
			defer server.Close()
			client := &verificationReadBoard{outboxDispatch: &outboxDispatch{}, history: dispatch.New(server.URL, nil), artifact: tc.artifact,
				document: dispatch.DocumentVersion{ArtifactID: document, IssueKey: issue.Key, Version: 2,
					Blocks: []dispatch.DocumentBlock{{ID: "scope", Type: record.CheckBlockType, Attributes: map[string]string{"branches": branch}}}}}
			handler := &outboxFactHandler{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: issue.Project, records: records, dispatch: client,
				handlers: []intake.Handler{handler, engine}, now: time.Now}
			var queued []record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				queued, err = records.DueRows(ctx, tx, issue.Project, issue.Key, []record.OutboxKind{record.OutboxKindVerificationBranchesRead}, time.Now())
				return err
			}); err != nil || len(queued) != 1 {
				t.Fatalf("plan activation queued %d due Verification reads, want one: %v", len(queued), err)
			}
			if err := runner.runRow(ctx, queued[0]); err != nil {
				t.Fatalf("run approved Verification read: %v", err)
			}
			var pending bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, queued[0].ID).Scan(&pending); err != nil || pending {
				t.Fatalf("completed read row %d still pending: %t, err %v", queued[0].ID, pending, err)
			}
			assertNotices := func() {
				t.Helper()
				got := noticesOfKind(t, pool, issue.Key, record.VerificationBranchEntryNotice)
				if len(got) != tc.wantNotices {
					t.Fatalf("got %d notices, want %d: %+v", len(got), tc.wantNotices, got)
				}
				if len(got) > 0 && (got[0].Role != claim.RoleArchitect || !strings.Contains(got[0].Reason, "approved version 2") ||
					!strings.Contains(got[0].Reason, "Check scope names branch "+branch+", but task a")) {
					t.Fatalf("notice did not identify the architect, approved version, check, branch and task: %+v", got[0])
				}
			}
			facts := handler.facts()
			if len(facts) != tc.wantNotices {
				t.Fatalf("got %d facts, want %d: %+v", len(facts), tc.wantNotices, facts)
			}
			assertNotices()
			if tc.wantNotices != 0 {
				apply("same read applied again", facts[0])
				approval.VerificationBranches = []stepplan.CheckBranches{{Check: "scope", Branches: branch}}
				apply("same approval prepared after the plan was in force", approval)
				assertNotices()
			}
		})
	}
}

func TestVerificationBranchesReadEndsOnlyOnPermanentDispatchRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status      int
		code        string
		fromReviews bool
		wantKept    bool
	}{
		{status: http.StatusNotFound, code: dispatch.IssueNotFound},
		{status: http.StatusNotFound, code: dispatch.ArtifactNotFound, fromReviews: true},
		{status: http.StatusNotFound, code: "NOT_FOUND", wantKept: true},
		{status: http.StatusBadRequest, code: "INVALID_REQUEST", wantKept: true},
		{status: http.StatusServiceUnavailable, code: "UNAVAILABLE", wantKept: true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := taskBranchIssue
			putOutboxIssue(t, pool, records, issue)
			artifactsPath := "/api/v1/issues/" + issue.Key + "/artifacts"
			refusedPath := artifactsPath
			if tc.fromReviews {
				refusedPath = "/api/v1/artifacts/verification-art/reviews"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == refusedPath:
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"code":%q,"error":"cannot read"}`, tc.code)
				case r.Method == http.MethodGet && r.URL.Path == artifactsPath:
					fmt.Fprint(w, `[{"id":"verification-art","slug":"verification-md","kind":"doc","role":"verification","versions":[{"number":1}]}]`)
				default:
					t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			now := time.Now()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.VerificationBranchesRead{}, now))
			row := claimDueOutboxRow(t, pool, records, now)
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: dispatch.New(server.URL, nil), now: time.Now}
			err := runner.execute(ctx, row)
			var refusal *dispatch.Error
			if !errors.As(err, &refusal) || refusal.Status != tc.status || refusal.Code != tc.code {
				t.Fatalf("execute = %v, want Dispatch's %d %s", err, tc.status, tc.code)
			}
			if tc.fromReviews && !errors.Is(err, dispatch.ErrDocumentNotFound) {
				t.Fatalf("execute = %v, want the reviews read's ErrDocumentNotFound", err)
			}
			runner.settle(ctx, row, err)
			var kept bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, row.ID).Scan(&kept); err != nil || kept != tc.wantKept {
				t.Fatalf("outbox row kept = %t (%v), want %t after %s", kept, err, tc.wantKept, tc.code)
			}
		})
	}
}

func TestVerificationBranchesReadWithoutDispatchReturnsAnError(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, taskBranchIssue.Key, record.VerificationBranchesRead{}, time.Now())
	if err := (&outbox{}).execute(t.Context(), row); err == nil || !strings.Contains(err.Error(), "no Dispatch client") {
		t.Fatalf("execute = %v, want an error for the missing Dispatch client", err)
	}
}

type verificationReadBoard struct {
	*outboxDispatch
	history  *dispatch.HTTPClient
	artifact dispatch.Artifact
	document dispatch.DocumentVersion
}

func (d *verificationReadBoard) Artifacts(_ context.Context, issue string) ([]dispatch.Artifact, error) {
	if issue != d.document.IssueKey {
		return nil, fmt.Errorf("unexpected issue: %s", issue)
	}
	artifacts := []dispatch.Artifact{{ID: "other-md", Kind: "doc", Slug: "other-md", LatestVersion: 7}}
	if d.artifact.ID != "" {
		artifacts = append(artifacts, d.artifact)
	}
	return artifacts, nil
}

func (d *verificationReadBoard) ApprovedVersionBefore(ctx context.Context, artifact string, version int) (int, []dispatch.Review, error) {
	return d.history.ApprovedVersionBefore(ctx, artifact, version)
}

func (d *verificationReadBoard) PlanDocument(_ context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	if artifact != d.document.ArtifactID || version != d.document.Version {
		return dispatch.DocumentVersion{}, fmt.Errorf("unexpected document read: %s v%d", artifact, version)
	}
	return d.document, nil
}
