package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// JudgeKeyClaim is the durable permission for one model call. A caller must
// obtain it before calling the model and retain it unchanged for result writes.
// An uncertain claim is spent; read it back, never claim or call it again.
type JudgeKeyClaim struct {
	RecordID, Name, AttemptID string
	JudgeUntil                time.Time
}

// JudgeKeyResult is one call's output, not a request-wide verdict. Only an
// ordinary grant or deny is terminal. Every other output records no verdict.
// Detail contains bounded, non-secret evidence supplied by the runner.
type JudgeKeyResult struct {
	Model, Purpose, Verdict, Reason, Error string
	Detail                                 map[string]any
}

// KeyDecisionState is the durable state of one requested name. Automatic rows
// have no approval fields. Authority.Source always comes from the immutable
// request, never from request_secrets.source.
type KeyDecisionState struct {
	Name, Decision, Approver, Controller, Result                    string
	LifetimeSeconds                                                 *int
	Attempt, AttemptID                                              string
	AttemptedAt                                                     *time.Time
	Actor, RecordID, Purpose, Model, Verdict, Reason, Error, Notify string
	DecidedAt, HandedOverAt, RevokedAt                              *time.Time
	HandoverReason, RevokedBy                                       string
	Authority                                                       record.FrozenAuthority
}

// KeyRequestState retains the stable page record and the separate aggregate.
// JudgeUntil and ExpiresAt are the original deadlines, not a new run's budget.
type KeyRequestState struct {
	RequestID, RecordID, EnrollmentID, State, AggregateRecordID string
	JudgeUntil                                                  *time.Time
	ExpiresAt                                                   time.Time
	Parent                                                      record.KeyRequest
	Keys                                                        []KeyDecisionState
	// These flags use the database clock, including an unswept expired hold.
	JudgeHeld, Expired bool
	parentEnrollmentID string
}

// PersonControls reports logical control even before recovery materializes a
// passed hold. It grants no actor permission; the caller must check Approver.
func (s KeyRequestState) PersonControls(name string) bool {
	i := keyIndex(s, name)
	return i >= 0 && s.State == "pending" && !s.Expired && s.Keys[i].Result == "pending" && (s.Keys[i].Controller == "person" || !s.JudgeHeld)
}

// KeyDecision reports committed state. AdmissionError preserves a completed
// model answer that current authority refused to apply; that key stays pending
// and its spent attempt is never called again. FinalizeError means positive key
// decisions are durable but assembly needs a successful current-authority check.
type KeyDecision struct {
	Decision
	Key               KeyDecisionState
	AggregateRecordID string
	FinalizeError     error
	AdmissionError    error
}

var errKeyRetry = errors.New("the keyed request changed during its external reads")

func authorityOf(d SecretDecision) record.FrozenAuthority {
	a := record.FrozenAuthority{Source: d.Source, ProfileDigest: d.ProfileDigest, Target: d.Target}
	a.Kind = (*record.KindReach)(d.Kind)
	return a
}

// Record windows span replicas; use the database clock for both parent and
// child creation rather than ordering records by different machines' clocks.
func keyedRecordTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at)
	return at, err
}

func (m *Machine) createKeyPending(ctx context.Context, tx pgx.Tx, enr enrollmentRow, r newRequest, obj record.RequestObject) (Request, error) {
	if r.lifetime == nil || !record.ValidLifetime(*r.lifetime) {
		return Request{}, record.ErrNotJudgeable
	}
	p := record.KeyRequest{Request: obj.Compact, Approver: record.AggregateApprover,
		Enrollment:      record.Enrollment{Kind: enr.Kind, RuntimeID: enr.RuntimeID, Operator: deref(enr.Operator), Slot: enr.Slot},
		LifetimeSeconds: *r.lifetime, RulesVersion: r.rulesVersion, ExpiresAt: r.pendingExpiresAt.UTC().Truncate(time.Second), Keys: make([]record.KeyBinding, 0, len(r.decisions))}
	for _, d := range r.decisions {
		k := record.KeyBinding{Name: d.Name, Decision: d.Decision, Authority: authorityOf(d)}
		if d.Decision == policy.Approval {
			k.Approver = d.approver
		}
		p.Keys = append(p.Keys, k)
	}
	slices.SortFunc(p.Keys, func(a, b record.KeyBinding) int { return strings.Compare(a.Name, b.Name) })
	if err := p.ValidateObject(obj); err != nil {
		return Request{}, err
	}
	at, err := keyedRecordTime(ctx, tx)
	if err != nil {
		return Request{}, err
	}
	id, err := store.AppendKeyedRecordTx(ctx, tx, record.KeyedBody{Mode: "request", Request: &p}, r.enrollmentID, at, nil)
	if err != nil {
		return Request{}, err
	}
	r.recordID, r.approver = id, record.AggregateApprover
	if _, err := tx.Exec(ctx, `insert into requests (id,enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,pending_expires_at,session_id,record_id,judge_until,decision_mode)
  values ($1,$2,$3,'pending',$4,$5,$6,$7,$8,$9,now()+$10::int*interval '1 second','per-key')`,
		r.id, r.enrollmentID, r.reason, r.approver, r.rulesVersion, r.lifetime, p.ExpiresAt, nullable(r.sessionID), id, int(JudgeHold/time.Second)); err != nil {
		return Request{}, err
	}
	for _, d := range r.decisions {
		var approver, controller, result, notify *string
		var lifetime *int
		if d.Decision == policy.Approval {
			approver, controller, result, lifetime = &d.approver, new("judge"), new("pending"), r.lifetime
			if d.approver == record.AnyoneApprover {
				notify = nullable(r.notify)
			}
		}
		if _, err := tx.Exec(ctx, `insert into request_secrets (request_id,name,decision,source,airlock_digest,airlock_kind,target_account,target_repositories,key_approver,key_lifetime_seconds,key_controller,key_result,key_notify)
   values ($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,$11,$12,$13)`, r.id, d.Name, d.Decision, d.Source, d.ProfileDigest, d.Kind.column(), nullable(d.Target.Account), d.Target.Repositories, approver, lifetime, controller, result, notify); err != nil {
			return Request{}, err
		}
	}
	if err := audit(ctx, tx, "request.created", r.enrollmentID, r.id, nil, "session:"+r.enrollmentID, r.auditDetail()); err != nil {
		return Request{}, err
	}
	return Request{ID: r.id, State: "pending", RecordID: &id, Approver: new(record.AggregateApprover), Secrets: r.decisions, LifetimeSeconds: r.lifetime, JudgeDeciding: true}, nil
}

