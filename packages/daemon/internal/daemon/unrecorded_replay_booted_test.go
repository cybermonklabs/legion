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
)

// The booted-daemon rig of c-unrecorded-replay: every test of the check
// drives a whole daemon booted by startDaemon on a database, a NATS server and a Dispatch board of
// its own. One daemon is booted for each path that records a pull request, and its rows run in it
// one after another. Each row has a pull request, an issue and a repository of its own, and the
// intake's test hooks of that row are keyed by its pull request's number
// (intake.UseTestHooksFor), so no row's hold reaches another's fact. A fact reaches the daemon
// as GitHub's envelope on the stream, as Envoy relays it; a recorder runs as the daemon runs it:
// the opened from the stream, the handoff route's read through the API (an implementer's
// completion), the read of a task's branches and the read of a linked pull request through the
// live outbox, and the two boot recorders (readIssuesAtStart, DaemonBooted.Links).

// bootedReplayWait bounds every wait of the booted rig for something the daemon does but one:
// boot's wait for GitHub's answer to a read of every row (startRead), which testwait.Until bounds,
// since the start read reads the rows one after another and that wait grows with the rows of the
// boot.
const bootedReplayWait = 60 * time.Second

// replayNumbers numbers the pull requests of every row of this process: the hooks are keyed by the
// number alone, so no two rows of the process share one, and none is a number another test of the
// package uses.
var replayNumbers atomic.Int64

func init() { replayNumbers.Store(9065000) }

// replayBoot is one booted daemon of c-unrecorded-replay and every row it runs.
type replayBoot struct {
	t     *testing.T
	cfg   config.Config
	pool  *store.Pool
	board *liveDispatch
	js    jetstream.JetStream
	logs  *syncBuffer
	rt    *fake.Runtime
	built *built
	d     *daemon
	gh    *replayGitHub
	// project is the project's claim token.
	project string
	mu      sync.Mutex
	rows    []*replayRow
	// shownLinks is the links of each issue the board's issue read answers, by its key, which the
	// boot's read of links (readLinksAtBoot) reads; an issue absent answers none.
	shownLinks map[string][]string
	// heldReads is the kind of outbox row of each issue the outbox leaves unrun for now
	// (overrides.holdOutbox, holdReads), by its key.
	heldReads map[string]string
	// apply is the daemon's own apply of a fact (overrides.supervising), set at each boot.
	apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	// logged is whether the daemon's log is printed on a failure.
	logged bool
	// bootTook is how long the first boot took, and secondBoot how long the last boot on the same
	// database took.
	bootTook, secondBoot time.Duration
}

// newReplayBoot readies one daemon's database, NATS server, Dispatch board and GitHub stand-in,
// and boots nothing: the rows are seeded first (row), since the daemon hears a repository it
// records an issue in from its boot on.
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

// serveDispatch is the rig's Dispatch: the board, whose every answer that names a row's issue
// names the row's own repository as the one Dispatch resolves it to (the board resolves every issue
// to liveRepo, which the daemon would move the row's issue to), and whose issue read of an issue
// the rig shows links of (shownLinks), the read the boot's read of links makes, answers those links.
func (b *replayBoot) serveDispatch(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		b.board.ServeHTTP(w, req)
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

// rewriteIssues gives every issue body under value that names a row's issue the row's repository
// as its resolved repository, and the links the rig shows of it. b.mu is held.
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

// replayRowSpec is what a row is seeded as: its name, the phase its issue stands in, whether its
// issue's reviewer completed its round (a person's approval then decides it), whether its
// implementer's claim is a launch the boot relaunches (the handoff route's), whether its facts take
// no project barrier (testpg.TransactUnserialized), the branch of its pull request ("" for the
// issue's own) and, for a renamed repository, the name the record keeps it under and the name GitHub serves
// and the facts spell.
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

// replayRow is one row: an issue of its own (key, in repo, with its pull request number on branch,
// opened at head) and the facts and recordings of it. moved is the head a synchronize moves the
// pull request to, live the head a later synchronize moves it to, mergeSHA a merge's commit.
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
	// run is the test of the run the row is in, nil before it runs (t); startedAt is when the run
	// began and took how long it took.
	run       *testing.T
	startedAt time.Time
	took      time.Duration
	// onApplied is told each fact the row's transactions apply (whenApplied), nil for none.
	onApplied func(name string)
	// started counts each start of ApplyFact of the row's facts, by event id (starts).
	started map[string]int
}

