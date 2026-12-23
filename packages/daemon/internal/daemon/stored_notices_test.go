package daemon

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestTheDaemonQueuesACopyForALostNoticeAndEndsAnExpiredOne, TestTheDaemonLogsAndAcksAnUnknownReasonOnTheStoredSubject, TestTheDaemonReadStateDoesNotChangeNoticeOutcome, TestTheDaemonAppliesAStoredExpiryNoticeOnce, TestTheDaemonAcknowledgesAStoredControllerNoticeWithNoLine, TestTheDaemonQueuesTheCopyOfALostNoticeWhoseKeyWasKept100HoursAgo, TestAStoredNoticeOfTheDaemonsOwnSendThatItDoesNotSettleWarnsOnce, TestAStoredLostNoticeReadsItsArchitectInsideItsFact and TestAStoredLostNoticeOfANegativeCountOfCopiesEndsWithOneWarning publish the notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (storedNoticeNamed, os.ReadFile, ../../../contracts/fixtures/role-notices)

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// storedNoticeFixture is the producer-written fixture of the notices Envoy stores for a project's
// daemon, which envoy's internal/bus TestWriteTheKeptDaemonNoticeFixture writes from
// bus.KeptDaemonSubject and bus.KeptDaemonNotice: notices of the INFRA project's outbox rows to the
// architect of INFRA-12.
const storedNoticeFixture = "../../../contracts/fixtures/role-notices/daemon.json"

// storedNoticeCase is one notice of storedNoticeFixture: the subject Envoy stores it on, the
// complete id its Nats-Msg-Id header carries, and its body as the producer encoded it. Facts names
// the controlled facts a recovered notice stands for, "" for the others.
type storedNoticeCase struct {
	Name      string `json:"name"`
	Facts     string `json:"facts"`
	Subject   string `json:"subject"`
	NatsMsgID string `json:"nats_msg_id"`
	Body      string `json:"body"`
}

// storedNoticeNamed is the notice of storedNoticeFixture named name.
func storedNoticeNamed(t *testing.T, name string) storedNoticeCase {
	t.Helper()
	raw, err := os.ReadFile(storedNoticeFixture)
	if err != nil {
		t.Fatalf("read %s: %v", storedNoticeFixture, err)
	}
	var fixture struct {
		Cases []storedNoticeCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", storedNoticeFixture, err)
	}
	for _, c := range fixture.Cases {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("%s holds no notice named %q", storedNoticeFixture, name)
	return storedNoticeCase{}
}

// body is c's body as the reader decodes it.
func (c storedNoticeCase) body(t *testing.T) listenerwire.RoleLaneException {
	t.Helper()
	var body listenerwire.RoleLaneException
	if err := json.Unmarshal([]byte(c.Body), &body); err != nil {
		t.Fatalf("decode the body of %s: %v", c.Name, err)
	}
	return body
}

// with is c under the complete id id with its body changed by edit, for a notice the producer's
// fixture does not hold: the subject and every field edit leaves are the producer's.
func (c storedNoticeCase) with(t *testing.T, name, id string, edit func(*listenerwire.RoleLaneException)) storedNoticeCase {
	t.Helper()
	body := c.body(t)
	edit(&body)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", name, err)
	}
	c.Name, c.NatsMsgID, c.Body = name, id, string(encoded)
	return c
}

// storedNoticeProject is the fixture's project, whose key its subjects name and whose token its
// roles carry.
const storedNoticeProject = "INFRA"

// storedNoticeRig is the daemon of storedNoticeProject reading its stored notices: its intake's
// consumers on a real NATS server's notification stream, applying each fact on the outbox's own
// Postgres, and the workflow's handler of stored notices (storedNotices) settling each through that
// outbox, whose clock stands still. The claim supervisor reads a claim it holds no machine of from
// the store on that same pool, claims, as the daemon's does. The architect of INFRA-12 holds its
// role, live and ready on its session; the architect of INFRA-13 has no claim. The rig's log, the
// intake's and the outbox's, is JSON, read back by its fields.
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
	// The window is a hang guard, not the subject. Rows count the kept durable's deliveries
	// (Delivered.Consumer) to say a notice was acknowledged at its first delivery, and a delivery
	// they would count comes either from the nak of a handling that failed, after NakDelay, which
	// is what they catch, or from the window lapsing before an acknowledgement reaches the server,
	// which is the broker's. The window is testwait.Remaining (testwait.DefaultSpan unless the
	// binary's deadline is nearer), so that lapse needs the whole of it to pass first: a handling
	// of these rows' notices took 214.5 ms at its largest over 144 handlings on a shared runner of
	// 2 CPUs, and an acknowledgement's measured trip was 516.8 ms at its largest, both far below
	// it. The progress keeper reports nothing: it ticks at a third of the window (spec.AckWait/3
	// in consume.go), long after each handling ends.
	return newStoredNoticeRigWithin(t, testwait.Remaining(t))
}

