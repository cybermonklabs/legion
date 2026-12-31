package main

import "strconv"

func verdictAppID(env settingValues) (string, error) {
	id, set, err := integerSetting(env, "DISPATCH_VERDICT_APP_ID")
	if err != nil || !set {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
}

var _ = declareSettingGroup(settingGroup{
	Order: 81,
	Settings: []setting{
		{Name: "DISPATCH_VERDICT_APP_ID", Required: "no", Integer: verdictAppNumber,
			Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the merge window's view of a head's checks takes a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the window takes no `tester` or `architect` run."},
	},
})
