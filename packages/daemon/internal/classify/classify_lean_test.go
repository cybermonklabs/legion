package classify

// The comparison of the fold of pushes and CI results with its exact Lean copy
// (lean/Classify/Model.lean, with the workflow's use of it in lean/Classify/Glue.lean). Each fact
// of a history - a push, a synchronize, a close, a CI settlement, a reopen, a read of GitHub's
// merge verdict, or the store's round trip - is applied to the Go as the workflow applies it
// (goFact), and the copy applies the same fact to the same record (Classify.Link.fact). After each
// fact the two must agree on the whole record, by reflect's equality, which tells a nil slice
// from an empty one and a time to the nanosecond; on every answer of the fold's functions the
// fact's handler calls and the fold's other readers make of it (goCalls); and on every predicate
// of the record after it (goPredicates). A history is one line of the call protocol, one call per
// fact, so the copy answers a history in one round trip.
//
// The copy answers through one function of it (Classify.Link.serveLine) and one line protocol
// (envoy's leanwire), in one of two ways: linked into this test binary by cgo in the leanlink
// build (classify_lean_link_test.go), and otherwise as the classify-model program CLASSIFY_MODEL
// names, over a pipe. With neither, each comparison skips.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/leanwire"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// classifyModelBuildPath is where lake build writes the model program, relative to this package's
// directory, the working directory of its tests.
const classifyModelBuildPath = "lean/.lake/build/bin/classify-model"

// skipNoClassifyModel is why a comparison skips: a default build that names no model program.
const skipNoClassifyModel = "CLASSIFY_MODEL names no built classify-model, and this build links no copy (build tag leanlink); lake build in lean/ writes the program to " + classifyModelBuildPath

// classifyCopy is the Lean copy every comparison of this file talks to: the program
// CLASSIFY_MODEL names, or, in the leanlink build, the copy classify_lean_link_test.go links.
var classifyCopy = leanwire.NewCopy("CLASSIFY_MODEL")

// leanlinkWithoutCgo is set in a leanlink build with cgo off (classify_lean_nocgo_test.go), which
// links no copy: the build asked for the linked comparison and cannot run it.
var leanlinkWithoutCgo bool

// requireClassifyCopy skips a comparison only where none was asked for: a default build with
// CLASSIFY_MODEL unset. A leanlink build with cgo off, or a CLASSIFY_MODEL that names no file,
// asked for a comparison it cannot run, and fails rather than passing by skipping.
func requireClassifyCopy(t testing.TB) {
	t.Helper()
	switch {
	case classifyCopy.Linked():
	case leanlinkWithoutCgo:
		t.Fatal("the leanlink build links the Lean copy only with cgo on, and this build has cgo off")
	case os.Getenv("CLASSIFY_MODEL") != "" && !classifyCopy.Available():
		t.Fatalf("CLASSIFY_MODEL=%s names no built classify-model; lake build in lean/ writes it to %s", os.Getenv("CLASSIFY_MODEL"), classifyModelBuildPath)
	case !classifyCopy.Available():
		t.Skip(skipNoClassifyModel)
	}
}

// ---- The wire: record.PullRequest's fields by their Go names -----------------------------------
//
// A slice is null when nil and an array otherwise, a time is [seconds, nanoseconds, location]
// from the Unix epoch, which holds every Go time exactly, and *int is null or a number. No field
// is omitempty: the copy's reader (Classify.Link) refuses an object that lacks a key.

// wTime is a time on the wire: [seconds, nanoseconds, location] from the Unix epoch, the location
// "" for UTC and "Local" for time.Local. A time the fold is given is in one of the two: UTC from
// JSON, as a listener's facts and the store's JSON columns give it, and time.Local from a
// timestamptz column, as pgx reads it (record.StoredPullRequest).
type wTime struct {
	sec, nsec int64
	loc       string
}

func (w wTime) MarshalJSON() ([]byte, error) { return json.Marshal([]any{w.sec, w.nsec, w.loc}) }

func (w *wTime) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil || len(parts) != 3 {
		return fmt.Errorf("a time as [seconds, nanoseconds, location], not %s", b)
	}
	if err := json.Unmarshal(parts[0], &w.sec); err != nil {
		return err
	}
	if err := json.Unmarshal(parts[1], &w.nsec); err != nil {
		return err
	}
	return json.Unmarshal(parts[2], &w.loc)
}

func toWTime(t time.Time) wTime {
	w := wTime{sec: t.Unix(), nsec: int64(t.Nanosecond())}
	switch t.Location() {
	case time.UTC:
	case time.Local:
		w.loc = "Local"
	default:
		panic(fmt.Sprintf("the time %s is in %s, a location the comparison does not carry", t, t.Location()))
	}
	return w
}

func fromWTime(w wTime) time.Time {
	t := time.Unix(w.sec, w.nsec)
	switch w.loc {
	case "":
		return t.UTC()
	case "Local":
		return t
	}
	panic(fmt.Sprintf("the copy answered a time in %q, a location the comparison does not carry", w.loc))
}

type wPush struct {
	SHA         string `json:"sha"`
	Before      string `json:"before"`
	ByReviewApp bool   `json:"byReviewApp"`
	Sender      string `json:"sender"`
}

type wMove struct {
	Before  string  `json:"before"`
	SHA     string  `json:"sha"`
	Pushed  bool    `json:"pushed"`
	Repeats []wPush `json:"repeats"`
}

type wNamed struct {
	Before string `json:"before"`
	SHA    string `json:"sha"`
	Sender string `json:"sender"`
	At     wTime  `json:"at"`
}

type wRun struct {
	Name             string `json:"name"`
	ID               int64  `json:"id"`
	Head             string `json:"head"`
	Conclusion       string `json:"conclusion"`
	GitHubConclusion string `json:"githubConclusion"`
}

type wStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt wTime  `json:"createdAt"`
	Head      string `json:"head"`
}

type wSettlement struct {
	Head       string    `json:"head"`
	CheckRuns  []wRun    `json:"checkRuns"`
	Generation int64     `json:"generation"`
	Snapshot   string    `json:"snapshot"`
	Failing    []string  `json:"failing"`
	Cancelled  []string  `json:"cancelled"`
	Statuses   []wStatus `json:"statuses"`
}

type wFence struct {
	CheckedHead string    `json:"checkedHead"`
	Failing     []string  `json:"failing"`
	Cancelled   []string  `json:"cancelled"`
	CheckRuns   []wRun    `json:"checkRuns"`
	Generation  int64     `json:"generation"`
	Snapshot    string    `json:"snapshot"`
	Statuses    []wStatus `json:"statuses"`
}

type wVerdict struct {
	Mergeability       string `json:"mergeability"`
	MergeState         string `json:"mergeState"`
	StateReadAt        wTime  `json:"stateReadAt"`
	ReviewsRequested   *int64 `json:"reviewsRequested"`
	HeadChecks         string `json:"headChecks"`
	NullMergeableReads int64  `json:"nullMergeableReads"`
	NullMergeableSince wTime  `json:"nullMergeableSince"`
	EvidenceReadAt     wTime  `json:"evidenceReadAt"`
}

type wJudgement struct {
	HeadSHA string `json:"headSHA"`
	wFence
	Moves []wMove `json:"moves"`
	wVerdict
}

type wStep struct {
	Head       string       `json:"head"`
	Before     string       `json:"before"`
	Sender     string       `json:"sender"`
	SyncedAt   wTime        `json:"syncedAt"`
	Settlement *wSettlement `json:"settlement"`
	Reopened   bool         `json:"reopened"`
}

type wHeadRun struct {
	Anchor  wJudgement    `json:"anchor"`
	Pushes  []wPush       `json:"pushes"`
	Names   []wNamed      `json:"names"`
	Since   wTime         `json:"since"`
	Settled []wSettlement `json:"settled"`
	Steps   []wStep       `json:"steps"`
}

type wCI struct {
	HeadSHA string `json:"headSHA"`
	wFence
	SettledHeads []wSettlement `json:"settledHeads"`
}

type wPR struct {
	HeadSHA       string `json:"headSHA"`
	HeadUpdatedAt wTime  `json:"headUpdatedAt"`
	wFence
	SettledHeads []wSettlement `json:"settledHeads"`
	Pushes       []wPush       `json:"pushes"`
	Moves        []wMove       `json:"moves"`
	Run          *wHeadRun     `json:"run"`
	wVerdict
	State string `json:"state"`
}

type wDropped struct {
	Waiting []wPush `json:"waiting"`
	Repeat  *wPush  `json:"repeat"`
	Copy    *wPush  `json:"copy"`
}

type wOutcome struct {
	Failing   []string `json:"failing"`
	Cancelled []string `json:"cancelled"`
}

// slice maps s by f, nil when s is nil, so the wire keeps a nil slice apart from an empty one.
func slice[T, U any](s []T, f func(T) U) []U {
	if s == nil {
		return nil
	}
	out := make([]U, len(s))
	for i, x := range s {
		out[i] = f(x)
	}
	return out
}

func ptr[T, U any](p *T, f func(T) U) *U {
	if p == nil {
		return nil
	}
	v := f(*p)
	return &v
}

func toWPush(p record.ClassifiedPush) wPush {
	return wPush{SHA: p.SHA, Before: p.Before, ByReviewApp: p.ByReviewApp, Sender: p.Sender}
}

func fromWPush(p wPush) record.ClassifiedPush {
	return record.ClassifiedPush{SHA: p.SHA, Before: p.Before, ByReviewApp: p.ByReviewApp, Sender: p.Sender}
}

func toWMove(m record.Move) wMove {
	return wMove{Before: m.Before, SHA: m.SHA, Pushed: m.Pushed, Repeats: slice(m.Repeats, toWPush)}
}

func fromWMove(m wMove) record.Move {
	return record.Move{Before: m.Before, SHA: m.SHA, Pushed: m.Pushed, Repeats: slice(m.Repeats, fromWPush)}
}

func toWNamed(n record.Named) wNamed {
	return wNamed{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: toWTime(n.At)}
}

func fromWNamed(n wNamed) record.Named {
	return record.Named{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: fromWTime(n.At)}
}

func toWRun(r record.AttemptRun) wRun {
	return wRun{Name: r.Name, ID: r.ID, Head: r.Head, Conclusion: string(r.Conclusion), GitHubConclusion: r.GitHubConclusion}
}

func fromWRun(r wRun) record.AttemptRun {
	return record.AttemptRun{Name: r.Name, ID: r.ID, Head: r.Head, Conclusion: record.RunConclusion(r.Conclusion), GitHubConclusion: r.GitHubConclusion}
}

func toWStatus(s record.CommitStatus) wStatus {
	return wStatus{Context: s.Context, State: string(s.State), CreatedAt: toWTime(s.CreatedAt), Head: s.Head}
}

func fromWStatus(s wStatus) record.CommitStatus {
	return record.CommitStatus{Context: s.Context, State: record.CommitStatusState(s.State), CreatedAt: fromWTime(s.CreatedAt), Head: s.Head}
}

