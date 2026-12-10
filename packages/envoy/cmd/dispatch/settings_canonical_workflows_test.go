package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CANONICAL_WORKFLOWS_ENABLED": func(t *testing.T) {
		// true permits new canonical work operations and is handed to the router, which passes it
		// to the API's dependencies (routes.BuildAppContext). The router shows no dependencies, so
		// the case checks the hand-off to it, as the DISPATCH_LEGION_STATUS_SCOPE case does.
		for _, test := range []struct {
			name string
			env  map[string]string
			want bool
		}{
			{name: "unset", env: map[string]string{}},
			{name: "false", env: map[string]string{"DISPATCH_CANONICAL_WORKFLOWS_ENABLED": "false"}},
			{name: "true", env: map[string]string{"DISPATCH_CANONICAL_WORKFLOWS_ENABLED": "true"}, want: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				boot := resolveWith(t, test.env)
				if boot.CanonicalWorkflowsEnabled != test.want {
					t.Errorf("CanonicalWorkflowsEnabled = %t, want %t", boot.CanonicalWorkflowsEnabled, test.want)
				}
				if options := appContextOptions(boot, routes.AppContextOptions{}); options.CanonicalWorkflowsEnabled != test.want {
					t.Errorf("the router is handed CanonicalWorkflowsEnabled = %t, want %t", options.CanonicalWorkflowsEnabled, test.want)
				}
			})
		}
		for _, value := range []string{"1", "on", "yes"} {
			t.Run("refuse "+value, func(t *testing.T) {
				refusedWith(t, map[string]string{"DISPATCH_CANONICAL_WORKFLOWS_ENABLED": value},
					`DISPATCH_CANONICAL_WORKFLOWS_ENABLED="`+value+`" (expected true, false or unset)`)
			})
		}
	},
})
