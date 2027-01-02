package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	servingPath = "/v1/serves"
	firstToken  = "a-token-of-a-session-without-a-path"
)

var (
	askedKey     = url.Values{"token": {firstToken}}
	askedPlain   = url.Values{"token": {firstToken}, "envoy_path": {"stored"}, "envoy_projects": {"current"}}
	askedServing = url.Values{"token": {firstToken}, "envoy_path": {"stored"}, "envoy_projects": {"current"}, "envoy_serves": {"legacy"}}
)

type recordingBroker struct {
	*httptest.Server
	mu     sync.Mutex
	forms  []url.Values
	answer func(w http.ResponseWriter, form url.Values)
}

func newRecordingBroker(t *testing.T, answer func(w http.ResponseWriter, form url.Values)) *recordingBroker {
	t.Helper()
	b := &recordingBroker{answer: answer}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "unreadable form", http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		b.forms = append(b.forms, r.PostForm)
		b.mu.Unlock()
		b.answer(w, r.PostForm)
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *recordingBroker) requireAsked(t *testing.T, when string, want ...url.Values) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !reflect.DeepEqual(b.forms, want) {
		t.Errorf("%s: the broker was sent %v, want %v", when, b.forms, want)
	}
	b.forms = nil
}

func servingAt(broker *recordingBroker, more ...func(*ciphertoken.Options)) func(*ciphertoken.Options) {
	return func(o *ciphertoken.Options) {
		o.BrokerURL, o.AsksStoredPath, o.AsksCurrentProjects = broker.URL, true, true
		o.ServesSession = func(r *http.Request) bool { return r.URL.Path == servingPath }
		for _, option := range more {
			option(o)
		}
	}
}

func TestOnlyARequestThatServesTheSessionSaysSo(t *testing.T) {
	caller := newSigner(t)
	broker := newRecordingBroker(t, func(w http.ResponseWriter, _ url.Values) {
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	})
	rig := newRig(t, servingAt(broker))
	verify := func(path string) {
		t.Helper()
		if _, err := rig.verifier.Verify(t.Context(), caller.at(path, firstToken)); err != nil {
			t.Fatalf("Verify of %s: %v", path, err)
		}
	}
	standing := func() {
		t.Helper()
		if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(servingPath, firstToken)); err != nil {
			t.Fatalf("LiveUntil: %v", err)
		}
		if _, _, err := rig.verifier.LiveKeptUntil(t.Context(), caller.at(servingPath, firstToken)); err != nil {
			t.Fatalf("LiveKeptUntil: %v", err)
		}
	}

	verify(resourcePath)
	broker.requireAsked(t, "a request that serves nothing", askedPlain)
	verify(servingPath)
	broker.requireAsked(t, "a request that serves, beside an answer kept without the word", askedServing)
	verify(servingPath)
	verify(resourcePath)
	standing()
	broker.requireAsked(t, "every request beside an answer kept with the word")

	rig.clock.advance(7 * time.Second)
	standing()
	broker.requireAsked(t, "the check of a connection that stands", askedPlain)
	if _, err := rig.verifier.RecheckCurrent(t.Context(), caller.at(servingPath, firstToken), caller.jkt); err != nil {
		t.Fatalf("RecheckCurrent: %v", err)
	}
	broker.requireAsked(t, "a check that reads past the cache", askedPlain)
	verify(servingPath)
	broker.requireAsked(t, "the next request that serves", askedServing)
}

func TestACopiedTokenDoesNotSayThatItsSessionIsServed(t *testing.T) {
	caller, thief := newSigner(t), newSigner(t)
	broker := newRecordingBroker(t, func(w http.ResponseWriter, _ url.Values) {
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	})
	rig := newRig(t, servingAt(broker))
	refuse := func(what string, request *http.Request, want error) {
		t.Helper()
		if _, err := rig.verifier.VerifyHeld(t.Context(), request); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", what, err, want)
		}
	}
	refuse("another key, for a token that the verifier has not seen", thief.at(servingPath, firstToken), ciphertoken.ErrKeyMismatch)
	refuse("another key once more", thief.at(servingPath, firstToken), ciphertoken.ErrKeyMismatch)
	broker.requireAsked(t, "another key, two times, for a token that the verifier has not seen", askedKey)

	used := caller.at(servingPath, firstToken)
	if _, err := rig.verifier.VerifyHeld(t.Context(), used); err != nil {
		t.Fatalf("VerifyHeld: %v", err)
	}
	broker.requireAsked(t, "the holder of the key", askedServing)
	rig.clock.advance(7 * time.Second)
	refuse("another key, for a token whose answer ran out", thief.at(servingPath, firstToken), ciphertoken.ErrKeyMismatch)
	refuse("a proof that was used before", used, ciphertoken.ErrProofInvalid)
	broker.requireAsked(t, "no proof of the key, for a token whose answer ran out")
}