// starts is how many times the row's fact eventID began its apply.
func (r *replayRow) starts(eventID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started[eventID]
}

// t is the test of the row's run, its boot's before the run starts.
func (r *replayRow) t() *testing.T {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run != nil {
		return r.run
	}
	return r.b.t
}

// runs is the row's run, under the test t: the row's holds then end with it.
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

// replayRowTimes is how long each run of rows took, as a boot logs them.
func replayRowTimes(rows []*replayRow) string {
	var line []string
	for _, r := range rows {
		line = append(line, fmt.Sprintf("%s %s", r.spec.name, r.took.Round(time.Millisecond)))
	}
	return strings.Join(line, "; ")
}

// replayPublished is one envelope a row published: its event id and its stream sequence.
type replayPublished struct {
	eventID string
	seq     uint64
}

// row seeds a row of spec before the boot, registers its hooks and answers it.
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

// replaySHA is a commit of the rig's own, named by key and what it is.
func replaySHA(key, what string) string {
	sum := sha1.Sum([]byte(key + "/" + what))
	return hex.EncodeToString(sum[:])
}

// boot starts the daemon with the overrides tune changes, its controller tick and entry sweep held
// off so no fact of the daemon's own comes between the ones a row publishes, and waits for the boot
// fact this boot applies and then, for each row, for GitHub's answer to a list of the open pull
// requests of the row's repository or to a read by number of one of the row's pull requests, by
// any reader (startRead). The start read (readIssuesAtStart) runs on a goroutine of its own beside
// the boot fact and logs no line when it ends: one still running when a run shows its row's pull
// request on GitHub would find it on the task's branch and record it, a recorder the run neither
// starts nor holds. The start read makes such a read of each row it reads, and records no pull
// request that GitHub shows only after answering it. The wait is no proof that the start read
// read a row: for a row whose links the rig's Dispatch shows at the boot (showLinks), the boot's
// read of links makes such a read too.
func (b *replayBoot) boot(tune func(*overrides)) {
	b.t.Helper()
	before := b.bootMarks()
	b.gh.booting()
	started := b.start(tune)
	testwait.WithinPolling(b.t, bootedReplayWait, 10*time.Millisecond, "the boot fact of this boot", func() bool { return b.bootMarks() > before })
	b.mu.Lock()
	rows := slices.Clone(b.rows)
	b.mu.Unlock()
	testwait.Until(b.t, "GitHub's answer to a list or a read by number of every row's pull requests (startRead)", func() ([]string, bool) {
		var unread []string
		for _, r := range rows {
			if !r.startRead() {
				unread = append(unread, r.key)
			}
		}
		return unread, len(unread) == 0
	})
	took := time.Since(started)
	if b.bootTook == 0 {
		b.bootTook = took
	} else {
		b.secondBoot = took
	}
	b.t.Logf("booted the daemon of %d rows in %s", len(b.rows), took.Round(time.Millisecond))
}

// bootUnwaited starts the daemon as boot does and waits only until it serves HTTP: a test that
// holds the boot's own reads or fact waits for what it holds.
func (b *replayBoot) bootUnwaited(tune func(*overrides)) {
	b.t.Helper()
	started := b.start(tune)
	b.bootTook = time.Since(started)
}