func toWSettlement(s record.Settlement) wSettlement {
	return wSettlement{Head: s.Head, CheckRuns: slice(s.CheckRuns, toWRun), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: clone(s.Failing), Cancelled: clone(s.Cancelled), Statuses: slice(s.Statuses, toWStatus)}
}

func fromWSettlement(s wSettlement) record.Settlement {
	return record.Settlement{Head: s.Head, CheckRuns: slice(s.CheckRuns, fromWRun), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: clone(s.Failing), Cancelled: clone(s.Cancelled), Statuses: slice(s.Statuses, fromWStatus)}
}

func toWVerdictOf(mergeability record.Mergeability, state record.MergeState, readAt time.Time, reviews *int, checks record.HeadChecks,
	nulls int, nullSince, evidence time.Time) wVerdict {
	return wVerdict{Mergeability: string(mergeability), MergeState: string(state), StateReadAt: toWTime(readAt),
		ReviewsRequested: ptr(reviews, func(n int) int64 { return int64(n) }), HeadChecks: string(checks),
		NullMergeableReads: int64(nulls), NullMergeableSince: toWTime(nullSince), EvidenceReadAt: toWTime(evidence)}
}

func fromWReviews(n *int64) *int { return ptr(n, func(v int64) int { return int(v) }) }

func toWJudgement(j record.Judgement) wJudgement {
	return wJudgement{HeadSHA: j.HeadSHA,
		wFence: wFence{CheckedHead: j.CheckedHead, Failing: clone(j.Failing), Cancelled: clone(j.Cancelled),
			CheckRuns: slice(j.CheckRuns, toWRun), Generation: j.Generation, Snapshot: j.Snapshot, Statuses: slice(j.Statuses, toWStatus)},
		Moves: slice(j.Moves, toWMove),
		wVerdict: toWVerdictOf(j.Mergeability, j.MergeState, j.StateReadAt, j.ReviewsRequested, j.HeadChecks, j.NullMergeableReads,
			j.NullMergeableSince, j.EvidenceReadAt)}
}

func fromWJudgement(w wJudgement) record.Judgement {
	return record.Judgement{HeadSHA: w.HeadSHA, CheckedHead: w.CheckedHead, Failing: clone(w.Failing),
		Cancelled: clone(w.Cancelled), CheckRuns: slice(w.CheckRuns, fromWRun), Generation: w.Generation,
		Snapshot: w.Snapshot, Statuses: slice(w.Statuses, fromWStatus), Moves: slice(w.Moves, fromWMove),
		Mergeability: record.Mergeability(w.Mergeability), MergeState: record.MergeState(w.MergeState), StateReadAt: fromWTime(w.StateReadAt),
		ReviewsRequested: fromWReviews(w.ReviewsRequested), HeadChecks: record.HeadChecks(w.HeadChecks),
		NullMergeableReads: int(w.NullMergeableReads), NullMergeableSince: fromWTime(w.NullMergeableSince), EvidenceReadAt: fromWTime(w.EvidenceReadAt)}
}

func toWStep(s record.RunStep) wStep {
	return wStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: toWTime(s.SyncedAt), Settlement: ptr(s.Settlement, toWSettlement),
		Reopened: s.Reopened}
}

func fromWStep(s wStep) record.RunStep {
	return record.RunStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: fromWTime(s.SyncedAt),
		Settlement: ptr(s.Settlement, fromWSettlement), Reopened: s.Reopened}
}

func toWHeadRun(r record.HeadRun) wHeadRun {
	return wHeadRun{Anchor: toWJudgement(r.Anchor), Pushes: slice(r.Pushes, toWPush), Names: slice(r.Names, toWNamed),
		Since: toWTime(r.Since), Settled: slice(r.Settled, toWSettlement), Steps: slice(r.Steps, toWStep)}
}

func fromWHeadRun(w wHeadRun) record.HeadRun {
	return record.HeadRun{Anchor: fromWJudgement(w.Anchor), Pushes: slice(w.Pushes, fromWPush), Names: slice(w.Names, fromWNamed),
		Since: fromWTime(w.Since), Settled: slice(w.Settled, fromWSettlement), Steps: slice(w.Steps, fromWStep)}
}

func toWFence(pr record.PullRequest) wFence {
	return wFence{CheckedHead: pr.CheckedHead, Failing: clone(pr.Failing), Cancelled: clone(pr.Cancelled),
		CheckRuns: slice(pr.CheckRuns, toWRun), Generation: pr.Generation, Snapshot: pr.Snapshot, Statuses: slice(pr.Statuses, toWStatus)}
}

func toWCI(pr record.PullRequest) wCI {
	return wCI{HeadSHA: pr.HeadSHA, wFence: toWFence(pr), SettledHeads: slice(pr.SettledHeads, toWSettlement)}
}

func toWPR(pr record.PullRequest) wPR {
	return wPR{HeadSHA: pr.HeadSHA, HeadUpdatedAt: toWTime(pr.HeadUpdatedAt), wFence: toWFence(pr),
		SettledHeads: slice(pr.SettledHeads, toWSettlement), Pushes: slice(pr.Pushes, toWPush), Moves: slice(pr.Moves, toWMove),
		Run: ptr(pr.Run, toWHeadRun),
		wVerdict: toWVerdictOf(pr.Mergeability, pr.MergeState, pr.StateReadAt, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads,
			pr.NullMergeableSince, pr.EvidenceReadAt),
		State: string(pr.State)}
}

// fromWPR is base with every field the wire carries set from w: the record the copy answers, with
// the fields the fold neither reads nor writes as base holds them.
func fromWPR(w wPR, base record.PullRequest) record.PullRequest {
	pr := base
	pr.HeadSHA, pr.HeadUpdatedAt = w.HeadSHA, fromWTime(w.HeadUpdatedAt)
	pr.CheckedHead, pr.Failing, pr.Cancelled = w.CheckedHead, clone(w.Failing), clone(w.Cancelled)
	pr.CheckRuns, pr.Generation, pr.Snapshot, pr.Statuses = slice(w.CheckRuns, fromWRun), w.Generation, w.Snapshot, slice(w.Statuses, fromWStatus)
	pr.SettledHeads, pr.Pushes, pr.Moves = slice(w.SettledHeads, fromWSettlement), slice(w.Pushes, fromWPush), slice(w.Moves, fromWMove)
	pr.Run = ptr(w.Run, fromWHeadRun)
	pr.Mergeability, pr.MergeState, pr.StateReadAt = record.Mergeability(w.Mergeability), record.MergeState(w.MergeState), fromWTime(w.StateReadAt)
	pr.ReviewsRequested, pr.HeadChecks = fromWReviews(w.ReviewsRequested), record.HeadChecks(w.HeadChecks)
	pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt = int(w.NullMergeableReads), fromWTime(w.NullMergeableSince), fromWTime(w.EvidenceReadAt)
	pr.State = record.PullRequestState(w.State)
	return pr
}

// outsideTheFold is pr with every field the wire carries zeroed: what the fold must leave as it
// found it.
func outsideTheFold(pr record.PullRequest) record.PullRequest {
	return fromWPR(wPR{}, pr)
}

// outsideTheCI is pr with its head, fence and remembered fences zeroed: what SettlementFor and
// ApplySettlement must leave as they found it.
func outsideTheCI(pr record.PullRequest) record.PullRequest {
	pr.HeadSHA, pr.CheckedHead, pr.Failing, pr.Cancelled, pr.CheckRuns = "", "", nil, nil, nil
	pr.Generation, pr.Snapshot, pr.Statuses, pr.SettledHeads = 0, "", nil, nil
	return pr
}

// ---- Facts, and the workflow's use of the fold ----------------------------------------------------

// copyFact is one fact of a history: what the workflow applies to a pull request's record.
type copyFact struct {
	kind       string // push, sync, close, settle, reopen, read, store
	push       record.ClassifiedPush
	head       string
	before     string
	sender     string
	at         time.Time
	since      time.Time // an arrival's Since for the call of AdvancePullRequestHead beside a synchronize
	settlement SettlementCandidate
	verdict    record.PullRequest // the merge verdict a read writes, in its eight fields
}

func (f copyFact) String() string {
	switch f.kind {
	case "push":
		return fmt.Sprintf("push %s..%s by %q app=%v", f.push.Before, f.push.SHA, f.push.Sender, f.push.ByReviewApp)
	case "sync":
		return fmt.Sprintf("sync %s>%s by %q at %s since %s", f.before, f.head, f.sender, clockText(f.at), clockText(f.since))
	case "close", "reopen":
		return fmt.Sprintf("%s at %q, %s", f.kind, f.head, clockText(f.at))
	case "settle":
		c := f.settlement
		runs := make([]string, 0, len(c.CheckRuns))
		for _, r := range c.CheckRuns {
			run := fmt.Sprintf("%s=%d", r.Name, r.ID)
			if r.Conclusion != "" {
				run += "/" + string(r.Conclusion)
			}
			runs = append(runs, run)
		}
		return fmt.Sprintf("settle %s g%d %s runs=%s%v failing=%s cancelled=%s statuses=%d%s", c.Head, c.Generation, c.Snapshot,
			nilText(c.CheckRuns == nil), runs, listText(c.Failing), listText(c.Cancelled), len(c.Statuses), nilText(c.Statuses == nil))
	case "read":
		return fmt.Sprintf("read %q %q", f.verdict.Mergeability, f.verdict.MergeState)
	default:
		return f.kind
	}
}

func nilText(isNil bool) string {
	if isNil {
		return "(nil)"
	}
	return ""
}

func listText(s []string) string {
	if s == nil {
		return "nil"
	}
	return fmt.Sprint(s)
}

func clockText(t time.Time) string {
	if t.IsZero() {
		return "zero"
	}
	return t.Format(time.RFC3339Nano)
}

// wInput is a fact as Classify.Link.input? reads it: the kind, the head, before, sender and clock
// every kind carries, and the push, the settlement or the verdict of the kind that has one, null
// for the others.
type wInput struct {
	Kind       string       `json:"kind"`
	Head       string       `json:"head"`
	Before     string       `json:"before"`
	Sender     string       `json:"sender"`
	At         wTime        `json:"at"`
	Push       *wPush       `json:"push"`
	Settlement *wSettlement `json:"settlement"`
	Verdict    *wVerdict    `json:"verdict"`
}

func (f copyFact) wire() wInput {
	in := wInput{Kind: f.kind, Head: f.head, Before: f.before, Sender: f.sender, At: toWTime(f.at)}
	switch f.kind {
	case "push":
		p := toWPush(f.push)
		in.Push = &p
	case "settle":
		s := toWSettlement(record.Settlement(f.settlement))
		in.Settlement = &s
	case "read":
		v := f.verdict
		w := toWVerdictOf(v.Mergeability, v.MergeState, v.StateReadAt, v.ReviewsRequested, v.HeadChecks, v.NullMergeableReads,
			v.NullMergeableSince, v.EvidenceReadAt)
		in.Verdict = &w
	}
	return in
}

