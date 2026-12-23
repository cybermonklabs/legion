//go:build e2e

// The live proof of the listener's refusal of a message to one role (RIG.md): the daemon ends an
// outbox row of each of the nine kinds that publish to a role (record.OutboxKind.WaitsForRole) at
// the run the real Envoy listener refuses its message for the message itself, with the one ERROR
// line finishRefused writes (messageRefusedLine) and no retry, and the outbox goes on delivering
// after them. scripts/e2e/message-refused-rig.sh builds this driver and runs it on
// lib/live-rig.sh's run, on the driver's stand-in model (rigModelStandin), which a hosted runner
// can run with no secret.
//
// One root in merging holds three live panes: its merger, seeded mid-launch with a task a model
// answers in one turn, its architect, seeded mid-launch with no task, as an architect's start
// leaves it, and the project's controller, which the daemon launches itself (`controller:
// daemon`). Every row addressed to a worker goes to the merger, the notice to the architect and
// the controller notice to the controller, so nine kinds need no more than three sessions.
//
// Each large row carries one field padded past the max payload the rig's nats-server answers its
// clients (Conn.MaxPayload), so the listener's forward of it to its holder is refused whole and
// answered 413 (bus.ErrTooLarge), which the publisher reads as notify.ErrMessageRefused. The
// padding stays under the listener's own bound on a request's body (listenerBodyLimit), so the
// 413 is NATS's refusal and not the HTTP cap, and the step that reads the answers holds each one
// to the listener's text of NATS's refusal. The front's record of every publish and the real
// listener's answer to it (rigPublishes) is what the steps count, so a run whose publishes never
// reach the listener, or reach it and are answered otherwise, cannot pass.
//
// A negative control runs on a copy of the head in which permanentRefusal does not call
// messageRefused: each large row is then retried on its backoff, and the run fails at three named
// assertions, while the small role message of the last step is still delivered:
//
//   - the-listener-answers-each-large-publish-413-once at 413-once;
//   - each-large-row-leaves-the-outbox at row-left;
//   - the-daemon-logs-each-refusal-once-at-error-and-no-failure at refusal-line.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// refusedPadMargin is how far past the server's max payload each large row's padded field
	// runs: the envelope the listener forwards carries that field whole, so it is past the max
	// payload by at least this much whatever else the envelope holds.
	refusedPadMargin = 64 << 10
	// refusedTextSlack bounds the daemon's own words around a padded field in the message it
	// publishes (the longest, a merge forward's ask to the merger followed by its rules before a
	// merge, supervise.MergingTask, is under two kilobytes) and the request's other fields: a
	// role's message rides the request twice, as its message and, encoded, as its payload
	// (notify.HTTPPublisher.publish).
	refusedTextSlack = 8 << 10
	// listenerBodyLimit is the listener's bound on the body of a /v1 request, 4 MiB (apiBodyLimit,
	// packages/envoy/cmd/listener/body_limit.go at testenvoy.PinnedRevision), past which it answers
	// 413 with a text of its own rather than NATS's.
	listenerBodyLimit = 4 << 20
	// natsRefusal is the start of the listener's error for a message NATS refuses whole
	// (bus.ErrTooLarge), the body of its 413 for such a publish (writeNATSError), which
	// notify/testdata/publish/413-forward-too-large.json holds as a captured listener wrote it.
	natsRefusal = "too large to publish whole"
	// refusedWithin bounds the wait for every large row's first publish: a row the proof writes
	// wakes no lane, so the outbox's sweep finds it (outboxLease), and the architect's notice can
	// wait behind a catch-up of the architect's own ready that is still on the outbox
	// (earlierNoticeFor) for a few rungs of its backoff.
	refusedWithin = 5 * time.Minute
	// refusedSettle is how long after the last first refusal the step counts the publishes again: a
	// row the daemon retried is due again a second after its failure (fault.Backoff), and its
	// lane runs it at its timer or at the outbox's next sweep at the latest, so a retried row is
	// published again well inside two sweeps.
	refusedSettle = 2*outboxLease + 10*time.Second
	// refusedRoundReasons is the reasons the proof's update round records on the merger's claim:
	// the rig's local runtime reads no drift of any pod (localRuntime.PodDrift), so no sweep of the
	// daemon opens a round there.
	refusedRoundReasons = "the live proof of the listener's refusal opens this round so that an update ask has a round to ask about"
)

// TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive puts on the daemon's outbox one row
// of each of the nine kinds that publish to a role, each larger than the max payload of the rig's
// NATS and each set up to reach its publish, and then one small role message. It holds that the
// real listener answers each large publish 413 with NATS's refusal, once; that each large row
// leaves the outbox after that run; that the daemon's log holds messageRefusedLine at ERROR once
// for each large row, naming its row, its kind, its issue, its attempts and the refusal, and no
// `outbox row failed` line of it; and that the small role message reaches the merger's session.
// Its control is a copy of the head in which permanentRefusal does not call messageRefused, which
// fails at 413-once, row-left and refusal-line (the file header says how).
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive(t *testing.T) {
	p := &refusalProof{}
	r := startRig(t, rigOptions{script: "scripts/e2e/message-refused-rig.sh", model: rigModelStandin, supervising: p.supervising})
	p.rig = r
	p.key = r.cfg.Project + "-1"
	p.merger, p.architect, p.controller = r.token(p.key, claim.RoleMerger), r.token(p.key, claim.RoleArchitect), claim.ControllerToken(r.project)
	r.seed(rigSeed{issue: p.key, phase: phase.Merging, role: claim.RoleMerger, task: rigSmokeTask})
	p.seedArchitect()
	// The daemon launches the project's controller itself, through the rig's runtime, so the
	// controller's role has a live holder the controller notice can reach.
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	// The front serves from startRig on, and no request reaches it before the boot: the rig reads
	// the listener itself, and every pane and the daemon start at the boot. So the transport is set
	// before anything reads it, and every publish goes through it.
	p.publishes = &rigPublishes{next: http.DefaultTransport}
	r.front.proxy.Transport = p.publishes
	// The rig's recording log keeps no record's level, so the daemon's log also goes, as JSON,
	// to a buffer the log step reads (step_models_live_test.go's boot does the same).
	p.levels = &syncBuffer{}
	r.daemon = newRecordingLog(slog.New(slog.NewMultiHandler(r.daemon.inner, slog.NewJSONHandler(p.levels, nil))))
	r.boot()
	r.step("the-merger-the-architect-and-the-controller-hold-their-roles", p.rolesHeld)
	r.step("each-kind-is-set-up-to-reach-its-publish-past-the-max-payload", p.setUp)
	r.step("the-listener-answers-each-large-publish-413-once", p.refusedOnce)
	r.step("each-large-row-leaves-the-outbox", p.rowsLeft)
	r.step("the-daemon-logs-each-refusal-once-at-error-and-no-failure", p.loggedOnce)
	r.step("a-small-role-message-reaches-the-mergers-session", p.smallDelivered)
}

// refusalProof is one run of the proof: the rig, the issue and its three claims, the supervisor
// the latest boot handed it (rigOptions.supervising), the front's record of every publish, the
// daemon's log as JSON and the large rows the steps put on the outbox.
type refusalProof struct {
	*rig
	key                           string
	merger, architect, controller claim.Token
	publishes                     *rigPublishes
	levels                        *syncBuffer

	mu  sync.Mutex
	sup *supervisor

	rows []refusedRow
}

// refusedRow is one large row the proof put on the outbox: its id, its kind, its producer's dedupe
// key and the topic its publish goes to. held is whether the daemon holds the row's message for
// the role's session (deliverHeld: a merge-queue removal, a merge forward's message, a conflict
// notice), whose publish goes under key followed by the hash of the text it composed (heldKey).
type refusedRow struct {
	id    int64
	kind  record.OutboxKind
	topic string
	key   string
	held  bool
}

