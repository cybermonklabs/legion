package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

func pendingCorpus(t *testing.T, ts *testServer, count int) []string {
	t.Helper()
	if count == 0 {
		return []string{}
	}
	return corpusOnBox(t, ts, "pending-pages", count)
}

// corpusOnBox is count records of DEEL_API_KEY, testApprover's, asked by a session of
// testApprover's on box and cloned (storetest.ClonePendingRecords), in page order. Each box of a
// test is a session of its own, so a test asks for several corpora by naming several boxes.
func corpusOnBox(t *testing.T, ts *testServer, box string, count int) []string {
	t.Helper()
	_, first, _ := ts.secretRequestOnBox(t, box)
	return storetest.ClonePendingRecords(t, ts.Store, first, count)
}

// pendingOtherApprover is a second person, the owner of OTHER_KEY, whose own list a test reads
// beside testApprover's on one broker (withOtherApproverSecret).
const pendingOtherApprover = "erin@example.com"

// withOtherApproverSecret adds OTHER_KEY, human-tier and pendingOtherApprover's, to the server's
// secrets and policy, so a request for it names pendingOtherApprover to decide it.
func withOtherApproverSecret(t *testing.T) func(*api.Deps) {
	return func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.Secret("OTHER_KEY", pendingOtherApprover, policy.TierHuman, "other-v1"))
		cur := policytest.Current(t, local)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
	}
}

// otherApproverCorpus is pendingCorpus for pendingOtherApprover, on a server built with
// withOtherApproverSecret: count records of OTHER_KEY, in page order.
func otherApproverCorpus(t *testing.T, ts *testServer, count int) []string {
	t.Helper()
	enrollment, key := ts.newSessionEnrollment(t, "session-"+t.Name()+"-other-approver", testApprover)
	created := ts.ask(t, key, enrollment, "OTHER_KEY")
	if created.State != "pending" || created.RecordID == nil || string(created.Approver) != approverJSON(pendingOtherApprover) {
		t.Fatalf("POST /v1/requests OTHER_KEY = %+v, want a pending record %s decides", created, pendingOtherApprover)
	}
	return storetest.ClonePendingRecords(t, ts.Store, *created.RecordID, count)
}

// pendingStateShapes are the two state selections a reader of the list sends: none, the list
// from before a record had a state, and both states, as Dispatch sends them.
var pendingStateShapes = []string{"", "&state=pending&state=expired"}

// pendingAnswer asks approver's list with query, answering the status and the body.
func pendingAnswer(t *testing.T, ts *testServer, approver, query string) (int, []byte) {
	t.Helper()
	return ts.ui(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(approver)+query, nil)
}

// requireCompleteUnmarked fails t unless approver's list with query, which sends no limit,
// answers 200 with want, in page order, and no next_after member: the complete answer.
func requireCompleteUnmarked(t *testing.T, ts *testServer, approver, query string, want []string) {
	t.Helper()
	status, body := pendingAnswer(t, ts, approver, query)
	requireCompleteAnswer(t, approver, query, status, body, want)
}

// requireCompleteAnswer is requireCompleteUnmarked's check of an answer already read: status and
// body, the answer of approver's list with query.
func requireCompleteAnswer(t *testing.T, approver, query string, status int, body []byte, want []string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("unmarked %q for %s = %d %s, want 200", query, approver, status, body)
	}
	_, cursor := decode[map[string]json.RawMessage](t, body)["next_after"]
	page := decode[wire.PendingResponse](t, body)
	if cursor || page.NextAfter != nil || !slices.Equal(pendingIDs(page.Pending), want) {
		t.Fatalf("unmarked %q for %s = %s, want its %d records %v in page order and no next_after", query, approver, body, len(want), want)
	}
}

// requirePagingRequired fails t unless approver's list with query, which sends no limit, is
// refused 409 PENDING_PAGING_REQUIRED with a body that holds no pending member.
func requirePagingRequired(t *testing.T, ts *testServer, approver, query string) {
	t.Helper()
	status, body := pendingAnswer(t, ts, approver, query)
	requirePagingRequiredAnswer(t, approver, query, status, body)
}

// requirePagingRequiredAnswer is requirePagingRequired's check of an answer already read: status
// and body, the answer of approver's list with query.
func requirePagingRequiredAnswer(t *testing.T, approver, query string, status int, body []byte) {
	t.Helper()
	_, listed := decode[map[string]json.RawMessage](t, body)["pending"]
	if status != http.StatusConflict || decode[wireError](t, body).Code != "PENDING_PAGING_REQUIRED" || listed {
		t.Fatalf("unmarked %q for %s = %d %s, want 409 PENDING_PAGING_REQUIRED and no pending member", query, approver, status, body)
	}
}

// traversePending follows explicit pages, including empty nonterminal pages, until the
// terminal cursor. The candidate bound limits the traversal even when no visible row advances it.
func traversePending(t *testing.T, ts *testServer, query string, count, maxPage int) []string {
	t.Helper()
	got := []string{}
	after := ""
	for pages := 0; pages <= count+probeHidden+1; pages++ {
		page := pendingPage(t, ts, query+"&after="+url.QueryEscape(after))
		if page.NextAfter == nil || len(page.Pending) > maxPage {
			t.Fatalf("explicit page %q = %+v, want at most %d records and a string next_after", query, page, maxPage)
		}
		got = append(got, pendingIDs(page.Pending)...)
		after = *page.NextAfter
		if after == "" {
			return got
		}
		if len(got) > count {
			t.Fatalf("traversal of %q returned %d records, want at most %d", query, len(got), count)
		}
	}
	t.Fatalf("traversal of %q did not terminate within its candidate bound", query)
	return nil
}

func pendingPage(t *testing.T, ts *testServer, query string) wire.PendingResponse {
	t.Helper()
	status, body := pendingAnswer(t, ts, testApprover, query)
	if status != http.StatusOK {
		t.Fatalf("pending page = %d %s", status, body)
	}
	return decode[wire.PendingResponse](t, body)
}

func pendingIDs(entries []wire.PendingEntry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = entry.RecordID
	}
	return out
}

func TestThePendingListAnswersPagesOfAtMostOneHundred(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 99, 100, 101, 251} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			// This row deliberately traverses the same corpus at five page sizes,
			// including one record per request. Give only this fixture enough
			// admission tokens; production rate-limit behavior has its own tests.
			ts := newTestServerWith(t, func(d *api.Deps) {
				d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 5*count + 10}
			})
			want := pendingCorpus(t, ts, count)
			for _, limit := range []string{"0", "1", "99", "100", "1000"} {
				pageLimit := 100
				if limit == "1" {
					pageLimit = 1
				}
				if limit == "99" {
					pageLimit = 99
				}
				got := traversePending(t, ts, "&limit="+limit, count, pageLimit)
				if !slices.Equal(got, want) {
					t.Fatalf("limit %s: got %v want %v", limit, got, want)
				}
			}
		})
	}
}

// TestThePendingListDefaultsToAtMostOneHundred: a request that sends no limit, for at most 100
// records, is answered the complete list, in the order the pages hold it and with no next_after,
// under no state and under both states.
func TestThePendingListDefaultsToAtMostOneHundred(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 99, 100} {
		t.Run(fmt.Sprintf("n%d", count), func(t *testing.T) {
			ts := newTestServer(t)
			want := pendingCorpus(t, ts, count)
			for _, query := range pendingStateShapes {
				requireCompleteUnmarked(t, ts, testApprover, query, want)
			}
		})
	}
}

