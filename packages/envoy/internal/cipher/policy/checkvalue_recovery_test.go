package policy_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestACheckThatPassedElsewhereEndsAParkedCheckAtOnce: a serving broker parks the check of a
// github-app-kms value after 3 failures; GitHub then recovers, and a check made outside Current with
// the broker's own GitHub App minter, as a release's mint makes one, passes:
//   - same_key_version: that check is of the same App and key version, and the next reload, well
//     inside the hour after the park, checks the value, ends the park and writes
//     ValueReadRecoveredMessage, asking GitHub nothing more than the check that passed did;
//   - other_key_version: that check is of another key version of the same App, and the next reload
//     asks nothing and recovers nothing.
//
// Named revert: drop the check that passed elsewhere from the wake, and same_key_version's reload
// recovers nothing.
func TestACheckThatPassedElsewhereEndsAParkedCheckAtOnce(t *testing.T) {
	for _, row := range []struct {
		name, elsewhere, version string
		recovers                 bool
	}{
		{name: "same_key_version", elsewhere: "APP_KEY", version: policytest.FixtureKMSKeyVersion, recovers: true},
		{name: "other_key_version", elsewhere: "APP_KEY_2", version: secondKMSKeyVersion},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := policytest.CaptureLog(t)
			p := startServingPark(t, parkStore(), func(loader *policy.Loader, app secrets.GitHubApp) {
				loader.ValueChecked = app.ValueChecked
			}, policytest.AppProfile("APP_KEY"))
			p.reloadUntil(parkStart.Add(10 * time.Minute))
			if got := p.github.total(); got != 3 {
				t.Fatalf("with GitHub failing the boot and the first two reloads sent %d GET /app; want 3, and the check parked", got)
			}
			p.github.fail(false)
			if err := p.github.app().CheckValue(t.Context(), row.elsewhere, policy.TypeGitHubAppKMS, kmsValue(row.version)); err != nil || p.github.total() != 4 || p.github.passes() != 1 {
				t.Fatalf("the check of %s outside Current = %v, after %d GET /app in all, %d answered with the App; want it passing, 4 and 1", row.elsewhere, err, p.github.total(), p.github.passes())
			}
			gained := logChecker(logged)
			p.reload()
			recovered := strings.Contains(gained(), policy.ValueReadRecoveredMessage)
			if got := p.github.total(); recovered != row.recovers || got != 4 {
				t.Fatalf("the reload 5 minutes after the park, after a check of %s passed elsewhere, recovered APP_KEY's read %t and sent %d GET /app in all; want recovered %t, and none more, 4",
					row.version, recovered, got, row.recovers)
			}
		})
	}
}
