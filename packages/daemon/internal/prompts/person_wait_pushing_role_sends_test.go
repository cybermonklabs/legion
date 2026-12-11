package prompts

import (
	"strings"
	"testing"
)

// personWaitWords is the condition every statement of a send the daemon holds while a tree waits on
// a person must carry, so a role that reads the statement alone does not wait for, or act on, a
// send that does not come.
const personWaitWords = "waits on a person"

// paragraphHolding is the blank-line-delimited paragraph of text that holds phrase, and whether one
// does.
func paragraphHolding(text, phrase string) (string, bool) {
	for paragraph := range strings.SplitSeq(text, "\n\n") {
		if strings.Contains(paragraph, phrase) {
			return paragraph, true
		}
	}
	return "", false
}

// goPart is one embedded Go daemon prompt part, by its name under go/, as rolePart is a role part.
func goPart(t *testing.T, name string) string {
	t.Helper()
	body, err := goParts.ReadFile("go/" + name)
	if err != nil {
		t.Fatalf("read Go daemon prompt part %s: %v", name, err)
	}
	return string(body)
}

// promptRow is one statement a test holds to words of its paragraph: the prompt part it is in, how
// to read that part, and a phrase of the statement.
type promptRow struct {
	file   string
	read   func(t *testing.T) string
	phrase string
}

// goRow is a promptRow of the Go daemon part name, and roleRow one of the role part name.
func goRow(name, phrase string) promptRow {
	return promptRow{"go/" + name, func(t *testing.T) string { return goPart(t, name) }, phrase}
}

func roleRow(name, phrase string) promptRow {
	return promptRow{"roles/" + name, func(t *testing.T) string { return rolePart(t, name) }, phrase}
}

// assertParagraphsHold fails each row whose paragraph lacks one of words, and each row whose
// phrase no paragraph holds.
func assertParagraphsHold(t *testing.T, rows []promptRow, words ...string) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.file+": "+row.phrase, func(t *testing.T) {
			paragraph, found := paragraphHolding(row.read(t), row.phrase)
			if !found {
				t.Fatalf("%s holds no paragraph with %q: the statement moved, so read where it went and name it here", row.file, row.phrase)
			}
			for _, want := range words {
				if !strings.Contains(paragraph, want) {
					t.Errorf("%s states %q with no %q in its paragraph:\n%s", row.file, row.phrase, want, paragraph)
				}
			}
		})
	}
}

// Each statement a pushing role reads of a send the daemon holds while its tree waits on a person
// (workflow's PushHold) names that wait in its own paragraph: the merge-forward message to the
// implementer or the merger, the CI message and the CI settlement's wake of a worker, the
// settlement message that ends a worker's wait on a check, and each merger step that has it merge
// the base forward on a `DIRTY` head. A role that reads one of these alone, as a role does when a
// reference points it at one section, otherwise reads the send as unconditional.
// internal/textcheck holds the skill references' statements to the same words.
func TestEverySendAPushingRoleReadsOfNamesThePersonsWait(t *testing.T) {
	assertParagraphsHold(t, []promptRow{
		goRow("merger.md", "the daemon sends you a merge-forward message on your role topic"),
		goRow("implementer.md", "when CI settles on your head it tells you"),
		goRow("worker-common.md", "A CI settlement that the daemon records for the head of a pull request of your issue wakes you"),
		goRow("worker-common.md", "When CI settles, the daemon tells the architect, the current phase worker"),
		goRow("worker-common.md", "If the daemon asks you to merge the base, merge it in the issue workspace and push."),
		goRow("worker-common.md", "the settlement message above, or a wake's task, tells you that CI settled"),
		roleRow("merger.md", "is a head that conflicts with its base: merge the base forward first"),
		roleRow("merger.md", "Its success arrives through a CI settlement that wakes you"),
		roleRow("merger.md", "before `merging` the daemon asks its implementer to merge the base forward"),
		roleRow("merger.md", "`DIRTY`: the head conflicts with the base. Merge the base forward"),
		roleRow("merger.md", "A head that conflicts with its base (`DIRTY`) is yours to merge forward"),
		roleRow("merger.md", "The next CI settlement at the head wakes you"),
	}, personWaitWords)
}

// workPreservingPushWords is the exception every rule that has a role push nothing while its tree
// waits on a person carries: the push an update message (the pod update's ask) or a phase-ended
// message asks for keeps work the daemon would otherwise lose, so the daemon does not hold those
// sends and the rule must not forbid what they ask.
const workPreservingPushWords = "an update message or a phase-ended message asks for"