// wFactCall is one call of Classify.Link.fact: the record before the fact, the fact, the probes
// the predicates of the record after it are read at, and the Since of the arrival beside a
// synchronize.
type wFactCall struct {
	Fn     string   `json:"fn"`
	PR     wPR      `json:"pr"`
	Input  wInput   `json:"input"`
	Heads  []string `json:"heads"`
	Clocks []wTime  `json:"clocks"`
	Since  wTime    `json:"since"`
}

func factCall(pr wPR, f copyFact, heads []string, clocks []wTime) wFactCall {
	return wFactCall{Fn: "fact", PR: pr, Input: f.wire(), Heads: heads, Clocks: clocks, Since: toWTime(f.since)}
}

// callLine is one line of the call protocol: {"calls":[...]}.
type callLine struct {
	Calls []wFactCall `json:"calls"`
}

// The answers of the fold's functions on the record before a fact, one shape for each kind of fact,
// their fields in the order Classify.Link.calls writes them, so an answer the two sides agree on is
// the same bytes.
type (
	pushCalls struct {
		Dropped wDropped `json:"dropped"`
	}
	syncCalls struct {
		Late         bool  `json:"late"`
		MovesBy      bool  `json:"movesBy"`
		Latest       wTime `json:"latest"`
		AdvanceSince wPR   `json:"advanceSince"`
		NameMove     wPR   `json:"nameMove"`
	}
	closeCalls struct {
		Late     bool  `json:"late"`
		Repeated bool  `json:"repeated"`
		Latest   wTime `json:"latest"`
	}
	ciAnswer struct {
		CI wCI  `json:"ci"`
		OK bool `json:"ok"`
	}
	settleCalls struct {
		Classified      string   `json:"classified"`
		Compare         string   `json:"compare"`
		Effective       wOutcome `json:"effective"`
		SettlementFor   ciAnswer `json:"settlementFor"`
		ApplySettlement ciAnswer `json:"applySettlement"`
		Changed         bool     `json:"changed"`
	}
	reopenCalls struct {
		Late   bool  `json:"late"`
		Reopen wPR   `json:"reopen"`
		Latest wTime `json:"latest"`
	}
	readCalls struct{}
)

// factAnswer is what the copy answers for one fact (Classify.Link.fact), in its key order.
type factAnswer struct {
	After            wPR         `json:"after"`
	Calls            any         `json:"calls"`
	JudgementChanged bool        `json:"judgementChanged"`
	Predicates       wPredicates `json:"predicates"`
}

// goFact applies f to pr as the workflow's handler of the fact applies it to the record it read
// (workflow/pullrequest.go's pullRequestSynchronized, closed, push and pullRequestOpened's reopen;
// workflow/review.go's checks; the merge verdict a read writes), and answers the record after it,
// what the fold's functions answered on pr, and every record a fold function gave back. The
// copy's Classify.step is this glue in Lean, and the proofs state their promises over it.
func goFact(t testing.TB, pr record.PullRequest, f copyFact) (record.PullRequest, any, []record.PullRequest) {
	var calls any
	var records []record.PullRequest
	after := pr
	switch f.kind {
	case "push":
		withDropped, dropped := ApplyPushDropping(pr, f.push)
		after = ApplyPush(pr, f.push)
		records = append(records, withDropped)
		calls = pushCalls{wDropped{Waiting: slice(dropped.Waiting, toWPush), Repeat: ptr(dropped.Repeat, toWPush), Copy: ptr(dropped.Copy, toWPush)}}
	case "sync":
		named := record.Named{Before: f.before, SHA: f.head, Sender: f.sender, At: f.at}
		late := LateLifecycle(f.at, pr.HeadUpdatedAt)
		if late {
			after = NameMove(pr, named)
		} else {
			if MovesBy(pr, f.head) {
				after = AdvancePullRequestHead(pr, Arrival{Before: f.before, Sender: f.sender, At: f.at}, f.head)
			} else {
				after = NameMove(pr, named)
			}
			after.HeadUpdatedAt = LatestClock(after.HeadUpdatedAt, f.at)
		}
		advanced := AdvancePullRequestHead(pr, Arrival{Before: f.before, Sender: f.sender, At: f.at, Since: f.since}, f.head)
		moved := NameMove(pr, named)
		records = append(records, advanced, moved)
		calls = syncCalls{Late: late, MovesBy: MovesBy(pr, f.head), Latest: toWTime(LatestClock(pr.HeadUpdatedAt, f.at)),
			AdvanceSince: toWPR(advanced), NameMove: toWPR(moved)}
	case "close":
		late := LateLifecycle(f.at, pr.HeadUpdatedAt)
		calls = closeCalls{Late: late, Repeated: RepeatedClose(pr, f.at), Latest: toWTime(LatestClock(pr.HeadUpdatedAt, f.at))}
		if !late {
			if f.head != "" && f.head != pr.HeadSHA {
				after = AdvancePullRequestHead(pr, Arrival{}, f.head)
			}
			after.State = record.PullRequestClosed
			after.HeadUpdatedAt = LatestClock(after.HeadUpdatedAt, f.at)
		}
	case "settle":
		c := f.settlement
		stood, stands := SettlementFor(pr, c)
		applied, ok := ApplySettlement(pr, c)
		for name, r := range map[string]record.PullRequest{"SettlementFor": stood, "ApplySettlement": applied} {
			if !reflect.DeepEqual(outsideTheCI(r), outsideTheCI(pr)) {
				t.Fatalf("%s changed a field of the record outside its head and fences on %v", name, f)
			}
		}
		var changed bool
		after, changed = ApplyCheckSettlement(pr, c)
		effective := EffectiveOutcome(pr, c)
		calls = settleCalls{Classified: string(ClassifySettlement(pr, c)), Compare: string(CompareAttemptSets(pr.CheckRuns, c.CheckRuns)),
			Effective:     wOutcome{Failing: clone(effective.Failing), Cancelled: clone(effective.Cancelled)},
			SettlementFor: ciAnswer{toWCI(stood), stands}, ApplySettlement: ciAnswer{toWCI(applied), ok}, Changed: changed}
	case "reopen":
		late := LateLifecycle(f.at, pr.HeadUpdatedAt)
		carried := Reopen(pr, f.head)
		records = append(records, carried)
		calls = reopenCalls{Late: late, Reopen: toWPR(carried), Latest: toWTime(LatestClock(pr.HeadUpdatedAt, f.at))}
		if !late && !(pr.State == record.PullRequestOpen && !f.at.After(pr.HeadUpdatedAt)) {
			// pullRequestOpened builds the record afresh: open, an empty list of failing checks,
			// every other field of the fence and the verdict Go's zero, and the head, the pushes,
			// the moves, the run and the remembered fences the reopen carried.
			after.HeadSHA, after.Pushes, after.Moves, after.Run, after.SettledHeads = carried.HeadSHA, carried.Pushes, carried.Moves, carried.Run, carried.SettledHeads
			after.CheckedHead, after.Failing, after.Cancelled, after.CheckRuns = "", []string{}, nil, nil
			after.Generation, after.Snapshot, after.Statuses = 0, "", nil
			after.Mergeability, after.MergeState, after.StateReadAt, after.ReviewsRequested = "", record.MergeStateUnread, time.Time{}, nil
			after.HeadChecks, after.NullMergeableReads, after.NullMergeableSince, after.EvidenceReadAt = record.HeadChecksUnread, 0, time.Time{}, time.Time{}
			after.State = record.PullRequestOpen
			after.HeadUpdatedAt = LatestClock(pr.HeadUpdatedAt, f.at)
		}
	case "read":
		v := f.verdict
		after.Mergeability, after.MergeState, after.StateReadAt, after.ReviewsRequested = v.Mergeability, v.MergeState, v.StateReadAt, v.ReviewsRequested
		after.HeadChecks, after.NullMergeableReads, after.NullMergeableSince, after.EvidenceReadAt = v.HeadChecks, v.NullMergeableReads, v.NullMergeableSince, v.EvidenceReadAt
		calls = readCalls{}
	default:
		t.Fatalf("goFact has no fact %q", f.kind)
	}
	return after, calls, append(records, after)
}

type wPredicates struct {
	Settled               bool   `json:"settled"`
	HeadRuns              []wRun `json:"headRuns"`
	ChecksConcludedOnHead bool   `json:"checksConcludedOnHead"`
	CodeOnItsWay          bool   `json:"codeOnItsWay"`
	ApprovalStands        []bool `json:"approvalStands"`
	ApprovalSetAside      []bool `json:"approvalSetAside"`
	HeadPushKnown         []bool `json:"headPushKnown"`
	MovesBy               []bool `json:"movesBy"`
	RepeatedClose         []bool `json:"repeatedClose"`
}

// goPredicates is every read of the record the fold's callers make, at each of heads and clocks.
func goPredicates(pr record.PullRequest, heads []string, clocks []time.Time) wPredicates {
	p := wPredicates{Settled: Settled(pr), HeadRuns: slice(HeadRuns(pr), toWRun), ChecksConcludedOnHead: ChecksConcludedOnHead(pr),
		CodeOnItsWay: CodeOnItsWay(pr), ApprovalStands: []bool{}, ApprovalSetAside: []bool{}, HeadPushKnown: []bool{}, MovesBy: []bool{},
		RepeatedClose: []bool{}}
	for _, h := range heads {
		p.ApprovalStands = append(p.ApprovalStands, ApprovalStands(pr, h))
		p.ApprovalSetAside = append(p.ApprovalSetAside, ApprovalSetAside(pr, h))
		p.HeadPushKnown = append(p.HeadPushKnown, HeadPushKnown(pr, h))
		p.MovesBy = append(p.MovesBy, MovesBy(pr, h))
	}
	for _, c := range clocks {
		p.RepeatedClose = append(p.RepeatedClose, RepeatedClose(pr, c))
	}
	return p
}

// ---- The comparison of one history ---------------------------------------------------------------

// copyDeadline bounds the Go side of one history: Go's fuzzer has no deadline of its own for an
// input, so a fault that loops forever would hang the workers and end the run as a pass.
const copyDeadline = 2 * time.Minute

// copyHistory is a history and the probes its predicates are read at.
type copyHistory struct {
	start  record.PullRequest
	facts  []copyFact
	heads  []string
	clocks []time.Time
}

func (h copyHistory) probes() ([]string, []time.Time) {
	heads := append([]string{"", record.NoCommit, "never"}, h.start.HeadSHA)
	clocks := []time.Time{{}, h.start.HeadUpdatedAt}
	for _, f := range h.facts {
		heads = append(heads, f.head, f.before, f.push.SHA, f.push.Before)
		clocks = append(clocks, f.at)
	}
	heads = append(heads, h.heads...)
	clocks = append(clocks, h.clocks...)
	slices.Sort(heads)
	heads = slices.Compact(heads)
	slices.SortFunc(clocks, time.Time.Compare)
	return heads, slices.CompactFunc(clocks, time.Time.Equal)
}

