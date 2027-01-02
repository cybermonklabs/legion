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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const runBudget = 35 * time.Second

const dispatchBound = requests.JudgeDispatchBound

const maxJudgedLifetime = policy.MaxJudgeSeconds * time.Second

const notFound = "not found"

const (
	checkJudgeTag = "judge-tag"
	checkLifetime = "lifetime"
	checkPolicy   = "policy"
	checkAdmin    = "admin"
	checkWithheld = "withheld"
	checkProject  = "project"
	checkDispatch = "dispatch"
)

// check is one check and what it found. Detail says what the check read, and is written for a
// check that failed; a check that passed is its name and its result. Final is set on a failed
// check that ends the run with a refusal (Requests.DenyJudged) rather than a hand-over; the
// machine may decline that refusal (requests.DeniedByCheck), and the request then goes to its
// person all the same.
type check struct {
	Check  string `json:"check"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
	Final  bool   `json:"final,omitempty"`
}

type Requests interface {
	JudgePolicy(ctx context.Context, enrollmentID, name string) (now policy.Decision, withheld, admin bool, err error)

	JudgeProject(ctx context.Context, enrollmentID, name, reason string) (private bool, err error)

	JudgeRequestState(ctx context.Context, recordID string) (state string, err error)

	RecordScope(ctx context.Context, recordID string) (*policy.Set, string, error)

	ApplyJudgeDecision(ctx context.Context, recordID, modelID string, judged map[string]any, shownDigest string) (requests.Decision, error)

	LogJudged(ctx context.Context, recordID, modelID string, judged map[string]any) (requests.JudgedLog, error)

	DenyJudged(ctx context.Context, recordID, modelID string, judged map[string]any, why, shownDigest string, denial requests.JudgeDenial) (requests.Decision, error)
}

type Options struct {
	Policy     *policy.Current
	Dispatch   Dispatch
	Model      Model
	Requests   Requests
	SkipChecks bool
	Clock      clock.Clock
}

type Runner struct {
	ctx  context.Context
	opts Options
}

func New(ctx context.Context, o Options) *Runner {
	return &Runner{ctx: ctx, opts: o}
}

func (r *Runner) clock() clock.Clock { return cmp.Or[clock.Clock](r.opts.Clock, clock.Real()) }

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

type runEndKey struct{}

func runEnd(ctx context.Context) time.Time {
	if end, ok := ctx.Value(runEndKey{}).(time.Time); ok {
		return end
	}
	end, _ := ctx.Deadline()
	return end
}

func (r *Runner) consider(ctx context.Context, p requests.PendingRequest) {
	if ctx.Err() != nil {
		return
	}
	checks, data := r.beforeTheModel(ctx, p)
	row := verdictRow{checks: checks, verdict: Verdict{Word: Deny}}
	failed := decidingFailure(checks)
	mayAsk := firstFailure(checks) == nil || r.opts.SkipChecks
	if mayAsk {
		row.notPending = requests.SanitizeRedacted(r.stillPending(ctx, p), maxRawAnswer)
	}
	if row.notPending == "" && (mayAsk || failed != nil && failed.Final) {
		set, digest, err := r.opts.Requests.RecordScope(ctx, p.RecordID)
		switch {
		case err != nil:
			row.notPending = requests.SanitizeRedacted("the request's scope could not be read: "+err.Error(), maxRawAnswer)
		case !mayAsk:
			row.scopeDigest = digest
		default:
			row.scopeDigest = digest
			data.Keys = make([]KeyData, 0, len(p.Decided))
			for _, name := range p.Decided {
				seconds, _ := set.JudgeSeconds(name)
				data.Keys = append(data.Keys, KeyData{Name: name, JudgeSeconds: seconds, Guidance: set.Secrets[name].Guidance})
			}
			row.asked = true
			row.calls = r.askEachKey(ctx, data)
			row.verdict, row.usage, row.raw, row.err = combine(row.calls)
		}
	}
	r.write(ctx, p, row)
}

const (
	callGranted = "granted"
	callDenied  = "denied"
	callFailed  = "failed"
)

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
	default:
		return callDenied
	}
}

func (r *Runner) askEachKey(ctx context.Context, data Data) []keyCall {
	calls := make([]keyCall, len(data.Keys))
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

func combine(calls []keyCall) (Verdict, agentloop.Usage, string, error) {
	var usage agentloop.Usage
	for _, c := range calls {
		usage = agentloop.SumUsage(usage, c.usage)
	}
	if len(calls) == 0 {
		return Verdict{Word: Deny}, usage, "", errors.New("the request named no key for the model to decide")
	}
	// Each call's reason was redacted where the model gave it (Model.Ask). The names joined to
	// them here are the broker's own, and a secret's name before a colon (SHORT_JUDGE_KEY: the
	// reason …) reads to the detector as a name a credential is assigned to, so the joined text
	// is held to a request's rules (record.Sanitize) and not read for a credential again.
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
	reasons := make([]string, 0, len(calls))
	for _, c := range calls {
		reasons = append(reasons, said(c))
	}
	return Verdict{Word: Grant, Reason: record.Sanitize(strings.Join(reasons, "; "), maxReasonRunes)}, usage, "", nil
}

func (r *Runner) stillPending(ctx context.Context, p requests.PendingRequest) string {
	state, err := r.opts.Requests.JudgeRequestState(ctx, p.RecordID)
	switch {
	case err != nil:
		return "the request's state could not be read: " + err.Error()
	case state != "pending":
		return "the request is no longer pending: it is " + state
	}
	return ""
}

func (r *Runner) beforeTheModel(ctx context.Context, p requests.PendingRequest) ([]check, Data) {
	var checks []check
	// A failed check's detail can quote an error's text, so it is redacted where it is written:
	// the row, the judge's refusal and its log line each hold it so.
	add := func(name string, ok bool, detail string, final bool) bool {
		c := check{Check: name, Passed: ok}
		if !ok {
			c.Detail, c.Final = requests.SanitizeRedacted(detail, maxRawAnswer), final
		}
		checks = append(checks, c)
		return ok || r.opts.SkipChecks
	}

	set := r.opts.Policy.Get()
	data := Data{Reason: p.Reason}

	if ok, detail := judgeTags(set, p); !add(checkJudgeTag, ok, detail, false) {
		return checks, data
	}
	if ok, detail := lifetimeAllowed(set, p); !add(checkLifetime, ok, detail, false) {
		return checks, data
	}

	phase, cancel := requests.JudgeDispatchOn(ctx, r.clock(), runEnd(ctx))
	defer cancel()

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

	if ok, detail := r.issue(phase, p, &data); !ok {
		add(checkDispatch, false, detail, false)
		return checks, data
	}
	if ok, detail := r.ask(ctx, p, &data); !ok {
		add(checkDispatch, false, detail, false)
	}
	return checks, data
}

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
			return false, fmt.Sprintf("the request asks for %d seconds of %s, past the %d its judge tag lets the judge decide", *p.LifetimeSeconds, name, seconds)
		}
	}
	return true, ""
}

func decidesNothingFor(name string) string {
	return fmt.Sprintf("%s carries no judge tag, so the judge decides nothing of it", name)
}

func decidedByAPerson(name string) string {
	return fmt.Sprintf("%s is an administrator's secret or an Anthropic federation secret, and a person approves every release of one", name)
}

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
	return true, ""
}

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

type verdictRow struct {
	checks         []check
	scopeDigest    string
	asked          bool
	calls          []keyCall
	verdict        Verdict
	usage          agentloop.Usage
	raw            string
	err            error
	notPending     string
	notApplied     error
	appliedUnknown bool
	written        string
	decided        string
	refusal        string
}

func (v verdictRow) detail(modelID string) map[string]any {
	detail := map[string]any{
		"checks": v.checks,
		"model":  modelID,
		"asked":  v.asked,
		"reason": v.verdict.Reason,
		"priced": false,
	}
	if v.asked {
		detail["tokens"] = map[string]any{
			"input": v.usage.Input, "output": v.usage.Output,
			"cache_write": v.usage.CacheWrite, "cache_read": v.usage.CacheRead,
			"reasoning": v.usage.Reasoning, "metered": v.usage.Metered,
		}
		calls := make([]map[string]any, 0, len(v.calls))
		for _, c := range v.calls {
			call := map[string]any{"key": c.key, "verdict": c.did(), "reason": c.verdict.Reason}
			if c.err != nil {
				call["error"] = errorText(c.err)
			}
			if c.raw != "" {
				call["raw_answer"] = c.raw
			}
			calls = append(calls, call)
		}
		detail["calls"] = calls
	}
	if v.raw != "" {
		detail["raw_answer"] = v.raw
	}
	if v.err != nil {
		detail["error"] = errorText(v.err)
	}
	if v.notPending != "" {
		detail["not_pending"] = v.notPending
	}
	if v.notApplied != nil {
		detail["applied"] = false
		if errors.Is(v.notApplied, requests.ErrCommitUncertain) {
			detail["applied"] = requests.AppliedUnknown
		}
		detail["not_applied"] = errorText(v.notApplied)
	}
	return detail
}

// errorText is err as the judge writes it, in its row and in its log lines alike: its text with
// each credential in it found and replaced (requests.SanitizeRedacted), cut to maxRawAnswer, and ""
// for no error. The judge decides what it did from the error itself (errors.Is, errors.As); it
// writes only this text, since an error may quote what the model, the store or Dispatch answered.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return requests.SanitizeRedacted(err.Error(), maxRawAnswer)
}

func (r *Runner) write(ctx context.Context, p requests.PendingRequest, row verdictRow) {
	if ctx.Err() != nil {
		slog.Info("broker judge: the run ended before it wrote anything", "record", p.RecordID,
			"request", p.RequestID, "secrets", p.Secrets, "reason", ctx.Err())
		return
	}
	modelID := r.opts.Model.ID
	failed := decidingFailure(row.checks)
	refusing := false
	switch {
	case row.notPending != "":
	case failed != nil && failed.Final && !r.opts.SkipChecks:
		if row.notApplied = r.refuse(ctx, p, row, requests.DeniedByCheck); row.notApplied == nil {
			return
		}
		refusing = true
	case failed != nil && !r.opts.SkipChecks:
	case row.asked && row.err != nil:
	case row.asked && row.verdict.Word == Grant:
		dec, err := r.opts.Requests.ApplyJudgeDecision(ctx, p.RecordID, modelID, row.detail(modelID), row.scopeDigest)
		if err == nil {
			row.decided = dec.State
			r.logged(p, row)
			return
		}
		row.notApplied = err
	case row.asked:
		if row.notApplied = r.refuse(ctx, p, row, requests.DeniedByVerdict); row.notApplied == nil {
			return
		}
		refusing = true
	}
	rowCtx, cancel := rowContext(ctx, r.clock(), runEnd(ctx))
	defer cancel()
	wrote, err := r.opts.Requests.LogJudged(rowCtx, p.RecordID, modelID, row.detail(modelID))
	if err != nil {
		attrs := []any{"record", p.RecordID, "request", p.RequestID, "model", modelID, "err", errorText(err)}
		if row.notApplied != nil {
			attrs = append(attrs, "not_applied", errorText(row.notApplied))
		}
		slog.Error("broker judge: the verdict could not be written", attrs...)
		return
	}
	if wrote.Write == requests.JudgedAlreadyApplied {
		said := "broker judge: the judge's approval committed, and only its answer was lost; its own row records what it did, so no second row was written"
		if refusing {
			said = "broker judge: the judge's refusal committed, and only its answer was lost; its own row records what it did, so no second row was written"
		}
		slog.Info(said, "record", p.RecordID, "request", p.RequestID, "model", modelID, "err", errorText(row.notApplied))
		return
	}
	switch {
	case row.notApplied != nil && refusing:
		r.refusalNotApplied(p, modelID, row.notApplied, wrote.Write)
	case row.notApplied != nil:
		r.notApplied(p, modelID, row.notApplied, wrote.Write)
	}
	row.appliedUnknown = wrote.Write == requests.JudgedAppliedUnknown
	row.written = wrote.Verdict
	r.logged(p, row)
}

func (r *Runner) notApplied(p requests.PendingRequest, modelID string, err error, wrote requests.JudgedWrite) {
	attrs := []any{"record", p.RecordID, "request", p.RequestID, "model", modelID, "err", errorText(err)}
	switch {
	case wrote == requests.JudgedAppliedUnknown:
		slog.Warn("broker judge: whether the judge's approval applied could not be read: its COMMIT failed, and so did the read of its own row; the row it wrote says applied unknown",
			attrs...)
	case errors.Is(err, requests.ErrTerminal) || errors.Is(err, requests.ErrExpired) ||
		errors.Is(err, requests.ErrJudgeHoldEnded) || errors.Is(err, record.ErrNotApprover) ||
		errors.Is(err, requests.ErrScopeChanged) || errors.Is(err, requests.ErrTargetRefused) || errors.As(err, new(record.JudgeTagRefusal)):
		slog.Info("broker judge: the request was decided, expired, handed over or moved out of the judge's policy before the judge's grant landed",
			attrs...)
	case errors.Is(err, context.Canceled):
		slog.Info("broker judge: the broker stopped while the judge's approval was being written; the approval was not applied, and the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrCommitUncertain):
		slog.Warn("broker judge: the judge's approval's COMMIT failed, and its own row shows it did not apply; the request waits for its person",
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

func rowContext(ctx context.Context, c clock.Clock, end time.Time) (context.Context, context.CancelFunc) {
	deadline := c.Now().Add(requests.JudgeRowReserve)
	if end.After(deadline) {
		deadline = end
	}
	return c.WithDeadline(context.WithoutCancel(ctx), deadline)
}

func (r *Runner) refuse(ctx context.Context, p requests.PendingRequest, row verdictRow, denial requests.JudgeDenial) error {
	modelID := r.opts.Model.ID
	why := refusalOf(row)
	dec, err := r.opts.Requests.DenyJudged(ctx, p.RecordID, modelID, row.detail(modelID), why, row.scopeDigest, denial)
	if err != nil {
		return err
	}
	row.decided, row.refusal = dec.State, dec.Detail
	r.logged(p, row)
	return nil
}

func (r *Runner) refusalNotApplied(p requests.PendingRequest, modelID string, err error, wrote requests.JudgedWrite) {
	attrs := []any{"record", p.RecordID, "request", p.RequestID, "model", modelID, "err", errorText(err)}
	switch {
	case wrote == requests.JudgedAppliedUnknown:
		slog.Warn("broker judge: whether the judge's refusal applied could not be read: its COMMIT failed, and so did the read of its own row; the row it wrote says applied unknown",
			attrs...)
	case errors.Is(err, requests.ErrTerminal) || errors.Is(err, requests.ErrExpired) || errors.Is(err, requests.ErrJudgeHoldEnded) ||
		errors.Is(err, requests.ErrScopeChanged) || errors.Is(err, record.ErrNotApprover) || errors.As(err, new(record.JudgeTagRefusal)) ||
		errors.Is(err, requests.ErrJudgeCheckNoLongerDenies):
		slog.Info("broker judge: the request was decided, expired or handed over, its scope changed, or the policy it is decided under leaves it to its person or no longer denies it, before the judge's refusal landed",
			attrs...)
	case errors.Is(err, context.Canceled):
		slog.Info("broker judge: the broker stopped while the judge's refusal was being written; the refusal was not applied, and the request waits for its person",
			attrs...)
	case errors.Is(err, requests.ErrCommitUncertain):
		slog.Warn("broker judge: the judge's refusal's COMMIT failed, and its own row shows it did not apply; the request waits for its person",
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

// refusalOf is the judge's refusal as the request's detail holds it: requests.JudgeRefusalLead, the
// reason cut to requests.JudgeRefusalReasonRunes, and requests.JudgeRefusalEnd, which the grant
// log reads the reason back by. The model's reason was redacted where the model gave it
// (Model.Ask), and a failed check's detail where the check was written (beforeTheModel).
func refusalOf(row verdictRow) string {
	why := row.verdict.Reason
	if failed := decidingFailure(row.checks); failed != nil && failed.Final {
		why = failed.Detail
	}
	return requests.JudgeRefusalLead + record.Sanitize(why, requests.JudgeRefusalReasonRunes) + requests.JudgeRefusalEnd
}

func (r *Runner) logged(p requests.PendingRequest, row verdictRow) {
	attrs := []any{
		"record", p.RecordID, "request", p.RequestID, "session", p.SessionID,
		"approver", p.Approver, "secrets", p.Secrets, "model", r.opts.Model.ID,
		"asked", row.asked, "verdict", row.outcome(), "reason", row.verdict.Reason,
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
		attrs = append(attrs, "model_err", errorText(row.err))
	}
	if row.notPending != "" {
		attrs = append(attrs, "not_pending", row.notPending)
	}
	handedOver := row.written == requests.JudgedHandedOver
	switch {
	case row.refusal != "":
		attrs = append(attrs, "applied", false, "decided", row.decided, "refusal", row.refusal)
	case row.decided != "":
		attrs = append(attrs, "applied", row.decided == "granted", "decided", row.decided)
	case row.appliedUnknown:
		attrs = append(attrs, "applied", requests.AppliedUnknown)
	case row.notApplied != nil && handedOver:
		attrs = append(attrs, "applied", false, "handed_over", true)
	case row.notApplied != nil:
		attrs = append(attrs, "applied", false)
	case handedOver:
		attrs = append(attrs, "handed_over", true)
	}
	slog.Info("broker judge: wrote a verdict", attrs...)
}

func (v verdictRow) outcome() string {
	switch {
	case v.decided == "granted":
		return requests.JudgedGranted
	case v.decided != "":
		return requests.JudgedRefused
	default:
		return v.written
	}
}

func firstFailure(checks []check) *check {
	for i := range checks {
		if !checks[i].Passed {
			return &checks[i]
		}
	}
	return nil
}

func decidingFailure(checks []check) *check {
	for i := range checks {
		if !checks[i].Passed && checks[i].Final {
			return &checks[i]
		}
	}
	return firstFailure(checks)
}
