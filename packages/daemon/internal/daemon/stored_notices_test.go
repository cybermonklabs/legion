package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/admit"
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
	sup    *supervisor
	url    string
	admin  jetstream.JetStream
	stream jetstream.Stream
	runner *outbox
	spec   intake.ConsumerSpec
	logs   *syncBuffer
	clock  time.Time
	stop   func()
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
	r := &storedNoticeRig{t: t, pool: claims.Pool(), sup: sup, url: url, admin: admin, stream: stream, logs: logs, clock: time.Now()}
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
	r.stop = stop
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
	return "legion-go-" + r.spec.Project + "-kept"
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
// names the issue and the reason. Each notice is acknowledged once its effect commits, none is given
// up, and each id is marked processed under the stored notices' source.
//
// A catch-up that ends so was read by nobody, so the decisions and the approval that it named are
// owed again, whichever of three moments its notice is applied at: after the daemon deleted what the
// publish told, between the told mark and that delete, or before the mark. After expired one new
// catch-up names them. After recipient_refused nothing is queued, since a new catch-up at once could
// be refused again without end, and the architect's next start names them. A request for changes and
// an approval that a person's newer approval has replaced do not come back, and a newer answer to
// the same ask stays.
//
// Once the tree was admitted again, the clear has deleted the gates that could tell what was
// replaced: the answer, the request for changes and an approval kept as a decision come back,
// whatever followed them, and the approval kept for the tree does not, since the admission keeps the
// one that stands. A next change is no new admission, and that approval comes back. A spec registered
// again in the new admission tells what it replaced, so that request or approval stays away. Where no
// design step is gated, no approval replaces a request, and none is owed.
func TestTheDaemonEndsAnExpiredOrARefusedNotice(t *testing.T) {
	t.Parallel()
	t.Run("a notice that names no decision", func(t *testing.T) {
		t.Parallel()
		r := newStoredNoticeRig(t)
		r.root(phase.Implementing, "in_progress")
		cases := []storedNoticeCase{expiredNotice(), refusedNotice()}
		var last uint64
		var ids []string
		for _, c := range cases {
			last = r.publish(c)
			ids = append(ids, c.id)
		}
		r.run(r.connect(), r.handler())
		r.acknowledged(last)

		for _, c := range cases {
			r.endedOnce(c)
		}
		if queued := r.queued(); queued != 0 {
			t.Errorf("the outbox holds %d rows, want none", queued)
		}
		if got := r.processed(); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
			t.Errorf("the stored notices marked processed are %q, want each id, %q", got, ids)
		}
		if n := r.givenUp(); n != 0 {
			t.Errorf("the intake kept %d failure records of the stored notices, want none", n)
		}
	})
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for _, order := range []string{"after the delete", "between the told mark and the delete", "before the told mark"} {
			t.Run("a catch-up, "+reason+" "+order, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				ends := func() { c.ends(reason) }
				for _, step := range map[string][]func(){
					"after the delete":                     {c.told, c.settled, ends},
					"between the told mark and the delete": {c.told, ends, c.settled},
					"before the told mark":                 {ends, c.told, c.settled},
				}[order] {
					step()
				}
				c.owes(reason, c.approval, c.answer, c.review)
				c.tellsWhatIsOwedAgain()
				c.restarts()
				c.endsAgain(reason)
				c.owesNothing()
			})
		}
		t.Run("a catch-up, "+reason+" once newer records replaced what it named", func(t *testing.T) {
			t.Parallel()
			c := newPublishedCatchUp(t)
			c.told()
			c.settled()
			c.approve(9)
			newer := c.answer
			newer.Actor, newer.At = "user:bob", c.answer.At.Add(time.Hour)
			c.write("keep the same ask's newer answer", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.AddParkedDecision(ctx, tx, newer)
			})
			c.ends(reason)
			c.owes(reason, record.KeptApproval{}, newer)
		})
		for _, row := range []struct {
			name                                    string
			review                                  record.DecisionKind
			gated, replaced, readmitted, registered bool
		}{
			{"once its tree was admitted again", record.DecisionDesignChangesRequested, true, false, true, false},
			{"once its tree was admitted again, after a newer approval", record.DecisionDesignChangesRequested, true, true, true, false},
			{"once its tree was admitted again and its spec registered again, after a newer approval", record.DecisionDesignChangesRequested, true, true, true, true},
			{"naming an approval, once its tree was admitted again, after a newer approval", record.DecisionDesignApproved, true, true, true, false},
			{"naming an approval, once its tree was admitted again and its spec registered again, after a newer approval", record.DecisionDesignApproved, true, true, true, true},
			{"with no gated design step, after a newer approval", record.DecisionDesignChangesRequested, false, true, false, false},
			{"with no gated design step, once its tree was admitted again", record.DecisionDesignChangesRequested, false, false, true, false},
			{"with no gated design step, once its tree was admitted again, after a newer approval", record.DecisionDesignChangesRequested, false, true, true, false},
		} {
			t.Run("a catch-up, "+reason+" "+row.name, func(t *testing.T) {
				t.Parallel()
				c := publishCatchUp(t, row.review)
				c.told()
				c.settled()
				if !row.gated {
					c.gates()
				}
				if row.replaced {
					c.approve(9)
				}
				if row.readmitted {
					c.readmit()
				}
				owed := []record.ParkedDecision{c.answer, c.review}
				if row.registered {
					c.approve(9)
					owed = owed[:1]
				}
				c.ends(reason)
				var kept record.KeptApproval
				if row.gated && row.readmitted {
					kept = record.KeptApproval{Step: record.DesignStepSpec, Artifact: c.review.Artifact, Approved: 7, Latest: 8}
				}
				if row.gated && row.readmitted && row.replaced {
					kept.Approved, kept.Latest = 9, 10
				}
				c.owes(reason, kept, owed...)
			})
		}
		for _, row := range []struct {
			name  string
			steps func(c *publishedCatchUp, ends func())
			told  bool
		}{
			{"once its publish told what it named", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{}, nil)
				ends()
			}, false},
			{"once the answer that it is stored ended it", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{Kept: true}, nil)
				ends()
			}, false},
			{"once the answer that it is over ended it", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{}, &notify.EndedError{Reason: reason})
				ends()
			}, false},
			{"before the answer that it is stored", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{Kept: true}, nil, ends)
			}, false},
			{"once its publish told what it named and the answer to its next send ended it", func(c *publishedCatchUp, ends func()) {
				c.tellsAndStops()
				c.sends(notify.Published{}, &notify.EndedError{Reason: reason})
				ends()
			}, false},
			{"once its publish told what it named and before the answer to its next send", func(c *publishedCatchUp, ends func()) {
				c.tellsAndStops()
				c.sends(notify.Published{}, &notify.EndedError{Reason: reason}, ends)
			}, false},
			{"once its publish told what it named, the answer to its next send ended it and a later one told it again", func(c *publishedCatchUp, ends func()) {
				c.tellsAndStops()
				c.sends(notify.Published{}, &notify.EndedError{Reason: reason})
				c.next().sends(notify.Published{}, nil)
				ends()
			}, true},
			{"once the answer to its send ended it and a later one told what it named", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{Kept: true}, nil)
				c.next().sends(notify.Published{}, nil)
				ends()
			}, true},
			{"once the answer to its send was lost and a later one told what it named", func(c *publishedCatchUp, ends func()) {
				c.losesTheAnswer()
				c.next().sends(notify.Published{}, nil)
				ends()
			}, true},
			{"once the answer to its send was lost, a newer change of its root superseded it and a later one told what it named", func(c *publishedCatchUp, ends func()) {
				c.losesTheAnswer()
				c.superseded().sends(notify.Published{}, nil)
				ends()
			}, true},
			{"once the answer to its send was lost", func(c *publishedCatchUp, ends func()) {
				c.losesTheAnswer()
				ends()
				if reason == listenerwire.ReasonRecipientRefused {
					c.unsent(c.row.ID)
				}
			}, false},
			{"before the answer to its send, which came after a later one told what it named", func(c *publishedCatchUp, ends func()) {
				c.sends(notify.Published{Kept: true}, nil, ends, func() {
					later := c.next()
					later.told()
					later.settled()
				})
			}, true},
		} {
			t.Run("a catch-up, "+reason+" "+row.name, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				row.steps(c, func() { c.ends(reason) })
				if row.told {
					c.owesNothing()
					return
				}
				c.owes(reason, c.approval, c.answer, c.review)
			})
		}
		for how, send := range map[string]func(*publishedCatchUp){
			"the answer to its send ended it": func(c *publishedCatchUp) { c.sends(notify.Published{Kept: true}, nil) },
			"the answer to its send was lost": (*publishedCatchUp).losesTheAnswer,
		} {
			t.Run("a catch-up, "+reason+" once "+how+" and while a later one is on its way", func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				send(c)
				later := c.next()
				c.ends(reason)
				if rows := catchUpRows(t, c.pool, "INFRA-12"); len(rows) != 1 || rows[0].ID != later.row.ID {
					t.Errorf("the outbox holds %d catch-ups, want row %d alone, which names what the first one named", len(rows), later.row.ID)
				}
				later.told()
				later.settled()
				c.owesNothing()
			})
		}
		t.Run("a catch-up, "+reason+" once the answer to its send was lost and while the task of a start names what it named", func(t *testing.T) {
			t.Parallel()
			c := newPublishedCatchUp(t)
			c.losesTheAnswer()
			c.next().sends(notify.Published{Kept: true}, nil)
			holds := c.startHolds()
			c.ends(reason)
			if rows := catchUpRows(t, c.pool, "INFRA-12"); len(rows) != 0 {
				t.Errorf("the outbox holds %d catch-ups, want none: the start's task tells what the catch-up named", len(rows))
			}
			owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12")
			if len(owed) != 2 || owed[0].HeldBy != holds || owed[1].HeldBy != holds {
				t.Errorf("the decisions owed are %+v, want both held by the start's task %+v", owed, holds)
			}
		})
		for _, row := range []struct {
			name                          string
			approved, changed, askedAgain bool
		}{
			{name: "once its root went on to its next change", changed: true},
			{name: "once a newer approval replaced its request, and its root went on to its next change", approved: true, changed: true},
			{name: "once a later request ended the approval that replaced its request", approved: true, askedAgain: true},
			{name: "once a newer approval replaced its request, its root went on to its next change and a later request ended that approval",
				approved: true, changed: true, askedAgain: true},
		} {
			t.Run("a catch-up, "+reason+" "+row.name, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				c.told()
				c.settled()
				approval, owed := c.approval, []record.ParkedDecision{c.answer, c.review}
				if row.approved {
					c.approve(9)
					approval = record.KeptApproval{}
				}
				if row.changed {
					c.generation()
				}
				if row.askedAgain {
					c.requestsChanges(10)
				} else if row.approved {
					owed = owed[:1]
				}
				c.ends(reason)
				c.owes(reason, approval, owed...)
			})
		}
	}
}

