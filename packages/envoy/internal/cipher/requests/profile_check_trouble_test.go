// packages/envoy/internal/cipher/requests/profile_check_trouble_test.go
// Trouble that is no verdict on a profile's scope — a GitHub that cannot be reached or answers no
// verdict, a stored value that cannot be read, the check's own bounds — ends the check mint and
// leaves the request on the path of a request no check ran for: the person is asked, and the
// release makes the refusal the check did not. An outage at GitHub must not stop every GitHub
// App request of the fleet, which is a larger failure than the spent approval the check saves.
//
// Each row below therefore goes the whole way: the request is written pending, a person approves
// it, and the grant is released, which is where the refusal is read. The statuses named are the
// ones the HTTP route maps those errors to (api/handlers_requests.go, grantValues); the rows read
// the error rather than the status because the mapping is already pinned over real HTTP
// (api_test.go's TestAFailedMintIs502MintFailed and api/profile_test.go), while which error one
// kind of trouble earns is this file's own subject and the Machine's own answer.
package requests_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// failingSecretRead is the broker's secrets reader with one source's read failing, which is the
// Secrets Manager outage a check and a release both meet: the error is not "no such secret", so
// neither reads it as a secret the policy no longer serves.
type failingSecretRead struct {
	secretstore.Reader
	source string
	err    error
}

func (f failingSecretRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	if source == f.source {
		return "", f.err
	}
	return f.Reader.Read(ctx, source, secretstore.ReadOptions{})
}

// storeSourceOf is the Secrets Manager source name the broker reads name's stored value with,
// read out of the policy snapshot it releases from, so a reader that fails this one fails
// exactly the read the check and the release both make.
func storeSourceOf(t *testing.T, f *profileFixture, name string) string {
	t.Helper()
	_, source, minted, err := policy.ParseTypeSource(f.Policy.Get().Secrets[name].Source)
	if err != nil || !minted {
		t.Fatalf("%s's source is %q, %v; want a minted type's", name, source, err)
	}
	return source
}

// answerStatus is a token-route hook answering status with body to every token request, for the
// answers GitHub gives that are no verdict on a narrowing.
func answerStatus(status int, header map[string]string, body string) func(http.ResponseWriter, int) bool {
	return func(w http.ResponseWriter, _ int) bool {
		for name, value := range header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return true
	}
}

// answersInstallationsWith makes the stand-in answer status, with body, to the call that lists
// the App's installations, and leaves every other route to the stand-in's own answer. The token
// hook (answersTokensWith) does not reach that call: GitHub answers it before any token is
// asked for, and the App's own JWT is what it refuses.
func answersInstallationsWith(stand *gitHubStand, status int, body string) {
	stand.service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method == http.MethodGet && strings.HasSuffix(seen.Path, "/app/installations") {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return true
		}
		return stand.answer(w, r, seen)
	})
}

// refusesEveryConnection makes the stand-in refuse each connection made to it from here on: it
// takes the connection from its HTTP server and resets it (SO_LINGER of zero, then close) before
// any answer, so its caller reads no byte of GitHub's. The stand-in keeps its address bound until
// the test ends, which closing it would not: the port a closed stand-in frees is any listener's to
// take, and a stand-in that a test running beside this one starts can take it and answer this
// fixture's minter, which still points there.
func refusesEveryConnection(stand *gitHubStand) {
	stand.service.AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			// net/http's own way to drop a connection with no answer.
			panic(http.ErrAbortHandler)
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		_ = conn.Close()
		return true
	})
}

