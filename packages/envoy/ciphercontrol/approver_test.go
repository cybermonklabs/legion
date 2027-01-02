package ciphercontrol_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
)

type received struct {
	Method, Target, Authorization, ContentType, Body string
	Browser                                          []string
}

func broker(t *testing.T, answer http.HandlerFunc) (*ciphercontrol.Approver, *received) {
	t.Helper()
	got := &received{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		*got = received{
			Method: r.Method, Target: r.URL.RequestURI(), Authorization: r.Header.Get("Authorization"),
			ContentType: r.Header.Get("Content-Type"), Body: string(body), Browser: r.Header.Values(cipherwire.HeaderApproverBrowser),
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return ciphercontrol.NewApprover(server.URL, token("account-token"), server.Client()), got
}

func token(value string) func() (string, error) {
	return func() (string, error) { return value, nil }
}

func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// outcome is a call's answer without its type, so one table holds every call.
type outcome struct {
	relayed json.RawMessage
	read    any
	err     error
}

func of[T any](answer ciphercontrol.Answer[T], err error) outcome {
	if err != nil {
		return outcome{err: err}
	}
	read, err := answer.Read()
	return outcome{relayed: answer.Body, read: read, err: err}
}

func TestEachCallSendsItsRouteAndItsWireBody(t *testing.T) {
	code, scopes := "ABCD-1234", []string{"approve"}
	for name, row := range map[string]struct {
		call         func(context.Context, *ciphercontrol.Approver) outcome
		method, path string
		body         string
		browser      []string
		status       int
		answer       string
		read         any
	}{
		"pending": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.Pending(ctx, "ada@example.com"))
			},
			method: http.MethodGet, path: "/v1/pending?approver=ada%40example.com&state=pending&state=expired",
			answer: `{"pending":[{"record_id":"r1","state":"expired"}]}`,
			read:   cipherwire.PendingResponse{Pending: []cipherwire.PendingEntry{{RecordID: "r1", State: "expired"}}},
		},
		"a page of both states": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.PendingPage(ctx, "ada@example.com", ciphercontrol.PendingPage{Limit: 20, After: "p+1"}))
			},
			method: http.MethodGet, path: "/v1/pending?after=p%2B1&approver=ada%40example.com&limit=20&state=pending&state=expired",
			answer: `{"pending":[],"next_after":"p2"}`,
			read:   cipherwire.PendingPageResponse{Pending: []cipherwire.PendingEntry{}, NextAfter: "p2"},
		},
		"the oldest of one state": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.PendingPage(ctx, "ada@example.com", ciphercontrol.PendingPage{State: "pending", OldestFirst: true, Limit: 1}))
			},
			method: http.MethodGet, path: "/v1/pending?approver=ada%40example.com&limit=1&sort=requested_at&state=pending",
			answer: `{"pending":[{"record_id":"r1","state":"pending"}]}`,
			read:   cipherwire.PendingPageResponse{Pending: []cipherwire.PendingEntry{{RecordID: "r1", State: "pending"}}},
		},
		"a page with no limit, which the broker refuses": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.PendingPage(ctx, "ada@example.com", ciphercontrol.PendingPage{State: "expired"}))
			},
			method: http.MethodGet, path: "/v1/pending?approver=ada%40example.com&limit=0&state=expired",
			answer: `{"pending":[]}`, read: cipherwire.PendingPageResponse{Pending: []cipherwire.PendingEntry{}},
		},
		"count one state": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.PendingCount(ctx, "ada@example.com", "pending"))
			},
			method: http.MethodGet, path: "/v1/pending/count?approver=ada%40example.com&state=pending",
			answer: `{"pending":3}`, read: cipherwire.PendingCountResponse{Pending: 3},
		},
		"count both states": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.PendingCount(ctx, "ada@example.com", ""))
			},
			method: http.MethodGet, path: "/v1/pending/count?approver=ada%40example.com&state=pending&state=expired",
			answer: `{"pending":5}`, read: cipherwire.PendingCountResponse{Pending: 5},
		},
		"approve in a browser": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.Approve(ctx, "r/1", cipherwire.DecideRequest{Approver: "ada@example.com", Code: &code, Scopes: &scopes}, true))
			},
			method: http.MethodPost, path: "/v1/credential-requests/r%2F1/approve",
			body: `{"approver":"ada@example.com","code":"ABCD-1234","scopes":["approve"]}`, browser: []string{"true"},
			answer: `{"credential_id":null,"state":"approved"}`, read: cipherwire.DecisionResponse{State: "approved"},
		},
		"deny": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.Deny(ctx, "r1", cipherwire.DecideRequest{Approver: "ada@example.com"}, false))
			},
			method: http.MethodPost, path: "/v1/credential-requests/r1/deny", body: `{"approver":"ada@example.com"}`,
			answer: `{"state":"denied"}`, read: cipherwire.StateResponse{State: "denied"},
		},
		"machine lookup in a browser": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.MachineLookup(ctx, cipherwire.MachineLookupRequest{Code: code}, true))
			},
			method: http.MethodPost, path: "/v1/machine-logins/lookup", body: `{"code":"ABCD-1234"}`, browser: []string{"true"},
			answer: `{"record_id":"r1"}`, read: cipherwire.RecordResponse{RecordID: "r1"},
		},
		"grants": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.Grants(ctx, "ada@example.com"))
			},
			method: http.MethodGet, path: "/v1/grants?approver=ada%40example.com",
			answer: `{"grants":[{"grant_id":"g1"}]}`,
			read:   cipherwire.ApproverGrantsResponse{Grants: []cipherwire.ApproverGrantResp{{GrantID: "g1"}}},
		},
		"revoke a grant": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.RevokeByApprover(ctx, "g1", "ada@example.com"))
			},
			method: http.MethodPost, path: "/v1/grants/g1/revoke-by-approver", body: `{"approver":"ada@example.com"}`,
			answer: `{"state":"revoked"}`, read: cipherwire.StateResponse{State: "revoked"},
		},
		"dismiss": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.Dismiss(ctx, "r1", "ada@example.com"))
			},
			method: http.MethodPost, path: "/v1/credential-requests/r1/dismiss", body: `{"approver":"ada@example.com"}`,
			answer: `{"record_id":"r1","dismissed_by":"ada@example.com"}`,
			read:   cipherwire.DismissResponse{RecordID: "r1", DismissedBy: "ada@example.com"},
		},
		"machine logins": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.MachineLogins(ctx, "ada@example.com"))
			},
			method: http.MethodGet, path: "/v1/launcher-credentials?approver=ada%40example.com",
			answer: `{"credentials":[{"credential_id":"c1"}]}`,
			read:   cipherwire.LauncherCredentialsResponse{Credentials: []cipherwire.LauncherCredentialResp{{CredentialID: "c1"}}},
		},
		"revoke a machine login": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.RevokeMachineLogin(ctx, "c1", "ada@example.com"))
			},
			method: http.MethodPost, path: "/v1/launcher-credentials/c1/revoke-by-approver", body: `{"approver":"ada@example.com"}`,
			answer: `{"state":"revoked"}`, read: cipherwire.StateResponse{State: "revoked"},
		},
		"sign-ins": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.SignIns(ctx, "ada@example.com"))
			},
			method: http.MethodGet, path: "/v1/person-signins?person=ada%40example.com",
			answer: `{"signins":[{"signin_id":"s1"}]}`,
			read:   cipherwire.PersonSignInsResponse{SignIns: []cipherwire.PersonSignInResp{{SignInID: "s1"}}},
		},
		"revoke a sign-in": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.RevokeSignIn(ctx, "s1", "ada@example.com"))
			},
			method: http.MethodPost, path: "/v1/person-signins/s1/revoke", body: `{"person":"ada@example.com"}`,
			answer: `{"state":"revoked","tokens_ended":2}`, read: cipherwire.PersonSignInRevokedResponse{State: "revoked", TokensEnded: 2},
		},
		"a session's token": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return of(a.SessionToken(ctx, cipherwire.SessionTokenRequest{
					Session: "s1", Person: "ada@example.com", Projects: []string{"ACME"}, AgentToken: "t1", AgentTokenHash: "h1",
					Proof: "p1", ProofMethod: "POST", ProofURL: "https://dispatch.example/api/v2/agents/s1/envoy-tokens",
				}))
			},
			method: http.MethodPost, path: "/v1/session-tokens",
			body: `{"session":"s1","person":"ada@example.com","projects":["ACME"],"agent_token":"t1","agent_token_hash":"h1","proof":"p1","proof_method":"POST",` +
				`"proof_url":"https://dispatch.example/api/v2/agents/s1/envoy-tokens"}`,
			answer: `{"access_token":"a1","token_type":"DPoP","expires_in":3600,"authority":{"v":1},"envoy_path":"native"}`,
			read:   cipherwire.SessionToken{AccessToken: "a1", TokenType: "DPoP", ExpiresIn: 3600, Authority: json.RawMessage(`{"v":1}`), Path: "native"},
		},
		"tell of losses": {
			call: func(ctx context.Context, a *ciphercontrol.Approver) outcome {
				return outcome{err: a.TellLosses(ctx, cipherwire.AccessLosses{Losses: []cipherwire.AccessLoss{{
					ID: "l1", Person: "ada@example.com", Project: "PRIV", RecordedAt: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC),
				}}})}
			},
			method: http.MethodPost, path: "/v1/access-losses",
			body:   `{"losses":[{"id":"l1","person":"ada@example.com","project":"PRIV","recorded_at":"2026-12-31T12:00:00Z"}]}`,
			status: http.StatusNoContent,
		},
	} {
		t.Run(name, func(t *testing.T) {
			approver, got := broker(t, answering(cmp.Or(row.status, http.StatusOK), row.answer))
			answer := row.call(t.Context(), approver)
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			want := received{Method: row.method, Target: row.path, Authorization: "Bearer account-token", Body: row.body, Browser: row.browser}
			if row.body != "" {
				want.ContentType = "application/json"
			}
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("the broker received %+v\nwant %+v", *got, want)
			}
			if string(answer.relayed) != row.answer || !reflect.DeepEqual(answer.read, row.read) {
				t.Errorf("answered %s read as %+v\nwant %s read as %+v", answer.relayed, answer.read, row.answer, row.read)
			}
		})
	}
}

