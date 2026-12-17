package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The rig of TestR14Cases (blocker_r14_cases_test.go): the daemon of CAPTURE, driven through its
// own writers over the stand-ins of blocker_r14_fakes_test.go.

// r14Rig drives the daemon of CAPTURE through its own writers over Dispatch and GitHub stand-ins; its clock moves a minute per action.
type r14Rig struct {
	t      *testing.T
	pool   *store.Pool
	w      *workflowRuntime
	board  *r14Board
	github *r14GitHub
	server *httptest.Server
	tokens *r14Tokens

	mu      sync.Mutex
	clock   time.Time
	frozen  bool
	eventID int64
	boots   int
	issues  map[string]*r14Issue
	order   []string
	ticks   int
}

// r14Issue is one issue as Dispatch holds it, with its event log.
type r14Issue struct {
	key, project string
	kind         r14Kind
	waiter       bool
	status       string
	seq          int64
	blockers     []string
	labels       []string
	rank         string
	noPulls      bool
	pulls        []int
	plan         *dispatch.IssuePlan
	log          []json.RawMessage
	gated        uint64
}

// resolvedRepo is the repository Dispatch resolves issue to: other/repo for a blocker of another
// project, where the rig opens its pull requests and where its planned merges are, acme/widgets for
// every issue of the daemon's project.
func (issue *r14Issue) resolvedRepo() string {
	if issue.kind == r14Other {
		return "other/repo"
	}
	return "acme/widgets"
}

func newR14Rig(t *testing.T) *r14Rig {
	t.Helper()
	r := &r14Rig{t: t, pool: isolatedOutboxPool(t), clock: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
		issues: map[string]*r14Issue{}, tokens: &r14Tokens{missing: map[string]bool{}}}
	r.board = &r14Board{tickDispatch: &tickDispatch{t: t}, reads: map[string]int{}}
	r.github = &r14GitHub{pulls: map[int]*r14Pull{}, reads: map[int]int{}}
	r.server = httptest.NewServer(r.github)
	t.Cleanup(r.server.Close)
	r.w = r.runtime()
	return r
}

// runtime is tickRuntimeIn's runtime on the rig's clock, r14Slots slots, the root design gate, a repository state of its own and the rig's stand-ins.
func (r *r14Rig) runtime() *workflowRuntime {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.Store(projectRecords{Store: record.NewStore(), project: r14Project})
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: r14Project, Repositories: testRepositories, Steps: steps, Clock: r.now}, log)
	admission := admit.New(records, engine, r14Slots, r14Project, log)
	admission.UseClock(r.now)
	repos := newRepositories(r14Project, ghrepo.Renames{})
	w := &workflowRuntime{
		pool: r.pool, records: records, engine: engine, admission: admission,
		handlers: []intake.Handler{blockers.NewMirror(records, r14Project), engine, admission},
		dispatch: r.board, dispatchProject: r14Project, bootID: fmt.Sprintf("r14-boot-%d", r.boots), log: log,
		gatedSteps: steps, now: r.now, tokens: r.tokens, githubAPI: r.server.URL, repositories: repos, installs: &installations{},
		blockerMerge: true,
	}
	w.defaultBranches = newDefaultBranches(r.tokens, repos, r.server.URL, defaultBranchTTL, r.now)
	return w
}

func (r *r14Rig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clock
}

// step moves the clock a minute, unless together holds it.
func (r *r14Rig) step() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.frozen {
		r.clock = r.clock.Add(time.Minute)
	}
}

func (r *r14Rig) together(actions func()) {
	r.step()
	r.mu.Lock()
	r.frozen = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.frozen = false
		r.mu.Unlock()
	}()
	actions()
}

func (r *r14Rig) issue(key string) *r14Issue {
	r.t.Helper()
	issue, ok := r.issues[key]
	if !ok {
		r.t.Fatalf("the rig holds no issue %s", key)
	}
	return issue
}