// compareHistory applies h to the Go and to the copy and fails t at the first fact after which the
// two differ, naming it. It answers how many facts it compared.
func compareHistory(t testing.TB, h copyHistory, seen *coverage) int {
	t.Helper()
	type goStep struct {
		fact          copyFact
		before, after record.PullRequest
		answer        []byte
	}
	heads, clocks := h.probes()
	var steps []goStep
	var calls []wFactCall
	// A fault that loops never returns to this goroutine, so the watchdog ends the binary with
	// the history's length, which a fuzz run reports as the input's crash.
	watchdog := time.AfterFunc(copyDeadline, func() {
		panic(fmt.Sprintf("the Go fold did not end one history of %d facts within %v: a fault that loops", len(h.facts), copyDeadline))
	})
	defer watchdog.Stop()
	pr := h.start
	var facts []copyFact // the facts compared: h's without the store's round trips
	for _, f := range h.facts {
		if f.kind == "store" {
			if seen != nil {
				seen.add("the store's round trip")
			}
			pr = stored(t, pr)
			continue
		}
		facts = append(facts, f)
		// The copy reads the record as it was before the Go applied the fact, written out first,
		// so a Go fault that writes into a list the record shares cannot change what the copy reads.
		beforeWire := toWPR(pr)
		after, goCalls, records := goFact(t, pr, f)
		answer, err := json.Marshal(factAnswer{After: toWPR(after), Calls: goCalls,
			JudgementChanged: JudgementChanged(pr, after), Predicates: goPredicates(after, heads, clocks)})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			if !reflect.DeepEqual(outsideTheFold(r), outsideTheFold(pr)) {
				t.Fatalf("the fold changed a field outside it on %v: %+v", f, outsideTheFold(r))
			}
		}
		steps = append(steps, goStep{fact: f, before: pr, after: after, answer: answer})
		calls = append(calls, factCall(beforeWire, f, heads, slice(clocks, toWTime)))
		if seen != nil {
			seen.note(pr, f, after)
		}
		pr = after
	}
	watchdog.Stop()
	if len(calls) == 0 {
		return 0
	}
	line, err := json.Marshal(callLine{Calls: calls})
	if err != nil {
		t.Fatal(err)
	}
	var lean struct {
		Answers []json.RawMessage `json:"answers"`
		Error   string            `json:"error"`
	}
	resp := classifyCopy.Serve(t, line)
	if err := json.Unmarshal(resp, &lean); err != nil {
		t.Fatalf("the copy's answer %q: %v", resp, err)
	}
	if lean.Error != "" {
		t.Fatalf("the copy could not read the history: %s", lean.Error)
	}
	if len(lean.Answers) != len(steps) {
		t.Fatalf("the copy answered %d facts of %d", len(lean.Answers), len(steps))
	}
	for i, s := range steps {
		var answer struct {
			After wPR `json:"after"`
		}
		if err := json.Unmarshal(lean.Answers[i], &answer); err != nil {
			t.Fatalf("fact %d: the copy's answer %s: %v", i, lean.Answers[i], err)
		}
		leanAfter := fromWPR(answer.After, s.before)
		where := ""
		if !reflect.DeepEqual(leanAfter, s.after) {
			where = "the record after it: " + firstDifference(toWPR(s.after), toWPR(leanAfter))
			if where == "the record after it: " {
				where = fmt.Sprintf("the record after it, outside the wire: go %#v, lean %#v", s.after, leanAfter)
			}
		} else if !bytes.Equal(bytes.TrimSpace(s.answer), bytes.TrimSpace(lean.Answers[i])) {
			// The same bytes are the same answer; only a difference needs the values read.
			where = firstDifference(json.RawMessage(s.answer), lean.Answers[i])
		}
		if where != "" {
			t.Fatalf("Go and the Lean copy differ at fact %d of %d, %v, on %s\nthe facts before it:\n%s\nthe record before it: %s",
				i, len(steps), s.fact, where, historyText(facts[:i]), mustJSON(toWPR(s.before)))
		}
	}
	return len(steps)
}

func historyText(facts []copyFact) string {
	var b strings.Builder
	for i, f := range facts {
		fmt.Fprintf(&b, "  %d: %v\n", i, f)
	}
	return b.String()
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func TestClassifyCopyFindsExactIntegerDifferences(t *testing.T) {
	for _, pair := range [][2]string{
		{"9223372036854775807", "9223372036854775806"},
		{"-9223372036854775808", "-9223372036854775807"},
		{"9007199254740992", "9007199254740993"},
	} {
		goAnswer := json.RawMessage(`{"calls":{"generation":` + pair[0] + `}}`)
		leanAnswer := json.RawMessage(`{"calls":{"generation":` + pair[1] + `}}`)
		if got := firstDifference(goAnswer, leanAnswer); !strings.HasPrefix(got, ".calls.generation:") {
			t.Errorf("different integer answers %s and %s: difference %q", pair[0], pair[1], got)
		}
	}
	typed := struct {
		Generation int64 `json:"generation"`
	}{Generation: math.MaxInt64}
	if got := firstDifference(typed, json.RawMessage(`{"generation":9223372036854775807}`)); got != "" {
		t.Errorf("the same integer in typed and raw answers differs: %s", got)
	}
}

// firstDifference is the first path at which the JSON of goValue and leanValue differ, with both
// values there, or "" when they are the same. Each is read as JSON, its numbers kept as written,
// so a difference the encoding alone makes (key order, spacing) is none and one between two
// integers no float64 tells apart is one.
func firstDifference(goValue, leanValue any) string {
	return differenceAt(jsonValue(goValue), jsonValue(leanValue), "")
}

// jsonValue is v through its JSON: maps, lists, strings, json.Numbers, bools and nil; or v itself
// where it has no JSON.
func jsonValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return v
	}
	return out
}

func differenceAt(goValue, leanValue any, path string) string {
	if reflect.DeepEqual(goValue, leanValue) {
		return ""
	}
	switch g := goValue.(type) {
	case map[string]any:
		if l, ok := leanValue.(map[string]any); ok {
			keys := slices.Concat(slices.Collect(maps.Keys(g)), slices.Collect(maps.Keys(l)))
			slices.Sort(keys)
			for _, k := range slices.Compact(keys) {
				if d := differenceAt(g[k], l[k], path+"."+k); d != "" {
					return d
				}
			}
		}
	case []any:
		if l, ok := leanValue.([]any); ok && len(l) == len(g) {
			for i := range g {
				if d := differenceAt(g[i], l[i], fmt.Sprintf("%s[%d]", path, i)); d != "" {
					return d
				}
			}
		}
	}
	return fmt.Sprintf("%s: go %s, lean %s", path, mustJSON(goValue), mustJSON(leanValue))
}

// ---- What the histories reached ---------------------------------------------------------------

// coverage counts what the histories of one comparison made, so a run shows that its generators
// reached each kind of fact and each shape of input the comparison is for.
type coverage struct {
	counts map[string]int
}

func (c *coverage) add(name string) {
	c.counts[name]++
}

func (c *coverage) note(pr record.PullRequest, f copyFact, after record.PullRequest) {
	c.add("fact " + f.kind)
	switch f.kind {
	case "settle":
		s := f.settlement
		for _, r := range s.CheckRuns {
			if r.Conclusion == record.RunSkipped {
				c.add("a skipped run")
			}
			if slices.Contains(s.Cancelled, r.Name) && !slices.Contains(s.Failing, r.Name) {
				c.add("a cancelled run")
			}
			if slices.Contains(s.Failing, r.Name) {
				c.add("a failed run")
			}
			if r.Head != "" && r.Head != s.Head {
				c.add("a run whose report names another commit")
			}
			if strings.ContainsAny(r.Name, "\"\\\n\x00") {
				c.add("a check name JSON escapes")
			}
		}
		for _, list := range [][]string{s.Failing, s.Cancelled} {
			if len(slices.Compact(slices.Sorted(slices.Values(list)))) < len(list) {
				c.add("a list that names a check twice")
			}
		}
		if len(s.Statuses) > 0 {
			c.add("a commit status")
		}
		for name, isNil := range map[string]bool{"check runs": s.CheckRuns == nil, "failing": s.Failing == nil,
			"cancelled": s.Cancelled == nil, "statuses": s.Statuses == nil} {
			if isNil {
				c.add("a nil list: " + name)
			}
		}
		if pr.Run != nil && slices.ContainsFunc(pr.Run.Steps, func(step record.RunStep) bool {
			return step.Settlement != nil && sameSettlement(*step.Settlement, record.Settlement(s))
		}) {
			c.add("a CI result that arrives again, in a head run")
		}
		if pr.CheckedHead == s.Head && pr.CheckRuns != nil && s.Generation < pr.Generation {
			c.add("a generation that restarts lower")
		}
		switch ClassifySettlement(pr, s) {
		case SettlementStatusesOnly:
			c.add("a settlement newer for its statuses alone")
		case SettlementStale:
			c.add("a stale settlement")
		case SettlementDuplicate:
			c.add("a CI result that arrives again")
		case SettlementConflict:
			c.add("a conflicting settlement")
		}
	case "push":
		if f.push.SHA == record.NoCommit {
			c.add("a deletion push")
		}
	}
	if pr.Run == nil && after.Run != nil {
		c.add("a head run opened")
	}
	if after.Run != nil && len(after.Run.Steps) >= maxRunSteps {
		c.add("a head run at its bound")
	}
	if after.Run != nil && pr.Run != nil && len(after.Run.Names) > len(pr.Run.Names) {
		c.add("a move a late synchronize named")
	}
	if len(after.Moves) == maxMoves {
		c.add("the moves at their bound")
	}
	if len(after.SettledHeads) == maxSettledHeads {
		c.add("the remembered fences at their bound")
	}
	noteList(c, "failing", after.Failing)
	noteList(c, "cancelled", after.Cancelled)
	noteList(c, "statuses", after.Statuses)
	noteList(c, "pushes", after.Pushes)
}

// noteList counts a record's list that is nil or empty.
func noteList[T any](c *coverage, name string, s []T) {
	switch {
	case s == nil:
		c.add("a record's nil list: " + name)
	case len(s) == 0:
		c.add("a record's empty list: " + name)
	}
}

// copyCoverageRequired is what a comparison's report must show at least once: each kind of fact,
// skipped and cancelled runs, commit statuses, nil lists, a CI result that arrives again, a
// generation that restarts lower, and the store's round trip (counted where it is applied).
var copyCoverageRequired = []string{
	"fact push", "fact sync", "fact close", "fact settle", "fact reopen", "fact read", "the store's round trip",
	"a skipped run", "a cancelled run", "a commit status", "a nil list: check runs", "a nil list: failing",
	"a nil list: cancelled", "a nil list: statuses", "a CI result that arrives again", "a generation that restarts lower",
	"a head run opened", "a run whose report names another commit", "a list that names a check twice",
	"a check name JSON escapes",
}

func (c *coverage) report(t testing.TB, required []string) {
	t.Helper()
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(c.counts)) {
		fmt.Fprintf(&b, "  %-55s %d\n", name, c.counts[name])
	}
	t.Logf("what the histories made:\n%s", b.String())
	for _, name := range required {
		if c.counts[name] == 0 {
			t.Errorf("no history made %s, which the comparison must reach", name)
		}
	}
}

func newCoverage() *coverage { return &coverage{counts: map[string]int{}} }

// ---- A history from bytes: the fuzz target's and the fixed seeds' ---------------------------------

