package contracts

import (
	"fmt"
	"strings"
)

// VerificationAppEnvVar names the Apps allowed to post Dispatch verification.
const VerificationAppEnvVar = "ENVOY_VERIFICATION_APP_ID"

// ParseVerificationAppIDs keeps webhook intake and CI reconciliation on the same App allow-list.
func ParseVerificationAppIDs(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	ids := strings.Split(value, ",")
	for i, id := range ids {
		id = strings.TrimSpace(id)
		if !IsGithubAppID(id) {
			return nil, fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", VerificationAppEnvVar, id)
		}
		ids[i] = id
	}
	return ids, nil
}