// Each rule a pushing role reads that has it push nothing while its tree waits on a person names
// that wait and the push it still makes. The worker's push rule (go/worker-common.md), which every
// pushing role composes, is what a tester or a planner woken by its backstop during the wait reads;
// the implementer's and the merger's own wait paragraphs say the same for their role.
// internal/textcheck holds the worker skill's rule to the same words.
func TestEveryPushRuleOfThePersonsWaitKeepsTheWorkPreservingPush(t *testing.T) {
	assertParagraphsHold(t, []promptRow{
		goRow("worker-common.md", "Where your role pushes (the reviewer pushes nothing), push the issue branch yourself"),
		roleRow("core/implementer.md", "While your tree waits on a person, push nothing to the pull request"),
		roleRow("merger.md", "While your tree waits on a person, merge nothing forward and push nothing"),
	}, personWaitWords, workPreservingPushWords)
}

// sentBeforeTheWaitWords is the exception every statement addressed to every role that the wait
// sends a pushing role no merge-forward message carries: the merge-forward messages of a merge whose
// ask reached its role before the wait began go as ever, since that role may be merging in the
// workspace the worker shares. A worker is held for it (workflow's holdStartedWorker reads
// record.MergeForward.Unsent) and told when it lands (mergeForwardLanded), and the implementer is
// told when it is no longer its work (withdrawalOwed). record's mergeForwardRoles sends the hold and
// the landed message to the planner, the tester, the reviewer and the merger, and the withdrawal to
// the implementer alone, so a statement to one role names only that role's messages.
const sentBeforeTheWaitWords = "save the hold, the landed message and the withdrawal of a merge asked for before the wait began"

// mergerSentBeforeTheWaitWords and implementerSentBeforeTheWaitWords are the same exception in the
// merger's and the implementer's own wait paragraphs: the merger gets the hold and the landed message
// and never a withdrawal, the implementer the withdrawal and never a hold or a landed message.
const (
	mergerSentBeforeTheWaitWords      = "save the hold and the landed message of a merge asked for before the wait began"
	implementerSentBeforeTheWaitWords = "save the withdrawal of a merge asked for before the wait began"
)

// neverReachedStopWords is the condition the worker's statement that the wait tells a pushing role
// no stop carries: a stop the wait holds is of a merge whose ask never reached the role.
const neverReachedStopWords = "of a merge whose ask never reached it tells it no stop"

// Each statement a pushing role reads that the wait sends it no merge-forward message names the
// ones it still sends of a merge asked for before the wait began, and only those its role gets: the
// worker's statements and the worker skill's, which every role reads, name the hold, the landed
// message and the withdrawal; the merger's, in its role part and in the Go daemon's merger part
// (go/merger.md), name the hold and the landed message; the implementer's
// names the withdrawal; and the worker's statement that the wait sends a pushing role none of the
// conflict's messages names the withdrawal a phase entry still makes (workflow's withdrawUnowed reads
// no wait). The worker's statement of the merges the wait asks of no role (go/worker-common.md) says
// too that the stop it holds is of a merge whose ask never reached the role. internal/textcheck holds
// the worker skill's statement to the same words.
func TestEveryNoMergeForwardStatementOfTheWaitKeepsTheMessagesOfAnEarlierAsk(t *testing.T) {
	assertParagraphsHold(t, []promptRow{
		goRow("worker-common.md", "when the daemon wakes and tells no role that pushes and sends no merge-forward message either"),
		goRow("worker-common.md", "it asks no such role to merge"),
	}, personWaitWords, sentBeforeTheWaitWords)
	assertParagraphsHold(t, []promptRow{
		goRow("worker-common.md", "it asks no such role to merge"),
	}, neverReachedStopWords)
	assertParagraphsHold(t, []promptRow{
		goRow("worker-common.md", "the daemon sends none of these to a role that pushes"),
		roleRow("core/implementer.md", "While the wait lasts the daemon sends you no merge-forward message"),
	}, personWaitWords, implementerSentBeforeTheWaitWords)
	assertParagraphsHold(t, []promptRow{
		roleRow("merger.md", "While the wait lasts the daemon sends you no merge-forward message"),
		goRow("merger.md", "While your tree waits on a person, the daemon sends you none of these"),
	}, personWaitWords, mergerSentBeforeTheWaitWords)
}
