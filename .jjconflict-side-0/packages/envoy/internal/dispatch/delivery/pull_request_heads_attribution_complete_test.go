package delivery

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAnUpsertStoresWhetherItsAttributionIsComplete: the row stores the completeness of the write
// it holds (attribution_complete). A complete write stores true, the insert and the update alike;
// an incomplete one stores false, an insert included, and over a row a complete write credited it
// keeps that issue and its source; a complete write over an incomplete row stores true again. A
// write the event-time guard refuses leaves the row's completeness as it stands, in both
// directions, and so does a stamp of checked_at alone (MarkPullRequestHeadChecked).
func TestAnUpsertStoresWhetherItsAttributionIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 80)
	other := seedHeadIssue(t, ctx, pool, 81)
	broker := events.NewBroker()
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	second, third := first.Add(time.Minute), first.Add(2*time.Minute)

	complete := func(number int, credited *string, source attributionSource, at time.Time) PullRequestHead {
		head := attributedHeadRow(number, credited, source)
		head.EventAt = &at
		return head
	}
	// incomplete is the write an envelope whose commit messages could not be read makes: it
	// credits nobody, carries no read time and says it did not read every source.
	incomplete := func(number int, at time.Time) PullRequestHead {
		head := attributedHeadRow(number, nil, sourceNone)
		head.AttributionComplete, head.EventAt = false, &at
		return head
	}
	write := func(why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	type row struct {
		complete, checked bool
		issue, source     string
	}
	read := func(number int) row {
		t.Helper()
		var got row
		var credited *string
		if err := pool.QueryRow(ctx, `
			select attribution_complete, checked_at is not null, issue_key, attribution_source
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.checked, &credited, &got.source); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if credited != nil {
			got.issue = *credited
		}
		return got
	}
	expect := func(why string, number int, want row) {
		t.Helper()
		if got := read(number); got != want {
			t.Fatalf("after %s, #%d stores %+v, want %+v", why, number, got, want)
		}
	}

	// #180 is written by turns: complete, then incomplete, then complete again.
	write("the complete insert", complete(180, &issue, sourceTitleBody, first))
	expect("the complete insert", 180, row{complete: true, issue: issue, source: string(sourceTitleBody)})

	write("the incomplete write over the credited row", incomplete(180, second))
	expect("the incomplete write over the credited row", 180, row{complete: false, issue: issue, source: string(sourceTitleBody)})

	// A complete write older than the row: the event-time guard refuses it, so neither its issue
	// nor its completeness reaches the row.
	write("the refused complete write", complete(180, &other, sourceBranch, first))
	expect("the complete write the event-time guard refused", 180, row{complete: false, issue: issue, source: string(sourceTitleBody)})

	if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 180, time.Now()); err != nil {
		t.Fatalf("stamp #180 checked: %v", err)
	}
	expect("the stamp of the incomplete row", 180, row{complete: false, checked: true, issue: issue, source: string(sourceTitleBody)})

	write("the complete write over the incomplete row", complete(180, &other, sourceBranch, third))
	expect("the complete write over the incomplete row", 180, row{complete: true, issue: other, source: string(sourceBranch)})

	// An incomplete write older than the row: refused, so the row stays complete.
	write("the refused incomplete write", incomplete(180, second))
	expect("the incomplete write the event-time guard refused", 180, row{complete: true, issue: other, source: string(sourceBranch)})

	if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 180, time.Now()); err != nil {
		t.Fatalf("stamp #180 checked again: %v", err)
	}
	expect("the stamp of the complete row", 180, row{complete: true, checked: true, issue: other, source: string(sourceBranch)})

	// #181's first write is incomplete: the insert stores false, not the column's default.
	write("the incomplete insert", incomplete(181, first))
	expect("the incomplete insert", 181, row{complete: false, source: string(sourceNone)})
}

// TestAReadOnlyStampKeepsTheCompletenessOfTheRowItStamps: where GitHub answers 404 for a pull
// request, a read-only caller's read of it (ReadPullRequestHead) answers the stored row stamped
// read at its moment, as the writer's stamp (MarkPullRequestHeadChecked) leaves the row, and the
// stamp carries the row's completeness. A row a complete write stored stamps complete, so the
// read-only caller's results read does not read it as one an incomplete write left
// (HeadStoredAt), which the zero value of the field would say.
func TestAReadOnlyStampKeepsTheCompletenessOfTheRowItStamps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 82)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/182", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	eventAt := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	head := attributedHeadRow(182, &issue, sourceTitleBody)
	head.EventAt = &eventAt
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store #182 complete: %v", err)
	}

	now := eventAt.Add(time.Hour)
	pulls, err := NewAttributor().ReadPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/widgets", 182, now, HeadAnswers{})
	if err != nil {
		t.Fatalf("read #182, which GitHub answers 404 for: %v", err)
	}
	if len(pulls.Heads) != 1 {
		t.Fatalf("the read of #182 answered %d heads, want the stored row's stamp", len(pulls.Heads))
	}
	stamp := pulls.Heads[0]
	if stamp.Number != 182 || stamp.CheckedAt == nil || !stamp.CheckedAt.Equal(now) {
		t.Fatalf("the stamp of #182 = %+v, want #182 read at %v", stamp, now)
	}
	if !stamp.AttributionComplete {
		t.Fatalf("the stamp of #182 = %+v, want it complete: a complete write stored the row, and a stamp keeps its completeness", stamp)
	}
}

// TestAGitHubReadOfADeletedForksPullRequestIsComplete: GitHub's own read of a pull request whose
// fork was deleted names no head repository, so its title, body and branch are every source its
// attribution will ever have (attributePayload). The read-through of the commit's pull requests
// (ReadThroughCommitPulls) and the refresh of the pull request (RefreshPullRequestHead) each store
// its row complete and read, credited to nobody whatever its title names, and page no commit
// messages. An envelope naming no head repository stays incomplete
// (TestAMergeEnvelopeNamingNoHeadRepositoryKeepsTheStoredAttribution).
func TestAGitHubReadOfADeletedForksPullRequestIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 83)
	const sha = "8383838383838383838383838383838383838383"
	deletedFork := func(number int) map[string]any {
		return map[string]any{
			"number": number, "title": "HEAD-83 the work", "body": "",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"state":    "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/HEAD-83", "sha": sha, "repo": nil},
			"base": map[string]any{"ref": "main"},
		}
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{deletedFork(183)})
	})
	fake.handle("GET /repos/acme/widgets/pulls/184", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, deletedFork(184))
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; a head outside the repository reads none", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read through the pull requests of %s: %v", sha, err)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/widgets", 184, time.Now()); err != nil {
		t.Fatalf("refresh #184: %v", err)
	}
	for _, number := range []int{183, 184} {
		var complete, checked bool
		var credited *string
		if err := pool.QueryRow(ctx, `
			select attribution_complete, checked_at is not null, issue_key
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&complete, &checked, &credited); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if !complete || !checked || credited != nil {
			t.Errorf("#%d stores complete %v, read %v, issue %v; want complete, read and credited to nobody: "+
				"GitHub's read of a deleted fork's pull request holds every source its attribution will have", number, complete, checked, credited)
		}
	}
}

