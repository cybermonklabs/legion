package main

//ci:reads packages/contracts/fixtures/role-notices/session.json TestWriteTheRoleDeadLetterFixture holds the committed fixture to the dead letters the production builder writes (os.ReadFile, ../../../contracts/fixtures/role-notices)

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
)

// TestTheListenerReadsLostAndUnknownDeadLetterReasons holds how a walk reads a dead letter's claim
// whose reason the listener itself never writes (keptCopyClaimOf), and what it ends the copy with
// (judgeKeptRoleCopy). A loss's claim, lost, is a loss's claim, and lost_unconfirmed one with the
// qualifier of a forward that may have reached the holder; a refusal's claim, recipient_refused, is
// a refusal's. Each ends the copy with a dead letter of that same reason, the qualifier still on the
// drop, whatever the copy's age by the walk's clock, and reports no expired copy. A claim that names
// a reason this build does not know, qualified or not, falls back to an expiry claim without the
// qualifier. No claim is refused. Each drop is written back into the claim it was read from
// (claimReason), so a walk that takes it over again judges it alike, and its dead letter goes to
// the sender's agent subject under the copy's own key, as every listener dead letter does. A copy
// Dispatch answers for is ended with an expiry notice in its place, and the notice names the loss or
// the refusal its claim names as its final reason (keptCopyFinalReason), the qualifier still on it;
// an expiry's notice names none and leaves final_reason out, as the listener's notice always has. A
// copy whose publish named no sender session, owed no dead letter, is ended under a loss's claim
// with an ERROR line naming the loss, a failed delivery and a count of a copy that ended untold.
//
// It fails if a walk reads lost as expiry: the loss rows judge an expired drop, reported as an
// expired copy, and the loss's notice names no final reason. It fails if a walk reads an unknown
// reason as a loss or refuses it: the fallback rows read another claim.
func TestTheListenerReadsLostAndUnknownDeadLetterReasons(t *testing.T) {
	t.Parallel()
	const role, sender = "lost-claim-role", "ses_lost_claim_sender"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	copied := contracts.Envelope{
		EventID: "evt_lost_claim", Source: "agent", SourceSession: sender, Topic: contracts.RoleTopicPrefix + role,
		DedupeKey: bus.PublishDedupePrefix + "lost-claim-key", PayloadSummary: "a message whose claim names its end", TraceID: "trace-lost-claim",
	}
	data, err := json.Marshal(copied)
	if err != nil {
		t.Fatalf("encode the copy: %v", err)
	}
	stored.Data = data
	const key = "envoy.dead-letter." + role + ".7"
	for _, tc := range []struct {
		name       string
		deadLetter string
		want       keptCopyClaim
		reason     rolenotice.Reason
		forwarded  bool
		// rewritten is the dead_letter value the claim of the drop carries.
		rewritten string
	}{
		{"a loss", "lost", keptCopyClaim{kind: keptCopyLostClaimed}, rolenotice.Lost, false, "lost"},
		{"a loss of a copy whose forward was claimed", "lost_unconfirmed", keptCopyClaim{kind: keptCopyLostClaimed, unconfirmed: true}, rolenotice.Lost, true, "lost_unconfirmed"},
		{"a recipient's refusal", "recipient_refused", keptCopyClaim{kind: keptCopyRefusedClaimed}, rolenotice.RecipientRefused, false, "recipient_refused"},
		{"a reason this build does not know", "retired", keptCopyClaim{kind: keptCopyExpiryClaimed}, rolenotice.Expired, false, "expired"},
		{"a qualified reason this build does not know", "retired_unconfirmed", keptCopyClaim{kind: keptCopyExpiryClaimed}, rolenotice.Expired, false, "expired"},
	} {
		claim := keptCopyClaimOf(bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: tc.deadLetter}, stored.Sequence)
		if claim != tc.want {
			t.Fatalf("%s: the claim %q is read as %+v, want %+v", tc.name, tc.deadLetter, claim, tc.want)
		}
		for _, at := range []time.Duration{30 * time.Minute, 3 * time.Hour} {
			verdict := judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, "", session.SessionEntry{}, stored, claim,
				func() time.Time { return stored.Time.Add(at) }, func(string, string) bool { return false })
			if verdict.step != keptCopyDeadLetter || verdict.drop.Reason != tc.reason || verdict.drop.Forwarded != tc.forwarded {
				t.Fatalf("%s, taken over %s after the keep: judged %+v, want the %s dead letter with forwarded %t", tc.name, at, verdict, tc.reason, tc.forwarded)
			}
			if expired := verdict.report != nil; expired != (tc.reason == rolenotice.Expired) {
				t.Fatalf("%s, taken over %s after the keep: reported as an expired copy %t, want %t", tc.name, at, expired, tc.reason == rolenotice.Expired)
			}
			if got := claimReason(verdict.drop); got != tc.rewritten {
				t.Fatalf("%s, taken over %s after the keep: the drop is claimed as %q, want %q", tc.name, at, got, tc.rewritten)
			}
			letter, msgID := keptRoleDeadLetter(role, stored, verdict.item, verdict.at, verdict.drop)
			if msgID != key || letter.DedupeKey != key || letter.EventID != rolenotice.KeyedEventID(key) {
				t.Fatalf("%s: the dead letter goes under message id %q with dedupe key %q and event id %q, want the copy's own key %q and its keyed event id",
					tc.name, msgID, letter.DedupeKey, letter.EventID, key)
			}
			if letter.Source != "envoy" || letter.SourceSession != "" || letter.Topic != contracts.LegacyAgentSubject(sender) ||
				letter.SourceEventID != copied.EventID || letter.ReadState != nil || letter.IssuedAt != stored.Time.Add(at).UnixMilli() {
				t.Fatalf("%s: the dead letter is %+v, want one from envoy on %s naming event %s, dated when the walk judged it, with no read state",
					tc.name, letter, contracts.LegacyAgentSubject(sender), copied.EventID)
			}
		}
	}

	// A copy Dispatch answers for - an outbox copy - is owed an expiry notice in place of a dead
	// letter, and the notice carries the claim's loss or refusal as its final reason.
	outbox := outboxCopy(role, sender, "an outbox copy whose claim names its end")
	outboxData, err := json.Marshal(outbox)
	if err != nil {
		t.Fatalf("encode the outbox copy: %v", err)
	}
	dispatchCopy := stored
	dispatchCopy.Data = outboxData
	for _, tc := range []struct {
		deadLetter, finalReason string
		forwarded               bool
	}{
		{"lost", bus.KeptExpiryFinalReasonLost, false},
		{"lost_unconfirmed", bus.KeptExpiryFinalReasonLost, true},
		{"recipient_refused", bus.KeptExpiryFinalReasonRecipientRefused, false},
		{"expired", "", false},
	} {
		verdict := judgeKeptRoleCopy(listenerDeliveryHandlerConfig{}, role, "", session.SessionEntry{}, dispatchCopy,
			keptCopyClaimOf(bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: tc.deadLetter}, dispatchCopy.Sequence),
			func() time.Time { return dispatchCopy.Time.Add(3 * time.Hour) }, nil)
		if verdict.step != keptCopyExpiryNotice {
			t.Fatalf("the outbox copy under the claim %q is judged %+v, want an expiry notice to Dispatch", tc.deadLetter, verdict)
		}
		notice := keptCopyExpiry(role, dispatchCopy, verdict.item, verdict.at, verdict.drop)
		encoded, err := json.Marshal(notice)
		if err != nil {
			t.Fatalf("encode the notice: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatalf("decode the notice's fields: %v", err)
		}
		_, named := fields["final_reason"]
		if notice.FinalReason != tc.finalReason || named != (tc.finalReason != "") || notice.ForwardUnconfirmed != tc.forwarded || notice.EventID != outbox.EventID {
			t.Fatalf("the notice of the outbox copy under the claim %q is %s, want final reason %q (present %t) and forward_unconfirmed %t for event %s",
				tc.deadLetter, encoded, tc.finalReason, tc.finalReason != "", tc.forwarded, outbox.EventID)
		}
	}

	// A copy that names no sender session is owed no dead letter: a loss's claim on it ends it in
	// one cursor write, and its report says so.
	untold := copied
	untold.SourceSession = ""
	untoldData, err := json.Marshal(untold)
	if err != nil {
		t.Fatalf("encode the copy with no sender: %v", err)
	}
	unanswered := stored
	unanswered.Data = untoldData
	var logs strings.Builder
	counts := metrics.New()
	cfg := listenerDeliveryHandlerConfig{
		logger:                     logging.NewWithWriter("test", &logs),
		messagesDelivered:          counts.NewCounter("test_messages_delivered", "test"),
		roleKeptExpiredUnaccounted: counts.NewCounter(hourExpiredUnaccounted, "test"),
	}
	verdict := judgeKeptRoleCopy(cfg, role, "", session.SessionEntry{}, unanswered,
		keptCopyClaimOf(bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "lost_unconfirmed"}, unanswered.Sequence),
		func() time.Time { return unanswered.Time.Add(time.Minute) }, nil)
	if verdict.step != keptCopyEnd || verdict.drop.Reason != rolenotice.Lost || verdict.report == nil {
		t.Fatalf("a loss's claim on a copy with no sender is judged %+v, want its end in one write for the loss, with a report", verdict)
	}
	verdict.report()
	lines := linesIn(logs.String(), keptTerminalUntoldLines[rolenotice.Lost], nil)
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["reason"] != string(rolenotice.Lost) ||
		lines[0]["event_id"] != copied.EventID || lines[0]["sequence"] != float64(unanswered.Sequence) || lines[0]["forward_unconfirmed"] != true {
		t.Fatalf("want one ERROR naming the lost copy, its reason and its forward that may have reached the holder:\n%s", logs.String())
	}
	if body := string(counts.Text("test_messages_delivered")); !strings.Contains(body, `test_messages_delivered{delivery_status="failed"} 1`+"\n") {
		t.Fatalf("want one failed delivery: %s", body)
	}
	if body := string(counts.Text(hourExpiredUnaccounted)); !strings.Contains(body, hourExpiredUnaccounted+" 1\n") {
		t.Fatalf("want one kept copy counted as ended untold: %s", body)
	}
}

