package main

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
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
	"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": func(t *testing.T) {
		const name = "DISPATCH_TEXT_FILL_PAUSE_BACKENDS"
		for value, want := range map[string]int{"": textversions.DefaultPauseBackends, "1": 1, " 21 ": 21} {
			if got := resolveWith(t, map[string]string{name: value}).TextFillPauseBackends; got != want {
				t.Errorf("%s=%q: TextFillPauseBackends = %d, want %d", name, value, got, want)
			}
		}
		for _, value := range []string{"0", "-1", "2.5"} {
			refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s=%q (expected a positive integer)", name, value))
		}
	},
	"DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
		const name = "DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND"
		for value, want := range map[string]int64{"": 2 << 20, " 104857600 ": 100 << 20} {
			if got := resolveWith(t, map[string]string{name: value}).TextFillEndsPacing.WALBytesPerSecond; got != want {
				t.Errorf("%s=%q: the rate is %d, want %d", name, value, got, want)
			}
		}
		for _, value := range []string{"0", "-1", "2 MiB"} {
			refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s=%q (expected a positive whole number of bytes", name, value))
		}
	},
})
