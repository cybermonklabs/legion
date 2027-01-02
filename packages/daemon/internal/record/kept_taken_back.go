package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// KeptTakenBackToldSource marks each decision and approval that a told catch-up named, once its architect is
// told that a person took it back or the ask opened again.
const KeptTakenBackToldSource = "kept-taken-back-told"

// keptToldToSource records each decision and approval that a told catch-up named and that still stood when the
// daemon checked it after the telling, with the architect who received it. A take-back that comes later finds
// that architect here, as Dispatch tells a take-back only to the sessions that it told the answer to.
const keptToldToSource = "kept-told-to"

// KeptSendingSource marks, under its key, a catch-up that names kept decisions or an approval before its
// publish. An answer to the publish that the daemon did not record can hide a session that received it, so a
// daemon that finds the mark and no told mark publishes the same catch-up again under its key: the side answers
// the repeat from the copy it keeps and names the session that received it (replaceCatchUpAfterTakeBack).
const KeptSendingSource = "kept-sending"

// keptToldSessionSource records the session that received a told catch-up, under its key, in the write that marks
// it told. A take-back that comes later goes to that session, whichever session holds the architect's role by then.
const keptToldSessionSource = "kept-told-session"

type keptToldTo struct {
	Subject   string        `json:"subject"`
	Key       string        `json:"key"`
	Root      string        `json:"root"`
	Architect string        `json:"architect"`
	Session   string        `json:"session,omitempty"`
	Decision  *DecisionMark `json:"decision,omitempty"`
	Approval  *KeptApproval `json:"approval,omitempty"`
}

// MarkKeptToldTo marks the catch-up under key told, as MarkKeptTold does, and records in the same write the session
// that received it, where the side named one. The first session recorded for key stands.
func MarkKeptToldTo(ctx context.Context, tx pgx.Tx, store Store, key, session string) error {
	if err := MarkKeptTold(ctx, tx, store, key); err != nil || session == "" {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
		select $1, jsonb_build_object('key', $2::text, 'session', $3::text)::text
		where not exists (select 1 from processed_events where source = $1 and event_id::jsonb->>'key' = $2)
		on conflict do nothing`, keptToldSessionSource, key, session); err != nil {
		return fmt.Errorf("record the session that received the catch-up under %s: %w", key, err)
	}
	return nil
}

// KeptToldSession answers the session that received the told catch-up under key, or an empty session where the
// side named none or a daemon that recorded none told it.
func KeptToldSession(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var session string
	err := tx.QueryRow(ctx, `select event_id::jsonb->>'session' from processed_events
		where source = $1 and event_id::jsonb->>'key' = $2 order by event_id limit 1`, keptToldSessionSource, key).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the session that received the catch-up under %s: %w", key, err)
	}
	return session, nil
}

// ForgetKeptSending deletes the mark of KeptSendingSource under key, once the answer to the catch-up's publish says
// that no session received it.
func ForgetKeptSending(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`, KeptSendingSource, key); err != nil {
		return fmt.Errorf("forget that the catch-up under %s was sent: %w", key, err)
	}
	return nil
}

// DecisionTakeBackSubject names the told decisions on the ask of ref for TellTakenBack.
func DecisionTakeBackSubject(ref string) string {
	return "decision " + ref
}

// ApprovalTakeBackSubject names the told approvals that the answer on document gave, for TellTakenBack.
func ApprovalTakeBackSubject(document string) string {
	return "approval " + document
}

// TellTakenBackOfCatchUp tells architect, in a role message on root, each decision and the approval that the
// told and read catch-up of root under key named and that a person took back since, once each. The message goes
// to session, the session that received the catch-up, where the daemon recorded one. It records what still stands
// as told to architect and session, so that TellTakenBack tells a take-back that comes later. It answers what it
// told.
func TellTakenBackOfCatchUp(ctx context.Context, tx pgx.Tx, store Store, root, key, architect, session string, kept KeptDecisions,
	now time.Time) (KeptDecisions, error) {
	return TellTakenBackOfCatchUpWithGateApprovals(ctx, tx, store, root, key, architect, session, kept, nil, now)
}