// TestLegacyPendingCannotSilentlyTruncate: a request that sends no limit while more than 100
// records match is refused 409 PENDING_PAGING_REQUIRED, holding none of them, rather than
// answered a first page its caller would read as the whole list. Each other spelling of the page
// markers is an explicit page of at most 100 records with a string next_after, or 400
// PAGE_INVALID: none reaches a 200 of more than 100 records, or one without next_after.
func TestLegacyPendingCannotSilentlyTruncate(t *testing.T) {
	t.Parallel()
	t.Run("n101", func(t *testing.T) {
		ts := newTestServer(t)
		pendingCorpus(t, ts, 101)
		for _, query := range pendingStateShapes {
			requirePagingRequired(t, ts, testApprover, query)
		}
	})
	for _, row := range []struct {
		name    string
		visible int
		hidden  int
	}{
		{"hidden_under_101", 3, 7},
		{"hidden_over_100", 3, 101},
	} {
		t.Run(row.name, func(t *testing.T) {
			ts, access := hiddenServer(t)
			want := pendingCorpus(t, ts, row.visible)
			hidden := ts.askPrivate(t, row.name, "DEEL_API_KEY")
			storetest.ClonePendingRecords(t, ts.Store, *hidden.RecordID, row.hidden)
			access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
				"PRIV": {Visibility: "private", Owner: hiddenInsider},
			}, nil))
			for _, query := range pendingStateShapes {
				if row.visible+row.hidden < probeVisible {
					requireCompleteUnmarked(t, ts, testApprover, query, want)
				} else {
					requirePagingRequired(t, ts, testApprover, query)
				}
				if got := traversePending(t, ts, "&limit=100"+query, len(want), 100); !slices.Equal(got, want) {
					t.Fatalf("explicit traversal = %v, want later visible records %v", got, want)
				}
			}
		})
	}
	ts := newTestServer(t)
	want := pendingCorpus(t, ts, 251)
	t.Run("n251", func(t *testing.T) {
		for _, query := range pendingStateShapes {
			requirePagingRequired(t, ts, testApprover, query)
		}
	})
	for _, marker := range []struct {
		name, query string
		refused     bool // 400 PAGE_INVALID
		full        bool // a first page of exactly 100, not only at most 100
	}{
		{name: "marker_empty_limit", query: "&limit=", full: true},
		{name: "marker_zero_limit", query: "&limit=0", full: true},
		{name: "marker_negative_limit", query: "&limit=-1", refused: true},
		{name: "marker_nonnumeric_limit", query: "&limit=abc", refused: true},
		{name: "marker_repeated_limit", query: "&limit=1000&limit=1"},
		{name: "marker_after_without_limit", query: "&after=x", refused: true},
		{name: "marker_empty_after_without_limit", query: "&after=", refused: true},
	} {
		t.Run(marker.name, func(t *testing.T) {
			for _, states := range pendingStateShapes {
				status, body := pendingAnswer(t, ts, testApprover, marker.query+states)
				if marker.refused {
					if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PAGE_INVALID" {
						t.Fatalf("%s%s = %d %s, want 400 PAGE_INVALID", marker.query, states, status, body)
					}
					continue
				}
				if status != http.StatusOK {
					t.Fatalf("%s%s = %d %s, want an explicit page", marker.query, states, status, body)
				}
				page := decode[wire.PendingResponse](t, body)
				got := pendingIDs(page.Pending)
				if page.NextAfter == nil || *page.NextAfter == "" || len(got) == 0 || len(got) > 100 || !slices.Equal(got, want[:len(got)]) ||
					(marker.full && len(got) != 100) {
					t.Fatalf("%s%s = %d records, next_after %v; want the first records of 251 in page order, at most 100, and a nonempty next_after",
						marker.query, states, len(got), page.NextAfter)
				}
			}
		})
	}
}

// TestExplicitPendingLimitCannotExceedOneHundred: an explicit limit of 100, or of 1000, which
// cannot raise the page, reads pages of at most 100 records, each with its string next_after,
// whose traversal answers every record once and in order, from an empty list to 251 records.
func TestExplicitPendingLimitCannotExceedOneHundred(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 99, 100, 101, 251} {
		t.Run(fmt.Sprintf("n%d", count), func(t *testing.T) {
			ts := newTestServer(t)
			want := pendingCorpus(t, ts, count)
			for _, limit := range []string{"100", "1000"} {
				for _, states := range pendingStateShapes {
					if got := traversePending(t, ts, "&limit="+limit+states, count, 100); !slices.Equal(got, want) {
						t.Fatalf("limit %s%s: got %v want %v", limit, states, got, want)
					}
				}
			}
		})
	}
}

func TestExplicitPendingPagesAndLegacyResponseRemainComplete(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	pendingCorpus(t, ts, 251)
	for _, states := range []requests.PendingStates{{}, {Pending: true, Expired: true}} {
		rows, err := ts.machine.PendingForApprover(t.Context(), testApprover, states)
		if err != nil || len(rows) != 251 {
			t.Fatalf("complete in-process list = %d, %v", len(rows), err)
		}
	}
	// More than 100 records match, so the unmarked request is refused rather than answered in part.
	for _, query := range pendingStateShapes {
		requirePagingRequired(t, ts, testApprover, query)
	}
	for _, query := range []string{"&limit=-1", "&limit=abc", "&after=cursor", "&after=", "&limit=100&after=broken"} {
		status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover+query, nil)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PAGE_INVALID" {
			t.Errorf("%s = %d %s", query, status, body)
		}
	}
}

