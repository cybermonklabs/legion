package requests

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// decidedRefusal carries opaque legacy metadata from the branch that made the
// decision. It is not an error-to-code classifier or a canonical wire-code list.
// The original sentinel reaches a handler only after its refusal row commits.
type decidedRefusal struct {
	code, stage string
	cause       error
	ending      error
	profileName string
}

func (r *decidedRefusal) Error() string { return r.cause.Error() }
func (r *decidedRefusal) Unwrap() error { return r.cause }

func refuse(code, stage string, cause error) error {
	return &decidedRefusal{code: code, stage: stage, cause: cause}
}

func refusalDetail(ctx context.Context, code, stage string) audit.RefusalDetail {
	return audit.RefusalDetail{AnswerID: answer.FromContext(ctx).ID(), Code: code, Stage: stage}
}

// commitRefusal appends the refusal batch and commits the deciding transaction,
// including any grant ending already appended there by endGrant.
// The returned bool allows joint changes to be logged only after known durability.
// A lost reply stays an operational unknown even when its exact row was seen.
func (m *Machine) commitRefusal(ctx context.Context, tx pgx.Tx, kind audit.Kind, decided error, events ...audit.Event) (bool, error) {
	var positions []store.AuditPosition
	if err := store.AppendAudit(ctx, tx, &positions, events...); err != nil {
		failed := &store.AuditError{Cause: err}
		m.logAuditFailure(ctx, failed)
		return false, failed
	}
	confirmed, err := m.Store.CommitRefusal(ctx, tx, positions[len(positions)-1:], kind, answer.FromContext(ctx).ID())
	if err != nil {
		m.logAuditFailure(ctx, err)
		return confirmed, err
	}
	return true, decided
}

const auditFailureMessage = "broker: a refusal audit got no commit acknowledgement"

func (m *Machine) logAuditFailure(ctx context.Context, err error) {
	m.logger().Error(auditFailureMessage, "answer_id", answer.FromContext(ctx).ID(),
		"audit_failed", errors.Is(err, store.ErrAuditUnavailable),
		"audit_outcome_unknown", errors.Is(err, store.ErrAuditOutcomeUnknown), "error", err)
}

// A changed SQL input leaves no completed decision. The caller can make a new
// explicit attempt; this operation does not replay external reads or mints.
var errDecisionInputsChanged = errors.New("broker: the SQL inputs changed before the credential decision committed")

func enrollmentFromDecision(e store.EnrollmentDecision) enrollmentRow {
	return enrollmentRow{
		ID: e.ID, Kind: e.Kind, Thumbprint: e.Thumbprint, Operator: e.Operator, Service: e.Service,
		Subject: e.Subject, Issuer: e.Issuer, Host: e.Host, RuntimeID: e.RuntimeID, Slot: e.Slot, SessionID: e.SessionID,
		Projects: e.Projects, Claim: e.Claim,
	}
}

func (m *Machine) requesterFromDecision(e enrollmentRow, withheld []string, facts projectFacts) policy.Requester {
	return facts.requester(policy.Requester{Operator: deref(m.operatorOf(e)), Service: m.serviceOf(e), Withheld: withheld, Restricted: e.Restricted})
}

// refuseCreate uses the existing deciding transaction where one is already
// open. Earlier external decisions open the same sorted-name/enrollment boundary
// and revalidate the SQL identity and withheld inputs they actually used.
func (m *Machine) refuseCreate(ctx context.Context, tx pgx.Tx, inputs store.EnrollmentDecision, names []string, decision *decidedRefusal) error {
	if tx == nil {
		var err error
		tx, err = m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := lockPendingNames(ctx, tx, inputs.ID, sortedCopy(names)); err != nil {
			return err
		}
		if err := lockLiveEnrollment(ctx, tx, inputs.ID); err != nil {
			return err
		}
	}
	current, err := store.ReadEnrollmentDecision(ctx, tx, inputs.ID)
	if err != nil {
		return err
	}
	if !current.Live {
		return pgx.ErrNoRows
	}
	if !inputs.SameInputs(current) {
		return errDecisionInputsChanged
	}
	event := audit.RequestRefused{
		EnrollmentID: inputs.ID, Actor: "session:" + inputs.ID,
		Detail: refusalDetail(ctx, decision.code, decision.stage),
	}
	confirmed, err := m.commitRefusal(ctx, tx, audit.KindRequestRefused, decision.cause, event)
	if confirmed {
		m.logGrantRow(string(audit.KindRequestRefused), event.Actor, enrollmentFromDecision(current), "", "", rawJSON(event.Detail))
		if decision.profileName != "" {
			m.refusedBeforeApproval(inputs.ID, decision.profileName, decision.cause)
		}
	}
	return err
}

