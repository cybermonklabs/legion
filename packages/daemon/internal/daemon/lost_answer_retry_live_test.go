package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALostAnswerReachesItsRequesterOnTheRetryAndTheWriteActsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(*lostAnswerRig)
	}{
		{"display_move", (*lostAnswerRig).displayMove},
		{"stale_request", (*lostAnswerRig).staleRequest},
		{"backlog_move", (*lostAnswerRig).backlogMove},
		{"plan_removal", (*lostAnswerRig).planRemoval},
	} {
		run := tc.run
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run(newLostAnswerRig(t))
		})
	}
}

type lostAnswerRig struct {
	*ownerStepsRig
	launcher    *childLauncher
	plan        string
	implementer *stepClaimant
	toDispatch  *dropFirstAnswer
	toDaemon    *dropFirstAnswer
	js          jetstream.JetStream
}

func newLostAnswerRig(t *testing.T) *lostAnswerRig {
	t.Helper()
	natsURL := workflowNATS(t)
	launcher := newChildLauncher(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged}), 1, config.Project{},
		func(r *ownerStepsRig) {
			r.cfg.DispatchTokenBroker = true
			r.cfg.Linger = time.Hour
			r.tune = func(o *overrides) {
				launcher.Runtime = r.rt
				build := o.runtime
				o.runtime = func(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
					repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
					held func() bool) (runtime.Runtime, error) {
					if _, err := build(ctx, listener, address, tokens, roleApps, repository, st, cached, held); err != nil {
						return nil, err
					}
					return launcher, nil
				}
			}
		})
	root := r.key
	plan := r.document("plan.md", implementedThenReviewed(root))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	implementer := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	implementer.take()
	implementer.waitState(supervise.StateWorking)
	if !launcher.alive(implementer.token) {
		t.Fatalf("premise: the launch of %s started no child process", implementer.token)
	}
	recordOutboxWrites(t, r.st.Pool())
	return &lostAnswerRig{ownerStepsRig: r, launcher: launcher, plan: plan, implementer: implementer,
		toDispatch: newDropFirstAnswer(t, r.dispatch.base), toDaemon: newDropFirstAnswer(t, r.d.base), js: workflowJetStream(t, natsURL)}
}

func (r *lostAnswerRig) architectWrites() *keyedRequester {
	t := r.t
	t.Helper()
	session := r.worker(claim.RoleArchitect).session
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, r.cfg.Project, false, keyThumbprint(t, key))
	return &keyedRequester{t: t, base: r.dispatch.base, session: session,
		client:     &http.Client{Transport: cipherclient.NewDPoPTransport(key, r.toDispatch.transport())},
		credential: func(request *http.Request) { request.Header.Set("Authorization", "DPoP "+token) }}
}

func (r *lostAnswerRig) personWrites() *keyedRequester {
	return &keyedRequester{t: r.t, base: r.dispatch.base, client: &http.Client{Transport: r.toDispatch.transport()},
		credential: func(request *http.Request) { request.Header.Set("X-Dispatch-User", "step-records") }}
}

