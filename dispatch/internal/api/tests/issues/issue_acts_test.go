//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestAnIssueActAnswersWhatItWrote(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "ACTS")
	created := apitest.CreateIssue(t, handler, map[string]string{"project": "ACTS", "title": "An issue to act on"}, "alice")
	if created.Key != "ACTS-1" || created.CreatedBy.ID != "alice" || created.PrimaryArtifactID == "" {
		t.Fatalf("created %+v, want ACTS-1 by alice with a primary document", created)
	}
	changed := apitest.ChangeIssue(t, handler, created.Key, map[string]any{"title": "A renamed issue"}, "bob")
	if changed.Key != created.Key || changed.Title != "A renamed issue" {
		t.Fatalf("changed %+v, want %s under its new title", changed, created.Key)
	}
	if read := apitest.ReadIssue(t, handler, created.Key, "alice"); read.Title != changed.Title || read.LastSeq != changed.LastSeq {
		t.Fatalf("read %+v, want the issue the change answered: %+v", read, changed)
	}

	claimed := apitest.ClaimIssue(t, handler, created.Key, nil, "alice")
	if claimed.Claim == nil || claimed.Claim.Actor.ID != "alice" {
		t.Fatalf("the claim is %+v, want alice's", claimed.Claim)
	}
	if released := apitest.ReleaseIssueClaim(t, handler, created.Key, nil, "alice"); released.Key != created.Key {
		t.Fatalf("the release answered %+v, want %s", released, created.Key)
	}

	child := apitest.CreateIssue(t, handler, map[string]any{"project": "ACTS", "title": "A child", "parent": created.Key}, "alice")
	closed := apitest.ChangeIssueStatus(t, handler, created.Key, map[string]any{"status": "done", "include_children": true}, "alice")
	var moved []string
	for _, entry := range closed.Changed {
		moved = append(moved, entry.Key+" "+entry.Status)
	}
	slices.Sort(moved)
	if want := []string{created.Key + " done", child.Key + " done"}; closed.Issue.Status != "done" || !slices.Equal(moved, want) {
		t.Fatalf("the close answered %s with %v, want done with %v", closed.Issue.Status, moved, want)
	}
}

func TestASessionReleasesTheClaimItMade(t *testing.T) {
	t.Parallel()
	live := &apitest.LiveRegistry{}
	live.Set("session-one")
	handler, _, _ := testserver.ClaimHandler(t, live)
	key := testserver.ClaimIssueKey(t, handler, "todo")
	bearer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer agent-token")
		handler.ServeHTTP(w, r)
	})
	session := map[string]any{"actor": apitest.ClaimActorBody("session-one", "Implementer")}
	if claimed := apitest.ClaimIssue(t, bearer, key, session, ""); claimed.Claim == nil || claimed.Claim.Actor.ID != "session-one" {
		t.Fatalf("the claim is %+v, want session-one's", claimed.Claim)
	}
	if released := apitest.ReleaseIssueClaim(t, bearer, key, session, ""); released.Key != key {
		t.Fatalf("the release answered %+v, want %s", released, key)
	}
	if read := apitest.ReadIssue(t, handler, key, "alice"); read.Claim != nil {
		t.Fatalf("after its release the issue holds the claim %+v, want none", read.Claim)
	}
}

// TestAListOfIssuesHoldsEveryPage checks mixed-case rank order and the primary document of each
// issue. Issue 1 has only a secondary document, and every other issue has both. The ranks sort
// the numbers neither up nor down, so a list in the order of the numbers fails either way.
func TestAListOfIssuesHoldsEveryPage(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "PAGES")
	const rankDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	issues := contracts.MaxIssuePageLimit + 1
	if issues > len(rankDigits)*len(rankDigits) {
		t.Fatalf("%d issues need more than two rank digits", issues)
	}
	coprime := func(a, b int) bool {
		for b != 0 {
			a, b = b, a%b
		}
		return a == 1
	}
	step := issues / 3
	for !coprime(step, issues) {
		step++
	}
	if step <= 1 || step >= issues-1 {
		t.Fatalf("issue n takes place n*%d mod %d, which keeps the numbers in order", step, issues)
	}
	want := make([]string, issues)
	numbers := make([]int, issues)
	for n := 1; n <= issues; n++ {
		want[n*step%issues] = fmt.Sprintf("PAGES-%d", n)
		numbers[n*step%issues] = n
	}
	apitest.SeedExec(t, database, "one issue more than a page holds", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'PAGES-' || n, 'PAGES', n, 'Listed issue ' || n, '{"kind":"user","id":"alice"}',
		       'm' || substr($2::text, ((n * $3::int) % $1::int) / length($2) + 1, 1)
		           || substr($2::text, ((n * $3::int) % $1::int) % length($2) + 1, 1) || 'U'
		from generate_series(1, $1::int) n`, issues, rankDigits, step)
	apitest.SeedExec(t, database, "documents for the listed issues", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		select ('00000000-0000-0000-' || d.prefix || '-' || lpad(n::text, 12, '0'))::uuid,
		       'PAGES-' || n, 'PAGES', d.slug, d.slug || '.md', 'doc', d.slug = 'spec', '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::int) n cross join (values ('spec', '0001'), ('notes', '0002')) d (slug, prefix)
		where n > 1 or d.slug = 'notes'`, issues)
	apitest.CreateListedIssues(t, handler, "OTHER", 1)
	list := apitest.ListIssues(t, handler, "project=PAGES", "alice")
	var got []string
	for _, listed := range list {
		got = append(got, listed.Key)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the project lists %d issues %v, want %d in rank order %v", len(got), got, issues, want)
	}
	for index, listed := range list {
		wantID := ""
		if numbers[index] != 1 {
			wantID = fmt.Sprintf("00000000-0000-0000-0001-%012d", numbers[index])
		}
		if listed.PrimaryArtifactID != wantID {
			t.Errorf("%s primary artifact = %q, want %q", listed.Key, listed.PrimaryArtifactID, wantID)
		}
	}
}

