package main

import "testing"

// ciReplacedByLint is the record with lint from the CI App wherever it required ci: the ruleset,
// the rules GitHub applies to the branch and the --before record. Neither snapshot requires ci.
func ciReplacedByLint(r *requiredSetRecord) {
	withoutCheck("ci")(r)
	withCheck("lint", githubActionsAppID)(r)
	editBefore(func(before *ruleset) {
		for i := range before.Rules {
			for j := range before.Rules[i].Parameters.RequiredChecks {
				if check := &before.Rules[i].Parameters.RequiredChecks[j]; check.Context == "ci" {
					check.Context = "lint"
				}
			}
		}
	})(r)
}

// Both profiles require the check that --ci-check names, ci by default, from --ci-app-id. A
// ruleset whose two snapshots require another check of the CI App, and not ci, fails: the check's
// name does not come from the snapshots it judges.
func TestRequiredSetRequiresTheCICheckWhateverTheSnapshotsHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, profile string
		edit          func(*requiredSetRecord)
		code          int
		line          string
	}{
		{"cutover-neither-snapshot-requires-ci", "profile-cutover", ciReplacedByLint, 1, "FAIL: ruleset lacks required check ci"},
		{"rollback-neither-snapshot-requires-ci", "profile-cutover-rollback", ciReplacedByLint, 1, "FAIL: ruleset lacks required check ci"},
		{"cutover-ci-from-the-ci-app", "profile-cutover", nil, 0, "ci: ci from App 15368"},
		{"rollback-ci-from-the-ci-app", "profile-cutover-rollback", nil, 0, "ci: ci from App 15368"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", tc.profile)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}