// readStateForms are the four forms a dead letter's read state takes: absent, and present as
// unknown, as a value no reader of this build knows, and as the empty string.
var readStateForms = []struct {
	name  string
	state *string
}{
	{"absent", nil},
	{"unknown", new("unknown")},
	{"unfamiliar", new("some-future-state")},
	{"empty", new("")},
}

// TestRoleDeadLetterReadStateIsOptionalAndOpen holds the production builder of a role dead letter
// (internal/rolenotice) to its two identities and to its open, optional read state. The service's
// letter (rolenotice.ServiceDeadLetter), given the complete notice id
// role-expired:<publication id>:<nonce>, carries that whole id as both its event id and its dedupe
// key, comes from envoy on the sender's agent subject and names the dropped message as its source
// event. Its read state is left out of the encoded letter when the drop names none, and every
// present value - unknown, one no reader knows and the empty string - is carried verbatim, and
// decodes back as the same present value. The reason chooses the letter whatever the read state:
// in every form a loss's letter is not an expiry's, and the three present values give one letter,
// which is not the absent form's. The listener's own letter (keptRoleDeadLetter, through
// rolenotice.ListenerDeadLetter) keeps its identity in every form: its message id and its dedupe key
// envoy.dead-letter.<role>.<the copy's sequence>, and its event id the first 32 hex characters of
// that key's SHA-256. The daemon's body the listener writes on its exception envelope
// (deliveryExceptionEnvelope; listenerwire.RoleLaneException, which is bus.KeptDaemonNotice too),
// decoded and given each form, encodes the read state beside its reason, and its payload is the
// original strict notice whole, with no read state inside it.
//
// It fails if the builder drops a present read state, closes it to the values it knows, or merges
// the empty string into absence: a present form's row then reads no read state, or another one. It
// fails if the daemon's body puts the read state inside the original payload: the decode row then
// reads no read state beside the reason, or a payload that is not the original.
func TestRoleDeadLetterReadStateIsOptionalAndOpen(t *testing.T) {
	t.Parallel()
	const role, sender = "read-state-role", "ses_read_state_sender"
	const noticeID = "role-expired:01a26a0e-7c41-7d2f-9b8e-000000004801:3c9e1f0a7b2d4e86"
	kept := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	copied := contracts.Envelope{
		EventID: "evt_read_state", Source: "agent", SourceSession: sender, Topic: contracts.RoleTopicPrefix + role,
		DedupeKey: bus.PublishDedupePrefix + "read-state-key", PayloadSummary: "a message whose readers Envoy cannot name", TraceID: "trace-read-state",
	}
	notice := func(reason rolenotice.Reason, state *string) rolenotice.Notice {
		return rolenotice.Notice{
			Role: role, Copy: copied, Key: "read-state-key", KeptAt: kept, DroppedAt: kept.Add(72 * time.Hour),
			Drop: rolenotice.Drop{Reason: reason, ReadState: state},
		}
	}
	// readStateIn fails t unless encoded, which decodes to the read state decoded, carries state as
	// it was given: no read_state key for an absent one, and the very string for a present one.
	readStateIn := func(t *testing.T, name string, encoded []byte, decoded, state *string) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatalf("%s: decode the fields: %v", name, err)
		}
		raw, present := fields["read_state"]
		if state == nil {
			if present || decoded != nil {
				t.Fatalf("%s: carries read_state %s, want none: the drop named none", name, raw)
			}
			return
		}
		want, err := json.Marshal(*state)
		if err != nil {
			t.Fatal(err)
		}
		if !present || !bytes.Equal(raw, want) || decoded == nil || *decoded != *state {
			t.Fatalf("%s: carries read_state %s (present %t), decoded as %v, want %s kept verbatim", name, raw, present, decoded, want)
		}
	}
	readStateOf := func(t *testing.T, name string, letter contracts.Envelope, state *string) {
		t.Helper()
		encoded, err := json.Marshal(letter)
		if err != nil {
			t.Fatalf("%s: encode the letter: %v", name, err)
		}
		var decoded contracts.Envelope
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("%s: decode the letter: %v", name, err)
		}
		readStateIn(t, name, encoded, decoded.ReadState, state)
	}

	letters := map[rolenotice.Reason]map[string]string{}
	for _, reason := range []rolenotice.Reason{rolenotice.Expired, rolenotice.Lost} {
		letters[reason] = map[string]string{}
		for _, form := range readStateForms {
			name := string(reason) + " with read state " + form.name
			letter := rolenotice.ServiceDeadLetter(notice(reason, form.state), noticeID)
			if letter.EventID != noticeID || letter.DedupeKey != noticeID {
				t.Fatalf("%s: event id %q and dedupe key %q, want both the complete notice id %q", name, letter.EventID, letter.DedupeKey, noticeID)
			}
			if letter.Source != "envoy" || letter.SourceSession != "" || letter.Topic != contracts.LegacyAgentSubject(sender) || letter.SourceEventID != copied.EventID {
				t.Fatalf("%s: the letter is %+v, want one from envoy on %s naming event %s", name, letter, contracts.LegacyAgentSubject(sender), copied.EventID)
			}
			if err := letter.Validate(); err != nil {
				t.Fatalf("%s: the letter is no valid envelope: %v", name, err)
			}
			readStateOf(t, name, letter, form.state)
			letters[reason][form.name] = letter.PayloadSummary + "\n" + letter.Payload
		}
	}
	for _, form := range readStateForms {
		if letters[rolenotice.Lost][form.name] == letters[rolenotice.Expired][form.name] {
			t.Errorf("with read state %s, the letter of a loss is the letter of an expiry: the read state chose the letter, not the reason", form.name)
		}
	}
	for reason, byForm := range letters {
		if byForm["unknown"] != byForm["unfamiliar"] || byForm["unknown"] != byForm["empty"] {
			t.Errorf("the %s letters of the three present read states differ: a present value is carried, not read", reason)
		}
		if byForm["unknown"] == byForm["absent"] {
			t.Errorf("the %s letter with a read state is the letter with none", reason)
		}
	}

	stored := bus.StoredMessage{Sequence: 41, Time: kept, MsgID: bus.KeptMsgID(copied.DedupeKey, role)}
	key := "envoy.dead-letter." + role + ".41"
	sum := sha256.Sum256([]byte(key))
	for _, form := range readStateForms {
		name := "the listener's letter with read state " + form.name
		letter, msgID := keptRoleDeadLetter(role, stored, copied, kept.Add(time.Hour+time.Minute), rolenotice.Drop{Reason: rolenotice.Expired, ReadState: form.state})
		if msgID != key || letter.DedupeKey != key || letter.EventID != hex.EncodeToString(sum[:16]) {
			t.Fatalf("%s: message id %q, dedupe key %q and event id %q, want %q, %q and %q", name, msgID, letter.DedupeKey, letter.EventID, key, key, hex.EncodeToString(sum[:16]))
		}
		readStateOf(t, name, letter, form.state)
	}

	const original = `{"kind":"design-approved","version":3}`
	forwarded := copied
	forwarded.Payload = original
	exception, err := deliveryExceptionEnvelope(forwarded, "delivery_failed", sender, 0)
	if err != nil {
		t.Fatalf("build the listener's exception envelope: %v", err)
	}
	for _, form := range readStateForms {
		name := "the daemon's body with read state " + form.name
		var body bus.KeptDaemonNotice
		if err := json.Unmarshal([]byte(exception.Payload), &body); err != nil {
			t.Fatalf("%s: decode the listener's body: %v", name, err)
		}
		body.ReadState = form.state
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("%s: encode: %v", name, err)
		}
		var decoded bus.KeptDaemonNotice
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		readStateIn(t, name, encoded, decoded.ReadState, form.state)
		var inside map[string]json.RawMessage
		if decoded.Payload != original || json.Unmarshal([]byte(decoded.Payload), &inside) != nil {
			t.Fatalf("%s: carries payload %q, want the original notice %s whole", name, decoded.Payload, original)
		}
		if raw, ok := inside["read_state"]; ok {
			t.Fatalf("%s: carries read_state %s inside the original notice", name, raw)
		}
	}
}

