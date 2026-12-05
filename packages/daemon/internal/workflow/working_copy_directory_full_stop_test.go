package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The working copy names a directory the deployment chose. Under tmux it stands under the
// operator's state directory (tmux.WorkspaceDir, workspace.Location), and that path is any path
// the operator's disk holds: it may hold a full stop followed by a space, as
// `/srv/legion v2. state` does. A send finds the kept working copy to write it again
// (workingCopyFields, workingCopyLine), and it must find the whole of a directory that holds those
// two bytes. A send that takes the line to end at them writes the new directory and leaves the rest
// of the composed directory after it, so the worker is told a directory followed by a stray path.
// It does so at every send, a send with no correction included, and each send of the same task
// adds the stray path once more.
//
// A task that opens with the prose line, which every task the release before this one kept still
// does (workingCopyLine), is written whole too, from byte 0 to its first line break.
//
// A task a record drew holds the working copy as the branch and directory fields, each ending at
// its line break, and is written whole. A task an earlier release composed, which holds the line
// after its continue line, is written whole or left as it was kept: nothing says where such a line
// ends but the directory itself, so leaving it is no defect, and a stray path after it is.
func TestAWorkingCopyDirectoryThatHoldsAFullStopAndASpaceIsWrittenWhole(t *testing.T) {
	t.Parallel()
	const (
		root    = "/srv/legion v2. state/workspaces/"
		oldLine = "Working copy: branch legion/LEGION-208, directory " + root + "acme/widgets/LEGION-208."
		nowLine = "Working copy: branch legion/LEGION-208, directory " + root + "zeta/tools/LEGION-208."
	)
	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = func(key string, repo ghrepo.Repository, _ claim.Role) string { return root + repo.String() + "/" + key }
	composed := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Title: "root", Phase: phase.Reviewing}
	left, moved := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("zeta/tools")
	oldFields := workingCopyFieldsOf(t, composed.Key, engine.cfg.WorkspaceDir, left)
	nowFields := workingCopyFieldsOf(t, composed.Key, engine.cfg.WorkspaceDir, moved)
	at, err := standingText(composed, engine.cfg.WorkspaceDir, todaysWalk(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		kept string
		// prose is whether the task holds the working copy line in prose at byte at, and not as
		// fields.
		prose bool
		at    int
		// earlier is whether an earlier release composed the task, which holds the line after its
		// continue line, and which a send may leave as kept.
		earlier bool
	}{
		{name: "a start", kept: task(composed, at, record.PhaseRow{}, nil, PhaseMove{})},
		{name: "a resume", kept: taskText(PhaseResume(composed, at))},
		{name: "a task that opens with the prose line", prose: true,
			kept: oldLine + "\nContinue root. Issue: LEGION-208. Phase: reviewing. Resume the existing phase work."},
		{name: "a task an earlier release composed", kept: earlierOpening + oldLine + " Resume the existing phase work.",
			at: len(earlierOpening), prose: true, earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, now, from := oldFields, nowFields, 0
			if tc.prose {
				old, now, from = oldLine, nowLine, tc.at
			} else if from = indexOfLine(tc.kept, oldFields); from < 0 {
				t.Fatalf("the kept task %q, want it to hold the fields %q: the case's own premise", tc.kept, oldFields)
			}
			if len(tc.kept) < from+len(old) || tc.kept[from:from+len(old)] != old {
				t.Fatalf("the kept task %q, want it to name %q at byte %d: the case's own premise", tc.kept, old, from)
			}
			if same := engine.WorkingCopyAtSend(tc.kept, composed.Key, left, claim.RoleReviewer); same != tc.kept {
				t.Errorf("the task sent with no correction = %q,\nwant it as it was composed, %q: the working copy names the directory the process works already", same, tc.kept)
			}
			whole := tc.kept[:from] + now + tc.kept[from+len(old):]
			sent := engine.WorkingCopyAtSend(tc.kept, composed.Key, moved, claim.RoleReviewer)
			if sent != whole && (!tc.earlier || sent != tc.kept) {
				t.Errorf("the task sent after the correction = %q,\nwant %q: the working copy of zeta/tools in the daemon's line or fields and every other byte as composed", sent, whole)
			}
			if again := engine.WorkingCopyAtSend(sent, composed.Key, moved, claim.RoleReviewer); again != sent {
				t.Errorf("the same task sent a second time = %q,\nwant it as the first send left it, %q: a send of a working copy that already names the process's directory changes nothing", again, sent)
			}
		})
	}
}

// indexOfLine is the offset in task of the first line of fields, which are lines of a task a record
// drew, or -1 where no line of it starts them.
func indexOfLine(task, fields string) int {
	if strings.HasPrefix(task, fields) {
		return 0
	}
	if next := strings.Index(task, "\n"+fields); next >= 0 {
		return next + 1
	}
	return -1
}
