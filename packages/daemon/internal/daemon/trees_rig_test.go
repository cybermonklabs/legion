package daemon

// The whole-daemon rig of the concurrent-trees tests (treesRig): one daemon booted through
// startDaemon on a database of its own, with the workflow, the notification stream and a Dispatch
// board (liveDispatch) that stores each event a test publishes so the daemon reads it back, over
// roots of separate trees, each with an open pull request on its branch. The rig publishes
// Dispatch's events, GitHub's settlements and pushes, and the listener's wakes on the stream the
// daemon's three consumers read, and it applies facts on a pool of its own, which meets the
// daemon's facts only at the database's barrier (applyOutside).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// treesWait bounds the waits of the rig's tests that keep a span of their own (a rendezvous, a quiet
// window, one publish); the rig's waits for what the daemon does are bounded by the test binary's
// deadline (testwait).
const treesWait = 30 * time.Second

// treesRoot is one root of the rig: its key, which is its tree, and its pull request's number and
// head, open on legion/<key>.
type treesRoot struct {
	key    string
	number int
	head   string
}

// treesRig is the rig's daemon and what a test reads of it.
type treesRig struct {
	t     *testing.T
	cfg   config.Config
	pool  *store.Pool
	board *liveDispatch
	js    jetstream.JetStream
	logs  *syncBuffer
	roots []treesRoot
	d     *daemon
	// seq is each root's Dispatch event sequence, which each event the rig publishes moves on, and
	// stored each Dispatch event's body as the board stores it, by its event id.
	mu     sync.Mutex
	seq    map[string]int64
	stored map[string]string
}

// storedEvent is the body the board stores for the Dispatch event eventID the rig published.
func (r *treesRig) storedEvent(eventID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stored[eventID]
}

// newTreesRig records n roots of the rig's project, each a tree of its own in phase at, with an
// open pull request on its branch, and shows each on the board. The runner writes each fallback
// to the process's default logger (treelock.NoteFallback), which production makes the daemon's
// own (cmd/legion's start); the rig does the same for the test, so a test of the rig, which is not
// parallel, reads its fallbacks in the daemon's log.
func newTreesRig(t *testing.T, n int, at phase.Phase) *treesRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	natsURL := workflowNATS(t)
	var board *liveDispatch
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		board = newLiveDispatch(t, project)
		board.lists = true
		return board.url
	})
	cfg.PostgresDSN = heldTransactionsLast(t, pool.Config().ConnString())
	cfg.AdmissionCap = 16
	r := &treesRig{t: t, cfg: cfg, pool: pool, board: board, js: workflowJetStream(t, natsURL), logs: &syncBuffer{}, seq: map[string]int64{},
		stored: map[string]string{}}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(r.logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for i := range n {
		key := cfg.Project + "-" + strconv.Itoa(i+1)
		r.roots = append(r.roots, treesRoot{key: key, number: 700 + i + 1, head: idleRigHead(key)})
	}
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	// The fixture's writes are the rig daemon's project's, as that daemon's pool names it, so the
	// cross-project fence refuses none of them (LGT04) and no fixture write counts as a fallback.
	st.Pool().UseProject(cfg.Project)
	seedTreesCoreProjects(t, pool, cfg.Project)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	for i, root := range r.roots {
		r.seq[root.key] = 1
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: root.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
				Project: cfg.Project, Tree: root.key, Title: root.key, Phase: at, Generation: 1, Status: workflowStatus(at),
				HandedOver: true, Rank: fmt.Sprintf("M%04d", i+1), LastDispatchSeq: 1})
		}); err != nil {
			t.Fatalf("record %s: %v", root.key, err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, 'main', $5, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
			root.key, liveRepo, root.number, claim.IssueBranch(root.key), root.head); err != nil {
			t.Fatalf("record the pull request of %s: %v", root.key, err)
		}
		if _, err := st.OpenTreeLifecycle(ctx, project, root.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", root.key, err)
		}
		board.show(root.key, workflowStatus(at))
		board.sequence(root.key, fmt.Sprintf("M%04d", i+1), 1)
	}
	return r
}