func TestPendingCursorKeepsApproverAndFilters(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withOtherApproverSecret(t))
	want := pendingCorpus(t, ts, 251)
	first := pendingPage(t, ts, "&limit=100&state=expired&state=pending&state=pending")
	if first.NextAfter == nil || *first.NextAfter == "" {
		t.Fatal("missing continuation")
	}
	cursor := url.QueryEscape(*first.NextAfter)
	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver=SAMI%40EXAMPLE.COM&limit=100&state=pending&state=expired&after="+cursor, nil)
	if status != http.StatusOK {
		t.Fatalf("canonical scope = %d %s", status, body)
	}
	second := decode[wire.PendingResponse](t, body)
	if !slices.Equal(pendingIDs(second.Pending), want[100:200]) {
		t.Fatal("canonical states/login changed page membership")
	}
	for _, scope := range []string{"approver=other@example.com&state=pending&state=expired", "approver=" + testApprover + "&state=pending", "approver=" + testApprover} {
		status, body := ts.ui(t, http.MethodGet, "/v1/pending?"+scope+"&limit=100&after="+cursor, nil)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PAGE_INVALID" {
			t.Errorf("scope %s = %d %s", scope, status, body)
		}
	}
	for _, query := range []string{"&state=pending", "&state=expired", "&state=pending&state=expired", ""} {
		page := pendingPage(t, ts, "&limit=1000"+query)
		if query == "&state=expired" && (len(page.Pending) != 0 || page.NextAfter == nil || *page.NextAfter != "") {
			t.Fatalf("expired-only answer = %+v", page)
		}
	}
	// Unmarked, each state selection that holds more than 100 of testApprover's records is
	// refused, and for testApprover alone: another approver's 40 on the same broker are still
	// answered whole, as is testApprover's empty expired list.
	others := otherApproverCorpus(t, ts, 40)
	for _, query := range []string{"", "&state=pending", "&state=pending&state=expired"} {
		requirePagingRequired(t, ts, testApprover, query)
		requireCompleteUnmarked(t, ts, pendingOtherApprover, query, others)
	}
	requireCompleteUnmarked(t, ts, testApprover, "&state=expired", []string{})
	t.Run("unverifiable_candidates_allow_short_and_empty_pages", func(t *testing.T) {
		// Unverifiable bodies consume candidates, not extra batches. Both an empty
		// page and the short page after it must retain their continuation.
		if _, err := ts.Store.Pool.Exec(t.Context(), `insert into credential_requests (id,body,kind,approver,expires_at,created_at)
		select lpad(i::text,64,'0'),'unverifiable','launcher_credential',$1,now()+interval '1 hour',now()+interval '1 minute'
		from generate_series(1,151) i`, testApprover); err != nil {
			t.Fatal(err)
		}
		page := pendingPage(t, ts, "&limit=100")
		if len(page.Pending) != 0 || page.NextAfter == nil || *page.NextAfter == "" {
			t.Fatalf("unverifiable batch must be an empty nonterminal page: %+v", page)
		}
		short := pendingPage(t, ts, "&limit=100&after="+url.QueryEscape(*page.NextAfter))
		if !slices.Equal(pendingIDs(short.Pending), want[:51]) || short.NextAfter == nil || *short.NextAfter == "" {
			t.Fatalf("unverifiable batch must be a short nonterminal page: %+v", short)
		}
	})
	t.Run("hidden_candidates_allow_short_and_empty_pages_and_visibility_failures_refuse", func(t *testing.T) {
		private, access := hiddenServer(t)
		_, publicFirst, _ := private.secretRequestOnBox(t, "public-page")
		publicIDs := storetest.ClonePendingRecords(t, private.Store, publicFirst, 100)
		hidden := private.askPrivate(t, "hidden-page", "DEEL_API_KEY")
		hiddenIDs := storetest.ClonePendingRecords(t, private.Store, *hidden.RecordID, 151)
		// The newer 151 candidates become private to someone else.
		access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: hiddenInsider},
		}, nil))
		page := pendingPage(t, private, "&limit=100")
		if len(page.Pending) != 0 || page.NextAfter == nil || *page.NextAfter == "" {
			t.Fatalf("hidden batch must be an empty nonterminal page: %+v", page)
		}
		short := pendingPage(t, private, "&limit=100&after="+url.QueryEscape(*page.NextAfter))
		if !slices.Equal(pendingIDs(short.Pending), publicIDs[:51]) || short.NextAfter == nil || *short.NextAfter == "" {
			t.Fatalf("hidden batch must be a short nonterminal page: %+v", short)
		}
		last := pendingPage(t, private, "&limit=100&after="+url.QueryEscape(*short.NextAfter))
		if !slices.Equal(pendingIDs(last.Pending), publicIDs[51:]) || last.NextAfter == nil || *last.NextAfter != "" {
			t.Fatalf("hidden traversal terminal membership: %+v", last)
		}
		for _, id := range pendingIDs(page.Pending) {
			if slices.Contains(hiddenIDs, id) {
				t.Fatalf("hidden record %s leaked", id)
			}
		}
		// Unmarked, the 151 hidden candidates count: the one batch selects 101 candidates, so
		// the call is refused although only 100 records are visible.
		requirePagingRequired(t, private, testApprover, "")
		access.Serve(projectsDownDispatch(t))
		status, body := private.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover+"&limit=100", nil)
		if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
			t.Fatalf("visibility failure became a terminal page: %d %s", status, body)
		}
		// Unmarked, the full batch is refused before any visibility question, also when
		// Dispatch would fail it; it can never turn into a short complete answer.
		requirePagingRequired(t, private, testApprover, "")
	})
	t.Run("group_anyone_and_other_approver_isolation", func(t *testing.T) {
		directory := groupstest.New()
		const team = "approvers@example.com"
		directory.Set(team, testApprover)
		grouped := newTestServerWith(t, func(d *api.Deps) {
			local := d.Machine.Secrets.(*memory.Store)
			local.Put(policytest.Secret("TEAM_KEY", record.GroupPrefix+team, policy.TierHuman, "team-value"))
			loader := policytest.Loader(local)
			loader.Groups = directory
			cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
			d.Machine.Groups = directory
		})
		enrollment, key := grouped.newSessionEnrollment(t, "group-page-session", testApprover)
		teamRequest := grouped.ask(t, key, enrollment, "TEAM_KEY")
		sharedRequest := grouped.ask(t, key, enrollment, "SHARED_KEY")
		page := pendingPage(t, grouped, "&limit=1&state=pending")
		if len(page.Pending) != 1 || page.NextAfter == nil || *page.NextAfter == "" {
			t.Fatalf("group/anyone first page = %+v", page)
		}
		second := pendingPage(t, grouped, "&limit=1&state=pending&after="+url.QueryEscape(*page.NextAfter))
		ids := append(pendingIDs(page.Pending), pendingIDs(second.Pending)...)
		if len(ids) != 2 || !slices.Contains(ids, *teamRequest.RecordID) || !slices.Contains(ids, *sharedRequest.RecordID) || second.NextAfter == nil || *second.NextAfter != "" {
			t.Fatalf("group/anyone traversal = %v", ids)
		}
		status, body := grouped.ui(t, http.MethodGet, "/v1/pending?approver=outsider@example.com&limit=100", nil)
		if status != http.StatusOK || len(decode[wire.PendingResponse](t, body).Pending) != 0 {
			t.Fatalf("other approver leaked: %d %s", status, body)
		}
	})
	t.Run("pending_before_expired_across_the_boundary", func(t *testing.T) {
		states := newTestServer(t)
		all := pendingCorpus(t, states, 251)
		if _, err := states.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, all[:151]); err != nil {
			t.Fatal(err)
		}
		first := pendingPage(t, states, "&limit=100&state=pending&state=expired")
		if !slices.Equal(pendingIDs(first.Pending), all[151:]) || first.NextAfter == nil || *first.NextAfter == "" {
			t.Fatalf("pending-first membership = %+v", first)
		}
		next := pendingPage(t, states, "&limit=100&state=pending&state=expired&after="+url.QueryEscape(*first.NextAfter))
		if !slices.Equal(pendingIDs(next.Pending), all[:100]) {
			t.Fatal("expired continuation lost exact membership")
		}
		// Unmarked, the 100 pending alone are a whole list, and each selection over 100 is refused.
		requireCompleteUnmarked(t, states, testApprover, "&state=pending", all[151:])
		for _, query := range []string{"", "&state=expired", "&state=pending&state=expired"} {
			requirePagingRequired(t, states, testApprover, query)
		}
		// A cursor's key cannot widen a pending-only list to expired records.
		pending := pendingPage(t, states, "&limit=1&state=pending")
		if pending.NextAfter == nil || *pending.NextAfter == "" {
			t.Fatal("pending-only fixture has no continuation")
		}
		raw, err := base64.RawURLEncoding.DecodeString(*pending.NextAfter)
		if err != nil {
			t.Fatal(err)
		}
		altered := strings.Replace(string(raw), `"expired":false}`, `"expired":true}`, 1)
		if altered == string(raw) {
			t.Fatal("cursor fixture has no pending key")
		}
		altered = strings.Replace(altered, pending.Pending[0].RecordID, all[0], 1)
		cursor := base64.RawURLEncoding.EncodeToString([]byte(altered))
		filtered := pendingPage(t, states, "&limit=100&state=pending&after="+url.QueryEscape(cursor))
		for _, entry := range filtered.Pending {
			if entry.State != "pending" {
				t.Fatalf("cursor key widened the pending-only filter: %+v", entry)
			}
		}
	})
}

func TestDispatchClientPendingFollowsEveryContinuation(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	want := pendingCorpus(t, ts, 251)
	file := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(file, []byte(ts.uiToken), 0600); err != nil {
		t.Fatal(err)
	}
	for _, failLater := range []bool{false, true} {
		calls := 0
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if failLater && r.URL.Query().Get("after") != "" {
				http.Error(w, "later page failure", http.StatusServiceUnavailable)
				return
			}
			ts.handler.ServeHTTP(w, r)
		}))
		body, traversal, err := dispatchcipher.New(front.URL, file).Pending(context.Background(), testApprover)
		front.Close()
		expected := dispatchcipher.PendingTraversal{Rows: len(want), Pages: 3}
		if failLater {
			expected = dispatchcipher.PendingTraversal{Rows: 100, Pages: 1, ContinuationLeft: true}
		}
		if traversal != expected {
			t.Errorf("real client traversal = %+v, want %+v", traversal, expected)
		}
		if failLater {
			if err == nil || body != nil || calls != 2 {
				t.Fatalf("later failure = %s %v, calls %d", body, err, calls)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var complete wire.PendingResponse
		if err := json.Unmarshal(body, &complete); err != nil {
			t.Fatal(err)
		}
		if calls != 3 || !slices.Equal(pendingIDs(complete.Pending), want) {
			t.Fatalf("real client read %d calls, %d ids; want 3 and 251", calls, len(complete.Pending))
		}
		for _, entry := range complete.Pending {
			if entry.ApproveURL != ts.URL+"/approve/"+entry.RecordID {
				t.Errorf("approval URL: %+v", entry)
			}
		}
	}
	t.Run("short_and_empty_nonterminal_pages", func(t *testing.T) {
		private, access := hiddenServer(t)
		_, publicFirst, _ := private.secretRequestOnBox(t, "client-public-page")
		want := storetest.ClonePendingRecords(t, private.Store, publicFirst, 100)
		hidden := private.askPrivate(t, "client-hidden-page", "DEEL_API_KEY")
		storetest.ClonePendingRecords(t, private.Store, *hidden.RecordID, 151)
		access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: hiddenInsider},
		}, nil))
		if _, err := private.Store.Pool.Exec(t.Context(), `insert into credential_requests(id,body,kind,approver,expires_at,created_at)
			select lpad(i::text,64,'0'),'unverifiable','launcher_credential',$1,now()+interval '1 hour',now()+interval '1 minute'
			from generate_series(1,151) i`, testApprover); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "account-token")
		if err := os.WriteFile(file, []byte(private.uiToken), 0600); err != nil {
			t.Fatal(err)
		}
		var sizes []int
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			private.handler.ServeHTTP(rec, r)
			if rec.Code == http.StatusOK {
				var page wire.PendingResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
					t.Error(err)
				}
				sizes = append(sizes, len(page.Pending))
			}
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		}))
		defer front.Close()
		body, _, err := dispatchcipher.New(front.URL, file).Pending(t.Context(), testApprover)
		if err != nil {
			t.Fatal(err)
		}
		complete := decode[wire.PendingResponse](t, body)
		if !slices.Equal(pendingIDs(complete.Pending), want) || !slices.Equal(sizes, []int{0, 0, 1, 99}) {
			t.Fatalf("client traversal ids=%v page sizes=%v; want exact complete ids and [0 0 1 99]", pendingIDs(complete.Pending), sizes)
		}
	})
}

