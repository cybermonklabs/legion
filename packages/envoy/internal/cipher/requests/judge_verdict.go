package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// ErrVerdictInvalid is a verdict CommitVerdict cannot read as one run's verdict: no record id of a
// record's form, no model, an outcome other than decide and hand-over, a hand-over carrying keys,
// a bound the judge process has none of, a key or a check with no name. Its returned error names
// what. It writes nothing.
var ErrVerdictInvalid = errors.New("the verdict is not one cipherd can read")

// ErrVerdictIssueMismatch is a posted grant cipherd did not take: a granted key's reason names
// another Dispatch issue than the request's signed reason, or none. The verdict's transaction
// handed the whole request to its person with one request.judged row naming the check
// wire.CheckIssue (until INFRA-7995 stores each name's decision).
var ErrVerdictIssueMismatch = errors.New("the verdict's reason names another issue than the request's signed reason, or none, so its grant is not taken and the request goes to its person")

// maxJudgedText bounds each text of a posted verdict that its request.judged row records (a
// check's detail, a call's error or raw answer, the run's raw answer and error), as the judge
// clamps its own: the model's words reach the row and the grant log, never past this.
const maxJudgedText = 2000

// maxModelRunes bounds the model id a verdict names, which its rows write as judge:<model>.
const maxModelRunes = 200

