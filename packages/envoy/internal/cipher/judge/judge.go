// Package judge is the secrets broker's model judge, run as cipher-judge, a program of its own
// beside cipherd (R1): the run that decides a pending request for keys whose tags let it decide —
// every key that needs a decision carries a judge tag, and none an administrator's tag. A key the
// session gets at once may stand beside them; it needs no decision, so the judge decides nothing of
// it and its grant releases it with the rest. cipherd holds such a request for the judge
// (requests.judge_until): it is on no person's list and no person may decide it while the hold
// lasts. The judge reads the requests cipherd holds, with the facts its checks read
// (GET /v1/judge/held, Broker.Held), decides each, and posts one verdict for each run
// (POST /v1/judge/verdicts, Broker.Verdict): cipherd grants it, refuses it, or hands it to its
// person, in the decision's own transaction, and stays the only writer of grants (R2). A refusal is
// final, and a run that cannot decide hands the request to its person, once.
//
// One run is one request. It makes six checks of its own before any model is asked, each on the
// facts the held answer gives of each name (wire.JudgeKeyChecks) — the judge tag of every key it
// decides, the request's lifetime against each of those keys' judge seconds, the tag policy as
// cipherd read it for the answer (a key it decides must still need approval, and a key the session
// got at once must still need none), whether a key has become an administrator's, what the session
// has had withheld from it, and whether the request belongs to a private project — and stops at the
// first that fails. Two of them end the run with a refusal rather than a hand-over: the policy
// now denies a key, or a key is withheld from the session. cipherd makes the judge's checks again
// under its fenced policy before it commits that refusal: only a policy denial commits, as that
// policy's own denial with its reason. A withheld key that policy leaves a person to approve goes
// to its person instead. Every other failure hands the request over. The judge never grants a
// private project's request, since its own token names no person and may see no private project:
// the project check hands such a request to its person. A
// run whose checks pass reads the issue the reason names in Dispatch, with its spec, plan and
// recorded approvals, and makes the fixed check issue (R10): the reason names an issue key,
// Dispatch holds that issue, it is not done, and its project is one the requester's credential
// names (wire.JudgeHeldRecord.Projects). A request that fails it goes to its person with no model
// call and no refusal; otherwise the run reads the cited ask as data. The target check (R12)
// follows. The run then reads the request again
// (Broker.Record), which a request cipherd no longer holds ends with nothing posted, and asks the
// model only about keys the admitted-keys file names with their guidance digest, this judge's model
// and its prompt digest (R8, the check admitted). It puts each key it decides to one model through
// internal/agentloop, in a call of its own (Runner.askEachKey): the call holds that key's guidance
// as the instruction to follow, no other key's, and everything an agent wrote as data to judge
// (D15). Each call answers one of three words (R9): a request is granted only when every key's call
// grants; one that denies refuses it; and one that answers person, gives no verdict, or grants with
// a reason that names no issue of the request's, hands the whole request to its person.
//
// The runs of one process are bounded (R3, bound.go): at most eight model calls at once, two runs
// for each requester, a queue of sixteen, and one run for a record while its hold lasts. A
// request one of those bounds stops goes to its person at once, with a verdict that names the
// bound.
//
// Nothing a run does is on a requester's path. A run that goes past its budget, and a judge that
// stops under one, post nothing at all, and the hold then runs out, which hands the request to its
// person (requests.JudgeHold).
package judge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/judge/internal/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock"
)

// runBudget is how long one run has, taken on the run's clock (Options.Clock) when the run starts
// (D9): the Dispatch phase, bounded at dispatchBound; then the ask read, made only when the reason
// cites an ask and bounded at a dispatchBound of its own; the read of the request again; and the
// model calls, one for each key the run decides, made side by side and each bounded at modelBound
// (model.go), so they take one modelBound however many keys a request names; with room left over
// for the verdict's post.
const runBudget = 35 * time.Second

// dispatchBound is how long one read of Dispatch has. The Dispatch phase is one: both of
// Runner.issue's reads, the issue's own GET and then its spec, plan and asks side by side, run
// under one dispatchPhase, armed on the run's clock, so they share one bound. It is the bound
// cipherd's own reads of Dispatch for the judge run under (requests.JudgeDispatchBound), the held
// answer's facts and the decision's reads alike. Runner.ask's own GET gets a bound of its own,
// because it is a second read and not part of the first.
//
// The bounds sit together because they have to add up: two of 5 seconds and modelBound's 20 of
// the 35 runBudget gives leave the run 5 seconds after the worst case, a Dispatch phase and an ask
// read that each spend their whole bound and a model call that then times out. In those 5 seconds
// the run reads the request again and posts its verdict, which cipherd commits. The verdict is
// posted on a context of its own (rowContext), so the run's own deadline cannot leave a run that
// asked the model without its verdict: the one outcome the audit trail exists to prevent.
//
// The per-call bound of the Dispatch client (cmd/cipher-judge's dispatchTimeout,
// http.Client.Timeout, which is per Do) is a backstop under this and not the phase's bound: Issue
// makes four calls, so the client alone would let the phase run far past the arithmetic above.
const dispatchBound = 5 * time.Second

// rowReserve is the part of a run's time no read of Dispatch may spend: the Dispatch phase ends that
// long before the run's end, so a read Dispatch is slow to answer fails while there is still time
// to post the run's verdict, and the verdict's post has at least that long (rowContext). It is
// cipherd's requests.JudgeRowReserve.
const rowReserve = time.Second

// maxJudgedLifetime is the longest grant lifetime the judge decides, whatever a key's judge tag
// says: the bound of the class itself, which the policy load holds every judge tag to
// (policy.MaxJudgeSeconds).
const maxJudgedLifetime = 15 * time.Minute

// notFound is the state an issue or an ask is shown to the model in when Dispatch holds none
// under the key or id the reason gave.
const notFound = "not found"

// The policy's answers for a name, as the held answer's facts spell them
// (wire.JudgeKeyChecks.Outcome): policy.Automatic, policy.Approval and policy.Deny.
const (
	outcomeAutomatic = "automatic"
	outcomeApproval  = "approval"
	outcomeDeny      = "deny"
)