// heldTransactionsLast is dsn with no bound on a session idle in a transaction. The daemon's pool
// ends such a session after 30 s (pg.Open's idleBound, unless the DSN names the setting), and a
// hold of the rig keeps one of the daemon's transactions idle at the test's pace: on a loaded
// machine the bound, not the test, would end the hold, and what the hold keeps waiting would stop
// waiting before the test reads it.
func heldTransactionsLast(t *testing.T, dsn string) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " idle_in_transaction_session_timeout=0"
	}
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("read the rig's database address: %v", err)
	}
	query := address.Query()
	query.Set("idle_in_transaction_session_timeout", "0")
	address.RawQuery = query.Encode()
	return address.String()
}

// workflowStatus is the Dispatch status the board shows a root at in phase.
func workflowStatus(at phase.Phase) string {
	if at == phase.Done {
		return "done"
	}
	return "in_progress"
}

// boot starts the rig's daemon with the overrides tune changes, its controller tick and entry
// sweep held off so no fact of the daemon's own comes between the ones a test drives.
func (r *treesRig) boot(tune func(*overrides)) {
	r.t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerTicks = make(chan time.Time)
	o.entrySweep = time.Hour
	if tune != nil {
		tune(&o)
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.awaitApplied("daemon", "boot:%")
	// The boot marks its census before this repair. If the repair starts after a
	// test holds the database barrier, it can queue the test's own shared fact in
	// the daemon's gate before the shared transaction reaches PostgreSQL.
	r.awaitApplied("daemon", "owners-acceptance-repair:"+r.cfg.Project)
}

// publish puts one Envoy envelope on the stream the daemon consumes, under a Nats-Msg-Id of its
// own (msgID, the event id where empty), and answers the event id.
func (r *treesRig) publish(subject, source, eventID, msgID, payload string) string {
	r.t.Helper()
	data, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "trees rig event", "payload": payload, "trace_id": eventID,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if msgID == "" {
		msgID = eventID
	}
	ctx, cancel := context.WithTimeout(context.Background(), treesWait)
	defer cancel()
	if _, err := r.js.Publish(ctx, subject, data, jetstream.WithMsgID(msgID)); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return eventID
}

// publishIssue publishes Dispatch's issue.updated of root at status, moving its sequence on, once
// the board stores it, and answers its event id.
func (r *treesRig) publishIssue(root treesRoot, status string) string {
	r.t.Helper()
	r.mu.Lock()
	r.seq[root.key]++
	seq := r.seq[root.key]
	r.mu.Unlock()
	number, _ := strconv.Atoi(strings.TrimPrefix(root.key, r.cfg.Project+"-"))
	rank := fmt.Sprintf("M%04d", number)
	r.board.place(root.key, status, "", true)
	r.board.sequence(root.key, rank, seq)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	stored, eventID := r.board.storeNext(map[string]any{
		"issue_key": root.key, "artifact_id": nil, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]any{"kind": "user", "id": "operator"}, "notify": true, "created_at": now,
		"payload": map[string]any{
			"key": root.key, "rank": rank, "claim": nil, "labels": liveDispatchLabels(true), "number": number, "parent": nil,
			"status": status, "changed": []string{"updated_at"}, "project": r.cfg.Project, "last_seq": seq, "priority": 2,
			"resolved_priority": 2, "priority_from": root.key, "ancestors": []string{}, "closed_at": nil, "blocked_by": []string{},
			"created_at": now, "updated_at": now, "resolved_repo": liveRepo, "title": root.key,
		},
	})
	r.mu.Lock()
	r.stored[eventID] = string(stored)
	r.mu.Unlock()
	return r.publish("notifications.dispatch.issue."+root.key+".issue.updated", "dispatch", eventID, "", string(stored))
}

