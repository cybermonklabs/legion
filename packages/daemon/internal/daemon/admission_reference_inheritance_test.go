package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/testadmission"
)

// TestAdmissionReferenceInheritsTransitiveRankAndRemovesIt is a directed, completed-instance
// differential comparison, not exhaustive proof or induction. Each of three isolated variants
// has one project, five real Dispatch issues, three ordinary runs and capacity one. Inherited
// observes five checkpoints at logical hours 0, 1, 3, 4, 5; the removal and finished-lender
// variants each observe six at hours 0..5. Every reference has a six-hour horizon and a one-hour
// tick. The occupant has three hours of predetermined admitted work; each contender has one.
// All three runs must finish by hour 5, return their slots and lose their native run permits.
//
// All priorities are P2. Real board moves while the four new issues are in triage establish
// dependent < rival < middle < prerequisite. Only the occupant and the two contenders carry
// legion. The unlabelled middle and dependent lend through dependent -> middle -> prerequisite
// but have no work timeline and never enter ordinary admission. At hour 2, one variant removes
// middle's complete dependency set; another closes dependent. Each mutation has its own
// processed-fact/fresh-rank observation before hour 3 frees capacity. Inherited keeps both links.
//
// The reference receives only the external script, raw Dispatch creation/board/priority/status/
// label/complete-link reads and predetermined work. It computes rank with the existing sim.Run;
// no effective rank, rank answer, observed winner, slot or duration is an input. Native actions
// end the actually observed holder and compare before another completion can hide a mismatch.
// The fixture observes the synchronous live-decoder/handler/commit-hook chain, not real consumer
// delivery or runtime launch; Dispatch uses real Postgres and NATS, with no second daemon reader.
func TestAdmissionReferenceInheritsTransitiveRankAndRemovesIt(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"inherited", "link-removed", "lender-finished"} {
		t.Run(variant, func(t *testing.T) {
			r := newAdmissionReferenceFixture(t, 1)
			r.family = "admission-transitive-rank"
			r.begin(0, "initial-occupant")
			occupant := r.file("occupant", "Occupying capacity", 2, true)
			r.change(occupant.Key, map[string]any{"status": "todo"})
			initial := r.observe()
			reads := []admissionReferenceInheritanceRead{{hour: 0,
				sources: admissionReferenceInheritanceSources(r, occupant)}}

			r.begin(1, "stage-contenders")
			prerequisite := r.file("prerequisite", "Transitive prerequisite", 2, true)
			rival := r.file("rival", "Independent rival", 2, true)
			middle := r.file("middle", "Unlabelled middle lender", 2, false)
			dependent := r.file("dependent", "Unlabelled dependent lender", 2, false)
			board := []scratchIssue{dependent, rival, middle, prerequisite}
			for _, issue := range board {
				if issue.Status != "triage" {
					r.fail("scripted-staging", issue.Key, "triage before links and board moves", issue.Status, nil)
				}
			}
			r.change(dependent.Key, map[string]any{"blocked_by": []string{middle.Key}})
			r.change(middle.Key, map[string]any{"blocked_by": []string{prerequisite.Key}})
			for at := len(board) - 2; at >= 0; at-- {
				r.change(board[at].Key, map[string]any{"rank": map[string]string{"before": board[at+1].Key}})
			}
			// Neither contender becomes eligible until the whole lending chain and raw order
			// are ready. The occupied ceiling must hold throughout those writes.
			for _, contender := range []scratchIssue{prerequisite, rival} {
				r.change(contender.Key, map[string]any{"status": "todo"})
			}
			staged := r.observe()
			roots := []scratchIssue{occupant, prerequisite, rival}
			all := append(slices.Clone(roots), middle, dependent)
			sources := admissionReferenceInheritanceSources(r, all...)
			reads = append(reads, admissionReferenceInheritanceRead{hour: 1, sources: sources})
			for at := 1; at < len(board); at++ {
				if sources[board[at-1].Key].Rank >= sources[board[at].Key].Rank {
					r.fail("scripted-board", board[at].Key, "strictly increasing raw board ranks", fmt.Sprint(sources), nil)
				}
			}
			if !slices.Equal(sources[dependent.Key].BlockedBy, []string{middle.Key}) ||
				!slices.Equal(sources[middle.Key].BlockedBy, []string{prerequisite.Key}) {
				r.fail("scripted-links", prerequisite.Key, "dependent -> middle -> prerequisite", fmt.Sprint(sources), nil)
			}
			for _, lender := range []scratchIssue{middle, dependent} {
				source := sources[lender.Key]
				if source.Status != "triage" || len(source.Labels) != 0 {
					r.fail("scripted-lender", lender.Key, "unfinished unlabelled triage issue", fmt.Sprint(source), nil)
				}
			}
			for _, contender := range []scratchIssue{prerequisite, rival} {
				source := sources[contender.Key]
				if source.Status != "todo" || !slices.Contains(source.Labels, "legion") || len(source.BlockedBy) != 0 {
					r.fail("scripted-contender", contender.Key, "labelled todo with no prerequisite", fmt.Sprint(source), nil)
				}
			}

			previous := staged
			mutationAction := ""
			if variant != "inherited" {
				if variant == "link-removed" {
					mutationAction = "remove-middle-link"
					r.begin(2, mutationAction)
					// Non-nil [] replaces the whole set. A nil slice encodes null, not removal.
					r.change(middle.Key, map[string]any{"blocked_by": []string{}})
				} else {
					mutationAction = "finish-dependent-lender"
					r.begin(2, mutationAction)
					r.change(dependent.Key, map[string]any{"status": "done"})
				}
				sources = admissionReferenceInheritanceSources(r, all...)
				if variant == "link-removed" && len(sources[middle.Key].BlockedBy) != 0 {
					r.fail("scripted-link-removal", middle.Key, "a complete empty dependency read", fmt.Sprint(sources[middle.Key]), nil)
				}
				if variant == "lender-finished" && sources[dependent.Key].Status != "done" {
					r.fail("scripted-lender-finished", dependent.Key, "done", sources[dependent.Key].Status, nil)
				}
				reads = append(reads, admissionReferenceInheritanceRead{hour: 2, sources: sources})
				previous = r.observe() // This mutation settles and is compared before any completion.
			}

			input := admissionReferenceInheritanceWindow(r, reads, roots, occupant.Key)
			result, grants, err := testadmission.RunReference(input)
			if err != nil {
				t.Fatalf("run the independent transitive admission reference: %v", err)
			}
			// These are property assertions after the independent run, never simulator inputs.
			want := []string{occupant.Key, prerequisite.Key, rival.Key}
			if variant != "inherited" {
				want = []string{occupant.Key, rival.Key, prerequisite.Key}
			}
			var order []string
			for _, grant := range grants {
				order = append(order, grant.Key)
			}
			if !slices.Equal(order, want) {
				r.fail("reference-order", "", r.order(want), r.order(order), nil)
			}
			for _, root := range roots {
				issue := result.Issues[root.Key]
				if issue.Done.IsZero() || issue.Done.After(r.epoch.Add(5*time.Hour)) ||
					len(issue.Slots) != 1 || issue.Slots[0].Given.IsZero() {
					r.fail("reference-completion", root.Key, "one finished ordinary run and returned slot by hour 5", fmt.Sprint(issue), nil)
				}
			}
			comparison := admissionReferenceOrderComparison{rig: r, result: result, grants: grants}
			comparison.check(0, "initial-occupant", initial)
			comparison.check(1, "stage-contenders", staged)
			if variant != "inherited" {
				comparison.check(2, mutationAction, previous)
			}
			for at, action := range []string{"free-initial-capacity", "finish-first-contender", "finish-second-contender"} {
				hour := at + 3
				r.begin(hour, action)
				admissionReferenceFinishObserved(r, previous)
				previous = r.observe()
				comparison.check(hour, action, previous)
			}
			for _, root := range roots {
				issue := r.record(root.Key)
				if issue.Phase != phase.Done || issue.RunPermit != nil {
					r.fail("native-completion", root.Key, "done with no run permit", fmt.Sprint(issue), nil)
				}
			}
		})
	}
}

