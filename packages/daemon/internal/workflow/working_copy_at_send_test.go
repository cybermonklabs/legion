package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// earlierOpening is the continue line a task an earlier release composed opens with, for the issue
// LEGION-208 titled root in reviewing, and the space after it, where that release put the working
// copy line.
const earlierOpening = "Continue root. Issue: LEGION-208. Phase: reviewing. "

// workingCopyFieldsOf is the branch field of key's issue and, where where gives one, the directory
// field under the directory where gives the reviewer's process of key on repo (every test of the
// send sends to the reviewer's process, as the issue stands in reviewing), as a task a record
// drew holds them (texts.Standing, Render): two lines, the directory's right after the branch's.
func workingCopyFieldsOf(t *testing.T, key string, where WorkspaceDir, repo ghrepo.Repository) string {
	t.Helper()
	at := texts.Standing{Branch: claim.IssueBranch(key)}
	if where != nil {
		at.Directory = where(key, repo)
	}
	text, err := texts.Render(at)
	if err != nil {
		t.Fatalf("render the working copy of %s: %v", key, err)
	}
	return text
}

// A worker's task is kept as composed until send, when WorkingCopyAtSend replaces the working
// copy fields with the workspace of the receiving process. For a task composed on acme/widgets and
// sent to a process launched on zeta/tools, only the daemon's branch and directory fields change.
// The owner's fenced text and the Dispatch title are sent as written. The fields stand ahead of the
// blocks, after the kind, the issue, the title and the phase, so nothing a person wrote stands as
// a line of the record before them: a title that holds a working copy line of this branch, the
// words that open the owner's part, the continue line's own ending, that ending and a whole
// working copy line naming the composed directory, or the two fields on lines of their own,
// neither hides the daemon's fields nor is rewritten in their place. A task that opens with the
// prose line, as every task the release before this one kept still does, takes its first line
// again, whatever its title holds. A task an earlier release
// composed, which holds the line right after its continue line, is written again too. A task from
// an earlier release that holds no working copy line is sent as composed, including any similar
// text inside the owner's fence.
func TestATaskSentToAProcessOfAnotherRepositoryNamesThatProcessesWorkingCopy(t *testing.T) {
	t.Parallel()
	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = func(key string, repo ghrepo.Repository) string {
		return "/work/" + repo.String() + "/" + key
	}
	const (
		oldLine = "Working copy: branch legion/LEGION-208, directory /work/acme/widgets/LEGION-208."
		nowLine = "Working copy: branch legion/LEGION-208, directory /work/zeta/tools/LEGION-208."
		planted = " Working copy: branch legion/LEGION-208, directory /owners/own/LEGION-208."
	)
	text := "Build the widget.\n" + planted
	composed := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Title: "root", Phase: phase.Reviewing}
	left, corrected := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("zeta/tools")
	oldFields := workingCopyFieldsOf(t, composed.Key, engine.cfg.WorkspaceDir, left)
	nowFields := workingCopyFieldsOf(t, composed.Key, engine.cfg.WorkspaceDir, corrected)
	steps := []record.PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"}}
	stepWalk := Walk{Stored: true, Task: "a", Text: text, Steps: steps, Line: []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging},
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2},
		Version: record.PlanVersion{Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: stepClock}}
	rows := []record.PhaseRow{{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1}}
	handoff := record.PhaseRow{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1, HandoffCommit: "head"}
	reviewer := record.PhaseRow{Role: claim.RoleReviewer, Entry: 3}
	standing := func(w Walk) Standing {
		at, err := standingText(composed, engine.cfg.WorkspaceDir, w, rows)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	step, today := standing(stepWalk), standing(todaysWalk())
	asked := PhaseMove{BackFrom: phase.Reviewing, Reason: "the reviewer asked again", At: stepClock}
	// titled is the issue as composed under a Dispatch title: the person's words, on the record's
	// title line, after the kind and the issue and before the daemon's fields.
	titled := func(title string) record.Issue {
		issue := composed
		issue.Title = title
		return issue
	}
	for _, tc := range []struct {
		name string
		kept string
		// prose is whether an earlier release composed the task, which holds the daemon's working
		// copy line in prose at byte at, and not as fields.
		prose bool
		at    int
		// owners is whether the kept text holds the owner's text with its planted line.
		owners bool
	}{
		{name: "a start of an issue with no plan rows", kept: composedTask(t, composed, today, handoff, &record.PullRequest{Number: 42}, PhaseMove{})},
		{name: "a resume of an issue with no plan rows", kept: taskText(PhaseResume(composed, today))},
		{name: "a start's task that carries news after it", kept: composedTask(t, composed, today, handoff, nil, PhaseMove{}) + "\n\nThe approved spec moved from version 4 to 5."},
		{name: "a step's start", kept: namingTheReviewRound(composedTask(t, composed, step, handoff, nil, asked), claim.RoleReviewer, phase.Reviewing, nil, reviewer, ""), owners: true},
		{name: "a step's resume", kept: taskText(PhaseResume(composed, step)), owners: true},
		{name: "a rework whose title holds a working copy line of the issue's branch", kept: composedTask(t, titled("Name the"+
			" Working copy: branch legion/LEGION-208, directory /work/elsewhere/LEGION-208."+" in the prompt"), today, record.PhaseRow{}, nil, asked)},
		{name: "a rework whose title holds the branch and directory fields of the issue", kept: composedTask(t, titled("Name the\nbranch: legion/LEGION-208\n"+
			"directory: /work/elsewhere/LEGION-208\nin the prompt"), today, record.PhaseRow{}, nil, asked)},
		{name: "a step's resume whose title holds the opening of the owner's part", kept: taskText(PhaseResume(titled("Quote"+ownersOpening+" in the prompt"), step)), owners: true},
		{name: "a start whose title holds the continue line's own ending", kept: composedTask(t, titled("Notes. Issue: LEGION-208. Phase: draft"),
			today, handoff, &record.PullRequest{Number: 42}, PhaseMove{})},
		{name: "a step's resume whose title holds the continue line's ending and a whole working copy line", kept: taskText(PhaseResume(titled(
			"Notes. Issue: LEGION-208. Phase: draft. Working copy: branch legion/LEGION-208, directory /work/acme/widgets/LEGION-208."), step)), owners: true},
		{name: "a resume that opens with the prose line", prose: true,
			kept: oldLine + "\nContinue root. Issue: LEGION-208. Phase: reviewing. Resume the existing phase work."},
		{name: "a rework that opens with the prose line, whose title holds a whole working copy line", prose: true,
			kept: oldLine + "\nContinue Name the Working copy: branch legion/LEGION-208, directory /work/elsewhere/LEGION-208. in the prompt." +
				" Issue: LEGION-208. Phase: reviewing. Reason: the reviewer asked again."},
		{name: "a task an earlier release composed, its line right after its continue line",
			kept: earlierOpening + oldLine + " Resume the existing phase work.", prose: true, at: len(earlierOpening)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, now, at := oldFields, nowFields, indexOfLine(tc.kept, oldFields)
			if tc.prose {
				old, now, at = oldLine, nowLine, tc.at
			}
			if at <= 0 && !tc.prose || !strings.HasPrefix(tc.kept[at:], old) || tc.owners != strings.Contains(tc.kept, planted) {
				t.Fatalf("the kept task %q, want it to name %q at byte %d, and the owner's line %q where it carries the owner's text: the case's own premise", tc.kept, old, at, planted)
			}
			sent := engine.WorkingCopyAtSend(tc.kept, composed.Key, corrected)
			if want := tc.kept[:at] + now + tc.kept[at+len(old):]; sent != want {
				t.Fatalf("the task sent after the correction = %q,\nwant %q: the working copy of zeta/tools in the daemon's line or fields, every other byte as composed, the title too", sent, want)
			}
			if tc.owners && !strings.Contains(sent, "\n"+planted+"\n") {
				t.Fatalf("the task sent after the correction = %q, want the owner's line %q inside its fence as the owner wrote it", sent, planted)
			}
			if again := engine.WorkingCopyAtSend(tc.kept, composed.Key, ghrepo.MustParse(composed.Repo)); again != tc.kept {
				t.Fatalf("the task sent with no correction = %q, want it as it was composed, %q", again, tc.kept)
			}
		})
	}

	// A text an earlier release composed: the continue line and no working copy line, with the
	// owner's text after it, whose planted line is the owner's.
	earlier := earlierOpening + "Resume the existing phase work." + proseOwnersText(text)
	if sent := engine.WorkingCopyAtSend(earlier, composed.Key, corrected); sent != earlier {
		t.Fatalf("the earlier release's task sent after the correction = %q, want it as it was kept, %q", sent, earlier)
	}
}
