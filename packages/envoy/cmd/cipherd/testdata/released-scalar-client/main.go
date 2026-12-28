// This test-only probe is copied into an archived release's Envoy module before it is built.
// Every authentication check, including HTTP introspection, uses that release's Verifier, and so
// does the lapse judgment it reports: the release's own Verifier.Lapsed of each caller it verified,
// where that Verifier has the method, and false for a Verifier without it (lapsed), such as this
// checkout's strict holder, which keeps no answer past its deadline. Credentials arrive only
// through standard input. Output contains no credential or proof.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

var releaseCommit, releaseVersion string

type input struct {
	BrokerURL    string   `json:"broker_url"`
	AccountToken string   `json:"account_token"`
	KeyPKCS8     []byte   `json:"key_pkcs8"`
	Tokens       []string `json:"tokens"`
}

// result is one token's outcome, the caller the release's Verifier read, and whether that Verifier
// judges the caller lapsed: not held, with a not-held deadline that is not after the Verifier's
// clock. Lapsed is the release's own Verifier.Lapsed judgment where its Verifier has one, and false
// for a Verifier without it, which keeps no answer past its deadline (lapsed). It is false for a
// token that did not verify.
type result struct {
	Outcome string             `json:"outcome"`
	Caller  ciphertoken.Caller `json:"caller"`
	Lapsed  bool               `json:"lapsed"`
}

type output struct {
	Commit  string   `json:"commit"`
	Version string   `json:"version"`
	Results []result `json:"results"`
}

type account string

func (a account) Read() (string, error) { return string(a), nil }

// spentProofs follows cmd/cipherd/result_write_test.go's in-memory replay store. This process
// serves one verifier and retains every spent (jti, htu) pair until the probe exits.
type spentProofs struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *spentProofs) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	key := jti + "\x00" + htu
	used := s.seen[key]
	s.seen[key] = true
	return used, nil
}

func main() {
	if err := run(); err != nil {
		// Do not print errors from JSON, key parsing or requests: input can contain credentials.
		fmt.Fprintln(os.Stderr, "released-scalar-client: probe setup or transport failed")
		os.Exit(1)
	}
}

func run() error {
	var in input
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&in); err != nil {
		return err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(in.KeyPKCS8)
	if err != nil {
		return err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || len(in.Tokens) == 0 || in.AccountToken == "" || releaseCommit == "" || releaseVersion == "" {
		return errors.New("probe input or release stamp is incomplete")
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		return err
	}
	defer listener.Close()
	origin := "http://" + listener.Addr().String()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: in.BrokerURL, Account: account(in.AccountToken), Origins: []string{origin},
		Replay: &spentProofs{}, Address: func(r *http.Request) string { return r.RemoteAddr },
	})
	if err != nil {
		return err
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := verifier.Verify(r.Context(), r)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result{Outcome: outcome(err), Caller: caller, Lapsed: err == nil && lapsed(verifier, caller)})
	})}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// These requests stay on the bound loopback listener, independent of proxy environment.
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 30 * time.Second, Transport: cipherclient.NewDPoPTransport(key, transport)}
	out := output{Commit: releaseCommit, Version: releaseVersion}
	for _, token := range in.Tokens {
		request, err := http.NewRequest(http.MethodGet, origin+"/probe", nil)
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		var result result
		err = json.NewDecoder(response.Body).Decode(&result)
		response.Body.Close()
		if err != nil {
			return err
		}
		out.Results = append(out.Results, result)
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

// lapsed is the release's own Verifier.Lapsed judgment of caller where verifier has that method,
// and false where it has none: a Verifier of a build without it, this checkout's strict holder
// among them, keeps no answer past its deadline, so no caller it verified has lapsed. It is read
// through an interface so the one file builds on every module it is copied into.
func lapsed(verifier any, caller ciphertoken.Caller) bool {
	judge, ok := verifier.(interface{ Lapsed(ciphertoken.Caller) bool })
	return ok && judge.Lapsed(caller)
}

const standingLapsedText = "brokertoken: the broker's answer that the token's person is not held has passed its deadline"

func outcome(err error) string {
	switch {
	case err == nil:
		return "verified"
	case errors.Is(err, ciphertoken.ErrNotActive):
		return "not_active"
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return "key_mismatch"
	case errors.Is(err, ciphertoken.ErrNotASession):
		return "not_a_session"
	case errors.Is(err, ciphertoken.ErrProofInvalid):
		return "proof_invalid"
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable) && strings.Contains(err.Error(), standingLapsedText):
		return "standing_lapsed"
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		return "broker_unreachable"
	default:
		return "verification_failed"
	}
}
