package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

func pendingCorpus(t *testing.T, ts *testServer, count int) []string {
	t.Helper()
	if count == 0 {
		return []string{}
	}
	_, first, _ := ts.secretRequestOnBox(t, "pending-pages")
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
	_, listed := decode[map[string]json.RawMessage](t, body)["pending"]
	if status != http.StatusConflict || decode[wireError](t, body).Code != "PENDING_PAGING_REQUIRED" || listed {
		t.Fatalf("unmarked %q for %s = %d %s, want 409 PENDING_PAGING_REQUIRED and no pending member", query, approver, status, body)
	}
}

// traversePending follows testApprover's explicit pages of query from the first, failing t on a
// page of more than 100 records, one with no string next_after, or a traversal that stops
// progressing before count, and answers each record id in the order the pages hold them.
func traversePending(t *testing.T, ts *testServer, query string, count int) []string {
	t.Helper()
	got := []string{}
	after := ""
	for {
		page := pendingPage(t, ts, query+"&after="+url.QueryEscape(after))
		if page.NextAfter == nil || len(page.Pending) > 100 {
			t.Fatalf("explicit page %q = %+v, want at most 100 records and a string next_after", query, page)
		}
		got = append(got, pendingIDs(page.Pending)...)
		after = *page.NextAfter
		if after == "" {
			return got
		}
		if len(page.Pending) == 0 || len(got) > count {
			t.Fatalf("non-progressing traversal of %q: %d of %d", query, len(got), count)
		}
	}
}

func pendingPage(t *testing.T, ts *testServer, query string) wire.PendingResponse {
	t.Helper()
	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(testApprover)+query, nil)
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
				var got []string
				after := ""
				for {
					page := pendingPage(t, ts, "&limit="+limit+"&after="+url.QueryEscape(after))
					if page.NextAfter == nil || len(page.Pending) > pageLimit {
						t.Fatalf("explicit page = %+v, requested limit %d", page, pageLimit)
					}
					got = append(got, pendingIDs(page.Pending)...)
					after = *page.NextAfter
					if after == "" {
						break
					}
					if len(page.Pending) == 0 || len(got) > count {
						t.Fatalf("non-progressing traversal: %d of %d", len(got), count)
					}
				}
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
					if got := traversePending(t, ts, "&limit="+limit+states, count); !slices.Equal(got, want) {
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
	t.Run("unmarked_list_of_at_most_one_hundred_is_complete", func(t *testing.T) {
		small := newTestServer(t)
		want := pendingCorpus(t, small, 100)
		for _, query := range pendingStateShapes {
			requireCompleteUnmarked(t, small, testApprover, query, want)
		}
	})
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
	// Invalid signatures sort before the visible records. They must not turn the
	// first candidate batch into a short or falsely terminal visible page.
	if _, err := ts.Store.Pool.Exec(t.Context(), `insert into credential_requests (id,body,kind,approver,expires_at,created_at)
		select lpad(i::text,64,'0'),'unverifiable','launcher_credential',$1,now()+interval '1 hour',now()+interval '1 minute'
		from generate_series(1,151) i`, testApprover); err != nil {
		t.Fatal(err)
	}
	page := pendingPage(t, ts, "&limit=100")
	if !slices.Equal(pendingIDs(page.Pending), want[:100]) || page.NextAfter == nil || *page.NextAfter == "" {
		t.Fatalf("unverifiable candidates truncated page: %+v", page)
	}
	t.Run("hidden_candidates_fill_and_visibility_failures_refuse", func(t *testing.T) {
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
		if !slices.Equal(pendingIDs(page.Pending), publicIDs) || page.NextAfter == nil || *page.NextAfter != "" {
			t.Fatalf("hidden candidates gave a false terminal page: %+v", page)
		}
		for _, id := range pendingIDs(page.Pending) {
			if slices.Contains(hiddenIDs, id) {
				t.Fatalf("hidden record %s leaked", id)
			}
		}
		// Unmarked, the 151 hidden candidates count for nothing: the 100 visible are the whole list.
		requireCompleteUnmarked(t, private, testApprover, "", publicIDs)
		access.Serve(projectsDownDispatch(t))
		status, body := private.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover+"&limit=100", nil)
		if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
			t.Fatalf("visibility failure became a terminal page: %d %s", status, body)
		}
		status, body = pendingAnswer(t, private, testApprover, "")
		if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
			t.Fatalf("visibility failure became a complete unmarked answer: %d %s", status, body)
		}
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
		body, err := dispatchcipher.New(front.URL, file).Pending(context.Background(), testApprover)
		front.Close()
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
}
