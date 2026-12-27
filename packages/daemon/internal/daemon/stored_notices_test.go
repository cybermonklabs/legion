package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type storedNoticeCase struct{ name, subject, id, stored string }

func expiredNotice() storedNoticeCase {
	return storedNoticeCase{"expired", "notifications.envoy.kept.daemon.INFRA.legion-infra-infra-12-architect", "a-stored-notice-of-row-41",
		`{"original_topic":"notifications.role.INFRA.legion-infra-infra-12-architect","event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21041","reason":"expired",` +
			`"payload_summary":"design-approved on INFRA-12","payload":"{\"kind\":\"design-approved\",\"version\":3}","dedupe_key":"legion-outbox:41","source":"agent","source_session":""}`}
}

func refusedNotice() storedNoticeCase {
	return storedNoticeCase{"refused", "notifications.envoy.kept.daemon.INFRA.legion-infra-infra-12-architect", "a-stored-notice-of-row-49",
		`{"original_topic":"notifications.role.INFRA.legion-infra-infra-12-architect","event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21049","reason":"recipient_refused",` +
			`"recipient_session":"ses_infra_architect","payload_summary":"design-approved on INFRA-12","payload":"{\"kind\":\"design-approved\",\"version\":3}",` +
			`"dedupe_key":"legion-outbox:49","source":"agent","source_session":""}`}
}

func (c storedNoticeCase) body(t *testing.T) listenerwire.RoleLaneException {
	t.Helper()
	var body listenerwire.RoleLaneException
	if err := json.Unmarshal([]byte(c.stored), &body); err != nil {
		t.Fatalf("decode the body of %s: %v", c.name, err)
	}
	return body
}

func (c storedNoticeCase) with(t *testing.T, name, id string, edit func(*listenerwire.RoleLaneException)) storedNoticeCase {
	t.Helper()
	body := c.body(t)
	edit(&body)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", name, err)
	}
	c.name, c.id, c.stored = name, id, string(encoded)
	return c
}

const storedNoticeProject = "INFRA"

type storedNoticeRig struct {
	t      *testing.T
	pool   *store.Pool
	claims *store.Store
	sup    *supervisor
	url    string
	admin  jetstream.JetStream
	stream jetstream.Stream
	runner *outbox
	spec   intake.ConsumerSpec
	logs   *syncBuffer
	clock  time.Time
}

func newStoredNoticeRig(t *testing.T) *storedNoticeRig {
	t.Helper()
	return newStoredNoticeRigWithin(t, testwait.Remaining(t))
}

func newStoredNoticeRigWithin(t *testing.T, ackWait time.Duration) *storedNoticeRig {
	t.Helper()
	url := workflowNATS(t)
	admin, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatalf("open JetStream as the publisher: %v", err)
	}
	stream, err := admin.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	testdb.RequireUnderBazel(t)
	claims := testpg.CloneStore(t, "legion_outbox_test")
	sup, _ := newOutboxSupervisor(t, "infra", t.TempDir())
	sup.store = claims
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	r := &storedNoticeRig{t: t, pool: claims.Pool(), claims: claims, sup: sup, url: url, admin: admin, stream: stream, logs: logs, clock: time.Now()}
	if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: storedArchitect(t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12",
		Role: claim.RoleArchitect, State: supervise.StateWorking, Session: "ses_infra_architect"}); err != nil {
		t.Fatalf("create the architect claim of INFRA-12: %v", err)
	}
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: storedNoticeProject, project: "infra", records: record.NewStore(),
		supervisor: sup, now: func() time.Time { return r.clock }}
	r.spec = intake.ConsumerSpec{Project: storedNoticeProject, AckWait: ackWait, NakDelay: 25 * time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the stored notices' daemon"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the stored notices' daemon")}
	first := r.connect()
	js, err := jetstream.New(first)
	if err != nil {
		t.Fatalf("open the first boot's JetStream: %v", err)
	}
	if _, err := intake.OpenConsumers(t.Context(), js, r.pool, r.spec); err != nil {
		t.Fatalf("the first boot's OpenConsumers: %v", err)
	}
	first.Close()
	return r
}

