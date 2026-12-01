// packages/envoy/internal/cipher/requests/airlock_projections_test.go
//
// Test-local projections that give the assertions on an azure-login's ids back the field they
// read: AirlockSecret.Azure and airlockSplit.azure, which the production types hold as facts now,
// under the same names, with the same type and value, so each assertion keeps its expression and
// its message.
package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// airlockHeld is an airlock name as AirlockValues answers it, with the application and the tenant
// its facts name read back as the one value the assertions on the proxy's ids compare.
type airlockHeld struct {
	AirlockSecret
	Azure secrets.AzureLoginValue
}

// heldIn is values[name] as an airlockHeld, and whether values holds name.
func heldIn(values map[string]AirlockSecret, name string) (airlockHeld, bool) {
	held, named := values[name]
	if !named {
		return airlockHeld{}, false
	}
	return airlockHeld{AirlockSecret: held, Azure: azureOfFacts(held.Facts)}, true
}

// splitHeld is a split with the ids its facts name, as azureOfFacts reads them.
type splitHeld struct {
	airlockSplit
	azure secrets.AzureLoginValue
}

// splitHeldOf is split, as airlockSplitOf answered it with err, as a splitHeld.
func splitHeldOf(split airlockSplit, err error) (splitHeld, error) {
	return splitHeld{airlockSplit: split, azure: azureOfFacts(split.facts)}, err
}

// azureOfFacts is facts[slot.FactTenantID] and facts[slot.FactClientID] as an AzureLoginValue. A
// fact under any other key makes TenantID "unexpected fact " + the key, so an assertion that wants
// no ids for another kind still fails on a stray fact.
func azureOfFacts(facts map[string]string) secrets.AzureLoginValue {
	var ids secrets.AzureLoginValue
	for key, value := range facts {
		switch key {
		case slot.FactTenantID:
			ids.TenantID = value
		case slot.FactClientID:
			ids.ClientID = value
		default:
			ids.TenantID = "unexpected fact " + key
			return ids
		}
	}
	return ids
}

// TestTheProjectionsReadTheFactsAsTheAzureIDs: no facts are no ids; the tenant and the application
// are read from their keys; a fact of any other key is reported in TenantID; and a name the values
// do not hold is answered as not held.
func TestTheProjectionsReadTheFactsAsTheAzureIDs(t *testing.T) {
	t.Parallel()
	if got := azureOfFacts(nil); got != (secrets.AzureLoginValue{}) {
		t.Errorf("azureOfFacts(nil) = %+v; want the zero value", got)
	}
	if got, want := azureOfFacts(map[string]string{"tenant_id": "t", "client_id": "c"}), (secrets.AzureLoginValue{TenantID: "t", ClientID: "c"}); got != want {
		t.Errorf("azureOfFacts(tenant_id t, client_id c) = %+v; want %+v", got, want)
	}
	if got := azureOfFacts(map[string]string{"x": "y"}); got.TenantID != "unexpected fact x" {
		t.Errorf("azureOfFacts(x y) = %+v; want TenantID %q", got, "unexpected fact x")
	}
	if held, named := heldIn(map[string]AirlockSecret{}, "SHAPE_KEY"); named {
		t.Errorf("heldIn of an empty map = %+v, true; want false", held)
	}
}
