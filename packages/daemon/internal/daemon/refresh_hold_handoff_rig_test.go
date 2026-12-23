package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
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

// unheardSince is the start of the hold every telling of these tests names, and unheardSinceText
// that start as the telling writes it.
var unheardSince = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)

const unheardSinceText = "2026-12-15T02:00:00Z"

// unheardSentenceNames names each sentence of a telling's reason, in its order, for a failure.
var unheardSentenceNames = []string{"the held role, its issue and the hold's start", "the limit", "the hold's class",
	"the last report", "the waiting task", "the hold that goes on", "the actions that end the hold", "the read before an act"}

// unheardSentences is the reason of a refresh-held telling of role on issue, sentence by sentence,
// as the daemon's teller words a background hold whose task delivery waits: the words the message
// and the alert of a telling its owner did not take carry unchanged.
func unheardSentences(role claim.Role, issue, delivery string) []string {
	return []string{
		"The plugin refresh of " + string(role) + " on " + issue + " is held since " + unheardSinceText + ".",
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

// unheardTelling is the owner's refresh-held telling of role on issue in ph, whose waiting task is
// delivery, as the daemon's teller queues it.
func unheardTelling(role claim.Role, issue string, ph phase.Phase, delivery string) record.Notice {
	since := unheardSince
	return record.Notice{Kind: record.RefreshHeldNotice, Role: role, Phase: ph, HeldSince: &since,
		Reason: strings.Join(unheardSentences(role, issue, delivery), " ")}
}

// unheardCommands is each operator's command that ends the hold of held, as these tests write
// them: the suspend, then the resume, and the stop, except for a tree's root architect (root),
// whose stop the daemon refuses from any caller.
func unheardCommands(held claim.Token, root bool) []string {
	commands := []string{"legion claims suspend --claim " + string(held), "legion claims resume --claim " + string(held)}
	if !root {
		commands = append(commands, "legion claims stop --claim "+string(held))
	}
	return commands
}

// operatorCommand is one `legion claims` command a text names, in backquotes.
var operatorCommand = regexp.MustCompile("`(legion claims [a-z]+ --claim [^`]+)`")

// operatorCommands is each `legion claims` command text names, in its order.
func operatorCommands(text string) []string {
	var commands []string
	for _, match := range operatorCommand.FindAllStringSubmatch(text, -1) {
		commands = append(commands, match[1])
	}
	return commands
}

// wantReasonSentences fails the test unless reason, what names in failures, is sentences, each in
// its order and no other.
func wantReasonSentences(t *testing.T, what, reason string, sentences []string) {
	t.Helper()
	read := strings.SplitAfter(reason, ". ")
	for i := range read {
		read[i] = strings.TrimSpace(read[i])
	}
	for i, want := range sentences {
		if i >= len(read) {
			t.Errorf("%s names no %s, want %q", what, unheardSentenceNames[i], want)
			continue
		}
		if read[i] != want {
			t.Errorf("%s names %s as %q, want %q", what, unheardSentenceNames[i], read[i], want)
		}
	}
	if len(read) > len(sentences) {
		t.Errorf("%s says more than the telling: %q", what, read[len(sentences):])
	}
}

// unheardListener is the Envoy listener as these tests meet it: the holder it names for each role,
// in the state it names (holds); a publish to a topic it refuses answered with that refusal, at
// every publish (refuse); and every other publish taken and recorded in order. It counts the
// publishes asked of each topic, taken or not.
type unheardListener struct {
	mu        sync.Mutex
	holders   map[string][2]string
	refusals  map[string]error
	attempts  map[string]int
	delivered []outboxPublish
}

func newUnheardListener() *unheardListener {
	return &unheardListener{holders: map[string][2]string{}, refusals: map[string]error{}, attempts: map[string]int{}}
}

func (l *unheardListener) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	return "", l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (l *unheardListener) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, string, error) {
	return false, "", l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (l *unheardListener) answer(published outboxPublish) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[published.topic]++
	if err := l.refusals[published.topic]; err != nil {
		return err
	}
	l.delivered = append(l.delivered, published)
	return nil
}

// RoleHolder is the listener's answer for role: the holder and the state holds named, or none.
func (l *unheardListener) RoleHolder(_ context.Context, role string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	holder := l.holders[role]
	return holder[0], holder[1], nil
}

// holds makes session the holder of role in state; an empty session names no holder.
func (l *unheardListener) holds(role, session, state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = [2]string{session, state}
}

// refuse answers every publish to topic with err from now on; nil takes them again.
func (l *unheardListener) refuse(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[topic] = err
}

// attemptsOf is how many publishes to topic the outbox asked for, taken or not.
func (l *unheardListener) attemptsOf(topic string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts[topic]
}

// taken is every notice of kind a publish to topic delivered, in order.
func (l *unheardListener) taken(topic string, kind record.NoticeKind) []record.Notice {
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
func (l *unheardListener) takenBy(topic string) []string {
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

// unheardNoHolder is the listener's refusal of a publish to topic, which no live session holds.
func unheardNoHolder(topic string) error {
	return fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", topic, notify.ErrNoHolder)
}

// unheardDispatch is Dispatch as these tests meet it: each message a post gives it, kept by issue
// and read back by the outbox's marker read, and every post refused with refusal while one is set.
// It counts the posts asked of it, taken or not.
type unheardDispatch struct {
	postingDispatch
	answers  sync.Mutex
	refusal  error
	attempts int
}

func (d *unheardDispatch) PostMessage(ctx context.Context, issue, body, key string) error {
	d.answers.Lock()
	d.attempts++
	refusal := d.refusal
	d.answers.Unlock()
	if refusal != nil {
		return refusal
	}
	return d.postingDispatch.PostMessage(ctx, issue, body, key)
}

func (d *unheardDispatch) MessageBodiesSince(_ context.Context, issue string, _ time.Time) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posted[issue]), nil
}

// refuse answers every post with err from now on; nil takes them again.
func (d *unheardDispatch) refuse(err error) {
	d.answers.Lock()
	defer d.answers.Unlock()
	d.refusal = err
}

// postsTo is every message Dispatch took on issue, in order.
func (d *unheardDispatch) postsTo(issue string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posted[issue])
}

