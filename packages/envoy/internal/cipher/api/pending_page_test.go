package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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

// traversePending follows testApprover's explicit pages of query from the first, failing t on a
// page of more than maxPage records, one with no string next_after, or a traversal that stops
// progressing before count, and answers each record id in the order the pages hold them.
func traversePending(t *testing.T, ts *testServer, query string, count, maxPage int) []string {
	t.Helper()
	got := []string{}
	after := ""
	for {
		page := pendingPage(t, ts, query+"&after="+url.QueryEscape(after))
		if page.NextAfter == nil || len(page.Pending) > maxPage {
			t.Fatalf("explicit page %q = %+v, want at most %d records and a string next_after", query, page, maxPage)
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
		// Unmarked, a failed visibility read leaves rows out rather than failing the call, and the
		// batch still selects 101 candidates, so the call is still refused, never answered short.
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

func TestAnUnreadyPendingGenerationAnswersLegacyComplete(t *testing.T) {
	t.Parallel()
	t.Run("unready_generation_answers_legacy_complete", func(t *testing.T) {
		ts := newTestServer(t)
		want := pendingCorpus(t, ts, 251)
		logged := &logtest.Recorder{}
		ts.machine.Log = slog.New(logged)
		// A new derivation has no committed marker yet, and its anchors must not
		// be read until the explicit phase reconciles them.
		if _, err := ts.Store.Pool.Exec(t.Context(), `create or replace function pending_membership_version() returns bigint language sql immutable as 'select 2::bigint';
			update pending_memberships set stored_pending=null,computed=false`); err != nil {
			t.Fatal(err)
		}
		page := pendingPage(t, ts, "&limit=100")
		got := pendingIDs(page.Pending)
		slices.Sort(got)
		sortedWant := slices.Sorted(slices.Values(want))
		if page.NextAfter != nil || !slices.Equal(got, sortedWant) {
			t.Fatalf("unready generation must answer legacy complete without next_after: rows=%d next_after=%v", len(page.Pending), page.NextAfter)
		}
		records := logged.Records()
		if len(records) != 1 || records[0].Level != slog.LevelWarn {
			t.Fatalf("unready fallback WARN records=%v; want one WARN naming generation 2", records)
		}
		attrs := map[string]any{}
		records[0].Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
		if attrs["generation"] != int64(2) || len(attrs) != 1 {
			t.Fatalf("unready fallback WARN attributes=%v; want only generation=2", attrs)
		}
		scrape := httptest.NewRecorder()
		ts.registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		const sample = "broker_pending_generation_unready_total{generation=\"2\"} 1\n"
		if !strings.Contains(scrape.Body.String(), sample) {
			t.Fatalf("unready fallback metric missing %q:\n%s", sample, scrape.Body.String())
		}
		report, err := ts.Store.MigrateAll(t.Context())
		if err != nil || !report.Ready || report.Generation != 2 {
			t.Fatalf("initialization report=%+v error=%v", report, err)
		}
		ready := pendingPage(t, ts, "&limit=100")
		if !slices.Equal(pendingIDs(ready.Pending), want[:100]) || ready.NextAfter == nil || *ready.NextAfter == "" {
			t.Fatalf("same server did not activate on the first ready call: %+v", ready)
		}
		if len(logged.Records()) != 1 {
			t.Fatal("ready page logged another fallback")
		}
		after := httptest.NewRecorder()
		ts.registry.Handler().ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if !strings.Contains(after.Body.String(), sample) {
			t.Fatalf("ready page changed the fallback count:\n%s", after.Body.String())
		}
	})
}

// probeVisible is one more than a page: the limit of the probe's first list statement, the page
// and its one lookahead, and how many records each subtest of
// TestUnmarkedPendingOverflowUsesOnlyTheBoundedProbe that overflows keeps visible to testApprover;
// probeHidden is how many newer candidates a subtest adds that the probe must read past, more than
// one batch of them.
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
	// logged holds the sha256 of each statement whose SQL text the test has logged, so the log
	// prints each statement's text once and its hash at each run of it.
	logged map[[sha256.Size]byte]bool
}

// newPendingProbe seeds the shared bulk history once on its broker's disposable database.
// The returned visible records precede the history and are in unique page order.
func newPendingProbe(t *testing.T, count int) (*overflowProbe, []string) {
	t.Helper()
	tracer := &pendingProbeTracer{}
	ts, access := hiddenServer(t, func(d *api.Deps) {
		traced, err := store.Open(t.Context(), d.Machine.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tracer })
		if err != nil {
			t.Fatalf("open a traced store on the test database: %v", err)
		}
		t.Cleanup(traced.Close)
		d.Machine.Store = traced
	})
	probe := &overflowProbe{ts: ts, access: access, priv: privDispatch(t), tracer: tracer, logged: map[[sha256.Size]byte]bool{}}
	access.Serve(probe.priv)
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

// listStatement matches a statement that reads credential_requests, the table the pending list
// reads its candidates from.
var listStatement = regexp.MustCompile(`(?i)\b(from|join)\s+credential_requests\b`)

// listLimit matches the limit parameter a bounded list statement ends with, and captures its
// number. The complete list's statement has none.
var listLimit = regexp.MustCompile(`(?i)\blimit\s+\$(\d+)\s*$`)

// rowCount matches a statement that counts rows.
var rowCount = regexp.MustCompile(`(?i)\bcount\s*\(`)

// probeCall is one GET /v1/pending of testApprover's list as overflowProbe traced it:
// the answer's status and body, and the list statements it ran, in the order they started.
type probeCall struct {
	status int
	body   []byte
	lists  []probedStatement
}

// probedStatement is one list statement of a probeCall: the value of its limit parameter and the
// candidate rows it answered.
type probedStatement struct {
	limit int
	rows  int64
}

// read sends GET /v1/pending for testApprover with query, traced, and runs EXPLAIN
// (ANALYZE, BUFFERS) of every statement it ran, the same SQL with the same arguments
// on the same database. It logs each one's sha256, its plan, its rows and the shared hit and read
// blocks of its top plan node, and their total over the call. Each statement and the call total
// must read fewer than 50 blocks. Every list statement must carry a limit of at most the page
// and its one lookahead and answer no more rows than that limit; no statement may count rows.
func (p *overflowProbe) read(t *testing.T, query string) probeCall {
	t.Helper()
	route := "GET /v1/pending?approver=" + testApprover + query
	var call probeCall
	statements := p.tracer.trace(func() { call.status, call.body = pendingAnswer(t, p.ts, testApprover, query) })
	total := 0.0
	for index, statement := range statements {
		label := fmt.Sprintf("%s statement %d", route, index+1)
		if statement.err != nil || statement.rows < 0 {
			t.Fatalf("%s ended with %v, having answered %d rows", label, statement.err, statement.rows)
		}
		hash := sha256.Sum256([]byte(statement.sql))
		if !p.logged[hash] {
			p.logged[hash] = true
			t.Logf("statement sha256=%x:\n%s", hash, statement.sql)
		}
		plan := explaintest.AnalyzedPlanUnder(t, t.Context(), p.ts.Store.Pool, statement.sql, nil, statement.args...)
		top := explaintest.Nodes(t, plan)[0]
		blocks := top.SharedHitBlocks + top.SharedReadBlocks
		total += blocks
		t.Logf("%s: sha256=%x rows=%d blocks=%.0f arguments=%v", label, hash, statement.rows, blocks, statement.args)
		explaintest.LogPlan(t, label, plan)
		t.Logf("%s raw EXPLAIN=%s", label, plan)
		if blocks >= 50 {
			t.Errorf("%s read %.0f shared hit+read blocks at its top plan node, want fewer than 50", label, blocks)
		}
		if rowCount.MatchString(statement.sql) {
			t.Errorf("%s ran a statement that counts rows, where the page fill stops at its bounded visible lookahead:\n%s", route, statement.sql)
		}
		if !listStatement.MatchString(statement.sql) {
			continue
		}
		parameter := listLimit.FindStringSubmatch(statement.sql)
		if parameter == nil {
			t.Fatalf("%s has no limit parameter: it is the complete list's statement, where the route may run only the bounded page fill:\n%s", label, statement.sql)
		}
		at, err := strconv.Atoi(parameter[1])
		if err != nil || at < 1 || at > len(statement.args) {
			t.Fatalf("%s's limit is $%s of its %d arguments", label, parameter[1], len(statement.args))
		}
		limit, err := strconv.Atoi(fmt.Sprint(statement.args[at-1]))
		if err != nil {
			t.Fatalf("%s's limit argument is %T %v, want a whole number", label, statement.args[at-1], statement.args[at-1])
		}
		if limit > probeVisible || statement.rows > int64(limit) {
			t.Errorf("%s has limit %d and answered %d candidates; want a limit of at most %d, the page and its one lookahead, and no more candidates than its limit", label, limit, statement.rows, probeVisible)
		}
		t.Logf("%s list limit=%d candidates=%d", label, limit, statement.rows)
		call.lists = append(call.lists, probedStatement{limit: limit, rows: statement.rows})
	}
	t.Logf("%s ran %d statements (%d list statements), whose top plan nodes read %.0f shared hit+read blocks in all", route, len(statements), len(call.lists), total)
	if total >= 50 {
		t.Errorf("%s read %.0f shared hit+read blocks across all %d statements, want fewer than 50 for the call", route, total, len(statements))
	}
	return call
}

// serve points the broker's Dispatch at stand until the subtest t ends, and back at p.priv then.
func (p *overflowProbe) serve(t *testing.T, stand *projectaccesstest.Server) {
	t.Helper()
	p.access.Serve(stand)
	t.Cleanup(func() { p.access.Serve(p.priv) })
}

// requireOverflow fails t unless call, the unmarked list with query, is refused 409
// PENDING_PAGING_REQUIRED with no pending member, and the explicit first page of the same query
// holds the first 100 of want, in page order, with a continuation: the refusal is of more than 100
// visible records, and the newest of them are the ones the subtest kept visible.
func (p *overflowProbe) requireOverflow(t *testing.T, query string, call probeCall, want []string) {
	t.Helper()
	requirePagingRequiredAnswer(t, testApprover, query, call.status, call.body)
	page := pendingPage(t, p.ts, "&limit=100"+query)
	if got := pendingIDs(page.Pending); !slices.Equal(got, want[:requests.MaxPendingPage]) || page.NextAfter == nil || *page.NextAfter == "" {
		t.Fatalf("explicit first page %q = %d records %v, next_after %v; want the 100 newest visible records %v and a continuation",
			query, len(got), got, page.NextAfter, want[:requests.MaxPendingPage])
	}
}

// requireReadPast fails t unless call ran more than one list statement: hidden candidates
// made the pending route continue its fill to find its visible records.
func requireReadPast(t *testing.T, query string, call probeCall) {
	t.Helper()
	if len(call.lists) < 2 {
		t.Errorf("pending %q ran %d list statements; want more than one, reading past %d hidden candidates", query, len(call.lists), probeHidden)
	}
}

// TestUnmarkedPendingOverflowUsesOnlyTheBoundedProbe: on the bulk history
// (storetest.SeedBulkHistory), which gives testApprover 100,000 decided records behind the
// records it waits on, GET /v1/pending with no limit reads its answer by the bounded probe alone:
// the complete list where at most 100 records are visible, and 409 PENDING_PAGING_REQUIRED where
// more are. The broker's store is traced (pendingProbeTracer), and every statement the route ran
// is explained with the arguments it ran with, on the same database: each one's top plan node
// and their sum over the call read fewer than 50 shared blocks, whatever the answer. Each list
// statement carries a limit of at most 101 and answers no more rows than its limit; no statement
// reads the complete list or counts rows.
//
// complete_at_most_100 reads testApprover's 100 records, all visible, with one list statement of
// limit 101 that answers them alone, so it reads on through the decided history to the end of the
// approver's records. all_visible adds one newer visible record and reads 101, with one list
// statement of limit 101. Each other subtest asks for records newer than everything before it,
// 101 that stay visible and then newer candidates the probe must get past: a private project's
// requests the reader may not see (private_project), shared requests whose responsible person is
// someone else, who may see them (responsible_person), secret requests while Dispatch calls the
// reader a restricted member, whose own machine logins stay listed (restricted_member), bodies
// that do not verify (unverifiable), and requests the model judge holds and expired records
// somebody dismissed, which the statement's own filters leave out, so one list statement serves
// (judge_and_dismissed). A credential request is never deleted (the table's append-only trigger),
// so each subtest's records stay behind it. The subtests disturb each other nowhere all the same:
// each one after complete_at_most_100 stops at visible records newer than every earlier
// subtest's, and each subtest that swaps Dispatch's answers swaps them back. So
// complete_at_most_100, which reads every record of testApprover's, runs first, all_visible second,
// and the subtests run in sequence on one database, whose million-row history is seeded once.
// Never run it on a developer pod's small PostgreSQL.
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
	t.Run("all_visible", func(t *testing.T) {
		want := append(corpusOnBox(t, ts, "probe-all-visible", 1), base...)
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call, want)
			if len(call.lists) != 1 || call.lists[0].limit != probeVisible || call.lists[0].rows > probeVisible {
				t.Errorf("unmarked %q ran list statements %+v; want exactly one, of limit %d, answering at most %d candidates", query, call.lists, probeVisible, probeVisible)
			}
		}
	})
	t.Run("private_project", func(t *testing.T) {
		want := corpusOnBox(t, ts, "probe-private-visible", probeVisible)
		asked := ts.askPrivate(t, "probe-private-hidden", "DEEL_API_KEY")
		storetest.ClonePendingRecords(t, ts.Store, *asked.RecordID, probeHidden)
		// PRIV becomes private to hiddenInsider, whose list does not name testApprover.
		probe.serve(t, projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: hiddenInsider},
		}, nil))
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call, want)
			requireReadPast(t, query, call)
		}
	})
	t.Run("responsible_person", func(t *testing.T) {
		want := corpusOnBox(t, ts, "probe-responsible-visible", probeVisible)
		session, key := ts.newSessionEnrollment(t, "session-probe-responsible-"+t.Name(), hiddenInsider)
		asked := ts.ask(t, key, session, "SHARED_KEY")
		if asked.State != "pending" || asked.RecordID == nil || string(asked.Approver) != approverJSON(record.AnyoneApprover) {
			t.Fatalf("POST /v1/requests SHARED_KEY for %s = %+v; want it pending on %s", hiddenInsider, asked, record.AnyoneApprover)
		}
		storetest.ClonePendingRecords(t, ts.Store, *asked.RecordID, probeHidden)
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call, want)
			requireReadPast(t, query, call)
		}
	})
	t.Run("restricted_member", func(t *testing.T) {
		login, _ := ts.pendingMachineLogin(t, testApprover, "probe-restricted.example")
		want := storetest.ClonePendingRecords(t, ts.Store, login, probeVisible)
		corpusOnBox(t, ts, "probe-restricted-hidden", probeHidden)
		probe.serve(t, projectaccesstest.NewServer(t, nil, map[string]string{testApprover: projectaccess.MemberRestricted}))
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call, want)
			requireReadPast(t, query, call)
		}
	})
	t.Run("unverifiable", func(t *testing.T) {
		want := corpusOnBox(t, ts, "probe-unverifiable-visible", probeVisible)
		if _, err := ts.Store.Pool.Exec(t.Context(), `insert into credential_requests (id,body,kind,approver,expires_at,created_at)
			select lpad(i::text,64,'0'),'unverifiable','launcher_credential',$1,now()+interval '1 hour',now()
			from generate_series(1,$2::int) i`, testApprover, probeHidden); err != nil {
			t.Fatal(err)
		}
		for _, query := range pendingStateShapes {
			call := probe.read(t, query)
			probe.requireOverflow(t, query, call, want)
			requireReadPast(t, query, call)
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
			probe.requireOverflow(t, c.query, call, c.want)
			if len(call.lists) != 1 {
				t.Errorf("unmarked %q ran %d list statements; want one, since the statement's own filters keep the held and the dismissed records out of its candidates", c.query, len(call.lists))
			}
		}
	})
}

