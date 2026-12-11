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
// whose run still runs (ownerStepRuns, which deliverNotice reads first and hands its run here): it
// answers nil once owner's slot holds the gh credential of the App of the role the notice's step or
// retro is done as, so the owner's gh acts as that App when the notice reaches it, and keeps it
// until the act ends. The role is read from the run the notice is of, as the daemon's ActsAs reads
// it (record.OwnerActOfRun over the plan of the run's own generation and the issue's open retro):
// a step is done as the role its kept start names, of the App its type decides for a role a plan
// defines, and the retro as the task's last step of the type implementation, the owner's own
// where it has none, so the owner's retro of its own implementation step, before its issue's close
// or after it, acts as the App that opened the pull request, the one App GitHub lets resolve its
// review threads. A run no act of another App reads is done as the owner's own role.
//
// That App is not held for the whole step: while a merge forward asked of the owner is open, which
// can be asked later in the step or the retro, the slot holds the implement App, and the owner's gh
// acts as the implementer during the step until that ask ends (ownerSlotRole). A step or a retro
// of another App waits through it as a notice held for its architect (errNoticeWaits), with no
// write and no ask of the runtime: the owner's review step and its acceptance are not told while
// its gh acts as the pull request's author, whose approval GitHub refuses, and each is told once
// the merge forward ended and the slot holds its App again.
//
// A step whose App is the App of the owner's own role (ownApp: the review App, which the owner's
// acceptance and the retro it does as itself act as, and a step of each role whose App it is, the
// planner, the tester and the reviewer among them) needs no write: the owner's slot holds that App
// whenever the owner does no other act, and the end of any other act writes it back before the next
// notice to the owner publishes (record.Store.SlotWritePending). Each step is told once the slot's
// gh files hold its App (ownerSlotAs, slotHoldsApp). The role the act is done as and the role the
// slot acts as now (ownerSlotRoleTx) are read in one snapshot.
func (r *outbox) ownerSlotHolds(ctx context.Context, row record.OutboxRow, run record.Run, owner claim.Token) error {
	role, slot := claim.RoleArchitect, claim.RoleArchitect
	var slotErr error
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		retro, err := r.records.OpenRetroOfIssue(ctx, tx, row.Issue)
		if err != nil {
			return err
		}
		acts, found, err := ownerRunRoleTx(ctx, tx, r.records, *issue, owner, run, retro)
		if err != nil {
			return err
		}
		if found {
			role = acts
		}
		// The role the slot acts as now, read in this snapshot as the daemon's ActsAs reads it
		// (ownerSlotRole, runtime.SlotRole), with ActsAs's own error (runtime.Acting).
		acting, held, err := ownerSlotRoleTx(ctx, tx, r.records, *issue, owner)
		if err != nil {
			slotErr = fmt.Errorf("the App role of %s's slot: %w", owner, err)
			return slotErr
		}
		if held {
			slot = acting
		}
		return nil
	})
	if slotErr != nil {
		return slotErr
	}
	if err != nil {
		return fmt.Errorf("read the role %s's owner-step %d of %s is done as: %w", owner, row.ID, row.Issue, err)
	}
	return r.ownerSlotAs(ctx, row, owner, role, slot, "owner-step")
}

// ownerSlotFor is the one gate of an act told to owner, an issue's own architect, as role: an
// owner-step (ownerSlotHolds, which reads the slot's role itself) and a merge-forward message that
// asks an act (merge_forward.go). It answers nil once the role the owner's slot acts as now
// (runtime.SlotRole over the daemon's ActsAs, ownerActsAs: the role of the act ownerSlotRole reads,
// the owner's own where it does no act of another role) shares role's App (sameApp) and the slot's
// gh files hold that App (slotHoldsApp). While the slot acts as an App of another role, the act
// waits, with no write and no ask of the runtime: the row is held on its backoff, wrapped in
// errNoticeWaits, and what names the row in it.
func (r *outbox) ownerSlotFor(ctx context.Context, row record.OutboxRow, owner claim.Token, role claim.Role, what string) error {
	slot, err := runtime.SlotRole(ctx, ownerActsAs(r.pool, r.records), owner, claim.RoleArchitect)
	if err != nil {
		return err
	}
	return r.ownerSlotAs(ctx, row, owner, role, slot, what)
}

// ownerSlotAs is ownerSlotFor once the role the owner's slot acts as now is read: slot.
func (r *outbox) ownerSlotAs(ctx context.Context, row record.OutboxRow, owner claim.Token, role, slot claim.Role, what string) error {
	if same, err := r.sameApp(ctx, row.Issue, slot, role); err != nil {
		return err
	} else if !same {
		return fmt.Errorf("%w: %s's %s %d of %s waits for its slot to act as %s, and it acts as %s", errNoticeWaits, owner, what, row.ID, row.Issue, role, slot)
	}
	return r.slotHoldsApp(ctx, row, owner, role, slot, what)
}

