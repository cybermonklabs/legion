package daemon

import (
	"context"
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
)

// The root and the parked root of the readers table, and their documents.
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
		// A person through a session is Dispatch's `act` beside the person's own actor, which the
		// daemon's actor does not keep: the rule reads the person.
		{name: "a person through a session", actor: smoke, kind: new("person"), person: true},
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

// whoAt is the time of the n-th review of the readers table, the newest the largest.
func whoAt(n int) time.Time {
	return time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Hour)
}

// fact is the maker's approval of version of artifact on key as Dispatch's event decodes it, at
// sequence 9.
func (m whoMaker) fact(key, artifact string, version int) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: key, ArtifactID: artifact, Kind: intake.DispatchArtifactApproved, Version: version, Actor: m.actor,
		ReviewKind: m.kind, CarriesVersion: m.carries, CarryKnown: true, Mark: record.EventMark{Seq: 9, At: whoAt(9)}}
}

// approval is the maker's approval of version, at latest version latest, as Dispatch's artifact
// read answers it.
func (m whoMaker) approval(version, latest int) dispatch.Approval {
	return dispatch.Approval{State: "approved", Version: new(version), LatestVersion: latest, By: m.actor, Kind: m.kind, CarriesVersion: m.carries,
		CarryKnown: true, At: whoAt(9), Seq: 9, Primary: true}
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

// whoStore is a store of its own holding key, a root admitted in its own running tree, whose spec
// artifact the record caches with no version approved, with the workflow's engine over it writing
// to log.
func whoStore(t *testing.T, log *slog.Logger, key, artifact string) (*store.Pool, record.Store, *workflow.Engine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
	if key != "" {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		openTree(t, pool, "LEGION", key)
		putOutboxApproval(t, pool, records, record.DesignApproval{Issue: key, Step: record.DesignStepSpec, ArtifactID: artifact})
	}
	return pool, records, engine
}

// whoApproved is the version of key's spec the record caches as approved, "none" for none.
func whoApproved(t *testing.T, pool *store.Pool, records record.Store, key string) string {
	t.Helper()
	var approvals map[record.DesignStep]record.DesignApproval
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		approvals, err = records.ApprovalsOf(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the approvals of %s: %v", key, err)
	}
	if approval := approvals[record.DesignStepSpec]; approval.ApprovedVersion != nil {
		return fmt.Sprintf("approved %d", *approval.ApprovedVersion)
	}
	return "none"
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
// The rows: the live artifact.approved of a root's spec, applied by the workflow
// (dispatchArtifact), which raises the record's cache of the spec; the approval seed's read of the
// document's approval (approvedByPerson), whose fact writes that cache; a person's handover of a
// parked labelled root, prepared (prepareArtifact, which reads the parked listing for a person's
// own approval alone) and applied (personHandover), whose one line is the live fact's; and the
// design news's baseline (ApprovedVersionBefore through resolveBaselines, over the real client),
// whose history holds the maker's approval of 4 above a person's approval of 3.
func TestEachReaderOfWhoApprovedTakesOnlyAPersonsApprovalOrItsCarry(t *testing.T) {
	t.Parallel()
	approvesFor := func(approved, none string) func(whoMaker) string {
		return func(m whoMaker) string {
			if m.person {
				return approved
			}
			return none
		}
	}
	sites := []whoSite{
		{name: "the live approval of a root's spec", version: 2, want: approvesFor("approved 2", "none"),
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				pool, records, engine := whoStore(t, log, whoRoot, whoDoc)
				if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "dispatch-9", m.fact(whoRoot, whoDoc, 2), engine); err != nil {
					t.Fatalf("apply the approval: %v", err)
				}
				return whoApproved(t, pool, records, whoRoot), whoLines(t, logs)
			}},
		{name: "the approval seed's read", version: 2, want: approvesFor("approved 2", "none"),
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				pool, records, engine := whoStore(t, log, whoRoot, whoDoc)
				client := &outboxDispatch{approval: m.approval(2, 2), issue: dispatch.Issue{Key: whoRoot, Status: "in_progress",
					Labels: []string{dispatch.LegionLabel}, HandedOver: true, PrimaryArtifactID: whoDoc, LastSeq: 8}}
				runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, handlers: []intake.Handler{engine}, now: time.Now}
				if err := runner.execute(context.Background(), mustOutboxRow(t, whoRoot,
					record.ApprovalSeed{Generation: 1, Deadline: time.Now().Add(time.Hour)}, time.Now())); err != nil {
					t.Fatalf("execute the approval seed: %v", err)
				}
				return whoApproved(t, pool, records, whoRoot), whoLines(t, logs)
			}},
		{name: "a person's handover of a parked labelled root", version: 2,
			want: func(m whoMaker) string {
				if m.person && m.carries == nil {
					return "queued=true listings=1"
				}
				return "queued=false listings=0"
			},
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				pool, records, engine := whoStore(t, log, "", "")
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
		{name: "the design news's baseline", version: 4, want: approvesFor("took 4", "took 3"),
			run: func(t *testing.T, m whoMaker, logs *syncBuffer, log *slog.Logger) (string, []string) {
				rig := newNewsReconcileRig(t)
				rig.runner.log = log
				rig.member(reconcileRoot, "", phase.Reviewing)
				rig.told(reconcileRoot, record.AudienceHolder, -1)
				rig.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, "", 1)
				history := reviewList(m.listed("approved", 4, whoAt(6)), whoMakers()[0].listed("approved", 3, whoAt(5)))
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
