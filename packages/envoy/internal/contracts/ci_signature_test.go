package contracts

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func newTestCISigner(t *testing.T) *CISigner {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	return NewCISigner(key)
}

// signedCIMessage is a message the listener would store: its subject, its signature headers as a
// NATS header holds them, and its data.
func signedCIMessage(t *testing.T, signer *CISigner, subject, delivery string, data []byte) map[string][]string {
	t.Helper()
	signed, err := signer.Sign(subject, delivery, data, time.UnixMilli(1_796_845_598_123))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	header := map[string][]string{"Nats-Msg-Id": {"github." + delivery}}
	for name, value := range signed {
		header[name] = []string{value}
	}
	return header
}

func trustedKeys(t *testing.T, signers ...*CISigner) CIVerifyKeys {
	t.Helper()
	var ids []string
	for _, signer := range signers {
		ids = append(ids, signer.KeyID())
	}
	keys, err := ParseCIVerifyKeys(strings.Join(ids, ","))
	if err != nil {
		t.Fatalf("parse the verify keys: %v", err)
	}
	return keys
}

// A message the listener signed verifies under its key, on every CI-lane event, and vouches for
// its key, event, delivery and signing time.
func TestASignedCIMessageVerifies(t *testing.T) {
	t.Parallel()
	signer := newTestCISigner(t)
	for _, event := range []string{GithubWorkflowJob, "workflow_run", "check_run"} {
		subject := GithubCISubject("acme", "site.io", event)
		data := []byte(`{"topic":"` + subject + `","payload":"{}"}`)
		header := signedCIMessage(t, signer, subject, "72d3162e-cc78-11e3-81ab-4c9367dc0958", data)
		got, err := VerifyCIMessage(trustedKeys(t, signer), subject, header, data)
		if err != nil {
			t.Fatalf("%s: a signed message was refused: %v", event, err)
		}
		want := CIVerified{KeyID: signer.KeyID(), Event: event, Delivery: "72d3162e-cc78-11e3-81ab-4c9367dc0958", SignedAt: time.UnixMilli(1_796_845_598_123).UTC()}
		if got != want {
			t.Errorf("%s: verified %+v, want %+v", event, got, want)
		}
	}
}

// Every message the listener did not sign as it is stored is refused, naming why: bytes another
// client had the server store, a message moved to another subject, and any changed header or
// byte. Each refusal wraps ErrCIMessageRefused and opens with its marker.
func TestTheCIVerifierRefusesEveryMessageTheListenerDidNotSignAsStored(t *testing.T) {
	t.Parallel()
	signer, stranger := newTestCISigner(t), newTestCISigner(t)
	keys := trustedKeys(t, signer)
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	data := []byte(`{"topic":"notifications.ci.acme.widgets.workflow_job","payload":"{\"action\":\"completed\"}"}`)
	signed := func() map[string][]string { return signedCIMessage(t, signer, subject, "d-1", data) }
	with := func(name, value string) map[string][]string {
		header := signed()
		header[name] = []string{value}
		return header
	}
	without := func(name string) map[string][]string {
		header := signed()
		delete(header, name)
		return header
	}
	strangerHeader := signedCIMessage(t, stranger, subject, "d-1", data)
	claimed := signed()
	claimed[CISignatureHeader] = strangerHeader[CISignatureHeader]
	repeated := signed()
	repeated[CIDeliveryHeader] = append(repeated[CIDeliveryHeader], "d-1")
	changed := bytes.Replace(data, []byte("completed"), []byte("completeD"), 1)
	for _, row := range []struct {
		name, subject string
		header        map[string][]string
		data          []byte
		why           string
	}{
		{"a JetStream answer stored through a reply subject", subject, map[string][]string{}, []byte(`{"type":"io.nats.jetstream.api.v1.account_info_response"}`), CISignatureHeader},
		{"no signature", subject, without(CISignatureHeader), data, CISignatureHeader},
		{"no key id", subject, without(CIKeyIDHeader), data, CIKeyIDHeader},
		{"no signing time", subject, without(CISignedAtHeader), data, CISignedAtHeader},
		{"no delivery", subject, without(CIDeliveryHeader), data, CIDeliveryHeader},
		{"no event", subject, without(CIEventHeader), data, CIEventHeader},
		{"a repeated header", subject, repeated, data, CIDeliveryHeader},
		{"a key no reader trusts", subject, strangerHeader, data, "not a trusted key"},
		{"another key's signature under the trusted key id", subject, claimed, data, "does not match"},
		{"one byte of the data changed", subject, signed(), changed, "does not match"},
		{"moved to another repository's subject", GithubCISubject("acme", "gadgets", GithubWorkflowJob), signed(), data, "does not match"},
		{"moved to another event's subject", GithubCISubject("acme", "widgets", "check_run"), with(CIEventHeader, "check_run"), data, "does not match"},
		{"an event the subject does not name", subject, with(CIEventHeader, "check_run"), data, "not the subject's"},
		{"another delivery", subject, with(CIDeliveryHeader, "d-2"), data, "does not match"},
		{"another signing time", subject, with(CISignedAtHeader, "1796845598124"), data, "does not match"},
		{"a signing time that is no number", subject, with(CISignedAtHeader, "noon"), data, "Unix milliseconds"},
		{"a signature that is not base64url", subject, with(CISignatureHeader, "!!!"), data, "not an Ed25519 signature"},
		{"a subject outside the CI lane", "notifications.github.acme.widgets.workflow_job", signed(), data, "not a CI-lane subject"},
		{"a CI subject with an extra token", "notifications.ci.acme.widgets.x.workflow_job", with(CIEventHeader, "workflow_job"), data, "not a CI-lane subject"},
		{"a delivery holding a line break", subject, with(CIDeliveryHeader, "d-1\nevent workflow_job"), data, CIDeliveryHeader},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := VerifyCIMessage(keys, row.subject, row.header, row.data)
			if !errors.Is(err, ErrCIMessageRefused) || got != (CIVerified{}) {
				t.Fatalf("verified %+v, %v; want a refusal wrapping ErrCIMessageRefused", got, err)
			}
			if !strings.HasPrefix(err.Error(), CIMessageRefused+" on "+row.subject+": ") || !strings.Contains(err.Error(), row.why) {
				t.Errorf("the refusal %q does not open with %q and the subject, or does not say %q", err, CIMessageRefused, row.why)
			}
		})
	}
}

