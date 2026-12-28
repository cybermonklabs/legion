package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const bootedReplayWait = 60 * time.Second

var replayNumbers atomic.Int64

func init() { replayNumbers.Store(9065000) }

type replayBoot struct {
	t       *testing.T
	cfg     config.Config
	pool    *store.Pool
	board   *liveDispatch
	js      jetstream.JetStream
	logs    *syncBuffer
	rt      *fake.Runtime
	built   *built
	d       *daemon
	gh      *replayGitHub
	project string
	mu      sync.Mutex
	rows    []*replayRow

	shownLinks map[string][]string

	heldReads map[string]string
	apply     func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	logged    bool

	bootTook, secondBoot time.Duration
}

func newReplayBoot(t *testing.T) *replayBoot {
	t.Helper()
	pool := isolatedOutboxPool(t)
	recordOutboxWrites(t, pool)
	natsURL := workflowNATS(t)
	b := &replayBoot{t: t, pool: pool, js: workflowJetStream(t, natsURL), logs: &syncBuffer{}, shownLinks: map[string][]string{}, heldReads: map[string]string{}}
	b.gh = newReplayGitHub(t)
	b.cfg = workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		b.board = newLiveDispatch(t, project)
		b.board.lists = true
		server := httptest.NewServer(http.HandlerFunc(b.serveDispatch))
		t.Cleanup(server.Close)
		return server.URL
	})
	b.cfg.PostgresDSN = pool.Config().ConnString()
	b.cfg.AdmissionCap = 200
	project, err := claim.ProjectToken(b.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	b.project = project
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the GitHub stand-in's unanswered requests: %v", b.gh.unanswered())
		}
	})
	return b
}

func (b *replayBoot) serveDispatch(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		b.board.ServeHTTP(w, req)
		return
	}
	if issue := issueOfDispatchPath(req.URL.Path); issue != "" && req.URL.Path == "/api/v2/issues/"+issue+"/workflow" {
		b.serveWorkflow(w, req, issue)
		return
	}
	recorded := httptest.NewRecorder()
	b.board.ServeHTTP(recorded, req)
	var body any
	decoder := json.NewDecoder(bytes.NewReader(recorded.Body.Bytes()))
	decoder.UseNumber()
	if recorded.Code != http.StatusOK || decoder.Decode(&body) != nil {
		for name, values := range recorded.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(recorded.Body.Bytes())
		return
	}
	b.mu.Lock()
	b.rewriteIssues(body)
	b.mu.Unlock()
	for name, values := range recorded.Header() {
		w.Header()[name] = values
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(recorded.Code)
	_ = json.NewEncoder(w).Encode(body)
}

func (b *replayBoot) serveWorkflow(w http.ResponseWriter, req *http.Request, issue string) {
	b.board.mu.Lock()
	entry, found := b.board.issues[issue]
	b.board.mu.Unlock()
	if !found {
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "no such issue")
		return
	}
	b.mu.Lock()
	var repository string
	for _, r := range b.rows {
		if r.key == issue {
			repository = r.repo
			break
		}
	}
	b.mu.Unlock()
	task := dispatch.WorkflowTask{ID: "implement", Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue, Project: b.cfg.Project, Revision: entry.seq, Status: entry.status, Open: entry.status != "done",
		Labeled: entry.handed, Repository: &repository,
		Approval:  dispatch.WorkflowApprovalBasis{Required: true, Cited: []dispatch.WorkflowApprovalInput{}, Revision: entry.seq},
		Admission: dispatch.WorkflowAdmission{Rank: &entry.rank, BlockedBy: []string{}},
		Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(issue, 1), Generation: 1, Source: "default", Group: "owner",
			Tasks: []dispatch.WorkflowTask{task}},
		Tasks:    []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role, ReadinessRevision: entry.seq}},
		Children: []dispatch.WorkflowChild{}, Asks: []dispatch.WorkflowAsk{}, Attempts: []dispatch.WorkflowAttempt{},
		FailureRounds: []dispatch.WorkflowFailureRound{}, Checks: []dispatch.WorkflowCheckSet{}, PullRequests: []dispatch.WorkflowPull{},
		Defects: []dispatch.WorkflowDefect{}, CIFailures: []dispatch.WorkflowCIFailure{},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
		b.t.Errorf("write workflow snapshot of %s: %v", issue, err)
	}
}

func (b *replayBoot) rewriteIssues(value any) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			b.rewriteIssues(item)
		}
	case map[string]any:
		if key, ok := v["key"].(string); ok {
			for _, r := range b.rows {
				if r.key != key {
					continue
				}
				if _, named := v["resolved_repo"]; named {
					v["resolved_repo"] = r.repo
				}
				if links, shown := b.shownLinks[key]; shown {
					external := []any{}
					for _, url := range links {
						external = append(external, map[string]any{"url": url})
					}
					v["external_links"] = external
				}
			}
		}
		for _, item := range v {
			b.rewriteIssues(item)
		}
	}
}

type replayRowSpec struct {
	name         string
	at           phase.Phase
	reviewer     bool
	implementer  bool
	unserialized bool
	branch       string
	recordAs     string
	spellAs      string
}

type replayRow struct {
	b                  *replayBoot
	spec               replayRowSpec
	key, repo, spelled string
	number             int
	branch             string
	head, moved, live  string
	mergeSHA           string
	pull               *replayPull
	implementer        claim.Token
	mu                 sync.Mutex
	holds              []*replayHold
	applied            []string
	keptRead           map[string]bool
	published          []replayPublished
	agent              *replayAgent
	other              int
	otherPull          *replayPull

	run       *testing.T
	startedAt time.Time
	took      time.Duration
	onApplied func(name string)
	started   map[string]int
}

func (r *replayRow) starts(eventID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started[eventID]
}

func (r *replayRow) t() *testing.T {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		return r.run
	}
	return r.b.t
}

