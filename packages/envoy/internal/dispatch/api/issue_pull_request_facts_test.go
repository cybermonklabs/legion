package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pullFactsRepo = "acme/widgets"

var (
	pullFactsRepository = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	pullFactsHead       = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

type pullFactsRow struct {
	number             int
	state, base, ref   string
	head, merge        string
	mergedAt           *time.Time
	attributionPartial bool
}

func seedPullFacts(t *testing.T, database *store.Store, issue string, rows ...pullFactsRow) {
	t.Helper()
	for _, row := range rows {
		seedExec(t, database, fmt.Sprintf("the pull request %s#%d of %s", pullFactsRepo, row.number, issue), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url,
				merge_commit_sha, merged_at, attribution_complete, event_at, checked_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, now(), now())`,
			pullFactsRepo, row.number, row.head, row.ref, row.base, row.state, issue,
			fmt.Sprintf("https://github.com/%s/pull/%d", pullFactsRepo, row.number), row.merge, row.mergedAt,
			!row.attributionPartial)
	}
}

func readPullFacts(t *testing.T, handler http.Handler, issue, include string) (int, map[string]any) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+issue+"?exclude=artifacts&include="+include, nil, "alice")
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("read %s with include=%s: status %d, body %s: %v", issue, include, response.Code, response.Body.String(), err)
	}
	return response.Code, body
}

func checkOutsideReaderRules(t *testing.T, key string, body map[string]any) string {
	t.Helper()
	if body["key"] != key {
		t.Fatalf("the read names key %v, want %s", body["key"], key)
	}
	selected, held := body["pull_request"]
	if !held {
		t.Fatalf("the read carries no pull_request member: %v", body)
	}
	heads, isList := body["pull_request_heads"].([]any)
	if !isList {
		t.Fatalf("pull_request_heads = %#v, want a list", body["pull_request_heads"])
	}
	byIdentity := map[string]string{}
	for _, row := range heads {
		identity := checkPullIdentity(t, row)
		fields := row.(map[string]any)
		sha, isSHA := fields["head_sha"].(string)
		branch, isBranch := fields["head_ref"].(string)
		if !isSHA || !pullFactsHead.MatchString(sha) || !isBranch || branch == "" {
			t.Fatalf("the head row %v names no 40- or 64-digit lower-case head_sha and non-empty head_ref", row)
		}
		byIdentity[identity] = sha
	}
	if selected == nil {
		return ""
	}
	identity := checkPullIdentity(t, selected)
	if _, isURL := selected.(map[string]any)["url"].(string); !isURL {
		t.Fatalf("the selected pull request %v carries no url string", selected)
	}
	return byIdentity[identity]
}

func checkPullIdentity(t *testing.T, row any) string {
	t.Helper()
	fields, isObject := row.(map[string]any)
	if !isObject {
		t.Fatalf("the pull request %#v is no object", row)
	}
	repo, isRepo := fields["repo"].(string)
	number, isNumber := fields["number"].(float64)
	state, _ := fields["state"].(string)
	if !isRepo || !pullFactsRepository.MatchString(repo) || !isNumber || number != float64(int(number)) || number < 1 ||
		!slices.Contains([]string{"open", "closed", "merged"}, state) {
		t.Fatalf("the pull request %v breaks the reader's rules for repo, number and state", row)
	}
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), int(number))
}

func pullNumbers(body map[string]any) []int {
	numbers := []int{}
	rows, _ := body["pull_request_heads"].([]any)
	for _, row := range rows {
		numbers = append(numbers, int(row.(map[string]any)["number"].(float64)))
	}
	return numbers
}

func TestTheIssueReadServesItsPullRequestFactsForAnOutsideReader(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "PRF", "An issue with pull requests")

	status, body := readPullFacts(t, handler, issue, "pull_request,pull_request_heads")
	if status != http.StatusOK {
		t.Fatalf("an issue with no pull request answers %d %v, want 200", status, body)
	}
	if head := checkOutsideReaderRules(t, issue, body); head != "" || body["pull_request"] != nil || len(pullNumbers(body)) != 0 {
		t.Fatalf("an issue with no pull request reads pull_request %v and heads %v, want null and []",
			body["pull_request"], body["pull_request_heads"])
	}

	seedExec(t, database, "the default branch of "+pullFactsRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, pullFactsRepo)
	delivered := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	later := delivered.Add(time.Hour)
	seedPullFacts(t, database, issue,
		pullFactsRow{number: 7, state: "merged", base: "main", ref: "legion/PRF-1", head: strings.Repeat("a", 40),
			merge: strings.Repeat("b", 40), mergedAt: &delivered},
		pullFactsRow{number: 9, state: "merged", base: "legion/PRF-1", ref: "legion/PRF-1.b", head: strings.Repeat("c", 64),
			merge: strings.Repeat("d", 40), mergedAt: &later},
		pullFactsRow{number: 11, state: "closed", base: "main", ref: "legion/PRF-1.c", head: strings.Repeat("e", 40)},
		pullFactsRow{number: 12, state: "open", base: "main", ref: "legion/PRF-1.d", head: strings.Repeat("f", 40),
			attributionPartial: true},
		pullFactsRow{number: 13, state: "closed", base: "main", ref: "", head: strings.Repeat("1", 40)},
	)

	status, body = readPullFacts(t, handler, issue, "pull_request,pull_request_heads")
	if status != http.StatusOK {
		t.Fatalf("an issue with pull requests answers %d %v, want 200", status, body)
	}
	head := checkOutsideReaderRules(t, issue, body)
	selected, _ := body["pull_request"].(map[string]any)
	if selected["number"] != float64(7) || selected["state"] != "merged" ||
		selected["url"] != "https://github.com/acme/widgets/pull/7" || head != strings.Repeat("a", 40) {
		t.Fatalf("the selected pull request is %v joined to head %q, want the merge #7 made into main, at %s",
			selected, head, strings.Repeat("a", 40))
	}
	if got := pullNumbers(body); !slices.Equal(got, []int{7, 9, 11}) {
		t.Fatalf("pull_request_heads names %v, want 7, 9 and 11: no head of a partial attribution or of no branch", got)
	}

	seedPullFacts(t, database, issue, pullFactsRow{number: 15, state: "open", base: "main", ref: "legion/PRF-1.e",
		head: strings.Repeat("2", 40)})
	_, body = readPullFacts(t, handler, issue, "pull_request,pull_request_heads")
	head = checkOutsideReaderRules(t, issue, body)
	if selected, _ := body["pull_request"].(map[string]any); selected["number"] != float64(15) || head != strings.Repeat("2", 40) {
		t.Fatalf("with an open pull request the selected one is %v joined to %q, want the open #15", body["pull_request"], head)
	}

	_, alone := readPullFacts(t, handler, issue, "pull_request")
	if _, heads := alone["pull_request_heads"]; heads || alone["pull_request"] == nil {
		t.Fatalf("include=pull_request alone answers pull_request %v and pull_request_heads held %t, want the first alone",
			alone["pull_request"], heads)
	}
	_, alone = readPullFacts(t, handler, issue, "pull_request_heads")
	if _, held := alone["pull_request"]; held || !slices.Equal(pullNumbers(alone), []int{7, 9, 11, 15}) {
		t.Fatalf("include=pull_request_heads alone answers pull_request held %t and heads %v, want the heads alone",
			held, alone["pull_request_heads"])
	}
	_, plain := readPullFacts(t, handler, issue, "blocks")
	for _, member := range []string{"pull_request", "pull_request_heads"} {
		if value, held := plain[member]; held {
			t.Fatalf("a read that names neither include carries %s %v", member, value)
		}
	}

	status, refused := readPullFacts(t, handler, issue, "pull_request,pull_requests")
	if status != http.StatusBadRequest || refused["code"] != "INVALID_QUERY" {
		t.Fatalf("an unknown include answers %d %v, want 400 INVALID_QUERY", status, refused)
	}

	// The selection filters neither an empty head branch nor a head commit that is no 40- or
	// 64-digit lower-case SHA, and the heads filter both, so `pull_request` can name a pull request
	// `pull_request_heads` does not. The reader's own rules permit it, since its selected pull
	// request carries no head, and an issue whose only pull request is such a row proves the answer
	// holds rather than refuses.
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "PRF", "title": "An issue whose only pull request has no readable head"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue whose only pull request has no readable head: status=%d body=%s", created.Code, created.Body.String())
	}
	unheaded := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	seedPullFacts(t, database, unheaded, pullFactsRow{number: 21, state: "open", base: "main", ref: "",
		head: strings.Repeat("A", 40)})
	status, body = readPullFacts(t, handler, unheaded, "pull_request,pull_request_heads")
	if status != http.StatusOK {
		t.Fatalf("an issue whose only pull request has no readable head answers %d %v, want 200", status, body)
	}
	selected, _ = body["pull_request"].(map[string]any)
	if head := checkOutsideReaderRules(t, unheaded, body); head != "" || selected["number"] != float64(21) ||
		len(pullNumbers(body)) != 0 {
		t.Fatalf("the selected pull request is %v joined to head %q and the heads are %v, want #21 with no head and []",
			body["pull_request"], head, body["pull_request_heads"])
	}
}