// publishChecks publishes the CI settlement of root's pull request at its head, the n-th, and
// answers its event id.
func (r *treesRig) publishChecks(root treesRoot, n int) string {
	r.t.Helper()
	return r.publishChecksAs(root, n, "")
}

// publishChecksAs is publishChecks under the Nats-Msg-Id msgID (the event id where empty), so the
// same settlement published again under another id reaches the consumer rather than JetStream's
// duplicate window.
func (r *treesRig) publishChecksAs(root treesRoot, n int, msgID string) string {
	r.t.Helper()
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(root.number), "sha": root.head,
		"check_runs": []map[string]any{{"name": "unit", "id": 73}}, "generation": n,
		"snapshot": fmt.Sprintf("%s-settled-%d", root.key, n), "settled_at": time.Now().UnixMilli(),
		"failed": group(), "passed": group("unit"), "running": group(), "queued": group(), "cancelled": group(), "skipped": group(),
		"failing_checks": []any{},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), root.number)
	return r.publish(subject, "github", fmt.Sprintf("checks-%s-%d", root.key, n), msgID, string(payload))
}

// publishPush publishes GitHub's push of after to branch in liveRepo, as Envoy relays it
// (intake/testdata/github/push.json), and answers its event id.
func (r *treesRig) publishPush(branch, before, after string) string {
	r.t.Helper()
	payload, err := json.Marshal(map[string]string{"after": after, "before": before, "commit_count": "1", "head_subject": "a push",
		"kind": "push", "pusher": "author", "ref": "refs/heads/" + branch, "repo": liveRepo, "sender": "author"})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.push.branch.%s", strings.ReplaceAll(liveRepo, "/", "."), branch)
	return r.publish(subject, "github", fmt.Sprintf("push-%s-%s", strings.ReplaceAll(branch, "/", "-"), after), "", string(payload))
}

// recordPullRequest records an open pull request of issue in liveRepo, number on branch onto base,
// at head, linked from issue where linked: the link the decoder's index loads at boot
// (loadLinksAtBoot), so a push to branch decodes to the push of a linked head.
func (r *treesRig) recordPullRequest(issue string, number int, branch, base, head string, linked bool) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, $2, $3, $4, $5, $6, now() - interval '1 hour', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		issue, liveRepo, number, branch, base, head); err != nil {
		r.t.Fatalf("record pull request #%d of %s: %v", number, issue, err)
	}
	if linked {
		if _, err := r.pool.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ($1, $2, $3)`, issue, liveRepo, number); err != nil {
			r.t.Fatalf("link pull request #%d from %s: %v", number, issue, err)
		}
	}
}

// pullRequestBaseMoved is the base commit pull request number of liveRepo records as moved to.
func (r *treesRig) pullRequestBaseMoved(number int) string {
	r.t.Helper()
	var moved string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(base_moved, '') from pull_requests where lower(repo) = lower($1) and number = $2`,
		liveRepo, number).Scan(&moved); err != nil {
		r.t.Fatalf("read the base move of #%d: %v", number, err)
	}
	return moved
}

// barrierHolder is the backend that holds the barrier granted in mode, 0 for none.
func (r *treesRig) barrierHolder(mode string) int32 {
	r.t.Helper()
	var pid int32
	err := r.pool.QueryRow(context.Background(), `select pid from pg_locks where granted and mode = $2 and `+thisDatabase+` and `+barrierWhere+` limit 1`,
		r.cfg.Project, mode).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		r.t.Fatalf("read the barrier's %s holder: %v", mode, err)
	}
	return pid
}

// awaitApplied waits for the processed_events mark of source's eventID, a LIKE pattern, which a
// fact's transaction makes visible only at its commit, bounded by the test binary's deadline
// (testwait.Eventually).
func (r *treesRig) awaitApplied(source, eventID string) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the mark of %s %s", source, eventID), func() bool {
		return r.applied(source, eventID)
	})
}