// asked is how many posts the outbox asked of Dispatch, taken or not.
func (d *unheardDispatch) asked() int {
	d.answers.Lock()
	defer d.answers.Unlock()
	return d.attempts
}

// unheardOptions is how newUnheardRig builds its daemon: lingers is whether the tree lingers
// (noticeTree), launched is `controller: daemon`, noTopic gives the alert route no topic, and records
// wraps the outbox's record store. A registered controller session holds the controller's role
// live in every rig, so a controller that could take a copy of a telling is there to take it.
type unheardOptions struct {
	lingers  bool
	launched bool
	noTopic  bool
	records  func(record.Store) record.Store
}

// unheardRig is the tree noticeTree builds as a held role's telling meets it, with its root's
// record as noticeTree wrote it, an outbox over it at the rig's clock, which only the test moves,
// a Dispatch stand-in, an alert route whose topic is a Pub/Sub stand-in (or that has none), and
// the outbox's and the route's log as JSON lines. It notes the id of each message and alert row it
// finds queued before each run (note), by issue.
type unheardRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	root       record.Issue
	records    record.Store
	listener   *unheardListener
	dispatch   *unheardDispatch
	topic      *pubsubStandin
	logged     bytes.Buffer
	runner     *outbox
	opts       unheardOptions
	clock      time.Time
	messageIDs map[string][]int64
	alertIDs   map[string][]int64
	// alertKeys is the alert route's key of each refresh-held-alert row noted, by its id: the row's
	// id and created_at (controllerNotice), read while the row is queued, since its finish deletes it.
	alertKeys map[int64]string
}

func newUnheardRig(t *testing.T, opts unheardOptions) *unheardRig {
	t.Helper()
	r := &unheardRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		listener: newUnheardListener(), dispatch: &unheardDispatch{postingDispatch: postingDispatch{t: t}}, topic: &pubsubStandin{},
		opts: opts, clock: time.Now().UTC().Truncate(time.Microsecond), messageIDs: map[string][]int64{}, alertIDs: map[string][]int64{},
		alertKeys: map[int64]string{}}
	r.root = noticeTree(t, r.pool, r.records, opts.lingers)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.listener.holds(legionController, "ses_controller", notify.StateLive)
	records := r.records
	if opts.records != nil {
		records = opts.records(records)
	}
	r.runner = r.newRunner(records)
	r.withClaims(nil)
	return r
}

