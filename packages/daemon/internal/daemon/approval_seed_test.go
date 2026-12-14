package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The root of the cases here and its spec document, the one document its Dispatch row names.
const (
	approvalSeedRoot = "LEGION-209"
	approvalSeedDoc  = "artifact-209-spec"
)

// approvalSeedReviewer is the person whose approval the read shows.
var approvalSeedReviewer = dispatch.Actor{Kind: "user", ID: "person@example.com"}

// approvalSeedDispatch answers the two reads the approval seed makes of one root: the issue's row,
// which names its design documents (IssueRow), and the document's approval (Approval). Where fails
// is set, every read of the approval fails with it, as a Dispatch that never answers does. Every
// other call reaches the nil Client it embeds.
type approvalSeedDispatch struct {
	dispatch.Client
	mu       sync.Mutex
	issue    dispatch.Issue
	approval dispatch.Approval
	fails    error
	reads    int
}

func (d *approvalSeedDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if key != d.issue.Key {
		return dispatch.Issue{}, fmt.Errorf("no issue %s", key)
	}
	return d.issue, nil
}

func (d *approvalSeedDispatch) Approval(_ context.Context, artifact string) (dispatch.Approval, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	if d.fails != nil {
		return dispatch.Approval{}, d.fails
	}
	if artifact != approvalSeedDoc {
		return dispatch.Approval{}, fmt.Errorf("no approval of %s", artifact)
	}
	return d.approval, nil
}

// answers says whether the fake answers a read of the approval, and how many it has taken.
func (d *approvalSeedDispatch) answers(fails error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fails = fails
}

func (d *approvalSeedDispatch) taken() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

// approvalSeedRig is one tree root of a project that requires a person's approval of its spec,
// whose planner has just completed: the implementation step of its one task waits for that
// approval (workflow's waitForApproval), which queued the approval seed. The outbox runs that seed
// over the fake Dispatch, and the engine applies what it reads.
type approvalSeedRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	client  *approvalSeedDispatch
	runner  *outbox
	clock   time.Time
}

func newApprovalSeedRig(t *testing.T) *approvalSeedRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	r := &approvalSeedRig{t: t, ctx: context.Background(), pool: pool, records: records,
		client: &approvalSeedDispatch{issue: dispatch.Issue{Key: approvalSeedRoot, Project: "LEGION", Status: "in_progress",
			PrimaryArtifactID: approvalSeedDoc, LastSeq: 12}},
		clock: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}
	issue := record.Issue{Key: approvalSeedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: approvalSeedRoot, Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(r.ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RolePlanner, Claim: "plan-claim"})
	}); err != nil {
		t.Fatalf("record the planner's phases row: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: r.now}, quietLogger())
	applyFact(t, pool, "api", "plan-complete", intake.HandoffComplete{Generation: 1, Issue: issue.Key,
		Role: claim.RolePlanner, Claim: "plan-claim", HandoffRecord: "plan", HandoffVersion: 1}, engine)
	r.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: r.client,
		gatedSteps: config.DesignGateRootIssues.Steps(), handlers: []intake.Handler{engine}, now: r.now}
	return r
}

func (r *approvalSeedRig) now() time.Time { return r.clock }