// The verdicts cipherd answers a committed verdict with (wire.JudgeVerdictResponse.Verdict) that a
// run's line reads: requests.JudgedHandedOver and requests.AppliedUnknown.
const (
	answerHandedOver = "handed to the person"
	answerUnknown    = "unknown"
)

// The six checks a run makes before the model, in the order it makes them, then the issue check of
// R10 and the target check of R12. These are the names a request.judged row calls them by, so a
// reader of the row and a reader of this package see one set of words.
//
// They read from the request outwards: what each key's tags give the judge, what the request
// itself asks for, what the policy answers for each key now, what each key is, what this session has had
// taken back, and the project each key belongs to. checkAdmin sits directly after checkPolicy
// because the two are one read of cipherd's per key (wire.JudgeKeyChecks): the policy's
// outcome and the key's admin tag come back together. Two of them end the run with a refusal when
// they fail — the policy denying a key, and a key withheld from the session — which cipherd
// commits only where its fenced policy denies one of the request's keys too, and never for a
// withheld key that policy leaves a person to approve; the rest hand the request to its person.
// checkProject comes last of the six, before the reads of what the reason points at, so that a
// private project's request costs no Dispatch read of its issue or its ask. checkIssue and
// checkTarget come after those reads and before the model: the judge decides only a request
// naming an open issue of its requester's project and one target its keys can be held to.
// The record's checks are the six, then dispatch (a failed read), issue and target, then admitted.
const (
	checkJudgeTag = "judge-tag"
	checkLifetime = "lifetime"
	checkPolicy   = "policy"
	checkAdmin    = "admin"
	checkWithheld = "withheld"
	checkProject  = "project"
	checkIssue    = wire.CheckIssue
	checkTarget   = "target"
	// checkDispatch is no check of the request: it is the run's read of what the reason points
	// at, recorded as a failed check when a read fails, so the row says why the request went to
	// its person.
	checkDispatch = "dispatch"
)

// Options are what a Runner judges with.
type Options struct {
	// Broker is cipherd as the judge calls it: the requests it holds, the read of one again before
	// the model, and the one verdict each run posts.
	Broker Broker
	// Dispatch is the read of what a request's reason points at, and Model the one model the
	// run asks.
	Dispatch Dispatch
	Model    Model
	// Admitted is the admitted-keys file (JUDGE_ADMITTED_FILE): a run asks the model about a key
	// only when it names the key with its guidance digest, Model's id and PromptDigest, and hands
	// the request to its person otherwise (checkAdmitted). A nil Admitted admits no key.
	Admitted *Admitted
	// SkipChecks turns the six checks, issue and target off as a bar: each is still made and
	// recorded, and none holds a request back, so the model is asked about a request a check
	// would have stopped. It is the negative control of the judge's own checks and is for
	// the broker's local stack alone (BROKER_JUDGE_TEST_SKIP_CHECKS): serve honours it only
	// beside a development store (Serve). The admitted check is no check of the request and
	// stays a bar. cipherd reads a check that failed for good in the verdict as a refusal
	// whatever the model answered.
	SkipChecks bool
	// Clock is the time each bound the judge itself arms is armed on: the run's runBudget
	// (Runner.begin), the time a request's hold has left when the scheduler reads it
	// (scheduler.offer), its Dispatch phase (dispatchPhase), the ask read's dispatchBound
	// (Runner.ask), each model call's modelBound and its one retry's pause (Model.Ask, through
	// agentloop.Request.Clock), the deadline the run's verdict is posted under (rowContext), and
	// serve's poll (Runner.Serve). A nil Clock is the wall clock.
	Clock clock.Clock
}

// Runner judges the requests cipherd holds for the judge. New takes the program's serving
// lifetime, which every run hangs off, so the runs end when the program does.
type Runner struct {
	ctx  context.Context
	opts Options
	// sched is the process's run scheduler (R3): every request Consider is handed goes through
	// it, and it starts the runs, queues them or hands them over.
	sched *scheduler
	// runs is every run and hand-over in flight, which Serve waits for before it returns, so a
	// verdict already being posted lands when the program stops.
	runs sync.WaitGroup
}

// New is the runner of one judge process. ctx is that process's serving lifetime.
func New(ctx context.Context, o Options) *Runner {
	r := &Runner{ctx: ctx, opts: o}
	r.sched = newScheduler(r.clock(), r.begin, r.handOver)
	return r
}

// clock is the time a run's bounds are armed on: Options.Clock, or the wall clock when it is nil.
func (r *Runner) clock() clock.Clock { return cmp.Or[clock.Clock](r.opts.Clock, clock.Real()) }

// Consider offers one held request, as the held answer read it, to the process's scheduler and
// returns at once. The scheduler starts its run, queues it, or hands it to its person with a
// verdict that names the bound it met, and a record it has already taken while its hold lasts it
// takes no more (scheduler.offer), however many polls answer it.
func (r *Runner) Consider(rec wire.JudgeHeldRecord) {
	r.sched.offer(newRequest(rec))
}

// begin starts one run of p on a goroutine of its own off the runner's context, under the
// model-call slots the scheduler took for it, and calls done once the run has posted its verdict,
// which frees them. The run ends runBudget from its start, or at the runner's own deadline when
// that comes first, since the run's context ends there too, and its Dispatch phase and its
// verdict's deadline are reckoned from that end. The end is armed on the run's clock and carried in
// the run's context (runEnd), since a context a clock other than the wall clock made need not
// report its deadline (a clocktest.Fake's does not).
//
// A request that waited in the queue is read again first (Broker.Record): one cipherd no longer
// holds — its session cancelled it, a person decided it, its pending window or its hold passed
// while it waited — leaves the queue with no run and no verdict, as one whose hold ended does
// (scheduler.walk), and one it still holds is judged on its facts as cipherd reads them now. A
// read that failed is no such answer, so the run goes on, on the facts it was offered with, and
// its own read before the model records what it finds.
func (r *Runner) begin(p request, queued bool, done func()) {
	r.runs.Add(1)
	go func() {
		defer r.runs.Done()
		defer done()
		ctx, cancel := r.runContext(r.ctx)
		defer cancel()
		if queued {
			now, err := r.opts.Broker.Record(ctx, p.RecordID)
			switch {
			case errors.Is(err, ErrNotHolding):
				slog.Info("broker judge: a queued request left the judge's hold before its run started; nothing is posted",
					"record", p.RecordID, "request", p.RequestID, "reason", err)
				return
			case err == nil:
				p = newRequest(now)
			}
		}
		r.consider(ctx, p)
	}()
}