// start starts the daemon, and answers when it began.
func (b *replayBoot) start(tune func(*overrides)) time.Time {
	b.t.Helper()
	started := time.Now()
	if b.d != nil {
		// A daemon booted again on the same configuration takes a held port of its own.
		rebindHeldPorts(b.t, &b.cfg)
	}
	b.rt, b.built = fake.NewRuntime(), &built{}
	b.rt.InPod = true
	o := fakeRuntime(b.rt, b.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = b.gh.url
	o.controllerTicks = make(chan time.Time)
	o.entrySweep = time.Hour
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

// bootMarks is the count of boot facts the daemon has applied (DaemonBooted's marks).
func (b *replayBoot) bootMarks() int {
	b.t.Helper()
	var count int
	if err := b.pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`).Scan(&count); err != nil {
		b.t.Fatalf("count the boot facts: %v", err)
	}
	return count
}

// stop stops the daemon that runs.
func (b *replayBoot) stop() {
	b.t.Helper()
	b.d.stop()
}

// applyFact applies fact with the daemon's own handlers over its pool (overrides.supervising), as
// its consumers, its API and its own passes apply each fact.
func (b *replayBoot) applyFact(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
	b.mu.Lock()
	apply := b.apply
	b.mu.Unlock()
	return apply(ctx, source, eventID, fact)
}

// showLinks makes the board show the row's issue linking its pull request on the issue read the
// boot's read of links makes (readLinksAtBoot).
func (b *replayBoot) showLinks(r *replayRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.shownLinks[r.key] = []string{"https://github.com/" + r.repo + "/pull/" + strconv.Itoa(r.number)}
}

// holdReads holds each outbox row of kind of the row's issue unrun, "" for none (overrides.holdOutbox).
func (r *replayRow) holdReads(kind string) {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	r.b.heldReads[r.key] = kind
}

// tailLines is the last n lines of text.
func tailLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// awaitMark waits, failing t, for the processed_events mark of source's eventID, a LIKE pattern.
func (b *replayBoot) awaitMark(t *testing.T, source, eventID string) {
	t.Helper()
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, fmt.Sprintf("the mark of %s %s", source, eventID), func() bool {
		return b.marked(t, source, eventID)
	})
}

// marked says whether processed_events holds the mark of source's eventID, a LIKE pattern.
func (b *replayBoot) marked(t *testing.T, source, eventID string) bool {
	t.Helper()
	var marked bool
	if err := b.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id like $2)`,
		source, eventID).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s %s: %v", source, eventID, err)
	}
	return marked
}

// streamPoint is the notification stream's creation time and last sequence now.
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

// publish puts one Envoy envelope of eventID from source on subject, and answers its stream
// sequence.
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

// ---- a row's facts ------------------------------------------------------------------------------

// eventID is the event id of the row's envelope of kind.
func (r *replayRow) eventID(kind string) string { return r.key + "/" + kind }

// subjectOf is the subject GitHub's event of the row's pull request is relayed on, with suffix.
func (r *replayRow) subjectOf(number int, suffix string) string {
	return fmt.Sprintf("notifications.github.%s.pr.%d%s", strings.ReplaceAll(r.spelled, "/", "."), number, suffix)
}

// pullPayload is GitHub's pull_request event action of pull request number on the row's branch at
// head, with no updated_at, so only stream order places it, and fields beside.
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

// replayReviewID is the id of the person's review of a row's pull request.
const replayReviewID = 901

// publishKind publishes the fact of kind of the row's pull request, as Envoy relays it, under event
// id eventID ("" for the kind's own), changes GitHub's pull request as that event says, and answers
// the event id. truncated marks a review's body truncated, so its body is read from GitHub.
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

// reviewHead is the head the row's review reads: the moved head once a synchronize was published,
// the opened head before.
func (r *replayRow) reviewHead() string {
	if r.pull.publishedState().head == r.moved {
		return r.moved
	}
	return r.head
}

// replayReviewApp is the review App's bot login as a booted daemon's App tokens name it
// (workflowTokenRecorder.AppLogin): the one author whose truncated body the daemon reads from
// GitHub (reviewBody).
const replayReviewApp = "legion-review[bot]"

// reviewPayload is an approval of the row's pull request at head, as Envoy relays GitHub's review
// event: a person's, by a-writer, or, truncated, the review App's whose body the listener capped,
// which the daemon reads back from GitHub when the review applies.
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

// checksPayload is the checks settlement of the row's pull request at head, its check run
// pr-checks-result failing and review passing.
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

// awaitPublished waits for the mark of each event id the row published.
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

// ---- the hooks of a row ---------------------------------------------------------------------------

// replayHold holds the first fact of the row that reaches its seam and matches, until released;
// one that fails then fails that apply once released, before its transaction, so the consumer
// naks the message and delivers it again after its delay.
type replayHold struct {
	at      string
	match   func(source, eventID string, fact intake.Fact) bool
	fails   bool
	reached chan struct{}
	release chan struct{}
	taken   bool
	let     sync.Once
}

