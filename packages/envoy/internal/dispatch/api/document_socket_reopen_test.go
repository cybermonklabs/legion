package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A token's document socket keeps the live socket's record of the verifier's kept answer
// (brokerSocketKept) through the one check both sockets ask (brokerTokenStillLive), so a broker
// that stops answering closes both at one point, for a reopen: each check at the kept answer's end
// asks the broker, and once CredentialCheck has passed since that end with no answer, the live
// socket closes 4001 (contracts.LiveSocketMaxAgeClose) and the document socket 4412
// (contracts.DocumentAdmissionRevokedCloseCode), on which each client opens it again. The checks
// are two seconds apart on the server's clock, a fake the row moves, and the verifier reads the
// same fake (newDocumentSocketTokenRig), so the kept answer's end, five seconds after the
// upgrades, falls between two checks: a socket arms a check at that end only because it keeps the
// record. A socket arms its next check after the one before has returned, so both arming the check
// at the end proves both read the kept answer at each check before it. The broker then holds the
// introspection; both sockets are open a second short of the deadline, and both close at it.
//
// Control: the document socket keeping no record (no brokerSocketKept on its request) arms its
// check on its own grid, at six seconds rather than the kept answer's five, and the row fails at
// its wait for both sockets to arm the check at the kept answer's end.
func TestATokensDocumentSocketClosesForAReopenWhereItsLiveSocketDoes(t *testing.T) {
	t.Parallel()
	const check = 2 * time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-broker-stops-answering"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	live := rig.openLiveSocket(t, caller, token)
	document := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)

	for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
		awaitArmedCountAt(t, fake, "both sockets' check", at, 2)
		fake.Set(at)
	}
	awaitArmedCountAt(t, fake, "both sockets' check at the kept answer's end, between two of their checks", keptEnd, 2)
	started, _ := transport.hold(t)
	fake.Set(keptEnd)
	testwait.Receive(t, "the checks at the kept answer's end to ask the broker, which holds the introspection", started)

	deadline := keptEnd.Add(check)
	fake.Set(deadline.Add(-time.Second))
	select {
	case <-document.connection().Ended:
		t.Fatalf("the document socket closed (close %d) a second short of CredentialCheck past the kept answer's end, want it open until then",
			document.connection().CloseCode())
	default:
	}
	if !live.open() {
		t.Fatalf("the live socket closed (%v) a second short of CredentialCheck past the kept answer's end, want it open until then", live.err)
	}
	fake.Set(deadline)
	if closed := live.closeError(t); closed.Code != contracts.LiveSocketMaxAgeClose {
		t.Fatalf("the live socket closed with %d %q once the broker left its check unanswered, want %d", closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose)
	}
	testwait.Receive(t, "the document socket to close for a reopen at CredentialCheck past the kept answer's end", document.connection().Ended)
	if code := document.connection().CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the document socket closed with %d once the broker left its check unanswered, want %d, the live socket's reopen at the same point",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}