func (r *storedNoticeRig) handler() intake.Handler {
	return storedNotices{w: &workflowRuntime{outbox: r.runner}}
}

func storedArchitect(t *testing.T, issue string) claim.Token {
	t.Helper()
	token, err := claim.NewToken("infra", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of %s: %v", issue, err)
	}
	return token
}

func storedArchitectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + storedNoticeProject + "." + string(storedArchitect(t, issue))
}

func (r *storedNoticeRig) connect() *nats.Conn {
	r.t.Helper()
	return testnats.Connect(r.t, r.url)
}

func (r *storedNoticeRig) run(conn *nats.Conn, handlers ...intake.Handler) (done <-chan error, stop func()) {
	r.t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		r.t.Fatalf("open the daemon's JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(r.t.Context(), js, r.pool, r.spec)
	if err != nil {
		r.t.Fatalf("OpenConsumers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		ended <- consumers.Run(ctx, handlers...)
		close(finished)
	}()
	stop = func() {
		cancel()
		<-finished
	}
	r.t.Cleanup(stop)
	return ended, stop
}

func (r *storedNoticeRig) publish(c storedNoticeCase) uint64 {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(r.t))
	defer cancel()
	ack, err := r.admin.PublishMsg(ctx, &nats.Msg{Subject: c.subject, Header: nats.Header{jetstream.MsgIDHeader: []string{c.id}}, Data: []byte(c.stored)})
	if err != nil || ack.Duplicate {
		r.t.Fatalf("store the notice %s: %+v, %v; want it stored once", c.name, ack, err)
	}
	return ack.Sequence
}

func (r *storedNoticeRig) keptConsumer() string {
	return "legion-go-" + storedNoticeProject + "-kept"
}

func (r *storedNoticeRig) keptInfo() *jetstream.ConsumerInfo {
	r.t.Helper()
	consumer, err := r.stream.Consumer(r.t.Context(), r.keptConsumer())
	if err != nil {
		r.t.Fatalf("read %s: %v", r.keptConsumer(), err)
	}
	info, err := consumer.Info(r.t.Context())
	if err != nil {
		r.t.Fatalf("read %s's info: %v", r.keptConsumer(), err)
	}
	return info
}

func (r *storedNoticeRig) acknowledged(last uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledging every stored notice through stream sequence %d", r.keptConsumer(), last), func() bool {
		info := r.keptInfo()
		return info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
}

func (r *storedNoticeRig) acknowledgedOrDeliveredAgain(last uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledging every stored notice through stream sequence %d or delivering one again", r.keptConsumer(), last), func() bool {
		info := r.keptInfo()
		return info.NumRedelivered > 0 || info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
}

func (r *storedNoticeRig) lines() []map[string]any {
	r.t.Helper()
	return jsonLogLines(r.t, r.logs.String())
}

func jsonLogLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range bytes.SplitSeq([]byte(text), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(line, &fields); err != nil {
			t.Fatalf("read the log line %s: %v", line, err)
		}
		lines = append(lines, fields)
	}
	return lines
}

func (r *storedNoticeRig) keyed(level, key string) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(r.lines(), func(line map[string]any) bool { return line["level"] != level || line["key"] != key })
}

func (r *storedNoticeRig) copiesOf(row int64) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.t.Context(), "select count(*) from outbox where kind = 'notice' and (payload->>'resend_of')::bigint = $1", row).Scan(&n); err != nil {
		r.t.Fatalf("count the copies of outbox row %d: %v", row, err)
	}
	return n
}

func (r *storedNoticeRig) queued() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.t.Context(), "select count(*) from outbox").Scan(&n); err != nil {
		r.t.Fatalf("count the outbox's rows: %v", err)
	}
	return n
}

func (r *storedNoticeRig) processed() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), "select event_id from processed_events where source = $1 order by event_id", intake.KeptNoticeSource)
	if err != nil {
		r.t.Fatalf("read the processed stored notices: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the processed stored notices: %v", err)
	}
	return ids
}

