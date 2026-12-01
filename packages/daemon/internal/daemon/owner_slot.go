package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ownerSlotHolds is the hold of a notice owner-step, told to owner, the issue's own architect,
// whose run still runs (ownerStepRuns, which deliverNotice reads first): it answers nil once
// owner's slot holds the gh credential of the App of the role the notice's step or retro is done
// as, so the owner's gh acts as that App when the notice reaches it, and keeps it until the act
// ends. That App is not held for the whole step: while a merge forward asked of the owner is open,
// which can be asked later in the step or the retro, the slot holds the implement App, and the
// owner's gh acts as the implementer during the step until that ask ends (ownerSlotRole). A step is
// done as its own role, the notice's Role. The retro, whose Role is "", is done as
// the role of the task's last step of the type implementation, the owner's own where it has none
// (record.OwnersPlaceActsAs, over the plan rows of the run that owes the retro, which retroSteps
// reads): so the owner's retro of its own implementation step, before its issue's close or after
// it, acts as the App that opened the pull request, the one App GitHub lets resolve its review
// threads.
//
// A merge forward asked of the owner that has not ended is an act as the implementer, which the
// slot holds the implement App for whatever step runs (ownerSlotRole). A step or a retro of another
// App waits through it as a notice held for its architect (errNoticeWaits), with no write and no
// ask of the runtime: the owner's review step and its acceptance are not told while its gh acts as
// the pull request's author, whose approval GitHub refuses, and each is told once the merge forward
// ended and the slot holds its App again.
//
// A step whose App is the App of the owner's own role (ownApp: the review App, which the owner's
// acceptance and the retro it does as itself act as, and a step of each role whose App it is, the
// planner, the tester and the reviewer among them) needs no write: the owner's slot holds that App
// whenever the owner does no other act, and the end of any other act writes it back before the next
// notice to the owner publishes (slotWritePending). Each step is told once the slot's gh files hold
// its App (ownerSlotFor, slotHoldsApp).
func (r *outbox) ownerSlotHolds(ctx context.Context, row record.OutboxRow, payload record.Notice, owner claim.Token) error {
	var steps []record.PlanStep
	if payload.Role == "" {
		var err error
		if steps, err = r.retroSteps(ctx, row.Issue); err != nil {
			return err
		}
	}
	role, acts := record.OwnersPlaceActsAs(payload.Phase, payload.Role, steps)
	if !acts {
		role = claim.RoleArchitect
	}
	return r.ownerSlotFor(ctx, row, owner, role, errNoticeWaits, "notice row")
}