// ReadKeyRequest reads exact durable state, including spent attempts and
// completed decisions. An error is unknown, never a denial or permission to call.
func (m *Machine) ReadKeyRequest(ctx context.Context, recordID string) (KeyRequestState, error) {
	return m.readKeyRequest(ctx, m.Store.Pool, recordID)
}

type keyQuerier interface {
	querier
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (m *Machine) readKeyRequest(ctx context.Context, q keyQuerier, recordID string) (KeyRequestState, error) {
	var s KeyRequestState
	var canonical, mode string
	var at time.Time
	s.RecordID = recordID
	if err := q.QueryRow(ctx, `select r.id,r.enrollment_id,r.state,r.decision_mode,coalesce(r.aggregate_record_id,''),r.judge_until,r.pending_expires_at,cr.body,cr.created_at,cr.enrollment_id,
  coalesce(r.judge_until>clock_timestamp(),false),r.pending_expires_at<=clock_timestamp()
  from requests r join credential_requests cr on cr.id=r.record_id where r.record_id=$1`, recordID).Scan(&s.RequestID, &s.EnrollmentID, &s.State, &mode, &s.AggregateRecordID, &s.JudgeUntil, &s.ExpiresAt, &canonical, &at, &s.parentEnrollmentID, &s.JudgeHeld, &s.Expired); err != nil {
		return s, err
	}
	if mode != "per-key" {
		return s, fmt.Errorf("%w: not a per-key request", record.ErrNotApprover)
	}
	body, err := record.VerifyKeyedBodyReproducesID(canonical, recordID)
	if err != nil || body.Request == nil {
		return s, fmt.Errorf("%w: invalid keyed parent", ErrGrantChainInvalid)
	}
	s.Parent = *body.Request
	s.Keys = make([]KeyDecisionState, 0, len(s.Parent.Keys))
	obj, err := record.VerifyStoredRequestObject(s.Parent.Request, m.Audience, m.EdgeAudience, m.Skew, at)
	if err != nil {
		return s, fmt.Errorf("%w: %w", ErrGrantChainInvalid, err)
	}
	if err := s.Parent.ValidateObject(obj); err != nil {
		return s, fmt.Errorf("%w: %w", ErrGrantChainInvalid, err)
	}
	rows, err := q.Query(ctx, `select name,decision,coalesce(key_approver,''),key_lifetime_seconds,coalesce(key_controller,''),coalesce(key_result,''),coalesce(model_attempt,''),coalesce(model_attempt_id::text,''),model_attempted_at,
  coalesce(key_actor,''),coalesce(decision_record_id,''),key_decided_at,coalesce(judge_purpose,''),coalesce(judge_model,''),coalesce(judge_verdict,''),coalesce(judge_reason,''),coalesce(judge_error,''),coalesce(key_notify,''),handed_over_at,coalesce(handover_reason,''),key_revoked_at,coalesce(key_revoked_by,''),airlock_digest,airlock_kind,coalesce(target_account,''),target_repositories,github_app_field,github_app_read_only
  from request_secrets where request_id=$1 order by name collate "C"`, s.RequestID)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var k KeyDecisionState
		var digest string
		var raw []byte
		var projected record.FrozenAuthority
		if err := rows.Scan(&k.Name, &k.Decision, &k.Approver, &k.LifetimeSeconds, &k.Controller, &k.Result, &k.Attempt, &k.AttemptID, &k.AttemptedAt, &k.Actor, &k.RecordID, &k.DecidedAt, &k.Purpose, &k.Model, &k.Verdict, &k.Reason, &k.Error, &k.Notify, &k.HandedOverAt, &k.HandoverReason, &k.RevokedAt, &k.RevokedBy, &digest, &raw, &projected.Target.Account, &projected.Target.Repositories, &projected.GitHubAppField, &projected.GitHubAppReadOnly); err != nil {
			return s, err
		}
		i := len(s.Keys)
		if i >= len(s.Parent.Keys) {
			return s, ErrGrantChainInvalid
		}
		bound := s.Parent.Keys[i]
		if k.Name != bound.Name || k.Decision != bound.Decision || k.Approver != bound.Approver {
			return s, ErrGrantChainInvalid
		}
		projected.Source, projected.ProfileDigest = bound.Authority.Source, digest
		reach, err := kindReachOf(raw)
		if err != nil {
			return s, err
		}
		projected.Kind = (*record.KindReach)(reach)
		if !projected.Target.Equal(bound.Authority.Target) || projected.GitHubAppField != bound.Authority.GitHubAppField || !sameOptionalBool(projected.GitHubAppReadOnly, bound.Authority.GitHubAppReadOnly) {
			return s, ErrGrantChainInvalid
		}
		k.Authority = projected
		if k.Decision == policy.Approval {
			if k.LifetimeSeconds == nil || *k.LifetimeSeconds != s.Parent.LifetimeSeconds || (k.Controller != "judge" && k.Controller != "person") || k.Result == "" {
				return s, ErrGrantChainInvalid
			}
		} else if !projected.Equal(bound.Authority) || k.Result != "" || k.Controller != "" || k.Actor != "" || k.Attempt != "" || k.LifetimeSeconds != nil || k.RecordID != "" {
			return s, ErrGrantChainInvalid
		}
		s.Keys = append(s.Keys, k)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	if len(s.Keys) != len(s.Parent.Keys) {
		return s, ErrGrantChainInvalid
	}
	return s, nil
}
func sameOptionalBool(a, b *bool) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

type keyedFacts struct {
	set        *policy.Set
	pre        rowFacts
	restricted bool
	facts      projectFacts
	actors     map[string]keyActorFacts
	grant      bool
}

type keyActorFacts struct {
	actor string
	err   error
}

// All calls that can reach Dispatch precede BeginTx. Each scoped actor is
// checked on its own name, while requester facts cover automatic companions too.
func (m *Machine) keyedFacts(ctx context.Context, s KeyRequestState, next map[string]decider, approve bool) (keyedFacts, error) {
	f := keyedFacts{set: m.Policy.Get(), actors: make(map[string]keyActorFacts, len(s.Keys)), grant: approve}
	var err error
	f.pre, err = m.readRowFacts(ctx, decisionKey, s.RecordID)
	if err != nil {
		return f, err
	}
	if approve {
		f.restricted, err = m.restrictedOperator(ctx, f.pre.holder)
		if err != nil {
			return f, err
		}
	}
	for _, k := range s.Keys {
		if k.Decision != policy.Approval {
			continue
		}
		who, will := next[k.Name]
		if !will {
			if !approve || k.Result != "granted" {
				continue
			}
			if model, judge := record.JudgeLogin(k.Actor); judge {
				who = byJudge(model, nil)
			} else {
				who = decider{login: strings.TrimPrefix(k.Actor, "human:")}
			}
		}
		pre := f.pre
		pre.names = []string{k.Name}
		_, actorErr := m.decisionFacts(ctx, s.RecordID, who, pre, f.set)
		if actorErr == nil && !who.isJudge() {
			restricted, e := m.restrictedPerson(ctx, who.login)
			if e != nil {
				actorErr = e
			} else if restricted {
				actorErr = ErrRestrictedDecider
			}
		}
		f.actors[k.Name] = keyActorFacts{actor: who.actor(), err: actorErr}
	}
	// A judge's per-name fresh reads may have refreshed the project cache.
	// Evaluate requester policy against those answers, not an earlier cached cut.
	if approve {
		f.facts, err = m.projectFacts(ctx, f.pre.holder, f.pre.names, f.set)
	}
	return f, err
}

// keyedTx locks enrollment, parent, then only target keys (sorted). Siblings
// remain unlocked SELECTs, so the parent is the sole key-result serialization.
func (m *Machine) keyedTx(ctx context.Context, initial KeyRequestState, session *store.BrowserSessionRef, targets []string, f keyedFacts, change func(pgx.Tx, *KeyRequestState, bool) (KeyDecision, error)) (KeyDecision, error) {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return KeyDecision{}, err
	}
	defer tx.Rollback(ctx)
	if m.testKeyedTxStarted != nil {
		m.testKeyedTxStarted(tx.Conn().PgConn().PID())
	}
	if session != nil {
		if err := store.HoldBrowserSessionTx(ctx, tx, *session, time.Now()); err != nil {
			return KeyDecision{}, err
		}
	}
	var holder string
	var mayGrant bool
	if err := tx.QueryRow(ctx, `select e.id,e.dormant_since is not null or (e.revoked_at is null and (enrollment_lease_live(e.lease_expires_at) or (`+enrollmentWouldGoDormant+`)))
  from requests r join enrollments e on e.id=r.enrollment_id where r.record_id=$1 for share of e`, initial.RecordID).Scan(&holder, &mayGrant); err != nil {
		return KeyDecision{}, err
	}
	if m.testAdoptionHook != nil {
		m.testAdoptionHook()
	}
	var current, state string
	var expired bool
	if err := tx.QueryRow(ctx, `select enrollment_id,state,pending_expires_at<=clock_timestamp() from requests where record_id=$1 for update`, initial.RecordID).Scan(&current, &state, &expired); err != nil {
		return KeyDecision{}, err
	}
	if current != holder || holder != initial.EnrollmentID || f.pre.holder.ID != "" && holder != f.pre.holder.ID {
		return KeyDecision{}, errKeyRetry
	}
	if state == "expired" || state == "pending" && expired {
		return KeyDecision{}, ErrExpired
	}
	if state != "pending" {
		return KeyDecision{}, ErrTerminal
	}
	for _, name := range targets {
		var one int
		if err := tx.QueryRow(ctx, `select 1 from request_secrets where request_id=$1 and name=$2 for update`, initial.RequestID, name).Scan(&one); err != nil {
			return KeyDecision{}, err
		}
	}
	s, err := m.readKeyRequest(ctx, tx, initial.RecordID)
	if err != nil {
		return KeyDecision{}, err
	}
	if s.State != "pending" {
		return KeyDecision{}, ErrTerminal
	}
	if f.set != nil && m.Policy.Get() != f.set {
		return KeyDecision{}, errKeyRetry
	}
	// A newly committed human sibling needs its external standing read before
	// this transaction can be the finalizer. Retry before writing our own result.
	for _, k := range s.Keys {
		if k.Result == "granted" {
			if facts, read := f.actors[k.Name]; f.grant && (!read || facts.actor != k.Actor) {
				return KeyDecision{}, errKeyRetry
			}
		}
	}
	out, err := change(tx, &s, mayGrant)
	if err != nil {
		return KeyDecision{}, err
	}
	if m.testHoldCommit != nil {
		if err := m.testHoldCommit(tx.Conn().PgConn().PID()); err != nil {
			return KeyDecision{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return KeyDecision{}, fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	if m.testCommitCut != nil {
		if err := m.testCommitCut(); err != nil {
			return KeyDecision{}, fmt.Errorf("%w: %w", ErrCommitUncertain, err)
		}
	}
	return out, nil
}

func keyIndex(s KeyRequestState, name string) int {
	i, ok := slices.BinarySearchFunc(s.Keys, name, func(k KeyDecisionState, n string) int { return strings.Compare(k.Name, n) })
	if !ok {
		return -1
	}
	return i
}

func pendingKey(s *KeyRequestState, name, controller string) (*KeyDecisionState, error) {
	i := keyIndex(*s, name)
	if i < 0 {
		return nil, record.ErrNotApprover
	}
	k := &s.Keys[i]
	if k.Decision != policy.Approval || k.Result != "pending" || k.Controller != controller || k.RevokedAt != nil {
		return nil, ErrTerminal
	}
	return k, nil
}

func liveJudgeHold(ctx context.Context, tx pgx.Tx, s KeyRequestState) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select coalesce(judge_until>clock_timestamp(),false) from requests where id=$1`, s.RequestID).Scan(&held)
	return held, err
}

// ClaimJudgeKey atomically checks the pending parent and claims this key once.
// Existing claimed/unknown attempts, even from a crashed run, are never cleared.
func (m *Machine) ClaimJudgeKey(ctx context.Context, recordID, name string) (JudgeKeyClaim, error) {
	var claim JudgeKeyClaim
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, recordID)
		if err != nil {
			return claim, err
		}
		id := uuid.NewString()
		_, err = m.keyedTx(ctx, s, nil, []string{name}, keyedFacts{}, func(tx pgx.Tx, s *KeyRequestState, mayGrant bool) (KeyDecision, error) {
			if !mayGrant {
				return KeyDecision{}, ErrGrantNotLive
			}
			k, err := pendingKey(s, name, "judge")
			if err != nil {
				return KeyDecision{}, err
			}
			held, err := liveJudgeHold(ctx, tx, *s)
			if err != nil {
				return KeyDecision{}, err
			}
			if !held {
				return KeyDecision{}, ErrJudgeHoldEnded
			}
			if k.Attempt != "" {
				return KeyDecision{}, fmt.Errorf("%w: this key's model attempt is already spent", ErrTerminal)
			}
			if _, err := tx.Exec(ctx, `update request_secrets set model_attempt='claimed',model_attempt_id=$3,model_attempted_at=clock_timestamp() where request_id=$1 and name=$2 and model_attempt is null`, s.RequestID, name, id); err != nil {
				return KeyDecision{}, err
			}
			claim = JudgeKeyClaim{RecordID: recordID, Name: name, AttemptID: id, JudgeUntil: *s.JudgeUntil}
			return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}}, nil
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return claim, err
	}
	return claim, errKeyRetry
}

func normalKeyResult(r JudgeKeyResult) (verdict, purpose string) {
	switch r.Purpose {
	case "ordinary", "seed-approval", "root-pr-approval":
		purpose = r.Purpose
	}
	if r.Error == "" && purpose == "ordinary" && (r.Verdict == "grant" || r.Verdict == "deny") {
		return r.Verdict, purpose
	}
	return "none", purpose
}

// ApplyJudgeKeyResult commits one matching call independently of slower siblings.
// A valid deny ends the parent here. No-verdict does not notify; the runner calls
// HandOverJudgeKeys only after its calls settle, or the deadline sweep does so.
func (m *Machine) ApplyJudgeKeyResult(ctx context.Context, claim JudgeKeyClaim, result JudgeKeyResult) (KeyDecision, error) {
	if result.Model == "" || claim.AttemptID == "" {
		return KeyDecision{}, record.ErrNotApprover
	}
	result.Reason = record.Sanitize(result.Reason, record.MaxReasonRunes)
	result.Error = record.Sanitize(result.Error, record.MaxReasonRunes)
	verdict, purpose := normalKeyResult(result)
	who := byJudge(result.Model, nil)
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, claim.RecordID)
		if err != nil {
			return KeyDecision{}, err
		}
		f := keyedFacts{}
		var prepareErr error
		if verdict == "grant" {
			reads, cancel := m.decisionReads(ctx, who)
			f, err = m.keyedFacts(reads, s, map[string]decider{claim.Name: who}, true)
			cancel()
			if err != nil {
				prepareErr = err
				f = keyedFacts{}
			}
		}
		out, err := m.keyedTx(ctx, s, nil, []string{claim.Name}, f, func(tx pgx.Tx, s *KeyRequestState, mayGrant bool) (KeyDecision, error) {
			k, err := pendingKey(s, claim.Name, "judge")
			if err != nil {
				return KeyDecision{}, err
			}
			held, err := liveJudgeHold(ctx, tx, *s)
			if err != nil {
				return KeyDecision{}, err
			}
			if !held || s.JudgeUntil == nil || !s.JudgeUntil.Equal(claim.JudgeUntil) {
				return KeyDecision{}, ErrJudgeHoldEnded
			}
			if k.Attempt != "claimed" || k.AttemptID != claim.AttemptID || k.Verdict != "" {
				return KeyDecision{}, ErrTerminal
			}
			var requester policy.Requester
			admission := prepareErr
			if verdict == "grant" && admission == nil {
				requester, err = m.requester(ctx, tx, f.pre.holder, f.facts)
				if err != nil {
					return KeyDecision{}, err
				}
				admission = m.admitScopedKey(*k, who, f, requester)
			}
			keyError := result.Error
			if admission != nil {
				keyError = record.Sanitize(admission.Error(), record.MaxReasonRunes)
			}
			if _, err := tx.Exec(ctx, `update request_secrets set judge_model=$3,judge_verdict=$4,judge_purpose=$5,judge_reason=$6,judge_error=$7 where request_id=$1 and name=$2`, s.RequestID, k.Name, result.Model, verdict, nullable(purpose), nullable(result.Reason), nullable(keyError)); err != nil {
				return KeyDecision{}, err
			}
			k.Model, k.Verdict, k.Purpose, k.Reason, k.Error = result.Model, verdict, purpose, result.Reason, keyError
			if verdict != "none" && admission == nil {
				if err := m.writeScopedKey(ctx, tx, *s, k, who, verdict == "grant", f.set); err != nil {
					return KeyDecision{}, err
				}
			}
			detail := judgedDetail(result.Detail)
			detail["key"], detail["attempt_id"], detail["purpose"], detail["verdict"] = k.Name, k.AttemptID, purpose, verdict
			detail["reason"], detail["error"], detail["model"] = result.Reason, keyError, result.Model
			detail["applied"] = k.Result != "pending"
			if err := audit(ctx, tx, judgedKind, s.EnrollmentID, s.RequestID, nil, who.actor(), detail); err != nil {
				return KeyDecision{}, err
			}
			out := KeyDecision{Decision: Decision{RequestID: s.RequestID, State: "pending"}, Key: *k, AdmissionError: admission}
			if verdict == "deny" {
				if err := endKeyParent(ctx, tx, s, "denied", who.actor(), result.Reason); err != nil {
					return out, err
				}
				out.State, out.Detail = "denied", result.Reason
			} else if verdict == "grant" && admission == nil {
				out.Decision, out.AggregateRecordID, out.FinalizeError, err = m.finalizeKeysTx(ctx, tx, s, mayGrant, f, requester)
			}
			return out, err
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return out, err
	}
	return KeyDecision{}, errKeyRetry
}

func (m *Machine) admitScopedKey(k KeyDecisionState, who decider, f keyedFacts, requester policy.Requester) error {
	actor, read := f.actors[k.Name]
	if !read || actor.actor != who.actor() {
		return errKeyRetry
	}
	if actor.err != nil {
		return actor.err
	}
	if f.restricted {
		return &policyDenial{name: k.Name, reason: policy.ReasonRestrictedMember}
	}
	g := requestedOfKey(k)
	if err := currentPolicyAdmits([]requestedSecret{g}, f.set, requester, who, k.Approver, k.LifetimeSeconds); err != nil {
		return err
	}
	served, ok := f.set.Secrets[k.Name]
	if !ok {
		return noLongerServed(k.Name)
	}
	if !m.sourceRule().counts(k.Authority.Source, served.Source) {
		return sourceMoved(k.Name)
	}
	if who.isJudge() {
		if err := judgeStillDecides(f.set, k.Name, k.LifetimeSeconds); err != nil {
			return err
		}
	}
	if !who.isJudge() {
		if err := record.CheckDecider(record.KindAgentSecret, k.Approver, "", who.login, m.Groups); err != nil {
			return err
		}
	}
	return checkTarget(f.set, []string{k.Name}, k.Authority.Target)
}

func requestedOfKey(k KeyDecisionState) requestedSecret {
	g := requestedSecret{name: k.Name, source: k.Authority.Source, decision: k.Decision, profileDigest: k.Authority.ProfileDigest, target: k.Authority.Target, gitHubAppField: k.Authority.GitHubAppField, gitHubAppReadOnly: k.Authority.GitHubAppReadOnly}
	g.kind = (*kindReach)(k.Authority.Kind)
	return g
}

func (m *Machine) writeScopedKey(ctx context.Context, tx pgx.Tx, s KeyRequestState, k *KeyDecisionState, who decider, approve bool, set *policy.Set) error {
	authority := k.Authority
	if approve {
		authority.ProfileDigest = set.Secrets[k.Name].ProfileDigest
		authority.Kind = (*record.KindReach)(reachOf(set, k.Name))
	}
	body := record.ScopedKey{Request: s.Parent.Request, Parent: s.RecordID, Name: k.Name, Approver: k.Approver, LifetimeSeconds: s.Parent.LifetimeSeconds, Authority: authority}
	event, result := "denied", "denied"
	if approve {
		event, result = "approved", "granted"
	}
	now, err := keyedRecordTime(ctx, tx)
	if err != nil {
		return err
	}
	id, err := store.AppendKeyedRecordTx(ctx, tx, record.KeyedBody{Mode: "scoped-key", Scoped: &body}, s.parentEnrollmentID, now, &record.TerminalEvent{Event: event, Actor: who.actor(), Login: who.login})
	if err != nil {
		return err
	}
	reach := (*kindReach)(authority.Kind)
	if _, err := tx.Exec(ctx, `update request_secrets set key_result=$3,key_actor=$4,key_decided_at=$5,decision_record_id=$6,airlock_digest=$7,airlock_kind=$8::jsonb where request_id=$1 and name=$2 and key_result='pending'`, s.RequestID, k.Name, result, who.actor(), now, id, authority.ProfileDigest, reach.column()); err != nil {
		return err
	}
	k.Result, k.Actor, k.RecordID, k.DecidedAt, k.Authority = result, who.actor(), id, &now, authority
	return nil
}

func endKeyParent(ctx context.Context, tx pgx.Tx, s *KeyRequestState, state, actor, detail string) error {
	tag, err := tx.Exec(ctx, `update requests set state=$2,decided_at=now(),decided_by=$3,decision_detail=$4 where id=$1 and state='pending'`, s.RequestID, state, actor, nullable(detail))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTerminal
	}
	if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id,event,actor,detail) values ($1,$2,$3,$4)`, s.RecordID, map[string]string{"granted": "approved", "denied": "denied"}[state], actor, nullable(detail)); err != nil {
		return err
	}
	if err := audit(ctx, tx, "request."+state, s.EnrollmentID, s.RequestID, nil, actor, auditDetail{"detail": detail, "record_id": s.RecordID}); err != nil {
		return err
	}
	s.State = state
	return nil
}

func (m *Machine) finalizeKeysTx(ctx context.Context, tx pgx.Tx, s *KeyRequestState, mayGrant bool, f keyedFacts, requester policy.Requester) (Decision, string, error, error) {
	out := Decision{RequestID: s.RequestID, State: s.State}
	for _, k := range s.Keys {
		if k.Decision == policy.Approval && k.Result != "granted" {
			return out, "", nil, nil
		}
	}
	if f.set == nil || m.Policy.Get() != f.set {
		return out, "", ErrGrantNotLive, nil
	}
	if !mayGrant {
		why := "the requesting enrollment is no longer live"
		err := endKeyParent(ctx, tx, s, "denied", PolicyDeniedActor, why)
		return Decision{RequestID: s.RequestID, State: "denied", Detail: why}, "", nil, err
	}
	var a record.Aggregate
	a.Request, a.Parent, a.Approver, a.LifetimeSeconds = s.Parent.Request, s.RecordID, record.AggregateApprover, s.Parent.LifetimeSeconds
	for _, k := range s.Keys {
		if k.RevokedAt != nil {
			return out, "", ErrGrantChainInvalid, nil
		}
		if k.Decision == policy.Automatic {
			g := requestedOfKey(k)
			if err := stillAllowed(f.set, m.sourceRule(), k.Name, k.Authority.Source, k.Decision, "", new(s.Parent.LifetimeSeconds), requester); err != nil {
				return out, "", err, nil
			}
			if err := frozenReachAllowed(f.set, g, ""); err != nil {
				return out, "", err, nil
			}
			a.Automatic = append(a.Automatic, record.AutomaticKey{Name: k.Name, Authority: k.Authority})
		} else {
			who := decider{login: strings.TrimPrefix(k.Actor, "human:")}
			if model, judge := record.JudgeLogin(k.Actor); judge {
				who = byJudge(model, nil)
			}
			if err := m.admitScopedKey(k, who, f, requester); err != nil {
				return out, "", err, nil
			}
			if err := frozenReachAllowed(f.set, requestedOfKey(k), actorLogin(k.Actor)); err != nil {
				return out, "", err, nil
			}
			a.Keys = append(a.Keys, record.ScopedReference{Name: k.Name, RecordID: k.RecordID})
		}
		if limit, over := overMaxGrant(f.set, k.Name, new(s.Parent.LifetimeSeconds)); over {
			return out, "", fmt.Errorf("%w: %s allows %s", ErrGrantRequiresLifetime, k.Name, limit), nil
		}
	}
	// A savepoint lets a failed full-chain check leave the independently
	// completed key and its audit durable, but no candidate aggregate or grant.
	candidate, err := tx.Begin(ctx)
	if err != nil {
		return out, "", nil, err
	}
	defer candidate.Rollback(ctx)
	at, err := keyedRecordTime(ctx, candidate)
	if err != nil {
		return out, "", err, nil
	}
	id, err := store.AppendKeyedRecordTx(ctx, candidate, record.KeyedBody{Mode: "aggregate", Aggregate: &a}, s.parentEnrollmentID, at, &record.TerminalEvent{Event: "approved", Actor: record.AggregateActor})
	if err != nil {
		return out, "", err, nil
	}
	tag, err := candidate.Exec(ctx, `update requests set state='granted',aggregate_record_id=$2,decided_at=now(),decided_by=$3 where id=$1 and state='pending'`, s.RequestID, id, record.AggregateActor)
	if err != nil {
		return out, "", err, nil
	}
	if tag.RowsAffected() != 1 {
		return out, "", ErrTerminal, nil
	}
	if _, err := candidate.Exec(ctx, `insert into credential_request_events (record_id,event,actor) values ($1,'approved',$2)`, s.RecordID, record.AggregateActor); err != nil {
		return out, "", err, nil
	}
	chain := store.ChainVerifierTx(candidate, record.KindAgentSecret, m.Audience, m.Skew)
	chain.EdgeAudience, chain.JudgeSeconds, chain.Groups = m.EdgeAudience, f.set.JudgeSeconds, m.Groups
	if _, err := chain.VerifyAggregate(ctx, id); err != nil {
		return out, "", grantChainError(err), nil
	}
	grant, err := insertGrant(ctx, candidate, s.RequestID, s.EnrollmentID, record.AggregateApprover, new(s.Parent.LifetimeSeconds))
	if err != nil {
		return out, "", err, nil
	}
	if err := audit(ctx, candidate, "request.granted", s.EnrollmentID, s.RequestID, &grant, record.AggregateActor, auditDetail{"record_id": s.RecordID, "aggregate_record_id": id}); err != nil {
		return out, "", err, nil
	}
	if err := candidate.Commit(ctx); err != nil {
		return out, "", nil, err
	}
	s.State, s.AggregateRecordID = "granted", id
	return Decision{RequestID: s.RequestID, State: "granted", GrantID: grant}, id, nil, nil
}

// FinalizeKeyRequest retries only aggregate assembly, never a key's model work.
func (m *Machine) FinalizeKeyRequest(ctx context.Context, recordID string) (KeyDecision, error) {
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, recordID)
		if err != nil {
			return KeyDecision{}, err
		}
		f, err := m.keyedFacts(ctx, s, nil, true)
		if err != nil {
			return KeyDecision{}, err
		}
		out, err := m.keyedTx(ctx, s, nil, nil, f, func(tx pgx.Tx, s *KeyRequestState, may bool) (KeyDecision, error) {
			requester, err := m.requester(ctx, tx, f.pre.holder, f.facts)
			if err != nil {
				return KeyDecision{}, err
			}
			d, id, blocked, e := m.finalizeKeysTx(ctx, tx, s, may, f, requester)
			return KeyDecision{Decision: d, AggregateRecordID: id, FinalizeError: blocked}, e
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return out, err
	}
	return KeyDecision{}, errKeyRetry
}

// HandOverJudgeKeys moves only unresolved target keys, once. An empty target
// list means all unresolved keys, after the runner's calls have settled. dueOnly
// is for recovery: it refuses early handover and preserves the original hold.
func (m *Machine) HandOverJudgeKeys(ctx context.Context, recordID string, names []string, reason string, dueOnly bool) ([]KeyDecisionState, error) {
	reason = record.Sanitize(reason, record.MaxReasonRunes)
	if strings.TrimSpace(reason) == "" {
		return nil, record.ErrRequestInvalid
	}
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, recordID)
		if err != nil {
			return nil, err
		}
		targets := make([]string, 0, len(s.Keys))
		for _, k := range s.Keys {
			if k.Decision == policy.Approval && k.Controller == "judge" && k.Result == "pending" && (len(names) == 0 || slices.Contains(names, k.Name)) {
				targets = append(targets, k.Name)
			}
		}
		var moved []KeyDecisionState
		_, err = m.keyedTx(ctx, s, nil, targets, keyedFacts{}, func(tx pgx.Tx, s *KeyRequestState, _ bool) (KeyDecision, error) {
			if dueOnly {
				held, err := liveJudgeHold(ctx, tx, *s)
				if err != nil {
					return KeyDecision{}, err
				}
				if held {
					return KeyDecision{}, ErrJudgeHolds
				}
			}
			var err error
			moved, err = m.handOverKeysTx(ctx, tx, s, targets, reason)
			return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}}, err
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return moved, nil
	}
	return nil, errKeyRetry
}

