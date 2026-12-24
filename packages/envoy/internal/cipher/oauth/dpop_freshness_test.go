package oauth_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnExchangeRefusesAProofAlreadyStaleAtArrival(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "freshness-pod", "freshness-session")
	form := exchangeForm(f.podToken(t, "freshness-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "freshness-session")
	key := newKey(t)
	status, body := f.postWithHeaders(t, form, http.Header{"DPoP": {dpopProofAt(t, key, f.url+"/token", time.Now().Add(-time.Minute))}})
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "outside of the acceptable time window")
	status, body = f.postWithHeaders(t, form, http.Header{"DPoP": {dpopProof(t, key, f.url+"/token")}})
	accessTokenOf(t, status, body)
}

func TestAnExchangeRefusesAReplayedProof(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "replay-pod", "replay-session")
	form := exchangeForm(f.podToken(t, "replay-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "replay-session")
	key := newKey(t)
	f.exchanged(t, form, key)
	proved := http.Header{"DPoP": {dpopProof(t, key, f.url+"/token")}}
	status, body := f.postWithHeaders(t, form, proved)
	accessTokenOf(t, status, body)
	status, body = f.postWithHeaders(t, form, proved)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "already been used")
}

// TestAnExchangeWhoseReplayWriteOutlastsTheRequestBoundIsAFailure: a machine's valid trade whose
// DPoP proof's replay record waits on the store past the request's own bound
// (context.DeadlineExceeded, which cmd/cipherd's withRequestDeadline gives every request) is the
// broker's failure: it is answered 500 server_error and writes "broker: OAuth request failed".
// The record is written only after the grant has read the subject's session, so the wait does not
// spend that read's bound and turn the failure into a refusal of a valid token.
//
// The named revert: answer a failed replay write as a refusal of the proof, or write the record
// when the request arrives, and the trade is answered 400.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAnExchangeWhoseReplayWriteOutlastsTheRequestBoundIsAFailure(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	form := exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
	f.exchanged(t, form, key)
	holder, err := f.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), `lock table oauth_dpop_proofs in access exclusive mode`); err != nil {
		t.Fatalf("hold oauth_dpop_proofs: %v", err)
	}
	const bound = 2 * time.Second
	fake := clocktest.New(time.Unix(1, 0))
	tokenURL := boundedTokenEndpoint(t, f.provider, fake.WithTimeout, bound).url + "/token"
	proof := dpopProof(t, key, tokenURL)
	answered := make(chan tokenAnswer, 1)
	go func() { answered <- postToken(tokenURL, form, proof) }()
	blocker := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "the trade's replay insert to wait on the held oauth_dpop_proofs", "the trade", answered, func() (int, bool) {
		return blockedOn(t, f.pool, blocker, "insert into oauth_dpop_proofs%")
	})
	fake.Advance(bound)
	answer := testwait.Receive(t, "the trade to answer", answered)
	if answer.err != nil {
		t.Fatalf("the trade: %v", answer.err)
	}
	refusedSaying(t, answer.status, answer.body, http.StatusInternalServerError, "server_error", "")
	if lines := linesAtError(capture, oauthFailedLine); lines != 1 {
		t.Fatalf("the replay write that outlasted the request's bound wrote %d %q lines, want one", lines, oauthFailedLine)
	}
}

// TestARefusedExchangeWritesNoReplayRecord: a trade the grant refuses, here one with no valid
// subject token and no client credential but a fresh proof signed by a key its caller made, writes
// no replay record, so a caller the broker cannot name cannot fill oauth_dpop_proofs. A trade the
// grant accepts writes one there.
//
// The named revert: write the record when the request arrives, and the refused trade leaves one.
func TestARefusedExchangeWritesNoReplayRecord(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	before := f.count(t, "oauth_dpop_proofs")
	status, body := f.postWithHeaders(t, exchangeForm("not-a-broker-token", oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"),
		http.Header{"DPoP": {dpopProof(t, key, f.url+"/token")}})
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "Token is not valid or has expired")
	if after := f.count(t, "oauth_dpop_proofs"); after != before {
		t.Fatalf("the refused trade moved the replay table from %d to %d rows, want none written", before, after)
	}

	subject := f.devBoxToken(t, key, person)
	before = f.count(t, "oauth_dpop_proofs")
	f.exchanged(t, exchangeForm(subject, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	if after := f.count(t, "oauth_dpop_proofs"); after != before+1 {
		t.Fatalf("the accepted trade moved the replay table from %d to %d rows, want one written", before, after)
	}
}