func (r *lostAnswerRig) displayMove() {
	t := r.t
	root, implementer := r.key, r.implementer
	writer := r.architectWrites()
	moved := writer.read(root)
	if moved.Status != "in_progress" {
		t.Fatalf("premise: %s stands at %s before the display move, want in_progress", root, moved.Status)
	}
	launches := len(launchesOf(r.rt, implementer.token))

	key := "display-move-" + randomSuffix(t)
	r.toDispatch.dropNextWith(key)
	sent := writer.status(root, "testing", moved.LastSeq, key)
	tries := sent.retry(3)
	lost := r.toDispatch.droppedAnswer(t)
	received := checkRetriedAnswer(t, tries, lost, key)
	kept := keptAnswerOf(t, r.dispatch.database, key)
	if kept.status != lost.status || !kept.committed {
		t.Fatalf("Dispatch keeps the write under %s as %d (committed %t), want the %d it answered first, committed", key, kept.status, kept.committed, lost.status)
	}
	answered := decodeIssueAnswer(t, received.body)
	if answered.Status != "testing" || answered.LastSeq != moved.LastSeq+1 {
		t.Fatalf("the retried answer names %s at %d, want testing at %d", answered.Status, answered.LastSeq, moved.LastSeq+1)
	}
	own := eventsBy(t, r.dispatch.base, r.dispatch.token, root, writer.session, moved.LastSeq)
	if len(own) != 1 {
		t.Fatalf("the architect's display move and its retry wrote the events %+v, want one", own)
	}
	if now := writer.read(root); now.LastSeq != answered.LastSeq || now.Status != "testing" {
		t.Fatalf("after the retry the issue is %s at %d, want testing at %d: the retry wrote again", now.Status, now.LastSeq, answered.LastSeq)
	}
	next := writer.once(http.MethodPatch, "/api/v2/issues/"+root, "display-next-"+randomSuffix(t),
		map[string]any{"title": "Retitled by its architect after the retried move", "expected_sequence": answered.LastSeq})
	if next.err != nil || next.status != http.StatusOK {
		t.Fatalf("the architect's next write at the retried answer's sequence %d = %d %s, %v; want 200", answered.LastSeq, next.status, next.body, next.err)
	}

	r.daemonTook(root, own[0].ID)
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		stops, releases := processEnds(r.rt, implementer.token)
		return stops+releases > 0 || !r.launcher.alive(implementer.token)
	}) {
		stops, releases := processEnds(r.rt, implementer.token)
		t.Fatalf("the working implementer lost its process after the architect's display move: %d stops, %d releases, %d children ended; want none",
			stops, releases, r.launcher.endedOf(implementer.token))
	}
	if got := storedClaimState(t, r.st.Pool(), implementer.token); got != supervise.StateWorking || len(launchesOf(r.rt, implementer.token)) != launches {
		t.Fatalf("the implementer after the display move is %s with %d launches, want working with its %d", got, len(launchesOf(r.rt, implementer.token)), launches)
	}
}

func (r *lostAnswerRig) staleRequest() {
	t := r.t
	root, implementer := r.key, r.implementer
	writer := r.architectWrites()
	read := writer.read(root)
	launches := len(launchesOf(r.rt, implementer.token))
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"title": "Renamed by a person first"}, http.StatusOK, nil)
	current := writer.read(root)
	if current.LastSeq <= read.LastSeq {
		t.Fatalf("premise: the person's rename left %s at %d, want past %d", root, current.LastSeq, read.LastSeq)
	}

	stale := writer.once(http.MethodPatch, "/api/v2/issues/"+root, "stale-"+randomSuffix(t),
		map[string]any{"status": "testing", "expected_sequence": read.LastSeq})
	if stale.err != nil || stale.status != http.StatusConflict || stale.code() != "ISSUE_CHANGED" || stale.replayed != "" {
		t.Fatalf("the write read at %d after a rename at %d = %d %s (replayed %q), %v; want a fresh 409 ISSUE_CHANGED", read.LastSeq, current.LastSeq,
			stale.status, stale.body, stale.replayed, stale.err)
	}
	if after := writer.read(root); after.LastSeq != current.LastSeq || after.Status != current.Status {
		t.Fatalf("the refused write left %s %s at %d, want %s at %d", root, after.Status, after.LastSeq, current.Status, current.LastSeq)
	}
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		stops, releases := processEnds(r.rt, implementer.token)
		return stops+releases > 0 || len(launchesOf(r.rt, implementer.token)) != launches || !r.launcher.alive(implementer.token)
	}) {
		t.Fatalf("the refused write changed the implementer's launch: launches %d of %d, children ended %d", len(launchesOf(r.rt, implementer.token)), launches,
			r.launcher.endedOf(implementer.token))
	}

	fresh := writer.settled(writer.status(root, "testing", current.LastSeq, "fresh-"+randomSuffix(t)))
	if fresh.Status != "testing" || fresh.LastSeq != current.LastSeq+1 {
		t.Fatalf("the write read at the current %d answered %s at %d, want testing at %d", current.LastSeq, fresh.Status, fresh.LastSeq, current.LastSeq+1)
	}
}