func (m *Machine) handOverKeysTx(ctx context.Context, tx pgx.Tx, s *KeyRequestState, names []string, reason string) ([]KeyDecisionState, error) {
	var moved []KeyDecisionState
	for _, name := range names {
		i := keyIndex(*s, name)
		if i < 0 {
			return nil, record.ErrNotApprover
		}
		k := &s.Keys[i]
		if k.Controller != "judge" || k.Result != "pending" {
			continue
		}
		var at time.Time
		err := tx.QueryRow(ctx, `update request_secrets set key_controller='person',handed_over_at=clock_timestamp(),handover_reason=$3 where request_id=$1 and name=$2 and key_controller='judge' and key_result='pending' and handed_over_at is null returning handed_over_at`, s.RequestID, name, record.Sanitize(reason, record.MaxReasonRunes)).Scan(&at)
		if err != nil {
			return nil, err
		}
		k.Controller, k.HandedOverAt, k.HandoverReason = "person", &at, reason
		if err := audit(ctx, tx, "request.key-handed-over", s.EnrollmentID, s.RequestID, nil, "broker:handover", auditDetail{"key": name, "reason": reason, "notify": k.Notify}); err != nil {
			return nil, err
		}
		moved = append(moved, *k)
	}
	return moved, nil
}

// PersonKeyScope binds an action to the name and profile fingerprint printed
// on the broker page. Empty ProfileDigest is meaningful, never a wildcard.
type PersonKeyScope struct{ Name, ProfileDigest string }