// newStoredNoticeRigWithin is newStoredNoticeRig whose consumers' acknowledgement window is
// ackWait, for a row whose notice comes back to a restarted daemon only once the window of its
// first delivery lapses. Such a row counts no delivery and no line each delivery writes, such as
// the line dropping one as already applied: a short window lets the server make a message due
// again before a slow acknowledgement reaches it.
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
	if _, _, _, err := sup.Create(t.Context(), supervise.Claim{Token: storedArchitect(t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12",
		Role: claim.RoleArchitect, State: supervise.StateWorking, Session: "ses_infra_architect"}, ""); err != nil {
		t.Fatalf("create the architect claim of INFRA-12: %v", err)
	}
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: storedNoticeProject, project: "infra", records: record.NewStore(),
		supervisor: sup, now: func() time.Time { return r.clock }}
	r.spec = intake.ConsumerSpec{Project: storedNoticeProject, AckWait: ackWait, NakDelay: 25 * time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the stored notices' daemon"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the stored notices' daemon")}
	// The daemon's first boot creates its durables, each starting at the next message, before any
	// notice is stored: a durable created after a notice would never be delivered it.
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

// handler is the workflow's handler of stored notices, with the rig's outbox attached.
func (r *storedNoticeRig) handler() intake.Handler {
	return storedNotices{w: &workflowRuntime{outbox: r.runner}}
}

// storedArchitect is the token of issue's architect in storedNoticeProject.
func storedArchitect(t *testing.T, issue string) claim.Token {
	t.Helper()
	token, err := claim.NewToken("infra", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of %s: %v", issue, err)
	}
	return token
}

// storedArchitectTopic is the role topic of issue's architect, in the form that names
// storedNoticeProject.
func storedArchitectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + storedNoticeProject + "." + string(storedArchitect(t, issue))
}

// connect is a connection of the daemon's own to the rig's server, as a boot opens one.
func (r *storedNoticeRig) connect() *nats.Conn {
	r.t.Helper()
	return testnats.Connect(r.t, r.url)
}

// run opens the daemon's consumers on conn, as its boot does, and runs them with handlers. done
// answers Run's end, and stop ends it and waits for that.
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

// publish stores c as Envoy stores a notice, on its subject under its complete id, and answers the
// stream's sequence of it.
func (r *storedNoticeRig) publish(c storedNoticeCase) uint64 {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(r.t))
	defer cancel()
	ack, err := r.admin.PublishMsg(ctx, &nats.Msg{Subject: c.Subject, Header: nats.Header{jetstream.MsgIDHeader: []string{c.NatsMsgID}}, Data: []byte(c.Body)})
	if err != nil || ack.Duplicate {
		r.t.Fatalf("store the notice %s: %+v, %v; want it stored once", c.Name, ack, err)
	}
	return ack.Sequence
}

// keptConsumer is the name of the rig's durable on its stored notices.
func (r *storedNoticeRig) keptConsumer() string {
	return "legion-go-" + storedNoticeProject + "-kept"
}

// keptInfo is the server's reading of the rig's kept durable.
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

// acknowledged waits until the kept durable has acknowledged every notice up to stream sequence
// last, with none left to deliver or to acknowledge.
func (r *storedNoticeRig) acknowledged(last uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledging every stored notice through stream sequence %d", r.keptConsumer(), last), func() bool {
		info := r.keptInfo()
		return info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
}

// acknowledgedOrDeliveredAgain is acknowledged that also ends once the kept durable delivers a
// notice again, as it does one whose handling failed, so such a notice fails the test at its
// redelivery rather than at the test's deadline.
func (r *storedNoticeRig) acknowledgedOrDeliveredAgain(last uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledging every stored notice through stream sequence %d or delivering one again", r.keptConsumer(), last), func() bool {
		info := r.keptInfo()
		return info.NumRedelivered > 0 || info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
}

// lines is every line of the rig's log, each as its fields.
func (r *storedNoticeRig) lines() []map[string]any {
	r.t.Helper()
	return jsonLogLines(r.t, r.logs.String())
}

// jsonLogLines is every line of text, a log slog's JSON handler wrote, each as its fields.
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

// keyed is the lines at level whose dedupe key is key.
func (r *storedNoticeRig) keyed(level, key string) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(r.lines(), func(line map[string]any) bool { return line["level"] != level || line["key"] != key })
}

// storedCopy is a copy the outbox queued of a notice: its issue, its notice, the row it copies and
// how long after the rig's clock it is due.
type storedCopy struct {
	issue  string
	notice record.Notice
	of     int64
	due    time.Duration
}

// copies is every notice row the outbox holds, each read strictly, as the outbox reads its rows.
func (r *storedNoticeRig) copies() []storedCopy {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), "select issue, payload::text, next_at from outbox where kind = 'notice' order by id")
	if err != nil {
		r.t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var copies []storedCopy
	for rows.Next() {
		var issue, payload string
		var nextAt time.Time
		if err := rows.Scan(&issue, &payload, &nextAt); err != nil {
			r.t.Fatalf("scan a notice row: %v", err)
		}
		decoder := json.NewDecoder(strings.NewReader(payload))
		decoder.DisallowUnknownFields()
		var notice record.Notice
		if err := decoder.Decode(&notice); err != nil {
			r.t.Fatalf("the queued notice %s does not decode strictly: %v", payload, err)
		}
		copies = append(copies, storedCopy{issue: issue, notice: notice, of: notice.ResendOf, due: nextAt.Sub(r.clock.Truncate(time.Microsecond))})
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the notice rows: %v", err)
	}
	return copies
}