func (r *replayRow) runs(t *testing.T) {
	r.mu.Lock()
	r.run = t
	r.mu.Unlock()
	r.startedAt = time.Now()
	t.Cleanup(func() {
		r.took = time.Since(r.startedAt)
		t.Logf("%s ran in %s", r.spec.name, r.took.Round(time.Millisecond))
	})
}

func replayRowTimes(rows []*replayRow) string {
	var line []string
	for _, r := range rows {
		line = append(line, fmt.Sprintf("%s %s", r.spec.name, r.took.Round(time.Millisecond)))
	}
	return strings.Join(line, "; ")
}

type replayPublished struct {
	eventID string
	seq     uint64
}

func (b *replayBoot) row(spec replayRowSpec) *replayRow {
	t := b.t
	t.Helper()
	b.mu.Lock()
	index := len(b.rows) + 1
	b.mu.Unlock()
	number := int(replayNumbers.Add(1))
	key := fmt.Sprintf("%s-%d", b.cfg.Project, index)
	repo := fmt.Sprintf("acme/u1r%d", number)
	if spec.recordAs != "" {
		repo = spec.recordAs
	}
	spelled := repo
	if spec.spellAs != "" {
		spelled = spec.spellAs
	}
	branch := claim.IssueBranch(key)
	if spec.branch != "" {
		branch = spec.branch
	}
	r := &replayRow{b: b, spec: spec, key: key, repo: repo, spelled: spelled, number: number, branch: branch,
		head: replaySHA(key, "head"), moved: replaySHA(key, "moved"), live: replaySHA(key, "live"), mergeSHA: replaySHA(key, "merge"),
		keptRead: map[string]bool{}}
	r.pull = b.gh.add(repo, spelled, number, branch, r.head)
	ctx := context.Background()
	records := record.NewStore()
	status := map[phase.Phase]string{phase.Implementing: "in_progress", phase.Reviewing: "needs_review", phase.Merging: "merging"}[spec.at]
	if status == "" {
		status = "in_progress"
	}
	rank := fmt.Sprintf("M%04d", index)
	if err := store.Transact(ctx, b.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Project: b.cfg.Project, Tree: key,
			Title: key, Phase: spec.at, Generation: 1, Status: status, DispatchStatus: status, HandedOver: true, Rank: rank, LastDispatchSeq: 1}, spec.at); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		implementer, err := claim.NewToken(b.project, key, claim.RoleImplementer)
		if err != nil {
			return err
		}
		r.implementer = implementer
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implementer}); err != nil {
			return err
		}
		if spec.reviewer {
			reviewer, err := claim.NewToken(b.project, key, claim.RoleReviewer)
			if err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer, HandoffRecord: "review-1",
				HandoffVersion: 1, Summary: "reviewed", CompletedAt: time.Now().Add(-time.Minute)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	st, err := testpg.OpenStore(ctx, b.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.OpenTreeLifecycle(ctx, b.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	if spec.implementer {
		if _, err := st.AdmitClaim(ctx, supervise.Claim{Token: r.implementer, Project: b.project, Tree: key, Issue: key, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
			t.Fatalf("record %s's implementer mid-launch: %v", key, err)
		}
		task := fmt.Sprintf("Continue %s. Issue: %s. Phase: implementing.", key, key)
		if err := st.PutDelivery(ctx, r.implementer, supervise.Delivery{ID: "seeded-start-" + randomSuffix(t), Task: task, Generation: 1,
			Phase: phase.Implementing, QueuedAt: time.Now()}); err != nil {
			t.Fatalf("record the task %s's implementer start left pending: %v", key, err)
		}
		writePrompt(t, b.cfg, r.implementer)
	}
	b.board.show(key, status)
	b.board.sequence(key, rank, 1)
	hooks := intake.TestHooks{BeforeTransaction: r.beforeTransaction, AfterPullRequestKeys: r.afterKeys,
		AfterKeptRead: r.afterKeptRead, Applied: r.appliedFact}
	if spec.unserialized {
		hooks.Transact = testpg.TransactUnserialized
	}
	restore := intake.UseTestHooksFor(number, hooks)
	t.Cleanup(restore)
	b.mu.Lock()
	b.rows = append(b.rows, r)
	b.mu.Unlock()
	return r
}

func replaySHA(key, what string) string {
	sum := sha1.Sum([]byte(key + "/" + what))
	return hex.EncodeToString(sum[:])
}

func (b *replayBoot) boot(tune func(*overrides)) {
	b.t.Helper()
	reads := len(loggedMessages(b.t, b.logs.String(), "boot_read_summary"))
	started := b.start(tune)
	testwait.WithinPolling(b.t, bootedReplayWait, 10*time.Millisecond, "completion of this daemon's startup pull request reads", func() bool {
		return len(loggedMessages(b.t, b.logs.String(), "boot_read_summary")) > reads
	})
	took := time.Since(started)
	if b.bootTook == 0 {
		b.bootTook = took
	} else {
		b.secondBoot = took
	}
	b.t.Logf("booted the daemon of %d rows in %s", len(b.rows), took.Round(time.Millisecond))
}

func TestAStartupPastTheGitHubConsumerGapReadsACurrentPullRequest(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: "github-gap", at: phase.Testing})
	if err := store.Transact(t.Context(), b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: r.key, Repo: r.repo, Number: r.number,
			Branch: r.branch, Base: "main", HeadSHA: r.head, State: record.PullRequestOpen,
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
	r.pull.open()
	r.pull.moveTold(r.moved)
	b.boot(nil)
	if got := r.record(); got.Head != "moved" {
		t.Fatalf("a new GitHub durable left #%d at %q, want the head the startup read found", r.number, got.Head)
	}
	b.stop()
	r.pull.moveTold(r.live)
	r.pull.touch()
	b.boot(nil)
	if got := r.record(); got.Head != "moved" {
		t.Fatalf("normal restart with the existing durable read #%d at %q, want it left at moved", r.number, got.Head)
	}

	b.stop()
	ctx := t.Context()
	const stream = "ENVOY_NOTIFICATIONS"
	durable := "legion-go-" + b.cfg.Project + "-github"
	consumer, err := b.js.Consumer(ctx, stream, durable)
	if err != nil {
		t.Fatalf("find the GitHub durable left by the daemon: %v", err)
	}
	if _, err := b.js.Publish(ctx, "notifications.test.retained", []byte("retained")); err != nil {
		t.Fatal(err)
	}
	retained, err := b.js.Stream(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	firstRetained := retained.CachedInfo().State.FirstTime
	if firstRetained.IsZero() {
		t.Fatal("the deliberately retained message did not establish a stream retention boundary")
	}
	old := firstRetained.Add(-100 * time.Hour)
	if _, err := b.pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 1, $2)
		on conflict (consumer) do update set stream_time = excluded.stream_time`, durable, old); err != nil {
		t.Fatal(err)
	}
	b.boot(nil)
	after, err := b.js.Consumer(ctx, stream, durable)
	if err != nil || !after.CachedInfo().Created.Equal(consumer.CachedInfo().Created) {
		t.Fatalf("startup did not keep the original GitHub durable: %v", err)
	}
	if got := r.record(); got.Head != "live" {
		t.Fatalf("the existing durable had a position older than the retained stream, but startup left #%d at %q; want live", r.number, got.Head)
	}
}

func (b *replayBoot) bootUnwaited(tune func(*overrides)) {
	b.t.Helper()
	started := b.start(tune)
	b.bootTook = time.Since(started)
}

func (b *replayBoot) start(tune func(*overrides)) time.Time {
	b.t.Helper()
	started := time.Now()
	if b.d != nil {
		rebindHeldPorts(b.t, &b.cfg)
	}
	b.rt, b.built = fake.NewRuntime(), &built{}
	b.rt.InPod = true
	o := fakeRuntime(b.rt, b.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = b.gh.url
	o.controllerTicks = make(chan time.Time)
	o.entrySweep = time.Hour
	o.outboxSweep = 100 * time.Millisecond
	o.holdOutbox = func(row record.OutboxRow) bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.heldReads[row.Issue] == string(row.Kind)
	}
	o.supervising = func(_ *supervisor, apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)) {
		b.mu.Lock()
		b.apply = apply
		b.mu.Unlock()
	}
	if tune != nil {
		tune(&o)
	}
	b.d = startDaemonLogging(b.t, b.cfg, o, slog.New(slog.NewJSONHandler(b.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if !b.logged {
		b.logged = true
		b.t.Cleanup(func() {
			if b.t.Failed() {
				b.t.Logf("the daemon's log:\n%s", tailLines(b.logs.String(), 400))
			}
		})
	}
	return started
}

func (b *replayBoot) bootMarks() int {
	b.t.Helper()
	var count int
	if err := b.pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`).Scan(&count); err != nil {
		b.t.Fatalf("count the boot facts: %v", err)
	}
	return count
}

func (b *replayBoot) stop() {
	b.t.Helper()
	b.d.stop()
}

func (b *replayBoot) applyFact(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
	b.mu.Lock()
	apply := b.apply
	b.mu.Unlock()
	return apply(ctx, source, eventID, fact)
}

func (b *replayBoot) showLinks(r *replayRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.shownLinks[r.key] = []string{"https://github.com/" + r.repo + "/pull/" + strconv.Itoa(r.number)}
}

func (r *replayRow) holdReads(kind string) {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	r.b.heldReads[r.key] = kind
}

func tailLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (b *replayBoot) awaitMark(t *testing.T, source, eventID string) {
	t.Helper()
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, fmt.Sprintf("the mark of %s %s", source, eventID), func() bool {
		return b.marked(t, source, eventID)
	})
}

