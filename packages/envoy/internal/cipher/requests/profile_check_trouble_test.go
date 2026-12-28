package requests_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testport"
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

// secretReadThen is the broker's secrets reader with then called once each read has its answer.
type secretReadThen struct {
	secretstore.Reader
	then func()
}

func (r secretReadThen) Read(ctx context.Context, source string, options secretstore.ReadOptions) (string, error) {
	defer r.then()
	return r.Reader.Read(ctx, source, options)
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

// TestNarrowingCheckTroubleLetsTheRequestThroughAndTheReleaseRefuses: trouble of any kind leaves
// Create on the path of a request no check ran for — the request is written pending and its
// approver is asked — and the refusal the trouble earns is then read at the release. No token
// GitHub would not mint is handed over either way: the release is refused too. The check logs one
// skipped line for each request, and its reason= is the one thing an operator reads to tell a
// broken App, a slow GitHub and an outage apart
// (docs/site/src/content/docs/broker/operate.md, the "narrowing check was skipped" row): each of
// them leaves the request pending all the same, so the request's state cannot tell them apart.
// If this test fails because it is brittle, delete it.
func TestNarrowingCheckTroubleLetsTheRequestThroughAndTheReleaseRefuses(t *testing.T) {
	t.Parallel()
	profiles := map[string]string{
		"APP_KEY":       `{"accounts": ["ada"], "repositories": ["ada/` + standInRepository + `"], "permissions": {"contents": "read", "metadata": "read"}}`,
		"OTHER_APP_KEY": `{"accounts": ["ada"], "repositories": ["ada/missing"], "permissions": {"contents": "read", "metadata": "read"}}`,
	}
	st := storetest.Open(t)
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
			trouble: func(t *testing.T, f *profileFixture) {
				refused := secrets.GitHubApp{Base: "http://" + testport.Refused(t)}
				f.Minters[policy.TypeGitHubApp] = requests.TypeMinter{Mint: refused.Mint, Metadata: refused.Metadata}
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
				fake := clocktest.New(time.Now())
				f.onClock(t, fake)
				f.Secrets = secretReadThen{Reader: f.Secrets, then: sync.OnceFunc(func() { fake.Advance(time.Second) })}
				held := make(chan struct{})
				t.Cleanup(func() { close(held) })
				f.stand.answersTokensWith(func(w http.ResponseWriter, nth int) bool {
					if nth == 1 {
						asked, armed := fake.Now(), fake.Armed()
						for limit, end := range map[string]time.Duration{"one mint": 5 * time.Second, "the whole check": 9 * time.Second} {
							if !slices.ContainsFunc(armed, asked.Add(end).Equal) {
								t.Errorf("at the check's first mint, %s, 1 s into the check, the clock holds the ends %s; want %s to end after %s", asked, armed, limit, end)
								w.WriteHeader(http.StatusInternalServerError)
								return true
							}
						}
					}
					fake.Advance(5 * time.Second)
					<-held
					w.WriteHeader(http.StatusInternalServerError)
					return true
				})
			},
			reason:       "the check's time ran out, or its caller went away, before GitHub answered",
			releaseBound: 5 * time.Second,
			want:         requests.ErrMintFailed,
			status:       "502 MINT_FAILED",
		},
		{
			name: "GitHub answers the 422 of a rate limit",
			trouble: func(_ *testing.T, f *profileFixture) {
				f.stand.answersTokensWith(answerStatus(http.StatusUnprocessableEntity,
					map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"API rate limit exceeded"}`))
			},
			reason: "GitHub's answer decided nothing about the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			name: "GitHub answers 401 to the App's installations call",
			trouble: func(_ *testing.T, f *profileFixture) {
				answersInstallationsWith(f.stand, http.StatusUnauthorized, `{"message":"A JSON web token could not be decoded"}`)
			},
			reason: "GitHub refused the App rather than the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
			name: "GitHub answers 404 to the token request",
			trouble: func(_ *testing.T, f *profileFixture) {
				f.stand.answersTokensWith(answerStatus(http.StatusNotFound, nil, `{"message":"Not Found"}`))
			},
			reason: "GitHub refused the App rather than the narrowing",
			want:   requests.ErrMintFailed,
			status: "502 MINT_FAILED",
		},
		{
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
				f.NarrowingChecks = &ratelimit.Limit{Every: time.Hour, Burst: requests.DefaultNarrowingChecks.Burst}
				f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: "missing"})
				for i := range requests.DefaultNarrowingChecks.Burst {
					if _, err := f.create(t, "OTHER_APP_KEY"); !errors.Is(err, secrets.ErrMintNarrowingRefused) {
						t.Fatalf("refused check %d = %v; want the scope refused, which writes no row and spends one check", i+1, err)
					}
				}
				f.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefused})
			},
			reason: "this enrollment has made more checks than its bound allows",
			want:   secrets.ErrMintNarrowingRefused,
			status: "422 PROFILE_MINT_REFUSED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProfileFixtureOn(t, st, map[string]int64{standInOwner: 7}, profiles)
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
// If this test fails because it is brittle, delete it.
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
