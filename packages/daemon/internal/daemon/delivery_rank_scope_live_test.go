//go:build e2e

package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// scopedRankBoard starts the step's Dispatch from binary with env, as stampedBoard does (an empty
// binary is the branch's build), on the package's broker (sharedScratchBroker), where each daemon
// trades at its boot for a token of its own project alone, as a daemon on dispatch_token_broker
// does, and where the credentials the test presents itself are minted (rankCredentials). Dispatch
// still verifies each proof and reads the caller's scope back at the broker. A daemon behind one of
// the test's proxies signs its proofs for the proxy's URL, which the board's Dispatch takes once the
// step names the proxy (scratchDispatch.acceptProofsAt).
func (p *deliveryRankProof) scopedRankBoard(binary string, env []string) (*rankBoardRig, *rankCredentials) {
	return p.stampedBoard(binary, env...), &rankCredentials{t: p.t}
}

// rankCredentials are the DPoP-bound credentials the test presents itself, minted on the package's
// broker.
type rankCredentials struct {
	t *testing.T
}

// scoped is the credential a Legion daemon's own broker entry trades for: it names project alone
// and acts for the person smoke@example.test.
func (c *rankCredentials) scoped(project string) (string, func(*http.Request)) {
	return c.mint(ciphertest.Introspection{Session: "legion-daemon:" + project, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{project}, Scope: "legion-status"})
}

// person is the credential a person's own session trades for (personScopedTokenAnswer in
// Dispatch's API tests): it acts for login under the project scope person and lists no project.
func (c *rankCredentials) person(login string) (string, func(*http.Request)) {
	return c.mint(ciphertest.Introspection{Session: "rank-scope-session:" + login, Person: login, ProjectScope: "person"})
}

// mint has the broker answer a new token with answer, live for an hour and bound to a key of its
// own, and returns the token and the function that presents it with that key's proof.
func (c *rankCredentials) mint(answer ciphertest.Introspection) (string, func(*http.Request)) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		c.t.Fatal(err)
	}
	answer.Active, answer.ClientID = true, "dispatch-token-exchange"
	answer.Thumbprint, answer.ExpiresAt = keyThumbprint(c.t, key), time.Now().Add(time.Hour).Unix()
	token := sharedScratchBroker().store(answer)
	signer := cipherclient.NewDPoPTransport(key, rankCaptureRequest{})
	present := func(req *http.Request) {
		toSign := req.Clone(req.Context())
		// dispatchAnswerWith already sends to the upstream. ReverseProxy's rewrite does the
		// same before signing. Both proofs therefore name Dispatch's advertised origin.
		toSign.Header.Set("Authorization", "DPoP "+token)
		signed, err := signer.RoundTrip(toSign)
		if err != nil {
			c.t.Errorf("sign rank fixture request: %v", err)
			return
		}
		req.Header.Set("Authorization", signed.Request.Header.Get("Authorization"))
		req.Header.Set("DPoP", signed.Request.Header.Get("DPoP"))
	}
	return token, present
}

type rankCaptureRequest struct{}

func (rankCaptureRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: r}, nil
}

func (p *deliveryRankProof) scopeRefused() {
	board, credentials := p.scopedRankBoard("", nil)
	a := board.project("A", 1)
	pvt := board.project("P", 1)
	a.boot()
	pvt.boot()
	_, sign := credentials.scoped(pvt.cfg.Project)
	status, body := dispatchAnswerWith(p.t, a.baseURL, http.MethodPost, "/api/v1/projects/"+a.cfg.Project+"/delivery-rank", rankRequestBody(), sign)
	p.note("credential scoped to %s requested %s's decision: HTTP %d %s", pvt.cfg.Project, a.cfg.Project, status, body)
	if status != http.StatusForbidden || !bytes.Contains(body, []byte(`"PROJECT_SCOPE"`)) {
		p.t.Fatalf("out-of-project rank read: HTTP %d %s", status, body)
	}
}

// makePrivateForDaemon keeps the browser owner as a separate control from the broker operator.
func (r *rankProject) makePrivateForDaemon() {
	r.t.Helper()
	status, body := dispatchAnswerWith(r.t, r.baseURL, http.MethodGet, "/api/v1/whoami", nil, func(req *http.Request) {
		req.Header.Set("X-Dispatch-User", scratchBrokerOperator)
	})
	if status != http.StatusOK {
		r.t.Fatalf("sign in the scratch broker operator: HTTP %d %s", status, body)
	}
	path := "/api/v2/projects/" + r.cfg.Project + "/access/persons/" + url.PathEscape(scratchBrokerOperator)
	dispatchCallAs(r.t, r.baseURL, http.MethodPut, path, nil, nil, asPerson)
	// Grant access first so a running daemon never loses visibility. Dispatch cannot switch
	// a project to private through the access route, so set visibility in the isolated store.
	if _, err := r.board.pool.Exec(r.t.Context(), `update projects set visibility='private' where key=$1`, r.cfg.Project); err != nil {
		r.t.Fatal(err)
	}
}

// scopeHidden is c-scope's hidden step: a private issue that stands above D and E of A is blocked
// by D, and A's decision, read with a credential that names A alone, takes no rank from it, as if
// it did not exist: E stays above D, hidden_inputs is false, and no answer names the private issue
// or its project.
func (p *deliveryRankProof) scopeHidden() {
	board, credentials := p.scopedRankBoard("", nil)
	a := board.project("A", 1)
	q := board.project("P", 1)
	const hiddenTitle = "Private ledger dependency"
	d := a.file("Prerequisite of the private issue", 2, nil)
	e := a.file("Independent start", 2, nil)
	hidden := q.file(hiddenTitle, 2, map[string]any{"blocked_by": []string{d.Key}})
	board.order(hidden, e, d)
	// The daemon's person can see Q, so the negative read checks token scope, not membership.
	q.makePrivateForDaemon()
	// Make the private input's sequence distinguishable from each visible sequence on the wire.
	const hiddenSeq = 800001123
	if _, err := board.pool.Exec(p.t.Context(), `update issues set last_seq=$1 where key=$2`, hiddenSeq, hidden.Key); err != nil {
		p.t.Fatal(err)
	}
	token, sign := credentials.scoped(a.cfg.Project)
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
	state := a.line(e, d)
	if line := state.Issues[d.Key].WaitingLine; line == nil || line.Priority != nil {
		p.t.Fatalf("%s stands in a priority band or in no line: %+v", d.Key, line)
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
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &got) != nil {
			continue
		}
		if got.Hidden {
			p.t.Fatalf("a decision read with the credential that names %s alone sets hidden_inputs: %s", a.cfg.Project, answer.body)
		}
		if len(got.Bands) == 1 && got.Bands[0].Band == record.BandAll && strings.Join(got.Bands[0].Starting, ",") == e.Key+","+d.Key {
			found = true
			p.note("scoped rank bytes: %s", answer.body)
		}
	}
	if !found {
		p.t.Fatal("the proxy saw no scoped decision with E above D in the one band")
	}
	p.note("the rank request for the private project was refused; no rank answer set hidden_inputs or contained its issue's key, title, sequence or project")
}