func (r *lostAnswerRig) backlogMove() {
	t := r.t
	ctx := context.Background()
	root, implementer := r.key, r.implementer
	pool := r.st.Pool()
	start := r.queueLateStart(root, implementer.token)
	entered, let := r.launcher.holdShutdown(implementer.token)
	person := r.personWrites()
	read := person.read(root)

	key := "backlog-move-" + randomSuffix(t)
	r.toDispatch.dropNextWith(key)
	sent := person.status(root, "backlog", read.LastSeq, key)
	if first := sent.once(); first.err == nil {
		t.Fatalf("the proxy passed the backlog move's first answer %d %s, want it dropped", first.status, first.body)
	}
	select {
	case <-entered:
	case <-testwait.Context(t).Done():
		r.firstProcessSurvives(implementer.token, "with no shutdown at the launcher")
	}
	lost := r.toDispatch.droppedAnswer(t)
	before := sent.once()
	stop := issueStopOf(t, pool, root)
	if stop.by != root || stop.seq != read.LastSeq+1 {
		t.Fatalf("the backlog move held %s with the stop %+v, want it stopped by its own move at %d", root, stop, read.LastSeq+1)
	}
	ends := r.endsWritten(root)
	copied := r.deliverAgain(r.notificationOf(root, r.eventAt(root, stop.seq)))
	takenWhileHeld := copied.within(10 * time.Second)
	if tag, err := pool.Exec(ctx, `update outbox set next_at = now() where id = $1`, start); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bring the start queued before the move due: %d rows, %v; want its one row", tag.RowsAffected(), err)
	}
	let()

	if !testwait.Holds(testwait.Bounded(t, stepRecordsWait, testwait.Margin()), 50*time.Millisecond, func() bool {
		return r.launcher.endedOf(implementer.token) > 0
	}) {
		r.firstProcessSurvives(implementer.token, "after the launcher's hold let go")
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the start queued before the move to finish", func() bool {
		var left int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where id = $1`, start).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	})
	copied.taken()
	t.Logf("the daemon acknowledged the Backlog notification delivered again while the release was held: %t", takenWhileHeld)
	if again := r.endsWritten(root); again != ends {
		t.Fatalf("the backlog move delivered again wrote end_session rows %d past the first move's %d (rows written: %s)", again, ends,
			strings.Join(r.superviseWrites(root), "; "))
	}
	after := sent.once()

	for _, answer := range []struct {
		when string
		got  requesterAnswer
	}{{"before the launcher's release", before}, {"after the original launch ended", after}} {
		if answer.got.err != nil || answer.got.status != lost.status || !bytes.Equal(answer.got.body, lost.body) || answer.got.replayed != "?1" {
			t.Fatalf("the person's backlog move sent again %s answered %d %q (replayed %q), %v; want the kept answer %d %q",
				answer.when, answer.got.status, answer.got.body, answer.got.replayed, answer.got.err, lost.status, lost.body)
		}
	}
	if kept := keptAnswerOf(t, r.dispatch.database, key); kept.status != lost.status || !kept.committed {
		t.Fatalf("Dispatch keeps the backlog move under %s as %d (committed %t), want the %d it answered first, committed", key, kept.status, kept.committed, lost.status)
	}
	if !slices.ContainsFunc(loggedMessages(t, r.logs.String(), "outbox start at or before its claim's stop; finished without acting"), func(line map[string]any) bool {
		return line["row"] == float64(start) && line["claim"] == string(implementer.token)
	}) {
		t.Fatalf("the start %d queued before the backlog move did not meet the move's hold", start)
	}
	testwait.Holds(time.Second, 100*time.Millisecond, func() bool { return false })
	if got := issueStopOf(t, pool, root); got != stop {
		t.Fatalf("the hold after the repeated move is %+v, want the first move's %+v", got, stop)
	}
	if got := shutdownsOf(r.rt, implementer.token); got != 1 || r.launcher.endedOf(implementer.token) != 1 {
		t.Fatalf("the launcher shut the implementer down %d times and ended %d of its children, want once each (rows written: %s)", got,
			r.launcher.endedOf(implementer.token), strings.Join(r.superviseWrites(root), "; "))
	}
	if got := len(launchesOf(r.rt, implementer.token)); got != 1 {
		t.Fatalf("the implementer was launched %d times, want only its first launch", got)
	}
}

// firstProcessSurvives fails the case: the person's backlog move did not end the implementer's first process.
func (r *lostAnswerRig) firstProcessSurvives(token claim.Token, when string) {
	r.t.Helper()
	stops, releases := processEnds(r.rt, token)
	r.t.Fatalf("the person's backlog move left the implementer's first process running %s: %d stops and %d releases at the launcher, %d children ended, the process alive %t",
		when, stops, releases, r.launcher.endedOf(token), r.launcher.alive(token))
}

func (r *lostAnswerRig) queueLateStart(issue string, token claim.Token) int64 {
	t := r.t
	t.Helper()
	held := readIssue(t, r.st.Pool(), issue)
	row, err := record.NewOutboxRow(issue, record.SuperviseRequest{Op: "start", Tree: held.Tree, Role: claim.RoleImplementer, Claim: token,
		Generation: held.GenerationOf("start", claim.RoleImplementer)}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue a start of %s's implementer: %v", issue, err)
	}
	return id
}

func (r *lostAnswerRig) planRemoval() {
	t := r.t
	root, implementer := r.key, r.implementer
	architect := r.worker(claim.RoleArchitect)
	withdrawn := r.upload("plan.md", "The change is withdrawn, so no task remains.\n", r.live(r.plan).Token)
	if withdrawn.id != r.plan {
		t.Fatalf("premise: the new plan version landed in %s, want the plan %s", withdrawn.id, r.plan)
	}
	const why = "The issue no longer needs this change."
	request := api.PlanRegisterRequest{GrantID: architect.grant(), Issue: root, ArtifactID: withdrawn.id, Version: withdrawn.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "a", Reason: why}, {Task: "review", Reason: why}}}
	calls := len(r.rt.Calls())
	mark := r.streamMark()
	entered, let := r.launcher.holdShutdown(implementer.token)

	requester := &keyedRequester{t: t, base: r.d.base, client: &http.Client{Transport: r.toDaemon.transport()}, credential: func(*http.Request) {}}
	r.toDaemon.dropNextOn("/legion/v1/plans/register")
	sent := requester.prepared(http.MethodPost, "/legion/v1/plans/register", "", request)
	if first := sent.once(); first.err == nil {
		t.Fatalf("the proxy passed the plan version's first answer %d %s, want it dropped", first.status, first.body)
	}
	lost := r.toDaemon.droppedAnswer(t)
	select {
	case <-entered:
	case <-testwait.Context(t).Done():
		t.Fatalf("no shutdown of the removed task's implementer %s reached the launcher after the plan version", implementer.token)
	}
	tries := sent.retry(3)
	retried := tries[len(tries)-1]
	if retried.err != nil || retried.status != http.StatusOK {
		t.Fatalf("the architect could not go on after the plan version's answer was lost: %d tries, the last %d %q, %v", len(tries), retried.status, retried.body, retried.err)
	}
	if lost.status != http.StatusOK || !bytes.Equal(retried.body, lost.body) {
		t.Fatalf("the plan version sent again answered %d %q, want the lost answer %d %q", retried.status, retried.body, lost.status, lost.body)
	}
	var answered api.PlanRegisterResponse
	if err := json.Unmarshal(retried.body, &answered); err != nil || answered.Plan.Version != withdrawn.version || answered.Plan.Added == nil || len(*answered.Plan.Added) != 0 {
		t.Fatalf("the architect read the plan answer %s (%v), want version %d adding nothing", retried.body, err, withdrawn.version)
	}
	if slot := r.taskSlotOf(root, "a"); !slot.Cancelled {
		t.Fatalf("Dispatch shows task a as %+v after the plan version, want it cancelled", slot)
	}
	copied := r.deliverAgain(r.planVersionNotification(root, mark))
	takenWhileHeld := copied.within(10 * time.Second)
	let()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the end of the removed task's process", func() bool {
		return r.launcher.endedOf(implementer.token) > 0
	})
	copied.taken()
	t.Logf("the daemon acknowledged the plan version's notification delivered again while the shutdown was held: %t", takenWhileHeld)

	testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return false })
	if got := shutdownsOf(r.rt, implementer.token); got != 1 || r.launcher.endedOf(implementer.token) != 1 {
		stops, releases := processEnds(r.rt, implementer.token)
		t.Fatalf("the launcher shut the removed task's implementer down %d times (%d stops, %d releases) and ended %d of its children, want once each",
			got, stops, releases, r.launcher.endedOf(implementer.token))
	}
	for _, call := range r.rt.Calls()[calls:] {
		if call.Method == "Spawn" || call.Method == "Resume" {
			t.Fatalf("the plan version and its retry launched %s by %s, want no launch", call.Spec.Claim, call.Method)
		}
	}
}

// streamMark reads the notification stream's last sequence.
func (r *lostAnswerRig) streamMark() uint64 {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.js.Stream(ctx, notificationStream)
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	return info.State.LastSeq
}

// planVersionNotification reads the notification Dispatch published on the issue for the plan version
// that cancels the running task, after the stream sequence mark: the dependency wake that names the
// event of the plan's record.
func (r *lostAnswerRig) planVersionNotification(issue string, mark uint64) jetstream.RawStreamMsg {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.js.Stream(ctx, notificationStream)
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	filter := "notifications.dispatch.issue.*." + issue + "." + report.TaskDependencyChangedEvent
	var chosen *jetstream.RawStreamMsg
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch's "+report.TaskDependencyChangedEvent+" notification of the plan version on "+issue,
		func() bool {
			message, err := stream.GetMsg(ctx, mark+1, jetstream.WithGetMsgSubject(filter))
			if err != nil {
				return false
			}
			chosen = message
			return true
		})
	return *chosen
}

// eventAt names the issue's event at seq.
func (r *lostAnswerRig) eventAt(issue string, seq int64) int64 {
	t := r.t
	t.Helper()
	for _, event := range eventsBy(t, r.dispatch.base, r.dispatch.token, issue, "", seq-1) {
		if event.Seq == seq {
			return event.ID
		}
	}
	t.Fatalf("Dispatch shows no event of %s at %d", issue, seq)
	return 0
}

const notificationStream = "ENVOY_NOTIFICATIONS"

// notificationOf reads the stream copy of the notification Dispatch published for its event on issue.
func (r *lostAnswerRig) notificationOf(issue string, event int64) jetstream.RawStreamMsg {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := r.js.Stream(ctx, notificationStream)
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	filter := "notifications.dispatch.issue.*." + issue + ".>"
	want := fmt.Sprintf("dispatch-%d", event)
	var found *jetstream.RawStreamMsg
	next := uint64(1)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch's notification of its event "+want, func() bool {
		for found == nil {
			message, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(filter))
			if err != nil {
				return false
			}
			next = message.Sequence + 1
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == want {
				found = message
			}
		}
		return true
	})
	return *found
}

// daemonTook waits until the daemon's Dispatch reader has settled the notification of the event: it
// acknowledges a notification once its issue worker has read the workflow at that revision and
// applied it, and the daemon refused none of it as invalid.
func (r *lostAnswerRig) daemonTook(issue string, event int64) {
	t := r.t
	t.Helper()
	message := r.notificationOf(issue, event)
	dispatchHandled(t, r.js, r.cfg.Project, message.Sequence)
	for _, line := range loggedMessages(t, r.logs.String(), "intake: refused an invalid issue notification") {
		if line["stream_seq"] == float64(message.Sequence) {
			t.Fatalf("the daemon refused Dispatch's notification %d of %s as invalid: %+v", message.Sequence, issue, line)
		}
	}
}

type deliveredAgain struct {
	t      *testing.T
	seq    uint64
	source uint64
	acked  chan struct{}
}

// deliverAgain publishes a notification Dispatch already published once more, as the stream delivers
// a message at least once, and watches for the daemon's acknowledgement of the copy.
func (r *lostAnswerRig) deliverAgain(message jetstream.RawStreamMsg) *deliveredAgain {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	reader := "legion-go-" + r.cfg.Project + "-dispatch"
	answers, err := r.js.Conn().SubscribeSync("$JS.ACK." + notificationStream + "." + reader + ".>")
	if err != nil {
		t.Fatalf("watch the acknowledgements of %s: %v", reader, err)
	}
	t.Cleanup(func() { _ = answers.Unsubscribe() })
	if err := r.js.Conn().FlushWithContext(ctx); err != nil {
		t.Fatalf("watch the acknowledgements of %s: %v", reader, err)
	}
	published, err := r.js.Publish(ctx, message.Subject, message.Data)
	if err != nil {
		t.Fatalf("publish Dispatch's notification %d on %s again: %v", message.Sequence, message.Subject, err)
	}
	copied := &deliveredAgain{t: t, seq: published.Sequence, source: message.Sequence, acked: make(chan struct{})}
	seq := strconv.FormatUint(published.Sequence, 10)
	go func() {
		for {
			answer, err := answers.NextMsgWithContext(ctx)
			if err != nil {
				return
			}
			// $JS.ACK.<stream>.<reader>.<delivery count>.<stream sequence>.<consumer sequence>.<time>.<pending>
			if tokens := strings.Split(answer.Subject, "."); len(tokens) == 9 && tokens[5] == seq && string(answer.Data) == "+ACK" {
				close(copied.acked)
				return
			}
		}
	}()
	return copied
}

func (d *deliveredAgain) within(bound time.Duration) bool {
	select {
	case <-d.acked:
		return true
	case <-time.After(bound):
		return false
	}
}

func (d *deliveredAgain) taken() {
	d.t.Helper()
	select {
	case <-d.acked:
	case <-testwait.Context(d.t).Done():
		d.t.Fatalf("the daemon did not acknowledge the copy %d of Dispatch's notification %d", d.seq, d.source)
	}
}

// superviseWrites lists the supervise rows the daemon wrote for the issue since the rig began to record them.
func (r *lostAnswerRig) superviseWrites(issue string) []string {
	t := r.t
	t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select id, coalesce(payload->>'op', ''), coalesce(payload->>'role', ''),
		coalesce(payload->>'claim', ''), coalesce(payload->>'reason', '') from outbox_written where issue = $1 and kind = 'supervise' order by id`, issue)
	if err != nil {
		t.Fatalf("read the supervise rows written for %s: %v", issue, err)
	}
	defer rows.Close()
	var written []string
	for rows.Next() {
		var id int64
		var op, role, token, reason string
		if err := rows.Scan(&id, &op, &role, &token, &reason); err != nil {
			t.Fatalf("read a supervise row written for %s: %v", issue, err)
		}
		written = append(written, fmt.Sprintf("%d %s %s %s %q", id, op, role, token, reason))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows written for %s: %v", issue, err)
	}
	return written
}