// A later schema derivation must not change the generation this binary reads.
func TestPendingReadsTheGenerationItsBuildReads(t *testing.T) {
	t.Parallel()
	probe := newSmallPendingProbe(t, withOtherApproverSecret(t))
	want := pendingCorpus(t, probe.ts, 101)
	other := otherApproverCorpus(t, probe.ts, 3)
	type answer struct {
		approver, query string
		call            probeCall
	}
	var before []answer
	for _, states := range pendingStateShapes {
		query := "&limit=100" + states
		first := probe.read(t, query)
		page := decode[wire.PendingResponse](t, first.body)
		if first.status != http.StatusOK || !slices.Equal(pendingIDs(page.Pending), want[:100]) || page.NextAfter == nil || *page.NextAfter == "" {
			t.Fatalf("first page = %d %s, want 100 records and a continuation", first.status, first.body)
		}
		before = append(before, answer{testApprover, query, first})
		query += "&after=" + url.QueryEscape(*page.NextAfter)
		last := probe.read(t, query)
		page = decode[wire.PendingResponse](t, last.body)
		if last.status != http.StatusOK || !slices.Equal(pendingIDs(page.Pending), want[100:]) || page.NextAfter == nil || *page.NextAfter != "" {
			t.Fatalf("last page = %d %s, want the last record and an empty continuation", last.status, last.body)
		}
		before = append(before, answer{testApprover, query, last})
		complete := probe.readFor(t, pendingOtherApprover, states)
		requireCompleteAnswer(t, pendingOtherApprover, states, complete.status, complete.body, other)
		overflow := probe.read(t, states)
		probe.requireOverflow(t, states, overflow)
		before = append(before, answer{pendingOtherApprover, states, complete}, answer{testApprover, states, overflow})
		empty := probe.readFor(t, hiddenOutsider, states)
		requireCompleteAnswer(t, hiddenOutsider, states, empty.status, empty.body, nil)
		if empty.loads != 0 {
			t.Fatalf("empty selection ran %d loads, want none", empty.loads)
		}
		before = append(before, answer{hiddenOutsider, states, empty})
	}
	// A later derivation is the generation after the one this build reads.
	newer := store.PendingMembershipGeneration + 1
	if _, err := probe.ts.Store.Pool.Exec(t.Context(), fmt.Sprintf(`create or replace function pending_membership_version() returns bigint language sql immutable as 'select %[1]d::bigint';
		insert into pending_membership_generations (generation,ready) values (%[1]d,false);
		create table pending_memberships_generation_%[1]d (like pending_memberships)`, newer)); err != nil {
		t.Fatal(err)
	}
	for _, saved := range before {
		got := probe.readFor(t, saved.approver, saved.query)
		was := decode[map[string]any](t, saved.call.body)
		now := decode[map[string]any](t, got.body)
		// Each refusal has a fresh diagnostic id; every response fact stays identical.
		delete(was, "answer_id")
		delete(now, "answer_id")
		if got.status != saved.call.status || !reflect.DeepEqual(now, was) {
			t.Errorf("%s %q changed with a later unready generation: before %d %s; after %d %s",
				saved.approver, saved.query, saved.call.status, saved.call.body, got.status, got.body)
		}
	}
}

func TestPendingRefusesWithoutAReadyGeneration(t *testing.T) {
	t.Parallel()
	probe := newSmallPendingProbe(t)
	pendingCorpus(t, probe.ts, 101)
	var queries []string
	for _, states := range pendingStateShapes {
		first := probe.read(t, "&limit=100"+states)
		page := decode[wire.PendingResponse](t, first.body)
		if first.status != http.StatusOK || page.NextAfter == nil || *page.NextAfter == "" {
			t.Fatalf("ready first page = %d %s, want a continuation", first.status, first.body)
		}
		queries = append(queries, "&limit=100"+states, "&limit=100"+states+"&after="+url.QueryEscape(*page.NextAfter), states)
	}
	logged := &logtest.Recorder{}
	probe.ts.machine.Log = slog.New(logged)
	if _, err := probe.ts.Store.Pool.Exec(t.Context(), `delete from pending_membership_generations where generation=$1`, store.PendingMembershipGeneration); err != nil {
		t.Fatal(err)
	}
	for index, query := range queries {
		call := probe.read(t, query)
		requireGenerationRefused(t, query, call)
		requireGenerationWarnings(t, logged, index+1)
		requireGenerationMetric(t, probe.ts, index+1)
	}
}

func TestPendingUsesTheBoundedPageOnceTheGenerationCommits(t *testing.T) {
	t.Parallel()
	probe := newSmallPendingProbe(t, func(d *api.Deps) {
		// Set the fault before api.Register constructs the handler, not on its first use:
		// a process-start readiness cache must see unready and fail after the commit.
		if _, err := d.Machine.Store.Pool.Exec(t.Context(), `update pending_membership_generations set ready=false where generation=$1`, store.PendingMembershipGeneration); err != nil {
			t.Fatal(err)
		}
	})
	want := pendingCorpus(t, probe.ts, 101)
	logged := &logtest.Recorder{}
	probe.ts.machine.Log = slog.New(logged)
	// G2 proves the normal fault-query shape. A startup-cached control may issue no
	// selector here; check its refusal without stopping before the post-commit call.
	requireGenerationRefusedAnswer(t, "&limit=100", probe.answer(t, testApprover, "&limit=100"))
	requireGenerationWarnings(t, logged, 1)
	requireGenerationMetric(t, probe.ts, 1)
	if _, err := probe.ts.Store.Pool.Exec(t.Context(), `update pending_membership_generations set ready=true where generation=$1`, store.PendingMembershipGeneration); err != nil {
		t.Fatal(err)
	}
	call := probe.read(t, "&limit=100")
	page := decode[wire.PendingResponse](t, call.body)
	if call.status != http.StatusOK || !slices.Equal(pendingIDs(page.Pending), want[:100]) || page.NextAfter == nil || *page.NextAfter == "" || call.loads != 1 || call.charged != 2 {
		t.Fatalf("first call after commit = %d %s, loads=%d statements=%d; want one bounded selection and load", call.status, call.body, call.loads, call.charged)
	}
	requireGenerationWarnings(t, logged, 1)
	requireGenerationMetric(t, probe.ts, 1)
}

func requireGenerationRefused(t *testing.T, query string, call probeCall) {
	t.Helper()
	requireGenerationRefusedAnswer(t, query, call)
	if call.loads != 0 || call.charged != 1 {
		t.Fatalf("%q loads=%d statements=%d; want selection alone", query, call.loads, call.charged)
	}
}

func requireGenerationRefusedAnswer(t *testing.T, query string, call probeCall) {
	t.Helper()
	_, listed := decode[map[string]json.RawMessage](t, call.body)["pending"]
	if call.status != http.StatusServiceUnavailable || decode[wireError](t, call.body).Code != "PENDING_GENERATION_NOT_READY" ||
		call.header.Get("Retry-After") != "60" || listed {
		t.Fatalf("%q = %d %s, Retry-After=%q; want 503 PENDING_GENERATION_NOT_READY, Retry-After 60 and no list",
			query, call.status, call.body, call.header.Get("Retry-After"))
	}
}

