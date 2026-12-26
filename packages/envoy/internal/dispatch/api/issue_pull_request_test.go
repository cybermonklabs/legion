package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type pullRequestHead struct {
	repo     string
	number   int
	state    string
	issue    string
	url      string
	eventAt  *time.Time
	mergedAt *time.Time
}

func writePullRequestHeads(t *testing.T, database *store.Store, heads ...pullRequestHead) {
	t.Helper()
	for _, head := range heads {
		var attributed *string
		if head.issue != "" {
			attributed = &head.issue
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at, merged_at)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $7, $8)
		`, head.repo, head.number, fmt.Sprintf("%040d", head.number), head.state, attributed, head.url, head.eventAt, head.mergedAt); err != nil {
			t.Fatalf("store the head of %s#%d: %v", head.repo, head.number, err)
		}
	}
}

func readIssueAnswer(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[map[string]any](t, response)
}

func wantPullRequest(t *testing.T, handler http.Handler, key, repo string, number int, state, url string) {
	t.Helper()
	want := map[string]any{"repo": repo, "number": float64(number), "state": state, "url": url}
	got, held := readIssueAnswer(t, handler, key)["pull_request"]
	if !held {
		t.Fatalf("the read of %s carries no pull_request, want %v", key, want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the read of %s names the pull request %v, want %v", key, got, want)
	}
}

func wantNoPullRequest(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	if got, held := readIssueAnswer(t, handler, key)["pull_request"]; held {
		t.Fatalf("the read of %s carries pull_request %v, want no field", key, got)
	}
}

func TestIssuePullRequestsV2PagesCreditedPullRequests(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	issue := createOutcomeIssue(t, handler, "PULL", "Work with multiple credited pull requests")
	other := createOutcomeIssue(t, handler, "PULL", "Work with other credited pull requests")
	writePullRequestHeads(t, database,
		pullRequestHead{repo: "acme/one", number: 42, state: "open", issue: other},
		pullRequestHead{repo: "acme/widgets", number: 13, state: "closed", issue: issue},
		pullRequestHead{repo: "acme/widgets", number: 7, state: "open", issue: issue},
		pullRequestHead{repo: "acme/widgets", number: 12, state: "open"},
	)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/widgets/pull/12', 'url')
	`, issue); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		offset int
		want   []int
	}{
		{0, []int{7}},
		{1, []int{13}},
		{2, []int{}},
	} {
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", issue, tc.offset)
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read offset %d: %d %s", tc.offset, response.Code, response.Body.String())
		}
		page := decodeBody[struct {
			Items []struct {
				Repo   string `json:"repo"`
				Number int    `json:"number"`
			} `json:"items"`
			Total, Limit, Offset int
		}](t, response)
		if page.Items == nil || page.Total != 2 || page.Limit != 1 || page.Offset != tc.offset || len(page.Items) != len(tc.want) {
			t.Fatalf("offset %d: want total 2, limit 1 and pulls %v, got %+v", tc.offset, tc.want, page)
		}
		for i, item := range page.Items {
			if item.Repo != "acme/widgets" || item.Number != tc.want[i] {
				t.Errorf("offset %d: got %v, want acme/widgets#%d", tc.offset, item, tc.want[i])
			}
		}
	}
}