// The shared checks carry the caller's intent explicitly. Log text such as
// "values", "airlock" or "reuse" never chooses a transaction boundary.
type releaseIntent uint8

const (
	independentRelease releaseIntent = iota
	credentialRelease
)

func (m *Machine) endForRelease(ctx context.Context, grantID string, intent releaseIntent, stage string, reason error) error {
	if intent == credentialRelease {
		return &decidedRefusal{code: "GRANT_NOT_LIVE", stage: stage, cause: reason, ending: reason}
	}
	return m.endGrantIndependently(ctx, grantID, reason)
}

func requestedFromDecision(inputs []store.RequestedDecision) ([]requestedSecret, error) {
	granted := make([]requestedSecret, len(inputs))
	for i, g := range inputs {
		kind, err := kindReachOf(g.Kind)
		if err != nil {
			return nil, err
		}
		granted[i] = requestedSecret{
			name: g.Name, source: g.Source, decision: g.Decision, profileDigest: g.ProfileDigest, kind: kind,
			target:         record.Target{Account: g.TargetAccount, Repositories: g.TargetRepositories},
			gitHubAppField: g.GitHubAppField, gitHubAppReadOnly: g.GitHubAppReadOnly,
		}
	}
	return granted, nil
}

// verifyDecisionChain uses the real record verifier with the SQL bytes already
// selected for this release. Its external group/judge readers stay the verifier's
// own, while no callback silently switches back to a pool connection.
func (m *Machine) verifyDecisionChain(ctx context.Context, inputs store.ReleaseDecision, granted []requestedSecret) (string, error) {
	if inputs.RecordID == nil {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	chain := *m.Chain
	chain.FetchRecord = func(context.Context, string) (string, time.Time, bool, error) {
		return inputs.RecordBody, inputs.RecordCreated, inputs.RecordFound, nil
	}
	chain.FetchDecisions = func(context.Context, string) ([]record.TerminalEvent, error) {
		return inputs.Decisions, nil
	}
	chain.Decided = func(context.Context, string) (func(string) bool, error) {
		return neededADecision(granted), nil
	}
	return verifySelectedChain(ctx, &chain, inputs.RecordID)
}

// refuseRelease commits only a refusal and any ending that caused it. It stages
// no placeholder or delivery write. Every selected SQL input is read again after
// the existing grant lock; changed observations cause no completed decision and
// no automatic replay. A late liveness/holder change is decided on that fresh read.
func (m *Machine) refuseRelease(ctx context.Context, grantID, caller string, checked grantRelease, decision *decidedRefusal) error {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockReleaseDecision(ctx, tx, grantID, decision.ending != nil); err != nil {
		return err
	}
	current, readErr := store.ReadReleaseDecision(ctx, tx, grantID)
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		return readErr
	}
	return m.finishReleaseRefusal(ctx, tx, grantID, caller, checked, current, readErr == nil, decision)
}