// publishedUnder says whether a publish under key is one of the row's.
func (row refusedRow) publishedUnder(key string) bool {
	if row.held {
		return strings.HasPrefix(key, row.key+":")
	}
	return key == row.key
}

// supervising keeps the supervisor a boot hands the proof (rigOptions.supervising), and not the
// function that applies a fact, since the proof applies none; a boot hands it from the daemon's own
// goroutine, so it is kept under the proof's lock.
func (p *refusalProof) supervising(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sup = sup
}

// heldSupervisor is the supervisor the latest boot handed the proof, nil before any did.
func (p *refusalProof) heldSupervisor() *supervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sup
}

// seedArchitect records the root's architect mid-launch, as seed records the merger
// (admitLaunching), with the claim's prompt written and no task pending, since an architect's start
// leaves none (busy_relaunch_live_test.go's seed records its architect the same way): the boot
// launches it again, and its session holds the architect's role the notice goes to.
func (p *refusalProof) seedArchitect() {
	t := p.t
	t.Helper()
	writePrompt(t, p.cfg, p.admitLaunching(p.key, claim.RoleArchitect))
	p.note("seeded %s's architect %s mid-launch, with no task pending", p.key, p.architect)
}

// rolesHeld reads that each of the three claims has its session in the listener's own session
// list, live and seen since the boot (registered), and that the listener names that session the
// live holder of the claim's role, which is what every publish of the proof is answered against;
// and that the merger and the architect are ready or idle, the merger's seeded task answered, so
// no turn of a launch is under way when the rows run.
func (p *refusalProof) rolesHeld() {
	for _, token := range []claim.Token{p.merger, p.architect, p.controller} {
		session := p.registered("registration", token)
		var holder, state string
		var err error
		if !testwait.Holds(time.Minute, time.Second, func() bool {
			holder, state, err = p.roleHolder(token)
			return err == nil && holder == session && state == notify.StateLive
		}) {
			p.fails("role-holder", "the listener names %q (%q) the holder of %s, want its session %s, live (%v)", holder, state, token, session, err)
		}
		p.note("GET /v1/roles/%s names %s, %s", token, holder, state)
	}
	for _, token := range []claim.Token{p.merger, p.architect} {
		var held api.OperatorClaim
		if !testwait.Holds(paneReady, time.Second, func() bool {
			held = p.claim(token)
			return held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle)
		}) {
			p.fails("ready", "%s is %s after %s, want ready or idle; its workers' output is under %s", token, held.State, paneReady, p.rt.paneLogs)
		}
		p.note("%s is %s in session %s", token, held.State, held.Session)
	}
}

