package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task a record drew holds the working copy as the branch field and, where a directory is named,
// the directory field right after it, each on a line of its own that ends at its line break. A
// send writes the two fields again from the branch field's start to the directory field's line
// break (workingCopyFields), whatever the directory holds: a full stop followed by a space, the
// words of a continue line, or a full stop of its own right before the line break. A send whose
// runtime places the workspace elsewhere than the composing's runtime did, or names a directory
// where the composing named the branch alone, writes its own fields whole. Every other byte is
// sent as composed, a line break after the fields included, and a second send of what the first
// sent changes nothing. A task that opens with the prose line of an earlier release but holds no
// line break is sent as it was kept.
//
// A task that opens with the prose line and a line break before its continue line, as every task
// the release before this one kept still does, is written again the same way, from byte 0 to its
// first line break (workingCopyLine), whatever the directory holds.
//
// A task an earlier release composed holds the line after its continue line and a space, and
// nothing but the directory marks where such a line ends. A send writes it again whole where the
// directories hold no full stop followed by a space, and sends it as it was kept where the
// directory the send would write holds one.
func TestASendWritesTheWorkingCopyFieldsUpToTheirLineBreak(t *testing.T) {
	t.Parallel()
	const (
		key          = "LEGION-208"
		plainRoot    = "/work/"
		fullStopRoot = "/srv/legion v2. state/"
		continueRoot = "/srv/x. Continue root. Issue: LEGION-208. Phase: reviewing. y/"
		resume       = " Resume the existing phase work."
		// afterTheLine is what follows the prose working copy line in a task that opens with it.
		afterTheLine = "\nContinue root. Issue: LEGION-208. Phase: reviewing."
	)
	type dir = WorkspaceDir
	under := func(root string) dir {
		return func(key string, repo ghrepo.Repository, _ claim.Role) string { return root + repo.String() + "/" + key }
	}
	// endsWithAFullStop places a workspace in a directory that holds full stops, none followed by a
	// space, and ends with one, so the directory's own full stop stands right before the line break.
	endsWithAFullStop := func(key string, repo ghrepo.Repository, _ claim.Role) string {
		return "/srv/legion.v2/" + repo.String() + "/" + key + "."
	}
	// fields is the working copy fields of key naming the directory where gives on repo, and
	// naming the branch alone where where is nil.
	fields := func(where dir, repo ghrepo.Repository) string { return workingCopyFieldsOf(t, key, where, repo) }
	// line is the working copy line of an earlier release's task, in prose.
	line := func(where dir, repo ghrepo.Repository) string {
		if where == nil {
			return "Working copy: branch legion/" + key + "."
		}
		return "Working copy: branch legion/" + key + ", directory " + where(key, repo, claim.RoleReviewer) + "."
	}
	composed := record.Issue{Key: key, Repo: "acme/widgets", Title: "root", Phase: phase.Reviewing}
	left, moved := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("zeta/tools")
	standing := func(where dir) Standing {
		at, err := standingText(composed, where, todaysWalk(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	asked := PhaseMove{BackFrom: phase.Reviewing, Reason: "the reviewer asked again", At: stepClock}
	for _, tc := range []struct {
		name string
		kept string
		// prose is whether an earlier release composed the task, which holds composed, the daemon's
		// working copy line in prose, at byte at. Otherwise the task holds composed, the working copy
		// fields, from the line that starts them.
		prose    bool
		composed string
		at       int
		// send is the directory the engine names at each send (Config.WorkspaceDir).
		send dir
		// asKept is whether every send leaves the task as it was kept.
		asKept bool
	}{
		{name: "a directory that holds a full stop, a space and the words of a continue line",
			kept:     task(composed, standing(under(continueRoot)), record.PhaseRow{}, &record.PullRequest{Number: 42}, PhaseMove{}),
			composed: fields(under(continueRoot), left), send: under(continueRoot)},
		{name: "a directory that holds a full stop and a space, in a resume that carries news after it",
			kept:     taskText(PhaseResume(composed, standing(under(fullStopRoot)))) + "\n\nThe approved spec moved from version 4 to 5.",
			composed: fields(under(fullStopRoot), left), send: under(fullStopRoot)},
		{name: "a directory that ends with a full stop, so its own stands right before the line break",
			kept:     task(composed, standing(endsWithAFullStop), record.PhaseRow{}, nil, asked),
			composed: fields(endsWithAFullStop, left), send: endsWithAFullStop},
		{name: "a runtime whose directories changed between the composing and the send",
			kept:     taskText(PhaseResume(composed, standing(under(fullStopRoot)))),
			composed: fields(under(fullStopRoot), left), send: under(plainRoot)},
		{name: "fields composed with the branch alone, sent where the runtime names a directory",
			kept:     task(composed, standing(nil), record.PhaseRow{}, &record.PullRequest{Number: 42}, PhaseMove{}),
			composed: fields(nil, left), send: under(fullStopRoot)},
		{name: "a task that opens with the prose line and holds no line break", prose: true,
			kept:     line(under(plainRoot), left) + " Continue root. Issue: LEGION-208. Phase: reviewing." + resume,
			composed: line(under(plainRoot), left), send: under(plainRoot), asKept: true},
		{name: "a task that opens with the prose line, whose directory holds a full stop, a space and the words of a continue line", prose: true,
			kept:     line(under(continueRoot), left) + afterTheLine,
			composed: line(under(continueRoot), left), send: under(continueRoot)},
		{name: "a task that opens with the prose line, whose directory holds a full stop and a space, with news after it", prose: true,
			kept:     line(under(fullStopRoot), left) + afterTheLine + "\n\nThe approved spec moved from version 4 to 5.",
			composed: line(under(fullStopRoot), left), send: under(fullStopRoot)},
		{name: "a task that opens with the prose line, whose directory ends with a full stop, so its own stands right before the line break", prose: true,
			kept:     line(endsWithAFullStop, left) + afterTheLine + " Reason: the reviewer asked again.",
			composed: line(endsWithAFullStop, left), send: endsWithAFullStop},
		{name: "a task that opens with the prose line, sent by a runtime whose directories changed since", prose: true,
			kept:     line(under(fullStopRoot), left) + afterTheLine,
			composed: line(under(fullStopRoot), left), send: under(plainRoot)},
		{name: "a task that opens with the prose line of the branch alone, sent where the runtime names a directory", prose: true,
			kept:     line(nil, left) + afterTheLine,
			composed: line(nil, left), send: under(fullStopRoot)},
		{name: "a task an earlier release composed, whose new directory holds a full stop and a space", prose: true,
			kept:     earlierOpening + line(under(plainRoot), left) + resume,
			composed: line(under(plainRoot), left), at: len(earlierOpening), send: under(fullStopRoot), asKept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := tc.at
			if !tc.prose {
				if at = indexOfLine(tc.kept, tc.composed); at < 0 {
					t.Fatalf("the kept task %q, want it to hold the fields %q: the case's own premise", tc.kept, tc.composed)
				}
			}
			if !strings.HasPrefix(tc.kept[at:], tc.composed) {
				t.Fatalf("the kept task %q, want it to name %q at byte %d: the case's own premise", tc.kept, tc.composed, at)
			}
			engine := stepEngine(nil)
			engine.cfg.WorkspaceDir = tc.send
			// want is the task a send to a process of repo sends: as it was kept, or with the working
			// copy of the send's runtime for repo in the composed one's place and every other byte as
			// kept.
			want := func(repo ghrepo.Repository) string {
				if tc.asKept {
					return tc.kept
				}
				sent := fields(tc.send, repo)
				if tc.prose {
					sent = line(tc.send, repo)
				}
				return tc.kept[:at] + sent + tc.kept[at+len(tc.composed):]
			}
			if got := engine.WorkingCopyAtSend(tc.kept, key, left, claim.RoleReviewer); got != want(left) {
				t.Errorf("the task sent with no correction = %q,\nwant %q: the working copy the send's runtime gives acme/widgets, whole, and every other byte as composed", got, want(left))
			}
			sent := engine.WorkingCopyAtSend(tc.kept, key, moved, claim.RoleReviewer)
			if sent != want(moved) {
				t.Errorf("the task sent after the correction = %q,\nwant %q: the working copy the send's runtime gives zeta/tools, whole, and every other byte as composed", sent, want(moved))
			}
			if again := engine.WorkingCopyAtSend(sent, key, moved, claim.RoleReviewer); again != sent {
				t.Errorf("the same task sent a second time = %q,\nwant it as the first send left it, %q: a send of a working copy that already names the process's directory changes nothing", again, sent)
			}
		})
	}
}
