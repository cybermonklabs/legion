package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TABLE_COPIES": func(t *testing.T) {
		for value, off := range map[string]bool{"": false, "on": false, "off": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TABLE_COPIES": value}); boot.TableCopiesOff != off {
				t.Errorf("DISPATCH_TABLE_COPIES=%q: TableCopiesOff = %v, want %v", value, boot.TableCopiesOff, off)
			}
		}
		for _, value := range []string{"OFF", " off", "0", "false", "no"} {
			refusedWith(t, map[string]string{"DISPATCH_TABLE_COPIES": value}, `DISPATCH_TABLE_COPIES="`+value+`" (expected on or off)`)
		}
	},
})