func requireGenerationWarnings(t *testing.T, logged *logtest.Recorder, count int) {
	t.Helper()
	records := logged.Records()
	if len(records) != count {
		t.Fatalf("generation WARN records=%v; want %d", records, count)
	}
	for _, record := range records {
		attrs := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
		if record.Level != slog.LevelWarn || attrs["generation"] != store.PendingMembershipGeneration {
			t.Errorf("generation record=%v attributes=%v; want a WARN naming generation=%d", record, attrs, store.PendingMembershipGeneration)
		}
	}
}

func requireGenerationMetric(t *testing.T, ts *testServer, count int) {
	t.Helper()
	scrape := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	sample := fmt.Sprintf("broker_pending_generation_unready_total{generation=\"%d\"} %d\n", store.PendingMembershipGeneration, count)
	if !strings.Contains(scrape.Body.String(), sample) {
		t.Fatalf("generation metric missing %q:\n%s", sample, scrape.Body.String())
	}
}

// probeVisible is the selection limit: one page and its lookahead. probeHidden
// exceeds a batch, exercising short and empty nonterminal explicit pages.
const (
	probeVisible = requests.MaxPendingPage + 1
	probeHidden  = 151
)

// pendingProbeTracer records each statement the store it is attached to runs while it is armed:
// its SQL text and its arguments as pgx executes them, and the rows it answered. It traces the
// request machine's own pool, so the pending call probes measure what the route ran,
// with the values it ran it with, and no copy of its SQL.
type pendingProbeTracer struct {
	armed      atomic.Bool
	mu         sync.Mutex
	statements []*tracedStatement
}

// tracedStatement is one statement pendingProbeTracer recorded: its SQL and its arguments, the
// rows its command tag says it answered (-1 until it ended), and the error it ended with.
type tracedStatement struct {
	sql  string
	args []any
	rows int64
	err  error
}

// tracedStatementKey carries a statement's record from its start to its end.
type tracedStatementKey struct{}

func (tr *pendingProbeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !tr.armed.Load() {
		return ctx
	}
	statement := &tracedStatement{sql: data.SQL, args: slices.Clone(data.Args), rows: -1}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.statements = append(tr.statements, statement)
	return context.WithValue(ctx, tracedStatementKey{}, statement)
}

func (tr *pendingProbeTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	statement, ok := ctx.Value(tracedStatementKey{}).(*tracedStatement)
	if !ok {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	statement.rows, statement.err = data.CommandTag.RowsAffected(), data.Err
}

// trace runs call with tr armed and answers the statements that started while it ran, in the
// order they started.
func (tr *pendingProbeTracer) trace(call func()) []tracedStatement {
	tr.mu.Lock()
	tr.statements = nil
	tr.mu.Unlock()
	func() {
		tr.armed.Store(true)
		defer tr.armed.Store(false)
		call()
	}()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	statements := make([]tracedStatement, len(tr.statements))
	for i, statement := range tr.statements {
		statements[i] = *statement
	}
	return statements
}

// overflowProbe is a broker shared by the unmarked and explicit pending call probes: the test
// server with its request machine's store traced, the Swappable it reads Dispatch through, and
// priv, the stand-in it serves outside a subtest that swaps another in.
type overflowProbe struct {
	ts     *testServer
	access *projectaccesstest.Swappable
	priv   *projectaccesstest.Server
	tracer *pendingProbeTracer
	client *http.Client
	// logged holds the sha256 of each statement whose SQL text the test has logged, so the log
	// prints each statement's text once and its hash at each run of it.
	logged map[[sha256.Size]byte]bool
}

// newSmallPendingProbe traces the request machine's store without loading history.
func newSmallPendingProbe(t *testing.T, adjust ...func(*api.Deps)) *overflowProbe {
	t.Helper()
	tracer := &pendingProbeTracer{}
	adjust = append(adjust, func(d *api.Deps) {
		traced, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tracer })
		if err != nil {
			t.Fatalf("open a traced store on the test database: %v", err)
		}
		t.Cleanup(traced.Close)
		d.Machine.Store = traced
	})
	ts, access := hiddenServer(t, adjust...)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	probe := &overflowProbe{ts: ts, access: access, priv: privDispatch(t), tracer: tracer, logged: map[[sha256.Size]byte]bool{},
		client: &http.Client{Transport: transport}}
	access.Serve(probe.priv)
	return probe
}

// newPendingProbe adds the shared bulk history on a disposable database.
// Its visible records precede the history and are in unique page order.
func newPendingProbe(t *testing.T, count int) (*overflowProbe, []string) {
	t.Helper()
	probe := newSmallPendingProbe(t)
	ts := probe.ts
	base := pendingCorpus(t, ts, count)
	storetest.BulkFixture(t, ts.Store, func(tx pgx.Tx) error { return storetest.SeedBulkHistory(t.Context(), tx) })
	if _, err := ts.Store.Pool.Exec(t.Context(), `analyze grants,requests,request_secrets,enrollments,credential_requests,credential_request_events,credential_request_dismissals`); err != nil {
		t.Fatal(err)
	}
	var grants, enrollments, history int
	if err := ts.Store.Pool.QueryRow(t.Context(), `select (select count(*) from grants),(select count(*) from enrollments),
		(select count(*) from credential_requests where approver=$1 and body='historical')`, testApprover).Scan(&grants, &enrollments, &history); err != nil {
		t.Fatal(err)
	}
	t.Logf("corpus: %d grants and %d enrollments; %s waits on %d records and has %d decided historical ones", grants, enrollments, testApprover, len(base), history)
	return probe, base
}

// These match the selection, set-oriented payload load and forbidden complete reader.
var (
	selectionStatement = regexp.MustCompile(`(?i)\b(from|join)\s+pending_membership_entries\b`)
	loadStatement      = regexp.MustCompile(`(?i)\bcr\.id\s*=\s*any\(\$1::text\[\]\)`)
	listStatement      = regexp.MustCompile(`(?i)\b(from|join)\s+credential_requests\b`)
	listLimit          = regexp.MustCompile(`(?i)\blimit\s+\$(\d+)`)
	rowCount           = regexp.MustCompile(`(?i)\bcount\s*\(`)
	// The selection counts only its <=101 materialized candidates to gate the
	// expired arm. It must never count the complete matching corpus.
	boundedCount = regexp.MustCompile(`(?i)\bcount\(\*\) from pending_selected\b`)
)

type probeCall struct {
	status int
	body   []byte
	header http.Header
	lists  []probedStatement
	loads  int
	// candidates is C: the distinct candidates the call's selection selected, hidden ones
	// included, whether or not the call then loaded them.
	candidates int
	charged    int
}

type probedStatement struct {
	limit int
	rows  int64
}

// pendingPlanModes are the prepared-plan modes Page accounting measures each statement of a call
// in, each held to the budgets: auto, the default a fresh preparation runs, as the broker's first
// executions of a statement do, and the custom and generic plans auto may settle on.
var pendingPlanModes = append([]string{"auto"}, explaintest.PlanCacheModes...)

// pendingWarmups is how many executions of the prepared statement precede the warmed auto
// measurement. It reports the plan auto settles on after them and is held to no budget: it
// stands for no particular state of the broker's own pooled connections.
const pendingWarmups = 5

// pageCost is one call's Page accounting in one plan mode: S, H and T.
type pageCost struct{ selection, load, total float64 }

func (c *pageCost) charge(phase string, envelope explaintest.Envelope) {
	blocks := envelope.SharedBlocks()
	c.total += blocks
	switch phase {
	case "selection":
		c.selection += blocks
	case "load":
		c.load += blocks
	}
}

// requireWithinBudget is the predicate used by the traced calls and its boundary
// controls. Every charged statement has already passed through the shared Envelope.
func (c pageCost) requireWithinBudget(t testing.TB, label string, candidates int) {
	t.Helper()
	if candidates > probeVisible || c.selection >= 457 || c.load > float64(41*candidates) || c.total > 4597 {
		t.Errorf("%s exceeds Page accounting: S=%.0f (<457), H=%.0f (<=41*C), C=%d (<=101), T=%.0f (<=4597)",
			label, c.selection, c.load, candidates, c.total)
	}
}

