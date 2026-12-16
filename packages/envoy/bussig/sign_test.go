package bussig

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func sealed(t *testing.T, signer *Signer, p Purpose, subject string, fields []Field, data string, at time.Time) *nats.Msg {
	t.Helper()
	msg := &nats.Msg{Subject: subject, Data: []byte(data), Header: nats.Header{nats.MsgIdHdr: {"id-1"}}}
	if err := signer.Seal(p, msg, fields, at); err != nil {
		t.Fatalf("seal: %v", err)
	}
	return msg
}

func refusalCode(err error) RefusalCode {
	var refusal Refusal
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

func TestASignatureVerifiesForItsPurposeAlone(t *testing.T) {
	t.Parallel()
	signer := testSigner(t, "github-a")
	purposes := []Purpose{GitHubEnvelope, GitHubDelivery, GitHubChange, DispatchEvent}
	for _, signedFor := range purposes {
		msg := sealed(t, signer, signedFor, githubSubject, nil, "{}", testSigned)
		for _, readAs := range purposes {
			_, err := Verify(signer.Keys(), readAs, msg.Subject, msg.Header, msg.Data)
			if readAs == signedFor && err != nil {
				t.Errorf("signed for %s, read as %s: %v", signedFor, readAs, err)
			}
			if readAs != signedFor && refusalCode(err) != BadSignature {
				t.Errorf("signed for %s, read as %s: %v, want %s", signedFor, readAs, err, BadSignature)
			}
		}
	}
}

func TestTwoKeysVerifyDuringARotation(t *testing.T) {
	t.Parallel()
	old, next := testSigner(t, "github-a"), testSigner(t, "github-b")
	keys, err := ParseKeys(" " + old.KeyID() + " , " + next.KeyID() + ",")
	if err != nil {
		t.Fatalf("parse two keys: %v", err)
	}
	if keys.Len() != 2 {
		t.Fatalf("parsed %d keys, want 2", keys.Len())
	}
	for _, signer := range []*Signer{old, next} {
		msg := sealed(t, signer, GitHubEnvelope, githubSubject, nil, "{}", testSigned)
		verified, err := Verify(keys, GitHubEnvelope, msg.Subject, msg.Header, msg.Data)
		if err != nil || verified.KeyID != signer.KeyID() {
			t.Errorf("verify a message of key %s: %+v, %v", signer.KeyID(), verified, err)
		}
	}
	retired, err := ParseKeys(next.KeyID())
	if err != nil {
		t.Fatalf("parse one key: %v", err)
	}
	msg := sealed(t, old, GitHubEnvelope, githubSubject, nil, "{}", testSigned)
	if _, err := Verify(retired, GitHubEnvelope, msg.Subject, msg.Header, msg.Data); refusalCode(err) != UnknownKey {
		t.Errorf("a message of the retired key: %v, want %s", err, UnknownKey)
	}
}

func TestASealReplacesTheSignatureOfAnEarlierAttempt(t *testing.T) {
	t.Parallel()
	signer := testSigner(t, "github-a")
	msg := sealed(t, signer, GitHubEnvelope, githubSubject, []Field{{Header: "Github-Event", Value: "push"}}, "{}", testSigned)
	resent := testSigned.Add(3 * time.Second)
	if err := signer.Seal(GitHubEnvelope, msg, nil, resent); err != nil {
		t.Fatalf("seal again: %v", err)
	}
	for _, name := range []string{HeaderSignature, HeaderKeyID, HeaderSignedAt} {
		if len(msg.Header[name]) != 1 {
			t.Errorf("header %s holds %d values after a second seal, want 1", name, len(msg.Header[name]))
		}
	}
	if _, held := msg.Header[HeaderSignedFields]; held {
		t.Errorf("a seal that signs no field kept the earlier seal's %s", HeaderSignedFields)
	}
	verified, err := Verify(signer.Keys(), GitHubEnvelope, msg.Subject, msg.Header, msg.Data)
	if err != nil || !verified.SignedAt.Equal(resent) {
		t.Fatalf("verify the second seal: %+v, %v, want signed at %s", verified, err, resent)
	}
}

func TestASealRefusesWhatItCannotSign(t *testing.T) {
	t.Parallel()
	signer := testSigner(t, "github-a")
	for name, seal := range map[string]func() error{
		"empty subject": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{}, nil, testSigned)
		},
		"repeated message id": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject, Header: nats.Header{nats.MsgIdHdr: {"a", "b"}}}, nil, testSigned)
		},
		"field holding a line break": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github-Event", Value: "a\nb"}}, testSigned)
		},
		"field value with a leading space": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github-Event", Value: " push"}}, testSigned)
		},
		"field value with a trailing space": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github-Event", Value: "push "}}, testSigned)
		},
		"message id with a trailing space": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject, Header: nats.Header{nats.MsgIdHdr: {"id-1 "}}}, nil, testSigned)
		},
		"field value ending in a no-break space": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github-Event", Value: "push\u00a0"}}, testSigned)
		},
		"message id beginning with a byte order mark": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject, Header: nats.Header{nats.MsgIdHdr: {"\ufeffid-1"}}}, nil, testSigned)
		},
		"field value ending in a line separator": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github-Event", Value: "push\u2028"}}, testSigned)
		},
		"field named as a signature header": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "legion-signed-at", Value: "1"}}, testSigned)
		},
		"field named as the message id": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Nats-Msg-Id", Value: "1"}}, testSigned)
		},
		"one field twice": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "A", Value: "1"}, {Header: "a", Value: "2"}}, testSigned)
		},
		"field name with a space": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, []Field{{Header: "Github Event", Value: "1"}}, testSigned)
		},
		"purpose with a line break": func() error {
			return signer.Seal(Purpose("github-envelope-v1\nkey-id x"), &nats.Msg{Subject: githubSubject}, nil, testSigned)
		},
		"time before 1970": func() error {
			return signer.Seal(GitHubEnvelope, &nats.Msg{Subject: githubSubject}, nil, time.Unix(-1, 0))
		},
	} {
		if err := seal(); err == nil {
			t.Errorf("%s: sealed, want an error", name)
		}
	}
}

