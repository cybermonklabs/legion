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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var unheardSince = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)

const unheardSinceText = "2026-12-15T02:00:00Z"

var unheardSentenceNames = []string{"the held role, its issue and the hold's start", "the limit", "the hold's class",
	"the last report", "the waiting task", "the hold that goes on", "the actions that end the hold", "the read before an act"}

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

func unheardTelling(role claim.Role, issue string, ph phase.Phase, delivery string) record.Notice {
	since := unheardSince
	return record.Notice{Kind: record.RefreshHeldNotice, Role: role, Phase: ph, HeldSince: &since,
		Reason: strings.Join(unheardSentences(role, issue, delivery), " ")}
}

func unheardCommands(held claim.Token, root bool) []string {
	commands := []string{"legion claims suspend --claim " + string(held), "legion claims resume --claim " + string(held)}
	if !root {
		commands = append(commands, "legion claims stop --claim "+string(held))
	}
	return commands
}

var operatorCommand = regexp.MustCompile("`(legion claims [a-z]+ --claim [^`]+)`")

func operatorCommands(text string) []string {
	var commands []string
	for _, match := range operatorCommand.FindAllStringSubmatch(text, -1) {
		commands = append(commands, match[1])
	}
	return commands
}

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

func (l *unheardListener) holds(role, session, state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = [2]string{session, state}
}

func (l *unheardListener) refuse(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[topic] = err
}

func (l *unheardListener) attemptsOf(topic string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts[topic]
}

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

func unheardNoHolder(topic string) error {
	return fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", topic, notify.ErrNoHolder)
}

type unheardDispatch struct {
	postingDispatch
	answers  sync.Mutex
	refusal  error
	attempts int
}

func (d *unheardDispatch) PostComment(ctx context.Context, issue, body, key string) error {
	d.answers.Lock()
	d.attempts++
	refusal := d.refusal
	d.answers.Unlock()
	if refusal != nil {
		return refusal
	}
	return d.postingDispatch.PostComment(ctx, issue, body, key)
}

func (d *unheardDispatch) NoticeBodiesSince(_ context.Context, issue string, _ time.Time) ([]dispatch.NoticeBody, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var posts []dispatch.NoticeBody
	for _, body := range d.posted[issue] {
		posts = append(posts, dispatch.NoticeBody{Event: "comment.created", Body: body})
	}
	return posts, nil
}

func (d *unheardDispatch) refuse(err error) {
	d.answers.Lock()
	defer d.answers.Unlock()
	d.refusal = err
}

func (d *unheardDispatch) postsTo(issue string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posted[issue])
}

func (d *unheardDispatch) asked() int {
	d.answers.Lock()
	defer d.answers.Unlock()
	return d.attempts
}

type unheardOptions struct {
	lingers      bool
	launched     bool
	noTopic      bool
	workerEvents bool
	records      func(record.Store) record.Store
}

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
	alertKeys  map[int64]string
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
	if r.opts.workerEvents {
		runner.queueWorkerEvent = (&workflowRuntime{records: records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent
	}
	if r.runner != nil {
		runner.supervisor = r.runner.supervisor
	}
	return runner
}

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

func (r *unheardRig) architectOf(issue string, state supervise.ClaimState, by supervise.SuspendSource) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, SuspendedBy: by, Session: "ses_architect_" + strings.ToLower(issue)}
}

func (r *unheardRig) leaveUnderOperator() {
	r.t.Helper()
	openTreeUnderOperator(r.t, r.pool)
	left := r.root
	left.Phase, left.Status = phase.Done, "backlog"
	putOutboxIssue(r.t, r.pool, r.records, left)
}

func (r *unheardRig) queueExitWakeStart(owner supervise.Claim) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, owner.Issue, exitWakeStart(owner.Tree, owner.Role, owner.Token), r.clock.Add(time.Hour)))
}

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

func (r *unheardRig) runLost(row record.OutboxRow) {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	_ = r.runner.execute(r.ctx, row)
	if _, err := r.pool.Exec(r.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		r.t.Fatalf("lift the lease of outbox row %d: %v", row.ID, err)
	}
	r.note()
}

func (r *unheardRig) leaseTelling(row record.OutboxRow) record.OutboxRow {
	r.t.Helper()
	var leased record.OutboxRow
	var claimed bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		leased, claimed, err = r.records.ClaimRow(ctx, tx, row.ID, r.clock, outboxLease)
		return err
	}); err != nil {
		r.t.Fatalf("lease telling row %d: %v", row.ID, err)
	}
	if !claimed {
		r.t.Fatalf("telling row %d was not leased", row.ID)
	}
	return leased
}

