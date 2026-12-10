package api

// 20261130235917 verifying: an issue whose pull request merged and whose close waits stands in its
// own phase, `verifying`, which `LEGION_WORKFLOW_PHASES` names from this entry on, and the state
// names what the close waits for. Two surfaces move.
// `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` serve an issue whose pull request
// merged and whose close waits with `phase: verifying`. Every plugin before this entry parses
// `phase` with a strict enumeration that lacks the word and would refuse the whole body, so a
// caller below this entry's contract — one that states a contract below it in
// `Legion-Plugin-Contract`, or else one from a pod whose claims record one — is served such an
// issue at `merging`, the phase phaseStandIn gives `verifying`: a merged issue whose close waits
// stood in merging before this entry gives the wait its own phase, and every reader before it
// knows that word. The strip that moves it is a value strip, shaping.go's withoutUnadmittedPhases,
// which reads the word's arrival from answers.go's EnumeratedFields, where this entry adds it
// (`verifying`). That strip is gateBasisContract's row of `valueStrips`, which holds back every
// phase word the table gives a later arrival, so this entry adds no second row of it. `heldFrom`
// and `pendingTask.phase` read the same enumeration, so the entry adds the word at their rows too;
// the daemon writes it in neither, since verifying is never held from and no role works it.
// Each issue in verifying, and each in retro or merging, or held from either, that holds a reported
// defect, carries `closeWait` (`api.CloseWaitView`): `since`, each of `beneath` and `openChildren`
// (`key`, `status`, `since`), `checks` (`id`, `when`, `answer`, `reason`, `since`), `production`
// (`state`, `generation`, `merge`, `outcome`, `nextLookAt`, `since`), `defects` (`id`, `kind`,
// `role`, `text`, `head`, `check`, `since`), `nextChanges`, `unapproved` (`checks`, `since`) and
// `unread` (`cause`, `since`), the issue's stored wait, which close-wait.md renders. A caller below
// this entry's contract is served every issue without it: this entry's row of `bands`
// (withoutCloseWait), which follows the contract the caller states, else its pod's highest. No
// member of it is an enumerated field: no plugin code reads one (`LEGION_ANSWER_READS`), so each
// reader takes every member as optional and each word as a string. An issue in verifying reads
// `why.state` `waiting`, whose sentence names the first thing its close waits for; the four words
// of `why.state` arrived with the field (whyAndLineFieldsContract), and a caller below that
// contract is served no `why`, so no value moves.
// The change ships no store migration: the issues' wait columns are the done-by-checks release's
// `20261201223437_done_by_checks`'s, which moves the daemon's own record and is no part of this
// number.
const verifyingContract = 20261130235917

func init() {
	registerEntry(contractEntry{
		id: verifyingContract, slug: "verifying",
		bands: []stateNarrowing{
			{contract: verifyingContract, issue: withoutCloseWait, dropped: "the issues' closeWait"},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "phase", values: verifyingPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "heldFrom", values: verifyingPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "architect.pendingTask.phase", values: verifyingPhase},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.pendingTask.phase", values: verifyingPhase},
		},
	})
}

// verifyingPhase is the phase word this entry adds to an issue's `phase` and to the two fields
// that read the workflow's phases, `heldFrom` and `pendingTask.phase`, one value at each row.
var verifyingPhase = []EnumeratedValue{{Value: "verifying", Since: verifyingContract}}

// withoutCloseWait is the issue with no `closeWait`, the key this entry added to an issue. It is
// an `omitempty` pointer, set only on an issue whose close waits or that holds a reported defect,
// so the band reports a move only for an issue that carries it. The issue is a value of its own,
// so the state the source answered is left as it was.
func withoutCloseWait(issue Issue) (Issue, bool) {
	moved := issue.CloseWait != nil
	issue.CloseWait = nil
	return issue, moved
}