// seedRow is the approval seed row the wait for approval queued, with the payload it carries.
func (r *approvalSeedRig) seedRow() (record.OutboxRow, record.ApprovalSeed) {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, issue, payload from outbox where kind = $1 order by id`,
		string(record.OutboxKindApprovalSeed))
	if err != nil {
		r.t.Fatalf("read the approval seed rows: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		queued := record.OutboxRow{Kind: record.OutboxKindApprovalSeed, NextAt: r.clock}
		var payload []byte
		if err := row.Scan(&queued.ID, &queued.Issue, &payload); err != nil {
			return record.OutboxRow{}, err
		}
		queued.Payload = json.RawMessage(payload)
		return queued, nil
	})
	if err != nil {
		r.t.Fatalf("read the approval seed rows: %v", err)
	}
	if len(found) != 1 {
		r.t.Fatalf("the approval seed rows = %+v, want the one the wait for approval queued", found)
	}
	payload, err := record.DecodeOutboxPayload(found[0])
	if err != nil {
		r.t.Fatalf("decode the approval seed of %s: %v", found[0].Issue, err)
	}
	seed, ok := payload.(record.ApprovalSeed)
	if !ok {
		r.t.Fatalf("the approval seed's payload = %T, want %T", payload, record.ApprovalSeed{})
	}
	return found[0], seed
}

// waiting is the one task of the root and whether its step waits for approval.
func (r *approvalSeedRig) waiting() (record.PlanTask, bool) {
	r.t.Helper()
	var tasks []record.PlanTask
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		plans, err := r.records.PlansOf(ctx, tx, []string{approvalSeedRoot})
		if plans[approvalSeedRoot] != nil {
			tasks = plans[approvalSeedRoot].Tasks
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the plan of %s: %v", approvalSeedRoot, err)
	}
	if len(tasks) != 1 || tasks[0].Task != stepplan.DefaultTask {
		r.t.Fatalf("the tasks of %s = %+v, want the one default task the seed wrote", approvalSeedRoot, tasks)
	}
	return tasks[0], tasks[0].State == record.TaskRunning && tasks[0].StepWait == record.StepWaitApproval
}

// approvalUnreadNotice is one approval-unread notice queued on the root: the role it is for and its
// reason.
type approvalUnreadNotice struct {
	role, reason string
}

// unreadNotices is every approval-unread notice queued on the root, read from the notice rows'
// payloads.
func (r *approvalSeedRig) unreadNotices() []approvalUnreadNotice {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select coalesce(payload->>'role', ''), coalesce(payload->>'reason', '') from outbox
		where kind = $1 and issue = $2 and payload->>'kind' = 'approval-unread' order by id`, string(record.OutboxKindNotice), approvalSeedRoot)
	if err != nil {
		r.t.Fatalf("read the approval-unread notices of %s: %v", approvalSeedRoot, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approvalUnreadNotice, error) {
		var notice approvalUnreadNotice
		return notice, row.Scan(&notice.role, &notice.reason)
	})
	if err != nil {
		r.t.Fatalf("read the approval-unread notices of %s: %v", approvalSeedRoot, err)
	}
	return found
}