func TestASignerAndAKeyListReadOnlyBase64URLWithNoPadding(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("a seed"))
	if _, err := ParseSigner(" " + base64.RawURLEncoding.EncodeToString(sum[:]) + "\n"); err != nil {
		t.Fatalf("a seed with surrounding white space: %v", err)
	}
	for name, seed := range map[string]string{
		"standard base64":   base64.StdEncoding.EncodeToString(sum[:]),
		"padded":            base64.URLEncoding.EncodeToString(sum[:]),
		"short":             base64.RawURLEncoding.EncodeToString(sum[:31]),
		"final bits":        noncanonical(base64.RawURLEncoding.EncodeToString(sum[:])),
		"line break inside": base64.RawURLEncoding.EncodeToString(sum[:])[:20] + "\n" + base64.RawURLEncoding.EncodeToString(sum[:])[20:],
	} {
		if _, err := ParseSigner(seed); err == nil {
			t.Errorf("seed %s: parsed, want an error", name)
		}
	}
	id := testSigner(t, "github-a").KeyID()
	for name, list := range map[string]string{
		"padded":     id + "=",
		"final bits": noncanonical(id),
		"short":      id[:42],
		"not base64": id[:42] + "+",
	} {
		if _, err := ParseKeys(list); err == nil {
			t.Errorf("key list %s: parsed, want an error", name)
		}
	}
	if keys, err := ParseKeys(" \n"); err != nil || keys.Len() != 0 {
		t.Errorf("an empty key list: %d keys, %v; want none and no error", keys.Len(), err)
	}
}

func TestTheHeldCopyIDIsNoOtherPublishsID(t *testing.T) {
	t.Parallel()
	a, b := testSigner(t, "github-a"), testSigner(t, "github-b")
	msgID := "evt-1:" + githubSubject
	first, second := a.HeldCopyID(githubSubject, msgID, 1), a.HeldCopyID(githubSubject, msgID, 2)
	if first == second {
		t.Errorf("the held copy ids of two held sequences are both %q", first)
	}
	if other := b.HeldCopyID(githubSubject, msgID, 1); other == first {
		t.Errorf("two seeds give one held copy id, %q: another client could compute it", first)
	}
	if other := a.HeldCopyID(githubSubject+".x", msgID, 1); other == first {
		t.Errorf("two subjects give one held copy id, %q", first)
	}
	for _, id := range []string{first, second, a.MessageID(githubSubject, msgID)} {
		prefix, rest, ok := strings.Cut(id, ".")
		if !ok || strings.Contains(rest, ".") || len(rest) != 43 {
			t.Errorf("id %q is not a prefix, one dot and a 32-byte base64url digest", id)
		}
		if prefix == "held" && id != first && id != second {
			t.Errorf("message id %q begins as a held copy id does", id)
		}
	}
	if !strings.HasPrefix(first, "held.") || !strings.HasPrefix(a.MessageID(githubSubject, msgID), "msg.") {
		t.Errorf("held copy id %q and message id %q do not begin held. and msg.", first, a.MessageID(githubSubject, msgID))
	}
}

func TestTheMessageIDIsKeyedByTheSeed(t *testing.T) {
	t.Parallel()
	a, b := testSigner(t, "github-a"), testSigner(t, "github-b")
	if a.MessageID(deliverySubject, deliveryGUID) == b.MessageID(deliverySubject, deliveryGUID) {
		t.Error("two seeds give one message id: another client could store a record under it first")
	}
	if a.MessageID(deliverySubject, deliveryGUID) == a.MessageID(deliverySubject+"x", deliveryGUID) {
		t.Error("two subjects give one message id")
	}
}
