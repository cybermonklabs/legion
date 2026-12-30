package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const bothStepsTree = "LEGION-340"

type approvalCustody struct {
	Step         string
	ClaimedBy    int64
	HeldBy       string
	HeldDelivery string
}

func (r *keptRig) approval(step, artifact string, row int64) {
	r.t.Helper()
	r.exec(`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version, claimed_by)
		values ($1, $2, $3, 2, 3, nullif($4::bigint, 0))`, bothStepsTree, step, artifact, row)
}

func (r *keptRig) approvals() []approvalCustody {
	r.t.Helper()
	rows, err := r.store.Pool().Query(r.ctx, `select step, coalesce(claimed_by, 0), coalesce(held_by_claim, ''), coalesce(held_by_delivery, '')
		from readmitted_approvals where issue = $1 order by step`, bothStepsTree)
	if err != nil {
		r.t.Fatalf("read the custody of the approvals: %v", err)
	}
	custody, err := pgx.CollectRows(rows, pgx.RowToStructByPos[approvalCustody])
	if err != nil {
		r.t.Fatalf("read the custody of the approvals: %v", err)
	}
	return custody
}

func (r *keptRig) approvalTask(id, kept string) supervise.Delivery {
	return supervise.Delivery{ID: id, Task: "a person approved version 2", Generation: 1, QueuedAt: r.at, Kept: json.RawMessage(kept)}
}

func (r *keptRig) wantApprovals(when string, want ...approvalCustody) {
	r.t.Helper()
	got := r.approvals()
	if len(got) != len(want) {
		r.t.Fatalf("%s: approvals = %+v, want %+v", when, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			r.t.Fatalf("%s: approvals = %+v, want %+v", when, got, want)
		}
	}
}

func aTaskHoldsAndTellsTheApprovalOfItsOwnStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kept, step, artifact, other, otherArtifact string }{
		{"the criteria", `{"step":"criteria","artifact":"artifact-criteria","approved":2,"latest":3}`, "criteria", "artifact-criteria", "spec", "artifact-spec"},
		{"the spec", `{"step":"spec","artifact":"artifact-spec","approved":2,"latest":3}`, "spec", "artifact-spec", "criteria", "artifact-criteria"},
		{"the spec, both written by a release before the steps and documents", `{"approved":2,"latest":3}`, "spec", "", "criteria", "artifact-criteria"},
		{"the criteria, and neither approval names a document", `{"step":"criteria","approved":2,"latest":3}`, "criteria", "", "spec", ""},
		{"the spec, and neither approval names a document", `{"step":"spec","approved":2,"latest":3}`, "spec", "", "criteria", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newKeptRig(t)
			r.issue(bothStepsTree, bothStepsTree)
			start, catchUp := r.startRow(bothStepsTree), r.startRow(bothStepsTree)
			r.approval(tc.step, tc.artifact, start)
			r.approval(tc.other, tc.otherArtifact, catchUp)
			architect := r.architect(bothStepsTree, start, catchUp)
			d := r.approvalTask("outbox:1", tc.kept)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				t.Fatalf("queue the task: %v", err)
			}
			held := approvalCustody{Step: tc.step, HeldBy: string(architect.Token), HeldDelivery: d.ID}
			free := approvalCustody{Step: tc.other, ClaimedBy: catchUp}
			if tc.step == "criteria" {
				r.wantApprovals("the task is queued", held, free)
			} else {
				r.wantApprovals("the task is queued", free, held)
			}
			d.ConfirmedAt = r.at.Add(time.Minute)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				t.Fatalf("confirm the task: %v", err)
			}
			r.wantApprovals("the task is confirmed", free)
		})
	}
}

func aTaskOfOneStepDoesNotTellTheApprovalThatTheTaskBeforeItHeld(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	r.issue(bothStepsTree, bothStepsTree)
	first, second := r.startRow(bothStepsTree), r.startRow(bothStepsTree)
	r.approval("criteria", "artifact-criteria", first)
	r.approval("spec", "artifact-spec", second)
	architect := r.architect(bothStepsTree, first, second)
	if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, r.approvalTask("outbox:1",
		`{"step":"criteria","artifact":"artifact-criteria","approved":2,"latest":3}`)); err != nil {
		t.Fatalf("queue the task of the criteria: %v", err)
	}
	next := r.approvalTask("outbox:2", `{"step":"spec","artifact":"artifact-spec","approved":2,"latest":3}`)
	if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, next); err != nil {
		t.Fatalf("replace it by the task of the spec: %v", err)
	}
	r.wantApprovals("the task of the spec replaced the one of the criteria", approvalCustody{Step: "criteria"},
		approvalCustody{Step: "spec", HeldBy: string(architect.Token), HeldDelivery: next.ID})
	next.ConfirmedAt = r.at.Add(time.Minute)
	if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, next); err != nil {
		t.Fatalf("confirm the task of the spec: %v", err)
	}
	r.wantApprovals("the task of the spec is confirmed", approvalCustody{Step: "criteria"})
}

