package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func spacedBackfill(t *testing.T, settings map[string]string) (code int, out string, requests []backfillRequest, gaps []time.Duration) {
	t.Helper()
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	rig.openPR(2, backfillSHA(2))
	maps.Copy(rig.env, settings)
	code, out = rig.run("--steady-hour", "acme=0")
	requests = rig.github.seen()
	calls := tokenCalls(requests, "acme")
	for i := 1; i < len(calls); i++ {
		gaps = append(gaps, calls[i].at.Sub(calls[i-1].at))
	}
	return code, out, requests, gaps
}

func TestTheBackfillRefusesTheSpacingSettingWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		settings map[string]string
		want     string
	}{
		{"without the hooks", map[string]string{backfillSpacingSetting: "50ms"},
			"ci-backfill: DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_BACKFILL_SPACING\n"},
		{"with the hooks off", map[string]string{"DISPATCH_TEST_HOOKS": "0", backfillSpacingSetting: "50ms"},
			"ci-backfill: DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_BACKFILL_SPACING\n"},
		{"no positive duration", map[string]string{"DISPATCH_TEST_HOOKS": "1", backfillSpacingSetting: "0s"},
			"ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING=\"0s\" (expected a positive Go duration)\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, out, requests, _ := spacedBackfill(t, c.settings)
			if code != 2 || out != c.want {
				t.Errorf("the backfill exited %d saying %q, want exit 2 saying %q", code, out, c.want)
			}
			if len(requests) != 0 {
				t.Errorf("the refused backfill sent %v", requests)
			}
		})
	}
}

func TestTheBackfillSpacesEachInstallationsCallsAsTheSpacingSettingSays(t *testing.T) {
	t.Parallel()
	const spacing = 50 * time.Millisecond
	code, out, _, gaps := spacedBackfill(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", backfillSpacingSetting: spacing.String()})
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	if len(gaps) != 7 {
		t.Fatalf("acme's token made %d calls, want 4 for each of the 2 heads:\n%s", len(gaps)+1, out)
	}
	if least := slices.Min(gaps); least != spacing || slices.Max(gaps) >= time.Second {
		t.Errorf("acme's calls went %v apart, want each at least %s and less than 1s, the least %s", gaps, spacing, spacing)
	}
	if want := "ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING: each installation's calls go at least 50ms apart, in place of 1s\n"; !strings.HasPrefix(out, want) {
		t.Errorf("the output does not start with %q:\n%s", want, out)
	}
}

func TestTheBackfillKeepsOneSecondBetweenCallsWithoutTheSpacingSetting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		settings map[string]string
	}{
		{"unset", nil},
		{"the hooks alone", map[string]string{"DISPATCH_TEST_HOOKS": "1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, out, _, gaps := spacedBackfill(t, c.settings)
			if code != 0 {
				t.Fatalf("the backfill exited %d:\n%s", code, out)
			}
			if len(gaps) != 7 {
				t.Fatalf("acme's token made %d calls, want 4 for each of the 2 heads:\n%s", len(gaps)+1, out)
			}
			if least := slices.Min(gaps); least != time.Second {
				t.Errorf("acme's calls went %v apart, want each at least 1s, the least 1s", gaps)
			}
			if strings.Contains(out, backfillSpacingSetting) {
				t.Errorf("the output names %s:\n%s", backfillSpacingSetting, out)
			}
		})
	}
}