func (r *unheardRig) acceptWithLostFinish(row record.OutboxRow, told record.Notice) record.OutboxRow {
	r.t.Helper()
	var retained record.OutboxRow
	var finishes int
	r.runner.failFinish = func(finishing record.OutboxRow) error {
		if finishing.ID != row.ID {
			return nil
		}
		retained = finishing
		finishes++
		return errUnheardStoreRefused
	}
	if err := r.runner.runRow(r.ctx, row); err != nil {
		r.t.Fatalf("publish telling row %d before its finish fails: %v", row.ID, err)
	}
	r.runner.failFinish = nil
	if finishes != 1 {
		r.t.Fatalf("telling row %d reached its failed finish %d times, want once", row.ID, finishes)
	}
	var accepted bool
	if err := r.pool.QueryRow(r.ctx, `select coalesce((first_publish->>'notice_recorded')::boolean, false)
		from outbox where id = $1`, row.ID).Scan(&accepted); err != nil {
		r.t.Fatalf("read telling row %d after its failed finish: %v", row.ID, err)
	}
	if !accepted {
		r.t.Fatalf("telling row %d has no persisted accepted role notice after its successful publish", row.ID)
	}
	notices := eventsOfKind(workerLane(r.t, r.pool), "notice")
	if len(notices) != 1 || notices[0].Issue != row.Issue || notices[0].Role != "architect" ||
		notices[0].Notice != "refresh-held" || notices[0].Reason != "refresh held" || notices[0].TextSHA256 == "" {
		r.t.Fatalf("worker lane notices = %+v, want one recorded refresh-held telling of %s to its architect", notices, row.Issue)
	}
	if taken := r.listener.taken(architectTopic(r.t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		r.t.Fatalf("LEGION-1's architect took %v, want the telling once before its failed finish", taken)
	}
	r.wantNoUnheard()
	return retained
}

type unheardRouteBarrier struct {
	record.Store
	row     int64
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *unheardRouteBarrier) EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]record.OutboxRow, error) {
	rows, err := b.Store.EarlierNotices(ctx, tx, tree, id)
	if err != nil || id != b.row {
		return rows, err
	}
	close(b.entered)
	select {
	case <-b.release:
		return rows, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *unheardRouteBarrier) unblock() {
	b.once.Do(func() { close(b.release) })
}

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

func (r *unheardRig) alertKey(id int64) string {
	r.t.Helper()
	key, noted := r.alertKeys[id]
	if !noted {
		r.t.Fatalf("refresh-held-alert row %d was never noted while queued", id)
	}
	return key
}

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

func (r *unheardRig) unheardMarked(key string) bool {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source = 'refresh-held-unheard' and event_id = $1`, key).Scan(&n); err != nil {
		r.t.Fatalf("read the mark %s: %v", key, err)
	}
	return n == 1
}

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

func (r *unheardRig) alertLines() []map[string]any {
	return slices.DeleteFunc(loggedMessages(r.t, r.logged.String(), alertline.Message), func(line map[string]any) bool {
		return line["msg"] != alertline.Message || line["kind"] != string(record.RefreshHeldAlertNotice)
	})
}

type unheardWant struct {
	told      record.Notice
	sentences []string
	issue     string
	architect string
	why       string
	commands  []string
}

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

func (r *unheardRig) wantNoControllerCopy() {
	r.t.Helper()
	if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 0 {
		r.t.Errorf("%d publishes to the controller's role topic, want none: the controller gets no copy of a telling", attempts)
	}
	if copies := r.rowsOf(record.OutboxKindControllerNotice, record.RefreshHeldNotice); len(copies) != 0 {
		r.t.Errorf("refresh-held controller notice rows %v, want none", copies)
	}
}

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

var errUnheardStoreRefused = errors.New("the store refused the write")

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

func (r *unheardRig) report(row record.OutboxRow, notice record.Notice, event string) []byte {
	r.t.Helper()
	published, _ := notice.Published(row.ID)
	return (laneReport{event, "receipt_timeout", architectTopic(r.t, "LEGION-1"), noticeSummary(notice.Kind, row.Issue),
		published, notice.PublishKey(row), "ses_architect_legion-1"}).envelope(r.t)
}

func (r *unheardRig) losePublishAnswer(notice record.Notice, queued bool) record.OutboxRow {
	r.t.Helper()
	row := r.leaseTelling(r.queue("LEGION-2", notice))
	r.listener.refuse(architectTopic(r.t, "LEGION-1"), errors.New("the HTTP answer was lost"))
	if err := r.runner.execute(r.ctx, row); err == nil {
		r.t.Fatal("the lost HTTP answer did not leave a retryable notice")
	}
	if queued {
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, r.clock, "the HTTP answer was lost", nil)
		}); err != nil {
			r.t.Fatalf("leave the source queued after its lost answer: %v", err)
		}
	}
	return row
}

func (r *unheardRig) makeTellingsDue() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "update outbox set next_at = $1 where kind = 'notice' and payload->>'kind' = 'refresh-held'", r.clock); err != nil {
		r.t.Fatalf("make the telling copies due: %v", err)
	}
}

func (r *unheardRig) forgetFamilyAcceptance() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "delete from processed_events where source = 'refresh-held-accepted'"); err != nil {
		r.t.Fatalf("retain only the acceptance that the pre-upgrade row records: %v", err)
	}
}

func (r *unheardRig) databaseBlockedBy(blocker int32) bool {
	r.t.Helper()
	if blocker == 0 {
		return false
	}
	var blocked bool
	if err := r.pool.QueryRow(r.ctx, `select exists(select 1 from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&blocked); err != nil {
		r.t.Fatalf("read whether backend %d holds the telling's database barrier: %v", blocker, err)
	}
	return blocked
}

type unheardFenceObserver struct {
	record.Store
	holder atomic.Int32
}

func (o *unheardFenceObserver) Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == "refresh-held-terminal" {
		o.holder.Store(int32(tx.Conn().PgConn().PID()))
	}
	return o.Store.Processed(ctx, tx, source, eventID)
}

type unheardPublishBarrier struct {
	*unheardListener
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *unheardPublishBarrier) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	close(b.entered)
	select {
	case <-b.release:
		return b.unheardListener.Publish(ctx, topic, message, payload, key)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (b *unheardPublishBarrier) unblock() {
	b.once.Do(func() { close(b.release) })
}

type unheardFallbackBarrier struct {
	record.Store
	holder  atomic.Int32
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *unheardFallbackBarrier) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindDispatchMessage {
		b.holder.Store(int32(tx.Conn().PgConn().PID()))
		close(b.entered)
		select {
		case <-b.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.Store.Enqueue(ctx, tx, row)
}

func (b *unheardFallbackBarrier) unblock() {
	b.once.Do(func() { close(b.release) })
}
