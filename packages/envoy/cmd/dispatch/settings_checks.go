package main

import (
	"fmt"
	"strconv"
	"strings"
)

func verdictAppID(env settingValues) (string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_VERDICT_APP_ID"))
	if raw == "" {
		return "", nil
	}
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
		return strconv.FormatUint(id, 10), nil
	}
	return "", fmt.Errorf("DISPATCH_VERDICT_APP_ID=%q (expected the verdict App's numeric ID)", raw)
}

var _ = declareSettingGroup(settingGroup{
	Order: 810,
	Settings: []setting{
		{Name: "DISPATCH_VERDICT_APP_ID", Required: "no",
			Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the merge window's view of a head's checks takes a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the window takes no `tester` or `architect` run."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1370,
	Settings: []setting{
		{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` to run the first legacy CI reconcile pass at startup. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often the legacy CI reconcile runs in a test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", Default: "the CI reconcile interval after the pass starts", Required: "no",
			Description: "When a legacy CI reconcile pass ends in a test process. Accepts an RFC 3339 moment or `none` for no end. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