// applied says whether source's eventID, a LIKE pattern, is marked in processed_events.
func (r *treesRig) applied(source, eventID string) bool {
	r.t.Helper()
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id like $2)`,
		source, eventID).Scan(&marked); err != nil {
		r.t.Fatalf("read the mark of %s %s: %v", source, eventID, err)
	}
	return marked
}

// fallbacks is every fallback line the daemon wrote (treelock.NoteFallback), as fallbackName
// names it.
func (r *treesRig) fallbacks() []string {
	var lines []string
	for _, entry := range logEntries(r.logs, "tree lock: retrying transaction") {
		lines = append(lines, fallbackName(entry))
	}
	return lines
}

// factOperation is the fact type an applied fact's write name ends with ("apply fact
// <source>/<event id> (intake.<Type>)", intake.applyFact).
var factOperation = regexp.MustCompile(`^apply fact .* \((intake\.\w+)\)$`)

// fallbackName is a fallback line as "<what> (<reason>)": what is the fact's type for an applied
// fact, whose write name also carries its source and event id, and the write's name otherwise.
func fallbackName(entry map[string]any) string {
	what := fmt.Sprint(entry["operation"])
	if m := factOperation.FindStringSubmatch(what); m != nil {
		what = m[1]
	}
	return fmt.Sprintf("%s (%v)", what, entry["reason"])
}

// logEntries is every JSON line of logs whose message is msg.
func logEntries(logs *syncBuffer, msg string) []map[string]any {
	var entries []map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != msg {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// treeKeyOf is the advisory lock key of root's tree as pg_locks shows it: classid 1208003 and the
// objid of hashtext('tree/' || root).
const treeLockWhere = `locktype = 'advisory' and classid = 1208003 and objsubid = 2
	and objid::bigint = (hashtext('tree/' || $1)::bigint & 4294967295)`

// barrierWhere is the project barrier as pg_locks shows it.
const barrierWhere = `locktype = 'advisory' and classid = 1208004 and objsubid = 2
	and objid::bigint = (hashtext($1)::bigint & 4294967295)`

// applyFactWhere is the cross-project exclusive key legion.apply_fact as pg_locks shows it.
const applyFactWhere = `locktype = 'advisory' and objsubid = 1
	and objid::bigint = (hashtext('legion.apply_fact')::bigint & 4294967295)`

// thisDatabase is the lock's own database as pg_locks shows it: a wait of another test's database
// on the same server is no wait of this test's.
const thisDatabase = `database = (select oid from pg_database where datname = current_database())`

// barrierWaiting says whether a backend of pool's database waits on project's barrier in mode.
func barrierWaiting(t *testing.T, pool *store.Pool, project, mode string) bool {
	t.Helper()
	var waits bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where not granted and mode = $2
		and `+thisDatabase+` and `+barrierWhere+`)`, project, mode).Scan(&waits); err != nil {
		t.Fatalf("read the waits on %s's barrier: %v", project, err)
	}
	return waits
}

