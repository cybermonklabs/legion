package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The live approval and parked handover each use their authoritative primary document.
const (
	whoRoot      = "LEGION-900"
	whoDoc       = "artifact-900"
	whoParked    = "LEGION-901"
	whoParkedDoc = "artifact-901"
)

// whoMaker is one column of the readers table: who made a review, as Dispatch records it (its
// actor, its kind, nil where the record holds no `kind` key, and the version a carry carries, nil
// for no carry), and whether the rule of who approved (dispatch.ByPerson) takes it as a person's.
type whoMaker struct {
	name    string
	actor   dispatch.Actor
	kind    *string
	carries *int
	person  bool
}

// whoMakers is the readers table's columns.
func whoMakers() []whoMaker {
	smoke := dispatch.Actor{Kind: "user", ID: "smoke"}
	return []whoMaker{
		{name: "a person", actor: smoke, kind: new("person"), person: true},
		{name: "a person with no kind key", actor: smoke, person: true},
		{name: "a carry of a person's approval", actor: smoke, kind: new("person"), carries: new(1), person: true},
		{name: "a session", actor: dispatch.Actor{Kind: "session", ID: "session-architect"}, kind: new("person")},
		{name: "an App", actor: dispatch.Actor{Kind: "github_app", ID: "legion-implement"}, kind: new("person")},
		{name: "system", actor: dispatch.Actor{Kind: "system", ID: "document-settlement"}, kind: new("person")},
		{name: "the empty kind of a shared token", actor: dispatch.Actor{ID: "shared-token"}, kind: new("person")},
		{name: "an approval naming nobody", actor: dispatch.Actor{}, kind: new("person")},
		{name: "a user with an empty id", actor: dispatch.Actor{Kind: "user"}, kind: new("person")},
		{name: "a plan review", actor: smoke, kind: new("plan_review")},
		{name: "a carry of a plan review", actor: smoke, kind: new("plan_review"), carries: new(1)},
	}
}

// fact is the maker's approval of version of artifact on key as Dispatch's event decodes it, at
// sequence 9.
func (m whoMaker) fact(key, artifact string, version int) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: key, ArtifactID: artifact, Kind: intake.DispatchArtifactApproved, Version: version, Actor: m.actor,
		ReviewKind: m.kind, CarriesVersion: m.carries, CarryKnown: true, Mark: record.EventMark{Seq: 9, At: reviewFixtureTime(9)}}
}

func reviewFixtureTime(hour int) time.Time {
	return time.Date(2026, 11, 20, hour, 0, 0, 0, time.UTC)
}

// listed is the maker's review of version in state, made at at, as Dispatch's review list answers
// it.
func (m whoMaker) listed(state string, version int, at time.Time) map[string]any {
	review := map[string]any{"version": version, "state": state, "actor": map[string]any{"kind": m.actor.Kind, "id": m.actor.ID},
		"created_at": at.Format(time.RFC3339Nano), "reason": nil, "carries_version": nil}
	if m.kind != nil {
		review["kind"] = *m.kind
	}
	if m.carries != nil {
		review["carries_version"] = *m.carries
	}
	if state == "changes_requested" {
		review["reason"] = "name the rollback path"
	}
	return review
}