// TestRoleDeadLetterOfARefusalIsNotTheLetterOfAnExpiry holds the production builder of a role dead
// letter (internal/rolenotice) to the reason of a recipient's refusal: of one unqualified notice -
// no forward that may have reached the holder, no read state - that differs only in its reason, the
// refusal's letter and the expiry's have different summaries and different texts, with and without
// a known holder, in the service's letter (rolenotice.ServiceDeadLetter) and in the listener's
// (rolenotice.ListenerDeadLetter). A refusal's notice carries no read state, so the letter's
// summary and text are all that tell its sender the holder refused the message.
//
// It fails if the builder tells recipient_refused as an expiry: each refusal letter is then its
// expiry letter.
func TestRoleDeadLetterOfARefusalIsNotTheLetterOfAnExpiry(t *testing.T) {
	t.Parallel()
	const role, sender = "refusal-letter-role", "ses_refusal_letter_sender"
	const noticeID = "role-expired:01a26a0e-7c41-7d2f-9b8e-000000004901:5d1e3a7c9b0f2468"
	kept := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	copied := contracts.Envelope{
		EventID: "evt_refusal_letter", Source: "agent", SourceSession: sender, Topic: contracts.RoleTopicPrefix + role,
		DedupeKey: bus.PublishDedupePrefix + "refusal-letter-key", PayloadSummary: "a message the holder refused", TraceID: "trace-refusal-letter",
	}
	builders := []struct {
		name  string
		build func(rolenotice.Notice) contracts.Envelope
	}{
		{"the service's letter", func(n rolenotice.Notice) contracts.Envelope { return rolenotice.ServiceDeadLetter(n, noticeID) }},
		{"the listener's letter", func(n rolenotice.Notice) contracts.Envelope {
			letter, _ := rolenotice.ListenerDeadLetter(n, 9)
			return letter
		}},
	}
	for _, holder := range []string{"", "ses_refusal_letter_holder"} {
		notice := func(reason rolenotice.Reason) rolenotice.Notice {
			return rolenotice.Notice{
				Role: role, Copy: copied, Key: "refusal-letter-key", KeptAt: kept, DroppedAt: kept.Add(20 * time.Minute),
				Drop: rolenotice.Drop{Reason: reason, Holder: holder},
			}
		}
		for _, builder := range builders {
			name := builder.name + " with holder " + strconv.Quote(holder)
			refused, expired := builder.build(notice(rolenotice.RecipientRefused)), builder.build(notice(rolenotice.Expired))
			for _, letter := range []contracts.Envelope{refused, expired} {
				if err := letter.Validate(); err != nil {
					t.Fatalf("%s: the letter is no valid envelope: %v", name, err)
				}
				if letter.ReadState != nil {
					t.Fatalf("%s: the letter carries read state %q, want none: the notice named none", name, *letter.ReadState)
				}
			}
			if refused.PayloadSummary == expired.PayloadSummary {
				t.Errorf("%s: a refusal's summary is an expiry's: %q", name, refused.PayloadSummary)
			}
			if refused.Payload == expired.Payload {
				t.Errorf("%s: a refusal's text is an expiry's:\n%s", name, refused.Payload)
			}
		}
	}
}

