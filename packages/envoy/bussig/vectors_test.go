package bussig

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
)

// readVector reads one file of packages/contracts/fixtures/bus-signatures into into, which the
// TypeScript twin runs too, and fails when it holds fewer than minimum cases: a read that answers
// nothing must not pass.
func readVector[T any](t *testing.T, name string, into *T, cases func(T) int, minimum int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(vectorDir, name))
	if err != nil {
		t.Fatalf("read the shared %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode the shared %s: %v", name, err)
	}
	if got := cases(*into); got < minimum {
		t.Fatalf("the shared %s holds %d cases, want at least %d", name, got, minimum)
	}
}

func decodeData(t *testing.T, name, text string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatalf("%s: data_base64: %v", name, err)
	}
	return data
}

func TestEachVectorSignsToItsSignature(t *testing.T) {
	t.Parallel()
	var file vectorFile
	readVector(t, "vectors.json", &file, func(f vectorFile) int { return len(f.Cases) }, 8)
	purposes := map[Purpose]bool{}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			signer, err := ParseSigner(c.Seed)
			if err != nil {
				t.Fatalf("parse the seed: %v", err)
			}
			if signer.KeyID() != c.KeyID {
				t.Fatalf("key id %q, want %q", signer.KeyID(), c.KeyID)
			}
			data := decodeData(t, c.Name, c.DataBase64)
			var fields []Field
			var fieldNames []string
			for _, f := range c.Fields {
				fields = append(fields, Field{Header: f[0], Value: f[1]})
				fieldNames = append(fieldNames, f[0])
			}
			msg := &nats.Msg{Subject: c.Subject, Data: data, Header: nats.Header{}}
			if c.MsgID != "" {
				msg.Header.Set(nats.MsgIdHdr, c.MsgID)
			}
			if err := signer.Seal(c.Purpose, msg, fields, time.UnixMilli(c.SignedAtMS)); err != nil {
				t.Fatalf("seal: %v", err)
			}
			if !reflect.DeepEqual(msg.Header, c.Headers) {
				t.Fatalf("headers %v, want %v", msg.Header, c.Headers)
			}
			text := signingText(c.Purpose, c.KeyID, c.Subject, c.MsgID, fields, c.SignedAtMS, data)
			if string(text) != c.SigningText {
				t.Fatalf("signing text %q, want %q", text, c.SigningText)
			}
			public, _ := base64.RawURLEncoding.DecodeString(c.KeyID)
			signature, _ := base64.RawURLEncoding.DecodeString(c.Headers.Get(HeaderSignature))
			if !ed25519.Verify(public, []byte(c.SigningText), signature) {
				t.Fatal("the signature does not cover the case's signing text")
			}
			keys, err := ParseKeys(c.KeyID)
			if err != nil {
				t.Fatalf("parse the key id: %v", err)
			}
			verified, err := Verify(keys, c.Purpose, c.Subject, c.Headers, data, fieldNames...)
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if verified.KeyID != c.KeyID || !verified.SignedAt.Equal(time.UnixMilli(c.SignedAtMS)) || verified.MsgID != c.MsgID {
				t.Fatalf("verified %+v, want key %s at %d with message id %q", verified, c.KeyID, c.SignedAtMS, c.MsgID)
			}
			for _, f := range fields {
				if got, ok := verified.Fields[f.Header]; !ok || got != f.Value {
					t.Fatalf("verified field %s = %q (held %t), want %q", f.Header, got, ok, f.Value)
				}
			}
		})
		purposes[c.Purpose] = true
	}
	for _, p := range []Purpose{GitHubEnvelope, GitHubDelivery, GitHubChange, DispatchEvent} {
		if !purposes[p] {
			t.Errorf("no vector signs under %s", p)
		}
	}
	for _, row := range file.MessageIDs {
		signer, err := ParseSigner(row.Seed)
		if err != nil {
			t.Fatalf("parse a message id row's seed: %v", err)
		}
		if got := signer.MessageID(row.Subject, row.ID); got != row.MessageID {
			t.Errorf("message id of %s %s: %q, want %q", row.Subject, row.ID, got, row.MessageID)
		}
	}
	for _, row := range file.HeldCopyIDs {
		signer, err := ParseSigner(row.Seed)
		if err != nil {
			t.Fatalf("parse a held copy row's seed: %v", err)
		}
		if got := signer.HeldCopyID(row.Subject, row.MsgID, row.HeldSeq); got != row.HeldCopyID {
			t.Errorf("held copy id of %s %s %d: %q, want %q", row.Subject, row.MsgID, row.HeldSeq, got, row.HeldCopyID)
		}
	}
	if len(file.MessageIDs) == 0 || len(file.HeldCopyIDs) == 0 {
		t.Fatalf("the shared vectors hold %d message id rows and %d held copy rows", len(file.MessageIDs), len(file.HeldCopyIDs))
	}
}