func TestARefusalKeepsItsStatusItsBodyAndWhatItSays(t *testing.T) {
	const refusal = `{"code":"APPROVE_ON_PAGE","error":"decide it there","approve_url":"https://broker.example/approve/r1","answer_id":"a1"}`
	for name, row := range map[string]struct {
		status      int
		body, retry string
		refusal     cipherwire.Refusal
		want        string
	}{
		"the broker's own": {http.StatusConflict, refusal, "", cipherwire.Refusal{
			Code: "APPROVE_ON_PAGE", Error: "decide it there", ApproveURL: "https://broker.example/approve/r1", AnswerID: "a1",
		}, "the broker answered 409 APPROVE_ON_PAGE"},
		"one that says when to come back":   {http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"later"}`, "17", cipherwire.Refusal{Code: "RATE_LIMITED", Error: "later"}, "the broker answered 429 RATE_LIMITED"},
		"one with a member of another type": {http.StatusServiceUnavailable, `{"code":"RATE_LIMITED","error":{}}`, "7", cipherwire.Refusal{Code: "RATE_LIMITED"}, "the broker answered 503 RATE_LIMITED"},
		"a proxy's page":                    {http.StatusBadGateway, "<html>bad gateway</html>", "", cipherwire.Refusal{}, "the broker answered 502"},
		"another server's JSON":             {http.StatusForbidden, `{"error":"no route"}`, "", cipherwire.Refusal{}, "the broker answered 403"},
		"a redirect it does not follow":     {http.StatusNotModified, "", "", cipherwire.Refusal{}, "the broker answered 304"},
	} {
		t.Run(name, func(t *testing.T) {
			approver, _ := broker(t, func(w http.ResponseWriter, r *http.Request) {
				if row.retry != "" {
					w.Header().Set("Retry-After", row.retry)
				}
				answering(row.status, row.body)(w, r)
			})
			_, err := approver.Grants(t.Context(), "ada@example.com")
			refused, ok := errors.AsType[*ciphercontrol.RefusedError](err)
			if !ok {
				t.Fatalf("Grants = %v, want a refusal", err)
			}
			if refused.Status != row.status || string(refused.Body) != row.body || refused.RetryAfter != row.retry || refused.Refusal != row.refusal {
				t.Errorf("refused as %+v (body %s)", refused, refused.Body)
			}
			if refused.Error() != row.want {
				t.Errorf("Error() = %q, want %q", refused.Error(), row.want)
			}
		})
	}
}

func TestNoCallFollowsARedirectToAnotherAddress(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		answering(http.StatusOK, `{"state":"revoked"}`)(w, r)
	}))
	defer elsewhere.Close()
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		approver, _ := broker(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(status)
		})
		_, unread := approver.Grants(t.Context(), "ada@example.com")
		_, unrevoked := approver.RevokeMachineLogin(t.Context(), "c1", "ada@example.com")
		_, unserved := approver.Capabilities(t.Context())
		for call, err := range map[string]error{"a read": unread, "a revoke": unrevoked, "the metadata": unserved} {
			if refused, ok := errors.AsType[*ciphercontrol.RefusedError](err); !ok || refused.Status != status {
				t.Errorf("a %d to %s answers %v, want a refusal with that status", status, call, err)
			}
		}
		if calls := reached.Swap(0); calls != 0 {
			t.Errorf("a %d took %d calls to another address, want none", status, calls)
		}
	}
}

func TestACallThatReachesNoBrokerIsNoRefusal(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	_, err := ciphercontrol.NewApprover(gone.URL, token("account-token"), http.DefaultClient).Grants(t.Context(), "ada@example.com")
	if _, refused := errors.AsType[*ciphercontrol.RefusedError](err); err == nil || refused {
		t.Fatalf("Grants from a closed server = %v, want an error that is no refusal", err)
	}
}

func TestATokenThatCannotBeReadSendsNothing(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	unread := errors.New("the token file is empty")
	_, err := ciphercontrol.NewApprover(server.URL, func() (string, error) { return "", unread }, server.Client()).Grants(t.Context(), "ada@example.com")
	if !errors.Is(err, unread) || calls.Load() != 0 {
		t.Fatalf("Grants = %v after %d calls, want the token's own error and no call", err, calls.Load())
	}
}

func TestAnAnswerThatIsNotItsTypeIsReadAsAnError(t *testing.T) {
	approver, _ := broker(t, answering(http.StatusOK, `<html>`))
	answer, err := approver.Grants(t.Context(), "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if read, err := answer.Read(); err == nil {
		t.Fatalf("Read() = %+v, want an error", read)
	}
}
