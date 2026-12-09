package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CANONICAL_WORKFLOWS_ENABLED": func(t *testing.T) {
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
