package contracts

import (
	"fmt"
	"strings"
)

// VerificationAppIDsSetting is the setting that names the GitHub Apps whose Dispatch verification
// runs are Dispatch's own check, which the listener (internal/webhook) and Dispatch's CI reconcile
// both read.
const VerificationAppIDsSetting = "ENVOY_VERIFICATION_APP_ID"

// ParseVerificationAppIDs reads VerificationAppIDsSetting, a comma-separated list of GitHub App ids,
// for both programs, so a cutover can name both Apps in one apply: each id trimmed and a whole
// number above 0 with no leading zero (IsGithubAppID), in input order. A blank value answers none.
// Any other entry, an empty one included, is refused, naming the setting and the entry.
func ParseVerificationAppIDs(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	entries := strings.Split(raw, ",")
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		id := strings.TrimSpace(entry)
		if !IsGithubAppID(id) {
			return nil, fmt.Errorf("%s entry %q is not a GitHub App id: a whole number above 0, with no leading zero", VerificationAppIDsSetting, id)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
