package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

const budgetImplementSource = "EXAMPLE_BUDGET_APP"

func budgetProfileFile(source string) string {
	return strings.ReplaceAll(readProfile(githubname.ValueToken, readOnly, `[{"method": "GET", "pathPrefix": "/repos/"}]`), profileSource, source)
}

func newBudgetProfile(t *testing.T, source string, limit int, clock *clocktest.Fake) *profileRig {
	t.Helper()
	world := readWorld()
	world.stored = []memory.Secret{profiledSource(source, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))}
	pr := newProfileRig(t, budgetProfileFile(source), world, Options{GitHubAPIHost: boundHost, GitHubGrantBudget: limit, GitHubGrantBudgetSources: []string{budgetImplementSource}, GitHubGrantBudgetHint: "Read the example history.", Clock: clock})
	pr.proxy.grants = pr.grants.machine.Load()
	return pr
}

func budgetClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 1, 1, 10, 59, 59, 0, time.UTC))
}

func budgetGrant(t *testing.T, pr *profileRig) (*http.Client, string) {
	t.Helper()
	_, released := pr.grant(t, profileName, profileTarget)
	return pr.client(released.ProxyPassword), placeholderOf(t, released, profileName, requests.SlotValue)
}

func budgetGet(t *testing.T, r *rig, client *http.Client, placeholder string, n int, headers ...string) (*http.Response, string) {
	t.Helper()
	headers = append([]string{"Authorization", "Bearer " + placeholder}, headers...)
	return r.get(client, fmt.Sprintf("https://%s%s?budget_case=%d", boundHost, profileRepository, n), headers...)
}

func budgetWant(t *testing.T, r *rig, client *http.Client, placeholder string, n, want int, headers ...string) string {
	t.Helper()
	before := len(r.requests())
	answer, body := budgetGet(t, r, client, placeholder, n, headers...)
	if answer.StatusCode != want {
		t.Fatalf("GET %d: status %d, body %q; want %d", n, answer.StatusCode, body, want)
	}
	forwarded := 1
	if want == http.StatusTooManyRequests {
		forwarded = 0
	}
	if got := len(r.requests()) - before; got != forwarded {
		t.Fatalf("GET %d: upstream saw %d requests; want %d", n, got, forwarded)
	}
	return body
}

type failingBudgetStore struct{ *requests.Machine }

func (f failingBudgetStore) ReserveGitHubBudget(context.Context, string, time.Time, int) (bool, error) {
	return false, errors.New("internal-database-canary")
}

func TestGitHubGrantBudgetStoreFailureDoesNotLeak(t *testing.T) {
	pr := newBudgetProfile(t, budgetImplementSource, 3, budgetClock())
	client, placeholder := budgetGrant(t, pr)
	pr.proxy.grants = failingBudgetStore{pr.grants.machine.Load()}
	answer, body := budgetGet(t, pr.rig, client, placeholder, 0)
	if answer.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "internal-database-canary") || len(pr.requests()) != 0 {
		t.Fatalf("database failure = %d %q, upstream calls %d; want 503 without database details or a call", answer.StatusCode, body, len(pr.requests()))
	}
}

func TestGitHubGrantBudgetRefusesFourthCall(t *testing.T) {
	pr := newBudgetProfile(t, budgetImplementSource, 3, budgetClock())
	client, placeholder := budgetGrant(t, pr)
	for i := range 3 {
		budgetWant(t, pr.rig, client, placeholder, i, http.StatusOK)
	}
	fields := pr.logs.callsAtLeast(t, 3)[0].fields
	if fields["installation"] != int64(42) || fields["budget_count"] != int64(1) {
		t.Fatalf("call attribution = %v; want installation 42 and budget_count 1", fields)
	}
	body := budgetWant(t, pr.rig, client, placeholder, 3, http.StatusTooManyRequests)
	refused := pr.logs.callsAtLeast(t, 4)[3].fields
	if refused["installation"] != int64(42) || refused["budget_count"] != int64(0) {
		t.Fatalf("refusal attribution = %v; want installation 42 and budget_count 0", refused)
	}
	for _, part := range []string{"GITHUB_GRANT_BUDGET", "11:00", "Read the example history."} {
		if !strings.Contains(body, part) {
			t.Errorf("budget refusal %q does not name %q", body, part)
		}
	}
}