// admissionReferenceInheritanceRead contains only raw source facts at a scripted checkpoint.
// It cannot carry an observed holder, production rank answer or measured work duration.
type admissionReferenceInheritanceRead struct {
	hour    int
	sources map[string]admissionReferenceSource
}

func admissionReferenceInheritanceSources(r *admissionReferenceFixture, issues ...scratchIssue) map[string]admissionReferenceSource {
	r.t.Helper()
	sources := make(map[string]admissionReferenceSource, len(issues))
	for _, issue := range issues {
		source := r.source(issue.Key)
		if source.Priority == nil || *source.Priority != 2 || source.Status == "" || source.BlockedBy == nil {
			r.fail("scripted-source", issue.Key, "P2, a raw status and a complete non-null dependency set", fmt.Sprint(source), nil)
		}
		sources[issue.Key] = source
	}
	return sources
}

// admissionReferenceInheritanceWindow copies each raw course, including known empty labels and
// complete empty dependency reads. Link lifetimes end only when a later complete read omits the
// link, never because the script's variant or a production rank answer predicts its removal.
// Only the three scripted roots get predetermined work; unlabelled lenders keep raw statuses
// and no Timeline. The simulator chooses when the identical contender work starts and ends.
func admissionReferenceInheritanceWindow(r *admissionReferenceFixture, reads []admissionReferenceInheritanceRead, roots []scratchIssue, occupant string) window.Window {
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	w := window.Window{Format: window.Format, Project: r.cfg.Project, From: at(0), To: at(6),
		TickInterval: window.Duration(time.Hour), GateSteps: []string{"spec"},
		Parts: []window.Part{{From: at(0), To: at(6), Release: "directed-fixture", Commit: "0000000", Rule: record.MainRule.Name}},
		Caps:  []window.CapAt{{At: at(-1), Cap: 1}}, Issues: map[string]*window.Issue{}}
	for _, read := range reads {
		for key, source := range read.sources {
			issue := w.Issues[key]
			if issue == nil {
				issue = &window.Issue{Key: key, Project: r.cfg.Project, Repo: liveRepo, Created: source.CreatedAt}
				w.Issues[key] = issue
			}
			issue.Rank = append(issue.Rank, window.RankAt{At: at(read.hour), Rank: source.Rank})
			issue.Priority = append(issue.Priority, window.PriorityAt{At: at(read.hour), Priority: fmt.Sprintf("P%d", *source.Priority)})
			issue.Status = append(issue.Status, window.StatusAt{At: at(read.hour), Status: source.Status})
			issue.Labels = append(issue.Labels, window.LabelsAt{At: at(read.hour), Labels: append([]string{}, source.Labels...)})
			issue.BlockedByReads = append(issue.BlockedByReads, window.BlockedByReadAt{From: at(read.hour), Read: true})
			for i := range issue.BlockedBy {
				link := &issue.BlockedBy[i]
				if link.To.IsZero() && !slices.Contains(source.BlockedBy, link.Blocker) {
					link.To = at(read.hour)
				}
			}
			for _, blocker := range source.BlockedBy {
				if !slices.ContainsFunc(issue.BlockedBy, func(link window.BlockLink) bool {
					return link.Blocker == blocker && link.To.IsZero()
				}) {
					issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: blocker, From: at(read.hour)})
				}
			}
		}
	}
	for _, root := range roots {
		arrival, duration := 1, 1
		if root.Key == occupant {
			arrival, duration = 0, 3
		}
		issue := w.Issues[root.Key]
		issue.Timeline.Segments = []window.WorkSegment{{Phase: string(phase.Admitted), Role: "architect",
			Start: at(arrival), End: at(arrival + duration), EndedBy: "move"}}
		issue.Timeline.Leaves = []window.Leave{{At: at(arrival + duration), Status: "done"}}
	}
	return w
}