func (r *storedNoticeRig) givenUp() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.t.Context(), "select count(*) from intake_failures where consumer = $1", r.keptConsumer()).Scan(&n); err != nil {
		r.t.Fatalf("count the kept durable's failure records: %v", err)
	}
	return n
}

func rowOf(t *testing.T, c storedNoticeCase) int64 {
	t.Helper()
	row, _, _, ok := record.ParseOutboxKey(c.body(t).DedupeKey)
	if !ok {
		t.Fatalf("%s names no outbox row by its dedupe key %q", c.name, c.body(t).DedupeKey)
	}
	return row
}

// A stored notice of a message to an architect that expired, or that the session it reached refused,
// ends that notice as the last copy of a re-hold ends (endNotice): no copy, and one warning that
// names the issue and the reason. A catch-up that ends so hands over the decision it named: the
// decision stays kept, and one new catch-up of the tree names it. Each notice is acknowledged once
// its effect commits, none is given up, and each id is marked processed under the stored notices'
// source.
func TestTheDaemonEndsAnExpiredOrARefusedNotice(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	putOutboxIssue(t, r.pool, r.runner.records, record.Issue{Key: "INFRA-12", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: storedNoticeProject, Tree: "INFRA-12", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	r.runner.engine = workflow.New(r.runner.records, workflow.Config{Project: "infra", Repositories: testRepositories, Clock: func() time.Time { return r.clock }},
		quietLogger(), workflowtest.Core)
	const ask = "dispatch://INFRA-12/ask/ask-1"
	kept := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	keepDecision(t, r.pool, r.runner.records, "INFRA-12", ask, kept)
	catchUp, err := json.Marshal(record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of INFRA-12", CatchUp: &record.CatchUp{
		Generation: 1, Launch: 1, Decided: "a person decided on the tree", Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ask, At: kept}}}}})
	if err != nil {
		t.Fatalf("encode the catch-up: %v", err)
	}
	expired, refused := expiredNotice(), refusedNotice()
	named := expired.with(t, "an expired catch-up that names a kept decision", "a-stored-notice-of-row-50", func(body *listenerwire.RoleLaneException) {
		body.PayloadSummary, body.Payload, body.DedupeKey = "catch-up on INFRA-12", string(catchUp), "legion-outbox:50"
	})
	cases := []storedNoticeCase{expired, refused, named}
	var last uint64
	var ids []string
	for _, c := range cases {
		last = r.publish(c)
		ids = append(ids, c.id)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	for _, c := range cases {
		row, body := rowOf(t, c), c.body(t)
		if copies := r.copiesOf(row); copies != 0 {
			t.Errorf("%s queued %d copies, want none", c.name, copies)
		}
		if warnings := r.keyed("WARN", body.DedupeKey); len(warnings) != 1 || warnings[0]["reason"] != body.Reason ||
			warnings[0]["issue"] != "INFRA-12" || warnings[0]["notice"] != c.id {
			t.Errorf("%s wrote the warnings %v, want one naming the issue INFRA-12, the reason %s and the notice %s", c.name, warnings, body.Reason, c.id)
		}
	}
	if owed := keptDecisions(t, r.pool, r.runner.records, "INFRA-12"); len(owed) != 1 || owed[0].Ref != ask {
		t.Errorf("the decisions still kept once the catch-up that named %s expired are %+v, want that one", ask, owed)
	}
	if naming := catchUpsNaming(t, r.pool, "INFRA-12", rowOf(t, named), ask); len(naming) != 1 || namingRef(naming) != 1 {
		t.Errorf("the catch-ups queued once the one that named %s expired name it: %v, want one new catch-up that does", ask, naming)
	}
	if queued := r.queued(); queued != 1 {
		t.Errorf("the outbox holds %d rows, want the new catch-up alone", queued)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the stored notices marked processed are %q, want each id, %q", got, ids)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the stored notices, want none", n)
	}
}

