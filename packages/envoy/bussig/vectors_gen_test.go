package bussig

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

// The four files of packages/contracts/fixtures/bus-signatures are written from the cases below,
// so a Go signature and the TypeScript twin's verdicts rest on one set of bytes. Ed25519 is
// deterministic and the seeds are fixed, so the files are written again byte for byte;
// TestTheSharedVectorsAreTheGeneratorsOutput fails when a file and its cases part.
var updateVectors = flag.Bool("update", false, "write packages/contracts/fixtures/bus-signatures from the cases of vectors_gen_test.go")

const vectorDir = "../../contracts/fixtures/bus-signatures"

const vectorsAbout = "Ed25519 bus signatures (packages/envoy/bussig, and its TypeScript twin in packages/envoy-client): " +
	"each case's seed is a test seed, the SHA-256 of a fixed text, and signs nothing outside these files. " +
	"headers are the message's headers after the signature was added, data_base64 its payload in standard base64, " +
	"and signing_text the exact text the signature covers. " +
	"Written by `go test ./bussig -run TestWriteVectors -update` in packages/envoy."

const refusalsAbout = "Each case changes one thing of the vector named base and names the refusal the verifier gives. " +
	"The verifier trusts keys when the change names them, and the base vector's key otherwise; requires names signed fields the reader requires. " +
	"Written by `go test ./bussig -run TestWriteVectors -update` in packages/envoy."

const judgmentsAbout = "Each case is one message a reader judges: trust is the listener's answer shape, stored_at the message's store time " +
	"(empty: none, judged as stored at now), now the reader's clock, and result and pass the verdict. " +
	"Written by `go test ./bussig -run TestWriteVectors -update` in packages/envoy."