// These synthetic counter envelopes test the same parser, charging and predicate
// as the route replays; they are boundary controls, not SQL performance evidence.
// C stays at two supported candidates. Outside-root execution and serialization
// accesses put each phase at its boundary; the much larger Planning is not charged.
func TestPendingPageAccountingKeepsItsApprovedBoundaries(t *testing.T) {
	t.Parallel()
	const candidates = 2
	for _, row := range []struct {
		name                            string
		selectionOutside, serialization int
		refused                         bool
	}{
		{"S456_H82_passes", 1, 2, false},
		{"S457_fails", 2, 2, true},
		{"H83_fails", 1, 3, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			selection := explaintest.ReadEnvelope(t, []byte(fmt.Sprintf(`[{"Plan":{"Node Type":"Result","Shared Hit Blocks":455,"Shared Read Blocks":0},"Execution":{"Shared Hit Blocks":%d,"Shared Read Blocks":0},"Planning":{"Shared Hit Blocks":10000,"Shared Read Blocks":0}}]`, row.selectionOutside)))
			load := explaintest.ReadEnvelope(t, []byte(fmt.Sprintf(`[{"Plan":{"Node Type":"Result","Shared Hit Blocks":80,"Shared Read Blocks":0},"Serialization":{"Format":"text","Shared Hit Blocks":%d,"Shared Read Blocks":0},"Planning":{"Shared Hit Blocks":10000,"Shared Read Blocks":0}}]`, row.serialization)))
			var cost pageCost
			cost.charge("selection", selection)
			cost.charge("load", load)
			t.Logf("synthetic boundary envelopes: C=%d S=%.0f H=%.0f T=%.0f selection=%s load=%s",
				candidates, cost.selection, cost.load, cost.total, selection.Raw, load.Raw)
			if row.refused {
				explaintest.RequireControlFails(t, "Page accounting", row.name, "an allowed phase cost from one block above its bound", selection.Plan,
					func(tb testing.TB) { cost.requireWithinBudget(tb, row.name, candidates) })
			} else {
				cost.requireWithinBudget(t, row.name, candidates)
			}
		})
	}
}

// read measures every non-transaction statement of one complete route call.
func (p *overflowProbe) read(t *testing.T, query string) probeCall {
	t.Helper()
	return p.readFor(t, testApprover, query)
}

func (p *overflowProbe) readFor(t *testing.T, approver, query string) probeCall {
	t.Helper()
	route := "GET /v1/pending?approver=" + url.QueryEscape(approver) + query
	var call probeCall
	statements := p.tracer.trace(func() { call = p.answer(t, approver, query) })
	p.account(t, route, statements, &call)
	return call
}

// answer sends approver's list with query as Dispatch relays it and answers its status, headers
// and body. Outside readFor's trace it records and measures no statement.
func (p *overflowProbe) answer(t *testing.T, approver, query string) probeCall {
	t.Helper()
	response, err := p.client.Do(p.ts.relayed(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(approver)+query, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return probeCall{status: response.StatusCode, header: response.Header.Clone(), body: body}
}

// account charges each statement of the call once, by its complete EXPLAIN envelope
// (explaintest.Envelope.SharedBlocks: the Plan root's shared accesses plus, once, each reported
// outside it, the serialization's included): S for selection, H for loading, and T for every
// non-transaction statement. C is what the selection selected, hidden candidates included, not
// what the call loaded or showed. Every statement is measured in each of pendingPlanModes, and
// once warmed, in one read-only REPEATABLE READ transaction, so all of them read one snapshot;
// the selection as EXPLAIN (ANALYZE, BUFFERS), every other statement with SERIALIZE TEXT, which
// converts the whole answer, its TOAST included.
func (p *overflowProbe) account(t *testing.T, route string, statements []tracedStatement, call *probeCall) {
	t.Helper()
	ctx := t.Context()
	replay, err := p.ts.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the replay transaction: %v", route, err)
	}
	defer replay.Rollback(context.WithoutCancel(ctx))
	costs := make([]pageCost, len(pendingPlanModes))
	var warmed pageCost
	var selected, loaded []string
	for index, statement := range statements {
		label := fmt.Sprintf("%s statement %d", route, index+1)
		if statement.err != nil || statement.rows < 0 {
			t.Fatalf("%s ended with %v, having answered %d rows", label, statement.err, statement.rows)
		}
		sql := strings.ToLower(strings.TrimSpace(statement.sql))
		if sql == "commit" || sql == "rollback" || sql == "begin" || strings.HasPrefix(sql, "begin ") {
			continue
		}
		call.charged++
		hash := sha256.Sum256([]byte(statement.sql))
		if !p.logged[hash] {
			p.logged[hash] = true
			t.Logf("statement sha256=%x:\n%s", hash, statement.sql)
		}
		t.Logf("%s: sha256=%x rows=%d arguments=%v", label, hash, statement.rows, statement.args)
		if rowCount.MatchString(boundedCount.ReplaceAllString(statement.sql, "")) {
			t.Errorf("%s counts rows outside the bounded candidate gate:\n%s", label, statement.sql)
		}
		phase, serialize := "other", "text"
		switch {
		case selectionStatement.MatchString(statement.sql):
			phase, serialize = "selection", "none"
			parameter := listLimit.FindStringSubmatch(statement.sql)
			if parameter == nil {
				t.Fatalf("%s selection has no bound:\n%s", label, statement.sql)
			}
			at, err := strconv.Atoi(parameter[1])
			if err != nil || at < 1 || at > len(statement.args) {
				t.Fatalf("%s limit parameter=%v arguments=%v", label, parameter, statement.args)
			}
			limit, err := strconv.Atoi(fmt.Sprint(statement.args[at-1]))
			if err != nil || limit < 1 || limit > probeVisible || statement.rows > int64(limit) {
				t.Errorf("%s limit=%v rows=%d; want at most %d candidates", label, statement.args[at-1], statement.rows, probeVisible)
			}
			call.lists = append(call.lists, probedStatement{limit: limit, rows: statement.rows})
			ids, rows := replaySelection(t, replay, label, statement)
			if rows != statement.rows {
				t.Errorf("%s answered the route %d rows and the replay %d; the replay would measure another selection", label, statement.rows, rows)
			}
			selected = append(selected, ids...)
		case loadStatement.MatchString(statement.sql):
			phase = "load"
			call.loads++
			if len(statement.args) != 1 {
				t.Fatalf("%s load arguments=%v, want the candidate ids alone", label, statement.args)
			}
			ids, ok := statement.args[0].([]string)
			if !ok {
				t.Fatalf("%s candidate ids=%T, want []string", label, statement.args[0])
			}
			loaded = append(loaded, ids...)
		case listStatement.MatchString(statement.sql) && !listLimit.MatchString(statement.sql):
			t.Errorf("%s ran the complete-list statement:\n%s", label, statement.sql)
		}
		measured := explaintest.Statement{SQL: statement.sql, Args: statement.args}
		for i, mode := range pendingPlanModes {
			e := explaintest.ExplainEnvelopeIn(t, ctx, replay, measured, mode, serialize, 0)
			costs[i].charge(phase, e)
			logEnvelope(t, label, phase, e)
		}
		e := explaintest.ExplainEnvelopeIn(t, ctx, replay, measured, "auto", serialize, pendingWarmups)
		warmed.charge(phase, e)
		logEnvelope(t, label+" diagnostic", phase, e)
	}
	candidates := slices.Compact(slices.Sorted(slices.Values(selected)))
	call.candidates = len(candidates)
	if loads := slices.Compact(slices.Sorted(slices.Values(loaded))); call.loads > 0 && !slices.Equal(loads, candidates) {
		t.Errorf("%s loaded the candidates %v; want exactly the %d it selected, %v", route, loads, call.candidates, candidates)
	}
	if len(call.lists) != 1 || call.loads > 1 || call.candidates == 0 && call.loads != 0 {
		t.Errorf("%s ran selections=%d loads=%d for C=%d; want one selection batch, at most one load, and none for C=0",
			route, len(call.lists), call.loads, call.candidates)
	}
	for i, mode := range pendingPlanModes {
		cost := costs[i]
		t.Logf("%s Page accounting mode=%s: C=%d S=%.0f H=%.0f T=%.0f; selections=%d loads=%d charged statements=%d",
			route, mode, call.candidates, cost.selection, cost.load, cost.total, len(call.lists), call.loads, call.charged)
		cost.requireWithinBudget(t, route+" under "+mode, call.candidates)
	}
	t.Logf("%s diagnostic, auto after %d prepared executions, held to no budget: C=%d S=%.0f H=%.0f T=%.0f",
		route, pendingWarmups, call.candidates, warmed.selection, warmed.load, warmed.total)
	if call.status == http.StatusOK {
		page := decode[wire.PendingResponse](t, call.body)
		// A zero-candidate selection emits only its readiness sentinel. Empty
		// terminal answers can also hide candidates, which still require a load.
		if call.candidates == 0 && (len(page.Pending) != 0 || page.NextAfter != nil && *page.NextAfter != "") {
			t.Errorf("%s selected no candidate but answered a nonempty page: %s", route, call.body)
		}
	}
}

// replaySelection runs the route's selection again, its own SQL and arguments, in the replay
// transaction, and answers the candidate ids it selects and the rows it answers. An empty or
// unready selection answers one row, the readiness sentinel, whose record_id is null.
func replaySelection(t *testing.T, tx pgx.Tx, label string, statement tracedStatement) ([]string, int64) {
	t.Helper()
	rows, err := tx.Query(t.Context(), statement.sql, statement.args...)
	if err != nil {
		t.Fatalf("%s: replay the selection: %v", label, err)
	}
	defer rows.Close()
	column := -1
	for i, field := range rows.FieldDescriptions() {
		if field.Name == "record_id" {
			column = i
		}
	}
	if column < 0 {
		t.Fatalf("%s: the selection answers no record_id column", label)
	}
	var ids []string
	var answered int64
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("%s: read the replayed selection: %v", label, err)
		}
		answered++
		switch id := values[column].(type) {
		case nil: // The readiness sentinel is not a candidate.
		case string:
			ids = append(ids, id)
		default:
			t.Fatalf("%s: record_id=%T, want text or the null readiness sentinel", label, id)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: replay the selection: %v", label, err)
	}
	return ids, answered
}

