package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// heldCloseBoard reuses the owner rig's actual merge and checks read. Only the grandchild's
// departure is held; its verifying ancestor is not in the released summary set.
func heldCloseBoard(t *testing.T, read workflow.CloseSourceReader, log *slog.Logger) *ownerRig {
	t.Helper()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		child := issues[ownerChild]
		child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		delete(issues, ownerSibling)
		delete(issues, ownerNephew)
	})
	rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
	rig.merge(ownerChild, 42)
	rig.readPasses(ownerChild, 42)
	if child := issue(t, rig.pool, ownerChild); child.Phase != phase.Verifying {
		t.Fatalf("the grandchild did not hold its merged ancestor: %+v", child)
	}
	rig.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour, Clock: func() time.Time { return fixedNow }, ReadCloseSource: read}, log)
	rig.admission.engine = rig.engine
	rig.admission.log = log
	inTx(t, rig.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: ownerChild, Project: testProject, Seq: 3,
			Status: record.Carry("testing"), Parent: record.Carry(ownerRoot)}); err != nil {
			t.Fatal(err)
		}
	})
	rig.admission.holdDeferred(map[string]intake.DispatchIssue{ownerGrandchild: intake.ListedIssue(dispatch.IssueSummary{
		Key: ownerGrandchild, Title: ownerGrandchild, Parent: record.ParentOf(ownerChild), Status: "backlog", Rank: "C", ResolvedRepo: "acme/widgets", LastSeq: 2,
	})}, 10)
	return rig
}

// heldPhaseHistory is Dispatch's complete detail plus the real decoder's input: a daemon phase
// change at S=2 and a later comment at V=3, never authority placed on the closing summary.
func heldPhaseHistory(t *testing.T) (intake.DispatchIssue, []json.RawMessage) {
	t.Helper()
	reading := intake.ObservedIssue(dispatch.Issue{Key: ownerChild, Project: testProject, Title: "the held ancestor's complete detail",
		Parent: record.ParentOf(ownerRoot), Status: "testing", Rank: "B", ResolvedRepo: "acme/widgets", LastSeq: 3, LinksKnown: true})
	source := json.RawMessage(fmt.Sprintf(`{"id":2,"issue_key":%q,"project":%q,"seq":2,"type":"issue.updated","actor":{"kind":"session","id":%q},"notify":true,"payload":{"key":%q,"title":%q,"parent":%q,"status":"testing","rank":"B","resolved_repo":"acme/widgets","external_links":[],"changed":["status"]}}`,
		ownerChild, testProject, dispatch.DaemonSession(ownerChild), ownerChild, reading.Title, ownerRoot))
	comment := json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"project":%q,"seq":3,"type":"message.created","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"body":"a later comment"}}`, ownerChild, testProject))
	if fact, unread, err := intake.DecodeDispatchEvent(testProject, ownerChild, source); err != nil || len(unread) != 0 {
		t.Fatalf("decode the withheld source %T: unread %v, error %v", fact, unread, err)
	}
	return reading, []json.RawMessage{source, comment}
}

type heldCloseRace struct {
	*Admission
	after func()
}

func (h heldCloseRace) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	ctx = h.Admission.ReadFact(ctx, pool, fact)
	if h.after != nil {
		h.after()
	}
	return ctx
}

