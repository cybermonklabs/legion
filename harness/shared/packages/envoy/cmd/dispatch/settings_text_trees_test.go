package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEXT_TREE_FILL": func(t *testing.T) {
		for value, off := range map[string]bool{"": false, "on": false, "off": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEXT_TREE_FILL": value}); boot.TextTreeFillOff != off {
				t.Errorf("DISPATCH_TEXT_TREE_FILL=%q: TextTreeFillOff = %v, want %v", value, boot.TextTreeFillOff, off)
			}
		}
		for _, value := range []string{"OFF", "Off", " off", "0", "false", "no", "yes", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_TEXT_TREE_FILL": value}, `DISPATCH_TEXT_TREE_FILL="`+value+`" (expected on or off)`)
		}
	},
})
