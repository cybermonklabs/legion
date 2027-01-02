package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	keptApprovedVersion = 3
	keptLatestVersion   = 4
)

var keptApprovalSaid = fmt.Sprintf("A person approved version %d", keptApprovedVersion)

type approvalRuns struct {
	*heldTaskRig
	step    record.DesignStep
	notices *noticesDuring
	first   outboxPublish
	turns   int
}

type noticesDuring struct {
	outboxPublisher
	during func()
}

func (p *noticesDuring) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	if during := p.during; during != nil {
		p.during = nil
		during()
	}
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}

func (p *noticesDuring) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.Publish(ctx, topic, message, payload, key)
}

func newApprovalRuns(t *testing.T, step record.DesignStep, gates func(*approvalRuns)) *approvalRuns {
	t.Helper()
	r := &approvalRuns{heldTaskRig: newHeldTaskRig(t), step: step, notices: &noticesDuring{}}
	r.runner.notices = r.notices
	gates(r)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepReadmittedApproval(ctx, tx, heldTaskRoot, record.KeptApproval{Step: step, Artifact: "artifact-" + string(step),
			Approved: keptApprovedVersion, Latest: keptLatestVersion})
	}); err != nil {
		t.Fatalf("keep the approval of the %s: %v", step, err)
	}
	r.ready()
	return r
}

func (r *approvalRuns) otherStep() record.DesignStep {
	if r.step == record.DesignStepSpec {
		return record.DesignStepCriteria
	}
	return record.DesignStepSpec
}

func (r *approvalRuns) gate(step record.DesignStep, artifact string, approved int) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: heldTaskRoot, Step: step, ArtifactID: artifact, LatestVersion: keptLatestVersion,
			ApprovedVersion: &approved})
	}); err != nil {
		r.t.Fatalf("register the gate of the %s: %v", step, err)
	}
}

func (r *approvalRuns) architect() *supervise.Machine {
	r.t.Helper()
	machine, found := r.sup.Machine(r.token)
	if !found {
		r.t.Fatal("the architect has no claim")
	}
	return machine
}

func (r *approvalRuns) ready() {
	r.t.Helper()
	answers := &workflowRuntime{pool: r.pool, records: r.records, log: quietLogger(), handlers: []intake.Handler{r.engine, r.admission}}
	if err := answers.applyTerminal(r.ctx, r.architect().Claim(), supervise.StateReady); err != nil {
		r.t.Fatalf("apply the ready of the architect: %v", err)
	}
}

func (r *approvalRuns) tellTheFirstRun(during ...func()) {
	r.t.Helper()
	rows := catchUpRows(r.t, r.pool, heldTaskRoot)
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), keptApprovalSaid) {
		r.t.Fatalf("the first run has the catch-ups %+v, want one that names the approval", rows)
	}
	r.notices.during = func() {
		for _, step := range during {
			step()
		}
	}
	r.runRow(rows[0].ID)
	key := record.OutboxKey(rows[0].ID)
	at := slices.IndexFunc(r.notices.publishes(), func(sent outboxPublish) bool { return strings.HasPrefix(sent.key, key) })
	if at < 0 {
		r.t.Fatalf("the first run's catch-up, row %d, was not published", rows[0].ID)
	}
	r.first = r.notices.publishes()[at]
}

func (r *approvalRuns) admitAgain() {
	r.t.Helper()
	run := r.root.Generation + 1
	r.root.DispatchStatus = record.DoneStatus
	r.linger()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DropStatusWrites(ctx, tx, heldTaskRoot)
	}); err != nil {
		r.t.Fatalf("drop the status writes of the closed root: %v", err)
	}
	confirmOutboxNeverMerged(r.t, r.pool, heldTaskRoot)
	seq := r.root.LastDispatchSeq + 1
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("admitted-again:%d", seq), intake.DispatchIssue{Key: heldTaskRoot, ResolvedRepo: "acme/widgets",
		Seq: seq, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: r.root.Title, Rank: r.root.Rank, HandedOver: true},
		r.engine, r.admission)
	root := readIssue(r.t, r.pool, heldTaskRoot)
	if root == nil || root.Generation != run || root.TreeRun() != run {
		r.t.Fatalf("the root is %+v after its todo, want it admitted again in run %d", root, run)
	}
	r.root, r.turns = *root, 0
}

func (r *approvalRuns) startTheArchitect() {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `select id from outbox where issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2
		order by id desc limit 1`, heldTaskRoot, string(claim.RoleArchitect)).Scan(&id); err != nil {
		r.t.Fatalf("read the start that the admission queued: %v", err)
	}
	r.runRow(id)
}

func (r *approvalRuns) replaceTheUnconfirmedStart(gates func(*approvalRuns)) {
	r.t.Helper()
	held := r.pending()
	if held == nil || !held.ConfirmedAt.IsZero() {
		r.t.Fatalf("the architect holds %+v, want an unconfirmed start", held)
	}
	r.relaunchArchitect(r.architect(), func() {
		gates(r)
		r.admitAgain()
		r.startTheArchitect()
		if now := r.pending(); now == nil || now.ID == held.ID {
			r.t.Fatalf("the architect holds %+v, want the start of the third run in place of %s", now, held.ID)
		}
	})
	r.ready()
}

func (r *approvalRuns) readWhatIsSent() {
	r.t.Helper()
	if pending := r.pending(); pending != nil {
		if strings.Contains(pending.Task, keptApprovalSaid) {
			r.turns++
		}
		r.turnOn(r.architect(), pending.ID)
	}
	for _, row := range catchUpRows(r.t, r.pool, heldTaskRoot) {
		r.runRow(row.ID)
	}
}

