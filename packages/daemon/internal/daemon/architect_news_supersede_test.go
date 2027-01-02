package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARootArchitectThatANewerEntryOvertookHearsItsNewsOnce(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, pathRoot, claim.RoleArchitect)
	for name, newsOnly := range map[string]bool{"a start of the news waits": true, "the start of the entry before waits with the news": false} {
		for end, gone := range map[string]bool{"its process lives": false, "its process ends": true} {
			t.Run(name+", and "+end, func(t *testing.T) {
				r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Admitted})
				r.told(pathRoot, record.AudienceArchitect, 4)
				r.architectRow(1, "Take the tree up.")
				if newsOnly {
					r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up.", Entry: 1})
					r.run(startOf(pathRoot, claim.RoleArchitect, false))
					r.connect(pathRoot, claim.RoleArchitect)
					r.hearsOnce(pathRoot, claim.RoleArchitect)
					r.recordArchitectChanges()
					r.queueArchitectStart(record.SuperviseRequest{News: true})
				} else {
					r.recordArchitectChanges()
					r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up.", Entry: 1})
				}
				if got := r.run(startOf(pathRoot, claim.RoleArchitect, newsOnly)); len(got) != 1 {
					t.Fatalf("the architect's starts run = %d, want one", len(got))
				}
				if !newsOnly {
					r.connect(pathRoot, claim.RoleArchitect)
				}
				machine, found := r.sup.Machine(token)
				if !found {
					t.Fatal("the architect's start created no claim")
				}
				if gone {
					if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
						Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
						t.Fatalf("end the architect's process: %v", err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				}
				if waiting := r.held(wordsFor(t, pathRoot, claim.RoleArchitect)); len(waiting) != 1 {
					t.Fatalf("%d messages wait for the architect, want the one of its first start: the case's own premise", len(waiting))
				}
				r.wantTold("before the newer entry's start", pathRoot, record.AudienceArchitect, 4, false)

				r.architectRow(2, "Carry the tree on.")
				r.queueArchitectStart(record.SuperviseRequest{Task: "Carry the tree on.", Entry: 2})
				r.run(startOf(pathRoot, claim.RoleArchitect, false))
				if given := machine.Claim().GivenEntryOf(claim.RoleArchitect); given != 2 {
					t.Fatalf("the architect was given entry %d after the entry-2 start, want 2", given)
				}
				r.wantTold("after the newer entry's start", pathRoot, record.AudienceArchitect, 4, false)

				heard := r.hears(pathRoot, claim.RoleArchitect)
				times := func(words string) (n int) {
					for _, said := range heard {
						n += strings.Count(said.text, words)
					}
					return n
				}
				news := slices.DeleteFunc(slices.Clone(heard), func(said heardWords) bool { return len(said.news.Items) == 0 })
				if times("Carry the tree on.") != 1 || times("Take the tree up.") != 0 || len(news) != 1 || !strings.Contains(news[0].text, "version 5") {
					t.Fatalf("the architect heard %+v, want the task of entry 2 once, no task of entry 1 and the news of version 5 in one message", heard)
				}
				if item := news[0].news.Items[0]; len(news[0].news.Items) != 1 || item.Audience != record.AudienceArchitect || item.To != 5 {
					t.Fatalf("the architect was told %+v, want its summary of version 5", news[0].news)
				}
				r.wantTold("after it heard what its starts say", pathRoot, record.AudienceArchitect, 5, false)
			})
		}
	}
}

func TestTheRootArchitectsSummaryReachesItAtTheEntryItsRowNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		given   int64
		reaches bool
		why     string
	}{
		{name: "an architect given the entry its row names", given: 2, reaches: true,
			why: "its claim holds the work its row states, so the summary goes by a task of its own"},
		{name: "an architect behind the entry its row names", given: 1,
			why: "its owed entry's start carries the summary, so no task of news alone goes in front of it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			r.told(reconcileRoot, record.AudienceHolder, 5)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			token := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, tc.given)
			r.inTx(func(tx pgx.Tx) error {
				return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleArchitect, Claim: token, Entry: 2,
					EntryTask: "Carry the tree on.", EntryRaisedAt: time.Now().UTC()})
			})

			if err := r.reconcile(0); err != nil {
				t.Fatalf("reconcile the tree's news: %v", err)
			}

			starts := r.newsStarts()
			if !tc.reaches {
				if len(starts) != 0 {
					t.Fatalf("the news-only starts = %v, want none: %s", startsTo(starts), tc.why)
				}
				return
			}
			if got := startsTo(starts); len(got) != 1 || got[0] != reconcileRoot+"/architect@" {
				t.Fatalf("the news-only starts = %v, want the root architect's one: %s", got, tc.why)
			}
			_ = r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, tc.given)
			r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, tc.given)
			if _, news := r.says(starts[0].row); len(news.Items) != 1 || news.Items[0].Audience != record.AudienceArchitect || news.Items[0].To != 5 {
				t.Fatalf("the root architect is told %+v, want its summary of version 5: %s", news, tc.why)
			}
		})
	}
}

func (r *newsPathRig) architectRow(entry int64, task string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.root, Role: claim.RoleArchitect,
			Claim: mustClaimToken(r.t, r.root, claim.RoleArchitect), Entry: entry, EntryTask: task, EntryRaisedAt: time.Now().UTC()})
	})
}

func (r *newsPathRig) queueArchitectStart(request record.SuperviseRequest) {
	r.t.Helper()
	request.Op, request.Tree, request.Role, request.Generation = "start", r.root, claim.RoleArchitect, 1
	r.inTx(func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(r.root, request, time.Now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(r.ctx, tx, row)
	})
}

func (r *newsPathRig) recordArchitectChanges() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignChanges(r.ctx, tx, record.DesignChanges{VersionPair: record.VersionPair{ArtifactID: pathDoc, From: 4, To: 5},
			State: record.DesignChangesRead, ReadAt: time.Now().UTC(), Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}}})
	})
}