// A stored notice of a reason this daemon does not know, a later writer's, is logged once with its
// reason and its original message's dedupe key, and does nothing else: no copy, no end, no give-up.
// Its fact commits, so its message is acknowledged, and the known notice stored after it on the
// same durable proceeds and ends as an expired notice does.
func TestTheDaemonLogsAndAcksAnUnknownReasonOnTheStoredSubject(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	expired := expiredNotice()
	later := expired.with(t, "a later writer's reason", "a-stored-notice-of-row-71",
		func(body *listenerwire.RoleLaneException) {
			body.Reason, body.DedupeKey = "a_later_reason", "legion-outbox:71"
		})
	r.publish(later)
	last := r.publish(expired)
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	if info := r.keptInfo(); info.Delivered.Consumer != 2 {
		t.Errorf("%s made %d deliveries of the 2 notices, want each acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer)
	}
	logged := slices.DeleteFunc(r.lines(), func(line map[string]any) bool { return line["reason"] != "a_later_reason" })
	if len(logged) != 1 || logged[0]["key"] != "legion-outbox:71" || logged[0]["notice"] != later.id {
		t.Errorf("the notice of a later reason wrote %v, want one line naming its reason, its dedupe key and its id", logged)
	}
	if queued := r.queued(); queued != 0 {
		t.Errorf("the outbox holds %d rows, want none", queued)
	}
	if warnings := r.keyed("WARN", "legion-outbox:41"); len(warnings) != 1 || warnings[0]["reason"] != "expired" {
		t.Errorf("the expired notice stored after it wrote the warnings %v, want its one end", warnings)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values([]string{later.id, expired.id}))) {
		t.Errorf("the stored notices marked processed are %q, want both", got)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the stored notices, want none", n)
	}
}

type loseTheAcknowledgement struct{ afterCommit func() }

func (h loseTheAcknowledgement) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.KeptNotice); ok {
		pg.OnCommit(ctx, h.afterCommit)
	}
	return intake.Result{}, nil
}

// The daemon applies each stored notice once by the whole id its Nats-Msg-Id header carries. The
// fact of an expired notice commits its end and marks its id processed, and the daemon stops before
// its acknowledgement reaches the server. A restarted daemon is delivered the same notice, under
// the same id, after the acknowledgement window, finds the id processed and drops it as already
// applied, and the notice is acknowledged: one warning in all. A second notice of the same message,
// whose id differs from the first one's in its last character alone, is a notice of its own and
// ends again.
func TestTheDaemonAppliesAStoredExpiryNoticeOnce(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRigWithin(t, time.Second)
	first := expiredNotice()
	again := first
	again.id = first.id[:len(first.id)-1] + "2"
	key := first.body(t).DedupeKey
	endedTimes := func(when string, want int) {
		t.Helper()
		if warnings := r.keyed("WARN", key); len(warnings) != want {
			t.Errorf("%s the warnings of the notice's end are %v, want %d", when, warnings, want)
		}
		if queued := r.queued(); queued != 0 {
			t.Errorf("%s the outbox holds %d rows, want none", when, queued)
		}
	}

	seq := r.publish(first)
	conn := r.connect()
	committed, closed, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(ended) })
	go func() {
		select {
		case <-committed:
		case <-ended:
		}
		conn.Close()
		close(closed)
	}()
	done, _ := r.run(conn, r.handler(), loseTheAcknowledgement{afterCommit: sync.OnceFunc(func() {
		close(committed)
		<-closed
	})})
	if err := testwait.Receive(t, "the daemon's consumers ending as its connection closes after the notice's commit", done); err == nil {
		t.Fatal("the consumers whose connection closed ended with no error")
	}
	if got := r.processed(); !slices.Equal(got, []string{first.id}) {
		t.Fatalf("after the notice's commit the processed ids are %q, want its id %q", got, first.id)
	}
	endedTimes("before the restart", 1)
	if info := r.keptInfo(); info.AckFloor.Stream >= seq {
		t.Fatalf("the notice's acknowledgement reached the server (floor %d at sequence %d), want it lost with the connection", info.AckFloor.Stream, seq)
	}

	r.run(r.connect(), r.handler())
	r.acknowledged(seq)
	endedTimes("after the second delivery", 1)
	if dropped := slices.DeleteFunc(r.lines(), func(line map[string]any) bool {
		delivered, _ := line["delivered"].(float64)
		return line["source"] != intake.KeptNoticeSource || line["event_id"] != first.id || delivered < 2
	}); len(dropped) == 0 {
		t.Error("no line dropped the notice's second delivery as applied under its id, want one")
	}

	r.acknowledged(r.publish(again))
	endedTimes("after a notice whose id differs in its last character", 2)
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values([]string{first.id, again.id}))) {
		t.Errorf("the stored notices marked processed are %q, want both ids whole, %q and %q", got, first.id, again.id)
	}
}