// blocker makes an open issue of kind in Dispatch; admission records and starts one of kind run.
func (r *r14Rig) blocker(key string, kind r14Kind) string {
	r.t.Helper()
	r.step()
	project := r14Project
	if kind == r14Other {
		project, _, _ = strings.Cut(key, "-")
	}
	issue := &r14Issue{key: key, project: project, kind: kind, status: "in_progress", rank: "Z", labels: []string{}}
	if kind == r14Run {
		issue.status, issue.labels = "todo", []string{dispatch.LegionLabel}
	}
	r.issues[key] = issue
	r.order = append(r.order, key)
	event := r.issueEvent(issue, "issue.created", nil)
	if kind != r14Other {
		r.applyPrepared(r.prepared(r.decode(issue, event)))
	}
	r.settle()
	return key
}

// waiter makes a todo root handed to Legion that waits on waits.
func (r *r14Rig) waiter(key string, waits ...string) {
	r.t.Helper()
	r.step()
	rank := string(rune('A' + len(r.order)))
	issue := &r14Issue{key: key, project: r14Project, waiter: true, status: "todo", rank: rank, labels: []string{dispatch.LegionLabel},
		blockers: slices.Clone(waits)}
	r.issues[key] = issue
	r.order = append(r.order, key)
	r.applyPrepared(r.prepared(r.decode(issue, r.issueEvent(issue, "issue.created", nil))))
	r.settle()
}

func (r *r14Rig) link(dependent, blocker string) {
	r.t.Helper()
	r.step()
	issue := r.issue(dependent)
	issue.blockers = append(issue.blockers, blocker)
	r.applyPrepared(r.prepared(r.decode(issue, r.issueEvent(issue, "issue.updated", []string{"blocked_by"}))))
	r.settle()
}

func (r *r14Rig) unlink(dependent, blocker string) {
	r.t.Helper()
	r.step()
	issue := r.issue(dependent)
	issue.blockers = slices.DeleteFunc(issue.blockers, func(key string) bool { return key == blocker })
	r.applyPrepared(r.prepared(r.decode(issue, r.issueEvent(issue, "issue.updated", []string{"blocked_by"}))))
	r.settle()
}

// status moves key to status: prepared and applied as the consumer does, or only in Dispatch for another project.
func (r *r14Rig) status(key, status string) {
	r.t.Helper()
	r.step()
	issue := r.issue(key)
	if issue.kind == r14Other {
		r.moveStatus(issue, status)
		return
	}
	r.applyPrepared(r.prepareStatus(issue, status))
	r.settle()
}

// reopen moves key out of done.
func (r *r14Rig) reopen(key string) { r.status(key, r.reopenStatus(key)) }

func (r *r14Rig) reopenStatus(key string) string {
	if r.issue(key).kind == r14Run {
		return "todo"
	}
	return "in_progress"
}

// prepare makes key's status event in Dispatch and prepares it; it reaches the daemon only at apply.
func (r *r14Rig) prepare(key, status string) intake.DispatchIssue {
	r.t.Helper()
	r.step()
	issue := r.issue(key)
	if issue.kind == r14Other {
		r.t.Fatalf("prepare %s: an event of another project reaches no consumer", key)
	}
	return r.prepareStatus(issue, status)
}

func (r *r14Rig) apply(fact intake.DispatchIssue) {
	r.t.Helper()
	r.step()
	r.applyPrepared(fact)
	r.settle()
}

// redeliver prepares fact again and applies it under its first event id, as JetStream redelivers it.
func (r *r14Rig) redeliver(fact intake.DispatchIssue) {
	r.t.Helper()
	r.step()
	r.applyPrepared(r.prepared(fact))
	r.settle()
}

// adopt applies api's waves/adopt release, which no preparation reads for.
func (r *r14Rig) adopt(tree string, children ...intake.AdoptedChild) {
	r.t.Helper()
	r.step()
	r.applyFact("api", fmt.Sprintf("waves/adopt:%s:%d", tree, r.now().Unix()), intake.ChildAdoption{Tree: tree, Children: children})
	r.settle()
}