// TellTakenBackOfCatchUpWithGateApprovals records both owed decisions and approvals printed in a gate summary.
func TellTakenBackOfCatchUpWithGateApprovals(ctx context.Context, tx pgx.Tx, store Store, root, key, architect, session string,
	kept KeptDecisions, approvals []KeptApproval, now time.Time) (KeptDecisions, error) {
	named := make([]keptToldTo, 0, len(kept.Decisions)+1)
	for _, mark := range kept.Decisions {
		subject := DecisionTakeBackSubject(mark.Ref)
		if mark.Decision == DecisionDesignApproved && mark.Artifact != "" {
			subject = ApprovalTakeBackSubject(mark.Artifact)
		}
		named = append(named, keptToldTo{Subject: subject, Key: key, Root: root, Architect: architect,
			Session: session, Decision: &mark})
	}
	if kept.Approved > 0 {
		approval := kept.KeptApproval
		named = append(named, keptToldTo{Subject: ApprovalTakeBackSubject(approval.Artifact), Key: key, Root: root, Architect: architect,
			Session: session, Approval: &approval})
	}
	namedKept := len(named)
	for _, approval := range approvals {
		if approval.Approved > 0 && approval.Artifact != "" {
			named = append(named, keptToldTo{Subject: ApprovalTakeBackSubject(approval.Artifact), Key: key,
				Root: root, Architect: architect, Session: session, Approval: &approval})
		}
	}
	subjects := make([]string, 0, len(named))
	for _, told := range named {
		subjects = append(subjects, told.Subject)
	}
	if err := lockTakeBackSubjects(ctx, tx, subjects); err != nil {
		return KeptDecisions{}, err
	}
	var opened KeptDecisions
	for i, told := range named {
		fresh, err := told.tellOnce(ctx, tx, store)
		if err != nil {
			return KeptDecisions{}, err
		}
		if fresh {
			if i < namedKept {
				opened = told.add(opened)
			} else if err := enqueueTakenBack(ctx, tx, store, root, architect, session, told.add(KeptDecisions{}), now); err != nil {
				return KeptDecisions{}, err
			}
			continue
		}
		record, err := json.Marshal(told)
		if err != nil {
			return KeptDecisions{}, err
		}
		if _, err := store.MarkProcessed(ctx, tx, keptToldToSource, string(record)); err != nil {
			return KeptDecisions{}, err
		}
	}
	return opened, enqueueTakenBack(ctx, tx, store, root, architect, session, opened, now)
}