type stoppedTest struct {
	testing.TB
	failure string
}

func (s *stoppedTest) Helper() {}

func (s *stoppedTest) Fatalf(format string, args ...any) {
	s.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func answering(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	})
}

func TestAnIssueActRefusesAnAnswerItCannotRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "SHAPES", 1)
	const anotherAnswer = "answers something other than what was asked for"
	for _, row := range []struct {
		what string
		want []string
		act  func(testing.TB)
	}{
		{"a list without a count", []string{"total is null", `"key":"` + keys[0] + `"`}, func(t testing.TB) {
			apitest.ListIssues(t, handler, "project=SHAPES&changed_after=0", "alice")
		}},
		{"a list that is no page", []string{"GET /api/v2/issues?project=SHAPES&", "decode no page"}, func(t testing.TB) {
			apitest.ListIssues(t, answering("no page"), "project=SHAPES", "alice")
		}},
		{"a list without items", []string{"GET /api/v2/issues?project=SHAPES&", "answers no items"}, func(t testing.TB) {
			apitest.ListIssues(t, answering(`{"total":0}`), "project=SHAPES", "alice")
		}},
		{"one page without items", []string{"answers no items"}, func(t testing.TB) {
			apitest.DecodeV2IssueListPage(t, apitest.DispatchRequest(t, answering(`{"total":0}`), http.MethodGet, "/api/v2/issues", nil, "alice"))
		}},
		{"an issue without the part asked for", []string{"?include=reach", anotherAnswer}, func(t testing.TB) {
			apitest.ReadIssuePart[model.IssueRouteReach](t, answering(`{"key":"SHAPES-1"}`), keys[0], "reach", "alice")
		}},
		{"an issue with null for the part asked for", []string{"?include=referenced_by_count", anotherAnswer}, func(t testing.TB) {
			apitest.ReadIssuePart[int](t, answering(`{"key":"SHAPES-1","referenced_by_count":null}`), keys[0], "referenced_by_count", "alice")
		}},
		{"a list of asks without items", []string{"want one page"}, func(t testing.TB) {
			apitest.OutsideAsksOf(t, answering(`{}`), keys[0], "all")
		}},
		{"an ask without the thread asked for", []string{"the ask way holds no thread"}, func(t testing.TB) {
			apitest.OutsideAsksOf(t, answering(`{"items":[{"id":"way"}],"total":1}`), keys[0], "all")
		}},
		{"a release that states no claim", []string{anotherAnswer}, func(t testing.TB) {
			apitest.ReleaseIssueClaim(t, answering(`{"key":"SHAPES-1"}`), keys[0], nil, "alice")
		}},
		{"a status change with a field that only a preview takes", []string{"status=400", "require dry_run"}, func(t testing.TB) {
			apitest.ChangeIssueStatus(t, handler, keys[0], map[string]any{"status": "done", "repo": "acme/gadgets"}, "alice")
		}},
		{"a change that answers for several issues", []string{anotherAnswer}, func(t testing.TB) {
			apitest.ChangeIssue(t, handler, keys[0], map[string]any{"status": "done", "include_children": true}, "alice")
		}},
		{"a document at no slug", []string{anotherAnswer}, func(t testing.TB) {
			apitest.IssueDocumentID(t, handler, keys[0], "")
		}},
	} {
		stopped := &stoppedTest{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			row.act(stopped)
		}()
		<-done
		for _, want := range row.want {
			if !strings.Contains(stopped.failure, want) {
				t.Errorf("%s: the helper failed the test with %q, want %q", row.what, stopped.failure, want)
			}
		}
	}
}