// copiesOf is the copies of outbox row row.
func (r *storedNoticeRig) copiesOf(row int64) []storedCopy {
	r.t.Helper()
	return slices.DeleteFunc(r.copies(), func(c storedCopy) bool { return c.of != row })
}

// processed is the complete ids the store marks processed under the stored notices' source.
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

// givenUp is how many records the intake keeps of the kept durable's messages it failed to handle.
func (r *storedNoticeRig) givenUp() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.t.Context(), "select count(*) from intake_failures where consumer = $1", r.keptConsumer()).Scan(&n); err != nil {
		r.t.Fatalf("count the kept durable's failure records: %v", err)
	}
	return n
}

// readStateOf is the read state a log line names: its value and true, or false for a line that
// names none.
func readStateOf(line map[string]any) (string, bool) {
	value, ok := line["read_state"].(string)
	return value, ok
}

// rowOf is the outbox row c's body names by its dedupe key.
func rowOf(t *testing.T, c storedNoticeCase) int64 {
	t.Helper()
	row, _, ok := record.ParseOutboxKey(c.body(t).DedupeKey)
	if !ok {
		t.Fatalf("%s names no outbox row by its dedupe key %q", c.Name, c.body(t).DedupeKey)
	}
	return row
}

// The daemon applies a stored notice by its reason: a notice that its message was lost is queued
// again as a forward that failed is (reholdNotice): one copy of the row, counted as one re-send,
// due at once while its architect has said it is ready and after the first re-send delay while
// the architect has no claim, with the line of the copy at info. A notice that its message expired,
// or that the session it reached refused it, ends as the last copy of a re-hold ends (endNotice):
// no copy, and one warning line. Each is acknowledged once its effect commits, and none is given
// up. Each complete id is marked processed under the stored notices' source.
func TestTheDaemonQueuesACopyForALostNoticeAndEndsAnExpiredOne(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	expired, lost, refused := storedNoticeNamed(t, "expired"), storedNoticeNamed(t, "lost"), storedNoticeNamed(t, "recipient-refused")
	unclaimed := lost.with(t, "lost to an architect with no claim", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000061:5d3b7f9a1c2e4068",
		func(body *listenerwire.RoleLaneException) {
			body.OriginalTopic, body.PayloadSummary, body.DedupeKey = "notifications.role.INFRA.legion-infra-infra-13-architect", "design-approved on INFRA-13", "legion-outbox:61"
		})
	cases := []storedNoticeCase{expired, lost, refused, unclaimed}
	var last uint64
	for _, c := range cases {
		last = r.publish(c)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	for _, c := range []storedNoticeCase{expired, refused} {
		row, reason := rowOf(t, c), c.body(t).Reason
		key := record.OutboxKey(row)
		if copies := r.copiesOf(row); len(copies) != 0 {
			t.Errorf("the %s notice queued %+v, want no copy", reason, copies)
		}
		if warnings := r.keyed("WARN", key); len(warnings) != 1 || warnings[0]["reason"] != reason || warnings[0]["resends"] != float64(0) {
			t.Errorf("the %s notice wrote the warnings %v, want one naming the reason %s", reason, warnings, reason)
		}
		if reheld := r.keyed("INFO", key); len(reheld) != 0 {
			t.Errorf("the %s notice wrote the lines %v, want no copy's", reason, reheld)
		}
	}
	for _, row := range []struct {
		c     storedNoticeCase
		issue string
		due   time.Duration
	}{
		{lost, "INFRA-12", 0},
		{unclaimed, "INFRA-13", noticeReholdDelays[0]},
	} {
		number := rowOf(t, row.c)
		key := record.OutboxKey(number)
		want := storedCopy{issue: row.issue, notice: record.Notice{Kind: "design-approved", Version: 3, Resends: 1, ResendOf: number}, of: number, due: row.due}
		if copies := r.copiesOf(number); len(copies) != 1 || !reflect.DeepEqual(copies[0], want) {
			t.Errorf("%s queued %+v, want one copy %+v", row.c.Name, copies, want)
		}
		if reheld := r.keyed("INFO", key); len(reheld) != 1 || reheld[0]["reason"] != "lost" {
			t.Errorf("%s wrote the lines %v, want one naming its copy and the reason lost", row.c.Name, reheld)
		}
		if warnings := r.keyed("WARN", key); len(warnings) != 0 {
			t.Errorf("%s wrote the warnings %v, want none: its notice is queued again", row.c.Name, warnings)
		}
	}
	var ids []string
	for _, c := range cases {
		ids = append(ids, c.NatsMsgID)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the stored notices marked processed are %q, want each complete id, %q", got, ids)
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
	expired := storedNoticeNamed(t, "expired")
	later := expired.with(t, "a later writer's reason", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000071:9e2c4a6b8d0f1357",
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
	if len(logged) != 1 || logged[0]["key"] != "legion-outbox:71" || logged[0]["notice"] != later.NatsMsgID {
		t.Errorf("the notice of a later reason wrote %v, want one line naming its reason, its dedupe key and its id", logged)
	}
	if copies := r.copies(); len(copies) != 0 {
		t.Errorf("queued %+v, want no copy", copies)
	}
	if warnings := r.keyed("WARN", "legion-outbox:41"); len(warnings) != 1 || warnings[0]["reason"] != "expired" {
		t.Errorf("the expired notice stored after it wrote the warnings %v, want its one end", warnings)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values([]string{later.NatsMsgID, expired.NatsMsgID}))) {
		t.Errorf("the stored notices marked processed are %q, want both", got)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the stored notices, want none", n)
	}
}

// storedOutcome is what a stored notice did, read back by its outbox row: its copies, each as its
// issue, its notice without the row it copies and when it is due, and its warning and info lines.
type storedOutcome struct {
	copies   []storedCopy
	warnings int
	reheld   int
}

// The read state a stored notice carries never selects its outcome. Of otherwise equal notices,
// each its own outbox row, an expired notice with the read state absent, unknown, a value this
// daemon does not know, the empty string and a value holding a NUL, and the unknown-state notices
// of a recovered unsettled admission and a rebuilt orphan, each ends: no copy, one warning line. A
// lost notice of each of the same forms is queued again: one copy, due at once, and one info line.
// The notice the copy carries is the original strict one, with no read state inside it. Each
// outcome's line names the read state as the producer wrote it, a present empty string included
// and a NUL kept as a NUL, and none where it wrote none.
func TestTheDaemonReadStateDoesNotChangeNoticeOutcome(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	forms := []string{"", "-read-state-unknown", "-read-state-unfamiliar", "-read-state-empty", "-recovered-unsettled", "-rebuilt-orphan"}
	holdingANUL := map[string]struct{ id, key string }{
		"expired": {"role-expired:01a26a0e-7c41-7d2f-9b8e-000000000066:9f1b3d5a7c0e2486", "legion-outbox:66"},
		"lost":    {"role-expired:01a26a0e-7c41-7d2f-9b8e-000000000067:2b4d6f8a0c1e3579", "legion-outbox:67"},
	}
	var last uint64
	byReason := map[string][]storedNoticeCase{}
	for _, reason := range []string{"expired", "lost"} {
		for _, form := range forms {
			c := storedNoticeNamed(t, reason+form)
			byReason[reason] = append(byReason[reason], c)
			last = r.publish(c)
		}
		named := holdingANUL[reason]
		c := storedNoticeNamed(t, reason).with(t, reason+", its read state holding a NUL", named.id, func(body *listenerwire.RoleLaneException) {
			state := "a\x00b"
			body.DedupeKey, body.ReadState = named.key, &state
		})
		byReason[reason] = append(byReason[reason], c)
		last = r.publish(c)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	outcomeOf := func(c storedNoticeCase) storedOutcome {
		t.Helper()
		row := rowOf(t, c)
		key := record.OutboxKey(row)
		outcome := storedOutcome{warnings: len(r.keyed("WARN", key)), reheld: len(r.keyed("INFO", key))}
		for _, copied := range r.copiesOf(row) {
			copied.notice.ResendOf, copied.of = 0, 0
			outcome.copies = append(outcome.copies, copied)
		}
		written := c.body(t).ReadState
		for _, line := range slices.Concat(r.keyed("WARN", key), r.keyed("INFO", key)) {
			if state, named := readStateOf(line); named != (written != nil) || named && state != *written {
				t.Errorf("%s's line %v names the read state %q (%t), want it as the producer wrote it, %v", c.Name, line, state, named, written)
			}
		}
		return outcome
	}
	wants := map[string]storedOutcome{
		"expired": {warnings: 1},
		"lost":    {copies: []storedCopy{{issue: "INFRA-12", notice: record.Notice{Kind: "design-approved", Version: 3, Resends: 1}}}, reheld: 1},
	}
	for reason, cases := range byReason {
		for _, c := range cases {
			if got := outcomeOf(c); !reflect.DeepEqual(got, wants[reason]) {
				t.Errorf("%s did %+v, want what every %s notice does whatever its read state, %+v", c.Name, got, reason, wants[reason])
			}
		}
	}
}

// loseTheAcknowledgement is a handler that closes conn once a stored notice's fact commits, as a
// daemon that stops between its commit and its acknowledgement does: the effect is in the store,
// and the acknowledgement never reaches the server.
type loseTheAcknowledgement struct{ conn *nats.Conn }

func (h loseTheAcknowledgement) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.KeptNotice); ok {
		pg.OnCommit(ctx, h.conn.Close)
	}
	return intake.Result{}, nil
}

// The daemon applies each stored notice once by the complete id its Nats-Msg-Id header carries.
// For an expired notice with the read state absent, unknown, a value this daemon does not know and
// the empty string, and the unknown state of a recovered unsettled admission and of a rebuilt
// orphan, and for a lost notice with a value this daemon does not know, in turn: the notice's fact
// commits its outcome and marks its id processed, and the daemon stops before its acknowledgement
// reaches the server. A restarted daemon is delivered the same notice, under the same id, after the
// acknowledgement window, finds the id processed and drops it as already applied, and the notice
// is acknowledged. The outcome is the one the first delivery applied: an expired notice's one
// warning line and no copy, a lost notice's one info line and one copy, which carries the original
// payload whole. The line names the payload's kind and the read state as the producer wrote it, a
// present empty string included, and none where it wrote none. Then a notice of the same
// publication, its id differing in its nonce alone, is a notice of its own and ends again. The read
// state neither passes the id's mark nor asks for another copy.
func TestTheDaemonAppliesAStoredExpiryNoticeOnce(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRigWithin(t, time.Second)
	duplicateOf := func(id string) []map[string]any {
		return slices.DeleteFunc(r.lines(), func(line map[string]any) bool {
			delivered, _ := line["delivered"].(float64)
			return line["source"] != intake.KeptNoticeSource || line["event_id"] != id || delivered < 2
		})
	}
	appliedOnce := func(c storedNoticeCase, when string) {
		t.Helper()
		body := c.body(t)
		var original record.Notice
		decoder := json.NewDecoder(strings.NewReader(body.Payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&original); err != nil {
			t.Fatalf("decode the original payload of %s: %v", c.Name, err)
		}
		row := rowOf(t, c)
		level, copies := "WARN", []storedCopy{}
		if body.Reason == storedLost {
			copied := original
			copied.Resends, copied.ResendOf = original.Resends+1, row
			level, copies = "INFO", []storedCopy{{issue: "INFRA-12", notice: copied, of: row}}
		}
		lines := r.keyed(level, record.OutboxKey(row))
		if len(lines) != 1 || lines[0]["reason"] != body.Reason || lines[0]["kind"] != string(original.Kind) {
			t.Errorf("%s %s wrote the %s lines %v, want one naming its reason %s and its payload's kind %s", c.Name, when, level, lines, body.Reason, original.Kind)
		}
		for _, line := range lines {
			if state, named := readStateOf(line); named != (body.ReadState != nil) || named && state != *body.ReadState {
				t.Errorf("%s %s wrote the line %v naming the read state %q (%t), want it as the producer wrote it, %v", c.Name, when, line, state, named, body.ReadState)
			}
		}
		if got := r.copiesOf(row); len(got) != len(copies) || len(copies) != 0 && !reflect.DeepEqual(got, copies) {
			t.Errorf("%s %s queued %+v, want %+v", c.Name, when, got, copies)
		}
	}
	names := []string{"expired", "expired-read-state-unknown", "expired-read-state-unfamiliar", "expired-read-state-empty", "expired-recovered-unsettled",
		"expired-rebuilt-orphan", "lost-read-state-unfamiliar"}
	for _, name := range names {
		c := storedNoticeNamed(t, name)
		seq := r.publish(c)

		conn := r.connect()
		done, _ := r.run(conn, r.handler(), loseTheAcknowledgement{conn: conn})
		if err := testwait.Receive(t, "the daemon's consumers ending as its connection closes after "+name+"'s commit", done); err == nil {
			t.Fatalf("the consumers whose connection closed ended with no error")
		}
		if !slices.Contains(r.processed(), c.NatsMsgID) {
			t.Fatalf("after %s's commit the processed ids are %q, want its id", name, r.processed())
		}
		appliedOnce(c, "applied")
		if info := r.keptInfo(); info.AckFloor.Stream >= seq {
			t.Fatalf("%s's acknowledgement reached the server (floor %d at sequence %d), want it lost with the connection", name, info.AckFloor.Stream, seq)
		}

		_, stop := r.run(r.connect(), r.handler())
		r.acknowledged(seq)
		stop()
		appliedOnce(c, "delivered again")
		if len(duplicateOf(c.NatsMsgID)) == 0 {
			t.Errorf("no line dropped %s's delivery to the restarted daemon as applied under its complete id, want one", name)
		}
	}

	again := storedNoticeNamed(t, "expired-another-nonce")
	first := storedNoticeNamed(t, "expired")
	if publication, _, _ := strings.Cut(strings.TrimPrefix(again.NatsMsgID, "role-expired:"), ":"); !strings.HasPrefix(first.NatsMsgID, "role-expired:"+publication+":") ||
		again.NatsMsgID == first.NatsMsgID {
		t.Fatalf("the fixture's %s (%s) is not another nonce of %s's publication (%s)", again.Name, again.NatsMsgID, first.Name, first.NatsMsgID)
	}
	_, stop := r.run(r.connect(), r.handler())
	r.acknowledged(r.publish(again))
	stop()
	if warnings := r.keyed("WARN", record.OutboxKey(rowOf(t, first))); len(warnings) != 2 {
		t.Errorf("a notice of the same publication under another nonce wrote the warnings %v, want an end of its own beside the first", warnings)
	}
	if copies := r.copiesOf(rowOf(t, first)); len(copies) != 0 {
		t.Errorf("the notice of the same publication under another nonce queued %+v, want no copy", copies)
	}
	want := []string{again.NatsMsgID}
	for _, name := range names {
		want = append(want, storedNoticeNamed(t, name).NatsMsgID)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("the stored notices marked processed are %q, want each complete id whole, %q", got, want)
	}
}

// A stored notice of a reason this daemon does not know, about a message its outbox sent to the
// project's controller, not to an architect, is not one the daemon settles (exceptionNotice
// declines it at its role check), and its reason is no loss, end or refusal the daemon could warn
// of (unsettledOwnSend). It is applied as a fact, so its complete id is marked processed and its
// message is acknowledged at its first delivery; it writes no line, queues no copy and leaves no
// give-up record.
func TestTheDaemonAcknowledgesAStoredControllerNoticeWithNoLine(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	controller := notify.RoleTopicPrefix + storedNoticeProject + "." + string(claim.ControllerToken("infra"))
	c := storedNoticeNamed(t, "expired").with(t, "a controller notice of a later writer's reason", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000082:8d1b5f3a7c9e0246",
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
			if text := fmt.Sprint(value); strings.Contains(text, c.NatsMsgID) || strings.Contains(text, body.DedupeKey) ||
				strings.Contains(text, body.OriginalTopic) {
				t.Errorf("%s wrote the line %v, want none", c.Name, line)
				break
			}
		}
	}
	if copies := r.copies(); len(copies) != 0 {
		t.Errorf("queued %+v, want no copy", copies)
	}
	if got := r.processed(); !slices.Equal(got, []string{c.NatsMsgID}) {
		t.Errorf("the stored notices marked processed are %q, want its id %q", got, c.NatsMsgID)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the controller notice, want none", n)
	}
}

// keptBack keeps key as a key the outbox published a notice under (store.KeepPublishedNoticeKey),
// then moves its keeping back by interval on Postgres's clock, which the key's retention reads.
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

// The role service ends a copy that has not landed after 73 hours, and stores its lost notice later
// still while a store is full, so a lost notice can reach the daemon long after Envoy's 72-hour
// stream has dropped the message. A stored lost notice whose key the outbox kept 100 hours, or 167
// hours, before it arrives is this daemon's own, and is queued again as any lost notice is: one
// copy of its row, due at once, and one info line. The outbox keeps another notice's key after
// them, as it does before each publish, and that keep's sweep of old keys leaves both.
func TestTheDaemonQueuesTheCopyOfALostNoticeWhoseKeyWasKept100HoursAgo(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	rows := []struct {
		row   int64
		hours int
		id    string
	}{
		{91, 100, "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000091:4c8e2a6f0b3d5719"},
		{96, 167, "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000096:2e8c6a0f4b9d1735"},
	}
	var notices []storedNoticeCase
	for _, row := range rows {
		key := record.OutboxPublishKey(row.row, r.clock.Add(-time.Duration(row.hours+1)*time.Hour))
		notices = append(notices, storedNoticeNamed(t, "lost").with(t, fmt.Sprintf("lost, its key kept %d hours ago", row.hours), row.id,
			func(body *listenerwire.RoleLaneException) { body.DedupeKey = key }))
		r.keptBack(key, fmt.Sprintf("%d hours", row.hours))
	}
	if err := store.KeepPublishedNoticeKey(t.Context(), r.pool, record.OutboxPublishKey(97, r.clock)); err != nil {
		t.Fatalf("keep the next notice's key: %v", err)
	}
	var last uint64
	for _, c := range notices {
		last = r.publish(c)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	for i, row := range rows {
		want := storedCopy{issue: "INFRA-12", notice: record.Notice{Kind: "design-approved", Version: 3, Resends: 1, ResendOf: row.row}, of: row.row}
		if copies := r.copiesOf(row.row); len(copies) != 1 || !reflect.DeepEqual(copies[0], want) {
			t.Errorf("the lost notice whose key was kept %d hours ago queued %+v, want one copy %+v", row.hours, copies, want)
		}
		if reheld := r.keyed("INFO", record.OutboxKey(row.row)); len(reheld) != 1 || reheld[0]["reason"] != storedLost {
			t.Errorf("%s wrote the lines %v, want one naming its copy and the reason lost", notices[i].Name, reheld)
		}
	}
}

// A stored notice of a loss, an end or a refusal about a send of this daemon's own that it does not
// settle applies nothing: an architect's notice whose key is past its retention, an answer of the
// answer loop, an update ask, and the outbox's notices to the controller. Only an architect's notice
// within that retention is queued again. Each writes one warning line naming its dedupe key, its
// reason and its lane, the issue and kind where its summary names them as the outbox's notices do,
// and the read state where it carries one. A notice of a key of no send of this daemon's writes
// nothing. Every fact commits, so each
// notice is acknowledged at its first delivery, and the intake keeps no failure record.
func TestAStoredNoticeOfTheDaemonsOwnSendThatItDoesNotSettleWarnsOnce(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	lost, expired := storedNoticeNamed(t, "lost"), storedNoticeNamed(t, "expired")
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
		{lost.with(t, "lost, an architect's notice whose key was kept 8 days ago", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000092:7a1e5c9b3f2d0846",
			func(body *listenerwire.RoleLaneException) { body.DedupeKey = pastRetention }), true, true},
		{lost.with(t, "lost, an answer of the answer loop", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000093:3b7d1f5a9c2e6048",
			func(body *listenerwire.RoleLaneException) {
				body.DedupeKey, body.PayloadSummary, body.Payload = "legion-answer:q_infra_12", "an answer to your question", `{"answer":"yes"}`
			}), true, false},
		{lost.with(t, "lost, an update ask", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000094:6e0a4c8f2b1d5937",
			func(body *listenerwire.RoleLaneException) {
				body.DedupeKey, body.PayloadSummary, body.Payload = record.UpdateAskKey(architect, 94, r.clock), "an update ask", `{"round":"r1"}`
			}), true, false},
		{expired.with(t, "expired, an outbox notice to the controller", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000081:2f6a8c0e4b1d3957",
			func(body *listenerwire.RoleLaneException) {
				unknown := "unknown"
				body.OriginalTopic, body.DedupeKey, body.ReadState = controller, "legion-outbox:81", &unknown
			}), true, true},
		{expired.with(t, "refused, an outbox notice to the controller", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000083:9c3e7a1d5f0b2468",
			func(body *listenerwire.RoleLaneException) {
				body.OriginalTopic, body.DedupeKey, body.Reason = controller, record.OutboxPublishKey(83, r.clock), storedRecipientRefused
			}), true, true},
		{lost.with(t, "lost, a key of no send of this daemon's", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000095:1d5b9f3c7a0e4826",
			func(body *listenerwire.RoleLaneException) { body.DedupeKey = "dispatch-comment:01a26a0e-0095" }), false, false},
	}
	var last uint64
	var ids []string
	for _, row := range rows {
		last = r.publish(row.c)
		ids = append(ids, row.c.NatsMsgID)
	}
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	if info := r.keptInfo(); info.Delivered.Consumer != uint64(len(rows)) {
		t.Errorf("%s made %d deliveries of the %d notices, want each acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer, len(rows))
	}
	for _, row := range rows {
		body := row.c.body(t)
		named := slices.DeleteFunc(r.lines(), func(line map[string]any) bool {
			return line["key"] != body.DedupeKey && line["notice"] != row.c.NatsMsgID
		})
		if !row.warns {
			if len(named) != 0 {
				t.Errorf("%s wrote the lines %v, want none", row.c.Name, named)
			}
			continue
		}
		kind, issue, _ := parseNoticeSummary(body.PayloadSummary)
		if len(named) != 1 || named[0]["level"] != "WARN" || named[0]["key"] != body.DedupeKey || named[0]["reason"] != body.Reason ||
			named[0]["lane"] != body.OriginalTopic {
			t.Errorf("%s wrote the lines %v, want one warning naming its key %s, its reason %s and its lane %s", row.c.Name, named, body.DedupeKey, body.Reason, body.OriginalTopic)
			continue
		}
		if gotIssue, gotKind := named[0]["issue"], named[0]["kind"]; row.issueNamed && (gotIssue != issue || gotKind != string(kind)) ||
			!row.issueNamed && (gotIssue != nil || gotKind != nil) {
			t.Errorf("%s's warning names the issue %v and the kind %v, want them named (%t) as its summary %q names them", row.c.Name, gotIssue, gotKind, row.issueNamed, body.PayloadSummary)
		}
		if state, present := readStateOf(named[0]); present != (body.ReadState != nil) || present && state != *body.ReadState {
			t.Errorf("%s's warning names the read state %q (%t), want it as the producer wrote it, %v", row.c.Name, state, present, body.ReadState)
		}
	}
	if copies := r.copies(); len(copies) != 0 {
		t.Errorf("queued %+v, want no copy", copies)
	}
	if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the stored notices marked processed are %q, want each id, %q", got, ids)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the notices, want none", n)
	}
}

