//go:build leanclassify

package classify

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The head-and-settlement fold's exported functions, served by the Lean implementation in
// leancore/ (Classify/Wire.lean's `lc_step`). Each call writes its arguments as one JSON request
// and reads the answer back. Every slice crosses as `null` when nil and as an array when not, so
// the Lean code sees and makes nil and empty slices as the Go code does. Every time crosses as
// [seconds, nanoseconds] since the Unix epoch; the Lean code only moves times, so each time of an
// answer is one of the request's, and is given back as the request's own time.Time value.

type wireTime [2]int64

// wireCodec is one call's times: the request's time.Time values by instant.
type wireCodec struct{ times map[wireTime]time.Time }

func newCodec() *wireCodec { return &wireCodec{times: map[wireTime]time.Time{}} }

func (c *wireCodec) put(t time.Time) wireTime {
	k := wireTime{t.Unix(), int64(t.Nanosecond())}
	if _, seen := c.times[k]; !seen {
		c.times[k] = t
	}
	return k
}

func (c *wireCodec) get(k wireTime) time.Time {
	if t, ok := c.times[k]; ok {
		return t
	}
	return time.Unix(k[0], k[1]).UTC()
}

// mapSlice is f over s, nil when s is.
func mapSlice[T, U any](s []T, f func(T) U) []U {
	if s == nil {
		return nil
	}
	out := make([]U, len(s))
	for i, v := range s {
		out[i] = f(v)
	}
	return out
}

type wireStatus struct {
	Context   string                   `json:"context"`
	State     record.CommitStatusState `json:"state"`
	CreatedAt wireTime                 `json:"createdAt"`
	Head      string                   `json:"head"`
}

type wireNamed struct {
	Before string   `json:"before"`
	SHA    string   `json:"sha"`
	Sender string   `json:"sender"`
	At     wireTime `json:"at"`
}

type wireMove struct {
	Before  string                  `json:"before"`
	SHA     string                  `json:"sha"`
	Pushed  bool                    `json:"pushed"`
	Repeats []record.ClassifiedPush `json:"repeats"`
}

type wireSettlement struct {
	Head       string              `json:"head"`
	CheckRuns  []record.AttemptRun `json:"checkRuns"`
	Generation int64               `json:"generation"`
	Snapshot   string              `json:"snapshot"`
	Failing    []string            `json:"failing"`
	Cancelled  []string            `json:"cancelled"`
	Statuses   []wireStatus        `json:"statuses"`
}

type wireVerdict struct {
	Mergeability       record.Mergeability `json:"mergeability"`
	MergeState         record.MergeState   `json:"mergeState"`
	ReviewsRequested   *int                `json:"reviewsRequested"`
	HeadChecks         record.HeadChecks   `json:"headChecks"`
	NullMergeableReads int                 `json:"nullMergeableReads"`
	NullMergeableSince wireTime            `json:"nullMergeableSince"`
	EvidenceReadAt     wireTime            `json:"evidenceReadAt"`
	StateReadAt        wireTime            `json:"stateReadAt"`
}

type wireJudgement struct {
	HeadSHA     string              `json:"headSha"`
	CheckedHead string              `json:"checkedHead"`
	Failing     []string            `json:"failing"`
	Cancelled   []string            `json:"cancelled"`
	CheckRuns   []record.AttemptRun `json:"checkRuns"`
	Generation  int64               `json:"generation"`
	Snapshot    string              `json:"snapshot"`
	Statuses    []wireStatus        `json:"statuses"`
	Moves       []wireMove          `json:"moves"`
	wireVerdict
}

type wireStep struct {
	Head       string          `json:"head"`
	Before     string          `json:"before"`
	Sender     string          `json:"sender"`
	SyncedAt   wireTime        `json:"syncedAt"`
	Settlement *wireSettlement `json:"settlement"`
	Reopened   bool            `json:"reopened"`
}

type wireRun struct {
	Anchor  wireJudgement           `json:"anchor"`
	Pushes  []record.ClassifiedPush `json:"pushes"`
	Names   []wireNamed             `json:"names"`
	Since   wireTime                `json:"since"`
	Settled []wireSettlement        `json:"settled"`
	Steps   []wireStep              `json:"steps"`
}