func TestGitHubGrantBudgetRefunds304(t *testing.T) {
	pr := newBudgetProfile(t, budgetImplementSource, 3, budgetClock())
	client, placeholder := budgetGrant(t, pr)
	budgetWant(t, pr.rig, client, placeholder, 0, http.StatusOK)
	pr.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
	budgetWant(t, pr.rig, client, placeholder, 1, http.StatusNotModified, "If-None-Match", `"caller-validator"`)
	pr.answerWith(pr.stand.Answer)
	budgetWant(t, pr.rig, client, placeholder, 2, http.StatusOK)
	budgetWant(t, pr.rig, client, placeholder, 3, http.StatusOK)
	budgetWant(t, pr.rig, client, placeholder, 4, http.StatusTooManyRequests)
}

func TestGitHubGrantBudgetSharedByServers(t *testing.T) {
	clock := budgetClock()
	pr := newBudgetProfile(t, budgetImplementSource, 3, clock)
	second := newServedRig(t, nil, testRules(), Options{
		Grants: pr.machine(t, budgetProfileFile(budgetImplementSource)), GitHubAPIHost: boundHost, GitHubGrantBudget: 3, GitHubGrantBudgetSources: []string{budgetImplementSource}, GitHubGrantBudgetHint: "Read the example history.", Clock: clock,
	})
	second.answerWith(pr.stand.Answer)
	_, released := pr.grant(t, profileName, profileTarget)
	placeholder := placeholderOf(t, released, profileName, requests.SlotValue)
	firstClient := pr.client(released.ProxyPassword)
	secondClient := second.client(released.ProxyPassword)
	budgetWant(t, pr.rig, firstClient, placeholder, 0, http.StatusOK)
	budgetWant(t, second, secondClient, placeholder, 1, http.StatusOK)
	budgetWant(t, pr.rig, firstClient, placeholder, 2, http.StatusOK)
	budgetWant(t, second, secondClient, placeholder, 3, http.StatusTooManyRequests)
}

func TestGitHubGrantBudgetRenewsAtUTCHour(t *testing.T) {
	clock := budgetClock()
	pr := newBudgetProfile(t, budgetImplementSource, 3, clock)
	client, placeholder := budgetGrant(t, pr)
	for i := range 3 {
		budgetWant(t, pr.rig, client, placeholder, i, http.StatusOK)
	}
	budgetWant(t, pr.rig, client, placeholder, 3, http.StatusTooManyRequests)
	clock.Advance(time.Second)
	for i := 4; i < 7; i++ {
		budgetWant(t, pr.rig, client, placeholder, i, http.StatusOK)
	}
	budgetWant(t, pr.rig, client, placeholder, 7, http.StatusTooManyRequests)
}

func TestGitHubGrantBudgetExcludesOtherApp(t *testing.T) {
	pr := newBudgetProfile(t, "EXAMPLE_OTHER_APP", 3, budgetClock())
	client, placeholder := budgetGrant(t, pr)
	for i := range 5 {
		budgetWant(t, pr.rig, client, placeholder, i, http.StatusOK)
	}
}

func TestGitHubGrantBudgetZeroDisablesLimit(t *testing.T) {
	pr := newBudgetProfile(t, budgetImplementSource, 0, budgetClock())
	client, placeholder := budgetGrant(t, pr)
	for i := range 5 {
		budgetWant(t, pr.rig, client, placeholder, i, http.StatusOK)
	}
}

func TestGitHubGrantBudgetIsPerGrant(t *testing.T) {
	pr := newBudgetProfile(t, budgetImplementSource, 3, budgetClock())
	firstGrant, firstRelease := pr.grant(t, profileName, profileTarget)
	first := pr.client(firstRelease.ProxyPassword)
	firstPlaceholder := placeholderOf(t, firstRelease, profileName, requests.SlotValue)
	pr.enrollmentID, pr.key = ciphertest.InsertSession(t, pr.st.Pool, profileOperator)
	secondGrant, secondRelease := pr.grant(t, profileName, profileTarget)
	if firstGrant == secondGrant {
		t.Fatal("the two sessions received the same grant")
	}
	second := pr.client(secondRelease.ProxyPassword)
	secondPlaceholder := placeholderOf(t, secondRelease, profileName, requests.SlotValue)
	for i := range 3 {
		budgetWant(t, pr.rig, first, firstPlaceholder, i, http.StatusOK)
	}
	budgetWant(t, pr.rig, first, firstPlaceholder, 3, http.StatusTooManyRequests)
	budgetWant(t, pr.rig, second, secondPlaceholder, 4, http.StatusOK)
}