// TestExplicitPendingCallsReadFewerThanFiftyBlocks measures complete HTTP calls on the shared
// million-grant history, not just their individual list statements. Both SQL shapes traverse
// the same frozen fixture: 250 newer visible records, 151 hidden candidates, then 51 visible
// expired records. The third page must continue past the hidden candidates.
//
// Each page continues from the cursor the page before it answered, and is held to its own slice
// of the fixture, so a page means something only after every page before it passed. Once a page
// fails, it stays failed, and each later page of that shape is reported NOT RUN: a skipped subtest
// of its name, which sends no request. The shape then fails as a traversal it did not complete,
// rather than comparing the records it read with the whole answer. The other shape still starts
// from the first page. Never run this history-backed test on a developer pod's small PostgreSQL.
func TestExplicitPendingCallsReadFewerThanFiftyBlocks(t *testing.T) {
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
			for pageIndex, name := range []string{"first", "continuation", "hidden_continuation", "terminal"} {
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
					start := pageIndex * requests.MaxPendingPage
					end := min(start+requests.MaxPendingPage, len(want))
					ids := pendingIDs(page.Pending)
					if !slices.Equal(ids, want[start:end]) || page.NextAfter == nil {
						t.Fatalf("explicit %q = %s, want ids %v and a string next_after", query, call.body, want[start:end])
					}
					if len(call.lists) == 0 {
						t.Fatal("explicit call ran no traced list statement")
					}
					if name == "hidden_continuation" {
						requireReadPast(t, query, call)
					}
					after = *page.NextAfter
					if (after == "") != (end == len(want)) {
						t.Fatalf("explicit %q next_after = %q at %d of %d records", query, after, end, len(want))
					}
					got = append(got, ids...)
				}) {
					failed = name
				}
			}
			if failed != "" {
				t.Fatalf("explicit traversal stopped at its failed %s page, having read %d of %d records; the pages after it did not run", failed, len(got), len(oracle))
			}
			if !slices.Equal(got, oracle) {
				t.Fatalf("explicit traversal = %v, want complete frozen answer %v without omissions or duplicates", got, oracle)
			}
		})
	}
}
