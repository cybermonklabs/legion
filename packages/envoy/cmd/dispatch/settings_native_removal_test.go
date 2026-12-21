package main

import (
	"strings"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_NATIVE_REMOVAL_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": "on"}); !boot.NativeRemovalStep {
			t.Error("DISPATCH_NATIVE_REMOVAL_STEP=on: NativeRemovalStep false, want true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": "off"}); boot.NativeRemovalStep {
			t.Error("DISPATCH_NATIVE_REMOVAL_STEP=off: NativeRemovalStep true, want false")
		}
		absent := signInEnvironment(nil)
		delete(absent, "DISPATCH_NATIVE_REMOVAL_STEP")
		if _, err := resolveBootConfig(envGetter(absent)); err == nil || !strings.Contains(err.Error(), "DISPATCH_NATIVE_REMOVAL_STEP") {
			t.Errorf("DISPATCH_NATIVE_REMOVAL_STEP absent: err = %v, want a refusal naming it", err)
		}
		for _, value := range []string{"", "yes"} {
			refusedWith(t, map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": value}, `DISPATCH_NATIVE_REMOVAL_STEP="`+value+`"`)
		}
	},
})
