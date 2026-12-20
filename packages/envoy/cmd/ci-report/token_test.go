package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testport"
)

// writeAudience is the audience of the job's write token: the config's, which the action's step
// report gives the reporter in DISPATCH_RESULTS_AUDIENCE.
const writeAudience = "https://dispatch.example.test"

// tokenLife is how long a token of GitHub's token endpoint lasts: its exp is five minutes after it
// was minted.
const tokenLife = 5 * time.Minute

// mintedTokens counts the stand-in tokens jwtUntil makes, so each is a value of its own.
var mintedTokens atomic.Int64

// jwtUntil is a stand-in of a GitHub Actions token whose exp is exp: three base64url parts, a
// header and a payload that read as JSON objects, the payload holding an iss, that exp and a jti
// of its own, and a signature that nothing here checks, since only Dispatch verifies a token.
func jwtUntil(exp time.Time) string {
	part := func(value map[string]any) string {
		encoded, _ := json.Marshal(value) // a map of strings and numbers always encodes
		return base64.RawURLEncoding.EncodeToString(encoded)
	}
	return part(map[string]any{"alg": "RS256", "typ": "JWT"}) + "." +
		part(map[string]any{"iss": "https://token.actions.githubusercontent.com", "aud": writeAudience, "exp": exp.Unix(), "jti": fmt.Sprint(mintedTokens.Add(1))}) +
		".c2lnbmF0dXJl"
}

// tokenEndpoint is a stand-in of the job's token endpoint of GitHub, which the runner names in
// ACTIONS_ID_TOKEN_REQUEST_URL: a GET of /_apis/idtoken with api-version 2.0 that carries
// requestBearer gets a new token whose exp is tokenLife after now's present, or, where status is
// not 200, that status. It keeps the audience each request named, in order, and the exp of each
// token it minted.
type tokenEndpoint struct {
	server    *httptest.Server
	url       string
	mu        sync.Mutex
	audiences []string
	minted    map[string]time.Time
}