// treeKeyWaiting says whether a backend of pool's database waits on root's tree key.
func treeKeyWaiting(t *testing.T, pool *store.Pool, root string) bool {
	t.Helper()
	var waits bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where not granted
		and `+thisDatabase+` and `+treeLockWhere+`)`, root).Scan(&waits); err != nil {
		t.Fatalf("read the waits on %s's key: %v", root, err)
	}
	return waits
}

// treeHolder is the backend that holds root's tree key granted, 0 for none.
func (r *treesRig) treeHolder(root string) int32 {
	r.t.Helper()
	var pid int32
	err := r.pool.QueryRow(context.Background(), `select pid from pg_locks where `+thisDatabase+` and `+treeLockWhere+` and granted limit 1`, root).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		r.t.Fatalf("read the holder of %s's key: %v", root, err)
	}
	return pid
}

// lockModes is each mode pid holds or waits for on the barrier, "<mode> granted|waiting", and
// whether it holds or waits on legion.apply_fact.
func (r *treesRig) lockModes(pid int32) (barrier []string, applyFact bool) {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select mode, granted from pg_locks where pid = $2 and `+barrierWhere, r.cfg.Project, pid)
	if err != nil {
		r.t.Fatalf("read the barrier locks of %d: %v", pid, err)
	}
	for rows.Next() {
		var mode string
		var granted bool
		if err := rows.Scan(&mode, &granted); err != nil {
			r.t.Fatal(err)
		}
		state := "waiting"
		if granted {
			state = "granted"
		}
		barrier = append(barrier, mode+" "+state)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where pid = $1 and `+applyFactWhere+`)`, pid).Scan(&applyFact); err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(barrier)
	return barrier, applyFact
}

// barrierWaiters is every backend waiting on the barrier, with the mode it asks for.
func (r *treesRig) barrierWaiters() map[int32]string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select pid, mode from pg_locks where not granted and `+thisDatabase+` and `+barrierWhere, r.cfg.Project)
	if err != nil {
		r.t.Fatalf("read the barrier's waiters: %v", err)
	}
	waiters := map[int32]string{}
	for rows.Next() {
		var pid int32
		var mode string
		if err := rows.Scan(&pid, &mode); err != nil {
			r.t.Fatal(err)
		}
		waiters[pid] = mode
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return waiters
}