// TestNarrowingCheckTroubleLetsTheRequestThroughAndTheReleaseRefuses: trouble of any kind leaves
// Create on the path of a request no check ran for — the request is written pending and its
// approver is asked — and the refusal the trouble earns is then read at the release. No token
// GitHub would not mint is handed over either way: the release is refused too. The check logs one
// skipped line for each request, and its reason= is the one thing an operator reads to tell a
// broken App, a slow GitHub and an outage apart
// (docs/site/src/content/docs/broker/operate.md, the "narrowing check was skipped" row): each of
// them leaves the request pending all the same, so the request's state cannot tell them apart.
func TestNarrowingCheckTroubleLetsTheRequestThroughAndTheReleaseRefuses(t *testing.T) {
	t.Parallel()
	// APP_KEY's profile names one repository; OTHER_APP_KEY's, one the stand-in refuses, which
	// the spent-checks row asks for to spend the enrollment's checks.
	profiles := map[string]string{
		"APP_KEY":       `{"accounts": ["ada"], "repositories": ["ada/` + standInRepository + `"], "permissions": {"contents": "read", "metadata": "read"}}`,
		"OTHER_APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/missing"], "permissions": {"contents": "read", "metadata": "read"}}`,
	}
	for _, tc := range []struct {
		name string
		// trouble arranges it, before the request under test is made.
		trouble func(t *testing.T, f *profileFixture)
		// reason is the reason= of the one skipped line the check logs, word for word as
		// profile_check.go writes it.
		reason string
		// releaseBound bounds the release as the broker bounds every call it serves
		// (requestDeadline, cmd/cipherd/main.go), on the machine's Clock, which a row that sets
		// it gives the machine; zero leaves it the test's own context.
		releaseBound time.Duration
		// want is the refusal the release answers, and nil an error this package refuses with
		// none of its own, which the route answers 500 INTERNAL.
		want error
		// status is what api/handlers_requests.go's grantValues answers that error with, named
		// here so a reader of this row knows what the caller reads.
		status string
	}{
		{
			name: "GitHub cannot be reached at all",
			trouble: func(_ *testing.T, f *profileFixture) {
				refusesEveryConnection(f.stand)
			},
			reason: "GitHub's answer decided nothing about the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			name: "GitHub answers 500",
			trouble: func(_ *testing.T, f *profileFixture) {
				f.stand.answersTokensWith(answerStatus(http.StatusInternalServerError, nil, `{"message":"Server Error"}`))
			},
			reason: "GitHub's answer decided nothing about the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			name: "the verdict mint answers after the check's own bound",
			trouble: func(t *testing.T, f *profileFixture) {
				// The check's mint bound and the release's bound run on a fake clock the stand-in
				// moves by an hour, the length of each, once it holds a token request: the check's
				// verdict mint first, the release's mint second. The check's budget is two hours,
				// so the move ends the mint's own bound and not the budget. The stand-in holds every
				// token request until the case ends, so the bound is what ends each call, however
				// slow the machine. The hold is let go at cleanup, before the stand-in's own close,
				// which the fixture registered earlier (cleanups run last first).
				fake := clocktest.New(time.Now())
				f.Clock, f.NarrowingCheckBudget, f.NarrowingCheckMint = fake, 2*time.Hour, time.Hour
				held := make(chan struct{})
				t.Cleanup(func() { close(held) })
				f.stand.answersTokensWith(func(w http.ResponseWriter, _ int) bool {
					fake.Advance(time.Hour)
					<-held
					w.WriteHeader(http.StatusInternalServerError)
					return true
				})
			},
			reason:       "the check's time ran out, or its caller went away, before GitHub answered",
			releaseBound: time.Hour,
			want:         requests.ErrMintFailed,
			status:       "502 MINT_FAILED",
		},
		{
			name: "GitHub answers the 422 of a rate limit",
			trouble: func(_ *testing.T, f *profileFixture) {
				// A 422 carrying GitHub's primary rate-limit header is no verdict on the
				// scope, though a 422 is what a refused scope reads as (secrets'
				// mintStatusError.rateLimited).
				f.stand.answersTokensWith(answerStatus(http.StatusUnprocessableEntity,
					map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"API rate limit exceeded"}`))
			},
			reason: "GitHub's answer decided nothing about the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			// A 4xx that is no rate limit is refused by the minter (secrets' mintStatusError),
			// and every refusal but the App with no installation on the account says nothing
			// about the scope: this one says the App's own JWT was not accepted, which a rotated
			// or wrong key and a clock far out both earn.
			name: "GitHub answers 401 to the App's installations call",
			trouble: func(_ *testing.T, f *profileFixture) {
				answersInstallationsWith(f.stand, http.StatusUnauthorized, `{"message":"A JSON web token could not be decoded"}`)
			},
			reason: "GitHub refused the App rather than the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			// The same for the token call: a 404 on access_tokens is GitHub refusing the call,
			// not the scope it carried, so the caller is not told to fix its profile.
			name: "GitHub answers 404 to the token request",
			trouble: func(_ *testing.T, f *profileFixture) {
				f.stand.answersTokensWith(answerStatus(http.StatusNotFound, nil, `{"message":"Not Found"}`))
			},
			reason: "GitHub refused the App rather than the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			// And for a 403 that carries no mark of a rate limit — no X-RateLimit-Remaining of 0
			// and no rate limit named in its body (secrets' rateLimited) — on the token call:
			// GitHub refused the App's call, not the scope it carried, so it too leaves the
			// request to its approver and is no refusal of the scope.
			name: "GitHub answers 403 to the token request",
			trouble: func(_ *testing.T, f *profileFixture) {
				f.stand.answersTokensWith(answerStatus(http.StatusForbidden, nil, `{"message":"Resource not accessible by integration"}`))
			},
			reason: "GitHub refused the App rather than the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			name: "the stored value cannot be read",
			trouble: func(t *testing.T, f *profileFixture) {
				f.Secrets = failingSecretRead{Reader: f.Secrets, source: storeSourceOf(t, f, "APP_KEY"), err: errors.New("the secrets store could not be read")}
			},
			reason: "the stored value could not be read",
			want:   nil,
			status: "500 INTERNAL",
		},
		{
			name: "the enrollment has spent its checks of the minute",
			trouble: func(t *testing.T, f *profileFixture) {
				// The whole burst of refused checks, each of which writes no row and so leaves
				// nothing behind but the one check it spent. The count is the bound itself, so
				// a deployment default raised later spends it here too rather than leaving this
				// row's request with checks to spare.
				f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: "missing"})
				for i := range requests.DefaultNarrowingChecks.Burst {
					if _, err := f.create(t, "OTHER_APP_KEY"); !errors.Is(err, secrets.ErrMintNarrowingRefused) {
						t.Fatalf("refused check %d = %v; want the scope refused, which writes no row and spends one check", i+1, err)
					}
				}
				// The request under test never reaches GitHub, so the answer in force from here
				// on is the release's alone: the ordinary refusal of every token request.
				f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefused})
			},
			reason: "this enrollment has made more checks than its bound allows",
			want:   secrets.ErrMintNarrowingRefused,
			status: "422 PROFILE_MINT_REFUSED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfileFixture(t, map[string]int64{standInOwner: 7}, profiles)
			capture := &logtest.Recorder{}
			f.Log = slog.New(capture)
			tc.trouble(t, f)

			request, err := f.create(t, "APP_KEY")
			if err != nil || request.State != "pending" || request.RecordID == nil {
				t.Fatalf("Create(APP_KEY) while %s = %+v, %v; want it pending, as it was before the check existed", tc.name, request, err)
			}
			if skipped := skippedChecks(capture); len(skipped) != 1 || skipped[0]["reason"] != tc.reason {
				t.Fatalf("the skipped-check lines are %v; want one line whose reason is %q, which tells the operator the check was skipped and why", skipped, tc.reason)
			}
			decision, err := f.ApplyDecision(t.Context(), *request.RecordID, true, checkOperator)
			if err != nil || decision.GrantID == "" {
				t.Fatalf("the approver's decision = %+v, %v; want the grant their approval makes", decision, err)
			}

			ctx := t.Context()
			if tc.releaseBound > 0 {
				bounded, cancel := f.Clock.WithTimeout(ctx, tc.releaseBound)
				defer cancel()
				ctx = bounded
			}
			release, err := f.Values(ctx, decision.GrantID, f.enrollmentID, requests.ReleaseCall{})
			if release.Values != nil {
				t.Fatalf("the release handed over %v; want no value: the profile's token was never served", release.Values)
			}
			switch {
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("the release answered %v; want %v, which the route answers %s", err, tc.want, tc.status)
			case tc.want == nil && (err == nil || requests.IsRefusal(err)):
				t.Fatalf("the release answered %v; want a failure this package refuses with none of its own, which the route answers %s", err, tc.status)
			}
		})
	}
}