var (
	copyHeads = []string{"h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3",
		"h6", "h7", "h8", "h9", "h10", "h11", "h12", "h13", "h14", "h15", "h16", "h17", "h18", "h19", record.NoCommit, ""}
	copyBefores = slices.Concat(copyHeads, []string{"", "", "", ""})
	copySenders = []string{"", "a", "b", "c", "a", "b"}
	// copyClocks is GitHub's clocks as offsets from copyBase in nanoseconds; 0 is Go's zero time,
	// clockEpoch the Unix epoch and clockBeforeEpoch a time before it.
	copyClocks = []int64{0, 1e9, 2e9, 3e9, 4e9, 5e9, 6e9, 7e9, 8e9, 9e9, 10e9, 11e9, 12e9, 3e9 + 1, 5e9 + 1, 0, 2e9 + 5e8, clockEpoch, clockBeforeEpoch}
	// copyNames ends in two names JSON must escape: a quote and a backslash, and a newline, a
	// NUL, the characters encoding/json writes as \u escapes (<, >, &, U+2028) and one outside the
	// Basic Multilingual Plane. A settlement's lists are masks of it, so it holds eight names.
	copyNames   = []string{"A", "B", "C", "D", "agg", "é", "q\"\\", "n\n\x00<>&\u2028😀"}
	copyIDs     = []int64{1, 2, 3, 4, 5, 6, 1, 2, 0, math.MaxInt64}
	copyGens    = []int64{0, 1, 2, 3, 4, 5, 1, 2, -1, math.MaxInt64}
	copyConcl   = []record.RunConclusion{"", "", "", record.RunSkipped, record.RunSucceeded, record.RunFailed}
	copyGitHub  = []string{"", "success", "skipped", "neutral", "cancelled"}
	copySnaps   = []string{"s0", "s1", "s2", "s3"}
	copyContext = []string{"x", "y", "z", "c\"\\\t\u2029"}
	// copyRunHeads is the head a run's report carries as the listener sent it, which the fold
	// stamps with the settlement's own: none, one of the settlements' heads, or another commit.
	copyRunHeads = []string{"", "", "", "h1", "h2", "h9"}
	copyStates   = []record.CommitStatusState{record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError}
	copyCreated  = []int64{1e9, 2e9, 3e9, 4e9, 2e9 + 1, 3e9 + 1, 0, 5e9}
	copyMerge    = []record.Mergeability{"", record.MergeabilityMergeable, record.MergeabilityConflicting, record.MergeabilityUnknown}
	copyMState   = []record.MergeState{"", record.MergeStateClean, record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateUnstable}
	copyChecks   = []record.HeadChecks{"", record.HeadChecksRunning, record.HeadChecksConcluded}
	copyBase     = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	// maxCopyFacts bounds a history's facts, as maxSpikeCmds bounded the spike's.
	maxCopyFacts = 200
)

// The most check runs and commit statuses one settlement the bytes decode to holds.
const (
	maxSeedRuns     = 4
	maxSeedStatuses = 3
)

const (
	clockEpoch       = -1
	clockBeforeEpoch = -2
)

func clockAt(n int64) time.Time {
	switch n {
	case 0:
		return time.Time{}
	case clockEpoch:
		return time.Unix(0, 0).UTC()
	case clockBeforeEpoch:
		return time.Unix(-1, 5e8).UTC()
	}
	return copyBase.Add(time.Duration(n))
}

type byteSrc struct {
	b []byte
	i int
}

func (s *byteSrc) u8() byte {
	if s.i >= len(s.b) {
		return 0
	}
	v := s.b[s.i]
	s.i++
	return v
}

func (s *byteSrc) done() bool { return s.i >= len(s.b) }

func pick[T any](s *byteSrc, pool []T) T { return pool[int(s.u8())%len(pool)] }

// head reads a head: a byte with its high bit set is the record's current head, else a pick of pool.
func (s *byteSrc) head(pool []string, current string) string {
	b := s.u8()
	if b&0x80 != 0 {
		return current
	}
	return pool[int(b)%len(pool)]
}

func (s *byteSrc) clock() time.Time { return clockAt(pick(s, copyClocks)) }

// listOf is names masked in, nil when the mask holds none and asNil says so.
func listOf(mask byte, asNil bool) []string {
	var out []string
	if !asNil {
		out = []string{}
	}
	for k, name := range copyNames {
		if mask&(1<<k) != 0 {
			out = append(out, name)
		}
	}
	return out
}

// reshaped is names with its first name again at its end where twice says so, and reversed
// where reverse does: a listener's list need be neither a set nor in any order.
func reshaped(names []string, twice, reverse bool) []string {
	if twice && len(names) > 0 {
		names = append(names, names[0])
	}
	if reverse {
		slices.Reverse(names)
	}
	return names
}

// candidate reads a settlement: one delivered before (the mode's high bit), or a new one whose
// mode's low bits say which of its empty lists are nil and whether its failing and cancelled lists
// name a check twice or come reversed. Each run carries the head its report named, which the fold
// stamps with the settlement's.
func (s *byteSrc) candidate(current string, prev []SettlementCandidate) SettlementCandidate {
	mode := s.u8()
	if mode&0x80 != 0 && len(prev) > 0 {
		return prev[int(mode&0x3f)%len(prev)]
	}
	c := SettlementCandidate{Head: s.head(copyHeads, current)}
	if n := int(s.u8() % (maxSeedRuns + 1)); n > 0 || mode&0x01 != 0 {
		c.CheckRuns = []record.AttemptRun{}
		for range n {
			c.CheckRuns = append(c.CheckRuns, record.AttemptRun{Name: pick(s, copyNames), ID: pick(s, copyIDs), Conclusion: pick(s, copyConcl),
				GitHubConclusion: pick(s, copyGitHub), Head: pick(s, copyRunHeads)})
		}
	}
	c.Failing = reshaped(listOf(s.u8(), mode&0x02 == 0), mode&0x10 != 0, mode&0x40 != 0)
	c.Cancelled = reshaped(listOf(s.u8(), mode&0x04 == 0), mode&0x20 != 0, mode&0x40 != 0)
	c.Generation, c.Snapshot = pick(s, copyGens), pick(s, copySnaps)
	if n := int(s.u8() % (maxSeedStatuses + 1)); n > 0 || mode&0x08 != 0 {
		c.Statuses = []record.CommitStatus{}
		for range n {
			st := record.CommitStatus{Context: pick(s, copyContext), State: pick(s, copyStates), CreatedAt: clockAt(pick(s, copyCreated))}
			if h := s.u8(); h&0xc0 == 0xc0 {
				st.Head = copyHeads[int(h)%len(copyHeads)]
			}
			c.Statuses = append(c.Statuses, st)
		}
	}
	return c
}

// renumbered is a settlement of an earlier candidate's head that a listener record the bucket's
// TTL removed and the reconcile wrote again sent: the same runs and one more check, at a lower
// generation.
func (s *byteSrc) renumbered(prev []SettlementCandidate) (SettlementCandidate, bool) {
	i := int(s.u8())
	extra, lower := pick(s, copyNames), int64(1+s.u8()%3)
	if len(prev) == 0 {
		return SettlementCandidate{}, false
	}
	c := prev[i%len(prev)]
	c.CheckRuns = append(clone(c.CheckRuns), record.AttemptRun{Name: extra, ID: 1})
	if c.Generation > math.MinInt64+lower {
		c.Generation -= lower
	}
	c.Snapshot += "-renumbered"
	return c, true
}

func (s *byteSrc) verdict() record.PullRequest {
	v := record.PullRequest{Mergeability: pick(s, copyMerge), MergeState: pick(s, copyMState), StateReadAt: s.clock()}
	if r := s.u8(); r%4 != 0 {
		n := int(r % 3)
		v.ReviewsRequested = &n
	}
	v.HeadChecks, v.NullMergeableReads = pick(s, copyChecks), int(s.u8()%3)
	v.NullMergeableSince, v.EvidenceReadAt = s.clock(), s.clock()
	return v
}

// openedAs is pr with the identity every history's record carries, open, and a value in every
// field outside the fold, which the fold must leave as it found it (compareHistory).
func openedAs(pr record.PullRequest) record.PullRequest {
	pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.State = "LEGION-1", "o/r", 7, "b", "main", record.PullRequestOpen
	pr.BaseMoved, pr.ConflictingHead, pr.MergeSHA = "b0", "h9", "m0"
	pr.ReviewSeen = record.ReviewOrder{ID: 41, SubmittedAt: copyBase.Add(-time.Hour)}
	pr.ConflictRead = &record.ConflictRead{Head: "h9", Base: "main", At: copyBase.Add(-2 * time.Hour)}
	pr.MergeForward = &record.MergeForward{Head: "h9", Base: "main", Phase: phase.Reviewing, Why: record.ConflictMergeNext,
		AskedAt: copyBase.Add(-3 * time.Hour), Earlier: []record.LandedMergeForward{{Head: "h8", Landed: "h9"}}}
	pr.ConflictNotice = &record.ConflictNoticeState{Head: "h9", Generation: 2, Phase: phase.Reviewing, Delivered: true}
	return pr
}

// startRecord is the record a history starts from: one the workflow opened, one a release before
// runs carried their head wrote red, one with every list nil, or one opened and then closed.
func startRecord(kind byte, head string, at time.Time) record.PullRequest {
	pr := openedAs(record.PullRequest{HeadSHA: head, HeadUpdatedAt: at})
	switch kind % 4 {
	case 0:
		pr.Failing = []string{}
	case 1:
		pr.CheckedHead, pr.Failing, pr.CheckRuns, pr.Generation = head, []string{"A"}, []record.AttemptRun{{Name: "A", ID: 1}}, 1
	case 3:
		pr.Failing, pr.State = []string{}, record.PullRequestClosed
	}
	return pr
}

// decodeHistory reads a history from data: its start, then facts until the bytes or
// maxCopyFacts run out.
func decodeHistory(data []byte) copyHistory {
	s := &byteSrc{b: data}
	kind := s.u8()
	head := pick(s, copyHeads)
	h := copyHistory{start: startRecord(kind, head, s.clock())}
	current := h.start.HeadSHA
	var pushes []record.ClassifiedPush
	var cands []SettlementCandidate
	for !s.done() && len(h.facts) < maxCopyFacts {
		var f copyFact
		switch op := s.u8() % 20; {
		case op <= 3:
			f = copyFact{kind: "push", push: record.ClassifiedPush{SHA: pick(s, copyHeads)}}
			f.push.Before, f.push.Sender, f.push.ByReviewApp = s.head(copyBefores, current), pick(s, copySenders), s.u8()&1 == 1
			pushes = append(pushes, f.push)
		case op == 4:
			i := int(s.u8())
			if len(pushes) == 0 {
				continue
			}
			f = copyFact{kind: "push", push: pushes[i%len(pushes)]}
		case op <= 7:
			f = copyFact{kind: "sync", head: s.head(copyHeads, current), before: s.head(copyBefores, current), sender: pick(s, copySenders)}
			f.at, f.since = s.clock(), s.clock()
		case op == 8:
			f = copyFact{kind: "close", head: s.head(copyHeads, current), at: s.clock()}
		case op <= 12:
			f = copyFact{kind: "settle", settlement: s.candidate(current, cands)}
			cands = append(cands, f.settlement)
		case op == 13:
			c, ok := s.renumbered(cands)
			if !ok {
				continue
			}
			f = copyFact{kind: "settle", settlement: c}
			cands = append(cands, c)
		case op == 14:
			f = copyFact{kind: "reopen", head: s.head(copyHeads, current), at: s.clock()}
		case op == 15:
			f = copyFact{kind: "read", verdict: s.verdict()}
		case op == 16:
			f = copyFact{kind: "store"}
		default:
			f = copyFact{kind: "sync", head: pick(s, copyHeads), before: current, sender: pick(s, copySenders)}
			f.at, f.since = s.clock(), s.clock()
		}
		h.facts = append(h.facts, f)
		// The head a fact leaves is what the next fact's "current" byte picks; the Go decides it.
		current = headAfter(current, f)
	}
	return h
}