// setUp reads the max payload of the rig's nats-server and puts on the outbox one row of each of
// the nine kinds, each padded past it and each set up to reach its publish:
//
//   - the merger's claim records an update round, posted to its machine as the daemon's sweep
//     posts a round it opens (podupdate.go's openPodUpdate, supervisor.post), since the update
//     ask's executor publishes only the round its claim records (updateAsk);
//   - pull request 86 is the issue's own (claim.IssueBranch), open at a padded head, conflicting,
//     with a merge forward asked of the merger in merging at that head: the merge-queue removal
//     and the merge forward's ask are about it, and each executor reads its record before it
//     publishes (workflow.MergingAt, workflow.MergeForwardAt), the removal's message naming the
//     recorded head;
//   - pull request 87 is open at another padded head that conflicts with its base
//     (ConflictingHead equal to HeadSHA, classify.ConflictRound), with no merge forward and its
//     conflict notice assigned to the merger: the conflict notice is about it, and its executor
//     publishes the notice it builds from that record (record.ConflictNotice), so the head is the
//     field that is padded, not the row's body (workflow.ConflictNoticeAt).
//
// The nine rows go on in one transaction, due at once. The padding stays under the listener's
// body bound, so the 413 each meets is NATS's.
func (p *refusalProof) setUp() {
	maxPayload := p.nats.js.Conn().MaxPayload()
	if maxPayload <= 0 {
		p.fails("max-payload", "the rig's nats-server answers a max payload of %d bytes", maxPayload)
	}
	pad := strings.Repeat("x", int(maxPayload)+refusedPadMargin)
	request := 2 * (len(pad) + refusedTextSlack)
	if request >= listenerBodyLimit {
		p.fails("http-limit", "a message past the max payload of %d bytes makes a request of up to %d bytes, which the listener's body bound of %d bytes refuses before NATS is asked",
			maxPayload, request, listenerBodyLimit)
	}
	p.note("the rig's nats-server takes a message of at most %d bytes whole; each large row's padded field is %d bytes, and its request at most %d of the listener's %d",
		maxPayload, len(pad), request, listenerBodyLimit)

	sup := p.heldSupervisor()
	if sup == nil {
		p.fails("update-round", "the boot handed the proof no supervisor")
	}
	pod := "rig-refusal-" + strings.ToLower(randomSuffix(p.t))
	round := supervise.PodRound(pod)
	if !sup.post(p.merger, supervise.PodUpdateOpen{Claim: p.merger, Round: round, Reasons: refusedRoundReasons}) {
		p.fails("update-round", "the supervisor took no event for %s", p.merger)
	}
	var recorded string
	if !testwait.Holds(time.Minute, time.Second, func() bool {
		recorded = p.claim(p.merger).UpdateRound
		return recorded == round
	}) {
		p.fails("update-round", "%s records the update round %q a minute after the post of %s", p.merger, recorded, round)
	}
	p.note("%s records the update round %s", p.merger, round)

	forward, conflict := "rig-forward-"+pad, "rig-conflict-"+pad
	now := time.Now()
	removed := record.PullRequest{
		Issue: p.key, Repo: liveRepo, Number: 86, Branch: claim.IssueBranch(p.key), Base: "main",
		HeadSHA: forward, HeadUpdatedAt: now, State: record.PullRequestOpen, Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictingHead: forward, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		MergeForward: &record.MergeForward{Head: forward, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
			Why: record.ConflictMergeNext, AskedAt: now},
	}
	conflicting := record.PullRequest{
		Issue: p.key, Repo: liveRepo, Number: 87, Branch: "rig-refusal-conflict", Base: "main",
		HeadSHA: conflict, HeadUpdatedAt: now, State: record.PullRequestOpen, Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictingHead: conflict, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ConflictNotice: &record.ConflictNoticeState{Head: conflict, Generation: 1, Phase: phase.Merging, Owner: p.merger},
	}
	ctx := context.Background()
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := p.records.PutPullRequest(ctx, tx, removed); err != nil {
			return err
		}
		return p.records.PutPullRequest(ctx, tx, conflicting)
	}); err != nil {
		p.fails("pull-requests", "record pull requests 86 and 87 of %s: %v", p.key, err)
	}
	p.note("recorded %s#86 on %s, conflicting at a head of %d bytes with the merger's merge forward asked there, and %s#87, conflicting at a head of %d bytes with its conflict notice assigned to %s",
		liveRepo, removed.Branch, len(forward), liveRepo, len(conflict), p.merger)

	mergerTopic := notify.RoleTopicPrefix + string(p.merger)
	large := []struct {
		payload record.OutboxPayload
		topic   string
		padded  int
	}{
		{record.Notice{Kind: "phase-finished", Role: claim.RoleMerger, Phase: phase.Merging, Reason: pad},
			notify.RoleTopicPrefix + string(p.architect), len(pad)},
		{record.ControllerNotice{Kind: "held", Role: claim.RoleMerger, Phase: phase.Merging, Reason: pad},
			notify.RoleTopicPrefix + string(p.controller), len(pad)},
		{record.MergeQueueRemoval{Number: 86, Head: forward}, mergerTopic, len(forward)},
		{record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: forward, Base: "main",
			Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}, mergerTopic, len(forward)},
		{record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleMerger, From: phase.Reviewing, To: phase.Implementing,
			Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: pad}, mergerTopic, len(pad)},
		{record.PhaseEnded{Role: claim.RoleMerger, From: phase.Merging, To: phase.AwaitingChildren, Reason: pad}, mergerTopic, len(pad)},
		{record.CapPrompt{Role: claim.RoleMerger, Claim: p.merger, Body: pad}, mergerTopic, len(pad)},
		{record.RoleMessage{Role: string(p.merger), Body: record.ConflictNotice(&conflicting), Conflict: &record.ConflictDelivery{
			Generation: 1, Phase: phase.Merging, Repo: liveRepo, Number: 87, Head: conflict}}, mergerTopic, len(conflict)},
		{record.UpdateAsk{Role: claim.RoleMerger, Claim: p.merger, Round: round, Pod: pod, Text: pad}, mergerTopic, len(pad)},
	}
	rows := make([]record.OutboxRow, 0, len(large))
	for _, each := range large {
		row, err := record.NewOutboxRow(p.key, each.payload, time.Now())
		if err != nil {
			p.fails("payload", "a %s row of %s: %v", each.payload.OutboxKind(), p.key, err)
		}
		rows = append(rows, row)
	}
	ids := make([]int64, len(rows))
	created := make([]time.Time, len(rows))
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for at, row := range rows {
			id, err := p.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			ids[at] = id
			if err := tx.QueryRow(ctx, `select created_at from outbox where id = $1`, id).Scan(&created[at]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		p.fails("enqueue", "put the nine rows of %s on the outbox: %v", p.key, err)
	}
	p.rows = p.rows[:0]
	for at, row := range rows {
		key, held := record.OutboxPublishKey(ids[at], created[at]), false
		switch payload := large[at].payload.(type) {
		case record.UpdateAsk:
			key = record.UpdateAskKey(payload.Claim, ids[at], created[at])
		case record.MergeQueueRemoval, record.MergeForwardMessage:
			held = true
		case record.RoleMessage:
			held = payload.Conflict != nil
		}
		p.rows = append(p.rows, refusedRow{id: ids[at], kind: row.Kind, topic: large[at].topic, key: key, held: held})
		p.note("row %d (%s), its padded field %d bytes, publishes to %s", ids[at], row.Kind, large[at].padded, large[at].topic)
	}
}