// runContext is the context one run is made under: parent's, ending runBudget from now on the
// run's clock, or at parent's own deadline when that comes first, and carrying that end (runEnd).
func (r *Runner) runContext(parent context.Context) (context.Context, context.CancelFunc) {
	c := r.clock()
	end := c.Now().Add(runBudget)
	if deadline, ok := parent.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	ctx, cancel := c.WithDeadline(parent, end)
	return context.WithValue(ctx, runEndKey{}, end), cancel
}

// handOver hands p to its person, on a goroutine of its own, with the verdict whose one failed
// check is the process's bound p met (wire.CheckBound), its name as the check's detail. It asks
// neither Dispatch nor the model.
func (r *Runner) handOver(p request, bound string) {
	r.runs.Add(1)
	go func() {
		defer r.runs.Done()
		r.write(r.ctx, p, verdictRow{
			checks: []wire.JudgeCheck{{Check: wire.CheckBound, Detail: bound}}, bound: bound, verdict: Verdict{Word: Deny},
			scopeDigest: p.ScopeDigest, policyRevision: p.PolicyRevision,
		})
	}()
}

// runEndKey is the key of the run's end in the context begin gives the run.
type runEndKey struct{}

// runEnd is when the run whose context ctx is ends: the end begin carries in it, on the run's
// clock, which is runBudget from the run's start or the runner's own deadline when that comes
// first; else the deadline ctx reports, as the context a caller other than begin passes, such
// as a test's own, does; else zero, for a run with no end of its own.
func runEnd(ctx context.Context) time.Time {
	if end, ok := ctx.Value(runEndKey{}).(time.Time); ok {
		return end
	}
	end, _ := ctx.Deadline()
	return end
}

// dispatchPhase is the one bound a run's Dispatch phase runs under, armed on c for a run that ends
// at end on c: ctx, ended dispatchBound from c's now or rowReserve before end, whichever comes
// first; a zero end is a run with no end of its own. The run's end is given rather than read from
// ctx, because a context a clock other than the wall clock made need not report its deadline (a
// clocktest.Fake's does not).
func dispatchPhase(ctx context.Context, c clock.Clock, end time.Time) (context.Context, context.CancelFunc) {
	deadline := c.Now().Add(dispatchBound)
	if !end.IsZero() && end.Add(-rowReserve).Before(deadline) {
		deadline = end.Add(-rowReserve)
	}
	return c.WithDeadline(ctx, deadline)
}

// consider is one run, from the first check to the verdict it posts.
func (r *Runner) consider(ctx context.Context, p request) {
	if ctx.Err() != nil {
		return
	}
	r.write(ctx, p, r.run(ctx, p, r.reread))
}

// reread is the read of p again that a run of the judge's makes before the model: the record as
// cipherd holds it now (Broker.Record), and ErrNotHolding where it holds it no longer.
func (r *Runner) reread(ctx context.Context, p request) (request, error) {
	now, err := r.opts.Broker.Record(ctx, p.RecordID)
	if err != nil {
		return request{}, err
	}
	return newRequest(now), nil
}

// run makes one run's checks and its model calls, and answers the verdict they make. It asks the
// model only when every check passed, or the checks are off as a bar, and then only after reading
// the request again (reread): a request cipherd no longer holds ends the run with nothing to post,
// and one it holds is what the model is shown of each key, its seconds and its guidance, and what
// the verdict's scope digest and policy revision name. The model's input is bounded on that data
// (inputFits), and each key the run asks about must be admitted (checkAdmitted), so a request past
// either goes to its person with no model call. A run a check stops names the scope the request
// was offered with.
func (r *Runner) run(ctx context.Context, p request, reread func(context.Context, request) (request, error)) verdictRow {
	checks, data := r.beforeTheModel(ctx, p)
	row := verdictRow{checks: checks, verdict: Verdict{Word: Deny}, scopeDigest: p.ScopeDigest, policyRevision: p.PolicyRevision}
	if firstFailure(checks) != nil && !r.opts.SkipChecks {
		return row
	}
	now, err := reread(ctx, p)
	switch {
	case errors.Is(err, ErrNotHolding):
		row.gone = err.Error()
		return row
	case err != nil:
		row.err = fmt.Errorf("the request could not be read again before the model: %w", err)
		return row
	}
	row.scopeDigest, row.policyRevision = now.ScopeDigest, now.PolicyRevision
	data.Keys = keysOf(now)
	if ok, detail := inputFits(data); !ok {
		row.checks = append(row.checks, wire.JudgeCheck{Check: checkDispatch, Detail: detail})
		if !r.opts.SkipChecks {
			return row
		}
	}
	ok, detail := r.admitted(now)
	admitted := wire.JudgeCheck{Check: checkAdmitted, Passed: ok}
	if !ok {
		admitted.Detail = detail
	}
	row.checks = append(row.checks, admitted)
	if !ok {
		return row
	}
	row.asked = true
	row.calls = r.askEachKey(ctx, data)
	row.verdict, row.usage, row.raw, row.err = combine(row.calls)
	return row
}

// keysOf is what the model is shown of each key p's run decides, in p's order: its name, the
// longest grant of it the judge may make, and its guidance, as the held answer gives them, and
// nothing of a key the session gets at once beside them, which no guidance is about.
func keysOf(p request) []KeyData {
	keys := make([]KeyData, 0, len(p.decided))
	for _, name := range p.decided {
		key, _ := keyNamed(p, name)
		keys = append(keys, KeyData{Name: name, JudgeSeconds: uint32(key.MaxGrantSeconds), Guidance: key.Guidance})
	}
	return keys
}

// keyNamed is the entry of p's keys for name, and whether the held answer gave one.
func keyNamed(p request, name string) (wire.JudgeKey, bool) {
	i := slices.IndexFunc(p.Keys, func(k wire.JudgeKey) bool { return k.Name == name })
	if i < 0 {
		return wire.JudgeKey{Name: name}, false
	}
	return p.Keys[i], true
}