// attribute changes Dispatch's attribution of pull request number to blocker, with Dispatch's event.
func (r *r14Rig) attribute(blocker string, number int, reached bool) {
	r.t.Helper()
	r.step()
	issue := r.issue(blocker)
	pull := r.github.pull(number)
	if pull == nil {
		repo, branch, base := "other/repo", fmt.Sprintf("work-%d", number), "trunk"
		if issue.kind == r14Run {
			repo, branch, base = "acme/widgets", claim.IssueBranch(blocker), "main"
		}
		pull = r.github.add(&r14Pull{number: number, repo: repo, branch: branch, base: base, blocker: blocker})
	}
	from, to := &blocker, (*string)(nil)
	if reached {
		from, to = nil, &blocker
		if !slices.Contains(issue.pulls, number) {
			issue.pulls = append(issue.pulls, number)
		}
	} else {
		issue.pulls = slices.DeleteFunc(issue.pulls, func(n int) bool { return n == number })
	}
	payload, err := json.Marshal(struct {
		Repo   string  `json:"repo"`
		Number int     `json:"number"`
		From   *string `json:"from"`
		To     *string `json:"to"`
	}{pull.repo, number, from, to})
	if err != nil {
		r.t.Fatal(err)
	}
	event := r.appendEvent(issue, "issue.pull_request_attribution_changed", payload)
	if issue.kind != r14Other {
		fact := r.decodeFact(issue, event)
		r.applyFact("dispatch", r.eventFactID(issue), fact)
	}
	r.settle()
}

// pullFrom attributes pull request number to blocker, from branch, and opens it.
func (r *r14Rig) pullFrom(blocker string, number int, branch string) {
	r.t.Helper()
	r.attribute(blocker, number, true)
	r.github.mu.Lock()
	r.github.pulls[number].branch = branch
	r.github.mu.Unlock()
	r.openPull(number)
}

// pullFromIn is pullFrom for a pull request in repo, onto that repository's default branch in the
// rig's GitHub (defaultBranch), whose head branch lives in headRepo, a fork, or in repo for "".
func (r *r14Rig) pullFromIn(blocker string, number int, repo, headRepo, branch string) {
	r.t.Helper()
	base := map[string]string{"acme/widgets": "main", "other/repo": "trunk"}[repo]
	r.github.add(&r14Pull{number: number, repo: repo, headRepo: headRepo, branch: branch, base: base, blocker: blocker})
	r.attribute(blocker, number, true)
	r.openPull(number)
}

// plan has Dispatch serve key's plan of tasks, as its daemon wrote it.
func (r *r14Rig) plan(key string, tasks ...dispatch.IssuePlanTask) {
	r.t.Helper()
	issue := r.issue(key)
	issue.plan = &dispatch.IssuePlan{Generation: 1, Tasks: tasks}
	r.sync(issue)
}

// openPull opens or reopens pull request number; a run blocker hears GitHub's webhook.
func (r *r14Rig) openPull(number int) {
	r.t.Helper()
	r.step()
	pull, reopened := r.github.open(number, r.now())
	r.syncPulls()
	if r.issue(pull.blocker).kind == r14Run {
		opened := intake.OpenedOn(pull.repo, pull.branch, pull.answer())
		opened.Reopened = reopened
		r.applyFact("github", fmt.Sprintf("github:opened:%d:%d", number, r.now().Unix()), opened)
	}
	r.settle()
}

func (r *r14Rig) mergePull(number int, base string) {
	r.t.Helper()
	r.step()
	pull := r.github.merge(number, base, r.now())
	r.syncPulls()
	if r.issue(pull.blocker).kind == r14Run {
		answer := pull.answer()
		r.applyFact("github", fmt.Sprintf("github:merged:%d", number), intake.PullRequestMerged{Repo: pull.repo, Number: number,
			MergeSHA: answer.MergeCommitSHA, HeadSHA: answer.Head.SHA, Base: base, MergedAt: r.now()})
	}
	r.settle()
}

func (r *r14Rig) closePull(number int) {
	r.t.Helper()
	r.step()
	pull := r.github.close(number, r.now())
	r.syncPulls()
	if r.issue(pull.blocker).kind == r14Run {
		r.applyFact("github", fmt.Sprintf("github:closed:%d:%d", number, r.now().Unix()), intake.PullRequestClosed{Repo: pull.repo, Number: number,
			HeadSHA: pull.answer().Head.SHA, UpdatedAt: r.now(), ClosedAt: r.now()})
	}
	r.settle()
}

// failPull has GitHub answer status to every read of pull request number; 0 answers it again.
func (r *r14Rig) failPull(number, status int) {
	r.step()
	r.github.fail(number, status)
}

