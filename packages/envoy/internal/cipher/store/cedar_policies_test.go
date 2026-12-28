package store_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestServedCredentialsAreTheLiveRows: each live profile is served from its own row's credential, and each
// other credential from itself. A profile that was removed is served from none, and one written again under
// another credential from that one, whatever its earlier rows say.
func TestServedCredentialsAreTheLiveRows(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	requireServed := func(when string, want map[string]string) {
		t.Helper()
		if got, err := store.ReadServedCredentials(t.Context(), st.Pool); err != nil || !maps.Equal(got, want) {
			t.Fatalf("%s the names are served from %v, %v; want %v", when, got, err, want)
		}
	}
	credential := func(name string) policyrev.CredentialRow {
		return policyrev.CredentialRow{Name: name, StoreID: name, Attributes: policyrev.CredentialAttributes{Kind: "github-app"}}
	}
	profile := func(name, credential string) policyrev.ProfileRow {
		return policyrev.ProfileRow{Name: name, Credential: credential, GitHub: json.RawMessage(`{"value": "token"}`), Allow: json.RawMessage(`[]`), ProxyKind: "github"}
	}
	first := commitBase(t, st)
	requireServed("before any row", map[string]string{})
	second := applyChange(t, st, first, policyrev.Rows{
		Credentials: []policyrev.CredentialRow{credential("A"), credential("B")},
		Profiles:    []policyrev.ProfileRow{profile("A.read", "A"), profile("B", "B"), profile("MOVES", "A")},
	}, nil, "second")
	requireServed("with both credentials", map[string]string{"A": "A", "A.read": "A", "B": "B", "MOVES": "A"})
	third := applyChange(t, st, second, policyrev.Rows{}, []policyrev.RowKey{{Item: "profile", Key: "MOVES"}}, "third")
	requireServed("once a profile was removed", map[string]string{"A": "A", "A.read": "A", "B": "B"})
	applyChange(t, st, third, policyrev.Rows{Profiles: []policyrev.ProfileRow{profile("MOVES", "B")}}, nil, "fourth")
	requireServed("once it was written again under another credential", map[string]string{"A": "A", "A.read": "A", "B": "B", "MOVES": "B"})
}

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
	if err != nil {
		t.Fatal(err)
	}
	if read, written := canonicalRows(t, historical), canonicalRows(t, rows); read != written {
		t.Fatalf("historical = %s; want %s", read, written)
	}
	current, err := store.ReadPolicyRows(t.Context(), st.Pool, third.Revision)
	if err != nil || len(current.Profiles) != 0 || len(current.Policies) != 0 || len(current.Credentials) != 1 || current.Credentials[0].StoreID != "replacement" {
		t.Fatalf("current = %+v, %v", current, err)
	}
}

// converting makes a's candidate one that makes the App conversion, with one credential and one policy,
// and a's request one whose conversion was checked over a's head. persisted, where it is not nil, runs
// inside the activation once the conversion's rows are written.
func (a *activation) converting(persisted func() error) {
	a.candidate.Conversion = &policyrev.PolicyChange{Name: policyrev.AppConversionName, Author: "broker:conversion", Via: "conversion", Put: policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "APP", StoreID: "app"}},
		Policies:    []policyrev.PolicyRow{{ID: "converted/read", Effect: "permit", Text: "permit(principal, action, resource);"}},
	}}
	a.candidate.Persisted = func(int64, policyrev.Rows) error {
		if persisted == nil {
			return nil
		}
		return persisted()
	}
	a.request.CheckedHead = a.first.Checked()
}

