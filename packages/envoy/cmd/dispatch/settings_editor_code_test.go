package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_EDITOR_CODE": func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"", "off"} {
			if resolveWith(t, map[string]string{"DISPATCH_EDITOR_CODE": value}).EditorCode {
				t.Errorf("DISPATCH_EDITOR_CODE=%q: EditorCode is set, want the Go code", value)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_EDITOR_CODE": "on"}, errNoEditorCode.Error())
		refusedWith(t, map[string]string{"DISPATCH_EDITOR_CODE": "true"}, `DISPATCH_EDITOR_CODE="true" (expected on or off)`)
	},
})
