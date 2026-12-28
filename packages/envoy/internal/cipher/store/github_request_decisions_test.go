package store_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func decisionNow(t *testing.T, st *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now.UTC().Truncate(time.Second)
}

func decisionRows(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_request_decisions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRecordRequestDecisionsBatch(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	at := decisionNow(t, st)
	proxied := store.RequestDecision{
		At: at, Revision: base.Revision, Route: "proxy", Principal: "person:ada@example.com",
		Profile: "APP.read", Kind: "automatic", LifetimeSeconds: 900, Project: "EXAMPLE", Issue: "EX-1",
		Repositories: []string{"acme/widgets"}, RequestType: []string{"pull_requests:read"},
		Host: "api.github.com", Method: "GET", Path: "/repos/acme/widgets/pulls",
		Allowed: true, Policies: []string{"converted/APP/use/APP.read"},
	}
	refused := proxied
	refused.At, refused.Path, refused.Allowed, refused.Reason = at.Add(time.Second), "/repos/acme/widgets/issues", false, "forbid"
	appOperation := store.RequestDecision{
		At: at.Add(2 * time.Second), Revision: base.Revision, Route: "app-operation",
		Principal: "account:dispatch", Profile: "APP.app-operations.dispatch", Kind: "automatic",
		Repositories: []string{"acme/widgets"}, Host: "api.github.com",
		Method: "app-operation:getRepositoryInstallation", Path: "/repos/acme/widgets/installation",
		Allowed: true, Policies: []string{"converted/APP/app-operation/dispatch/1"},
	}
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{proxied, refused, appOperation}, nil); err != nil {
		t.Fatal(err)
	}
	if got := decisionRows(t, st); got != 3 {
		t.Fatalf("recorded decisions = %d, want 3", got)
	}

	// An App operation has a form of its own: no project, no issue, no lifetime, an empty request
	// type.
	var (
		route, method, path string
		lifetime            int32
		session             bool
		project, issue      *string
		requestType         []string
	)
	if err := st.Pool.QueryRow(t.Context(), `select route,method,path,lifetime_seconds,session,project,issue,request_type
		from github_request_decisions where principal = $1`, appOperation.Principal).
		Scan(&route, &method, &path, &lifetime, &session, &project, &issue, &requestType); err != nil {
		t.Fatal(err)
	}
	if route != "app-operation" || method != appOperation.Method || path != appOperation.Path {
		t.Errorf("app-operation row = %q %q %q", route, method, path)
	}
	if lifetime != 0 || session || project != nil || issue != nil || len(requestType) != 0 {
		t.Errorf("app-operation row carries a grant's fields: lifetime %d session %v project %v issue %v request type %v",
			lifetime, session, project, issue, requestType)
	}

	// An allowed row stores SQL NULL for its reason, which the table's check constraint ties to
	// allowed; a refused row stores its reason.
	var allowed bool
	var reason *string
	if err := st.Pool.QueryRow(t.Context(), `select allowed,reason from github_request_decisions where path = $1`,
		proxied.Path).Scan(&allowed, &reason); err != nil {
		t.Fatal(err)
	}
	if !allowed || reason != nil {
		t.Errorf("allowed row = %v, reason %v; want true and NULL", allowed, reason)
	}
	if err := st.Pool.QueryRow(t.Context(), `select allowed,reason from github_request_decisions where path = $1`,
		refused.Path).Scan(&allowed, &reason); err != nil {
		t.Fatal(err)
	}
	if allowed || reason == nil || *reason != "forbid" {
		t.Errorf("refused row = %v, reason %v; want false and forbid", allowed, reason)
	}
}