func TestAHeldReleaseCannotConsumePreparationFromARefreshedHold(t *testing.T) {
	t.Parallel()
	for _, race := range []string{"unchanged", "refresh", "identical rehold", "target", "key set"} {
		t.Run(race, func(t *testing.T) {
			reading, events := heldPhaseHistory(t)
			var logs testlog.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			reads := 0
			rig := heldCloseBoard(t, func(ctx context.Context, recorded record.Issue, original *intake.DispatchIssue) (*intake.ReadingSource, error) {
				reads++
				if store.CommitScoped(ctx) || recorded.Key != ownerChild || original != nil {
					t.Fatalf("the held release read inside its transaction or reused another target's summary: record %+v, reading %+v", recorded, original)
				}
				change, err := intake.NewestStatusChange(events, reading.Seq)
				return &intake.ReadingSource{Reading: reading, Change: change, LinksAfter: recorded.LastDispatchSeq}, err
			}, log)
			before := issue(t, rig.pool, ownerRoot)
			position := intake.DispatchConsumerPosition{AckFloorStream: 10, Idle: true}
			wrapper := heldCloseRace{Admission: rig.admission, after: func() {
				summary := stillHeld(rig.admission)[ownerGrandchild]
				switch race {
				case "refresh":
					summary.Seq++
					rig.admission.refreshHeldSummary(summary)
				case "identical rehold":
					rig.admission.holdDeferred(map[string]intake.DispatchIssue{ownerGrandchild: summary}, 10)
				case "target":
					rig.admission.mu.Lock()
					rig.admission.target++
					rig.admission.mu.Unlock()
				case "key set":
					rig.admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-99": intake.ListedIssue(dispatch.IssueSummary{
						Key: "LEGION-99", Status: "backlog", LastSeq: 1, ResolvedRepo: "acme/widgets",
					})}, 10)
				}
			}}
			if result, err := intake.ApplyFact(t.Context(), rig.pool, "dispatch", "held-closing-position", position, rig.engine, wrapper); err != nil || result.Refusal != nil {
				t.Fatalf("apply the held release: refusal %+v, error %v", result.Refusal, err)
			}
			child := issue(t, rig.pool, ownerChild)
			if reads != 1 || child.Phase != phase.Done || child.Status != record.DoneStatus || len(stillHeld(rig.admission)) != 0 {
				t.Fatalf("the normal held release or independent close was lost: reads %d, child %+v, held %+v", reads, child, stillHeld(rig.admission))
			}
			var mirror []record.DispatchIssueRow
			inTx(t, rig.pool, func(tx pgx.Tx) {
				var err error
				mirror, err = record.NewStore().DispatchIssuesOf(t.Context(), tx, []string{ownerChild})
				if err != nil {
					t.Fatal(err)
				}
			})
			if len(mirror) != 1 {
				t.Fatalf("the source mirror disappeared: %+v", mirror)
			}
			open := record.ChildOpen(mirror[0], &child)
			if race == "unchanged" {
				parent := issue(t, rig.pool, ownerRoot)
				if open || child.LastDispatchSeq != reading.Seq || child.Title != reading.Title || parent.Phase != before.Phase ||
					!parent.Entered.Equal(before.Entered) || !slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == ownerRoot }) {
					t.Fatalf("the bounded release failed to consume its ancestor source before judging the parent: child %+v, parent %+v, open %t", child, parent, open)
				}
				return
			}
			if !open || child.LastDispatchSeq >= reading.Seq || !strings.Contains(logs.String(), "a closed member's newer reading has no valid prepared source") ||
				!strings.Contains(logs.String(), ownerChild) {
				t.Fatalf("%s consumed stale summary-bound preparation instead of leaving the explicit hold and Warn: child %+v, open %t, logs %s", race, child, open, logs.String())
			}
		})
	}
}

func TestAPositionWithoutAReleasableSetReadsNoCloseSource(t *testing.T) {
	t.Parallel()
	reading, events := heldPhaseHistory(t)
	reads := 0
	log := slog.New(slog.NewTextHandler(&testlog.Buffer{}, nil))
	rig := heldCloseBoard(t, func(_ context.Context, recorded record.Issue, _ *intake.DispatchIssue) (*intake.ReadingSource, error) {
		reads++
		change, err := intake.NewestStatusChange(events, reading.Seq)
		return &intake.ReadingSource{Reading: reading, Change: change, LinksAfter: recorded.LastDispatchSeq}, err
	}, log)
	if _, err := intake.ApplyFact(t.Context(), rig.pool, "dispatch", "position-before-target", intake.DispatchConsumerPosition{AckFloorStream: 9}, rig.engine, rig.admission); err != nil {
		t.Fatalf("apply the position before its target: %v", err)
	}
	if reads != 0 || issue(t, rig.pool, ownerChild).Phase != phase.Verifying || len(stillHeld(rig.admission)) != 1 {
		t.Fatalf("a position behind its target prepared or released a close: reads %d, child %+v, holds %+v", reads, issue(t, rig.pool, ownerChild), stillHeld(rig.admission))
	}
	releasing, _ := rig.admission.releasable(intake.DispatchConsumerPosition{AckFloorStream: 10})
	rig.admission.clearReleased(releasing)
	if _, err := intake.ApplyFact(t.Context(), rig.pool, "dispatch", "position-without-holds", intake.DispatchConsumerPosition{AckFloorStream: 10}, rig.engine, rig.admission); err != nil {
		t.Fatalf("apply the position with no held summaries: %v", err)
	}
	if reads != 0 || issue(t, rig.pool, ownerChild).Phase != phase.Verifying {
		t.Fatalf("a position with no releasable set read a source: reads %d, child %+v", reads, issue(t, rig.pool, ownerChild))
	}
}
