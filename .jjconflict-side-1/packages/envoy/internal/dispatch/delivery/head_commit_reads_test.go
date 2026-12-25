package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	headReadX     = "1111111111111111111111111111111111111111"
	headReadXB    = "2222222222222222222222222222222222222222"
	headReadFirst = "3333333333333333333333333333333333333333"
	headReadMerge = "4444444444444444444444444444444444444444"
)

func headReadPullJSON(number int, merged bool) map[string]any {
	answer := map[string]any{
		"number": number, "title": "feat: the work", "body": "", "html_url": fmt.Sprintf("https://github.com/acme/gadgets/pull/%d", number),
		"user": map[string]any{"login": "octocat"}, "state": "open", "merged": merged, "updated_at": "2026-12-01T00:00:00Z",
		"head": map[string]any{"ref": "topic", "sha": headReadX, "repo": map[string]any{"full_name": "acme/gadgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/gadgets"}},
	}
	if merged {
		answer["state"], answer["merged_at"], answer["merge_commit_sha"] = "closed", "2026-12-01T00:00:00Z", headReadMerge
	}
	return answer
}

func headReadCommit(sha, message string) map[string]any {
	return map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-12-01T00:00:00Z"}}}
}

func storedCommitKeysAt(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string) []string {
	t.Helper()
	var keys []string
	err := pool.QueryRow(ctx, `select coalesce(commit_keys, '{}') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1 and commit_keys_head = $2`, number, head).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the commit keys stored for #%d at %s: %v", number, head, err)
	}
	return keys
}

// TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt: #N stands at x, whose one commit names
// GDGT-1 in its `Dispatch:` trailer, and no write has stored its commit keys. Each writer of the
// keys, the intake, the reconcile's refresh and the results read-through, learns head x and then
// reads the commit list. Where GitHub's list is of another head, xb after a force-push whose one
// commit names GDGT-3, or does not prove itself x's, the writer reads x's own commits through
// GitHub's compare of the base and x, so #N is credited to GDGT-1 and the keys stored for x are
// x's. A merged pull request's list is its final head's, so it is taken as read.
func TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt(t *testing.T) {
	t.Parallel()
	const (
		ownTrailer   = "feat: the work\n\nDispatch: GDGT-1"
		otherTrailer = "feat: other work\n\nDispatch: GDGT-3"
	)
	for _, row := range []struct {
		name     string
		writer   string
		listed   [][]map[string]any
		merged   bool
		compares int32
	}{
		{"the intake, its event read after a force-push", "intake",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the refresh, a force-push between its two reads", "refresh",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the read-through, a force-push between its two reads", "read-through",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the intake, its list of x on one page", "intake",
			[][]map[string]any{{headReadCommit(headReadX, ownTrailer)}}, false, 0},
		{"the intake, a list of two pages that ends at x", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, false, 1},
		{"the intake, a merged pull request's list of two pages", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			own, other := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 3)
			const number = 61
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headReadPullJSON(number, row.merged))
			})
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{headReadPullJSON(number, row.merged)})
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
				page := 0
				if r.URL.Query().Get("page") == "2" {
					page = 1
				}
				if page+1 < len(row.listed) {
					scheme := "http"
					if r.TLS != nil {
						scheme = "https"
					}
					w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=100&page=2>; rel="next"`, scheme, r.Host, r.URL.Path))
				}
				mustEncode(t, w, row.listed[page])
			})
			var compares atomic.Int32
			fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
				compares.Add(1)
				if got := r.PathValue("basehead"); got != "main..."+headReadX {
					t.Errorf("compared %s, want main...%s", got, headReadX)
				}
				mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{headReadCommit(headReadX, ownTrailer)}})
			})
			client := fake.newTestClient()
			switch row.writer {
			case "intake":
				intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
				action := "edited"
				if row.merged {
					action = "closed"
				}
				payload := envelopePayload(t, map[string]any{
					"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, row.merged),
				})
				if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
					t.Fatalf("record #%d from its envelope: %v", number, err)
				}
			case "refresh":
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", number, err)
				}
			case "read-through":
				if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", headReadX, time.Now()); err != nil {
					t.Fatalf("read #%d through its head: %v", number, err)
				}
			}
			if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != own {
				t.Errorf("#%d at x is credited to %q, want %s, which x's own commit names (%s names only xb's)", number, creditedTo(got.IssueKey), own, other)
			}
			if got := storedCommitKeysAt(t, ctx, pool, number, headReadX); !slices.Equal(got, []string{own}) {
				t.Errorf("the commit keys stored for x are %v, want [%s], x's own", got, own)
			}
			if got := compares.Load(); got != row.compares {
				t.Errorf("GitHub was asked %d times to compare main with x, want %d", got, row.compares)
			}
		})
	}
}

// TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost: GitHub holds #N's commit
// list until the request ends. The intake's read of it ends headWriteReserve before the
// message's own deadline, so the head is still written, incomplete and unread for the reconcile,
// and the envelope is not handed back.
func TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedGadgetsIssue(t, ctx, pool, 1)
	const number = 62
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload := envelopePayload(t, map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, false),
	})
	bounded, cancel := context.WithTimeout(ctx, headWriteReserve+time.Second)
	defer cancel()
	started := time.Now()
	if _, err := intake.handlePullRequestEnvelope(bounded, nil, payload); err != nil {
		t.Fatalf("handle #%d's envelope after %v = %v, want nil: the write keeps its share of the deadline", number, time.Since(started), err)
	}
	var read, complete bool
	if err := pool.QueryRow(ctx, `select checked_at is not null, attribution_complete from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&read, &complete); err != nil {
		t.Fatalf("read #%d's head row: %v", number, err)
	}
	if read || complete {
		t.Errorf("#%d's head row read %v, complete %v; want unread and incomplete: its commit list was not read", number, read, complete)
	}
}

// TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem: #N's row was written complete and
// read under the current rule by a build that stored no read inputs, as every row before them is.
// The reconcile offers it once, its refresh stores the inputs and the commit keys, and it is not
// offered again. #M's repository answers 404, so its refresh only stamps it, and it is offered once.
func TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const filled, unreadable = 63, 64
	for _, number := range []int{filled, unreadable} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, facts_at, attribution_rule, attribution_complete)
			values ('acme/gadgets', $1, $2, 'topic', 'main', 'open', $3, 'commit_message',
				'2026-12-01T00:00:00Z', now(), now(), $4, true)`, number, headReadX, own, AttributionRuleVersion); err != nil {
			t.Fatalf("store #%d as a row a build before the read inputs wrote: %v", number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headReadPullJSON(filled, false))
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: GDGT-1")})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadable), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	offered := func() []int {
		t.Helper()
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the rows the reconcile reads: %v", err)
		}
		var numbers []int
		for _, head := range heads {
			numbers = append(numbers, head.Number)
		}
		slices.Sort(numbers)
		return numbers
	}
	if got := offered(); !slices.Equal(got, []int{filled, unreadable}) {
		t.Fatalf("the reconcile offers %v, want [%d %d]: rows read under the current rule that hold no read inputs", got, filled, unreadable)
	}
	if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the reconcile's pass of the head rows: %v", err)
	}
	if got := offered(); len(got) != 0 {
		t.Errorf("after one pass the reconcile offers %v, want none", got)
	}
	var digest string
	if err := pool.QueryRow(ctx, `select coalesce(read_inputs_digest, '') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, filled).Scan(&digest); err != nil {
		t.Fatalf("read #%d's read inputs: %v", filled, err)
	}
	if digest == "" {
		t.Errorf("#%d's refresh stored no read inputs", filled)
	}
	if got := storedCommitKeysAt(t, ctx, pool, filled, headReadX); !slices.Equal(got, []string{own}) {
		t.Errorf("#%d's refresh stored commit keys %v for x, want [%s]", filled, got, own)
	}
}

// TestBodyInputsOfAnotherParserVersionReadAsNone: a cut envelope whose body inputs a listener of
// this build's parser read (version 1) is attributed from them; one whose inputs name another
// version is written as an envelope that carries none, unread for the reconcile, since Dispatch
// cannot tell what that parser read.
func TestBodyInputsOfAnotherParserVersionReadAsNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, row := range []struct {
		name    string
		number  int
		version int
		read    bool
	}{
		{"inputs of this build's parser", 66, 1, true},
		{"inputs of another parser", 67, 2, false},
	} {
		pull := headReadPullJSON(row.number, false)
		pull["body"] = strings.Repeat("The work, described at length. ", 100) + "\n\nDispatch: " + own
		payload := envelopePayload(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull})
		if payload["body_truncated"] != "true" {
			t.Fatalf("%s: the listener kept #%d's whole body, want it cut", row.name, row.number)
		}
		payload["body_inputs"] = fmt.Sprintf(`{"version":%d,"keys":[%q],"cites":[],"trailers":["Dispatch: %s"]}`, row.version, own, own)
		if _, err := intake.recordPullRequestHead(ctx, payload, row.number); err != nil {
			t.Fatalf("%s: record #%d: %v", row.name, row.number, err)
		}
		got := readHead(t, ctx, pool, "acme/gadgets", row.number)
		if read := got.CheckedAt != nil; read != row.read {
			t.Errorf("%s: #%d's row read = %v, want %v", row.name, row.number, read, row.read)
		}
		if row.read && creditedTo(got.IssueKey) != own {
			t.Errorf("%s: #%d is credited to %q, want %s", row.name, row.number, creditedTo(got.IssueKey), own)
		}
	}
}