func TestOnlyTheFirstUseOfATokenThatServesAsksTwice(t *testing.T) {
	caller := newSigner(t)
	broker := newRecordingBroker(t, func(w http.ResponseWriter, _ url.Values) {
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	})
	rig := newRig(t, servingAt(broker))
	for number, want := range [][]url.Values{{askedKey, askedServing}, {askedServing}, {askedServing}, {askedServing}} {
		if _, err := rig.verifier.VerifyHeld(t.Context(), caller.at(servingPath, firstToken)); err != nil {
			t.Fatalf("heartbeat %d: %v", number, err)
		}
		broker.requireAsked(t, "a heartbeat whose answer ran out", want...)
		rig.clock.advance(7 * time.Second)
	}
}

func TestAnAnswerThatNamesAnotherKeyThanTheProofIsRefused(t *testing.T) {
	caller, other := newSigner(t), newSigner(t)
	named := caller.jkt
	broker := newRecordingBroker(t, func(w http.ResponseWriter, _ url.Values) {
		_ = json.NewEncoder(w).Encode(liveToken(named, time.Hour))
	})
	rig := newRig(t, servingAt(broker))
	if _, err := rig.verifier.VerifyHeld(t.Context(), caller.at(servingPath, firstToken)); err != nil {
		t.Fatalf("VerifyHeld: %v", err)
	}
	rig.clock.advance(7 * time.Second)
	named = other.jkt
	if _, err := rig.verifier.VerifyHeld(t.Context(), caller.at(servingPath, firstToken)); !errors.Is(err, ciphertoken.ErrKeyMismatch) {
		t.Errorf("a renewal whose answer names another key: %v, want ErrKeyMismatch", err)
	}
}

func TestARequestThatServesSaysSoAgainWhereItsAnswerRanOut(t *testing.T) {
	caller := newSigner(t)
	broker := newRecordingBroker(t, func(w http.ResponseWriter, _ url.Values) {
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	})
	var wait func()
	rig := newRig(t, servingAt(broker, func(o *ciphertoken.Options) {
		o.Replay = slowReplay{DPoPReplayStorage: o.Replay, wait: func() { wait() }}
	}))
	wait = func() { rig.clock.advance(7 * time.Second) }
	if _, err := rig.verifier.VerifyHeld(t.Context(), caller.at(servingPath, firstToken)); err != nil {
		t.Fatalf("VerifyHeld: %v", err)
	}
	broker.requireAsked(t, "an answer that ran out at the proof", askedKey, askedServing)

	rig.clock.advance(7 * time.Second)
	wait = func() {}
	again := caller.at(servingPath, firstToken)
	held, err := rig.verifier.VerifyHeld(t.Context(), again)
	if err != nil {
		t.Fatalf("VerifyHeld: %v", err)
	}
	rig.clock.advance(7 * time.Second)
	if _, _, err := rig.verifier.Recheck(t.Context(), again, held); err != nil {
		t.Fatalf("Recheck: %v", err)
	}
	broker.requireAsked(t, "an answer that ran out at the holder's own step", askedServing, askedServing)
}

