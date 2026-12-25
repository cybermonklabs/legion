package api

// 20261225120029 tree-no-linger: a tree no longer lingers once its root leaves the workflow. A root a person
// moves to backlog or icebox keeps its tree stopped until it is moved back, with no deadline, and a
// done root's tree closes as soon as no retro after its close and no production check holds it; no
// unfinished child is handed over to Legion when a tree closes. So `GET /legion/v1/state` and the
// issue record no longer carry `lingerUntil` on any issue, and the settings block no longer carries
// `linger_hours`, which legion.yaml no longer sets (the daemon warns on the key and reads nothing
// from it). `lingerUntil` was optional, so a caller below this entry reads its absence as a tree
// that does not linger; it is served `linger_hours` 72, the setting's old default, in the settings
// (withLingerHours), which no reader acts on. The entry ends the typing of `linger_hours` below its
// own number (endedSettings).
//
// treeNoLingerContract is this entry's id.
const treeNoLingerContract = 20261225120029

func init() {
	registerEntry(contractEntry{
		id: treeNoLingerContract, slug: "tree-no-linger",
		standIns:      []standIn{{contract: treeNoLingerContract, state: withLingerHours}},
		endedSettings: []string{"linger_hours"},
	})
}