// TestAConversionIsRefusedOverAnotherHeadThanItWasChecked: the head moves between a conversion's check
// and its request, and every process prepares the candidate again over the new head, so the candidate
// alone would commit. The request names the head that was checked, and the store refuses it and writes
// nothing. A request that names the head commits, and the same request again answers its receipt, though
// the head it names is no longer the committed one.
//
// Control: testdata/mutants/store-checked-head-not-compared.patch.
func TestAConversionIsRefusedOverAnotherHeadThanItWasChecked(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	a.converting(nil)
	checked := a.request.CheckedHead
	later := revisionCandidate(t, a.first.Revision, "later", true, a.candidate.Started, nil)
	later.ProfileGeneration, later.ProfileFileDigest = a.first.ProfileGeneration, a.first.ProfileFileDigest
	moved, err := a.st.CommitPolicyRevision(t.Context(), later)
	if err != nil || moved.Revision == a.first.Revision {
		t.Fatalf("the load that moves the head = revision %d, %v; want one past %d", moved.Revision, err, a.first.Revision)
	}
	a.first, a.candidate.Base = moved, moved.Revision
	a.register(t)
	before := readPolicyRows(t, a.st)
	for _, row := range []struct {
		name    string
		checked policyrev.CheckedHead
	}{
		{"the head before it moved", checked},
		{"the head's revision with another digest", policyrev.CheckedHead{Revision: moved.Revision, SnapshotDigest: checked.SnapshotDigest}},
		{"another revision with the head's digest", policyrev.CheckedHead{Revision: checked.Revision, SnapshotDigest: moved.SnapshotDigest}},
	} {
		a.request.CheckedHead = row.checked
		if receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate); !errors.Is(err, policyrev.ErrCheckedHead) || committed {
			t.Fatalf("a conversion checked over %s = %+v, committed %t, %v; want %v", row.name, receipt, committed, err, policyrev.ErrCheckedHead)
		}
		requireUnmoved(t, a.st, before)
		assertChangeCounts(t, a.st, 2, 0, 0)
	}

	a.request.CheckedHead = moved.Checked()
	first := inUTC(a.activate(t))
	if first.Request.CheckedHead != moved.Checked() {
		t.Fatalf("the receipt says the conversion was checked over %s; want %s", first.Request.CheckedHead, moved.Checked())
	}
	converted := readPolicyRows(t, a.st)
	again, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate)
	if err != nil || committed || !reflect.DeepEqual(inUTC(again), first) {
		t.Errorf("the same request again = %+v, committed %t, %v; want the first receipt %+v, not committed again", again, committed, err, first)
	}
	if stored, found, err := a.st.ReadPolicyActivation(t.Context(), a.request.ID); err != nil || !found || !reflect.DeepEqual(inUTC(stored), first) {
		t.Errorf("ReadPolicyActivation = %+v, %t, %v; want the first receipt %+v", stored, found, err, first)
	}
	a.request.CheckedHead = checked
	if _, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate); !errors.Is(err, policyrev.ErrActivationRequest) || committed {
		t.Errorf("the committed request with another checked head = committed %t, %v; want %v", committed, err, policyrev.ErrActivationRequest)
	}
	requireUnmoved(t, a.st, converted)
}

// TestAConversionThatNamesNoCheckedHeadIsRefused: the store refuses a conversion whose request names no
// checked head, whoever asks, and writes nothing.
//
// Control: testdata/mutants/store-unchecked-conversion-admitted.patch.
func TestAConversionThatNamesNoCheckedHeadIsRefused(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	a.converting(nil)
	a.request.CheckedHead = policyrev.CheckedHead{}
	before := readPolicyRows(t, a.st)
	if receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate); !errors.Is(err, policyrev.ErrCheckedHead) || committed {
		t.Fatalf("a conversion that names no checked head = %+v, committed %t, %v; want %v", receipt, committed, err, policyrev.ErrCheckedHead)
	}
	requireUnmoved(t, a.st, before)
	assertChangeCounts(t, a.st, 1, 0, 0)
	a.request.CheckedHead = a.first.Checked()
	a.activate(t)
}

