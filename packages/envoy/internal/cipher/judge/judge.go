// Package judge decides judge-tier keys in independent bounded model calls.
// Every paid call claims its durable attempt first. A completed result binds
// the scope shown to its decider and commits under the current policy fence.
// Only unresolved keys reach their people after the calls settle; the deadline
// sweep recovers a crashed run without renewing its original hold.
package judge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/clock"
)

// runBudget is how long one run has, taken on the run's clock (Options.Clock) when the run starts
// (D9): the Dispatch phase, bounded at dispatchBound; then the ask read, made only when the reason
// cites an ask and bounded at a dispatchBound of its own; and the model calls, one for each key the
// run decides, made side by side and each bounded at modelBound (model.go), so they take one
// modelBound however many keys a request names; with room left over for everything else a run asks
// of the request machine.
const runBudget = 35 * time.Second

// dispatchBound is how long one read of Dispatch has. The Dispatch phase is one: every read of
// Dispatch before the ask — the policy check's (Requests.JudgePolicy reads what Dispatch holds of
// a tagged name), the project check's (Requests.JudgeProject) and each of Runner.issue's GETs —
// runs under one requests.JudgeDispatchOn, armed on the run's clock, so they share one bound. It
// is requests.JudgeDispatchBound, the bound the decision's own reads of Dispatch run under too.
// Runner.ask's own GET gets a bound of its own, because it is a second read and not part of the
// first.
//
// The bounds sit together because they have to add up: two of 5 seconds and modelBound's 20 of
// the 35 runBudget gives leave the run 5 seconds after the worst case, a Dispatch phase and an ask
// read that each spend their whole bound and a model call that then times out. In those 5 seconds
// the run persists each key's result. Its current-authority reads share the machine's
// Dispatch bound and leave requests.JudgeRowReserve for the transaction. Recovery reads
// use rowContext, so cancellation cannot turn an uncertain write into a false denial.
//
// The per-call bounds of the two clients are backstops under this and not the phase's bound:
// cmd/cipherd's judgeDispatchTimeout is http.Client.Timeout, which is per Do, and Issue makes up
// to three calls; the project-access client bounds each of its calls at 10 s, and a project read
// can make one per project. Either client alone would let the phase run far past the arithmetic
// above, so this deadline is the one that ends a stalled read of a run and the clients' are the
// backstops behind it.
const dispatchBound = requests.JudgeDispatchBound

// maxJudgedLifetime is the class bound the policy loader holds every judge-tier cap to.
const maxJudgedLifetime = policy.MaxJudgeGrant

// notFound is the state an issue or an ask is shown to the model in when Dispatch holds none
// under the key or id the reason gave.
const notFound = "not found"

// The six checks a run makes before the model, in the order it makes them. These are the names
// a request.judged row calls them by, so a reader of the row and a reader of this package see
// one set of words.
//
// They read from the request outwards: what each key's tags give the judge, what the request
// itself asks for, what the policy answers for each key now, what each key is, what this session has had
// taken back, and the project each key belongs to. checkAdmin sits directly after checkPolicy
// because the two are one read of the machine per key (Requests.JudgePolicy): the policy's
// outcome and the key's admin tag come back together. Two of them end the run with a refusal when
// they fail — the policy denying a key, and a key withheld from the session — which the machine
// commits only where the policy it fences the decision under denies one of the request's keys too,
// and never for a withheld key that policy leaves a person to approve, whose request goes to its
// person; the rest hand the request to its person.
// checkProject comes last, before the reads of what the reason points at, so that a private
// project's request costs no Dispatch read of its issue or its ask: the judge leaves every such
// request to a person.
const (
	checkJudgeTag = "judge-tag"
	checkLifetime = "lifetime"
	checkPolicy   = "policy"
	checkAdmin    = "admin"
	checkWithheld = "withheld"
	checkProject  = "project"
	// checkDispatch is no check of the request: it is the run's read of what the reason points
	// at, recorded as a failed check when a read fails, so the row says why the request went to
	// its person.
	checkDispatch = "dispatch"
)

