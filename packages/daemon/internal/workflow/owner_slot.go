package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// actsAsOwnApp is whether role acts as the App of the owner's own role, the architect's review
// App, by the one role-to-App rule (appauth.AppRoleFor), asked with no deployment and no plan: it
// names the App of a name of Legion's whatever the deployment's settings or a plan say, and
// answers any other name ErrRoleNotDefined, which is false here. Such a role is one a plan or the
// deployment defines, whose App the daemon reads, so its end queues the write-back, and the
// runtime rewrites nothing where the slot holds that App already (runtime.SlotCredentials).
func actsAsOwnApp(role claim.Role) bool {
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	return err == nil && app == appauth.Review
}

// restoreEndedOwner restores the owner's slot at the end of run, the actual stored run whose end
// was just recorded in the fact's transaction (endRun), including a run no longer on the current
// walk. The run's worker must be the architect; its kept work role decides whether it acted as
// another App (actsAsOwnApp). A retro with no implementation step reports as the implementer but
// acts as no implementation App, so that case reads the plan of the run's owning generation and
// treats its role as the architect's. An end of work whose App is the owner's own queues no
// write-back; every other owner end calls ownerSlotCredential with the run's recorded claim.
func (e *Engine) restoreEndedOwner(ctx context.Context, tx pgx.Tx, run record.Run) error {
	if run.Role != claim.RoleArchitect {
		return nil
	}
	role := claim.Role(run.Kept.Role)
	if role == "" {
		// The release before owner steps kept no work role for its owner's acceptance.
		// That run used the architect's own App and has no temporary App to restore.
		role = run.Role
	}
	if run.Ref.Kind() == record.PlaceRetro && run.Kept.Type == "" && role == claim.RoleImplementer {
		// A no-implementation owner's retro uses the ordinary retro report role,
		// but no temporary implementation App.
		stored, err := e.store.Plan(ctx, tx, run.Ref.Issue(), run.Ref.Generation())
		if err != nil {
			return err
		}
		if stored != nil {
			if _, found := record.StepOfPlace(stored.Steps[run.Ref.Task().String()], record.TaskPlace{Kind: record.PlaceRetro}); !found {
				role = claim.RoleArchitect
			}
		}
	}
	if actsAsOwnApp(role) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, run.Ref.Issue())
	if err != nil || issue == nil {
		return err
	}
	return e.ownerSlotCredential(ctx, tx, *issue, run.Claim)
}

// ownerSlotCredential queues, where agent is the issue's own owner (record.OwnerClaim), the
// supervise slot_credential that writes the owner's slot back to its own role's App
// (record.OwnerSlotWriteBack, internal/daemon's slotCredential). While the owner does a step, the
// retro of its own implementation step, or a merge forward, its slot holds the App of the role
// the act is done as. Its end queues the write-back rather than leave the slot to the next
// refresh. The runtime decides the App again at the write, so another act that runs by then
// keeps its App, and the next notice waits for that write. Any other agent's slot never held
// another App through this owner path, and an issue whose key makes no claim token has no slot.
func (e *Engine) ownerSlotCredential(ctx context.Context, tx pgx.Tx, issue record.Issue, agent claim.Token) error {
	owner, err := record.OwnerClaim(issue)
	if err != nil || owner != agent {
		return err
	}
	row, ok := record.OwnerSlotWriteBack(issue)
	if !ok {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, row)
}