// The catch-up names decisions and no approval: an approval that the notice frees queues a new
// catch-up by itself, which hides a decision that stays claimed by the copy.
func TestNoCopyOfACatchUpThatNobodyReadIsSent(t *testing.T) {
	t.Parallel()
	timesOut := func(c *publishedCatchUp) {
		c.sends(notify.Published{}, notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_infra_architect"})
		if copies := c.copiesOf(c.row.ID); copies != 1 {
			c.t.Fatalf("the send whose receipt timed out queued %d copies, want one", copies)
		}
	}
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for order, queue := range map[string]func(c *publishedCatchUp, ended storedNoticeCase){
			"before the stored notice": func(c *publishedCatchUp, ended storedNoticeCase) {
				timesOut(c)
				c.acknowledged(c.publish(ended))
			},
			"while the stored notice settles": func(c *publishedCatchUp, ended storedNoticeCase) {
				var last uint64
				c.runner.records = claimsTakenOver{Store: c.runner.records, then: func(ctx context.Context) {
					last = c.publish(ended)
					c.awaitBlocked(ctx, "the stored notice waiting for the copy that takes over the claims", 1)
					if waiting := c.pool.FactGateWaiting(); waiting != 1 {
						c.t.Errorf("%d writes wait for the tree lock of the copy, want the stored notice there, before it locks a row", waiting)
					}
				}}
				timesOut(c)
				if last == 0 {
					c.t.Fatal("UNKNOWN: the copy took over no claims, so the stored notice met no copy")
				}
				c.acknowledged(last)
			},
			"after the stored notice": func(c *publishedCatchUp, ended storedNoticeCase) {
				timedOut := notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_infra_architect"}
				c.sends(notify.Published{}, timedOut, func() { c.acknowledged(c.publish(ended)) })
				if copies := c.copiesOf(c.row.ID); copies != 0 {
					c.t.Fatalf("the receipt timeout queued %d copies, want none: what the catch-up named is owed again by itself", copies)
				}
			},
		} {
			t.Run(reason+", a copy queued "+order, func(t *testing.T) {
				t.Parallel()
				c := publishCatchUp(t, record.DecisionDesignApproved)
				queue(c, c.storedEnd(reason, record.OutboxKey(c.row.ID)))
				for _, row := range catchUpRows(t, c.pool, "INFRA-12") {
					payload, err := record.DecodeOutboxPayload(row)
					if err != nil {
						t.Fatalf("decode the queued catch-up %d: %v", row.ID, err)
					}
					if payload.(record.Notice).ResendOf == c.row.ID {
						c.unsent(row.ID)
					}
				}
				c.owes(reason, c.approval, c.answer, c.review)
			})
		}
	}
}

type claimsTakenOver struct {
	record.Store
	then func(context.Context)
}

func (s claimsTakenOver) MoveKeptClaims(ctx context.Context, tx pgx.Tx, from, to int64) error {
	if err := s.Store.MoveKeptClaims(ctx, tx, from, to); err != nil {
		return err
	}
	s.then(ctx)
	return nil
}

