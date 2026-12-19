package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_NEW_ISSUE_LABEL": func(t *testing.T) {
		// The label an issue the bar files from a person's typed words carries, trimmed as
		// every other name of the table is, and empty when nothing names one.
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_LABEL": " from-the-bar "}); boot.NewIssueLabel != "from-the-bar" {
			t.Errorf("NewIssueLabel = %q", boot.NewIssueLabel)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueLabel != "" {
			t.Errorf("unset: NewIssueLabel = %q, want the issue to carry no label", boot.NewIssueLabel)
		}
	},
	"DISPATCH_NEW_ISSUE_SESSION": func(t *testing.T) {
		// The session that issue is routed to, and that its first message goes to; unset, the
		// issue is still made and no conversation is started on it.
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_SESSION": " 0199e2a0-1111-7000-8000-000000000001 "}); boot.NewIssueSession != "0199e2a0-1111-7000-8000-000000000001" {
			t.Errorf("NewIssueSession = %q", boot.NewIssueSession)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueSession != "" {
			t.Errorf("unset: NewIssueSession = %q, want no conversation started", boot.NewIssueSession)
		}
	},
	"DISPATCH_PARENT_STATUS_RULE": func(t *testing.T) {
		// Its reader: R25's fix at boot (api.RunParentStatusFixAtBoot), whose answer is the rule
		// main builds the server with (TestTheServerAnswersOnlyAfterTheParentStatusFix boots the
		// binary with it). Unset or off, the fix answers the rule off and reads nothing, so it is
		// given no database.
		for _, overrides := range []map[string]string{{}, {"DISPATCH_PARENT_STATUS_RULE": "off"}} {
			boot := resolveWith(t, overrides)
			if boot.ParentStatusRule {
				t.Errorf("%v: ParentStatusRule true, want the rule off", overrides)
			}
			if rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{}, nil, boot.ParentStatusRule); err != nil || rule.On() {
				t.Errorf("%v: the boot's fix answered the rule on=%t and %v, want the rule off and no error", overrides, rule.On(), err)
			}
		}
		// On, the fix runs over the database, which holds no issue, and answers the rule on once
		// its record is there.
		boot := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "on"})
		if !boot.ParentStatusRule {
			t.Error("DISPATCH_PARENT_STATUS_RULE=on: ParentStatusRule false, want the rule on")
		}
		database := storetest.Open(t)
		rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{Store: database}, storetest.Leases(t, database.Pool), boot.ParentStatusRule)
		if err != nil || !rule.On() {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the boot's fix answered the rule on=%t and %v, want the rule on and no error", rule.On(), err)
		}
		var recorded bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from parent_status_fix)`).Scan(&recorded); err != nil || !recorded {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the record of the fix is there=%t (%v), want it written", recorded, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "yes"}, `DISPATCH_PARENT_STATUS_RULE="yes"`)
	},
})
