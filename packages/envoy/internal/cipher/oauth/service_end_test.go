package oauth_test

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func (f *signInFixture) googleTokenAt(t *testing.T, times map[string]any) string {
	t.Helper()
	claims := map[string]any{"iss": f.issuer, "sub": "110" + pinnedMachine, "aud": machineAudience, "email": pinnedMachine, "email_verified": true}
	maps.Copy(claims, times)
	return f.googleIssuer.Mint(t, f.googleKey, claims)
}

func newMachinesFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(*oauth.Config) {}, listing(
		[]kubernetes.AccountEntry{{Account: daemonAccount, Project: project, Person: person, Session: daemonSession}}, nil,
		google.GoogleEntry{Account: pinnedMachine, Service: pinnedFleet, Project: project, Person: person, Session: "pinned-box"},
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Project: project, Person: person, Session: "fleet-box"}))
}

func TestGoogleTokensLiveAtMostAnHour(t *testing.T) {
	t.Parallel()
	f := newMachinesFixture(t)
	at := func(issued, expires time.Duration) map[string]any {
		now := time.Now()
		return map[string]any{"iat": now.Add(issued).Unix(), "exp": now.Add(expires).Unix()}
	}
	for name, c := range map[string]struct {
		times map[string]any
		taken bool
	}{
		"of an hour, near its end":                    {at(-59*time.Minute, time.Minute), true},
		"of an hour and the clocks' tolerance":        {at(-10*time.Minute, 51*time.Minute), true},
		"of more than an hour and the tolerance":      {at(-10*time.Minute, 52*time.Minute), false},
		"of 95 minutes, in the last hour of its life": {at(-40*time.Minute, 55*time.Minute), false},
		"made in the future":                          {at(5*time.Minute, 50*time.Minute), false},
		"with no issue time":                          {map[string]any{"exp": time.Now().Add(30 * time.Minute).Unix()}, false},
	} {
		token := f.googleTokenAt(t, c.times)
		want := http.StatusBadRequest
		if c.taken {
			want = http.StatusOK
		}
		if status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeGoogle, ""), newKey(t)); status != want {
			t.Errorf("the trade of a Google token %s = %d %v, want %d", name, status, body, want)
		}
		signIn := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), token, "ada-box")
		if status, body := f.exchange(t, signIn, newKey(t)); status != want {
			t.Errorf("a person's sign-in beside a machine's Google token %s = %d %v, want %d", name, status, body, want)
		}
		claims, origin, err := f.provider.VerifyMachineToken(t.Context(), oauthwire.SubjectTokenTypeGoogle, token)
		if (err == nil) != c.taken {
			t.Errorf("a pane call with a Google token %s = %v, want it taken: %t", name, err, c.taken)
		}
		if issued, _ := c.times["iat"].(int64); err == nil && (claims.Principal != google.Principal(pinnedMachine) || origin.Account != pinnedMachine || origin.Issued.Unix() != issued) {
			t.Errorf("a pane call with a Google token %s comes from %+v as %q, want %s with the token's own issue time", name, origin, claims.Principal, pinnedMachine)
		}
	}

	day := f.podToken(t, "a-pod", func(claims map[string]any) {
		claims["sub"] = daemonAccount
		maps.Copy(claims, at(-time.Hour, 23*time.Hour))
	})
	f.exchanged(t, exchangeForm(day, oauthwire.SubjectTokenTypeKubernetes, ""), newKey(t))
	if _, origin, err := f.provider.VerifyMachineToken(t.Context(), oauthwire.SubjectTokenTypeKubernetes, day); err != nil || origin.Pod != "a-pod" {
		t.Errorf("a pane call with a Kubernetes token of a day = %+v, %v, want it taken as the pod's", origin, err)
	}
}