// A stored lost notice reads, inside its fact transaction, what decides its copy: the claim of an
// architect the supervisor holds no machine of, which it reads from the store, and, for an
// architect the project release stopped whose tree lingers, the records that say whether the
// daemon's next boot starts it, its issue's and its tree's. Each read joins the notice's fact
// transaction, so the notice applies at its first delivery and is not given up. The architect
// whose retired claim the supervisor evicted has not said it is ready, so its notice is queued
// again after the first re-send delay. The project-released architect of a lingering tree, its
// root's, which left the workflow when the tree closed, or a member's still in the workflow, stopped
// with its finished tree, so its notice is not queued again and one line says so. Each row is a
// daemon of its own, so a notice whose handling fails is the one its durable delivers again.
func TestAStoredLostNoticeReadsItsArchitectInsideItsFact(t *testing.T) {
	t.Parallel()
	const root, member = "INFRA-15", "INFRA-16"
	// lingers records root's tree closed and lingering, member still in the workflow under it, and
	// gives issue's architect a claim the project release stopped, which the supervisor holds.
	lingers := func(t *testing.T, r *storedNoticeRig, issue string) {
		t.Helper()
		until := r.clock.Add(time.Hour)
		putOutboxIssue(t, r.pool, r.runner.records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: storedNoticeProject, Tree: root, Title: "Root", Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until})
		putOutboxIssue(t, r.pool, r.runner.records, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: storedNoticeProject, Tree: root, Parent: new(root), Title: "Member", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		if _, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: storedArchitect(t, issue), Project: "infra", Tree: root, Issue: issue,
			Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByProjectRelease}, ""); err != nil {
			t.Fatalf("create the project-released architect claim of %s: %v", issue, err)
		}
	}
	const stopped = "outbox notice not re-held: its architect stopped with its finished tree"
	// The lingering trees' notices are of no person's decision: a stopped tree's architect has none
	// to hand the controller (parkDecision), so the notice's line is its only one.
	for _, row := range []struct {
		name, id, issue, kind, payload, key string
		seed                                func(t *testing.T, r *storedNoticeRig)
		copies                              []storedCopy
		line                                string
	}{
		{name: "lost to an architect whose retired claim the supervisor evicted", id: "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000062:5a1c9e3b7d2f4068",
			issue: "INFRA-14", kind: "design-approved", payload: `{"kind":"design-approved","version":3}`, key: "legion-outbox:62",
			seed: func(t *testing.T, r *storedNoticeRig) {
				t.Helper()
				evicted := storedArchitect(t, "INFRA-14")
				if err := r.claims.PutClaim(t.Context(), supervise.Claim{Token: evicted, Project: "infra", Tree: "INFRA-14", Issue: "INFRA-14",
					Role: claim.RoleArchitect, Generation: 1, State: supervise.StateRetired}); err != nil {
					t.Fatalf("store the retired architect claim of INFRA-14: %v", err)
				}
				loadRetiredMachine(t, r.sup, evicted)
				if _, held := r.sup.supervisedMachine(evicted); held {
					t.Fatalf("the supervisor holds the machine of the retired claim %s, want it evicted", evicted)
				}
			},
			copies: []storedCopy{{issue: "INFRA-14", notice: record.Notice{Kind: "design-approved", Version: 3, Resends: 1, ResendOf: 62}, of: 62, due: noticeReholdDelays[0]}},
			line:   "outbox notice re-held: the listener could not forward it to its architect's session"},
		{name: "lost to the project-released architect of a lingering tree's root", id: "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000063:8e2a4c6f0b1d3957",
			issue: root, kind: "tree-stalled", payload: `{"kind":"tree-stalled"}`, key: "legion-outbox:63",
			seed: func(t *testing.T, r *storedNoticeRig) { t.Helper(); lingers(t, r, root) }, line: stopped},
		{name: "lost to the project-released architect of a lingering tree's member", id: "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000064:3d7b1f5a9c0e2468",
			issue: member, kind: "tree-stalled", payload: `{"kind":"tree-stalled"}`, key: "legion-outbox:64",
			seed: func(t *testing.T, r *storedNoticeRig) { t.Helper(); lingers(t, r, member) }, line: stopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStoredNoticeRig(t)
			row.seed(t, r)
			c := storedNoticeNamed(t, "lost").with(t, row.name, row.id, func(body *listenerwire.RoleLaneException) {
				body.OriginalTopic, body.PayloadSummary, body.Payload, body.DedupeKey = storedArchitectTopic(t, row.issue), row.kind+" on "+row.issue, row.payload, row.key
			})
			last := r.publish(c)
			r.run(r.connect(), r.handler())
			r.acknowledgedOrDeliveredAgain(last)

			if info := r.keptInfo(); info.Delivered.Consumer != 1 {
				t.Errorf("%s made %d deliveries of the notice, want it acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer)
			}
			if copies := r.copiesOf(rowOf(t, c)); !reflect.DeepEqual(copies, row.copies) {
				t.Errorf("queued %+v, want %+v", copies, row.copies)
			}
			if lines := r.keyed("INFO", row.key); len(lines) != 1 || lines[0]["msg"] != row.line || lines[0]["reason"] != storedLost {
				t.Errorf("wrote the lines %v, want one %q naming the reason lost", lines, row.line)
			}
			if warnings := r.keyed("WARN", row.key); len(warnings) != 0 {
				t.Errorf("wrote the warnings %v, want none", warnings)
			}
			if got := r.processed(); !slices.Equal(got, []string{c.NatsMsgID}) {
				t.Errorf("the stored notices marked processed are %q, want its id %q", got, c.NatsMsgID)
			}
			if n := r.givenUp(); n != 0 {
				t.Errorf("the intake kept %d failure records of the notice, want none", n)
			}
		})
	}
}

