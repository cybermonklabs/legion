package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The booted-daemon helpers of c-unrecorded-replay (Verification v36's startDaemon criterion): a
// whole daemon booted by startDaemon on a database, a NATS server and a Dispatch board of its own,
// with one root issue of its project, into which a test publishes GitHub's envelopes as Envoy
// relays them and reads back what the daemon recorded. They are built so the stream-order matrix
// can run on them too: each recorder path and each kept kind is one publish or one queued read.

// bootedReplayWait bounds every wait of the booted rig for something the daemon does.
const bootedReplayWait = 30 * time.Second

// bootedReplayRig is one booted daemon of c-unrecorded-replay and what a test reads of it.
type bootedReplayRig struct {
	t     *testing.T
	cfg   config.Config
	pool  *store.Pool
	board *liveDispatch
	js    jetstream.JetStream
	logs  *syncBuffer
	d     *daemon
	// key is the rig's root issue, at phase, whose branch is claim.IssueBranch(key); head is the
	// head of its pull request's branch.
	key  string
	head string
}

// newBootedReplayRig records the rig's root issue in phase at, handed over and shown on the board,
// with no pull request recorded, and boots no daemon yet (boot).
func newBootedReplayRig(t *testing.T, at phase.Phase) *bootedReplayRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	natsURL := workflowNATS(t)
	var board *liveDispatch
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		board = newLiveDispatch(t, project)
		board.lists = true
		return board.url
	})
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.AdmissionCap = 4
	key := cfg.Project + "-1"
	r := &bootedReplayRig{t: t, cfg: cfg, pool: pool, board: board, js: workflowJetStream(t, natsURL), logs: &syncBuffer{}, key: key, head: idleRigHead(key)}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutIssue(ctx, tx, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
			Project: cfg.Project, Tree: key, Title: key, Phase: at, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "M0001",
			LastDispatchSeq: 1})
	}); err != nil {
		t.Fatalf("record %s: %v", key, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	board.show(key, "in_progress")
	board.sequence(key, "M0001", 1)
	return r
}

// boot starts the rig's daemon with the overrides tune changes, its controller tick and entry
// sweep held off so no fact of the daemon's own comes between the ones a test publishes.
func (r *bootedReplayRig) boot(tune func(*overrides)) {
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
}

// publish puts one Envoy envelope of GitHub event eventID on subject, and answers the event id.
func (r *bootedReplayRig) publish(subject, eventID, payload string) string {
	r.t.Helper()
	data, err := json.Marshal(map[string]any{"event_id": eventID, "source": "github", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "booted replay rig event", "payload": payload, "trace_id": eventID})
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bootedReplayWait)
	defer cancel()
	if _, err := r.js.Publish(ctx, subject, data, jetstream.WithMsgID(eventID)); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return eventID
}

// publishPull publishes GitHub's pull_request event action of pull request number on the rig's
// root branch at the rig's head, with no updated_at, so only stream order places it.
func (r *bootedReplayRig) publishPull(number int, action, eventID string) string {
	r.t.Helper()
	payload, err := json.Marshal(map[string]string{"action": action, "author": "author", "base_ref": "main", "body": "", "head_ref": claim.IssueBranch(r.key),
		"head_repo": liveRepo, "head_sha": r.head, "kind": "pr", "merged": "false", "number": strconv.Itoa(number), "repo": liveRepo,
		"sender": "author", "title": "a pull request", "url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publish(fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(liveRepo, "/", "."), number), eventID, string(payload))
}

// publishChecks publishes the checks settlement of pull request number at the rig's head, its
// check run unit passed, and answers its event id.
func (r *bootedReplayRig) publishChecks(number int, eventID string) string {
	r.t.Helper()
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(number), "sha": r.head,
		"check_runs": []map[string]any{{"name": "unit", "id": 73}}, "generation": 1, "snapshot": eventID, "settled_at": time.Now().UnixMilli(),
		"failed": group(), "passed": group("unit"), "running": group(), "queued": group(), "cancelled": group(), "skipped": group(), "failing_checks": []any{}})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publish(fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), number), eventID, string(payload))
}

// awaitApplied waits for the processed_events mark of source's eventID, a LIKE pattern.
func (r *bootedReplayRig) awaitApplied(source, eventID string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, bootedReplayWait, 10*time.Millisecond, fmt.Sprintf("the mark of %s %s", source, eventID), func() bool {
		var marked bool
		if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id like $2)`,
			source, eventID).Scan(&marked); err != nil {
			r.t.Fatalf("read the mark of %s %s: %v", source, eventID, err)
		}
		return marked
	})
}

// pullRequest is pull request number of liveRepo as the record holds it: its state and its check
// runs as JSON, and found false where the record holds no row of it.
func (r *bootedReplayRig) pullRequest(number int) (state, checkRuns string, found bool) {
	r.t.Helper()
	err := r.pool.QueryRow(context.Background(), `select state, check_runs::text from pull_requests where lower(repo) = lower($1) and number = $2`,
		liveRepo, number).Scan(&state, &checkRuns)
	if err == pgx.ErrNoRows {
		return "", "", false
	}
	if err != nil {
		r.t.Fatalf("read #%d: %v", number, err)
	}
	return state, checkRuns, true
}

// kept is the kind of each fact kept for pull request number, in stream order.
func (r *bootedReplayRig) kept(number int) []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select kind from kept_pull_request_facts where number = $1 order by stream_created, stream_seq`, number)
	if err != nil {
		r.t.Fatalf("read the kept facts of #%d: %v", number, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return kinds
}

// c-unrecorded-replay's booted-daemon runs, one subtest per path that records a pull request.
//
// opened: a checks settlement and a close of pull request 801 on the root's branch reach the
// booted daemon's consumer before the opened of 801, so both are kept; the opened then records 801
// at its own place in the stream and applies them in its transaction: the settlement, older than
// the recording, applies (801's check runs hold it), and the close, older than the recording, does
// nothing (801 stays open). Nothing stays kept.
//
// Control: take the replay away (intake's replayRecorded applies nothing), and 801 is recorded with
// no check runs and its two facts still kept.
func TestABootedDaemonAppliesTheFactsKeptForAPullRequestEachPathRecords(t *testing.T) {
	t.Run("opened", func(t *testing.T) {
		r := newBootedReplayRig(t, phase.Implementing)
		r.boot(nil)
		r.awaitApplied("github", r.publishChecks(801, "checks-801"))
		r.awaitApplied("github", r.publishPull(801, "closed", "closed-801"))
		if got := r.kept(801); strings.Join(got, ",") != "checks,closed" {
			t.Fatalf("kept facts of #801 before its opened = %v, want the settlement and the close", got)
		}
		r.awaitApplied("github", r.publishPull(801, "opened", "opened-801"))
		state, checkRuns, found := r.pullRequest(801)
		if !found {
			t.Fatal("#801 is not recorded after its opened")
		}
		if state != string(record.PullRequestOpen) || !strings.Contains(checkRuns, "unit") {
			t.Fatalf("#801 = state %s, check runs %s; want open (the close is older than the recording) with the settlement's run unit", state, checkRuns)
		}
		if got := r.kept(801); len(got) != 0 {
			t.Fatalf("kept facts of #801 after its opened = %v, want none", got)
		}
	})
}