// refusedOnce reads the front's record of each large row's publishes (rigPublishes, by the
// producer's dedupe key, refusedRow.publishedUnder): within refusedWithin every row has one, which went to the topic of the
// role the row is for, as a request under the listener's body bound, and the listener answered it
// 413 with NATS's refusal, whose text the note quotes. It then waits refusedSettle past the last
// of those answers and reads that each row was published once: a row the daemon retried would
// have been published again by then. The evidence keeps every publish of the rows, and the
// listener's answer to each, as refused-publishes.json.
func (p *refusalProof) refusedOnce() {
	if len(p.rows) != 9 {
		p.fails("publish", "the proof put %d large rows on the outbox, want nine", len(p.rows))
	}
	testwait.Holds(refusedWithin, time.Second, func() bool {
		for _, row := range p.rows {
			if len(p.publishes.of(row.publishedUnder)) == 0 {
				return false
			}
		}
		return true
	})
	var missing []string
	for _, row := range p.rows {
		if len(p.publishes.of(row.publishedUnder)) == 0 {
			missing = append(missing, p.rowState(row))
		}
	}
	if len(missing) > 0 {
		p.keepPublishes()
		p.fails("publish", "no publish of %d of the nine rows reached the front within %s: %s", len(missing), refusedWithin, strings.Join(missing, "; "))
	}
	var last time.Time
	for _, row := range p.rows {
		first := p.publishes.of(row.publishedUnder)[0]
		switch {
		case first.topic != row.topic:
			p.fails("topic", "row %d (%s) was published to %s, want %s", row.id, row.kind, first.topic, row.topic)
		case first.size >= listenerBodyLimit:
			p.fails("http-limit", "row %d (%s) was a request of %d bytes, past the listener's body bound of %d", row.id, row.kind, first.size, listenerBodyLimit)
		case first.status != http.StatusRequestEntityTooLarge:
			p.fails("413", "the listener answered row %d (%s) %d, want 413: %s", row.id, row.kind, first.status, first.answer)
		case !strings.Contains(first.answer, natsRefusal):
			p.fails("nats-refusal", "the listener's 413 for row %d (%s) is %s, which is not NATS's refusal of a message too large (%q)",
				row.id, row.kind, first.answer, natsRefusal)
		}
		if first.at.After(last) {
			last = first.at
		}
		p.note("row %d (%s): a request of %d bytes to %s, answered %d at %s: %s",
			row.id, row.kind, first.size, first.topic, first.status, clockAt(first.at), strings.TrimSpace(first.answer))
	}
	time.Sleep(time.Until(last.Add(refusedSettle)))
	p.keepPublishes()
	var again []string
	for _, row := range p.rows {
		seen := p.publishes.of(row.publishedUnder)
		if len(seen) == 1 {
			continue
		}
		statuses := make([]string, 0, len(seen))
		for _, each := range seen {
			statuses = append(statuses, fmt.Sprintf("%d at %s", each.status, clockAt(each.at)))
		}
		again = append(again, fmt.Sprintf("row %d (%s) %d times (%s)", row.id, row.kind, len(seen), strings.Join(statuses, ", ")))
	}
	if len(again) > 0 {
		p.fails("413-once", "%s after the last first refusal at %s, the listener was sent %s; want each row once", refusedSettle, clockAt(last), strings.Join(again, "; "))
	}
	p.note("%s after the last first refusal at %s, each of the nine rows had been published once", refusedSettle, clockAt(last))
}

