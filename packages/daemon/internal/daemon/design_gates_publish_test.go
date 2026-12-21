package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// gatePublishProject is the Dispatch project every design-gate publication here records under. The
// outbox scopes a row to its issue key's prefix (record.Store.DueRows), so the project the runner
// claims for and the keys the records carry are one.
const gatePublishProject = "LEGION"

// gatePublishSteps are the design-gate steps these deployments gate. Two of them, because an
// issue's publication carries the pairs of every step at once: a deployment of one step could not
// tell a publication of the issue's whole set from a publication of the row a write touched.
var gatePublishSteps = []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}

// gatePublished is one design-gate publication as Dispatch received it: the issue whose row it was
// written onto and the set it carried.
type gatePublished struct {
	Issue string
	Gates []dispatch.DesignGateDocument
	Open  *bool
}

// gatePublishDispatch is a Dispatch that takes design-gate publications and records each. answers
// is what the next PUTs answer, oldest first, so a test drives an outage, a refusal and a success
// in the order its rows meet them; a PUT past the list is taken.
type gatePublishDispatch struct {
	noArtifacts
	puts    []gatePublished
	answers []error
	// t is the test IssueEvent fails, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
}

func (d *gatePublishDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}

func (d *gatePublishDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}

func (d *gatePublishDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}

func (d *gatePublishDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}

func (d *gatePublishDispatch) PutDesignGates(_ context.Context, key string, gates []dispatch.DesignGateDocument, open *bool) error {
	d.puts = append(d.puts, gatePublished{Issue: key, Gates: append(make([]dispatch.DesignGateDocument, 0, len(gates)), gates...), Open: open})
	if len(d.answers) == 0 {
		return nil
	}
	answer := d.answers[0]
	d.answers = d.answers[1:]
	return answer
}

// taken is every publication sent to Dispatch since the last call, refused ones included, and
// empties the record: each assertion of "this act published" or "this act published nothing"
// reads the writes made since the one before it.
func (d *gatePublishDispatch) taken() []gatePublished {
	taken := d.puts
	d.puts = nil
	return taken
}

func (d *gatePublishDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *gatePublishDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *gatePublishDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key}, nil
}
func (d *gatePublishDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *gatePublishDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *gatePublishDispatch) SetAcceptanceStatus(context.Context, dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *gatePublishDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *gatePublishDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *gatePublishDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("gatePublishDispatch takes no hand-over")
}
func (d *gatePublishDispatch) PostMessage(context.Context, string, string, string) error { return nil }
func (d *gatePublishDispatch) MessageBodiesSince(context.Context, string, time.Time) ([]string, error) {
	return nil, nil
}
func (d *gatePublishDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *gatePublishDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "gatePublishDispatch", key, id)
}
func (d *gatePublishDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "gatePublishDispatch", project, id)
}
func (d *gatePublishDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *gatePublishDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *gatePublishDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *gatePublishDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *gatePublishDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *gatePublishDispatch) PutGatedSteps(context.Context, string, []string) error { return nil }

// gatePublishRig is the daemon over a database of its own: the workflow engine and the admission
// every gate path runs through, and the board lane that takes the project's design-gate
// publications to Dispatch. Nothing here stands in for a gate write — the tests drive the facts
// the architect's registration, a person's review, an adoption, a re-admission and a child's
// re-entry arrive as, and read what Dispatch was told.
type gatePublishRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   *record.Postgres
	engine    *workflow.Engine
	admission *admit.Admission
	client    *gatePublishDispatch
	runner    *outbox
	// steps are the design-gate steps the rig's deployment gates, which decide whether each row
	// a publication carries holds its tree (record.GateDocuments).
	steps []record.DesignStep
	// ahead moves the rig's clock past the wall clock, so a row's backoff is read rather than
	// waited out. The clock is the wall clock plus this offset rather than a moment of its own,
	// because the one collaborator a test cannot hand a clock to is admission, whose own now is
	// the wall clock (admit.New): a publication it queues is due at the wall clock, and a rig
	// frozen at a date of its own would never find one due.
	ahead time.Duration
}

