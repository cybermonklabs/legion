package admit

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAParkedEditDoesNotSpendTheApprovalKeptForThePersonsTodo(t *testing.T) {
	t.Parallel()
	const artifact = "artifact-root"
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, parked, true)
			settleOwedPasses(t, rig.pool, rig.admission)
			stopped := issue(t, rig.pool, ownerRoot)
			if stopped.StoppedBy != ownerRoot || stopped.Status != parked || stopped.DispatchStatus != parked {
				t.Fatalf("premise: %s at %s with Dispatch at %s, stopped by %q; want %s and a self-stop", ownerRoot, stopped.Status, stopped.DispatchStatus, stopped.StoppedBy, parked)
			}
			inTx(t, rig.pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutGate(t.Context(), tx, record.DesignGate{Issue: ownerRoot, ArtifactID: artifact,
					LatestVersion: 3, ApprovedVersion: new(2)}); err != nil {
					t.Fatalf("put the gate: %v", err)
				}
			})

			newEffects := func(after int64) []record.OutboxRow {
				t.Helper()
				rows, err := rig.pool.Query(t.Context(), `select id, kind, issue, payload from outbox
					where id > $1 and ((kind = $2 and payload->>'op' = 'start') or (kind = $3 and issue = $4))
					order by (kind = $2) desc, id`,
					after, string(record.OutboxKindSupervise), string(record.OutboxKindDispatchStatus), ownerRoot)
				if err != nil {
					t.Fatalf("read starts and root status writes after outbox row %d: %v", after, err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[record.OutboxRow])
				if err != nil {
					t.Fatalf("collect starts and root status writes after outbox row %d: %v", after, err)
				}
				return got
			}
			noEffects := func(after int64, event string) {
				t.Helper()
				if rows := newEffects(after); len(rows) > 0 {
					row := rows[0]
					if row.Kind == record.OutboxKindSupervise {
						t.Fatalf("%s queued a start before the person's Todo: outbox row %d addressed to %s: %s", event, row.ID, row.Issue, row.Payload)
					}
					t.Fatalf("%s queued a status write before the person's Todo: outbox row %d addressed to %s: %s", event, row.ID, row.Issue, row.Payload)
				}
			}

			beforeApproval := outboxMark(t, rig.pool)
			priorSlots := slots(t, rig.pool)
			approval := record.EventMark{Seq: rig.nextSeq(ownerRoot), At: fixedNow}
			view := &dispatch.Issue{Key: ownerRoot, Project: testProject, Title: stopped.Title, Status: parked,
				Labels: []string{dispatch.LegionLabel}, HandedOver: true, PrimaryArtifactID: artifact}
			applyFact(t, rig.pool, rig.admission, "approval-before-parked-edit", intake.DispatchArtifact{Key: ownerRoot, ArtifactID: artifact,
				Kind: intake.DispatchArtifactApproved, Version: 3, Mark: approval, Actor: alice, Issue: view})
			settleOwedPasses(t, rig.pool, rig.admission)
			noEffects(beforeApproval, "the person's approval")

			beforeEdit := outboxMark(t, rig.pool)
			editSeq := approval.Seq + 1
			const editedTitle = "Root title edited while parked"
			rig.applyEvent("person-edits-title-at-"+parked, intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: stopped.Repo,
				Seq: editSeq, Type: "issue.updated", Status: parked, Title: editedTitle, Rank: stopped.Rank, Priority: stopped.Priority,
				Parent: deref(stopped.Parent), HandedOver: true, PersonActor: "smoke"})
			settleOwedPasses(t, rig.pool, rig.admission)
			edited := issue(t, rig.pool, ownerRoot)
			if edited.LastDispatchSeq != editSeq || edited.DispatchStatus != parked || edited.Title != editedTitle {
				t.Fatalf("the person's edit recorded title %q and Dispatch status %s at sequence %d; want %q and %s at %d",
					edited.Title, edited.DispatchStatus, edited.LastDispatchSeq, editedTitle, parked, editSeq)
			}
			noEffects(beforeEdit, "the person's parked title edit")
			if held := slots(t, rig.pool); !reflect.DeepEqual(held, priorSlots) {
				t.Fatalf("the person's parked title edit changed the slots from %+v to %+v", priorSlots, held)
			}
			if edited.StoppedBy != ownerRoot || edited.StopSeq != stopped.StopSeq || edited.Generation != stopped.Generation || edited.Status != parked {
				t.Fatalf("the person's parked title edit left %s at %s, generation %d, stopped by %q at %d; want %s, generation %d, self-stopped at %d",
					ownerRoot, edited.Status, edited.Generation, edited.StoppedBy, edited.StopSeq, parked, stopped.Generation, stopped.StopSeq)
			}

			beforeTodo := outboxMark(t, rig.pool)
			todoSeq := editSeq + 1
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			resumed := issue(t, rig.pool, ownerRoot)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.ReadmittedSeq != todoSeq {
				t.Fatalf("the person's Todo left %s at generation %d, stopped by %q, readmitted at %d; want generation %d with no stop and readmission at %d",
					ownerRoot, resumed.Generation, resumed.StoppedBy, resumed.ReadmittedSeq, stopped.Generation+1, todoSeq)
			}
			keptApproval := func(decision record.DecisionMark) bool {
				return decision.Decision == record.DecisionDesignApproved && decision.Seq == approval.Seq &&
					decision.Artifact == artifact && decision.Version == 3 && decision.Issue == ownerRoot &&
					decision.Ref == "dispatch://"+ownerRoot+"/spec" && decision.Actor == "user:alice" &&
					decision.At.Equal(approval.At)
			}
			for _, row := range newEffects(beforeTodo) {
				if row.Issue != ownerRoot || row.Kind != record.OutboxKindSupervise {
					continue
				}
				payload, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatal(err)
				}
				start := payload.(record.SuperviseRequest)
				if start.Role == claim.RoleArchitect && start.Tree == ownerRoot && start.Generation == resumed.Generation &&
					start.Readmission != nil && *start.Readmission == (record.Readmission{Issue: ownerRoot, Seq: todoSeq}) &&
					start.Kept != nil && slices.ContainsFunc(start.Kept.Decisions, keptApproval) {
					return
				}
			}
			t.Fatalf("no new architect start for %s at the person's Todo sequence %d carries the kept approval at sequence %d", ownerRoot, todoSeq, approval.Seq)
		})
	}
}