// The case sets the tree by hand and leaves the issue's generation as it was, so it shows the look at
// the root alone.
func TestATreesKeptApprovalDoesNotFollowItsIssueUnderAnotherRoot(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*publishedCatchUp){
		"the answer to its next send ended it": func(c *publishedCatchUp) {
			c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired})
		},
		"a stored notice said that its reader was refused": func(c *publishedCatchUp) { c.ends(listenerwire.ReasonRecipientRefused) },
	} {
		t.Run("a catch-up that was told, and its issue set under another root at the same generation, before "+name, func(t *testing.T) {
			t.Parallel()
			c := newPublishedCatchUp(t)
			c.tellsAndStops()
			putOutboxIssue(t, c.pool, c.runner.records, record.Issue{Key: "INFRA-20", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: storedNoticeProject, Tree: "INFRA-20", Title: "Other root", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
			c.write("set the issue under another root by hand, at the same generation", func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "update issues set tree = 'INFRA-20', parent = 'INFRA-20' where key = 'INFRA-12'")
				return err
			})
			end(c)
			owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-20")
			refs := make([]string, 0, len(owed))
			for _, decision := range owed {
				refs = append(refs, decision.Issue+" "+decision.Ref)
			}
			if want := []string{"INFRA-12 " + c.answer.Ref, "INFRA-12 " + c.review.Ref}; !slices.Equal(refs, want) {
				t.Errorf("the other root's tree owes the decisions %v, want %v, which go with their issue", refs, want)
			}
			for _, root := range []string{"INFRA-20", "INFRA-12"} {
				if row, kept := readKeptApproval(t, c.pool, root); kept {
					t.Errorf("%s is owed the approval %+v, want none: it was of the tree that INFRA-12 left", root, row)
				}
			}
		})
	}
}

// The catch-up of a root names a decision on a child issue too. Read by nobody, that decision is owed
// again on the tree that the child is in when the notice comes: the root's, admitted again or not, or
// one of its own. After expired that tree gets the one new catch-up, and after recipient_refused none.
func TestTheDaemonOwesAChildsDecisionAgainWhereTheChildStands(t *testing.T) {
	t.Parallel()
	const root, child = "INFRA-12", "INFRA-13"
	for name, move := range map[string]func(*publishedCatchUp){
		"in the root's tree":                 func(*publishedCatchUp) {},
		"in the root's tree, admitted again": (*publishedCatchUp).readmit,
	} {
		for reason, catchUps := range map[string]int{listenerwire.ReasonExpired: 1, listenerwire.ReasonRecipientRefused: 0} {
			t.Run(name+", "+reason, func(t *testing.T) {
				t.Parallel()
				parent := root
				c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t), answer: record.ParkedDecision{Issue: child, Ref: "dispatch://INFRA-13/ask/ask-2",
					Decision: record.DecisionAskAnswered, Actor: "user:alice", At: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}}
				c.root(phase.Implementing, "in_progress")
				putOutboxIssue(t, c.pool, c.runner.records, record.Issue{Key: child, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: storedNoticeProject, Tree: root, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
				c.gates(record.DesignStepSpec)
				c.write("keep the child's decision and queue the catch-up that names it", func(ctx context.Context, tx pgx.Tx) error {
					if err := c.runner.records.AddParkedDecision(ctx, tx, c.answer); err != nil {
						return err
					}
					return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{root}, c.clock)
				})
				c.queuedOne()
				c.run(c.connect(), c.handler())
				c.told()
				c.settled()
				move(c)
				if owed := keptDecisions(t, c.pool, c.runner.records, root); len(owed) != 0 {
					t.Fatalf("%s owes %+v before the notice, want nothing", root, owed)
				}
				c.ends(reason)
				if owed := keptDecisions(t, c.pool, c.runner.records, root); len(owed) != 1 || owed[0].Ref != c.answer.Ref {
					t.Errorf("%s owes %+v, want the decision %s alone", root, owed, c.answer.Ref)
				}
				if queued := catchUpRows(t, c.pool, root); len(queued) != catchUps {
					t.Errorf("%s has %d catch-ups queued, want %d", root, len(queued), catchUps)
				}
			})
		}
	}
	for _, reason := range keptUnreadReasons {
		t.Run("in a tree of its own, "+reason, func(t *testing.T) {
			t.Parallel()
			handOverAfterASettledCatchUp(t, reason)
		})
	}
}

func (r *storedNoticeRig) root(at phase.Phase, status string) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.runner.records, record.Issue{Key: "INFRA-12", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: storedNoticeProject, Tree: "INFRA-12", Title: "Root", Phase: at, Generation: 1, Status: status})
}

func (r *storedNoticeRig) write(what string, write func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.pool, write); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *storedNoticeRig) endedOnce(c storedNoticeCase) {
	r.t.Helper()
	row, body := rowOf(r.t, c), c.body(r.t)
	if copies := r.copiesOf(row); copies != 0 {
		r.t.Errorf("%s queued %d copies, want none", c.name, copies)
	}
	if warnings := r.keyed("WARN", body.DedupeKey); len(warnings) != 1 || warnings[0]["reason"] != body.Reason ||
		warnings[0]["msg"] != "outbox notice ended undelivered: Envoy reported it "+body.Reason ||
		warnings[0]["issue"] != "INFRA-12" || warnings[0]["notice"] != c.id {
		r.t.Errorf("%s wrote the warnings %v, want one of an ended notice, naming the issue INFRA-12, the reason %s and the notice %s", c.name, warnings, body.Reason, c.id)
	}
}

type publishedCatchUp struct {
	*storedNoticeRig
	answer, review record.ParkedDecision
	approval       record.KeptApproval
	row            record.OutboxRow
	notice         record.Notice
	sent           outboxPublish
}

func newPublishedCatchUp(t *testing.T) *publishedCatchUp {
	t.Helper()
	return publishCatchUp(t, record.DecisionDesignChangesRequested)
}

func publishCatchUp(t *testing.T, review record.DecisionKind) *publishedCatchUp {
	t.Helper()
	c := queueCatchUp(t, review)
	c.run(c.connect(), c.handler())
	return c
}

func queuePublishedCatchUp(t *testing.T) *publishedCatchUp {
	t.Helper()
	return queueCatchUp(t, record.DecisionDesignChangesRequested)
}