// hold arms a hold at seam at ("before", the start of ApplyFact; "keys", right after the fact took
// its pull requests' keys; "kept-read", after a kept kind read whether its pull request is
// recorded and found it not) of the first fact of the row that match takes. The run's end lets it
// go.
func (r *replayRow) hold(at string, match func(source, eventID string, fact intake.Fact) bool) *replayHold {
	h := &replayHold{at: at, match: match, reached: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	r.holds = append(r.holds, h)
	r.mu.Unlock()
	r.t().Cleanup(h.free)
	return h
}

// holdThenFail is a hold at the start of ApplyFact whose fact, once released, fails that apply.
func (r *replayRow) holdThenFail(match func(source, eventID string, fact intake.Fact) bool) *replayHold {
	h := r.hold("before", match)
	r.mu.Lock()
	h.fails = true
	r.mu.Unlock()
	return h
}

// free lets the held fact go on.
func (h *replayHold) free() { h.let.Do(func() { close(h.release) }) }

// awaitReached waits until a fact reaches the hold.
func (h *replayHold) awaitReached(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(bootedReplayWait):
		t.Fatalf("%s never reached its hold", what)
	}
}

// wait holds the fact at seam at, where an armed hold matches it, and answers that hold.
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

// appliedFact names each fact the row's transactions apply, in order, and moves the stand-in's
// pull request as the fact says, so a later read of GitHub answers what the facts applied before
// it describe.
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

// whenApplied has on told the name of each fact the row's transactions apply, inside that fact's
// transaction, so a test can act while the transaction is open.
func (r *replayRow) whenApplied(on func(name string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onApplied = on
}

// applies is the name of each fact the row's transactions applied, in order (replayApplyName).
func (r *replayRow) applies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.applied)
}

// keptOnRead says whether the row's fact eventID read its pull request unrecorded.
func (r *replayRow) keptOnRead(eventID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keptRead[eventID]
}

// Matchers of a row's hooks.
func replayIsEvent(id string) func(string, string, intake.Fact) bool {
	return func(_, eventID string, _ intake.Fact) bool { return eventID == id }
}

// replayIsRecorder matches the fact of each recorder a run holds: a link's read, a branch read,
// the opened of a read of GitHub (replayIsOpenedRead) and the boot's fact (replayIsBoot). An
// opened the handoff route applies carries that read's mark beside its event id
// (intake.PullRequestOpened.ForCompletion), which is what the stand-in matches it by, since it
// names no event id (applied). The opened a stream message delivers records the pull request as
// well and matches none of them.
func replayIsRecorder(source, eventID string, fact intake.Fact) bool {
	switch f := fact.(type) {
	case intake.PullRequestLinkReadDone, intake.PullRequestBranchReadDone:
		return true
	case intake.PullRequestOpened:
		return f.ForCompletion || replayIsOpenedRead(source, eventID, fact)
	}
	return replayIsBoot(source, eventID, fact)
}

// replayIsOpenedRead matches the opened a read of GitHub applies for a pull request it found open,
// each under an "opened-read:" event id: the daemon's read of a task's branch (issuePullRequest),
// the start read's among them (readIssuesAtStart), and the handoff route's read of an
// implementer's completion (intake.OpenedRead).
func replayIsOpenedRead(_, eventID string, fact intake.Fact) bool {
	_, opened := fact.(intake.PullRequestOpened)
	return opened && strings.HasPrefix(eventID, "opened-read:")
}

// replayIsBoot matches the boot's fact, which records each pull request its read of links read
// (DaemonBooted.Links).
func replayIsBoot(_, _ string, fact intake.Fact) bool {
	_, booted := fact.(intake.DaemonBooted)
	return booted
}

// ---- what a row reads back -----------------------------------------------------------------------

// replayRecord is the final record of a row as c-unrecorded-replay compares it: the pull request's
// row (its head, base, state, BaseMoved, merge state, checks and review fields, each head named by
// what it is: head, moved, live), the merge-queue reads and merge-forward asks written for its
// issue, the round's decision, and the facts still kept.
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
	MergeForwards   int
	Kept            []string
	// row is the pull request's whole row as JSON, which a failure prints and no comparison reads.
	row string
}

// named is sha as the record names it: by what it is of the row, or as it stands.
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