// testSeed is the seed named name in the files: the SHA-256 of a fixed text.
func testSeed(name string) string {
	sum := sha256.Sum256([]byte("bus-signature test seed " + name))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func testSigner(t testing.TB, name string) *Signer {
	t.Helper()
	signer, err := ParseSigner(testSeed(name))
	if err != nil {
		t.Fatalf("parse the test seed %s: %v", name, err)
	}
	return signer
}

var (
	testCutover = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	testSigned  = testCutover.Add(time.Hour)
)

const (
	githubSubject   = "notifications.github.example-org.example-repo.pr.7"
	dispatchSubject = "notifications.dispatch.issue.INFRA.INFRA-1"
	agentSubject    = "notifications.agent.INFRA.session-1"
	legacyAgent     = "notifications.agent.session-1"
	roleSubject     = "notifications.role.INFRA.reviewer"
	slackSubject    = "notifications.slack.example.message"
	deliverySubject = "github.delivery.example-org.example-repo.pull_request"
	changeSubject   = "github.change.pullrequest.example-org.example-repo"
	deliveryGUID    = "3f1b5c4e-8d2a-11ef-9a6b-0242ac120002"
)

func envelopeData(source, topic string) string {
	return `{"event_id":"evt-1","source":"` + source + `","topic":"` + topic + `","payload_summary":"pull request 7 merged"}`
}

type vectorSpec struct {
	name, seed string
	purpose    Purpose
	subject    string
	msgID      string
	fields     []Field
	signedAt   time.Time
	data       string
}

func vectorSpecs(t testing.TB) []vectorSpec {
	deliveryBody := `{"action":"closed","number":7}`
	bodyDigest := sha256.Sum256([]byte(deliveryBody))
	return []vectorSpec{
		{name: "github-envelope", seed: "github-a", purpose: GitHubEnvelope, subject: githubSubject,
			msgID: "evt-1:" + githubSubject, signedAt: testSigned, data: envelopeData("github", githubSubject)},
		{name: "github-envelope-second-key", seed: "github-b", purpose: GitHubEnvelope, subject: githubSubject,
			msgID: "evt-1:" + githubSubject, signedAt: testSigned, data: envelopeData("github", githubSubject)},
		{name: "dispatch-event", seed: "dispatch", purpose: DispatchEvent, subject: dispatchSubject,
			msgID: "dispatch-42", signedAt: testSigned, data: envelopeData("dispatch", dispatchSubject)},
		{name: "dispatch-event-on-an-agent-subject", seed: "dispatch", purpose: DispatchEvent, subject: agentSubject,
			msgID: "dispatch-43", signedAt: testSigned, data: envelopeData("dispatch", agentSubject)},
		{name: "github-delivery-with-fields", seed: "github-a", purpose: GitHubDelivery, subject: deliverySubject,
			msgID: testSigner(t, "github-a").MessageID(deliverySubject, deliveryGUID), signedAt: testSigned, data: deliveryBody,
			fields: []Field{
				{Header: "Github-Delivery", Value: deliveryGUID},
				{Header: "Github-Event", Value: "pull_request"},
				{Header: "Github-Installation-Id", Value: ""},
				{Header: "Github-Body-Object", Value: ""},
				{Header: "Github-Body-Sha256", Value: hex.EncodeToString(bodyDigest[:])},
			}},
		{name: "github-change-with-fields", seed: "projector", purpose: GitHubChange, subject: changeSubject,
			msgID: "e1.17", signedAt: testSigned, data: `{"kind":"pullrequest","version":"2026-12-20T01:00:00Z"}`,
			fields: []Field{{Header: "Legion-Change-Epoch", Value: "e1"}, {Header: "Legion-Change-Seq", Value: "17"}}},
		{name: "no-message-id", seed: "github-a", purpose: GitHubEnvelope, subject: githubSubject,
			signedAt: testSigned, data: envelopeData("github", githubSubject)},
		{name: "empty-body", seed: "github-a", purpose: GitHubEnvelope, subject: githubSubject,
			msgID: "evt-2:" + githubSubject, signedAt: testSigned},
	}
}

type vectorFile struct {
	About       string         `json:"about"`
	Cases       []vectorCase   `json:"cases"`
	MessageIDs  []messageIDRow `json:"message_ids"`
	HeldCopyIDs []heldCopyRow  `json:"held_copy_ids"`
}

type vectorCase struct {
	Name        string      `json:"name"`
	Seed        string      `json:"seed"`
	KeyID       string      `json:"key_id"`
	Purpose     Purpose     `json:"purpose"`
	Subject     string      `json:"subject"`
	MsgID       string      `json:"msg_id"`
	Fields      [][2]string `json:"fields"`
	SignedAtMS  int64       `json:"signed_at_ms"`
	DataBase64  string      `json:"data_base64"`
	SigningText string      `json:"signing_text"`
	Headers     nats.Header `json:"headers"`
}

type messageIDRow struct {
	Seed      string `json:"seed"`
	Subject   string `json:"subject"`
	ID        string `json:"id"`
	MessageID string `json:"message_id"`
}

type heldCopyRow struct {
	Seed       string `json:"seed"`
	Subject    string `json:"subject"`
	MsgID      string `json:"msg_id"`
	HeldSeq    uint64 `json:"held_seq"`
	HeldCopyID string `json:"held_copy_id"`
}

type refusalFile struct {
	About string        `json:"about"`
	Cases []refusalCase `json:"cases"`
}

type refusalCase struct {
	Name   string        `json:"name"`
	Base   string        `json:"base"`
	Change refusalChange `json:"change"`
	Code   RefusalCode   `json:"code"`
}

// refusalChange is the one change a refusal case makes to its base vector.
type refusalChange struct {
	RemoveHeader string            `json:"remove_header,omitempty"`
	RepeatHeader string            `json:"repeat_header,omitempty"`
	SetHeader    map[string]string `json:"set_header,omitempty"`
	Subject      *string           `json:"subject,omitempty"`
	DataByte     *int              `json:"data_byte,omitempty"`
	Purpose      Purpose           `json:"purpose,omitempty"`
	Keys         []string          `json:"keys,omitempty"`
	Requires     []string          `json:"requires,omitempty"`
}

type judgmentFile struct {
	About string         `json:"about"`
	Cases []judgmentCase `json:"cases"`
}

type judgmentCase struct {
	Name       string                `json:"name"`
	Trust      listenerwire.BusTrust `json:"trust"`
	Subject    string                `json:"subject"`
	Headers    nats.Header           `json:"headers"`
	DataBase64 string                `json:"data_base64"`
	StoredAt   string                `json:"stored_at"`
	Now        string                `json:"now"`
	Result     Result                `json:"result"`
	Pass       bool                  `json:"pass"`
}

func writeVectors(t testing.TB) map[string][]byte {
	t.Helper()
	vectors := vectorFile{About: vectorsAbout}
	byName := map[string]vectorCase{}
	for _, spec := range vectorSpecs(t) {
		signer := testSigner(t, spec.seed)
		msg := &nats.Msg{Subject: spec.subject, Data: []byte(spec.data), Header: nats.Header{}}
		if spec.msgID != "" {
			msg.Header.Set(nats.MsgIdHdr, spec.msgID)
		}
		if err := signer.Seal(spec.purpose, msg, spec.fields, spec.signedAt); err != nil {
			t.Fatalf("seal vector %s: %v", spec.name, err)
		}
		fields := [][2]string{}
		for _, field := range spec.fields {
			fields = append(fields, [2]string{field.Header, field.Value})
		}
		c := vectorCase{
			Name: spec.name, Seed: testSeed(spec.seed), KeyID: signer.KeyID(), Purpose: spec.purpose,
			Subject: spec.subject, MsgID: spec.msgID, Fields: fields, SignedAtMS: spec.signedAt.UnixMilli(),
			DataBase64:  base64.StdEncoding.EncodeToString([]byte(spec.data)),
			SigningText: string(signingText(spec.purpose, signer.KeyID(), spec.subject, spec.msgID, spec.fields, spec.signedAt.UnixMilli(), []byte(spec.data))),
			Headers:     msg.Header,
		}
		vectors.Cases = append(vectors.Cases, c)
		byName[c.Name] = c
	}
	for _, seed := range []string{"github-a", "github-b"} {
		signer := testSigner(t, seed)
		vectors.MessageIDs = append(vectors.MessageIDs, messageIDRow{
			Seed: testSeed(seed), Subject: deliverySubject, ID: deliveryGUID, MessageID: signer.MessageID(deliverySubject, deliveryGUID),
		})
		for _, held := range []uint64{1, 2} {
			vectors.HeldCopyIDs = append(vectors.HeldCopyIDs, heldCopyRow{
				Seed: testSeed(seed), Subject: githubSubject, MsgID: "evt-1:" + githubSubject, HeldSeq: held,
				HeldCopyID: signer.HeldCopyID(githubSubject, "evt-1:"+githubSubject, held),
			})
		}
	}
	out := map[string][]byte{"vectors.json": renderJSON(t, vectors)}
	out["refusals.json"] = renderJSON(t, refusalFile{About: refusalsAbout, Cases: refusalCases(t, byName)})
	out["judgments.json"] = renderJSON(t, judgmentFile{About: judgmentsAbout, Cases: judgmentCases(t)})
	out["trust-answer.json"] = renderJSON(t, trustAnswer(t).Wire())
	return out
}

func refusalCases(t testing.TB, byName map[string]vectorCase) []refusalCase {
	t.Helper()
	envelope := byName["github-envelope"]
	delivery := byName["github-delivery-with-fields"]
	signature := envelope.Headers.Get(HeaderSignature)
	rawSignature, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		t.Fatalf("decode the envelope vector's signature: %v", err)
	}
	str := func(s string) *string { return &s }
	first := 0
	signedAt := strconv.FormatInt(envelope.SignedAtMS, 10)
	return []refusalCase{
		{Name: "no-signature", Base: envelope.Name, Change: refusalChange{RemoveHeader: HeaderSignature}, Code: MissingHeader},
		{Name: "no-key-id", Base: envelope.Name, Change: refusalChange{RemoveHeader: HeaderKeyID}, Code: MissingHeader},
		{Name: "no-signing-time", Base: envelope.Name, Change: refusalChange{RemoveHeader: HeaderSignedAt}, Code: MissingHeader},
		{Name: "repeated-signature", Base: envelope.Name, Change: refusalChange{RepeatHeader: HeaderSignature}, Code: RepeatedHeader},
		{Name: "repeated-message-id", Base: envelope.Name, Change: refusalChange{RepeatHeader: nats.MsgIdHdr}, Code: RepeatedHeader},
		{Name: "repeated-signed-field", Base: delivery.Name, Change: refusalChange{RepeatHeader: "Github-Delivery"}, Code: RepeatedHeader},
		{Name: "signature-in-standard-base64", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignature: base64.StdEncoding.EncodeToString(rawSignature)}}, Code: MalformedHeader},
		{Name: "signature-with-noncanonical-final-bits", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignature: noncanonical(signature)}}, Code: MalformedHeader},
		{Name: "short-signature", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignature: base64.RawURLEncoding.EncodeToString(rawSignature[:63])}}, Code: MalformedHeader},
		{Name: "key-id-with-padding", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderKeyID: envelope.KeyID + "="}}, Code: MalformedHeader},
		{Name: "key-id-with-noncanonical-final-bits", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderKeyID: noncanonical(envelope.KeyID)}}, Code: MalformedHeader},
		{Name: "key-id-with-a-control-character", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderKeyID: envelope.KeyID + "\t"}}, Code: MalformedHeader},
		{Name: "signing-time-with-a-sign", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedAt: "+" + signedAt}}, Code: MalformedHeader},
		{Name: "signing-time-with-a-leading-zero", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedAt: "0" + signedAt}}, Code: MalformedHeader},
		{Name: "signing-time-not-a-number", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedAt: "2026-12-20T01:00:00Z"}}, Code: MalformedHeader},
		{Name: "signed-fields-with-an-empty-name", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedFields: "Github-Delivery,,Github-Event"}}, Code: MalformedHeader},
		{Name: "signed-fields-naming-one-header-twice", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedFields: "Github-Delivery,github-delivery"}}, Code: MalformedHeader},
		{Name: "signed-fields-naming-a-signature-header", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedFields: HeaderSignedAt}}, Code: MalformedHeader},
		{Name: "key-not-trusted", Base: envelope.Name, Change: refusalChange{Keys: []string{testSigner(t, "github-b").KeyID()}}, Code: UnknownKey},
		{Name: "key-id-of-another-key", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderKeyID: testSigner(t, "github-b").KeyID()}, Keys: []string{envelope.KeyID, testSigner(t, "github-b").KeyID()}}, Code: BadSignature},
		{Name: "signing-time-changed", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedAt: strconv.FormatInt(envelope.SignedAtMS+1, 10)}}, Code: BadSignature},
		{Name: "message-id-changed", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{nats.MsgIdHdr: "evt-9:" + githubSubject}}, Code: BadSignature},
		{Name: "message-id-removed", Base: envelope.Name, Change: refusalChange{RemoveHeader: nats.MsgIdHdr}, Code: BadSignature},
		{Name: "signed-field-changed", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{"Github-Event": "push"}}, Code: BadSignature},
		{Name: "signed-fields-reordered", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedFields: "Github-Event,Github-Delivery,Github-Installation-Id,Github-Body-Object,Github-Body-Sha256"}}, Code: BadSignature},
		{Name: "signed-field-dropped-from-the-list", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{HeaderSignedFields: "Github-Delivery,Github-Event,Github-Installation-Id,Github-Body-Object"}}, Code: BadSignature},
		{Name: "signed-field-absent", Base: delivery.Name, Change: refusalChange{RemoveHeader: "Github-Event"}, Code: MissingHeader},
		{Name: "signed-empty-field-absent", Base: delivery.Name, Change: refusalChange{RemoveHeader: "Github-Installation-Id"}, Code: MissingHeader},
		{Name: "signed-field-list-recased", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{
				HeaderSignedFields: "github-delivery,Github-Event,Github-Installation-Id,Github-Body-Object,Github-Body-Sha256",
				"github-delivery":  deliveryGUID,
			}}, Code: BadSignature},
		{Name: "signed-field-with-a-trailing-space", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{"Github-Event": "pull_request "}}, Code: MalformedHeader},
		{Name: "message-id-with-a-leading-space", Base: envelope.Name,
			Change: refusalChange{SetHeader: map[string]string{nats.MsgIdHdr: " evt-1:" + githubSubject}}, Code: MalformedHeader},
		{Name: "signed-field-ending-in-a-no-break-space", Base: delivery.Name,
			Change: refusalChange{SetHeader: map[string]string{"Github-Event": "pull_request\u00a0"}}, Code: MalformedHeader},
		{Name: "required-field-not-signed", Base: delivery.Name, Change: refusalChange{Requires: []string{"Github-Hook-Id"}}, Code: MissingHeader},
		{Name: "another-subject", Base: envelope.Name, Change: refusalChange{Subject: str("notifications.github.example-org.example-repo.pr.8")}, Code: BadSignature},
		{Name: "empty-subject", Base: envelope.Name, Change: refusalChange{Subject: str("")}, Code: MalformedSubject},
		{Name: "subject-with-a-space", Base: envelope.Name, Change: refusalChange{Subject: str("notifications.github.example org")}, Code: MalformedSubject},
		{Name: "one-data-byte-changed", Base: envelope.Name, Change: refusalChange{DataByte: &first}, Code: BadSignature},
		{Name: "another-purpose", Base: envelope.Name, Change: refusalChange{Purpose: DispatchEvent}, Code: BadSignature},
	}
}