// newRunner is an outbox over the rig's store, publisher, Dispatch and alert route, as a daemon
// builds one; a second runner over the same store is a restarted daemon's.
func (r *unheardRig) newRunner(records record.Store) *outbox {
	r.t.Helper()
	log := slog.New(slog.NewJSONHandler(&r.logged, nil))
	route := alertRouteTo(r.t, &r.logged, r.topic)
	if r.opts.noTopic {
		var err error
		if route, err = alertline.NewRoute(r.ctx, log, "LEGION", ""); err != nil {
			r.t.Fatalf("NewRoute with no topic: %v", err)
		}
	}
	runner := &outbox{log: log, pool: r.pool, dispatchProject: "LEGION", records: records, notices: r.listener, dispatch: r.dispatch,
		project: "legion", now: func() time.Time { return r.clock }, controllerLaunched: r.opts.launched, alerts: route}
	if r.runner != nil {
		runner.supervisor = r.runner.supervisor
	}
	return runner
}

// withClaims gives the outbox a supervisor of its own with a machine for each of claims, and,
// under `controller: daemon`, the launched controller's claim on ses_controller, as a restart or a
// test's change of every claim at once leaves them.
func (r *unheardRig) withClaims(claims []supervise.Claim) {
	r.t.Helper()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	if r.opts.launched {
		claims = append(claims, supervise.Claim{Token: claim.ControllerToken("legion"), Role: claim.RoleController, Session: "ses_controller",
			State: supervise.StateReady})
	}
	for _, c := range claims {
		c.Project, c.Generation, c.SessionFile = "legion", 1, "/sessions/"+c.Session+".jsonl"
		if _, _, _, err := sup.Create(r.ctx, c, ""); err != nil {
			r.t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	r.runner.supervisor = sup
}

// architectOf is issue's architect claim in state, suspended by by where it is suspended, on a
// session of its own.
func (r *unheardRig) architectOf(issue string, state supervise.ClaimState, by supervise.SuspendSource) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, SuspendedBy: by, Session: "ses_architect_" + strings.ToLower(issue)}
}

// leaveUnderOperator records the rig's root as it stands once it left the workflow while the
// operator runs a tree under its key (workflow's leaveUnderOperator): the operator's lifecycle of
// the tree open, and the root's phase done at the status of the move, with no linger, since that
// leave takes none.
func (r *unheardRig) leaveUnderOperator() {
	r.t.Helper()
	openTreeUnderOperator(r.t, r.pool)
	left := r.root
	left.Phase, left.Status = phase.Done, "backlog"
	putOutboxIssue(r.t, r.pool, r.records, left)
}

// queueExitWakeStart queues the start a wake of a role message queues for the root's architect its
// own exit suspended (workflow's listenerWakeExited), due an hour on, so no drain of these tests
// runs it and the delivery's wake meets it queued (store.StartQueuedTx): as a start does that the
// rule refuses at each run, and so stays queued.
func (r *unheardRig) queueExitWakeStart(owner supervise.Claim) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, owner.Issue, exitWakeStart(owner.Tree, owner.Role, owner.Token), r.clock.Add(time.Hour)))
}

// queue enqueues notice on issue, due at the rig's clock, and answers its row with its id.
func (r *unheardRig) queue(issue string, notice record.Notice) record.OutboxRow {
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
func (r *unheardRig) runLost(row record.OutboxRow) {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	_ = r.runner.execute(r.ctx, row)
	if _, err := r.pool.Exec(r.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		r.t.Fatalf("lift the lease of outbox row %d: %v", row.ID, err)
	}
	r.note()
}

// drain runs every due row of the outbox rounds times, the rig's clock two minutes on after each
// round, past the backoff of a row that waited or failed.
func (r *unheardRig) drain(rounds int) {
	r.t.Helper()
	for range rounds {
		r.note()
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("drain the outbox: %v", err)
		}
		r.clock = r.clock.Add(2 * time.Minute)
	}
	r.note()
}