// headAfter is the head the record holds after f, as far as the bytes need it to pick the
// current head: the fact's head where it may move the record there.
func headAfter(current string, f copyFact) string {
	switch f.kind {
	case "sync", "close", "reopen":
		if f.head != "" {
			return f.head
		}
	}
	return current
}

// ---- The comparisons ------------------------------------------------------------------------------

// FuzzClassifyCopy holds the fold to its Lean copy on every history the fuzzer draws, and on the
// committed seed corpus (testdata/fuzz/FuzzClassifyCopy, written by copySeeds).
func FuzzClassifyCopy(f *testing.F) {
	requireClassifyCopy(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		h := decodeHistory(data)
		compareHistory(t, h, nil)
	})
}

// TestClassifyCopyAgreesOnFixedSeeds holds the fold to its Lean copy on the byte strings fixed
// seeds draw (leanwire.FixedInputs, each history four of them end to end, since a history wants
// more bytes than one holds), the count and the seeds the model pipeline's manifest names or this
// test's own, and on the committed seed corpus, and reports what the histories made: each kind of
// fact, skipped and cancelled runs, commit statuses, nil lists, a CI result that arrives again and
// the store's round trip, each at least once.
func TestClassifyCopyAgreesOnFixedSeeds(t *testing.T) {
	requireClassifyCopy(t)
	seeds, cases := leanwire.FixedSeeds(t, []uint64{20261130, 6750, 6661}, 400)
	seen := newCoverage()
	histories, facts := 0, 0
	for name, data := range copySeeds() {
		h := decodeHistory(data)
		t.Run("seed "+name, func(t *testing.T) { facts += compareHistory(t, h, seen) })
		histories++
	}
	for _, seed := range seeds {
		for chunk := range slices.Chunk(leanwire.FixedInputs(seed, 4*cases), 4) {
			facts += compareHistory(t, decodeHistory(slices.Concat(chunk...)), seen)
			histories++
		}
	}
	t.Logf("compared %d histories (%d facts) from %d seeds and the corpus, against the copy %s", histories, facts, len(seeds), copyKind())
	seen.report(t, copyCoverageRequired)
}

func copyKind() string {
	if classifyCopy.Linked() {
		return "linked into this binary"
	}
	return "at " + classifyCopy.Path()
}

// TestClassifyCopyAgreesOnTheFoldsHistories holds the fold to its Lean copy on the histories the
// fold's own tests draw: the head run's (pushes lost, delivered twice, settlements, reopens), the
// moves made again, the senders' clocked moves with skipped synchronizes, and settlements the
// fuzzes never draw, with the store's round trip between facts in half of them.
func TestClassifyCopyAgreesOnTheFoldsHistories(t *testing.T) {
	requireClassifyCopy(t)
	seeds, cases := leanwire.FixedSeeds(t, []uint64{20261130, 6750, 6661}, 400)
	generators := map[string]func(rng *rand.Rand) copyHistory{
		"run": func(rng *rand.Rand) copyHistory {
			pushes, facts := randomHistory(rng)
			order := append([]record.ClassifiedPush{}, pushes...)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			var seq []runFact
			for f, p := 0, 0; f < len(facts) || p < len(order); {
				if p < len(order) && (f == len(facts) || rng.IntN(2) == 0) {
					seq, p = append(seq, pushed(order[p])), p+1
				} else {
					seq, f = append(seq, facts[f]), f+1
				}
			}
			return fromRunFacts(record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
				CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}, seq, rng.IntN(2) == 0)
		},
		"moves": func(rng *rand.Rand) copyHistory {
			return fromRunFacts(redAtH0(), deliveries(rng, movesMadeAgain(rng), rng.IntN(2) == 0).order, rng.IntN(2) == 0)
		},
		"senders": func(rng *rand.Rand) copyHistory {
			return fromRunFacts(redAtH0(), sentFacts(rng, sentHistory(rng, rng.IntN(3) == 0), rng.IntN(2) == 0).order, rng.IntN(2) == 0)
		},
		"settlements": randomSettlementHistory,
	}
	seen := newCoverage()
	for _, name := range slices.Sorted(maps.Keys(generators)) {
		generate := generators[name]
		histories, facts := 0, 0
		for _, seed := range seeds {
			rng := rand.New(rand.NewPCG(seed, uint64(len(name))))
			for range cases {
				h := generate(rng)
				facts += compareHistory(t, h, seen)
				histories++
			}
		}
		t.Logf("%s: compared %d histories (%d facts)", name, histories, facts)
		if facts == 0 {
			t.Errorf("%s: its histories held no fact to compare, so they held the fold to nothing", name)
		}
	}
	seen.report(t, nil)
}

// fromRunFacts is a history of the fold's own tests' facts, applied as the workflow applies each:
// a head's arrival is a synchronize (deliver), and a reopen follows a close that names no head,
// as GitHub reopens only a closed pull request. With roundTrip the store's round trip follows
// each fact, as the record goes to the store and back between facts.
func fromRunFacts(start record.PullRequest, facts []runFact, roundTrip bool) copyHistory {
	h := copyHistory{start: openedAs(start)}
	for _, f := range facts {
		switch {
		case f.head != "":
			h.facts = append(h.facts, copyFact{kind: "sync", head: f.head, before: f.before, sender: f.sender, at: f.at})
		case f.settlement != nil:
			h.facts = append(h.facts, copyFact{kind: "settle", settlement: *f.settlement})
		case f.reopen != "":
			h.facts = append(h.facts, copyFact{kind: "close"}, copyFact{kind: "reopen", head: f.reopen})
		case f.push != nil:
			h.facts = append(h.facts, copyFact{kind: "push", push: *f.push})
		}
		if roundTrip {
			h.facts = append(h.facts, copyFact{kind: "store"})
		}
	}
	return h
}

// randomSettlementHistory is a history the fold's own fuzzes never draw (spike C's generator):
// settlements of random heads with runs that are skipped, failed or cancelled, names failing or
// cancelled with no run, a name in both lists, commit statuses of two contexts with created_at in
// the same second or not, nil and empty lists, redeliveries and renumbered records; between them
// synchronizes, pushes, closes, reopens, merge-verdict reads and, in half the histories, the
// store's round trip after each fact.
func randomSettlementHistory(rng *rand.Rand) copyHistory {
	heads := []string{"h0", "h1", "h2", "h3"}
	names := []string{"ci", "lint", "e2e"}
	pickOf := func(xs []string) string { return xs[rng.IntN(len(xs))] }
	subset := func(xs []string) []string {
		if rng.IntN(5) == 0 {
			return nil
		}
		out := []string{}
		for _, x := range xs {
			if rng.IntN(3) == 0 {
				out = append(out, x)
			}
		}
		return out
	}
	start := redAtH0()
	if rng.IntN(3) == 0 {
		start = record.PullRequest{HeadSHA: "h0"}
	}
	roundTrip := rng.IntN(2) == 0
	var settled []SettlementCandidate
	var facts []copyFact
	head := "h0"
	for i, n := 0, 5+rng.IntN(30); i < n; i++ {
		var f copyFact
		switch r := rng.IntN(22); {
		case r < 7:
			c := SettlementCandidate{Head: pickOf(heads), Generation: int64(1 + rng.IntN(6)), Snapshot: fmt.Sprintf("s%d", rng.IntN(3)),
				Failing: subset(append(names, "agg")), Cancelled: subset(append(names, "agg"))}
			if rng.IntN(6) != 0 {
				c.CheckRuns = []record.AttemptRun{}
				for _, name := range names {
					if rng.IntN(2) == 0 {
						run := record.AttemptRun{Name: name, ID: int64(1 + rng.IntN(6)), GitHubConclusion: pickOf([]string{"", "success", "skipped", "neutral"})}
						if rng.IntN(3) == 0 {
							run.Conclusion = record.RunSkipped
						}
						c.CheckRuns = append(c.CheckRuns, run)
					}
				}
			}
			if rng.IntN(5) != 0 {
				c.Statuses = []record.CommitStatus{}
			}
			for _, context := range []string{"deploy", "docs"} {
				if rng.IntN(2) == 0 {
					at := copyBase.Add(time.Duration(rng.IntN(4)) * time.Second)
					if rng.IntN(4) == 0 {
						at = at.Add(time.Duration(rng.IntN(1000)) * time.Millisecond)
					}
					c.Statuses = append(c.Statuses, record.CommitStatus{Context: context,
						State: []record.CommitStatusState{record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError}[rng.IntN(3)], CreatedAt: at})
				}
			}
			settled = append(settled, c)
			f = copyFact{kind: "settle", settlement: c}
		case r < 9 && len(settled) > 0:
			f = copyFact{kind: "settle", settlement: settled[rng.IntN(len(settled))]}
		case r < 10 && len(settled) > 0:
			c := settled[rng.IntN(len(settled))]
			c.CheckRuns = append(clone(c.CheckRuns), record.AttemptRun{Name: "late", ID: 1})
			c.Generation -= int64(1 + rng.IntN(2))
			settled = append(settled, c)
			f = copyFact{kind: "settle", settlement: c}
		case r < 14:
			to := pickOf(heads)
			f = copyFact{kind: "sync", head: to, before: head, sender: pickOf([]string{"dev", "app", ""}), at: copyBase.Add(time.Duration(i/2) * time.Second)}
			if rng.IntN(4) == 0 {
				f.before = pickOf(heads)
			}
			if rng.IntN(5) == 0 {
				f.at = time.Time{}
			}
			head = to
		case r < 18:
			p := record.ClassifiedPush{Before: pickOf(heads), SHA: pickOf(heads), Sender: pickOf([]string{"dev", "app", ""})}
			p.ByReviewApp = p.Sender == "app"
			f = copyFact{kind: "push", push: p}
		case r < 19:
			f = copyFact{kind: "close", head: pickOf(append(heads, "")), at: copyBase.Add(time.Duration(i) * time.Second)}
		case r < 20:
			f = copyFact{kind: "reopen", head: pickOf(append(heads, "")), at: copyBase.Add(time.Duration(i) * time.Second)}
			if f.head != "" {
				head = f.head
			}
		default:
			one := 1
			state := []record.MergeState{record.MergeStateClean, record.MergeStateBlocked, record.MergeStateBehind}[rng.IntN(3)]
			f = copyFact{kind: "read", verdict: record.PullRequest{Mergeability: record.MergeabilityMergeable, MergeState: state,
				ReviewsRequested: &one, HeadChecks: record.HeadChecksConcluded, StateReadAt: copyBase.Add(time.Duration(i) * time.Second),
				EvidenceReadAt: copyBase.Add(time.Duration(i) * time.Second)}}
		}
		facts = append(facts, f)
		if roundTrip {
			facts = append(facts, copyFact{kind: "store"})
		}
	}
	return copyHistory{start: openedAs(start), facts: facts}
}

