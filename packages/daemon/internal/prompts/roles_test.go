package prompts

import (
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile("roles/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// v-controller-list: no automatic controller message or prompt lists or copies the wait of an issue. Each wait and
// its deadline belong to the architect of the issue that owns it (dispatch://INFRA-3570/spec#b-w-controller).
func TestTheControllerPromptListsNoIssueWait(t *testing.T) {
	t.Parallel()
	parts := []string{"controller.md", "controller-headless.md", "controller-interactive.md"}
	for _, name := range parts {
		body := rolePart(t, name)
		if strings.TrimSpace(body) == "" {
			t.Fatalf("role prompt part %s is empty, so it cannot show that it names no issue wait", name)
		}
		for _, wait := range []string{"close_waits", "awaiting_children", "stalledMerges", "StalledMerges"} {
			if strings.Contains(body, wait) {
				t.Errorf("role prompt part %s names the issue wait %s, want none: the architect of the issue owns that wait", name, wait)
			}
		}
	}
	controller := rolePart(t, "controller.md")
	for _, sentence := range []string{
		"A merged issue that waits for verification is not a candidate for admission.",
		"Its architect owns that wait and its deadline.",
	} {
		if !strings.Contains(controller, sentence) {
			t.Errorf("controller.md does not hold %q, want the controller told that the architect owns the verification wait", sentence)
		}
	}
}

type githubAnswer struct {
	status     int
	retryAfter bool
	spent      bool
	rateText   bool
	permission bool
}

var budgetSigns = []struct {
	text  string
	shown func(githubAnswer) bool
}{
	{"429", func(a githubAnswer) bool { return a.status == http.StatusTooManyRequests }},
	{"403", func(a githubAnswer) bool { return a.status == http.StatusForbidden }},
	{"`Retry-After`", func(a githubAnswer) bool { return a.retryAfter }},
	{"`x-ratelimit-remaining: 0`", func(a githubAnswer) bool { return a.spent }},
	{"`rate limit`", func(a githubAnswer) bool { return a.rateText }},
	{"`RATE_LIMITED`", func(githubAnswer) bool { return false }},
}

func showsEverySign(rule string, a githubAnswer) bool {
	for _, sign := range budgetSigns {
		if strings.Contains(rule, sign.text) && !sign.shown(a) {
			return false
		}
	}
	return true
}

func renderedBudgetSection(t *testing.T) []string {
	t.Helper()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	parts, err := composer.Compose(claim.RoleImplementer, false)
	if err != nil || len(parts.RolePromptPaths) != 1 {
		t.Fatalf("compose the implementer's prompt = %v, %v; want one composed file", parts.RolePromptPaths, err)
	}
	body, err := os.ReadFile(parts.RolePromptPaths[0])
	if err != nil {
		t.Fatalf("read the implementer's composed prompt: %v", err)
	}
	_, section, found := strings.Cut(string(body), "\n- **GitHub App budget.**")
	if !found {
		t.Fatal("the implementer's composed prompt has no GitHub App budget section")
	}
	section, _, _ = strings.Cut(section, "\n- **")
	lines := strings.Split(section, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return lines
}

func budgetWaitRules(section []string) (starts, exceptions []string) {
	for _, line := range section {
		switch {
		case strings.Contains(line, "that starts a wait"), strings.Contains(line, "that started a wait"), strings.Contains(line, "starts another wait"):
		case strings.Contains(line, "starts no wait"):
			exceptions = append(exceptions, line)
		case strings.Contains(line, "starts a wait"):
			starts = append(starts, line)
		}
	}
	return starts, exceptions
}

func budgetWaitStarters(starts, exceptions []string, a githubAnswer) []string {
	for _, rule := range exceptions {
		if strings.Contains(rule, "documented permission refusal") && strings.Contains(rule, "regardless of its rate-limit headers") &&
			a.permission && !a.rateText && showsEverySign(rule, a) {
			return nil
		}
	}
	var fired []string
	for _, rule := range starts {
		if showsEverySign(rule, a) {
			fired = append(fired, rule)
		}
	}
	return fired
}

// TestOnlyAQuotaAnswerStartsAGitHubWaitAndItsResends reads the GitHub App budget section of a composed role prompt
// as a role reads it. An answer starts a wait when it shows every sign that one wait rule names (a status,
// `Retry-After`, `x-ratelimit-remaining: 0`, the rate-limit words), unless the permission refusal rule covers it.
// The section resends only a call that started a wait, so an HTTP 403 that shows none of those signs costs no
// request after its answer.
func TestOnlyAQuotaAnswerStartsAGitHubWaitAndItsResends(t *testing.T) {
	t.Parallel()
	section := renderedBudgetSection(t)
	starts, exceptions := budgetWaitRules(section)
	if len(starts) == 0 || len(exceptions) == 0 {
		t.Fatalf("the GitHub App budget section has %d wait rules and %d no-wait rules, want some of each: the test cannot read it", len(starts), len(exceptions))
	}
	resends := 0
	resendRule := regexp.MustCompile("make at most ([0-9]+) resends")
	for _, line := range section {
		if match := resendRule.FindStringSubmatch(line); match != nil {
			if !strings.Contains(line, "started a wait") {
				t.Errorf("the resend rule %q does not limit its resends to a call that started a wait", line)
			}
			resends, _ = strconv.Atoi(match[1])
		}
	}
	if resends != 2 {
		t.Errorf("the GitHub App budget section allows %d resends of a call that started a wait, want 2", resends)
	}
	for _, answer := range []struct {
		name string
		githubAnswer
		wantWait bool
	}{
		{"a plain 403 with no Retry-After, requests remaining and no rate-limit words", githubAnswer{status: http.StatusForbidden}, false},
		{"a permission refusal", githubAnswer{status: http.StatusForbidden, permission: true}, false},
		{"a permission refusal with Retry-After and no request remaining", githubAnswer{status: http.StatusForbidden, retryAfter: true, spent: true, permission: true}, false},
		{"a permission refusal that also reports a rate limit", githubAnswer{status: http.StatusForbidden, rateText: true, permission: true}, true},
		{"a 429", githubAnswer{status: http.StatusTooManyRequests}, true},
		{"a 403 with Retry-After", githubAnswer{status: http.StatusForbidden, retryAfter: true}, true},
		{"a 403 with no request remaining", githubAnswer{status: http.StatusForbidden, spent: true}, true},
		{"a 403 with a secondary rate limit message", githubAnswer{status: http.StatusForbidden, rateText: true}, true},
	} {
		fired := budgetWaitStarters(starts, exceptions, answer.githubAnswer)
		switch {
		case answer.wantWait && len(fired) == 0:
			t.Errorf("%s starts no wait, so the role neither waits nor resends it; want a wait and up to %d resends", answer.name, resends)
		case !answer.wantWait && len(fired) > 0:
			t.Errorf("%s starts a wait under %q, so the role resends it up to %d times; want no wait and no resend", answer.name, fired, resends)
		}
	}
	for _, rule := range []string{
		"The wait lasts at least 60 s from the answer.",
		"If the answer has a `Retry-After` header, the wait also lasts until that time.",
		"If the first resend starts another wait, wait at least twice as long as the first wait.",
	} {
		if !slices.Contains(section, rule) {
			t.Errorf("the GitHub App budget section does not hold the wait rule %q", rule)
		}
	}
}