// A stored notice of a reason this daemon does not know, about a message its outbox sent to the
// project's controller, not to an architect, is not one the daemon settles (exceptionNotice
// declines it at its role check), and its reason is no end or refusal the daemon could warn of
// (unsettledOwnSend). It is applied as a fact, so its id is marked processed and its
// message is acknowledged at its first delivery; it writes no line, queues no copy and leaves no
// give-up record.
func TestTheDaemonAcknowledgesAStoredControllerNoticeWithNoLine(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	controller := notify.RoleTopicPrefix + storedNoticeProject + "." + string(claim.ControllerToken("infra"))
	c := expiredNotice().with(t, "a controller notice of a later writer's reason", "a-stored-notice-of-row-82",
		func(body *listenerwire.RoleLaneException) {
			body.OriginalTopic, body.DedupeKey, body.Reason = controller, "legion-outbox:82", "a_later_reason"
		})
	last := r.publish(c)
	r.run(r.connect(), r.handler())
	r.acknowledgedOrDeliveredAgain(last)

	if info := r.keptInfo(); info.Delivered.Consumer != 1 {
		t.Errorf("%s delivered the controller notice again %d times, want it acknowledged at its first delivery", r.keptConsumer(), int64(info.Delivered.Consumer)-1)
	}
	body := c.body(t)
	for _, line := range r.lines() {
		for _, value := range line {
			if text := fmt.Sprint(value); strings.Contains(text, c.id) || strings.Contains(text, body.DedupeKey) ||
				strings.Contains(text, body.OriginalTopic) {
				t.Errorf("%s wrote the line %v, want none", c.name, line)
				break
			}
		}
	}
	if queued := r.queued(); queued != 0 {
		t.Errorf("the outbox holds %d rows, want none", queued)
	}
	if got := r.processed(); !slices.Equal(got, []string{c.id}) {
		t.Errorf("the stored notices marked processed are %q, want its id %q", got, c.id)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the controller notice, want none", n)
	}
}

func (r *storedNoticeRig) keptBack(key, interval string) {
	r.t.Helper()
	if err := store.KeepPublishedNoticeKey(r.t.Context(), r.pool, key); err != nil {
		r.t.Fatalf("keep the published notice key %s: %v", key, err)
	}
	moved, err := r.pool.Exec(r.t.Context(), `update processed_events set processed_at = processed_at - $2::interval
		where source = 'outbox-notice-published' and event_id = $1`, key, interval)
	if err != nil || moved.RowsAffected() != 1 {
		r.t.Fatalf("UNKNOWN: moved %d kept keys %s back (%v), want the one key %s", moved.RowsAffected(), interval, err, key)
	}
}

