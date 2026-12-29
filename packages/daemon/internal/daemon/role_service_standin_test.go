package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type roleReply struct {
	name    string
	answer  notify.RoleAnswer
	code    int
	lost    bool
	unheard bool
}

var (
	serviceStored       = roleReply{name: "stored", answer: notify.RoleAnswer{Outcome: "stored"}}
	serviceEnded        = roleReply{name: "ended", answer: notify.RoleAnswer{Outcome: "ended", Reason: "expired"}}
	serviceUnclaimed    = serviceRefuses("unclaimed")
	serviceLapsed       = roleReply{name: "refused, its holder unresponsive", answer: notify.RoleAnswer{Outcome: "refused", Reason: "holder_lapsed", Holder: "ses_silent", HolderState: "unresponsive"}}
	serviceGone         = roleReply{name: "refused, its holder gone", answer: notify.RoleAnswer{Outcome: "refused", Reason: "holder_lapsed", Holder: "ses_deleted", HolderState: "gone"}}
	serviceMode         = serviceRefuses("forbidden_mode")
	serviceTooLarge     = serviceRefuses("too_large")
	serviceKeyTaken     = serviceRefuses("key_taken")
	serviceUnknownWord  = serviceRefuses("moved_on")
	serviceCaller       = serviceRefuses(notify.FaultCaller)
	serviceProject      = serviceRefuses(notify.FaultProject)
	serviceUnreadable   = roleReply{name: "the error 400", code: 400}
	serviceForbidden    = roleReply{name: "the error 403", code: 403}
	serviceConflict     = roleReply{name: "the error 409", code: 409}
	serviceBroken       = roleReply{name: "the error 500", code: 500}
	serviceUnavailable  = roleReply{name: "unavailable", answer: notify.RoleAnswer{Outcome: "unavailable", RetryAfter: time.Second}}
	serviceMaybeStored  = roleReply{name: "unavailable, maybe_stored", answer: notify.RoleAnswer{Outcome: "unavailable", Reason: "maybe_stored", RetryAfter: time.Second}}
	serviceSilent       = roleReply{name: "no answer", lost: true}
	errServiceNoAnswer  = errors.New("the role service did not answer")
	errServiceNotReadIn = errors.New("the role service answered unavailable")
)

func serviceRefuses(reason string) roleReply {
	return roleReply{name: "refused, " + reason, answer: notify.RoleAnswer{Outcome: "refused", Reason: reason}}
}

func serviceDelivers(session string, epoch uint64) roleReply {
	return roleReply{name: "delivered to " + session, answer: notify.RoleAnswer{Outcome: "delivered", Holder: session, HolderState: "live", Epoch: epoch}}
}

func (r roleReply) decides() bool {
	return !r.lost && r.code == 0 && r.answer.Outcome != "unavailable"
}

type roleSend struct {
	topic, message, key, payload string
}

type roleServiceStandIn struct {
	t         *testing.T
	mu        sync.Mutex
	reply     roleReply
	decided   map[string]roleReply
	sent      []roleSend
	reached   map[string][]string
	holders   map[string]notify.Holder
	unread    error
	undecided string
	answered  func(roleReply)
}

func newRoleService(t *testing.T, reply roleReply) *roleServiceStandIn {
	return &roleServiceStandIn{t: t, reply: reply, decided: map[string]roleReply{}, reached: map[string][]string{}, holders: map[string]notify.Holder{}}
}

func (s *roleServiceStandIn) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return notify.Published{}, err
	}
	if !strings.HasPrefix(topic, notify.RoleTopicPrefix) {
		s.t.Errorf("the role service was sent %s, which is no role's topic", topic)
	}
	s.mu.Lock()
	s.sent = append(s.sent, roleSend{topic: topic, message: message, key: key, payload: string(encoded)})
	reply, repeated := s.decided[key]
	if !repeated {
		reply = s.reply
		if reply.decides() {
			s.decided[key] = reply
		}
		if reply.answer.Outcome == "delivered" {
			s.reached[reply.answer.Holder] = append(s.reached[reply.answer.Holder], key)
		}
	}
	answered, unheard := s.answered, s.reply.unheard
	s.mu.Unlock()
	if answered != nil {
		answered(reply)
	}
	switch {
	case reply.lost, unheard:
		return notify.Published{}, &notify.UndecidedError{Role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), Answer: notify.AnswerNone, Err: errServiceNoAnswer}
	case reply.code != 0:
		return notify.Published{}, notify.RoleServiceError(topic, reply.code, "refused by the stand-in")
	}
	return reply.answer.Published(topic)
}

func (s *roleServiceStandIn) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return s.Publish(ctx, topic, message, payload, key)
}

func (s *roleServiceStandIn) RoleHolder(_ context.Context, role string) (notify.Holder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.undecided != "" {
		return notify.Holder{}, &notify.UndecidedError{Role: role, Answer: s.undecided, Err: errServiceNotReadIn}
	}
	return s.holders[role], s.unread
}

func (s *roleServiceStandIn) WaitsForAnswer() bool { return true }

func (s *roleServiceStandIn) answers(reply roleReply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = reply
}

func (s *roleServiceStandIn) holds(role, session string, epoch uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holders[role] = notify.Holder{Session: session, State: notify.StateLive, Epoch: epoch, Side: notify.RoleService}
}

func (s *roleServiceStandIn) sends() []roleSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *roleServiceStandIn) keys() []string {
	var keys []string
	for _, sent := range s.sends() {
		keys = append(keys, sent.key)
	}
	return keys
}

func (s *roleServiceStandIn) keysThatReached(session string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reached[session])
}

type servedRow struct {
	refusalRow
	runner  *outbox
	service *roleServiceStandIn
	id      int64
	topic   string
	role    string
	target  string
}

func (row refusalRow) served(t *testing.T, reply roleReply) *servedRow {
	t.Helper()
	listener := newListenerStandIn(t, 0, "")
	runner, id, topic := row.queue(t, listener)
	r := &servedRow{refusalRow: row, runner: runner, service: newRoleService(t, reply), id: id, topic: topic,
		role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), target: "ses_live"}
	for role, session := range listener.holders {
		r.service.holds(role, session, 0)
	}
	if row.heldMessage {
		r.target = launchSession(t, runner, r.role)
	}
	if row.kind == record.OutboxKindControllerNotice {
		r.target = "ses_controller"
	}
	r.service.holds(r.role, r.target, 0)
	runner.notices = epochKeeper{Roles: r.service, pool: runner.pool, log: quietLogger()}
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