// ApplyPersonKeyDecision decides exactly the printed names a broker page binds.
// It rechecks the browser session and each frozen approver; it never expands a
// stale page to include newly actionable keys. A due hold is materialized first.
func (m *Machine) ApplyPersonKeyDecision(ctx context.Context, recordID string, scopes []PersonKeyScope, approve bool, session store.BrowserSessionRef) (KeyDecision, error) {
	printed := slices.Clone(scopes)
	slices.SortFunc(printed, func(a, b PersonKeyScope) int { return strings.Compare(a.Name, b.Name) })
	targets := make([]string, len(printed))
	for i, scope := range printed {
		if scope.Name == "" || i > 0 && scope.Name == printed[i-1].Name {
			return KeyDecision{}, record.ErrNotApprover
		}
		targets[i] = scope.Name
	}
	if len(targets) == 0 {
		return KeyDecision{}, record.ErrNotApprover
	}
	who := bySession(session)
	who.login = record.CanonicalLogin(who.login)
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, recordID)
		if err != nil {
			return KeyDecision{}, err
		}
		next := map[string]decider{}
		for _, name := range targets {
			next[name] = who
		}
		f, err := m.keyedFacts(ctx, s, next, approve)
		if err != nil {
			return KeyDecision{}, err
		}
		out, err := m.keyedTx(ctx, s, &session, targets, f, func(tx pgx.Tx, s *KeyRequestState, may bool) (KeyDecision, error) {
			held, err := liveJudgeHold(ctx, tx, *s)
			if err != nil {
				return KeyDecision{}, err
			}
			for _, name := range targets {
				i := keyIndex(*s, name)
				if i < 0 {
					return KeyDecision{}, record.ErrNotApprover
				}
				k := s.Keys[i]
				if err := record.CheckDecider(record.KindAgentSecret, k.Approver, "", who.login, m.Groups); err != nil {
					return KeyDecision{}, err
				}
				actor, read := f.actors[k.Name]
				if !read || actor.actor != who.actor() {
					return KeyDecision{}, errKeyRetry
				}
				if actor.err != nil {
					return KeyDecision{}, actor.err
				}
				if k.Controller == "judge" && held {
					return KeyDecision{}, ErrJudgeHolds
				}
			}
			if !held {
				if _, err := m.handOverKeysTx(ctx, tx, s, targets, "hold-expired"); err != nil {
					return KeyDecision{}, err
				}
			}
			var last KeyDecisionState
			var requester policy.Requester
			if approve {
				requester, err = m.requester(ctx, tx, f.pre.holder, f.facts)
				if err != nil {
					return KeyDecision{}, err
				}
			}
			for i, name := range targets {
				k, err := pendingKey(s, name, "person")
				if err != nil {
					return KeyDecision{}, err
				}
				if approve && printed[i].ProfileDigest != f.set.Secrets[name].ProfileDigest {
					return KeyDecision{}, profileChanged(f.set, name, who.login)
				}
				if approve {
					if err := m.admitScopedKey(*k, who, f, requester); err != nil {
						return KeyDecision{}, err
					}
				}
				if err := m.writeScopedKey(ctx, tx, *s, k, who, approve, f.set); err != nil {
					return KeyDecision{}, err
				}
				if err := audit(ctx, tx, "request.key-decided", s.EnrollmentID, s.RequestID, nil, who.actor(), auditDetail{"key": name, "result": k.Result, "record_id": k.RecordID}); err != nil {
					return KeyDecision{}, err
				}
				last = *k
			}
			out := KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}, Key: last}
			if !approve {
				err := endKeyParent(ctx, tx, s, "denied", who.actor(), "refused by the key's person")
				out.State = "denied"
				return out, err
			}
			out.Decision, out.AggregateRecordID, out.FinalizeError, err = m.finalizeKeysTx(ctx, tx, s, may, f, requester)
			return out, err
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return out, err
	}
	return KeyDecision{}, errKeyRetry
}