func (r *approvalRuns) endTheFirstRunsCatchUp(reason string) {
	r.t.Helper()
	if err := applyKeptEnd(r.ctx, r.pool, r.runner, "kept-end:"+r.first.key, r.first, reason); err != nil {
		r.t.Fatal(err)
	}
	row, _, _, ok := record.ParseOutboxKey(r.first.key)
	if !ok {
		r.t.Fatalf("the first run's catch-up went out under the key %q, which names no outbox row", r.first.key)
	}
	ended, err := store.ReadOnly(r.ctx, r.pool, "read whether the first run's catch-up ended unread", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, record.KeptUnreadSource, record.OutboxKey(row))
	})
	if err != nil || !ended {
		r.t.Fatalf("the daemon took the end of the first run's catch-up = %t, %v", ended, err)
	}
}

func (r *approvalRuns) wantReadsOfTheLastRun(want int) {
	r.t.Helper()
	r.readWhatIsSent()
	r.relaunchArchitect(r.architect())
	r.ready()
	r.runRow(r.enqueueStart())
	r.readWhatIsSent()
	reads := r.turns
	for _, sent := range r.notices.publishes() {
		text, err := json.Marshal(sent.payload)
		if err != nil {
			r.t.Fatal(err)
		}
		if sent.key != r.first.key && strings.Contains(string(text), keptApprovalSaid) {
			reads++
		}
	}
	if reads != want {
		r.t.Errorf("the last run read the approval of the %s %d times, want %d", r.step, reads, want)
	}
	if row, kept := readKeptApproval(r.t, r.pool, heldTaskRoot); kept {
		r.t.Errorf("the approval of the %s is still owed, %+v, want none", r.step, row)
	}
}

type keptEnd struct {
	reason string
	early  bool
}

func eachKeptEnd(each func(name string, end keptEnd)) {
	each("read", keptEnd{})
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		each(reason+" before the last start", keptEnd{reason: reason, early: true})
		each(reason+" after the last start", keptEnd{reason: reason})
	}
}

func readAKeptApprovalOverAnAdmission(t *testing.T) {
	nothing := func(*approvalRuns) {}
	stale := func(r *approvalRuns) { r.gate(r.step, "artifact-"+string(r.step), keptApprovedVersion) }
	for state, tc := range map[string]struct {
		first, second func(*approvalRuns)
		read, unread  int
	}{
		"its gate is stale": {stale, nothing, 1, 1},
		"its gate is stale at the same versions of another document": {nothing, func(r *approvalRuns) { r.gate(r.step, "artifact-other", keptApprovedVersion) }, 1, 1},
		"its gate is approved at the latest version":                 {nothing, func(r *approvalRuns) { r.gate(r.step, "artifact-"+string(r.step), keptLatestVersion) }, 0, 0},
		"it has no gate": {nothing, nothing, 0, 1},
		"only the other step has a gate": {nothing, func(r *approvalRuns) {
			r.gate(r.otherStep(), "artifact-"+string(r.otherStep()), keptLatestVersion)
		}, 0, 1},
	} {
		for _, step := range []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria} {
			for _, settledFirst := range []bool{true, false} {
				eachKeptEnd(func(fate string, end keptEnd) {
					t.Run(fmt.Sprintf("reads of the %s, %s/settled before the admission=%t/%s", step, state, settledFirst, fate), func(t *testing.T) {
						t.Parallel()
						r := newApprovalRuns(t, step, tc.first)
						admit := func() {
							tc.second(r)
							r.admitAgain()
						}
						if settledFirst {
							r.tellTheFirstRun()
							admit()
						} else {
							r.tellTheFirstRun(admit)
						}
						want := tc.read
						if end.reason != "" {
							want = tc.unread
						}
						if end.early {
							r.endTheFirstRunsCatchUp(end.reason)
						}
						r.startTheArchitect()
						r.readWhatIsSent()
						if end.reason != "" && !end.early {
							r.endTheFirstRunsCatchUp(end.reason)
						}
						r.wantReadsOfTheLastRun(want)
					})
				})
			}
		}
	}
}

func readAKeptApprovalWhoseStartIsReplaced(t *testing.T) {
	nothing := func(*approvalRuns) {}
	stale := func(r *approvalRuns) { r.gate(r.step, "artifact-"+string(r.step), keptApprovedVersion) }
	for state, tc := range map[string]struct {
		first, second func(*approvalRuns)
		read          int
	}{
		"its gate is stale at the first admission": {stale, nothing, 1},
		"its gate is stale at both admissions":     {stale, stale, 1},
		"it has no gate":                           {nothing, nothing, 0},
	} {
		for _, step := range []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria} {
			eachKeptEnd(func(fate string, end keptEnd) {
				t.Run(fmt.Sprintf("reads of the %s once a third run replaces the start, %s/%s", step, state, fate), func(t *testing.T) {
					t.Parallel()
					r := newApprovalRuns(t, step, tc.first)
					r.tellTheFirstRun(r.admitAgain, r.startTheArchitect)
					want := tc.read
					if end.reason != "" {
						want = 1
					}
					if end.early {
						r.endTheFirstRunsCatchUp(end.reason)
					}
					r.replaceTheUnconfirmedStart(tc.second)
					if end.reason != "" && !end.early {
						r.endTheFirstRunsCatchUp(end.reason)
					}
					r.wantReadsOfTheLastRun(want)
				})
			})
		}
	}
}