// ---- The committed seed corpus -------------------------------------------------------------------

// seedBuilder writes the bytes decodeHistory reads, so a seed is written as the facts it decodes
// to; n counts the facts it wrote.
type seedBuilder struct {
	b []byte
	n int
	// lastMode and lastRunHeads are where the last settlement's mode byte and its runs' head
	// bytes are, which reshape and runHeads set.
	lastMode     int
	lastRunHeads []int
}

func idxOf[T comparable](pool []T, v T) byte {
	for i, x := range pool {
		if x == v {
			return byte(i)
		}
	}
	panic(fmt.Sprintf("%v is in no pool", v))
}

// cur stands for the record's current head in a seed.
const cur = "\x00current"

func (sb *seedBuilder) head(pool []string, h string) {
	if h == cur {
		sb.b = append(sb.b, 0x80)
		return
	}
	sb.b = append(sb.b, idxOf(pool, h))
}

func newSeed(kind byte, h string, at int64) *seedBuilder {
	return &seedBuilder{b: []byte{kind, idxOf(copyHeads, h), idxOf(copyClocks, at)}}
}

func (sb *seedBuilder) push(sha, before, sender string, app bool) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 0, idxOf(copyHeads, sha))
	sb.head(copyBefores, before)
	a := byte(0)
	if app {
		a = 1
	}
	sb.b = append(sb.b, idxOf(copySenders, sender), a)
	return sb
}

func (sb *seedBuilder) redeliverPush(i int) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 4, byte(i))
	return sb
}

func (sb *seedBuilder) sync(head, before, sender string, at, since int64) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 5)
	sb.head(copyHeads, head)
	sb.head(copyBefores, before)
	sb.b = append(sb.b, idxOf(copySenders, sender), idxOf(copyClocks, at), idxOf(copyClocks, since))
	return sb
}

func (sb *seedBuilder) close(head string, at int64) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 8)
	sb.head(copyHeads, head)
	sb.b = append(sb.b, idxOf(copyClocks, at))
	return sb
}

type seedRun struct {
	name       string
	id         int64
	conclusion record.RunConclusion
}

type seedStatus struct {
	ctx     string
	state   record.CommitStatusState
	created int64
	stamp   string // "" leaves the status unstamped
}

// seedLists says which of a settlement's empty lists are empty rather than nil.
type seedLists struct{ runs, failing, cancelled, statuses bool }

func (sb *seedBuilder) settle(head string, lists seedLists, runs []seedRun, failing, cancelled []string, gen int64, snap string, sts []seedStatus) *seedBuilder {
	mode := byte(0)
	for bit, set := range []bool{lists.runs, lists.failing, lists.cancelled, lists.statuses} {
		if set {
			mode |= 1 << bit
		}
	}
	sb.n++
	sb.b = append(sb.b, 9, mode)
	sb.lastMode = len(sb.b) - 1
	sb.head(copyHeads, head)
	if len(runs) > maxSeedRuns || len(sts) > maxSeedStatuses {
		panic("a settlement with more runs or statuses than the decoder reads")
	}
	sb.b = append(sb.b, byte(len(runs)))
	sb.lastRunHeads = sb.lastRunHeads[:0]
	for _, r := range runs {
		sb.b = append(sb.b, idxOf(copyNames, r.name), idxOf(copyIDs, r.id), idxOf(copyConcl, r.conclusion), 0, 0)
		sb.lastRunHeads = append(sb.lastRunHeads, len(sb.b)-1)
	}
	mask := func(names []string) byte {
		var m byte
		for _, n := range names {
			m |= 1 << idxOf(copyNames, n)
		}
		return m
	}
	sb.b = append(sb.b, mask(failing), mask(cancelled), idxOf(copyGens, gen), idxOf(copySnaps, snap), byte(len(sts)))
	for _, st := range sts {
		stamp := byte(0)
		if st.stamp != "" {
			stamp = 0xc0 | idxOf(copyHeads, st.stamp)
			if int(stamp)%len(copyHeads) != int(idxOf(copyHeads, st.stamp)) {
				panic("a stamp the status byte cannot name")
			}
		}
		sb.b = append(sb.b, idxOf(copyContext, st.ctx), idxOf(copyStates, st.state), idxOf(copyCreated, st.created), stamp)
	}
	return sb
}

// runHeads sets the head each run of the last settlement carries as the listener sent it.
func (sb *seedBuilder) runHeads(heads ...string) *seedBuilder {
	if len(heads) != len(sb.lastRunHeads) {
		panic(fmt.Sprintf("%d run heads for a settlement of %d runs", len(heads), len(sb.lastRunHeads)))
	}
	for i, h := range heads {
		sb.b[sb.lastRunHeads[i]] = idxOf(copyRunHeads, h)
	}
	return sb
}

// reshape makes the last settlement's failing list, its cancelled list, or both name their first
// check again, and reverses both where reverse says so (reshaped).
func (sb *seedBuilder) reshape(failingTwice, cancelledTwice, reverse bool) *seedBuilder {
	for bit, set := range map[byte]bool{0x10: failingTwice, 0x20: cancelledTwice, 0x40: reverse} {
		if set {
			sb.b[sb.lastMode] |= bit
		}
	}
	return sb
}

func (sb *seedBuilder) redeliverSettle(i int) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 9, 0x80|byte(i))
	return sb
}

func (sb *seedBuilder) renumber(i int, extra string, lower int64) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 13, byte(i), idxOf(copyNames, extra), byte(lower-1))
	return sb
}

func (sb *seedBuilder) reopen(head string, at int64) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 14)
	sb.head(copyHeads, head)
	sb.b = append(sb.b, idxOf(copyClocks, at))
	return sb
}

func (sb *seedBuilder) read(mergeability record.Mergeability, state record.MergeState, at int64) *seedBuilder {
	sb.n++
	sb.b = append(sb.b, 15, idxOf(copyMerge, mergeability), idxOf(copyMState, state), idxOf(copyClocks, at), 1, 1, 1,
		idxOf(copyClocks, at), idxOf(copyClocks, at))
	return sb
}

func (sb *seedBuilder) store() *seedBuilder { sb.n++; sb.b = append(sb.b, 16); return sb }

