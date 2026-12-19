//go:build e2e

package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// scopedRankBoard is a rank board on the package's broker (sharedScratchBroker), where each daemon
// trades at its boot for a token of its own project alone, as a daemon on dispatch_token_broker
// does. A credential the test presents itself is minted there per call: a token of one project's
// daemon session, scoped to that project, live for an hour and bound to a key of the test's own.
// Dispatch still verifies each proof and reads the caller's scope back at the broker. A daemon
// behind one of the test's proxies signs its proofs for the proxy's URL, which the board's Dispatch
// takes once the step names the proxy (scratchDispatch.acceptProofsAt).
func (p *deliveryRankProof) scopedRankBoard() (*rankBoardRig, func(string) (string, func(*http.Request))) {
	board := p.board()
	return board, func(project string) (string, func(*http.Request)) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			p.t.Fatal(err)
		}
		token := sharedScratchBroker().mint("legion-daemon:"+project, project, true, keyThumbprint(p.t, key))
		signer := cipherclient.NewDPoPTransport(key, rankCaptureRequest{})
		present := func(req *http.Request) {
			toSign := req.Clone(req.Context())
			// dispatchAnswerWith already sends to the upstream. ReverseProxy's rewrite does the
			// same before signing. Both proofs therefore name Dispatch's advertised origin.
			toSign.Header.Set("Authorization", "DPoP "+token)
			signed, err := signer.RoundTrip(toSign)
			if err != nil {
				p.t.Errorf("sign rank fixture request: %v", err)
				return
			}
			req.Header.Set("Authorization", signed.Request.Header.Get("Authorization"))
			req.Header.Set("DPoP", signed.Request.Header.Get("DPoP"))
		}
		return token, present
	}
}

type rankCaptureRequest struct{}

func (rankCaptureRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: r}, nil
}

func (p *deliveryRankProof) scopeRefused() {
	board, credential := p.scopedRankBoard()
	a := board.project("A", rankPriority, 1)
	pvt := board.project("P", rankPriority, 1)
	a.boot()
	pvt.boot()
	_, sign := credential(pvt.cfg.Project)
	status, body := dispatchAnswerWith(p.t, a.baseURL, http.MethodPost, "/api/v1/projects/"+a.cfg.Project+"/delivery-rank", rankRequestBody(), sign)
	p.note("credential scoped to %s requested %s's decision: HTTP %d %s", pvt.cfg.Project, a.cfg.Project, status, body)
	if status != http.StatusForbidden || !bytes.Contains(body, []byte(`"PROJECT_SCOPE"`)) {
		p.t.Fatalf("out-of-project rank read: HTTP %d %s", status, body)
	}
}

func (p *deliveryRankProof) scopeHidden() {
	board, credential := p.scopedRankBoard()
	a := board.project("A", rankPriority, 1)
	q := board.project("P", rankPriority, 1)
	const hiddenTitle = "Private ledger dependency"
	d := a.file("Borrowing start", 2, nil)
	e := a.file("Independent start", 2, nil)
	a.before(e.Key, d.Key)
	hidden := q.file(hiddenTitle, 1, map[string]any{"blocked_by": []string{d.Key}})
	// Production ownership routes require a signed-in team owner. Set the fixture project's
	// initial visibility in the isolated database, as the rank API fixture does.
	if _, err := board.pool.Exec(p.t.Context(), `update projects set visibility='private' where key=$1`, q.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	// Make the private input's sequence distinguishable from each visible sequence on the wire.
	const hiddenSeq = 800001123
	if _, err := board.pool.Exec(p.t.Context(), `update issues set last_seq=$1 where key=$2`, hiddenSeq, hidden.Key); err != nil {
		p.t.Fatal(err)
	}
	token, sign := credential(a.cfg.Project)
	proxy := newRankProxy(p.t, a.baseURL, func(req *http.Request) {
		if req.Header.Get("Authorization") == "Bearer "+token {
			sign(req)
		}
	})
	// A's daemon trades for its own project's token and signs each proof for the proxy's URL; the
	// proxy signs only the test's own requests, which carry token.
	board.server.acceptProofsAt(proxy.url)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	q.boot()
	// D and E were both still in triage at boot, so this holder can take the only slot.
	a.putHolder("Occupied before ranking")
	a.todo(d, e)
	state := a.line(rankPriority, d, e)
	if band := state.Issues[d.Key].WaitingLine.Priority; band == nil || record.Priority(*band) != record.P1 {
		p.t.Fatalf("%s did not borrow P1 from the hidden input", d.Key)
	}
	code, refused := dispatchAnswerWith(p.t, proxy.url, http.MethodPost, "/api/v1/projects/"+q.cfg.Project+"/delivery-rank", rankRequestBody(hidden.Key), bearing(token))
	if code != http.StatusForbidden || !bytes.Contains(refused, []byte(`"PROJECT_SCOPE"`)) {
		p.t.Fatalf("credential can read private project's rank: HTTP %d %s", code, refused)
	}
	noPrivate := func(body []byte) {
		p.t.Helper()
		for _, value := range []string{hidden.Key, hiddenTitle, strconv.Itoa(hiddenSeq), q.cfg.Project} {
			if bytes.Contains(body, []byte(value)) {
				p.t.Fatalf("rank response leaked private input %q: %s", value, body)
			}
		}
	}
	noPrivate(refused)
	found := false
	for _, answer := range proxy.exchanges() {
		noPrivate(answer.body)
		var got struct {
			Hidden bool `json:"hidden_inputs"`
			Bands  []struct {
				Band     string   `json:"band"`
				Starting []string `json:"starting"`
			} `json:"bands"`
		}
		if answer.status == http.StatusOK && json.Unmarshal(answer.body, &got) == nil && got.Hidden && len(got.Bands) == 2 && got.Bands[0].Band == record.P1.String() && got.Bands[1].Band == record.P2.String() && strings.Join(got.Bands[0].Starting, ",") == d.Key && strings.Join(got.Bands[1].Starting, ",") == e.Key {
			found = true
			p.note("scoped rank bytes: %s", answer.body)
		}
	}
	if !found {
		p.t.Fatal("the proxy saw no scoped decision with hidden_inputs and D above E in P1")
	}
	p.note("the rank request for the private project was refused; no rank answer contained its issue's key, title, sequence or project")
}
