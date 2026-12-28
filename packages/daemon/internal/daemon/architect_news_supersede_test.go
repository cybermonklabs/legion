package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestANewerEntrysTaskTakesTheUntakenNewsOfARootArchitectAndTellsIt(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, pathRoot, claim.RoleArchitect)
	for _, held := range []struct {
		name     string
		newsOnly bool
	}{
		{"a task of news alone", true},
		{"the task of the entry before, carrying the news", false},
	} {
		for _, became := range []struct {
			name            string
			gone, confirmed bool
		}{
			{name: "never sent"},
			{name: "sent and acknowledged, then its process went before any turn", gone: true},
			{name: "confirmed by a turn its process's end then took back", gone: true, confirmed: true},
		} {
			t.Run(held.name+"/"+became.name, func(t *testing.T) {
				r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Admitted})
				r.told(pathRoot, record.AudienceArchitect, 4)
				var machine *supervise.Machine
				var conn *fake.Conn
				var newsTask supervise.Delivery
				if held.newsOnly {
					r.architectRow(1, "Take the tree up.")
					r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up.", Entry: 1})
					r.run(startOf(pathRoot, claim.RoleArchitect, false))
					machine, conn = r.connect(pathRoot, claim.RoleArchitect)
					r.delivered(machine)
					r.startTurn(machine)
					endTurn(r.ctx, t, machine, token)
					r.recordArchitectChanges()
					r.queueArchitectStart(record.SuperviseRequest{News: true})
					if !became.gone {
						ownTurn(r.ctx, t, machine, token)
					}
					if got := r.run(startOf(pathRoot, claim.RoleArchitect, true)); len(got) != 1 {
						t.Fatalf("the architect's news-only starts run = %d, want one", len(got))
					}
				} else {
					r.recordArchitectChanges()
					r.architectRow(1, "Take the tree up.")
					r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up.", Entry: 1})
					r.run(startOf(pathRoot, claim.RoleArchitect, false))
					var found bool
					if machine, found = r.sup.Machine(token); !found {
						t.Fatal("the architect's start created no claim")
					}
					if became.gone {
						machine, conn = r.connect(pathRoot, claim.RoleArchitect)
					}
				}
				if became.gone {
					newsTask = r.delivered(machine)
					if became.confirmed {
						r.startTurn(machine)
						r.wantTold("after the turn confirmed the held task", pathRoot, record.AudienceArchitect, 5, false)
					}
					if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
						Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
						t.Fatalf("end the architect's process: %v", err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				}
				p := machine.Claim().Pending
				if p == nil || p.NewsOnly != held.newsOnly || !p.ConfirmedAt.IsZero() || len(p.News) == 0 {
					t.Fatalf("the architect holds %+v, want an untaken task carrying the news (news alone %t): the case's own premise", p, held.newsOnly)
				}
				newsTask = *p
				r.wantTold("before the newer entry's start", pathRoot, record.AudienceArchitect, 4, false)

				before := 0
				if conn != nil && !became.gone {
					before = len(conn.Prompts())
				}
				r.architectRow(2, "Carry the tree on.")
				r.queueArchitectStart(record.SuperviseRequest{Task: "Carry the tree on.", Entry: 2})
				r.run(startOf(pathRoot, claim.RoleArchitect, false))

				entryTask := machine.Claim().Pending
				if entryTask == nil || entryTask.ID == newsTask.ID || entryTask.NewsOnly || entryTask.Entry != 2 {
					t.Fatalf("the architect holds %+v after the entry-2 start, want that entry's task in place of %s", entryTask, newsTask.ID)
				}
				var carried record.DeliveryNews
				if err := json.Unmarshal(entryTask.News, &carried); err != nil || len(carried.Items) != 1 ||
					carried.Items[0].Audience != record.AudienceArchitect || carried.Items[0].To != 5 {
					t.Fatalf("the entry's task carries %s (%v), want the architect's summary of version 5", entryTask.News, err)
				}
				r.wantTold("after the newer entry's task took the held task's place", pathRoot, record.AudienceArchitect, 4, false)

				if became.gone || !held.newsOnly {
					machine, conn = r.connect(pathRoot, claim.RoleArchitect)
				} else {
					endTurn(r.ctx, t, machine, token)
				}
				sent := r.delivered(machine)
				prompts := conn.Prompts()[before:]
				if len(prompts) != 1 || prompts[0].DeliveryID != sent.ID || !strings.Contains(prompts[0].Message, "Carry the tree on.") ||
					!strings.Contains(prompts[0].Message, "version 5") {
					t.Fatalf("the architect's prompts once it could take one = %+v, want the entry's task alone, carrying the news of version 5", prompts)
				}
				r.startTurn(machine)
				r.wantTold("after the entry's task was confirmed", pathRoot, record.AudienceArchitect, 5, false)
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
			machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, tc.given)
			if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
				t.Fatalf("run the root architect's news-only start: %v", err)
			}
			if _, news := pendingNews(t, machine); len(news.Items) != 1 || news.Items[0].Audience != record.AudienceArchitect || news.Items[0].To != 5 {
				t.Fatalf("the root architect's task carries %+v, want its summary of version 5: %s", news, tc.why)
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
