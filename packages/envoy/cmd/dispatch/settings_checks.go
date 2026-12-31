package main

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

func verificationAppIDs(env settingValues) ([]string, error) {
	return contracts.ParseVerificationAppIDs(env.get(contracts.VerificationAppIDsSetting))
}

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
		{Name: contracts.VerificationAppIDsSetting, Default: "no App", Required: "no",
			Description: "Comma-separated numeric ids of the GitHub Apps that post Dispatch's own check run, `Dispatch verification`: set it to the listener's `ENVOY_VERIFICATION_APP_ID`, which lists the same Apps. " +
				"With an App named, Dispatch's CI reconcile marks a new `Dispatch verification` run of one of these Apps as Dispatch's own, as the listener does, and keeps a record's mark at every write of the same `CheckRunID`, so a run that only the reconcile finds holds and reddens no settlement; it drops a run of that name from any other App, which then has no place in the record. " +
				"Unset or blank, the reconcile records a `Dispatch verification` run as any other run. Each id is a whole number above 0 with no leading zero; any other entry, an empty one included, refuses startup."},
		{Name: "DISPATCH_VERDICT_APP_ID", Required: "no", Integer: verdictAppNumber,
			Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the merge window's view of a head's checks takes a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the window takes no `tester` or `architect` run."},
	},
})