// reviewList is reviews, newest first, as GET /api/v1/artifacts/{id}/reviews answers them.
func reviewList(reviews ...map[string]any) string {
	raw, err := json.Marshal(append([]map[string]any{}, reviews...))
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// line is the rule's line that names the maker's review of version, as whoLines spells it.
func (m whoMaker) line(version int) string {
	kind := "<nil>"
	if m.kind != nil {
		kind = *m.kind
	}
	return fmt.Sprintf("v%d %s %s", version, m.actor.Name(), kind)
}

// whoLines is every line of the rule of who approved logs holds, as "v<version> <actor> <kind>".
func whoLines(t *testing.T, logs *syncBuffer) []string {
	t.Helper()
	var lines []string
	for _, line := range loggedMessages(t, logs.String(), intake.NotAPersonsApprovalLine) {
		lines = append(lines, fmt.Sprintf("v%v %v %v", line["version"], line["actor"], line["review_kind"]))
	}
	return lines
}

func whoStore(t *testing.T, log *slog.Logger, key string) (*store.Pool, record.Store, *workflow.Engine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	if key != "" {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		openTree(t, pool, "LEGION", key)
	}
	return pool, records, engine
}

func recordedApproval(t *testing.T, pool *store.Pool, key, artifact string, version int) bool {
	t.Helper()
	var approved bool
	if err := pool.QueryRow(t.Context(), `select exists
		(select 1 from design_approvals where issue = $1 and document = $2 and version = $3)`, key, artifact, version).Scan(&approved); err != nil {
		t.Fatalf("read %s's approval of %s: %v", key, artifact, err)
	}
	return approved
}

// whoSite is one row of the readers table: a site that reads who approved, driven through its
// entry point for a maker, answering what it did and the rule's lines it wrote.
type whoSite struct {
	name string
	// run drives the site for maker, with logs and log the daemon's log, and answers what the
	// site did and the rule's lines it wrote (whoLines).
	run func(t *testing.T, maker whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string)
	// want is what the site does for maker; version is the version the rule's line names.
	want    func(maker whoMaker) string
	version int
}

// Each site that reads who approved takes only a person's approval or Dispatch's carry of one,
// whoever else made it: a session, an App, `system`, the empty kind of
// a shared token, an approval naming nobody, a `user` with an empty id, a `plan_review`, or a carry
// of a `plan_review`. Each row drives its site through its entry point, one cell for each maker,
// and each cell asserts the site's outcome and the rule's line (intake.NotAPersonsApprovalLine):
// one naming the review for a maker that is no person, none for a person's approval or its carry.
// The sites are the live approval, handover of a parked root, and design news's review-history read.
func TestEachReaderOfWhoApprovedTakesOnlyAPersonsApprovalOrItsCarry(t *testing.T) {
	t.Parallel()
	opensFor := func(open, closed string) func(whoMaker) string {
		return func(m whoMaker) string {
			if m.person {
				return open
			}
			return closed
		}
	}
	sites := []whoSite{
		{name: "the live approval of the root's primary document", version: 2, want: opensFor("recorded", "not recorded"),
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				pool, _, engine := whoStore(t, log, whoRoot)
				fact := m.fact(whoRoot, whoDoc, 2)
				fact.Issue = &dispatch.Issue{Key: whoRoot, PrimaryArtifactID: whoDoc}
				if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "dispatch-9", fact, engine); err != nil {
					t.Fatalf("apply the approval: %v", err)
				}
				outcome := "not recorded"
				if recordedApproval(t, pool, whoRoot, whoDoc, 2) {
					outcome = "recorded"
				}
				return outcome, whoLines(t, logs)
			}},
		{name: "a person's handover of a parked labelled root", version: 2,
			want: func(m whoMaker) string {
				if m.person && m.carries == nil {
					return "queued=true listings=1"
				}
				return "queued=false listings=0"
			},
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				pool, records, engine := whoStore(t, log, "")
				client := &eventLogDispatch{}
				client.issues = map[string]dispatch.Issue{whoParked: {Key: whoParked, Status: "backlog", Title: whoParked, Rank: "A", HandedOver: true,
					Labels: []string{dispatch.LegionLabel}, PrimaryArtifactID: whoParkedDoc, LastSeq: 8}}
				w := &workflowRuntime{dispatch: client, log: log}
				prepared, err := w.prepareArtifact(context.Background(), m.fact(whoParked, whoParkedDoc, 2))
				if err != nil {
					t.Fatalf("prepare the approval: %v", err)
				}
				if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "dispatch-9", prepared, engine); err != nil {
					t.Fatalf("apply the approval: %v", err)
				}
				var pending bool
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					pending, err = records.PersonHandoverPending(ctx, tx, whoParked)
					return err
				}); err != nil {
					t.Fatalf("read the handover of %s: %v", whoParked, err)
				}
				return fmt.Sprintf("queued=%t listings=%d", pending, client.parkedReads["LEGION"]), whoLines(t, logs)
			}},
		{name: "the design news's baseline", version: 4, want: opensFor("took 4", "took 3"),
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				rig := newNewsReconcileRig(t)
				rig.runner.log = log
				rig.member(reconcileRoot, "", phase.Reviewing)
				rig.told(reconcileRoot, record.AudienceHolder, -1)
				rig.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 1)
				history := reviewList(m.listed("approved", 4, reviewFixtureTime(6)), whoMakers()[0].listed("approved", 3, reviewFixtureTime(5)))
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method != http.MethodGet || req.URL.Path != "/api/v1/artifacts/"+reconcileDoc+"/reviews" {
						t.Errorf("Dispatch request = %s %s, want the review history of %s", req.Method, req.URL.Path, reconcileDoc)
						http.NotFound(w, req)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, history)
				}))
				t.Cleanup(server.Close)
				rig.runner.dispatch = &historyDispatch{changeSetDispatch: rig.client, history: dispatch.New(server.URL, dispatch.BearerTransport("dispatch-token", nil))}
				if err := rig.reconcile(0); err != nil {
					t.Fatalf("reconcile the tree's news: %v", err)
				}
				took, _ := rig.toldOf(reconcileRoot, record.AudienceHolder).Took(record.DesignStepSpec)
				return fmt.Sprintf("took %d", took), whoLines(t, logs)
			}},
	}
	for _, site := range sites {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			for _, maker := range whoMakers() {
				t.Run(maker.name, func(t *testing.T) {
					t.Parallel()
					logs := &syncBuffer{}
					got, lines := site.run(t, maker, logs, slog.New(slog.NewJSONHandler(logs, nil)))
					if want := site.want(maker); got != want {
						t.Fatalf("%s for %s = %s, want %s; lines %q", site.name, maker.name, got, want, lines)
					}
					var want []string
					if !maker.person {
						want = []string{maker.line(site.version)}
					}
					if fmt.Sprint(lines) != fmt.Sprint(want) {
						t.Fatalf("lines %q = %q, want %q", intake.NotAPersonsApprovalLine, lines, want)
					}
				})
			}
		})
	}
}

// historyDispatch is changeSetDispatch with its review history read by the real client
// (dispatch.HTTPClient.ApprovedVersionBefore) from a server of the test's own, so the rule of who
// approved that the baseline takes is the client's.
type historyDispatch struct {
	*changeSetDispatch
	history *dispatch.HTTPClient
}

func (d *historyDispatch) ApprovedVersionBefore(ctx context.Context, artifact string, version int) (int, []dispatch.Review, error) {
	return d.history.ApprovedVersionBefore(ctx, artifact, version)
}