// ownerSlotFor is the one gate of an act told to owner, an issue's own architect, as role: an
// owner-step (ownerSlotHolds) and a merge-forward message that asks an act (ownerSlotActs). It
// answers nil once the role the owner's slot acts as now
// (runtime.SlotRole over the daemon's ActsAs, ownerActsAs: the role of the act ownerSlotRole reads,
// the owner's own where it does no act of another role) shares role's App (sameApp) and the slot's
// gh files hold that App (slotHoldsApp). While the slot acts as an App of another role, the act
// waits, with no write and no ask of the runtime: the row is held on its backoff, wrapped in waits,
// the wait of its kind, and what names the row in it.
func (r *outbox) ownerSlotFor(ctx context.Context, row record.OutboxRow, owner claim.Token, role claim.Role, waits error, what string) error {
	slot, err := runtime.SlotRole(ctx, ownerActsAs(r.pool, r.records), owner, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if same, err := r.sameApp(ctx, row.Issue, slot, role); err != nil {
		return err
	} else if !same {
		return fmt.Errorf("%w: %s's %s %d of %s waits for its slot to act as %s, and it acts as %s", waits, owner, what, row.ID, row.Issue, role, slot)
	}
	return r.slotHoldsApp(ctx, row, owner, role, waits, what)
}

// slotHoldsApp answers nil once owner's slot's gh files hold the credential of the App of role,
// for the act that row tells owner of, so the owner's gh acts as that App when the act reaches it.
// The runtime brings the slot for a role of another App than the owner's own (ownApp) to the App it
// judges for the slot itself, in the serialization of the slot's writes, which is role's unless the
// act ended since the record was read here (runtime.SlotCredentials.WriteSlotCredential), and for
// every role it is asked whether the slot's gh files hold role's App (SlotHoldsCredential), so the
// kubelet's sync of a write-back is waited for too. A write while a launch into the slot is in
// flight waits in the runtime for that launch's own end, the runtime making no write of a slot whose
// start waits for the token its launch wrote, and where the row's context ends first it is a wait
// (runtime.ErrSlotCredentialPending). A wait holds the row on its backoff, wrapped in waits, the
// wait of the row's kind (errNoticeWaits for a notice), and what names the row in it. A slot that
// answers its files do not hold the owner's own App yet (runtime.ErrSlotCredentialPending) holds the
// row until they do. Any other failure is the row's error. A runtime that holds no slots writes none
// and holds nothing.
//
// A pod whose launcher cannot say (runtime.ErrAwaitsPodUpdate), a launcher of an image before the
// credential check, holds nothing for the owner's own App, which the slot of a pod built before the
// slot's write held from its launch. For an App of another role it holds the row the same way as a
// wait, and records the wait (supervisor.slotChecks): no launcher of that pod will ever answer, and
// the row holds the pod from its idle release, so the update-round walk opens the pod's round for
// the wait (ownerCheckDrift, runtime.DriftCredentialCheck), and the act is told once the pod that
// replaces it answers the check. Where the runtime already says the connected launcher of the slot
// cannot check (slotCannotCheck), the act's App is not written at all: the row records the wait and
// holds, and the runtime's credential refresh keeps the owner's own App there too, so for the whole
// wait the owner's gh acts as its own App, and the owner is not told the act. Every other answer of
// the check ends the wait it records.
func (r *outbox) slotHoldsApp(ctx context.Context, row record.OutboxRow, owner claim.Token, role claim.Role, waits error, what string) error {
	slots, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentials)
	if !ok {
		return nil
	}
	own, err := r.ownApp(ctx, row.Issue, role)
	if err != nil {
		return err
	}
	if !own {
		if r.slotCannotCheck(row.Issue, owner) {
			r.supervisor.slotChecks.asked(owner, true, r.now())
			return fmt.Errorf("%w: %s's %s %d waits for its slot to hold the App of %s: %w", waits, owner, what, row.ID, role, runtime.ErrAwaitsPodUpdate)
		}
		if err := slots.WriteSlotCredential(ctx, owner); errors.Is(err, wait.ErrWaiting) {
			return fmt.Errorf("%w: %s's %s %d waits to write its slot for the App of %s: %w", waits, owner, what, row.ID, role, err)
		} else if err != nil {
			return fmt.Errorf("write %s's slot for the App of %s: %w", owner, role, err)
		}
	}
	err = slots.SlotHoldsCredential(ctx, owner, role)
	checkless := errors.Is(err, runtime.ErrAwaitsPodUpdate)
	r.supervisor.slotChecks.asked(owner, checkless && !own, r.now())
	switch {
	case err == nil || own && checkless:
		return nil
	case errors.Is(err, wait.ErrWaiting) || checkless:
		return fmt.Errorf("%w: %s's %s %d waits for its slot to hold the App of %s: %w", waits, owner, what, row.ID, role, err)
	}
	return fmt.Errorf("ask whether %s's slot holds the App of %s: %w", owner, role, err)
}