func queueCatchUp(t *testing.T, review record.DecisionKind) *publishedCatchUp {
	t.Helper()
	kept := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t),
		answer: record.ParkedDecision{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice", At: kept},
		review: record.ParkedDecision{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/spec", Decision: review, Actor: "user:alice", At: kept,
			Seq: 8, Artifact: "artifact-spec", Version: 8}}
	approved := c.review.Version
	if review == record.DecisionDesignChangesRequested {
		approved = 7
		c.approval = record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: approved, Latest: 8}
	}
	c.root(phase.Implementing, "in_progress")
	c.gates(record.DesignStepSpec)
	c.approve(approved)
	c.write("keep the decisions and the approval, and queue the catch-up that names them", func(ctx context.Context, tx pgx.Tx) error {
		for _, decision := range []record.ParkedDecision{c.answer, c.review} {
			if err := c.runner.records.AddParkedDecision(ctx, tx, decision); err != nil {
				return err
			}
		}
		if c.approval.Approved > 0 {
			if err := c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", c.approval); err != nil {
				return err
			}
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.queuedNamingAll()
	return c
}

func (c *publishedCatchUp) queuedOne() {
	c.t.Helper()
	rows := slices.DeleteFunc(catchUpRows(c.t, c.pool, "INFRA-12"), func(row record.OutboxRow) bool { return row.ID == c.row.ID })
	if len(rows) != 1 {
		c.t.Fatalf("the engine queued %d catch-ups, want one", len(rows))
	}
	c.row = rows[0]
	payload, err := record.DecodeOutboxPayload(c.row)
	if err != nil {
		c.t.Fatalf("decode the queued catch-up: %v", err)
	}
	c.notice = payload.(record.Notice)
	c.sent = outboxPublish{topic: storedArchitectTopic(c.t, "INFRA-12"), message: "catch-up on INFRA-12", key: record.OutboxKey(c.row.ID), payload: c.notice}
}

func (c *publishedCatchUp) queuedNamingAll() {
	c.t.Helper()
	c.queuedOne()
	if named := c.notice.CatchUp.Kept; named == nil || len(named.Decisions) != 2 || named.KeptApproval != c.approval {
		c.t.Fatalf("the queued catch-up names %+v, want the decisions %+v and %+v and the approval %+v", named, c.answer, c.review, c.approval)
	}
}

func (c *publishedCatchUp) next() *publishedCatchUp {
	c.t.Helper()
	c.write("queue the next catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	next := *c
	next.queuedNamingAll()
	return &next
}

func (c *publishedCatchUp) readmit() {
	c.t.Helper()
	c.write("admit the root again: raise its run, decide on its approval and clear the tree", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "update issues set generation = generation + 1, tree_generation = generation + 1 where key = 'INFRA-12'"); err != nil {
			return err
		}
		root, err := c.runner.records.Issue(ctx, tx, "INFRA-12")
		if err != nil || root == nil {
			return fmt.Errorf("read the root: %v, %w", root, err)
		}
		if err := admit.KeepStaleApproval(ctx, tx, c.runner.records, c.runner.engine.GatedSteps(), *root); err != nil {
			return err
		}
		return c.runner.engine.ClearTreeGeneration(ctx, tx, "INFRA-12", root.Generation-1, c.clock)
	})
}

func (c *publishedCatchUp) gates(steps ...record.DesignStep) {
	c.runner.engine = workflow.New(c.runner.records, workflow.Config{Project: "infra", Repositories: testRepositories,
		Steps: steps, Clock: func() time.Time { return c.clock }}, quietLogger(), workflowtest.Core)
}

func (c *publishedCatchUp) generation() {
	c.t.Helper()
	c.write("raise the root's generation", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set generation = generation + 1 where key = 'INFRA-12'")
		return err
	})
}

func (c *publishedCatchUp) approve(version int) {
	c.t.Helper()
	c.write("record the spec's approval", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: record.DesignStepSpec, ArtifactID: c.review.Artifact,
			LatestVersion: version + 1, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}})
	})
}

func (c *publishedCatchUp) requestsChanges(version int) {
	c.t.Helper()
	seq := int64(100 + version)
	if _, err := intake.ApplyFact(c.t.Context(), c.pool, "dispatch", fmt.Sprintf("review-%d", seq), intake.DispatchArtifact{Key: "INFRA-12",
		ArtifactID: c.review.Artifact, Kind: intake.DispatchArtifactChangesRequested, Version: version, Reason: "name the way back",
		Mark: record.EventMark{Seq: seq}}, c.runner.engine); err != nil {
		c.t.Fatalf("apply the request for changes of version %d: %v", version, err)
	}
	told, err := c.pool.Exec(c.t.Context(), "delete from outbox where kind = 'notice' and payload->>'kind' <> 'catch-up'")
	if err != nil || told.RowsAffected() != 1 {
		c.t.Fatalf("UNKNOWN: the architect was told %d notices of the request for changes of version %d (%v), want one", told.RowsAffected(), version, err)
	}
}

func (c *publishedCatchUp) restarts() {
	c.t.Helper()
	c.stop()
	c.runner = restarted(c.runner)
	c.gates(record.DesignStepSpec)
	c.run(c.connect(), c.handler())
}

func (c *publishedCatchUp) told() {
	c.t.Helper()
	if err := c.runner.toldKept(c.t.Context(), "INFRA-12", record.OutboxKey(c.row.ID)); err != nil {
		c.t.Fatalf("mark the published catch-up told: %v", err)
	}
}

func (c *publishedCatchUp) settled() {
	c.t.Helper()
	if err := c.runner.settleTold(c.t.Context(), c.row, c.notice); err != nil {
		c.t.Fatalf("settle the published catch-up: %v", err)
	}
	c.finished()
}

type answeredSend struct {
	fakeRoleListener
	answer func(outboxPublish) (notify.Published, error)
}

func (p *answeredSend) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.answer(outboxPublish{topic: topic, message: message, key: key, payload: payload})
}

func (p *answeredSend) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.Publish(ctx, topic, message, payload, key)
}

func (c *publishedCatchUp) sends(taken notify.Published, refused error, beforeTheAnswer ...func()) {
	c.t.Helper()
	c.sendsUnfinished(taken, refused, beforeTheAnswer...)
	c.finished()
}

func (c *publishedCatchUp) sendsUnfinished(taken notify.Published, refused error, beforeTheAnswer ...func()) {
	c.t.Helper()
	if err := c.sendsOnce(taken, refused, beforeTheAnswer...); err != nil {
		c.t.Fatalf("send the catch-up: %v", err)
	}
}

func (c *publishedCatchUp) sendsOnce(taken notify.Published, refused error, beforeTheAnswer ...func()) error {
	c.t.Helper()
	sends := 0
	c.runner.notices = &answeredSend{answer: func(sent outboxPublish) (notify.Published, error) {
		sends++
		c.sent = sent
		for _, step := range beforeTheAnswer {
			step()
		}
		return taken, refused
	}}
	c.runner.owedDelivered, c.runner.corePoint, c.runner.coreNow = tellCoreNothing, refuseCorePoint, c.runner.now
	row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
	err := c.runner.notice(c.t.Context(), row, notice)
	if sends != 1 {
		c.t.Fatalf("send the catch-up: %v, after %d publishes; want one", err, sends)
	}
	return err
}

func (c *publishedCatchUp) tellsAndStops() {
	c.t.Helper()
	c.sendsUnfinished(notify.Published{}, nil)
	if owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 0 {
		c.t.Fatalf("the decisions owed once the catch-up told them are %+v, want none", owed)
	}
	if _, err := c.pool.Exec(c.t.Context(), "update outbox set lease_until = $2 where id = $1", c.row.ID, c.clock); err != nil {
		c.t.Fatalf("end the lease of the row that the daemon did not finish: %v", err)
	}
}

func (c *publishedCatchUp) losesTheAnswer() {
	c.t.Helper()
	lost := errors.New("the connection closed before the answer came")
	if err := c.sendsOnce(notify.Published{}, lost); !errors.Is(err, lost) {
		c.t.Fatalf("the catch-up whose answer was lost ended with %v, want it to wait with that error", err)
	}
	if _, err := c.pool.Exec(c.t.Context(), "update outbox set lease_token = '', lease_until = null where id = $1", c.row.ID); err != nil {
		c.t.Fatalf("release the row that waits for its next send: %v", err)
	}
}

