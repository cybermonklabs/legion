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

// KeyScope is what a decider was shown. Revision is evidence, not a revision
// precondition: a newer fenced revision may decide an unchanged digest.
type KeyScope struct {
	Digest   string
	Revision int64
}

// JudgeKeyClaim is the durable permission for one model call. A caller must
// obtain it before calling the model and retain it unchanged for result writes.
// An uncertain claim is spent; read it back, never claim or call it again.
type JudgeKeyClaim struct {
	RecordID, Name, AttemptID string
	JudgeUntil                time.Time
	Scope                     KeyScope
}

// JudgeKeyResult is one call's output, not a request-wide verdict. Only an
// ordinary grant or deny is terminal. Every other output records no verdict.
// Detail contains bounded, non-secret evidence supplied by the runner.
type JudgeKeyResult struct {
	Model, Purpose, Verdict, Reason, Error string
	Detail                                 map[string]any
	Denial                                 JudgeDenial
	// RequestWide marks diagnostics produced by checks over the whole request,
	// rather than by the model call for this key. It changes no decision authority.
	RequestWide bool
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
	ModelScopeDigest, ScopeDigest                                   string
	ModelPolicyRevision, PolicyRevision                             *int64
	HandoverReason, RevokedBy                                       string
	Dismissed                                                       bool
	Authority                                                       record.FrozenAuthority
}

