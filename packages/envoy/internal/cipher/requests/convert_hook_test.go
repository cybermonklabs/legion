package requests_test

import (
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

func init() {
	requests.ConvertFixture = func(set *policy.Set, profiles policy.Profiles, app string, source policy.Secret, owner, appID, unserved string) (policyrev.Rows, error) {
		inputs := cedarconvert.Inputs{
			Set: set, Profiles: profiles,
			Sources: map[string]policy.Secret{app: source},
			Owners:  map[string]string{app: owner},
			AppIDs:  map[string]string{app: appID},
		}
		if unserved != "" {
			inputs.Unserved = map[string]string{app: unserved}
		}
		change, err := cedarconvert.Convert(inputs)
		return change.Put, err
	}
}