// digestForm is the form of a prompt digest: "sha256:" and 64 lowercase hex digits.
var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// CommitVerdict commits one verdict cipher-judge posted (POST /v1/judge/verdicts) and answers the
// verdict its request.judged row records: JudgedGranted, JudgedRefused, JudgedHandedOver, or
// AppliedUnknown where a decision's COMMIT failed and whether it applied could not be read. cipherd
// is the only writer of what it commits, through the transactions the in-process judge writes
// through (applyDecision, logJudged):
//
//   - A grant (every key the request needs a decision for answered grant) commits in the
//     decision's transaction only where the verdict's scope digest and policy revision are the
//     record's current digest and the latest committed revision, and the issue key of each
//     granted key's reason is that of the request's signed reason; else that transaction hands the
//     request to its person with one request.judged row and commits, answering ErrScopeChanged or
//     ErrVerdictIssueMismatch (applyDecisionAttempt, handOverPosted).
//   - A refusal (a key answered deny, or a check failed for good) commits under the same digest
//     and revision, and hands over otherwise, answering ErrScopeChanged. Its transaction makes the
//     judge's checks again under the fenced set (JudgeDenial): a key's deny is held to the checks
//     an approval is held to (DeniedByVerdict), and a check's refusal commits only as that set's
//     own denial of one of the request's names (DeniedByCheck). A refusal those checks decline
//     (ErrJudgeCheckNoLongerDenies, a withheld name its person may approve, record.ErrNotApprover)
//     hands the request over with its row, as every refusal the state machine refuses does.
//   - Every other verdict hands the request to its person with one request.judged row: a
//     hand-over before the model, a key answered person, a word outside the three, a grant that
//     does not name exactly the keys the request needs a decision for, and a grant or a refusal
//     the state machine refused or could not make, whose row says why (not_applied).
//
// A verdict for a record the judge does not hold (decided, cancelled, expired, its hold ended, or
// a verdict sent again after one landed) writes nothing and answers ErrJudgeHoldEnded.
func (m *Machine) CommitVerdict(ctx context.Context, v wire.JudgeVerdict) (string, error) {
	if err := validVerdict(v); err != nil {
		return "", err
	}
	var decided []string
	if err := m.Store.Pool.QueryRow(ctx, `select array(select rs.name from request_secrets rs where rs.request_id = r.id and rs.decision = 'approval' order by rs.name)
		from requests r where r.record_id = $1`, v.RecordID).Scan(&decided); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", notHolding(v.RecordID, err)
		}
		return "", err
	}
	detail := verdictDetail(v)
	act := actOf(v, decided)
	if act.word == wire.VerdictHandOver {
		return m.handOverVerdict(ctx, v, detail)
	}
	who := byJudge(v.Model, detail)
	who.scopeDigest = v.ScopeDigest
	who.posted = &postedVerdict{policyRevision: v.PolicyRevision}
	approve := act.word == wire.VerdictGrant
	if approve {
		who.posted.grantReasons = act.reasons
	} else {
		who.refusal, who.denial = judgeRefusal(act.why), act.denial
	}
	dec, err := m.applyDecision(ctx, v.RecordID, approve, who)
	switch {
	case err == nil && dec.State == "granted":
		return JudgedGranted, nil
	case err == nil:
		if !approve {
			m.logger().Info("broker judge: wrote a verdict", "record", v.RecordID, "request", dec.RequestID,
				"model", v.Model, "verdict", JudgedRefused, "applied", false, "decided", dec.State, "refusal", dec.Detail)
		}
		return JudgedRefused, nil
	case errors.Is(err, ErrScopeChanged), errors.Is(err, ErrVerdictIssueMismatch):
		// The decision's transaction handed the request over and committed.
		return JudgedHandedOver, err
	case errors.Is(err, ErrJudgeHoldEnded), errors.Is(err, ErrTerminal), errors.Is(err, ErrExpired), errors.Is(err, pgx.ErrNoRows):
		return "", notHolding(v.RecordID, err)
	}
	// The decision wrote nothing it is known to have written: its row hands the request to its
	// person and says why. A COMMIT that failed may still have applied, an approval's or a
	// refusal's, which the row's own transaction reads before it writes (logJudged's approvalLanded):
	// a refusal that committed keeps its own row alone, and the answer is what it left the request as.
	row := detail
	row.Applied = audit.AppliedFalse
	if errors.Is(err, ErrCommitUncertain) {
		row.Applied = audit.AppliedUnknown
	}
	row.NotApplied = new(record.Sanitize(err.Error(), maxJudgedText))
	written, writeErr := m.handOverVerdict(ctx, v, row)
	if writeErr != nil {
		return written, writeErr
	}
	// Only the reconciled outcome says whether the decision failed or its answer alone was lost.
	kind := "approval"
	if !approve {
		kind = "refusal"
	}
	level := slog.LevelWarn
	message := "broker judge: the judge's " + kind + " was not applied; the request waits for its person"
	switch {
	case written == JudgedGranted || written == JudgedRefused:
		level = slog.LevelInfo
		message = "broker judge: the judge's " + kind + " committed, and only its answer was lost; its own row records what it did, so no second row was written"
	case written == AppliedUnknown:
		message = "broker judge: whether the judge's " + kind + " applied could not be read; its row says applied unknown"
	case errors.Is(err, context.Canceled), errors.Is(err, record.ErrNotApprover),
		errors.Is(err, ErrJudgeCheckNoLongerDenies), errors.As(err, new(record.JudgeTagRefusal)), errors.Is(err, ErrTargetRefused):
		level = slog.LevelInfo
	case errors.Is(err, ErrCommitUncertain), errors.Is(err, policy.ErrPolicyStale),
		errors.Is(err, ErrProjectAccessUnavailable), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, new(*projectaccess.MemberKindUncheckable)):
		// A failed dependency or an uncertain COMMIT is no refusal of the judge's decision.
	default:
		level = slog.LevelError
		message = "broker judge: the judge's " + kind + " was refused"
	}
	m.logger().Log(ctx, level, message, "record", v.RecordID, "model", v.Model, "err", err)
	return written, nil
}