func (c *publishedCatchUp) startHolds() record.DeliveryHold {
	c.t.Helper()
	holds := record.DeliveryHold{Claim: string(storedArchitect(c.t, "INFRA-12")), Delivery: "start-delivery"}
	c.write("give the architect the task of a start that names what the catch-up named", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
			values ($1, 'infra', 'INFRA-12', 'INFRA-12', 'architect', 1, 'ses_infra_architect', '', 'ready', 0, 0, 0, 0, '{}')`, holds.Claim); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, $2, 'the start names the decisions', $3, 1, 'implementing')`, holds.Claim, holds.Delivery, c.clock); err != nil {
			return err
		}
		for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
			if _, err := tx.Exec(ctx, "update "+table+" set claimed_by = null, held_by_claim = $1, held_by_delivery = $2", holds.Claim, holds.Delivery); err != nil {
				return err
			}
		}
		return nil
	})
	return holds
}

func (c *publishedCatchUp) awaitBlocked(ctx context.Context, what string, want int, ended ...<-chan error) {
	c.t.Helper()
	testwait.Eventually(c.t, what, func() bool {
		for _, one := range ended {
			select {
			case err := <-one:
				c.t.Fatalf("UNKNOWN: before %s, one of them ended with %v", what, err)
			default:
			}
		}
		var waiting int
		if err := c.pool.QueryRow(ctx, lockwaittest.CountWaiting).Scan(&waiting); err != nil {
			c.t.Fatalf("count the transactions that wait for a lock: %v", err)
		}
		return waiting+c.pool.FactGateWaiting() == want
	})
}

func (c *publishedCatchUp) unsent(id int64) {
	c.t.Helper()
	c.runner.notices = &answeredSend{answer: func(sent outboxPublish) (notify.Published, error) {
		c.t.Errorf("the catch-up of row %d was sent as %s, want no publish", id, sent.key)
		return notify.Published{}, nil
	}}
	var row record.OutboxRow
	c.write("lease the catch-up that waits for its next send", func(ctx context.Context, tx pgx.Tx) error {
		leased, claimed, err := c.runner.records.ClaimRow(ctx, tx, id, c.clock.Add(time.Hour), time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("outbox row %d was not claimed", id)
		}
		row = leased
		return err
	})
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		c.t.Fatalf("decode the catch-up of row %d: %v", id, err)
	}
	if err := c.runner.notice(c.t.Context(), row, payload.(record.Notice)); err != nil {
		c.t.Fatalf("run the catch-up of row %d: %v", id, err)
	}
	c.write("finish the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (c *publishedCatchUp) superseded() *publishedCatchUp {
	c.t.Helper()
	c.generation()
	c.unsent(c.row.ID)
	next := *c
	next.queuedNamingAll()
	return &next
}

func (c *publishedCatchUp) startNames(decision record.ParkedDecision) (named bool) {
	c.t.Helper()
	c.write("compose the task of the architect's next start", func(ctx context.Context, tx pgx.Tx) error {
		root, err := c.runner.records.Issue(ctx, tx, "INFRA-12")
		if err != nil || root == nil {
			return fmt.Errorf("read the root: %v, %w", root, err)
		}
		task, _, err := c.runner.engine.ParkedDecisionTask(ctx, tx, *root)
		named = strings.Contains(task, decision.Ref)
		return err
	})
	return named
}

func (c *publishedCatchUp) finished() {
	c.t.Helper()
	if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", c.row.ID); err != nil {
		c.t.Fatalf("remove the finished row: %v", err)
	}
}

func (c *publishedCatchUp) owesNothing() {
	c.t.Helper()
	if queued := catchUpRows(c.t, c.pool, "INFRA-12"); len(queued) != 0 {
		c.t.Errorf("the outbox holds %d catch-ups, want none", len(queued))
	}
	if owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 0 {
		c.t.Errorf("the decisions owed are %+v, want none: a later catch-up told them", owed)
	}
	if row, kept := readKeptApproval(c.t, c.pool, "INFRA-12"); kept {
		c.t.Errorf("the approval owed is %+v, want none: a later catch-up told it", row)
	}
	if c.startNames(c.answer) {
		c.t.Errorf("the architect's next start names %s, which a later catch-up told", c.answer.Ref)
	}
}

func (c *publishedCatchUp) ends(reason string) {
	c.t.Helper()
	ended := c.storedEnd(reason, c.sent.key)
	c.acknowledged(c.publish(ended))
	c.endedOnce(ended)
	if n := c.givenUp(); n != 0 {
		c.t.Errorf("the intake kept %d failure records of the stored notice, want none", n)
	}
}

func (c *publishedCatchUp) storedEnd(reason, key string) storedNoticeCase {
	c.t.Helper()
	payload, err := json.Marshal(c.sent.payload)
	if err != nil {
		c.t.Fatalf("encode the catch-up: %v", err)
	}
	return expiredNotice().with(c.t, "a catch-up that ended as "+reason, "a-stored-notice-of-a-catch-up", func(body *listenerwire.RoleLaneException) {
		body.Reason, body.OriginalTopic, body.PayloadSummary, body.Payload, body.DedupeKey = reason, c.sent.topic, c.sent.message, string(payload), key
	})
}

func (c *publishedCatchUp) markedUnread(key string) bool {
	c.t.Helper()
	marked, err := store.ReadOnly(c.t.Context(), c.pool, "read the catch-up unread mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return c.runner.records.Processed(ctx, tx, record.KeptUnreadSource, key)
	})
	if err != nil {
		c.t.Fatalf("read the catch-up unread mark for %s: %v", key, err)
	}
	return marked
}

func (c *publishedCatchUp) owes(reason string, approval record.KeptApproval, decisions ...record.ParkedDecision) {
	c.t.Helper()
	var claimed int64
	naming := catchUpsNaming(c.t, c.pool, "INFRA-12", c.row.ID, c.answer.Ref)
	switch reason {
	case listenerwire.ReasonExpired:
		if len(naming) != 1 || namingRef(naming) != 1 {
			c.t.Fatalf("the catch-ups queued once it expired are %v, want one new catch-up that names %s", naming, c.answer.Ref)
		}
		for id := range naming {
			claimed = id
		}
	default:
		if queued := catchUpRows(c.t, c.pool, "INFRA-12"); len(queued) != 0 {
			c.t.Errorf("the outbox holds %d catch-ups once it was refused, want none", len(queued))
		}
		for _, decision := range decisions {
			if !c.startNames(decision) {
				c.t.Errorf("the architect's next start does not name %s, which nobody read", decision.Ref)
			}
		}
	}
	for i := range decisions {
		decisions[i].ClaimedBy = claimed
	}
	owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12")
	if !slices.EqualFunc(owed, decisions, func(got, want record.ParkedDecision) bool {
		same := got.At.Equal(want.At)
		got.At = want.At
		return same && got == want
	}) {
		c.t.Errorf("the decisions owed are %+v, want %+v", owed, decisions)
	}
	want := keptApprovalRow{approved: approval.Approved, latest: approval.Latest, claimedBy: claimed}
	if row, kept := readKeptApproval(c.t, c.pool, "INFRA-12"); kept != (approval.Approved > 0) || kept && row != want {
		c.t.Errorf("the approval owed is %+v (kept %t), want %+v", row, kept, approval)
	}
}