func TestRequestDecisionCasesKeepInvalidRequestApart(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	at := decisionNow(t, st)
	decided := store.RequestDecision{
		At: at, Revision: base.Revision, Route: "proxy", Principal: "person:ada@example.com",
		Profile: "APP.read", Kind: "automatic", LifetimeSeconds: 900,
		Repositories: []string{"acme/widgets"}, RequestType: []string{"pull_requests:read"},
		Host: "api.github.com", Method: "GET", Path: "/repos/acme/widgets/pulls",
		Allowed: true, Policies: []string{"converted/APP/use/APP.read"},
	}
	// The same principal and profile, another path, whose answer does not depend on policy.
	invalid := decided
	invalid.At, invalid.Path, invalid.Repositories, invalid.RequestType = at.Add(time.Second), `/repos/acme/widgets/pulls%5C1`, nil, nil
	invalid.Allowed, invalid.Reason, invalid.Policies = false, "invalid-request", nil
	// A repeat of the decided case at a later time: one case, its latest row.
	repeat := decided
	repeat.At, repeat.Revision = at.Add(2*time.Second), base.Revision
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{decided, invalid, repeat}, nil); err != nil {
		t.Fatal(err)
	}
	cases, err := st.RequestDecisionCases(t.Context(), at.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 {
		t.Fatalf("cases = %d, want the decided case and the invalid-request case: %+v", len(cases), cases)
	}
	var replayable, unreplayable int
	for _, rec := range cases {
		if rec.InvalidRequest {
			unreplayable++
			if rec.Reason != "invalid-request" || rec.Allowed {
				t.Errorf("invalid-request case = %+v", rec)
			}
			continue
		}
		replayable++
		if !rec.Allowed || !slices.Equal(rec.Policies, decided.Policies) || rec.Path != decided.Path {
			t.Errorf("decided case = %+v, want %+v", rec, decided)
		}
		if !rec.At.Equal(repeat.At) {
			t.Errorf("case holds %v; want its latest row at %v", rec.At, repeat.At)
		}
	}
	if replayable != 1 || unreplayable != 1 {
		t.Fatalf("replayable = %d, invalid-request = %d; want one of each", replayable, unreplayable)
	}
}

// TestRequestDecisionCasesKeepAPIHostApart: one request recorded while its host was the
// deployment's API host, and again while it was not, is two cases, since only the first was decided
// with a request type. The repeat of the first is the control: it is no case of its own, and its
// case answers the later row.
func TestRequestDecisionCasesKeepAPIHostApart(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	at := decisionNow(t, st)
	onAPIHost := store.RequestDecision{
		At: at, Revision: base.Revision, Route: "proxy", Principal: "person:ada@example.com",
		Profile: "APP.read", Kind: "automatic", LifetimeSeconds: 900,
		Repositories: []string{"acme/widgets"}, RequestType: []string{"pull_requests:read"},
		Host: "github.example.com", APIHost: true, Method: "GET", Path: "/repos/acme/widgets/pulls",
		Allowed: true, Policies: []string{"converted/APP/use/APP.read"},
	}
	elsewhere, repeat := onAPIHost, onAPIHost
	elsewhere.At, elsewhere.APIHost, elsewhere.RequestType = at.Add(time.Second), false, nil
	repeat.At = at.Add(2 * time.Second)
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{onAPIHost, elsewhere, repeat}, nil); err != nil {
		t.Fatal(err)
	}
	cases, err := st.RequestDecisionCases(t.Context(), at.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	latest := map[bool]time.Time{}
	for _, rec := range cases {
		latest[rec.APIHost] = rec.At
	}
	if len(cases) != 2 || !latest[true].Equal(repeat.At) || !latest[false].Equal(elsewhere.At) {
		t.Fatalf("cases = %+v; want the API host's at %v and the other's at %v", cases, repeat.At, elsewhere.At)
	}
}

func TestRequestDecisionDropsAddUp(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	at := decisionNow(t, st)
	minute := at.Truncate(time.Minute)
	rec := store.RequestDecision{
		At: at, Revision: base.Revision, Route: "proxy", Principal: "person:ada@example.com",
		Profile: "APP.read", Kind: "automatic", Host: "api.github.com", Method: "GET",
		Path: "/repos/acme/widgets", Allowed: true,
	}
	// Two batches of one replica's drops in one minute leave one row holding their sum.
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{rec},
		[]store.DecisionDrop{{Replica: "pod-a", Minute: minute, Dropped: 3}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordRequestDecisions(t.Context(), nil,
		[]store.DecisionDrop{{Replica: "pod-a", Minute: minute, Dropped: 4}}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_request_decision_drops
		where replica = 'pod-a'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("drop rows for one replica and minute = %d, want 1", rows)
	}
	dropped, err := st.RequestDecisionDrops(t.Context(), minute)
	if err != nil || dropped != 7 {
		t.Fatalf("drops after two batches = %d, %v; want 7", dropped, err)
	}
	// Another replica's drops add to the window's count, and do not merge into the first's row.
	if err := st.RecordRequestDecisions(t.Context(), nil,
		[]store.DecisionDrop{{Replica: "pod-b", Minute: minute, Dropped: 2}}); err != nil {
		t.Fatal(err)
	}
	if dropped, err = st.RequestDecisionDrops(t.Context(), minute); err != nil || dropped != 9 {
		t.Fatalf("drops across two replicas = %d, %v; want 9", dropped, err)
	}
	// A window that starts after them reads none, so a dry run of a later window stays clean.
	if dropped, err = st.RequestDecisionDrops(t.Context(), minute.Add(time.Minute)); err != nil || dropped != 0 {
		t.Fatalf("drops in a later window = %d, %v; want 0", dropped, err)
	}
	// A batch whose rows cannot be written writes neither its rows nor its drops: an unknown
	// revision breaks the foreign key, and the drop of the same call must roll back with it.
	before := decisionRows(t, st)
	bad := rec
	bad.Revision, bad.At = base.Revision+10_000, at.Add(time.Second)
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{bad},
		[]store.DecisionDrop{{Replica: "pod-c", Minute: minute, Dropped: 5}}); err == nil {
		t.Fatal("a batch naming an unknown revision was accepted")
	}
	if got := decisionRows(t, st); got != before {
		t.Errorf("failed batch left %d rows, want %d", got, before)
	}
	if dropped, err = st.RequestDecisionDrops(t.Context(), minute); err != nil || dropped != 9 {
		t.Fatalf("drops after the failed batch = %d, %v; want 9, the count before it", dropped, err)
	}
}