func (r *r14Rig) timeoutPull(number int) { r.failPull(number, http.StatusGatewayTimeout) }

func (r *r14Rig) healPull(number int) { r.failPull(number, 0) }

func (r *r14Rig) notInstalled(owner string) {
	r.step()
	r.tokens.refuse(owner)
}

// servesNoPulls has Dispatch serve no pull_requests of key, as an older release did.
func (r *r14Rig) servesNoPulls(key string) {
	r.step()
	r.issue(key).noPulls = true
	r.sync(r.issue(key))
}

// comment raises key's Dispatch sequence with an event no fact is decoded from.
func (r *r14Rig) comment(key string) {
	r.t.Helper()
	r.step()
	issue := r.issue(key)
	r.appendEvent(issue, "comment.created", json.RawMessage(fmt.Sprintf(`{"id":"comment-%d","body":"a comment"}`, issue.seq+1)))
}

// toAccepting walks key from planning to accepting: each worker's completion, its own pull request number and a person's approval.
func (r *r14Rig) toAccepting(key string, number int) {
	r.t.Helper()
	r.wantPhase(key, phase.Planning)
	r.handoff(key, claim.RolePlanner, intake.HandoffComplete{Summary: "planned", HandoffRecord: "plan-1", HandoffVersion: 1})
	head := r.pullRequest(key, number)
	r.handoff(key, claim.RoleImplementer, intake.HandoffComplete{Summary: "implemented", Commit: head, HandoffRecord: "implement-1", HandoffVersion: 1})
	r.handoff(key, claim.RoleTester, intake.HandoffComplete{Summary: "tested", Verdict: "pass", Commit: head, HandoffRecord: "test-1", HandoffVersion: 1})
	r.handoff(key, claim.RoleReviewer, intake.HandoffComplete{Summary: "reviewed", Commit: head, HandoffRecord: "review-1", HandoffVersion: 1})
	r.approve(number, head)
	r.readMergeState(number)
	r.wantPhase(key, phase.Accepting)
	if recorded := r.recorded(key); recorded.LiveSlotBinding() == nil {
		r.t.Fatalf("%s stands in accepting with no live slot binding, want the approval's\n%s", key, r.state())
	}
	r.wantSlotted(key, "in accepting with the approval's binding")
}

// handoff is role's completion of its step of key under the claim the daemon names role by.
func (r *r14Rig) handoff(key string, role claim.Role, done intake.HandoffComplete) {
	r.t.Helper()
	r.step()
	done.Issue, done.Role, done.Claim, done.Generation = key, role, r.claimOf(key, role), r.recorded(key).Generation
	r.applyFact("api", fmt.Sprintf("handoff:%s:%s:%d", key, role, r.now().Unix()), done)
	r.settle()
}

// pullRequest opens pull request number on key's own branch and the daemon hears GitHub's webhook; it answers the head.
func (r *r14Rig) pullRequest(key string, number int) string {
	r.t.Helper()
	r.step()
	pull := r.github.add(&r14Pull{number: number, repo: "acme/widgets", branch: claim.IssueBranch(key), base: "main", mergeState: "clean"})
	r.github.open(number, r.now())
	answer := pull.answer()
	r.applyFact("github", fmt.Sprintf("github:opened:%d:%d", number, r.now().Unix()), intake.OpenedOn(pull.repo, pull.branch, answer))
	r.settle()
	return answer.Head.SHA
}

// approve is a person's approval of head on pull request number, whose write access is read from GitHub as the consumer reads it.
func (r *r14Rig) approve(number int, head string) {
	r.t.Helper()
	r.step()
	review, err := intake.ResolveAuthorCanWrite(context.Background(), intake.PullRequestReview{Repo: "acme/widgets", Number: number, ID: int64(number),
		SubmittedAt: r.now(), State: "approved", CommitID: head, HeadSHA: head, Author: "a-writer", Body: "Approved."}, r.w.reviewerCanWrite)
	if err != nil {
		r.t.Fatalf("read the approval author's permission: %v", err)
	}
	r.applyFact("github", fmt.Sprintf("github:review:%d:%d", number, r.now().Unix()), review)
	r.settle()
}