// record reads the row's final record.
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
	rec.MergeForwards = outboxWrites(t, r.b.pool, r.key, record.OutboxKindMergeForward)
	rec.Kept = r.kept()
	if pr != nil {
		whole, _ := json.Marshal(pr)
		rec.row = string(whole)
	}
	return rec
}

// kept is the kind of each fact kept for the row's pull request, in stream order.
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

// recorded says whether the record holds the row's pull request.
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

// awaitRecorded waits until the record holds the row's pull request.
func (r *replayRow) awaitRecorded(what string) {
	t := r.t()
	t.Helper()
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, what, r.recorded)
}

// replayReadKinds are the outbox rows that read GitHub for a fact (a link's read, a branch read, a
// merge-queue read and the reads of a merge), which a row's record is read after.
var replayReadKinds = []string{string(record.OutboxKindPullRequestLinkRead), string(record.OutboxKindPullRequestBranchRead),
	string(record.OutboxKindMergeQueueRead), string(record.OutboxKindConflictConfirm), string(record.OutboxKindMergeRead),
	string(record.OutboxKindCloseRead), string(record.OutboxKindForwardMergeRead)}

// settle waits until the daemon has applied every read the row's facts asked for: each envelope
// it published is marked, no read of GitHub is queued for its issue, and GitHub's stand-in has been
// asked nothing of its pull request for replayQuiet.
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

// replayQuiet is how long GitHub's stand-in hears nothing of a row's pull request before settle
// reads its record: the reads a recording asks for in memory (the merge-state reads) leave no row
// to wait on.
const replayQuiet = 400 * time.Millisecond

// ---- GitHub ---------------------------------------------------------------------------------------

// replayGitHub is GitHub's REST API for every row's repository: each pull request as the messages
// published before a recorder's read describe it when that read asks (published), and as the
// facts the daemon applied describe it for every later read (told), so no read restores a fact
// the daemon dropped; a review's body and its author's permission as the review says.
type replayGitHub struct {
	t      *testing.T
	url    string
	mu     sync.Mutex
	pulls  map[int]*replayPull
	byRepo map[string]map[int]*replayPull
	missed []string
}

// replayPull is one pull request of the stand-in.
type replayPull struct {
	gh      *replayGitHub
	number  int
	repo    string
	spelled string
	branch  string
	// listed is whether GitHub shows the pull request yet: the rig opens it on GitHub (open)
	// before the recorder that is to find it reads, so no read before, the start's among them,
	// records it.
	listed bool
	// published is the pull request as the messages published so far describe it; told is it as
	// the facts the daemon applied describe it, which the recorder's read sets from published.
	published, told replayPullState
	// permissionStatus is the status each read of a review author's permission on the pull
	// request's repository is answered with, 0 for the permission. bodyReads and permissionReads
	// count the reads: the daemon reads no review's body, so bodyReads stays 0 for a check that it
	// does not.
	permissionStatus           int
	bodyReads, permissionReads int
	asked                      time.Time
	// armed is whether the next read of the pull request by its number is a recorder's (the read
	// of a link), answered from published.
	armed bool
	// readRelease holds responses to GET /pulls/{number} while set.
	readRelease <-chan struct{}
	// readSinceBoot is whether, since boot last called booting (bootUnwaited does not), any reader
	// asked GitHub for the open pull requests of the pull request's repository, on any branch, or
	// for the pull request by its number, whatever GitHub answered (startRead).
	readSinceBoot bool
}

// replayPullState is a pull request's state, head and merge commit, and the reviews it shows.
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

// add is pull request number of repo (spelled as GitHub serves it) on branch at head, not yet
// shown.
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

// open shows the pull request on GitHub, open as published describes it.
func (p *replayPull) open() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.listed = true
}

// booting forgets every read of a pull request made before the boot that follows (readSinceBoot).
func (g *replayGitHub) booting() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.pulls {
		p.readSinceBoot = false
	}
}

// startRead says whether, since boot last called booting, GitHub has answered any reader's list of
// the open pull requests of the row's repository or read by number of the row's pull request, or
// of its other pull request where it has one: a read the start read makes of each row it reads,
// and the boot's read of links of a row whose links the rig's Dispatch shows.
func (r *replayRow) startRead() bool {
	r.b.gh.mu.Lock()
	defer r.b.gh.mu.Unlock()
	return r.pull.readSinceBoot || r.otherPull != nil && r.otherPull.readSinceBoot
}