func (b *replayBoot) marked(t *testing.T, source, eventID string) bool {
	t.Helper()
	var marked bool
	if err := b.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id like $2)`,
		source, eventID).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s %s: %v", source, eventID, err)
	}
	return marked
}

func (b *replayBoot) streamPoint() intake.StreamPoint {
	b.t.Helper()
	stream, err := b.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		b.t.Fatalf("read the notification stream: %v", err)
	}
	info, err := stream.Info(context.Background())
	if err != nil {
		b.t.Fatalf("read the notification stream's state: %v", err)
	}
	return intake.StreamPoint{Created: info.Created, Seq: info.State.LastSeq}
}

func (b *replayBoot) publish(subject, source, eventID, payload string) uint64 {
	b.t.Helper()
	data, err := json.Marshal(map[string]any{"event_id": eventID, "source": source, "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "booted replay rig event", "payload": payload, "trace_id": eventID})
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bootedReplayWait)
	defer cancel()
	ack, err := b.js.Publish(ctx, subject, data, jetstream.WithMsgID(eventID))
	if err != nil {
		b.t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *replayRow) eventID(kind string) string { return r.key + "/" + kind }

func (r *replayRow) subjectOf(number int, suffix string) string {
	return fmt.Sprintf("notifications.github.%s.pr.%d%s", strings.ReplaceAll(r.spelled, "/", "."), number, suffix)
}

func (r *replayRow) pullPayload(number int, action, head string, fields map[string]string) string {
	payload := map[string]string{"action": action, "author": "author", "base_ref": "main", "body": "", "head_ref": r.branch,
		"head_repo": r.spelled, "head_sha": head, "kind": "pr", "merged": "false", "number": strconv.Itoa(number), "repo": r.spelled,
		"sender": "author", "title": "a pull request", "url": fmt.Sprintf("https://github.com/%s/pull/%d", r.spelled, number)}
	for name, value := range fields {
		payload[name] = value
	}
	data, err := json.Marshal(payload)
	if err != nil {
		r.t().Fatal(err)
	}
	return string(data)
}

const replayReviewID = 901

func (r *replayRow) publishKind(kind, eventID string) string {
	r.t().Helper()
	if eventID == "" {
		eventID = r.eventID(kind)
	}
	var subject, payload string
	switch kind {
	case "opened", "reopened":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, kind, r.head, nil)
	case "synchronize":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, "synchronize", r.moved, map[string]string{"before": r.head})
	case "live":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, "synchronize", r.live, map[string]string{"before": r.moved})
	case "close":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, "closed", r.head, nil)
	case "merge":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, "closed", r.head, map[string]string{"merged": "true", "merge_commit_sha": r.mergeSHA})
	case "dequeue":
		subject, payload = r.subjectOf(r.number, ""), r.pullPayload(r.number, "dequeued", r.head, nil)
	case "review", "review-truncated":
		subject, payload = r.subjectOf(r.number, ".review"), r.reviewPayload(r.reviewHead(), kind == "review-truncated")
	case "settlement":
		subject, payload = r.subjectOf(r.number, ".checks"), r.checksPayload(r.head, eventID)
	case "settlement-moved":
		subject, payload = r.subjectOf(r.number, ".checks"), r.checksPayload(r.moved, eventID)
	case "other-closed":
		subject, payload = r.subjectOf(r.other, ""), r.pullPayload(r.other, "closed", r.head, nil)
	default:
		r.t().Fatalf("no kind %q", kind)
	}
	if kind == "opened" || kind == "reopened" {
		r.pull.open()
	}
	seq := r.b.publish(subject, "github", eventID, payload)
	r.mu.Lock()
	r.published = append(r.published, replayPublished{eventID: eventID, seq: seq})
	r.mu.Unlock()
	r.b.gh.published(r, kind)
	return eventID
}

func (r *replayRow) reviewHead() string {
	if r.pull.publishedState().head == r.moved {
		return r.moved
	}
	return r.head
}

const replayReviewApp = "legion-review[bot]"

func (r *replayRow) reviewPayload(head string, truncated bool) string {
	author, id := "a-writer", replayReviewID
	if truncated {
		author, id = replayReviewApp, replayReviewID+1
	}
	payload, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": r.spelled, "number": strconv.Itoa(r.number),
		"parent_kind": "pr", "author": author, "url": fmt.Sprintf("https://github.com/%s/pull/%d#review", r.spelled, r.number), "state": "approved",
		"review_id": strconv.Itoa(id), "submitted_at": time.Now().UTC().Format(time.RFC3339), "commit_id": head, "head_sha": head,
		"body": "approved", "body_truncated": strconv.FormatBool(truncated)})
	if err != nil {
		r.t().Fatal(err)
	}
	return string(payload)
}

func (r *replayRow) checksPayload(head, snapshot string) string {
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{"kind": "checks", "repo": r.spelled, "number": strconv.Itoa(r.number), "sha": head,
		"check_runs": []map[string]any{{"name": "pr-checks-result", "id": 11}, {"name": "review", "id": 12}}, "generation": 1, "snapshot": snapshot,
		"settled_at": time.Now().UnixMilli(), "failed": group("pr-checks-result"), "passed": group("review"), "running": group(), "queued": group(),
		"cancelled": group(), "skipped": group(), "failing_checks": []string{"pr-checks-result"}})
	if err != nil {
		r.t().Fatal(err)
	}
	return string(payload)
}

func (r *replayRow) awaitPublished() {
	t := r.t()
	t.Helper()
	r.mu.Lock()
	published := slices.Clone(r.published)
	r.mu.Unlock()
	for _, p := range published {
		r.b.awaitMark(t, "github", p.eventID)
	}
}

type replayHold struct {
	at      string
	match   func(source, eventID string, fact intake.Fact) bool
	fails   bool
	reached chan struct{}
	release chan struct{}
	taken   bool
	let     sync.Once
}

func (r *replayRow) hold(at string, match func(source, eventID string, fact intake.Fact) bool) *replayHold {
	h := &replayHold{at: at, match: match, reached: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	r.holds = append(r.holds, h)
	r.mu.Unlock()
	r.t().Cleanup(h.free)
	return h
}

func (r *replayRow) holdThenFail(match func(source, eventID string, fact intake.Fact) bool) *replayHold {
	h := r.hold("before", match)
	r.mu.Lock()
	h.fails = true
	r.mu.Unlock()
	return h
}

func (h *replayHold) free() { h.let.Do(func() { close(h.release) }) }

func (h *replayHold) awaitReached(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(bootedReplayWait):
		t.Fatalf("%s never reached its hold", what)
	}
}

func (r *replayRow) wait(ctx context.Context, at, source, eventID string, fact intake.Fact) *replayHold {
	r.mu.Lock()
	var held *replayHold
	for _, h := range r.holds {
		if !h.taken && h.at == at && h.match(source, eventID, fact) {
			h.taken, held = true, h
			break
		}
	}
	r.mu.Unlock()
	if held == nil {
		return nil
	}
	close(held.reached)
	select {
	case <-held.release:
	case <-ctx.Done():
	}
	return held
}

func (r *replayRow) beforeTransaction(ctx context.Context, source, eventID string, fact intake.Fact) error {
	r.mu.Lock()
	if r.started == nil {
		r.started = map[string]int{}
	}
	r.started[eventID]++
	r.mu.Unlock()
	if held := r.wait(ctx, "before", source, eventID, fact); held != nil && held.fails {
		return fmt.Errorf("the rig fails the apply of %s/%s it held", source, eventID)
	}
	return nil
}

func (r *replayRow) afterKeys(ctx context.Context, source, eventID string, fact intake.Fact) {
	r.wait(ctx, "keys", source, eventID, fact)
}

func (r *replayRow) afterKeptRead(ctx context.Context, source, eventID string, fact intake.Fact, found bool) {
	r.mu.Lock()
	if !found {
		r.keptRead[eventID] = true
	}
	r.mu.Unlock()
	if !found {
		r.wait(ctx, "kept-read", source, eventID, fact)
	}
}

func (r *replayRow) appliedFact(_ context.Context, source, eventID string, fact intake.Fact) {
	name := replayApplyName(fact)
	if name == "" {
		return
	}
	r.mu.Lock()
	r.applied = append(r.applied, name)
	on := r.onApplied
	r.mu.Unlock()
	r.b.gh.applied(r, fact)
	if on != nil {
		on(name)
	}
}

func (r *replayRow) whenApplied(on func(name string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onApplied = on
}

func (r *replayRow) applies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.applied)
}

func (r *replayRow) keptOnRead(eventID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keptRead[eventID]
}

func replayIsEvent(id string) func(string, string, intake.Fact) bool {
	return func(_, eventID string, _ intake.Fact) bool { return eventID == id }
}

func replayIsRecorder(source, eventID string, fact intake.Fact) bool {
	switch f := fact.(type) {
	case intake.PullRequestLinkReadDone, intake.PullRequestBranchReadDone:
		return true
	case intake.PullRequestOpened:
		return f.ForCompletion || replayIsOpenedRead(source, eventID, fact)
	}
	return replayIsBoot(source, eventID, fact)
}

func replayIsOpenedRead(_, eventID string, fact intake.Fact) bool {
	_, opened := fact.(intake.PullRequestOpened)
	return opened && strings.HasPrefix(eventID, "opened-read:")
}

func replayIsBoot(_, _ string, fact intake.Fact) bool {
	_, booted := fact.(intake.DaemonBooted)
	return booted
}

type replayRecord struct {
	Recorded        bool
	Head            string
	Base            string
	State           string
	BaseMoved       string
	MergeState      string
	CheckedHead     string
	Failing         []string
	Runs            []string
	ReviewSeen      int64
	Decision        string
	MergeQueueReads int
	Kept            []string
	row             string
}

func (r *replayRow) named(sha string) string {
	switch sha {
	case r.head:
		return "head"
	case r.moved:
		return "moved"
	case r.live:
		return "live"
	case "":
		return ""
	}
	return sha
}

func (r *replayRow) record() replayRecord {
	t := r.t()
	t.Helper()
	var rec replayRecord
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestRowByNumber(ctx, tx, r.repo, r.number)
		return err
	}); err != nil {
		t.Fatalf("read #%d of %s: %v", r.number, r.repo, err)
	}
	if pr != nil {
		rec.Recorded, rec.Head, rec.Base, rec.State, rec.BaseMoved = true, r.named(pr.HeadSHA), pr.Base, string(pr.State), r.named(pr.BaseMoved)
		rec.MergeState, rec.CheckedHead, rec.Failing, rec.ReviewSeen = string(pr.MergeState), r.named(pr.CheckedHead), slices.Clone(pr.Failing), pr.ReviewSeen.ID
		for _, run := range pr.CheckRuns {
			rec.Runs = append(rec.Runs, run.Name)
		}
		slices.Sort(rec.Failing)
	}
	if err := r.b.pool.QueryRow(context.Background(), `select coalesce((select decision->>'state' from phases where issue = $1 and role = 'reviewer'), '')`,
		r.key).Scan(&rec.Decision); err != nil {
		t.Fatalf("read %s's decision: %v", r.key, err)
	}
	rec.MergeQueueReads = outboxWrites(t, r.b.pool, r.key, record.OutboxKindMergeQueueRead)
	rec.Kept = r.kept()
	if pr != nil {
		whole, _ := json.Marshal(pr)
		rec.row = string(whole)
	}
	return rec
}

func (r *replayRow) kept() []string {
	t := r.t()
	t.Helper()
	rows, err := r.b.pool.Query(context.Background(), `select kind from kept_pull_request_facts where number = $1 order by stream_created, stream_seq`, r.number)
	if err != nil {
		t.Fatalf("read the kept facts of #%d: %v", r.number, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

func (r *replayRow) recorded() bool {
	t := r.t()
	t.Helper()
	var found bool
	if err := r.b.pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where lower(repo) = lower($1) and number = $2)`,
		r.repo, r.number).Scan(&found); err != nil {
		t.Fatalf("read whether #%d is recorded: %v", r.number, err)
	}
	return found
}