// handOverVerdict writes a posted verdict's row through logJudged, held: the request is its
// person's from that row on. An approval that, it turns out, committed (JudgedAlreadyApplied) has
// its own row already, and answers what it left the request as.
func (m *Machine) handOverVerdict(ctx context.Context, v wire.JudgeVerdict, row audit.Judged) (string, error) {
	wrote, err := m.logJudged(ctx, v.RecordID, v.Model, row, true)
	switch {
	case errors.Is(err, ErrJudgeHoldEnded), errors.Is(err, pgx.ErrNoRows):
		return "", notHolding(v.RecordID, err)
	case err != nil:
		return "", err
	case wrote.Write == JudgedAlreadyApplied:
		state, err := m.JudgeRequestState(ctx, v.RecordID)
		if err != nil {
			return "", err
		}
		if state == "granted" {
			return JudgedGranted, nil
		}
		return JudgedRefused, nil
	}
	return wrote.Verdict, nil
}

// notHolding is err, a verdict's refusal for a record the judge does not hold, as an
// ErrJudgeHoldEnded naming the record and what the decision met.
func notHolding(recordID string, err error) error {
	if errors.Is(err, ErrJudgeHoldEnded) {
		return err
	}
	return fmt.Errorf("record %s: %w: %v", recordID, ErrJudgeHoldEnded, err)
}

// validVerdict refuses a verdict CommitVerdict cannot read (ErrVerdictInvalid).
func validVerdict(v wire.JudgeVerdict) error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrVerdictInvalid, fmt.Sprintf(format, args...))
	}
	switch {
	case !record.ValidID(v.RecordID):
		return invalid("record_id is no record id: record ids are lowercase-hex sha256 hashes")
	case v.Model == "" || utf8.RuneCountInString(v.Model) > maxModelRunes || strings.ContainsFunc(v.Model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return invalid("model must name the model the judge asked, in 1 to %d characters with no space or control character", maxModelRunes)
	case v.PromptDigest != "" && !digestForm.MatchString(v.PromptDigest):
		return invalid("prompt_digest must be sha256: and 64 lowercase hex digits")
	case v.Outcome != wire.VerdictDecide && v.Outcome != wire.VerdictHandOver:
		return invalid("outcome must be %q or %q", wire.VerdictDecide, wire.VerdictHandOver)
	case v.Outcome == wire.VerdictHandOver && len(v.Keys) > 0:
		return invalid("a hand-over decides no key, so it names none")
	case v.Bound != "" && (v.Outcome != wire.VerdictHandOver || !slices.Contains([]string{wire.BoundKeys, wire.BoundQueue, wire.BoundRequesterQueue, wire.BoundHold}, v.Bound)):
		return invalid("bound must be one of keys, queue, requester-queue and hold, on a hand-over")
	}
	seen := map[string]bool{}
	for _, k := range v.Keys {
		if k.Name == "" || seen[k.Name] {
			return invalid("each key names a key, once")
		}
		seen[k.Name] = true
	}
	for _, c := range v.Checks {
		if c.Check == "" {
			return invalid("each check names its check")
		}
	}
	for _, c := range v.Calls {
		if c.Key == "" {
			return invalid("each call names its key")
		}
	}
	return nil
}

// verdictAct is what a posted verdict decides: grant (with each granted key's reason), refuse
// (with why, which the refused agent reads, and denial, what the refusal rests on) or hand the
// request over (wire.VerdictHandOver).
type verdictAct struct {
	word    string
	why     string
	reasons []string
	denial  JudgeDenial
}