// arm makes the next read of the pull request by its number a recorder's.
func (p *replayPull) arm() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.armed = true
}

// holdPullReads holds further reads of this pull request by number, but not its reviews or
// any other pull request. The caller releases the reads after checking the recorded facts.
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

// failPermission sets the status each read of a review author's permission on the pull request's
// repository is answered with: a 500 for a read that fails, a 410 for one GitHub answers gone
// (resolveKeptReview's intake.ReviewGone), 0 for the permission.
func (p *replayPull) failPermission(status int) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.permissionStatus = status
}

// reads is the count of reads of a review's body and of its author's permission.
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

// showHead makes GitHub show the pull request at head again for the next read of a recorder, as
// the messages a stream made again holds describe it (published), and as the facts applied so far
// do (told).
func (p *replayPull) showHead(head string) {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.published.head, p.told.head = head, head
}

// touch moves the pull request's updated_at on GitHub, as any edit of it does: a read of it then
// answers a new fact rather than one the daemon already applied.
func (p *replayPull) touch() {
	p.gh.mu.Lock()
	defer p.gh.mu.Unlock()
	p.published.updated = p.published.updated.Add(time.Minute)
	p.told.updated = p.published.updated
}

// moveTold moves the pull request on GitHub to head with no event, as a push GitHub sends no
// webhook of: a later read sees it.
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

// published changes the row's pull request on GitHub as the event of kind the row published says.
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

// applied moves the told pull request as fact, which the daemon just applied, says.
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

// unanswered is each request the stand-in answered 404 for want of an answer.
func (g *replayGitHub) unanswered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.missed)
}

// pullJSON is the pull request in state as GitHub's REST API answers it.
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

// liveBaseSHAOf is the commit main of repo stands at.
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
		// GitHub answers a repository under the name it holds it under now, its own spelling, the
		// name a renamed repository moved to whichever name the request named.
		spelled := repo
		for _, p := range pulls {
			spelled = p.spelled
			break
		}
		owner, name, _ := strings.Cut(spelled, "/")
		write(map[string]any{"full_name": spelled, "name": name, "default_branch": "main", "owner": map[string]string{"login": owner}})
	case len(tail) == 2 && tail[0] == "branches":
		write(map[string]any{"name": tail[1], "protected": false, "commit": map[string]string{"sha": liveBaseSHAOf(repo)}})
	case len(tail) == 3 && tail[0] == "rules" && tail[1] == "branches":
		write([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]string{"context": "pr-checks-result"}}}}})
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
		if p != nil && len(tail) == 2 {
			p.readSinceBoot = true
		}
		// A review exists on GitHub before the rig shows its pull request to a recorder's read, so
		// a read of its body is answered either way (a read made while the review is kept is one
		// the condition test counts).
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

// list answers the list of a repository's open pull requests on a branch (head=<owner>:<branch>),
// a recorder's read: each the rig shows open as published describes it, which the read then tells.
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
		p.readSinceBoot = true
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

// graphQL answers the batch read of pull requests by number (chunkQuery) with each told pull
// request, and null for each other; any other query is answered with no pull request.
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

