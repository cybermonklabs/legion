package store_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestRowsAtRevision(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{
			{Name: "Z", StoreID: "z", Attributes: policyrev.CredentialAttributes{Kind: "github-app"}},
			{Name: "A", StoreID: "a", Attributes: policyrev.CredentialAttributes{Kind: "github-app"}},
		},
		Profiles: []policyrev.ProfileRow{{Name: "A.read", Credential: "A", GitHub: json.RawMessage(`{"value": "token"}`), Allow: json.RawMessage(`[]`), ProxyKind: "github"}},
		Policies: []policyrev.PolicyRow{{ID: "read", Effect: "permit", Credentials: []string{"A"}, Text: "permit(principal, action, resource);"}},
	}
	second := applyChange(t, st, first, rows, nil, "second")
	third := applyChange(t, st, second, policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "A", StoreID: "replacement"}}}, []policyrev.RowKey{
		{Item: "policy", Key: "read"}, {Item: "profile", Key: "A.read"}, {Item: "credential", Key: "Z"},
	}, "third")
	before, err := store.ReadPolicyRows(t.Context(), st.Pool, first.Revision)
	if err != nil || len(before.Credentials)+len(before.Profiles)+len(before.Policies) != 0 {
		t.Fatalf("before = %+v, %v", before, err)
	}
	rows.Credentials[0], rows.Credentials[1] = rows.Credentials[1], rows.Credentials[0]
	historical, err := store.ReadPolicyRows(t.Context(), st.Pool, second.Revision)
	if err != nil || !reflect.DeepEqual(historical, rows) {
		t.Fatalf("historical = %+v, %v; want %+v", historical, err, rows)
	}
	current, err := store.ReadPolicyRows(t.Context(), st.Pool, third.Revision)
	if err != nil || len(current.Profiles) != 0 || len(current.Policies) != 0 || len(current.Credentials) != 1 || current.Credentials[0].StoreID != "replacement" {
		t.Fatalf("current = %+v, %v", current, err)
	}
}