// newGatePublishRig is the rig of a deployment that gates steps.
func newGatePublishRig(t *testing.T, slots int, steps []record.DesignStep) *gatePublishRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	rig := &gatePublishRig{t: t, ctx: context.Background(), pool: pool, records: records, client: &gatePublishDispatch{},
		steps: steps}
	scoped := projectRecords{Store: records, project: gatePublishProject, gateSteps: steps, publishGates: true}
	rig.engine = workflow.New(scoped, workflow.Config{Project: gatePublishProject, Repositories: testRepositories,
		Steps: steps, Linger: time.Hour, Clock: rig.clock}, quietLogger(), workflowtest.Core)
	rig.admission = admit.New(scoped, rig.engine, slots, gatePublishProject, quietLogger())
	rig.runner = &outbox{pool: pool, records: records, dispatch: rig.client, dispatchProject: gatePublishProject,
		now: rig.clock, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: rig.clock}
	return rig
}

// clock is the rig's now: the wall clock, which is the clock admission queues under, moved by
// whatever the test has advanced.
func (r *gatePublishRig) clock() time.Time { return time.Now().UTC().Add(r.ahead) }

// inTx runs fn in a transaction of its own: how the rigs seed the records a daemon that had
// already run would hold, and how they read those records back.
func (r *gatePublishRig) inTx(fn func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error { return fn(r.ctx, tx) }); err != nil {
		r.t.Fatalf("the rig's transaction: %v", err)
	}
}

// seedRoot records key as a root of its own tree, running under a tree lifecycle the workflow
// opened: what admission's promotion leaves, and what record.TreeLive reads as a live tree.
func (r *gatePublishRig) seedRoot(key string, at phase.Phase, rank string) {
	r.t.Helper()
	token, err := claim.ProjectToken(gatePublishProject)
	if err != nil {
		r.t.Fatalf("the project token of %s: %v", gatePublishProject, err)
	}
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: gatePublishProject, Title: key, Tree: key, Phase: at, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: rank, HandedOver: true, LastDispatchSeq: 1}, at); err != nil {
			return err
		}
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: len(slots), AdmittedAt: r.clock()}); err != nil {
			return err
		}
		_, err = r.records.OpenTreeLifecycle(ctx, tx, token, key, treelifecycle.AuthorityWorkflow)
		return err
	})
}

// seedMember records key as an issue of tree under parent, at the phase and status given: the
// member of a tree whose generation a clear empties.
func (r *gatePublishRig) seedMember(key, tree, parent string, at phase.Phase, status, rank string, seq int64) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: gatePublishProject, Title: key, Tree: tree, Parent: record.ParentOf(parent),
			Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: rank, HandedOver: true, LastDispatchSeq: seq}, at)
		return err
	})
}

func (r *gatePublishRig) designComplete(key, spec, verification string) {
	r.t.Helper()
	r.apply("design-complete", intake.DesignCompleted{Issue: key, Generation: 1, Start: record.WorkStart{
		At: r.clock(), Generation: 1, Claim: mustClaimToken(r.t, key, claim.RoleArchitect),
		Session: "ses-architect", Summary: "Design complete", Report: `{"summary":"Start work."}`,
	}, Approvals: dispatch.DesignStartBasis{Spec: spec, Verification: verification}})
}

func (r *gatePublishRig) approve(issue dispatch.Issue, artifact, id string, seq int64) {
	r.t.Helper()
	r.apply(id, intake.DispatchArtifact{Key: issue.Key, Issue: &issue, ArtifactID: artifact,
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: seq},
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}})
}

// apply applies fact through the workflow engine and then admission, as intake does for every
// fact the daemon takes.
func (r *gatePublishRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", id, fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		r.t.Fatalf("apply %s was refused: %+v", id, result.Refusal)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
}

// published runs the board lane over the project's design-gate publications alone and answers what
// Dispatch was told since the last call. The lane is the real one (outbox.drain), so a row it
// publishes is finished and a set it never queued is a set nobody is told.
func (r *gatePublishRig) published() []gatePublished {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		r.t.Fatal("the design-gates lane did not drain")
	}
	return r.client.taken()
}

// wantPublished compares what Dispatch was told with want, in order.
func (r *gatePublishRig) wantPublished(what string, got []gatePublished, want ...gatePublished) {
	r.t.Helper()
	if len(want) == 0 {
		if len(got) != 0 {
			r.t.Fatalf("%s published %+v, want nothing", what, got)
		}
		return
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Fatalf("%s published %+v, want %+v", what, got, want)
	}
}