// slotCannotCheck says whether the runtime says the connected launcher of owner's slot of issue
// answers no credential check (runtime.SlotCredentialChecks): the one read ownerCheckWaitsOn makes
// too. A runtime with no such launchers, a slot with no launcher connected and a read that fails
// say no, so the write and the check go on and the check decides.
func (r *outbox) slotCannotCheck(issue string, owner claim.Token) bool {
	checks, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentialChecks)
	if !ok {
		return false
	}
	_, checking, err := checks.SlotChecksCredential(issue, waitSlot(owner, claim.RoleArchitect))
	return err == nil && !checking
}

// retroSteps is the plan rows of the one task of the run that owes issue's owner its retro
// (ownersRetroSteps: the issue's own run in its retro, or the run of its retro after the close),
// read in a read-only transaction of its own: what the role the owner's retro is done as is read
// from (record.OwnersPlaceActsAs, ownerSlotHolds). An issue the daemon does not record has none, and
// so does a run with no plan rows: the owner does such a retro as itself.
func (r *outbox) retroSteps(ctx context.Context, issue string) ([]record.PlanStep, error) {
	var steps []record.PlanStep
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil {
			return err
		}
		steps, _, err = ownersRetroSteps(ctx, tx, r.records, *stored)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the plan rows of %s's retro: %w", issue, err)
	}
	return steps, nil
}

// ownApp is whether role acts as the App of the owner's own role, the architect's, on issue
// (sameApp): the App the owner's slot holds whenever the owner does no other act.
func (r *outbox) ownApp(ctx context.Context, issue string, role claim.Role) (bool, error) {
	return r.sameApp(ctx, issue, role, claim.RoleArchitect)
}

// sameApp is whether roles a and b act as one App on issue (appauth.RoleApps.Of). A role that acts
// as no App there (appauth.ErrRoleNotDefined) shares none. A read of the issue's plan that fails is
// the error, and no answer: the row that asked is retried on its backoff, so no write-back finishes
// with no write, and no act is told, on a read that failed for a moment.
func (r *outbox) sameApp(ctx context.Context, issue string, a, b claim.Role) (bool, error) {
	if a == b {
		return true, nil
	}
	appA, err := r.appOf(ctx, issue, a)
	if err != nil || appA == "" {
		return false, err
	}
	appB, err := r.appOf(ctx, issue, b)
	return err == nil && appA == appB, err
}

// appOf is the App role acts as on issue (appauth.RoleApps.Of), and "" for a role that acts as
// none there (appauth.ErrRoleNotDefined). A read that fails is its error.
func (r *outbox) appOf(ctx context.Context, issue string, role claim.Role) (appauth.AppRole, error) {
	app, err := r.roleApps.Of(ctx, issue, role)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the App of %s on %s: %w", role, issue, err)
	}
	return app, nil
}

