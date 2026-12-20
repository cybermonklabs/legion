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

// The loader's links, read at each load of the core state (the copy's LinkContract): each pull
// request in State.Linked is open, merged or closed; a link whose pull request is open sets
// State.CloseHeld; and a link not refused whose row is the issue's own, closed without merging or
// merged into another issue's branch (no merge of the issue), sets State.LinkedClosed. Task m, the
// plan's one task that merges, stands at its merge with no pull request of its own; the issue links
// acme/deploy pull requests in the states each case names, and the state is loaded for a pull
// request event of m, as the core loads it. A fork's link is refused out of the set, so its closed
// pull request sets nothing. The case with no link is the control that CloseHeld and LinkedClosed
// can be false, and "a merged link" the control that a merge to main sets neither.
func TestPremiseTheLoaderReadsEachLinkByTheLinkContract(t *testing.T) {
	t.Parallel()
	type link struct {
		number  int
		state   record.PullRequestState
		fork    bool
		offBase bool
	}
	for _, tc := range []struct {
		name         string
		links        []link
		closeHeld    bool
		linkedClosed bool
		linked       int
	}{
		{name: "no link"},
		{name: "an open link", links: []link{{number: 1, state: record.PullRequestOpen}}, closeHeld: true, linked: 1},
		{name: "a merged link", links: []link{{number: 2, state: record.PullRequestMerged}}},
		{name: "a link closed without merging", links: []link{{number: 3, state: record.PullRequestClosed}}, linkedClosed: true},
		{name: "a link merged into another issue's branch", links: []link{{number: 5, state: record.PullRequestMerged, offBase: true}},
			linkedClosed: true},
		{name: "a fork's refused link, closed without merging", links: []link{{number: 4, state: record.PullRequestClosed, fork: true}}},
		{name: "every kind together", links: []link{{number: 1, state: record.PullRequestOpen}, {number: 2, state: record.PullRequestMerged},
			{number: 3, state: record.PullRequestClosed}, {number: 4, state: record.PullRequestClosed, fork: true}},
			closeHeld: true, linkedClosed: true, linked: 1},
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
				t.Errorf("CloseHeld = %t, want %t: an open link holds the close, and no other link here does", s.CloseHeld, tc.closeHeld)
			}
			if s.LinkedClosed != tc.linkedClosed {
				t.Errorf("LinkedClosed = %t, want %t: a link not refused whose pull request closed without merging, or merged into another issue's branch, sets it",
					s.LinkedClosed, tc.linkedClosed)
			}
		})
	}
}