func TestARunningQuestionWithoutTheWordAnswersNoRequestThatServes(t *testing.T) {
	caller := newSigner(t)
	plainAsked, release := make(chan struct{}), make(chan struct{})
	close(release)
	broker := newRecordingBroker(t, func(w http.ResponseWriter, form url.Values) {
		answer := liveToken(caller.jkt, time.Hour)
		if form.Get("envoy_serves") == "" {
			answer.StoredPath = "none"
			close(plainAsked)
			<-release
		} else {
			answer.StoredPath = "legacy"
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	rig := newRig(t, servingAt(broker))
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, firstToken)); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	broker.requireAsked(t, "the first use of the token", askedPlain)
	rig.clock.advance(7 * time.Second)
	plainAsked, release = make(chan struct{}), make(chan struct{})
	type answered struct {
		path string
		err  error
	}
	plain := make(chan answered, 1)
	sent := caller.at(resourcePath, firstToken)
	go func() {
		decided, err := rig.verifier.Verify(t.Context(), sent)
		plain <- answered{decided.StoredPath, err}
	}()
	testwait.Receive(t, "the question without the word", plainAsked)
	decided, err := rig.verifier.Verify(testwait.Context(t), caller.at(servingPath, firstToken))
	close(release)
	if err != nil || decided.StoredPath != "legacy" {
		t.Errorf("the request that serves was told %q, %v; want legacy, from a question of its own", decided.StoredPath, err)
	}
	if got := testwait.Receive(t, "the answer without the word", plain); got.err != nil || got.path != "none" {
		t.Errorf("the request that serves nothing was told %q, %v; want none", got.path, got.err)
	}
	broker.requireAsked(t, "both at once", askedPlain, askedServing)
}

func TestAnAccountThatMayNotServeIsAskedAgainWithoutTheWord(t *testing.T) {
	const lacksPower = `{"code":"ACCOUNT_LACKS_POWER","error":"the caller \"example\" may not call POST /v1/oauth/introspect with envoy_serves"}`
	type refusal struct {
		status int
		body   string
	}
	for _, row := range []struct {
		name    string
		refusal refusal
		plain   *refusal
		asked   []url.Values
		untold  int
		served  bool
	}{
		{name: "the account lacks the right", refusal: refusal{http.StatusForbidden, lacksPower}, asked: []url.Values{askedServing, askedPlain}, untold: 1, served: true},
		{name: "the account lacks the right, and the question without the word fails too", refusal: refusal{http.StatusForbidden, lacksPower},
			plain: &refusal{http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`}, asked: []url.Values{askedServing, askedPlain}},
		{name: "another refusal", refusal: refusal{http.StatusForbidden, `{"code":"ACCOUNT_NOT_LISTED"}`}, asked: []url.Values{askedServing}},
		{name: "a refusal that names no code", refusal: refusal{http.StatusForbidden, `forbidden`}, asked: []url.Values{askedServing}},
		{name: "the code with another status", refusal: refusal{http.StatusServiceUnavailable, lacksPower}, asked: []url.Values{askedServing}},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller, said := newSigner(t), false
			broker := newRecordingBroker(t, func(w http.ResponseWriter, form url.Values) {
				var refused *refusal
				if form.Has("envoy_serves") {
					refused, said = &row.refusal, true
				} else if said {
					refused = row.plain
				}
				if refused != nil {
					w.WriteHeader(refused.status)
					_, _ = w.Write([]byte(refused.body))
					return
				}
				answer := liveToken(caller.jkt, time.Hour)
				answer.StoredPath = "none"
				_ = json.NewEncoder(w).Encode(answer)
			})
			untold := 0
			rig := newRig(t, servingAt(broker, func(o *ciphertoken.Options) { o.ServesUntold = func() { untold++ } }))
			verify := func() {
				t.Helper()
				decided, err := rig.verifier.Verify(t.Context(), caller.at(servingPath, firstToken))
				if row.served && (err != nil || decided.StoredPath != "none") {
					t.Errorf("Verify = %q, %v; want the answer to the question without the word", decided.StoredPath, err)
				}
				if !row.served && !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
					t.Errorf("Verify = %v, want ErrBrokerUnreachable", err)
				}
			}
			verify()
			broker.requireAsked(t, "the first request", append([]url.Values{askedKey}, row.asked...)...)
			if untold != row.untold {
				t.Errorf("the holder was told %d times that it serves untold, want %d", untold, row.untold)
			}
			if !row.served {
				return
			}
			verify()
			broker.requireAsked(t, "a request beside the kept answer")
			rig.clock.advance(7 * time.Second)
			verify()
			broker.requireAsked(t, "a request after the kept answer", row.asked...)
			if untold != 2*row.untold {
				t.Errorf("the holder was told %d times that it serves untold, want %d", untold, 2*row.untold)
			}
		})
	}
}

func TestAVerifierThatServesAsksForTheStoredPath(t *testing.T) {
	_, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:     "https://broker.test",
		Account:       ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN", accountTokenFile(t, accountToken)),
		Origins:       []string{dispatchOrigin},
		Replay:        &memoryReplay{},
		Address:       sourceAddress,
		ServesSession: func(*http.Request) bool { return true },
	})
	if err == nil {
		t.Error("New took a verifier that serves sessions and does not ask for their stored path, which the broker refuses at each such question")
	}
}
