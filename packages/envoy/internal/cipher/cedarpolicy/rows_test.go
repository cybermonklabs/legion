package cedarpolicy

import (
	"strings"
	"testing"

	"github.com/cedar-policy/cedar-go/types"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func checkedCredential() policyrev.CredentialRow {
	return policyrev.CredentialRow{Name: "GITHUB_APP", StoreID: "projects/p/secrets/github-app", Attributes: policyrev.CredentialAttributes{
		Kind: "github-app", Owner: "ada@example.com", Tier: "agent", Project: "INFRA", Proxied: true,
		Accounts: []string{"Acme"}, AppID: "1234", Legacy: map[string]string{"type": "github-app"},
	}}
}

// TestRowEntitiesCheckedAgainstTheSchema requires the strict validator to refuse an entity whose
// attributes the schema does not declare, and to accept the rows the write path stores. The
// control runs the same faulty entity with the validation dropped: it is accepted there, so the
// refusal above is the validator's, and a build without it stores rows no decision can read.
func TestRowEntitiesCheckedAgainstTheSchema(t *testing.T) {
	row := checkedCredential()
	if err := CheckCredentialEntity(row); err != nil {
		t.Fatalf("refused a credential row the decision reads: %v", err)
	}
	profile := policyrev.ProfileRow{Name: "GITHUB_APP.read", Credential: row.Name, GitHub: []byte(`{}`), Tier: "human"}
	if err := CheckProfileEntity(profile, row); err != nil {
		t.Fatalf("refused a profile row the decision reads: %v", err)
	}
	id, attributes, accounts := credentialEntity(row)
	attributes["escalation"] = types.String("an attribute the schema does not declare")
	if err := checkEntity(validatorEntity, id, attributes, nil, accounts); err == nil {
		t.Error("the strict validator accepted an attribute the schema lacks")
	}
	if err := checkEntity(nil, id, attributes, nil, accounts); err != nil {
		t.Errorf("with the validation dropped the faulty entity was still refused, so the check above proves nothing: %v", err)
	}
}

func TestProfileEntityNeedsItsOwnCredential(t *testing.T) {
	row := checkedCredential()
	profile := policyrev.ProfileRow{Name: "OTHER.read", Credential: "OTHER_APP", GitHub: []byte(`{}`)}
	err := CheckProfileEntity(profile, row)
	if err == nil || !strings.Contains(err.Error(), "OTHER_APP") {
		t.Fatalf("CheckProfileEntity with another credential = %v; want an error naming the credential the profile holds", err)
	}
}