// copySeeds is the committed corpus: each kind of fact, each branch of the fold the comparison is
// for, and each bound of the fold reached at least once, from the seeds of the spike that first
// compared the fold with a Lean model and the shapes of input the spike that linked it added.
func copySeeds() map[string][]byte {
	red := []seedRun{{"A", 1, ""}}
	none := seedLists{}
	all := seedLists{runs: true, failing: true, cancelled: true, statuses: true}
	seeds := map[string][]byte{}
	add := func(name string, sb *seedBuilder) {
		if got := len(decodeHistory(sb.b).facts); got != sb.n {
			panic(fmt.Sprintf("seed %s decodes to %d facts, not the %d it was written with", name, got, sb.n))
		}
		seeds[name] = sb.b
	}

	// Each kind of fact on its own.
	add("push", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false))
	add("sync-chained", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).sync("h2", "h1", "a", 2e9, 0))
	add("sync-run", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 1e9).push("h2", "h1", "a", false))
	add("close", newSeed(0, "h1", 1e9).close("h3", 3e9).close("h3", 3e9).close("h3", 2e9).close("h4", 4e9))
	add("settle", newSeed(0, "h1", 1e9).settle(cur, all, red, []string{"A"}, nil, 1, "s1", []seedStatus{{"x", record.CommitStatusFailure, 1e9, ""}}))
	add("reopen", newSeed(0, "h1", 1e9).settle(cur, all, red, []string{"A"}, nil, 1, "s1", nil).close("", 2e9).reopen("h1", 3e9).
		redeliverSettle(0).reopen("h1", 3e9).close("h2", 4e9).reopen("", 5e9))
	add("read", newSeed(0, "h1", 1e9).read(record.MergeabilityMergeable, record.MergeStateClean, 2e9).sync("h2", "h1", "a", 3e9, 0))
	add("store", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 0).store().settle(cur, all, red, nil, nil, 1, "s1",
		[]seedStatus{{"x", record.CommitStatusSuccess, 2e9 + 1, ""}}).store().push("h2", "h1", "a", false).store())
	// The starts: a release before runs carried their head wrote red, every list nil, closed.
	add("start-legacy-red", newSeed(1, "h1", 1e9).settle(cur, none, red, nil, nil, 1, "s1", nil).settle(cur, none, red, nil, nil, 2, "s1", nil))
	add("start-nil", newSeed(2, "h1", 0).settle(cur, none, nil, nil, nil, 0, "s0", nil).reopen("h1", 0))
	add("start-closed", newSeed(3, "h1", 1e9).close("h1", 1e9).reopen("h2", 1e9).reopen("h2", 2e9))
	// Clocks: the Unix epoch, a time before it, the zero time, nanoseconds.
	add("clocks", newSeed(0, "h1", clockBeforeEpoch).sync("h2", "h1", "a", clockEpoch, clockBeforeEpoch).
		sync("h3", "h2", "a", 2e9+5e8, 0).sync("h4", "h3", "a", 3e9+1, 2e9+5e8).close("h4", 0))
	// The skipped run (#4541), the cancelled and failed ones, a name in both lists, names with no
	// run, every list nil or empty, statuses stamped with another head.
	add("conclusions", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, record.RunSkipped}, {"B", 1, ""}, {"C", 2, record.RunSkipped},
		{"D", 1, record.RunSucceeded}}, []string{"C", "agg"}, []string{"B", "C", "é"}, 1, "s1",
		[]seedStatus{{"x", record.CommitStatusSuccess, 1e9, "h3"}, {"y", record.CommitStatusError, 1e9, ""}}))
	add("nil-lists", newSeed(0, "h1", 1e9).settle(cur, none, nil, nil, nil, 1, "s1", nil).settle(cur, all, nil, nil, nil, 2, "s1", nil).
		settle(cur, seedLists{runs: true}, nil, nil, nil, 3, "s2", nil).settle(cur, seedLists{statuses: true}, red, nil, nil, 4, "s2", nil))
	// Runs whose reports name no head, the settlement's own and another commit's, which the fold
	// stamps alike with the settlement's head.
	add("run-heads", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, ""}, {"B", 2, record.RunSkipped}, {"C", 1, ""}}, []string{"C"}, nil, 1, "s1", nil).
		runHeads("", "h1", "h9").sync("h2", "h1", "a", 2e9, 0).settle("h2", all, []seedRun{{"A", 2, ""}}, nil, nil, 1, "s1", nil).runHeads("h1"))
	// Failing and cancelled lists that name a check twice and come in no order, which
	// EffectiveOutcome keeps as they come.
	add("list-shapes", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, ""}, {"agg", 1, ""}}, []string{"A", "C", "agg"}, []string{"B", "D"}, 1, "s1", nil).
		reshape(true, true, true).settle(cur, all, []seedRun{{"B", 2, ""}}, []string{"A"}, []string{"B", "C"}, 2, "s2", nil).reshape(true, false, false))
	// Check names and status contexts JSON must escape, through a settlement, the store and a replay.
	add("escaped-strings", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 1e9).
		settle(cur, all, []seedRun{{"q\"\\", 1, ""}, {"n\n\x00<>&\u2028😀", 2, ""}}, []string{"n\n\x00<>&\u2028😀"}, []string{"q\"\\"}, 1, "s1",
			[]seedStatus{{"c\"\\\t\u2029", record.CommitStatusFailure, 1e9, ""}}).store().push("h2", "h1", "a", false).store())
	// The two histories that made the CI judgement depend on where a push fell before #6418: a
	// settlement delivered again after a renumbered one (redundantSettlement), and a reopen that
	// names no head where a push names none either (Reopen).
	gen5 := []seedRun{{"A", 1, ""}}
	gen3 := []seedRun{{"A", 1, ""}, {"B", 1, ""}}
	add("redelivery-push-first", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).sync("h2", "h1", "a", 2e9, 0).
		settle(cur, all, gen5, nil, nil, 5, "s3", nil).settle(cur, all, gen3, nil, nil, 3, "s1", nil).redeliverSettle(0))
	add("redelivery-push-last", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 0).
		settle(cur, all, gen5, nil, nil, 5, "s3", nil).settle(cur, all, gen3, nil, nil, 3, "s1", nil).redeliverSettle(0).
		push("h2", "h1", "a", false))
	add("renumbered", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 0).settle(cur, all, gen5, nil, nil, 5, "s3", nil).
		renumber(0, "B", 2).redeliverSettle(0).push("h2", "h1", "a", false).renumber(0, "C", 1))
	add("empty-reopen-push-first", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).close("h2", 0).
		push("", "h2", "a", false).reopen("", 0))
	add("empty-reopen-push-last", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).close("h2", 0).
		reopen("", 0).push("", "h2", "a", false))
	// Late synchronizes naming the moves they skipped (NameMove, gapPath's timed branch).
	add("named-gap", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 3e9, 0).sync("h2", "h1", "a", 2e9, 0).push("h4", "h3", "a", false).sync("h4", "h3", "a", 3e9, 0))
	add("named-gap-zero", newSeed(0, "h1", 0).push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 0, 0).sync("h2", "h1", "a", 0, 0).sync("h3", "h2", "b", 0, 0))
	// A branch returning to a commit, a loop, a deletion, a push that names no before.
	add("return-loop", newSeed(0, "h1", 0).sync("h2", "h1", "a", 1e9, 0).sync("h3", "h2", "a", 2e9, 0).sync("h2", "h3", "a", 3e9, 0).
		push("h2", "h1", "a", false).push("h3", "h2", "a", false).push("h2", "h3", "a", false).
		push(record.NoCommit, "h2", "a", false).push("h4", "", "b", true).sync("h4", "", "", 4e9, 0))
	// Settlements: stale, statuses only, mixed, of another head, remembered after a move back.
	add("settlements", newSeed(0, "h1", 1e9).
		settle(cur, all, []seedRun{{"A", 2, ""}, {"B", 1, ""}}, []string{"A"}, nil, 2, "s2", []seedStatus{{"x", record.CommitStatusSuccess, 2e9, ""}}).
		settle(cur, all, []seedRun{{"A", 1, ""}}, nil, nil, 1, "s1", []seedStatus{{"x", record.CommitStatusFailure, 3e9, ""}}).
		settle(cur, all, []seedRun{{"A", 3, ""}, {"B", 1, ""}}, nil, []string{"B"}, 1, "s1", nil).
		settle("h2", none, nil, []string{"C"}, nil, 4, "s0", nil).
		sync("h2", "h1", "a", 2e9, 0).settle(cur, all, red, nil, nil, 1, "s0", nil).
		sync("h1", "h2", "a", 3e9, 0).redeliverSettle(1).redeliverSettle(0).
		settle(cur, all, []seedRun{{"A", 3, ""}, {"B", 1, ""}}, nil, []string{"B"}, 1, "s2", nil))
	// Bounds: more than maxWaitingPushes pairs, more than maxCopies copies (maxRepeats), more
	// than maxSettledHeads heads, more than maxRunSteps steps in one run, more than maxMoves moves.
	waiting := newSeed(0, "h0", 0)
	for i := range 19 {
		waiting.push(fmt.Sprintf("h%d", 1+(i%19)), fmt.Sprintf("h%d", 1+((i+5)%19)), "a", false)
	}
	add("bound-waiting", waiting)
	copies := newSeed(0, "h0", 0)
	for range 19 {
		copies.push("h2", "h1", "a", false)
	}
	copies.sync("h1", "h0", "a", 1e9, 0).push("h1", "h0", "a", false).sync("h2", "h1", "a", 2e9, 0)
	for range 19 {
		copies.redeliverPush(0)
	}
	add("bound-copies", copies)
	heads := newSeed(0, "h0", 0)
	for i := 1; i < 20; i++ {
		heads.close(fmt.Sprintf("h%d", i), 0).settle(cur, all, []seedRun{{"A", int64(1 + i%6), ""}}, nil, nil, 1, "s1", nil)
	}
	heads.close("h1", 0).settle(cur, all, red, nil, nil, 1, "s1", nil)
	add("bound-settled", heads)
	steps := newSeed(0, "h0", 0).sync("h1", "h0", "a", 1e9, 0)
	for i := range 40 {
		steps.settle(cur, all, []seedRun{{"A", int64(1 + i%6), ""}}, nil, nil, int64(i%6), "s1", nil).close(fmt.Sprintf("h%d", 2+i%17), 0)
	}
	steps.push("h1", "h0", "a", false)
	add("bound-run", steps)
	// A walk over the twenty heads that makes 45 distinct moves, each by its push first.
	moves := newSeed(0, "h0", 0)
	made, at := map[[2]int]bool{}, 0
	for i := range 45 {
		next := (i * 7) % 20
		for next == at || made[[2]int{at, next}] {
			next = (next + 1) % 20
		}
		made[[2]int{at, next}] = true
		a, b := fmt.Sprintf("h%d", at), fmt.Sprintf("h%d", next)
		moves.push(b, a, "a", false).sync(b, a, "a", 0, 0)
		at = next
	}
	add("bound-moves", moves)
	// A synchronize that names its before and no sender (beforeChain, oldestOfEachMove), taking
	// the oldest repeat of a move the branch made twice.
	add("before-no-sender", newSeed(0, "h1", 0).push("h2", "h1", "a", false).sync("h2", "h1", "a", 1e9, 0).
		push("h1", "h2", "a", false).sync("h1", "h2", "a", 2e9, 0).push("h2", "h1", "b", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "", 3e9, 0).sync("h4", "h3", "", 4e9, 0).push("h4", "h3", "a", false))
	// A move's repeats past maxRepeats while a run is open (withoutCopies in ApplyPushDropping),
	// and a move made again whose earlier record queued repeats (withoutCopies in madeMoves).
	repeats := newSeed(0, "h0", 0).push("h1", "h0", "a", false).sync("h1", "h0", "a", 1e9, 0)
	for range 18 {
		repeats.push("h2", "h1", "a", false)
	}
	repeats.sync("h2", "h1", "a", 2e9, 0).sync("h3", "h2", "a", 3e9, 0)
	for range 3 {
		repeats.redeliverPush(1)
	}
	repeats.push("h3", "h2", "a", false).push("h1", "h2", "b", false).sync("h1", "h2", "b", 4e9, 0).sync("h2", "h1", "a", 5e9, 0)
	add("repeats-in-run", repeats)
	// The same late synchronize delivered twice (namedAlready, sameName), and three skipped moves
	// whose late synchronizes arrive out of order, two of them in one GitHub second (gapPath's
	// tied orders), and a synchronize whose Since puts the named moves outside its window.
	add("named-again", newSeed(0, "h1", 0).push("h2", "h1", "a", false).sync("h3", "h2", "b", 3e9, 0).
		sync("h2", "h1", "a", 2e9, 0).sync("h2", "h1", "a", 2e9, 0).push("h3", "h2", "b", false))
	add("gap-ties", newSeed(0, "h1", 0).sync("h4", "h3", "b", 5e9, 3e9).sync("h3", "h2", "b", 3e9, 0).
		sync("h2", "h1", "a", 3e9, 0).push("h3", "h2", "b", false).push("h2", "h1", "a", false).push("h4", "h3", "b", false).
		sync("h5", "h4", "c", 6e9, 5e9).push("h5", "h4", "c", false))
	// GitHub's verdict kept across a replay that stays at the head, and put back from the anchor.
	add("verdict-replay", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 0).read(record.MergeabilityMergeable, record.MergeStateBlocked, 3e9).
		push("h2", "h1", "a", false).sync("h3", "h2", "a", 4e9, 0).read(record.MergeabilityConflicting, record.MergeStateDirty, 5e9).
		push("h3", "h2", "a", false))
	// A push on its way from the head (CodeOnItsWay, ApprovalStands, ApprovalSetAside).
	add("code-on-its-way", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).push("h9", "", "b", false).sync("h2", "h1", "a", 2e9, 0).
		push(record.NoCommit, "h2", "a", false).push("h3", "h2", "a", true))
	return seeds
}

// TestTheCommittedSeedsAreCopySeeds holds testdata/fuzz/FuzzClassifyCopy to copySeeds, file for
// file, so the corpus FuzzClassifyCopy runs is the one this file describes. With
// CLASSIFY_WRITE_SEEDS=1 it writes the corpus instead.
func TestTheCommittedSeedsAreCopySeeds(t *testing.T) {
	dir := filepath.Join("testdata", "fuzz", "FuzzClassifyCopy")
	seeds := copySeeds()
	if os.Getenv("CLASSIFY_WRITE_SEEDS") == "1" {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, b := range seeds {
			if err := os.WriteFile(filepath.Join(dir, name), seedFile(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(seeds) {
		t.Errorf("%s holds %d files and copySeeds %d; run this test with CLASSIFY_WRITE_SEEDS=1 to write the corpus", dir, len(entries), len(seeds))
	}
	for name, b := range seeds {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, seedFile(b)) {
			t.Errorf("%s/%s is not copySeeds' %q (%v); run this test with CLASSIFY_WRITE_SEEDS=1 to write the corpus", dir, name, name, err)
		}
	}
}

func seedFile(b []byte) []byte { return []byte(fmt.Sprintf("go test fuzz v1\n[]byte(%q)\n", b)) }
