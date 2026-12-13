package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// keptRoleMessageHoldBound is how long a message the daemon publishes with keep to a role and no
// source session (keptRoleMessage) waits for a session to hold its role, counted from the later of
// its row's making and the role's last ready (keptRoleMessageEnded): the hour the Envoy listener
// kept such a message for (its keep window, roleKeepWindow in
// packages/envoy/cmd/listener/role_keep.go) before it refused to keep a publish that names no
// source session. So a session of the role that comes within the hour gets the message, as it got
// the kept copy, and one that comes later does not, as it did not.
const keptRoleMessageHoldBound = time.Hour

// keptRoleMessage is one row that publishes with keep to the role of its issue and names no source
// session, as its executor words it. publishKeptToRole runs the one flow every such executor
// takes; the executors differ only in the claim they publish to, in these words and in what they
// do with the row's end (keptRoleMessageUndelivered).
type keptRoleMessage struct {
	// what names the kind in the end's error: "the hook prompt".
	what string
	// subject names this message in the row's waits and errors and in the wake it asks for: "the
	// review hook's prompt for LEGION-208", "the end of LEGION-208's testing phase".
	subject string
	// who names the role in the end's clauses: "the implementer", "the role".
	who string
	// after names the moment the message's hour runs from: "the hook fired", "the phase ended".
	after string
	// took names the message in the hour's clause: "it", "the message".
	took    string
	role    claim.Role
	message string
	// kept is the Info line logged, with fields, when a listener keeps the message for the role's
	// next holder.
	kept   string
	fields []any
	sessionHold bool
	origin phase.Phase
}

// keptRoleMessageUndelivered is a kept role message's row ending undelivered
// (keptRoleMessageEnded): why is the clause that says why no session of its role will be handed
// it, which each executor words its end with. An executor that tells the issue finishes its row as
// a failure no retry repairs (permanentRefusal), with a message on the issue that carries why
// (finishRefused); one that tells nobody logs it and ends its row.
type keptRoleMessageUndelivered struct {
	what  string
	why   string
	cause error
}

func (e *keptRoleMessageUndelivered) Error() string {
	return e.what + " is not delivered, because " + e.why + ": " + e.cause.Error()
}

func (e *keptRoleMessageUndelivered) Unwrap() error { return e.cause }

// errKeptRoleMessagePastItsHour and errKeptRoleMessageRoleNotComing are the causes
// keptRoleMessageEnded gives a message it ends before any attempt to publish it. A message past
// its hour carries pastItsHour, worded with the executor's moment, which is
// errKeptRoleMessagePastItsHour (errors.Is).
var (
	errKeptRoleMessagePastItsHour   = errors.New("the message's hour has passed")
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed or was retired")
)

// pastItsHour is the cause of a kept role message whose hour has passed, after naming the moment
// the hour ran from: "the hour after the hook fired has passed".
type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

// keptRoleMessageEnded is the end of a kept role message's row that no attempt to publish it can
// change, and nil while the message may still be delivered, read from wake, the claim's one read
// of this attempt (claimWakeOf). publishKeptToRole runs it at the top of every attempt, before
// anything wakes the role or publishes. Two ends:
//   - A role whose claim has failed or was retired gets no session that holds the role again.
//   - A message whose hour has passed: keptRoleMessageHoldBound from the later of the row's making
//     and the role's last ready (supervise.Claim.LastReady). So the hour a woken session has is its
//     own, as the kept copy's was counted from its publish. While a wake of the role is coming
//     (wakeComing), the row waits for the woken session, as the architect's ruling has it: the row
//     waits while the role is being woken, and the hour does not end it then.
//
// So a session that held the role all along is not handed a message past its hour, and a failed
// or retired role is never published to.
func (r *outbox) keptRoleMessageEnded(ctx context.Context, row record.OutboxRow, wake claimWake, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	start := row.CreatedAt
	if wake.machine != nil {
		if supervise.FailedOrRetired(wake.view.State) {
			return &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageRoleNotComing,
				why: fmt.Sprintf("%s's claim is %s, so no session of it will hold the role again", m.who, wake.view.State)}, nil
		}
		coming, err := r.wakeComing(ctx, row.Issue, wake)
		if err != nil || coming {
			return nil, err
		}
		if wake.view.LastReady.After(start) {
			start = wake.view.LastReady
		}
	}
	if r.now().Sub(start) >= keptRoleMessageHoldBound {
		return &keptRoleMessageUndelivered{what: m.what, cause: pastItsHour{after: m.after},
			why: fmt.Sprintf("the hour after %s passed and no session of %s took %s", m.after, m.who, m.took)}, nil
	}
	return nil, nil
}