type wirePR struct {
	HeadSHA       string                  `json:"headSha"`
	HeadUpdatedAt wireTime                `json:"headUpdatedAt"`
	CheckedHead   string                  `json:"checkedHead"`
	Failing       []string                `json:"failing"`
	Cancelled     []string                `json:"cancelled"`
	CheckRuns     []record.AttemptRun     `json:"checkRuns"`
	Generation    int64                   `json:"generation"`
	Snapshot      string                  `json:"snapshot"`
	Statuses      []wireStatus            `json:"statuses"`
	SettledHeads  []wireSettlement        `json:"settledHeads"`
	Pushes        []record.ClassifiedPush `json:"pushes"`
	Moves         []wireMove              `json:"moves"`
	Run           *wireRun                `json:"run"`
	wireVerdict
}

type wireCandidate struct {
	Head       string              `json:"head"`
	CheckRuns  []record.AttemptRun `json:"checkRuns"`
	Generation int64               `json:"generation"`
	Snapshot   string              `json:"snapshot"`
	Failing    []string            `json:"failing"`
	Cancelled  []string            `json:"cancelled"`
	Statuses   []wireStatus        `json:"statuses"`
}

type wireArrival struct {
	Before string   `json:"before"`
	Sender string   `json:"sender"`
	At     wireTime `json:"at"`
	Since  wireTime `json:"since"`
}

type wireRequest struct {
	Op        string                 `json:"op"`
	PR        *wirePR                `json:"pr,omitempty"`
	After     *wirePR                `json:"after,omitempty"`
	Arrival   *wireArrival           `json:"arrival,omitempty"`
	Head      string                 `json:"head,omitempty"`
	Named     *wireNamed             `json:"named,omitempty"`
	Push      *record.ClassifiedPush `json:"push,omitempty"`
	Candidate *wireCandidate         `json:"candidate,omitempty"`
	Stored    []record.AttemptRun    `json:"stored"`
	Incoming  []record.AttemptRun    `json:"incoming"`
	Observed  *wireTime              `json:"observed,omitempty"`
	Applied   *wireTime              `json:"applied,omitempty"`
}

type wireDropped struct {
	Waiting []record.ClassifiedPush `json:"waiting"`
	Repeat  *record.ClassifiedPush  `json:"repeat"`
	Copy    *record.ClassifiedPush  `json:"copy"`
}

type wireAnswer struct {
	PR      *wirePR             `json:"pr"`
	OK      bool                `json:"ok"`
	Dropped *wireDropped        `json:"dropped"`
	Class   string              `json:"class"`
	Order   string              `json:"order"`
	Outcome *CiOutcome          `json:"outcome"`
	Runs    []record.AttemptRun `json:"runs"`
	Time    *wireTime           `json:"time"`
	Error   string              `json:"error"`
	// Same is the Go function's return of its record as it was (NameMove's early returns, a
	// redelivered settlement in ApplyCheckSettlement): the caller gets back the very value it
	// passed, its head run the same pointer, which the workflow compares (pullRequestSynchronized).
	Same bool `json:"same"`
}

func (c *wireCodec) status(s record.CommitStatus) wireStatus {
	return wireStatus{Context: s.Context, State: s.State, CreatedAt: c.put(s.CreatedAt), Head: s.Head}
}

func (c *wireCodec) statusBack(s wireStatus) record.CommitStatus {
	return record.CommitStatus{Context: s.Context, State: s.State, CreatedAt: c.get(s.CreatedAt), Head: s.Head}
}

func (c *wireCodec) named(n record.Named) wireNamed {
	return wireNamed{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: c.put(n.At)}
}

func (c *wireCodec) namedBack(n wireNamed) record.Named {
	return record.Named{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: c.get(n.At)}
}

func moveWire(m record.Move) wireMove {
	return wireMove{Before: m.Before, SHA: m.SHA, Pushed: m.Pushed, Repeats: m.Repeats}
}

func moveBack(m wireMove) record.Move {
	return record.Move{Before: m.Before, SHA: m.SHA, Pushed: m.Pushed, Repeats: m.Repeats}
}