// check is one check and what it found. Detail says what the check read, and is written for a
// check that failed; a check that passed is its name and its result. Final is set on a failed
// check that ends the run with a refusal (Requests.ApplyJudgeKeyResult) rather than a hand-over; the
// machine may decline that refusal (requests.DeniedByCheck), and the request then goes to its
// person all the same.
type check struct {
	Check  string `json:"check"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
	Final  bool   `json:"final,omitempty"`
}

// Requests is the durable keyed interface consumed by the runner.
type Requests interface {
	// JudgePolicy reads current policy, withholding and person-only authority together,
	// including whether a person approves every release of the secret
	// (policy.Secret.PersonApprovesEveryRelease: true for a secret tagged admin: "true" and for an
	// anthropic-federation secret). The judge asks the machine one question instead of reading the
	// policy itself, because what a requester is — the person it acts for, the service its
	// account still proves, and the names its operator took back from it — is read from the
	// database and is the machine's to answer (requests.Machine.requester).
	//
	// The tag comes back beside the decision rather than from a read of the judge's own,
	// because it is read off the very snapshot the decision was made against: a judge
	// holding a policy.Set of its own could answer for one snapshot while deciding on
	// another, and the promise an admin tag makes — that a person approves every release —
	// is not one to leave to two reads that may disagree.
	JudgePolicy(ctx context.Context, enrollmentID, name string) (now policy.Decision, withheld, admin bool, err error)

	// JudgeProject answers whether the request of enrollmentID for name, signed with reason, is a
	// private project's, which the judge must leave to a person: the secret's dispatch-project tag
	// (policy.TagProject) names a private project or a key Dispatch holds no project for, or the
	// credential that asked names a private project (a session's list, or the project a pod's
	// operator entry maps it to), or any issue key the reason names is a private project's. Those
	// are the private projects the person rule reads too (requests.Machine.HideUnseen), so the judge
	// decides no request that rule hides from a full member. The rule is about private projects
	// alone: a restricted member, who sees only the projects that list them, may still be unable to
	// see a public project's request the judge decided. A request whose secret carries no tag,
	// whose credential names no project and whose reason names no issue key answers false with no
	// call to Dispatch, and a broker with no project-access client answers false for an untagged
	// secret. The judge's own token names no person, so it may see no private project. ctx is the
	// run's Dispatch phase, which dispatchBound bounds.
	JudgeProject(ctx context.Context, enrollmentID, name, reason string) (private bool, err error)

	ReadKeyRequest(context.Context, string) (requests.KeyRequestState, error)
	KeyScope(context.Context, string, string) (*policy.Set, requests.KeyScope, error)
	ClaimJudgeKey(context.Context, string, string, requests.KeyScope) (requests.JudgeKeyClaim, error)
	ApplyJudgeKeyResult(context.Context, requests.JudgeKeyClaim, requests.JudgeKeyResult) (requests.KeyDecision, error)
	SaveJudgeKeyEvidence(context.Context, requests.JudgeKeyClaim, requests.JudgeKeyResult, string) (requests.KeyDecision, error)
	ReadJudgeKeyOutcome(context.Context, requests.JudgeKeyClaim) (requests.KeyDecisionState, error)
	HandOverJudgeKeys(context.Context, string, []string, string, bool) ([]requests.KeyDecisionState, error)
	FinalizeKeyRequest(context.Context, string) (requests.KeyDecision, error)
}

// Options are what a Runner judges with.
type Options struct {
	// Policy is the broker's live policy, whose effective tier, max-grant and guidance say which
	// keys the judge may decide at all, for how long, and on what guidance
	// (policy.Set.JudgeSeconds, policy.Secret.Guidance). A run reads it once, before the model
	// (beforeTheModel), for its tier and lifetime checks; the data the model is shown of each key,
	// its seconds and guidance, is read off the set the run's scope read captured
	// (Requests.KeyScope), the one its verdict's digest binds.
	Policy *policy.Current
	// Dispatch is the read of what a request's reason points at, and Model the one model the
	// run asks.
	Dispatch Dispatch
	Model    Model
	// Requests is the machine a verdict is written through.
	Requests Requests
	// SkipChecks turns the six checks off as a bar: each is still made and still recorded,
	// and none of them holds a request back, so the model is asked about a request a check
	// would have stopped. It is the negative control of the judge's own checks and is for
	// the broker's local stack alone (BROKER_JUDGE_TEST_SKIP_CHECKS).
	SkipChecks bool
	// Clock is the time each bound the judge itself arms is armed on: the run's runBudget
	// (Consider), its Dispatch phase (requests.JudgeDispatchOn), the ask read's dispatchBound
	// (Runner.ask), each model call's modelBound and its one retry's pause (Model.Ask, through
	// agentloop.Request.Clock), and the deadline the run's request.judged row is written under
	// (rowContext). The decision's own reads of Dispatch before its transaction
	// (ApplyJudgeKeyResult) run under the same bound on the machine's own clock, which the machine
	// arms (requests.Machine's decisionReads, on requests.Machine.Clock). A nil Clock is the wall
	// clock.
	Clock clock.Clock
}

// Runner judges the pending requests a broker hands it. New takes the broker's serving
// lifetime, which every run hangs off, so the runs end when the broker does.
type Runner struct {
	ctx  context.Context
	opts Options
}

// New is the runner for one broker. ctx is that broker's serving lifetime.
func New(ctx context.Context, o Options) *Runner {
	return &Runner{ctx: ctx, opts: o}
}

// clock is the time a run's bounds are armed on: Options.Clock, or the wall clock when it is nil.
func (r *Runner) clock() clock.Clock { return cmp.Or[clock.Clock](r.opts.Clock, clock.Real()) }

// Consider starts one run for one pending request, on a goroutine of its own off the runner's
// context, and returns at once: the request that created p is already answered, and nothing a run
// does belongs on its path. The run ends runBudget from its start, or at the runner's own deadline
// when that comes first, since the run's context ends there too, and its Dispatch phase and its
// row's deadline are reckoned from that end. The end is armed on the run's clock and carried in
// the run's context (runEnd), since a context a clock other than the wall clock made need not
// report its deadline (a clocktest.Fake's does not).
//
// There is no bound on the runs in flight and no queue. A queue would leave a legitimate request
// waiting while another request's model call ran, which is the wait the judge exists to take
// away, and no load the broker has met needs one: a run is its Dispatch reads under two bounds,
// one model call for each key it decides, made side by side, and independent keyed transactions.
func (r *Runner) Consider(p requests.PendingRequest) {
	go func() {
		c := r.clock()
		end := c.Now().Add(runBudget)
		if deadline, ok := r.ctx.Deadline(); ok && deadline.Before(end) {
			end = deadline
		}
		ctx, cancel := c.WithDeadline(r.ctx, end)
		defer cancel()
		r.consider(context.WithValue(ctx, runEndKey{}, end), p)
	}()
}

// runEndKey is the key of the run's end in the context Consider gives the run.
type runEndKey struct{}

// runEnd is when the run whose context ctx is ends: the end Consider carries in it, on the run's
// clock, which is runBudget from the run's start or the runner's own deadline when that comes
// first; else the deadline ctx reports, as the context a caller other than Consider passes, such
// as a test's own, does; else zero, for a run with no end of its own.
func runEnd(ctx context.Context) time.Time {
	if end, ok := ctx.Value(runEndKey{}).(time.Time); ok {
		return end
	}
	end, _ := ctx.Deadline()
	return end
}

// askable reports whether the run may still put key to the model: an approval key the judge
// controls, still pending, whose one model attempt is unspent.
func askable(key requests.KeyDecisionState) bool {
	return key.Decision == policy.Approval && key.Controller == "judge" && key.Result == "pending" && key.Attempt == ""
}

// consider never re-submits a spent attempt, including one whose claim's reply was lost.
func (r *Runner) consider(ctx context.Context, p requests.PendingRequest) {
	if ctx.Err() != nil {
		return
	}
	state, err := r.opts.Requests.ReadKeyRequest(ctx, p.RecordID)
	if err != nil {
		slog.Warn("broker judge: the request could not be read, so this run decides nothing; the deadline sweep hands a key still with the judge to its person when the hold ends",
			"record", p.RecordID, "err", err)
		return
	}
	if state.State != "pending" || state.Expired || !state.JudgeHeld {
		return
	}
	if !slices.ContainsFunc(state.Keys, askable) {
		r.finish(ctx, p)
		return
	}
	checks, data := r.beforeTheModel(ctx, p)
	failed := decidingFailure(checks)
	model := r.opts.Model
	model.clock = r.clock()
	var wg sync.WaitGroup
	owned := make([]string, len(state.Keys))
	for i, pending := range state.Keys {
		if !askable(pending) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			set, shown, err := r.opts.Requests.KeyScope(ctx, p.RecordID, pending.Name)
			if err != nil {
				owned[i] = pending.Name
				slog.Warn("broker judge: the key's reviewed scope could not be read", "record", p.RecordID, "key", pending.Name, "err", err)
				return
			}
			claim, err := r.opts.Requests.ClaimJudgeKey(ctx, p.RecordID, pending.Name, shown)
			if err != nil {
				if claim.AttemptID == "" {
					slog.Warn("broker judge: the key's model attempt could not be claimed; this run asks the model nothing for it",
						"record", p.RecordID, "key", pending.Name, "err", err)
					return
				}
				// Even an uncertain claim spends the attempt. Read it, never ask.
				read, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
				_, readErr := r.opts.Requests.ReadJudgeKeyOutcome(read, claim)
				cancel()
				if readErr != nil {
					slog.Warn("broker judge: the model claim outcome could not be read; applied unknown",
						"record", p.RecordID, "key", pending.Name, "applied", "unknown", "err", err, "read_error", readErr)
				}
				return
			}
			owned[i] = pending.Name
			row := verdictRow{checks: checks}
			if failed != nil && !r.opts.SkipChecks {
				if failed.Final {
					row.verdict = Verdict{Word: Deny, Purpose: string(requests.PurposeOrdinary), Reason: failed.Detail}
				} else {
					row.err = errors.New(failed.Detail)
				}
			} else {
				one := data
				seconds, _ := set.JudgeSeconds(pending.Name)
				one.Keys = []KeyData{{Name: pending.Name, JudgeSeconds: seconds, Guidance: set.Secrets[pending.Name].Guidance}}
				row.asked = true
				row.verdict, row.usage, row.raw, row.err = model.Ask(ctx, one)
			}
			r.writeKey(ctx, p, claim, row)
		}()
	}
	wg.Wait()
	r.finish(ctx, p, owned...)
}

const (
	callGranted = "granted"
	callDenied  = "denied"
	callFailed  = "failed"
)

// verdictRow holds one key's call, not a request-wide reconstructed verdict.
type verdictRow struct {
	checks  []check
	asked   bool
	verdict Verdict
	usage   agentloop.Usage
	raw     string
	err     error
}

func (v verdictRow) detail(name, model string) map[string]any {
	call := map[string]any{"key": name, "purpose": v.verdict.Purpose, "reason": v.verdict.Reason}
	switch {
	case v.err != nil:
		call["verdict"] = callFailed
	case v.verdict.Word == Grant:
		call["verdict"] = callGranted
	case v.verdict.Word == Deny:
		call["verdict"] = callDenied
	default:
		call["verdict"] = callFailed
	}
	detail := map[string]any{"checks": v.checks, "model": model, "asked": v.asked, "priced": false,
		"reason": v.verdict.Reason, "calls": []map[string]any{call}}
	if v.asked {
		detail["tokens"] = map[string]any{"input": v.usage.Input, "output": v.usage.Output,
			"cache_write": v.usage.CacheWrite, "cache_read": v.usage.CacheRead,
			"reasoning": v.usage.Reasoning, "metered": v.usage.Metered}
	}
	if v.err != nil {
		detail["error"] = record.Sanitize(v.err.Error(), maxRawAnswer)
		call["error"] = detail["error"]
	}
	if v.raw != "" {
		detail["raw_answer"], call["raw_answer"] = v.raw, v.raw
	}
	return detail
}

// writeKey forwards valid words and purposes unchanged. The machine, not this
// runner, enforces reserved purposes. A failed write is read back on its own
// context, never retried and never converted into a second model call.
func (r *Runner) writeKey(ctx context.Context, p requests.PendingRequest, claim requests.JudgeKeyClaim, row verdictRow) {
	result := requests.JudgeKeyResult{Model: r.opts.Model.ID, Purpose: row.verdict.Purpose,
		Verdict: row.verdict.Word, Reason: row.verdict.Reason, RequestWide: !row.asked, Detail: row.detail(claim.Name, r.opts.Model.ID)}
	if row.err != nil {
		result.Error = record.Sanitize(row.err.Error(), maxRawAnswer)
	}
	if !row.asked {
		if failed := decidingFailure(row.checks); failed != nil && failed.Final {
			result.Denial = requests.DeniedByCheck
		}
	}
	verdict := result.KeyVerdict()
	write, stop := rowContext(ctx, r.clock(), runEnd(ctx))
	defer stop()
	decision, err := r.opts.Requests.ApplyJudgeKeyResult(write, claim, result)
	key := decision.Key
	if err != nil {
		read, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
		key, readErr := r.opts.Requests.ReadJudgeKeyOutcome(read, claim)
		cancel()
		if readErr != nil {
			slog.Warn("broker judge: the outcome of the key's proposed "+proposal(verdict)+" could not be read; applied unknown",
				"record", p.RecordID, "key", claim.Name, "applied", "unknown", "err", err, "read_error", readErr)
			return
		}
		if key.Result != "pending" && errors.Is(err, requests.ErrCommitUncertain) {
			what := "approval"
			if key.Result == "denied" {
				what = "refusal"
			}
			slog.Info("broker judge: the "+what+" committed and only its answer was lost", "record", p.RecordID, "key", claim.Name)
		} else {
			r.notApplied(p, claim.Name, err, verdict)
		}
		// A settled parent, an ended hold or a key that already holds an answer refuses the
		// evidence write too (SaveJudgeKeyEvidence), so the paid answer is saved only where the
		// key can still take it.
		if key.Verdict == "" && !keySettled(err) {
			evidence, done := rowContext(ctx, r.clock(), runEnd(ctx))
			saved, saveErr := r.opts.Requests.SaveJudgeKeyEvidence(evidence, claim, result, err.Error())
			done()
			if saveErr != nil {
				slog.Warn("broker judge: the paid answer could not be saved", "record", p.RecordID, "key", claim.Name, "applied", "unknown", "err", saveErr)
				return
			}
			key = saved.Key
		}
		r.logged(write, p, key, row)
		return
	}
	if decision.AdmissionError != nil && decision.State == "pending" {
		r.notApplied(p, claim.Name, decision.AdmissionError, verdict)
	}
	if decision.FinalizeError != nil {
		slog.Warn("broker judge: aggregate assembly did not grant", "record", p.RecordID, "key", claim.Name, "err", decision.FinalizeError)
	}
	r.logged(write, p, key, row)
}

// keySettled reports a write refused because the parent is decided or expired, the original
// hold ended, or the key already holds an answer: no later write of the key can land.
func keySettled(err error) bool {
	return errors.Is(err, requests.ErrTerminal) || errors.Is(err, requests.ErrExpired) || errors.Is(err, requests.ErrJudgeHoldEnded)
}

// proposal is what a run's log lines call the result it proposed for one key, by the verdict the
// machine takes it for (requests.JudgeKeyResult.KeyVerdict): an approval for grant, a refusal for
// deny, and for none — a model fault, a malformed answer, a check that hands the request over or a
// reserved purpose — a result with no verdict, which refuses nothing.
func proposal(verdict string) string {
	switch verdict {
	case Grant:
		return "approval"
	case Deny:
		return "refusal"
	}
	return "result with no verdict"
}

// notApplied is the line for one key's result that the machine did not apply, err being what the
// write or its admission answered, and verdict the one the machine takes the result for
// (requests.JudgeKeyResult.KeyVerdict). Losing a race is the ordinary end of a run and no fault of
// the judge's (D10), so it is INFO; a failure a person may need to see but that refused nothing is
// WARN; any other refusal of an approval or a refusal is one the judge should not have reached and
// is an ERROR, even while the broker stops.
func (r *Runner) notApplied(p requests.PendingRequest, name string, err error, verdict string) {
	attrs := []any{"record", p.RecordID, "request", p.RequestID, "key", name, "model", r.opts.Model.ID, "err", err}
	switch verdict {
	case Deny:
		refusalNotApplied(err, attrs)
	case Grant:
		approvalNotApplied(err, attrs)
	default:
		noVerdictNotApplied(err, attrs)
	}
}

// noVerdictNotApplied logs a result with no verdict whose write did not apply. Such a result
// grants and refuses nothing, and its key goes to its person whether the write lands or not (the
// run's handover, else the deadline sweep's), so a write cut by a decision, an expiry, a handover,
// a changed scope or the broker stopping is INFO, and any other failure WARN.
func noVerdictNotApplied(err error, attrs []any) {
	if keySettled(err) || errors.Is(err, requests.ErrScopeChanged) || errors.Is(err, context.Canceled) {
		slog.Info("broker judge: a key's result with no verdict was not written: the request was decided, expired or handed over, its scope changed, or the broker stopped",
			attrs...)
		return
	}
	slog.Warn("broker judge: a key's result with no verdict was not written; it refuses nothing, and the key goes to its person", attrs...)
}

// approvalNotApplied logs an approval that did not apply. A person decided the request first, it
// expired, the judge's hold ended under the run, or the current policy moved while the judge was
// reading: the session's operator withheld a key or its owner tagged it an administrator's, the
// key's owner changed, its max-grant fell below the request's lifetime, or the request became a
// private project's, all of which answer record.ErrNotApprover; a profiles roll took the
// request's target out of its profile (requests.ErrTargetRefused); the key's tier or max-grant no
// longer admits the request (record.JudgeTagRefusal); or the request's scope changed
// (requests.ErrScopeChanged). Each is the ordinary outcome of losing a race. Of the
// record.ErrNotJudgeable refusals only the judge-tag one is such an outcome: a record the judge
// may never decide whatever its tags say is a judge that reached a request it should not have.
// The broker stopping, a COMMIT whose durable key shows it did not apply, Dispatch not answering
// the approval's checks or not saying what kind of member the session's person is, the run's time
// running out and a policy behind the committed revision are no refusal either.
func approvalNotApplied(err error, attrs []any) {
	switch {
	case errors.Is(err, requests.ErrTerminal) || errors.Is(err, requests.ErrExpired) ||
		errors.Is(err, requests.ErrJudgeHoldEnded) || errors.Is(err, record.ErrNotApprover) ||
		errors.Is(err, requests.ErrScopeChanged) || errors.Is(err, requests.ErrTargetRefused) || errors.As(err, new(record.JudgeTagRefusal)):
		slog.Info("broker judge: the request was decided, expired, handed over or moved out of the judge's policy before the judge's grant landed",
			attrs...)
	case errors.Is(err, context.Canceled):
		slog.Info("broker judge: the broker stopped while the judge's approval was being written; the approval was not applied, and the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrCommitUncertain):
		slog.Warn("broker judge: the judge's approval's COMMIT failed, and its durable key shows it did not apply; the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrProjectAccessUnavailable) || errors.Is(err, context.DeadlineExceeded):
		slog.Warn("broker judge: the judge's approval was not applied: Dispatch could not be asked whether the request is still the judge's, or the run's time ran out; the request waits for its person",
			attrs...)
	case errors.As(err, new(*projectaccess.MemberKindUncheckable)):
		slog.Warn("broker judge: the judge's approval was not applied: Dispatch could not say whether the session's person is a restricted member; the request waits for its person",
			attrs...)
	case errors.Is(err, policy.ErrPolicyStale):
		slog.Warn("broker judge: the judge's approval was not applied: this broker's policy is behind the committed revision; the request waits for its person",
			attrs...)
	default:
		slog.Error("broker judge: the judge's grant was refused", attrs...)
	}
}

// refusalNotApplied logs a refusal that did not apply, as approvalNotApplied logs an approval.
// The request was decided, expired or handed over, its scope changed, or the policy the decision
// is fenced under leaves it to a person or denies none of its keys as the run's check did; or the
// broker stopped under the refusal: each is no fault of the judge's, at INFO. A COMMIT whose
// durable key shows it did not apply, a policy behind the committed revision, and Dispatch not
// saying what the policy check needs or whether the session's person is a restricted member, or
// the run's time running out, are no refusal either, at WARN. Any other failure is one the judge
// should not have reached, and is an ERROR.
func refusalNotApplied(err error, attrs []any) {
	switch {
	case errors.Is(err, requests.ErrTerminal) || errors.Is(err, requests.ErrExpired) || errors.Is(err, requests.ErrJudgeHoldEnded) ||
		errors.Is(err, requests.ErrScopeChanged) || errors.Is(err, record.ErrNotApprover) || errors.As(err, new(record.JudgeTagRefusal)) ||
		errors.Is(err, requests.ErrJudgeCheckNoLongerDenies):
		slog.Info("broker judge: the request was decided, expired or handed over, its scope changed, or the policy it is decided under leaves it to its person or no longer denies it, before the judge's refusal landed",
			attrs...)
	case errors.Is(err, context.Canceled):
		slog.Info("broker judge: the broker stopped while the judge's refusal was being written; the refusal was not applied, and the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrCommitUncertain):
		slog.Warn("broker judge: the judge's refusal's COMMIT failed, and its durable key shows it did not apply; the request waits for its person",
			attrs...)
	case errors.Is(err, policy.ErrPolicyStale):
		slog.Warn("broker judge: the judge's refusal was not applied: this broker's policy is behind the committed revision; the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrProjectAccessUnavailable) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, new(*projectaccess.MemberKindUncheckable)):
		slog.Warn("broker judge: the judge's refusal was not applied: Dispatch could not say what its policy check needs, or the run's time ran out; the request waits for its person",
			attrs...)
	default:
		slog.Error("broker judge: the judge's refusal was refused", attrs...)
	}
}

// finish reads committed state only after this run's calls settle. It does not
// hand over another run's unfinished claim. Crashed claims recover at hold expiry.
func (r *Runner) finish(ctx context.Context, p requests.PendingRequest, owned ...string) {
	read, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
	defer cancel()
	state, err := r.opts.Requests.ReadKeyRequest(read, p.RecordID)
	if err != nil {
		slog.Warn("broker judge: the request could not be read after the run's calls settled, so this run hands no key over and finishes nothing; the deadline sweep hands a key still with the judge to its person when the hold ends",
			"record", p.RecordID, "err", err)
		return
	}
	if state.State != "pending" || state.Expired {
		slog.Info("broker judge: request settled", "record", p.RecordID, "state", state.State,
			"aggregate_record", state.AggregateRecordID)
		return
	}
	names := make([]string, 0, len(state.Keys))
	causes := make([]string, 0, len(state.Keys))
	allGranted := true
	for _, key := range state.Keys {
		if key.Decision != policy.Approval || key.Result == "granted" {
			continue
		}
		allGranted = false
		if key.Controller != "judge" || key.Verdict == "" && !slices.Contains(owned, key.Name) {
			continue
		}
		names = append(names, key.Name)
		cause := key.Error
		if requests.Purpose(key.Purpose).IsReserved() {
			cause = "reserved purpose " + key.Purpose
		}
		if cause == "" {
			cause = "no ordinary grant or denial"
		}
		causes = append(causes, key.Name+": "+cause)
	}
	if len(names) != 0 {
		_, err := r.opts.Requests.HandOverJudgeKeys(read, p.RecordID, names, strings.Join(causes, "; "), false)
		if err != nil && !errors.Is(err, requests.ErrTerminal) && !errors.Is(err, requests.ErrExpired) {
			slog.Warn("broker judge: unresolved keys could not be handed over", "record", p.RecordID, "err", err)
		}
	} else if allGranted {
		phase, stop := requests.JudgeDispatchOn(read, r.clock(), runEnd(ctx))
		defer stop()
		if _, err := r.opts.Requests.FinalizeKeyRequest(phase, p.RecordID); err != nil && !errors.Is(err, requests.ErrTerminal) {
			slog.Warn("broker judge: aggregate assembly could not finish", "record", p.RecordID, "err", err)
		}
	}
}

func (r *Runner) logged(ctx context.Context, p requests.PendingRequest, key requests.KeyDecisionState, row verdictRow) {
	// Neither raw model output nor an uncertain write establishes authority.
	// A final request refusal also uses the durable parent's exact client text.
	outcome, decided, refusal := key.Result, "", ""
	if key.Result == "denied" || key.Result == "pending" && key.Error == "" && (key.Verdict == Grant || key.Verdict == Deny) {
		read, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
		parent, err := r.opts.Requests.ReadKeyRequest(read, p.RecordID)
		cancel()
		if err == nil && parent.State == "denied" && (key.Result == "denied" || parent.DecidedBy == requests.PolicyDeniedActor) {
			outcome, decided, refusal = "denied", parent.State, parent.Detail
		}
	}
	if outcome == "pending" {
		outcome = "no verdict"
	}
	attrs := []any{"record", p.RecordID, "request", p.RequestID,
		"key", key.Name, "model", key.Model, "asked", row.asked, "verdict", outcome,
		"purpose", key.Purpose, "reason", key.Reason, "applied", key.Result != "pending",
		"decided", decided, "refusal", refusal}
	if failed := decidingFailure(row.checks); failed != nil {
		attrs = append(attrs, "failed_check", failed.Check, "failed_detail", failed.Detail)
	}
	if row.raw != "" {
		attrs = append(attrs, "raw_answer", record.Sanitize(row.raw, maxRawAnswer))
	}
	// Checks can stop a key without asking the model. Only this key's model call supplies
	// model_err; an authority-write failure is not a model failure.
	if row.asked && row.err != nil {
		attrs = append(attrs, "model_err", record.Sanitize(row.err.Error(), maxRawAnswer))
	}
	slog.Info("broker judge: wrote a verdict", attrs...)
}

// beforeTheModel makes the six checks, in order, then the reads of what the reason points at,
// and builds the data the model would be shown. It stops at the first failure, so a request whose
// keys' tags do not let the judge decide it costs no Dispatch read and no model call. Under
// Options.SkipChecks it makes every check all the same, recording each, so the negative control
// shows the model a request a check would have stopped.
func (r *Runner) beforeTheModel(ctx context.Context, p requests.PendingRequest) ([]check, Data) {
	var checks []check
	// add records one check and answers whether the run goes on: it stops at the first
	// failure, unless the checks have been turned off as a bar. final marks a failure that
	// ends the run with a refusal rather than a hand-over.
	add := func(name string, ok bool, detail string, final bool) bool {
		c := check{Check: name, Passed: ok}
		if !ok {
			c.Detail, c.Final = detail, final
		}
		checks = append(checks, c)
		return ok || r.opts.SkipChecks
	}

	// The judge's own two checks are read off one snapshot of the policy. The data the model is
	// shown of each key comes from the set the run's scope read captures (consider), and holds
	// the keys the judge decides and nothing of a key the session gets at once beside them, which
	// no guidance is about.
	set := r.opts.Policy.Get()
	data := Data{Reason: p.Reason}

	if ok, detail := judgeTags(set, p); !add(checkJudgeTag, ok, detail, false) {
		return checks, data
	}
	if ok, detail := lifetimeAllowed(set, p); !add(checkLifetime, ok, detail, false) {
		return checks, data
	}

	// The Dispatch phase: from here to the issue read, every read of Dispatch — the policy
	// check's, the project check's and the issue's GETs — runs under one
	// requests.JudgeDispatchOn, armed on the run's clock and ended JudgeRowReserve before the
	// run's end (runEnd) at the latest, so however slowly Dispatch answers, the ask read, the
	// model call and the row's write keep the parts of runBudget the arithmetic gives them.
	phase, cancel := requests.JudgeDispatchOn(ctx, r.clock(), runEnd(ctx))
	defer cancel()

	// One read of the machine per key answers the next three checks: the policy's outcome,
	// the admin tag and the withheld names all come back together, off one snapshot. Each
	// check names the first key it failed for. Every key of the request is read, the ones
	// granted at once too, since the grant releases them all: a key the judge decides must
	// still need approval, and a key the session got at once must still need none.
	//
	// A key the policy now denies, and a key withheld from the session, end the run with a
	// refusal whatever else the snapshot shows; the machine commits it only where the policy it
	// fences the decision under denies one of the request's keys too, and never for a withheld
	// key that policy leaves a person to approve (requests.DeniedByCheck), whose request then goes
	// to its person. So a deny outranks another
	// key's failure of the policy check, a withheld key is judged by the withheld check alone —
	// the policy folds a withheld name into an approval, which would otherwise read as a key
	// that needs a decision now — and a failure of the policy or admin check that would hand the
	// request over does not stop the run before the withheld check is recorded.
	policyOK, policyDetail, policyFinal := true, "", false
	adminOK, adminDetail := true, ""
	withheldOK, withheldDetail := true, ""
	for _, name := range p.Secrets {
		now, withheld, admin, err := r.opts.Requests.JudgePolicy(phase, p.EnrollmentID, name)
		if err != nil {
			if policyOK {
				policyOK, policyDetail = false, "the policy could not be re-read: "+err.Error()
			}
			continue
		}
		if admin && adminOK {
			adminOK, adminDetail = false, decidedByAPerson(name)
		}
		if withheld && withheldOK {
			withheldOK, withheldDetail = false, fmt.Sprintf("%s is withheld from this session", name)
		}
		decides := slices.Contains(p.Decided, name)
		switch {
		case policyFinal:
		case now.Outcome == policy.Deny:
			policyOK, policyDetail, policyFinal = false, fmt.Sprintf("the policy denies %s to this session now", name), true
		case withheld, !policyOK:
		case decides && now.Outcome != policy.Approval:
			policyOK, policyDetail = false, fmt.Sprintf("the policy answers %s for %s now, not approval", now.Outcome, name)
		case !decides && now.Outcome != policy.Automatic:
			policyOK, policyDetail = false, fmt.Sprintf("%s needs a decision now, where the session got it at once when it asked", name)
		}
	}
	refused := policyFinal || !withheldOK
	if !add(checkPolicy, policyOK, policyDetail, policyFinal) && (policyFinal || !refused) {
		return checks, data
	}
	if !add(checkAdmin, adminOK, adminDetail, false) && !refused {
		return checks, data
	}
	if !add(checkWithheld, withheldOK, withheldDetail, true) {
		return checks, data
	}

	// The project check, for every key of the request, since the grant releases them all. A
	// private project's request is its person's: the judge's own token names no person, so it
	// may see no private project. A failed read hands the request over too; neither is a
	// refusal, since a person may decide it.
	projectOK, projectDetail := true, ""
	for _, name := range p.Secrets {
		private, err := r.opts.Requests.JudgeProject(phase, p.EnrollmentID, name, p.Reason)
		switch {
		case err != nil:
			projectOK, projectDetail = false, fmt.Sprintf("whether the request for %s belongs to a private project (by the secret, the credential that asked, or an issue its reason names) could not be read: %v", name, err)
		case private:
			projectOK, projectDetail = false, fmt.Sprintf("the request for %s belongs to a private project (by the secret, the credential that asked, or an issue its reason names), or the secret to one Dispatch does not hold, which a person decides", name)
		}
		if !projectOK {
			break
		}
	}
	if !add(checkProject, projectOK, projectDetail, false) {
		return checks, data
	}

	// What the reason points at, read as data. A key or an id Dispatch holds nothing under is
	// shown to the model as that; a read that failed hands the request to its person, since
	// the guidance may need what the read would have shown. The issue is read on the phase; the
	// ask has a bound of its own.
	if ok, detail := r.issue(phase, p, &data); !ok {
		add(checkDispatch, false, detail, false)
		return checks, data
	}
	if ok, detail := r.ask(ctx, p, &data); !ok {
		add(checkDispatch, false, detail, false)
	}
	return checks, data
}

// judgeTags is the first check: every key the judge decides is served at the effective judge tier
// in the policy the broker holds now. Create held the request for the judge on the policy it read
// then; a retag since may have moved a key off that tier, and such a request is its person's to
// decide. A key the session gets at once needs no decision, so no tier of it is asked for.
func judgeTags(set *policy.Set, p requests.PendingRequest) (bool, string) {
	if len(p.Decided) == 0 {
		return false, "the request names no key that needs a decision"
	}
	for _, name := range p.Decided {
		if _, judged := set.JudgeSeconds(name); !judged {
			return false, decidesNothingFor(name)
		}
	}
	return true, ""
}

// lifetimeAllowed is the second check: the grant has a lifetime — the one the request signed,
// else the broker's default, which for a judge key is its effective max-grant — within the
// class's 15 minutes and within the effective max-grant of every key the judge decides. Create
// refuses a request that asks for longer, so a failure here is a tier or max-grant that moved
// under the request.
func lifetimeAllowed(set *policy.Set, p requests.PendingRequest) (bool, string) {
	switch {
	case p.LifetimeSeconds == nil:
		return false, "the request signed no lifetime, and the judge decides none that lasts as long as the session"
	case time.Duration(*p.LifetimeSeconds)*time.Second > maxJudgedLifetime:
		return false, fmt.Sprintf("the request asks for %d seconds, past the %s the judge decides", *p.LifetimeSeconds, maxJudgedLifetime)
	}
	for _, name := range p.Decided {
		seconds, judged := set.JudgeSeconds(name)
		if !judged {
			return false, decidesNothingFor(name)
		}
		if !record.JudgeAllowsLifetime(seconds, *p.LifetimeSeconds) {
			return false, fmt.Sprintf("the request asks for %d seconds of %s, past the %d seconds its effective max-grant allows", *p.LifetimeSeconds, name, seconds)
		}
	}
	return true, ""
}

// decidesNothingFor is the sentence the first two checks write for a key that is not served at the
// judge tier.
func decidesNothingFor(name string) string {
	return fmt.Sprintf("%s is not a judge-tier key, so the judge decides nothing of it", name)
}

// decidedByAPerson is the sentence the admin check writes, and the one a person reads in the
// request.judged row of a request the judge handed over for naming a secret a person approves
// every release of (policy.Secret.PersonApprovesEveryRelease). It says both halves of why: what
// the key is, and that the promise is unconditional — every release of such a credential is
// approved by a person, and no tier on the key can undo that
// (policy.TagAdmin, the broker's concepts document).
func decidedByAPerson(name string) string {
	return fmt.Sprintf("%s is an administrator's secret or an Anthropic federation secret, and a person approves every release of one", name)
}

// issue reads the Dispatch issue the signed reason names, when it names one, into data, so the
// model can read it against the keys' guidance. A key Dispatch holds no issue for is shown as not
// found; a read that failed answers false, and the run hands the request over.
//
// ctx is the Dispatch phase's, which the policy and project checks' reads have already spent part
// of: its GETs share what is left of one dispatchBound, so the phase costs the run what
// runBudget gave it however the reads go.
func (r *Runner) issue(ctx context.Context, p requests.PendingRequest, data *Data) (bool, string) {
	key := record.IssueKeyInReason(p.Reason)
	if key == "" {
		return true, ""
	}
	issue, err := r.opts.Dispatch.Issue(ctx, key)
	switch {
	case errors.Is(err, ErrNoIssue):
		data.Issue = &IssueData{Key: key, Status: notFound}
		return true, ""
	case err != nil:
		data.Issue = &IssueData{Key: key}
		return false, fmt.Sprintf("issue %s could not be read: %v", key, err)
	}
	data.Issue = &IssueData{
		Key: issue.Key, Title: issue.Title, Status: issue.Status,
		Spec: specExtract(issue.Spec), SpecPresent: issue.HasSpec, Found: true,
	}
	if issue.Approval != nil {
		approval := *issue.Approval
		approval.Text = specExtract(approval.Text)
		data.Issue.Approval = &approval
	}
	return true, ""
}

// ask reads the Dispatch ask the signed reason cites, when it cites one, into data: its issue,
// its state, the question, the options, and the answer with who gave it. Nothing requires a
// reason to cite one; a key's guidance can ask for one, and this is what lets the model see that
// the ask is real. An id Dispatch holds no ask for is shown as not found; a read that failed
// answers false, and the run hands the request over. The read gets a dispatchBound of its own, on
// the run's clock.
func (r *Runner) ask(ctx context.Context, p requests.PendingRequest, data *Data) (bool, string) {
	_, id := record.AskRefInReason(p.Reason)
	if id == "" {
		return true, ""
	}
	readCtx, cancel := r.clock().WithTimeout(ctx, dispatchBound)
	defer cancel()
	ask, err := r.opts.Dispatch.Ask(readCtx, id)
	switch {
	case errors.Is(err, ErrNoAsk):
		data.Ask = &AskData{ID: id, State: notFound}
		return true, ""
	case err != nil:
		return false, fmt.Sprintf("ask %s could not be read: %v", id, err)
	}
	data.Ask = &AskData{
		ID: ask.ID, IssueKey: ask.IssueKey, State: ask.State, Question: ask.Question,
		Options: ask.Options, Selected: ask.Selected, Text: ask.Text, AnsweredBy: ask.AnsweredBy,
	}
	return true, ""
}

// rowContext is the context a run's request.judged row is written on when nothing else wrote it:
// ctx's values without its cancellation, so the run's deadline cannot cancel the write, and a
// deadline of its own on c, the run's clock: the later of end, the run's end on c (runEnd), and
// requests.JudgeRowReserve from now, so a write that cannot commit still ends. A zero end, a run
// with no end of its own, leaves JudgeRowReserve from now.
func rowContext(ctx context.Context, c clock.Clock, end time.Time) (context.Context, context.CancelFunc) {
	deadline := c.Now().Add(requests.JudgeRowReserve)
	if end.After(deadline) {
		deadline = end
	}
	return c.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// firstFailure is the first check that failed, and nil for a run every check passed.
func firstFailure(checks []check) *check {
	for i := range checks {
		if !checks[i].Passed {
			return &checks[i]
		}
	}
	return nil
}

// decidingFailure is the check that decides how a run ends: the first that failed for good, which
// refuses the request whatever failed before it, else the first that failed, which hands it over;
// nil for a run every check passed.
func decidingFailure(checks []check) *check {
	for i := range checks {
		if !checks[i].Passed && checks[i].Final {
			return &checks[i]
		}
	}
	return firstFailure(checks)
}
