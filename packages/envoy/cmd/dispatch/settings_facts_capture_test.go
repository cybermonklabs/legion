package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_FACTS_CALLER_CAPTURE": func(t *testing.T) {
		for _, row := range []struct {
			value string
			on    bool
		}{
			{"", false},
			{"off", false},
			{"on", true},
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_FACTS_CALLER_CAPTURE": row.value})
			if boot.FactsCallerCapture != row.on {
				t.Errorf("capture %q: enabled = %v, want %v", row.value, boot.FactsCallerCapture, row.on)
			}
		}
		for _, value := range []string{"ON", "OFF", "true", "false", "1", "0", " on", "on "} {
			refusedWith(t, map[string]string{"DISPATCH_FACTS_CALLER_CAPTURE": value}, "DISPATCH_FACTS_CALLER_CAPTURE=")
		}
	},
})