// The role service keeps a message for 72 hours, so a notice of its end can reach the daemon later
// than 72 hours after the daemon published it. A stored notice of a workspace no-reader notice
// whose key the outbox kept 100 hours, or 167 hours, before it arrives is this daemon's own: it
// ends the daemon's record of that read, which only a notice whose key is found does. The outbox
// keeps another notice's key after it, as it does before each publish, and that keep's sweep of
// old keys leaves it. A notice that went out again after the listener refused it once, under a key
// that counts the refusal, ends the record in the same way.
func TestTheDaemonEndsANoticeWhoseKeyWasKept100HoursAgo(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct{ hours, refusals int }{{hours: 100}, {hours: 167}, {hours: 1, refusals: 1}} {
		t.Run(fmt.Sprintf("kept %d hours ago after %d refusals", kept.hours, kept.refusals), func(t *testing.T) {
			t.Parallel()
			r := newStoredNoticeRig(t)
			putOutboxIssue(t, r.pool, r.runner.records, record.Issue{Key: "INFRA-12", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: storedNoticeProject, Tree: "INFRA-12", Title: "Root", Phase: phase.Done, Generation: 1, Status: "done"})
			const reason = "The daemon keeps the pod pod-a of INFRA-12. No path of the pod can read its workspace."
			architect := mustOutboxRow(t, "INFRA-12", record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}, r.clock)
			controller := mustOutboxRow(t, "INFRA-12", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}, r.clock)
			if told, err := r.claims.DeclineLeftPodClose(t.Context(), "infra", "INFRA-12", store.IdleReleaseDecline{At: r.clock, Role: claim.RoleArchitect,
				Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
					Evidence:   []string{"architect: the shim refused workspace-work in a response frame"},
					Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
					Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}}); err != nil || !told {
				t.Fatalf("record the read of pod-a = %t, %v; want its two notices queued", told, err)
			}
			var row int64
			if err := r.pool.QueryRow(t.Context(), "select architect_outbox_id from workspace_no_reader_observations").Scan(&row); err != nil {
				t.Fatalf("read the architect's row of the record: %v", err)
			}
			key := record.AfterRefusals(record.OutboxPublishKey(row, r.clock.Add(-time.Duration(kept.hours+1)*time.Hour)), kept.refusals)
			r.keptBack(key, fmt.Sprintf("%d hours", kept.hours))
			if err := store.KeepPublishedNoticeKey(t.Context(), r.pool, record.OutboxPublishKey(row+100, r.clock)); err != nil {
				t.Fatalf("keep the next notice's key: %v", err)
			}
			last := r.publish(expiredNotice().with(t, "an expired no-reader notice", "a-stored-notice-of-a-no-reader-row", func(body *listenerwire.RoleLaneException) {
				body.PayloadSummary, body.Payload, body.DedupeKey = string(record.WorkspaceNoReaderNotice)+" on INFRA-12", string(architect.Payload), key
			}))
			r.run(r.connect(), r.handler())
			r.acknowledged(last)

			var outcome *string
			if err := r.pool.QueryRow(t.Context(), "select architect_outcome from workspace_no_reader_observations where architect_outbox_id = $1", row).Scan(&outcome); err != nil {
				t.Fatalf("read the architect's end of the record: %v", err)
			}
			if want := "not delivered: its stored notice ended it (expired)"; outcome == nil {
				t.Errorf("the record has no end for the architect, want %q", want)
			} else if *outcome != want {
				t.Errorf("the record's end for the architect is %q, want %q", *outcome, want)
			}
			if copies := r.copiesOf(row); copies != 0 {
				t.Errorf("the notice queued %d copies, want none", copies)
			}
		})
	}
}

