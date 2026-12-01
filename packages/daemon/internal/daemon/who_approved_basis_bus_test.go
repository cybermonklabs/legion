package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// artifactShown is Dispatch's answer of GET /api/v1/artifacts/{id} for a primary document of
// issue whose approval is approval.
func artifactShown(issue string, approval map[string]any) string {
	raw, err := json.Marshal(map[string]any{"issue_key": issue, "primary": true, "slug": "spec", "approval": approval})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// reviewShown is the approval of an artifact read that shows the review in state of version, at
// latest version latest, by by, of kind, carrying carries (nil for none), at seq.
func reviewShown(state string, version, latest int, by map[string]any, kind any, carries any, seq int64, at time.Time) map[string]any {
	shown := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": seq, "at": at.Format(time.RFC3339Nano),
		"kind": kind, "carries_version": carries}
	if len(by) > 0 {
		shown["by"] = map[string]any{"kind": by["kind"], "id": by["id"]}
	}
	return shown
}

// An approval ends or opens a step's wait on an ancestor's approval request only where it is a
// person's or Dispatch's carry of one (dispatch://INFRA-6845 R2), through the bus. Each row is a
// root of its own whose spec step waits, pending, on an open approval request of version 4 of its
// own ancestor's primary document, an issue the daemon does not record. The seeds that the
// registration and the boot queue read the request while it is open and finish; from then on the
// fake holds every read of the ancestor's document, so a seed that a delivery queues stays in the
// outbox until the row releases it. The ancestor's approval of version 4 by a session, by an App,
// of kind `plan_review` and by nobody (`{}`), each stored, served and published, queues no seed,
// leaves the step pending and logs the rule's line naming that review. A person's approval queues
// exactly one seed, and the released read opens the step; a person's changes request of version 4,
// and a session's, each queue one seed, and the released read ends the wait, since a changes
// request keeps the effect it has now. Dispatch's carry of a person's approval of 4 onto version 5
// (`carries_version` 4), its envelope alone published, queues one seed, and the released read
// opens the step on version 4, with no registration.
func TestAPendingBasisOpensOnlyOnAPersonsApprovalThroughTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	const basisVersion = 4
	type row struct {
		name string
		// reviews is the events the fake stores of the ancestor's document, oldest first, of which
		// the last is published; shown the read the fake serves once they are stored.
		maker   map[string]any
		kind    any
		state   string
		carries any
		// refused names the kind of the rule's line, for a maker that is no person.
		refused string
		// opens and ends are what the released seed does; neither for a refused row, which queues
		// none.
		opens, ends bool
	}
	rows := []row{
		{name: "a session's approval", maker: busSession, kind: "person", state: "approved", refused: "person"},
		{name: "an App's approval", maker: busApp, kind: "person", state: "approved", refused: "person"},
		{name: "a plan review", maker: busPerson, kind: "plan_review", state: "approved", refused: "plan_review"},
		{name: "an approval naming nobody", maker: busNobody, kind: "person", state: "approved", refused: "person"},
		{name: "a person's approval", maker: busPerson, kind: "person", state: "approved", opens: true},
		{name: "a person's changes request", maker: busPerson, kind: "person", state: "changes_requested", ends: true},
		{name: "a session's changes request", maker: busSession, kind: "person", state: "changes_requested", ends: true},
		{name: "Dispatch's carry of a person's approval onto the next version", maker: busPerson, kind: "person", state: "approved", carries: basisVersion, opens: true},
	}
	roots, ancestors := make([]string, len(rows)), make([]string, len(rows))
	registered := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	for i := range rows {
		roots[i], ancestors[i] = r.key(10+i), r.key(50+i)
		root, ancestor := roots[i], ancestors[i]
		r.board.show(ancestor, "in_progress")
		r.board.approvals.showBody("spec-"+ancestor, artifactShown(ancestor, map[string]any{"state": "awaiting", "latest_version": basisVersion,
			"ask_id": "ask-" + ancestor, "waiting_on": "human"}))
		r.showDraft("spec-"+root, 1)
		basis := record.GateBasis{Issue: ancestor, ArtifactID: "spec-" + ancestor, Version: basisVersion, Approval: record.EventMark{Seq: 1, At: registered},
			Approver: actorName(busPerson), Serves: []string{"dispatch://" + ancestor + "/spec#b-r1@v4"}, Reason: root + " delivers r1 of " + ancestor + ".",
			Session: "session-architect", RegisteredAt: registered}
		r.seedRoot(r.rootAt(root, phase.Admitted), record.PendOnBasis(record.DesignGate{Step: record.DesignStepSpec, ArtifactID: "spec-" + root, LatestVersion: 1},
			basis, "ask-"+ancestor))
	}
	r.boot()
	r.waitSeeded(record.OutboxKindPendingBasisSeed, roots...)
	r.waitSeeded(record.OutboxKindGateSeed, roots...)
	releases := make([]func(), len(rows))
	for i := range rows {
		if gate := r.gate(roots[i]); !gate.PendingOnBasis() {
			t.Fatalf("the spec step of %s after its seeds = %s, want it pending on %s's request", roots[i], gateShown(gate), ancestors[i])
		}
		releases[i] = r.board.holdDocument("spec-" + ancestors[i])
	}

	for i, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			root, ancestor, artifact := roots[i], ancestors[i], "spec-"+ancestors[i]
			// A row ends with its held read released, so the seed a failing row queued runs and
			// leaves the outbox's lane to the next row.
			defer releases[i]()
			typ, version := "artifact.approved", basisVersion
			if tc.state == "changes_requested" {
				typ = "artifact.changes_requested"
			}
			review := r.event(ancestor, typ, 5, tc.maker, reviewPayload(artifact, basisVersion, tc.maker)).with(map[string]any{"kind": tc.kind})
			if typ == "artifact.changes_requested" {
				review = review.with(map[string]any{"reason": "name the rollback path"})
			}
			if tc.carries != nil {
				// The person's approval of 4, then Dispatch's carry of it onto 5: only the carry's
				// envelope is published.
				r.store(review)
				version = basisVersion + 1
				review = r.event(ancestor, typ, 6, tc.maker, reviewPayload(artifact, version, tc.maker)).with(map[string]any{"carries_version": tc.carries,
					"reason": "Kept from version 4"})
			}
			r.store(review)
			shown := reviewShown(tc.state, version, version, tc.maker, tc.kind, tc.carries, review.Seq, review.At)
			if tc.state == "changes_requested" {
				shown["reason"] = "name the rollback path"
			}
			r.board.approvals.showBody(artifact, artifactShown(ancestor, shown))
			r.applied(review)

			seeds := r.outboxCount(root, record.OutboxKindPendingBasisSeed)
			if tc.refused != "" {
				if seeds != 0 {
					t.Fatalf("%s holds %d pending-basis seeds after %s's review, want none: an approval that is no person's cues no read", root, seeds, actorName(tc.maker))
				}
				if gate := r.gate(root); !gate.PendingOnBasis() || record.GateOpen(gate) {
					t.Fatalf("the spec step of %s = %s, want it still pending", root, gateShown(gate))
				}
				assertRefused(t, r.refusals(ancestor, artifact), version, actorName(tc.maker), tc.refused, nil)
				return
			}
			if seeds != 1 {
				t.Fatalf("%s holds %d pending-basis seeds after the delivery, want the one it cued", root, seeds)
			}
			if gate := r.gate(root); !gate.PendingOnBasis() {
				t.Fatalf("the spec step of %s before its seed runs = %s, want it still pending", root, gateShown(gate))
			}
			releases[i]()
			r.waitSeeded(record.OutboxKindPendingBasisSeed, root)
			gate := r.gate(root)
			switch {
			case tc.opens && (!record.GateOpen(gate) || !gate.OnBasis() || gate.Basis.Version != basisVersion):
				t.Fatalf("the spec step of %s after its seed = %s, on basis %t; want it open on version %d of %s", root, gateShown(gate), gate.OnBasis(),
					basisVersion, artifact)
			case tc.ends && (record.GateOpen(gate) || gate.PendingOnBasis()):
				t.Fatalf("the spec step of %s after its seed = %s, pending %t; want the wait ended", root, gateShown(gate), gate.PendingOnBasis())
			}
		})
	}
}