// TestACutEnvelopeOfAForksPullRequestIsComplete: a `pull_request` envelope carries at most 2048
// runes of the body and says so in body_truncated, and a cut body attributes nothing
// (recordPullRequestHead). A head outside the pull request's own repository attributes nobody
// whatever its title, body or branch say (headAttribution), so the cut hides no source from a
// fork's pull request: its envelope stores the row complete and read, credited to nobody, although
// its title and branch name an issue of this repository. The control is the same envelope from a
// branch of the repository itself, whose cut body may hide the trailer that names its issue: it
// stores the row incomplete and unread, for the reconcile's read of the whole body to decide.
func TestACutEnvelopeOfAForksPullRequestIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 84)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; a cut envelope reads none", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	for _, row := range []struct {
		name     string
		number   int
		headRepo string
		// complete is whether the row stores its attribution complete, and so read.
		complete bool
	}{
		{"a fork's pull request", 185, "stranger/widgets", true},
		{"control: a pull request from a branch of the repository itself", 186, "acme/widgets", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: the rows share the test's one database and its one issue.
			if _, err := intake.recordPullRequestHead(ctx, map[string]string{
				"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets",
				"number": strconv.Itoa(row.number), "title": issue + " the work",
				"body": "The work, described at length.", "body_truncated": "true",
				"head_ref": "legion/" + issue, "head_repo": row.headRepo,
				"head_sha": "8484848484848484848484848484848484848484", "base_ref": "main",
				"url":        fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number),
				"updated_at": "2026-03-01T00:00:00Z",
			}, row.number); err != nil {
				t.Fatalf("record the cut envelope of #%d: %v", row.number, err)
			}
			var complete, checked bool
			var credited *string
			var source string
			if err := pool.QueryRow(ctx, `
				select attribution_complete, checked_at is not null, issue_key, attribution_source
				from pull_request_heads where repo = 'acme/widgets' and number = $1
			`, row.number).Scan(&complete, &checked, &credited, &source); err != nil {
				t.Fatalf("read #%d: %v", row.number, err)
			}
			if complete != row.complete || checked != row.complete || credited != nil || source != string(sourceNone) {
				t.Errorf("#%d, headed in %s, stores complete %v, read %v, issue %v, source %q; want complete and read %v, credited to nobody from %q",
					row.number, row.headRepo, complete, checked, creditedTo(credited), source, row.complete, sourceNone)
			}
		})
	}
}
