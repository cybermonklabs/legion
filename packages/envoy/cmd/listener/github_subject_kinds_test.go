package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Every GitHub subject a builder of this head writes has, in its kind token, a kind the contracts
// declare (contracts.GithubTopicKinds), or the merge-state kind under the merge-state lane's owner
// and repository (native.GithubMergeStatePrefix). So the split of a follow at its GitHub kind token
// (bus.SessionConsumerFilters) leaves out no subject a publisher writes. The builders are the
// webhook's envelopes and their CI copy, receipt and copy reference over every recorded delivery of
// the contracts' and the scripts' fixtures, the CI repair, the merge-state topic, the session's
// merge-state form and cistore's settled checks.
func TestEveryGithubSubjectHasADeclaredKind(t *testing.T) {
	t.Parallel()
	var subjects []string
	for _, delivery := range githubDeliveries(t) {
		for _, envelope := range contracts.GithubEnvelopes(delivery.input, "@legion") {
			subjects = append(subjects, envelope.Topic)
		}
		copied, ok := contracts.GithubCICopy(delivery.input, delivery.raw)
		if !ok {
			continue
		}
		subjects = append(subjects, copied.Topic)
		if receipt, err := contracts.GitHubCIReceiptFor(delivery.input, 1); err == nil {
			subjects = append(subjects, receipt.Topic, contracts.GitHubCICopyReference(copied, receipt).Topic, contracts.GitHubCIReceiptForDispatch(copied, receipt).Topic)
		}
	}
	mergeState, err := native.MergeStateSubject("acme", "widgets", "7", "ses_a")
	if err != nil {
		t.Fatalf("the merge-state form: %v", err)
	}
	subjects = append(subjects,
		contracts.GithubCIRepairSubject("acme", "widgets"),
		mergestate.Topic(mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}),
		mergeState,
		cistore.SettlementTopic("acme", "widgets", "7"),
	)
	lane := strings.Split(native.GithubMergeStatePrefix, ".")
	kind := len(strings.Split(strings.TrimSuffix(contracts.GithubTopicPrefix, "."), ".")) + 2
	weighed := 0
	for _, subject := range subjects {
		if !strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
			continue
		}
		weighed++
		tokens := strings.Split(subject, ".")
		switch {
		case len(tokens) <= kind:
			t.Errorf("%s has no kind token", subject)
		case tokens[kind] == lane[kind]:
			if !slices.Equal(tokens[:kind], lane[:kind]) {
				t.Errorf("%s is of the merge-state kind outside the lane %s", subject, native.GithubMergeStatePrefix)
			}
		case !slices.Contains(contracts.GithubTopicKinds, tokens[kind]):
			t.Errorf("%s is of the kind %q, which contracts.GithubTopicKinds does not declare", subject, tokens[kind])
		}
	}
	if weighed < len(subjects)/2 {
		t.Fatalf("only %d of the %d subjects built are GitHub subjects, so the builders were not weighed", weighed, len(subjects))
	}

	// The bound's fallback has no GitHub case because every list a consumer call sends passes
	// through sessionFilter, which turns a GitHub follow's wildcards at the owner, the repository
	// and the kind into topics that each name a declared kind.
	follows := []string{
		"notifications.github.>",
		"notifications.github.*.>",
		"notifications.github.*.*.>",
		"notifications.github.*.*.*",
		"notifications.github.*.*.*.>",
		"notifications.github.acme.widgets.>",
		"notifications.github.acme.widgets.*.ses_a.>",
	}
	expanded := 0
	for _, topic := range sessionConsumerFilter("ses_github_follows", follows) {
		if !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			continue
		}
		expanded++
		if tokens := strings.Split(topic, "."); len(tokens) <= kind || tokens[kind] == "*" || tokens[kind] == ">" {
			t.Errorf("the consumer filter of %q holds %s, which reaches the bus with no literal kind token", follows, topic)
		}
	}
	if expanded == 0 {
		t.Fatalf("the consumer filter of %q holds no GitHub topic", follows)
	}
}

// githubFixtureEvents maps the name prefix of each fixture under scripts/fixtures/github to the
// event GitHub delivers it as, a longer prefix before a shorter one it begins with.
var githubFixtureEvents = []struct{ prefix, event string }{
	{"check-run-", "check_run"},
	{"check-suite-", "check_suite"},
	{"e2e-workflow-run-", "workflow_run"},
	{"workflow-run-", "workflow_run"},
	{"issue-comment-", "issue_comment"},
	{"pull-request-review-comment-", "pull_request_review_comment"},
	{"pull-request-review-", "pull_request_review"},
	{"pull-request-", "pull_request"},
	{"push", "push"},
	{"repository-", "repository"},
	{"status-", "status"},
	{"sub-issues-", "sub_issues"},
}

type recordedGithubDelivery struct {
	input contracts.GithubEnvelopeInput
	raw   []byte
}

// githubDeliveries is every recorded webhook body of internal/contracts/testdata/github-events, whose
// names begin with their event, and of scripts/fixtures/github (githubFixtureEvents). A fixture whose
// event the test cannot name fails it, so a new fixture is weighed too.
func githubDeliveries(t *testing.T) []recordedGithubDelivery {
	t.Helper()
	var deliveries []recordedGithubDelivery
	read := func(dir string, eventOf func(name string) (string, bool)) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read the fixtures: %v", err)
		}
		before := len(deliveries)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".json" || strings.Contains(name, ".delivery-headers.") {
				continue
			}
			event, ok := eventOf(name)
			if !ok {
				t.Fatalf("the fixture %s names no event this test knows", filepath.Join(dir, name))
			}
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			body := map[string]any{}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode %s: %v", name, err)
			}
			deliveries = append(deliveries, recordedGithubDelivery{raw: raw, input: contracts.GithubEnvelopeInput{Event: event, Delivery: "delivery-" + name, EventID: "event-" + name, TraceID: "trace-" + name, Body: body}})
		}
		if len(deliveries) == before {
			t.Fatalf("no GitHub delivery under %s", dir)
		}
	}
	read(filepath.Join("..", "..", "internal", "contracts", "testdata", "github-events"), func(name string) (string, bool) {
		event, _, found := strings.Cut(name, ".")
		return event, found
	})
	read(filepath.Join("..", "..", "scripts", "fixtures", "github"), func(name string) (string, bool) {
		for _, fixture := range githubFixtureEvents {
			if strings.HasPrefix(name, fixture.prefix) {
				return fixture.event, true
			}
		}
		return "", false
	})
	return deliveries
}
