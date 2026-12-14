package api

// 20261214073354 phase-entry-role: an issue's state and record gain phaseEntryRole, the role whose
// phaseEntry and givenEntry they carry: the role of the step whose open run raised phaseEntry, else
// of the running step the plan names at the issue's phase, and the architect at admitted. A reader
// reads that role from the daemon, which read it from the step and its run, and never from the
// issue's phase alone, which several tasks of one issue at several steps do not name. It is absent
// wherever both numbers are absent. Older callers do not receive it. No existing field or value is
// removed.
const phaseEntryRoleContract = 20261214073354

func init() {
	registerEntry(contractEntry{
		id: phaseEntryRoleContract, slug: "phase-entry-role",
		bands: []stateNarrowing{{contract: phaseEntryRoleContract, issue: withoutPhaseEntryRole, dropped: "the issue's phaseEntryRole"}},
	})
}

func withoutPhaseEntryRole(issue Issue) (Issue, bool) {
	changed := issue.PhaseEntryRole != ""
	issue.PhaseEntryRole = ""
	return issue, changed
}
