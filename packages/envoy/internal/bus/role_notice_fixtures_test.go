package bus

//ci:reads packages/contracts/fixtures/role-notices/*.json TestWriteTheKeptDaemonNoticeFixture and TestWriteTheRoleExpiryNoticeFixtures hold the committed fixtures to what they write, and the decode rows read them back (os.ReadFile, ../../../contracts/fixtures/role-notices)

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

var updateRoleNoticeFixtures = flag.Bool("update", false, "rewrite packages/contracts/fixtures/role-notices from the notices TestWriteTheKeptDaemonNoticeFixture and TestWriteTheRoleExpiryNoticeFixtures build")

// roleNoticeFixtureDir holds the producer-written stored role notices, read by relative path as
// the other shared fixtures of this repository are: daemon.json, the notices to a project's daemon
// (KeptDaemonNotice on KeptDaemonSubject), and expiry.json, Dispatch's expiry notices
// (KeptCopyExpiry on KeptExpiredSubject). listenerwire's round trip and the daemon's stored-notice
// reader read them too. Each file is the encoder's output byte for byte (renderRoleNoticeFixture),
// so biome.json's formatter excludes the directory.
const roleNoticeFixtureDir = "../../../contracts/fixtures/role-notices"

// roleNoticeFixture is one fixture file: one case for each stored notice.
type roleNoticeFixture struct {
	Cases []roleNoticeCase `json:"cases"`
}

// roleNoticeCase is one stored notice as its producer writes it: the subject it is stored on, the
// Nats-Msg-Id it is stored under, which is the notice's complete id and which a reader applies
// whole, and its body, the encoded bytes as a string. Facts names where an unknown read state
// came from, for a notice of a recovered message (roleNoticeRecoveredUnsettled,
// roleNoticeRebuiltOrphan): the wire form is the same as any other notice's.
type roleNoticeCase struct {
	Name      string `json:"name"`
	Facts     string `json:"facts,omitempty"`
	Subject   string `json:"subject"`
	NatsMsgID string `json:"nats_msg_id"`
	Body      string `json:"body"`
}

// The controlled facts of a notice whose message recovery carried: an admission no handled
// receipt settled, copied after acknowledged lease writes may have been lost, and an admission
// rebuilt from a stored message that no surviving record named. Both carry read state unknown.
const (
	roleNoticeRecoveredUnsettled = "recovered-unsettled"
	roleNoticeRebuiltOrphan      = "rebuilt-orphan"
)

// roleNoticeUnfamiliarReadState and roleNoticeUnfamiliarFinalReason are values no reader of this
// build knows, which every reader keeps verbatim.
const (
	roleNoticeUnfamiliarReadState   = "some-future-state"
	roleNoticeUnfamiliarFinalReason = "some-future-reason"
)

// roleNoticeID is the complete id a stored role notice goes under, role-expired:<publication
// id>:<nonce>. Only the producer builds it: a reader applies the whole value and never parses it.
func roleNoticeID(publication, nonce string) string {
	return "role-expired:" + publication + ":" + nonce
}

// daemonNoticeCase is one notice TestWriteTheKeptDaemonNoticeFixture writes, before encoding.
type daemonNoticeCase struct {
	name, facts        string
	project, role      string
	publication, nonce string
	notice             KeptDaemonNotice
}