// TestConversionCommitsOnceWithTheGenerationRaise: over a head only an activation writes a
// conversion, its rows, its record and its receipt all at the one revision it commits. A load that
// carries one is refused at the head's generation and above it, and so is a second conversion of
// the same name, whose activation then commits nothing.
//
// Control of the refused loads: testdata/mutants/store-plain-commit-converts.patch.
func TestConversionCommitsOnceWithTheGenerationRaise(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	st, first := a.st, a.first
	conversion := &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion"}
	// The rows the store read back, at the revision it read them at: the activation's own.
	var persisted policyrev.Rows
	var persistedAt int64
	a.candidate.Conversion = conversion
	a.candidate.Persisted = func(revision int64, rows policyrev.Rows) error {
		persisted, persistedAt = rows, revision
		return nil
	}
	a.request.CheckedHead = first.Checked()
	before := readPolicyRows(t, st)
	refused := func(what string) {
		t.Helper()
		unraised := a.candidate
		unraised.ProfileGeneration, unraised.ProfileFileDigest = first.ProfileGeneration, first.ProfileFileDigest
		for _, loaded := range []policyrev.Candidate{unraised, a.candidate} {
			if head, err := st.CommitPolicyRevision(t.Context(), loaded); !errors.Is(err, policyrev.ErrActivationRequired) {
				t.Fatalf("a load of generation %d with %s = %+v, %v; want %v", loaded.ProfileGeneration, what, head, err, policyrev.ErrActivationRequired)
			}
		}
		requireUnmoved(t, st, before)
		assertChangeCounts(t, st, 1, 0, 0)
	}
	refused("an empty conversion")
	conversion.Put.Policies = []policyrev.PolicyRow{{ID: "converted/read", Effect: "permit", Text: "permit(principal, action, resource);"}}
	conversion.Put.Credentials = []policyrev.CredentialRow{{Name: "APP", StoreID: "app"}}
	conversion.Put.Profiles = []policyrev.ProfileRow{{Name: "APP.app-operations.worker", Credential: "APP"}}
	refused("a conversion that writes rows")
	partial := a.candidate
	partial.Full = false
	if _, committed, err := st.ActivatePolicy(t.Context(), a.request, partial); !errors.Is(err, policyrev.ErrIncomplete) || committed {
		t.Fatalf("activation of a partial conversion = committed %t, %v; want %v", committed, err, policyrev.ErrIncomplete)
	}
	unchecked, otherwise := a.candidate, a.candidate
	unchecked.Persisted = nil
	otherwise.Persisted = func(int64, policyrev.Rows) error { return policyrev.ErrConversionRows }
	if _, committed, err := st.ActivatePolicy(t.Context(), a.request, unchecked); err == nil || committed || !strings.Contains(err.Error(), "check of the rows") {
		t.Fatalf("activation of a conversion with no check of its rows = committed %t, %v; want it refused", committed, err)
	}
	if _, committed, err := st.ActivatePolicy(t.Context(), a.request, otherwise); !errors.Is(err, policyrev.ErrConversionRows) || committed {
		t.Fatalf("activation of a conversion whose rows read back otherwise = committed %t, %v; want %v", committed, err, policyrev.ErrConversionRows)
	}
	requireUnmoved(t, st, before)
	assertChangeCounts(t, st, 1, 0, 0)
	receipt := a.activate(t)
	if persistedAt != receipt.Revision || len(persisted.Policies) != 1 || persisted.Policies[0].ID != "converted/read" || len(persisted.Credentials) != 1 || len(persisted.Profiles) != 1 {
		t.Fatalf("the rows read back at revision %d are %+v; want the conversion's own, at the activation's revision %d", persistedAt, persisted, receipt.Revision)
	}
	check := a.candidate.Persisted
	loaded := a.candidate
	loaded.Base, loaded.Conversion, loaded.Persisted = receipt.Revision, nil, nil
	head, err := st.CommitPolicyRevision(t.Context(), loaded)
	if err != nil || head.Revision != receipt.Revision {
		t.Fatalf("second load = %+v, %v; want revision %d kept", head, err, receipt.Revision)
	}
	converted := readPolicyRows(t, st)
	a.first = head
	a.candidate = revisionCandidate(t, head.Revision, "duplicate", true, a.candidate.Started, nil)
	a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest, a.candidate.Conversion, a.candidate.Persisted = 3, "three", conversion, check
	a.request.ID, a.request.ProfileGeneration, a.request.ProfileFileDigest, a.request.CheckedHead = "request-three", "3", "three", head.Checked()
	a.register(t)
	if _, committed, err := st.ActivatePolicy(t.Context(), a.request, a.candidate); err == nil || committed || !strings.Contains(err.Error(), "already committed") {
		t.Fatalf("a second conversion of the same name = committed %t, %v; want it refused as already committed", committed, err)
	}
	requireUnmoved(t, st, converted)
	var base, revision int64
	if err := st.Pool.QueryRow(t.Context(), `select c.base_revision, v.revision from policy_conversions v join policy_changes c on c.id=v.change_id where v.name='github-apps'`).Scan(&base, &revision); err != nil {
		t.Fatal(err)
	}
	if base != first.Revision || revision != receipt.Revision {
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
	candidate.Persisted = func(int64, policyrev.Rows) error { return nil }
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

// The conversion records, on each profile it moves, the fingerprint the profiles file served that
// profile under and the hash of the inputs that fingerprint reads. A profile served while its
// inputs still hash to the recorded content keeps the recorded fingerprint, so an equivalent
// conversion ends none of its live grants. The store must carry both values back out of the row,
// and must refuse one without the other: a half-written pair would either freeze a fingerprint
// with nothing to compare it against, or discard the continuity the conversion recorded.
func TestConversionProvenanceRoundTripsAndIsPairedOrAbsent(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	github := json.RawMessage(`{"value": "token"}`)
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "APP", StoreID: "app", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Tier: "agent"}}},
		Profiles: []policyrev.ProfileRow{
			{Name: "APP.converted", Credential: "APP", GitHub: github, ProxyKind: "github",
				ConvertedDigest: "sha256:legacy", ConvertedContent: "sha256:content"},
			{Name: "APP.authored", Credential: "APP", GitHub: github, ProxyKind: "github"},
		},
	}
	second := applyChange(t, st, first, rows, nil, "second")
	got, err := store.ReadPolicyRows(t.Context(), st.Pool, second.Revision)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]policyrev.ProfileRow{}
	for _, p := range got.Profiles {
		by[p.Name] = p
	}
	if d, c := by["APP.converted"].ConvertedDigest, by["APP.converted"].ConvertedContent; d != "sha256:legacy" || c != "sha256:content" {
		t.Errorf("the converted profile read back with digest %q and content %q; the grants it carried would end", d, c)
	}
	// A profile a person writes after the conversion carries neither: it has no live grant from
	// before the conversion to preserve, so it is fingerprinted from its own inputs.
	if d, c := by["APP.authored"].ConvertedDigest, by["APP.authored"].ConvertedContent; d != "" || c != "" {
		t.Errorf("an authored profile carries provenance %q/%q; only the conversion records it", d, c)
	}

	// The table refuses a half-written pair. This is the control for the guard: without the
	// check constraint the insert below succeeds, and a fingerprint could be frozen with no
	// content to invalidate it against.
	_, err = st.Pool.Exec(t.Context(), `insert into cedar_profiles
		(name,added_revision,credential,github,proxy_kind,converted_digest,converted_content,change_id)
		select 'APP.half',added_revision,'APP','{}'::jsonb,'',$1,$2,change_id
		from cedar_profiles where name='APP.converted'`, "sha256:legacy", "")
	if err == nil {
		t.Fatal("the store accepted a profile with a converted digest and no converted content")
	}
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23514" {
		t.Fatalf("a half-written pair answered %v; want the table's check constraint (23514) to refuse it", err)
	}
}