// treeKeysOf is each tree key pid holds granted, by root of the rig.
func (r *treesRig) treeKeysOf(pid int32) []string {
	r.t.Helper()
	var held []string
	for _, root := range r.roots {
		var holds bool
		if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where pid = $2 and granted and `+treeLockWhere+`)`,
			root.key, pid).Scan(&holds); err != nil {
			r.t.Fatal(err)
		}
		if holds {
			held = append(held, root.key)
		}
	}
	return held
}

// outsidePool is a pool of the rig's database apart from the daemon's, for the rig's project:
// facts the test applies on it meet the daemon's at the database's barrier alone, not at the
// daemon's fact gate.
func (r *treesRig) outsidePool() *store.Pool {
	r.t.Helper()
	st, err := testpg.OpenStore(context.Background(), r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatalf("open a second store: %v", err)
	}
	r.t.Cleanup(st.Close)
	st.Pool().UseProject(r.cfg.Project)
	return st.Pool()
}

// applyOutside applies fact through intake.ApplyFact on pool with handlers, marked as source's
// eventID, in ctx.
func applyOutside(ctx context.Context, pool *store.Pool, source, eventID string, fact intake.Fact, handlers ...intake.Handler) error {
	_, err := intake.ApplyFact(pg.InClass(ctx, pg.ClassFacts), pool, source, eventID, fact, handlers...)
	return err
}

// holdKey marks a context whose transaction's take a test's hook holds (treesTakeHold).
type holdKey struct{}

// treesHold is one hold of a transaction where it stands, once: the first caller of hold waits
// until let, and every later one passes. reached is closed once it is held.
type treesHold struct {
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	letOnce sync.Once
	mu      sync.Mutex
	took    time.Time
}

func newTreesHold() *treesHold {
	return &treesHold{reached: make(chan struct{}), release: make(chan struct{})}
}

// hold holds its first caller until let, and reports whether it held this one.
func (h *treesHold) hold() bool {
	held := false
	h.once.Do(func() {
		held = true
		h.mu.Lock()
		h.took = time.Now()
		h.mu.Unlock()
		close(h.reached)
	})
	if held {
		<-h.release
	}
	return held
}

// tookAt is when the held transaction reached the hold.
func (h *treesHold) tookAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.took
}

// await waits for the hold to be reached, bounded by the test binary's deadline (testwait.Receive):
// on a loaded machine a fact that is merely slow to be delivered is no failure.
func (h *treesHold) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what+" reaching its hold", h.reached)
}

// isHeld says whether the hold was reached.
func (h *treesHold) isHeld() bool {
	select {
	case <-h.reached:
		return true
	default:
		return false
	}
}

// let releases the hold; a second let does nothing.
func (h *treesHold) let() { h.letOnce.Do(func() { close(h.release) }) }

// treesTakeHold holds the first take whose context, scope and roots match, once it took them
// (treelock.Hooks.AfterTake).
type treesTakeHold struct {
	*treesHold
	match func(ctx context.Context, scope treelock.Scope, roots []string) bool
}

func newTreesTakeHold(match func(ctx context.Context, scope treelock.Scope, roots []string) bool) treesTakeHold {
	return treesTakeHold{treesHold: newTreesHold(), match: match}
}

// marked matches a take on a context the test marked with holdKey and name.
func marked(name string) func(context.Context, treelock.Scope, []string) bool {
	return func(ctx context.Context, _ treelock.Scope, _ []string) bool {
		got, _ := ctx.Value(holdKey{}).(string)
		return got == name
	}
}

// markHold is ctx marked for the take hold of name.
func markHold(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, holdKey{}, name)
}

// useTakeHolds sets the process's one AfterTake hook to run each hold, until the test ends; fail,
// where set, answers the error a take fails with. The hook is the process's, so a test that calls
// it is not parallel.
func useTakeHolds(t *testing.T, fail func(ctx context.Context, scope treelock.Scope, roots []string) error, holds ...treesTakeHold) {
	t.Helper()
	restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(ctx context.Context, scope treelock.Scope, roots []string) error {
		for _, h := range holds {
			if h.match(ctx, scope, roots) && h.hold() {
				break
			}
		}
		if fail != nil {
			return fail(ctx, scope, roots)
		}
		return nil
	}})
	t.Cleanup(func() {
		for _, h := range holds {
			h.let()
		}
		restore()
	})
}

// treesFactHold holds the first fact a consumer delivers that match accepts, inside its transaction
// after the workflow's handlers applied it, holding its barrier and keys (overrides.afterFactHandlers).
type treesFactHold struct {
	*treesHold
	match func(intake.Fact) bool
}

func newTreesFactHold(match func(intake.Fact) bool) treesFactHold {
	return treesFactHold{treesHold: newTreesHold(), match: match}
}

// afterFactHolds is the afterFactHandlers seam that runs each hold; the test lets each go at its
// end.
func afterFactHolds(t *testing.T, holds ...treesFactHold) func(context.Context, intake.Fact) {
	t.Cleanup(func() {
		for _, h := range holds {
			h.let()
		}
	})
	return func(_ context.Context, fact intake.Fact) {
		for _, h := range holds {
			if h.match(fact) && h.hold() {
				return
			}
		}
	}
}

// checksOf matches the settlement of root's pull request.
func checksOf(root treesRoot) func(intake.Fact) bool {
	return func(fact intake.Fact) bool {
		checks, ok := fact.(intake.PullRequestChecks)
		return ok && checks.Number == root.number
	}
}

// issueFactOf matches Dispatch's issue fact of root.
func issueFactOf(root treesRoot) func(intake.Fact) bool {
	return func(fact intake.Fact) bool {
		issue, ok := fact.(intake.DispatchIssue)
		return ok && issue.Key == root.key
	}
}

// heldPID is the backend that holds root's tree key, waited for until the test binary's deadline
// (testwait.Eventually).
func (r *treesRig) heldPID(root string) int32 {
	r.t.Helper()
	var pid int32
	testwait.Eventually(r.t, "a backend holding "+root+"'s key", func() bool {
		pid = r.treeHolder(root)
		return pid != 0
	})
	return pid
}

// seedTreesCoreProjects keeps the one-time exclusive bootstrap out of a test of a fact's scope.
func seedTreesCoreProjects(t *testing.T, pool *store.Pool, projects ...string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into core_obligation_tables (core, project, state)
		select $1, p, '{"Table":{}}' from unnest($2::text[]) p on conflict do nothing`, workflowcore.Name, projects); err != nil {
		t.Fatalf("seed the workflow core for %v: %v", projects, err)
	}
}