// Session-bound hooks have one keeper, the row, rather than a second copy whose listener hour
// could expire while the same session is being recovered. Phase-ended and cap prompts stay bounded.
func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil { return nil, err }
	var owed int64
	if m.sessionHold {
		if owed, err = r.heldMessageOwed(ctx, row, wake.view); err != nil { return nil, err }
	}
	sessionBound := m.sessionHold && keepsItsSession(wake.view)
	if sessionBound && row.HeldSession == "" && owed == 0 {
		_, sessionBound, err = r.heldStepOf(ctx, row, token, wake.view, m.origin)
		if err != nil { return nil, err }
	}
	publish := func() error {
		if !sessionBound && owed == 0 {
			if ended, err := r.keptRoleMessageEnded(ctx, row, wake, m); err != nil { return err } else if ended != nil { return ended }
		}
		if waits, turn, err := r.deliveryWake(ctx, token, wake, m.subject, row.HeldByPause); err != nil {
			return err
		} else if !turn.IsZero() {
			return r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s", m.subject, m.role, turn.UTC().Format(time.RFC3339)))
		} else if waits {
			return wait.Errorf("%s waits for its %s's released pod to come back", m.subject, m.role)
		}
		if sessionBound || owed != 0 {
			return r.publish(ctx, notify.RoleTopicPrefix+string(token), m.message, m.message, record.OutboxKey(row.ID))
		}
		keeps, err := r.publishKept(ctx, notify.RoleTopicPrefix+string(token), m.message, m.message, record.OutboxKey(row.ID))
		if err == nil && keeps { r.log.Info(m.kept, m.fields...) }
		if errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrHolderUnresponsive) {
			return wait.Errorf("%s waits for a session to hold its %s's role: %w", m.subject, m.role, err)
		}
		return err
	}
	if m.sessionHold {
		err = r.heldDelivery(ctx, row, token, "hook prompt", owed != 0, m.origin, publish, func(err error) {
			r.log.Info("outbox hook prompt finished undelivered: its session hold ended or no eligible session keeps the role", append(m.fields, "error", err)...)
		})
	} else {
		err = publish()
	}
	var ended *keptRoleMessageUndelivered
	if errors.As(err, &ended) { return ended, nil }
	if err != nil { return nil, fmt.Errorf("publish %s to its %s: %w", m.subject, m.role, err) }
	return nil, nil
}

type heldBinding struct {
	session string
	step json.RawMessage
}
func (h heldBinding) Error() string { return "the row waits for its claim's session " + h.session }

type heldStep struct {
	Generation uint64 `json:"generation"`
	Task string `json:"task"`
	Kind string `json:"kind"`
	Position int `json:"position"`
	Phase phase.Phase `json:"phase"`
	Entry int64 `json:"entry"`
}

func (r *outbox) heldStepOf(ctx context.Context, row record.OutboxRow, token claim.Token, held supervise.ClaimView, origin phase.Phase) (heldStep, bool, error) {
	if held.Role == claim.RoleArchitect { return heldStep{}, true, nil }
	issue, err := r.issue(ctx, row.Issue)
	if err != nil { return heldStep{}, false, err }
	slot, ok := token.Slot()
	if !ok { return heldStep{}, false, nil }
	step, ok := issue.StepOfClaimAgent(slot)
	if !ok || step.Role != held.Role { return heldStep{}, false, nil }
	if origin != "" && step.Phase != origin && !(held.Role == claim.RoleImplementer && origin == phase.Implementing && step.Phase == phase.Retro) { return heldStep{}, false, nil }
	entry, err := r.phaseRow(ctx, row.Issue, step.Role)
	if err != nil { return heldStep{}, false, err }
	if entry.Claim != "" && entry.Claim != token || entry.StepTask != "" && entry.StepTask != step.Task { return heldStep{}, false, nil }
	// Before its first hold, an older row must not acquire a later task just because that task
	// reuses the same slot and role.
	if row.HeldSession == "" && !row.CreatedAt.IsZero() && entry.EntryRaisedAt.After(row.CreatedAt) { return heldStep{}, false, nil }
	return heldStep{Generation:issue.Generation, Task:step.Task, Kind:step.Place.Kind, Position:step.Place.Position, Phase:step.Phase, Entry:entry.Entry}, true, nil
}

func sameHeldStep(before, after heldStep, role claim.Role) bool {
	if before.Generation != after.Generation || before.Task != after.Task { return false }
	if role == claim.RoleImplementer && (before.Phase == phase.Implementing || before.Phase == phase.Retro) && (after.Phase == phase.Implementing || after.Phase == phase.Retro) && before.Phase != after.Phase { return true }
	return before.Kind == after.Kind && before.Position == after.Position && before.Phase == after.Phase && before.Entry == after.Entry
}