// logEnvelope reports one measured statement: its Plan-root count, what it charged outside the
// root, the two together, its planning apart, its serialization format and its whole envelope.
// Requested mode and cumulative observed plan-use counters describe only this replay,
// including its warmups, not the original HTTP request's prepared-plan choice.
func logEnvelope(t *testing.T, label, phase string, e explaintest.Envelope) {
	t.Helper()
	format := e.SerializationFormat
	if format == "" {
		format = "none"
	}
	planUse := "unobserved"
	if e.PreparedPlanUse != nil {
		planUse = fmt.Sprintf("generic_plans=%d custom_plans=%d execution_ordinal=%d",
			e.PreparedPlanUse.GenericPlans, e.PreparedPlanUse.CustomPlans, e.Warmups+1)
	}
	t.Logf("%s %s requested_mode=%s warmups=%d plan_use=%s serialization=%s root=%.0f outside_root=%.0f charged=%.0f planning=%.0f envelope=%s",
		label, phase, e.Mode, e.Warmups, planUse, format, e.Root.SharedBlocks(), e.OutsideRoot.SharedBlocks(), e.SharedBlocks(), e.Planning.SharedBlocks(), e.Raw)
}

// serve points the broker's Dispatch at stand until the subtest t ends, and back at p.priv then.
func (p *overflowProbe) serve(t *testing.T, stand *projectaccesstest.Server) {
	t.Helper()
	p.access.Serve(stand)
	t.Cleanup(func() { p.access.Serve(p.priv) })
}

// requireOverflow checks the refusal, not the number of visible rows in a batch: hidden
// candidates can require paging even when the complete visible list is short. The refused batch
// is full, C=101 from one selection limited to 101, and its refusal needs no payload and no
// visibility answer, so the call loads none of it.
func (p *overflowProbe) requireOverflow(t *testing.T, query string, call probeCall) {
	t.Helper()
	requirePagingRequiredAnswer(t, testApprover, query, call.status, call.body)
	if len(call.lists) != 1 || call.lists[0].limit != probeVisible || call.lists[0].rows != probeVisible || call.candidates != probeVisible || call.loads != 0 {
		t.Errorf("unmarked %q selections=%+v C=%d loads=%d; want one batch limited to 101 that selected 101 candidates, and no load",
			query, call.lists, call.candidates, call.loads)
	}
}

