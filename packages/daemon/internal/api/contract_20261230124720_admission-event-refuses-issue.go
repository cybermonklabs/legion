package api

// 20261230124720 admission-event-refuses-issue: an admission event of the state lane
// (`notifications.legion.<token>.state`, `legionStateMessage` in
// `packages/contracts/src/legion-api.ts`) names no issue: the contract refuses an admission event
// with an `issue` member, and still drops every other member it does not name. The daemon writes
// no `issue` on an admission event (stateEventOf); TestAnAdmissionStateEventNamesNoIssue holds it.
// Why: a consumer of the state lane can rely on the contract that an admission event names no
// issue, instead of checking each event, for events from a build that carries this entry.
const admissionEventRefusesIssueContract = 20261230124720

func init() {
	registerEntry(contractEntry{id: admissionEventRefusesIssueContract, slug: "admission-event-refuses-issue"})
}
