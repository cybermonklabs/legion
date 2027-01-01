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

var _ = declareSettingGroup(settingGroup{
	Order: 86,
	Settings: []setting{
		{Name: "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", Default: "`off`", Required: "no",
			Description: "Set to `on` to make the merge bot gate count no pass at an earlier head of a `before_merge` check that CI does not run, after a merge of the base into a pull request: at the merge commit such a check needs a new result or a carry recorded with `dispatch result --carried-from`, and until then the gate lists it as failing. The gate still records the carry of the producer's receipt to that commit, so the merger can launch and record the check's decision. On also ends the merge bot's interim waiver of such a check that names no branch and holds no result at the head, so the pull request stays out until a result or a carry is there. Unset or `off` keeps the reuse: the gate counts such a check's pass at the head the producer reported for the merge of the base, and stores no result there. Switched off after it was on, a carry that the gate kept while it was on no longer lets the merger launch. Any other value refuses startup. Leave it off until the Legion daemons in service tell the merger, tester and reviewer to record that decision, and every production worker image has `dispatch result --carried-from`."},
	},
})