// readMergeState is the read of GitHub's merge state that the approval asks for (workflow's askMergeState), made at once.
func (r *r14Rig) readMergeState(number int) {
	r.t.Helper()
	r.step()
	if _, _, _, err := r.w.readMergeState(context.Background(), pullReadOf("acme/widgets", number)); err != nil {
		r.t.Fatalf("read the merge state of pull request %d: %v", number, err)
	}
	drainFixtureRank(r.t, r.pool, r.w.admission, r.board, r.w.handlers...)
	r.settle()
}

// sendBack is the architect of key's tree moving key from accepting to implementing, with what its route reads.
func (r *r14Rig) sendBack(key string) {
	r.t.Helper()
	r.step()
	recorded := r.recorded(key)
	entry, err := store.ReadOnly(r.t.Context(), r.pool, "read the open step", func(ctx context.Context, tx pgx.Tx) (record.StepEntry, error) {
		return record.NewStore().OpenStep(ctx, tx, key, recorded.Generation, "")
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.applyFact("api", fmt.Sprintf("phase/backward:%s:%d", key, r.now().Unix()), intake.BackwardMove{Issue: key, Requester: claim.RoleArchitect,
		To: phase.Implementing, Reason: "the acceptance found work left", By: r.claimOf(recorded.Tree, claim.RoleArchitect), Generation: recorded.Generation, Entry: entry})
	r.wantPhase(key, phase.Implementing)
	r.settle()
}

func (r *r14Rig) claimOf(key string, role claim.Role) claim.Token {
	r.t.Helper()
	project, err := claim.ProjectToken(r14Project)
	if err != nil {
		r.t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *r14Rig) recorded(key string) record.Issue {
	r.t.Helper()
	issue, err := store.ReadOnly(r.t.Context(), r.pool, "read the record", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, key)
	})
	if err != nil || issue == nil {
		r.t.Fatalf("read the record of %s: %v (recorded %t)", key, err, issue != nil)
	}
	return *issue
}

// runPlan records the plan of key, a blocker the daemon runs, at its generation: one task that
// merges and runs at its first step on branch, as a started run's plan rows stand.
func (r *r14Rig) runPlan(key, branch string) {
	r.t.Helper()
	issue := r.recorded(key)
	version := record.PlanVersion{Issue: key, Generation: issue.Generation, Version: 1, Source: record.PlanSourceDefault,
		GivenAt: r.now()}
	task := record.PlanTask{Issue: key, Generation: issue.Generation, Task: "default", PlanVersion: 1, Merges: true, Branch: branch,
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
	step := record.PlanStep{Issue: key, Generation: issue.Generation, Task: "default", Position: 1, Role: "implementer", Type: "implementation"}
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step})
	}); err != nil {
		r.t.Fatalf("record the plan of %s: %v", key, err)
	}
}

func (r *r14Rig) wantPhase(key string, at phase.Phase) {
	r.t.Helper()
	if got := r.recorded(key).Phase; got != at {
		r.t.Fatalf("%s stands in %s, want %s\n%s", key, got, at, r.state())
	}
}

// tick is one controller turn, then the rank reads after it.
func (r *r14Rig) tick() {
	r.t.Helper()
	r.step()
	r.ticks++
	r.w.applyControllerTick(context.Background(), r.now())
	drainFixtureRank(r.t, r.pool, r.w.admission, r.board, r.w.handlers...)
	r.settle()
}

// restart is the next boot on the same database: a new runtime and its reconcile of the listing.
func (r *r14Rig) restart() {
	r.t.Helper()
	r.step()
	r.boots++
	r.w = r.runtime()
	r.w.consumers = bootClaimConsumers(r.t, r.pool)
	if err := r.w.reconcile(context.Background()); err != nil {
		r.t.Fatalf("the boot's reconcile: %v", err)
	}
	drainFixtureRank(r.t, r.pool, r.w.admission, r.board, r.w.handlers...)
	r.settle()
}