// admitted is the admitted check of p, read again: whether each key its run decides is admitted
// (Admitted.admits), and, for the first that is not, why.
func (r *Runner) admitted(p request) (bool, string) {
	for _, name := range p.decided {
		key, given := keyNamed(p, name)
		if !given {
			return false, fmt.Sprintf("cipherd answered no data of %s", name)
		}
		if ok, why := r.opts.Admitted.admits(key, r.opts.Model.ID); !ok {
			return false, why
		}
	}
	return true, ""
}

// What one key's call did, as the row's calls name it: the model granted the key, denied it,
// answered person, which sends the request to its person and is no deny, or gave no verdict (a
// fault, a time-out, an answer outside the three words, a grant naming no issue of the
// request's), which is no deny either.
const (
	callGranted = "granted"
	callDenied  = "denied"
	callPerson  = "person"
	callFailed  = "failed"
)

// keyCall is one model call of a run: the one key it decided, and what the model answered for it.
type keyCall struct {
	key     string
	verdict Verdict
	usage   agentloop.Usage
	raw     string
	err     error
}

func (c keyCall) did() string {
	switch {
	case c.err != nil:
		return callFailed
	case c.verdict.Word == Grant:
		return callGranted
	case c.verdict.Word == Person:
		return callPerson
	default:
		return callDenied
	}
}

// word is the call's word in the verdict (wire.JudgeVerdictKey.Word): the model's, and none for a
// call that gave no verdict.
func (c keyCall) word() string {
	if c.err != nil {
		return ""
	}
	return c.verdict.Word
}

// askEachKey decides each key of data in a model call of its own, all at once, each shown that
// one key, its seconds and its own owner's guidance beside the request's reason, issue and ask, and
// nothing of any other key. One owner's guidance is an instruction only for that owner's key: a
// guidance that tries to steer another key cannot reach that key's call, which never holds it.
// The calls run side by side, each under modelBound, so a request of N judge keys makes N calls
// and waits as long as the slowest of them, not their sum. They run under the model-call slots
// the scheduler took for the run before it began, one for each key (scheduler.tryStart), which
// the run frees only at its end. The answers come back in data's key order.
func (r *Runner) askEachKey(ctx context.Context, data Data) []keyCall {
	calls := make([]keyCall, len(data.Keys))
	// Each call's bounds are armed on the run's clock: the copy of the one Model carries it.
	model := r.opts.Model
	model.clock = r.clock()
	var wg sync.WaitGroup
	for i, key := range data.Keys {
		one := data
		one.Keys = []KeyData{key}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := keyCall{key: key.Name}
			c.verdict, c.usage, c.raw, c.err = model.Ask(ctx, one)
			calls[i] = c
		}()
	}
	wg.Wait()
	return calls
}

// combine is the run's verdict from its calls: grant only when every call granted; deny, final,
// when any call denied, with the first denying key's reason; and otherwise no grant, handed to the
// request's person: when a call failed to give a verdict, with that call's error, and when a call
// answered person, with its reason. A deny beats every other answer: a key's owner said no, and
// asking the person would only ask past that. Until INFRA-7995, a person answer of one key hands
// the whole request to its person, as a failed call does. Usage is the sum of every call's. Where
// the run decided several keys, each reason and error it carries names its key; one key's reason
// is the model's own words, as it always was. cipherd reads the posted keys' words by the same
// rule (requests' actOf), and this is the run's own reading of them, for its log line and for
// Decide.
func combine(calls []keyCall) (Verdict, agentloop.Usage, string, error) {
	var usage agentloop.Usage
	for _, c := range calls {
		usage = agentloop.SumUsage(usage, c.usage)
	}
	if len(calls) == 0 {
		return Verdict{Word: Deny}, usage, "", errors.New("the request named no key for the model to decide")
	}
	said := func(c keyCall) string {
		if len(calls) == 1 {
			return c.verdict.Reason
		}
		return c.key + ": " + c.verdict.Reason
	}
	for _, c := range calls {
		if c.err == nil && c.verdict.Word == Deny {
			return Verdict{Word: Deny, Reason: record.Sanitize(said(c), maxReasonRunes)}, usage, "", nil
		}
	}
	for _, c := range calls {
		if c.err != nil {
			if len(calls) == 1 {
				return Verdict{Word: Deny}, usage, c.raw, c.err
			}
			return Verdict{Word: Deny}, usage, c.raw, fmt.Errorf("the call deciding %s: %w", c.key, c.err)
		}
	}
	for _, c := range calls {
		if c.verdict.Word == Person {
			return Verdict{Word: Person, Reason: record.Sanitize(said(c), maxReasonRunes)}, usage, "", nil
		}
	}
	reasons := make([]string, 0, len(calls))
	for _, c := range calls {
		reasons = append(reasons, said(c))
	}
	return Verdict{Word: Grant, Reason: record.Sanitize(strings.Join(reasons, "; "), maxReasonRunes)}, usage, "", nil
}