func newTokenEndpoint(t *testing.T, status int, now func() time.Time) *tokenEndpoint {
	t.Helper()
	e := &tokenEndpoint{minted: map[string]time.Time{}}
	e.server = githubtest.Serve(t, githubtest.Spec{Token: requestBearer, Handle: func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/_apis/idtoken" || query.Get("api-version") != "2.0" {
			githubtest.Unexpected(t, w, r)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.audiences = append(e.audiences, query.Get("audience"))
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"this stand-in mints no token"}`)
			return
		}
		exp := now().Add(tokenLife)
		token := jwtUntil(exp)
		e.minted[token] = exp
		fmt.Fprintf(w, `{"count":1,"value":%q}`, token)
	}})
	e.url = e.server.URL + "/_apis/idtoken?api-version=2.0"
	return e
}

// env is the environment of a reporter that holds held in DISPATCH_RESULTS_TOKEN and renews it at
// e for writeAudience, with oidcEnv's bearer.
func (e *tokenEndpoint) env(held string) []string {
	return []string{envVar(resultsToken, held), envVar("ACTIONS_ID_TOKEN_REQUEST_URL", e.url), envVar(resultsAudience, writeAudience)}
}

// asked is the audience of each request e got, in order, and the exp of each token it minted.
func (e *tokenEndpoint) asked() ([]string, map[string]time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.audiences), maps.Clone(e.minted)
}

// TestATokenNearItsExpIsRenewedBeforeTheCall runs ci-report over the probe holding a job token
// whose exp is 30 s away, less than a call's bound: before the first call it asks the token
// endpoint, with the runner's bearer, for one token of the audience DISPATCH_RESULTS_AUDIENCE
// names, writes that token's mask on standard error, and every call presents the new token, which
// still has a call's bound left when the run ends. No call gets GitHub's token request, and no
// line but the mask quotes the new token: in mode quote-token, where the command quotes the token
// it presented, each why holds "[redacted]" in its place.
func TestATokenNearItsExpIsRenewedBeforeTheCall(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	for _, row := range []struct {
		mode  string
		code  int
		lines []line
	}{
		{"store", 0, p.stored()},
		{"quote-token", 1, p.answered(1, quotedTokenBefore+redacted+quotedTokenAfter+"\n"+quotedTokenRefusal)},
	} {
		t.Run(row.mode, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			stub := newStub(t)
			endpoint := newTokenEndpoint(t, http.StatusOK, time.Now)
			held := jwtUntil(time.Now().Add(30 * time.Second))
			got := runReporter(t, binary, dir, append(stub.env(row.mode), endpoint.env(held)...), p.args(stub.path)...)
			ended := time.Now()
			if got.code != row.code {
				t.Errorf("exit %d, want %d; stderr:\n%s", got.code, row.code, got.stderr)
			}
			expectLines(t, got.stdout, row.lines)
			calls := stub.calls(t)
			if !slices.EqualFunc(calls, p.wantCalls(t, commit), equalCall) {
				t.Errorf("the stub got %+v\nwant the probe's calls, none with GitHub's token request", calls)
			}
			audiences, minted := endpoint.asked()
			if !slices.Equal(audiences, []string{writeAudience}) {
				t.Errorf("the token endpoint was asked for the audiences %q, want one request for %q", audiences, writeAudience)
			}
			for i, c := range calls {
				exp, ok := minted[c.token]
				if !ok {
					t.Errorf("call %d presented a token the endpoint did not mint (the token held at the start: %t)", i, c.token == held)
					continue
				}
				if left := exp.Sub(ended); left < callBound {
					t.Errorf("call %d presented a token with %s left when the run ended, less than a call's bound of %s", i, left, callBound)
				}
			}
			for token := range minted {
				mask := "::add-mask::" + token + "\n"
				if !strings.Contains(got.stderr, mask) {
					t.Errorf("stderr holds no mask of the new token:\n%s", got.stderr)
				}
				if strings.Contains(got.stdout+strings.ReplaceAll(got.stderr, mask, ""), token) {
					t.Errorf("a line other than its mask quotes the new token:\nstdout:\n%s\nstderr:\n%s", got.stdout, got.stderr)
				}
			}
		})
	}
}

// TestATokenThatNeedsNoRenewalIsPresentedAsItIs runs ci-report over the probe with a token
// endpoint that would answer: the result grant's placeholder, which reads as no JWT, is never
// renewed, and nor is a job token with a whole token's life left; every call presents the token
// held, and the endpoint is asked nothing.
func TestATokenThatNeedsNoRenewalIsPresentedAsItIs(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	for _, row := range []struct{ name, held string }{
		{"the result grant's placeholder", "envoy-placeholder-results-renewal-3f9a"},
		{"a job token GitHub has just minted", jwtUntil(time.Now().Add(tokenLife))},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, commit := checkout(t, probeSpec)
			stub := newStub(t)
			endpoint := newTokenEndpoint(t, http.StatusOK, time.Now)
			got := runReporter(t, binary, dir, append(stub.env("store"), endpoint.env(row.held)...), p.args(stub.path)...)
			if got.code != 0 {
				t.Errorf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
			}
			expectLines(t, got.stdout, p.stored())
			calls := stub.calls(t)
			if !slices.EqualFunc(calls, p.wantCalls(t, commit), equalCall) {
				t.Errorf("the stub got %+v\nwant the probe's calls", calls)
			}
			for i, c := range calls {
				if c.token != row.held {
					t.Errorf("call %d presented another token than the one held", i)
				}
			}
			if audiences, _ := endpoint.asked(); len(audiences) != 0 {
				t.Errorf("the token endpoint was asked for the audiences %q, want no request", audiences)
			}
		})
	}
}

// TestAFailedTokenRequestStoresNothingAndTheNextCallAsksAgain runs ci-report over the probe holding
// a job token whose exp is 30 s away, whose renewal fails: each recorded check gets no call, and
// its line has exit -1, stored false and a why that names GitHub's token endpoint and the cause;
// each later check asks again, and the run exits 1.
func TestAFailedTokenRequestStoresNothingAndTheNextCallAsksAgain(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	for _, row := range []struct {
		name string
		// env is what the row changes of endpoint.env.
		env       func(t *testing.T) []string
		cause     string
		audiences []string
	}{
		{
			name: "the endpoint refuses the request", env: func(*testing.T) []string { return nil },
			cause: "403 Forbidden", audiences: []string{writeAudience, writeAudience, writeAudience},
		},
		{
			name: "the endpoint cannot be reached",
			env: func(t *testing.T) []string {
				return []string{envVar("ACTIONS_ID_TOKEN_REQUEST_URL", "http://"+testport.Refused(t)+"/_apis/idtoken?api-version=2.0")}
			},
			cause: "connection refused",
		},
		{
			name: "the step names no audience", env: func(*testing.T) []string { return []string{envVar(resultsAudience, "")} },
			cause: resultsAudience,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := checkout(t, probeSpec)
			stub := newStub(t)
			endpoint := newTokenEndpoint(t, http.StatusForbidden, time.Now)
			env := slices.Concat(stub.env("store"), endpoint.env(jwtUntil(time.Now().Add(30*time.Second))), row.env(t))
			got := runReporter(t, binary, dir, env, p.args(stub.path)...)
			if got.code != 1 {
				t.Errorf("exit %d, want 1; stderr:\n%s", got.code, got.stderr)
			}
			if calls := stub.calls(t); len(calls) != 0 {
				t.Errorf("the stub got %d calls, want none", len(calls))
			}
			lines := parseLines(t, got.stdout)
			whys := map[string]string{}
			for _, l := range lines {
				if slices.Contains(recordedChecks, l.Check) {
					whys[l.Check] = l.Why
					if !strings.Contains(l.Why, "GitHub's token endpoint") || !strings.Contains(l.Why, row.cause) {
						t.Errorf("the why of %s does not name GitHub's token endpoint and %q: %s", l.Check, row.cause, l.Why)
					}
				}
			}
			want := p.answered(-1, "")
			for i := range want {
				if why, ok := whys[want[i].Check]; ok {
					want[i].Why = why
				}
			}
			if !slices.EqualFunc(lines, want, equalLine) {
				t.Errorf("stdout:\n%s\nwant the lines of %s, each recorded check's with exit -1, stored false and the why of its token request", got.stdout, describe(want))
			}
			if audiences, _ := endpoint.asked(); !slices.Equal(audiences, row.audiences) {
				t.Errorf("the token endpoint was asked for the audiences %q, want %q", audiences, row.audiences)
			}
			if want := "; 0 results written, 3 calls failed\n"; !strings.HasSuffix(got.stderr, want) {
				t.Errorf("stderr does not end with %q:\n%s", want, got.stderr)
			}
		})
	}
}

// Over a run of calls 40 s apart for twice a token's life, on the run's own clock, each call
// presents a token with at least a call's bound left: forCall asks the token endpoint for a new
// token before exactly those calls that the token it holds would not outlast by renewMargin,
// writes the new token's mask first on the writer it is given, and keeps every other variable of
// the environment.
func TestEachCallOfARunLongerThanATokensLifePresentsOneThatOutlastsIt(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	start := time.Unix(1_900_000_000, 0)
	now := start
	endpoint := newTokenEndpoint(t, http.StatusOK, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	held := jwtUntil(start.Add(tokenLife))
	settings := map[string]string{
		resultsToken: held, resultsAudience: writeAudience,
		"ACTIONS_ID_TOKEN_REQUEST_URL": endpoint.url, "ACTIONS_ID_TOKEN_REQUEST_TOKEN": requestBearer,
	}
	token := newJobToken(func(name string) string { return settings[name] }, endpoint.server.Client())
	exps := map[string]time.Time{held: start.Add(tokenLife)}
	env, presented, renewals := []string{"PATH=/usr/bin", envVar(resultsToken, held)}, held, 0
	for at := time.Duration(0); at <= 2*tokenLife; at += 40 * time.Second {
		mu.Lock()
		now = start.Add(at)
		mu.Unlock()
		var stderr bytes.Buffer
		next, err := token.forCall(env, start.Add(at), &stderr)
		if err != nil {
			t.Fatalf("at %s: %v", at, err)
		}
		audiences, minted := endpoint.asked()
		maps.Copy(exps, minted)
		due := exps[presented].Sub(start.Add(at)) < callBound+renewMargin
		if asked := len(audiences) > renewals; asked != due {
			t.Errorf("at %s the token held had %s left, and forCall asked for a new one: %t, want %t", at, exps[presented].Sub(start.Add(at)), asked, due)
		}
		renewals = len(audiences)
		var values []string
		for _, variable := range next {
			if value, ok := strings.CutPrefix(variable, resultsToken+"="); ok {
				values = append(values, value)
			}
		}
		if len(values) != 1 || !slices.Contains(next, "PATH=/usr/bin") || len(next) != 2 {
			t.Fatalf("at %s forCall answers an environment of %d variables with %d of %s, want PATH and one token", at, len(next), len(values), resultsToken)
		}
		exp, ok := exps[values[0]]
		if !ok {
			t.Fatalf("at %s the call presents a token neither held nor minted", at)
		}
		if left := exp.Sub(start.Add(at)); left < callBound {
			t.Errorf("at %s the call presents a token with %s left, less than a call's bound of %s", at, left, callBound)
		}
		if mask := "::add-mask::" + values[0] + "\n"; due != strings.HasPrefix(stderr.String(), mask) || (!due && stderr.Len() != 0) {
			t.Errorf("at %s, renewed %t, forCall wrote %q", at, due, stderr.String())
		}
		env, presented = next, values[0]
	}
	if renewals == 0 {
		t.Errorf("a run of twice a token's life asked for no new token")
	}
}