// endsWritten counts the end_session rows the daemon wrote for the issue since the rig began to record them.
func (r *lostAnswerRig) endsWritten(issue string) int {
	t := r.t
	t.Helper()
	var written int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox_written
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`, issue).Scan(&written); err != nil {
		t.Fatalf("count the end_session rows written for %s: %v", issue, err)
	}
	return written
}

func checkRetriedAnswer(t *testing.T, tries []requesterAnswer, lost lostAnswer, key string) requesterAnswer {
	t.Helper()
	if len(tries) < 2 || tries[0].err == nil {
		t.Fatalf("the requester's tries under %s = %+v, want the first answer lost", key, tries)
	}
	retried := tries[len(tries)-1]
	if retried.err != nil {
		t.Fatalf("the requester's retry under %s failed: %v", key, retried.err)
	}
	if retried.status != lost.status || !bytes.Equal(retried.body, lost.body) || retried.replayed != "?1" || retried.key != key {
		t.Fatalf("the retry under the same key reached the requester as %d %q (replayed %q, key %q), want the kept answer %d %q",
			retried.status, retried.body, retried.replayed, retried.key, lost.status, lost.body)
	}
	return retried
}

type keyedRequester struct {
	t          *testing.T
	base       string
	session    string
	client     *http.Client
	credential func(*http.Request)
}

type requesterAnswer struct {
	status   int
	replayed string
	key      string
	body     []byte
	err      error
}

func (a requesterAnswer) code() string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(a.body, &refusal)
	return refusal.Code
}

func (a requesterAnswer) settledAnswer() bool {
	if a.err != nil {
		return false
	}
	return a.status < http.StatusInternalServerError && a.status != http.StatusRequestTimeout && a.status != http.StatusTooManyRequests &&
		(a.status != http.StatusConflict || a.code() != "KEY_IN_FLIGHT")
}

type preparedRequest struct {
	q      *keyedRequester
	method string
	path   string
	key    string
	body   []byte
}

func (q *keyedRequester) prepared(method, path, key string, body any) *preparedRequest {
	q.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		q.t.Fatalf("encode %s %s: %v", method, path, err)
	}
	return &preparedRequest{q: q, method: method, path: path, key: key, body: encoded}
}

func (q *keyedRequester) status(issue, status string, seq int64, key string) *preparedRequest {
	return q.prepared(http.MethodPatch, "/api/v2/issues/"+issue, key, map[string]any{"status": status, "expected_sequence": seq})
}

func (q *keyedRequester) once(method, path, key string, body any) requesterAnswer {
	return q.prepared(method, path, key, body).once()
}

func (p *preparedRequest) once() requesterAnswer {
	t := p.q.t
	t.Helper()
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, p.method, p.q.base+p.path, bytes.NewReader(p.body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if p.key != "" {
		request.Header.Set("Idempotency-Key", p.key)
	}
	p.q.credential(request)
	response, err := p.q.client.Do(request)
	if err != nil {
		return requesterAnswer{err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return requesterAnswer{status: response.StatusCode, replayed: response.Header.Get("Idempotency-Replayed"),
		key: response.Header.Get("Idempotency-Key"), body: body, err: err}
}

func (p *preparedRequest) retry(attempts int) []requesterAnswer {
	var tries []requesterAnswer
	for range attempts {
		answer := p.once()
		tries = append(tries, answer)
		if answer.settledAnswer() {
			break
		}
	}
	return tries
}

func (q *keyedRequester) settled(p *preparedRequest) createdIssueAnswer {
	q.t.Helper()
	tries := p.retry(3)
	last := tries[len(tries)-1]
	if last.err != nil || last.status != http.StatusOK {
		q.t.Fatalf("%s %s = %d %s, %v; want 200", p.method, p.path, last.status, last.body, last.err)
	}
	return decodeIssueAnswer(q.t, last.body)
}

func (q *keyedRequester) read(issue string) createdIssueAnswer {
	q.t.Helper()
	ctx, cancel := replyContext(q.t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, q.base+"/api/v2/issues/"+url.PathEscape(issue), nil)
	if err != nil {
		q.t.Fatal(err)
	}
	q.credential(request)
	response, err := q.client.Do(request)
	if err != nil {
		q.t.Fatalf("read %s: %v", issue, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		q.t.Fatalf("read %s = %d %s, %v; want 200", issue, response.StatusCode, body, err)
	}
	return decodeIssueAnswer(q.t, body)
}

type createdIssueAnswer struct {
	Key     string `json:"key"`
	Status  string `json:"status"`
	LastSeq int64  `json:"last_seq"`
}

func decodeIssueAnswer(t *testing.T, body []byte) createdIssueAnswer {
	t.Helper()
	var issue createdIssueAnswer
	if err := json.Unmarshal(body, &issue); err != nil || issue.Key == "" {
		t.Fatalf("the answer %q names no issue: %v", body, err)
	}
	return issue
}

type keptAnswer struct {
	status    int
	committed bool
}

func keptAnswerOf(t *testing.T, database, key string) keptAnswer {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	var kept keptAnswer
	var status *int
	if err := conn.QueryRow(ctx, `select status, committed_at is not null from request_keys where idempotency_key = $1`, key).
		Scan(&status, &kept.committed); err != nil {
		t.Fatalf("read Dispatch's row of the key %s: %v", key, err)
	}
	if status != nil {
		kept.status = *status
	}
	return kept
}

type requesterEvent struct {
	ID    int64  `json:"id"`
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

func eventsBy(t *testing.T, base, token, issue, actor string, after int64) []requesterEvent {
	t.Helper()
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/issues/%s/events?after=%d&limit=200", base, url.PathEscape(issue), after), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer response.Body.Close()
	var events []requesterEvent
	if response.StatusCode != http.StatusOK {
		t.Fatalf("read the events of %s = %s", issue, response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil {
		t.Fatalf("decode the events of %s: %v", issue, err)
	}
	var by []requesterEvent
	for _, event := range events {
		if event.Seq > after && (actor == "" || event.Actor.ID == actor) {
			by = append(by, event)
		}
	}
	return by
}

type lostAnswer struct {
	status int
	body   []byte
}

type dropFirstAnswer struct {
	server   *httptest.Server
	through  *url.URL
	upstream string
	mu       sync.Mutex
	match    func(*http.Request) bool
	dropped  *lostAnswer
}

func newDropFirstAnswer(t *testing.T, upstream string) *dropFirstAnswer {
	t.Helper()
	p := &dropFirstAnswer{upstream: upstream}
	p.server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.server.Close)
	through, err := url.Parse(p.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	p.through = through
	return p
}

func (p *dropFirstAnswer) transport() http.RoundTripper {
	return &http.Transport{Proxy: http.ProxyURL(p.through), DisableKeepAlives: true}
}

func (p *dropFirstAnswer) dropNextWith(key string) {
	p.arm(func(request *http.Request) bool { return request.Header.Get("Idempotency-Key") == key })
}

func (p *dropFirstAnswer) dropNextOn(path string) {
	p.arm(func(request *http.Request) bool { return request.URL.Path == path })
}

func (p *dropFirstAnswer) arm(match func(*http.Request) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.match, p.dropped = match, nil
}

func (p *dropFirstAnswer) droppedAnswer(t *testing.T) lostAnswer {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dropped == nil {
		t.Fatal("the proxy dropped no answer")
	}
	return *p.dropped
}

func (p *dropFirstAnswer) serve(w http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	forwarded, err := http.NewRequestWithContext(request.Context(), request.Method, p.upstream+request.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	forwarded.Header = request.Header.Clone()
	forwarded.Header.Del("Accept-Encoding")
	response, err := http.DefaultTransport.RoundTrip(forwarded)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	answer, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	p.mu.Lock()
	drop := p.match != nil && p.match(request)
	if drop {
		p.match, p.dropped = nil, &lostAnswer{status: response.StatusCode, body: answer}
	}
	p.mu.Unlock()
	if drop {
		panic(http.ErrAbortHandler)
	}
	for name, values := range response.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

type childLauncher struct {
	*fake.Runtime
	t        *testing.T
	mu       sync.Mutex
	children map[string]childProcess
	ended    map[claim.Token]int
	holds    map[claim.Token]*launcherHold
}

type childProcess struct {
	token claim.Token
	cmd   *exec.Cmd
}

type launcherHold struct {
	entered chan struct{}
	enter   sync.Once
	let     chan struct{}
}

func newChildLauncher(t *testing.T) *childLauncher {
	l := &childLauncher{t: t, children: map[string]childProcess{}, ended: map[claim.Token]int{}, holds: map[claim.Token]*launcherHold{}}
	t.Cleanup(l.endAll)
	return l
}

func (l *childLauncher) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := l.Runtime.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	return loc, l.start(loc)
}

func (l *childLauncher) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := l.Runtime.Resume(ctx, prev, spec)
	if err != nil {
		return loc, err
	}
	return loc, l.start(loc)
}

func (l *childLauncher) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := l.held(ctx, loc.Claim); err != nil {
		return err
	}
	if err := l.Runtime.Stop(ctx, loc); err != nil {
		return err
	}
	l.end(loc.Claim, loc.Incarnation)
	return nil
}

func (l *childLauncher) Release(ctx context.Context, known runtime.Known) error {
	if err := l.held(ctx, known.Claim); err != nil {
		return err
	}
	if err := l.Runtime.Release(ctx, known); err != nil {
		return err
	}
	incarnation := ""
	if known.Locator != nil {
		incarnation = known.Locator.Incarnation
	}
	l.end(known.Claim, incarnation)
	return nil
}

// held keeps a shutdown of the claim at the launcher until the test lets it go.
func (l *childLauncher) held(ctx context.Context, token claim.Token) error {
	l.mu.Lock()
	hold := l.holds[token]
	l.mu.Unlock()
	if hold == nil {
		return nil
	}
	hold.enter.Do(func() { close(hold.entered) })
	select {
	case <-hold.let:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *childLauncher) holdShutdown(token claim.Token) (<-chan struct{}, func()) {
	hold := &launcherHold{entered: make(chan struct{}), let: make(chan struct{})}
	l.mu.Lock()
	l.holds[token] = hold
	l.mu.Unlock()
	let := sync.OnceFunc(func() { close(hold.let) })
	l.t.Cleanup(let)
	return hold.entered, let
}

func (l *childLauncher) start(loc runtime.Locator) error {
	cmd := exec.Command("sleep", "3600")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the child process of %s: %w", loc.Claim, err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.children[loc.Incarnation] = childProcess{token: loc.Claim, cmd: cmd}
	return nil
}

func (l *childLauncher) end(token claim.Token, incarnation string) {
	l.mu.Lock()
	var ending []childProcess
	for held, child := range l.children {
		if child.token == token && (incarnation == "" || held == incarnation) {
			ending = append(ending, child)
			delete(l.children, held)
		}
	}
	l.ended[token] += len(ending)
	l.mu.Unlock()
	for _, child := range ending {
		_ = child.cmd.Process.Kill()
		_ = child.cmd.Wait()
	}
}

func (l *childLauncher) endAll() {
	l.mu.Lock()
	children := l.children
	l.children = map[string]childProcess{}
	l.mu.Unlock()
	for _, child := range children {
		_ = child.cmd.Process.Kill()
		_ = child.cmd.Wait()
	}
}

func (l *childLauncher) alive(token claim.Token) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, child := range l.children {
		if child.token == token && child.cmd.Process.Signal(syscall.Signal(0)) == nil {
			return true
		}
	}
	return false
}

func (l *childLauncher) endedOf(token claim.Token) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ended[token]
}
