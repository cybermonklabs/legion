package prompts

import "testing"

// The statements of a held send that TestEverySendAPushingRoleReadsOfNamesThePersonsWait does not
// name, each of what the daemon sends another role: the phase worker's conflict paragraph, which
// every worker composes (go/worker-common.md), says the daemon tells the phase owner of a conflict
// and asks the merger in merging; the architect's checks-red paragraph (go/architect-common.md)
// says the daemon asks the implementer before merging and the merger in merging, its review
// paragraph says the daemon asks the merger once the issue enters merging, and its wake paragraph
// says a CI settlement wakes a phase worker; and the reviewer's round (go/reviewer.md) says a later
// settlement reaches the worker of the phase. Each send is held from a role that pushes while the
// tree waits on a person (workflow's PushHold), so each paragraph names that wait.
// internal/textcheck holds legion-architect's acceptance reference, whose conflicting-head
// paragraph says the same, to the same words. The architect's review paragraph speaks of a run that
// "waits on a person's approval of an environment" too, so its row reads the words of the wait's
// own clause, which that sentence does not hold.
func TestEveryOtherStatementOfAHeldSendNamesThePersonsWait(t *testing.T) {
	assertParagraphsHold(t, []promptRow{
		goRow("worker-common.md", "the daemon waits for the phase owner's session and tells it once for that head"),
		goRow("architect-common.md", "The daemon asks the implementer before `merging` and the merger in `merging`."),
		goRow("architect-common.md", "wakes a phase worker of that issue while its phase is open"),
		goRow("reviewer.md", "A settlement the daemon reads later, at the head you approved or above it"),
	}, personWaitWords)
	assertParagraphsHold(t, []promptRow{
		goRow("architect-common.md", "once the issue enters `merging` the daemon asks the merger to merge the base forward"),
	}, "while the tree waits on a person, the merger is asked once the person answers")
}