// slotHoldsApp answers nil once owner's slot's gh files hold the credential of the App of role,
// for the act that row tells owner of, so the owner's gh acts as that App when the act reaches it.
// The runtime brings the slot for a role of another App than the owner's own (ownApp) to the App it
// judges for the slot itself, in the serialization of the slot's writes, which is role's unless the
// act ended since the record was read here (runtime.SlotCredentials.WriteSlotCredential), and for
// every role it is asked whether the slot's gh files hold role's App (SlotHoldsCredential), so the
// kubelet's sync of a write-back is waited for too. A write while a launch into the slot is in
// flight waits in the runtime for that launch's own end, and where the row's context ends first it
// is a wait (wait.ErrWaiting). A wait holds the row on its backoff, wrapped in errNoticeWaits, and
// what names the row in it. Any other failure is
// the row's error. A runtime that holds no slots writes none and holds nothing.
//
// A pod whose launcher cannot say (runtime.ErrAwaitsPodUpdate), a launcher of an image before the
// credential check, holds nothing for the owner's own App, which the slot of a pod built before the
// slot's write held from its launch. For an App of another role it holds the row the same way as a
// wait, and records the wait on the live pod the runtime names for the owner's slot at that ask
// (supervisor.slotChecks, waitPod). A named live pod is held from idle release, and the update
// walk opens its round for the wait (ownerCheckDrift, runtime.DriftCredentialCheck).
// Where the runtime names no pod, the row still waits, but no pod-specific wait is recorded.
// A replacement launcher can answer the check and release the act. Every other check answer ends the
// wait it records.
func (r *outbox) slotHoldsApp(ctx context.Context, row record.OutboxRow, owner claim.Token, role, slot claim.Role, what string) error {
	slots, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentials)
	if !ok {
		return nil
	}
	// Where the slot acts as the owner's own role, role shares its App (ownerSlotAs's sameApp), so
	// role's App is the owner's own with no read of the plan.
	own := slot == claim.RoleArchitect
	var err error
	if !own {
		if own, err = r.ownApp(ctx, row.Issue, role); err != nil {
			return err
		}
	}
	if !own {
		if err := slots.WriteSlotCredential(ctx, owner); errors.Is(err, wait.ErrWaiting) {
			return fmt.Errorf("%w: %s's %s %d waits to write its slot for the App of %s: %w", errNoticeWaits, owner, what, row.ID, role, err)
		} else if err != nil {
			return fmt.Errorf("write %s's slot for the App of %s: %w", owner, role, err)
		}
	}
	err = slots.SlotHoldsCredential(ctx, owner, role)
	checkless := errors.Is(err, runtime.ErrAwaitsPodUpdate)
	pod := ""
	if checkless && !own {
		pod = waitPod(r.supervisor.deps.Runtime, owner)
	}
	if pod != "" {
		r.supervisor.slotChecks.asked(owner, pod, r.now())
	} else {
		r.supervisor.slotChecks.answered(owner)
	}
	switch {
	case err == nil || own && checkless:
		return nil
	case errors.Is(err, wait.ErrWaiting) || checkless:
		return fmt.Errorf("%w: %s's %s %d waits for its slot to hold the App of %s: %w", errNoticeWaits, owner, what, row.ID, role, err)
	}
	return fmt.Errorf("ask whether %s's slot holds the App of %s: %w", owner, role, err)
}

// ownApp is whether role acts as the App of the owner's own role, the architect's, on issue
// (sameApp): the App the owner's slot holds whenever the owner does no other act.
func (r *outbox) ownApp(ctx context.Context, issue string, role claim.Role) (bool, error) {
	return r.sameApp(ctx, issue, role, claim.RoleArchitect)
}

// sameApp is whether roles a and b act as one App on issue (appOf). A role that acts as no App
// there (appauth.ErrRoleNotDefined) shares none. A read of the issue's plan that fails is the
// error, and no answer: the row that asked is retried on its backoff, so no write-back finishes
// with no write, and no act is told, on a read that failed for a moment.
func (r *outbox) sameApp(ctx context.Context, issue string, a, b claim.Role) (bool, error) {
	if a == b {
		return true, nil
	}
	first, err := r.appOf(ctx, issue, a)
	if err != nil || first == "" {
		return false, err
	}
	second, err := r.appOf(ctx, issue, b)
	return err == nil && first == second, err
}

