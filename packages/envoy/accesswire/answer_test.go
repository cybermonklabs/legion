package accesswire_test

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/accesswire"
)

const answerType = "dispatch-access-answer+jwt"

type signing struct {
	key    *ecdsa.PrivateKey
	signer accesswire.Signer
	keys   accesswire.Keys
}

func newSigning(t *testing.T) signing {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return signing{key: key, signer: signer, keys: keysOf(t, &key.PublicKey)}
}

func keysOf(t *testing.T, public ...*ecdsa.PublicKey) accesswire.Keys {
	t.Helper()
	keys, err := accesswire.NewKeys(public...)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func (s signing) record(t *testing.T, number int64, body []byte) accesswire.Record {
	t.Helper()
	record, err := s.signer.Record(number, body)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (s signing) answer(t *testing.T, question accesswire.Question, number int64, body []byte) accesswire.Answer {
	t.Helper()
	answer, err := s.signer.Answer(question, number, body, wait)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func listNaming(t *testing.T, people ...string) []byte {
	t.Helper()
	return encode(t, accesswire.List{Projects: []accesswire.Project{{
		Key: "KITE", State: accesswire.Private, Revision: 7, Named: people, Owner: people[0], People: people[1:],
	}}})
}

func overTheWire[T any](t *testing.T, sent T) T {
	t.Helper()
	raw, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	var received T
	if err := json.Unmarshal(raw, &received); err != nil {
		t.Fatal(err)
	}
	return received
}

func sign(t *testing.T, key jose.JSONWebKey, options jose.SignerOptions, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, options.WithType(answerType))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func keyIDOf(t *testing.T, compact string) string {
	t.Helper()
	signed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	return signed.Signatures[0].Protected.KeyID
}

func packed(t *testing.T, level int, body []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	writer, err := gzip.NewWriterLevel(&out, level)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func paddedList(size int) []byte {
	const head, tail = `{"form":1,"padding":"`, `"}`
	return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
}

func TestAFollowerKeepsUpWithDispatch(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	both := listNaming(t, "ana@example.com", "ben@example.com")
	one := listNaming(t, "ana@example.com")
	var held accesswire.Record
	for _, step := range []struct {
		name   string
		number int64
		body   []byte
		listed bool
		want   accesswire.Outcome
	}{
		{"its first list", 10, both, true, accesswire.NewList},
		{"no change", 10, both, false, accesswire.Current},
		{"a write that changed nothing", 11, both, false, accesswire.Renumbered},
		{"a removal", 12, one, true, accesswire.NewList},
	} {
		question := overTheWire(t, accesswire.NewQuestion(held))
		if err := dispatch.keys.VerifyRecord(question.Record); held != (accesswire.Record{}) && err != nil {
			t.Fatalf("%s: Dispatch does not know its own record: %v", step.name, err)
		}
		answer := overTheWire(t, dispatch.answer(t, question, step.number, step.body))
		if (len(answer.List) > 0) != step.listed {
			t.Fatalf("%s: the answer has a list of %d bytes", step.name, len(answer.List))
		}
		verdict, err := dispatch.keys.Judge(question, answer, held)
		if err != nil || verdict.Outcome != step.want || !verdict.Outcome.RenewsContact() {
			t.Fatalf("%s: %s, %v, want %s", step.name, verdict.Outcome, err, step.want)
		}
		stored, err := accesswire.ParseRecord(verdict.Record.String())
		if err != nil || stored != verdict.Record || stored.Number() != step.number || stored.Hash() != accesswire.Hash(step.body) {
			t.Fatalf("%s: stored %d %s, %v", step.name, stored.Number(), stored.Hash(), err)
		}
		held = stored
	}
}

func TestJudgeDecidesEachAnswerAgainstTheStoredRecord(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	a := listNaming(t, "ana@example.com", "ben@example.com")
	b := listNaming(t, "ana@example.com")
	c := listNaming(t, "ana@example.com", "kim@example.com")
	type list struct {
		number int64
		body   []byte
	}
	var none list
	for _, row := range []struct {
		name                    string
		asked, stored, answered list
		want                    accesswire.Outcome
		contact, alert          bool
	}{
		{"the same number and hash", list{10, a}, list{10, a}, list{10, a}, accesswire.Current, true, false},
		{"the same number and hash, which another copy stored first", list{10, a}, list{11, b}, list{11, b}, accesswire.Current, true, false},
		{"a higher number for the same list", list{10, a}, list{10, a}, list{11, a}, accesswire.Renumbered, true, false},
		{"a higher number for the list that another copy stored first", list{10, a}, list{11, b}, list{12, b}, accesswire.Renumbered, true, false},
		{"a higher number with a new list", list{10, a}, list{10, a}, list{11, b}, accesswire.NewList, true, false},
		{"a new list after another copy stored one", list{10, a}, list{11, b}, list{12, c}, accesswire.NewList, true, false},
		{"the first list", none, none, list{10, a}, accesswire.NewList, true, false},
		{"no list, since another copy replaced the one that the question named", list{10, a}, list{11, b}, list{12, a}, accesswire.ListMissing, false, false},
		{"below the stored one and above the question's", list{10, a}, list{12, c}, list{11, b}, accesswire.Late, false, false},
		{"below the stored one and the same as the question's", list{10, a}, list{12, c}, list{10, a}, accesswire.Late, false, false},
		{"below the question's", list{10, a}, list{10, a}, list{9, b}, accesswire.Contradicts, false, true},
		{"below the question's for the same list", list{10, a}, list{10, a}, list{9, a}, accesswire.Contradicts, false, true},
		{"below the question's and above the stored one", list{10, a}, list{8, c}, list{9, b}, accesswire.Contradicts, false, true},
		{"the stored number with another list", list{10, a}, list{11, b}, list{11, c}, accesswire.Contradicts, false, true},
		{"the question's number with another list", list{10, a}, list{10, a}, list{10, b}, accesswire.Contradicts, false, true},
		{"the question's number with another list, after another copy stored one", list{10, a}, list{12, c}, list{10, b}, accesswire.Contradicts, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			recordOf := func(of list) accesswire.Record {
				if of.body == nil {
					return accesswire.Record{}
				}
				return dispatch.record(t, of.number, of.body)
			}
			question := accesswire.NewQuestion(recordOf(row.asked))
			answer := dispatch.answer(t, question, row.answered.number, row.answered.body)
			verdict, err := dispatch.keys.Judge(question, answer, recordOf(row.stored))
			if err != nil {
				t.Fatal(err)
			}
			if verdict.Outcome != row.want || verdict.Outcome.RenewsContact() != row.contact || verdict.Outcome.Alerts() != row.alert {
				t.Fatalf("%s, contact %t, alert %t; want %s, %t, %t", verdict.Outcome, verdict.Outcome.RenewsContact(), verdict.Outcome.Alerts(), row.want, row.contact, row.alert)
			}
			if verdict.Record.Number() != row.answered.number || verdict.Record.Hash() != accesswire.Hash(row.answered.body) || verdict.Wait != wait {
				t.Fatalf("record %d %s, wait %s", verdict.Record.Number(), verdict.Record.Hash(), verdict.Wait)
			}
			var applied accesswire.List
			var body []byte
			if row.want == accesswire.NewList {
				body = row.answered.body
				applied, err = accesswire.Open(verdict.Record, body)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(verdict.Body, body) || !reflect.DeepEqual(verdict.List, applied) {
				t.Fatalf("applies %+v from %s, want %+v", verdict.List, verdict.Body, applied)
			}
		})
	}
}

func TestAnAnswerWithoutTheListOfItsHashRenewsNothing(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	held := dispatch.record(t, 10, listNaming(t, "ana@example.com", "ben@example.com"))
	for _, asked := range []accesswire.Record{held, {}} {
		question := accesswire.NewQuestion(asked)
		answer := dispatch.answer(t, question, 11, listNaming(t, "ana@example.com"))
		answer.List = nil
		verdict, err := dispatch.keys.Judge(question, answer, asked)
		if err != nil || verdict.Outcome != accesswire.ListMissing || verdict.Outcome.RenewsContact() || verdict.Outcome.Alerts() {
			t.Fatalf("asked with number %d: %s, %v", asked.Number(), verdict.Outcome, err)
		}
	}
}

func TestASignedUnknownKeepsTheListAndRenewsNothing(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	held := dispatch.record(t, 10, listNaming(t, "ana@example.com"))
	question := accesswire.NewQuestion(held)
	answer, err := dispatch.signer.Unknown(question, wait)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := dispatch.keys.Judge(question, overTheWire(t, answer), held)
	if err != nil || !reflect.DeepEqual(verdict, accesswire.Verdict{Outcome: accesswire.Unknown, Wait: wait}) {
		t.Fatalf("%+v, %v", verdict, err)
	}
	if verdict.Outcome.RenewsContact() || verdict.Outcome.Alerts() {
		t.Fatalf("contact %t, alert %t", verdict.Outcome.RenewsContact(), verdict.Outcome.Alerts())
	}
	if _, err := dispatch.keys.Judge(accesswire.NewQuestion(held), answer, held); !errors.Is(err, accesswire.ErrOtherQuestion) {
		t.Fatalf("an unknown for another question: %v", err)
	}
}

func TestJudgeRefusesWhatDispatchDidNotSignForThisQuestion(t *testing.T) {
	t.Parallel()
	dispatch, stranger := newSigning(t), newSigning(t)
	before := listNaming(t, "ana@example.com", "ben@example.com")
	after := listNaming(t, "ana@example.com")
	held := dispatch.record(t, 10, before)
	earlier := accesswire.NewQuestion(held)
	question := accesswire.NewQuestion(held)
	good := dispatch.answer(t, question, 11, after)
	parts := strings.Split(good.Signed, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"challenge": question.Challenge, "record": dispatch.record(t, 11, after).String(), "wait_ms": 2000}
	strangersKey := jose.JSONWebKey{Key: stranger.key}
	disguised := jose.JSONWebKey{Key: stranger.key, KeyID: keyIDOf(t, good.Signed)}
	dispatchsKey := jose.JSONWebKey{Key: dispatch.key, KeyID: keyIDOf(t, good.Signed)}
	noKeys, err := accesswire.NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	wrongLength := slices.Clone(good.List)
	wrongLength[len(wrongLength)-1] ^= 1

	for _, row := range []struct {
		name   string
		keys   accesswire.Keys
		answer accesswire.Answer
		want   error
	}{
		{"an old answer without a change", dispatch.keys, dispatch.answer(t, earlier, 10, before), accesswire.ErrOtherQuestion},
		{"an answer to another question", dispatch.keys, dispatch.answer(t, earlier, 11, after), accesswire.ErrOtherQuestion},
		{"another key", dispatch.keys, stranger.answer(t, question, 11, after), accesswire.ErrSignature},
		{"another key under the name of Dispatch's", dispatch.keys, accesswire.Answer{Signed: sign(t, disguised, jose.SignerOptions{}, claims), List: good.List}, accesswire.ErrSignature},
		{"another key that the answer brings with it", dispatch.keys, accesswire.Answer{Signed: sign(t, strangersKey, jose.SignerOptions{EmbedJWK: true}, claims), List: good.List}, accesswire.ErrSignature},
		{"no key configured", noKeys, good, accesswire.ErrSignature},
		{"no signature on an answer without a change", dispatch.keys, accesswire.Answer{}, accesswire.ErrSignature},
		{"the algorithm none", dispatch.keys, accesswire.Answer{Signed: base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"`+answerType+`"}`)) + "." + parts[1] + ".", List: good.List}, accesswire.ErrSignature},
		{"a changed byte of what is signed", dispatch.keys, accesswire.Answer{Signed: parts[0] + "." + base64.RawURLEncoding.EncodeToString(bytes.Replace(payload, []byte("2000"), []byte("2001"), 1)) + "." + parts[2], List: good.List}, accesswire.ErrSignature},
		{"a record in the place of an answer", dispatch.keys, accesswire.Answer{Signed: held.String()}, accesswire.ErrSignature},
		{"a record that another key has signed", dispatch.keys, accesswire.Answer{Signed: sign(t, dispatchsKey, jose.SignerOptions{}, map[string]any{"challenge": question.Challenge, "record": stranger.record(t, 11, after).String(), "wait_ms": 2000}), List: good.List}, accesswire.ErrSignature},
		{"neither a record nor unknown", dispatch.keys, accesswire.Answer{Signed: sign(t, dispatchsKey, jose.SignerOptions{}, map[string]any{"challenge": question.Challenge, "wait_ms": 2000})}, accesswire.ErrSignature},
		{"another list under a correct signature", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: dispatch.answer(t, accesswire.NewQuestion(accesswire.Record{}), 11, before).List}, accesswire.ErrList},
		{"a list that is not compressed", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: after}, accesswire.ErrList},
		{"half a list", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: good.List[:len(good.List)/2]}, accesswire.ErrList},
		{"a list whose gzip names another length", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: wrongLength}, accesswire.ErrList},
		{"a byte after the list", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: slices.Concat(good.List, []byte{0})}, accesswire.ErrList},
		{"an empty gzip member after the list", dispatch.keys, accesswire.Answer{Signed: good.Signed, List: slices.Concat(good.List, packed(t, gzip.DefaultCompression, nil))}, accesswire.ErrList},
	} {
		t.Run(row.name, func(t *testing.T) {
			verdict, err := row.keys.Judge(question, row.answer, held)
			if !errors.Is(err, row.want) || !reflect.DeepEqual(verdict, accesswire.Verdict{}) || verdict.Outcome.RenewsContact() {
				t.Fatalf("%s, %v, want %v", verdict.Outcome, err, row.want)
			}
		})
	}

	verdict, err := dispatch.keys.Judge(question, good, held)
	if err != nil || verdict.Outcome != accesswire.NewList {
		t.Fatalf("the answer that the rows change: %s, %v", verdict.Outcome, err)
	}
}

func TestJudgeUnpacksAListUpToTheBoundAndNoFurther(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	question := accesswire.NewQuestion(accesswire.Record{})
	for _, row := range []struct {
		name string
		size int
		want error
	}{
		{"at the bound", accesswire.MaxListBytes, nil},
		{"one byte above it", accesswire.MaxListBytes + 1, accesswire.ErrList},
	} {
		answer := dispatch.answer(t, question, 10, paddedList(row.size))
		if verdict, err := dispatch.keys.Judge(question, answer, accesswire.Record{}); !errors.Is(err, row.want) || (err == nil) != (verdict.Outcome == accesswire.NewList) {
			t.Errorf("%s: %s, %v, want %v", row.name, verdict.Outcome, err, row.want)
		}
	}

	var bomb bytes.Buffer
	writer := gzip.NewWriter(&bomb)
	if _, err := writer.Write(make([]byte, accesswire.MaxListBytes+1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	bomb.WriteString("bytes that are no gzip, so whoever reads this far fails on them")
	answer := dispatch.answer(t, question, 10, listNaming(t, "ana@example.com"))
	answer.List = bomb.Bytes()
	if _, err := dispatch.keys.Judge(question, answer, accesswire.Record{}); !errors.Is(err, accesswire.ErrList) || !strings.Contains(err.Error(), "more than") {
		t.Errorf("a list of %d bytes that unpacks past the bound: %v", bomb.Len(), err)
	}
}

func TestNoAnswerBringsAListAboveThePackedBound(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	question := accesswire.NewQuestion(accesswire.Record{})
	for _, row := range []struct {
		name string
		size int
		want error
	}{
		{"below the bound", accesswire.MaxPackedListBytes - 1<<20, nil},
		{"above it", accesswire.MaxPackedListBytes + 1, accesswire.ErrList},
	} {
		body := paddedList(row.size)
		answer := dispatch.answer(t, question, 10, body)
		answer.List = packed(t, gzip.NoCompression, body)
		if verdict, err := dispatch.keys.Judge(question, answer, accesswire.Record{}); !errors.Is(err, row.want) || (err == nil) != (verdict.Outcome == accesswire.NewList) {
			t.Errorf("%s: %s, %v, want %v", row.name, verdict.Outcome, err, row.want)
		}
	}

	random := make([]byte, accesswire.MaxPackedListBytes+1<<20)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"form":1,"padding":"` + base64.StdEncoding.EncodeToString(random) + `"}`)
	if len(body) > accesswire.MaxListBytes {
		t.Fatalf("a list of %d bytes tests the other bound", len(body))
	}
	if answer, err := dispatch.signer.Answer(question, 10, body, wait); err == nil {
		t.Errorf("answered with a list of %d bytes under gzip", len(answer.List))
	}
}

func TestJudgeWaitsNoLongerThanTheBound(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	body := listNaming(t, "ana@example.com")
	held := dispatch.record(t, 10, body)
	question := accesswire.NewQuestion(held)
	key := jose.JSONWebKey{Key: dispatch.key, KeyID: keyIDOf(t, held.String())}
	for _, row := range []struct {
		name   string
		signed int64
		want   time.Duration
	}{
		{"at once", 0, 0},
		{"shorter", 1500, 1500 * time.Millisecond},
		{"at the bound", 2000, accesswire.MaxWait},
		{"longer", 600_000, accesswire.MaxWait},
		{"longer than a duration holds", math.MaxInt64, accesswire.MaxWait},
		{"below zero", -1, 0},
	} {
		for want, claims := range map[accesswire.Outcome]map[string]any{
			accesswire.Current: {"challenge": question.Challenge, "record": held.String(), "wait_ms": row.signed},
			accesswire.Unknown: {"challenge": question.Challenge, "unknown": true, "wait_ms": row.signed},
		} {
			answer := accesswire.Answer{Signed: sign(t, key, jose.SignerOptions{}, claims)}
			verdict, err := dispatch.keys.Judge(question, answer, held)
			if err != nil || verdict.Outcome != want || verdict.Wait != row.want {
				t.Errorf("%s: %s, wait %s, %v, want %s and %s", row.name, verdict.Outcome, verdict.Wait, err, want, row.want)
			}
		}
	}
}

func TestEitherConfiguredKeyCountsDuringAChangeOfKey(t *testing.T) {
	t.Parallel()
	old, next := newSigning(t), newSigning(t)
	body := listNaming(t, "ana@example.com")
	held := old.record(t, 10, body)
	question := accesswire.NewQuestion(held)
	answer := next.answer(t, question, 10, body)

	both := keysOf(t, &old.key.PublicKey, &next.key.PublicKey)
	if err := both.VerifyRecord(held); err != nil {
		t.Fatalf("a record from before the change: %v", err)
	}
	for name, keys := range map[string]accesswire.Keys{"both keys": both, "the new key alone": next.keys} {
		verdict, err := keys.Judge(question, answer, held)
		if err != nil || verdict.Outcome != accesswire.Current {
			t.Fatalf("%s: %s, %v", name, verdict.Outcome, err)
		}
		if err := next.keys.VerifyRecord(verdict.Record); err != nil {
			t.Fatalf("%s: the record to store: %v", name, err)
		}
	}
	if err := next.keys.VerifyRecord(held); !errors.Is(err, accesswire.ErrSignature) {
		t.Fatalf("a record of a key that is not configured: %v", err)
	}
	if _, err := old.keys.Judge(question, answer, held); !errors.Is(err, accesswire.ErrSignature) {
		t.Fatalf("an answer of a key that is not configured: %v", err)
	}
}

func TestARecordHoldsANumberThatJSONKeepsWhole(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	body := listNaming(t, "ana@example.com")
	for _, number := range []int64{-1, 0, 1 << 53} {
		if _, err := dispatch.signer.Record(number, body); err == nil {
			t.Errorf("signed the number %d", number)
		}
		if _, err := dispatch.signer.Answer(accesswire.NewQuestion(accesswire.Record{}), number, body, wait); err == nil {
			t.Errorf("answered with the number %d", number)
		}
	}
	for _, number := range []int64{1, 1<<53 - 1} {
		if record := dispatch.record(t, number, body); record.Number() != number {
			t.Errorf("signed %d as %d", number, record.Number())
		}
	}
}

func TestParseRecordReadsARecordAlone(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	if record, err := accesswire.ParseRecord(""); err != nil || record != (accesswire.Record{}) {
		t.Fatalf("no record: %v, %v", record, err)
	}
	answer := dispatch.answer(t, accesswire.NewQuestion(accesswire.Record{}), 10, listNaming(t, "ana@example.com"))
	for _, text := range []string{"10", answer.Signed} {
		if _, err := accesswire.ParseRecord(text); err == nil {
			t.Errorf("read %.20q as a record", text)
		}
	}
	var question accesswire.Question
	if err := json.Unmarshal([]byte(`{"challenge":"C","record":"10"}`), &question); err == nil {
		t.Error("read a question whose record is none")
	}
}

func TestEachQuestionHasAChallengeOfItsOwn(t *testing.T) {
	t.Parallel()
	dispatch := newSigning(t)
	first, second := accesswire.NewQuestion(accesswire.Record{}), accesswire.NewQuestion(accesswire.Record{})
	if first.Challenge == "" || first.Challenge == second.Challenge {
		t.Fatalf("challenges %q and %q", first.Challenge, second.Challenge)
	}
	if _, err := dispatch.signer.Answer(accesswire.Question{}, 10, listNaming(t, "ana@example.com"), wait); err == nil {
		t.Error("answered a question without a challenge")
	}
	if _, err := dispatch.signer.Unknown(accesswire.Question{}, wait); err == nil {
		t.Error("answered unknown to a question without a challenge")
	}
}

func TestNoKeyIsRefusedAsAKey(t *testing.T) {
	t.Parallel()
	if _, err := accesswire.NewSigner(nil); err == nil {
		t.Error("made a signer of no key")
	}
	if _, err := accesswire.NewKeys(&newSigning(t).key.PublicKey, nil); err == nil {
		t.Error("configured no key beside a key")
	}
}

func TestIncompleteConfiguredKeysAreRefused(t *testing.T) {
	t.Parallel()
	valid := newSigning(t).key
	for _, missing := range []string{"curve", "x", "y", "private scalar"} {
		t.Run(missing, func(t *testing.T) {
			key := *valid
			switch missing {
			case "curve":
				key.Curve = nil
			case "x":
				key.X = nil
			case "y":
				key.Y = nil
			case "private scalar":
				key.D = nil
			}
			t.Run("signer", func(t *testing.T) {
				if _, err := accesswire.NewSigner(&key); err == nil {
					t.Error("made a signer from an incomplete key")
				}
			})
			if missing != "private scalar" {
				t.Run("public keys", func(t *testing.T) {
					if _, err := accesswire.NewKeys(&key.PublicKey); err == nil {
						t.Error("configured an incomplete public key")
					}
				})
			}
		})
	}
}

func TestOnlyAP256KeySigns(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accesswire.NewSigner(key); err == nil {
		t.Error("made a signer of a P-384 key")
	}
	if _, err := accesswire.NewKeys(&key.PublicKey); err == nil {
		t.Error("configured a P-384 key")
	}
}
