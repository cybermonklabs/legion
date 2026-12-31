package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CREATE_HELD_PLAN_FIELDS": func(t *testing.T) {
		t.Parallel()
		for value, want := range map[string]bool{"": false, "off": false, "on": true} {
			if got := resolveWith(t, map[string]string{"DISPATCH_CREATE_HELD_PLAN_FIELDS": value}).CreateHeldPlanFields; got != want {
				t.Errorf("DISPATCH_CREATE_HELD_PLAN_FIELDS=%q: CreateHeldPlanFields = %t, want %t", value, got, want)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_CREATE_HELD_PLAN_FIELDS": "true"}, `DISPATCH_CREATE_HELD_PLAN_FIELDS="true"`)
	},
})
