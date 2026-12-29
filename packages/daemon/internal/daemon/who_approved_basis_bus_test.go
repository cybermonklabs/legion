package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func artifactShown(issue string, approval map[string]any) string {
	raw, err := json.Marshal(map[string]any{"issue_key": issue, "primary": true, "slug": "spec", "approval": approval})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func reviewShown(state string, version, latest int, by map[string]any, kind any, carries any, seq int64, at time.Time) map[string]any {
	shown := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": seq, "at": at.Format(time.RFC3339Nano),
		"kind": kind, "carries_version": carries}
	if len(by) > 0 {
		shown["by"] = map[string]any{"kind": by["kind"], "id": by["id"]}
	}
	return shown
}

func TestAPendingBasisOpensOnlyOnAPersonsApprovalThroughTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	const basisVersion = 4
	type row struct {
		name        string
		maker       map[string]any
		kind        any
		state       string
		carries     any
		refused     string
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