// The approval seed's read of Dispatch is the one word on whether a person has approved the root's
// design: the record's cache can lag any review Dispatch holds. Dispatch answers that the person
// approved version 3 while version 5 stands as a draft, so the approval is stale — a version was
// saved after it — and a stale approval is still that person's approval of the version it names.
// The read is applied as version 3 approved, the record's cache holds it, and the implementation
// step that waited for approval starts, in the one start row that carries its task.
func TestTheApprovalSeedReadsAStaleApprovalAsItsApprovedVersionAndStartsTheWaitingTask(t *testing.T) {
	t.Parallel()
	r := newApprovalSeedRig(t)
	approved, reviewedAt := 3, r.clock.Add(-time.Hour)
	r.client.approval = dispatch.Approval{IssueKey: approvalSeedRoot, State: "stale", Version: &approved, LatestVersion: 5,
		Seq: 12, At: reviewedAt, By: approvalSeedReviewer}
	if task, waits := r.waiting(); !waits {
		t.Fatalf("the task %+v does not wait for approval, which is this case's premise", task)
	}
	row, _ := r.seedRow()

	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("run the approval seed: %v", err)
	}

	var cached map[record.DesignStep]record.DesignApproval
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		cached, err = r.records.ApprovalsOf(ctx, tx, approvalSeedRoot)
		return err
	}); err != nil {
		t.Fatalf("read the approval records of %s: %v", approvalSeedRoot, err)
	}
	spec, held := cached[record.DesignStepSpec]
	if !held || spec.ArtifactID != approvalSeedDoc || spec.ApprovedVersion == nil || *spec.ApprovedVersion != approved {
		t.Fatalf("the record of %s's spec = %+v, want %s approved at version %d: the version the person approved, not the draft above it",
			approvalSeedRoot, spec, approvalSeedDoc, approved)
	}
	if spec.ApprovedMark != (record.EventMark{Seq: 12, At: reviewedAt}) {
		t.Fatalf("the approval's mark = %+v, want Dispatch's own mark of the review", spec.ApprovedMark)
	}
	if task, waits := r.waiting(); waits || task.StepWait != record.StepWaitNone {
		t.Fatalf("the task %+v still waits for approval, want its wait ended by the read", task)
	}
	start := theOneStartRow(t, r.pool, approvalSeedRoot)
	var request record.SuperviseRequest
	if err := json.Unmarshal(start.row.Payload, &request); err != nil {
		t.Fatalf("decode the start row of %s: %v", approvalSeedRoot, err)
	}
	if request.Op != "start" || request.Role != claim.RoleImplementer || request.PlanTask != stepplan.DefaultTask ||
		request.Phase != phase.Implementing {
		t.Fatalf("the start row = %+v, want the implementer's start of the waiting task in %s", request, phase.Implementing)
	}
	if notices := r.unreadNotices(); len(notices) != 0 {
		t.Fatalf("the approval-unread notices = %v, want none: Dispatch answered the read", notices)
	}
}

// A Dispatch that does not answer the approval seed's read holds no task back for ever and tells
// nobody early. Before the seed's deadline the row fails with the read's error and is retried on
// its backoff, nothing is told, and the task goes on waiting. At the deadline the row finishes:
// the root's architect is told once, in an approval-unread notice naming the task that waits and
// why the read failed, and the task still waits, since no read showed its approval. The control is
// the same seed run at its deadline against a Dispatch that answers: no approval-unread notice is
// written, and the task starts.
func TestTheApprovalSeedRetriesAnUnansweredReadAndTellsTheArchitectAtItsDeadline(t *testing.T) {
	t.Parallel()
	t.Run("Dispatch never answers the read", func(t *testing.T) {
		t.Parallel()
		r := newApprovalSeedRig(t)
		unanswered := errors.New("dispatch read timed out")
		r.client.answers(unanswered)
		row, seed := r.seedRow()
		if !r.clock.Before(seed.Deadline) || seed.Deadline != r.clock.Add(record.ApprovalReadBound) {
			t.Fatalf("the seed's deadline = %v, want the read's bound after the wait at %v", seed.Deadline, r.clock)
		}

		r.clock = seed.Deadline.Add(-time.Minute)
		err := r.runner.execute(r.ctx, row)
		if err == nil || !strings.Contains(err.Error(), unanswered.Error()) || permanentRefusal(row, err) {
			t.Fatalf("the seed before its deadline = %v, want the read's error, retried on the row's backoff", err)
		}
		if notices := r.unreadNotices(); len(notices) != 0 {
			t.Fatalf("the approval-unread notices before the deadline = %+v, want none: the read has time left", notices)
		}
		if task, waits := r.waiting(); !waits {
			t.Fatalf("the task %+v after the failed read, want it waiting for approval still", task)
		}

		r.clock = seed.Deadline
		if err := r.runner.execute(r.ctx, row); err != nil {
			t.Fatalf("the seed at its deadline = %v, want it finished: it has told the architect instead", err)
		}

		notices := r.unreadNotices()
		if len(notices) != 1 || notices[0].role != string(claim.RoleArchitect) {
			t.Fatalf("the approval-unread notices at the deadline = %+v, want exactly one for the root's architect", notices)
		}
		for _, want := range []string{fmt.Sprintf("task %s of %s", stepplan.DefaultTask, approvalSeedRoot), unanswered.Error()} {
			if !strings.Contains(notices[0].reason, want) {
				t.Fatalf("the approval-unread notice's reason = %q, want it to name %q", notices[0].reason, want)
			}
		}
		if task, waits := r.waiting(); !waits {
			t.Fatalf("the task %+v after the deadline, want it waiting for approval still: no read showed its approval", task)
		}
		if taken := r.client.taken(); taken != 2 {
			t.Fatalf("the reads of Dispatch = %d, want the two runs' own reads", taken)
		}
	})

	t.Run("control: Dispatch answers the read at the deadline", func(t *testing.T) {
		t.Parallel()
		r := newApprovalSeedRig(t)
		approved := 2
		r.client.approval = dispatch.Approval{IssueKey: approvalSeedRoot, State: "approved", Version: &approved, LatestVersion: 2,
			Seq: 12, At: r.clock.Add(-time.Hour), By: approvalSeedReviewer}
		row, seed := r.seedRow()
		r.clock = seed.Deadline
		if err := r.runner.execute(r.ctx, row); err != nil {
			t.Fatalf("the seed whose read Dispatch answered = %v, want it applied", err)
		}
		if notices := r.unreadNotices(); len(notices) != 0 {
			t.Fatalf("the approval-unread notices after the answered read = %+v, want none", notices)
		}
		if task, waits := r.waiting(); waits {
			t.Fatalf("the task %+v still waits after the answered read, want it started", task)
		}
	})
}

