// The rig of the whole-daemon tests of new work on a closed issue whose work merged
// (merged_new_work_test.go, D17 of the done-by-checks plan): the workflow's engine and admission as
// the daemon wires them (the mirror, the engine and admission, in that order), the daemon's outbox
// runner over them with the merge read's executor among the kinds it runs, the controller's tick as
// the daemon applies it, and a Dispatch and a GitHub of the test's own. The Dispatch is the real one
// where a test reads Dispatch's own routes (mnwDispatch), and otherwise the merge read's board
// (mergeReadBoard of outbox_merge_read_test.go), which answers the issue read and the results read
// in their own shape and counts each read.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	mnwProject     = "ACME"
	mnwToken       = "acme"
	mnwRoot        = "ACME-1"
	mnwChild       = "ACME-2"
	mnwSeq         = 5
	mnwMergeUnread = "merge-unread"
	mnwCheck       = "c-merge-reported"
)

const mnwVerification = "# Verification\n\n:::check{#" + mnwCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` + "\nThe widgets report their merge once it reaches main.\n:::\n"

func mnwStart() time.Time {
	return time.Now().UTC().Truncate(24 * time.Hour).Add(2*24*time.Hour + 20*time.Hour)
}

type mnwRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	seen      *outboxFactHandler
	handlers  []intake.Handler
	notices   *outboxPublisher
	envoy     *noticeListener
	runner    *outbox
	w         *workflowRuntime
	mu        sync.Mutex
	now       time.Time
	facts     int
}

func newMNWRig(t *testing.T, client dispatch.Client, githubAPI string) *mnwRig {
	t.Helper()
	return newMNWRigOn(t, isolatedOutboxPool(t), client, githubAPI)
}

func newMNWRigOn(t *testing.T, pool *store.Pool, client dispatch.Client, githubAPI string) *mnwRig {
	t.Helper()
	r := &mnwRig{t: t, ctx: context.Background(), pool: pool, records: record.NewStore(), seen: &outboxFactHandler{},
		notices: &outboxPublisher{}, now: mnwStart()}
	r.engine = workflow.New(r.records, workflow.Config{Project: mnwProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: r.clock}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, r.engine, 4, mnwProject, quietLogger())
	r.admission.UseClock(r.clock)
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, mnwProject), r.engine, r.admission, r.seen}
	r.runner = &outbox{log: quietLogger(), pool: r.pool, records: r.records, dispatch: client, notices: r.notices, handlers: r.handlers,
		tokens: outboxTokens{}, githubAPI: githubAPI, dispatchProject: mnwProject, project: mnwToken, stateDir: t.TempDir(), now: r.clock,
		engine: r.engine, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock}
	r.w = &workflowRuntime{pool: r.pool, records: r.records, handlers: r.handlers, dispatch: client, dispatchProject: mnwProject,
		bootID: "mnw-boot", gatedSteps: config.DesignGateRootIssues.Steps(), log: quietLogger()}
	return r
}

func (r *mnwRig) withEnvoy() {
	r.t.Helper()
	r.envoy = newNoticeListener()
	server := httptest.NewServer(r.envoy)
	r.t.Cleanup(server.Close)
	r.runner.notices = notify.New(server.URL, "mnw-envoy-token")
	registerProjectController(r.t, r.pool, mnwProject)
	r.envoy.holds(string(claim.ControllerToken(mnwToken)), "ses-controller")
}

func (r *mnwRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *mnwRig) at(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = at
}

func (r *mnwRig) transact(write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.TransactWith(pg.InClass(r.ctx, pg.ClassFacts), r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		return write(ctx, tx)
	}); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

func (r *mnwRig) read(read func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, read); err != nil {
		r.t.Fatalf("read the record: %v", err)
	}
}

func mnwRank(key string) string {
	if key == mnwRoot {
		return "A"
	}
	return "B"
}

func mnwIssue(key, tree string, parent *string, at phase.Phase, status string, seq int64) record.Issue {
	return record.Issue{Key: key, Tree: tree, Parent: parent, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: mnwProject,
		Title: key, Phase: at, Generation: 1, TreeGeneration: 1, Status: status, DispatchStatus: status, Rank: mnwRank(key), HandedOver: true,
		LastDispatchSeq: seq}
}

func (r *mnwRig) liveTree(rootSeq, childSeq int64) {
	r.t.Helper()
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, r.records, mnwIssue(mnwRoot, mnwRoot, nil, phase.Implementing, "in_progress", rootSeq), phase.Implementing); err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: mnwRoot, Index: 0, AdmittedAt: r.clock()}); err != nil {
			return err
		}
		if _, err := r.records.OpenTreeLifecycle(ctx, tx, mnwToken, mnwRoot, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		_, err := recordtest.SeedAt(ctx, tx, r.records, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", childSeq), phase.Done)
		return err
	})
	r.gate(mnwRoot)
	r.gate(mnwChild)
	if class := r.class(mnwChild); class != record.MergeHistoryNone {
		r.t.Fatalf("the class of %s as seeded = %s, want NONE: its record holds no row of its merge", mnwChild, class)
	}
}

func (r *mnwRig) gate(key string) {
	r.t.Helper()
	approved := 3
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 3, ApprovedVersion: &approved, EverOpened: true})
	})
}

func (r *mnwRig) gates(key string) map[record.DesignStep]string {
	r.t.Helper()
	identity := map[record.DesignStep]string{}
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, key)
		for step, gate := range gates {
			approved := "none"
			if gate.ApprovedVersion != nil {
				approved = strconv.Itoa(*gate.ApprovedVersion)
			}
			identity[step] = gate.ArtifactID + "@" + approved
		}
		return err
	})
	return identity
}

func (r *mnwRig) issue(key string) record.Issue {
	r.t.Helper()
	var got *record.Issue
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = r.records.Issue(ctx, tx, key)
		return err
	})
	if got == nil {
		r.t.Fatalf("the record holds no issue %s", key)
	}
	return *got
}

func (r *mnwRig) class(key string) record.MergeHistoryClass {
	r.t.Helper()
	var class record.MergeHistoryClass
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.records.MergeHistoryOf(ctx, tx, key)
		class = row.Class
		return err
	})
	return class
}

func (r *mnwRig) apply(source string, fact intake.Fact) {
	r.t.Helper()
	r.facts++
	if _, err := intake.ApplyFact(r.ctx, r.pool, source, fmt.Sprintf("mnw-%s-%d", source, r.facts), fact, r.handlers...); err != nil {
		r.t.Fatalf("apply %T: %v", fact, err)
	}
}

const mnwPerson = "smoke"

func mnwMove(key, parent, status string, seq int64, who string) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: mnwRank(key),
		HandedOver: true, ResolvedRepo: liveRepo}
	switch who {
	case "person":
		fact.PersonActor = mnwPerson
	case "controller":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, seq, claim.RoleController
	}
	return fact
}

func (r *mnwRig) pending(key string) (record.MergeRead, time.Time, bool) {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload, next_at from outbox where issue = $1 and kind = $2 order by id`, key,
		string(record.OutboxKindMergeRead))
	if err != nil {
		r.t.Fatalf("read the merge_read rows of %s: %v", key, err)
	}
	defer rows.Close()
	var reads []record.MergeRead
	var due time.Time
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload, &due); err != nil {
			r.t.Fatalf("read a merge_read row of %s: %v", key, err)
		}
		var read record.MergeRead
		if err := json.Unmarshal(payload, &read); err != nil {
			r.t.Fatalf("decode a merge_read row of %s: %v", key, err)
		}
		reads = append(reads, read)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the merge_read rows of %s: %v", key, err)
	}
	switch len(reads) {
	case 0:
		return record.MergeRead{}, time.Time{}, false
	case 1:
		return reads[0], due.UTC(), true
	}
	r.t.Fatalf("%s holds %d merge_read rows, want at most one", key, len(reads))
	return record.MergeRead{}, time.Time{}, false
}

