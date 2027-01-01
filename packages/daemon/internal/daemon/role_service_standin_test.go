package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// The replies that are the contract's shared examples are functions, so a test reads the contract's file when it takes
// one and loading the test binary reads no file. //packages/daemon:rig_test_binaries runs this binary where the file
// is not.
var (
	serviceStored      = sharedReply("stored")
	serviceEnded       = sharedReply("ended as expired")
	serviceEndedUnread = sharedReply("ended as recipient_refused")
	serviceUnclaimed   = sharedReply("refused as unclaimed")
	serviceLapsed      = func() rolestandin.Reply { return rolestandin.Lapsed("ses_silent", native.HolderUnresponsive) }
	serviceGone        = func() rolestandin.Reply { return rolestandin.Lapsed("ses_deleted", native.HolderGone) }
	serviceMode        = sharedReply("refused as forbidden_mode")
	serviceTooLarge    = sharedReply("refused as too_large")
	serviceKeyTaken    = sharedReply("refused as key_taken")
	serviceUnknownWord = sharedReply("refused for a reason that this build does not know")
	serviceCaller      = sharedReply("refused as forbidden_caller")
	serviceProject     = sharedReply("refused as topic_not_in_project")
	serviceUnavailable = sharedReply("unavailable")
	serviceMaybeStored = sharedReply("unavailable while the message may be stored")
	serviceLimited     = sharedReply("unavailable to a sender past its rate")
	serviceGarbled     = func() rolestandin.Reply {
		return rolestandin.Reply{Name: "an answer that cannot be read", Answer: serviceUnavailable().Answer, Unheard: true}
	}
)

var (
	serviceUnreadable = rolestandin.Reply{Name: "the error 400", Code: 400}
	serviceForbidden  = rolestandin.Reply{Name: "the error 403", Code: 403}
	serviceConflict   = rolestandin.Reply{Name: "the error 409", Code: 409}
	serviceBroken     = rolestandin.Reply{Name: "the error 500", Code: 500}
	serviceSilent     = rolestandin.Reply{Name: "no answer", Silent: true}
	leaseUnavailable  = &native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 1000}
	leaseNotAllowed   = &native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
)

func sharedReply(name string) func() rolestandin.Reply {
	return func() rolestandin.Reply { return rolestandin.Example(name) }
}

type noticeNobodyHolds struct {
	refusalRow
	parked, starts int
}

var noticesNobodyHolds = []noticeNobodyHolds{
	{parked: 1, refusalRow: refusalRow{name: "a person's decision whose architect has failed", kind: record.OutboxKindNotice,
		queue: func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueNoticeOn(t, listener, "LEGION-1", record.Notice{Kind: "design-changes-requested", Version: 3, Actor: "user:alice",
				Ref: "dispatch://LEGION-1/spec", Artifact: "artifact-spec", Reason: "Name the fallback."}, supervise.StateFailed, "ses_old")
		}}},
	{starts: 1, refusalRow: refusalRow{name: "a notice whose architect's session has ended", kind: record.OutboxKindNotice,
		queue: func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueNotice(t, listener, supervise.StateQueued, "ses_old")
		}}},
}

type servedRow struct {
	refusalRow
	runner   *outbox
	service  *rolestandin.Service
	listener *listenerStandIn
	id       int64
	topic    string
	role     string
	target   string
}

func (row refusalRow) served(t *testing.T, reply rolestandin.Reply) *servedRow {
	t.Helper()
	listener := newListenerStandIn(t, 0, "")
	runner, id, topic := row.queue(t, listener)
	r := &servedRow{refusalRow: row, runner: runner, service: rolestandin.New(t, "legion", reply), listener: listener, id: id, topic: topic,
		role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), target: "ses_live"}
	for role, session := range listener.holders {
		r.service.Holds(role, session, notify.StateLive, 0)
	}
	if row.heldMessage {
		r.target = launchSession(t, runner, r.role)
	}
	if row.kind == record.OutboxKindControllerNotice {
		r.target = "ses_controller"
	}
	r.service.Holds(r.role, r.target, notify.StateLive, 0)
	runner.notices = plan{roleService: r.service.Client()}.roles(listener.url, runner.pool, quietLogger())
	return r
}

func (r *servedRow) run(t *testing.T, after time.Duration) {
	t.Helper()
	runRowAt(t, r.runner, r.id, after)
}

func (r *servedRow) waits(t *testing.T) bool {
	t.Helper()
	_, waits := outboxRowOf(t, r.runner.pool, r.id)
	return waits
}

func (r *servedRow) lastError(t *testing.T) string {
	t.Helper()
	var said string
	if err := r.runner.pool.QueryRow(t.Context(), `select last_error from outbox where id = $1`, r.id).Scan(&said); err != nil {
		t.Fatal(err)
	}
	return said
}

func roleStarts(t *testing.T, r *outbox) int {
	t.Helper()
	return outboxRowsOfKindAnywhere(t, r.pool, record.OutboxKindSupervise)
}

func keptDecisionCount(t *testing.T, r *outbox) int {
	t.Helper()
	var parked int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from parked_decisions`).Scan(&parked); err != nil {
		t.Fatal(err)
	}
	return parked
}

func (l *listenerStandIn) publishAt(t *testing.T, i int) listenerwire.PublishRequest {
	t.Helper()
	sent := l.publishes()
	if len(sent) <= i {
		t.Fatalf("the listener got %d publishes, want at least %d", len(sent), i+1)
	}
	return sent[i]
}

func seenEpoch(t *testing.T, runner *outbox, role string, epoch uint64) {
	t.Helper()
	if _, err := runner.pool.Exec(t.Context(), `insert into role_epochs (role, epoch) values ($1, $2)
		on conflict (role) do update set epoch = excluded.epoch`, role, int64(epoch)); err != nil {
		t.Fatal(err)
	}
}

func epochOf(t *testing.T, runner *outbox, role claim.Token) uint64 {
	t.Helper()
	var epoch int64
	if err := runner.pool.QueryRow(t.Context(), `select coalesce((select epoch from role_epochs where role = $1), 0)`, string(role)).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	return uint64(epoch)
}