// privateKindRow is a profile of APP with a kind of its own, written as the conversion writes one
// (policyrev.EncodePrivateKind), with the allow and the headers given, and the kind as that
// encoding says it.
func privateKindRow(t *testing.T, name string, allow []proxyrules.Allow, headers []string) (policyrev.ProfileRow, proxyrules.Kind) {
	t.Helper()
	kind := proxyrules.Kind{
		Name: policyrev.PrivateKindName(name), Hosts: []string{"api.github.com"},
		Headers: headers, Variables: []string{}, Ways: []string{proxyrules.WaySwap, proxyrules.WayMint}, Allow: allow,
	}
	raw, err := policyrev.EncodePrivateKind(kind)
	if err != nil {
		t.Fatal(err)
	}
	var written proxyrules.Kind
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	return policyrev.ProfileRow{
		Name: name, Credential: "APP", GitHub: json.RawMessage(`{"value": "token"}`),
		ProxyKind: kind.Name, PrivateKind: raw,
	}, written
}

// canonicalRows is rows as one RFC 8785 document: how rows are compared and hashed, by what they
// say whatever the order of their keys and their white space, which JSONB does not keep.
func canonicalRows(t *testing.T, rows policyrev.Rows) string {
	t.Helper()
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	value := jsontext.Value(data)
	if err := value.Canonicalize(); err != nil {
		t.Fatal(err)
	}
	return string(value)
}