var mnwTurnKinds = []record.OutboxKind{record.OutboxKindMergeRead, record.OutboxKindControllerNotice}

func (r *mnwRig) turn() {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, "", mnwTurnKinds); !drained {
		r.t.Fatal("the outbox's turn left a due row it could not claim")
	}
}

func (r *mnwRig) readMerge(key string, limit int) {
	r.t.Helper()
	for range limit {
		read, due, standing := r.pending(key)
		if !standing || read.Progress.State != "" && !read.Progress.RefreshAsked() {
			return
		}
		if due.After(r.clock()) {
			r.at(due)
		}
		r.turn()
	}
	r.t.Fatalf("the merge read of %s did not end in %d turns", key, limit)
}

func (r *mnwRig) runAll() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

func (r *mnwRig) slotted(key string) bool {
	r.t.Helper()
	held := false
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(ctx, tx)
		for _, slot := range slots {
			held = held || slot.Issue == key
		}
		return err
	})
	return held
}

func (r *mnwRig) tick() {
	r.t.Helper()
	r.w.applyControllerTick(r.ctx, r.clock())
}

func (r *mnwRig) ranked() {
	r.t.Helper()
	testrank.Drain(r.t, r.pool, r.handlers...)
}

func (r *mnwRig) told(kind string) int {
	r.t.Helper()
	published := 0
	for _, publish := range r.notices.publishes() {
		if notice, ok := publish.payload.(record.Notice); ok && string(notice.Kind) == kind {
			published++
		}
	}
	return r.standing(kind) + published
}