// roleDeadLetterFixture is where TestWriteTheRoleDeadLetterFixture writes the dead letters the
// production builder (internal/rolenotice) makes, beside the other producer-written stored role
// notices (internal/bus's role_notice_fixtures_test.go), in their shape, for the session readers of
// other packages to decode.
const roleDeadLetterFixture = "../../../contracts/fixtures/role-notices/session.json"

// roleDeadLetterTraceID is the trace id every letter of the fixture carries in place of the one the
// builder drew (id.New), so the file is the same bytes on every run; no reader takes a meaning from
// a trace id.
const roleDeadLetterTraceID = "7d1e4f0a9c2b48e6b3a5d7c9e1f2a4b6"

// roleDeadLetterCase is one stored dead letter of the fixture as its producer stores it: the
// subject, the Nats-Msg-Id - the complete notice id of a service's letter, the copy's key of the
// listener's - and the encoded envelope. Facts names where an unknown read state came from, for the
// letter of a message recovery carried: the wire form is the same as any other letter's.
type roleDeadLetterCase struct {
	Name      string `json:"name"`
	Facts     string `json:"facts,omitempty"`
	Subject   string `json:"subject"`
	NatsMsgID string `json:"nats_msg_id"`
	Body      string `json:"body"`
}

// The controlled facts of a letter whose message recovery carried: an admission no handled
// receipt settled, copied after acknowledged lease writes may have been lost, and an admission
// rebuilt from a stored message that no surviving record named. Both carry read state unknown.
const (
	roleDeadLetterRecoveredUnsettled = "recovered-unsettled"
	roleDeadLetterRebuiltOrphan      = "rebuilt-orphan"
)

