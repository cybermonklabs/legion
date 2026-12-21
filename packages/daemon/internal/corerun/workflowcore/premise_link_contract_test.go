package workflowcore_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The loader's links, read at each load of the core state, hold the copy's LinkContract over the
// issue's link set, whose four clauses are: "empty", with no link State.LinkedClosed and
// State.LinkedMerged are false (CloseHeld is free there, since an awaited boot holds the close with
// no link); "held", an open link, or one whose pull request the record holds no row of yet (an
// unread link, whose read is owed), sets State.CloseHeld; "closed", a link not refused whose row is
// the issue's own, closed without merging or merged into another issue's branch, sets
// State.LinkedClosed; and "merged", a link not refused whose row is the issue's own, merged onto the
// base as the issue's, sets State.LinkedMerged. Beside those, the loader's own check: each pull
// request in State.Linked is open, merged or closed, and only an open link loads there. LinkedMerged
// says one such merge exists; the finish of a merge with no pull request of its own reads it with
// CloseHeld and LinkedClosed both false (the core's mergeTrigger), which together say the set holds
// links and every one of them merged onto the base. Task m, the plan's one task that merges, stands
// at its merge with no pull request of its own; the issue links acme/deploy pull requests in the
// states each case names, and the state is loaded for a pull request event of m, as the core loads
// it, with no boot awaited. A fork's link is refused out of the set, so its closed pull request sets
// nothing. The case with no link is the control that Linked is empty and CloseHeld, LinkedClosed and
// LinkedMerged can be false, and "a merged link" the control that a merge to main sets LinkedMerged
// alone, with Linked empty. The fault the LinkedMerged column catches is a loader that reads the
// set's merge from the absence of an open link: it loads LinkedMerged with no link at all, or with
// only a link closed without merging, merged into another issue's branch, or refused, and the core
// then finishes a merge nothing merged. The fault the CloseHeld column of "an unread link" catches
// is a loader that drops the hold of a link not read yet: Linked is empty and LinkedClosed and
// LinkedMerged are false there, as with no link at all, so CloseHeld alone keeps the merge from
// finishing before the link's pull request is read.
func TestPremiseTheLoaderReadsEachLinkByTheLinkContract(t *testing.T) {
	t.Parallel()
	type link struct {
		number  int
		state   record.PullRequestState
		fork    bool
		offBase bool
		// unread is a link whose pull request the record holds no row of: its read is owed.
		unread bool
	}
	merged := func(number int) link { return link{number: number, state: record.PullRequestMerged} }
	for _, tc := range []struct {
		name         string
		links        []link
		closeHeld    bool
		linkedClosed bool
		linkedMerged bool
		linked       int
	}{
		{name: "no link"},
		{name: "an open link", links: []link{{number: 1, state: record.PullRequestOpen}}, closeHeld: true, linked: 1},
		{name: "a merged link", links: []link{merged(2)}, linkedMerged: true},
		{name: "two merged links", links: []link{merged(2), merged(6)}, linkedMerged: true},
		{name: "a link closed without merging", links: []link{{number: 3, state: record.PullRequestClosed}}, linkedClosed: true},
		{name: "a link merged into another issue's branch", links: []link{{number: 5, state: record.PullRequestMerged, offBase: true}},
			linkedClosed: true},
		{name: "a fork's refused link, closed without merging", links: []link{{number: 4, state: record.PullRequestClosed, fork: true}}},
		{name: "an unread link", links: []link{{number: 7, unread: true}}, closeHeld: true},
		{name: "a merged link beside an open one", links: []link{merged(2), {number: 1, state: record.PullRequestOpen}},
			closeHeld: true, linkedMerged: true, linked: 1},
		{name: "a merged link beside one closed without merging", links: []link{merged(2), {number: 3, state: record.PullRequestClosed}},
			linkedClosed: true, linkedMerged: true},
		{name: "a merged link beside one merged into another issue's branch",
			links: []link{merged(2), {number: 5, state: record.PullRequestMerged, offBase: true}}, linkedClosed: true, linkedMerged: true},
		{name: "a merged link beside a fork's refused link, closed without merging",
			links: []link{merged(2), {number: 4, state: record.PullRequestClosed, fork: true}}, linkedMerged: true},
		{name: "every kind together", links: []link{{number: 1, state: record.PullRequestOpen}, merged(2),
			{number: 3, state: record.PullRequestClosed}, {number: 4, state: record.PullRequestClosed, fork: true}},
			closeHeld: true, linkedClosed: true, linkedMerged: true, linked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, false, contractTask{id: "m", roles: []string{"implementer", "reviewer"}})
			})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "m", contractMerge, record.TaskRunning); err != nil {
					return err
				}
				records := record.NewStore()
				var links []record.PullRequestLink
				for _, l := range tc.links {
					links = append(links, record.PullRequestLink{Issue: issueKey, Repo: "acme/deploy", Number: l.number})
					if l.unread {
						continue
					}
					pr := record.PullRequest{Issue: issueKey, Repo: "acme/deploy", Number: l.number, Branch: fmt.Sprintf("fix/%d", l.number),
						HeadSHA: fmt.Sprintf("head-%d", l.number), Generation: 7, Failing: []string{}, State: l.state}
					if l.state == record.PullRequestMerged {
						pr.MergeSHA, pr.MergedAt, pr.MergedIntoIssueBase = fmt.Sprintf("merge-%d", l.number), epoch, l.offBase
					}
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
				}
				if err := records.ReplacePullRequestLinks(ctx, tx, issueKey, links); err != nil {
					return err
				}
				for _, l := range tc.links {
					if l.fork {
						if err := records.SetPullRequestLinkRefused(ctx, tx, "acme/deploy", l.number, record.LinkRefusedFork); err != nil {
							return err
						}
					}
				}
				return nil
			})
			s := r.load(workflow.NewPullRequest(ms(epoch), workflow.PullRequestEvent{Task: "m",
				PullRequest: workflow.PullRequest{Repo: "acme/deploy", Number: 2, State: string(record.PullRequestMerged)}}))
			if len(s.Tasks) != 1 || s.Tasks[0].ID != "m" || s.Tasks[0].PullState != "" {
				t.Fatalf("the plan loads the tasks %+v, want task m alone with no pull request of its own: this case proves nothing", s.Tasks)
			}
			for _, pr := range s.Linked {
				switch pr.State {
				case string(record.PullRequestOpen), string(record.PullRequestMerged), string(record.PullRequestClosed):
				default:
					t.Errorf("linked pull request %s#%d loads in the state %q, want open, merged or closed", pr.Repo, pr.Number, pr.State)
				}
			}
			if len(s.Linked) != tc.linked {
				t.Errorf("the state holds %d linked pull requests (%+v), want %d", len(s.Linked), s.Linked, tc.linked)
			}
			if s.CloseHeld != tc.closeHeld {
				t.Errorf("CloseHeld = %t, want %t: an open link holds the close, and so does a link not read yet; no other link here does", s.CloseHeld, tc.closeHeld)
			}
			if s.LinkedClosed != tc.linkedClosed {
				t.Errorf("LinkedClosed = %t, want %t: a link not refused whose pull request closed without merging, or merged into another issue's branch, sets it",
					s.LinkedClosed, tc.linkedClosed)
			}
			if s.LinkedMerged != tc.linkedMerged {
				t.Errorf("LinkedMerged = %t, want %t: a link not refused whose pull request merged onto the base as the issue's sets it, and nothing else does",
					s.LinkedMerged, tc.linkedMerged)
			}
			everyMerged := tc.linkedMerged
			for _, l := range tc.links {
				everyMerged = everyMerged && (l.fork || l.state == record.PullRequestMerged && !l.offBase)
			}
			if finishes := s.LinkedMerged && !s.CloseHeld && !s.LinkedClosed; finishes != everyMerged {
				t.Errorf("the links finish the merge (LinkedMerged %t, CloseHeld %t, LinkedClosed %t) = %t, want %t: they finish it only where the set holds a link and every link not refused merged onto the base",
					s.LinkedMerged, s.CloseHeld, s.LinkedClosed, finishes, everyMerged)
			}
		})
	}
}