func TestRequestDecisionsSweep(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	now := decisionNow(t, st)
	cutoff := now.AddDate(0, 0, -30)
	old := store.RequestDecision{
		At: cutoff.Add(-time.Second), Revision: base.Revision, Route: "proxy", Principal: "person:old@example.com",
		Profile: "APP.read", Kind: "automatic", Host: "api.github.com", Method: "GET", Path: "/repos/acme/widgets",
		Allowed: false, Reason: "invalid-request",
	}
	kept := store.RequestDecision{
		At: cutoff.Add(time.Second), Revision: base.Revision, Route: "proxy", Principal: "person:ada@example.com",
		Profile: "APP.read", Kind: "person", LifetimeSeconds: 600, Repositories: []string{"acme/widgets"},
		RequestType: []string{"pull_requests:read"}, Host: "api.github.com", Method: "POST", Path: "/graphql",
		GraphQL: json.RawMessage(`{"Type":"query"}`), Allowed: true, Policies: []string{"converted/APP/use/APP.read"},
	}
	oldDrop := store.DecisionDrop{Replica: "pod-old", Minute: cutoff.Add(-time.Minute).Truncate(time.Minute), Dropped: 2}
	keptDrop := store.DecisionDrop{Replica: "pod-new", Minute: cutoff.Add(time.Minute).Truncate(time.Minute), Dropped: 3}
	if err := st.RecordRequestDecisions(t.Context(), []store.RequestDecision{old, kept},
		[]store.DecisionDrop{oldDrop, keptDrop}); err != nil {
		t.Fatal(err)
	}
	if got := decisionRows(t, st); got != 2 {
		t.Fatalf("recorded decisions = %d, want 2", got)
	}
	deleted, err := st.SweepRequestDecisions(t.Context(), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	// The sweep deletes both tables' rows: one decision and one drop row.
	if deleted != 2 {
		t.Fatalf("swept = %d, want 2: the old decision and the old drop row", deleted)
	}
	if got := decisionRows(t, st); got != 1 {
		t.Fatalf("retained decisions = %d, want 1", got)
	}
	cases, err := st.RequestDecisionCases(t.Context(), cutoff)
	if err != nil || len(cases) != 1 || cases[0].Principal != kept.Principal {
		t.Fatalf("cases since the cutoff = %+v, %v; want the kept decision alone", cases, err)
	}
	// jsonb is stored parsed, so it reads back re-formatted: compare what it means, not its bytes.
	var gotGraphQL, wantGraphQL any
	if err := json.Unmarshal(cases[0].GraphQL, &gotGraphQL); err != nil {
		t.Fatalf("the kept case's GraphQL does not parse: %v", err)
	}
	if err := json.Unmarshal(kept.GraphQL, &wantGraphQL); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotGraphQL, wantGraphQL) || cases[0].Kind != kept.Kind ||
		cases[0].LifetimeSeconds != kept.LifetimeSeconds {
		t.Errorf("kept case = %+v, want its GraphQL, kind and lifetime of %+v", cases[0], kept)
	}
	dropped, err := st.RequestDecisionDrops(t.Context(), cutoff)
	if err != nil || dropped != keptDrop.Dropped {
		t.Fatalf("drops since the cutoff = %d, %v; want %d", dropped, err, keptDrop.Dropped)
	}
}