// roleDeadLetterNoticeID is the complete id a service's notice goes under, role-expired:<publication
// id>:<nonce>. Only the producer builds it: a reader applies the whole value and never parses it.
func roleDeadLetterNoticeID(publication, nonce string) string {
	return "role-expired:" + publication + ":" + nonce
}

// TestWriteTheRoleDeadLetterFixture writes the session's dead letters, as the production builder
// makes them, into packages/contracts/fixtures/role-notices/session.json under -update, and then
// holds the committed file to them: a change to the builder, or a hand edit of the file, is red here
// until the file is written again. The service's letters (rolenotice.ServiceDeadLetter) are an
// expiry and a loss with each read-state form - absent, unknown, a value no reader knows and the
// empty string - a recipient's refusal, the recovered-unsettled and rebuilt-orphan facts of each,
// the expiry stored again under its complete id, and a second complete id under the publication of
// the first. The listener's own letter (keptRoleDeadLetter) goes under the copy's key. Each is stored
// on the sender's agent subject; a service's letter carries its complete id as its event id and its
// dedupe key, which the fixture's Nats-Msg-Id names too.
func TestWriteTheRoleDeadLetterFixture(t *testing.T) {
	t.Parallel()
	const role, sender, refuser = "legion-infra-infra-12-architect", "ses_infra_sender", "ses_infra_architect"
	kept := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	copyOf := func(n int) contracts.Envelope {
		return contracts.Envelope{
			EventID: "evt_infra_12_" + strconv.Itoa(n), Source: "agent", SourceSession: sender,
			Topic: contracts.RoleSubject("INFRA", role), DedupeKey: bus.PublishDedupePrefix + "infra-12-design-approved-" + strconv.Itoa(n),
			IssuedAt: kept.Add(time.Duration(n) * time.Minute).UnixMilli(), PayloadSummary: "design-approved on INFRA-12, version " + strconv.Itoa(n),
			Payload: `{"kind":"design-approved","version":` + strconv.Itoa(n) + `}`, TraceID: "trace-infra-12-" + strconv.Itoa(n),
		}
	}
	type serviceCase struct {
		name, facts        string
		publication, nonce string
		n                  int
		drop               rolenotice.Drop
	}
	unknown, unfamiliar, empty := new("unknown"), new("some-future-state"), new("")
	publication := func(n int) string { return "01a26a0e-7c41-7d2f-9b8e-0000000048" + strconv.Itoa(n) }
	expired := func(state *string) rolenotice.Drop {
		return rolenotice.Drop{Reason: rolenotice.Expired, ReadState: state}
	}
	lost := func(state *string) rolenotice.Drop { return rolenotice.Drop{Reason: rolenotice.Lost, ReadState: state} }
	service := []serviceCase{
		{"expired", "", publication(11), "3c9e1f0a7b2d4e86", 11, expired(nil)},
		{"expired-read-state-unknown", "", publication(12), "a7d40c2e91f3b658", 12, expired(unknown)},
		{"expired-read-state-unfamiliar", "", publication(13), "5be8f2017c9d34a0", 13, expired(unfamiliar)},
		{"expired-read-state-empty", "", publication(14), "e09a6d3f4c1b7825", 14, expired(empty)},
		{"lost", "", publication(15), "1f7c3b9e05d2a864", 15, lost(nil)},
		{"lost-read-state-unknown", "", publication(16), "c4a2e8b6d0f19357", 16, lost(unknown)},
		{"lost-read-state-unfamiliar", "", publication(17), "8d5f0a3c7e2b9146", 17, lost(unfamiliar)},
		{"lost-read-state-empty", "", publication(18), "4e1b9d7a2c6f0853", 18, lost(empty)},
		{"recipient-refused", "", publication(19), "b3f6082d9a4e1c75", 19, rolenotice.Drop{Reason: rolenotice.RecipientRefused, Holder: refuser}},
		{"expired-recovered-unsettled", roleDeadLetterRecoveredUnsettled, publication(20), "07ce5a1b3f9d2e64", 20, expired(unknown)},
		{"lost-recovered-unsettled", roleDeadLetterRecoveredUnsettled, publication(21), "9a2d4f6e8b0c1357", 21, lost(unknown)},
		{"expired-rebuilt-orphan", roleDeadLetterRebuiltOrphan, publication(22), "6b8e0d2f4a1c3e59", 22, expired(unknown)},
		{"lost-rebuilt-orphan", roleDeadLetterRebuiltOrphan, publication(23), "f2c4e6a8b0d13579", 23, lost(unknown)},
		// The letter of "expired" stored again under its complete id: a redelivery, which a reader
		// applies once.
		{"expired-redelivered", "", publication(11), "3c9e1f0a7b2d4e86", 11, expired(nil)},
		// The publication of "expired" under another nonce: a repair that found neither its pending
		// slot nor its marker, whose complete id is another notice's, and another letter.
		{"expired-another-nonce", "", publication(11), "d81a3e5c7f9b0246", 11, expired(nil)},
	}

	// pinned is letter's encoded body with the trace id the builder drew replaced by
	// roleDeadLetterTraceID, once that id is checked to be one the builder drew.
	pinned := func(t *testing.T, name string, letter contracts.Envelope) string {
		t.Helper()
		if len(letter.TraceID) != 32 || strings.Trim(letter.TraceID, "0123456789abcdef") != "" {
			t.Fatalf("%s: the builder gave trace id %q, want a fresh id of 32 hex characters", name, letter.TraceID)
		}
		letter.TraceID = roleDeadLetterTraceID
		encoded, err := json.Marshal(letter)
		if err != nil {
			t.Fatalf("%s: encode the letter: %v", name, err)
		}
		return string(encoded)
	}
	cases := make([]roleDeadLetterCase, 0, len(service)+1)
	states := map[string]*string{}
	for _, c := range service {
		id := roleDeadLetterNoticeID(c.publication, c.nonce)
		letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
			Role: role, Copy: copyOf(c.n), Key: "infra-12-design-approved-" + strconv.Itoa(c.n),
			KeptAt: kept.Add(time.Duration(c.n) * time.Minute), DroppedAt: kept.Add(time.Duration(c.n)*time.Minute + time.Hour + time.Minute), Drop: c.drop,
		}, id)
		cases = append(cases, roleDeadLetterCase{Name: c.name, Facts: c.facts, Subject: letter.Topic, NatsMsgID: id, Body: pinned(t, c.name, letter)})
		states[c.name] = c.drop.ReadState
	}
	droppedCopy := copyOf(31)
	stored := bus.StoredMessage{Sequence: 31, Time: kept.Add(31 * time.Minute), MsgID: bus.KeptMsgID(droppedCopy.DedupeKey, role)}
	letter, msgID := keptRoleDeadLetter(role, stored, droppedCopy, stored.Time.Add(time.Hour+time.Minute), rolenotice.Drop{Reason: rolenotice.Expired})
	cases = append(cases, roleDeadLetterCase{Name: "listener-dead-letter", Subject: letter.Topic, NatsMsgID: msgID, Body: pinned(t, "listener-dead-letter", letter)})

	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Cases []roleDeadLetterCase `json:"cases"`
	}{cases}); err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	if *update {
		if err := os.MkdirAll(filepath.Dir(roleDeadLetterFixture), 0o755); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(roleDeadLetterFixture), err)
		}
		if err := os.WriteFile(roleDeadLetterFixture, rendered.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", roleDeadLetterFixture, err)
		}
	}
	committed, err := os.ReadFile(roleDeadLetterFixture)
	if err != nil {
		t.Fatalf("read %s: %v", roleDeadLetterFixture, err)
	}
	if !bytes.Equal(committed, rendered.Bytes()) {
		t.Fatalf("%s is not the dead letters the production builder writes: write it again with `go test -run '^TestWriteTheRoleDeadLetterFixture$' ./cmd/listener/ -update`", roleDeadLetterFixture)
	}

	ids, publications := map[string]string{}, map[string]string{}
	for _, c := range cases {
		var body contracts.Envelope
		if err := json.Unmarshal([]byte(c.Body), &body); err != nil {
			t.Fatalf("%s: decode the body: %v", c.Name, err)
		}
		if c.Subject != contracts.LegacyAgentSubject(sender) || body.Topic != c.Subject || body.Source != "envoy" {
			t.Errorf("%s is stored on %q with topic %q from %q, want envoy's letter on the sender's agent subject %q", c.Name, c.Subject, body.Topic, body.Source, contracts.LegacyAgentSubject(sender))
		}
		if c.Name == "listener-dead-letter" {
			if key := "envoy.dead-letter." + role + ".31"; c.NatsMsgID != key || body.DedupeKey != key || body.EventID != rolenotice.KeyedEventID(key) {
				t.Errorf("the listener's letter goes under %q with dedupe key %q and event id %q, want the copy's key %q", c.NatsMsgID, body.DedupeKey, body.EventID, key)
			}
			continue
		}
		parts := strings.Split(c.NatsMsgID, ":")
		if len(parts) != 3 || parts[0] != "role-expired" || parts[1] == "" || parts[2] == "" {
			t.Errorf("%s goes under %q, which is no complete notice id role-expired:<publication id>:<nonce>", c.Name, c.NatsMsgID)
			continue
		}
		ids[c.Name], publications[c.Name] = c.NatsMsgID, parts[1]
		if body.EventID != c.NatsMsgID || body.DedupeKey != c.NatsMsgID {
			t.Errorf("%s carries event id %q and dedupe key %q, want both its complete notice id %q", c.Name, body.EventID, body.DedupeKey, c.NatsMsgID)
		}
		if want := states[c.Name]; (body.ReadState == nil) != (want == nil) || want != nil && *body.ReadState != *want {
			t.Errorf("%s carries read state %v, want %v", c.Name, body.ReadState, want)
		}
	}
	if ids["expired-redelivered"] != ids["expired"] {
		t.Errorf("the redelivered letter goes under %q, want the id of the letter it repeats, %q", ids["expired-redelivered"], ids["expired"])
	}
	if ids["expired-another-nonce"] == ids["expired"] || publications["expired-another-nonce"] != publications["expired"] {
		t.Errorf("the repaired letter goes under %q, want another id than %q under the same publication", ids["expired-another-nonce"], ids["expired"])
	}
	seen := map[string]string{}
	for _, c := range cases {
		if c.Name == "expired-redelivered" {
			continue
		}
		if earlier, repeated := seen[c.NatsMsgID]; repeated {
			t.Errorf("%s and %s both go under %q, though only the redelivery repeats an id", earlier, c.Name, c.NatsMsgID)
		}
		seen[c.NatsMsgID] = c.Name
	}
}