// note records the id of each Dispatch message row and refresh-held-alert row the outbox holds now
// that the rig has not noted yet, by its issue, and each alert row's key (alertKeys).
func (r *unheardRig) note() {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, created_at from outbox
		where kind = $1 or (kind = $2 and payload->>'kind' = $3) order by id`,
		string(record.OutboxKindDispatchMessage), string(record.OutboxKindControllerNotice), string(record.RefreshHeldAlertNotice))
	if err != nil {
		r.t.Fatalf("read the message and alert rows: %v", err)
	}
	type queued struct {
		id        int64
		kind      string
		issue     string
		createdAt time.Time
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queued, error) {
		var q queued
		return q, row.Scan(&q.id, &q.kind, &q.issue, &q.createdAt)
	})
	if err != nil {
		r.t.Fatalf("read the message and alert rows: %v", err)
	}
	for _, q := range found {
		ids := r.alertIDs
		if q.kind == string(record.OutboxKindDispatchMessage) {
			ids = r.messageIDs
		} else {
			r.alertKeys[q.id] = fmt.Sprintf("outbox/%d/%d", q.id, q.createdAt.UnixMicro())
		}
		if !slices.Contains(ids[q.issue], q.id) {
			ids[q.issue] = append(ids[q.issue], q.id)
		}
	}
}

// alertKey is the alert route's key of the refresh-held-alert row id that note recorded.
func (r *unheardRig) alertKey(id int64) string {
	r.t.Helper()
	key, noted := r.alertKeys[id]
	if !noted {
		r.t.Fatalf("refresh-held-alert row %d was never noted while queued", id)
	}
	return key
}

// rowsOf is the id of each outbox row of kind whose payload is of the notice kind named, in order.
func (r *unheardRig) rowsOf(kind record.OutboxKind, notice record.NoticeKind) []int64 {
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

// tellings and alerts are the owner's refresh-held rows and the refresh-held-alert rows, as the
// outbox holds them now; messages the Dispatch message rows.
func (r *unheardRig) tellings() []int64 {
	return r.rowsOf(record.OutboxKindNotice, record.RefreshHeldNotice)
}

func (r *unheardRig) alerts() []int64 {
	return r.rowsOf(record.OutboxKindControllerNotice, record.RefreshHeldAlertNotice)
}

func (r *unheardRig) messages() []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, "select id from outbox where kind = $1 order by id", string(record.OutboxKindDispatchMessage))
	if err != nil {
		r.t.Fatalf("read the message rows: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the message rows: %v", err)
	}
	return ids
}

// unheardMarked says whether processed_events holds the once-only mark of the message and the
// alert of the telling published under key.
func (r *unheardRig) unheardMarked(key string) bool {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source = 'refresh-held-unheard' and event_id = $1`, key).Scan(&n); err != nil {
		r.t.Fatalf("read the mark %s: %v", key, err)
	}
	return n == 1
}

// alertsTaken is every refresh-held-alert the alert topic took, as the alert sink reads it, and
// alertsOn those of issue.
func (r *unheardRig) alertsTaken() []map[string]string {
	_, messages := r.topic.state()
	return slices.DeleteFunc(messages, func(message map[string]string) bool {
		return !strings.HasPrefix(message["summary"], string(record.RefreshHeldAlertNotice)+" on ")
	})
}

func (r *unheardRig) alertsOn(issue string) []map[string]string {
	return slices.DeleteFunc(r.alertsTaken(), func(message map[string]string) bool {
		return !strings.HasPrefix(message["summary"], string(record.RefreshHeldAlertNotice)+" on "+issue+", ")
	})
}

// alertLines is every alert line of a refresh-held-alert the route wrote.
func (r *unheardRig) alertLines() []map[string]any {
	return slices.DeleteFunc(loggedMessages(r.t, r.logged.String(), alertline.Message), func(line map[string]any) bool {
		return line["msg"] != alertline.Message || line["kind"] != string(record.RefreshHeldAlertNotice)
	})
}

// unheardWant is what the message and the alert of one telling its owner did not take must say:
// the telling (told, whose reason is sentences), the issue it is on, the issue of the architect
// that did not take it ("" for none), why it did not, and the operator's commands that end the hold.
type unheardWant struct {
	told      record.Notice
	sentences []string
	issue     string
	architect string
	why       string
	commands  []string
}

// wantUnheard fails the test unless want's telling was written on its issue as one Dispatch
// message, which Dispatch took once with the marker of its row, and was alerted once: the route
// took one alert of its issue, with the summary that names the held role, the issue and the hold's
// start, and the key of its row. The words of both are wantUnheardWords'.
func (r *unheardRig) wantUnheard(want unheardWant) {
	r.t.Helper()
	messages := r.messageIDs[want.issue]
	if len(messages) != 1 {
		r.t.Fatalf("Dispatch message rows %v were queued on %s, want one", messages, want.issue)
	}
	posts := r.dispatch.postsTo(want.issue)
	if len(posts) != 1 {
		r.t.Fatalf("Dispatch took %d messages on %s, want one: %q", len(posts), want.issue, posts)
	}
	body, marked := strings.CutSuffix(posts[0], "\n\n"+record.MessageMarker(messages[0]))
	if !marked {
		r.t.Errorf("the message on %s is %q, want it to end in the marker of its row %d", want.issue, posts[0], messages[0])
	}
	r.wantUnheardWords("the message on "+want.issue, body, want)

	alerts := r.alertIDs[want.issue]
	if len(alerts) != 1 {
		r.t.Fatalf("refresh-held-alert rows %v were queued on %s, want one", alerts, want.issue)
	}
	taken := r.alertsOn(want.issue)
	if len(taken) != 1 {
		r.t.Fatalf("the alert topic took %d refresh-held-alerts of %s, want one: %v", len(taken), want.issue, r.alertsTaken())
	}
	for key, value := range map[string]string{"key": "legion/LEGION/" + r.alertKey(alerts[0]),
		"summary": "refresh-held-alert on " + want.issue + ", role " + string(want.told.Role) + ": " + unheardSinceText} {
		if taken[0][key] != value {
			r.t.Errorf("the alert's %s is %q, want %q", key, taken[0][key], value)
		}
	}
	words, _, _ := strings.Cut(taken[0]["instructions"], "\nnotice: ")
	r.wantUnheardWords("the alert of "+want.issue, words, want)
}

