package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldCopySince is the start of the hold every telling of the hand-off's tests names, and
// heldCopySinceText that start as the telling writes it.
var heldCopySince = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)

const heldCopySinceText = "2026-12-15T02:00:00Z"

// heldCopySentenceNames names each sentence of a telling's reason, in its order, for a failure.
var heldCopySentenceNames = []string{"the held role, its issue and the hold's start", "the limit", "the hold's class",
	"the last report", "the waiting task", "the hold that goes on", "the actions that end the hold", "the read before an act"}

// heldCopySentences is the reason of a refresh-held telling of role on issue, sentence by sentence,
// as the daemon's teller words a background hold whose task delivery waits: the words every
// controller copy carries unchanged.
func heldCopySentences(role claim.Role, issue, delivery string) []string {
	return []string{
		"The plugin refresh of " + string(role) + " on " + issue + " is held since " + heldCopySinceText + ".",
		"The limit is 4h0m0s.",
		"Reason: the process reported that its background work runs.",
		"Last report: 2026-12-15T05:30:00Z, background work runs (bash, task).",
		"Task " + delivery + " (implementing) waits for the refresh.",
		"The hold continues and the work continues.",
		"To end the hold, do one of these: let the work end in the session of the role; " +
			"ask the controller to stop the role (in a turn, the stop ends the turn); " +
			"ask the controller to suspend the role and then resume it (in a turn, the suspend occurs at the end of the turn or at the stop timeout); " +
			"ask the controller to start a fresh session of the role (only when the role is not in a turn); " +
			"move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move occurs at the end of the turn).",
		"Read the state of the role before you do an action, because the hold can end before you get this notice.",
	}
}

// heldCopyTelling is the owner's refresh-held telling of role on issue in ph, whose waiting task is
// delivery, as the daemon's teller queues it.
func heldCopyTelling(role claim.Role, issue string, ph phase.Phase, delivery string) record.Notice {
	since := heldCopySince
	return record.Notice{Kind: record.RefreshHeldNotice, Role: role, Phase: ph, HeldSince: &since,
		Reason: strings.Join(heldCopySentences(role, issue, delivery), " ")}
}

// wantHeldCopy fails the test unless got, a notice the controller's role topic took, is the
// controller's copy of told: of kind refresh-held, with told's role, phase and hold's start, and
// with told's reason, each of sentences in its order and no other.
func wantHeldCopy(t *testing.T, got, told record.Notice, sentences []string) {
	t.Helper()
	if got.Kind != record.RefreshHeldNotice {
		t.Errorf("the controller's copy is of kind %q, want %q", got.Kind, record.RefreshHeldNotice)
	}
	if got.Role != told.Role {
		t.Errorf("the controller's copy names the role %q, want the held role %q", got.Role, told.Role)
	}
	if got.Phase != told.Phase {
		t.Errorf("the controller's copy names the phase %q, want %q", got.Phase, told.Phase)
	}
	if got.HeldSince == nil || !got.HeldSince.Equal(heldCopySince) {
		t.Errorf("the controller's copy names the hold's start %v, want %s", got.HeldSince, heldCopySinceText)
	}
	read := strings.SplitAfter(got.Reason, ". ")
	for i := range read {
		read[i] = strings.TrimSpace(read[i])
	}
	for i, want := range sentences {
		if i >= len(read) {
			t.Errorf("the controller's copy names no %s, want %q", heldCopySentenceNames[i], want)
			continue
		}
		if read[i] != want {
			t.Errorf("the controller's copy names %s as %q, want %q", heldCopySentenceNames[i], read[i], want)
		}
	}
	if len(read) > len(sentences) {
		t.Errorf("the controller's copy says more than the telling: %q", read[len(sentences):])
	}
}

// heldCopyListener is the Envoy listener as the hand-off's tests meet it: the holder it names for
// each role, in the state it names (holds); a publish to a topic it refuses answered with that
// refusal, at every publish (refuse) or at the next alone (refuseNext); and every other publish
// taken and recorded in order. It counts the publishes asked of each topic, taken or not.
type heldCopyListener struct {
	mu        sync.Mutex
	holders   map[string][2]string
	refusals  map[string]error
	next      map[string]error
	attempts  map[string]int
	delivered []outboxPublish
}

func newHeldCopyListener() *heldCopyListener {
	return &heldCopyListener{holders: map[string][2]string{}, refusals: map[string]error{}, next: map[string]error{}, attempts: map[string]int{}}
}

func (l *heldCopyListener) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	return "", l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (l *heldCopyListener) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, error) {
	return false, l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (l *heldCopyListener) answer(published outboxPublish) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[published.topic]++
	if err, once := l.next[published.topic]; once {
		delete(l.next, published.topic)
		return err
	}
	if err := l.refusals[published.topic]; err != nil {
		return err
	}
	l.delivered = append(l.delivered, published)
	return nil
}

// RoleHolder is the listener's answer for role: the holder and the state holds named, or none.
func (l *heldCopyListener) RoleHolder(_ context.Context, role string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	holder := l.holders[role]
	return holder[0], holder[1], nil
}

