package contracts

// VerificationAppIDsSetting is the setting that names the GitHub Apps whose Dispatch verification
// runs are Dispatch's own check, which the listener (internal/webhook) and Dispatch's CI reconcile
// both read (INFRA-4843 t-v-record-mark).
const VerificationAppIDsSetting = "ENVOY_VERIFICATION_APP_ID"

// ParseVerificationAppIDs reads VerificationAppIDsSetting, a comma-separated list of GitHub App ids,
// for both programs: each id trimmed and a whole number above 0 with no leading zero
// (IsGithubAppID), in input order; blank answers none; any other entry, an empty one included, is
// refused, naming the setting and the entry.
//
// t-v-record-mark's draft holds the interface alone: the red test TestParseVerificationAppIDs pins
// the contract, and the implementation follows.
func ParseVerificationAppIDs(raw string) ([]string, error) {
	return nil, nil
}