func (r *outbox) holdEnded(ctx context.Context, row record.OutboxRow, token claim.Token, what string, origin phase.Phase) (bool, error) {
	if row.HeldSession == "" { return false, nil }
	var held supervise.ClaimView
	if r.supervisor != nil { held = r.supervisedClaim(token) }
	if !keepsItsSession(held) || held.Session != row.HeldSession {
		r.log.Info("outbox "+what+" finished undelivered: its held session ended", "row", row.ID, "claim", token, "session", row.HeldSession)
		return true, nil
	}
	step, eligible, err := r.heldStepOf(ctx, row, token, held, origin)
	if err != nil { return false, err }
	if eligible && held.Role != claim.RoleArchitect {
		var original heldStep
		if err := json.Unmarshal(row.HeldStep, &original); err != nil { return false, fmt.Errorf("read row %d's held step: %w", row.ID, err) }
		eligible = sameHeldStep(original, step, held.Role)
	}
	if !eligible { r.log.Info("outbox "+what+" finished undelivered: its original step ended", "row", row.ID, "claim", token) }
	return !eligible, nil
}

func (r *outbox) heldForItsSession(ctx context.Context, row record.OutboxRow, token claim.Token, what string, origin phase.Phase) error {
	if r.supervisor == nil { return nil }
	held := r.supervisedClaim(token)
	if !keepsItsSession(held) { return nil }
	step, eligible, err := r.heldStepOf(ctx, row, token, held, origin)
	if err != nil || !eligible { return err }
	var raw json.RawMessage
	if held.Role != claim.RoleArchitect {
		raw, err = json.Marshal(step)
		if err != nil { return err }
	}
	return wait.Errorf("%s's %s for %s waits for its recorded session: %w", row.Issue, what, token, heldBinding{session:held.Session, step:raw})
}

func (r *outbox) heldDelivery(ctx context.Context, row record.OutboxRow, token claim.Token, what string, owed bool, origin phase.Phase, publish func() error, undelivered func(error)) error {
	if !owed {
		if ended, err := r.holdEnded(ctx, row, token, what, origin); err != nil || ended { return err }
	}
	if r.storedForItsSession(row, token, what) { return nil }
	generation := r.readyGeneration(token)
	err := publish()
	var routine routineWaiting
	if errors.Is(err, wait.ErrWaiting) { return err }
	if errors.As(err, &routine) { return err }
	var refusal claim.Refusal
	if errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrHolderUnresponsive) {
		if !errors.As(err, &refusal) {
			if owed { return routineWaiting{err:wait.Errorf("%s's %s is still owed by its project's pause: %w", row.Issue, what, err)} }
			if held := r.heldForItsSession(ctx, row, token, what, origin); held != nil { return held }
			if errors.Is(err, notify.ErrHolderUnresponsive) { return wait.Errorf("%s's %s waits for its unresponsive holder: %w", row.Issue, what, err) }
		}
		undelivered(err)
		return nil
	}
	if err != nil { return storedAnswer(generation, err) }
	return nil
}

type storedCopy struct { holder string; generation uint64; err error }
func (e storedCopy) Error() string { return e.err.Error() }
func (e storedCopy) Unwrap() error { return e.err }
func storedAnswer(generation uint64, err error) error {
	var notDelivered notify.ErrNotDelivered
	if errors.As(err, &notDelivered) && notDelivered.Reason == notify.ReasonReceiptTimeout && notDelivered.Holder != "" { return storedCopy{holder:notDelivered.Holder, generation:generation, err:err} }
	return err
}
func (r *outbox) readyGeneration(token claim.Token) uint64 {
	if r.supervisor == nil { return 0 }
	held := r.supervisedClaim(token)
	if supervise.SaidReady(held.State) || held.Generation == 0 { return held.Generation }
	return held.Generation - 1
}
func (r *outbox) storedForItsSession(row record.OutboxRow, token claim.Token, what string) bool {
	if row.StoredFor == "" || r.supervisor == nil { return false }
	held := r.supervisedClaim(token)
	if held.Session != row.StoredFor || held.Generation <= row.StoredGeneration || !supervise.SaidReady(held.State) || !holdsRole(held) { return false }
	r.log.Info("outbox "+what+" finished: the listener stored it for the session that holds its role again", "row", row.ID, "claim", token, "session", held.Session, "storedUnder", row.StoredGeneration, "generation", held.Generation)
	return true
}
func keepsItsSession(held supervise.ClaimView) bool { return held.Session != "" && holdsEpisode(held.State) && holdsRole(held) }
