package core

import (
	"slices"
	"testing"
)

// TestCloseCheckInputsDifferWhenTheDeliveredMergesDiffer holds the confirmed read of an ordinary close
// to the merges it judged: a merge that a task delivered between the read and its confirmation makes
// the stored inputs differ, so the close reads its checks again (ConfirmCloseCheckRead).
func TestCloseCheckInputsDifferWhenTheDeliveredMergesDiffer(t *testing.T) {
	one := CloseCheckInputs{Deliveries: []CloseCheckDelivery{{Repository: "acme/widgets", Branch: "main", Merge: "a", Pull: 1}}}
	two := CloseCheckInputs{Deliveries: append(slices.Clone(one.Deliveries), CloseCheckDelivery{Repository: "acme/widgets", Branch: "main", Merge: "b", Pull: 2})}
	if !one.Equal(one) || !one.EqualBesideApproval(one) {
		t.Fatalf("inputs with one delivered merge differ from themselves: %+v", one)
	}
	for name, other := range map[string]CloseCheckInputs{"another merge delivered": two, "no merge delivered": {}} {
		if one.Equal(other) || one.EqualBesideApproval(other) {
			t.Errorf("%s: inputs with the delivered merges %+v equal inputs with %+v", name, one.Deliveries, other.Deliveries)
		}
	}
}