func (m *Machine) finishReleaseRefusal(ctx context.Context, tx pgx.Tx, grantID, caller string, checked grantRelease, current store.ReleaseDecision, found bool, decision *decidedRefusal) error {
	var err error
	var own store.EnrollmentDecision
	if found && current.Enrollment.ID == caller {
		own = current.Enrollment
	} else if own, err = store.ReadEnrollmentDecision(ctx, tx, caller); err != nil {
		return err
	}
	if !checked.caller.SameInputs(own) {
		return errDecisionInputsChanged
	}
	event := audit.GrantReleaseRefused{EnrollmentID: caller, Actor: "session:" + caller}
	wasOurs := checked.found && checked.inputs.Enrollment.ID == caller
	isOurs := found && current.Enrollment.ID == caller
	switch {
	case wasOurs && (!isOurs || !current.Live || !own.Live):
		decision = &decidedRefusal{code: "GRANT_NOT_LIVE", stage: "final-liveness", cause: ErrGrantNotLive}
	case checked.found != found:
		return errDecisionInputsChanged
	case found && !checked.inputs.SameInputs(current):
		return errDecisionInputsChanged
	}
	if isOurs {
		event.RequestID, event.GrantID = current.RequestID, grantID
	}
	event.Detail = refusalDetail(ctx, decision.code, decision.stage)
	var ended *audit.GrantEnded
	if decision.ending != nil && isOurs && current.Live && own.Live {
		ended, err = m.endGrant(ctx, tx, grantID, decision.ending)
		if err != nil {
			if ended != nil {
				failed := &store.AuditError{Cause: err}
				m.logAuditFailure(ctx, failed)
				return failed
			}
			return err
		}
		if ended != nil && (ended.EnrollmentID != caller || ended.RequestID != current.RequestID) {
			return errDecisionInputsChanged
		}
	}
	confirmed, err := m.commitRefusal(ctx, tx, audit.KindGrantReleaseRefused, decision.cause, event)
	if confirmed {
		if ended != nil {
			m.logGrantRow(string(ended.Kind), ended.Actor, enrollmentRow{ID: caller}, ended.RequestID, ended.GrantID, rawJSON(ended.Detail))
		}
		m.logGrantRow(string(audit.KindGrantReleaseRefused), event.Actor, enrollmentFromDecision(own), event.RequestID, event.GrantID, rawJSON(event.Detail))
		if decision.profileName != "" {
			m.logger().Warn(NarrowingRefusedMessage, "grant", grantID, "enrollment", caller, "name", decision.profileName, "error", decision.cause)
		}
		if wasOurs {
			recordID := deref(checked.inputs.RecordID)
			if errors.Is(decision.cause, ErrGrantChainInvalid) {
				m.logger().Warn(GrantChainInvalidMessage, "grant", grantID, "record_id", recordID, "enrollment", caller, "at", "values", "reason", decision.cause.Error())
			}
			m.noteLapsedApprover(grantID, recordID, "values", checked.granted, decision.cause)
		}
	}
	return err
}

// RecordHeldRequest records the hold gate's decided refusal before the request
// handler runs. The gate owns the legacy code at its semantic decision site.
func (m *Machine) RecordHeldRequest(ctx context.Context, enrollmentID, person, code string) error {
	event := audit.RequestRefused{
		EnrollmentID: enrollmentID, Actor: "session:" + enrollmentID,
		Detail: refusalDetail(ctx, code, "hold"),
	}
	return m.recordHeldRefusal(ctx, enrollmentID, person, audit.KindRequestRefused, event, event.Detail)
}

// RecordHeldRelease records only the caller's enrollment: the hold gate has not
// read or authorized any grant named by the URL.
func (m *Machine) RecordHeldRelease(ctx context.Context, enrollmentID, person, code string) error {
	event := audit.GrantReleaseRefused{
		EnrollmentID: enrollmentID, Actor: "session:" + enrollmentID,
		Detail: refusalDetail(ctx, code, "hold"),
	}
	return m.recordHeldRefusal(ctx, enrollmentID, person, audit.KindGrantReleaseRefused, event, event.Detail)
}

func (m *Machine) recordHeldRefusal(ctx context.Context, enrollmentID, person string, kind audit.Kind, event audit.Event, detail audit.RefusalDetail) error {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLiveEnrollment(ctx, tx, enrollmentID); err != nil {
		return err
	}
	current, err := store.ReadEnrollmentDecision(ctx, tx, enrollmentID)
	if err != nil {
		return err
	}
	if !current.Live || deref(current.Operator) != person {
		return errDecisionInputsChanged
	}
	confirmed, err := m.commitRefusal(ctx, tx, kind, nil, event)
	if confirmed {
		m.logGrantRow(string(kind), "session:"+enrollmentID, enrollmentFromDecision(current), "", "", rawJSON(detail))
	}
	return err
}