// A stored notice of an end or a refusal about a send of this daemon's own that it does not settle
// applies nothing: an architect's notice whose key is past its retention, an answer of the answer
// loop, an update ask, and the outbox's notices to the controller. Each writes one warning line
// naming its dedupe key, its reason and its lane, and the issue and kind where its summary names
// them as the outbox's notices do. A notice of a key of no send of this daemon's writes nothing.
// Every fact commits, so each notice is acknowledged at its first delivery, and the intake keeps no
// failure record.
func TestAStoredNoticeOfTheDaemonsOwnSendThatItDoesNotSettleWarnsOnce(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	expired := expiredNotice()
	controller := notify.RoleTopicPrefix + storedNoticeProject + "." + string(claim.ControllerToken("infra"))
	architect, err := claim.NewToken("infra", "INFRA-12", claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of INFRA-12: %v", err)
	}
	pastRetention := record.OutboxPublishKey(92, r.clock.Add(-8*24*time.Hour-time.Hour))
	r.keptBack(pastRetention, "8 days")
	rows := []struct {
		c          storedNoticeCase
		warns      bool
		issueNamed bool
	}{
		{expired.with(t, "expired, an architect's notice whose key was kept 8 days ago", "a-stored-notice-of-row-92",
			func(body *listenerwire.RoleLaneException) { body.DedupeKey = pastRetention }), true, true},
		{expired.with(t, "expired, an answer of the answer loop", "a-stored-notice-of-row-93",
			func(body *listenerwire.RoleLaneException) {
				body.DedupeKey, body.PayloadSummary, body.Payload = "legion-answer:q_infra_12", "an answer to your question", `{"answer":"yes"}`
			}), true, false},
		{expired.with(t, "expired, an update ask", "a-stored-notice-of-row-94",
			func(body *listenerwire.RoleLaneException) {
				body.DedupeKey, body.PayloadSummary, body.Payload = record.UpdateAskKey(architect, 94, r.clock), "an update ask", `{"round":"r1"}`
			}), true, false},
		{expired.with(t, "expired, an outbox notice to the controller", "a-stored-notice-of-row-81",
			func(body *listenerwire.RoleLaneException) {
				body.OriginalTopic, body.DedupeKey = controller, "legion-outbox:81"
			}), true, true},
		{expired.with(t, "refused, an outbox notice to the controller", "a-stored-notice-of-row-83",
			func(body *listenerwire.RoleLaneException) {
				body.OriginalTopic, body.DedupeKey, body.Reason = controller, record.OutboxPublishKey(83, r.clock), storedRecipientRefused
			}), true, true},
		{expired.with(t, "expired, a key of no send of this daemon's", "a-stored-notice-of-row-95",
			func(body *listenerwire.RoleLaneException) { body.DedupeKey = "dispatch-comment:01a26a0e-0095" }), false, false},
	}
	var last uint64
	var ids []string
	for _, row := range rows {
		last = r.publish(row.c)
		ids = append(ids, row.c.id)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	if info := r.keptInfo(); info.Delivered.Consumer != uint64(len(rows)) {
		t.Errorf("%s made %d deliveries of the %d notices, want each acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer, len(rows))
	}
	for _, row := range rows {
		body := row.c.body(t)
		named := slices.DeleteFunc(r.lines(), func(line map[string]any) bool {
			return line["key"] != body.DedupeKey && line["notice"] != row.c.id
		})
		if !row.warns {
			if len(named) != 0 {
				t.Errorf("%s wrote the lines %v, want none", row.c.name, named)
			}
			continue
		}
		kind, issue, _ := parseNoticeSummary(body.PayloadSummary)
		if len(named) != 1 || named[0]["level"] != "WARN" || named[0]["key"] != body.DedupeKey || named[0]["reason"] != body.Reason ||
			named[0]["lane"] != body.OriginalTopic {
			t.Errorf("%s wrote the lines %v, want one warning naming its key %s, its reason %s and its lane %s", row.c.name, named, body.DedupeKey, body.Reason, body.OriginalTopic)
			continue
		}
		if gotIssue, gotKind := named[0]["issue"], named[0]["kind"]; row.issueNamed && (gotIssue != issue || gotKind != string(kind)) ||
			!row.issueNamed && (gotIssue != nil || gotKind != nil) {
			t.Errorf("%s's warning names the issue %v and the kind %v, want them named (%t) as its summary %q names them", row.c.name, gotIssue, gotKind, row.issueNamed, body.PayloadSummary)
		}
	}
	if queued := r.queued(); queued != 0 {
		t.Errorf("the outbox holds %d rows, want none", queued)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the stored notices marked processed are %q, want each id, %q", got, ids)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the notices, want none", n)
	}
}