func TestConversionCommitsOnceWithTheGenerationRaise(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	candidate := candidateAfter(t, first, "converted")
	candidate.Full = true
	candidate.Conversion = &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion"}
	if _, err := st.CommitPolicyRevision(t.Context(), candidate); err == nil {
		t.Fatal("empty conversion committed without a generation raise")
	}
	candidate.Conversion.Put.Policies = []policyrev.PolicyRow{{ID: "converted/read", Effect: "permit", Text: "permit(principal, action, resource);"}}
	candidate.Conversion.Put.Credentials = []policyrev.CredentialRow{{Name: "APP", StoreID: "app"}}
	candidate.Conversion.Put.Profiles = []policyrev.ProfileRow{{Name: "APP.app-operations.worker", Credential: "APP"}}
	if _, err := st.CommitPolicyRevision(t.Context(), candidate); err == nil {
		t.Fatal("conversion with policies committed without a generation raise")
	}
	candidate.ProfileGeneration++
	candidate.Full = false
	if _, err := st.CommitPolicyRevision(t.Context(), candidate); !errors.Is(err, policyrev.ErrIncomplete) {
		t.Fatalf("partial conversion = %v, want incomplete", err)
	}
	candidate.Full = true
	converted, err := st.CommitPolicyRevision(t.Context(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := candidate
	duplicate.Base = converted.Revision
	duplicate.ProfileGeneration++
	duplicate.SnapshotDigest = "duplicate"
	if _, err := st.CommitPolicyRevision(t.Context(), duplicate); err == nil {
		t.Fatal("duplicate conversion committed at another generation")
	}
	candidate.Base = converted.Revision
	candidate.Conversion = nil
	loaded, err := st.CommitPolicyRevision(t.Context(), candidate)
	if err != nil || loaded.Revision != converted.Revision {
		t.Fatalf("second load = %+v, %v", loaded, err)
	}
	var base, revision int64
	if err := st.Pool.QueryRow(t.Context(), `select c.base_revision, v.revision from policy_conversions v join policy_changes c on c.id=v.change_id where v.name='github-apps'`).Scan(&base, &revision); err != nil {
		t.Fatal(err)
	}
	if base != first.Revision || revision != converted.Revision {
		t.Fatalf("conversion base/revision = %d/%d", base, revision)
	}
	rows, err := store.ReadPolicyRows(t.Context(), st.Pool, revision)
	if err != nil || len(rows.Policies) != 1 || rows.Policies[0].ID != "converted/read" {
		t.Fatalf("converted policies = %+v, %v", rows.Policies, err)
	}
	if len(rows.Profiles) != 1 || rows.Profiles[0].Credential != "APP" || string(rows.Profiles[0].GitHub) != "null" || string(rows.Profiles[0].Allow) != "null" {
		t.Fatalf("converted named profile = %+v", rows.Profiles)
	}
	assertChangeCounts(t, st, 2, 1, 3)
}

func TestConversionOnEmptyDatabase(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	candidate := candidateAfter(t, policyrev.Head{}, "first")
	candidate.Full = true
	candidate.Conversion = &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion"}
	head, err := st.CommitPolicyRevision(t.Context(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	var revision int64
	var base *int64
	var state string
	if err := st.Pool.QueryRow(t.Context(), `select v.revision, c.base_revision, c.state from policy_conversions v join policy_changes c on c.id=v.change_id where v.name='github-apps'`).Scan(&revision, &base, &state); err != nil {
		t.Fatal(err)
	}
	if head.Revision != 1 || revision != 1 || base != nil || state != "applied" {
		t.Fatalf("head/revision/base/state = %d/%d/%v/%s", head.Revision, revision, base, state)
	}
	assertChangeCounts(t, st, 1, 1, 0)
}

// A profile's tier sets the default lifetime a grant of it gets, and a binding profile's App id
// is what marks it as serving App operations and no grant. Both live only in the row once the
// conversion has run, so a write that drops either changes access without changing a policy.
func TestProfileTierAndBindingSurviveWriteReadAndRollback(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	github := json.RawMessage(`{"value": "token"}`)
	// One agent-tier credential, three profiles of it: an explicit human-tier override, an
	// inherited tier, and a binding profile for App operations.
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{
			{Name: "APP", StoreID: "app", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Tier: "agent"}},
		},
		Profiles: []policyrev.ProfileRow{
			{Name: "APP.app-operations.dispatch", Credential: "APP", GitHub: github, ProxyKind: "github", BindingAppID: "456"},
			{Name: "APP.inherited", Credential: "APP", GitHub: github, ProxyKind: "github"},
			{Name: "APP.override", Credential: "APP", GitHub: github, ProxyKind: "github", Tier: "human"},
		},
	}
	second := applyChange(t, st, first, rows, nil, "second")

	read := func(t *testing.T, revision int64) map[string]policyrev.ProfileRow {
		t.Helper()
		got, err := store.ReadPolicyRows(t.Context(), st.Pool, revision)
		if err != nil {
			t.Fatal(err)
		}
		by := map[string]policyrev.ProfileRow{}
		for _, p := range got.Profiles {
			by[p.Name] = p
		}
		return by
	}

	// The explicit override and the inherited tier must read back as different values. An empty
	// tier inherits the credential's, so a write that loses "human" silently moves that profile
	// from the human default to the agent one.
	at := read(t, second.Revision)
	if got := at["APP.override"].Tier; got != "human" {
		t.Errorf("explicit tier read back as %q, want human: a grant of this profile would take the credential's agent default", got)
	}
	if got := at["APP.inherited"].Tier; got != "" {
		t.Errorf("inherited tier read back as %q, want empty so it follows the credential", got)
	}
	if at["APP.override"].Tier == at["APP.inherited"].Tier {
		t.Fatal("the override and the inherited profile read back with one tier, so the distinction that sets their default lifetimes is gone")
	}
	// The binding profile is the App-operations route's only entry; with no App id it is an
	// ordinary profile, which serves grants and signs for no App.
	if got := at["APP.app-operations.dispatch"].BindingAppID; got != "456" {
		t.Errorf("binding App id read back as %q, want 456: the App-operations route would find no binding profile", got)
	}
	if at["APP.inherited"].BindingAppID != "" {
		t.Errorf("an ordinary profile read back as a binding profile: %+v", at["APP.inherited"])
	}

	// A rollback reads the revision before the change. The rows of the later revision keep their
	// fields, so rolling forward again serves the same tiers and the same binding.
	rolledBack := read(t, first.Revision)
	if len(rolledBack) != 0 {
		t.Fatalf("the revision before the change holds profiles: %+v", rolledBack)
	}
	third := applyChange(t, st, second, policyrev.Rows{}, []policyrev.RowKey{{Item: "profile", Key: "APP.override"}}, "third")
	if got := read(t, third.Revision); len(got) != 2 || got["APP.override"].Name != "" {
		t.Fatalf("after removing the override the head holds %+v", got)
	}
	// The removed revision still answers with the override's own tier, so a reader of an older
	// revision decides as that revision did.
	if got := read(t, second.Revision)["APP.override"].Tier; got != "human" {
		t.Errorf("the earlier revision's override tier is %q after the removal, want human", got)
	}
	if got := read(t, third.Revision)["APP.app-operations.dispatch"].BindingAppID; got != "456" {
		t.Errorf("the binding App id is %q at the later revision, want 456", got)
	}
}