// daemonNoticeCases are the notices daemon.json holds: expired and lost with each read-state form
// (absent, unknown, an unfamiliar value and the empty string), a recipient's refusal, the
// recovered-unsettled and rebuilt-orphan facts of each final reason, the same complete id stored
// again, a second complete id under the publication of the first, and notices of a second
// project, so a reader can match each project's filter against them. Each names an original
// notice of the daemon's outbox: its payload is that notice's own JSON, and its dedupe key is
// that notice's outbox key (legion-outbox:<row>), which the notice id never replaces.
func daemonNoticeCases() []daemonNoticeCase {
	const infraRole, privRole = "legion-infra-infra-12-architect", "legion-priv-priv-3-architect"
	original := func(project, role, issue string, row int, reason string, state *string) KeptDaemonNotice {
		return KeptDaemonNotice{
			OriginalTopic:  contracts.RoleSubject(project, role),
			EventID:        "6f1d2a9c4e8b40f7a3d5c1e9b7f2" + strconv.Itoa(1000+row),
			Reason:         reason,
			ReadState:      state,
			PayloadSummary: "design-approved on " + issue,
			Payload:        `{"kind":"design-approved","version":3}`,
			DedupeKey:      "legion-outbox:" + strconv.Itoa(row),
			Source:         "agent",
		}
	}
	infra := func(row int, reason string, state *string) KeptDaemonNotice {
		return original("INFRA", infraRole, "INFRA-12", row, reason, state)
	}
	refused := infra(49, KeptExpiryFinalReasonRecipientRefused, nil)
	refused.RecipientSession = "ses_infra_architect"
	const first = "01a26a0e-7c41-7d2f-9b8e-000000000041"
	return []daemonNoticeCase{
		{"expired", "", "INFRA", infraRole, first, "3c9e1f0a7b2d4e86", infra(41, KeptExpiryFinalReasonExpired, nil)},
		{"expired-read-state-unknown", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000042", "a7d40c2e91f3b658", infra(42, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"expired-read-state-unfamiliar", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000043", "5be8f2017c9d34a0", infra(43, KeptExpiryFinalReasonExpired, new(roleNoticeUnfamiliarReadState))},
		{"expired-read-state-empty", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000044", "e09a6d3f4c1b7825", infra(44, KeptExpiryFinalReasonExpired, new(""))},
		{"lost", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000045", "1f7c3b9e05d2a864", infra(45, KeptExpiryFinalReasonLost, nil)},
		{"lost-read-state-unknown", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000046", "c4a2e8b6d0f19357", infra(46, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		{"lost-read-state-unfamiliar", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000047", "8d5f0a3c7e2b9146", infra(47, KeptExpiryFinalReasonLost, new(roleNoticeUnfamiliarReadState))},
		{"lost-read-state-empty", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000048", "4e1b9d7a2c6f0853", infra(48, KeptExpiryFinalReasonLost, new(""))},
		{"recipient-refused", "", "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000049", "b3f6082d9a4e1c75", refused},
		{"expired-recovered-unsettled", roleNoticeRecoveredUnsettled, "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000050", "07ce5a1b3f9d2e64", infra(50, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"lost-recovered-unsettled", roleNoticeRecoveredUnsettled, "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000051", "9a2d4f6e8b0c1357", infra(51, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		{"expired-rebuilt-orphan", roleNoticeRebuiltOrphan, "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000052", "6b8e0d2f4a1c3e59", infra(52, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"lost-rebuilt-orphan", roleNoticeRebuiltOrphan, "INFRA", infraRole, "01a26a0e-7c41-7d2f-9b8e-000000000053", "f2c4e6a8b0d13579", infra(53, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		// The notice of "expired" stored again under its complete id: a redelivery, which a
		// reader applies once.
		{"expired-redelivered", "", "INFRA", infraRole, first, "3c9e1f0a7b2d4e86", infra(41, KeptExpiryFinalReasonExpired, nil)},
		// The publication of "expired" under another nonce: a repair that found neither its
		// pending slot nor its marker, whose complete id is another notice's.
		{"expired-another-nonce", "", "INFRA", infraRole, first, "d81a3e5c7f9b0246", infra(41, KeptExpiryFinalReasonExpired, nil)},
		{"expired-second-project", "", "PRIV", privRole, "01a26a0e-7c41-7d2f-9b8e-000000000007", "2a4c6e8f0b1d3f57", original("PRIV", privRole, "PRIV-3", 7, KeptExpiryFinalReasonExpired, nil)},
		{"lost-second-project", "", "PRIV", privRole, "01a26a0e-7c41-7d2f-9b8e-000000000008", "70e2c4a6b8d0f193", original("PRIV", privRole, "PRIV-3", 8, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
	}
}

// expiryNoticeCase is one notice TestWriteTheRoleExpiryNoticeFixtures writes, before encoding.
type expiryNoticeCase struct {
	name, facts string
	msgID       string
	notice      KeptCopyExpiry
}

// expiryNoticeCases are the notices expiry.json holds, each of an outbox copy of role's kept lane:
// the listener's notice, which names no final reason or read state and goes under the copy's own
// message id (KeptExpiryMsgID); expired and lost with each read-state form; a recipient's refusal;
// a final reason no reader knows; the recovered-unsettled and rebuilt-orphan facts of each final
// reason; the same complete id stored again; and a second complete id under the publication of
// the first.
func expiryNoticeCases() []expiryNoticeCase {
	const role = "legion-infra-infra-12-architect"
	const keptAt = int64(1794992400000)
	copyOf := func(seq uint64, wait int64, finalReason string, state *string) KeptCopyExpiry {
		event := strconv.FormatUint(4700+seq, 10)
		return KeptCopyExpiry{
			EventID:       event,
			SourceEventID: event,
			Role:          role,
			Attempt:       1,
			DedupeKey:     "dispatch-" + event,
			Sequence:      seq,
			KeptAt:        keptAt + int64(seq)*1000,
			DroppedAt:     keptAt + int64(seq)*1000 + wait,
			FinalReason:   finalReason,
			ReadState:     state,
		}
	}
	const hour, held = int64(3600 * 1000), int64(72 * 3600 * 1000)
	service := func(seq uint64, finalReason string, state *string) KeptCopyExpiry {
		return copyOf(seq, held, finalReason, state)
	}
	id := func(seq int, nonce string) string {
		return roleNoticeID("01a26a0e-7c41-7d2f-9b8e-0000000047"+strconv.Itoa(seq), nonce)
	}
	return []expiryNoticeCase{
		{"listener-notice", "", KeptExpiryMsgID(role, 11), copyOf(11, hour, "", nil)},
		{"expired", "", id(12, "5d7f9b1d3f5a7c90"), service(12, KeptExpiryFinalReasonExpired, nil)},
		{"expired-read-state-unknown", "", id(13, "e3a5c7e9b1d3f527"), service(13, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"expired-read-state-unfamiliar", "", id(14, "0b2d4f6a8c1e3a5c"), service(14, KeptExpiryFinalReasonExpired, new(roleNoticeUnfamiliarReadState))},
		{"expired-read-state-empty", "", id(15, "97b9d1f3a5c7e902"), service(15, KeptExpiryFinalReasonExpired, new(""))},
		{"lost", "", id(16, "a1c3e5a7c9e1b3d5"), service(16, KeptExpiryFinalReasonLost, nil)},
		{"lost-read-state-unknown", "", id(17, "3f5b7d9f1b3d5f79"), service(17, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		{"lost-read-state-unfamiliar", "", id(18, "c8eac2e4a6c8eac2"), service(18, KeptExpiryFinalReasonLost, new(roleNoticeUnfamiliarReadState))},
		{"lost-read-state-empty", "", id(19, "6e80a2c4e6082a4c"), service(19, KeptExpiryFinalReasonLost, new(""))},
		{"recipient-refused", "", id(20, "1d3f5b7d9f1b3d5f"), service(20, KeptExpiryFinalReasonRecipientRefused, nil)},
		{"final-reason-unfamiliar", "", id(21, "b5d7f9b1d3f5b7d9"), service(21, roleNoticeUnfamiliarFinalReason, nil)},
		{"expired-recovered-unsettled", roleNoticeRecoveredUnsettled, id(22, "4a6c8e0a2c4e6a8c"), service(22, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"lost-recovered-unsettled", roleNoticeRecoveredUnsettled, id(23, "f9b1d3f5b7d9f1b3"), service(23, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		{"expired-rebuilt-orphan", roleNoticeRebuiltOrphan, id(24, "2e4a6c8e0a2c4e6a"), service(24, KeptExpiryFinalReasonExpired, new(KeptExpiryReadStateUnknown))},
		{"lost-rebuilt-orphan", roleNoticeRebuiltOrphan, id(25, "8c0e2a4c6e8a0c2e"), service(25, KeptExpiryFinalReasonLost, new(KeptExpiryReadStateUnknown))},
		// The notice of "expired" stored again under its complete id: a redelivery, which a
		// reader applies once.
		{"expired-redelivered", "", id(12, "5d7f9b1d3f5a7c90"), service(12, KeptExpiryFinalReasonExpired, nil)},
		// The publication of "expired" under another nonce: a repair that found neither its
		// pending slot nor its marker, whose complete id is another notice's.
		{"expired-another-nonce", "", id(12, "73a95c1e7b3d9f05"), service(12, KeptExpiryFinalReasonExpired, nil)},
	}
}

// renderRoleNoticeFixture is a fixture file's bytes: Go's encoder indenting by two spaces, with no
// HTML escaping, so a body reads as its producer encoded it.
func renderRoleNoticeFixture(t *testing.T, cases []roleNoticeCase) []byte {
	t.Helper()
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(roleNoticeFixture{Cases: cases}); err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	return written.Bytes()
}

// encodeRoleNotice is body as its producer encodes it: encoding/json, as
// Client.PublishKeptCopyExpiry encodes a notice.
func encodeRoleNotice(t *testing.T, name string, body any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the notice %s: %v", name, err)
	}
	return string(encoded)
}

// holdRoleNoticeFixture writes cases into file under -update, and then fails unless the committed
// file is the bytes renderRoleNoticeFixture writes for them. test names the test that writes it.
func holdRoleNoticeFixture(t *testing.T, file, test string, cases []roleNoticeCase) {
	t.Helper()
	path := filepath.Join(roleNoticeFixtureDir, file)
	rendered := renderRoleNoticeFixture(t, cases)
	if *updateRoleNoticeFixtures {
		if err := os.MkdirAll(roleNoticeFixtureDir, 0o755); err != nil {
			t.Fatalf("create %s: %v", roleNoticeFixtureDir, err)
		}
		if err := os.WriteFile(path, rendered, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(committed, rendered) {
		t.Fatalf("%s is not the notices %s writes: write it again with `go test -run '^%s$' ./internal/bus/ -update`", path, test, test)
	}
}

// readRoleNoticeFixture is the committed fixture file, whose cases each decode row reads.
func readRoleNoticeFixture(t *testing.T, file string) []roleNoticeCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(roleNoticeFixtureDir, file))
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var fixture roleNoticeFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatalf("%s holds no notice, so this check read nothing", file)
	}
	return fixture.Cases
}

// requireCompleteNoticeIDs fails unless the ids of cases are each a complete notice id
// role-expired:<publication id>:<nonce> with both parts present - but the listener's own notice,
// named in listenerIDs - and unless the redelivered case's id is the first case's and the
// another-nonce case's is a distinct id under the same publication: the one repeated id, and the
// one pair of ids sharing a publication, that a reader must tell apart by the whole id.
func requireCompleteNoticeIDs(t *testing.T, cases []roleNoticeCase, listenerIDs map[string]bool) {
	t.Helper()
	ids := map[string]string{}
	publications := map[string]string{}
	for _, c := range cases {
		if listenerIDs[c.Name] {
			continue
		}
		parts := strings.Split(c.NatsMsgID, ":")
		if len(parts) != 3 || parts[0] != "role-expired" || parts[1] == "" || parts[2] == "" {
			t.Errorf("%s goes under %q, which is no complete notice id role-expired:<publication id>:<nonce>", c.Name, c.NatsMsgID)
			continue
		}
		ids[c.Name], publications[c.Name] = c.NatsMsgID, parts[1]
	}
	if ids["expired-redelivered"] == "" || ids["expired-redelivered"] != ids["expired"] {
		t.Errorf("the redelivered notice goes under %q, want the id of the notice it repeats, %q", ids["expired-redelivered"], ids["expired"])
	}
	if ids["expired-another-nonce"] == ids["expired"] || publications["expired-another-nonce"] != publications["expired"] {
		t.Errorf("the repaired notice goes under %q, want another id than %q under the same publication", ids["expired-another-nonce"], ids["expired"])
	}
	seen := map[string]string{}
	for _, c := range cases {
		if c.Name == "expired-redelivered" || listenerIDs[c.Name] {
			continue
		}
		if earlier, repeated := seen[c.NatsMsgID]; repeated {
			t.Errorf("%s and %s both go under %q, though only the redelivery repeats an id", earlier, c.Name, c.NatsMsgID)
		}
		seen[c.NatsMsgID] = c.Name
	}
}

// The notices to a project's daemon, as their producer stores them: each on the subject
// KeptDaemonSubject writes for its project and role, under its complete notice id, with the body
// encoded whole. The committed daemon.json is these bytes, so a producer change or a hand edit is
// red here until it is written again. Each body keeps the original notice's four fields beside its
// reason - original_topic, payload_summary, the whole payload and the outbox key as its
// dedupe_key - and its read state beside its reason, never inside that payload.
func TestWriteTheKeptDaemonNoticeFixture(t *testing.T) {
	// Not parallel: under -update it rewrites role-notices/daemon.json, which TestRoleExpiryReadStateIsOptionalAndOpen reads.
	written := daemonNoticeCases()
	cases := make([]roleNoticeCase, len(written))
	for i, c := range written {
		cases[i] = roleNoticeCase{Name: c.name, Facts: c.facts, Subject: KeptDaemonSubject(c.project, c.role),
			NatsMsgID: roleNoticeID(c.publication, c.nonce), Body: encodeRoleNotice(t, c.name, c.notice)}
	}
	holdRoleNoticeFixture(t, "daemon.json", "TestWriteTheKeptDaemonNoticeFixture", cases)
	requireCompleteNoticeIDs(t, cases, nil)
	projects := map[string]int{}
	for i, c := range written {
		if project, _, _ := contracts.SubjectProject(cases[i].Subject); project != c.project {
			t.Errorf("%s is stored on %q, which names project %q, want %q", c.name, cases[i].Subject, project, c.project)
		}
		projects[c.project]++
		if c.notice.DedupeKey == cases[i].NatsMsgID || !strings.HasPrefix(c.notice.DedupeKey, "legion-outbox:") {
			t.Errorf("%s's dedupe_key is %q, want the original notice's outbox key, not its notice id %q", c.name, c.notice.DedupeKey, cases[i].NatsMsgID)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.notice.Payload), &payload); err != nil || payload["kind"] == nil {
			t.Errorf("%s's payload %q is no whole notice: %v", c.name, c.notice.Payload, err)
		}
		if _, inside := payload["read_state"]; inside {
			t.Errorf("%s carries read_state inside its original payload %q", c.name, c.notice.Payload)
		}
	}
	if len(projects) < 2 {
		t.Errorf("daemon.json holds the notices of %d projects, want two, so each project's filter is matched against another's notices", len(projects))
	}
}

// Dispatch's expiry notices, as their producer stores them: each on its role's expiry subject
// (KeptExpiredSubject), under its complete notice id - or, for the listener's own notice, the
// copy's message id (KeptExpiryMsgID) - with the body encoded whole. The committed expiry.json is
// these bytes, so a producer change or a hand edit is red here until it is written again.
func TestWriteTheRoleExpiryNoticeFixtures(t *testing.T) {
	// Not parallel: under -update it rewrites role-notices/expiry.json, which TestAKeptCopyExpiryWithAFinalReasonOrNoneDecodes and TestRoleExpiryReadStateIsOptionalAndOpen read.
	written := expiryNoticeCases()
	cases := make([]roleNoticeCase, len(written))
	for i, c := range written {
		cases[i] = roleNoticeCase{Name: c.name, Facts: c.facts, Subject: KeptExpiredSubject(c.notice.Role),
			NatsMsgID: c.msgID, Body: encodeRoleNotice(t, c.name, c.notice)}
	}
	holdRoleNoticeFixture(t, "expiry.json", "TestWriteTheRoleExpiryNoticeFixtures", cases)
	requireCompleteNoticeIDs(t, cases, map[string]bool{"listener-notice": true})
	for i, c := range written {
		if c.notice.DedupeKey == cases[i].NatsMsgID {
			t.Errorf("%s's dedupe_key is its notice id %q, want the copy's own message's key", c.name, c.notice.DedupeKey)
		}
	}
}

// Every notice of expiry.json decodes into KeptCopyExpiry as its producer wrote it, every field
// declared, and encodes back to the same bytes: a notice with no final reason (the listener's),
// each final reason this build names, and one no reader knows, which is kept verbatim. An empty
// final reason is left out of the body. The copy is still of the kind it was (CopyKind).
//
// It fails if KeptCopyExpiry refuses a final reason it does not name, or reads one as another:
// the final-reason-unfamiliar row then does not decode, or decodes as other bytes.
func TestAKeptCopyExpiryWithAFinalReasonOrNoneDecodes(t *testing.T) {
	t.Parallel()
	written := map[string]KeptCopyExpiry{}
	for _, c := range expiryNoticeCases() {
		written[c.name] = c.notice
	}
	reasons := map[string]int{}
	for _, c := range readRoleNoticeFixture(t, "expiry.json") {
		want, ok := written[c.Name]
		if !ok {
			t.Errorf("expiry.json holds %s, which TestWriteTheRoleExpiryNoticeFixtures does not write", c.Name)
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(c.Body))
		decoder.DisallowUnknownFields()
		var got KeptCopyExpiry
		if err := decoder.Decode(&got); err != nil {
			t.Errorf("%s does not decode: %v", c.Name, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s decodes as %+v, want %+v", c.Name, got, want)
		}
		if again := encodeRoleNotice(t, c.Name, got); again != c.Body {
			t.Errorf("%s encodes back as %s, want %s", c.Name, again, c.Body)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.Body), &fields); err != nil {
			t.Fatalf("%s is no JSON object: %v", c.Name, err)
		}
		if _, present := fields["final_reason"]; present != (want.FinalReason != "") {
			t.Errorf("%s carries final_reason: %v, want %v for final reason %q", c.Name, present, !present, want.FinalReason)
		}
		if kind := got.CopyKind(); kind != KeptCopyOutbox {
			t.Errorf("%s names a copy of kind %d, want an outbox copy (%d)", c.Name, kind, KeptCopyOutbox)
		}
		reasons[got.FinalReason]++
	}
	for _, reason := range []string{"", KeptExpiryFinalReasonExpired, KeptExpiryFinalReasonLost, KeptExpiryFinalReasonRecipientRefused, roleNoticeUnfamiliarFinalReason} {
		if reasons[reason] == 0 {
			t.Errorf("expiry.json holds no notice with final reason %q", reason)
		}
	}
}

// read_state is optional and open on both notice bodies, Dispatch's (KeptCopyExpiry, expiry.json)
// and the daemon's (KeptDaemonNotice, daemon.json): an absent field decodes as no read state and
// stays absent, and every present value - unknown, a value no reader knows and the empty string -
// decodes verbatim and stays present, so each body encodes back to the bytes its producer wrote.
// A notice of a recovered message carries unknown, as any other notice whose writer cannot tell.
//
// It fails if a reader merges the empty read state into none, drops or rewrites a value it does
// not know, or writes an absent read state back: the row of that form then decodes as another
// state or encodes back as other bytes.
func TestRoleExpiryReadStateIsOptionalAndOpen(t *testing.T) {
	t.Parallel()
	expiries := map[string]KeptCopyExpiry{}
	for _, c := range expiryNoticeCases() {
		expiries[c.name] = c.notice
	}
	daemons := map[string]KeptDaemonNotice{}
	for _, c := range daemonNoticeCases() {
		daemons[c.name] = c.notice
	}
	for _, file := range []struct {
		name   string
		decode func(c roleNoticeCase) (got, want *string, again string, ok bool)
	}{
		{"expiry.json", func(c roleNoticeCase) (*string, *string, string, bool) {
			want, ok := expiries[c.Name]
			var got KeptCopyExpiry
			if !ok || json.Unmarshal([]byte(c.Body), &got) != nil {
				return nil, nil, "", false
			}
			return got.ReadState, want.ReadState, encodeRoleNotice(t, c.Name, got), true
		}},
		{"daemon.json", func(c roleNoticeCase) (*string, *string, string, bool) {
			want, ok := daemons[c.Name]
			var got KeptDaemonNotice
			if !ok || json.Unmarshal([]byte(c.Body), &got) != nil {
				return nil, nil, "", false
			}
			return got.ReadState, want.ReadState, encodeRoleNotice(t, c.Name, got), true
		}},
	} {
		forms := map[string]int{}
		for _, c := range readRoleNoticeFixture(t, file.name) {
			got, want, again, ok := file.decode(c)
			if !ok {
				t.Errorf("%s: %s is no notice its producer writes, or does not decode", file.name, c.Name)
				continue
			}
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Errorf("%s: %s decodes read state %s, want %s", file.name, c.Name, presence(got), presence(want))
			}
			if again != c.Body {
				t.Errorf("%s: %s encodes back as %s, want %s", file.name, c.Name, again, c.Body)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(c.Body), &fields); err != nil {
				t.Fatalf("%s: %s is no JSON object: %v", file.name, c.Name, err)
			}
			raw, present := fields["read_state"]
			if present != (want != nil) {
				t.Errorf("%s: %s carries read_state: %v, want %v", file.name, c.Name, present, want != nil)
			}
			if present {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil || want == nil || value != *want {
					t.Errorf("%s: %s carries read_state %s, want %s", file.name, c.Name, raw, presence(want))
				}
			}
			if c.Facts != "" && (got == nil || *got != KeptExpiryReadStateUnknown) {
				t.Errorf("%s: %s, a notice of a %s message, decodes read state %s, want %q", file.name, c.Name, c.Facts, presence(got), KeptExpiryReadStateUnknown)
			}
			switch {
			case got == nil:
				forms["absent"]++
			case *got == "":
				forms["empty"]++
			case *got == KeptExpiryReadStateUnknown:
				forms["unknown"]++
			default:
				forms["unfamiliar"]++
			}
		}
		for _, form := range []string{"absent", "unknown", "unfamiliar", "empty"} {
			if forms[form] == 0 {
				t.Errorf("%s holds no notice whose read state is %s", file.name, form)
			}
		}
	}
}

// presence is a read state as a failure names it: absent, or its value quoted.
func presence(state *string) string {
	if state == nil {
		return "absent"
	}
	return strconv.Quote(*state)
}
