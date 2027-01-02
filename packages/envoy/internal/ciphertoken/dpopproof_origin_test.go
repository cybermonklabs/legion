package ciphertoken_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

const (
	inClusterResults = "http://10.0.0.5:8766/api/v1/projects/P/results"
	publicResults    = dispatchOrigin + "/api/v1/projects/P/results"
)

type recordingTransport struct{ last *http.Request }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.last = req
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

func TestAProofForDispatchsOriginIsAcceptedWhereverTheRequestArrives(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("mint the key: %v", err)
	}
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the key: %v", err)
	}
	const token = "a-results-token-the-airlock-holds"
	signed := func(htu, ath string) string {
		t.Helper()
		compact, err := dpopproof.Sign(key, http.MethodPost, htu, "", ath)
		if err != nil {
			t.Fatalf("dpopproof.Sign: %v", err)
		}
		return compact
	}
	recorder := &recordingTransport{}
	clientWrite, err := http.NewRequest(http.MethodPost, inClusterResults, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientWrite.Header.Set("Authorization", "DPoP "+token)
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, recorder)}).Do(clientWrite)
	if err != nil {
		t.Fatalf("sign through cipherclient's transport: %v", err)
	}
	response.Body.Close()
	clientsProof := recorder.last.Header.Get("DPoP")

	rows := []struct {
		name string
		dpop string
		want error
	}{
		{"a proof naming Dispatch's origin and the path", signed(publicResults, dpopproof.TokenHash(token)), nil},
		{"a proof naming the in-cluster URL", signed(inClusterResults, dpopproof.TokenHash(token)), ciphertoken.ErrProofInvalid},
		{"cipherclient's transport sending to the in-cluster URL", clientsProof, ciphertoken.ErrProofInvalid},
		{"a proof whose ath names another token", signed(publicResults, dpopproof.TokenHash("another-token")), ciphertoken.ErrProofInvalid},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t, func(options *ciphertoken.Options) { options.ServesResults = true })
			rig.broker.Says(token, resultsToken(jkt, time.Hour))
			write := httptest.NewRequest(http.MethodPost, inClusterResults, nil)
			write.Header.Set("Authorization", "DPoP "+token)
			write.Header.Set("DPoP", row.dpop)
			write.RemoteAddr = callerAddress
			caller, err := rig.verifier.Verify(t.Context(), write)
			if row.want == nil {
				if err != nil || !caller.ResultsOnly || caller.Session != resultsSession {
					t.Fatalf("Verify = %+v, %v; want the run's results-only caller of the token's session", caller, err)
				}
				return
			}
			if !errors.Is(err, row.want) {
				t.Fatalf("Verify = %+v, %v; want %v", caller, err, row.want)
			}
		})
	}
}

func TestAProofsTargetIsTheRequestAtAnOriginOfDispatch(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("mint the key: %v", err)
	}
	const other, path = "https://agents.dispatch.example", "/api/v2/agents/an%20agent/envoy-tokens"
	rig := newRig(t, func(options *ciphertoken.Options) { options.Origins = []string{dispatchOrigin, other} })
	for _, row := range []struct{ name, signed, want string }{
		{"the first origin", dispatchOrigin + path, dispatchOrigin + path},
		{"another origin", other + path, other + path},
		{"another origin for another path", other + "/api/v2/me", other + path},
		{"an address of somebody else", "https://elsewhere.example" + path, dispatchOrigin + path},
		{"no proof", "", dispatchOrigin + path},
	} {
		request, err := http.NewRequest(http.MethodPost, "http://10.0.0.7:8080"+path+"?session=s", nil)
		if err != nil {
			t.Fatal(err)
		}
		if row.signed != "" {
			signed, err := dpopproof.Sign(key, http.MethodPost, row.signed, "", "")
			if err != nil {
				t.Fatalf("dpopproof.Sign: %v", err)
			}
			request.Header.Set("DPoP", signed)
		}
		if got := rig.verifier.ProofTarget(request); got != row.want {
			t.Errorf("a proof for %s has to name %s, want %s", row.name, got, row.want)
		}
	}
}
