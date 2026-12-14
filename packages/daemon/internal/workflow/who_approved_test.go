package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// outboxHeld is every row the outbox holds, by id and kind, in the order it wrote them: what an
// event that changes nothing leaves as it found it.
func outboxHeld(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select id::text || ':' || kind from outbox order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	held := []string{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox: %v", err)
	}
	return held
}

// approvalShown is what a failure says of the record's approval of a document: the document and
// the version a person approved, with where Dispatch recorded that approval.
func approvalShown(approval record.DesignApproval) string {
	approved := "none"
	if approval.ApprovedVersion != nil {
		approved = fmt.Sprintf("version %d at seq %d", *approval.ApprovedVersion, approval.ApprovedMark.Seq)
	}
	return fmt.Sprintf("{document %s, approved %s}", approval.ArtifactID, approved)
}

// Only an approval Dispatch records as a person's raises the record's approval of a root's design
// document: an actor of kind `user` that names an id, with the review's kind `person` or no kind
// key at all, which reads as `person`, the default of Dispatch's column. A person's approval made
// through a session of theirs is one too: Dispatch names the person as its actor (the session is
// only the actor's `act`, which the fact does not keep). So is Dispatch's carry of a person's
// approval (carries_version set), which keeps the actor and the kind of the approval it carries.
// An approval by a session, by an App (`github_app`), by Dispatch itself (`system`), by an actor of
// the empty kind a shared token acts under, by nobody, or by a `user` that names no id is no
// person's, and neither is a person's plan review (kind `plan_review`), Dispatch's carry of a
// session's approval or its carry of a plan review: each changes nothing at all, so the approval
// row, every notice and every other row the outbox holds stay as they stood.
func TestOnlyAPersonsApprovalOrItsCarryRaisesTheRecordsApproval(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	session := dispatch.Actor{Kind: "session", ID: "session-other"}
	for _, tc := range []struct {
		name  string
		by    dispatch.Actor
		kind  *string
		carry bool
		// noKey is an approval stored before Dispatch kept review kinds or carries: no `kind` key
		// and no `carries_version` key.
		noKey  bool
		raises bool
	}{
		{name: "a person's approval", by: person, kind: new("person"), raises: true},
		{name: "a person's approval made through a session of theirs", by: dispatch.Actor{Kind: "user", ID: "smoke"}, kind: new("person"), raises: true},
		{name: "a person's approval with no kind key", by: person, noKey: true, raises: true},
		{name: "Dispatch's carry of a person's approval", by: person, kind: new("person"), carry: true, raises: true},
		{name: "a session's approval", by: session, kind: new("person")},
		{name: "a github_app's approval", by: dispatch.Actor{Kind: "github_app", ID: "acme-checks"}, kind: new("person")},
		{name: "Dispatch's own approval", by: dispatch.SettlementActor, kind: new("person")},
		{name: "an approval by an actor of the empty kind", by: dispatch.Actor{ID: "shared-token"}, kind: new("person")},
		{name: "an approval naming nobody", kind: new("person")},
		{name: "an approval by a user with an empty id", by: dispatch.Actor{Kind: "user"}, kind: new("person")},
		{name: "a person's plan review", by: person, kind: new("plan_review")},
		{name: "Dispatch's carry of a session's approval", by: session, kind: new("person"), carry: true},
		{name: "Dispatch's carry of a person's plan review", by: person, kind: new("plan_review"), carry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			seedGatedTree(t, pool)
			seedDocument(t, pool, gatedRoot, record.DesignStepSpec, gateDoc)
			before, held := approvalsOf(t, pool, gatedRoot)[record.DesignStepSpec], outboxHeld(t, pool)
			approval := intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactApproved, Version: 2, Mark: askSeq(9),
				Actor: tc.by, ReviewKind: tc.kind, CarryKnown: !tc.noKey}
			if tc.carry {
				// Dispatch's carry onto version 2 of the approval of version 1.
				approval.CarriesVersion = new(1)
			}

			apply("approval", approval)

			after := approvalsOf(t, pool, gatedRoot)[record.DesignStepSpec]
			if tc.raises {
				if after.ApprovedVersion == nil || *after.ApprovedVersion != 2 {
					t.Fatalf("the spec's approval = %s, want version 2 approved", approvalShown(after))
				}
				if approved := noticesOfKind(t, pool, gatedRoot, "design-approved"); len(approved) != 1 || approved[0].Version != 2 {
					t.Fatalf("design-approved notices = %#v, want one of version 2", approved)
				}
				return
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("the spec's approval = %s, want it as it stood, %s: an approval that is no person's changes nothing", approvalShown(after), approvalShown(before))
			}
			if now := outboxHeld(t, pool); !reflect.DeepEqual(now, held) {
				t.Fatalf("the outbox holds %v, want %v as it stood: an approval that is no person's tells nobody and queues nothing", now, held)
			}
		})
	}
}