func (r *mnwRig) standing(kind string) int {
	r.t.Helper()
	var standing int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = $1 and payload->>'kind' = $2`,
		string(record.OutboxKindControllerNotice), kind).Scan(&standing); err != nil {
		r.t.Fatalf("count the %s controller notices: %v", kind, err)
	}
	return standing
}

func (r *mnwRig) delivered(kind string) []markedNotice {
	r.t.Helper()
	var notices []markedNotice
	for _, published := range r.envoy.acceptedOn(notify.RoleTopicPrefix + string(claim.ControllerToken(mnwToken))) {
		var notice markedNotice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			r.t.Fatalf("decode the payload %q the controller's role topic took: %v", published.Payload, err)
		}
		if string(notice.Kind) == kind {
			notices = append(notices, notice)
		}
	}
	return notices
}

func (r *mnwRig) retained(key string) markedNotice {
	r.t.Helper()
	id, createdAt, ok := record.ParseOutboxKey(key)
	if !ok || createdAt.IsZero() {
		r.t.Fatalf("the key %q of a delivered notice names no outbox row and its created_at", key)
	}
	kept, found, err := store.PublishedControllerNotice(r.ctx, r.pool, mnwProject, id, key, r.clock())
	if err != nil || !found {
		r.t.Fatalf("the notice kept for outbox row %d = found %t, %v; want the one published", id, found, err)
	}
	var notice markedNotice
	if err := json.Unmarshal(kept.Payload, &notice); err != nil {
		r.t.Fatalf("decode the notice %q kept for outbox row %d: %v", kept.Payload, id, err)
	}
	return notice
}

func (r *mnwRig) noticed(key, kind string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		key, string(record.OutboxKindNotice), kind).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s notices: %v", key, kind, err)
	}
	return count
}

type mnwRequest struct {
	role      claim.Role
	carriedBy uint64
}

func (r *mnwRig) requests(key string) []mnwRequest {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select role, coalesce(carried_by, 0) from defects where issue = $1 and kind = 'request' order by id`, key)
	if err != nil {
		r.t.Fatalf("read the requests of %s: %v", key, err)
	}
	defer rows.Close()
	var got []mnwRequest
	for rows.Next() {
		var role string
		var carried int64
		if err := rows.Scan(&role, &carried); err != nil {
			r.t.Fatalf("read a request of %s: %v", key, err)
		}
		got = append(got, mnwRequest{role: claim.Role(role), carriedBy: uint64(carried)})
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the requests of %s: %v", key, err)
	}
	return got
}