// slotCredential runs a supervise row slot_credential of issue, which the end of each act its
// owner did as a role of another App than its own queues: a step or a retro (workflow's
// ownerSlotCredential), and a merge forward asked of it (workflow's mergeForwardWriteBack). It is
// the write of the owner's slot back to the App of its own role. The role the slot holds now is
// runtime.SlotRole over the daemon's ActsAs (ownerActsAs), as the record stands when the row runs.
// Where its App is the owner's own (ownApp: the owner does no other act now, or one of its own
// App) the slot is written, once, for the App the runtime judges in the serialization of the slot's
// writes (runtime.SlotCredentials), the owner's own unless an act began since. Where another act
// of the owner's that needs another App runs already - a step, the owner's retro of its own
// implementation step, a merge forward asked of it - the row writes nothing: that act's row has the
// runtime write the slot, which judges its App while it runs (ownerSlotHolds, ownerSlotActs), so the
// slot is written once at that end too, and a write-back queued before that act never undoes the
// App the owner is told it holds. Notices to the owner queued after the row wait for it
// (deliverNotice). A runtime that holds no slots has nothing to write.
//
// A write-back whose attempts all fail would hold every later notice to the owner, a catch-up
// among them, for as long as the failure lasts: a render of the owner's own App the runtime cannot
// make, such as an App whose installation left the repository's owner, fails on every attempt. So
// the row makes slotWriteBackAttempts attempts at most, and the failure of its last is one no retry
// repairs (slotWriteBackDropped, permanentRefusal): the row is finished with the line that names why
// (slotWriteBackDroppedLine), and the notices queued after it go on. An attempt that ends because
// the row's context ended, as a daemon stop ends it, is no failure of the write: it is returned as
// it is, so the row runs again after the restart, whichever attempt it was. The slot then holds
// whatever App it held. Where that is a passing failure, a write that judges the slot again repairs
// it: the runtime's credential refresh at each of its ticks, which writes the App runtime.SlotRole
// answers, the write of the owner's next act of another App, or its next launch. Where the owner's
// own App cannot be rendered, as in the example above, nothing repairs it: each refresh fails the
// same render and keeps the slot's last tokens, and the owner's next launch renders the same App,
// so the slot keeps the act's App token until that token expires, and the notices the bound
// released reach an owner whose gh still acts as that App. An owner-step of the owner's own App
// still waits for the slot's gh files to hold that App (ownerSlotHolds).
func (r *outbox) slotCredential(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	err := r.writeBack(ctx, row.Issue, payload)
	if err == nil || row.Attempts+1 < slotWriteBackAttempts || ctx.Err() != nil {
		return err
	}
	return slotWriteBackDropped{attempts: row.Attempts + 1, err: err}
}

// writeBack is one attempt of a slot_credential row of issue (slotCredential).
func (r *outbox) writeBack(ctx context.Context, issue string, payload record.SuperviseRequest) error {
	slots, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentials)
	if !ok {
		return nil
	}
	role, err := runtime.SlotRole(ctx, ownerActsAs(r.pool, r.records), payload.Claim, payload.Role)
	if err != nil {
		return err
	}
	if own, err := r.ownApp(ctx, issue, role); err != nil {
		return err
	} else if !own {
		return nil
	}
	if err := slots.WriteSlotCredential(ctx, payload.Claim); err != nil {
		return fmt.Errorf("write %s's slot back to its own App: %w", payload.Claim, err)
	}
	return nil
}

// slotWriteBackAttempts is the most attempts a slot_credential row makes (slotCredential). On the
// row's backoff (record.RetryBackoff) its last comes about four minutes after its first: a short
// outage of the API server or of the store passes within it, and a failure that lasts holds the
// owner's later notices that long, not for ever.
const slotWriteBackAttempts = 10

// slotWriteBackDroppedLine is the line of a slot_credential row that finished with its slot not
// written back, its last attempt failed (slotWriteBackDropped, finishRefused).
const slotWriteBackDroppedLine = "outbox write-back of an owner's slot dropped after its last attempt; later notices to the owner no longer wait for it, and the slot holds its App until the runtime's credential refresh or the owner's next act or launch writes it, or, where the owner's own App cannot be rendered, until the act's App token expires, since each of those writes renders the same App"

// slotWriteBackDropped is the failure of the last attempt of a slot_credential row
// (slotWriteBackAttempts), which permanentRefusal reads as one no retry repairs. It wraps nothing, so
// a last attempt that was a wait is no wait either: settle finishes the row rather than retry it.
type slotWriteBackDropped struct {
	attempts int
	err      error
}

func (e slotWriteBackDropped) Error() string {
	return fmt.Sprintf("the write-back made %d attempts, and the last failed: %v", e.attempts, e.err)
}

// slotWritePending is whether the outbox still holds a write of owner's slot back to its own App
// queued before row (record.Store.SlotWritePending), read in a read-only transaction of its own.
func (r *outbox) slotWritePending(ctx context.Context, owner claim.Token, row int64) (bool, error) {
	return store.ReadOnly(ctx, r.pool, "read whether an owner's slot has a write pending",
		func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return r.records.SlotWritePending(ctx, tx, owner, row)
		})
}
