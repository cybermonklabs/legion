package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CREATE_INDEX_DEFERRAL": func(t *testing.T) {
		// on or off, unset off, handed to the document service (documentDeps), whose creates
		// read it (docs.Deps.CreateIndexDeferral); any other value refuses the boot, naming
		// the variable.
		for value, on := range map[string]bool{"": false, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_CREATE_INDEX_DEFERRAL": value})
			if boot.CreateIndexDeferral != on {
				t.Errorf("DISPATCH_CREATE_INDEX_DEFERRAL=%q: CreateIndexDeferral = %v, want %v", value, boot.CreateIndexDeferral, on)
			}
			if deps := documentDeps(boot, "", docs.Deps{}); deps.CreateIndexDeferral != on {
				t.Errorf("DISPATCH_CREATE_INDEX_DEFERRAL=%q: the document service is handed CreateIndexDeferral = %v, want %v", value, deps.CreateIndexDeferral, on)
			}
		}
		for _, value := range []string{"ON", "On", " on", "1", "true", "yes", "no", "0"} {
			refusedWith(t, map[string]string{"DISPATCH_CREATE_INDEX_DEFERRAL": value}, `DISPATCH_CREATE_INDEX_DEFERRAL="`+value+`" (expected on or off)`)
		}
	},
})