// rowsLeft reads, row by row, that none of the nine large rows is on the outbox any more
// (outbox_next_change_test.go's rowLeft reads a row the same way), naming each one still there
// with its attempts and its last error. The step before it waited refusedSettle past the last
// refusal, so a row whose run ended it has had its finish committed by then.
func (p *refusalProof) rowsLeft() {
	var still []string
	for _, row := range p.rows {
		var there bool
		if err := p.st.Pool().QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", row.id).Scan(&there); err != nil {
			p.fails("row-left", "read outbox row %d: %v", row.id, err)
		}
		if there {
			still = append(still, p.rowState(row))
		}
	}
	if len(still) > 0 {
		p.fails("row-left", "%d of the nine rows are still on the outbox after the listener refused them: %s", len(still), strings.Join(still, "; "))
	}
	p.note("none of the nine rows is on the outbox")
}

// loggedOnce reads the daemon's log as JSON (the proof's levels buffer): for each large row, one
// line of messageRefusedLine, at ERROR, naming the row, its kind, the issue and its attempts, with
// an error that carries NATS's refusal; and no `outbox row failed` line naming the row, which
// settle writes for a failure it retries.
func (p *refusalProof) loggedOnce() {
	logs := p.levels.String()
	refused := loggedMessages(p.t, logs, messageRefusedLine)
	failed := loggedMessages(p.t, logs, "outbox row failed")
	for _, row := range p.rows {
		named := func(line map[string]any) bool { return line["row"] == float64(row.id) }
		var lines []map[string]any
		for _, line := range refused {
			if named(line) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 {
			p.fails("refusal-line", "the daemon logged %q %d times for row %d (%s), want once: %v", messageRefusedLine, len(lines), row.id, row.kind, lines)
		}
		line := lines[0]
		reason, _ := line["error"].(string)
		_, counted := line["attempts"].(float64)
		if line["level"] != "ERROR" || line["kind"] != string(row.kind) || line["issue"] != p.key || !counted || !strings.Contains(reason, natsRefusal) {
			p.fails("refusal-line", "the line for row %d is %v, want it at ERROR naming kind %s, issue %s, its attempts and an error carrying %q",
				row.id, line, row.kind, p.key, natsRefusal)
		}
		if i := slices.IndexFunc(failed, named); i >= 0 {
			p.fails("no-failure-line", "the daemon logged %v for row %d (%s), a failure it would retry", failed[i], row.id, row.kind)
		}
		p.note("row %d (%s): %q at %v, attempts %v, error %q", row.id, row.kind, messageRefusedLine, line["level"], line["attempts"], reason)
	}
	p.note("no line %q names any of the nine rows", "outbox row failed")
}

// smallDelivered puts one small role message to the merger on the outbox after the nine and reads
// that it reaches the merger's session: one Envoy card of the session's transcript holds its
// marker within 3 minutes (rigCards, as the smoke's role message is read), and the claim still
// names the session read before the row went on. The listener's answer to its publish is noted
// beside, read from the front's record.
func (p *refusalProof) smallDelivered() {
	held := p.claim(p.merger)
	if held.Session == "" {
		p.fails("session", "%s holds no session the message could reach", p.merger)
	}
	marker := "RIG-REFUSAL-" + randomSuffix(p.t)
	row, err := record.NewOutboxRow(p.key, record.RoleMessage{Role: string(p.merger), Body: "the message after the refused ones: " + marker}, time.Now())
	if err != nil {
		p.fails("enqueue", "a role message of %s: %v", p.key, err)
	}
	var id int64
	var createdAt time.Time
	if err := store.Transact(context.Background(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if id, err = p.records.EnqueueID(ctx, tx, row); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select created_at from outbox where id = $1`, id).Scan(&createdAt)
	}); err != nil {
		p.fails("enqueue", "put the role message of %s on the outbox: %v", p.key, err)
	}
	p.note("row %d (%s) to %s carries %s", id, row.Kind, p.merger, marker)
	var cards []string
	if !testwait.Holds(3*time.Minute, time.Second, func() bool {
		cards = rigCards(p.claim(p.merger).SessionFile, marker)
		return len(cards) > 0
	}) {
		p.fails("delivery", "no Envoy card of %s's transcript (session %s) holds %s within 3m of row %d; %s",
			p.merger, held.Session, marker, id, p.rowState(refusedRow{id: id, kind: row.Kind}))
	}
	if len(cards) != 1 {
		p.fails("delivery", "%d Envoy cards of %s's transcript hold %s, want one:\n%s", len(cards), p.merger, marker, strings.Join(cards, "\n---\n"))
	}
	if now := p.claim(p.merger).Session; now != held.Session {
		p.fails("session", "%s names session %s now, not %s, the session whose transcript the step read", p.merger, now, held.Session)
	}
	p.note("the transcript of %s's session %s holds the message once:\n%s", p.merger, held.Session, indentOutput(cards[0]))
	for _, seen := range p.publishes.of(refusedRow{key: record.OutboxPublishKey(id, createdAt)}.publishedUnder) {
		p.note("its publish to %s was answered %d at %s", seen.topic, seen.status, clockAt(seen.at))
	}
}

// rowState is one row as the outbox holds it now, as a failure names it: its attempts, when it is
// due and its last error, or that it has left the outbox.
func (p *refusalProof) rowState(row refusedRow) string {
	var attempts int
	var next time.Time
	var last string
	err := p.st.Pool().QueryRow(context.Background(), "select attempts, next_at, coalesce(last_error, '') from outbox where id = $1", row.id).Scan(&attempts, &next, &last)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Sprintf("row %d (%s) has left the outbox", row.id, row.kind)
	case err != nil:
		return fmt.Sprintf("row %d (%s) could not be read: %v", row.id, row.kind, err)
	}
	return fmt.Sprintf("row %d (%s) is on the outbox after %d attempts, due at %s, its last error %q", row.id, row.kind, attempts, clockAt(next), last)
}

// keepPublishes writes every publish the front recorded of the nine rows, and the listener's
// answer to each, to the evidence as refused-publishes.json.
func (p *refusalProof) keepPublishes() {
	type kept struct {
		Row          int64  `json:"row"`
		Kind         string `json:"kind"`
		Topic        string `json:"topic"`
		At           string `json:"at"`
		RequestBytes int    `json:"request_bytes"`
		Status       int    `json:"status"`
		Answer       string `json:"answer"`
	}
	var all []kept
	for _, row := range p.rows {
		for _, seen := range p.publishes.of(row.publishedUnder) {
			all = append(all, kept{Row: row.id, Kind: string(row.kind), Topic: seen.topic, At: seen.at.UTC().Format(time.RFC3339Nano),
				RequestBytes: seen.size, Status: seen.status, Answer: seen.answer})
		}
	}
	body, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		p.t.Fatalf("encode the rows' publishes: %v", err)
	}
	writeProofFile(p.t, filepath.Join(p.evidence, "refused-publishes.json"), string(body)+"\n")
}

// rigPublishAnswerBound bounds the listener's answer the record keeps of each publish: a refusal
// is a line of JSON, and an acceptance carries the envelope back, which a step reads nothing of.
const rigPublishAnswerBound = 4 << 10

// rigPublishes is the front's record of every publish (POST /v1/messages/publish) a pane or the
// daemon sent the listener, with the listener's answer to it: a pass-through transport the proof
// sets as the front's own (rigFront's proxy), which carries each request to next and each answer
// back unchanged, its body read whole and handed on whole (notify/publishcapture's recorder does
// the same), and records the request's topic, dedupe key and size, and the answer's status and
// body. Every other request goes through as it came.
type rigPublishes struct {
	next http.RoundTripper

	mu   sync.Mutex
	seen []rigPublish
}

// rigPublish is one publish the front carried: when its answer came, its dedupe key and topic, the
// bytes of its request's body, and the listener's status and answer (rigPublishAnswerBound),
// status 0 and the transport's error where no answer came.
type rigPublish struct {
	at     time.Time
	key    string
	topic  string
	size   int
	status int
	answer string
}

func (f *rigPublishes) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.URL.Path != "/v1/messages/publish" || request.Body == nil {
		return f.next.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	request.Body.Close()
	if err != nil {
		return nil, err
	}
	passed := request.Clone(request.Context())
	passed.Body = io.NopCloser(bytes.NewReader(body))
	passed.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	passed.ContentLength = int64(len(body))
	var named struct {
		Topic     string `json:"topic"`
		DedupeKey string `json:"dedupe_key"`
	}
	_ = json.Unmarshal(body, &named)
	response, err := f.next.RoundTrip(passed)
	seen := rigPublish{key: named.DedupeKey, topic: named.Topic, size: len(body)}
	if err == nil {
		var answer []byte
		answer, err = io.ReadAll(response.Body)
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(answer))
		seen.status, seen.answer = response.StatusCode, string(answer[:min(len(answer), rigPublishAnswerBound)])
	}
	if err != nil {
		seen.answer = err.Error()
	}
	seen.at = time.Now()
	f.mu.Lock()
	f.seen = append(f.seen, seen)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return response, nil
}

// of is every publish the front carried under a key under accepts, oldest first.
func (f *rigPublishes) of(under func(key string) bool) []rigPublish {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rigPublish
	for _, seen := range f.seen {
		if under(seen.key) {
			out = append(out, seen)
		}
	}
	return out
}
