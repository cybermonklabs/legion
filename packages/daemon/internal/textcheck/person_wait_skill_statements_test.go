package textcheck

//ci:reads skills/legion-worker/references/conflicts-and-rewrites.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the daemon's-ask bullet, and TestTheSkillsPushRuleOfThePersonsWaitKeepsTheWorkPreservingPush the wait's push rule (shippedText)
//ci:reads skills/legion-worker/references/ci-checks.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the DIRTY step (shippedText)
//ci:reads skills/legion-worker/references/merge-gate.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the DIRTY step (shippedText)
//ci:reads skills/legion-worker/references/results.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the re-run and the DIRTY bullets (shippedText)
//ci:reads skills/legion-architect/references/acceptance.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the conflicting-head paragraph and the squash bullet (shippedText)
//ci:reads skills/legion-retro/SKILL.md TestEverySkillStatementOfAHeldSendNamesThePersonsWait reads the runs-still-going step (shippedText)

import (
	"strings"
	"testing"
)

// personWaitWords is the condition every statement of a send the daemon holds while a tree waits on
// a person must carry, so a role that reads the statement alone does not wait for, or act on, a
// send that does not come. internal/prompts holds the role prompts' statements to the same words.
const personWaitWords = "waits on a person"

// skillParagraph is the blank-line-delimited paragraph of the repository file named file that
// holds phrase, failing the test where none does.
func skillParagraph(t *testing.T, file, phrase string) string {
	t.Helper()
	for candidate := range strings.SplitSeq(shippedText(t, file), "\n\n") {
		if strings.Contains(candidate, phrase) {
			return candidate
		}
	}
	t.Fatalf("%s holds no paragraph with %q: the statement moved, so read where it went and name it here", file, phrase)
	return ""
}

// Each statement a skill reference makes of a send the daemon holds while a tree waits on a person
// (workflow's PushHold) names that wait in its own paragraph, as internal/prompts holds the role
// prompts' statements to: the worker's merge-forward bullet, the steps that have a pushing role
// merge the base forward on a `DIRTY` head or re-run a red check, the architect's conflicting-head
// paragraph and its squash bullet, which say the daemon asks for the merge forward itself, and the
// retro's word that CI's settlement reaches the phase's worker. A role that reads one of these
// alone, as a role does when a reference points it at one section, otherwise reads the send as
// unconditional.
func TestEverySkillStatementOfAHeldSendNamesThePersonsWait(t *testing.T) {
	for _, tc := range []struct {
		file   string
		phrase string
	}{
		{"skills/legion-worker/references/conflicts-and-rewrites.md",
			"Before `merging` the implementer gets a merge-forward message on its role topic"},
		{"skills/legion-worker/references/ci-checks.md", "a `DIRTY` head gets no `pull_request` run, and the forward merge cures it"},
		{"skills/legion-worker/references/merge-gate.md", "`DIRTY` takes a forward merge"},
		{"skills/legion-worker/references/results.md", "The implementer re-runs once a red check"},
		{"skills/legion-worker/references/results.md", "a body edit re-judges nothing: merge the base forward"},
		{"skills/legion-architect/references/acceptance.md",
			"the daemon asks the implementer to merge the base forward only when the next step needs a mergeable head"},
		{"skills/legion-architect/references/acceptance.md", "Past `implementing`, the daemon asks for that merge itself"},
		{"skills/legion-retro/SKILL.md", "when CI settles, the daemon tells the architect"},
	} {
		t.Run(tc.file+": "+tc.phrase, func(t *testing.T) {
			paragraph := skillParagraph(t, tc.file, tc.phrase)
			if !strings.Contains(paragraph, personWaitWords) {
				t.Errorf("%s states %q with no %q in its paragraph:\n%s", tc.file, tc.phrase, personWaitWords, paragraph)
			}
		})
	}
}

// workPreservingPushWords is the exception the worker skill's rule that no role pushes while the
// tree waits on a person carries: the push an update message or a phase-ended message asks for
// keeps work the daemon would otherwise lose. internal/prompts holds the role prompts' rules to
// the same words.
const workPreservingPushWords = "an update message or a phase-ended message asks for"

// The worker skill's rule that no role pushes while the tree waits on a person names the push a
// role still makes, as internal/prompts holds the role prompts' rules to: the one an update message
// or a phase-ended message asks for, which the daemon does not hold.
func TestTheSkillsPushRuleOfThePersonsWaitKeepsTheWorkPreservingPush(t *testing.T) {
	const file = "skills/legion-worker/references/conflicts-and-rewrites.md"
	paragraph := skillParagraph(t, file, "While the tree waits on a person, no role merges the base forward")
	if !strings.Contains(paragraph, workPreservingPushWords) {
		t.Errorf("%s states the wait's push rule with no %q in its paragraph:\n%s", file, workPreservingPushWords, paragraph)
	}
}

// sentBeforeTheWaitWords is the exception the worker skill's statement that the wait sends a
// pushing role no merge-forward message carries: the hold, the landed message and the withdrawal
// of a merge whose ask reached its role before the wait began go as ever. internal/prompts holds
// the role prompts' statements to the same words.
const sentBeforeTheWaitWords = "save the hold, the landed message and the withdrawal of a merge asked for before the wait began"

// The worker skill's statement that the daemon sends a pushing role no merge-forward message while
// the tree waits on a person names the ones it still sends, as internal/prompts holds the role
// prompts' statements to: the hold, the landed message and the withdrawal of a merge asked for
// before the wait began.
func TestTheSkillsNoMergeForwardStatementKeepsTheMessagesOfAnEarlierAsk(t *testing.T) {
	const file = "skills/legion-worker/references/conflicts-and-rewrites.md"
	paragraph := skillParagraph(t, file, "Until the person answers, the daemon sends a role that pushes no merge-forward message")
	if !strings.Contains(paragraph, sentBeforeTheWaitWords) {
		t.Errorf("%s states the wait sends no merge-forward message with no %q in its paragraph:\n%s", file, sentBeforeTheWaitWords, paragraph)
	}
}
