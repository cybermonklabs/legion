package githubrest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const lookupBranch = "legion/LEGION-208"

// On a same-owner fork, REST's owner-qualified head filter can miss the fork's own PR.
// The parent's connection can still include a PR from that same branch into the parent.
func TestOpenPullRequestOnFindsThePullRequestOfASameOwnerFork(t *testing.T) {
	t.Parallel()
	const parent, fork = "acme/widgets", "acme/widgets-fork"
	server := githubtest.Server(t, githubtest.Spec{Token: "implement-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/"+fork+"/pulls" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		repository, after, ok := readBranchLookup(t, w, r)
		if !ok {
			return
		}
		if after != "" {
			t.Errorf("unexpected next page after %q", after)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch repository {
		case fork:
			_, _ = io.WriteString(w, branchLookupPage("", branchLookupNode(42, fork, fork, lookupBranch)))
		case parent:
			_, _ = io.WriteString(w, branchLookupPage("", branchLookupNode(43, parent, fork, lookupBranch)))
		default:
			t.Errorf("query named %q, want %s or %s", repository, fork, parent)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	github := Client{Token: "implement-token", API: GraphQLEndpoint(server)}
	pull, found, err := github.OpenPullRequestOn(context.Background(), ghrepo.MustParse(fork), lookupBranch)
	if err != nil || !found || pull.Number != 42 {
		t.Fatalf("lookup of %s returned #%d, found %t, error %v; want #42", fork, pull.Number, found, err)
	}
	if pull.State != "open" || pull.Mergeable != nil || pull.HTMLURL != "https://github.com/"+fork+"/pull/42" ||
		pull.Body != "Implementation notes" || pull.Base.Ref != "main" || pull.Head.Ref != lookupBranch || pull.Head.SHA != "head-42" ||
		!pull.HeadInBase() || pull.Base.Repo.FullName != fork || pull.Head.Repo.FullName != fork ||
		!pull.UpdatedAt.Equal(time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("lookup returned %+v, want the fork's open pull request with its branch, base, SHA, body, URL and update time", pull)
	}
	if pull, found, err := github.OpenPullRequestOn(context.Background(), ghrepo.MustParse(parent), lookupBranch); err != nil || found {
		t.Fatalf("lookup of %s returned #%d, found %t, error %v; want no match, since the head is in the fork", parent, pull.Number, found, err)
	}
}

func TestOpenPullRequestOnTakesOnlyAHeadInItsOwnBaseRepository(t *testing.T) {
	t.Parallel()
	const repo, renamed = "acme/widgets", "acme/widgets-v2"
	own := branchLookupNode(42, repo, repo, lookupBranch)
	fork := branchLookupNode(43, repo, "acme/widgets-fork", lookupBranch)
	deletedFork := branchLookupNode(43, repo, "", lookupBranch)
	oldNameFork := branchLookupNode(43, repo, "acme/widgets-legacy", lookupBranch)
	for _, tc := range []struct {
		name  string
		pages []string
		want  int
	}{
		{"the repository's own", []string{branchLookupPage("", own)}, 42},
		{"the repository's own in other capitals", []string{branchLookupPage("", branchLookupNode(42, repo, "ACME/Widgets", lookupBranch))}, 42},
		{"a fork alone", []string{branchLookupPage("", fork)}, 0},
		{"a fork ahead of the repository's own", []string{branchLookupPage("", fork, own)}, 42},
		{"a deleted fork alone", []string{branchLookupPage("", deletedFork)}, 0},
		{"a deleted fork ahead of the repository's own", []string{branchLookupPage("", deletedFork, own)}, 42},
		{"no base repository", []string{branchLookupPage("", branchLookupNode(42, "", repo, lookupBranch))}, 0},
		{"the branch in different case", []string{branchLookupPage("", branchLookupNode(42, repo, repo, strings.ToLower(lookupBranch)))}, 0},
		{"the old name was reused by a fork", []string{branchLookupPage("", oldNameFork)}, 0},
		{"a fork at the old name ahead of the repository's own", []string{branchLookupPage("", oldNameFork, own)}, 42},
		{"GitHub resolves the old name to the renamed repository", []string{branchLookupPage("", branchLookupNode(42, renamed, renamed, lookupBranch))}, 42},
		{"the first match needs no next page", []string{branchLookupPage("next", own, branchLookupNode(41, repo, repo, lookupBranch))}, 42},
		{"the first match is on the next page", []string{branchLookupPage("next", fork), branchLookupPage("", own)}, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			server := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				repository, after, ok := readBranchLookup(t, w, r)
				if !ok {
					return
				}
				page := int(reads.Add(1)) - 1
				wantAfter := ""
				if page > 0 {
					wantAfter = "next"
				}
				if repository != repo || after != wantAfter || page >= len(tc.pages) {
					t.Errorf("unexpected query for %s after %q on page %d", repository, after, page+1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, tc.pages[page])
			}})
			github := Client{Token: "token", API: GraphQLEndpoint(server)}
			pull, found, err := github.OpenPullRequestOn(context.Background(), ghrepo.MustParse(repo), lookupBranch)
			if err != nil || found != (tc.want != 0) || pull.Number != tc.want {
				t.Fatalf("lookup returned #%d, found %t, error %v; want #%d (0 means no match)", pull.Number, found, err, tc.want)
			}
			if got := int(reads.Load()); got != len(tc.pages) {
				t.Fatalf("lookup read %d pages, want %d", got, len(tc.pages))
			}
		})
	}
}

func TestOpenPullRequestOnDoesNotTreatAnUnreadableQueryAsAnEmptyPage(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name, body string
	}{
		{"repository not found", `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository"}]}`},
		{"no connection", `{"data":{"repository":{}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if _, _, ok := readBranchLookup(t, w, r); ok {
					_, _ = io.WriteString(w, tc.body)
				}
			}})
			github := Client{Token: "token", API: GraphQLEndpoint(server)}
			if pull, found, err := github.OpenPullRequestOn(context.Background(), ghrepo.MustParse(repo), lookupBranch); err == nil || found {
				t.Fatalf("unreadable lookup returned #%d, found %t, error %v; want an error", pull.Number, found, err)
			}
		})
	}
}

func readBranchLookup(t *testing.T, w http.ResponseWriter, r *http.Request) (repository, after string, ok bool) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		githubtest.Unexpected(t, w, r)
		return "", "", false
	}
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Owner, Name, Head, After string
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode the branch query: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return "", "", false
	}
	query := strings.Join(strings.Fields(request.Query), "")
	for _, want := range []string{"repository(owner:$owner,name:$name)", "pullRequests(headRefName:$head,states:[OPEN],",
		"orderBy:{field:CREATED_AT,direction:DESC}", "after:$after"} {
		if !strings.Contains(query, want) {
			t.Errorf("branch query omits %s: %s", want, request.Query)
			w.WriteHeader(http.StatusBadRequest)
			return "", "", false
		}
	}
	if request.Variables.Head != lookupBranch {
		t.Errorf("query filtered by head ref %q, want %q", request.Variables.Head, lookupBranch)
		w.WriteHeader(http.StatusBadRequest)
		return "", "", false
	}
	return request.Variables.Owner + "/" + request.Variables.Name, request.Variables.After, true
}

func branchLookupNode(number int, base, head, ref string) string {
	repo := func(name string) string {
		if name == "" {
			return "null"
		}
		return fmt.Sprintf(`{"nameWithOwner":%q}`, name)
	}
	return fmt.Sprintf(`{"number":%d,"state":"OPEN","url":"https://github.com/%s/pull/%d","body":"Implementation notes",`+
		`"baseRefName":"main","baseRepository":%s,"headRefName":%q,"headRefOid":"head-%d","headRepository":%s,"updatedAt":"2026-10-28T00:00:00Z"}`,
		number, base, number, repo(base), ref, number, repo(head))
}

func branchLookupPage(next string, nodes ...string) string {
	return fmt.Sprintf(`{"data":{"repository":{"pullRequests":{"nodes":[%s],"pageInfo":{"hasNextPage":%t,"endCursor":%q}}}}}`,
		strings.Join(nodes, ","), next != "", next)
}