// actOf reads v as today's judge reads a run (judge's write and combine): a hand-over hands over;
// a check failed for good refuses, with its detail (DeniedByCheck); a key's deny refuses, whatever
// the other keys answered, with its reason (DeniedByVerdict); a word outside the three, or person,
// hands over; and a grant of
// exactly the keys the request needs a decision for (decided) grants. A grant of other keys, or of
// none, decides nothing, and hands over.
func actOf(v wire.JudgeVerdict, decided []string) verdictAct {
	if v.Outcome == wire.VerdictHandOver {
		return verdictAct{word: wire.VerdictHandOver}
	}
	for _, c := range v.Checks {
		if !c.Passed && c.Final {
			return verdictAct{word: wire.VerdictDeny, why: c.Detail, denial: DeniedByCheck}
		}
	}
	for _, k := range v.Keys {
		if k.Word == wire.VerdictDeny {
			return verdictAct{word: wire.VerdictDeny, why: keyReason(v.Keys, k), denial: DeniedByVerdict}
		}
	}
	granted := make([]string, 0, len(v.Keys))
	reasons := make([]string, 0, len(v.Keys))
	for _, k := range v.Keys {
		if k.Word != wire.VerdictGrant {
			return verdictAct{word: wire.VerdictHandOver}
		}
		granted, reasons = append(granted, k.Name), append(reasons, k.Reason)
	}
	slices.Sort(granted)
	if len(granted) == 0 || !slices.Equal(granted, decided) {
		return verdictAct{word: wire.VerdictHandOver}
	}
	return verdictAct{word: wire.VerdictGrant, reasons: reasons}
}

// keyReason is k's reason as the run's reason reads it: the model's own words for a verdict of
// one key, and prefixed with its key's name where the verdict decided several.
func keyReason(keys []wire.JudgeVerdictKey, k wire.JudgeVerdictKey) string {
	if len(keys) == 1 {
		return k.Reason
	}
	return k.Name + ": " + k.Reason
}

// runReason is the reason a posted verdict's row records: the denying key's, else the first that
// answered person, else every key's joined, as the judge's own rows read it (judge's combine).
func runReason(keys []wire.JudgeVerdictKey) string {
	for _, word := range []string{wire.VerdictDeny, wire.VerdictPerson} {
		for _, k := range keys {
			if k.Word == word {
				return keyReason(keys, k)
			}
		}
	}
	reasons := make([]string, 0, len(keys))
	for _, k := range keys {
		reasons = append(reasons, keyReason(keys, k))
	}
	return strings.Join(reasons, "; ")
}

// judgeRefusal is the sentence a refused request's agent reads in its decision detail: what the
// judge found, that this request will not be granted, and to tell whoever gave it the work, as
// the judge's own refusal says it.
func judgeRefusal(why string) string {
	const end = ". This request will not be granted. Tell whoever gave you this work."
	return "the model judge refused this request: " + record.Sanitize(why, maxJudgedText-len(end)-40) + end
}

// verdictDetail is a posted verdict's request.judged row as the judge's own rows hold it: its
// checks (or, for a hand-over that met a bound, wire.CheckBound alone, naming it), the model, the
// prompt digest, the scope digest and the policy revision the judge read, whether the model was
// asked, the run's reason, that no call was priced, and, for a run that asked, the token counts
// and each key's call; with the run's raw answer and error where it has them. Every text is
// clamped and filtered as the judge clamps its own (record.Sanitize). The row's verdict and
// applied are its transaction's to write.
func verdictDetail(v wire.JudgeVerdict) audit.Judged {
	checks := make([]audit.JudgedCheck, 0, len(v.Checks))
	for _, c := range v.Checks {
		c.Check, c.Detail = record.Sanitize(c.Check, record.MaxReasonRunes), record.Sanitize(c.Detail, maxJudgedText)
		checks = append(checks, audit.JudgedCheck(c))
	}
	if v.Bound != "" {
		checks = []audit.JudgedCheck{{Check: wire.CheckBound, Detail: v.Bound}}
	}
	asked := len(v.Calls) > 0
	detail := audit.Judged{
		Checks: checks, Model: v.Model, PromptDigest: new(v.PromptDigest),
		ScopeDigest: new(record.Sanitize(v.ScopeDigest, record.MaxReasonRunes)), PolicyRevision: new(strconv.FormatInt(v.PolicyRevision, 10)),
		Asked: asked, Reason: record.Sanitize(runReason(v.Keys), record.MaxReasonRunes),
		// A verdict carries no price, and a zero cost would read as a call that was free.
		Priced: false,
	}
	if asked {
		usage := wire.JudgeUsage{}
		if v.Usage != nil {
			usage = *v.Usage
		}
		detail.Tokens = &audit.JudgedTokens{
			CacheRead: int(usage.CacheRead), CacheWrite: int(usage.CacheWrite), Input: int(usage.Input),
			Metered: usage.Metered, Output: int(usage.Output), Reasoning: int(usage.Reasoning),
		}
		detail.Calls = make([]audit.JudgedCall, 0, len(v.Calls))
		for _, c := range v.Calls {
			call := audit.JudgedCall{
				Key: record.Sanitize(c.Key, record.MaxReasonRunes), Verdict: audit.CallVerdict(record.Sanitize(c.Verdict, record.MaxReasonRunes)),
				Reason: record.Sanitize(c.Reason, record.MaxReasonRunes), RawAnswer: record.Sanitize(c.RawAnswer, maxJudgedText),
			}
			if failed := record.Sanitize(c.Error, maxJudgedText); failed != "" {
				call.Error = &failed
			}
			detail.Calls = append(detail.Calls, call)
		}
	}
	if v.RawAnswer != "" {
		detail.RawAnswer = record.Sanitize(v.RawAnswer, maxJudgedText)
	}
	if v.Error != "" {
		detail.Error = new(record.Sanitize(v.Error, maxJudgedText))
	}
	return detail
}