// TellTakenBack tells the architect of each told catch-up that named the decision or approval of subject, and that
// a person took back since, that it no longer stands, once each: the session that received the catch-up, where the
// daemon recorded one. A catch-up that nobody read tells nothing: what it named is owed again, and the catch-up that
// owes it reads it afresh.
func TellTakenBack(ctx context.Context, tx pgx.Tx, store Store, subject string, now time.Time) error {
	if err := lockTakeBackSubjects(ctx, tx, []string{subject}); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id::jsonb->>'subject' = $2
		order by event_id`, keptToldToSource, subject)
	if err != nil {
		return fmt.Errorf("read the catch-ups that told %s: %w", subject, err)
	}
	records, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the catch-ups that told %s: %w", subject, err)
	}
	type recipient struct{ root, architect, session string }
	var order []recipient
	owed := map[recipient]KeptDecisions{}
	for _, record := range records {
		var told keptToldTo
		if err := json.Unmarshal([]byte(record), &told); err != nil {
			return fmt.Errorf("read the catch-up that told %s: %w", subject, err)
		}
		if unread, err := store.Processed(ctx, tx, KeptUnreadSource, told.Key); err != nil || unread {
			if err != nil {
				return err
			}
			continue
		}
		fresh, err := told.tellOnce(ctx, tx, store)
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		to := recipient{told.Root, told.Architect, told.Session}
		if _, seen := owed[to]; !seen {
			order = append(order, to)
		}
		owed[to] = told.add(owed[to])
	}
	for _, to := range order {
		if err := enqueueTakenBack(ctx, tx, store, to.root, to.architect, to.session, owed[to], now); err != nil {
			return err
		}
	}
	return nil
}

// TakenBackMessage is the role message that tells an architect that decisions and an approval its catch-up named
// no longer stand.
func TakenBackMessage(opened []DecisionMark, approval KeptApproval) string {
	named := make([]string, 0, len(opened))
	for _, mark := range opened {
		named = append(named, fmt.Sprintf("%s (%s by %s)", mark.Ref, mark.Decision, mark.Actor))
	}
	var parts []string
	switch len(opened) {
	case 0:
	case 1:
		parts = append(parts, fmt.Sprintf("A decision that your catch-up names no longer stands: %s. A person took the answer back, or the ask opened again. "+
			"Do not act on that decision. Read the ask before you continue.", named[0]))
	default:
		parts = append(parts, fmt.Sprintf("Decisions that your catch-up names no longer stand: %s. For each, a person took the answer back, or the ask opened again. "+
			"Do not act on those decisions. Read each ask before you continue.", strings.Join(named, "; ")))
	}
	if approval.Approved > 0 {
		parts = append(parts, fmt.Sprintf("The approval that your catch-up names no longer stands: a person took back the answer that approved version %d of the %s. "+
			"Do not treat version %d as approved. Read the approval request before you continue.", approval.Approved, approval.Step.Document(), approval.Approved))
	}
	return strings.Join(parts, " ")
}

func (t keptToldTo) tellOnce(ctx context.Context, tx pgx.Tx, store Store) (bool, error) {
	var taken bool
	var told string
	var err error
	switch {
	case t.Decision != nil:
		taken, err = KeptDecisionTakenBack(ctx, tx, store, *t.Decision)
		told = forgottenDecision(t.Key, *t.Decision)
	case t.Approval != nil:
		taken, err = store.KeptApprovalWithdrawn(ctx, tx, *t.Approval)
		told = fmt.Sprintf("%s %s approval %s of %s v%d", t.Key, t.Root, t.Approval.Step.OrSpec(), t.Approval.Artifact, t.Approval.Approved)
	}
	if err != nil || !taken {
		return false, err
	}
	return store.MarkProcessed(ctx, tx, KeptTakenBackToldSource, told)
}

func (t keptToldTo) add(opened KeptDecisions) KeptDecisions {
	if t.Decision != nil {
		opened.Decisions = append(opened.Decisions, *t.Decision)
	}
	if t.Approval != nil {
		opened.KeptApproval = *t.Approval
	}
	return opened
}

func enqueueTakenBack(ctx context.Context, tx pgx.Tx, store Store, root, architect, session string, opened KeptDecisions, now time.Time) error {
	if len(opened.Decisions) == 0 && opened.Approved == 0 {
		return nil
	}
	row, err := NewOutboxRow(root, RoleMessage{Role: architect, Session: session, Body: TakenBackMessage(opened.Decisions, opened.KeptApproval)}, now)
	if err != nil {
		return err
	}
	return store.Enqueue(ctx, tx, row)
}

// lockTakeBackSubjects orders the check of a told catch-up against a take-back of what it named: each reads what
// the other writes, so without the lock both could read before either commits and neither would tell.
func lockTakeBackSubjects(ctx context.Context, tx pgx.Tx, subjects []string) error {
	if len(subjects) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.kept_taken_back'), h)
		from (select distinct hashtext(subject) as h from unnest($1::text[]) subject) subjects order by h`, subjects); err != nil {
		return fmt.Errorf("lock the take-backs of %v: %w", subjects, err)
	}
	return nil
}
