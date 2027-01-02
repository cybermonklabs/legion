package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_EDITOR_CODE": func(t *testing.T) {
		t.Parallel()
		for value, want := range map[string]bool{"": false, "off": false, "on": true} {
			if got := resolveWith(t, map[string]string{"DISPATCH_EDITOR_CODE": value}).EditorCode; got != want {
				t.Errorf("DISPATCH_EDITOR_CODE=%q: EditorCode = %t, want %t", value, got, want)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_EDITOR_CODE": "true"}, `DISPATCH_EDITOR_CODE="true" (expected on or off)`)
	},
})