// miss answers a request the stand-in has no answer for 404, and keeps it for a failed test's log.
func (g *replayGitHub) miss(w http.ResponseWriter, req *http.Request) {
	g.missed = append(g.missed, req.Method+" "+req.URL.String())
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

// ---- the recorders ----------------------------------------------------------------------------------

// replayRecorders are the paths of the matrix that record a pull request.
var replayBootRecorders = []string{"opened", "handoff", "branch read", "link read"}

// awaitMark waits, failing the row's run, for the mark of source's eventID, a LIKE pattern.
func (r *replayRow) awaitMark(source, eventID string) {
	t := r.t()
	t.Helper()
	r.b.awaitMark(t, source, eventID)
}

// linkTo has a person link the row's issue to its pull request in Dispatch (linked) or take the
// link away, as Dispatch publishes the event once it stores it at sequence seq of the issue: an
// added link queues the read of the link (workflow's linkAdded), a removed one deletes the pull
// request's row (linkRemoved). It answers the event id.
func (r *replayRow) linkTo(seq int64, linked bool) string {
	r.t().Helper()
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
	r.b.publish("notifications.dispatch.issue."+r.key+".issue.updated", "dispatch", eventID, string(stored))
	return eventID
}

// index is the row's place among its boot's rows, from 1.
func (r *replayRow) index() int {
	n, _ := strconv.Atoi(strings.TrimPrefix(r.key, r.b.cfg.Project+"-"))
	return n
}

// status is the Dispatch status of the row's issue as seeded.
func (r *replayRow) status() string {
	switch r.spec.at {
	case phase.Reviewing:
		return "needs_review"
	case phase.Merging:
		return "merging"
	}
	return "in_progress"
}

// seedOther records the row's other pull request, open on its branch as the issue's own, whose close
// queues the read of the issue's branches (record.PullRequestBranchRead), the branch-read recorder.
func (r *replayRow) seedOther() {
	r.t().Helper()
	r.other = int(replayNumbers.Add(1))
	r.otherPull = r.b.gh.add(r.repo, r.spelled, r.other, r.branch, r.head)
	r.otherPull.open()
	if err := store.Transact(context.Background(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: r.key, Repo: r.repo, Number: r.other,
			Branch: r.branch, Base: "main", HeadSHA: r.head, HeadUpdatedAt: time.Now().Add(-time.Hour), Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}, record.PullRequestWritePut)

	}); err != nil {
		r.t().Fatalf("record %s's pull request #%d: %v", r.key, r.other, err)
	}
}

// ---- the handoff route's implementer ----------------------------------------------------------------

// replayAgent is the process of a row's implementer on the daemon's worker stream: it says hello
// with its launch's boot token, answers the protocol negotiation and every question about a turn,
// and takes each task it is given into a turn it holds open, as an agent holds the turn it
// completes in.
type replayAgent struct {
	*streamAgent
	session string
	secret  string
}

// streamAgent is one launch of a claim's process on the daemon's worker stream: the shim and the
// Oh My Pi behind it, as far as the replay rig needs them. It says hello with the launch's boot
// token, answers the protocol negotiation and every question about whether a turn is running,
// records each task it is given (every prompt but the daemon's own delivery of a relaunch's
// record), and takes each prompt's turn to its end at once. It serves on a goroutine of its own,
// because the daemon prompts it whenever a task reaches its claim.
type streamAgent struct {
	conn  net.Conn
	lines *bufio.Reader
	// mu orders the serving goroutine's writes and its record of prompts against the test's reads.
	mu     sync.Mutex
	writer *shimwire.Writer
	tasks  []string
}

// dialStreamAgent connects a process to the worker stream at address and returns once the daemon
// has acknowledged its hello with bootToken.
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

// serve answers the frames the daemon sends until the connection closes: a shutdown is the
// process's stop, after which it says nothing more.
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
			// The daemon's own delivery of a relaunch's record (supervise.Delivery.Relaunch) is
			// no task: it tells the relaunched process what its relaunch ended.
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

// send writes one frame. A write that fails is left to the assertions that follow it, since this
// runs on the serving goroutine and the test may already be over.
func (a *streamAgent) send(frame shimwire.Frame) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.writer.WriteFrame(frame)
}

// told is every task this process was given, oldest first: every prompt but the daemon's own
// delivery of a relaunch's record.
func (a *streamAgent) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.tasks)
}

// connectImplementer brings the row's implementer up in the launch the boot made of its claim,
// registered and ready, and waits until it holds its implementing task.
func (r *replayRow) connectImplementer() {
	t := r.t()
	t.Helper()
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
		// One booted daemon serves every row and refuses a session another of its claims recorded
		// (claim.SessionHeldRefusal), so each row's implementer takes a session named for its issue.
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

// complete is the row's implementer completing implementing at commit through the daemon's own
// route, with a grant minted for its session, in one call carrying its implement report, which the
// daemon writes to Dispatch, and answers the daemon's status and body: a grant refused is answered
// as the grant's own. It fails no test, so a goroutine of its own may call it (completeAsync).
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

// completeAsync is complete on a goroutine of its own, its status on the first channel it returns
// and its body on the second.
func (r *replayRow) completeAsync(commit string) (<-chan int, <-chan string) {
	statuses, bodies := make(chan int, 1), make(chan string, 1)
	go func() {
		status, body := r.complete(commit)
		statuses <- status
		bodies <- body
	}()
	return statuses, bodies
}