func (r *replayRow) awaitRecorded(what string) {
	t := r.t()
	t.Helper()
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, what, r.recorded)
}

var replayReadKinds = []string{string(record.OutboxKindPullRequestLinkRead), string(record.OutboxKindPullRequestBranchRead),
	string(record.OutboxKindMergeQueueRead), string(record.OutboxKindConflictConfirm), string(record.OutboxKindMergeRead),
	string(record.OutboxKindCloseRead), string(record.OutboxKindForwardMergeRead)}

func (r *replayRow) settle() {
	t := r.t()
	t.Helper()
	r.awaitPublished()
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "the reads of "+r.key+" to end", func() bool {
		var queued int
		if err := r.b.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = any($2)`, r.key, replayReadKinds).Scan(&queued); err != nil {
			t.Fatalf("count the reads queued for %s: %v", r.key, err)
		}
		return queued == 0 && time.Since(r.pull.lastAsked()) > replayQuiet
	})
}

const replayQuiet = 400 * time.Millisecond

type replayGitHub struct {
	t      *testing.T
	url    string
	mu     sync.Mutex
	pulls  map[int]*replayPull
	byRepo map[string]map[int]*replayPull
	missed []string
}

type replayPull struct {
	gh      *replayGitHub
	number  int
	repo    string
	spelled string
	branch  string

	listed bool

	published, told replayPullState

	permissionStatus           int
	bodyReads, permissionReads int
	asked                      time.Time

	armed       bool
	readRelease <-chan struct{}
}

type replayPullState struct {
	state    string
	head     string
	mergeSHA string
	updated  time.Time
	reviews  []int64
}

func newReplayGitHub(t *testing.T) *replayGitHub {
	g := &replayGitHub{t: t, pulls: map[int]*replayPull{}, byRepo: map[string]map[int]*replayPull{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *replayGitHub) add(repo, spelled string, number int, branch, head string) *replayPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := replayPullState{state: "open", head: head, updated: time.Now().UTC().Truncate(time.Second)}
	p := &replayPull{gh: g, number: number, repo: repo, spelled: spelled, branch: branch, published: state, told: state}
	g.pulls[number] = p
	for _, name := range []string{repo, spelled} {
		lower := strings.ToLower(name)
		if g.byRepo[lower] == nil {
			g.byRepo[lower] = map[int]*replayPull{}
		}
		g.byRepo[lower][number] = p
	}
	return p
}

func (p *replayPull) open() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.listed = true
}

func (p *replayPull) arm() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.armed = true
}

func (p *replayPull) holdPullReads() (resume func()) {
	p.gh.mu.Lock()
	release := make(chan struct{})
	p.readRelease = release
	p.gh.mu.Unlock()
	return sync.OnceFunc(func() {
		p.gh.mu.Lock()
		p.readRelease = nil
		close(release)
		p.gh.mu.Unlock()
	})
}

func (p *replayPull) failPermission(status int) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.permissionStatus = status
}

func (p *replayPull) reads() (body, permission int) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	return p.bodyReads, p.permissionReads
}

func (p *replayPull) publishedState() replayPullState {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	return p.published
}

func (p *replayPull) showHead(head string) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.published.head, p.told.head = head, head
}

func (p *replayPull) touch() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.published.updated = p.published.updated.Add(time.Minute)
	p.told.updated = p.published.updated
}

func (p *replayPull) moveTold(head string) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.told.head, p.told.updated = head, time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	p.published.head, p.published.updated = head, p.told.updated
}

func (p *replayPull) lastAsked() time.Time {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	return p.asked
}

func (g *replayGitHub) published(r *replayRow, kind string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := r.pull
	switch kind {
	case "synchronize":
		p.published.head, p.published.updated = r.moved, p.published.updated.Add(time.Second)
	case "live":
		p.published.head, p.published.updated = r.live, p.published.updated.Add(time.Second)
	case "close":
		p.published.state = "closed"
	case "merge":
		p.published.state, p.published.mergeSHA = "merged", r.mergeSHA
	case "reopened":
		p.published.state = "open"
	case "other-closed":
		if r.otherPull != nil {
			r.otherPull.published.state, r.otherPull.told.state = "closed", "closed"
		}
	}
}

func (g *replayGitHub) applied(r *replayRow, fact intake.Fact) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := r.pull
	switch f := fact.(type) {
	case intake.PullRequestOpened:
		if f.Number == r.number && !replayIsRecorder("github", "", fact) {
			p.told.state, p.told.head = "open", f.HeadSHA
		}
	case intake.PullRequestSynchronized:
		p.told.head, p.told.updated = f.HeadSHA, p.told.updated.Add(time.Second)
	case intake.PullRequestClosed:
		if f.Number == r.number {
			p.told.state = "closed"
		}
	case intake.PullRequestMerged:
		p.told.state, p.told.mergeSHA = "merged", f.MergeSHA
	case intake.PullRequestReview:
		if !slices.Contains(p.told.reviews, f.ID) {
			p.told.reviews = append(p.told.reviews, f.ID)
		}
	}
}

func (g *replayGitHub) unanswered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.missed)
}

func (p *replayPull) pullJSON(s replayPullState) map[string]any {
	state, merged := s.state, false
	if state == "merged" {
		state, merged = "closed", true
	}
	pull := map[string]any{
		"number": p.number, "state": state, "merged": merged, "mergeable": true, "mergeable_state": "clean", "draft": false,
		"title": "a pull request", "body": "", "user": map[string]string{"login": "author"},
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", p.spelled, p.number),
		"updated_at": s.updated.Format(time.RFC3339),
		"base":       map[string]any{"ref": "main", "sha": liveBaseSHAOf(p.repo), "repo": map[string]any{"full_name": p.spelled}},
		"head":       map[string]any{"ref": p.branch, "sha": s.head, "repo": map[string]any{"full_name": p.spelled}},
	}
	if merged {
		pull["merge_commit_sha"], pull["merged_at"] = s.mergeSHA, s.updated.Format(time.RFC3339)
	}
	if state == "closed" {
		pull["closed_at"] = s.updated.Format(time.RFC3339)
	}
	return pull
}

func liveBaseSHAOf(repo string) string { return replaySHA(strings.ToLower(repo), "main") }

func (g *replayGitHub) serve(w http.ResponseWriter, req *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		g.graphQL(w, req)
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/repos/")
	parts := strings.Split(rest, "/")
	if !ok || len(parts) < 2 {
		g.miss(w, req)
		return
	}
	repo := parts[0] + "/" + parts[1]
	pulls := g.byRepo[strings.ToLower(repo)]
	tail := parts[2:]
	switch {
	case req.Method == http.MethodPost && len(tail) == 2 && tail[0] == "git" && tail[1] == "refs":
		w.WriteHeader(http.StatusCreated)
		write(map[string]any{})
	case req.Method != http.MethodGet:
		g.miss(w, req)
	case len(tail) == 0:

		spelled := repo
		for _, p := range pulls {
			spelled = p.spelled
			break
		}
		owner, name, _ := strings.Cut(spelled, "/")
		write(map[string]any{"full_name": spelled, "name": name, "default_branch": "main", "owner": map[string]string{"login": owner}})
	case len(tail) == 2 && tail[0] == "branches":
		write(map[string]any{"name": tail[1], "protected": false, "commit": map[string]string{"sha": liveBaseSHAOf(repo)}})
	case len(tail) >= 3 && tail[0] == "git" && tail[1] == "ref" && tail[2] == "heads":
		branch := strings.Join(tail[3:], "/")
		sha := liveBaseSHAOf(repo)
		for _, p := range pulls {
			if p.branch == branch {
				sha = p.told.head
			}
		}
		write(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": sha}})
	case len(tail) == 3 && tail[0] == "collaborators" && tail[2] == "permission":
		status := 0
		for _, p := range pulls {
			p.permissionReads++
			p.asked = time.Now()
			status = max(status, p.permissionStatus)
		}
		if status != 0 {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, http.StatusText(status)), status)
			return
		}
		write(map[string]any{"permission": "write", "user": map[string]string{"login": tail[1]}})
	case len(tail) == 1 && tail[0] == "pulls":
		g.list(w, req, pulls)
	case len(tail) >= 2 && tail[0] == "pulls":
		number, err := strconv.Atoi(tail[1])
		p := pulls[number]

		review := len(tail) == 4 && tail[2] == "reviews"
		if err != nil || p == nil || (!p.listed && !review) {
			g.miss(w, req)
			return
		}
		if release := p.readRelease; len(tail) == 2 && release != nil {
			g.mu.Unlock()
			select {
			case <-release:
			case <-req.Context().Done():
			}
			g.mu.Lock()
			if req.Context().Err() != nil {
				return
			}
		}
		p.asked = time.Now()
		switch {
		case len(tail) == 2:
			s := p.told
			if p.armed {
				p.armed, s = false, p.published
				p.told = p.published
			}
			write(p.pullJSON(s))
		case len(tail) == 3 && tail[2] == "reviews":
			reviews := []any{}
			for _, id := range p.told.reviews {
				var listed map[string]any
				_ = json.Unmarshal([]byte(listedReview(id, "a-writer", "APPROVED", p.told.head, time.Now().UTC().Format(time.RFC3339))), &listed)
				reviews = append(reviews, listed)
			}
			write(reviews)
		case len(tail) == 4 && tail[2] == "reviews":
			p.bodyReads++
			id, _ := strconv.ParseInt(tail[3], 10, 64)
			write(map[string]any{"id": id, "body": "approved", "state": "APPROVED", "commit_id": p.published.head, "user": map[string]string{"login": "a-writer"}})
		default:
			g.miss(w, req)
		}
	default:
		g.miss(w, req)
	}
}

func (g *replayGitHub) list(w http.ResponseWriter, req *http.Request, pulls map[int]*replayPull) {
	head := req.URL.Query().Get("head")
	_, branch, _ := strings.Cut(head, ":")
	listed := []any{}
	numbers := make([]int, 0, len(pulls))
	for number := range pulls {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	for _, number := range numbers {
		p := pulls[number]
		if !p.listed || p.branch != branch {
			continue
		}
		p.asked = time.Now()
		if p.published.state == "open" {
			p.told = p.published
			listed = append(listed, p.pullJSON(p.published))
		}
	}
	_ = json.NewEncoder(w).Encode(listed)
}

func (g *replayGitHub) graphQL(w http.ResponseWriter, req *http.Request) {
	var sent struct {
		Query string `json:"query"`
	}
	body, _ := io.ReadAll(req.Body)
	_ = json.Unmarshal(body, &sent)
	repository := map[string]any{}
	asked := false
	for _, line := range strings.Split(sent.Query, "\n") {
		_, after, found := strings.Cut(line, ": pullRequest(number: ")
		if !found {
			continue
		}
		digits, _, _ := strings.Cut(after, ")")
		number, err := strconv.Atoi(digits)
		if err != nil {
			continue
		}
		asked = true
		p := g.pulls[number]
		if p == nil || !p.listed {
			repository[pullAlias(number)] = nil
			continue
		}
		p.asked = time.Now()
		state := map[string]string{"open": "OPEN", "closed": "CLOSED", "merged": "MERGED"}[p.told.state]
		repository[pullAlias(number)] = map[string]any{"number": number, "state": state, "headRefOid": p.told.head, "headRefName": p.branch,
			"baseRefName": "main", "mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "updatedAt": p.told.updated.Format(time.RFC3339)}
	}
	if !asked {
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": repository}})
}

func (g *replayGitHub) miss(w http.ResponseWriter, req *http.Request) {
	g.missed = append(g.missed, req.Method+" "+req.URL.String())
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

var replayBootRecorders = []string{"opened", "handoff", "branch read", "link read"}

func (r *replayRow) awaitMark(source, eventID string) {
	t := r.t()
	t.Helper()
	r.b.awaitMark(t, source, eventID)
}

func (r *replayRow) queueRetainedLinkRead() {
	t := r.t()
	t.Helper()
	records := record.NewStore()
	link := record.PullRequestLink{Issue: r.key, Repo: r.repo, Number: r.number}
	read := mustOutboxRow(t, r.key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number}, time.Now())
	if err := store.Transact(t.Context(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, r.key, []record.PullRequestLink{link}); err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, read)
	}); err != nil {
		t.Fatalf("seed the stored link and its pending GitHub read for %s#%d: %v", r.repo, r.number, err)
	}
}

// retainLink stores the row's link before the daemon boots, as a link an earlier daemon took. The boot loads
// every stored link into the GitHub intake's link index (loadLinksAtBoot), which hears events of a linked pull
// request whose branch names no issue; a link written after the boot reaches that index only when the engine
// takes it (LinksTaken).
func (r *replayRow) retainLink() {
	t := r.b.t
	t.Helper()
	link := record.PullRequestLink{Issue: r.key, Repo: r.repo, Number: r.number}
	if err := store.Transact(t.Context(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(ctx, tx, r.key, []record.PullRequestLink{link})
	}); err != nil {
		t.Fatalf("seed the stored link of %s#%d before the boot: %v", r.repo, r.number, err)
	}
}

func (r *replayRow) linkTo(seq int64, linked bool) string {
	t := r.t()
	t.Helper()
	links := []map[string]string{}
	if linked {
		links = append(links, map[string]string{"url": fmt.Sprintf("https://github.com/%s/pull/%d", r.repo, r.number)})
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	r.b.board.sequence(r.key, fmt.Sprintf("M%04d", r.index()), seq)
	stored, eventID := r.b.board.storeNext(map[string]any{
		"issue_key": r.key, "artifact_id": nil, "project": r.b.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]any{"kind": "user", "id": "operator"}, "notify": true, "created_at": now,
		"payload": map[string]any{"key": r.key, "rank": fmt.Sprintf("M%04d", r.index()), "labels": liveDispatchLabels(true), "parent": nil,
			"status": r.status(), "changed": []string{"external_links"}, "project": r.b.cfg.Project, "last_seq": seq, "title": r.key,
			"resolved_repo": r.repo, "external_links": links, "created_at": now, "updated_at": now},
	})
	through := r.b.publish("notifications.dispatch.issue."+r.key+".issue.updated", "dispatch", eventID, string(stored))
	if !linked {
		testwait.Eventually(t, "the Dispatch receiver to acknowledge the unlink notice", func() bool {
			consumer, err := r.b.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.b.cfg.Project+"-dispatch")
			return err == nil && consumer.CachedInfo().AckFloor.Stream >= through
		})
		if r.recorded() {
			t.Fatalf("the task receiver acknowledged %s at sequence %d, but the old pull request #%d remains in the local record; the typed issue read does not remove legacy pull request rows", eventID, seq, r.number)
		}
	}
	return eventID
}

func (r *replayRow) index() int {
	n, _ := strconv.Atoi(strings.TrimPrefix(r.key, r.b.cfg.Project+"-"))
	return n
}

func (r *replayRow) status() string {
	switch r.spec.at {
	case phase.Reviewing:
		return "needs_review"
	case phase.Merging:
		return "merging"
	}
	return "in_progress"
}

func (r *replayRow) seedOther() {
	r.t().Helper()
	r.other = int(replayNumbers.Add(1))
	r.otherPull = r.b.gh.add(r.repo, r.spelled, r.other, r.branch, r.head)
	r.otherPull.open()
	if err := store.Transact(context.Background(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: r.key, Repo: r.repo, Number: r.other,
			Branch: r.branch, Base: "main", HeadSHA: r.head, HeadUpdatedAt: time.Now().Add(-time.Hour), Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		r.t().Fatalf("record %s's pull request #%d: %v", r.key, r.other, err)
	}
}

type replayAgent struct {
	*streamAgent
	session string
	secret  string
}

type streamAgent struct {
	conn   net.Conn
	lines  *bufio.Reader
	mu     sync.Mutex
	writer *shimwire.Writer
	tasks  []string
}

func dialStreamAgent(t *testing.T, address, bootToken string) *streamAgent {
	t.Helper()
	network, socket := "tcp", strings.TrimPrefix(address, "tcp://")
	if path, isUnix := strings.CutPrefix(address, "unix://"); isUnix {
		network, socket = "unix", path
	}
	conn, err := net.Dial(network, socket)
	if err != nil {
		t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	t.Cleanup(func() { conn.Close() })
	a := &streamAgent{conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
	a.send(shimwire.Hello2{BootToken: bootToken})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	line, err := a.lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the daemon's answer to the hello: %v", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil || frame.FrameType() != shimwire.TypeHelloAck {
		t.Fatalf("the daemon answered the hello with %q (%v), want hello_ack", line, err)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the read deadline: %v", err)
	}
	go a.serve()
	return a
}

func (a *streamAgent) serve() {
	for {
		line, err := a.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err != nil {
				return
			}
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			if !(supervise.Delivery{ID: f.DeliveryID}).Relaunch() {
				a.mu.Lock()
				a.tasks = append(a.tasks, f.Message)
				a.mu.Unlock()
			}
			a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			a.send(shimwire.AgentStart{})
			a.send(shimwire.AgentEnd{})
			a.send(shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		case shimwire.Shutdown:
			_ = a.conn.Close()
			return
		}
	}
}

func (a *streamAgent) send(frame shimwire.Frame) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.writer.WriteFrame(frame)
}

func (a *streamAgent) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.tasks)
}

func (r *replayRow) connectImplementer() {
	t := r.t()
	t.Helper()
	stage, err := store.ReadTaskWorkflowImport(t.Context(), r.b.pool, r.key)
	if err != nil {
		t.Fatalf("read the retained implementation import for %s: %v", r.key, err)
	}
	if stage.ID == "" {
		t.Fatalf("%s has no retained task import for its seeded positional claim; the live daemon no longer starts that claim or records a pull request from its positional handoff", r.key)
	}
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "a launch of "+r.key+"'s implementer", func() bool {
		for _, call := range r.b.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == r.implementer {
				return true
			}
		}
		return false
	})
	launch := lastLaunch(t, r.b.rt, r.implementer)
	r.b.built.mu.Lock()
	address := r.b.built.address
	r.b.built.mu.Unlock()
	agent := dialStreamAgent(t, address, launch.BootToken)
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "the hello of "+r.key+"'s implementer to reach its machine", func() bool {
		return claimHeldIn(r.b.d.claim(r.implementer), supervise.StateShimConnected, r.b.d.stored(r.implementer))
	})
	held := r.b.d.claim(r.implementer)
	session := held.Session
	if session == "" {

		session = "ses_impl_" + r.key
	}
	status, body := r.b.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken, SessionID: session,
		OmpSessionFile: "/sessions/" + session + ".jsonl", AgentID: "agent-" + r.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's implementer = %d %s", r.key, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode %s's registration: %v", r.key, err)
	}
	if status, body := r.b.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: r.implementer, SessionID: session,
		Secret: registered.Secret, Generation: registered.Generation}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s's implementer = %d %s", r.key, status, body)
	}
	r.agent = &replayAgent{streamAgent: agent, session: session, secret: registered.Secret}
	testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, r.key+"'s implementer to hold its implementing task", func() bool {
		return len(agent.told()) > 0
	})
}

func (r *replayRow) complete(commit string) (int, string) {
	status, body := r.b.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: r.agent.session, Secret: r.agent.secret,
		Tree: r.key, Issue: r.key}, false)
	if status != http.StatusOK {
		return status, "the grant: " + string(body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		return 0, fmt.Sprintf("decode the grant %s: %v", body, err)
	}
	report := fmt.Sprintf(`{"head":%q}`, commit)
	status, body = r.b.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{GrantID: granted.GrantID,
		Summary: "implemented", Commit: commit, Report: report}, false)
	return status, string(body)
}

func (r *replayRow) completeAsync(commit string) (<-chan int, <-chan string) {
	statuses, bodies := make(chan int, 1), make(chan string, 1)
	go func() {
		status, body := r.complete(commit)
		statuses <- status
		bodies <- body
	}()
	return statuses, bodies
}
