package main

import (
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ISSUE_CREATE_SCOPE": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_SCOPE": "on"})
		if !boot.IssueCreateScope {
			t.Error("DISPATCH_ISSUE_CREATE_SCOPE=on: IssueCreateScope false")
		}
		for name, overrides := range map[string]map[string]string{
			"unset": {},
			"off":   {"DISPATCH_ISSUE_CREATE_SCOPE": "off"},
		} {
			boot := resolveWith(t, overrides)
			if boot.IssueCreateScope {
				t.Errorf("DISPATCH_ISSUE_CREATE_SCOPE %s: IssueCreateScope true", name)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_SCOPE": "yes"}, `DISPATCH_ISSUE_CREATE_SCOPE="yes"`)
	},
})