// noncanonical is text, base64url with no padding, with the lowest unused bit of its last
// character set: a lenient decoder reads the same bytes, a strict one refuses it.
func noncanonical(text string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, text[len(text)-1])
	return text[:len(text)-1] + string(alphabet[last|1])
}

// trustSpec is a trust by lane name: each lane's key seeds and cutover.
type trustSpec map[string]struct {
	seeds      []string
	signedFrom time.Time
}

func (spec trustSpec) trust(t testing.TB) Trust {
	t.Helper()
	lanes := map[string]LaneTrust{}
	for _, lane := range Lanes() {
		var ids []string
		for _, seed := range spec[lane.Name].seeds {
			ids = append(ids, testSigner(t, seed).KeyID())
		}
		keys, err := ParseKeys(strings.Join(ids, ","))
		if err != nil {
			t.Fatalf("keys of lane %s: %v", lane.Name, err)
		}
		lanes[lane.Name] = LaneTrust{Keys: keys, SignedFrom: spec[lane.Name].signedFrom}
	}
	return newTrust(lanes)
}

func trustAnswer(t testing.TB) Trust {
	return trustSpec{
		"github":   {seeds: []string{"github-a", "github-b"}, signedFrom: testCutover},
		"dispatch": {seeds: []string{"dispatch"}},
	}.trust(t)
}

