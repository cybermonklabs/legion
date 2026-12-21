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