// beforeTheModel makes the six checks, in order, then the reads of what the reason points at, the
// issue check and the target check, and builds the data the model would be shown but its keys,
// which run reads off the request as it reads it again. The six read the facts cipherd gave of
// each name in the held answer (wire.JudgeKeyChecks), so they ask nothing of cipherd or Dispatch.
// It stops at the first failure, so a request whose keys' tags do not let the judge decide it
// costs no Dispatch read and no model call. Under Options.SkipChecks it makes every check all the
// same, recording each, so the negative control shows the model a request a check would have
// stopped; a read of Dispatch that failed still ends the checks, since no check after it has what
// it reads. A request that fails the issue check costs no ask read, unless the checks are off.
func (r *Runner) beforeTheModel(ctx context.Context, p request) ([]wire.JudgeCheck, Data) {
	var checks []wire.JudgeCheck
	// add records one check and answers whether the run goes on: it stops at the first
	// failure, unless the checks have been turned off as a bar. final marks a failure that
	// ends the run with a refusal rather than a hand-over.
	add := func(name string, ok bool, detail string, final bool) bool {
		c := wire.JudgeCheck{Check: name, Passed: ok}
		if !ok {
			c.Detail, c.Final = detail, final
		}
		checks = append(checks, c)
		return ok || r.opts.SkipChecks
	}

	facts := make(map[string]wire.JudgeKeyChecks, len(p.Checks))
	for _, f := range p.Checks {
		facts[f.Name] = f
	}
	data := Data{Reason: p.Reason, Target: targetData(p.Target)}

	if ok, detail := judgeTags(p, facts); !add(checkJudgeTag, ok, detail, false) {
		return checks, data
	}
	if ok, detail := lifetimeAllowed(p, facts); !add(checkLifetime, ok, detail, false) {
		return checks, data
	}

	// One read of cipherd's per key answers the next three checks: the policy's outcome, the
	// admin tag and the withheld names all come back together, off one snapshot. Each check names
	// the first key it failed for. Every key of the request is read, the ones granted at once too,
	// since the grant releases them all: a key the judge decides must still need approval, and a
	// key the session got at once must still need none.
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
	for _, name := range p.Names {
		f, given := facts[name]
		switch {
		case !given:
			if policyOK {
				policyOK, policyDetail = false, fmt.Sprintf("the policy could not be re-read: cipherd answered no facts of %s", name)
			}
			continue
		case f.PolicyError != "":
			if policyOK {
				policyOK, policyDetail = false, "the policy could not be re-read: "+f.PolicyError
			}
			continue
		}
		if f.Admin && adminOK {
			adminOK, adminDetail = false, decidedByAPerson(name)
		}
		if f.Withheld && withheldOK {
			withheldOK, withheldDetail = false, fmt.Sprintf("%s is withheld from this session", name)
		}
		switch {
		case policyFinal:
		case f.Outcome == outcomeDeny:
			policyOK, policyDetail, policyFinal = false, fmt.Sprintf("the policy denies %s to this session now", name), true
		case f.Withheld, !policyOK:
		case f.Decided && f.Outcome != outcomeApproval:
			policyOK, policyDetail = false, fmt.Sprintf("the policy answers %s for %s now, not approval", f.Outcome, name)
		case !f.Decided && f.Outcome != outcomeAutomatic:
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
	for _, name := range p.Names {
		f := facts[name]
		switch {
		case f.ProjectError != "":
			projectOK, projectDetail = false, fmt.Sprintf("whether the request for %s belongs to a private project (by the secret, the credential that asked, or an issue its reason names) could not be read: %s", name, f.ProjectError)
		case f.Private:
			projectOK, projectDetail = false, fmt.Sprintf("the request for %s belongs to a private project (by the secret, the credential that asked, or an issue its reason names), or the secret to one Dispatch does not hold, which a person decides", name)
		}
		if !projectOK {
			break
		}
	}
	if !add(checkProject, projectOK, projectDetail, false) {
		return checks, data
	}

	// What the reason points at, read from Dispatch. A read that failed hands the request to its
	// person, since neither the issue check nor the guidance can be judged without what it would
	// have shown. The issue's reads run under one dispatchPhase, armed on the run's clock and
	// ended rowReserve before the run's end (runEnd) at the latest, so however slowly Dispatch
	// answers, the ask read, the model call and the verdict's post keep the parts of runBudget the
	// arithmetic gives them; the ask has a bound of its own. An ask id Dispatch holds nothing
	// under is shown to the model as that.
	phase, cancel := dispatchPhase(ctx, r.clock(), runEnd(ctx))
	defer cancel()
	key := record.IssueKeyInReason(p.Reason)
	issue, ok, detail := r.issue(phase, key, &data)
	if !ok {
		add(checkDispatch, false, detail, false)
		return checks, data
	}
	// The issue check (R10): the judge decides only a request whose reason names an open issue of
	// a project its requester's credential names. It is made on the issue read alone, so a request
	// that fails it costs no ask read; it is recorded after a failed ask read, as the record's
	// order (dispatch, then issue) has it.
	issueOK, issueDetail := issueOpen(p, key, issue)
	if issueOK || r.opts.SkipChecks {
		if ok, detail := r.ask(ctx, p, &data); !ok {
			add(checkDispatch, false, detail, false)
			return checks, data
		}
	}
	if !add(checkIssue, issueOK, issueDetail, false) {
		return checks, data
	}
	// The target check (R12): a judged grant reaches only the target its request names, so a key
	// that declares a target kind is decided only for a request that names one target of it.
	ok, detail = targetNamed(p)
	add(checkTarget, ok, detail, false)
	return checks, data
}

// inputFits is whether each key's call of data fits maxInputBytes. R9 shows the model the whole
// plan and every recorded approval, and cuts nothing: data past the bound hands the request to
// its person with no model call, and the failed check's detail starts "input-bound".
func inputFits(data Data) (bool, string) {
	for _, key := range data.Keys {
		one := data
		one.Keys = []KeyData{key}
		block, err := json.Marshal(one)
		if err != nil {
			return false, fmt.Sprintf("the data for the model could not be encoded: %v", err)
		}
		if len(block) > maxInputBytes {
			return false, fmt.Sprintf("input-bound: the call deciding %s would show the model %d bytes, past the %d its input takes; nothing is cut", key.Name, len(block), maxInputBytes)
		}
	}
	return true, ""
}

// targetNamed is the target check (R12): every key the run decides that declares a target kind
// (wire.JudgeKey.TargetKind, its target tag) is decided only for a request whose signed locations
// name a target of that kind (wire.JudgeHeldRecord.Target), and, for a GitHub repository, not
// GitHub's account form, which names no one repository a grant could be held to. A request that
// names none, the account form, a target of another kind, or locations no request could sign goes
// to its person with no model call. A request of several names signs no target at all (record's
// one-detail rule), so its words tell the requester to ask for each such name alone with --target.
// A key that declares no kind, as AIRLOCK_JUDGE_PROBE and DATADOG_DISPATCH_RUM_READ declare none,
// asks nothing of the target.
func targetNamed(p request) (bool, string) {
	var target record.Target
	if p.Target != nil {
		read, err := record.ParseTarget(p.Target.Locations)
		switch {
		case err != nil:
			return false, fmt.Sprintf("the request's target %q could not be read: %v", p.Target.Locations, err)
		case read.Kind() != p.Target.Kind:
			return false, fmt.Sprintf("the request's target %q is of kind %s, not the %s cipherd named", p.Target.Locations, read.Kind(), p.Target.Kind)
		}
		target = read
	}
	for _, name := range p.decided {
		key, _ := keyNamed(p, name)
		switch {
		case key.TargetKind == "":
		case target.Kind() == "" && len(p.Names) > 1:
			return false, fmt.Sprintf("%s takes a target of kind %s, and a request of several names names none: ask for %s alone, with --target naming its target", name, key.TargetKind, name)
		case target.Kind() == "":
			return false, fmt.Sprintf("%s takes a target of kind %s, and the request names none: ask again with --target naming its target", name, key.TargetKind)
		case target.Kind() != key.TargetKind:
			return false, fmt.Sprintf("%s takes a target of kind %s, and the request names %s, of kind %s", name, key.TargetKind, target.String(), target.Kind())
		case target.AccountForm():
			return false, fmt.Sprintf("%s takes a GitHub repository, and the request names the account %s whole: ask again with --target %s/REPOSITORY", name, target.Account, target.Account)
		}
	}
	return true, ""
}

// targetData is the target the model is shown, as the held answer gives it, nil for none.
func targetData(target *wire.JudgeTarget) *TargetData {
	if target == nil {
		return nil
	}
	return &TargetData{Kind: target.Kind, Locations: target.Locations}
}

// judgeTags is the first check: every key the judge decides carries a judge tag in the policy
// cipherd serves now (wire.JudgeKeyChecks.JudgeSeconds). Create held the request for the judge on
// the policy it read then; a retag since may have taken the tag away, and such a request is its
// person's to decide. A key the session gets at once needs no decision, so no tag of it is asked
// for.
func judgeTags(p request, facts map[string]wire.JudgeKeyChecks) (bool, string) {
	if len(p.decided) == 0 {
		return false, "the request names no key that needs a decision"
	}
	for _, name := range p.decided {
		if facts[name].JudgeSeconds <= 0 {
			return false, decidesNothingFor(name)
		}
	}
	return true, ""
}

// lifetimeAllowed is the second check: the grant has a lifetime — the one the request signed,
// else the broker's default, which for a judge key is its judge seconds — within the class's 15
// minutes and within the judge seconds of every key the judge decides. Create refuses a request
// that asks for longer, so a failure here is a judge tag that moved under the request.
func lifetimeAllowed(p request, facts map[string]wire.JudgeKeyChecks) (bool, string) {
	switch {
	case p.LifetimeSeconds == nil:
		return false, "the request signed no lifetime, and the judge decides none that lasts as long as the session"
	case time.Duration(*p.LifetimeSeconds)*time.Second > maxJudgedLifetime:
		return false, fmt.Sprintf("the request asks for %d seconds, past the %s the judge decides", *p.LifetimeSeconds, maxJudgedLifetime)
	}
	for _, name := range p.decided {
		seconds := facts[name].JudgeSeconds
		if seconds <= 0 {
			return false, decidesNothingFor(name)
		}
		if !record.JudgeAllowsLifetime(uint32(seconds), *p.LifetimeSeconds) {
			return false, fmt.Sprintf("the request asks for %d seconds of %s, past the %d its judge tag lets the judge decide", *p.LifetimeSeconds, name, seconds)
		}
	}
	return true, ""
}

// decidesNothingFor is the sentence the first two checks write for a key whose tags give the
// judge nothing of it.
func decidesNothingFor(name string) string {
	return fmt.Sprintf("%s carries no judge tag, so the judge decides nothing of it", name)
}

// decidedByAPerson is the sentence the admin check writes, and the one a person reads in the
// request.judged row of a request the judge handed over for naming a secret a person approves
// every release of (policy.Secret.PersonApprovesEveryRelease). It says both halves of why: what
// the key is, and that the promise is unconditional — every release of such a credential is
// approved by a person, and no judge tag on the key can undo that
// (policy.TagAdmin, the broker's concepts document).
func decidedByAPerson(name string) string {
	return fmt.Sprintf("%s is an administrator's secret or an Anthropic federation secret, and a person approves every release of one", name)
}

// issue reads the Dispatch issue key names, the first issue key of the signed reason, when there
// is one, into data, so the model can read the act against it: its spec extract, its whole plan,
// and every approval it records, newest first. It answers the issue as Dispatch holds it, which
// the issue check reads (issueOpen), and nil for no key and for a key Dispatch holds no issue for,
// which data shows as not found; a read that failed answers false, and the run hands the request
// over with no model call.
//
// ctx is the Dispatch phase's: the issue's reads share one dispatchBound, so the phase costs the
// run what runBudget gave it however the reads go.
func (r *Runner) issue(ctx context.Context, key string, data *Data) (*Issue, bool, string) {
	if key == "" {
		return nil, true, ""
	}
	issue, err := r.opts.Dispatch.Issue(ctx, key)
	switch {
	case errors.Is(err, ErrNoIssue):
		data.Issue = &IssueData{Key: key, Status: notFound}
		return nil, true, ""
	case err != nil:
		data.Issue = &IssueData{Key: key}
		return nil, false, fmt.Sprintf("issue %s could not be read: %v", key, err)
	}
	data.Issue = &IssueData{
		Key: issue.Key, Title: issue.Title, Status: issue.Status,
		Spec: specExtract(issue.Spec), SpecPresent: issue.HasSpec,
		Plan:      PlanData{Text: issue.Plan, Version: issue.PlanVersion, Present: issue.HasPlan},
		Approvals: newestFirst(issue.Approvals),
		Found:     true,
	}
	return &issue, true, ""
}

// doneStatus is the status Dispatch gives an issue whose work is over (model.IssueStatuses): a
// request naming such an issue names no work the judge could hold it to.
const doneStatus = "done"

// issueOpen is the issue check (R10), on what the run's issue read found of key, the first issue
// key of p's signed reason (record.IssueKeyInReason): it passes only when there is a key, Dispatch
// holds an issue under it, the issue is not done, and its project is one of those the requester's
// credential names (wire.JudgeHeldRecord.Projects, which cipherd reads as
// requests.Machine.credentialProjects). A request that fails it goes to its person with no model
// call and no refusal, since a person may decide it; the failed check's detail starts with what
// failed: wire.IssueNoKey, wire.IssueNotFound, wire.IssueDone or wire.IssueProject. The first key
// is the one read, as the model's grant must name it (Model.Ask): a reason whose first word of a
// key's form is no issue, such as "SHA-256", names no issue Dispatch holds, and goes to its
// person.
func issueOpen(p request, key string, issue *Issue) (bool, string) {
	switch {
	case key == "":
		return false, wire.IssueNoKey + ": the reason names no Dispatch issue key, and the judge decides only a request whose reason names an open issue of its requester's project"
	case issue == nil:
		return false, fmt.Sprintf("%s: Dispatch holds no issue %s, the first issue key the reason names", wire.IssueNotFound, key)
	case issue.Status == doneStatus:
		return false, fmt.Sprintf("%s: issue %s is done, so the request names no open work", wire.IssueDone, key)
	case !slices.Contains(p.Projects, issue.Project):
		named := "none"
		if len(p.Projects) > 0 {
			named = strings.Join(p.Projects, ", ")
		}
		return false, fmt.Sprintf("%s: issue %s belongs to project %q, which the requester's credential does not name (it names %s)", wire.IssueProject, key, issue.Project, named)
	}
	return true, ""
}

// newestFirst is every approval of an issue as the model is shown it, newest first, with who gave
// it as Dispatch records it; an approval nobody gave yet (a document still a draft) has no time
// and comes last. It is an empty list, never null, for an issue that records none, so the model
// reads that no approval is recorded.
func newestFirst(approvals []Approval) []ApprovalData {
	shown := make([]ApprovalData, 0, len(approvals))
	for _, a := range slices.SortedStableFunc(slices.Values(approvals), func(a, b Approval) int { return b.At.Compare(a.At) }) {
		shown = append(shown, ApprovalData{
			Document: a.Document, State: a.State, Version: a.Version,
			By: a.By, AskID: a.AskID, Reason: a.Reason, Answer: a.Answer,
		})
	}
	return shown
}

// ask reads the Dispatch ask the signed reason cites, when it cites one, into data: its issue,
// its state, the question, the options, and the answer with who gave it. Nothing requires a
// reason to cite one; a key's guidance can ask for one, and this is what lets the model see that
// the ask is real. An id Dispatch holds no ask for is shown as not found; a read that failed
// answers false, and the run hands the request over. The read gets a dispatchBound of its own, on
// the run's clock.
func (r *Runner) ask(ctx context.Context, p request, data *Data) (bool, string) {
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

// verdictRow is one run's outcome, and what its verdict is made from (Runner.verdict).
type verdictRow struct {
	checks []wire.JudgeCheck
	// scopeDigest and policyRevision are the scope the verdict names: the request's as the run
	// read it again before the model, else as it was offered.
	scopeDigest    string
	policyRevision int64
	// bound is the process's bound a hand-over met before any run of it (scheduler.offer), ""
	// for every run.
	bound string
	// asked is whether the model was asked at all: a run stopped by a check was not.
	asked bool
	// calls is each key's own model call, in the request's key order (askEachKey); verdict,
	// usage, raw and err are what combine made of them.
	calls   []keyCall
	verdict Verdict
	usage   agentloop.Usage
	// raw is the model's reply when it did not parse, and err what failed when the call
	// did, or why the request could not be read again; raw is already clamped and filtered.
	raw string
	err error
	// gone is why a run whose checks let it ask the model posts nothing: the read again answered
	// that cipherd no longer holds the request (ErrNotHolding). Empty for every other run.
	gone string
}

// verdict is the one verdict row's run posts: the scope it names, the run's model and prompt
// digest, its checks, and for a run that asked the model each key's word and reason, each key's
// call, the calls' usage and what failed. A run that asked the model decides, as does a run a
// check refused for good; every other run, the bound's hand-over among them, hands the request to
// its person. Under Options.SkipChecks no check is posted final, so none refuses the request in
// cipherd (requests' actOf): a grant the model gave a request a check would have stopped meets
// cipherd's own guard in the decision transaction, which refuses the approval and hands the request
// to its person.
func (r *Runner) verdict(p request, row verdictRow) wire.JudgeVerdict {
	v := wire.JudgeVerdict{
		RecordID: p.RecordID, ScopeDigest: row.scopeDigest, PolicyRevision: row.policyRevision,
		Model: r.opts.Model.ID, PromptDigest: PromptDigest(), Outcome: wire.VerdictHandOver,
		Checks: append([]wire.JudgeCheck{}, row.checks...), Keys: []wire.JudgeVerdictKey{}, Calls: []wire.JudgeCall{},
		RawAnswer: row.raw, Bound: row.bound,
	}
	if r.opts.SkipChecks {
		for i := range v.Checks {
			v.Checks[i].Final = false
		}
	}
	if row.err != nil {
		v.Error = record.Sanitize(row.err.Error(), maxRawAnswer)
	}
	failed := decidingFailure(row.checks)
	switch {
	case row.asked:
		v.Outcome = wire.VerdictDecide
		for _, c := range row.calls {
			v.Keys = append(v.Keys, wire.JudgeVerdictKey{Name: c.key, Word: c.word(), Reason: c.verdict.Reason})
			call := wire.JudgeCall{Key: c.key, Verdict: c.did(), Reason: c.verdict.Reason, RawAnswer: c.raw}
			if c.err != nil {
				call.Error = record.Sanitize(c.err.Error(), maxRawAnswer)
			}
			v.Calls = append(v.Calls, call)
		}
		// The judge sets no agentloop.Price, which is where every Usage.CostUSD comes from, so
		// the verdict carries the counts and cipherd's row says it priced nothing (D13).
		v.Usage = &wire.JudgeUsage{
			Input: int64(row.usage.Input), Output: int64(row.usage.Output), CacheWrite: int64(row.usage.CacheWrite),
			CacheRead: int64(row.usage.CacheRead), Reasoning: int64(row.usage.Reasoning), Metered: row.usage.Metered,
		}
	case row.bound == "" && failed != nil && failed.Final && !r.opts.SkipChecks:
		v.Outcome = wire.VerdictDecide
	}
	return v
}

// write is the one place a run writes anything: it posts the run's verdict (Runner.verdict) to
// cipherd, which commits it in the decision's own transaction and answers what became of the
// request. The verdict is posted on a context of its own (rowContext), so the run's deadline cannot
// cancel the one write that records what the judge was asked. A run whose own context ended first,
// and one that found cipherd no longer holds its request, post nothing.
func (r *Runner) write(ctx context.Context, p request, row verdictRow) {
	if ctx.Err() != nil {
		// The run's budget went, or the judge stopped serving, so nothing is posted. The hold
		// runs out at its own time and the request is then its person's (requests.JudgeHold).
		slog.Info("broker judge: the run ended before it wrote anything", "record", p.RecordID,
			"request", p.RequestID, "secrets", p.Names, "reason", ctx.Err())
		return
	}
	if row.gone != "" {
		slog.Info("broker judge: the request left the judge's hold before the model was asked; nothing is posted",
			"record", p.RecordID, "request", p.RequestID, "reason", row.gone)
		return
	}
	postCtx, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
	defer cancel()
	answer, err := r.opts.Broker.Verdict(postCtx, r.verdict(p, row))
	if err != nil {
		r.notPosted(p, row, err)
		return
	}
	r.logged(p, row, answer.Verdict)
}

// notPosted is the one line for a verdict cipherd did not commit as posted, err being what the
// post answered, with the model's usage beside it for a run that asked the model, since nothing
// else records what such a run cost. A record cipherd no longer holds (ErrNotHolding), a scope
// that moved under the judge (ErrScopeChanged) and a grant whose reason names another issue
// (ErrVerdictIssueMismatch) are the ordinary ends of a race or of a reason the judge read, and
// are INFO: the request is its person's already, and the judge posts nothing more. A post cipherd
// never answered (ErrNoAnswer) may have landed, so it is a WARN that says the hold runs out if it
// did not. Any other refusal is one the judge should not have met, and is an ERROR.
func (r *Runner) notPosted(p request, row verdictRow, err error) {
	attrs := []any{"record", p.RecordID, "request", p.RequestID, "model", r.opts.Model.ID, "err", err}
	if row.asked {
		attrs = append(attrs, "input_tokens", row.usage.Input, "output_tokens", row.usage.Output,
			"cache_write_tokens", row.usage.CacheWrite, "cache_read_tokens", row.usage.CacheRead,
			"reasoning_tokens", row.usage.Reasoning, "metered", row.usage.Metered)
	}
	switch {
	case errors.Is(err, ErrNotHolding):
		slog.Info("broker judge: cipherd no longer holds the request for the judge, so the verdict changed nothing and nothing more is posted", attrs...)
	case errors.Is(err, ErrScopeChanged):
		slog.Info("broker judge: the request's scope or the committed policy revision moved since the judge read them, so cipherd took no decision and the request went to its person", attrs...)
	case errors.Is(err, ErrVerdictIssueMismatch):
		slog.Info("broker judge: cipherd took no grant, a key's reason naming another issue than the request's signed reason, and the request went to its person", attrs...)
	case errors.Is(err, ErrNoAnswer):
		slog.Warn("broker judge: cipherd did not answer the verdict, so whether it landed could not be read; if it did not, the hold runs out and the request goes to its person", attrs...)
	default:
		slog.Error("broker judge: the verdict could not be written", attrs...)
	}
}

// rowContext is the context a run's verdict is posted on: ctx's values without its cancellation,
// so the run's deadline cannot cancel the post, and a deadline of its own on c, the run's clock:
// the later of end, the run's end on c (runEnd), and rowReserve from now, so a post that cannot
// land still ends. A zero end, a run with no end of its own, leaves rowReserve from now.
func rowContext(ctx context.Context, c clock.Clock, end time.Time) (context.Context, context.CancelFunc) {
	deadline := c.Now().Add(rowReserve)
	if end.After(deadline) {
		deadline = end
	}
	return c.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// logged is the one line a run whose verdict cipherd committed leaves behind. It carries the
// model's own words — the reason, and the raw answer where there was one — already clamped and
// filtered (D12), the same strings the row holds and GET /v1/grant-log then serves. Its verdict is
// cipherd's answer: what became of the request, never a deny the judge did not make; calls is each
// key's call as key:what-it-did. A decision whose COMMIT cipherd could not read the end of
// (answerUnknown) says so at WARN first.
func (r *Runner) logged(p request, row verdictRow, verdict string) {
	attrs := []any{
		"record", p.RecordID, "request", p.RequestID, "session", p.Requester.SessionID,
		"approver", p.Approver, "secrets", p.Names, "model", r.opts.Model.ID,
		"asked", row.asked, "verdict", verdict, "reason", row.verdict.Reason,
	}
	if len(row.calls) > 0 {
		calls := make([]string, 0, len(row.calls))
		for _, c := range row.calls {
			calls = append(calls, c.key+":"+c.did())
		}
		attrs = append(attrs, "calls", strings.Join(calls, ","))
	}
	if failed := decidingFailure(row.checks); failed != nil {
		attrs = append(attrs, "failed_check", failed.Check, "failed_detail", failed.Detail)
	}
	if row.raw != "" {
		attrs = append(attrs, "raw_answer", row.raw)
	}
	if row.err != nil {
		attrs = append(attrs, "model_err", row.err)
	}
	switch verdict {
	case answerHandedOver:
		attrs = append(attrs, "handed_over", true)
	case answerUnknown:
		attrs = append(attrs, "applied", answerUnknown)
		slog.Warn("broker judge: whether cipherd's commit of the judge's decision applied could not be read; its row says applied unknown",
			"record", p.RecordID, "request", p.RequestID, "model", r.opts.Model.ID)
	}
	slog.Info("broker judge: wrote a verdict", attrs...)
}

// firstFailure is the first check that failed, and nil for a run every check passed.
func firstFailure(checks []wire.JudgeCheck) *wire.JudgeCheck {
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
func decidingFailure(checks []wire.JudgeCheck) *wire.JudgeCheck {
	for i := range checks {
		if !checks[i].Passed && checks[i].Final {
			return &checks[i]
		}
	}
	return firstFailure(checks)
}