func (r *mnwRig) waits(key string, generation uint64, requester claim.Role) record.MergeRead {
	r.t.Helper()
	got := r.issue(key)
	read, _, standing := r.pending(key)
	if got.Generation != generation || got.Phase != phase.Done || got.Status != "todo" || got.NextChange != 0 || !standing {
		r.t.Fatalf("after the todo %s stands at generation %d in %s with status %s and change %d, with a merge_read row %t; "+
			"want generation %d at done with todo, no change and one merge_read row: the request waits for its merge read",
			key, got.Generation, got.Phase, got.Status, got.NextChange, standing, generation)
	}
	if read.Generation != generation || read.Requester != requester {
		r.t.Fatalf("%s's merge read = %+v, want one of generation %d asked by %s", key, read, generation, requester)
	}
	if requests := r.requests(key); len(requests) != 0 {
		r.t.Fatalf("the requests of %s = %+v, want none before its merge is read", key, requests)
	}
	if reentered := r.noticed(key, "child-status"); reentered != 0 {
		r.t.Fatalf("child-status notices of %s = %d, want none: nothing re-entered it", key, reentered)
	}
	return read
}

func (r *mnwRig) started(key string, generation uint64, role claim.Role) record.Issue {
	r.t.Helper()
	got := r.issue(key)
	if got.Generation != generation || got.NextChange != generation || got.NextChanges != 1 || got.Phase == phase.Done {
		r.t.Fatalf("%s stands at generation %d in %s with status %s, change %d of %d; want its next change %d started, the first",
			key, got.Generation, got.Phase, got.Status, got.NextChange, got.NextChanges, generation)
	}
	if requests := r.requests(key); len(requests) != 1 || requests[0].role != role || requests[0].carriedBy != generation {
		r.t.Fatalf("the requests of %s = %+v, want one of %s carried by generation %d", key, requests, role, generation)
	}
	if read, _, standing := r.pending(key); standing {
		r.t.Fatalf("%s still holds its merge read %+v once its next change started, want it finished", key, read)
	}
	return got
}

func mnwMerged(t *testing.T, got record.Issue, number int, head, sha string) {
	t.Helper()
	if got.Merge.Number != number || got.Merge.Head != head || got.Merge.SHA != sha || got.Merge.Base != "main" || got.Merge.Repo != liveRepo ||
		got.Merge.MergedAt.IsZero() {
		t.Fatalf("%s's merge snapshot = %+v, want %s#%d merged as %s from %s into main", got.Key, got.Merge, liveRepo, number, sha, head)
	}
}

type mnwCountedDispatch struct {
	dispatch.Client
	mu    sync.Mutex
	reads map[string]int
}

func newMNWCountedDispatch(base, token string) *mnwCountedDispatch {
	return &mnwCountedDispatch{Client: dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), reads: map[string]int{}}
}

func (d *mnwCountedDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	d.count("issue")
	return d.Client.IssueRow(ctx, key)
}

func (d *mnwCountedDispatch) IssueResults(ctx context.Context, key string) (dispatch.IssueResults, error) {
	d.count("results")
	return d.Client.IssueResults(ctx, key)
}

func (d *mnwCountedDispatch) count(read string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads[read]++
}

func (d *mnwCountedDispatch) counted(read string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads[read]
}

type mnwDispatch struct {
	t      *testing.T
	server *scratchDispatch
	js     jetstream.JetStream
	github *doneByChecksGitHub
	root   createdIssue
	child  createdIssue
}