// ReadJudgeKeyOutcome waits behind an in-flight writer before reading its
// durable row. A failed or cancelled read is unknown, not definitely unapplied.
// A successful row with this attempt but no recorded verdict is definitely not
// applied, yet remains spent and must never cause another paid call.
func (m *Machine) ReadJudgeKeyOutcome(ctx context.Context, claim JudgeKeyClaim) (KeyDecisionState, error) {
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return KeyDecisionState{}, err
	}
	defer tx.Rollback(ctx)
	if m.testLandedRead != nil {
		if err := m.testLandedRead(tx.Conn().PgConn().PID()); err != nil {
			return KeyDecisionState{}, err
		}
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout',$1,true)`, fmt.Sprintf("%dms", m.landedWait(ctx).Milliseconds())); err != nil {
		return KeyDecisionState{}, err
	}
	var one int
	if err := tx.QueryRow(ctx, `select 1 from requests where record_id=$1 for share`, claim.RecordID).Scan(&one); err != nil {
		return KeyDecisionState{}, err
	}
	s, err := m.readKeyRequest(ctx, tx, claim.RecordID)
	if err != nil {
		return KeyDecisionState{}, err
	}
	i := keyIndex(s, claim.Name)
	if i < 0 || s.Keys[i].AttemptID != claim.AttemptID {
		return KeyDecisionState{}, record.ErrNotApprover
	}
	return s.Keys[i], nil
}
