package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// ConvertFixture is cedarconvert.Convert of one App, which convert_hook_test.go sets. unserved is why the
// tags serve that App to nobody, and "" for one they serve. cedarconvert imports config, which imports
// api, which imports this package, so a file of package requests may not import it, and a file of package
// requests_test may.
var ConvertFixture func(set *policy.Set, profiles policy.Profiles, app string, source policy.Secret, owner, appID, unserved string) (policyrev.Rows, error)

// convertedRows is the rows the conversion writes for app alone, which the tags serve.
func convertedRows(t *testing.T, set *policy.Set, profiles policy.Profiles, app string, source policy.Secret, owner, appID string) policyrev.Rows {
	t.Helper()
	return convertedUnserved(t, set, profiles, app, source, owner, appID, "")
}

// convertedUnserved is convertedRows for an App that the tags serve to nobody, for the reason unserved.
func convertedUnserved(t *testing.T, set *policy.Set, profiles policy.Profiles, app string, source policy.Secret, owner, appID, unserved string) policyrev.Rows {
	t.Helper()
	if ConvertFixture == nil {
		t.Fatal("no conversion is set: convert_hook_test.go is not in this test binary")
	}
	rows, err := ConvertFixture(set, profiles, app, source, owner, appID, unserved)
	if err != nil {
		t.Fatalf("convert the fixture: %v", err)
	}
	return rows
}