// appOf is the App role acts as on issue, and "" for a role that acts as none there
// (appauth.ErrRoleNotDefined). It reads the boot's one reader of a claim's App, the workflow
// runtime's (workflowRuntime.appOf over run's claimApps), which attach lends the outbox; a runner a
// test builds by hand with none reads Legion's roles and no deployment or plan
// (appauth.RoleApps{}). A read that fails is its error.
func (r *outbox) appOf(ctx context.Context, issue string, role claim.Role) (appauth.AppRole, error) {
	read := r.roleApp
	if read == nil {
		read = appauth.RoleApps{}.Of
	}
	app, err := read(ctx, issue, role)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the App of %s on %s: %w", role, issue, err)
	}
	return app, nil
}

// slotWriteBackAttempts is the most attempts a slot_credential row makes (slotCredential). On the
// row's backoff (record.RetryBackoff) its last comes about four minutes after its first: a short
// outage of the API server or of the store passes within it, and a failure that lasts holds the
// owner's later notices that long, not for ever.
const slotWriteBackAttempts = 10

// slotWriteBackDroppedLine is the line of a slot_credential row that finished with its slot not
// written back, its last attempt failed (slotWriteBackDropped, permanentRefusal).
const slotWriteBackDroppedLine = "outbox write-back of an owner's slot dropped after its last attempt; later notices no longer wait for it; the slot keeps the act's App until a refresh, the owner's next act or a launch"

// slotWriteBackDropped is the failure of the last attempt of a slot_credential row
// (slotWriteBackAttempts), which permanentRefusal reads as one no retry repairs. It wraps nothing,
// so a last attempt that was a wait is no wait either: the row is finished rather than retried.
type slotWriteBackDropped struct {
	attempts int
	err      error
}

func (e slotWriteBackDropped) Error() string {
	return fmt.Sprintf("the owner's slot write-back failed after %d attempts: %v", e.attempts, e.err)
}

// slotCredential runs a supervise row slot_credential of issue, which the end of each act its
// owner did as a role of another App than its own queues: a step or a retro (workflow's
// ownerSlotCredential), and a merge forward asked of it. It is the write of the owner's slot back
// to the App of its own role (writeBack). A write-back whose attempts all fail would hold every
// later notice to the owner, a catch-up among them, for as long as the failure lasts: a render of
// the owner's own App the runtime cannot make fails on every attempt. So the row makes
// slotWriteBackAttempts attempts at most, and the failure of its last is one no retry repairs
// (slotWriteBackDropped, permanentRefusal): the row is finished with the line that names why, and
// the notices queued after it go on. An attempt that ends because the row's context ended, as a
// daemon stop ends it, is no failure of the write: it is returned as it is, so the row runs again
// after the restart, whichever attempt it was.
func (r *outbox) slotCredential(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	err := r.writeBack(ctx, row.Issue, payload)
	if err != nil && ctx.Err() == nil && row.Attempts+1 >= slotWriteBackAttempts {
		r.log.Error(slotWriteBackDroppedLine, "issue", row.Issue, "claim", payload.Claim, "row", row.ID, "error", err)
		return slotWriteBackDropped{attempts: row.Attempts + 1, err: err}
	}
	return err
}

// writeBack is one attempt of a slot_credential row of issue (slotCredential). The role the slot
// holds now is runtime.SlotRole over the daemon's ActsAs (ownerActsAs), as the record stands when
// the row runs. Where its App is the owner's own (ownApp: the owner does no other act now, or one
// of its own App) the slot is written, once, for the App the runtime judges in the serialization of
// the slot's writes (runtime.SlotCredentials), the owner's own unless an act began since. Where
// another act of the owner's that needs another App runs already - a step, the owner's retro of its
// own implementation step, a merge forward asked of it - the row writes nothing: that act's row has
// the runtime write the slot, which judges its App while it runs (ownerSlotHolds, ownerSlotFor), so
// a write-back queued before that act never undoes the App the owner is told it holds. A runtime
// that holds no slots has nothing to write. Its one path (supervise, slotCredential) refuses a row
// before it reaches here where the outbox has no supervisor.
func (r *outbox) writeBack(ctx context.Context, issue string, payload record.SuperviseRequest) error {
	slots, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentials)
	if !ok {
		return nil
	}
	role, err := runtime.SlotRole(ctx, ownerActsAs(r.pool, r.records), payload.Claim, payload.Role)
	if err != nil {
		return err
	}
	own, err := r.ownApp(ctx, issue, role)
	if err != nil || !own {
		return err
	}
	if err := slots.WriteSlotCredential(ctx, payload.Claim); err != nil {
		return fmt.Errorf("write %s's slot back to its own App: %w", payload.Claim, err)
	}
	return nil
}