// settle opens the design gate of each waiter slotted at admitted in a generation not yet opened, so it can give its slot back.
func (r *r14Rig) settle() {
	r.t.Helper()
	for _, key := range r.order {
		issue := r.issues[key]
		if !issue.waiter || !r.slotted(key) {
			continue
		}
		recorded, err := store.ReadOnly(r.t.Context(), r.pool, "read the waiter", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return record.NewStore().Issue(ctx, tx, key)
		})
		if err != nil {
			r.t.Fatal(err)
		}
		if recorded == nil || recorded.Phase != phase.Admitted || recorded.Generation <= issue.gated {
			continue
		}
		issue.gated = recorded.Generation
		version := int(recorded.Generation)
		mark := record.EventMark{Seq: issue.seq, At: r.now()}
		r.applyFact("api", fmt.Sprintf("r14-gate:%s:%d", key, version), intake.GateRegistered{Issue: key, ArtifactID: "spec-" + key, Version: version,
			DispatchVersion: version, ApprovedVersion: version, ApprovedMark: mark, Since: mark, ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}})
	}
}

func (r *r14Rig) slotted(key string) bool {
	r.t.Helper()
	slots, err := store.ReadOnly(r.t.Context(), r.pool, "read the slots", func(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
		return record.NewStore().Slots(ctx, tx)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
}

// cutsOn is every cut the store holds on blocker.
func (r *r14Rig) cutsOn(blocker string) []record.BlockerCut {
	r.t.Helper()
	cuts, err := store.ReadOnly(r.t.Context(), r.pool, "read the cuts", func(ctx context.Context, tx pgx.Tx) ([]record.BlockerCut, error) {
		return record.NewStore().BlockerCutsOn(ctx, tx, []string{blocker})
	})
	if err != nil {
		r.t.Fatalf("read the cuts on %s: %v", blocker, err)
	}
	return cuts
}

// waitsOn is what blockers.Blocked says key waits on.
func (r *r14Rig) waitsOn(key string) []string {
	r.t.Helper()
	blocked, err := store.ReadOnly(r.t.Context(), r.pool, "judge the line", func(ctx context.Context, tx pgx.Tx) ([]record.BlockedIssue, error) {
		records := record.Store(projectRecords{Store: record.NewStore(), project: r14Project})
		issues, err := records.LiveIssues(ctx, tx, r14Project)
		if err != nil {
			return nil, err
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return nil, err
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, r14Project, issues, r.w.gatedSteps)
		if err != nil {
			return nil, err
		}
		rows, facts, line, _, err := blockers.JudgeLine(ctx, tx, records, r14Project, issues, record.OwnSlots(issues, slots), facts, nil, r.now())
		if err != nil {
			return nil, err
		}
		return blockers.Blocked(rows, issues, line, facts), nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, issue := range blocked {
		if issue.Issue == key {
			return issue.BlockedBy
		}
	}
	return nil
}

// pullReads counts GET /pulls/{number}.
func (r *r14Rig) pullReads(number int) int { return r.github.readsOf(number) }

// historyReads counts reads of key's event log.
func (r *r14Rig) historyReads(key string) int {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	return r.board.reads[key]
}

// issueReads counts reads of key's row.
func (r *r14Rig) issueReads(key string) int {
	reads := 0
	for _, asked := range r.board.asked() {
		if asked == key {
			reads++
		}
	}
	return reads
}

func (r *r14Rig) seq(key string) int64 { return r.issue(key).seq }

func (r *r14Rig) defaultBranch(number int) string {
	if pull := r.github.pull(number); pull != nil && pull.repo == "acme/widgets" {
		return "main"
	}
	return "trunk"
}

func (r *r14Rig) wantSlotted(key, when string) {
	r.t.Helper()
	if !r.slotted(key) {
		r.t.Fatalf("%s holds no slot %s, want it holding one\n%s", key, when, r.state())
	}
}

func (r *r14Rig) wantGivenBack(key, when string) {
	r.t.Helper()
	if r.slotted(key) {
		r.t.Fatalf("%s holds a slot %s, want it given back\n%s", key, when, r.state())
	}
}

func (r *r14Rig) wantWaits(key string, waits ...string) {
	r.t.Helper()
	if r.slotted(key) {
		r.t.Fatalf("%s holds a slot, want it waiting on %v\n%s", key, waits, r.state())
	}
	got := r.waitsOn(key)
	for _, want := range waits {
		if !slices.Contains(got, want) {
			r.t.Fatalf("%s waits on %v, want %s among them\n%s", key, got, want, r.state())
		}
	}
}

// state is the records, slots, mirror rows and acceptances a failure reports.
func (r *r14Rig) state() string {
	r.t.Helper()
	var lines []string
	lines = append(lines, fmt.Sprintf("clock %s, %d turns", r.now().Format(time.TimeOnly), r.ticks))
	err := store.TransactWith(r.t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		held := make([]string, 0, len(slots))
		for _, slot := range slots {
			held = append(held, slot.Issue)
		}
		lines = append(lines, fmt.Sprintf("slots %v", held))
		mirrored, err := records.DispatchIssuesOf(ctx, tx, r.order)
		if err != nil {
			return err
		}
		for _, key := range r.order {
			line := key
			if issue, err := records.Issue(ctx, tx, key); err != nil {
				return err
			} else if issue != nil {
				line += fmt.Sprintf(" record %s generation %d status %s", issue.Phase, issue.Generation, issue.Status)
			}
			for _, row := range mirrored {
				if row.Key != key {
					continue
				}
				line += fmt.Sprintf(" mirror %s@%d blockers %v accepted %v", row.Status, row.Seq, row.Blockers, row.Accepted)
				if merge := row.Merge; merge != nil {
					line += fmt.Sprintf(" merge seq %d known %t history %t recorded %t pulls %+v", merge.Seq, merge.Known, merge.HistoryKnown, merge.Recorded, merge.PullRequests)
				}
			}
			line += fmt.Sprintf(" dispatch %s@%d", r.issues[key].status, r.issues[key].seq)
			lines = append(lines, line)
		}
		return nil
	})
	if err != nil {
		lines = append(lines, "state read failed: "+err.Error())
	}
	return strings.Join(lines, "\n")
}

func (r *r14Rig) moveStatus(issue *r14Issue, status string) json.RawMessage {
	issue.status = status
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	return r.issueEvent(issue, kind, []string{"status"})
}

func (r *r14Rig) prepareStatus(issue *r14Issue, status string) intake.DispatchIssue {
	r.t.Helper()
	return r.prepared(r.decode(issue, r.moveStatus(issue, status)))
}

// issueEvent appends an issue event of issue as it stands, naming changed.
func (r *r14Rig) issueEvent(issue *r14Issue, kind string, changed []string) json.RawMessage {
	r.t.Helper()
	repo := issue.resolvedRepo()
	links := []dispatch.IssueLink{}
	payload, err := json.Marshal(struct {
		Key           string               `json:"key"`
		Project       string               `json:"project"`
		Status        string               `json:"status"`
		Title         string               `json:"title"`
		Parent        *string              `json:"parent"`
		Rank          string               `json:"rank"`
		Priority      *int                 `json:"priority"`
		Labels        []string             `json:"labels"`
		ResolvedRepo  *string              `json:"resolved_repo"`
		BlockedBy     []string             `json:"blocked_by"`
		Claim         *dispatch.Claim      `json:"claim"`
		ExternalLinks []dispatch.IssueLink `json:"external_links"`
		Changed       []string             `json:"changed,omitempty"`
		LastSeq       int64                `json:"last_seq"`
	}{Key: issue.key, Project: issue.project, Status: issue.status, Title: issue.key, Rank: issue.rank, Labels: issue.labels,
		ResolvedRepo: &repo, BlockedBy: append([]string{}, issue.blockers...), ExternalLinks: links, Changed: changed, LastSeq: issue.seq + 1})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.appendEvent(issue, kind, payload)
}

// appendEvent appends an intake.EventLogEntry to issue's log at its next sequence.
func (r *r14Rig) appendEvent(issue *r14Issue, kind string, payload json.RawMessage) json.RawMessage {
	r.t.Helper()
	issue.seq++
	r.eventID++
	notify := true
	event := intake.EventLogEntry{ID: r.eventID, IssueKey: issue.key, Seq: issue.seq, Notify: &notify, Type: kind, CreatedAt: r.now(), Payload: payload}
	event.Actor.Kind, event.Actor.ID = "user", "alice"
	encoded, err := json.Marshal(event)
	if err != nil {
		r.t.Fatal(err)
	}
	issue.log = append(issue.log, encoded)
	r.sync(issue)
	return encoded
}

func (r *r14Rig) decodeFact(issue *r14Issue, event json.RawMessage) intake.Fact {
	r.t.Helper()
	fact, _, err := intake.DecodeDispatchEvent(issue.project, issue.key, event)
	if err != nil || fact == nil {
		r.t.Fatalf("decode the event of %s = %#v, %v; want a fact", issue.key, fact, err)
	}
	return fact
}

func (r *r14Rig) decode(issue *r14Issue, event json.RawMessage) intake.DispatchIssue {
	r.t.Helper()
	decoded, ok := r.decodeFact(issue, event).(intake.DispatchIssue)
	if !ok {
		r.t.Fatalf("the event of %s decoded to no issue fact", issue.key)
	}
	return decoded
}

func (r *r14Rig) prepared(fact intake.DispatchIssue) intake.DispatchIssue {
	r.t.Helper()
	prepared, err := r.w.prepareRepository(context.Background(), fact)
	if err != nil {
		r.t.Fatalf("prepare the event %d of %s: %v", fact.Seq, fact.Key, err)
	}
	return prepared
}

func (r *r14Rig) applyPrepared(fact intake.DispatchIssue) {
	r.t.Helper()
	r.applyFact("dispatch", fmt.Sprintf("dispatch:%s:%d", fact.Key, fact.Seq), fact)
}

func (r *r14Rig) eventFactID(issue *r14Issue) string {
	return fmt.Sprintf("dispatch:%s:%d", issue.key, issue.seq)
}

// applyFact applies fact through the runtime's handlers, then the owed passes and rank reads.
func (r *r14Rig) applyFact(source, id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(context.Background(), r.pool, source, id, fact, r.w.handlers...)
	if err != nil {
		r.t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		r.t.Fatalf("apply %s: refused %+v", id, result.Refusal)
	}
	drainFixtureRank(r.t, r.pool, r.w.admission, r.board, r.w.handlers...)
}

// sync has the Dispatch stand-in answer issue's row and listing summary as the rig holds it.
func (r *r14Rig) sync(issue *r14Issue) {
	answer := dispatch.Issue{Key: issue.key, Project: issue.project, Title: issue.key, Status: issue.status, Rank: issue.rank,
		Labels: slices.Clone(issue.labels), HandedOver: slices.Contains(issue.labels, dispatch.LegionLabel), LastSeq: issue.seq,
		ResolvedRepo: issue.resolvedRepo(), BlockedBy: slices.Clone(issue.blockers), LinksKnown: true, Links: []dispatch.IssueLink{},
		PullRequestsKnown: !issue.noPulls, Plan: issue.plan}
	if !issue.noPulls {
		answer.PullRequests = []dispatch.IssuePullRequest{}
		for _, state := range []string{"open", "merged", "closed"} {
			for _, number := range issue.pulls {
				if pull := r.github.pull(number); pull != nil && pull.dispatchState() == state {
					answer.PullRequests = append(answer.PullRequests, dispatch.IssuePullRequest{Repo: pull.repo, Number: number, State: state,
						URL: fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, number)})
				}
			}
		}
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	if r.board.issues == nil {
		r.board.issues = map[string]dispatch.Issue{}
		r.board.logs = map[string][]json.RawMessage{}
	}
	r.board.issues[issue.key] = answer
	r.board.logs[issue.key] = slices.Clone(issue.log)
	if issue.project != r14Project {
		return
	}
	summary := dispatch.IssueSummary{Key: issue.key, Title: issue.key, Status: issue.status, Rank: issue.rank, HandedOver: answer.HandedOver,
		Labels: slices.Clone(issue.labels), LastSeq: issue.seq, ResolvedRepo: "acme/widgets", BlockedBy: slices.Clone(issue.blockers)}
	r.board.summaries = slices.DeleteFunc(r.board.summaries, func(listed dispatch.IssueSummary) bool { return listed.Key == issue.key })
	r.board.summaries = append(r.board.summaries, summary)
	slices.SortFunc(r.board.summaries, func(a, b dispatch.IssueSummary) int { return strings.Compare(a.Key, b.Key) })
}

func (r *r14Rig) syncPulls() {
	for _, key := range r.order {
		r.sync(r.issues[key])
	}
}
