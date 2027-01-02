package census

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEachCLIEnvelopeVectorDecodesToItsReadingOrReason(t *testing.T) {
	t.Parallel()
	verdicts := map[string]ReasonCode{
		"released-row-yields-the-observed-reading":                          "",
		"no-row-without-callout-reads-yields-a-reading":                     "",
		"no-row-with-callout-reads-yields-no-reading":                       ReasonHoldUnreadable,
		"unlisted-verified-google-reader-yields-no-reading":                 ReasonHoldUnreadable,
		"token-for-another-audience-yields-no-reading":                      ReasonHoldUnreadable,
		"unverified-google-email-yields-no-reading":                         ReasonHoldUnreadable,
		"reader-account-the-workload-may-not-impersonate-yields-no-reading": ReasonTokenMint,
		"held-row-yields-no-reading":                                        ReasonHoldActive,
		"unreadable-hub-statefulset-yields-no-reading":                      ReasonReadFailed,
		"database-release-thirty-seconds-old-yields-no-reading":             ReasonHoldRecentRelease,
		"future-stored-release-yields-no-reading":                           ReasonHoldUnreadable,
		"fixture-database-clock-overrides-local-release-age":                ReasonHoldRecentRelease,
		"missing-handler-clock-yields-no-reading":                           ReasonHoldUnreadable,
		"malformed-handler-clock-yields-no-reading":                         ReasonHoldUnreadable,
		"handler-only-clock-field-rename-yields-no-reading":                 ReasonHoldUnreadable,
		"inconsistent-handler-effective-phase-yields-no-reading":            ReasonHoldUnreadable,
		"the-readers-forged-row-gives-the-routes-refusal":                   ReasonHoldUnreadable,
	}
	paths, err := filepath.Glob(filepath.Join("testdata", "cli-envelopes", "*.json"))
	require.NoError(t, err)
	var names []string
	for _, path := range paths {
		names = append(names, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(verdicts)), names)
	provenance := Provenance{RunID: "9007199254740993", Attempt: "2", Commit: strings.Repeat("a", 40)}
	for name, want := range verdicts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			output, err := os.ReadFile(filepath.Join("testdata", "cli-envelopes", name+".json"))
			require.NoError(t, err)
			printed, result, err := DecodeEnvelope(string(output))
			require.NoError(t, err)
			require.Equal(t, provenance, printed)
			if want == "" {
				require.NotNil(t, result.Reading, "%+v", result.NoReading)
				return
			}
			require.NotNil(t, result.NoReading)
			require.Equal(t, want, result.NoReading.Code, result.NoReading.Message)
		})
	}
}