func newMNWDispatch(t *testing.T) *mnwDispatch {
	t.Helper()
	d := &mnwDispatch{t: t, server: startScratchDispatchOn(t, scratchDispatchOptions{})}
	dispatchCall(t, d.server.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": mnwProject, "name": "Merged new work"}, nil)
	d.issues()
	return d
}

func newMNWDispatchWithMerge(t *testing.T) *mnwDispatch {
	t.Helper()
	natsURL := workflowNATS(t)
	d := &mnwDispatch{t: t, js: workflowJetStream(t, natsURL), github: newDoneByChecksGitHub(t)}
	d.server = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: d.github.url})
	base := d.server.base
	dispatchCall(t, base, http.MethodPost, "/api/v1/projects", map[string]string{"key": mnwProject, "name": "Merged new work"}, nil)
	dispatchCall(t, base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]any{"repo": liveRepo}, nil)
	dispatchCall(t, base, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, nil)
	d.issues()
	dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+mnwChild+"/artifacts",
		map[string]string{"name": "verification.md", "content": mnwVerification}, nil)
	d.github.open(41, claim.IssueBranch(mnwChild), stepRecordsHead)
	d.publishPull("opened")
	d.github.merge(41, doneByChecksMergeCommit)
	d.publishPull("closed")
	d.awaitComparedWith(mnwChild, doneByChecksMergeCommit)
	return d
}

func (d *mnwDispatch) issues() {
	d.t.Helper()
	dispatchCall(d.t, d.server.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": mnwProject, "title": mnwRoot}, &d.root)
	dispatchCall(d.t, d.server.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": mnwProject, "title": mnwChild, "parent": mnwRoot},
		&d.child)
	if d.root.Key != mnwRoot || d.child.Key != mnwChild {
		d.t.Fatalf("Dispatch made the project's issues %q and %q, want %s and %s", d.root.Key, d.child.Key, mnwRoot, mnwChild)
	}
}

func (d *mnwDispatch) patch(key string, body map[string]any) int64 {
	d.t.Helper()
	var edited createdIssue
	dispatchCall(d.t, d.server.base, http.MethodPatch, "/api/v1/issues/"+key, body, &edited)
	if edited.LastSeq == 0 {
		d.t.Fatalf("Dispatch's answer to the edit of %s names no sequence", key)
	}
	return edited.LastSeq
}

func (d *mnwDispatch) publishPull(action string) {
	d.t.Helper()
	pull, held := d.github.pullRequest(41)
	if !held {
		d.t.Fatalf("GitHub holds no pull request #41 to publish %s of", action)
	}
	subject, payload := rigPullEvent(d.t, pull.rigGitHubPull, doneByChecksTitle, "", action)
	publishEnvelopeOn(d.t, d.js, subject, "github", fmt.Sprintf("%s-pr-%d-%s", mnwProject, pull.number, action), payload)
}

type mnwComparedChecks struct {
	Checks []struct {
		ComparedWith []struct {
			MergeCommit string `json:"merge_commit"`
		} `json:"compared_with"`
	} `json:"checks"`
}

func (read mnwComparedChecks) compares(merge string) bool {
	for _, check := range read.Checks {
		for _, basis := range check.ComparedWith {
			if basis.MergeCommit == merge {
				return true
			}
		}
	}
	return false
}

func (d *mnwDispatch) awaitComparedWith(key, merge string) {
	d.t.Helper()
	var last string
	if !testwait.Holds(stepRecordsWait, time.Second, func() bool {
		answer, err := d.personRead("/api/v1/issues/" + key + "/results")
		if err != nil {
			last = err.Error()
			return false
		}
		last = string(answer)
		var read mnwComparedChecks
		if err := json.Unmarshal(answer, &read); err != nil {
			last = fmt.Sprintf("%s: %v", answer, err)
			return false
		}
		return read.compares(merge)
	}) {
		d.t.Fatalf("Dispatch's results of %s name no basis at the merge %s within %s; the last read: %s", key, merge, stepRecordsWait, last)
	}
}

func (d *mnwDispatch) personRead(path string) ([]byte, error) {
	return personGet(scratchDispatchClient, d.server.base, mnwPerson, path)
}
