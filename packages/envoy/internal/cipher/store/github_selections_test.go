package store_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestSelectionsSweep(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	base := commitBase(t, st)
	var now time.Time
	if err := st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	cutoff := now.UTC().Truncate(time.Second).AddDate(0, 0, -30)
	old := store.GitHubSelection{At: cutoff.Add(-time.Second), Revision: base.Revision, Route: "transport", Principal: "account:old", Reason: "invalid-request"}
	kept := store.GitHubSelection{
		At: cutoff, Revision: base.Revision, Route: "transport", Principal: "account:new",
		Repositories: []string{"acme/widgets"}, Host: "api.github.com", Method: "POST", Path: "/graphql",
		GraphQL: json.RawMessage(`{"Type": "query"}`), Credential: "APP", Installation: 123, Policies: []string{"read"},
	}
	earlier := kept
	earlier.Credential, earlier.Installation, earlier.Reason, earlier.Policies = "", 0, "none", nil
	kept.At = cutoff.Add(time.Second)
	unresolved := earlier
	unresolved.At, unresolved.Reason = cutoff.Add(2*time.Second), "invalid-request"
	for _, rec := range []store.GitHubSelection{old, earlier, kept, unresolved} {
		if err := st.RecordSelection(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_selections`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("recorded selections = %d, %v", count, err)
	}
	cases, err := st.SelectionCases(t.Context(), cutoff.Add(-time.Minute))
	if err != nil || len(cases) != 3 {
		t.Fatalf("selection cases before sweep = %+v, %v", cases, err)
	}
	deleted, err := st.SweepSelections(t.Context(), cutoff)
	if err != nil || deleted != 1 {
		t.Fatalf("swept = %d, %v", deleted, err)
	}
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_selections`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("retained selections = %d, %v", count, err)
	}
	cases, err = st.SelectionCases(t.Context(), cutoff)
	if err != nil || len(cases) != 2 {
		t.Fatalf("selection cases since cutoff = %+v, %v", cases, err)
	}
	var got store.GitHubSelection
	invalid := 0
	for _, rec := range cases {
		if rec.Reason == "invalid-request" && rec.Credential == "" {
			invalid++
		} else {
			got = rec
		}
	}
	if invalid != 1 {
		t.Fatalf("expected an invalid-request case separate from the resolved case: %+v", cases)
	}
	if got.Revision != kept.Revision || got.Route != kept.Route || got.Principal != kept.Principal || !slices.Equal(got.Repositories, kept.Repositories) || got.Host != kept.Host || got.Method != kept.Method || got.Path != kept.Path || string(got.GraphQL) != string(kept.GraphQL) || got.Credential != kept.Credential || got.Installation != kept.Installation || !slices.Equal(got.Policies, kept.Policies) {
		t.Fatalf("selection case = %+v, want %+v", got, kept)
	}
}