// TestPrivateKindRoundTripsThroughTheStore: a profile's own proxy kind is the only record of where
// its credential may go once the profiles file no longer holds its entry, so the store hands back
// every rule of it: a whole kind, an allow of any method and path, an allow of none, a kind that
// names no header, and a profile with no kind of its own, which reads back with no private_kind
// member rather than the JSON value null. The rows read back are the rows written, compared as
// they are hashed; and a kind given as the JSON value null is stored as none.
//
// Its control is in the same test: the row of an allow of any path and the row of an allow of none
// must read back different, and a document with the one written as the other must not compare
// equal to what was read, so a store or a comparison that collapsed the two forms fails here
// rather than passing each round trip on its own.
func TestPrivateKindRoundTripsThroughTheStore(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	anyPath, anyKind := privateKindRow(t, "APP_ANY_PATH", nil, []string{"authorization"})
	noHeader, noHeaderKind := privateKindRow(t, "APP_NO_HEADER", []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/acme"}}, []string{})
	noPath, noPathKind := privateKindRow(t, "APP_NO_PATH", []proxyrules.Allow{}, []string{"authorization"})
	whole, wholeKind := privateKindRow(t, "APP_WHOLE", []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/acme/widgets"}, {Method: "POST", PathPrefix: "/graphql"}}, []string{"authorization", "x-api-key"})
	declared := policyrev.ProfileRow{Name: "APP_DECLARED", Credential: "APP", GitHub: json.RawMessage(`{"value": "token"}`), ProxyKind: "github"}
	// In the store's order, by name, so the two documents compare entry by entry.
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "APP", StoreID: "app", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Tier: "agent"}}},
		Profiles:    []policyrev.ProfileRow{anyPath, declared, noHeader, noPath, whole},
	}
	second := applyChange(t, st, first, rows, nil, "second")
	got, err := store.ReadPolicyRows(t.Context(), st.Pool, second.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if read, written := canonicalRows(t, got), canonicalRows(t, rows); read != written {
		t.Fatalf("the rows read back as\n%s\nwant the rows written\n%s", read, written)
	}
	by := map[string]policyrev.ProfileRow{}
	for _, p := range got.Profiles {
		by[p.Name] = p
	}
	for _, row := range []struct {
		name string
		want proxyrules.Kind
	}{{anyPath.Name, anyKind}, {noHeader.Name, noHeaderKind}, {noPath.Name, noPathKind}, {whole.Name, wholeKind}} {
		if read := mustKind(t, by[row.name]); !reflect.DeepEqual(read, row.want) {
			t.Errorf("%s read back as %+v; want %+v: its credential would travel on other rules", row.name, read, row.want)
		}
	}
	// The column of a profile with no kind of its own is SQL null, and reads back as no member:
	// as the JSON value null it would put a private_kind into every such row, and move each one's
	// digest with no rule changed.
	if held := by[declared.Name].PrivateKind; held != nil {
		t.Fatalf("a profile behind a declared kind read back with private_kind %s; want none at all", held)
	}

	// The control: the two allow forms read back apart, and a document that wrote one as the
	// other is a different document.
	anyRead, noneRead := mustKind(t, by[anyPath.Name]), mustKind(t, by[noPath.Name])
	if anyRead.Allow != nil || noneRead.Allow == nil || len(noneRead.Allow) != 0 {
		t.Fatalf("the allows read back as %#v (any path) and %#v (no path); want nil and an empty list, which mean opposite things", anyRead.Allow, noneRead.Allow)
	}
	collapsed := rows
	collapsed.Profiles = append([]policyrev.ProfileRow{}, rows.Profiles...)
	collapsed.Profiles[3], _ = privateKindRow(t, noPath.Name, nil, []string{"authorization"})
	if canonicalRows(t, collapsed) == canonicalRows(t, got) {
		t.Fatal("a document with the allow of no path written as any path compares equal to the rows read; the comparison above could not tell the two apart")
	}

	// A kind given as the JSON value null is a profile with none: stored as SQL null, it reads
	// back with no member, as the profile with none does.
	nulled := declared
	nulled.Tier, nulled.PrivateKind = "human", json.RawMessage("null")
	third := applyChange(t, st, second, policyrev.Rows{Profiles: []policyrev.ProfileRow{nulled}}, nil, "third")
	var stored bool
	if err := st.Pool.QueryRow(t.Context(), `select private_kind is null from cedar_profiles where name=$1 and added_revision=$2`, declared.Name, third.Revision).Scan(&stored); err != nil || !stored {
		t.Fatalf("a private kind given as the JSON value null is stored with private_kind is null = %t, %v; want SQL null", stored, err)
	}
	after, err := store.ReadPolicyRows(t.Context(), st.Pool, third.Revision)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range after.Profiles {
		if p.Name == declared.Name && p.PrivateKind != nil {
			t.Fatalf("that profile read back with private_kind %s; want none", p.PrivateKind)
		}
	}
}