// A stored notice of a reason this daemon does not know, a later writer's, is logged once with its
// reason and its original message's dedupe key, and does nothing else: no copy, no end, no give-up.
// Its catch-up stays without an unread mark. Its fact commits, so it is acknowledged, and the
// ordinary notice stored after it on the same durable proceeds and ends as an expired notice does.
func TestTheDaemonLogsAndAcksAnUnknownReasonOnTheStoredSubject(t *testing.T) {
	t.Parallel()
	c := queuePublishedCatchUp(t)
	r := c.storedNoticeRig
	key := record.OutboxKey(c.row.ID)
	expired := expiredNotice()
	later := c.storedEnd("a_later_reason", key)
	queuedBefore := r.queued()
	r.publish(later)
	last := r.publish(expired)
	r.run(r.connect(), r.handler())
	r.acknowledged(last)

	if info := r.keptInfo(); info.Delivered.Consumer != 2 {
		t.Errorf("%s made %d deliveries of the 2 notices, want each acknowledged at its first delivery", r.keptConsumer(), info.Delivered.Consumer)
	}
	logged := slices.DeleteFunc(r.lines(), func(line map[string]any) bool { return line["reason"] != "a_later_reason" })
	if len(logged) != 1 || logged[0]["key"] != key || logged[0]["notice"] != later.id {
		t.Errorf("the notice of a later reason wrote %v, want one line naming its reason, its dedupe key and its id", logged)
	}
	if c.markedUnread(key) {
		t.Errorf("the daemon marked %s unread for a reason it does not know", key)
	}
	if queued := r.queued(); queued != queuedBefore {
		t.Errorf("the outbox holds %d rows, want the %d it held", queued, queuedBefore)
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

// The handlers that openWorkflow gives the daemon apply a catch-up expiry and mark the original
// send unread. Without the stored notices handler the fact would commit without that mark.
func TestTheDaemonsOwnHandlersApplyAStoredNotice(t *testing.T) {
	t.Parallel()
	c := queuePublishedCatchUp(t)
	w := bootedTickWorkflow(t, c.pool)
	w.outbox = c.runner
	key := record.OutboxKey(c.row.ID)
	if c.markedUnread(key) {
		t.Fatalf("premise: the catch-up %s is already marked unread", key)
	}
	ended := c.storedEnd(listenerwire.ReasonExpired, key)
	if _, err := intake.ApplyFact(pg.Worker(t.Context(), pg.ClassFacts), c.pool, intake.KeptNoticeSource, ended.id,
		intake.KeptNotice{ID: ended.id, Exception: ended.body(t)}, w.consumerHandlers()...); err != nil {
		t.Fatalf("apply the stored notice: %v", err)
	}
	if !c.markedUnread(key) {
		t.Errorf("the workflow handlers did not mark %s unread after applying the stored expiry", key)
	}
	c.endedOnce(ended)
	if ids := c.processed(); !slices.Equal(ids, []string{ended.id}) {
		t.Errorf("the stored notices marked processed are %q, want the whole id %q", ids, ended.id)
	}
}

// endsForItsStoredNotice applies a stored notice of exception through the daemon's own handler, and
// reports whether the daemon ended a notice of its own for it.
func endsForItsStoredNotice(t *testing.T, runner *outbox, id string, exception listenerwire.RoleLaneException) bool {
	t.Helper()
	logs := &syncBuffer{}
	settler := restarted(runner)
	settler.log = slog.New(slog.NewJSONHandler(logs, nil))
	if _, err := intake.ApplyFact(pg.Worker(t.Context(), pg.ClassFacts), runner.pool, intake.KeptNoticeSource, id,
		intake.KeptNotice{ID: id, Exception: exception}, storedNotices{w: &workflowRuntime{outbox: settler}}); err != nil {
		t.Fatalf("apply the stored notice %s: %v", id, err)
	}
	lines := slices.DeleteFunc(jsonLogLines(t, logs.String()), func(line map[string]any) bool { return line["notice"] != id })
	if len(lines) != 1 {
		t.Fatalf("the stored notice %s wrote the lines %v, want one that says what it did", id, lines)
	}
	message := fmt.Sprint(lines[0]["msg"])
	ended := strings.HasPrefix(message, "outbox notice ended undelivered: ")
	if !ended && !strings.HasPrefix(message, "stored notice of this daemon's own send that it does not settle: ") {
		t.Fatalf("the stored notice %s wrote %q, want an end of its notice or a send that it does not settle", id, message)
	}
	return ended
}

func expiryOf(t *testing.T, sent outboxPublish) listenerwire.RoleLaneException {
	t.Helper()
	payload, err := json.Marshal(sent.payload)
	if err != nil {
		t.Fatalf("encode the payload published under %s: %v", sent.key, err)
	}
	return listenerwire.RoleLaneException{OriginalTopic: sent.topic, EventID: "evt-original", Reason: listenerwire.ReasonExpired,
		PayloadSummary: sent.message, Payload: string(payload), DedupeKey: sent.key, Source: "agent"}
}

// A stored notice is this daemon's own only where its lane, in the form with a project or in the one
// without, is that of an architect of this daemon's project, its key is one of the outbox's, and its
// summary names the kind that its body holds and an issue of the project. Any other ends nothing: the
// catch-up whose key it carries gets no unread mark, and nothing is queued for it. The last case is
// the control: the same notice unaltered marks the catch-up unread.
func TestAStoredNoticeThatIsNotOfThisDaemonsNoticeEndsNothing(t *testing.T) {
	t.Parallel()
	c := queuePublishedCatchUp(t)
	key := record.OutboxKey(c.row.ID)
	negative := c.notice
	negative.Resends = -1
	belowZero, err := json.Marshal(negative)
	if err != nil {
		t.Fatalf("encode the catch-up with a negative count of copies: %v", err)
	}
	on := func(lane string) func(*listenerwire.RoleLaneException) {
		return func(body *listenerwire.RoleLaneException) { body.OriginalTopic = "notifications.role." + lane }
	}
	summed := func(summary string) func(*listenerwire.RoleLaneException) {
		return func(body *listenerwire.RoleLaneException) { body.PayloadSummary = summary }
	}
	queuedBefore := c.queued()
	for i, tc := range []struct {
		name string
		edit func(*listenerwire.RoleLaneException)
		ends bool
	}{
		{"another project's architect", on("legion-other-infra-12-architect"), false},
		{"another project's architect on this project's lane", on("INFRA.legion-other-infra-12-architect"), false},
		{"this architect on another project's lane", on("OTHER.legion-infra-infra-12-architect"), false},
		{"this architect on the lane of no project", on("_.legion-infra-infra-12-architect"), false},
		{"a role named like an architect", on("legion-infra-infra-12-x-architect"), false},
		{"a role named like an architect on this project's lane", on("INFRA.legion-infra-infra-12-x-architect"), false},
		{"a phase worker's role", on("legion-infra-infra-12-planner"), false},
		{"the merge queue's READY", func(body *listenerwire.RoleLaneException) {
			body.OriginalTopic, body.PayloadSummary, body.Payload = "notifications.role.merge-queue", "READY #42 at abc123", `"READY #42 at abc123"`
		}, false},
		{"another publisher's key", func(body *listenerwire.RoleLaneException) { body.DedupeKey = "envoy.agent.42" }, false},
		{"another project's issue", summed("catch-up on OTHER-12"), false},
		{"a summary of another kind", summed("held on INFRA-12"), false},
		{"a summary naming no issue", summed("catch-up on everything"), false},
		{"a payload that is not a notice", func(body *listenerwire.RoleLaneException) { body.Payload = `{"kind":"catch-up","packet":"READY"}` }, false},
		{"a negative count of copies", func(body *listenerwire.RoleLaneException) { body.Payload = string(belowZero) }, false},
		{"this architect's own", on("legion-infra-infra-12-architect"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := c.storedEnd(listenerwire.ReasonExpired, key).with(t, tc.name, fmt.Sprintf("a-stored-notice-%d", i), tc.edit)
			if _, err := intake.ApplyFact(pg.Worker(t.Context(), pg.ClassFacts), c.pool, intake.KeptNoticeSource, stored.id,
				intake.KeptNotice{ID: stored.id, Exception: stored.body(t)}, c.handler()); err != nil {
				t.Fatalf("apply the stored notice: %v", err)
			}
			if marked := c.markedUnread(key); marked != tc.ends {
				t.Errorf("the catch-up is marked unread = %t, want %t", marked, tc.ends)
			}
			if queued := c.queued(); !tc.ends && queued != queuedBefore {
				t.Errorf("the outbox holds %d rows, want the %d it held", queued, queuedBefore)
			}
		})
	}
}

// A stored notice ends a notice that names no decision, and then a send of the same attempt is answered
// with a receipt timeout. The daemon records no end of such a notice, so the answer queues one copy,
// and the same answer again queues no second one.
func TestAReceiptTimeoutAfterAStoredNoticeQueuesOneCopyOfAnOrdinaryNotice(t *testing.T) {
	t.Parallel()
	catchUp, err := json.Marshal(record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of INFRA-12",
		CatchUp: &record.CatchUp{Generation: 1, Launch: 99}})
	if err != nil {
		t.Fatalf("encode a catch-up without decisions: %v", err)
	}
	withoutDecisions := expiredNotice().with(t, "a catch-up without decisions that expired", "a-stored-notice-of-a-plain-catch-up",
		func(body *listenerwire.RoleLaneException) {
			body.PayloadSummary, body.Payload = "catch-up on INFRA-12", string(catchUp)
		})
	for _, stored := range []storedNoticeCase{expiredNotice(), refusedNotice(), withoutDecisions} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredNoticeRig(t)
			r.root(phase.Implementing, "in_progress")
			r.run(r.connect(), r.handler())
			r.acknowledged(r.publish(stored))
			r.endedOnce(stored)
			body, row := stored.body(t), rowOf(t, stored)
			answered := record.OutboxRow{ID: row, Kind: record.OutboxKindNotice, Issue: "INFRA-12", Payload: []byte(body.Payload)}
			payload, err := record.DecodeOutboxPayload(answered)
			if err != nil {
				t.Fatalf("decode the notice that ended: %v", err)
			}
			for _, when := range []string{"the receipt timeout", "the same answer again"} {
				if err := r.runner.noticeAnswered(t.Context(), answered, payload.(record.Notice), treeSnapshot{}, storedArchitect(t, "INFRA-12"), body.DedupeKey,
					notify.Published{}, confirmedAnswer(notify.ReasonReceiptTimeout, "ses_infra_architect")); err != nil {
					t.Fatalf("take %s: %v", when, err)
				}
				if copies := r.copiesOf(row); copies != 1 {
					t.Errorf("%d copies after %s, want one", copies, when)
				}
			}
		})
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

