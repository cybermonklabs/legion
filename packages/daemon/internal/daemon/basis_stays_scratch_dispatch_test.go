package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var smoke = dispatch.Actor{Kind: "user", ID: "smoke"}

func (r *personHandoverRig) restart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	settled(r.t, r.d, "answer its state after the restart", func(api.State) bool { return true })
}

func (r *personHandoverRig) catchUpNow(key string) record.CatchUpGate {
	r.t.Helper()
	return catchUpGate(r.t, r.composeCatchUp(key).notice)
}

type queuedCatchUp struct {
	id, telling int64
	reason      string
}

type composedCatchUp struct {
	queued []queuedCatchUp
	id     int64
	notice record.Notice
}

func (r *personHandoverRig) composeCatchUp(key string) composedCatchUp {
	t := r.t
	t.Helper()
	root := r.record(key)
	launch := r.architects[key].launch.Generation
	var composed composedCatchUp
	if err := store.Transact(t.Context(), r.pool, func(_ context.Context, tx pgx.Tx) error {
		if err := record.LockCatchUps(t.Context(), tx, key); err != nil {
			return err
		}
		for _, row := range catchUpRows(t, tx, key) {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return err
			}
			notice := payload.(record.Notice)
			composed.queued = append(composed.queued, queuedCatchUp{id: row.ID, telling: cmp.Or(notice.ResendOf, row.ID), reason: notice.Reason})
		}
		if err := workflow.QueueCatchUp(t.Context(), tx, record.NewStore(), r.cfg.Gates.Steps(), root, launch, "", time.Now().UTC()); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(t.Context(), `select id, payload from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'
			and payload->>'resend_of' is null order by id desc limit 1`, string(record.OutboxKindNotice), key).Scan(&composed.id, &payload); err != nil {
			return err
		}
		return json.Unmarshal(payload, &composed.notice)
	}); err != nil {
		t.Fatalf("compose the catch-up of the architect of %s: %v", key, err)
	}
	if composed.notice.CatchUp == nil {
		t.Fatalf("the catch-up composed for the architect of %s carries no tree: %+v", key, composed.notice)
	}
	return composed
}