// The million-grant fixture is shared by sequential subtests because records are
// append-only. complete_at_most_100 runs first; hidden_over_100 adds only hidden
// candidates, leaving at most 100 visible. Later cases append newer candidates
// and restore Dispatch after each swap. Every unmarked call selects one batch:
// fewer than 101 candidates is complete, otherwise it requires explicit paging.
// Never run this history-backed test on a developer pod's small PostgreSQL.
func TestUnmarkedPendingOverflowUsesOnlyTheBoundedProbe(t *testing.T) {
	t.Parallel()
	probe, base := newPendingProbe(t, requests.MaxPendingPage)
	ts := probe.ts

	t.Run("complete_at_most_100", func(t *testing.T) {
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			requireCompleteAnswer(t, testApprover, query, call.status, call.body, base)
			if len(call.lists) != 1 || call.lists[0].limit != probeVisible || call.lists[0].rows > requests.MaxPendingPage {
				t.Errorf("unmarked %q ran list statements %+v; want exactly one, of limit %d, answering at most %d candidates", query, call.lists, probeVisible, requests.MaxPendingPage)
			}
		}
	})
	t.Run("hidden_over_100", func(t *testing.T) {
		asked := ts.askPrivate(t, "probe-short-hidden", "DEEL_API_KEY")
		storetest.ClonePendingRecords(t, ts.Store, *asked.RecordID, probeHidden)
		probe.serve(t, projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: hiddenInsider},
		}, nil))
		for _, query := range pendingStateShapes {
			probe.requireOverflow(t, query, probe.read(t, query))
			if got := traversePending(t, ts, "&limit=100"+query, len(base), 100); !slices.Equal(got, base) {
				t.Fatalf("explicit traversal = %v, want exactly the %d visible records %v", got, len(base), base)
			}
		}
	})
	t.Run("all_visible", func(t *testing.T) {
		// The 101 newest records are visible ones, newer than every candidate an
		// earlier subtest added, so the one batch the probe selects holds no other.
		visible := corpusOnBox(t, ts, "probe-all-visible", probeVisible)
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call)
			// Every record of that batch is visible: the first explicit page holds its
			// first 100, and the page after it starts at its 101st rather than past it.
			first := pendingPage(t, ts, "&limit=100"+query)
			if !slices.Equal(pendingIDs(first.Pending), visible[:requests.MaxPendingPage]) || first.NextAfter == nil || *first.NextAfter == "" {
				t.Fatalf("explicit first page %q = %+v, want the newest 100 visible records and a continuation", query, first)
			}
			next := pendingPage(t, ts, "&limit=100"+query+"&after="+url.QueryEscape(*first.NextAfter))
			if len(next.Pending) == 0 || next.Pending[0].RecordID != visible[requests.MaxPendingPage] {
				t.Fatalf("explicit second page %q = %+v, want it to start at the 101st visible record %s", query, next, visible[requests.MaxPendingPage])
			}
		}
	})
	t.Run("private_project", func(t *testing.T) {
		corpusOnBox(t, ts, "probe-private-visible", probeVisible)
		asked := ts.askPrivate(t, "probe-private-hidden", "DEEL_API_KEY")
		storetest.ClonePendingRecords(t, ts.Store, *asked.RecordID, probeHidden)
		// PRIV becomes private to hiddenInsider, whose list does not name testApprover.
		probe.serve(t, projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: hiddenInsider},
		}, nil))
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call)
		}
	})
	t.Run("responsible_person", func(t *testing.T) {
		corpusOnBox(t, ts, "probe-responsible-visible", probeVisible)
		session, key := ts.newSessionEnrollment(t, "session-probe-responsible-"+t.Name(), hiddenInsider)
		asked := ts.ask(t, key, session, "SHARED_KEY")
		if asked.State != "pending" || asked.RecordID == nil || string(asked.Approver) != approverJSON(record.AnyoneApprover) {
			t.Fatalf("POST /v1/requests SHARED_KEY for %s = %+v; want it pending on %s", hiddenInsider, asked, record.AnyoneApprover)
		}
		storetest.ClonePendingRecords(t, ts.Store, *asked.RecordID, probeHidden)
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call)
		}
	})
	t.Run("restricted_member", func(t *testing.T) {
		login, _ := ts.pendingMachineLogin(t, testApprover, "probe-restricted.example")
		storetest.ClonePendingRecords(t, ts.Store, login, probeVisible)
		corpusOnBox(t, ts, "probe-restricted-hidden", probeHidden)
		probe.serve(t, projectaccesstest.NewServer(t, nil, map[string]string{testApprover: projectaccess.MemberRestricted}))
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call)
		}
	})
	t.Run("unverifiable", func(t *testing.T) {
		corpusOnBox(t, ts, "probe-unverifiable-visible", probeVisible)
		if _, err := ts.Store.Pool.Exec(t.Context(), `insert into credential_requests (id,body,kind,approver,expires_at,created_at)
			select lpad(i::text,64,'0'),'unverifiable','launcher_credential',$1,now()+interval '1 hour',now()
			from generate_series(1,$2::int) i`, testApprover, probeHidden); err != nil {
			t.Fatal(err)
		}
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call)
		}
	})
	t.Run("judge_and_dismissed", func(t *testing.T) {
		pending := corpusOnBox(t, ts, "probe-judge-pending", probeVisible)
		expired := corpusOnBox(t, ts, "probe-judge-expired", probeVisible)
		dismissed := corpusOnBox(t, ts, "probe-judge-dismissed", probeHidden)
		held := corpusOnBox(t, ts, "probe-judge-held", probeHidden)
		for _, step := range []struct {
			sql  string
			args []any
		}{
			// Past their deadline, and the newer of the two sets dismissed by testApprover.
			{`update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, []any{slices.Concat(expired, dismissed)}},
			{`insert into credential_request_dismissals (record_id,dismissed_by) select unnest($1::text[]),$2`, []any{dismissed, testApprover}},
			// Held by the model judge for the next hour, as its hold writes judge_until.
			{`update requests set judge_until=now()+interval '1 hour' where record_id=any($1::text[])`, []any{held}},
		} {
			if _, err := ts.Store.Pool.Exec(t.Context(), step.sql, step.args...); err != nil {
				t.Fatalf("%s: %v", step.sql, err)
			}
		}
		for _, c := range []struct {
			query string
			want  []string
		}{
			// With no state, a record past its deadline is listed until the sweep ends it,
			// dismissed or not; the held records, newer, are left out.
			{"", dismissed},
			// The pending first, where a held record is neither pending nor expired.
			{"&state=pending&state=expired", pending},
			// The dismissed records, newer, are left out.
			{"&state=expired", expired},
		} {
			call := probe.read(t, c.query)
			probe.requireOverflow(t, c.query, call)
			page := pendingPage(t, ts, "&limit=100"+c.query)
			if !slices.Equal(pendingIDs(page.Pending), c.want[:100]) || page.NextAfter == nil || *page.NextAfter == "" {
				t.Fatalf("explicit filtered page = %+v, want its newest 100 records and a continuation", page)
			}
			if len(call.lists) != 1 {
				t.Errorf("unmarked %q ran %d list statements; want one, since the statement's own filters keep the held and the dismissed records out of its candidates", c.query, len(call.lists))
			}
		}
	})
}

// TestExplicitPendingCallsStayWithinTheirBudgets measures complete HTTP calls on the
// million-grant history. Both shapes traverse 250 newer visible records, 151 hidden
// candidates and 51 older expired visible records. One batch per call must produce
// at least one short or empty nonterminal page without losing later visible rows.
//
// Each page continues from the cursor the page before it answered, and is held to its own slice
// of the fixture, so a page means something only after every page before it passed. Once a page
// fails, it stays failed, and each later page of that shape is reported NOT RUN: a skipped subtest
// of its name, which sends no request. The shape then fails as a traversal it did not complete,
// rather than comparing the records it read with the whole answer. The other shape still starts
// from the first page. Never run this history-backed test on a developer pod's small PostgreSQL.
func TestExplicitPendingCallsStayWithinTheirBudgets(t *testing.T) {
	t.Parallel()
	probe, older := newPendingProbe(t, 51)
	ts := probe.ts
	hidden := ts.askPrivate(t, "explicit-hidden", "DEEL_API_KEY")
	storetest.ClonePendingRecords(t, ts.Store, *hidden.RecordID, probeHidden)
	newer := corpusOnBox(t, ts, "explicit-visible", 250)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, older); err != nil {
		t.Fatal(err)
	}
	probe.access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: hiddenInsider},
	}, nil))
	want := slices.Concat(newer, older)
	for _, shape := range []struct {
		name   string
		query  string
		states requests.PendingStates
	}{
		{"no_state", pendingStateShapes[0], requests.PendingStates{}},
		{"pending_and_expired", pendingStateShapes[1], requests.PendingStates{Pending: true, Expired: true}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			complete, err := ts.machine.PendingForApprover(t.Context(), testApprover, shape.states)
			if err != nil {
				t.Fatal(err)
			}
			// The complete reader has no id tie-breaker; impose the page's unique order.
			slices.SortFunc(complete, func(a, b requests.PendingSummary) int {
				if shape.states != (requests.PendingStates{}) && (a.State == "expired") != (b.State == "expired") {
					if a.State == "expired" {
						return 1
					}
					return -1
				}
				if order := b.RequestedAt.Compare(a.RequestedAt); order != 0 {
					return order
				}
				return strings.Compare(b.RecordID, a.RecordID)
			})
			oracle := make([]string, len(complete))
			for i, row := range complete {
				oracle[i] = row.RecordID
			}
			if !slices.Equal(oracle, want) {
				t.Fatalf("complete frozen fixture = %v, want %v", oracle, want)
			}
			var got []string
			after := ""
			// failed names the first page that failed; every page after it is NOT RUN.
			failed := ""
			shortNonterminal := false
			// Even an entirely hidden page consumes candidates; allow one terminal call.
			maxPages := (len(want)+probeHidden+requests.MaxPendingPage-1)/requests.MaxPendingPage + 1
			for pageIndex := range maxPages {
				name := fmt.Sprintf("page_%02d", pageIndex+1)
				if failed != "" {
					t.Run(name, func(t *testing.T) {
						t.Skipf("NOT RUN: the %s page failed, so no page that passed answered the cursor this page continues from", failed)
					})
					continue
				}
				if !t.Run(name, func(t *testing.T) {
					query := "&limit=100" + shape.query + "&after=" + url.QueryEscape(after)
					call := probe.read(t, query)
					if call.status != http.StatusOK {
						t.Fatalf("explicit %q = %d %s, want 200", query, call.status, call.body)
					}
					page := decode[wire.PendingResponse](t, call.body)
					start := len(got)
					end := start + len(page.Pending)
					ids := pendingIDs(page.Pending)
					if len(ids) > requests.MaxPendingPage || end > len(oracle) || !slices.Equal(ids, oracle[start:end]) || page.NextAfter == nil {
						t.Fatalf("explicit %q = %s, want the next at most 100 oracle records and a string next_after", query, call.body)
					}
					if *page.NextAfter != "" && len(ids) < requests.MaxPendingPage {
						shortNonterminal = true
					}
					if *page.NextAfter != "" && *page.NextAfter == after {
						t.Fatalf("explicit %q repeated its continuation %q", query, after)
					}
					after = *page.NextAfter
					if after == "" && end != len(oracle) {
						t.Fatalf("explicit %q terminated at %d of %d records", query, end, len(oracle))
					}
					got = append(got, ids...)
				}) {
					failed = name
				}
				if failed == "" && after == "" {
					break
				}
			}
			if failed != "" {
				t.Fatalf("explicit traversal stopped at its failed %s page, having read %d of %d records; the pages after it did not run", failed, len(got), len(oracle))
			}
			if after != "" {
				t.Fatalf("explicit traversal did not terminate within %d pages", maxPages)
			}
			if !shortNonterminal {
				t.Error("explicit traversal had no short or empty nonterminal page over its hidden candidates")
			}
			if !slices.Equal(got, oracle) {
				t.Fatalf("explicit traversal = %v, want complete frozen answer %v without omissions or duplicates", got, oracle)
			}
		})
	}
}