// keptDurableOfTheTaskEndRig opens the stored notices' durable of the daemon whose outbox is rig's, on a
// NATS server of the test's own, as newStoredNoticeRigWithin opens INFRA's: the durable reads the
// listener's stored notices of rig's Dispatch project, rig's outbox settles each one inside the
// commit that applies it, and both write rig's log lines. A first boot creates the durable before
// any notice is stored, and its acknowledgement window is ackWait.
func keptDurableOfTheTaskEndRig(t *testing.T, rig *taskFinishedBoundRig, ackWait time.Duration) *storedNoticeRig {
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
	r := &storedNoticeRig{t: t, pool: rig.pool, sup: rig.sup, url: url, admin: admin, stream: stream, runner: rig.runner, logs: rig.logs, clock: rig.clock}
	r.spec = intake.ConsumerSpec{Project: rig.runner.dispatchProject, AckWait: ackWait, NakDelay: 25 * time.Millisecond, Logger: rig.runner.log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the task end's daemon"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the task end's daemon")}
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

// storedTaskEndCase is the listener's stored notice of reason that ends sent, as the listener
// stores it on the kept subject of project under the whole id id: the body applyStored hands
// intake, here for the durable to deliver.
func storedTaskEndCase(t *testing.T, project, reason, id string, sent carriedSend) storedNoticeCase {
	t.Helper()
	lane, ok := strings.CutPrefix(sent.offered.topic, notify.RoleTopicPrefix)
	if !ok {
		t.Fatalf("the listener carried the send to %s, want a role topic", sent.offered.topic)
	}
	body, err := json.Marshal(listenerwire.RoleLaneException{OriginalTopic: sent.offered.topic, EventID: "evt-original", Reason: reason,
		PayloadSummary: sent.offered.message, Payload: string(sent.bytes), DedupeKey: sent.offered.key})
	if err != nil {
		t.Fatalf("encode the stored notice %s of the send under %s: %v", reason, sent.offered.key, err)
	}
	return storedNoticeCase{name: "the stored notice " + reason + " of the task end", subject: "notifications.envoy.kept.daemon." + project + "." + lane,
		id: id, stored: string(body)}
}

// applyStoredNoticeLosingTheAcknowledgement has the durable deliver and apply the stored notice at
// stream sequence seq, and closes the daemon's connection once the notice's commit is in and before
// its acknowledgement goes, as TestTheDaemonAppliesAStoredExpiryNoticeOnce stops its daemon.
func applyStoredNoticeLosingTheAcknowledgement(t *testing.T, kept *storedNoticeRig, seq uint64) {
	t.Helper()
	conn := kept.connect()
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
	done, _ := kept.run(conn, kept.handler(), loseTheAcknowledgement{afterCommit: sync.OnceFunc(func() {
		close(committed)
		<-closed
	})})
	if err := testwait.Receive(t, "the daemon's consumers ending as its connection closes after the stored notice's commit", done); err == nil {
		t.Fatal("the consumers whose connection closed ended with no error")
	}
	if info := kept.keptInfo(); info.AckFloor.Stream >= seq {
		t.Fatalf("the stored notice's acknowledgement reached the server (floor %d at sequence %d), want it lost with the connection", info.AckFloor.Stream, seq)
	}
}

// TestAStoredTaskEndDeliveredAgainAfterARestartIsToldOnce drives a task end through the stored
// notices' durable as the daemon consumes it. The role's store keeps the end's send
// (settleAsStored), and the durable delivers the listener's stored notice that the kept copy
// expired. One commit applies it: intake marks the notice's whole id processed under
// intake.KeptNoticeSource (ApplyFact), and the stored notices handler ends the send and queues one
// copy of the end (keepReportedTaskEnd). The daemon stops before the notice's acknowledgement
// reaches the server. The restarted daemon is delivered the same notice under the same id, finds
// the id processed and drops it as applied, so the end is copied once and a session is told it
// once. The second delivery comes while the copy is still queued, and after a session took the
// copy. In the second case no row of the end is queued, so only the processed mark keeps the
// second delivery from queuing the end again and telling the role twice.
func TestAStoredTaskEndDeliveredAgainAfterARestartIsToldOnce(t *testing.T) {
	t.Parallel()
	const dropped = "an intake fact was delivered again and dropped as already applied"
	for _, arm := range []struct {
		name       string
		takenFirst bool
	}{
		{name: "while its copy is queued"},
		{name: "after a session took its copy", takenFirst: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			kept := keptDurableOfTheTaskEndRig(t, rig, time.Second)
			stored := storedTaskEndCase(t, rig.runner.dispatchProject, listenerwire.ReasonExpired, "a-stored-notice-of-the-task-end", rig.settleAsStored())
			seq := kept.publish(stored)
			applyStoredNoticeLosingTheAcknowledgement(t, kept, seq)
			rig.wantLine("after the stored notice", taskEndStoredEndLine+listenerwire.ReasonExpired, 1)
			rig.wantLine("after the stored notice", taskEndCopiedLine, 1)
			copied := rig.onlyCopy("after the stored notice", 1)
			due := copied.due
			if arm.takenFirst {
				rig.wantTakenOnce("once a session takes the role before the restart", due)
				due = rig.clock.Add(noticeReholdDelays[len(noticeReholdDelays)-1])
			}

			kept.run(kept.connect(), kept.handler())
			kept.acknowledged(seq)
			after := "after the restart's delivery of the same notice"
			want := 1
			if arm.takenFirst {
				want = 0
			}
			if copies := rig.noticeCopies(); len(copies) != want {
				t.Errorf("%s the outbox holds the copies %+v, want %d: the end is copied once", after, copies, want)
			}
			rig.wantTakenOnce("once a session takes the role after the restart", due)
			for _, line := range []struct {
				msg   string
				count int
			}{
				{taskEndStoredEndLine + listenerwire.ReasonExpired, 1},
				{taskEndCopiedLine, 1},
				{taskEndRequeuedLine, 0},
			} {
				if got := linesOf(t, rig.logs, line.msg); len(got) != line.count {
					t.Errorf("%s the outbox logged %d lines %q, want %d", after, len(got), line.msg, line.count)
				}
			}
			if lines := slices.DeleteFunc(kept.lines(), func(line map[string]any) bool {
				delivered, _ := line["delivered"].(float64)
				return line["msg"] != dropped || line["source"] != intake.KeptNoticeSource || line["event_id"] != stored.id || delivered < 2
			}); len(lines) == 0 {
				t.Errorf("%s no line dropped the notice's second delivery as applied under its id, want one", after)
			}
			if got := kept.processed(); !slices.Equal(got, []string{stored.id}) {
				t.Errorf("%s the stored notices marked processed are %q, want its id %q alone", after, got, stored.id)
			}
		})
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

// The daemon recognizes a catch-up sent under a key it kept 100 or 167 hours ago, including a
// key with a refusal suffix. An unkept key for the same row leaves the unread mark absent.
// The recognized key writes the unread mark under the original row identity.
func TestTheDaemonEndsANoticeWhoseKeyWasKept100HoursAgo(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		hours, refusals int
		reason          string
	}{
		{hours: 100, reason: listenerwire.ReasonExpired},
		{hours: 167, reason: listenerwire.ReasonExpired},
		{hours: 1, refusals: 1, reason: listenerwire.ReasonExpired},
		{hours: 100, reason: listenerwire.ReasonRecipientRefused},
	} {
		t.Run(fmt.Sprintf("%s, kept %d hours ago after %d refusals", kept.reason, kept.hours, kept.refusals), func(t *testing.T) {
			t.Parallel()
			c := queuePublishedCatchUp(t)
			createdAt := c.clock.Add(-time.Duration(kept.hours+1) * time.Hour)
			canonical := record.OutboxKey(c.row.ID)
			key := record.AfterRefusals(record.OutboxPublishKey(c.row.ID, createdAt), kept.refusals)
			c.keptBack(key, fmt.Sprintf("%d hours", kept.hours))
			if err := store.KeepPublishedNoticeKey(t.Context(), c.pool, record.OutboxPublishKey(c.row.ID+100, c.clock)); err != nil {
				t.Fatalf("keep the next notice's key: %v", err)
			}
			unkeptKey := record.AfterRefusals(record.OutboxPublishKey(c.row.ID, createdAt.Add(-time.Second)), kept.refusals)
			unkept := c.storedEnd(kept.reason, unkeptKey)
			unkept.id += "-unkept"
			first := c.publish(unkept)
			c.run(c.connect(), c.handler())
			c.acknowledged(first)
			if c.markedUnread(canonical) {
				t.Fatalf("unkept key %s marked %s unread", unkeptKey, canonical)
			}

			ended := c.storedEnd(kept.reason, key)
			c.acknowledged(c.publish(ended))
			if !c.markedUnread(canonical) || c.markedUnread(key) {
				t.Errorf("delivery under %s must mark %s unread under its original row identity", key, canonical)
			}
			c.endedOnce(ended)
			if ids := c.processed(); !slices.Equal(ids, slices.Sorted(slices.Values([]string{unkept.id, ended.id}))) {
				t.Errorf("the stored notices marked processed are %q, want both ids whole", ids)
			}
			if n := c.givenUp(); n != 0 {
				t.Errorf("the intake kept %d failure records of the stored notices, want none", n)
			}
		})
	}
}

// The message to an architect about a closed child's failed check keeps its proof with its key. Its stored
// notice is matched for as long as that key is kept, so after the 72 hours in which a copy could follow it
// still ends its message.
func TestTheDaemonEndsAClosedChildNoticeWhoseKeyWasKept100HoursAgo(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			r := newStoredNoticeRig(t)
			row := record.OutboxRow{ID: 41, Issue: "INFRA-12", CreatedAt: r.clock.Add(-101 * time.Hour)}
			row.FirstPublish = &record.FirstPublish{DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
			notice := record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: closedReholdReason}
			if err := r.runner.keepClosedChildNotice(t.Context(), row, record.ClosedChildCheckNotice{Notice: notice, Proof: closedReholdProof}); err != nil {
				t.Fatalf("keep the notice with its key: %v", err)
			}
			r.keptBack(row.FirstPublish.DedupeKey, "100 hours")
			payload, err := json.Marshal(notice)
			if err != nil {
				t.Fatalf("encode the published notice: %v", err)
			}
			ended := expiredNotice().with(t, "a closed child's notice that ended as "+reason, "a-stored-notice-of-row-41", func(body *listenerwire.RoleLaneException) {
				body.Reason, body.OriginalTopic, body.DedupeKey = reason, storedArchitectTopic(t, "INFRA-1"), row.FirstPublish.DedupeKey
				body.PayloadSummary, body.Payload = noticeSummary(notice.Kind, row.Issue), string(payload)
			})
			last := r.publish(ended)
			r.run(r.connect(), r.handler())
			r.acknowledged(last)
			r.endedOnce(ended)
			if queued := r.queued(); queued != 0 {
				t.Errorf("the outbox holds %d rows, want none", queued)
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
				body.OriginalTopic, body.DedupeKey, body.Reason = controller, record.OutboxPublishKey(83, r.clock), listenerwire.ReasonRecipientRefused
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