// holds makes session the holder of role in state; an empty session names no holder.
func (l *heldCopyListener) holds(role, session, state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = [2]string{session, state}
}

// refuse answers every publish to topic with err from now on; nil takes them again.
func (l *heldCopyListener) refuse(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[topic] = err
}

// refuseNext answers the next publish to topic alone with err.
func (l *heldCopyListener) refuseNext(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next[topic] = err
}

// attemptsOf is how many publishes to topic the outbox asked for, taken or not.
func (l *heldCopyListener) attemptsOf(topic string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts[topic]
}

// taken is every notice of kind a publish to topic delivered, in order.
func (l *heldCopyListener) taken(topic string, kind record.NoticeKind) []record.Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	var notices []record.Notice
	for _, published := range l.delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == topic && notice.Kind == kind {
			notices = append(notices, notice)
		}
	}
	return notices
}

// takenBy is every notice a publish to topic delivered, as "<kind>: <reason>", in order.
func (l *heldCopyListener) takenBy(topic string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var notices []string
	for _, published := range l.delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == topic {
			notices = append(notices, string(notice.Kind)+": "+notice.Reason)
		}
	}
	return notices
}

// heldCopyNoHolder is the listener's refusal of a publish to topic, which no live session holds.
func heldCopyNoHolder(topic string) error {
	return fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", topic, notify.ErrNoHolder)
}

// heldCopyOptions is how newHeldCopyRig builds its daemon: lingers is whether the tree lingers
// (noticeTree), launched is `controller: daemon`, unregistered leaves the project with no
// controller registered (otherwise ses_controller is registered and holds the controller's role
// live), noTopic gives the alert route no topic, and records wraps the outbox's record store.
type heldCopyOptions struct {
	lingers      bool
	launched     bool
	unregistered bool
	noTopic      bool
	records      func(record.Store) record.Store
}

// heldCopyRig is the tree noticeTree builds as a held role's telling meets it, an outbox over it
// at the rig's clock, which only the test moves, an alert route whose topic is a Pub/Sub stand-in
// (or that has none), and the outbox's and the route's log as JSON lines.
type heldCopyRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	records  record.Store
	listener *heldCopyListener
	topic    *pubsubStandin
	logged   bytes.Buffer
	runner   *outbox
	opts     heldCopyOptions
	clock    time.Time
}

func newHeldCopyRig(t *testing.T, opts heldCopyOptions) *heldCopyRig {
	t.Helper()
	r := &heldCopyRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		listener: newHeldCopyListener(), topic: &pubsubStandin{}, opts: opts, clock: time.Now().UTC().Truncate(time.Microsecond)}
	noticeTree(t, r.pool, r.records, opts.lingers)
	if !opts.unregistered {
		r.registerController()
	}
	records := r.records
	if opts.records != nil {
		records = opts.records(records)
	}
	r.runner = r.newRunner(records)
	r.withClaims(nil)
	return r
}

// newRunner is an outbox over the rig's store, publisher and alert route, as a daemon builds one.
func (r *heldCopyRig) newRunner(records record.Store) *outbox {
	r.t.Helper()
	log := slog.New(slog.NewJSONHandler(&r.logged, nil))
	route := alertRouteTo(r.t, &r.logged, r.topic)
	if r.opts.noTopic {
		var err error
		if route, err = alertline.NewRoute(r.ctx, log, "LEGION", ""); err != nil {
			r.t.Fatalf("NewRoute with no topic: %v", err)
		}
	}
	runner := &outbox{log: log, pool: r.pool, dispatchProject: "LEGION", records: records, notices: r.listener, project: "legion",
		now: func() time.Time { return r.clock }, controllerLaunched: r.opts.launched, alerts: route}
	if r.runner != nil {
		runner.supervisor = r.runner.supervisor
	}
	return runner
}

// registerController registers ses_controller as the project's controller and has it hold the
// controller's role live.
func (r *heldCopyRig) registerController() {
	r.t.Helper()
	registerProjectControllerAs(r.t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.listener.holds(legionController, "ses_controller", notify.StateLive)
}

// withClaims gives the outbox a supervisor of its own with a machine for each of claims, and,
// under `controller: daemon`, the launched controller's claim on ses_controller, as a restart or a
// test's change of every claim at once leaves them. Each of taken is a session another claim,
// legion-943's implementer, recorded first. It answers the claim store.
func (r *heldCopyRig) withClaims(claims []supervise.Claim, taken ...string) *outboxClaimStore {
	r.t.Helper()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	claimStore := sup.deps.Store.(*outboxClaimStore)
	holder := mustClaimToken(r.t, "LEGION-943", claim.RoleImplementer)
	for _, session := range taken {
		if _, err := claimStore.HoldSessions(r.ctx, "legion", holder, supervise.RecordedHolds(session, "")); err != nil {
			r.t.Fatalf("hold %s for %s, the claim that recorded it first: %v", session, holder, err)
		}
	}
	if r.opts.launched {
		claims = append(claims, supervise.Claim{Token: claim.ControllerToken("legion"), Role: claim.RoleController, Session: "ses_controller",
			State: supervise.StateReady})
	}
	for _, c := range claims {
		c.Project, c.Generation, c.SessionFile = "legion", 1, "/sessions/"+c.Session+".jsonl"
		if _, _, err := sup.Create(r.ctx, c, ""); err != nil {
			r.t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	r.runner.supervisor = sup
	return claimStore
}

// architectOf is issue's architect claim in state, suspended by by where it is suspended, on a
// session of its own.
func (r *heldCopyRig) architectOf(issue string, state supervise.ClaimState, by supervise.SuspendSource) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, SuspendedBy: by, Session: "ses_architect_" + strings.ToLower(issue)}
}

// queue enqueues notice on issue, due at the rig's clock, and answers its row with its id.
func (r *heldCopyRig) queue(issue string, notice record.Notice) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, issue, notice, r.clock)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		row.ID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("enqueue %s's %s row: %v", issue, notice.Kind, err)
	}
	return row
}

