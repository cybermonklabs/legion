package ghtool

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func messageTurnArgs(t *testing.T, argv ...string) string {
	t.Helper()
	raw, err := json.Marshal(argv)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAMessageTurnRunsOnlyReadsOfTheClaimsRepository: a message turn's gh call passes only as a
// read that names the claim's repository alone and holds no shell syntax; each refusal names why.
func TestAMessageTurnRunsOnlyReadsOfTheClaimsRepository(t *testing.T) {
	claim, err := ghrepo.Parse("claim", "acme/claim")
	if err != nil {
		t.Fatal(err)
	}
	reads := [][]string{
		{"pr", "view", "1", "-R", "acme/claim"},
		{"pr", "view", "https://github.com/acme/claim/pull/1"},
		{"-R", "acme/claim", "pr", "list", "--state", "open"},
		{"issue", "list", "--repo", "https://github.com/acme/claim"},
		{"issue", "view", "1", "-R", "ACME/Claim", "--comments"},
		{"run", "view", "5", "-R", "acme/claim", "--log"},
		{"repo", "view", "acme/claim", "--json", "name"},
		{"api", "repos/acme/claim/pulls/1"},
		{"api", "https://api.github.com/repos/acme/claim/issues?state=open&per_page=5"},
		{"api", "repos/acme/claim/contents/fact.txt", "--jq", ".content | @base64d"},
		{"api", "repos/acme/claim/pulls", "-q", ".[] | .number; .title"},
		{"api", "repos/acme/claim/pulls", "-q.[]|.number"},
		{"pr", "list", "-R", "acme/claim", "--template", "{{range .}}{{.number}}|{{end}}"},
		{"pr", "list", "-R", "acme/claim", "--search", "is:open review:required"},
		{"search", "issues", "--repo", "acme/claim", "is:open label:bug"},
		{"search", "prs", "-R", "acme/claim", "--review", "required"},
	}
	for _, argv := range reads {
		if why := MessageTurnRefusal(messageTurnArgs(t, argv...), claim); why != "" {
			t.Errorf("the read %q was refused: %s", argv, why)
		}
		if why := MessageTurnRefusal(messageTurnArgs(t, argv...), ghrepo.Repository{}); why != "" {
			t.Errorf("the read %q was refused before the claim was known: %s", argv, why)
		}
	}
	refusals := []struct {
		argv []string
		why  string
	}{
		{[]string{"api", "repos/acme/claim/issues/1/comments", "-f", "body=hello"}, "writes"},
		{[]string{"api", "-X", "DELETE", "repos/acme/claim/issues/comments/1"}, "writes"},
		{[]string{"pr", "comment", "1", "-R", "acme/claim", "--body", "hello"}, "writes"},
		{[]string{"issue", "comment", "1", "-R", "acme/claim", "--body", "hello"}, "writes"},
		{[]string{"pr", "review", "1", "-R", "acme/claim", "--approve"}, "writes"},
		{[]string{"pr", "merge", "1", "-R", "acme/claim", "--squash"}, "writes"},
		{[]string{"run", "rerun", "5", "-R", "acme/claim"}, "writes"},
		{[]string{"workflow", "run", "ci.yaml", "-R", "acme/claim"}, "writes"},
		{[]string{"pr", "checkout", "1", "-R", "acme/claim"}, "refused"},
		{[]string{"auth", "token"}, "refused"},
		{[]string{"api", "graphql", "-f", "query={viewer{login}}"}, "no repos/<owner>/<repo>"},
		{[]string{"api", "user"}, "no repos/<owner>/<repo>"},
		{[]string{"api", "search/issues?q=repo:acme/other"}, "no repos/<owner>/<repo>"},
		{[]string{"api", "repos/acme/claim/pulls", "--hostname", "example.com"}, "--hostname"},
		{[]string{"api", "repos/acme/claim/pulls", "--input", "body.json"}, "--input"},
		{[]string{"pr", "list"}, "names no repository"},
		{[]string{"search", "issues", "is:open"}, "names no repository"},
		{[]string{"search", "issues", "--repo", "acme/claim", "repo:acme/other is:open"}, "in the search's text"},
		{[]string{"search", "code", "--owner", "acme", "secret"}, "--owner"},
		{[]string{"pr", "list", "-R", "acme/claim", "--search", "repo:acme/other is:open"}, "in the search's text"},
		{[]string{"issue", "list", "-R", "acme/claim", "-S", "org:acme bug"}, "in the search's text"},
		{[]string{"pr", "view", "https://github.com/acme/other/pull/1", "-R", "acme/claim"}, "more than one repository"},
		{[]string{"api", "repos/acme/claim/issues?q=$(id)"}, "shell syntax"},
		{[]string{"api", "repos/acme/claim/issues?q=${HOME}"}, "shell syntax"},
		{[]string{"pr", "view", "1`id`", "-R", "acme/claim"}, "shell syntax"},
		{[]string{"pr", "view", "1\nid", "-R", "acme/claim"}, "shell syntax"},
		{[]string{"pr", "view", "1;id", "-R", "acme/claim"}, `shell operator ";"`},
		{[]string{"pr", "view", "1", "-R", "acme/claim", "&&", "id"}, `shell operator "&&"`},
		{[]string{"pr", "list", "-R", "acme/claim|id"}, `shell operator "|"`},
	}
	for _, c := range refusals {
		why := MessageTurnRefusal(messageTurnArgs(t, c.argv...), claim)
		if why == "" || !strings.Contains(why, c.why) {
			t.Errorf("%q: refusal %q; want one that says %q", c.argv, why, c.why)
		}
	}
	for _, argv := range [][]string{
		{"api", "repos/acme/other/pulls/1"},
		{"pr", "view", "1", "-R", "acme/other"},
		{"pr", "view", "https://github.com/acme/other/pull/1"},
		{"search", "issues", "--repo", "acme/other", "bug"},
	} {
		if why := MessageTurnRefusal(messageTurnArgs(t, argv...), claim); !strings.Contains(why, "your claim's repository is acme/claim") {
			t.Errorf("%q names another repository than the claim's and was refused with %q", argv, why)
		}
		if why := MessageTurnRefusal(messageTurnArgs(t, argv...), ghrepo.Repository{}); why != "" {
			t.Errorf("%q names one repository and was refused before the claim was known: %s", argv, why)
		}
	}
	if why := MessageTurnRefusal(`"pr view 1"`, claim); !strings.Contains(why, "JSON array of strings") {
		t.Errorf("arguments that are no JSON array were refused with %q", why)
	}
}