// TestNarrowingCheckTroubleInTheCauseSearchStillRefusesTheRequest: trouble inside the search for
// the repository GitHub refused is not the same as trouble reaching a verdict. GitHub has already
// said it will not mint the profile's token, so the request is refused whatever the search finds,
// and only the reason the caller reads is left: a search that runs out of budget or meets an
// answer that is no verdict names the whole scope and says the cause was not found.
func TestNarrowingCheckTroubleInTheCauseSearchStillRefusesTheRequest(t *testing.T) {
	t.Parallel()
	profiles := map[string]string{
		"APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/missing", "ada/` + standInRepository + `"], "permissions": {"contents": "read", "metadata": "read"}}`,
	}
	for _, tc := range []struct {
		name string
		// refuseEveryToken puts the stand-in on its ordinary refusal instead of installing a
		// hook: the control row, whose search meets no trouble at all.
		refuseEveryToken bool
		// outrunsBudget has the stand-in hold every probe until the case ends, once it has moved
		// the check's clock, a fake, past its budget of an hour: the budget is what ends the
		// search, however slow the machine. A probe's own bound, two hours, is past the budget, so
		// the move ends the budget and not that bound.
		outrunsBudget bool
		// probe answers every token request after the verdict mint, which the hook below refuses
		// with GitHub's own 422.
		probe func(w http.ResponseWriter) bool
		// mentions is what the refusal the caller reads must say.
		mentions []string
	}{
		{
			name:          "the search runs out of the check's budget",
			outrunsBudget: true,
			mentions:      []string{"the narrowing cannot be served", "APP_KEY", "did not find which one", "accounts " + standInOwner, "missing", standInRepository},
		},
		{
			name: "the search meets a rate limit",
			probe: func(w http.ResponseWriter) bool {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				return true
			},
			mentions: []string{"the narrowing cannot be served", "APP_KEY", "did not find which one", "accounts " + standInOwner, "missing", standInRepository},
		},
		{
			name:             "a stand-in that refuses the verdict mint and every probe",
			refuseEveryToken: true,
			mentions:         []string{"the narrowing cannot be served", "APP_KEY", "missing", "does not reach"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfileFixture(t, map[string]int64{standInOwner: 7}, profiles)
			probe := tc.probe
			if tc.outrunsBudget {
				// The hold is let go at cleanup, before the stand-in's own close, which the
				// fixture registered earlier (cleanups run last first).
				fake := clocktest.New(time.Now())
				f.Clock, f.NarrowingCheckBudget, f.NarrowingCheckMint = fake, time.Hour, 2*time.Hour
				held := make(chan struct{})
				t.Cleanup(func() { close(held) })
				probe = func(w http.ResponseWriter) bool {
					fake.Advance(time.Hour)
					<-held
					w.WriteHeader(http.StatusUnprocessableEntity)
					return true
				}
			}
			if tc.refuseEveryToken {
				f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefused})
			} else {
				// GitHub's own 422 to the verdict mint, and the row's own answer to every probe
				// the search makes after it.
				f.stand.answersTokensWith(func(w http.ResponseWriter, nth int) bool {
					if nth == 1 {
						w.WriteHeader(http.StatusUnprocessableEntity)
						return true
					}
					return probe(w)
				})
			}

			request, err := f.create(t, "APP_KEY")
			if !errors.Is(err, secrets.ErrMintNarrowingRefused) || request.ID != "" {
				t.Fatalf("Create(APP_KEY) of a scope GitHub refused = %+v, %v; want the scope refused", request, err)
			}
			for _, word := range tc.mentions {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("the refusal says %q; want it to name %q", err, word)
				}
			}
			if rows, grants, records := heldRows(t, f.Machine); rows != 0 || grants != 0 || records != 0 {
				t.Fatalf("the refused request left %d request rows, %d grants and %d records; want none of any", rows, grants, records)
			}
		})
	}
}