// A rotation lists the old key and the new one, and a reader then takes messages signed by
// either; once the old key leaves the list, its messages are refused.
func TestARotationTrustsBothKeysUntilTheOldOneLeavesTheList(t *testing.T) {
	t.Parallel()
	old, current := newTestCISigner(t), newTestCISigner(t)
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	data := []byte(`{}`)
	both := trustedKeys(t, old, current)
	for _, signer := range []*CISigner{old, current} {
		if _, err := VerifyCIMessage(both, subject, signedCIMessage(t, signer, subject, "d", data), data); err != nil {
			t.Errorf("a message of a listed key was refused: %v", err)
		}
	}
	if _, err := VerifyCIMessage(trustedKeys(t, current), subject, signedCIMessage(t, old, subject, "d", data), data); !errors.Is(err, ErrCIMessageRefused) {
		t.Errorf("a message of a key that left the list = %v, want a refusal", err)
	}
}

// The listener's key is the seed as base64url with no padding, read with its secret's final
// newline, and its key id is the public key in the same encoding. Any other text is refused, and
// so is a reader's list that names no key or a key that is not one.
func TestTheCIKeysAreReadFromBase64urlText(t *testing.T) {
	t.Parallel()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	seed := base64.RawURLEncoding.EncodeToString(key.Seed())
	signer, err := ParseCISigningKey(seed + "\n")
	if err != nil {
		t.Fatalf("parse the seed: %v", err)
	}
	if want := base64.RawURLEncoding.EncodeToString(public); signer.KeyID() != want {
		t.Errorf("key id = %q, want the public key %q", signer.KeyID(), want)
	}
	for _, text := range []string{"", base64.StdEncoding.EncodeToString(key.Seed()), base64.RawURLEncoding.EncodeToString(key)} {
		if _, err := ParseCISigningKey(text); err == nil {
			t.Errorf("ParseCISigningKey(%q) took it, want a refusal", text)
		}
	}
	for _, text := range []string{"", " , ", signer.KeyID() + ",short", seed[:20]} {
		if _, err := ParseCIVerifyKeys(text); err == nil {
			t.Errorf("ParseCIVerifyKeys(%q) took it, want a refusal", text)
		}
	}
}

// The listener signs only a CI-lane subject and a delivery that is one line.
func TestTheSignerSignsOnlyACISubjectAndAOneLineDelivery(t *testing.T) {
	t.Parallel()
	signer := newTestCISigner(t)
	for _, row := range []struct{ subject, delivery string }{
		{"notifications.github.acme.widgets.push", "d"},
		{"notifications.ci.acme.widgets", "d"},
		{GithubCISubject("acme", "widgets", GithubWorkflowJob), ""},
		{GithubCISubject("acme", "widgets", GithubWorkflowJob), "d\r\n"},
	} {
		if _, err := signer.Sign(row.subject, row.delivery, []byte(`{}`), time.Now()); err == nil {
			t.Errorf("Sign(%q, %q) signed, want a refusal", row.subject, row.delivery)
		}
	}
}