// issueOfEachGrant reads the committed verdict reasons' issue key (record.IssueKeyInReason).
// Each granted key must name the issue of the request's signed reason; otherwise it answers the
// failed wire.CheckIssue and no key. A signed reason that names no issue gets no judged grant.
func issueOfEachGrant(signed string, reasons []string) (string, *wire.JudgeCheck) {
	want := record.IssueKeyInReason(signed)
	var key string
	for _, reason := range reasons {
		got := record.IssueKeyInReason(record.Sanitize(reason, record.MaxReasonRunes))
		if want != "" && got == want {
			key = got
			continue
		}
		detail := fmt.Sprintf("the verdict's reason names the issue %s, not %s, the issue of the request's signed reason", got, want)
		switch {
		case want == "":
			detail = "the request's signed reason names no issue, so no grant of the judge's is taken"
		case got == "":
			detail = fmt.Sprintf("the verdict's reason names no issue, not %s, the issue of the request's signed reason", want)
		}
		return "", &wire.JudgeCheck{Check: wire.CheckIssue, Detail: detail}
	}
	return key, nil
}

// handOverPosted ends, in the decision's own transaction tx, a posted grant or refusal it does not
// take, cause being why (ErrScopeChanged or ErrVerdictIssueMismatch): the verdict's request.judged
// row, with failed added to its checks where it names one, applied false and why not, and the end
// of the judge's hold, so the request is on its person's list the moment the row is; then commits
// them and answers cause. It writes no decision, no grant and no grant audit row.
func (m *Machine) handOverPosted(ctx context.Context, tx pgx.Tx, enr enrollmentRow, requestID string, who decider, cause error, failed *wire.JudgeCheck) (Decision, bool, error) {
	row := who.judged
	if failed != nil {
		row.Checks = append(slices.Clone(row.Checks), audit.JudgedCheck(*failed))
	}
	row.Applied, row.NotApplied, row.Verdict = audit.AppliedFalse, new(cause.Error()), JudgedHandedOver
	actor := who.actor()
	if err := store.AppendAudit(ctx, tx, audit.RequestJudged{EnrollmentID: enr.ID, RequestID: requestID, Actor: actor, Judged: row}); err != nil {
		return Decision{}, false, err
	}
	if _, err := tx.Exec(ctx, `update requests set judge_until = null where id=$1`, requestID); err != nil {
		return Decision{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Decision{}, false, err
	}
	m.logGrantRow(judgedKind, actor, enr, requestID, "", rawJSON(row))
	return Decision{RequestID: requestID, State: "pending"}, false, cause
}
