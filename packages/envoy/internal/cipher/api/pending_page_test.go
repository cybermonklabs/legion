package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	"github.com/sjawhar/envoy/internal/logtest"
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

func TestExplicitPendingPagesAndLegacyResponseRemainComplete(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	// Two real requests, the older one first, give the corpus two creation times.
	// Each clone is inserted with its original's created_at, so each group keeps
	// its timestamp ties while the primary order across the groups is observable.
	older := pendingCorpus(t, ts, 125)
	_, newerFirst, _ := ts.secretRequestOnBox(t, "pending-pages-newer")
	want := append(storetest.ClonePendingRecords(t, ts.Store, newerFirst, 126), older...)
	var groups []int64
	if err := ts.Store.Pool.QueryRow(t.Context(), `select array_agg(n order by created_at desc) from (
		select created_at, count(*) as n from credential_requests where id=any($1::text[]) group by created_at) g`, want).Scan(&groups); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(groups, []int64{126, 125}) {
		t.Fatalf("legacy fixture timestamp groups, newest first = %v, want [126 125]", groups)
	}
	slices.Sort(want)
	for _, states := range []requests.PendingStates{{}, {Pending: true, Expired: true}} {
		rows, err := ts.machine.PendingForApprover(t.Context(), testApprover, states)
		if err != nil || len(rows) != 251 {
			t.Fatalf("complete in-process list = %d, %v", len(rows), err)
		}
	}
	for _, query := range []string{"", "&state=pending&state=expired"} {
		page := pendingPage(t, ts, query)
		// Legacy reads leave timestamp ties unordered; check primary order and
		// exact membership without imposing the page tie-breaker.
		if !slices.IsSortedFunc(page.Pending, func(a, b wire.PendingEntry) int {
			return b.RequestedAt.Compare(a.RequestedAt)
		}) {
			t.Fatalf("legacy primary order = %+v", page)
		}
		got := pendingIDs(page.Pending)
		slices.Sort(got)
		if page.NextAfter != nil || !slices.Equal(got, want) {
			t.Fatalf("legacy answer = %+v", page)
		}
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
	ts := newTestServer(t)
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
		access.Serve(projectsDownDispatch(t))
		status, body := private.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover+"&limit=100", nil)
		if status != http.StatusInternalServerError || decode[wireError](t, body).Code != "INTERNAL" {
			t.Fatalf("visibility failure became a terminal page: %d %s", status, body)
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
		body, err := dispatchcipher.New(front.URL, file).Pending(t.Context(), testApprover)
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
		// A new derivation has no committed marker yet. Corrupt both derived
		// relations: the fallback must read the authoritative complete list.
		if _, err := ts.Store.Pool.Exec(t.Context(), `create or replace function pending_membership_version() returns bigint language sql immutable as 'select 3::bigint';
			update pending_memberships set stored_pending=null,computed=false;
			delete from pending_membership_entries`); err != nil {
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
			t.Fatalf("unready fallback WARN records=%v; want one WARN naming generation 3", records)
		}
		attrs := map[string]any{}
		records[0].Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
		if attrs["generation"] != int64(3) || len(attrs) != 1 {
			t.Fatalf("unready fallback WARN attributes=%v; want only generation=3", attrs)
		}
		scrape := httptest.NewRecorder()
		ts.registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		const sample = "broker_pending_generation_unready_total{generation=\"3\"} 1\n"
		if !strings.Contains(scrape.Body.String(), sample) {
			t.Fatalf("unready fallback metric missing %q:\n%s", sample, scrape.Body.String())
		}
		report, err := ts.Store.MigrateAll(t.Context())
		if err != nil || !report.Ready || report.Generation != 3 {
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