// approvalReads keeps each approval seed's read the outbox applies (intake.ApprovalRead).
type approvalReads struct{ reads []intake.ApprovalRead }

func (h *approvalReads) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if read, ok := fact.(intake.ApprovalRead); ok {
		h.reads = append(h.reads, read)
	}
	return intake.Result{}, nil
}

// reviewsDispatch is outboxDispatch whose document's list of reviews is reviews, newest first.
type reviewsDispatch struct {
	*outboxDispatch
	reviews []dispatch.Review
}

func (d *reviewsDispatch) Reviews(context.Context, string) ([]dispatch.Review, error) {
	return d.reviews, nil
}

// The approval seed's read carries a document's latest review, as Dispatch's read of the
// document's approval shows it, where that review is a person's (dispatch.ByPerson): a changes
// request with the reason the person gave, or an approval, a stale one among them, each at
// Dispatch's mark of it. The workflow applies it where the review's live event found no record of
// the document. An open approval request after the review shows the review's every field but its
// state, so the read takes the state from the review of the document's list those fields name. A
// review that is no person's (a session's changes request, a plan review's approval) is carried by
// no read, and neither is one whose kind no read names: an open request whose review the list does
// not show, and a document nobody reviewed.
func TestTheApprovalSeedsReadCarriesTheLatestReviewWhereItIsAPersons(t *testing.T) {
	t.Parallel()
	reviewedAt := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	mark := record.EventMark{Seq: 10, At: reviewedAt}
	reason := "name the rollback path"
	session := dispatch.Actor{Kind: "session", ID: "ses_architect"}
	planReview := "plan_review"
	listedChanges := dispatch.Review{Version: 4, State: "changes_requested", Actor: approvalSeedReviewer, At: reviewedAt, Reason: reason}
	listedApproval := dispatch.Review{Version: 3, State: "approved", Actor: approvalSeedReviewer, At: reviewedAt}
	olderApproval := dispatch.Review{Version: 2, State: "approved", Actor: approvalSeedReviewer, At: reviewedAt.Add(-time.Hour)}
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		reviews  []dispatch.Review
		// approved is the version the read says a person approved, and want its latest review.
		approved int
		want     *intake.ApprovalReview
	}{
		{name: "a person's changes request", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), Reason: &reason,
			Seq: 10, At: reviewedAt, By: approvalSeedReviewer},
			want: &intake.ApprovalReview{Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: reason, Mark: mark, Actor: approvalSeedReviewer}},
		{name: "a person's approval", approval: dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), Seq: 10, At: reviewedAt,
			By: approvalSeedReviewer}, approved: 4,
			want: &intake.ApprovalReview{Kind: intake.DispatchArtifactApproved, Version: 4, Mark: mark, Actor: approvalSeedReviewer}},
		{name: "a person's approval a later draft left stale", approval: dispatch.Approval{State: "stale", LatestVersion: 5, Version: new(3), Seq: 10,
			At: reviewedAt, By: approvalSeedReviewer}, approved: 3,
			want: &intake.ApprovalReview{Kind: intake.DispatchArtifactApproved, Version: 3, Mark: mark, Actor: approvalSeedReviewer}},
		{name: "a person's changes request an approval request followed", approval: dispatch.Approval{State: "awaiting", LatestVersion: 5,
			Version: new(4), Reason: &reason, Seq: 10, At: reviewedAt, By: approvalSeedReviewer},
			reviews: []dispatch.Review{listedChanges, olderApproval}, approved: 2,
			want: &intake.ApprovalReview{Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: reason, Mark: mark, Actor: approvalSeedReviewer}},
		{name: "a person's approval an approval request followed", approval: dispatch.Approval{State: "awaiting", LatestVersion: 5, Version: new(3),
			Seq: 10, At: reviewedAt, By: approvalSeedReviewer},
			reviews: []dispatch.Review{listedApproval, olderApproval}, approved: 3,
			want: &intake.ApprovalReview{Kind: intake.DispatchArtifactApproved, Version: 3, Mark: mark, Actor: approvalSeedReviewer}},
		{name: "an approval request after a review the list does not show", approval: dispatch.Approval{State: "awaiting", LatestVersion: 5,
			Version: new(4), Reason: &reason, Seq: 10, At: reviewedAt, By: approvalSeedReviewer},
			reviews: []dispatch.Review{{Version: 4, State: "changes_requested", Actor: approvalSeedReviewer, At: reviewedAt.Add(time.Second), Reason: reason}}},
		{name: "a session's changes request", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), Reason: &reason,
			Seq: 10, At: reviewedAt, By: session}},
		{name: "a plan review's approval", approval: dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), Seq: 10, At: reviewedAt,
			By: approvalSeedReviewer, Kind: &planReview}},
		{name: "an open approval request", approval: dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(4), Seq: 10, At: reviewedAt,
			By: approvalSeedReviewer}},
		{name: "a document nobody reviewed", approval: dispatch.Approval{State: "draft", LatestVersion: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			reads := &approvalReads{}
			client := &reviewsDispatch{outboxDispatch: &outboxDispatch{approval: tc.approval, issue: dispatch.Issue{Key: approvalSeedRoot, Project: "LEGION",
				Status: "in_progress", PrimaryArtifactID: approvalSeedDoc, LastSeq: 12}}, reviews: tc.reviews}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client,
				handlers: []intake.Handler{reads}, now: time.Now}
			if err := runner.execute(context.Background(), mustOutboxRow(t, approvalSeedRoot,
				record.ApprovalSeed{Generation: 1, Deadline: time.Now().Add(time.Hour)}, time.Now())); err != nil {
				t.Fatalf("execute the approval seed: %v", err)
			}
			if len(reads.reads) != 1 || len(reads.reads[0].Documents) != 1 {
				t.Fatalf("the reads applied = %+v, want one of the spec alone", reads.reads)
			}
			document := reads.reads[0].Documents[0]
			if document.ArtifactID != approvalSeedDoc || document.ApprovedVersion != tc.approved {
				t.Fatalf("the read's document = %+v, want %s with version %d approved", document, approvalSeedDoc, tc.approved)
			}
			if !reflect.DeepEqual(document.Review, tc.want) {
				t.Fatalf("the read's latest review = %+v, want %+v", document.Review, tc.want)
			}
		})
	}
}
