package policy_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestANameTwoSecretsHoldIsRefusedNamingBoth: a store whose names are not unique lists one
// listing for a name two secrets hold, marked with the source of each
// (secretstore.Listing.Duplicates), as the 1Password store does for two active items of one
// title. The loader refuses that name, since no one of the two is the secret a session asks for,
// and its refusal names both sources so the owner can archive one. The refusal comes before any
// tag or key check, which this pins by giving the duplicated secret tags the loader would refuse
// for another reason: the reason must still be name-duplicated.
//
// A single-name reread answers the same way as the full load, since the policy rereads one name
// on every reload and must not start serving what the load refused.
//
// Control: TestANameTwoSecretsHoldIsServedWithoutTheRefusal, below, turns the duplicate branch off
// and shows the ambiguous name is then served, which is what the refusal prevents.
func TestANameTwoSecretsHoldIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	store, sources := duplicatedNameStore(t)
	loader := policytest.Loader(store)

	set, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, served := set.Secrets["TWO_ITEMS"]; served {
		t.Fatalf("the load served TWO_ITEMS, which two secrets hold; no one of them is the secret asked for")
	}
	got, refused := set.Refused[policytest.ID("TWO_ITEMS")]
	if !refused {
		t.Fatalf("the load refused %v; want TWO_ITEMS refused", slicesOf(set.Refused))
	}
	if got.Reason != policy.ReasonNameDuplicated {
		t.Errorf("the refusal's reason is %q, want %q: a duplicated name is refused before its tags are weighed, and this secret's owner tag is malformed too", got.Reason, policy.ReasonNameDuplicated)
	}
	for _, source := range sources {
		if !strings.Contains(got.Detail, source) {
			t.Errorf("the refusal's detail is %q, which does not name %s; it must name each secret holding the name, so the owner can archive one", got.Detail, source)
		}
	}

	// The reload rereads one name (LoadOne), and must refuse it as the load did.
	one, err := loader.LoadOne(context.Background(), "TWO_ITEMS")
	if err != nil {
		t.Fatalf("LoadOne: %v", err)
	}
	if one.Served {
		t.Fatalf("the single-name reread served TWO_ITEMS")
	}
	if one.Reason != policy.ReasonNameDuplicated {
		t.Errorf("the single-name reread refused TWO_ITEMS for %q, want %q", one.Reason, policy.ReasonNameDuplicated)
	}

	// The well-named secret beside it is served, so the refusal is this name's alone.
	if _, served := set.Secrets["ONE_ITEM"]; !served {
		t.Errorf("the load left out ONE_ITEM, which one secret holds: %v", slicesOf(set.Refused))
	}
}

// TestANameTwoSecretsHoldIsServedWithoutTheRefusal is the control: with the loader's duplicate
// branch gone (policy.RefuseDuplicatesForTest(false)), a name two secrets hold is served, which is
// the fault the refusal exists to stop, since the loader then hands out one of the two as if it
// were the secret asked for. The secret here carries valid tags, unlike the one above, so nothing
// but the duplicate branch could refuse it: with the branch off it must be served.
func TestANameTwoSecretsHoldIsServedWithoutTheRefusal(t *testing.T) {
	policy.RefuseDuplicatesForTest(t, false)
	store := duplicating{
		Store:   memory.New(policytest.Secret("TWO_ITEMS", owner, policy.TierAgent, "v")),
		id:      policytest.ID("TWO_ITEMS"),
		sources: []string{"onepassword:vault0000000000000000000aa/fakeitem000000000000000001", "onepassword:vault0000000000000000000aa/fakeitem000000000000000002"},
	}
	set, err := policytest.Loader(store).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, served := set.Secrets["TWO_ITEMS"]; !served {
		t.Fatalf("control: with the duplicate branch off the loader did not serve TWO_ITEMS (refused %+v), so the refusal's test cannot show what the refusal prevents", set.Refused[policytest.ID("TWO_ITEMS")])
	}
}

// duplicatedNameStore is a store holding ONE_ITEM, which one secret holds, and TWO_ITEMS, which
// two do: its listing carries both sources (Duplicates) and tags the loader would refuse for
// another reason, so a refusal that reads the tags first would say something else.
func duplicatedNameStore(t *testing.T) (secretstore.Store, []string) {
	t.Helper()
	ambiguous := policytest.Secret("TWO_ITEMS", owner, policy.TierAgent, "v")
	ambiguous.Tags[policy.TagOwner] = "octocat" // malformed: a login, not an address
	store := memory.New(policytest.Secret("ONE_ITEM", owner, policy.TierAgent, "v"), ambiguous)
	sources := []string{
		"onepassword:vault0000000000000000000aa/fakeitem000000000000000001",
		"onepassword:vault0000000000000000000aa/fakeitem000000000000000002",
	}
	return duplicating{Store: store, id: policytest.ID("TWO_ITEMS"), sources: sources}, sources
}

// duplicating is a store that marks one name as held by more than one secret, as a store whose
// names are not unique lists it.
type duplicating struct {
	secretstore.Store
	id      string
	sources []string
}

func (d duplicating) mark(ls secretstore.Listing) secretstore.Listing {
	if ls.ID == d.id {
		ls.Duplicates = d.sources
	}
	return ls
}

func (d duplicating) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, err := d.Store.List(ctx, prefix, opts)
	for i, ls := range listings {
		listings[i] = d.mark(ls)
	}
	return listings, err
}

func (d duplicating) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	ls, err := d.Store.Describe(ctx, id, opts)
	return d.mark(ls), err
}

// slicesOf names the refused secrets, for a failure that must say what was refused instead.
func slicesOf(refused map[string]policy.Refusal) []string {
	names := make([]string, 0, len(refused))
	for id := range refused {
		names = append(names, id)
	}
	return names
}