func (c *wireCodec) settlement(s record.Settlement) wireSettlement {
	return wireSettlement{Head: s.Head, CheckRuns: s.CheckRuns, Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: s.Failing, Cancelled: s.Cancelled, Statuses: mapSlice(s.Statuses, c.status)}
}

func (c *wireCodec) settlementBack(s wireSettlement) record.Settlement {
	return record.Settlement{Head: s.Head, CheckRuns: s.CheckRuns, Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: s.Failing, Cancelled: s.Cancelled, Statuses: mapSlice(s.Statuses, c.statusBack)}
}

func (c *wireCodec) candidate(s SettlementCandidate) *wireCandidate {
	return &wireCandidate{Head: s.Head, CheckRuns: s.CheckRuns, Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: s.Failing, Cancelled: s.Cancelled, Statuses: mapSlice(s.Statuses, c.status)}
}

func (c *wireCodec) verdict(mergeability record.Mergeability, state record.MergeState, requested *int, checks record.HeadChecks,
	nulls int, nullSince, evidence, read time.Time) wireVerdict {
	return wireVerdict{Mergeability: mergeability, MergeState: state, ReviewsRequested: requested, HeadChecks: checks,
		NullMergeableReads: nulls, NullMergeableSince: c.put(nullSince), EvidenceReadAt: c.put(evidence), StateReadAt: c.put(read)}
}

func (c *wireCodec) judgement(j record.Judgement) wireJudgement {
	return wireJudgement{HeadSHA: j.HeadSHA, CheckedHead: j.CheckedHead, Failing: j.Failing, Cancelled: j.Cancelled,
		CheckRuns: j.CheckRuns, Generation: j.Generation, Snapshot: j.Snapshot, Statuses: mapSlice(j.Statuses, c.status),
		Moves: mapSlice(j.Moves, moveWire),
		wireVerdict: c.verdict(j.Mergeability, j.MergeState, j.ReviewsRequested, j.HeadChecks, j.NullMergeableReads,
			j.NullMergeableSince, j.EvidenceReadAt, j.StateReadAt)}
}

func (c *wireCodec) judgementBack(w wireJudgement) record.Judgement {
	return record.Judgement{HeadSHA: w.HeadSHA, CheckedHead: w.CheckedHead, Failing: w.Failing, Cancelled: w.Cancelled,
		CheckRuns: w.CheckRuns, Generation: w.Generation, Snapshot: w.Snapshot, Statuses: mapSlice(w.Statuses, c.statusBack),
		Moves: mapSlice(w.Moves, moveBack), Mergeability: w.Mergeability, MergeState: w.MergeState,
		ReviewsRequested: w.ReviewsRequested, HeadChecks: w.HeadChecks, NullMergeableReads: w.NullMergeableReads,
		NullMergeableSince: c.get(w.NullMergeableSince), EvidenceReadAt: c.get(w.EvidenceReadAt), StateReadAt: c.get(w.StateReadAt)}
}

func (c *wireCodec) step(s record.RunStep) wireStep {
	w := wireStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: c.put(s.SyncedAt), Reopened: s.Reopened}
	if s.Settlement != nil {
		settlement := c.settlement(*s.Settlement)
		w.Settlement = &settlement
	}
	return w
}

func (c *wireCodec) stepBack(w wireStep) record.RunStep {
	s := record.RunStep{Head: w.Head, Before: w.Before, Sender: w.Sender, SyncedAt: c.get(w.SyncedAt), Reopened: w.Reopened}
	if w.Settlement != nil {
		settlement := c.settlementBack(*w.Settlement)
		s.Settlement = &settlement
	}
	return s
}