// mustKind is row's own kind, failing t for a row that holds none it can read.
func mustKind(t *testing.T, row policyrev.ProfileRow) proxyrules.Kind {
	t.Helper()
	kind, err := row.Kind("", nil)
	if err != nil || kind == nil {
		t.Fatalf("%s holds no kind of its own that reads: %+v, %v", row.Name, kind, err)
	}
	return *kind
}

// TestAPrivateKindNeedsItsProxyKind: a row that holds a kind of its own and names no proxy kind
// would be served behind nothing, since the name is what the row's kind is matched by
// (policyrev.ProfileRow.Kind), and a private kind stored as the JSON value null would read back as
// one; the table refuses both. The control is the same insert with the name written, which the
// table takes.
func TestAPrivateKindNeedsItsProxyKind(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := commitBase(t, st)
	row, _ := privateKindRow(t, "APP_OWN_KIND", nil, []string{"authorization"})
	applyChange(t, st, first, policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "APP", StoreID: "app", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Tier: "agent"}}},
		Profiles:    []policyrev.ProfileRow{row},
	}, nil, "second")
	insert := func(name, proxyKind, privateKind string) error {
		_, err := st.Pool.Exec(t.Context(), `insert into cedar_profiles
			(name,added_revision,credential,github,proxy_kind,private_kind,change_id)
			select $2::text,added_revision,'APP','{}'::jsonb,`+proxyKind+`,`+privateKind+`,change_id
			from cedar_profiles where name=$1`, row.Name, name)
		return err
	}
	for _, tc := range []struct{ what, name, proxyKind, privateKind string }{
		{"a kind of its own and no proxy kind", "APP.nameless", "''", "private_kind"},
		{"the JSON value null as its kind", "APP.null", "proxy_kind", "'null'::jsonb"},
	} {
		err := insert(tc.name, tc.proxyKind, tc.privateKind)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "23514" {
			t.Fatalf("a row with %s answered %v; want the table's check constraint (23514) to refuse it", tc.what, err)
		}
	}
	if err := insert("APP.named", "proxy_kind", "private_kind"); err != nil {
		t.Fatalf("the control, the same row with its proxy kind written, was refused: %v", err)
	}
}