// KeyRequestState retains the stable page record and the separate aggregate.
// JudgeUntil and ExpiresAt are the original deadlines, not a new run's budget.
type KeyRequestState struct {
	RequestID, RecordID, EnrollmentID, State, AggregateRecordID, DecidedBy, Detail string
	JudgeUntil                                                                     *time.Time
	ExpiresAt                                                                      time.Time
	Parent                                                                         record.KeyRequest
	Keys                                                                           []KeyDecisionState
	// These flags use the database clock, including an unswept expired hold.
	JudgeHeld, Expired bool
	parentEnrollmentID string
	// reason is the reason the verified request object gives, which a decision's grant-log line
	// carries.
	reason string
	// holder is the enrollment keyedTx locked the request's row behind, and logged the grant-log
	// line of each audit row its transaction wrote (keyedRow), which keyedTx writes once that
	// transaction has committed. Both are a transaction's own and empty on every other read.
	holder enrollmentRow
	logged []store.GrantLogEvent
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

// errKeyRetry refuses a keyed transaction whose external reads no longer stand: the request
// moved to another enrollment, or a sibling granted since the reads left this transaction the
// finalizer (keyedTx). Each caller reads again, three attempts in all, and answers errKeyRetry at
// that bound. A sibling's grant costs a finalizer one retry at most: once every other key is
// granted, no other grant can land before it.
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

// createKeyPending writes a per-key pending request with Create's one
// request.created detail, the object the post-commit grant-log line also carries.
func (m *Machine) createKeyPending(ctx context.Context, tx pgx.Tx, enr enrollmentRow, r newRequest, obj record.RequestObject, created auditDetail) (Request, error) {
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
	id, err := appendKeyedRecordTx(ctx, tx, record.KeyedBody{Mode: "request", Request: &p}, r.enrollmentID, at, nil)
	if err != nil {
		return Request{}, err
	}
	r.recordID, r.approver = id, record.AggregateApprover
	// The keyed record binds whole seconds. The shared detail must name the
	// deadline the requests row actually holds.
	created["pending_expires_at"] = p.ExpiresAt
	if _, err := tx.Exec(ctx, `insert into requests (id,enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,pending_expires_at,session_id,record_id,judge_until,decision_mode,policy_revision)
  values ($1,$2,$3,'pending',$4,$5,$6,$7,$8,$9,now()+$10::int*interval '1 second','per-key',$11)`,
		r.id, r.enrollmentID, r.reason, r.approver, r.rulesVersion, r.lifetime, p.ExpiresAt, nullable(r.sessionID), id, int(JudgeHold/time.Second), nullable(r.policyRevision)); err != nil {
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
	if err := audit(ctx, tx, "request.created", r.enrollmentID, r.id, nil, "session:"+r.enrollmentID, created); err != nil {
		return Request{}, err
	}
	return Request{ID: r.id, State: "pending", RecordID: &id, Approver: new(record.AggregateApprover), Secrets: r.decisions, LifetimeSeconds: r.lifetime, JudgeDeciding: true}, nil
}

// ReadKeyRequest reads exact durable state, including spent attempts and
// completed decisions. An error is unknown, never a denial or permission to call.
func (m *Machine) ReadKeyRequest(ctx context.Context, recordID string) (KeyRequestState, error) {
	return m.readKeyRequest(ctx, m.Store.Pool, recordID)
}

// KeyScope captures one name's shown scope from the same set used to build its
// model input or person page. The accepted lifetime never follows new defaults.
func (m *Machine) KeyScope(ctx context.Context, recordID, name string) (*policy.Set, KeyScope, error) {
	s, err := m.ReadKeyRequest(ctx, recordID)
	if err != nil {
		return nil, KeyScope{}, err
	}
	if keyIndex(s, name) < 0 {
		return nil, KeyScope{}, record.ErrNotApprover
	}
	set := m.Policy.Get()
	return set, KeyScope{Digest: keyScopeDigest(set, s, name), Revision: set.Head.Revision}, nil
}

func keyScopeDigest(set *policy.Set, s KeyRequestState, name string) string {
	return ScopeDigest(set, s.RecordID, []string{name}, &s.Parent.LifetimeSeconds)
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
  coalesce(r.judge_until>clock_timestamp(),false),r.pending_expires_at<=clock_timestamp(),coalesce(r.decided_by,''),coalesce(r.decision_detail,'')
  from requests r join credential_requests cr on cr.id=r.record_id where r.record_id=$1`, recordID).Scan(&s.RequestID, &s.EnrollmentID, &s.State, &mode, &s.AggregateRecordID, &s.JudgeUntil, &s.ExpiresAt, &canonical, &at, &s.parentEnrollmentID, &s.JudgeHeld, &s.Expired, &s.DecidedBy, &s.Detail); err != nil {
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
	s.reason = obj.Reason
	rows, err := q.Query(ctx, `select name,decision,coalesce(key_approver,''),key_lifetime_seconds,coalesce(key_controller,''),coalesce(key_result,''),coalesce(model_attempt,''),coalesce(model_attempt_id::text,''),model_attempted_at,
  coalesce(key_actor,''),coalesce(decision_record_id,''),key_decided_at,coalesce(judge_purpose,''),coalesce(judge_model,''),coalesce(judge_verdict,''),coalesce(judge_reason,''),coalesce(judge_error,''),coalesce(key_notify,''),handed_over_at,coalesce(handover_reason,''),key_revoked_at,coalesce(key_revoked_by,''),airlock_digest,airlock_kind,coalesce(target_account,''),target_repositories,github_app_field,github_app_read_only,coalesce(model_scope_digest,''),model_policy_revision,coalesce(key_scope_digest,''),key_policy_revision,key_dismissed_at is not null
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
		if err := rows.Scan(&k.Name, &k.Decision, &k.Approver, &k.LifetimeSeconds, &k.Controller, &k.Result, &k.Attempt, &k.AttemptID, &k.AttemptedAt, &k.Actor, &k.RecordID, &k.DecidedAt, &k.Purpose, &k.Model, &k.Verdict, &k.Reason, &k.Error, &k.Notify, &k.HandedOverAt, &k.HandoverReason, &k.RevokedAt, &k.RevokedBy, &digest, &raw, &projected.Target.Account, &projected.Target.Repositories, &projected.GitHubAppField, &projected.GitHubAppReadOnly, &k.ModelScopeDigest, &k.ModelPolicyRevision, &k.ScopeDigest, &k.PolicyRevision, &k.Dismissed); err != nil {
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
	// approve is whether the facts are an approval's: its fence needs the head's full validation
	// (fence's aged), and a granted sibling whose actor the facts did not read is a retry.
	approve bool
}

type keyActorFacts struct {
	actor string
	err   error
}

// recordedDecider is the decider of a key decision recorded under actor: the model judge
// (byJudge) for a judge's actor (record.JudgeLogin), and otherwise the person whose login the
// actor names (record.ActorLogin).
func recordedDecider(actor string) decider {
	if model, judge := record.JudgeLogin(actor); judge {
		return byJudge(model)
	}
	return decider{login: record.ActorLogin(actor)}
}

// All calls that can reach Dispatch precede BeginTx. Each scoped actor is
// checked on its own name, while requester facts cover automatic companions too.
func (m *Machine) keyedFacts(ctx context.Context, s KeyRequestState, next map[string]decider, approve bool) (keyedFacts, error) {
	f := keyedFacts{set: m.Policy.Get(), actors: make(map[string]keyActorFacts, len(s.Keys)), approve: approve}
	var err error
	f.pre, err = m.readRowFacts(ctx, decisionKey, s.RecordID)
	if err != nil {
		return f, err
	}
	judge, checkDenial := false, false
	for _, who := range next {
		judge = judge || who.isJudge()
		checkDenial = checkDenial || who.isJudge() && who.denial == DeniedByCheck
	}
	// A model's ordinary refusal does not ask Dispatch the requester's member
	// kind. A deterministic check repeats that read, as an approval does.
	if approve || checkDenial {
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
			who = recordedDecider(k.Actor)
		}
		pre := f.pre
		pre.names = []string{k.Name}
		var actorErr error
		if approve || !who.isJudge() {
			_, actorErr = m.decisionFacts(ctx, s.RecordID, who, pre, f.set)
		}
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
	if approve || judge {
		f.facts, err = m.projectFacts(ctx, f.pre.holder, f.pre.names, f.set)
	}
	return f, err
}

// keyedTx locks enrollment, parent, then only target keys (sorted). Siblings
// remain unlocked SELECTs, so the parent is the sole key-result serialization.
// The first two locks are a whole request's decision's too (lockDecisionRows), read here on the
// statement's clock (decidedAtStatement), the clock every read of a per-key request's hold and
// deadline takes. Once the transaction has committed it writes the grant-log line of each audit
// row change wrote (KeyRequestState.logged); a transaction that rolls back, or whose commit is
// uncertain, writes none.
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
	locked, err := m.lockDecisionRows(ctx, tx, initial.RecordID, decidedAtStatement)
	if err != nil {
		return KeyDecision{}, err
	}
	if locked.holder != locked.enr.ID || locked.enr.ID != initial.EnrollmentID || f.pre.holder.ID != "" && locked.enr.ID != f.pre.holder.ID {
		return KeyDecision{}, errKeyRetry
	}
	if err := locked.settled(); err != nil {
		return KeyDecision{}, err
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
	s.holder = locked.enr
	// Settled targets answer terminal even on a stale replica. No fence, scope
	// comparison or append may precede this check.
	for _, name := range targets {
		i := keyIndex(s, name)
		if i < 0 || s.Keys[i].Result != "pending" {
			return KeyDecision{}, ErrTerminal
		}
	}
	if f.set != nil {
		if err := m.fence(ctx, tx, f.set, f.approve); err != nil {
			return KeyDecision{}, err
		}
		if err := m.factsHeld(f.facts); err != nil {
			return KeyDecision{}, err
		}
	}
	// The transaction that leaves no key undecided is the finalizer (finalizeKeysTx), which
	// checks each granted sibling against the external standing read for its actor. A sibling
	// granted since those reads needs its standing read first, so retry before writing our own
	// result. A transaction that leaves another key undecided assembles nothing and reads no
	// sibling's standing, so a sibling granted since its reads changes nothing it writes.
	if f.approve && finalizes(s, targets) {
		for _, k := range s.Keys {
			if facts, read := f.actors[k.Name]; k.Result == "granted" && (!read || facts.actor != k.Actor) {
				return KeyDecision{}, errKeyRetry
			}
		}
	}
	out, err := change(tx, &s, locked.mayGrant)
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
	for _, ev := range s.logged {
		store.LogGrantEvent(m.logger(), ev)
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

// finalizes reports whether a transaction that decides targets leaves no approval key of s
// undecided: the one transaction that assembles the request (finalizeKeysTx).
func finalizes(s KeyRequestState, targets []string) bool {
	for _, k := range s.Keys {
		if k.Decision == policy.Approval && k.Result != "granted" && !slices.Contains(targets, k.Name) {
			return false
		}
	}
	return true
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
func (m *Machine) ClaimJudgeKey(ctx context.Context, recordID, name string, shown KeyScope) (JudgeKeyClaim, error) {
	var claim JudgeKeyClaim
	if !record.ValidID(shown.Digest) {
		return claim, ErrScopeChanged
	}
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
			tag, err := tx.Exec(ctx, `update request_secrets set model_attempt='claimed',model_attempt_id=$3,model_attempted_at=clock_timestamp(),model_scope_digest=$4,model_policy_revision=$5 where request_id=$1 and name=$2 and model_attempt is null`, s.RequestID, name, id, shown.Digest, nullable(shown.Revision))
			if err != nil {
				return KeyDecision{}, err
			}
			if tag.RowsAffected() != 1 {
				return KeyDecision{}, ErrTerminal
			}
			claim = JudgeKeyClaim{RecordID: recordID, Name: name, AttemptID: id, JudgeUntil: *s.JudgeUntil, Scope: shown}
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
	if Purpose(r.Purpose).Known() {
		purpose = r.Purpose
	}
	if r.Error == "" && purpose == string(PurposeOrdinary) && (r.Verdict == "grant" || r.Verdict == "deny") {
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
	verdict, _ := normalKeyResult(result)
	if verdict == "none" {
		return m.SaveJudgeKeyEvidence(ctx, claim, result, "")
	}
	who := byJudge(result.Model)
	who.denial = result.Denial
	return fenced(ctx, m, func(ctx context.Context) (KeyDecision, error) {
		for range 3 {
			s, err := m.ReadKeyRequest(ctx, claim.RecordID)
			if err != nil {
				return KeyDecision{}, err
			}
			reads, cancel := m.decisionReads(ctx, who)
			f, err := m.keyedFacts(reads, s, map[string]decider{claim.Name: who}, verdict == "grant")
			cancel()
			if err != nil {
				// No authority transaction began. Save the paid answer without
				// pretending that its required reads or a policy fence passed.
				out, saveErr := m.SaveJudgeKeyEvidence(ctx, claim, result, err.Error())
				out.AdmissionError = err
				return out, saveErr
			}
			out, err := m.keyedTx(ctx, s, nil, []string{claim.Name}, f, func(tx pgx.Tx, s *KeyRequestState, mayGrant bool) (KeyDecision, error) {
				k, err := matchingJudgeKey(ctx, tx, s, claim)
				if err != nil {
					return KeyDecision{}, err
				}
				if claim.Scope.Digest != keyScopeDigest(f.set, *s, claim.Name) {
					return KeyDecision{}, ErrScopeChanged
				}
				requester, err := m.requester(ctx, tx, f.pre.holder, f.facts)
				if err != nil {
					return KeyDecision{}, err
				}
				var admission error
				if result.Denial == DeniedByCheck && verdict == "deny" {
					admission = m.keyCheckDenial(*s, who, f, requester)
				} else {
					admission = m.admitScopedKey(*k, who, f, requester)
				}
				var denied *policyDenial
				if admission != nil && !errors.As(admission, &denied) {
					return KeyDecision{}, admission
				}
				if err := writeJudgeEvidence(ctx, tx, s, k, result, ""); err != nil {
					return KeyDecision{}, err
				}
				if denied == nil {
					if err := m.writeScopedKey(ctx, tx, *s, k, who, verdict == "grant", f.set); err != nil {
						return KeyDecision{}, err
					}
				}
				if err := auditJudgeKey(ctx, tx, s, *k, result, f.set.Head.Revision, false); err != nil {
					return KeyDecision{}, err
				}
				out := KeyDecision{Decision: Decision{RequestID: s.RequestID, State: "pending"}, Key: *k, AdmissionError: admission}
				if denied != nil {
					err := endKeyParent(ctx, tx, s, PolicyDeniedActor, denied.Error(), f.set)
					out.State, out.Detail = "denied", denied.Error()
					return out, err
				}
				if verdict == "deny" {
					detail := judgeKeyRefusal(claim.Name, result.Reason)
					err := endKeyParent(ctx, tx, s, who.actor(), detail, f.set)
					out.State, out.Detail = "denied", detail
					return out, err
				}
				d, err := m.finalizeKeysTx(ctx, tx, s, mayGrant, f, requester)
				d.Key, d.AdmissionError = *k, admission
				return d, err
			})
			if errors.Is(err, errKeyRetry) {
				continue
			}
			return out, err
		}
		return KeyDecision{}, errKeyRetry
	})
}

func matchingJudgeKey(ctx context.Context, tx pgx.Tx, s *KeyRequestState, claim JudgeKeyClaim) (*KeyDecisionState, error) {
	k, err := pendingKey(s, claim.Name, "judge")
	if err != nil {
		return nil, err
	}
	held, err := liveJudgeHold(ctx, tx, *s)
	if err != nil {
		return nil, err
	}
	if !held || s.JudgeUntil == nil || !s.JudgeUntil.Equal(claim.JudgeUntil) {
		return nil, ErrJudgeHoldEnded
	}
	if k.Attempt != "claimed" || k.AttemptID != claim.AttemptID || k.Verdict != "" {
		return nil, ErrTerminal
	}
	if claim.Scope.Digest != k.ModelScopeDigest {
		return nil, ErrScopeChanged
	}
	return k, nil
}

// SaveJudgeKeyEvidence saves an already-paid answer after a rolled-back
// authority transaction. It grants nothing, takes no policy fence, never clears
// a claim, and cannot change a terminal parent or overwrite a recorded answer.
func (m *Machine) SaveJudgeKeyEvidence(ctx context.Context, claim JudgeKeyClaim, result JudgeKeyResult, failure string) (KeyDecision, error) {
	if result.Model == "" || claim.AttemptID == "" {
		return KeyDecision{}, record.ErrNotApprover
	}
	for range 3 {
		s, err := m.ReadKeyRequest(ctx, claim.RecordID)
		if err != nil {
			return KeyDecision{}, err
		}
		out, err := m.keyedTx(ctx, s, nil, []string{claim.Name}, keyedFacts{}, func(tx pgx.Tx, s *KeyRequestState, _ bool) (KeyDecision, error) {
			k, err := matchingJudgeKey(ctx, tx, s, claim)
			if err != nil {
				return KeyDecision{}, err
			}
			if err := writeJudgeEvidence(ctx, tx, s, k, result, failure); err != nil {
				return KeyDecision{}, err
			}
			if err := auditJudgeKey(ctx, tx, s, *k, result, 0, failure != ""); err != nil {
				return KeyDecision{}, err
			}
			return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}, Key: *k}, nil
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return out, err
	}
	return KeyDecision{}, errKeyRetry
}

func writeJudgeEvidence(ctx context.Context, tx pgx.Tx, s *KeyRequestState, k *KeyDecisionState, result JudgeKeyResult, failure string) error {
	verdict, purpose := normalKeyResult(result)
	keyError := result.Error
	if failure != "" {
		keyError = failure
	}
	reason, keyError := record.Sanitize(result.Reason, record.MaxReasonRunes), record.Sanitize(keyError, record.MaxReasonRunes)
	tag, err := tx.Exec(ctx, `update request_secrets set judge_model=$3,judge_verdict=$4,judge_purpose=$5,judge_reason=$6,judge_error=$7 where request_id=$1 and name=$2 and key_result='pending' and key_controller='judge' and judge_verdict is null`,
		s.RequestID, k.Name, result.Model, verdict, nullable(purpose), nullable(reason), nullable(keyError))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTerminal
	}
	k.Model, k.Verdict, k.Purpose, k.Reason, k.Error = result.Model, verdict, purpose, reason, keyError
	return nil
}

// keyedRow is the grant-log line of one audit row of kind, by actor and with detail, that a
// keyedTx transaction writes for s: the enrollment the transaction locked, the request and the
// row's detail (grantLogEvent). The caller appends it to s.logged once the row is written, and
// adds what else it had in hand; keyedTx writes it once the transaction commits.
func (s *KeyRequestState) keyedRow(kind, actor string, detail auditDetail) store.GrantLogEvent {
	ev := grantLogEvent(kind, actor, s.holder)
	ev.RequestID, ev.Raw = s.RequestID, rawJSON(detail)
	return ev
}

func auditJudgeKey(ctx context.Context, tx pgx.Tx, s *KeyRequestState, k KeyDecisionState, result JudgeKeyResult, revision int64, admissionFailed bool) error {
	detail := judgedDetail(result.Detail)
	detail["key"], detail["attempt_id"], detail["purpose"], detail["verdict"] = k.Name, k.AttemptID, k.Purpose, k.Verdict
	detail["reason"], detail["error"], detail["model"] = k.Reason, k.Error, k.Model
	// Only one-key model diagnostics may reach a partial owner projection.
	// Admission errors and pre-model checks can depend on any companion key.
	reasonScope, errorScope := "key", "key"
	if result.RequestWide || result.Denial == DeniedByCheck {
		reasonScope, errorScope = "request", "request"
	}
	if admissionFailed {
		errorScope = "request"
	}
	detail["reason_scope"], detail["error_scope"] = reasonScope, errorScope
	detail["applied"], detail["key_result"] = k.Result != "pending", k.Result
	detail["record_id"], detail["decision_record_id"] = s.RecordID, k.RecordID
	detail["model_scope_digest"] = k.ModelScopeDigest
	if k.ModelPolicyRevision != nil {
		detail["model_policy_revision"] = revisionText(*k.ModelPolicyRevision)
	}
	if revision != 0 {
		detail["policy_revision"], detail["scope_digest"] = revisionText(revision), k.ModelScopeDigest
	}
	actor := record.JudgeActor(result.Model)
	if err := audit(ctx, tx, judgedKind, s.EnrollmentID, s.RequestID, nil, actor, detail); err != nil {
		return err
	}
	s.logged = append(s.logged, s.keyedRow(judgedKind, actor, detail))
	return nil
}

// Repeat a run's deterministic refusal for every name before a judge-only
// guard on another key can hide a permanent policy denial.
func (m *Machine) keyCheckDenial(s KeyRequestState, who decider, f keyedFacts, requester policy.Requester) error {
	if f.restricted {
		return &policyDenial{name: s.Keys[0].Name, reason: policy.CallerReason(policy.ReasonRestrictedMember)}
	}
	var first error
	for _, k := range s.Keys {
		err := currentPolicyAdmits([]requestedSecret{requestedOfKey(k)}, f.set, requester, who, k.Approver, &s.Parent.LifetimeSeconds)
		var denied *policyDenial
		if errors.As(err, &denied) {
			return denied
		}
		if first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	return ErrJudgeCheckNoLongerDenies
}

func judgeKeyRefusal(name, reason string) string {
	const end = ". This request will not be granted. Tell whoever gave you this work."
	return "the model judge refused this request: " + name + ": " + record.Sanitize(reason, record.MaxReasonRunes-len(name)-len(end)-40) + end
}

// admitScopedKey is the first refusal of the stages of scopedKeyAdmission, run in their order:
// whether who's decision of k, a scoped key, may be written or stand under f's set for requester.
func (m *Machine) admitScopedKey(k KeyDecisionState, who decider, f keyedFacts, requester policy.Requester) error {
	for _, stage := range m.scopedKeyAdmission(k, who, f, requester) {
		if err := stage(); err != nil {
			return err
		}
	}
	return nil
}

// scopedKeyAdmission is the checks of who's decision of k, a scoped key, under f's set for
// requester, each a stage of its own. The first is what keyedFacts read of Dispatch for k's
// decider before the transaction: errKeyRetry where f holds another actor's facts, a retry that
// ends nothing, and otherwise that read's failure or refusal. The others need nothing of that read,
// so each runs whether or not it failed: the requester restricted, the policy's current admission
// of k by who (currentPolicyAdmits), k still served from the source its decision froze, the
// judge's tier and max-grant for a judge's decision (judgeStillDecides) or the person's standing
// with k's approver (record.CheckDecider), and the target k's profile admits (checkTarget). A
// decision takes the first refusal (admitScopedKey); the final grant chooses among them all
// (finalKeyRefusal), so a failed read never hides a refusal of the same key that ends it.
func (m *Machine) scopedKeyAdmission(k KeyDecisionState, who decider, f keyedFacts, requester policy.Requester) []func() error {
	return []func() error{
		func() error {
			actor, read := f.actors[k.Name]
			if !read || actor.actor != who.actor() {
				return errKeyRetry
			}
			return actor.err
		},
		func() error {
			if f.restricted {
				return &policyDenial{name: k.Name, reason: policy.ReasonRestrictedMember}
			}
			return nil
		},
		func() error {
			return currentPolicyAdmits([]requestedSecret{requestedOfKey(k)}, f.set, requester, who, k.Approver, k.LifetimeSeconds)
		},
		func() error {
			served, ok := f.set.Secrets[k.Name]
			if !ok {
				return noLongerServed(k.Name)
			}
			if !m.sourceRule().counts(k.Authority.Source, served.Source) {
				return sourceMoved(k.Name)
			}
			return nil
		},
		func() error {
			if who.isJudge() {
				return judgeStillDecides(f.set, k.Name, k.LifetimeSeconds)
			}
			return record.CheckDecider(record.KindAgentSecret, k.Approver, "", who.login, m.Groups)
		},
		func() error {
			return checkTarget(f.set, []string{k.Name}, k.Authority.Target)
		},
	}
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
	id, err := appendKeyedRecordTx(ctx, tx, record.KeyedBody{Mode: "scoped-key", Scoped: &body}, s.parentEnrollmentID, now, &record.TerminalEvent{Event: event, Actor: who.actor(), Login: who.login})
	if err != nil {
		return err
	}
	reach := (*kindReach)(authority.Kind)
	digest := keyScopeDigest(set, s, k.Name)
	tag, err := tx.Exec(ctx, `update request_secrets set key_result=$3,key_actor=$4,key_decided_at=$5,decision_record_id=$6,airlock_digest=$7,airlock_kind=$8::jsonb,key_scope_digest=$9,key_policy_revision=$10 where request_id=$1 and name=$2 and key_result='pending'`, s.RequestID, k.Name, result, who.actor(), now, id, authority.ProfileDigest, reach.column(), digest, set.Head.Revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTerminal
	}
	k.Result, k.Actor, k.RecordID, k.DecidedAt, k.Authority = result, who.actor(), id, &now, authority
	k.ScopeDigest, k.PolicyRevision = digest, new(set.Head.Revision)
	return nil
}

// endKeyParent denies the per-key parent s in tx, once, as actor with detail: its requests row, its
// record's denied event and its request.denied audit row, whose grant-log line keyedTx writes once
// tx commits. A parent no longer pending is ErrTerminal.
func endKeyParent(ctx context.Context, tx pgx.Tx, s *KeyRequestState, actor, detail string, set *policy.Set) error {
	tag, err := tx.Exec(ctx, `update requests set state='denied',decided_at=now(),decided_by=$2,decision_detail=$3,policy_revision=$4 where id=$1 and state='pending'`, s.RequestID, actor, nullable(detail), set.Head.Revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrTerminal
	}
	if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id,event,actor,detail) values ($1,'denied',$2,$3)`, s.RecordID, actor, nullable(detail)); err != nil {
		return err
	}
	row := auditDetail{"detail": detail, "record_id": s.RecordID, "policy_revision": revisionText(set.Head.Revision)}
	if err := audit(ctx, tx, "request.denied", s.EnrollmentID, s.RequestID, nil, actor, row); err != nil {
		return err
	}
	s.State, s.DecidedBy, s.Detail = "denied", actor, detail
	s.logged = append(s.logged, s.decisionRow("request.denied", actor, "", detail, set, row))
	return nil
}

// decisionRow is the grant-log line of s's decision, the request.granted or request.denied row
// kind that actor decided, with grant (none for a denial) and detail, under set: keyedRow, and the
// request's state, approver, who decided it, its lifetime, its reason and its detail, as a whole
// request's decision line carries them (applyDecisionAttempt).
func (s *KeyRequestState) decisionRow(kind, actor, grant, detail string, set *policy.Set, row auditDetail) store.GrantLogEvent {
	ev := s.keyedRow(kind, actor, row)
	ev.GrantID, ev.State, ev.Approver, ev.DecidedBy = grant, s.State, s.Parent.Approver, actor
	ev.LifetimeSeconds, ev.Reason, ev.Detail = s.Parent.LifetimeSeconds, s.reason, detail
	ev.PolicyRevision = revisionText(set.Head.Revision)
	return ev
}

// finalizeKeysTx assembles s, the request tx locked, once no approval key of it is undecided: the
// aggregate record and its grant when every key passes its current authority (mayGrant, f, under
// requester), or the request's denial where a key's refusal is one a release ends a per-key grant
// of that key on (perKeyRefusalEnds), so that restoring what the refusal took away never turns the
// key decisions it overrode into a grant. It answers the request's state as it leaves it. A
// refusal a later attempt can pass leaves the request pending and is the answer's FinalizeError,
// with every key decision tx already wrote kept for tx to commit; the error it returns aborts tx.
// A request that still has a key undecided is answered pending, untouched.
func (m *Machine) finalizeKeysTx(ctx context.Context, tx pgx.Tx, s *KeyRequestState, mayGrant bool, f keyedFacts, requester policy.Requester) (KeyDecision, error) {
	pending := func(blocked error) (KeyDecision, error) {
		return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}, FinalizeError: blocked}, nil
	}
	denied := func(detail string) (KeyDecision, error) {
		err := endKeyParent(ctx, tx, s, PolicyDeniedActor, detail, f.set)
		return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: "denied", Detail: detail}}, err
	}
	if !finalizes(*s, nil) {
		return pending(nil)
	}
	if !mayGrant {
		return denied("the requesting enrollment is no longer live")
	}
	var a record.Aggregate
	a.Request, a.Parent, a.Approver, a.LifetimeSeconds = s.Parent.Request, s.RecordID, record.AggregateApprover, s.Parent.LifetimeSeconds
	// A refusal that ends any key's decision ends the request however the other keys read: a cause
	// on one key that can pass later, such as its approver's stale group read, is answered only
	// once every check of its own key (finalKeyRefusal) and every other key have been read, so it
	// leaves no ending refusal of that key or another unapplied behind it.
	var blocked error
	block := func(err error) {
		if blocked == nil {
			blocked = err
		}
	}
	for _, k := range s.Keys {
		if k.RevokedAt != nil {
			block(ErrGrantChainInvalid)
			continue
		}
		if refusal := m.finalKeyRefusal(k, s.Parent.LifetimeSeconds, f, requester); refusal.err != nil {
			if refusal.ends {
				return denied(keyDenial(f.set, requester, k.Name, refusal.err))
			}
			block(refusal.err)
			continue
		}
		if k.Decision == policy.Automatic {
			a.Automatic = append(a.Automatic, record.AutomaticKey{Name: k.Name, Authority: k.Authority})
		} else {
			a.Keys = append(a.Keys, record.ScopedReference{Name: k.Name, RecordID: k.RecordID})
		}
	}
	if blocked != nil {
		return pending(blocked)
	}
	// A savepoint lets a failed full-chain check leave the independently
	// completed key and its audit durable, but no candidate aggregate or grant.
	candidate, err := tx.Begin(ctx)
	if err != nil {
		return KeyDecision{}, err
	}
	defer candidate.Rollback(ctx)
	at, err := keyedRecordTime(ctx, candidate)
	if err != nil {
		return pending(err)
	}
	id, err := appendKeyedRecordTx(ctx, candidate, record.KeyedBody{Mode: "aggregate", Aggregate: &a}, s.parentEnrollmentID, at, &record.TerminalEvent{Event: "approved", Actor: record.AggregateActor})
	if err != nil {
		return pending(err)
	}
	tag, err := candidate.Exec(ctx, `update requests set state='granted',aggregate_record_id=$2,decided_at=now(),decided_by=$3,policy_revision=$4 where id=$1 and state='pending'`, s.RequestID, id, record.AggregateActor, f.set.Head.Revision)
	if err != nil {
		return pending(err)
	}
	if tag.RowsAffected() != 1 {
		return pending(ErrTerminal)
	}
	if _, err := candidate.Exec(ctx, `insert into credential_request_events (record_id,event,actor) values ($1,'approved',$2)`, s.RecordID, record.AggregateActor); err != nil {
		return pending(err)
	}
	chain := store.ChainVerifierTx(candidate, record.KindAgentSecret, m.Audience, m.Skew)
	chain.EdgeAudience, chain.JudgeSeconds, chain.Groups = m.EdgeAudience, f.set.JudgeSeconds, m.Groups
	if _, err := chain.VerifyAggregate(ctx, id); err != nil {
		return pending(grantChainError(err))
	}
	grant, err := insertGrant(ctx, candidate, s.RequestID, s.EnrollmentID, record.AggregateApprover, new(s.Parent.LifetimeSeconds))
	if err != nil {
		return pending(err)
	}
	row := auditDetail{"record_id": s.RecordID, "aggregate_record_id": id, "policy_revision": revisionText(f.set.Head.Revision)}
	if err := audit(ctx, candidate, "request.granted", s.EnrollmentID, s.RequestID, &grant, record.AggregateActor, row); err != nil {
		return pending(err)
	}
	if err := candidate.Commit(ctx); err != nil {
		return KeyDecision{}, err
	}
	s.State, s.AggregateRecordID = "granted", id
	s.logged = append(s.logged, s.decisionRow("request.granted", record.AggregateActor, grant, "", f.set, row))
	return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: "granted", GrantID: grant}, AggregateRecordID: id}, nil
}

// finalKeyRefusal is the refusal of key k at its request's final grant, for lifetime, the seconds
// the request asks, under f's set for requester, and whether it ends k's decision
// (perKeyRefusalEnds); none where k still holds its current authority. It is the one
// chooseKeyRefusal picks among k's checks, each under f's set: an automatic key's re-check as a
// release makes it (stillAllowed), each stage of a scoped key's admission by the decider who
// decided it (scopedKeyAdmission), and then for either the reach its decision froze
// (frozenReachAllowed) and the key's max-grant over that lifetime. So a refusal a later read can
// lift, such as its approver's stale group read or a failed read of Dispatch for its decider, never
// hides the same key's refusal that ends its decision.
func (m *Machine) finalKeyRefusal(k KeyDecisionState, lifetime int, f keyedFacts, requester policy.Requester) keyRefusal {
	actor := ""
	if k.Decision != policy.Automatic {
		actor = record.ActorLogin(k.Actor)
	}
	refusal := func(err error) keyRefusal {
		return perKeyRefusalEnds(f.set, k.Name, k.Actor, err)
	}
	admission := make([]func() keyRefusal, 0, 8)
	if k.Decision == policy.Automatic {
		admission = append(admission, func() keyRefusal {
			return refusal(stillAllowed(f.set, m.sourceRule(), k.Name, k.Authority.Source, k.Decision, "", &lifetime, requester))
		})
	} else {
		for _, stage := range m.scopedKeyAdmission(k, recordedDecider(k.Actor), f, requester) {
			admission = append(admission, func() keyRefusal { return refusal(stage()) })
		}
	}
	return chooseKeyRefusal(
		append(admission,
			func() keyRefusal {
				return refusal(frozenReachAllowed(f.set, requestedOfKey(k), actor))
			},
			func() keyRefusal {
				if limit, over := overMaxGrant(f.set, k.Name, &lifetime); over {
					return refusal(fmt.Errorf("%w: %s now allows grants of at most %s, shorter than this request asks", ErrGrantRequiresLifetime, k.Name, limit))
				}
				return keyRefusal{}
			},
		)...,
	)
}

// keyDenial is the detail of the denial of a per-key request for key name, refused under set for
// requester with err, a refusal that ends the key's decision (perKeyRefusalEnds). The session is
// told it of a request that never had a grant, so it is a request's words and never a release's
// (ErrGrantNotLive's "grant is expired, revoked, or its session ended"): the policy's own denial
// (*policyDenial), in the words currentPolicyAdmits gives one where set denies the name; and for
// every other refusal, that the decision on name no longer stands, in the refusal's own words
// (ownWords).
func keyDenial(set *policy.Set, requester policy.Requester, name string, err error) string {
	var refused *policyDenial
	if errors.As(err, &refused) {
		return refused.Error()
	}
	if d, evalErr := set.Evaluate(name, requester); evalErr == nil && d.Outcome == policy.Deny {
		return (&policyDenial{name: name, reason: policy.CallerReason(d.Reason)}).Error()
	}
	return "the decision on " + name + " no longer stands: " + ownWords(err)
}

// ownWords is err's text without the text of each error it wraps ahead of its own words, as
// fmt.Errorf's leading %w verbs put them ("%w: %w: ..."): those say what kind of refusal it is,
// ErrGrantNotLive's a grant's, and the rest says which key and why.
func ownWords(err error) string {
	text := err.Error()
	var leads []error
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		leads = wrapped.Unwrap()
	case interface{ Unwrap() error }:
		leads = []error{wrapped.Unwrap()}
	}
	for _, lead := range leads {
		text = strings.TrimPrefix(text, lead.Error()+": ")
	}
	return text
}

// FinalizeKeyRequest retries only aggregate assembly, never a key's model work.
func (m *Machine) FinalizeKeyRequest(ctx context.Context, recordID string) (KeyDecision, error) {
	return fenced(ctx, m, func(ctx context.Context) (KeyDecision, error) {
		return m.finalizeKeyRequest(ctx, recordID)
	})
}

func (m *Machine) finalizeKeyRequest(ctx context.Context, recordID string) (KeyDecision, error) {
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
			return m.finalizeKeysTx(ctx, tx, s, may, f, requester)
		})
		if errors.Is(err, errKeyRetry) {
			continue
		}
		return out, err
	}
	return KeyDecision{}, errKeyRetry
}

// HandOverJudgeKeys moves only unresolved target keys, once. The judge's runner names the keys
// whose calls it has settled; an empty list is the due-hold sweep's alone (dueOnly), which hands
// over every unresolved key of a hold that has ended, since an empty list from a runner would
// hand over another run's claim that is still in flight. The reason is request-scoped: it may
// combine diagnostics from multiple keys. dueOnly refuses early handover and preserves the
// original hold.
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

// handoverActor is what a key's hand-over to its person records as having made it.
const handoverActor = "broker:handover"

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
		row := auditDetail{"key": name, "reason": reason, "notify": k.Notify}
		if err := audit(ctx, tx, "request.key-handed-over", s.EnrollmentID, s.RequestID, nil, handoverActor, row); err != nil {
			return nil, err
		}
		s.logged = append(s.logged, s.keyedRow("request.key-handed-over", handoverActor, row))
		moved = append(moved, *k)
	}
	return moved, nil
}

// PersonKeyScope binds an action to the per-name scope digest printed on the page.
// A missing digest is not a wildcard, on either an approval or a denial.
type PersonKeyScope struct{ Name, ScopeDigest string }

// ApplyPersonKeyDecision decides exactly the printed names a broker page binds.
// It rechecks the browser session and each frozen approver; it never expands a
// stale page to include newly actionable keys. A due hold is materialized first.
func (m *Machine) ApplyPersonKeyDecision(ctx context.Context, recordID string, scopes []PersonKeyScope, approve bool, session store.BrowserSessionRef) (KeyDecision, error) {
	return fenced(ctx, m, func(ctx context.Context) (KeyDecision, error) {
		return m.applyPersonKeyDecision(ctx, recordID, scopes, approve, session)
	})
}

func (m *Machine) applyPersonKeyDecision(ctx context.Context, recordID string, scopes []PersonKeyScope, approve bool, session store.BrowserSessionRef) (KeyDecision, error) {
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
				if printed[i].ScopeDigest != keyScopeDigest(f.set, *s, name) {
					return KeyDecision{}, ErrScopeChanged
				}
				if approve {
					if err := m.admitScopedKey(*k, who, f, requester); err != nil {
						var denied *policyDenial
						if errors.As(err, &denied) {
							endErr := endKeyParent(ctx, tx, s, PolicyDeniedActor, denied.Error(), f.set)
							return KeyDecision{Decision: Decision{RequestID: s.RequestID, State: "denied", Detail: denied.Error()}}, endErr
						}
						return KeyDecision{}, err
					}
				}
				if err := m.writeScopedKey(ctx, tx, *s, k, who, approve, f.set); err != nil {
					return KeyDecision{}, err
				}
				row := auditDetail{"key": name, "result": k.Result, "record_id": k.RecordID, "scope_digest": k.ScopeDigest, "policy_revision": revisionText(f.set.Head.Revision)}
				if err := audit(ctx, tx, "request.key-decided", s.EnrollmentID, s.RequestID, nil, who.actor(), row); err != nil {
					return KeyDecision{}, err
				}
				s.logged = append(s.logged, s.keyedRow("request.key-decided", who.actor(), row))
				last = *k
			}
			out := KeyDecision{Decision: Decision{RequestID: s.RequestID, State: s.State}, Key: last}
			if !approve {
				err := endKeyParent(ctx, tx, s, who.actor(), "refused by the key's person", f.set)
				out.State = "denied"
				return out, err
			}
			d, err := m.finalizeKeysTx(ctx, tx, s, may, f, requester)
			d.Key = last
			return d, err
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