func (r *personHandoverRig) otherNotices(key string) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select (payload->>'kind') || ': ' || coalesce(payload->>'reason', '') from outbox
		where kind = $1 and issue = $2 and payload->>'kind' <> 'catch-up' order by id`, string(record.OutboxKindNotice), key)
	if err != nil {
		r.t.Fatalf("read the notices of %s: %v", key, err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the notices of %s: %v", key, err)
	}
	return notices
}

type stepReads struct {
	step                          api.GatedStepView
	row                           record.DesignGate
	phase                         phase.Phase
	caught                        record.Notice
	stepJSON, rowJSON, caughtJSON string
	notices                       []string
	queued                        int
	foreign                       []string
	own                           *ownCatchUps
}

type ownCatchUps struct{ ids []int64 }

func (r *personHandoverRig) stepReads(key string, own *ownCatchUps) stepReads {
	t := r.t
	t.Helper()
	state, _ := settled(t, r.d, "answer its state", func(api.State) bool { return true })
	reads := stepReads{step: stepOf(state, key), row: r.gates(key)[record.DesignStepSpec], phase: state.Issues[key].Phase, own: own}
	composed := r.composeCatchUp(key)
	if reads.own == nil {
		reads.own = &ownCatchUps{}
		for _, queued := range composed.queued {
			reads.own.ids = append(reads.own.ids, queued.telling)
		}
	}
	for _, queued := range composed.queued {
		if !slices.Contains(reads.own.ids, queued.telling) {
			reads.foreign = append(reads.foreign, fmt.Sprintf("row %d: %s", queued.id, queued.reason))
		}
	}
	reads.own.ids = append(reads.own.ids, composed.id)
	reads.queued, reads.caught, reads.notices = len(composed.queued), composed.notice, r.otherNotices(key)
	reads.stepJSON, reads.rowJSON, reads.caughtJSON = encodeRead(t, key, reads.step), encodeRead(t, key, reads.row), encodeRead(t, key, reads.caught)
	return reads
}

func encodeRead(t *testing.T, key string, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T of %s: %v", value, key, err)
	}
	return string(encoded)
}

func (r *personHandoverRig) firstReads(run basisRun) stepReads {
	t := r.t
	t.Helper()
	root, parent := run.root.Key, run.parent
	reads := r.stepReads(root, nil)
	if step := reads.step; step.Status != api.GatedStepOpenOnBasis || step.ApprovedVersion == nil || *step.ApprovedVersion != run.rootVersion ||
		step.CurrentVersion != run.rootVersion || step.Basis == nil || step.Basis.Issue != parent.Key || step.Basis.ArtifactID != parent.PrimaryArtifactID ||
		step.Basis.Version != run.basisVersion {
		t.Fatalf("at the first read the state serves %s's spec step %+v (basis %+v), want it %s at its version %d on version %d of %s's primary document",
			root, step, step.Basis, api.GatedStepOpenOnBasis, run.rootVersion, run.basisVersion, parent.Key)
	}
	if row := reads.row; !record.GateOpen(row) || !row.OnBasis() || *row.ApprovedVersion != run.rootVersion || row.Basis.Issue != parent.Key ||
		row.Basis.ArtifactID != parent.PrimaryArtifactID || row.Basis.Version != run.basisVersion {
		t.Fatalf("at the first read the daemon stores %s's spec row %+v (basis %+v), want it open at its version %d on version %d of %s's primary document",
			root, row, row.Basis, run.rootVersion, run.basisVersion, parent.Key)
	}
	if caught := catchUpGate(t, reads.caught); !caught.Open || caught.Pending || caught.Version != run.rootVersion || caught.Basis == nil ||
		caught.Basis.Issue != parent.Key || caught.Basis.Artifact != parent.PrimaryArtifactID || caught.Basis.Version != run.basisVersion {
		t.Fatalf("at the first read the catch-up of %s's architect states its spec step %+v (basis %+v), want it open at its version %d on version %d of %s's primary document",
			root, caught, caught.Basis, run.rootVersion, run.basisVersion, parent.Key)
	}
	t.Logf("%s, first read: its spec step %s at its version %d on version %d of %s's primary document in the state, the row and the catch-up; %d catch-up(s) queued before it",
		root, reads.step.Status, run.rootVersion, run.basisVersion, parent.Key, reads.queued)
	return reads
}

func (r *personHandoverRig) stays(act, key string, want stepReads) {
	t := r.t
	t.Helper()
	got := r.stepReads(key, want.own)
	switch {
	case got.stepJSON != want.stepJSON:
		t.Fatalf("%s: the state serves %s's spec step %s, want it as it stood: %s", act, key, got.stepJSON, want.stepJSON)
	case got.rowJSON != want.rowJSON:
		t.Fatalf("%s: the daemon stores %s's spec row %s, want it as it stood: %s", act, key, got.rowJSON, want.rowJSON)
	case got.phase != want.phase:
		t.Fatalf("%s: %s stands at %s, want %s: no act on the ancestor moves it", act, key, got.phase, want.phase)
	case got.caughtJSON != want.caughtJSON:
		t.Fatalf("%s: the catch-up of %s's architect reads %s, want it as it stood: %s", act, key, got.caughtJSON, want.caughtJSON)
	case len(got.foreign) > 0:
		t.Fatalf("%s: the daemon queued the catch-ups %q for %s's architect since the last read, want none but the proof's own (rows %v)",
			act, got.foreign, key, want.own.ids)
	case !slices.Equal(got.notices, want.notices):
		t.Fatalf("%s: the notices queued for %s's architect = %q, want them as they stood: %q", act, key, got.notices, want.notices)
	}
	t.Logf("%s: %s stays at %s with its spec step %s; its whole catch-up as it stood (decided %q, kept %s); %d catch-up(s) queued before this read, none but the proof's own",
		act, key, got.phase, got.stepJSON, got.caught.CatchUp.Decided, encodeRead(t, key, got.caught.CatchUp.Kept), got.queued)
}

func (r *personHandoverRig) launches(token string) int {
	count := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && string(call.Spec.Claim) == token {
			count++
		}
	}
	return count
}

func (r *personHandoverRig) readmit(key string) (storedTask, api.State) {
	t := r.t
	t.Helper()
	before := r.record(key).Generation
	r.handovers.hold(key, before+1)
	r.setStatus(key, "backlog")
	settled(t, r.d, "release the slot of "+key+" once the person moved it to the backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, key)
	})
	r.cleaned(key)
	token := r.architectToken(key)
	launched := r.launches(string(token))
	setDispatchStatus(t, r.baseURL, key, "todo")
	state, _ := settled(t, r.d, "re-admit "+key+" as a new generation", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, key) && s.Issues[key].Generation == before+1
	})
	testwait.Eventually(t, "the daemon to launch the architect of "+key+" again", func() bool {
		return r.launches(string(token)) > launched
	})
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	return r.heldStartTask(key), state
}

func (r *personHandoverRig) restsOn(ancestor, root string, standing phase.Phase) {
	t := r.t
	t.Helper()
	var resting []record.RestingRoot
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		resting, err = record.RestingRoots(ctx, tx, record.NewStore(), ancestor)
		return err
	}); err != nil {
		t.Fatalf("read the roots resting on %s: %v", ancestor, err)
	}
	if len(resting) != 1 || resting[0].Key != root || resting[0].Phase != standing || !slices.Equal(resting[0].Steps, []record.DesignStep{record.DesignStepSpec}) {
		t.Fatalf("the roots resting on the approval of %s = %+v, want %s alone, its spec step resting, in %s", ancestor, resting, root, standing)
	}
}

func (r *personHandoverRig) keepsNoApprovalFrom(key string, kept record.KeptDecisions, from int) {
	t := r.t
	t.Helper()
	if kept.Approved >= from {
		t.Fatalf("the start task of %s after its re-admission keeps the approval %+v, want no approval of its document at version %d or later", key, kept.KeptApproval, from)
	}
	for _, decision := range kept.Decisions {
		if decision.Ref == "dispatch://"+key+"/spec" && (decision.Decision == record.DecisionDesignApproved || decision.Decision == record.DecisionCarriedGateOpened) {
			t.Fatalf("the start task of %s after its re-admission keeps the decision %+v, want no approval of its own document kept", key, decision)
		}
	}
}

type stayingOptions struct {
	live, approvedV2, grandparent, holdSeed bool
}

type basisRun struct {
	root, parent, grand       scratchIssue
	grant, parentGrant        func() string
	rootVersion, basisVersion int
	ownApproval               *scratchReview
}

const basisReason = "The checks serve the ancestor's requirement; both fresh reviews passed."

func (r *personHandoverRig) ancestor(title string, fields map[string]any, ids ...string) (scratchIssue, int) {
	r.t.Helper()
	identity := asSession
	if _, under := fields["parent"]; under {
		identity = asPerson
	}
	issue := r.create(identity, title, fields)
	return issue, r.editDocument(issue.PrimaryArtifactID, insertAtEnd(requirementBlocks(ids...)))
}

func plainCall(grant string, root scratchIssue, version int) map[string]any {
	return map[string]any{"grantId": grant, "issue": root.Key, "artifactId": root.PrimaryArtifactID, "version": version, "step": string(record.DesignStepSpec)}
}

func (r *personHandoverRig) reopenedOnBasis(run basisRun) {
	t := r.t
	t.Helper()
	settled(t, r.d, "open the spec step of "+run.root.Key+" on the approval of "+run.parent.Key, func(s api.State) bool {
		step := stepOf(s, run.root.Key)
		return step.Status == api.GatedStepOpenOnBasis && step.ApprovedVersion != nil && *step.ApprovedVersion == run.rootVersion &&
			step.Basis != nil && step.Basis.Issue == run.parent.Key && step.Basis.Version == run.basisVersion
	})
	approved := r.notices(run.root.Key, "design-approved")
	if len(approved) == 0 {
		t.Fatalf("%s holds no design-approved notice of its opening on %s's approval", run.root.Key, run.parent.Key)
	}
	if newest := approved[len(approved)-1]; newest.Version != run.basisVersion || newest.Actor != "user:smoke" || newest.Ref != "dispatch://"+run.parent.Key+"/spec" {
		t.Fatalf("the newest design-approved notice of %s = %+v, want version %d of dispatch://%s/spec as its basis", run.root.Key, newest, run.basisVersion, run.parent.Key)
	}
	r.openOnBasisRow(run.root, run.parent, run.rootVersion, run.basisVersion)
	r.oneBasisMessage(run.root.Key)
}

func (r *personHandoverRig) hear(key string, version int) {
	t := r.t
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the architect of %s to hear the person's approval of version %d", key, version), func() bool {
		finished, err := r.pool.Exec(t.Context(), `delete from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'design-approved'
			and payload->>'ref' = $3 and (payload->>'version')::int = $4 and (lease_until is null or lease_until <= now())`,
			string(record.OutboxKindNotice), key, "dispatch://"+key+"/spec", version)
		if err != nil {
			t.Fatalf("finish the design-approved notice of version %d of %s: %v", version, key, err)
		}
		return finished.RowsAffected() == 1
	})
}

func (r *personHandoverRig) openRun(held *outboxHold, names []string, opt stayingOptions) basisRun {
	t := r.t
	t.Helper()
	labelled := map[string]any{"labels": []string{"legion"}}
	run := basisRun{root: r.create(asSession, names[0], labelled), rootVersion: 1}
	run.grant = r.admit(run.root.Key)
	if opt.approvedV2 {
		second := r.editDocument(run.root.PrimaryArtifactID, insertParagraph("The first revision names the inputs."))
		if status, refusal := r.gateCall(plainCall(run.grant(), run.root, second)); status != http.StatusOK {
			t.Fatalf("%s's registration of version %d with no basis = %d %+v, want 200", run.root.Key, second, status, refusal)
		}
		approved := r.approve(run.root.PrimaryArtifactID)
		if approved.Version != second {
			t.Fatalf("the person approved %s at version %d, want %d", run.root.Key, approved.Version, second)
		}
		settled(t, r.d, "open the spec step of "+run.root.Key+" on the person's approval of version "+fmt.Sprint(second), func(s api.State) bool {
			return stepOf(s, run.root.Key).Status == api.GatedStepApproved && s.Issues[run.root.Key].Phase == phase.Planning
		})
		r.hear(run.root.Key, second)
		run.ownApproval = &approved
		r.editDocument(run.root.PrimaryArtifactID, insertParagraph("The second revision names the outputs."))
		run.rootVersion = r.editDocument(run.root.PrimaryArtifactID, insertParagraph("The third revision names the limits."))
		r.quiet(run.root.Key)
	}
	fields := map[string]any{"labels": []string{"legion"}}
	if opt.grandparent {
		run.grand, _ = r.ancestor(names[2], map[string]any{"labels": []string{"legion"}}, "g1", "g2")
		fields["parent"] = run.grand.Key
	}
	run.parent, _ = r.ancestor(names[1], fields, "p1", "p2", "p3")
	approval := r.approve(run.parent.PrimaryArtifactID)
	run.basisVersion = approval.Version
	if opt.live {
		run.parentGrant = r.admit(run.parent.Key)
		r.registerApprovedGate(run.parent.Key, run.parent.PrimaryArtifactID, approval.Version, run.parentGrant)
	} else {
		r.setStatus(run.parent.Key, "in_progress")
	}
	r.linkUnder(run.root, run.parent, opt.live, approval.Version)
	r.writeDocument(run.root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(run.parent.Key, "p2")}}))
	if opt.holdSeed {
		held.hold(run.root.Key, record.OutboxKindGateSeed)
	}
	r.registerOn(run)
	if opt.approvedV2 {
		r.reopenedOnBasis(run)
	} else {
		r.openedOnBasis(run.root, run.parent, run.rootVersion, run.basisVersion)
	}
	if opt.holdSeed && r.outboxCount(run.root.Key, record.OutboxKindGateSeed) == 0 {
		t.Fatalf("no gate seed of %s is held in the outbox; the run reads the step while its seed is still due", run.root.Key)
	}
	if !opt.holdSeed {
		r.dispatchRowsDone(run.root.Key)
	}
	return run
}

// k3 (dispatch://INFRA-3320, R3 and R2). A step that rests on an ancestor's approval behaves as an
// approved step of the root's own document, and nothing done to the ancestor's document moves it.
// Each run opens R's step on P's approval as k1 does, reads R's step in the state and in the
// daemon's row, R's phase, R's whole catch-up, the catch-ups and the other notices queued for R's
// architect, and holds every read after each act to its first read (stays), which must find the
// step open on P's approval at the version registered (firstReads); the person then approves P
// again and the reads are held once more.
//
//  1. P is labelled and in progress, recorded by no tree. The registration's gate seed is held back
//     (outboxHold) while the person writes a new version of P's primary document and asks for
//     changes on it; the seed then runs, and the daemon restarts on the same store.
//  2. P holds an open approval request of a newer version when the daemon starts again.
//  3. P is itself a live Legion root whose own gate names P's document: a new version closes P's
//     own gate, the person's changes request on it reaches P's architect, and the approval opens
//     it again, while R's step stays.
//  4. R holds the person's approval of v2 of its own document when its step opens at v4 on the
//     basis, and that approval's event is delivered again: its fact applied again under an id of
//     its own (applyAsTheDaemon), since the consumer answers a redelivery under the event's own id
//     as a duplicate before any handler reads it.
//  5. R's architect writes a new version of R's Verification document that adds a check serving a
//     requirement of G, the issue above P.
//
// Then, in fresh runs from an open step: a new version of R's primary document closes it; the
// person's changes request on it closes it and reaches R's architect as design-changes-requested;
// the person's approval of it leaves it open on that approval with no basis; a registration of it
// with no basis leaves it closed until the person approves; and a new version of it followed by a
// re-admission leaves R with no gate and a start task, the new generation's own delivery
// (readmit), that keeps no approval of R's document at the version the basis opened or later,
// neither as a kept approval nor as a kept decision, once with no earlier approval of R and once
// from the fourth run's R, whose start task keeps the person's approval of v2 beside the latest
// version.
func TestBasisGateStaysOnTheRootDocument(t *testing.T) {
	t.Parallel()
	held := &outboxHold{}
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()

	one := r.openRun(held, []string{"Kestrel nest monitor", "Raptor habitat survey"}, stayingOptions{holdSeed: true})
	base := r.firstReads(one)
	newer := r.editAs(one.parent.PrimaryArtifactID, asPerson, insertParagraph("The survey adds the northern ridge."))
	r.quiet(one.parent.Key)
	r.stays(fmt.Sprintf("run 1, the person's version %d of P's primary document, the seed still due", newer), one.root.Key, base)
	r.requestChanges(one.parent.PrimaryArtifactID, "Name the ridge's access road.")
	r.quiet(one.parent.Key)
	r.stays(fmt.Sprintf("run 1, the person's changes request on version %d of P, the seed still due", newer), one.root.Key, base)
	if seeds := r.outboxCount(one.root.Key, record.OutboxKindGateSeed); seeds == 0 {
		t.Fatalf("the gate seed of %s ran before the proof released it", one.root.Key)
	}
	held.release(one.root.Key)
	testwait.Eventually(t, "the held gate seed of "+one.root.Key+" to run", func() bool {
		return r.outboxCount(one.root.Key, record.OutboxKindGateSeed) == 0
	})
	r.dispatchRowsDone(one.root.Key)
	r.stays("run 1, the gate seed run after both acts", one.root.Key, base)
	r.restart()
	r.dispatchRowsDone(one.root.Key)
	r.quiet(one.root.Key, one.parent.Key)
	r.stays("run 1, the daemon started again on the same store", one.root.Key, base)
	r.approve(one.parent.PrimaryArtifactID)
	r.quiet(one.parent.Key)
	r.stays("run 1, the person's approval of P again", one.root.Key, base)

	two := r.openRun(held, []string{"Lantern festival lighting", "Riverside carnival logistics"}, stayingOptions{})
	base = r.firstReads(two)
	requested := r.editDocument(two.parent.PrimaryArtifactID, insertParagraph("The carnival moves upstream."))
	ask := r.requestApproval(two.parent.PrimaryArtifactID, "The carnival moves upstream.")
	r.quiet(two.parent.Key)
	r.stays(fmt.Sprintf("run 2, P's version %d and its approval request %s", requested, ask), two.root.Key, base)
	r.restart()
	r.dispatchRowsDone(two.root.Key)
	r.quiet(two.root.Key, two.parent.Key)
	if open := slices.ContainsFunc(r.asks(two.parent.Key), func(a scratchAsk) bool { return a.ID == ask && a.State == "open" }); !open {
		t.Fatalf("the approval request %s of %s is not open when the daemon starts again: %+v", ask, two.parent.Key, r.asks(two.parent.Key))
	}
	r.stays("run 2, the daemon started again while P's approval request is open", two.root.Key, base)
	r.approve(two.parent.PrimaryArtifactID)
	r.quiet(two.parent.Key)
	r.stays("run 2, the person's approval of P's newer version", two.root.Key, base)

	three := r.openRun(held, []string{"Orchard irrigation timer", "Valley water allocation"}, stayingOptions{live: true})
	base = r.firstReads(three)
	closed := r.editDocument(three.parent.PrimaryArtifactID, insertParagraph("The allocation counts the wells."))
	r.quiet(three.parent.Key)
	settled(t, r.d, "close the gate of "+three.parent.Key+" at its version "+fmt.Sprint(closed), func(s api.State) bool {
		step := stepOf(s, three.parent.Key)
		return step.Status == api.GatedStepWaiting && step.CurrentVersion == closed
	})
	r.stays(fmt.Sprintf("run 3, version %d of P, which closes P's own gate", closed), three.root.Key, base)
	r.requestChanges(three.parent.PrimaryArtifactID, "Count the springs too.")
	r.quiet(three.parent.Key)
	testwait.Eventually(t, "the architect of "+three.parent.Key+" to be told the changes request on its own document", func() bool {
		return len(r.notices(three.parent.Key, "design-changes-requested")) == 1
	})
	r.stays(fmt.Sprintf("run 3, the person's changes request on version %d of P, told to P's architect", closed), three.root.Key, base)
	r.approve(three.parent.PrimaryArtifactID)
	r.quiet(three.parent.Key)
	settled(t, r.d, "open the gate of "+three.parent.Key+" on the person's approval", func(s api.State) bool {
		return stepOf(s, three.parent.Key).Status == api.GatedStepApproved
	})
	r.stays("run 3, the person's approval of P again, which opens P's own gate", three.root.Key, base)

	four := r.openRun(held, []string{"Telescope mirror polisher", "Observatory dome renovation"}, stayingOptions{approvedV2: true})
	if kept := r.gates(four.root.Key)[record.DesignStepSpec].ApprovedByPerson(); kept == nil || kept.Version != four.ownApproval.Version {
		t.Fatalf("the spec row of %s keeps the person's approval %+v, want version %d held apart", four.root.Key, kept, four.ownApproval.Version)
	}
	base = r.firstReads(four)
	event := r.newestEvent(four.root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == four.ownApproval.Version })
	r.applyAsTheDaemon("dispatch", "late-"+event.factID(), intake.DispatchArtifact{Key: four.root.Key, ArtifactID: four.root.PrimaryArtifactID,
		Kind: intake.DispatchArtifactApproved, Version: four.ownApproval.Version, Mark: record.EventMark{Seq: event.Seq, At: four.ownApproval.CreatedAt}, Actor: smoke})
	r.stays(fmt.Sprintf("run 4, the person's approval of version %d delivered again", four.ownApproval.Version), four.root.Key, base)
	r.approve(four.parent.PrimaryArtifactID)
	r.quiet(four.parent.Key)
	r.stays("run 4, the person's approval of P again", four.root.Key, base)

	five := r.openRun(held, []string{"Glacier melt sensor", "Alpine hydrology study", "Mountain climate programme"}, stayingOptions{grandparent: true})
	base = r.firstReads(five)
	r.writeDocument(five.root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(five.parent.Key, "p2")}},
		verificationCheck{id: "k2", serves: []string{specBlock(five.grand.Key, "g1")}}))
	r.quiet(five.root.Key)
	r.stays("run 5, R's Verification document adding a check of G's g1", five.root.Key, base)
	r.approve(five.parent.PrimaryArtifactID)
	r.quiet(five.parent.Key)
	r.stays("run 5, the person's approval of P again", five.root.Key, base)

	fresh := r.openRun(held, []string{"Harpsichord string gauge", "Baroque instrument workshop"}, stayingOptions{})
	version := r.editDocument(fresh.root.PrimaryArtifactID, insertParagraph("The gauge reads brass strings too."))
	r.quiet(fresh.root.Key)
	state, body := settled(t, r.d, "close the spec step of "+fresh.root.Key+" at its version "+fmt.Sprint(version), func(s api.State) bool {
		step := stepOf(s, fresh.root.Key)
		return step.Status == api.GatedStepWaiting && step.CurrentVersion == version
	})
	if step := stepOf(state, fresh.root.Key); step.Basis != nil || step.ApprovedVersion != nil {
		t.Fatalf("after a new version the spec step of %s = %+v (basis %+v), want it closed with no basis and no approval\nstate %s", fresh.root.Key, step, step.Basis, body)
	}
	if gate := r.gates(fresh.root.Key)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil || !slices.Equal(gate.RestsOn, []string{fresh.parent.Key}) {
		t.Fatalf("after a new version the spec row of %s = %+v, want it closed with no basis, still resting on %s", fresh.root.Key, gate, fresh.parent.Key)
	}
	if standing := state.Issues[fresh.root.Key].Phase; standing != phase.Planning {
		t.Fatalf("%s stands at %s after the new version, want planning: a closed step moves no phase back", fresh.root.Key, standing)
	}
	for _, kind := range []string{"design-changes-requested", "basis-ended"} {
		if told := r.notices(fresh.root.Key, kind); len(told) != 0 {
			t.Fatalf("a new version of %s's document queued %s notices %+v, want none", fresh.root.Key, kind, told)
		}
	}
	t.Logf("version %d of %s's primary document closed the step a basis opened", version, fresh.root.Key)

	changes := r.openRun(held, []string{"Clocktower chime scheduler", "Municipal heritage restoration"}, stayingOptions{})
	r.requestChanges(changes.root.PrimaryArtifactID, "Name the quiet hours.")
	r.quiet(changes.root.Key)
	settled(t, r.d, "close the spec step of "+changes.root.Key+" on the person's changes request", func(s api.State) bool {
		step := stepOf(s, changes.root.Key)
		return step.Status == api.GatedStepChangesRequested && step.ChangesReason == "Name the quiet hours." && step.Basis == nil
	})
	testwait.Eventually(t, "the daemon to tell the architect of "+changes.root.Key+" the changes request", func() bool {
		return len(r.notices(changes.root.Key, "design-changes-requested")) == 1
	})
	if told := r.notices(changes.root.Key, "design-changes-requested")[0]; told.Reason != "Name the quiet hours." || told.Version != changes.rootVersion ||
		told.Ref != "dispatch://"+changes.root.Key+"/spec" {
		t.Fatalf("the design-changes-requested notice of %s = %+v, want the person's reason on version %d of its own document", changes.root.Key, told, changes.rootVersion)
	}
	t.Logf("the person's changes request on %s's own document closed the step and reached its architect", changes.root.Key)

	own := r.openRun(held, []string{"Beehive humidity logger", "Apiary pollination network"}, stayingOptions{})
	ownReview := r.approve(own.root.PrimaryArtifactID)
	r.quiet(own.root.Key)
	state, body = settled(t, r.d, "leave the spec step of "+own.root.Key+" open on the person's approval", func(s api.State) bool {
		return stepOf(s, own.root.Key).Status == api.GatedStepApproved
	})
	if step := stepOf(state, own.root.Key); step.Basis != nil || step.ApprovedVersion == nil || *step.ApprovedVersion != own.rootVersion {
		t.Fatalf("after the person's approval the spec step of %s = %+v (basis %+v), want it approved at version %d with no basis\nstate %s",
			own.root.Key, step, step.Basis, own.rootVersion, body)
	}
	if gate := r.gates(own.root.Key)[record.DesignStepSpec]; !record.GateOpen(gate) || gate.Basis != nil ||
		gate.ApprovedByPerson() == nil || gate.ApprovedByPerson().Version != ownReview.Version || gate.ApprovedMark.At.IsZero() {
		t.Fatalf("after the person's approval the spec row of %s = %+v, want it open on the person's approval of version %d", own.root.Key, gate, ownReview.Version)
	}
	if approved := r.notices(own.root.Key, "design-approved"); len(approved) != 1 {
		t.Fatalf("the design-approved notices of %s = %+v, want the opening's alone: the step was already open", own.root.Key, approved)
	}
	t.Logf("the person's approval of %s's own document left its step open, now on that approval", own.root.Key)

	plain := r.openRun(held, []string{"Lighthouse lens cleaner", "Harbour safety upgrade"}, stayingOptions{})
	if status, refusal := r.gateCall(plainCall(plain.grant(), plain.root, plain.rootVersion)); status != http.StatusOK {
		t.Fatalf("%s's registration with no basis = %d %+v, want 200", plain.root.Key, status, refusal)
	}
	settled(t, r.d, "close the spec step of "+plain.root.Key+" on its registration with no basis", func(s api.State) bool {
		step := stepOf(s, plain.root.Key)
		return step.Status == api.GatedStepWaiting && step.Basis == nil
	})
	if gate := r.gates(plain.root.Key)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil {
		t.Fatalf("after the registration with no basis the spec row of %s = %+v, want it closed with no basis", plain.root.Key, gate)
	}
	r.approve(plain.root.PrimaryArtifactID)
	r.quiet(plain.root.Key)
	settled(t, r.d, "open the spec step of "+plain.root.Key+" on the person's approval", func(s api.State) bool {
		return stepOf(s, plain.root.Key).Status == api.GatedStepApproved
	})
	testwait.Eventually(t, "the daemon to tell the architect of "+plain.root.Key+" the person's approval", func() bool {
		return len(r.notices(plain.root.Key, "design-approved")) == 2
	})
	if approved := r.notices(plain.root.Key, "design-approved")[1]; approved.Ref != "dispatch://"+plain.root.Key+"/spec" || approved.Actor != "user:smoke" {
		t.Fatalf("the second design-approved notice of %s = %+v, want the person's approval of its own document", plain.root.Key, approved)
	}
	t.Logf("%s registered with no basis stayed closed until the person approved its own document", plain.root.Key)

	readmitted := r.openRun(held, []string{"Windmill blade inspector", "Coastal energy cooperative"}, stayingOptions{})
	r.editDocument(readmitted.root.PrimaryArtifactID, insertParagraph("The inspector climbs at low wind."))
	r.quiet(readmitted.root.Key)
	started, state := r.readmit(readmitted.root.Key)
	if gates := r.gates(readmitted.root.Key); len(gates) != 0 || stepOf(state, readmitted.root.Key).Status != api.GatedStepUnregistered {
		t.Fatalf("after the re-admission %s holds the gates %+v and the state serves %+v, want none: a new generation keeps no gate", readmitted.root.Key, gates,
			stepOf(state, readmitted.root.Key))
	}
	if started.Kept.KeptApproval != (record.KeptApproval{}) {
		t.Fatalf("the start task of %s after its re-admission keeps the approval %+v, want none: no person approved its document", readmitted.root.Key, started.Kept.KeptApproval)
	}
	r.keepsNoApprovalFrom(readmitted.root.Key, started.Kept, readmitted.rootVersion)
	t.Logf("%s re-admitted with no gate; its start task %s of generation %d keeps no approval, and no decision of its own document",
		readmitted.root.Key, started.ID, started.Generation)

	latest := r.editDocument(four.root.PrimaryArtifactID, insertParagraph("The polisher stops at the rim."))
	r.quiet(four.root.Key)
	started, state = r.readmit(four.root.Key)
	if gates := r.gates(four.root.Key); len(gates) != 0 || stepOf(state, four.root.Key).Status != api.GatedStepUnregistered {
		t.Fatalf("after the re-admission %s holds the gates %+v, want none", four.root.Key, gates)
	}
	want := record.KeptApproval{Step: record.DesignStepSpec, Artifact: four.root.PrimaryArtifactID, Approved: four.ownApproval.Version, Latest: latest}
	if got := started.Kept.KeptApproval; got.Step.OrSpec() != want.Step || got.Artifact != want.Artifact || got.Approved != want.Approved || got.Latest != want.Latest {
		t.Fatalf("the start task of %s after its re-admission keeps the approval %+v, want %+v", four.root.Key, got, want)
	}
	r.keepsNoApprovalFrom(four.root.Key, started.Kept, four.rootVersion)
	t.Logf("%s re-admitted with no gate; its start task %s of generation %d keeps the person's approval %+v, below its version %d registered on the basis, and no decision of its own document",
		four.root.Key, started.ID, started.Generation, started.Kept.KeptApproval, four.rootVersion)
}

func (r *personHandoverRig) applyAsTheDaemon(source, id string, fact intake.Fact) intake.Result {
	r.t.Helper()
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	var result intake.Result
	var err error
	if completion, ok := fact.(intake.HandoffComplete); ok {
		result, err = complete(r.t, r.t.Context(), r.pool, id, completion, engine)
	} else {
		result, err = intake.ApplyFact(r.t.Context(), r.pool, source, id, fact, engine)
	}
	if err != nil {
		r.t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func (r *personHandoverRig) moveRecord(key string, to phase.Phase) {
	t := r.t
	t.Helper()
	r.dispatchRowsDone(key)
	r.quiet(key)
	passes := r.owedPasses
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		passes.mu.Lock()
		defer passes.mu.Unlock()
		return passes.owed <= passes.paid
	}) {
		t.Fatalf("the daemon still owes an admission pass before moving %s to %s", key, to)
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the record of %s: %v", key, err)
		}
		_, err = seedIssueAt(ctx, tx, records, *issue, to)
		return err
	}); err != nil {
		t.Fatalf("record %s in %s: %v", key, to, err)
	}
}

func recordTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	merging, _ := stored.MergingTask()
	task, ok := stored.TaskOf(merging)
	if !ok {
		return fmt.Errorf("the plan of %s at generation %d holds no one task that merges", issue.Key, issue.Generation)
	}
	place, state := record.TaskPlace{}, record.TaskRunning
	switch issue.Phase {
	case phase.Admitted:
		state = record.TaskWaiting
	case phase.Retro:
		place.Kind = record.PlaceRetro
	case phase.Merging:
		place.Kind = record.PlaceMerge
	default:
		steps := stored.Steps[task.Task]
		at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return planwords.RunsAs(step.Role) == issue.Phase })
		if at < 0 {
			return fmt.Errorf("the task %s of %s runs no step as %s", task.Task, issue.Key, issue.Phase)
		}
		place = record.TaskPlace{Kind: record.PlaceStep, Position: steps[at].Position}
	}
	return records.MoveTask(ctx, tx, task.ID, place, state)
}

func seedTransact(ctx context.Context, pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.TransactScoped(ctx, pool, "a test's seed", treelock.Exclusive(), write)
}

func versionNewsPluginContract() int { return api.DaemonAPIVersion() }

func seedLineRole(p phase.Phase) claim.Role { return recordtest.LineRole(p) }

func (r *personHandoverRig) requestApprovalWithVerification(artifactID, summary string) string {
	r.t.Helper()
	return r.approvalRequest(artifactID, map[string]any{"summary": summary, "include_verification": true})
}

func (r *personHandoverRig) resolveAsk(ask string, identity scratchIdentity) {
	r.t.Helper()
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "The request is withdrawn."}, nil, identity)
}

func (r *personHandoverRig) launchedArchitect(key string) storedTask {
	t := r.t
	t.Helper()
	settled(t, r.d, "admit "+key+" into a slot", func(s api.State) bool { return slices.Contains(s.Admission.Active, key) })
	token := r.architectToken(key)
	testwait.Eventually(t, "the daemon to launch the architect of "+key, func() bool { return r.launches(string(token)) > 0 })
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	return r.heldStartTask(key)
}

type pendingPlace int

const (
	ancestorLive pendingPlace = iota
	ancestorMember
	ancestorUnrecorded
	ancestorOnBacklog
)

func (p pendingPlace) recorded() bool { return p == ancestorLive || p == ancestorMember }

type pendingOptions struct {
	place           pendingPlace
	noV4, noRequest bool
	openedBefore    bool
	member, sibling string
}

type pendingRun struct {
	basisRun
	ask     string
	place   pendingPlace
	owner   scratchIssue
	member  scratchIssue
	sibling *basisRun
}

func (r *personHandoverRig) pendingWorld(names []string, opt pendingOptions) pendingRun {
	t := r.t
	t.Helper()
	labelled := map[string]any{"labels": []string{"legion"}}
	run := pendingRun{place: opt.place}
	run.root, run.rootVersion = r.create(asSession, names[0], labelled), 1
	run.grant = r.admit(run.root.Key)
	fields := map[string]any{"labels": []string{"legion"}}
	if opt.place == ancestorMember {
		run.owner = r.create(asSession, names[2], labelled)
		r.admit(run.owner.Key)
		fields["parent"] = run.owner.Key
	}
	run.parent, _ = r.ancestor(names[1], fields, "p1", "p2", "p3")
	r.editDocument(run.parent.PrimaryArtifactID, insertParagraph("The third version names the dates."))
	approved := r.approve(run.parent.PrimaryArtifactID)
	if approved.Version != 3 {
		t.Fatalf("the person approved %s at version %d, want 3", run.parent.Key, approved.Version)
	}
	run.basisVersion = approved.Version
	switch opt.place {
	case ancestorLive:
		run.parentGrant = r.admit(run.parent.Key)
	case ancestorMember:
		r.setStatus(run.parent.Key, "todo")
		testwait.Eventually(t, "the daemon to record "+run.parent.Key+" as a member of "+run.owner.Key+"'s tree", func() bool {
			recorded := readIssue(t, r.pool, run.parent.Key)
			return recorded != nil && recorded.Tree == run.owner.Key
		})
	case ancestorUnrecorded:
		r.setStatus(run.parent.Key, "in_progress")
	case ancestorOnBacklog:
		r.applied(r.newestEvent(run.parent.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == approved.Version }))
		r.setStatus(run.parent.Key, "backlog")
		r.quiet(run.parent.Key)
	}
	r.linkUnder(run.root, run.parent, opt.place == ancestorLive, approved.Version)
	if opt.sibling != "" {
		sibling := basisRun{root: r.create(asSession, opt.sibling, labelled), parent: run.parent, rootVersion: 1}
		sibling.grant = r.admit(sibling.root.Key)
		r.linkUnder(sibling.root, run.parent, opt.place == ancestorLive, approved.Version)
		run.sibling = &sibling
	}
	if opt.openedBefore || opt.member != "" {
		r.writeDocument(run.root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(run.parent.Key, "p2")}}))
		r.registerBasis(run.grant(), run.root, 1, run.parent, run.basisVersion, basisReason)
		r.openedOnBasis(run.root, run.parent, 1, run.basisVersion)
		r.dispatchRowsDone(run.root.Key)
		if opt.member != "" {
			run.member = r.create(asPerson, opt.member, map[string]any{"labels": []string{"legion"}, "parent": run.root.Key})
			r.setStatus(run.member.Key, "todo")
			settled(t, r.d, "start the first phase of "+run.member.Key+", a member of "+run.root.Key+"'s tree, and move "+run.root.Key+" to awaiting_children", func(s api.State) bool {
				return s.Issues[run.member.Key].Phase == phase.Planning && s.Issues[run.member.Key].Tree == run.root.Key &&
					s.Issues[run.root.Key].Phase == phase.AwaitingChildren
			})
		}
		if opt.openedBefore {
			r.moveRecord(run.root.Key, phase.Implementing)
		}
		run.rootVersion = r.editDocument(run.root.PrimaryArtifactID, insertParagraph("The second version narrows the work."))
		r.quiet(run.root.Key)
		settled(t, r.d, "close the spec step of "+run.root.Key+" at its version "+fmt.Sprint(run.rootVersion), func(s api.State) bool {
			step := stepOf(s, run.root.Key)
			return step.Status == api.GatedStepWaiting && step.CurrentVersion == run.rootVersion
		})
	}
	served := "p2"
	if !opt.noV4 {
		run.basisVersion = r.editDocument(run.parent.PrimaryArtifactID, insertAtEnd(requirementBlock("p4")))
		if !opt.noRequest {
			run.ask = r.requestApproval(run.parent.PrimaryArtifactID, fmt.Sprintf("Version %d adds p4, which %s delivers.", run.basisVersion, run.root.Key))
		}
		r.quiet(run.parent.Key)
		served = "p4"
	}
	r.writeDocument(run.root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(run.parent.Key, served)}}))
	if run.sibling != nil {
		run.sibling.basisVersion = run.basisVersion
		r.writeDocument(run.sibling.root.Key, "verification.md", checksMarkdown(verificationCheck{id: "k1", serves: []string{specBlock(run.parent.Key, served)}}))
	}
	return run
}

func (r *personHandoverRig) registerOn(run basisRun) {
	r.t.Helper()
	r.registerBasis(run.grant(), run.root, run.rootVersion, run.parent, run.basisVersion, basisReason)
}

func (r *personHandoverRig) pendingRegistered(run basisRun, ask string, told bool, standing phase.Phase) {
	t := r.t
	t.Helper()
	state, body := settled(t, r.d, run.root.Key+" to wait on "+ask, func(s api.State) bool {
		return stepOf(s, run.root.Key).Status == api.GatedStepPendingOnBasis
	})
	step := stepOf(state, run.root.Key)
	if step.ArtifactID != run.root.PrimaryArtifactID || step.CurrentVersion != run.rootVersion || step.Basis == nil || step.Basis.Issue != run.parent.Key ||
		step.Basis.ArtifactID != run.parent.PrimaryArtifactID || step.Basis.Version != run.basisVersion || step.Basis.AskID != ask || step.Basis.Approver != "" {
		t.Fatalf("the spec step of %s = %+v (basis %+v), want it pending at its version %d on version %d of %s's document and request %s\nstate %s",
			run.root.Key, step, step.Basis, run.rootVersion, run.basisVersion, run.parent.Key, ask, body)
	}
	if gate := r.gates(run.root.Key)[record.DesignStepSpec]; !gate.PendingOnBasis() || record.GateOpen(gate) || gate.Basis.Pending.Ask != ask ||
		gate.Basis.Version != run.basisVersion {
		t.Fatalf("the spec row of %s = %+v, want it closed, pending on %s", run.root.Key, gate, ask)
	}
	issue := state.Issues[run.root.Key]
	slotted := issue.Slot != nil && slices.Contains(state.Admission.Active, run.root.Key)
	if issue.Phase != standing || slotted != (standing != phase.AwaitingChildren) {
		t.Fatalf("%s stands at %s with slot %+v after the pending registration, want it at %s, in its slot unless it waits on its children\nstate %s",
			run.root.Key, issue.Phase, issue.Slot, standing, body)
	}
	if ended := writtenNotices(t, r.pool, run.root.Key, "basis-ended"); len(ended) != 0 {
		t.Fatalf("the pending registration of %s wrote basis-ended notices %+v, want none", run.root.Key, ended)
	}
	if caught := r.catchUpNow(run.root.Key); !caught.Pending || caught.Open || caught.Basis == nil || caught.Basis.Ask != ask || caught.Basis.Version != run.basisVersion {
		t.Fatalf("the catch-up of %s's architect states its spec step %+v (basis %+v), want it pending on %s", run.root.Key, caught, caught.Basis, ask)
	}
	resting := writtenNotices(t, r.pool, run.parent.Key, "resting-root")
	onVersion := slices.ContainsFunc(resting, restingOn(run))
	if marked := r.restingTold(run.root.Key, run.parent.Key, "pending:"+ask); marked != told || told && !onVersion || !told && len(resting) != 0 {
		t.Fatalf("the resting-root notices written for %s = %+v, one on version %d = %t, the pending registration of %s on %s told = %t; want told = %t, and no notice at all where the daemon records %s in no live tree",
			run.parent.Key, resting, run.basisVersion, onVersion, run.root.Key, ask, marked, told, run.parent.Key)
	}
	t.Logf("%s waits on %s's request %s at version %d, at %s in its slot; resting-root written for %s: %t", run.root.Key, run.parent.Key, ask,
		run.basisVersion, standing, run.parent.Key, told)
}

func restingOn(run basisRun) func(record.Notice) bool {
	return func(n record.Notice) bool {
		return n.Ref == "dispatch://"+run.parent.Key+"/spec" && n.Version == run.basisVersion
	}
}

func (r *personHandoverRig) pendingEnded(run basisRun, ask, actor string, told bool, standing phase.Phase) {
	t := r.t
	t.Helper()
	state, body := settled(t, r.d, "end the wait of "+run.root.Key+" on "+ask, func(s api.State) bool {
		step := stepOf(s, run.root.Key)
		return step.Status != api.GatedStepPendingOnBasis && step.Status != api.GatedStepUnregistered
	})
	step := stepOf(state, run.root.Key)
	if step.Basis != nil || step.ArtifactID != run.root.PrimaryArtifactID || step.Status == api.GatedStepApproved || step.Status == api.GatedStepOpenOnBasis {
		t.Fatalf("the spec step of %s = %+v (basis %+v), want it closed and registered on its own document with no basis\nstate %s", run.root.Key, step, step.Basis, body)
	}
	if gate := r.gates(run.root.Key)[record.DesignStepSpec]; gate.Basis != nil || record.GateOpen(gate) || gate.ArtifactID != run.root.PrimaryArtifactID {
		t.Fatalf("the spec row of %s = %+v, want it closed on its own document with no basis", run.root.Key, gate)
	}
	if issue := state.Issues[run.root.Key]; issue.Phase != standing || issue.Slot == nil {
		t.Fatalf("%s stands at %s with slot %+v after its wait ended, want it at %s in its slot", run.root.Key, issue.Phase, issue.Slot, standing)
	}
	if opened := writtenNotices(t, r.pool, run.root.Key, "design-approved"); len(opened) != 0 {
		t.Fatalf("%s was written design-approved notices %+v, want none: nothing opened its step", run.root.Key, opened)
	}
	r.basisEndedTold(run, ask, actor, told)
	if caught := r.catchUpNow(run.root.Key); caught.Pending || caught.Open || caught.Basis != nil || caught.Artifact != run.root.PrimaryArtifactID {
		t.Fatalf("the catch-up of %s's architect states its spec step %+v (basis %+v), want it closed on its own document with no basis", run.root.Key, caught, caught.Basis)
	}
	t.Logf("the wait of %s ended, its step %s; the end was told with actor %q", run.root.Key, step.Status, actor)
}

func (r *personHandoverRig) basisEndedTold(run basisRun, ask, actor string, told bool) {
	t := r.t
	t.Helper()
	ended := writtenNotices(t, r.pool, run.root.Key, "basis-ended")
	if len(ended) != 1 || ended[0].Ref != "dispatch://"+run.parent.Key+"/spec" || ended[0].Version != run.basisVersion || ended[0].Actor != actor {
		t.Fatalf("the basis-ended notices of %s = %+v, want one on version %d of dispatch://%s/spec naming %q", run.root.Key, ended, run.basisVersion, run.parent.Key, actor)
	}
	registered, end := r.restingTold(run.root.Key, run.parent.Key, "pending:"+ask), r.restingTold(run.root.Key, run.parent.Key, "ended:"+ask)
	resting := writtenNotices(t, r.pool, run.parent.Key, "resting-root")
	if told && (!registered || !end) || !told && len(resting) != 0 {
		t.Fatalf("the daemon told the architect of %s the pending registration of %s = %t and its end = %t, resting-root notices %+v; want both where it records %s in a live tree (told = %t), and no notice at all elsewhere",
			run.parent.Key, run.root.Key, registered, end, resting, run.parent.Key, told)
	}
}

func (r *personHandoverRig) reopenedOnPending(run basisRun, standing phase.Phase) {
	t := r.t
	t.Helper()
	state, body := settled(t, r.d, "open the spec step of "+run.root.Key+" again on "+run.parent.Key+"'s version "+fmt.Sprint(run.basisVersion), func(s api.State) bool {
		step := stepOf(s, run.root.Key)
		return step.Status == api.GatedStepOpenOnBasis && step.Basis != nil && step.Basis.Version == run.basisVersion
	})
	if step := stepOf(state, run.root.Key); step.ApprovedVersion == nil || *step.ApprovedVersion != run.rootVersion || step.Basis.Approver != "user:smoke" {
		t.Fatalf("the spec step of %s = %+v (basis %+v), want it open at its version %d on the person's approval\nstate %s", run.root.Key, step, step.Basis, run.rootVersion, body)
	}
	if issue := state.Issues[run.root.Key]; issue.Phase != standing {
		t.Fatalf("%s stands at %s after the opening, want %s", run.root.Key, issue.Phase, standing)
	}
	approved := r.notices(run.root.Key, "design-approved")
	if newest := approved[len(approved)-1]; len(approved) != 2 || newest.Version != run.basisVersion || newest.Ref != "dispatch://"+run.parent.Key+"/spec" {
		t.Fatalf("the design-approved notices of %s = %+v, want a second naming version %d of %s's document as the basis", run.root.Key, approved, run.basisVersion, run.parent.Key)
	}
	r.openOnBasisRow(run.root, run.parent, run.rootVersion, run.basisVersion)
	testwait.Eventually(t, "the daemon to post on "+run.root.Key+" the second basis opening", func() bool { return len(r.basisMessages(run.root.Key)) == 2 })
}

func (r *personHandoverRig) basisChangesTold(run basisRun, asked scratchReview, told bool) {
	t := r.t
	t.Helper()
	if asked.State != "changes_requested" || asked.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || asked.Version != run.basisVersion || asked.CreatedAt.IsZero() {
		t.Fatalf("the review %+v is no changes request by user:smoke on version %d of %s's primary document with Dispatch's time of it", asked, run.basisVersion, run.parent.Key)
	}
	testwait.Eventually(t, "the daemon to tell the architect of "+run.root.Key+" the changes request on its basis", func() bool {
		return len(r.notices(run.root.Key, "basis-changes-requested")) > 0
	})
	notices := r.notices(run.root.Key, "basis-changes-requested")
	if len(notices) != 1 || notices[0].Ref != "dispatch://"+run.parent.Key+"/spec" || notices[0].Version != run.basisVersion || notices[0].Actor != "user:smoke" ||
		notices[0].Artifact != run.parent.PrimaryArtifactID || !notices[0].Review.At.Equal(asked.CreatedAt) {
		t.Fatalf("the basis-changes-requested notices of %s = %+v, want one on version %d of dispatch://%s/spec by user:smoke, naming the review Dispatch recorded at %s",
			run.root.Key, notices, run.basisVersion, run.parent.Key, asked.CreatedAt.Format(time.RFC3339Nano))
	}
	mark := fmt.Sprintf("%s:%d:%s:%s:%d:%d", run.root.Key, r.record(run.root.Key).Generation, record.DesignStepSpec, run.parent.PrimaryArtifactID, run.basisVersion,
		asked.CreatedAt.UnixNano())
	if !r.processed("basis-changes-told", mark) {
		t.Fatalf("the daemon recorded no telling %s of the changes request on version %d of %s to %s", mark, run.basisVersion, run.parent.Key, run.root.Key)
	}
	review := notices[0].Review
	owner := writtenNotices(t, r.pool, run.parent.Key, "basis-changes-requested")
	if got := slices.ContainsFunc(owner, func(n record.Notice) bool {
		return n.Review.Seq == review.Seq && n.Review.At.Equal(review.At) && n.Artifact == run.parent.PrimaryArtifactID && n.Version == run.basisVersion && n.Actor == "user:smoke"
	}); got != told {
		t.Fatalf("the basis-changes-requested notices written for %s = %+v; one of the review %+v was written = %t, want %t", run.parent.Key, owner, review, got, told)
	}
	settled(t, r.d, "keep the spec step of "+run.root.Key+" open on its basis", func(s api.State) bool {
		step := stepOf(s, run.root.Key)
		return step.Status == api.GatedStepOpenOnBasis && step.Basis != nil && step.Basis.Version == run.basisVersion
	})
	t.Logf("the changes request Dispatch recorded at %s on version %d of %s was passed on to %s's architect and, told to its owner: %t; the step stays open",
		asked.CreatedAt.Format(time.RFC3339Nano), run.basisVersion, run.parent.Key, run.root.Key, told)
}

// k11 (dispatch://INFRA-3320, R1, R2, R3 and R4). A root can wait on its ancestor's new version as
// the daemon's own state, and the person's approval of that version alone opens its step. Each run
// starts from P approved at v3, v4 of P's primary document adding the requirement block p4, the
// person's approval request of v4 open, and R, a root that ran, under P with its one check serving
// p4 (pendingWorld); R registers with P's v4 as a pending basis, and the proof reads R's record,
// the state, R's phase and slot, R's catch-up and the notices for R's and P's architects
// (pendingRegistered). The cap is 80, so that every run's roots hold slots of their own.
//
//   - The person approves v4: R's step opens as a registration on that approval would, with the
//     design-approved notice naming P's v4, and so does the step of S, a sibling root registered
//     on the same request; P's record reads treeRuns true.
//   - Each other act ends R's wait (pendingEnded): the person's changes request on v4; v5; a
//     session's close of the request; the person's close of it with no review; P set done; a new
//     version of R's own document; P losing legion; P in Dispatch's retro, after the daemon refused
//     P's sign-off, which the pending row holds (so the daemon never records P in retro while R
//     waits on it); the daemon's move of P into merging; and a person's changes request on R's own
//     document, told as design-changes-requested beside basis-ended.
//   - The person's approval of R's own document opens the step on that approval with no basis,
//     and sends both design-approved and basis-ended.
//   - The pending registration and the approval again with R's step opened before on P's v3 and
//     R implementing; with a member of R's tree in its planning; with P a member issue of another
//     live tree; and with P a Legion root on the backlog the daemon has not recorded, whose
//     admission by that approval hands its architect the start task of its first generation while
//     the record names R as resting on P.
//   - The daemon stopped after the pending registration and its seed, the person's approval of v4
//     given while it is down and dropped from its consumer when it starts again: the boot's
//     pending-basis read alone opens the step.
//   - The approval inside the registration's window, the call held after its Dispatch reads until
//     the daemon has applied the approval's event: the step registers pending, and the pending seed
//     alone opens it.
//   - With P a member issue of another live tree, and with P unrecorded: the approval, then the
//     person's changes request on v4 from the document header; the step stays open, and R's
//     architect and P's owning architect, where one runs, are told.
//   - From P approved at v3 with no v4: R's registration on v3 held after its Dispatch read while
//     the person asks for changes on v3 from the header and the daemon applies it; released, the
//     step opens on v3 and stays open, and the gate seed tells both architects.
//   - From P approved at v3 and R's step open on v3: P's architect changes only P's Verification
//     document and requests approval with --include-verification, and the person answers Request
//     changes; the step stays open, and both architects are told.
//   - register_gate on P's v4 as a pending basis while v4 holds a changes request, and while no
//     request is open: refused by name, recording nothing.
//
// What the rig does not build runs where it can: treeRuns of a lingering root, of one re-admitted
// and waiting in the line, and of an answered root in the line, in
// TestTreeRunsIsServedForEveryRootState (internal/api); R waiting on a person, in
// TestAPendingBasisMeetsARootWaitingOnAPerson (internal/admit).
func TestPendingBasisWaitsOnTheAncestorRequest(t *testing.T) {
	t.Parallel()
	run, wait := subtestsAtOnce(t)
	run("wait_resolution", testPendingBasisWaitResolution)
	run("request_actions", func(t *testing.T) { testPendingBasisWaitEndings(t, true) })
	run("issue_actions", func(t *testing.T) { testPendingBasisWaitEndings(t, false) })
	run("existing_trees", testPendingBasisExistingTrees)
	run("recovery_and_registration", testPendingBasisRecoveryAndRegistration)
	run("invalid_requests", testPendingBasisInvalidRequests)
	wait()
}

func newPendingBasisRig(t *testing.T, tune func(*overrides)) *personHandoverRig {
	t.Helper()
	r := newPersonHandoverRig(t, 80)
	r.tune = tune
	r.boot()
	recordOutboxWrites(t, r.pool)
	return r
}

func testPendingBasisWaitResolution(t *testing.T) {
	r := newPendingBasisRig(t, nil)

	approved := r.pendingWorld([]string{"Canal lock sequencer", "Inland waterway modernisation"},
		pendingOptions{place: ancestorLive, sibling: "Towpath lantern relay"})
	r.registerOn(approved.basisRun)
	r.pendingRegistered(approved.basisRun, approved.ask, true, phase.Admitted)
	r.registerOn(*approved.sibling)
	r.pendingRegistered(*approved.sibling, approved.ask, true, phase.Admitted)
	state, _ := settled(t, r.d, "answer its state", func(api.State) bool { return true })
	if runs := state.Issues[approved.parent.Key].TreeRuns; runs == nil || !*runs {
		t.Fatalf("the state serves %s's treeRuns = %v while its tree runs, want true", approved.parent.Key, runs)
	}
	r.approve(approved.parent.PrimaryArtifactID)
	_, message := r.openedOnBasis(approved.root, approved.parent, 1, approved.basisVersion)
	r.openedOnBasis(approved.sibling.root, approved.parent, 1, approved.basisVersion)
	for _, root := range []string{approved.root.Key, approved.sibling.root.Key} {
		r.toldResting(root, approved.parent.Key, "opened")
	}
	t.Logf("the person's approval of version %d of %s opened %s and %s; the message on %s:\n%s", approved.basisVersion, approved.parent.Key,
		approved.root.Key, approved.sibling.root.Key, approved.root.Key, message)
}

func testPendingBasisWaitEndings(t *testing.T, requestActions bool) {
	r := newPendingBasisRig(t, nil)

	cases := []struct {
		name  string
		names []string
		actor string
		act   func(run pendingRun)
	}{
		{"the person's changes request on v4", []string{"Ferry ticket kiosk", "Island transit expansion"}, "user:smoke", func(run pendingRun) {
			r.requestChanges(run.parent.PrimaryArtifactID, "Split p4 in two.")
		}},
		{"v5 of P's document", []string{"Tram signal priority", "Metropolitan rail refit"}, "", func(run pendingRun) {
			r.editDocument(run.parent.PrimaryArtifactID, insertParagraph("The refit adds the depot."))
		}},
		{"a session's close of the request", []string{"Curb meter auditor", "Downtown curbside reform"}, "session:" + scratchSession, func(run pendingRun) {
			r.resolveAsk(run.ask, asSession)
		}},
		{"the person's close of the request with no review", []string{"Bicycle dock counter", "Greenway cycling network"}, "user:smoke", func(run pendingRun) {
			r.resolveAsk(run.ask, asPerson)
		}},
		{"P set done", []string{"Snowplow route planner", "Winter roads programme"}, "user:smoke", func(run pendingRun) {
			r.setStatus(run.parent.Key, "done")
		}},
		{"a new version of R's own document", []string{"Streetlight dimmer schedule", "Municipal lighting retrofit"}, "user:smoke", func(run pendingRun) {
			r.editDocument(run.root.PrimaryArtifactID, insertParagraph("The dimmer skips holidays."))
		}},
		{"P losing the legion label", []string{"Pothole report triage", "Pavement repair initiative"}, "", func(run pendingRun) {
			r.patch(run.parent.Key, asPerson, map[string]any{"labels": []string{"waves"}})
		}},
		{"P in Dispatch's retro after the daemon refused its sign-off", []string{"Recycling bin sensor", "Citywide waste reduction"}, "", func(run pendingRun) {
			r.refuseSignOff(run)
			r.setStatus(run.parent.Key, "retro")
		}},
		{"the daemon's move of P into merging", []string{"Fountain pump controller", "Public square renewal"}, "", func(run pendingRun) {
			implementer := r.roleToken(run.parent.Key, claim.RoleImplementer)
			r.moveRecord(run.parent.Key, phase.Retro)
			if err := store.Transact(t.Context(), r.pool, func(_ context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(t.Context(), tx, record.PhaseRow{Issue: run.parent.Key, Role: claim.RoleImplementer, Claim: implementer})
			}); err != nil {
				t.Fatalf("record the implementer's retro phase of %s: %v", run.parent.Key, err)
			}
			if done := r.applyAsTheDaemon("api", "retro-"+run.parent.Key, intake.HandoffComplete{Issue: run.parent.Key, Role: claim.RoleImplementer,
				Claim: implementer, Generation: r.record(run.parent.Key).Generation, Summary: "Retro written.", Commit: "retro"}); done.Refusal != nil {
				t.Fatalf("the retro completion of %s = %+v, want it applied", run.parent.Key, done.Refusal)
			}
			if standing := r.record(run.parent.Key).Phase; standing != phase.Merging {
				t.Fatalf("%s stands at %s after its retro completed, want merging", run.parent.Key, standing)
			}
		}},
		{"the person's changes request on R's own document", []string{"Library return chute", "Neighbourhood reading rooms"}, "user:smoke", func(run pendingRun) {
			r.requestChanges(run.root.PrimaryArtifactID, "Name the fallback.")
		}},
	}
	mid := len(cases) / 2
	if requestActions {
		cases = cases[:mid]
	} else {
		cases = cases[mid:]
	}
	for _, tc := range cases {
		run := r.pendingWorld(tc.names, pendingOptions{place: ancestorLive})
		r.registerOn(run.basisRun)
		r.pendingRegistered(run.basisRun, run.ask, true, phase.Admitted)
		r.dispatchRowsDone(run.root.Key)
		tc.act(run)
		r.pendingEnded(run.basisRun, run.ask, tc.actor, true, phase.Admitted)
		if tc.name == "the person's changes request on R's own document" {
			if changes := r.notices(run.root.Key, "design-changes-requested"); len(changes) != 1 || changes[0].Reason != "Name the fallback." {
				t.Fatalf("the design-changes-requested notices of %s = %+v, want the person's request beside basis-ended", run.root.Key, changes)
			}
		}
		t.Logf("%s ended the wait of %s", tc.name, run.root.Key)
	}
}

func testPendingBasisExistingTrees(t *testing.T) {
	r := newPendingBasisRig(t, nil)

	own := r.pendingWorld([]string{"Chimney sweep roster", "Historic district upkeep"}, pendingOptions{place: ancestorLive})
	r.registerOn(own.basisRun)
	r.pendingRegistered(own.basisRun, own.ask, true, phase.Admitted)
	r.approve(own.root.PrimaryArtifactID)
	state, body := settled(t, r.d, "open the spec step of "+own.root.Key+" on the person's approval of its own document", func(s api.State) bool {
		return stepOf(s, own.root.Key).Status == api.GatedStepApproved && s.Issues[own.root.Key].Phase == phase.Planning
	})
	if step := stepOf(state, own.root.Key); step.Basis != nil {
		t.Fatalf("the spec step of %s = %+v (basis %+v), want it open on the person's approval with no basis\nstate %s", own.root.Key, step, step.Basis, body)
	}
	opened := r.notices(own.root.Key, "design-approved")
	if len(opened) != 1 || opened[0].Ref != "dispatch://"+own.root.Key+"/spec" || opened[0].Version != own.rootVersion || opened[0].Actor != "user:smoke" {
		t.Fatalf("the design-approved notices of %s = %+v, want one naming its own document at version %d", own.root.Key, opened, own.rootVersion)
	}
	r.basisEndedTold(own.basisRun, own.ask, "user:smoke", true)
	t.Logf("the person's approval of %s's own document opened its step and sent design-approved and basis-ended", own.root.Key)

	before := r.pendingWorld([]string{"Bridge cable tensioner", "Estuary crossing works"}, pendingOptions{place: ancestorLive, openedBefore: true})
	r.registerOn(before.basisRun)
	r.pendingRegistered(before.basisRun, before.ask, true, phase.Implementing)
	r.approve(before.parent.PrimaryArtifactID)
	r.reopenedOnPending(before.basisRun, phase.Implementing)
	t.Logf("%s, implementing, opened again at its version %d on %s's version %d", before.root.Key, before.rootVersion, before.parent.Key, before.basisVersion)

	member := r.pendingWorld([]string{"Ski lift ticketing", "Mountain resort upgrade"}, pendingOptions{place: ancestorLive, member: "Gondola cabin heater"})
	r.registerOn(member.basisRun)
	r.pendingRegistered(member.basisRun, member.ask, true, phase.AwaitingChildren)
	mark := r.markOpening(member.root.Key, member.member.Key, record.AudienceHolder, claim.Agent(claim.RolePlanner))
	r.approve(member.parent.PrimaryArtifactID)
	r.reopenedOnPending(member.basisRun, phase.AwaitingChildren)
	testwait.Eventually(t, "the daemon to tell the planner of "+member.member.Key+" the opening on the ancestor's approval", func() bool {
		return r.openingTold(mark)
	})
	if standing := r.record(member.member.Key).Phase; standing != phase.Planning {
		t.Fatalf("the member %s stands at %s after its root's step opened again, want planning", member.member.Key, standing)
	}
	t.Logf("%s opened again on version %d of %s with its member %s in planning, told the opening", member.root.Key, member.basisVersion, member.parent.Key, member.member.Key)

	nested := r.pendingWorld([]string{"Weather balloon tracker", "Atmospheric sampling", "National forecasting overhaul"}, pendingOptions{place: ancestorMember})
	r.registerOn(nested.basisRun)
	r.pendingRegistered(nested.basisRun, nested.ask, true, phase.Admitted)
	r.approve(nested.parent.PrimaryArtifactID)
	r.openedOnBasis(nested.root, nested.parent, 1, nested.basisVersion)

	onBacklog := r.pendingWorld([]string{"Seed vault humidity", "Agricultural heritage archive"}, pendingOptions{place: ancestorOnBacklog})
	r.registerOn(onBacklog.basisRun)
	r.pendingRegistered(onBacklog.basisRun, onBacklog.ask, false, phase.Admitted)
	r.handovers.hold(onBacklog.parent.Key, 1)
	r.approve(onBacklog.parent.PrimaryArtifactID)
	started := r.launchedArchitect(onBacklog.parent.Key)
	r.openedOnBasis(onBacklog.root, onBacklog.parent, 1, onBacklog.basisVersion)
	r.restsOn(onBacklog.parent.Key, onBacklog.root.Key, phase.Planning)
	t.Logf("the person's approval of %s on the backlog opened %s and admitted %s, whose architect holds its start task %s of generation %d while %s rests on it",
		onBacklog.parent.Key, onBacklog.root.Key, onBacklog.parent.Key, started.ID, started.Generation, onBacklog.root.Key)
}

func testPendingBasisRecoveryAndRegistration(t *testing.T) {
	pause, held, drop := &callHold{}, &outboxHold{}, &consumerDrop{}
	r := newPendingBasisRig(t, func(o *overrides) {
		o.gateRegistrationRead = pause.hook
		o.holdOutbox = held.holds
		o.dropConsumedEvent = drop.drops
	})

	restarted := r.pendingWorld([]string{"Tidal turbine monitor", "Offshore energy pilot"}, pendingOptions{place: ancestorLive})
	r.registerOn(restarted.basisRun)
	r.pendingRegistered(restarted.basisRun, restarted.ask, true, phase.Admitted)
	testwait.Eventually(t, "the pending-basis seed of "+restarted.root.Key+" to run", func() bool {
		return r.outboxCount(restarted.root.Key, record.OutboxKindPendingBasisSeed) == 0
	})
	r.dispatchRowsDone(restarted.root.Key)
	r.pendingRegistered(restarted.basisRun, restarted.ask, true, phase.Admitted)
	r.d.stop()
	downApproval := r.approve(restarted.parent.PrimaryArtifactID)
	dropped := drop.count()
	drop.arm(func(fact intake.Fact) bool {
		artifact, ok := fact.(intake.DispatchArtifact)
		return ok && artifact.ArtifactID == restarted.parent.PrimaryArtifactID && artifact.Kind == intake.DispatchArtifactApproved && artifact.Version == downApproval.Version
	})
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	testwait.Eventually(t, "the consumer to deliver and drop the person's approval of "+restarted.parent.Key, func() bool { return drop.count() == dropped+1 })
	r.applied(r.newestEvent(restarted.parent.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == downApproval.Version }))
	r.openedOnBasis(restarted.root, restarted.parent, 1, restarted.basisVersion)
	t.Logf("the boot's pending-basis read opened %s on the approval the consumer dropped", restarted.root.Key)

	window := r.pendingWorld([]string{"Reservoir level gauge", "Upland water security"}, pendingOptions{place: ancestorLive})
	held.hold(window.root.Key, record.OutboxKindPendingBasisSeed)
	reached, release := pause.arm(t, window.root.Key)
	answered := sendHeld(t, r.d, "/legion/v1/gates/register", basisCall(window.grant(), window.root, window.rootVersion, window.parent.PrimaryArtifactID, window.basisVersion, basisReason))
	heldAfterReads(t, reached, answered)
	windowApproval := r.approve(window.parent.PrimaryArtifactID)
	r.applied(r.newestEvent(window.parent.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == windowApproval.Version }))
	if gates := r.gates(window.root.Key); len(gates) != 0 {
		t.Fatalf("while the registration is held, %s holds the gates %+v, want none", window.root.Key, gates)
	}
	release()
	if answer := releasedAnswer(t, answered); answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("the held registration of %s = %d %s (%v), want 200", window.root.Key, answer.status, answer.body, answer.err)
	}
	r.pendingRegistered(window.basisRun, window.ask, true, phase.Admitted)
	held.release(window.root.Key)
	r.openedOnBasis(window.root, window.parent, 1, window.basisVersion)
	t.Logf("the approval inside the registration's window reached %s only through its pending seed", window.root.Key)

	for _, tc := range []struct {
		names []string
		place pendingPlace
	}{
		{[]string{"Avalanche beacon tester", "Alpine rescue coordination", "Mountain safety federation"}, ancestorMember},
		{[]string{"Sand dune fence", "Coastal erosion study"}, ancestorUnrecorded},
	} {
		header := r.pendingWorld(tc.names, pendingOptions{place: tc.place})
		r.registerOn(header.basisRun)
		r.pendingRegistered(header.basisRun, header.ask, tc.place.recorded(), phase.Admitted)
		r.approve(header.parent.PrimaryArtifactID)
		r.openedOnBasis(header.root, header.parent, 1, header.basisVersion)
		r.dispatchRowsDone(header.root.Key)
		asked := r.requestChanges(header.parent.PrimaryArtifactID, "Split p4 into two.")
		r.quiet(header.parent.Key)
		r.basisChangesTold(header.basisRun, asked, tc.place.recorded())
	}

	inside := r.pendingWorld([]string{"Glasshouse vent opener", "Botanical garden renewal"}, pendingOptions{place: ancestorLive, noV4: true})
	reached, release = pause.arm(t, inside.root.Key)
	answered = sendHeld(t, r.d, "/legion/v1/gates/register", basisCall(inside.grant(), inside.root, inside.rootVersion, inside.parent.PrimaryArtifactID, inside.basisVersion, basisReason))
	heldAfterReads(t, reached, answered)
	asked := r.requestChanges(inside.parent.PrimaryArtifactID, "Name p2's owner.")
	r.applied(r.newestEvent(inside.parent.Key, "artifact.changes_requested", nil))
	if told := r.notices(inside.root.Key, "basis-changes-requested"); len(told) != 0 || len(r.gates(inside.root.Key)) != 0 {
		t.Fatalf("while the registration of %s is held, it holds gates %+v and basis-changes-requested notices %+v, want neither: the live event found no step",
			inside.root.Key, r.gates(inside.root.Key), told)
	}
	release()
	if answer := releasedAnswer(t, answered); answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("the held registration of %s = %d %s (%v), want 200", inside.root.Key, answer.status, answer.body, answer.err)
	}
	r.openedOnBasis(inside.root, inside.parent, 1, inside.basisVersion)
	r.basisChangesTold(inside.basisRun, asked, true)

	later := r.pendingWorld([]string{"Planetarium seat booking", "Science museum expansion"}, pendingOptions{place: ancestorLive, noV4: true})
	r.registerOn(later.basisRun)
	r.openedOnBasis(later.root, later.parent, 1, later.basisVersion)
	r.dispatchRowsDone(later.root.Key)
	r.writeDocument(later.parent.Key, "verification.md", checksMarkdown(verificationCheck{id: "pk1", serves: []string{specBlock(later.parent.Key, "p1")}}))
	request := r.requestApprovalWithVerification(later.parent.PrimaryArtifactID, "The Verification document is new; the spec stands at version 3.")
	r.quiet(later.parent.Key)
	dispatchCall(t, r.baseURL, http.MethodPost, "/api/v1/asks/"+request+"/answer",
		map[string]any{"selected": []string{"Request changes"}, "text": "The checks miss p3.", "expected_edited_at": nil}, nil)
	r.quiet(later.parent.Key)
	reviews := r.reviews(later.parent.PrimaryArtifactID)
	if len(reviews) == 0 {
		t.Fatalf("Dispatch lists no review of %s's primary document after the person's answer", later.parent.Key)
	}
	r.basisChangesTold(later.basisRun, reviews[0], true)
}

func testPendingBasisInvalidRequests(t *testing.T) {
	r := newPendingBasisRig(t, nil)

	reviewed := r.pendingWorld([]string{"Orchestra pit lift", "Opera house refurbishment"}, pendingOptions{place: ancestorUnrecorded})
	r.requestChanges(reviewed.parent.PrimaryArtifactID, "Not yet.")
	r.quiet(reviewed.parent.Key)
	basisCases{r: r, root: reviewed.root}.refused("a pending basis on a version that holds a changes request",
		basisCall(reviewed.grant(), reviewed.root, reviewed.rootVersion, reviewed.parent.PrimaryArtifactID, reviewed.basisVersion, basisReason),
		http.StatusConflict, "BASIS_NOT_APPROVED", fmt.Sprintf("a changes request on version %d by user:smoke", reviewed.basisVersion))
	unasked := r.pendingWorld([]string{"Ballroom chandelier hoist", "Civic hall restoration"}, pendingOptions{place: ancestorUnrecorded, noRequest: true})
	basisCases{r: r, root: unasked.root}.refused("a pending basis on a version with no open request",
		basisCall(unasked.grant(), unasked.root, unasked.rootVersion, unasked.parent.PrimaryArtifactID, unasked.basisVersion, basisReason),
		http.StatusConflict, "BASIS_NOT_APPROVED", fmt.Sprintf("an approval of version 3 by user:smoke, older than its latest version %d, and no open approval request",
			unasked.basisVersion))
}