// wire is a record's step-to-document pairs as Dispatch's route takes them.
func wire(pairs ...record.DesignGateDocument) []dispatch.DesignGateDocument {
	sent := make([]dispatch.DesignGateDocument, 0, len(pairs))
	for _, pair := range pairs {
		sent = append(sent, dispatch.DesignGateDocument{Step: string(pair.Step), ArtifactID: pair.ArtifactID, Holds: pair.Holds})
	}
	return sent
}

func TestApprovalPublishesGateOpening(t *testing.T) {
	t.Parallel()
	const root, child, spec, verification = "LEGION-700", "LEGION-701", "artifact-spec", "artifact-verification"
	r := newGatePublishRig(t, 2, gatePublishSteps)
	r.seedRoot(root, phase.Admitted, "A")
	r.seedMember(child, root, root, phase.Implementing, "in_progress", "B", 2)
	r.wantPublished("before the owner or person acted", r.published())
	r.designComplete(root, spec, verification)
	r.wantPublished("completion before approval", r.published())
	issue := dispatch.Issue{Key: root, PrimaryArtifactID: spec, VerificationArtifactID: verification}
	r.approve(issue, spec, "approve-spec", 8)
	r.wantPublished("approval of only one document", r.published())
	r.approve(issue, verification, "approve-verification", 9)
	r.wantPublished("both documents approved", r.published(),
		gatePublished{Issue: root, Gates: wire(), Open: new(true)},
		gatePublished{Issue: child, Gates: wire(), Open: new(true)})
	r.apply("new-version", intake.DispatchArtifact{Key: root, ArtifactID: spec,
		Kind: intake.DispatchArtifactVersion, Version: 2, Mark: record.EventMark{Seq: 10}})
	r.wantPublished("a draft must not close the design", r.published())
}