func aTaskLeavesTheApprovalOfADocumentItDoesNotName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kept string }{
		{"it names the document that this one replaced", `{"step":"spec","artifact":"artifact-spec","approved":2,"latest":3}`},
		{"it names no document", `{"approved":2,"latest":3}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newKeptRig(t)
			r.issue(bothStepsTree, bothStepsTree)
			r.approval("spec", "artifact-spec-2", 0)
			architect := r.architect(bothStepsTree)
			d := r.approvalTask("outbox:1", tc.kept)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				t.Fatalf("queue the task: %v", err)
			}
			r.wantApprovals("the task is queued", approvalCustody{Step: "spec"})
			d.ConfirmedAt = r.at.Add(time.Minute)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				t.Fatalf("confirm the task: %v", err)
			}
			r.wantApprovals("the task is confirmed", approvalCustody{Step: "spec"})
		})
	}
}

func anApprovalOfOneStepLeavesTheOtherSteps(t *testing.T) {
	t.Parallel()
	criteria := record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 2, Latest: 3}
	replaced, newer, undocumented := criteria, criteria, criteria
	replaced.Artifact, undocumented.Artifact = "artifact-replaced", ""
	newer.Approved, newer.Latest = 3, 4
	const token, delivery = "legion-legion-legion-340-architect", "outbox:1"
	for _, tc := range []struct {
		name   string
		act    func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error
		before func(r *keptRig, row int64)
		want   func(row int64) []approvalCustody
	}{
		{"a message claims it", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			return records.ClaimKeptDecisions(r.ctx, tx, bothStepsTree, record.KeptDecisions{KeptApproval: criteria}, row)
		}, func(*keptRig, int64) {}, func(row int64) []approvalCustody {
			return []approvalCustody{{Step: "criteria", ClaimedBy: row}, {Step: "spec"}}
		}},
		{"a told message forgets it", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetKeptDecisions(r.ctx, tx, bothStepsTree, record.KeptDecisions{KeptApproval: criteria}, row)
			return err
		}, func(*keptRig, int64) {}, func(int64) []approvalCustody { return []approvalCustody{{Step: "spec"}} }},
		{"a told message of an earlier run forgets what it claims", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetClaimedApproval(r.ctx, tx, bothStepsTree, criteria, row)
			return err
		}, func(r *keptRig, row int64) { r.exec(`update readmitted_approvals set claimed_by = $1`, row) },
			func(row int64) []approvalCustody { return []approvalCustody{{Step: "spec", ClaimedBy: row}} }},
		{"a message claims it, and neither names a document", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			return records.ClaimKeptDecisions(r.ctx, tx, bothStepsTree, record.KeptDecisions{KeptApproval: undocumented}, row)
		}, func(r *keptRig, _ int64) { r.exec(`update readmitted_approvals set artifact = ''`) }, func(row int64) []approvalCustody {
			return []approvalCustody{{Step: "criteria", ClaimedBy: row}, {Step: "spec"}}
		}},
		{"a told message forgets it, and neither names a document", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetKeptDecisions(r.ctx, tx, bothStepsTree, record.KeptDecisions{KeptApproval: undocumented}, row)
			return err
		}, func(r *keptRig, _ int64) { r.exec(`update readmitted_approvals set artifact = ''`) },
			func(int64) []approvalCustody { return []approvalCustody{{Step: "spec"}} }},
		{"a told message of an earlier run forgets what it claims, and neither names a document", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetClaimedApproval(r.ctx, tx, bothStepsTree, undocumented, row)
			return err
		}, func(r *keptRig, row int64) {
			r.exec(`update readmitted_approvals set artifact = '', claimed_by = $1`, row)
		}, func(row int64) []approvalCustody { return []approvalCustody{{Step: "spec", ClaimedBy: row}} }},
		{"a told message of another document of the step leaves it", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetKeptDecisions(r.ctx, tx, bothStepsTree, record.KeptDecisions{KeptApproval: replaced}, row)
			return err
		}, func(*keptRig, int64) {}, func(int64) []approvalCustody { return []approvalCustody{{Step: "criteria"}, {Step: "spec"}} }},
		{"a told message of an earlier run and of another document of the step leaves it", func(r *keptRig, tx pgx.Tx, records record.Store, row int64) error {
			_, err := records.ForgetClaimedApproval(r.ctx, tx, bothStepsTree, replaced, row)
			return err
		}, func(r *keptRig, row int64) { r.exec(`update readmitted_approvals set claimed_by = $1`, row) }, func(row int64) []approvalCustody {
			return []approvalCustody{{Step: "criteria", ClaimedBy: row}, {Step: "spec", ClaimedBy: row}}
		}},
		{"a newer approval of the step is in no message", func(r *keptRig, tx pgx.Tx, records record.Store, _ int64) error {
			return records.KeepReadmittedApproval(r.ctx, tx, bothStepsTree, newer)
		}, func(r *keptRig, row int64) {
			r.exec(`update readmitted_approvals set claimed_by = $1, held_by_claim = $2, held_by_delivery = $3`, row, token, delivery)
		}, func(row int64) []approvalCustody {
			return []approvalCustody{{Step: "criteria"}, {Step: "spec", ClaimedBy: row, HeldBy: token, HeldDelivery: delivery}}
		}},
		{"a task releases it", func(r *keptRig, tx pgx.Tx, records record.Store, _ int64) error {
			return records.ReleaseHeldApproval(r.ctx, tx, token, delivery, bothStepsTree, criteria)
		}, func(r *keptRig, _ int64) {
			r.exec(`update readmitted_approvals set held_by_claim = $1, held_by_delivery = $2`, token, delivery)
		}, func(int64) []approvalCustody {
			return []approvalCustody{{Step: "criteria"}, {Step: "spec", HeldBy: token, HeldDelivery: delivery}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newKeptRig(t)
			r.issue(bothStepsTree, bothStepsTree)
			row := r.startRow(bothStepsTree)
			r.approval("criteria", "artifact-criteria", 0)
			r.approval("spec", "artifact-spec", 0)
			tc.before(r, row)
			if err := Transact(r.ctx, r.store.Pool(), func(_ context.Context, tx pgx.Tx) error {
				return tc.act(r, tx, record.NewStore(), row)
			}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			r.wantApprovals(tc.name, tc.want(row)...)
		})
	}
}

func aHoldIsOfOneTaskAndOneApproval(t *testing.T) {
	t.Parallel()
	type hold struct {
		root     string
		token    claim.Token
		delivery string
		approval record.KeptApproval
	}
	held := hold{bothStepsTree, "legion-legion-legion-340-architect", "outbox:1",
		record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 2, Latest: 3}}
	r := newKeptRig(t)
	r.issue(bothStepsTree, bothStepsTree)
	r.approval("criteria", "artifact-criteria", 0)
	r.exec(`update readmitted_approvals set held_by_claim = $1, held_by_delivery = $2`, string(held.token), held.delivery)
	records, undone := record.NewStore(), errors.New("undo what the case wrote")
	for _, tc := range []struct {
		name          string
		change        func(asked *hold)
		itsTask, same bool
	}{
		{"nothing else", func(*hold) {}, true, true},
		{"another root", func(asked *hold) { asked.root = "LEGION-341" }, false, true},
		{"another claim", func(asked *hold) { asked.token = "legion-legion-legion-341-architect" }, false, true},
		{"another delivery", func(asked *hold) { asked.delivery = "outbox:2" }, false, true},
		{"another step", func(asked *hold) { asked.approval.Step = record.DesignStepSpec }, true, false},
		{"another document", func(asked *hold) { asked.approval.Artifact = "artifact-replaced" }, true, false},
		{"another approved version", func(asked *hold) { asked.approval.Approved = 1 }, true, false},
		{"another latest version", func(asked *hold) { asked.approval.Latest = 4 }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := held
			tc.change(&asked)
			named := asked.approval
			if !tc.itsTask {
				named = record.KeptApproval{}
			}
			for _, act := range []struct {
				name        string
				run         func(ctx context.Context, tx pgx.Tx) (bool, error)
				says, holds bool
			}{
				{"read the hold", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return records.HoldsApproval(ctx, tx, asked.token, asked.delivery, asked.root, asked.approval)
				}, tc.itsTask && tc.same, true},
				{"release the approval named", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return true, records.ReleaseHeldApproval(ctx, tx, asked.token, asked.delivery, asked.root, asked.approval)
				}, true, !tc.itsTask || !tc.same},
				{"release each approval not named", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return records.ReleaseUnnamedApproval(ctx, tx, asked.token, asked.delivery, asked.root, named)
				}, tc.itsTask && !tc.same, !tc.itsTask || tc.same},
			} {
				if err := TransactKept(r.ctx, r.store.Pool(), act.name, func(ctx context.Context, tx pgx.Tx) error {
					says, err := act.run(ctx, tx)
					if err != nil {
						return err
					}
					var holds bool
					if err := tx.QueryRow(ctx, "select held_by_delivery is not null from readmitted_approvals").Scan(&holds); err != nil {
						return err
					}
					if says != act.says || holds != act.holds {
						t.Errorf("%s: the answer is %t and the approval stays held: %t, want %t and %t", act.name, says, holds, act.says, act.holds)
					}
					return undone
				}); !errors.Is(err, undone) {
					t.Fatalf("%s: %v", act.name, err)
				}
			}
		})
	}
}