// A stored lost notice whose notice names a negative count of copies sent, under a key of a release
// before, which no published-key read checks, names no delay of the re-send schedule
// (noticeReholdDelays): it ends undelivered with one warning naming the count, queues no copy, and
// is acknowledged at its first delivery, and the daemon goes on.
func TestAStoredLostNoticeOfANegativeCountOfCopiesEndsWithOneWarning(t *testing.T) {
	t.Parallel()
	r := newStoredNoticeRig(t)
	c := storedNoticeNamed(t, "lost").with(t, "lost, its notice naming -1 copies sent", "role-expired:01a26a0e-7c41-7d2f-9b8e-000000000065:6c0e2a4b8d1f3579",
		func(body *listenerwire.RoleLaneException) {
			body.Payload, body.DedupeKey = `{"kind":"design-approved","version":3,"resends":-1}`, "legion-outbox:65"
		})
	last := r.publish(c)
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	if info := r.keptInfo(); info.Delivered.Consumer != 1 {
		t.Errorf("%s made %d deliveries of the notice, want it acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer)
	}
	if warnings := r.keyed("WARN", "legion-outbox:65"); len(warnings) != 1 || warnings[0]["msg"] != "outbox notice not re-held: it names a negative count of copies sent" ||
		warnings[0]["reason"] != storedLost || warnings[0]["resends"] != float64(-1) {
		t.Errorf("wrote the warnings %v, want one saying its notice names a negative count of copies sent, naming the reason lost and -1", warnings)
	}
	if copies := r.copies(); len(copies) != 0 {
		t.Errorf("queued %+v, want no copy", copies)
	}
	if got := r.processed(); !slices.Equal(got, []string{c.NatsMsgID}) {
		t.Errorf("the stored notices marked processed are %q, want its id %q", got, c.NatsMsgID)
	}
	if n := r.givenUp(); n != 0 {
		t.Errorf("the intake kept %d failure records of the notice, want none", n)
	}
}