func TestNewIssuesPublishTheirTreeGate(t *testing.T) {
	t.Parallel()
	const root, child, lateRoot, orphan = "LEGION-710", "LEGION-711", "LEGION-720", "LEGION-721"
	r := newGatePublishRig(t, 1, []record.DesignStep{record.DesignStepSpec})
	r.seedRoot(root, phase.Implementing, "A")
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into design_openings (issue) values ($1)`, root)
		return err
	})
	scoped := projectRecords{Store: r.records, project: gatePublishProject, gateSteps: r.steps, publishGates: true}
	put := func(key, tree string) {
		r.inTx(func(ctx context.Context, tx pgx.Tx) error {
			return scoped.PutStanding(ctx, tx, record.Issue{Key: key, Tree: tree, Project: gatePublishProject,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: key,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: key},
				record.PhaseCopy{Phase: phase.Implementing})
		})
	}
	put(child, root)
	r.wantPublished("a new child", r.published(), gatePublished{Issue: child, Gates: wire(), Open: new(true)})
	put(orphan, lateRoot)
	r.wantPublished("a child without its root", r.published(), gatePublished{Issue: orphan, Gates: wire()})
	put(lateRoot, lateRoot)
	r.wantPublished("the arrival of the root", r.published(),
		gatePublished{Issue: lateRoot, Gates: wire(), Open: new(false)},
		gatePublished{Issue: orphan, Gates: wire(), Open: new(false)})
}

func TestGateApprovalReachesDispatchHTTP(t *testing.T) {
	t.Parallel()
	const root, spec, verification = "LEGION-730", "artifact-spec", "artifact-verification"
	type publication struct {
		Gates []dispatch.DesignGateDocument `json:"gates"`
		Open  *bool                         `json:"open"`
		Actor dispatch.Actor                `json:"actor"`
	}
	received := make(chan publication, 2)
	take := func() publication {
		t.Helper()
		select {
		case body := <-received:
			return body
		default:
			t.Fatal("no gate publication reached Dispatch")
			return publication{}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPut || request.URL.Path != "/api/v1/issues/"+root+"/design-gates" {
			t.Errorf("publication reached %s %s", request.Method, request.URL.Path)
		}
		var body publication
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode publication: %v", err)
		}
		received <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	r := newGatePublishRig(t, 1, []record.DesignStep{record.DesignStepSpec})
	r.runner.dispatch = dispatch.New(server.URL, nil)
	r.seedRoot(root, phase.Admitted, "A")
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: root, Open: new(false)}, r.clock())
	})
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		t.Fatal("initial closed publication did not drain")
	}
	want := publication{Gates: wire(), Open: new(false), Actor: dispatch.Actor{Kind: "session", ID: "legion-daemon:LEGION"}}
	if got := take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("initial publication sent %+v, want %+v", got, want)
	}
	issue := dispatch.Issue{Key: root, PrimaryArtifactID: spec, VerificationArtifactID: verification}
	r.approve(issue, spec, "approve-spec", 8)
	r.approve(issue, verification, "approve-verification", 9)
	r.designComplete(root, spec, verification)
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		t.Fatal("approval publication did not drain")
	}
	want.Open = new(true)
	if got := take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("approval sent %+v, want %+v", got, want)
	}
}

func TestAnEarlierReleasesQueuedGatePublicationRetainsItsWireShape(t *testing.T) {
	t.Parallel()
	const issue, spec = "LEGION-208", "artifact-spec"
	r := newGatePublishRig(t, 1, gatePublishSteps)
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, record.OutboxRow{Kind: record.OutboxKindDesignGatesPublish, Issue: issue,
			Payload: json.RawMessage(`{"issue":"` + issue + `","gates":[{"step":"spec","artifactId":"` + spec + `"}]}`),
			NextAt:  r.clock()})
	})
	r.wantPublished("the row an older daemon queued", r.published(),
		gatePublished{Issue: issue, Gates: []dispatch.DesignGateDocument{{Step: string(record.DesignStepSpec), ArtifactID: spec}}})
}

// The executor writes the issue's whole set onto the issue's Dispatch row, and what becomes of the
// row is decided by Dispatch's answer alone (the outbox's publishDesignGates, permanentRefusal).
//
// Only the route's own 404 ISSUE_NOT_FOUND ends the row: an issue Dispatch does not know is one it
// will not know on the retry either. Every other answer is one the row rides out, and the 404 a
// Dispatch whose release has no design-gates route answers is the one that matters most: its
// router writes that refusal under the code NOT_FOUND, so a rule reading the status alone, or
// reading every coded 4xx as final, would drop every publication of a deployment whose daemon came
// up first, which is exactly what the retry lets happen in either order. The route's own 400
// INVALID_ISSUE, a coded refusal the shared rule calls final (dispatch.PermanentRefusal), keeps
// the row too: an operator repairs it by changing the gate whose document is missing.
func TestGatePublicationExecutorSendsTheSetAndRetriesARefusal(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newGatePublishRig(t, 1, gatePublishSteps)
	set := []record.DesignGateDocument{
		{Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", Holds: new(true)},
		{Step: record.DesignStepSpec, ArtifactID: "artifact-spec", Holds: new(true)},
	}
	r.client.answers = []error{
		fmt.Errorf("publish the design gates of %s: %w", issue, errors.New("Dispatch is down")),
		&dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for PUT /api/v1/issues/" + issue + "/design-gates"},
		&dispatch.Error{Status: http.StatusNotFound, Message: "<html>404 Not Found</html>"},
		&dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_ISSUE", Message: `"spec" names no document: artifact_id is the document that step's gate recorded`},
		&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "issue not found"},
	}
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: issue, Gates: set, Open: new(true)}, r.clock())
	})

	sent := gatePublished{Issue: issue, Gates: wire(set...), Open: new(true)}
	for _, step := range []struct {
		what  string
		rows  int
		after time.Duration
	}{
		{what: "a Dispatch that is down", rows: 1},
		{what: "the router's 404 NOT_FOUND of a Dispatch with no such route", rows: 1, after: time.Minute},
		{what: "a 404 with no code at all, from whatever stands in front of Dispatch", rows: 1, after: time.Minute},
		{what: "the route's own 400 INVALID_ISSUE, which an operator repairs by changing the gate", rows: 1, after: time.Minute},
		{what: "the 404 that names the issue as unknown", rows: 0, after: time.Minute},
	} {
		r.ahead += step.after
		r.wantPublished(step.what, r.published(), sent)
		if rows := outboxRows(t, r.pool); rows != step.rows {
			t.Fatalf("after %s the outbox holds %d rows, want %d", step.what, rows, step.rows)
		}
	}
	if answers := len(r.client.answers); answers != 0 {
		t.Fatalf("%d of the answers were never given, so the row never met them", answers)
	}

	// The ended row is ended for its refusal, not for having run: a publication queued after it
	// runs and is taken.
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: issue, Gates: set, Open: new(true)}, r.clock())
	})
	r.wantPublished("a publication queued after the refusal", r.published(), sent)
	if rows := outboxRows(t, r.pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows after the publication Dispatch took, want none", rows)
	}
}