// wantUnheardWords fails the test unless words, the text what names, is want's telling's reason,
// sentence by sentence, then the sentence that the architect did not take it and why, then the
// operator's commands that end the hold, each in its order and no other.
func (r *unheardRig) wantUnheardWords(what, words string, want unheardWant) {
	r.t.Helper()
	paragraphs := strings.Split(words, "\n\n")
	if len(paragraphs) < 3 {
		r.t.Errorf("%s is %q, want the telling, then why its owner did not take it, then the operator's commands", what, words)
		return
	}
	wantReasonSentences(r.t, what, paragraphs[0], want.sentences)
	took := "No architect that owns this issue took this notice. Reason: " + want.why + "."
	if want.architect != "" {
		took = "The architect that owns this issue (" + string(mustClaimToken(r.t, want.architect, claim.RoleArchitect)) +
			") did not take this notice. Reason: " + want.why + "."
	}
	if paragraphs[1] != took {
		r.t.Errorf("%s says why its owner did not take it as %q, want %q", what, paragraphs[1], took)
	}
	if got := operatorCommands(strings.Join(paragraphs[2:], "\n\n")); !slices.Equal(got, want.commands) {
		r.t.Errorf("%s names the operator's commands %q, want %q", what, got, want.commands)
	}
}

// wantNoControllerCopy fails the test where the controller was given anything of a telling: a
// publish to its role topic, or a refresh-held controller notice row.
func (r *unheardRig) wantNoControllerCopy() {
	r.t.Helper()
	if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 0 {
		r.t.Errorf("%d publishes to the controller's role topic, want none: the controller gets no copy of a telling", attempts)
	}
	if copies := r.rowsOf(record.OutboxKindControllerNotice, record.RefreshHeldNotice); len(copies) != 0 {
		r.t.Errorf("refresh-held controller notice rows %v, want none", copies)
	}
}

// wantNoUnheard fails the test where a message or an alert of a telling was queued, posted, written
// or published.
func (r *unheardRig) wantNoUnheard() {
	r.t.Helper()
	r.note()
	var messages, alerts []int64
	for _, ids := range r.messageIDs {
		messages = append(messages, ids...)
	}
	for _, ids := range r.alertIDs {
		alerts = append(alerts, ids...)
	}
	if len(messages) != 0 || r.dispatch.asked() != 0 {
		r.t.Errorf("Dispatch message rows %v and %d posts, want none", messages, r.dispatch.asked())
	}
	if lines, taken := r.alertLines(), r.alertsTaken(); len(alerts) != 0 || len(lines) != 0 || len(taken) != 0 {
		r.t.Errorf("refresh-held-alert rows %v, alert lines %v and alerts published %v; want none", alerts, lines, taken)
	}
}

// errUnheardStoreRefused is the fault stand-in's refusal of a write.
var errUnheardStoreRefused = errors.New("the store refused the write")

// unheardWriteFault is the outbox's record store with the queue of a row refused as a store that
// fails the write refuses it, as many times as fails says: a Dispatch message row where message, a
// refresh-held-alert row otherwise.
type unheardWriteFault struct {
	record.Store
	message bool
	mu      sync.Mutex
	fails   int
}

func (f *unheardWriteFault) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if payload, err := record.DecodeOutboxPayload(row); err == nil {
		_, isMessage := payload.(record.MessagePost)
		alert, isAlert := payload.(record.ControllerNotice)
		if ((f.message && isMessage) || (!f.message && isAlert && alert.Kind == record.RefreshHeldAlertNotice)) && f.spend() {
			return errUnheardStoreRefused
		}
	}
	return f.Store.Enqueue(ctx, tx, row)
}

func (f *unheardWriteFault) spend() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails == 0 {
		return false
	}
	f.fails--
	return true
}