func (c *wireCodec) pr(pr record.PullRequest) *wirePR {
	w := &wirePR{HeadSHA: pr.HeadSHA, HeadUpdatedAt: c.put(pr.HeadUpdatedAt), CheckedHead: pr.CheckedHead,
		Failing: pr.Failing, Cancelled: pr.Cancelled, CheckRuns: pr.CheckRuns, Generation: pr.Generation, Snapshot: pr.Snapshot,
		Statuses: mapSlice(pr.Statuses, c.status), SettledHeads: mapSlice(pr.SettledHeads, c.settlement), Pushes: pr.Pushes,
		Moves: mapSlice(pr.Moves, moveWire),
		wireVerdict: c.verdict(pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads,
			pr.NullMergeableSince, pr.EvidenceReadAt, pr.StateReadAt)}
	if pr.Run != nil {
		w.Run = &wireRun{Anchor: c.judgement(pr.Run.Anchor), Pushes: pr.Run.Pushes, Names: mapSlice(pr.Run.Names, c.named),
			Since: c.put(pr.Run.Since), Settled: mapSlice(pr.Run.Settled, c.settlement), Steps: mapSlice(pr.Run.Steps, c.step)}
	}
	return w
}

// prBack is pr with every field the fold writes taken from w; the fields outside the fold stay.
func (c *wireCodec) prBack(pr record.PullRequest, w *wirePR) record.PullRequest {
	pr.HeadSHA, pr.CheckedHead = w.HeadSHA, w.CheckedHead
	pr.Failing, pr.Cancelled, pr.CheckRuns = w.Failing, w.Cancelled, w.CheckRuns
	pr.Generation, pr.Snapshot = w.Generation, w.Snapshot
	pr.Statuses = mapSlice(w.Statuses, c.statusBack)
	pr.SettledHeads = mapSlice(w.SettledHeads, c.settlementBack)
	pr.Pushes = w.Pushes
	pr.Moves = mapSlice(w.Moves, moveBack)
	pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks = w.Mergeability, w.MergeState, w.ReviewsRequested, w.HeadChecks
	pr.NullMergeableReads, pr.NullMergeableSince = w.NullMergeableReads, c.get(w.NullMergeableSince)
	pr.EvidenceReadAt, pr.StateReadAt = c.get(w.EvidenceReadAt), c.get(w.StateReadAt)
	pr.Run = nil
	if w.Run != nil {
		pr.Run = &record.HeadRun{Anchor: c.judgementBack(w.Run.Anchor), Pushes: w.Run.Pushes, Names: mapSlice(w.Run.Names, c.namedBack),
			Since: c.get(w.Run.Since), Settled: mapSlice(w.Run.Settled, c.settlementBack), Steps: mapSlice(w.Run.Steps, c.stepBack)}
	}
	return pr
}

// leanStep sends req to the Lean implementation and returns its answer. The Go functions it
// serves return no error, so an answer the Lean side could not give is a fault of this boundary,
// and it panics.
func leanStep(req wireRequest) wireAnswer {
	encoded, err := json.Marshal(req)
	if err != nil {
		panic(fmt.Sprintf("classify: encoding a Lean request: %v", err))
	}
	var answer wireAnswer
	if err := json.Unmarshal(leanCall(encoded), &answer); err != nil {
		panic(fmt.Sprintf("classify: decoding the Lean answer to %s: %v", req.Op, err))
	}
	if answer.Error != "" {
		panic(fmt.Sprintf("classify: the Lean implementation refused %s: %s", req.Op, answer.Error))
	}
	return answer
}

// prStep runs op on pr and returns the pull request it answers with, and the answer.
func prStep(op string, pr record.PullRequest, fill func(*wireCodec, *wireRequest)) (record.PullRequest, wireAnswer) {
	c := newCodec()
	req := wireRequest{Op: op, PR: c.pr(pr)}
	if fill != nil {
		fill(c, &req)
	}
	answer := leanStep(req)
	if answer.PR != nil && !answer.Same {
		pr = c.prBack(pr, answer.PR)
	}
	return pr, answer
}

func AdvancePullRequestHead(pr record.PullRequest, arrival Arrival, headSHA string) record.PullRequest {
	got, _ := prStep("advance", pr, func(c *wireCodec, r *wireRequest) {
		r.Arrival = &wireArrival{Before: arrival.Before, Sender: arrival.Sender, At: c.put(arrival.At), Since: c.put(arrival.Since)}
		r.Head = headSHA
	})
	return got
}

func NameMove(pr record.PullRequest, named record.Named) record.PullRequest {
	got, _ := prStep("nameMove", pr, func(c *wireCodec, r *wireRequest) {
		n := c.named(named)
		r.Named = &n
	})
	return got
}