// The message id a CI-lane delivery is stored under is the same for every send of one delivery on
// one subject under one key, so the stream's duplicate check keeps one copy, and no one without the
// key computes it: another key, subject or delivery gives another id, and it names neither the
// delivery nor the envelope's dedupe key (github.<delivery>), which anyone can compute.
func TestTheCIMessageIDIsStableAndNeedsTheKey(t *testing.T) {
	t.Parallel()
	signer, other := newTestCISigner(t), newTestCISigner(t)
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	const delivery = "72d3162e-cc78-11e3-81ab-4c9367dc0958"
	id := signer.MessageID(subject, delivery)
	if again := signer.MessageID(subject, delivery); again != id {
		t.Fatalf("one delivery's id is %q, then %q; want the same", id, again)
	}
	if strings.Contains(id, delivery) || id == "github."+delivery || len(id) < 40 {
		t.Fatalf("the id %q names the delivery or is short enough to guess", id)
	}
	for name, got := range map[string]string{
		"another key":      other.MessageID(subject, delivery),
		"another subject":  signer.MessageID(GithubCISubject("acme", "widgets", "check_run"), delivery),
		"another delivery": signer.MessageID(subject, delivery+"0"),
	} {
		if got == id {
			t.Errorf("%s gives the same id %q", name, id)
		}
	}
}

// The id a copy is stored under after another record held the delivery's id is bound to that
// record's sequence and comes from a key of its own, so no delivery id spells it: not the delivery
// with the sequence appended, nor any other text a webhook header can carry. It is stable for one
// delivery and sequence, and another sequence, delivery, subject or key gives another id.
func TestTheHeldMessageIDIsBoundToTheSequenceAndNoDeliverySpellsIt(t *testing.T) {
	t.Parallel()
	signer, other := newTestCISigner(t), newTestCISigner(t)
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	const delivery = "72d3162e-cc78-11e3-81ab-4c9367dc0958"
	id := signer.HeldMessageID(subject, delivery, 7)
	if again := signer.HeldMessageID(subject, delivery, 7); again != id {
		t.Fatalf("one delivery's held id is %q, then %q; want the same", id, again)
	}
	for _, spelled := range []string{delivery, delivery + "@7", delivery + "\n7", delivery + "\nheld 7", "7"} {
		if signer.MessageID(subject, spelled) == id {
			t.Errorf("the delivery id %q spells the held id %q", spelled, id)
		}
	}
	for name, got := range map[string]string{
		"another sequence": signer.HeldMessageID(subject, delivery, 8),
		"another delivery": signer.HeldMessageID(subject, delivery+"0", 7),
		"another subject":  signer.HeldMessageID(GithubCISubject("acme", "widgets", "check_run"), delivery, 7),
		"another key":      other.HeldMessageID(subject, delivery, 7),
	} {
		if got == id {
			t.Errorf("%s gives the same held id %q", name, id)
		}
	}
}

// The signer verifies a message its own key signed and refuses one another key signed, so the
// publisher can tell its own copy from any other record held under the same message id.
func TestTheSignerVerifiesItsOwnMessagesAlone(t *testing.T) {
	t.Parallel()
	signer, other := newTestCISigner(t), newTestCISigner(t)
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	data := []byte(`{}`)
	if got, err := signer.Verify(subject, signedCIMessage(t, signer, subject, "d", data), data); err != nil || got.Delivery != "d" {
		t.Errorf("the signer's own message verifies as %+v, %v; want delivery d", got, err)
	}
	if _, err := signer.Verify(subject, signedCIMessage(t, other, subject, "d", data), data); !errors.Is(err, ErrCIMessageRefused) {
		t.Errorf("another key's message = %v, want a refusal", err)
	}
}

// A reader's refusal is one ERROR line whose message is the marker the deployment's alert matches,
// naming the subject, the stream sequence and why.
func TestARefusalIsLoggedAtErrorUnderItsMarker(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	keys := trustedKeys(t, newTestCISigner(t))
	subject := GithubCISubject("acme", "widgets", GithubWorkflowJob)
	_, err := VerifyCIMessage(keys, subject, nil, []byte(`{}`))
	LogCIRefusal(slog.New(slog.NewJSONHandler(&out, nil)), subject, 42, err)
	var line struct {
		Level, Msg, Subject, Error string
		Sequence                   uint64 `json:"stream_sequence"`
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("decode the line %q: %v", out.String(), err)
	}
	if line.Level != "ERROR" || line.Msg != CIMessageRefused || line.Subject != subject || line.Sequence != 42 || !strings.Contains(line.Error, CISignatureHeader) {
		t.Errorf("logged %q, want an ERROR line %q naming the subject, sequence 42 and the missing signature", out.String(), CIMessageRefused)
	}
}