// runLost runs row once under a lease of its own and drops whatever the run came to, as a run
// whose finish never committed leaves it, then lifts the lease, so the next drain runs it again.
func (r *heldCopyRig) runLost(row record.OutboxRow) {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	_ = r.runner.execute(r.ctx, row)
	if _, err := r.pool.Exec(r.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		r.t.Fatalf("lift the lease of outbox row %d: %v", row.ID, err)
	}
}

// drain runs every due row of the outbox rounds times, the rig's clock two minutes on after each
// round, past the backoff of a row that waited or failed.
func (r *heldCopyRig) drain(rounds int) {
	r.t.Helper()
	for range rounds {
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("drain the outbox: %v", err)
		}
		r.clock = r.clock.Add(2 * time.Minute)
	}
}

// rowsOf is the id of each outbox row of kind whose payload is of the notice kind named, in order.
func (r *heldCopyRig) rowsOf(kind record.OutboxKind, notice record.NoticeKind) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, "select id from outbox where kind = $1 and payload->>'kind' = $2 order by id", string(kind), string(notice))
	if err != nil {
		r.t.Fatalf("read the %s rows of %s: %v", kind, notice, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the %s rows of %s: %v", kind, notice, err)
	}
	return ids
}

// tellings, copies and alerts are the owner's refresh-held rows, the controller's copies of them
// and the alerts of those copies, as the outbox holds them now.
func (r *heldCopyRig) tellings() []int64 {
	return r.rowsOf(record.OutboxKindNotice, record.RefreshHeldNotice)
}

func (r *heldCopyRig) copies() []int64 {
	return r.rowsOf(record.OutboxKindControllerNotice, record.RefreshHeldNotice)
}

func (r *heldCopyRig) alerts() []int64 {
	return r.rowsOf(record.OutboxKindControllerNotice, record.RefreshHeldAlertNotice)
}

// copiesTaken is every controller's copy of a telling the controller's role topic took.
func (r *heldCopyRig) copiesTaken() []record.Notice {
	return r.listener.taken(controllerRoleTopic, record.RefreshHeldNotice)
}

// alertsTaken is every refresh-held-alert the alert topic took, as the alert sink reads it.
func (r *heldCopyRig) alertsTaken() []map[string]string {
	_, messages := r.topic.state()
	return slices.DeleteFunc(messages, func(message map[string]string) bool {
		return !strings.HasPrefix(message["summary"], string(record.RefreshHeldAlertNotice)+" on ")
	})
}

// alertLines is every alert line of a refresh-held-alert the route wrote.
func (r *heldCopyRig) alertLines() []map[string]any {
	return slices.DeleteFunc(loggedMessages(r.t, r.logged.String(), alertline.Message), func(line map[string]any) bool {
		return line["msg"] != alertline.Message || line["kind"] != string(record.RefreshHeldAlertNotice)
	})
}

// wantNoAlert fails the test unless no refresh-held-alert was queued, written or published.
func (r *heldCopyRig) wantNoAlert() {
	r.t.Helper()
	if queued, lines, taken := r.alerts(), r.alertLines(), r.alertsTaken(); len(queued) != 0 || len(lines) != 0 || len(taken) != 0 {
		r.t.Errorf("refresh-held-alert rows %v, alert lines %v, alerts published %v; want none: a registered, live controller holds its role",
			queued, lines, taken)
	}
}

// errHeldCopyStoreRefused is the fault stand-in's refusal of a write.
var errHeldCopyStoreRefused = errors.New("the store refused the write")

// heldCopyAlertFault is the outbox's record store with the queue of a refresh-held-alert row
// refused as a store that fails the write refuses it, as many times as fails says.
type heldCopyAlertFault struct {
	record.Store
	mu    sync.Mutex
	fails int
}

func (f *heldCopyAlertFault) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if payload, err := record.DecodeOutboxPayload(row); err == nil {
		if alert, ok := payload.(record.ControllerNotice); ok && alert.Kind == record.RefreshHeldAlertNotice && f.spend() {
			return errHeldCopyStoreRefused
		}
	}
	return f.Store.Enqueue(ctx, tx, row)
}

func (f *heldCopyAlertFault) spend() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails == 0 {
		return false
	}
	f.fails--
	return true
}