func ApplyPushDropping(pr record.PullRequest, push record.ClassifiedPush) (record.PullRequest, Dropped) {
	got, answer := prStep("push", pr, func(_ *wireCodec, r *wireRequest) { r.Push = &push })
	var dropped Dropped
	if answer.Dropped != nil {
		dropped = Dropped{Waiting: answer.Dropped.Waiting, Repeat: answer.Dropped.Repeat, Copy: answer.Dropped.Copy}
	}
	return got, dropped
}

func ApplyPush(pr record.PullRequest, push record.ClassifiedPush) record.PullRequest {
	got, _ := ApplyPushDropping(pr, push)
	return got
}

func ApplyCheckSettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	got, answer := prStep("checkSettlement", pr, func(c *wireCodec, r *wireRequest) { r.Candidate = c.candidate(candidate) })
	return got, answer.OK
}

func Reopen(pr record.PullRequest, head string) record.PullRequest {
	got, _ := prStep("reopen", pr, func(_ *wireCodec, r *wireRequest) { r.Head = head })
	return got
}

// ApplySettlement and SettlementFor never write the head run (neither does their Lean
// implementation), so the record keeps its own head run pointer, as the Go functions return it.
func ApplySettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	got, answer := prStep("applySettlement", pr, func(c *wireCodec, r *wireRequest) { r.Candidate = c.candidate(candidate) })
	got.Run = pr.Run
	return got, answer.OK
}

func SettlementFor(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	got, answer := prStep("settlementFor", pr, func(c *wireCodec, r *wireRequest) { r.Candidate = c.candidate(candidate) })
	got.Run = pr.Run
	return got, answer.OK
}

func ClassifySettlement(pr record.PullRequest, in SettlementCandidate) SettlementClassification {
	_, answer := prStep("classifySettlement", pr, func(c *wireCodec, r *wireRequest) { r.Candidate = c.candidate(in) })
	return SettlementClassification(answer.Class)
}

func EffectiveOutcome(pr record.PullRequest, in SettlementCandidate) CiOutcome {
	_, answer := prStep("effectiveOutcome", pr, func(c *wireCodec, r *wireRequest) { r.Candidate = c.candidate(in) })
	return *answer.Outcome
}

func CompareAttemptSets(stored, incoming []record.AttemptRun) AttemptSetOrder {
	answer := leanStep(wireRequest{Op: "compareAttemptSets", Stored: stored, Incoming: incoming})
	return AttemptSetOrder(answer.Order)
}

func JudgementChanged(before, after record.PullRequest) bool {
	_, answer := prStep("judgementChanged", before, func(c *wireCodec, r *wireRequest) { r.After = c.pr(after) })
	return answer.OK
}

func Settled(pr record.PullRequest) bool {
	_, answer := prStep("settled", pr, nil)
	return answer.OK
}

func HeadRuns(pr record.PullRequest) []record.AttemptRun {
	_, answer := prStep("headRuns", pr, nil)
	return answer.Runs
}

func ChecksConcludedOnHead(pr record.PullRequest) bool {
	_, answer := prStep("checksConcludedOnHead", pr, nil)
	return answer.OK
}

func CodeOnItsWay(pr record.PullRequest) bool {
	_, answer := prStep("codeOnItsWay", pr, nil)
	return answer.OK
}

func ApprovalStands(pr record.PullRequest, reviewed string) bool {
	_, answer := prStep("approvalStands", pr, func(_ *wireCodec, r *wireRequest) { r.Head = reviewed })
	return answer.OK
}

func MovesBy(pr record.PullRequest, head string) bool {
	_, answer := prStep("movesBy", pr, func(_ *wireCodec, r *wireRequest) { r.Head = head })
	return answer.OK
}

func LateLifecycle(observed, applied time.Time) bool {
	c := newCodec()
	o, a := c.put(observed), c.put(applied)
	return leanStep(wireRequest{Op: "lateLifecycle", Observed: &o, Applied: &a}).OK
}

func LatestClock(applied, observed time.Time) time.Time {
	c := newCodec()
	a, o := c.put(applied), c.put(observed)
	return c.get(*leanStep(wireRequest{Op: "latestClock", Applied: &a, Observed: &o}).Time)
}