func TestEachRefusalVectorIsRefusedWithItsCode(t *testing.T) {
	t.Parallel()
	var vectors vectorFile
	readVector(t, "vectors.json", &vectors, func(f vectorFile) int { return len(f.Cases) }, 8)
	var file refusalFile
	readVector(t, "refusals.json", &file, func(f refusalFile) int { return len(f.Cases) }, 30)
	bases := map[string]vectorCase{}
	for _, c := range vectors.Cases {
		bases[c.Name] = c
	}
	codes := map[RefusalCode]bool{}
	for _, c := range file.Cases {
		codes[c.Code] = true
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			base, ok := bases[c.Base]
			if !ok {
				t.Fatalf("no vector named %q", c.Base)
			}
			header := nats.Header{}
			for name, values := range base.Headers {
				header[name] = slices.Clone(values)
			}
			subject, purpose, data := base.Subject, base.Purpose, decodeData(t, base.Name, base.DataBase64)
			keyIDs := []string{base.KeyID}
			change := c.Change
			if change.RemoveHeader != "" {
				header.Del(change.RemoveHeader)
			}
			if change.RepeatHeader != "" {
				header[change.RepeatHeader] = append(header[change.RepeatHeader], header.Get(change.RepeatHeader))
			}
			for name, value := range change.SetHeader {
				header.Set(name, value)
			}
			if change.Subject != nil {
				subject = *change.Subject
			}
			if change.DataByte != nil {
				data[*change.DataByte] ^= 1
			}
			if change.Purpose != "" {
				purpose = change.Purpose
			}
			if change.Keys != nil {
				keyIDs = change.Keys
			}
			keys, err := ParseKeys(strings.Join(keyIDs, ","))
			if err != nil {
				t.Fatalf("parse the case's keys: %v", err)
			}
			_, err = Verify(keys, purpose, subject, header, data, change.Requires...)
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("verify: %v, want a refusal", err)
			}
			var refusal Refusal
			if !errors.As(err, &refusal) || refusal.Code != c.Code {
				t.Fatalf("verify: %v, want code %s", err, c.Code)
			}
		})
	}
	for _, code := range []RefusalCode{MissingHeader, RepeatedHeader, MalformedHeader, UnknownKey, BadSignature, MalformedSubject} {
		if !codes[code] {
			t.Errorf("no refusal vector gives %s", code)
		}
	}
}

// writeTrustDir writes trust, the listener's answer shape, as the files a reader's trust directory
// holds, and returns the directory.
func writeTrustDir(t *testing.T, trust listenerwire.BusTrust) string {
	t.Helper()
	dir := t.TempDir()
	for _, lane := range Lanes() {
		held := trust.Lanes[lane.Name]
		write := func(name, text string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0o600); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		write(lane.KeysName, strings.Join(held.Keys, ","))
		write(lane.SignedFromName, held.SignedFrom)
	}
	return dir
}

func TestEachJudgmentIsTheFixturesVerdict(t *testing.T) {
	t.Parallel()
	var file judgmentFile
	readVector(t, "judgments.json", &file, func(f judgmentFile) int { return len(f.Cases) }, 30)
	results := map[Result]bool{}
	for _, c := range file.Cases {
		results[c.Result] = true
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			trust, err := LoadTrust(writeTrustDir(t, c.Trust))
			if err != nil {
				t.Fatalf("load the case's trust: %v", err)
			}
			if trust.Revision != c.Trust.Revision {
				t.Fatalf("trust revision %q, want %q", trust.Revision, c.Trust.Revision)
			}
			now, err := time.Parse(time.RFC3339Nano, c.Now)
			if err != nil {
				t.Fatalf("now: %v", err)
			}
			var stored time.Time
			if c.StoredAt != "" {
				if stored, err = time.Parse(time.RFC3339Nano, c.StoredAt); err != nil {
					t.Fatalf("stored_at: %v", err)
				}
			}
			gate := NewGate(StaticTrust(trust), "test", slog.New(&logtest.Recorder{}), GateOptions{Now: func() time.Time { return now }})
			decision := gate.Judge(Message{Subject: c.Subject, Header: c.Headers, Data: decodeData(t, c.Name, c.DataBase64), StoredAt: stored, StreamSeq: 1})
			if decision.Result != c.Result || decision.Pass() != c.Pass {
				t.Fatalf("judged %s (pass %t, %v), want %s (pass %t)", decision.Result, decision.Pass(), decision.Err, c.Result, c.Pass)
			}
		})
	}
	for _, r := range append(laneResults[:], ResultNotALane) {
		if !results[r] {
			t.Errorf("no judgment gives %s", r)
		}
	}
}

func TestTrustWireIsTheAnswerShape(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(vectorDir, "trust-answer.json"))
	if err != nil {
		t.Fatalf("read the shared trust answer: %v", err)
	}
	var answer listenerwire.BusTrust
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode the shared trust answer: %v", err)
	}
	if len(answer.Lanes) == 0 {
		t.Fatal("the shared trust answer names no lane")
	}
	trust, err := LoadTrust(writeTrustDir(t, answer))
	if err != nil {
		t.Fatalf("load the answer's trust: %v", err)
	}
	if got := trust.Wire(); !reflect.DeepEqual(got, answer) {
		t.Fatalf("the trust a directory of the answer's values holds answers %+v, want %+v", got, answer)
	}
}
