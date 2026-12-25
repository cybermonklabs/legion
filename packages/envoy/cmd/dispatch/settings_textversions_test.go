package main

import (
	"fmt"
	"testing"
	"time"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReadTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT unset: SearchFillReadTimeout = %v, want 0 (searchFillBounds' client deadline, four seconds past the statement timeout)", boot.SearchFillReadTimeout)
		}
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
		})
		if boot.SearchFillReadTimeout != stagedPastTheRun {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: SearchFillReadTimeout = %v, want %v", boot.SearchFillReadTimeout, stagedPastTheRun)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "6s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="6s" (expected longer than 6s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1.5s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="1.5s" (expected longer than 1.5s`)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"}); boot.SearchFillReadTimeout != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=2s past a 1.5s statement timeout: SearchFillReadTimeout = %v, want 2s", boot.SearchFillReadTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{})
		if boot.SearchFillLockTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: SearchFillLockTimeout = %v, want 0 (searchFillTableLockTimeout's five seconds)", boot.SearchFillLockTimeout)
		}
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: 5 * time.Second, statement: 6 * time.Second, client: 10 * time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: the reads' bounds are %+v, want a deployment's %+v", got, want)
		}
		const quick = 500 * time.Millisecond
		boot = resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quick.String(),
		})
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: quick, statement: quick + time.Second, client: quick + 5*time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%s: the reads' bounds are %+v, want %+v", quick, got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
			`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY"
		if boot := resolveWith(t, nil); boot.SearchFillStandbyRetry != 0 {
			t.Errorf("%s unset: SearchFillStandbyRetry = %v, want 0 (the default interval)", name, boot.SearchFillStandbyRetry)
		}
		for _, want := range []time.Duration{500 * time.Millisecond, 10 * time.Second} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.SearchFillStandbyRetry != want {
				t.Errorf("%s=%s: SearchFillStandbyRetry = %v, want %v", name, want, boot.SearchFillStandbyRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
			name+`="11s" (expected at most 10s`)
		refusedWith(t, map[string]string{name: "500ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReleaseTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT unset: SearchFillReleaseTimeout = %v, want 0 (the fill's hold renewal interval, five seconds)", boot.SearchFillReleaseTimeout)
		}
		const quick = 90 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quick.String()}); boot.SearchFillReleaseTimeout != quick {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT: SearchFillReleaseTimeout = %v, want %v", boot.SearchFillReleaseTimeout, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5s"}); boot.SearchFillReleaseTimeout != 5*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=5s: SearchFillReleaseTimeout = %v, want 5s", boot.SearchFillReleaseTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5.001s"},
			`DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT="5.001s" (expected at most 5s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "90ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_SEARCH_FILL": func(t *testing.T) {
		for value, off := range map[string]bool{"": false, "on": false, "off": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}); boot.SearchFillOff != off {
				t.Errorf("DISPATCH_SEARCH_FILL=%q: SearchFillOff = %v, want %v", value, boot.SearchFillOff, off)
			}
		}
		for _, value := range []string{"OFF", "Off", " off", "0", "false", "no", "yes", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}, `DISPATCH_SEARCH_FILL="`+value+`" (expected on or off)`)
		}
	},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD"
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.SearchFillShortHold {
			t.Errorf("%s=1 did not select the shorter hold", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.SearchFillShortHold {
			t.Errorf("%s unset selected the shorter hold", name)
		}
	},
})