type judgmentSpec struct {
	name    string
	trust   trustSpec
	subject string
	data    string
	// signer is the seed that signs the message, under purpose (the lane's own when empty), at
	// signedAt; none when empty.
	signer   string
	purpose  Purpose
	signedAt time.Time
	// tamper changes the first data byte after the signature is made.
	tamper   bool
	storedAt time.Time
	now      time.Time
	result   Result
	pass     bool
}

func judgmentSpecs() []judgmentSpec {
	logOnly := trustSpec{"github": {seeds: []string{"github-a"}}, "dispatch": {seeds: []string{"dispatch"}}}
	cutover := trustSpec{
		"github":   {seeds: []string{"github-a"}, signedFrom: testCutover},
		"dispatch": {seeds: []string{"dispatch"}, signedFrom: testCutover},
	}
	noKeys := trustSpec{}
	dispatchOnly := trustSpec{"github": {seeds: []string{"github-a"}}, "dispatch": {seeds: []string{"dispatch"}, signedFrom: testCutover}}
	held := StoreRetention + MaxStoreLag
	rotation := trustSpec{"github": {seeds: []string{"github-a", "github-b"}, signedFrom: testCutover}}
	gh := envelopeData("github", githubSubject)
	c := testCutover
	s := testSigned
	ms := time.Millisecond
	horizon := StoreRetention
	return []judgmentSpec{
		{name: "verified", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(2 * time.Second), result: ResultVerified, pass: true},
		{name: "verified-before-any-cutover", trust: logOnly, subject: githubSubject, data: gh, signer: "github-a", signedAt: c.Add(-2 * time.Hour), storedAt: c.Add(-2*time.Hour + time.Second), now: c.Add(-time.Hour), result: ResultVerified, pass: true},
		{name: "unsigned-with-no-cutover", trust: logOnly, subject: githubSubject, data: gh, storedAt: s, now: s, result: ResultUnsigned, pass: true},
		{name: "unsigned-stored-before-the-cutover", trust: cutover, subject: githubSubject, data: gh, storedAt: c.Add(-ms), now: c.Add(time.Hour), result: ResultUnsigned, pass: true},
		{name: "unsigned-stored-at-the-cutover", trust: cutover, subject: githubSubject, data: gh, storedAt: c, now: c.Add(time.Hour), result: ResultRefusedUnsigned},
		{name: "unsigned-stored-after-the-cutover", trust: cutover, subject: githubSubject, data: gh, storedAt: c.Add(time.Second), now: c.Add(time.Hour), result: ResultRefusedUnsigned},
		{name: "no-store-time-before-the-cutover", trust: cutover, subject: githubSubject, data: gh, now: c.Add(-time.Second), result: ResultUnsigned, pass: true},
		{name: "no-store-time-after-the-cutover", trust: cutover, subject: githubSubject, data: gh, now: c.Add(time.Second), result: ResultRefusedUnsigned},
		{name: "plugin-window-last-millisecond", trust: cutover, subject: githubSubject, data: gh, storedAt: c.Add(-time.Hour), now: c.Add(horizon - ms), result: ResultUnsigned, pass: true},
		{name: "plugin-window-ended", trust: cutover, subject: githubSubject, data: gh, storedAt: c.Add(-time.Hour), now: c.Add(horizon), result: ResultRefusedUnsigned},
		{name: "signed-with-no-key-held", trust: noKeys, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultUnverifiable, pass: true},
		{name: "unknown-key-with-no-cutover", trust: logOnly, subject: githubSubject, data: gh, signer: "github-b", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultBadSignaturePassed, pass: true},
		{name: "unknown-key-after-the-cutover", trust: cutover, subject: githubSubject, data: gh, signer: "github-b", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultRefusedBadSignature},
		{name: "changed-data-stored-before-the-cutover", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: c.Add(-2 * time.Hour), tamper: true, storedAt: c.Add(-2*time.Hour + time.Second), now: c.Add(-time.Hour), result: ResultBadSignaturePassed, pass: true},
		{name: "changed-data-stored-after-the-cutover", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, tamper: true, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultRefusedBadSignature},
		{name: "stored-at-the-replay-bound", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(MaxStoreLag), now: s.Add(MaxStoreLag), result: ResultVerified, pass: true},
		{name: "replay-stored-past-the-bound", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(MaxStoreLag + ms), now: s.Add(MaxStoreLag + ms), result: ResultRefusedReplay},
		{name: "signed-past-the-bound-after-its-store", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s.Add(MaxStoreLag + ms), storedAt: s, now: s.Add(time.Hour), result: ResultRefusedReplay},
		{name: "replay-stored-before-the-cutover", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: c.Add(-3 * time.Hour), storedAt: c.Add(-2 * time.Hour), now: c.Add(-time.Hour), result: ResultBadSignaturePassed, pass: true},
		{name: "rotation-old-key", trust: rotation, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultVerified, pass: true},
		{name: "rotation-new-key", trust: rotation, subject: githubSubject, data: gh, signer: "github-b", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultVerified, pass: true},
		{name: "not-a-lane", trust: cutover, subject: slackSubject, data: `{"source":"slack"}`, storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "github-subject-whose-envelope-names-source-agent", trust: cutover, subject: githubSubject, data: envelopeData("agent", githubSubject), storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "dispatch-verified", trust: cutover, subject: dispatchSubject, data: envelopeData("dispatch", dispatchSubject), signer: "dispatch", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultVerified, pass: true},
		{name: "dispatch-unsigned-after-the-cutover", trust: cutover, subject: dispatchSubject, data: envelopeData("dispatch", dispatchSubject), storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "dispatch-signed-by-the-github-key", trust: cutover, subject: dispatchSubject, data: envelopeData("dispatch", dispatchSubject), signer: "github-a", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultRefusedBadSignature},
		{name: "agent-subject-source-dispatch-unsigned", trust: cutover, subject: agentSubject, data: envelopeData("dispatch", agentSubject), storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-dispatch-signed", trust: cutover, subject: agentSubject, data: envelopeData("dispatch", agentSubject), signer: "dispatch", signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultVerified, pass: true},
		{name: "agent-subject-source-github-stored-before-the-cutover", trust: cutover, subject: agentSubject, data: envelopeData("github", agentSubject), storedAt: c.Add(-time.Second), now: c.Add(time.Second), result: ResultUnsigned, pass: true},
		{name: "agent-subject-source-github-under-the-dispatch-purpose", trust: cutover, subject: agentSubject, data: envelopeData("github", agentSubject), signer: "github-a", purpose: DispatchEvent, signedAt: s, storedAt: s.Add(time.Second), now: s.Add(time.Second), result: ResultRefusedBadSignature},
		{name: "agent-subject-source-named-in-another-case-and-spaced", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","Source":" dispatch ","topic":"` + agentSubject + `"}`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "legacy-agent-subject-source-dispatch-unsigned", trust: cutover, subject: legacyAgent, data: envelopeData("dispatch", legacyAgent), storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-agent", trust: cutover, subject: agentSubject, data: envelopeData("agent", agentSubject), storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "agent-subject-not-json", trust: cutover, subject: agentSubject, data: `source: dispatch`, storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "role-subject-source-dispatch", trust: cutover, subject: roleSubject, data: envelopeData("dispatch", roleSubject), storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "agent-subject-source-repeated-with-a-null", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","source":"dispatch","source":null}`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-repeated-with-another-producer", trust: dispatchOnly, subject: agentSubject, data: `{"event_id":"evt-1","source":"dispatch","Source":"github"}`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-after-a-member-nested-past-gos-depth", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","x":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `,"source":"dispatch"}`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-agent-message-nested-past-gos-depth", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","x":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `,"source":"agent"}`, storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "agent-subject-object-cut-short", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","source":"agent","topic":`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-escaped", trust: cutover, subject: agentSubject, data: `{"event_id":"evt-1","\u0073ource":"dis\u0070atch"}`, storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-source-after-a-byte-order-mark", trust: cutover, subject: agentSubject, data: "\ufeff" + envelopeData("dispatch", agentSubject), storedAt: s, now: s, result: ResultRefusedUnsigned},
		{name: "agent-subject-agent-message-after-a-byte-order-mark", trust: cutover, subject: agentSubject, data: "\ufeff" + envelopeData("agent", agentSubject), storedAt: s, now: s, result: ResultNotALane, pass: true},
		{name: "stored-half-a-millisecond-past-the-replay-bound", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: s, storedAt: s.Add(MaxStoreLag + ms/2), now: s.Add(MaxStoreLag + ms), result: ResultVerified, pass: true},
		{name: "signed-as-long-ago-as-the-stream-holds", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: c, storedAt: c.Add(time.Second), now: c.Add(held), result: ResultVerified, pass: true},
		{name: "signed-longer-ago-than-the-stream-holds", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: c, storedAt: c.Add(time.Second), now: c.Add(held + ms), result: ResultRefusedReplay},
		{name: "old-signature-claiming-a-store-before-the-cutover", trust: cutover, subject: githubSubject, data: gh, signer: "github-a", signedAt: c.Add(-time.Hour), storedAt: c.Add(-time.Hour + time.Second), now: c.Add(-time.Hour + held + ms), result: ResultBadSignaturePassed, pass: true},
	}
}

func judgmentCases(t testing.TB) []judgmentCase {
	t.Helper()
	var cases []judgmentCase
	for _, spec := range judgmentSpecs() {
		msg := &nats.Msg{Subject: spec.subject, Data: []byte(spec.data), Header: nats.Header{}}
		if spec.signer != "" {
			msg.Header.Set(nats.MsgIdHdr, "msg-"+spec.name)
			purpose := spec.purpose
			if purpose == "" {
				purpose = GitHubEnvelope
				if strings.HasPrefix(spec.subject, "notifications.dispatch.") || strings.Contains(spec.data, `"source":"dispatch"`) {
					purpose = DispatchEvent
				}
			}
			if err := testSigner(t, spec.signer).Seal(purpose, msg, nil, spec.signedAt); err != nil {
				t.Fatalf("seal judgment %s: %v", spec.name, err)
			}
		}
		if spec.tamper {
			msg.Data[0] ^= 1
		}
		stored := ""
		if !spec.storedAt.IsZero() {
			stored = spec.storedAt.UTC().Format(time.RFC3339Nano)
		}
		cases = append(cases, judgmentCase{
			Name: spec.name, Trust: spec.trust.trust(t).Wire(), Subject: spec.subject, Headers: msg.Header,
			DataBase64: base64.StdEncoding.EncodeToString(msg.Data), StoredAt: stored,
			Now: spec.now.UTC().Format(time.RFC3339Nano), Result: spec.result, Pass: spec.pass,
		})
	}
	return cases
}

func renderJSON(t testing.TB, value any) []byte {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("render the shared vectors: %v", err)
	}
	return out.Bytes()
}

func TestWriteVectors(t *testing.T) {
	t.Parallel()
	if !*updateVectors {
		t.Skip("writes the shared vectors only under -update")
	}
	if err := os.MkdirAll(vectorDir, 0o755); err != nil {
		t.Fatalf("make %s: %v", vectorDir, err)
	}
	for name, body := range writeVectors(t) {
		if err := os.WriteFile(filepath.Join(vectorDir, name), body, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func TestTheSharedVectorsAreTheGeneratorsOutput(t *testing.T) {
	t.Parallel()
	for name, want := range writeVectors(t) {
		got, err := os.ReadFile(filepath.Join(vectorDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is not what the cases of vectors_gen_test.go write; run `go test ./bussig -run TestWriteVectors -update` in packages/envoy and review the change", name)
		}
	}
}