func TestIssuePullRequestsV2RevisionChangesWithSameCount(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	issue := createOutcomeIssue(t, handler, "PULL", "Work with a changing list of credited pull requests")
	writePullRequestHeads(t, database,
		pullRequestHead{repo: "acme/widgets", number: 7, state: "open", issue: issue},
		pullRequestHead{repo: "acme/widgets", number: 13, state: "closed", issue: issue},
		pullRequestHead{repo: "acme/widgets", number: 42, state: "open"},
	)
	read := func(offset, wantNumber int) string {
		t.Helper()
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", issue, offset)
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read offset %d: %d %s", offset, response.Code, response.Body.String())
		}
		page := decodeBody[struct {
			Items    []issuePullRequestV2 `json:"items"`
			Total    int                  `json:"total"`
			Revision string               `json:"revision"`
		}](t, response)
		if page.Total != 2 || len(page.Items) != 1 || page.Items[0].Number != wantNumber {
			t.Fatalf("offset %d: got %+v, want total 2 and pull #%d", offset, page, wantNumber)
		}
		return page.Revision
	}
	before := read(0, 7)
	if again := read(1, 13); before == "" || again != before {
		t.Errorf("unchanged list must have one nonempty revision across pages: %q, %q", before, again)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update pull_request_heads
		set issue_key = case when number = 42 then $1::text end
		where repo = 'acme/widgets' and number in (7, 42)
	`, issue); err != nil {
		t.Fatal(err)
	}
	if after := read(1, 42); after == "" || after == before {
		t.Errorf("credit changed without changing the total, but the revision stayed %q (now %q)", before, after)
	}
}

// An issue's read names its pull request (R22 of dispatch://INFRA-6229): of the rows
// pull_request_heads attributes to the issue, the open one with the highest number first, else
// the one that merged last (missing merge times last), else the closed one with the highest number.
// It reads the row's repository, number, state and address, which is the stored url, or the one
// built from the repository and the number where the row stores none. An issue with none carries
// no field, and the answer's other fields are what they were before the read named one.
func TestIssueDetailsPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	base := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time {
		moment := base.Add(time.Duration(hours) * time.Hour)
		return &moment
	}
	address := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}

	t.Run("an issue with no pull request has no pull_request field", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with no pull request yet")
		wantNoPullRequest(t, handler, key)
	})

	t.Run("an attributed open pull request reads its repository, number, state and address", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with one open pull request")
		writePullRequestHeads(t, database, pullRequestHead{
			repo: "acme/widgets", number: 41, state: "open", issue: key,
			url: "https://github.com/Acme/Widgets/pull/41", eventAt: at(0),
		})
		wantPullRequest(t, handler, key, "acme/widgets", 41, "open", "https://github.com/Acme/Widgets/pull/41")
	})

	t.Run("an open pull request comes before a newer merged one", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work reopened after a merge")
		const repo = "acme/open-first"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 12, state: "open", issue: key, url: address(repo, 12), eventAt: at(0)},
			pullRequestHead{repo: repo, number: 13, state: "merged", issue: key, url: address(repo, 13), eventAt: at(1), mergedAt: at(1)},
		)
		wantPullRequest(t, handler, key, repo, 12, "open", address(repo, 12))
	})

	t.Run("of two merged pull requests the one merged last is read, though the other's event_at is newer", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work merged twice")
		const repo = "acme/merged-twice"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 20, state: "merged", issue: key, url: address(repo, 20), eventAt: at(1), mergedAt: at(1)},
			pullRequestHead{repo: repo, number: 21, state: "merged", issue: key, url: address(repo, 21), eventAt: at(2), mergedAt: at(0)},
		)
		wantPullRequest(t, handler, key, repo, 20, "merged", address(repo, 20))
	})

	t.Run("of two open pull requests the higher number is read, though the other's event_at is newer", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with two open pull requests")
		const repo = "acme/open-twice"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 22, state: "open", issue: key, url: address(repo, 22), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 23, state: "open", issue: key, url: address(repo, 23), eventAt: at(0)},
		)
		wantPullRequest(t, handler, key, repo, 23, "open", address(repo, 23))
	})

	t.Run("a closed pull request is read only where no open or merged one is", func(t *testing.T) {
		const repo = "acme/closed-last"
		besideMerged := createOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside a merged one")
		besideOpen := createOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside an open one")
		closedOnly := createOutcomeIssue(t, handler, "PULL", "Two closed pull requests and nothing else")
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 31, state: "closed", issue: besideMerged, url: address(repo, 31), eventAt: at(2)},
			pullRequestHead{repo: repo, number: 30, state: "merged", issue: besideMerged, url: address(repo, 30), eventAt: at(0), mergedAt: at(0)},
			pullRequestHead{repo: repo, number: 33, state: "closed", issue: besideOpen, url: address(repo, 33), eventAt: at(2)},
			pullRequestHead{repo: repo, number: 32, state: "open", issue: besideOpen, url: address(repo, 32), eventAt: at(0)},
			pullRequestHead{repo: repo, number: 34, state: "closed", issue: closedOnly, url: address(repo, 34), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 35, state: "closed", issue: closedOnly, url: address(repo, 35), eventAt: at(0)},
		)
		wantPullRequest(t, handler, besideMerged, repo, 30, "merged", address(repo, 30))
		wantPullRequest(t, handler, besideOpen, repo, 32, "open", address(repo, 32))
		wantPullRequest(t, handler, closedOnly, repo, 35, "closed", address(repo, 35))
	})

	t.Run("a merged pull request with no merged_at comes after one with a merge time", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "A merged pull request without a merge time beside one with a time")
		const repo = "acme/undated"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 40, state: "merged", issue: key, url: address(repo, 40), eventAt: at(0), mergedAt: at(0)},
			pullRequestHead{repo: repo, number: 41, state: "merged", issue: key, url: address(repo, 41), eventAt: at(1)},
		)
		wantPullRequest(t, handler, key, repo, 40, "merged", address(repo, 40))
	})

	t.Run("of two merged pull requests with one merge time the higher number is read", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Two pull requests merged at the same time")
		const repo = "acme/merge-time-tie"
		mergedAt := at(0)
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 50, state: "merged", issue: key, url: address(repo, 50), eventAt: at(2), mergedAt: mergedAt},
			pullRequestHead{repo: repo, number: 51, state: "merged", issue: key, url: address(repo, 51), eventAt: at(1), mergedAt: mergedAt},
		)
		wantPullRequest(t, handler, key, repo, 51, "merged", address(repo, 51))
	})

	t.Run("of two merged pull requests with one number and one merge time the repository first by name is read, as the results read takes it", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Two repositories merged one number at the same time")
		mergedAt := at(0)
		writePullRequestHeads(t, database,
			pullRequestHead{repo: "acme/tie-z", number: 60, state: "merged", issue: key, url: address("acme/tie-z", 60), eventAt: at(1), mergedAt: mergedAt},
			pullRequestHead{repo: "acme/tie-a", number: 60, state: "merged", issue: key, url: address("acme/tie-a", 60), eventAt: at(1), mergedAt: mergedAt},
		)
		wantPullRequest(t, handler, key, "acme/tie-a", 60, "merged", address("acme/tie-a", 60))
		newest, found, err := delivery.NewestPullRequestHead(context.Background(), database.Pool, key, delivery.HeadAnswers{})
		if err != nil || !found || newest.Repo != "acme/tie-a" || newest.Number != 60 {
			t.Fatalf("the results read's newest head of %s = %+v, %t, %v; want acme/tie-a#60, the one the issue read names", key, newest, found, err)
		}
	})

	t.Run("at a past time the read leaves pull_request out and names it in Dispatch-As-Of-Absent, though a pull request is attributed now", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		createReferenceAPIProject(t, handler, "PULL")
		key := createOutcomeIssue(t, handler, "PULL", "Work with an open pull request at a cut")
		const repo, number = "acme/at-cut", 52
		url := address(repo, number)
		writePullRequestHeads(t, database, pullRequestHead{
			repo: repo, number: number, state: "open", issue: key, url: url, eventAt: at(0),
		})
		settleServed(t, served)
		cut := databaseCut(t, database)

		response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+key, cut), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the issue read at the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		if got, held := decodeBody[map[string]any](t, response)["pull_request"]; held {
			t.Errorf("the issue read at the cut carries pull_request %v, want no field", got)
		}
		if absent := response.Header().Get(contracts.DispatchAsOfAbsentHeader); !slices.Contains(absentPointers(absent), "/pull_request") {
			t.Errorf("%s = %q, want it to name /pull_request", contracts.DispatchAsOfAbsentHeader, absent)
		}
		wantPullRequest(t, handler, key, repo, number, "open", url)
	})

	t.Run("a pull request with no stored address reads https://github.com/<repo>/pull/<number>", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "A pull request whose event named no address")
		writePullRequestHeads(t, database, pullRequestHead{
			repo: "acme/no-address", number: 77, state: "open", issue: key, eventAt: at(0),
		})
		wantPullRequest(t, handler, key, "acme/no-address", 77, "open", "https://github.com/acme/no-address/pull/77")
	})

	t.Run("a pull request attributed to another issue is not read", func(t *testing.T) {
		const repo = "acme/two-issues"
		merged := createOutcomeIssue(t, handler, "PULL", "The issue whose pull request merged")
		open := createOutcomeIssue(t, handler, "PULL", "Another issue whose pull request is open")
		none := createOutcomeIssue(t, handler, "PULL", "An issue in the same repository with no pull request")
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 80, state: "merged", issue: merged, url: address(repo, 80), eventAt: at(0), mergedAt: at(0)},
			pullRequestHead{repo: repo, number: 81, state: "open", issue: open, url: address(repo, 81), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 82, state: "open", url: address(repo, 82), eventAt: at(2)},
		)
		wantPullRequest(t, handler, merged, repo, 80, "merged", address(repo, 80))
		wantPullRequest(t, handler, open, repo, 81, "open", address(repo, 81))
		wantNoPullRequest(t, handler, none)
	})

	t.Run("the answer's other fields are unchanged", func(t *testing.T) {
		fixture := buildFullIssueRead(t, handler)
		before := readIssueAnswer(t, handler, fixture.key)
		const repo = "acme/batch"
		writePullRequestHeads(t, database, pullRequestHead{
			repo: repo, number: 90, state: "open", issue: fixture.key, url: address(repo, 90), eventAt: at(0),
		})
		after := readIssueAnswer(t, handler, fixture.key)
		want := append(slices.Sorted(maps.Keys(before)), "pull_request")
		slices.Sort(want)
		if keys := slices.Sorted(maps.Keys(after)); !slices.Equal(keys, want) {
			t.Fatalf("the read of %s with a pull request answers the keys\n%q\nwant those of the read without one and pull_request\n%q",
				fixture.key, keys, want)
		}
		delete(after, "pull_request")
		for key, value := range before {
			if !reflect.DeepEqual(after[key], value) {
				t.Errorf("the read of %s answers %s = %v once it names a pull request, and %v before", fixture.key, key, after[key], value)
			}
		}
	})
}

func TestTheIssueReadsPullRequestIsTheSameOnBothVersions(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "PRV2")
	contract := newTourContract(t)
	v2Route := apiRoute{Method: http.MethodGet, Pattern: "/api/v2/issues/{key}"}
	base := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time { return new(base.Add(time.Duration(hours) * time.Hour)) }
	address := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}

	openKey := createOutcomeIssue(t, handler, "PRV2", "Open pull request")
	mergedKey := createOutcomeIssue(t, handler, "PRV2", "Merged pull request")
	noneKey := createOutcomeIssue(t, handler, "PRV2", "No pull request")

	writePullRequestHeads(t, database,
		pullRequestHead{repo: "acme/v2", number: 201, state: "open", issue: openKey, url: address("acme/v2", 201), eventAt: at(1)},
		pullRequestHead{repo: "acme/v2", number: 202, state: "merged", issue: mergedKey, url: address("acme/v2", 202), eventAt: at(2), mergedAt: at(3)},
	)

	queries := []string{
		"",
		"?include=blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count",
	}
	for _, tc := range []struct {
		name string
		key  string
		want bool
	}{
		{"open pull request", openKey, true},
		{"merged pull request", mergedKey, true},
		{"no pull request", noneKey, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v1PR, v1Held := readIssueAnswer(t, handler, tc.key)["pull_request"]
			if v1Held != tc.want {
				t.Fatalf("GET /api/v1/issues/%s pull_request held = %t (%v), want %t", tc.key, v1Held, v1PR, tc.want)
			}
			for _, query := range queries {
				target := "/api/v2/issues/" + tc.key + query
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
				}
				contract.hold(t, v2Route, response)
				v2PR, v2Held := decodeBody[map[string]any](t, response)["pull_request"]
				if v2Held != tc.want || !reflect.DeepEqual(v2PR, v1PR) {
					t.Errorf("GET %s: pull_request = %v (held %t), want %v (held %t)", target, v2PR, v2Held, v1PR, tc.want)
				}
			}
		})
	}

	target := "/api/v2/issues/" + openKey
	narrow := dispatchRequest(t, handler, http.MethodGet, target+"?exclude=artifacts", nil, "alice")
	if narrow.Code != http.StatusOK {
		t.Fatalf("GET %s?exclude=artifacts: %d %s", target, narrow.Code, narrow.Body)
	}
	if pull, held := decodeBody[map[string]any](t, narrow)["pull_request"]; held {
		t.Errorf("the row-only read carries pull_request %v", pull)
	}

	settleServed(t, served)
	assertIssueMetadataCutRefused(t, handler, withAsOf(t, target, databaseCut(t, database)))
}

func assertIssueMetadataCutRefused(t *testing.T, handler http.Handler, target string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	refusal := decodeBody[queryKeyUnknownBody](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" || refusal.Key != asOfParameter {
		t.Errorf("GET %s: %d %s, want 400 QUERY_KEY_UNKNOWN naming %s", target, response.Code, response.Body, asOfParameter)
	}
}

func TestIssueBlockerEvidenceIncludesPullRequestsAndGenerationStarts(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project, repo, linkedRepo = "PULL", "acme/widgets", "acme/tools"
	createReferenceAPIProject(t, handler, project)
	key := createOutcomeIssue(t, handler, project, "A code dependency")
	first := createOutcomeIssue(t, handler, project, "First dependent")
	second := createOutcomeIssue(t, handler, project, "Second dependent")
	other := createOutcomeIssue(t, handler, project, "Not a dependent")
	path := "/api/v2/issues/" + key + "?exclude=artifacts"
	plain := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if plain.Code != http.StatusOK {
		t.Fatalf("plain issue read: %d %s", plain.Code, plain.Body)
	}
	if value, present := decodeBody[map[string]any](t, plain)["blocker_evidence"]; present {
		t.Fatalf("plain issue read includes blocker_evidence: %v", value)
	}
	createdAt := blockerEvidenceTime(t, database, `select created_at from issues where key = $1`, key)
	wantEmpty := map[string]any{
		"created_at": createdAt, "reopened_at": []any{}, "generations": []any{}, "plans": []any{},
		"merges": []any{}, "pull_requests": []any{}, "dependents": []any{},
		"generation_observed": false, "generation_cleared_at": nil,
	}
	if got := readBlockerEvidence(t, handler, key); !reflect.DeepEqual(got, wantEmpty) {
		t.Errorf("empty blocker_evidence = %v, want %v", got, wantEmpty)
	}
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+project+"-999?include=blocker_evidence", nil, "alice")
	if missing.Code != http.StatusNotFound {
		t.Errorf("read blocker evidence for missing issue: %d %s, want 404", missing.Code, missing.Body)
	}

	patch := func(fields map[string]any) model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch blocker with %v: %d %s", fields, response.Code, response.Body)
		}
		return decodeBody[model.Issue](t, response)
	}
	reopen := func() string {
		t.Helper()
		opened := patch(map[string]any{"status": "todo"})
		return blockerEvidenceTime(t, database, `select created_at from events where issue_key = $1 and seq = $2`, key, opened.LastSeq)
	}
	const linkedURL = "https://github.com/acme/tools/pull/45"
	patch(map[string]any{"repo": repo})
	linkPullRequests(t, handler, key, linkedURL)
	closed := patch(map[string]any{"status": "done"})
	stillDone := patch(map[string]any{"external_links": []map[string]string{{"url": linkedURL, "kind": "github_pr"}}})
	if stillDone.Status != "done" || stillDone.LastSeq <= closed.LastSeq {
		t.Fatalf("the edit of a done issue did not append a done state: status=%s seq=%d after %d",
			stillDone.Status, stillDone.LastSeq, closed.LastSeq)
	}
	firstReopen := reopen()
	patch(map[string]any{"title": "A renamed code dependency"})
	closeIssue(t, handler, key)
	secondReopen := reopen()
	linkPullRequests(t, handler, key, linkedURL, "https://github.com/acme/widgets/pull/41",
		"https://github.com/acme/widgets/pull/46", "https://github.com/ACME/Widgets/pull/46",
		"https://github.com/acme/tools/pull/47", "https://github.com/acme/tools/issues/48")
	linkPullRequests(t, handler, other, "https://github.com/acme/widgets/pull/49")

	actor := daemonSessionOf(project)
	firstPlan, secondPlan, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString()
	writePlan := func(id string, generation, version int, tasks ...map[string]any) string {
		t.Helper()
		putPlanRecordOK(t, handler, key, id, map[string]any{
			"actor": actor, "generation": generation, "source": "owner",
			"artifact_id": artifact, "version": version, "tasks": tasks,
		})
		return blockerEvidenceTime(t, database, `
			select at from workflow_tuples where from_kind = 'plan' and from_id = $1 and kind = 'tasks'
			order by seq desc limit 1`, id)
	}
	firstMade := writePlan(firstPlan, 1, 1, map[string]any{"id": "old", "steps": defaultStepLine})
	revisionMade := writePlan(firstPlan, 1, 2, map[string]any{"id": "old", "steps": defaultStepLine, "needs": []string{}})
	secondMade := writePlan(secondPlan, 2, 1,
		map[string]any{"id": "build", "steps": defaultStepLine, "needs": []string{}},
		map[string]any{"id": "ship", "steps": defaultStepLine, "needs": []string{"build"}},
	)

	mergeRun := func(task string, generation int) map[string]any {
		return map[string]any{"actor": actor, "task": task, "step": 0, "kind": "merge", "role": "merger", "generation": generation}
	}
	firstStart, secondStart := stepStart, stepStart.Add(time.Minute)
	putStepOK(t, handler, key, uuid.NewString(), withFields(mergeRun("old", 1), map[string]any{
		"started_at": firstStart, "repo": repo, "pull_request": 11,
	}))
	putStepOK(t, handler, key, uuid.NewString(), withFields(mergeRun("old", 1), map[string]any{"started_at": firstStart}))
	putStepOK(t, handler, key, uuid.NewString(), withFields(mergeRun("ship", 2), map[string]any{
		"started_at": secondStart, "repo": repo, "pull_request": 12,
	}))
	putStepOK(t, handler, key, uuid.NewString(), withFields(mergeRun("ship", 3), map[string]any{
		"ended_at": secondStart, "result": "failed", "repo": repo, "pull_request": 14,
	}))
	putStepOK(t, handler, key, uuid.NewString(), withFields(implementerStart(actor), map[string]any{
		"started_at": firstStart.Add(-time.Minute), "repo": repo, "pull_request": 13,
	}))
	putStepOK(t, handler, key, uuid.NewString(), withFields(implementerStart(actor), map[string]any{
		"generation": 2, "started_at": secondStart.Add(-time.Second),
	}))

	var winningRepo, losingRepo string
	if err := database.Pool.QueryRow(t.Context(), `select least($1::text, $2::text), greatest($1::text, $2::text)`,
		"Acme/widgets", "acme/Widgets").Scan(&winningRepo, &losingRepo); err != nil {
		t.Fatalf("order repository spellings in the fixture database: %v", err)
	}
	writePullRequestHeads(t, database,
		pullRequestHead{repo: winningRepo, number: 41, state: "open", issue: key, eventAt: &firstStart},
		pullRequestHead{repo: losingRepo, number: 41, state: "open", issue: key, eventAt: &firstStart},
		pullRequestHead{repo: repo, number: 42, state: "merged", issue: key, eventAt: &secondStart, mergedAt: &secondStart},
		pullRequestHead{repo: repo, number: 43, state: "merged", issue: other},
		pullRequestHead{repo: repo, number: 44, state: "closed", issue: key},
		pullRequestHead{repo: linkedRepo, number: 45, state: "open"},
		pullRequestHead{repo: winningRepo, number: 49, state: "open", issue: other},
		pullRequestHead{repo: losingRepo, number: 49, state: "open", issue: key},
	)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_links (issue_key, kind, target_key, created_at) values
			($2, 'blocked_by', $3, $6), ($1, 'blocked_by', $3, $5), ($3, 'blocked_by', $4, $6)
	`, first, second, key, other, secondStart, firstStart); err != nil {
		t.Fatalf("seed the dependency links: %v", err)
	}
	got := readBlockerEvidence(t, handler, key)
	want := map[string]any{
		"created_at": createdAt, "reopened_at": []any{firstReopen, secondReopen},
		"generation_observed": false, "generation_cleared_at": nil,
		"generations": []any{
			map[string]any{"generation": float64(1), "started_at": firstStart.Add(-time.Minute).Format(time.RFC3339Nano)},
			map[string]any{"generation": float64(2), "started_at": secondStart.Add(-time.Second).Format(time.RFC3339Nano)},
		},
		"plans": []any{
			map[string]any{"generation": float64(1), "made_at": firstMade, "tasks": []any{
				map[string]any{"id": "old", "needs": nil},
			}},
			map[string]any{"generation": float64(1), "made_at": revisionMade, "tasks": []any{
				map[string]any{"id": "old", "needs": []any{}},
			}},
			map[string]any{"generation": float64(2), "made_at": secondMade, "tasks": []any{
				map[string]any{"id": "build", "needs": []any{}},
				map[string]any{"id": "ship", "needs": []any{"build"}},
			}},
		},
		"merges": []any{
			map[string]any{"generation": float64(1), "task": "old", "repo": repo, "number": float64(11), "started_at": firstStart.Format(time.RFC3339Nano)},
			map[string]any{"generation": float64(2), "task": "ship", "repo": repo, "number": float64(12), "started_at": secondStart.Format(time.RFC3339Nano)},
		},
		"pull_requests": []any{
			map[string]any{"repo": linkedRepo, "number": float64(45)},
			map[string]any{"repo": linkedRepo, "number": float64(47)},
			map[string]any{"repo": winningRepo, "number": float64(41)},
			map[string]any{"repo": repo, "number": float64(42)},
			map[string]any{"repo": repo, "number": float64(44)},
			map[string]any{"repo": repo, "number": float64(46)},
		},
		"dependents": []any{
			map[string]any{"key": first, "linked_at": secondStart.Format(time.RFC3339Nano)},
			map[string]any{"key": second, "linked_at": firstStart.Format(time.RFC3339Nano)},
		},
	}
	for member, value := range want {
		if !reflect.DeepEqual(got[member], value) {
			t.Errorf("blocker_evidence.%s = %v, want %v", member, got[member], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected blocker_evidence members: %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestIssueBlockerEvidenceReadsObservedGenerationBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "PULL"
	createReferenceAPIProject(t, handler, project)
	createReferenceAPIProject(t, handler, "OTHER")
	key := createOutcomeIssue(t, handler, project, "The blocker starts another change")
	other := createOutcomeIssue(t, handler, project, "Another issue starts another change")
	first := stepStart.Add(-time.Minute)
	second := stepStart.Add(time.Minute)
	seedLegionObservation(t, database, project, key, "generation", "null", second.Add(time.Second))
	seedLegionObservation(t, database, project, other, "generation", "3", second)
	seedLegionObservation(t, database, "OTHER", key, "generation", "3", second)
	never := readBlockerEvidence(t, handler, key)
	if never["generation_observed"] != false {
		t.Errorf("generation_observed from null or another issue or project = %v, want false", never["generation_observed"])
	}
	if cleared, present := never["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at without a prior observation = %v (present: %t), want null", cleared, present)
	}
	seedLegionObservation(t, database, project, key, "generation", "1", stepStart.Add(time.Second))
	seedLegionObservation(t, database, project, key, "generation", "2", second)
	seedLegionObservation(t, database, project, key, "generation", "2", second.Add(2*time.Second))
	putStepOK(t, handler, key, uuid.NewString(), withFields(implementerStart(daemonSessionOf(project)), map[string]any{
		"started_at": first,
	}))
	want := []any{
		map[string]any{"generation": float64(1), "started_at": first.Format(time.RFC3339Nano)},
		map[string]any{"generation": float64(2), "started_at": second.Format(time.RFC3339Nano)},
	}
	check := func() {
		t.Helper()
		got := readBlockerEvidence(t, handler, key)
		if got["generation_observed"] != true {
			t.Errorf("generation_observed = %v, want true", got["generation_observed"])
		}
		if !reflect.DeepEqual(got["generations"], want) {
			t.Fatalf("generation starts = %v, want %v", got["generations"], want)
		}
	}
	check()
	putStepOK(t, handler, key, uuid.NewString(), withFields(implementerStart(daemonSessionOf(project)), map[string]any{
		"generation": 2, "started_at": second.Add(time.Minute),
	}))
	check()
}

func TestIssueBlockerEvidenceKeepsHistoryWhenTheDaemonStopsReportingGeneration(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "PULL"
	createReferenceAPIProject(t, handler, project)
	key := createOutcomeIssue(t, handler, project, "Foreign blocker with a merged generation")
	if cleared, present := readBlockerEvidence(t, handler, key)["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at before the first observation = %v (present: %t), want null", cleared, present)
	}
	daemon := newFakeLegionDaemon(t, handler, project)
	daemon.read(t, database, legionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying","generation":1}`, key)))
	before := readBlockerEvidence(t, handler, key)
	starts, ok := before["generations"].([]any)
	if before["generation_observed"] != true || !ok || len(starts) != 1 {
		t.Fatalf("evidence before rollback does not record generation one: %v", before)
	}
	if cleared, present := before["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at while observed = %v (present: %t), want null", cleared, present)
	}

	daemon.read(t, database, legionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying"}`, key)))
	after := readBlockerEvidence(t, handler, key)
	if after["generation_observed"] != false {
		t.Errorf("generation_observed after a whole read without generation = %v, want false", after["generation_observed"])
	}
	wantCleared := blockerEvidenceTime(t, database, `
		select observed_at from legion_current
		where project = $1 and issue_key = $2 and field = 'generation' and value = 'null'::jsonb`, project, key)
	if got := after["generation_cleared_at"]; got != wantCleared {
		t.Errorf("generation_cleared_at after a whole read without generation = %v, want %s", got, wantCleared)
	}
	if !reflect.DeepEqual(after["generations"], starts) {
		t.Errorf("generation starts after rollback = %v, want %v", after["generations"], starts)
	}

	daemon.read(t, database, legionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying","generation":1}`, key)))
	restored := readBlockerEvidence(t, handler, key)
	if cleared, present := restored["generation_cleared_at"]; restored["generation_observed"] != true || !present || cleared != nil {
		t.Errorf("evidence after the observation is restored = %v, want observed and no clear time", restored)
	}
}

func TestIssueBlockerEvidenceReadsReopenBeyondEventPageLimit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	key := createOutcomeIssue(t, handler, "PULL", "A dependency with a long event log")
	const reopenAt = 4102
	const cutoff = 8205
	if _, err := database.Pool.Exec(t.Context(), `
		with added as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select i.key, i.last_seq + n,
				case when n in ($2 - 2, $3 + 1) then 'issue.closed'
				     when n in ($2, $3 + 2) then 'issue.updated'
				     else 'comment.created' end,
				'{"kind":"user","id":"alice"}',
				case when n in ($2 - 2, $3 + 1) then '{"status":"done"}'::jsonb
				     else '{"status":"todo"}'::jsonb end,
				false, i.created_at + n * interval '1 microsecond'
			from issues i cross join generate_series(1, $3 + 2) n where i.key = $1
		)
		update issues set last_seq = last_seq + $3 where key = $1
	`, key, reopenAt, cutoff); err != nil {
		t.Fatalf("seed the long event log: %v", err)
	}
	want := []any{blockerEvidenceTime(t, database, `
		select created_at + $2::int * interval '1 microsecond' from issues where key = $1`, key, reopenAt)}
	if got := readBlockerEvidence(t, handler, key)["reopened_at"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened_at with %d events added = %v, want %v", cutoff, got, want)
	}
}

func readBlockerEvidence(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?exclude=artifacts&include=blocker_evidence", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read blocker_evidence: %d %s", response.Code, response.Body)
	}
	evidence, ok := decodeBody[map[string]any](t, response)["blocker_evidence"].(map[string]any)
	if !ok {
		t.Fatalf("read did not include a blocker_evidence object: %s", response.Body)
	}
	return evidence
}

func blockerEvidenceTime(t *testing.T, database *store.Store, query string, args ...any) string {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&at); err != nil {
		t.Fatalf("read fixture timestamp: %v", err)
	}
	return at.UTC().Format(time.RFC3339Nano)
}
