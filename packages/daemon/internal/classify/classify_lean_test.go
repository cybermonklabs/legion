package classify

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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/leanwire"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const classifyModelBuildPath = "lean/.lake/build/bin/classify-model"

const skipNoClassifyModel = "CLASSIFY_MODEL names no built classify-model, and this build links no copy (build tag leanlink); lake build in lean/ writes the program to " + classifyModelBuildPath

var classifyCopy = leanwire.NewCopy("CLASSIFY_MODEL")

var leanlinkWithoutCgo bool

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

type clockWire struct {
	ids  map[*time.Location]string
	locs map[string]*time.Location
}

func (c *clockWire) toWTime(t time.Time) wTime {
	w := wTime{sec: t.Unix(), nsec: int64(t.Nanosecond())}
	loc := t.Location()
	switch loc {
	case time.UTC:
	case time.Local:
		w.loc = "Local"
	default:
		id, ok := c.ids[loc]
		if !ok {
			if c.ids == nil {
				c.ids, c.locs = make(map[*time.Location]string), make(map[string]*time.Location)
			}
			id = strconv.Itoa(len(c.ids))
			c.ids[loc], c.locs[id] = id, loc
		}
		w.loc = id
	}
	return w
}

func (c *clockWire) fromWTime(w wTime) time.Time {
	t := time.Unix(w.sec, w.nsec)
	switch w.loc {
	case "":
		return t.UTC()
	case "Local":
		return t
	}
	if loc := c.locs[w.loc]; loc != nil {
		return t.In(loc)
	}
	panic(fmt.Sprintf("the copy answered a time in unknown location %q", w.loc))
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
	Name             string      `json:"name"`
	ID               int64       `json:"id"`
	Head             string      `json:"head"`
	Conclusion       string      `json:"conclusion"`
	GitHubConclusion string      `json:"githubConclusion"`
	AppID            int64       `json:"appId"`
	Verdict          wRunVerdict `json:"verdict"`
}

type wRunVerdict struct {
	ID               int64  `json:"id"`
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
	Concluded  []wRun    `json:"concluded"`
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
	MergeReadFence wTime         `json:"mergeReadFence"`
	State          string        `json:"state"`
	Repo           string        `json:"repo"`
	Number         int           `json:"number"`
	Base           string        `json:"base"`
	Task           string        `json:"task"`
	ForwardRead    *wForwardRead `json:"forwardRead"`
}

type wForwardRead struct {
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	Head       string `json:"head"`
	Task       string `json:"task"`
	From       string `json:"from"`
	Clean      bool   `json:"clean"`
	HasAnswer  bool   `json:"hasAnswer"`
	Carry      bool   `json:"carry"`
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

func (c *clockWire) toWNamed(n record.Named) wNamed {
	return wNamed{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: c.toWTime(n.At)}
}

func (c *clockWire) fromWNamed(n wNamed) record.Named {
	return record.Named{Before: n.Before, SHA: n.SHA, Sender: n.Sender, At: c.fromWTime(n.At)}
}

func toWRun(r record.AttemptRun) wRun {
	return wRun{Name: r.Name, ID: r.ID, Head: r.Head, Conclusion: string(r.Conclusion), GitHubConclusion: r.GitHubConclusion, AppID: r.AppID,
		Verdict: wRunVerdict{ID: r.Verdict.ID, Conclusion: string(r.Verdict.Conclusion), GitHubConclusion: r.Verdict.GitHubConclusion}}
}

func fromWRun(r wRun) record.AttemptRun {
	return record.AttemptRun{Name: r.Name, ID: r.ID, Head: r.Head, Conclusion: record.RunConclusion(r.Conclusion), GitHubConclusion: r.GitHubConclusion, AppID: r.AppID,
		Verdict: record.RunVerdict{ID: r.Verdict.ID, Conclusion: record.RunConclusion(r.Verdict.Conclusion), GitHubConclusion: r.Verdict.GitHubConclusion}}
}

func (c *clockWire) toWStatus(s record.CommitStatus) wStatus {
	return wStatus{Context: s.Context, State: string(s.State), CreatedAt: c.toWTime(s.CreatedAt), Head: s.Head}
}

func (c *clockWire) fromWStatus(s wStatus) record.CommitStatus {
	return record.CommitStatus{Context: s.Context, State: record.CommitStatusState(s.State), CreatedAt: c.fromWTime(s.CreatedAt), Head: s.Head}
}

func (c *clockWire) toWSettlement(s record.Settlement) wSettlement {
	return wSettlement{Head: s.Head, CheckRuns: slice(s.CheckRuns, toWRun), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: clone(s.Failing), Cancelled: clone(s.Cancelled), Concluded: slice(s.Concluded, toWRun), Statuses: slice(s.Statuses, c.toWStatus)}
}

func (c *clockWire) fromWSettlement(s wSettlement) record.Settlement {
	return record.Settlement{Head: s.Head, CheckRuns: slice(s.CheckRuns, fromWRun), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: clone(s.Failing), Cancelled: clone(s.Cancelled), Concluded: slice(s.Concluded, fromWRun), Statuses: slice(s.Statuses, c.fromWStatus)}
}

func (c *clockWire) toWVerdictOf(mergeability record.Mergeability, state record.MergeState, readAt time.Time, reviews *int, checks record.HeadChecks,
	nulls int, nullSince, evidence time.Time) wVerdict {
	return wVerdict{Mergeability: string(mergeability), MergeState: string(state), StateReadAt: c.toWTime(readAt),
		ReviewsRequested: ptr(reviews, func(n int) int64 { return int64(n) }), HeadChecks: string(checks),
		NullMergeableReads: int64(nulls), NullMergeableSince: c.toWTime(nullSince), EvidenceReadAt: c.toWTime(evidence)}
}

func fromWReviews(n *int64) *int { return ptr(n, func(v int64) int { return int(v) }) }

func (c *clockWire) toWJudgement(j record.Judgement) wJudgement {
	return wJudgement{HeadSHA: j.HeadSHA,
		wFence: wFence{CheckedHead: j.CheckedHead, Failing: clone(j.Failing), Cancelled: clone(j.Cancelled),
			CheckRuns: slice(j.CheckRuns, toWRun), Generation: j.Generation, Snapshot: j.Snapshot, Statuses: slice(j.Statuses, c.toWStatus)},
		Moves: slice(j.Moves, toWMove),
		wVerdict: c.toWVerdictOf(j.Mergeability, j.MergeState, j.StateReadAt, j.ReviewsRequested, j.HeadChecks, j.NullMergeableReads,
			j.NullMergeableSince, j.EvidenceReadAt)}
}

func (c *clockWire) fromWJudgement(w wJudgement) record.Judgement {
	return record.Judgement{HeadSHA: w.HeadSHA, CheckedHead: w.CheckedHead, Failing: clone(w.Failing),
		Cancelled: clone(w.Cancelled), CheckRuns: slice(w.CheckRuns, fromWRun), Generation: w.Generation,
		Snapshot: w.Snapshot, Statuses: slice(w.Statuses, c.fromWStatus), Moves: slice(w.Moves, fromWMove),
		Mergeability: record.Mergeability(w.Mergeability), MergeState: record.MergeState(w.MergeState), StateReadAt: c.fromWTime(w.StateReadAt),
		ReviewsRequested: fromWReviews(w.ReviewsRequested), HeadChecks: record.HeadChecks(w.HeadChecks),
		NullMergeableReads: int(w.NullMergeableReads), NullMergeableSince: c.fromWTime(w.NullMergeableSince), EvidenceReadAt: c.fromWTime(w.EvidenceReadAt)}
}

func (c *clockWire) toWStep(s record.RunStep) wStep {
	return wStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: c.toWTime(s.SyncedAt), Settlement: ptr(s.Settlement, c.toWSettlement),
		Reopened: s.Reopened}
}

func (c *clockWire) fromWStep(s wStep) record.RunStep {
	return record.RunStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: c.fromWTime(s.SyncedAt),
		Settlement: ptr(s.Settlement, c.fromWSettlement), Reopened: s.Reopened}
}

func (c *clockWire) toWHeadRun(r record.HeadRun) wHeadRun {
	return wHeadRun{Anchor: c.toWJudgement(r.Anchor), Pushes: slice(r.Pushes, toWPush), Names: slice(r.Names, c.toWNamed),
		Since: c.toWTime(r.Since), Settled: slice(r.Settled, c.toWSettlement), Steps: slice(r.Steps, c.toWStep)}
}

func (c *clockWire) fromWHeadRun(w wHeadRun) record.HeadRun {
	return record.HeadRun{Anchor: c.fromWJudgement(w.Anchor), Pushes: slice(w.Pushes, fromWPush), Names: slice(w.Names, c.fromWNamed),
		Since: c.fromWTime(w.Since), Settled: slice(w.Settled, c.fromWSettlement), Steps: slice(w.Steps, c.fromWStep)}
}

func (c *clockWire) toWFence(pr record.PullRequest) wFence {
	return wFence{CheckedHead: pr.CheckedHead, Failing: clone(pr.Failing), Cancelled: clone(pr.Cancelled),
		CheckRuns: slice(pr.CheckRuns, toWRun), Generation: pr.Generation, Snapshot: pr.Snapshot, Statuses: slice(pr.Statuses, c.toWStatus)}
}

func (c *clockWire) toWCI(pr record.PullRequest) wCI {
	return wCI{HeadSHA: pr.HeadSHA, wFence: c.toWFence(pr), SettledHeads: slice(pr.SettledHeads, c.toWSettlement)}
}

func (c *clockWire) toWPR(pr record.PullRequest) wPR {
	return wPR{HeadSHA: pr.HeadSHA, HeadUpdatedAt: c.toWTime(pr.HeadUpdatedAt), wFence: c.toWFence(pr),
		SettledHeads: slice(pr.SettledHeads, c.toWSettlement), Pushes: slice(pr.Pushes, toWPush), Moves: slice(pr.Moves, toWMove),
		Run: ptr(pr.Run, c.toWHeadRun),
		wVerdict: c.toWVerdictOf(pr.Mergeability, pr.MergeState, pr.StateReadAt, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads,
			pr.NullMergeableSince, pr.EvidenceReadAt),
		MergeReadFence: c.toWTime(pr.MergeReadFence), State: string(pr.State),
		Repo: pr.Repo, Number: pr.Number, Base: pr.Base, Task: pr.Task,
		ForwardRead: ptr(pr.ForwardRead, func(read record.ForwardRead) wForwardRead {
			return wForwardRead{Repo: read.Repo, Number: read.Number, BaseBranch: read.BaseBranch, Head: read.Head,
				Task: read.Task, From: read.From, Clean: read.Clean, HasAnswer: read.Answer != nil, Carry: read.Carry}
		})}
}

func toWPR(pr record.PullRequest) wPR { return (&clockWire{}).toWPR(pr) }

func (c *clockWire) fromWPR(w wPR, base record.PullRequest) record.PullRequest {
	pr := base
	pr.HeadSHA, pr.HeadUpdatedAt = w.HeadSHA, c.fromWTime(w.HeadUpdatedAt)
	pr.CheckedHead, pr.Failing, pr.Cancelled = w.CheckedHead, clone(w.Failing), clone(w.Cancelled)
	pr.CheckRuns, pr.Generation, pr.Snapshot, pr.Statuses = slice(w.CheckRuns, fromWRun), w.Generation, w.Snapshot, slice(w.Statuses, c.fromWStatus)
	pr.SettledHeads, pr.Pushes, pr.Moves = slice(w.SettledHeads, c.fromWSettlement), slice(w.Pushes, fromWPush), slice(w.Moves, fromWMove)
	pr.Run = ptr(w.Run, c.fromWHeadRun)
	pr.Mergeability, pr.MergeState, pr.StateReadAt = record.Mergeability(w.Mergeability), record.MergeState(w.MergeState), c.fromWTime(w.StateReadAt)
	pr.ReviewsRequested, pr.HeadChecks = fromWReviews(w.ReviewsRequested), record.HeadChecks(w.HeadChecks)
	pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt = int(w.NullMergeableReads), c.fromWTime(w.NullMergeableSince), c.fromWTime(w.EvidenceReadAt)
	pr.MergeReadFence, pr.State = c.fromWTime(w.MergeReadFence), record.PullRequestState(w.State)
	return pr
}

func outsideTheFold(pr record.PullRequest) record.PullRequest {
	return (&clockWire{}).fromWPR(wPR{}, pr)
}

func outsideTheCI(pr record.PullRequest) record.PullRequest {
	pr.HeadSHA, pr.CheckedHead, pr.Failing, pr.Cancelled, pr.CheckRuns = "", "", nil, nil, nil
	pr.Generation, pr.Snapshot, pr.Statuses, pr.SettledHeads = 0, "", nil, nil
	return pr
}

type copyFact struct {
	kind       string
	push       record.ClassifiedPush
	head       string
	before     string
	sender     string
	at         time.Time
	since      time.Time
	settlement SettlementCandidate
	verdict    record.PullRequest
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
		return fmt.Sprintf("settle %s g%d %s runs=%s%v concluded=%d%s failing=%s cancelled=%s statuses=%d%s", c.Head, c.Generation, c.Snapshot,
			nilText(c.CheckRuns == nil), runs, len(c.Concluded), nilText(c.Concluded == nil),
			listText(c.Failing), listText(c.Cancelled), len(c.Statuses), nilText(c.Statuses == nil))
	case "read":
		return fmt.Sprintf("read %q %q at %s", f.verdict.Mergeability, f.verdict.MergeState, clockText(f.verdict.StateReadAt))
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

func (c *clockWire) wire(f copyFact) wInput {
	in := wInput{Kind: f.kind, Head: f.head, Before: f.before, Sender: f.sender, At: c.toWTime(f.at)}
	switch f.kind {
	case "push":
		p := toWPush(f.push)
		in.Push = &p
	case "settle":
		s := c.toWSettlement(record.Settlement(f.settlement))
		in.Settlement = &s
	case "read":
		v := f.verdict
		w := c.toWVerdictOf(v.Mergeability, v.MergeState, v.StateReadAt, v.ReviewsRequested, v.HeadChecks, v.NullMergeableReads,
			v.NullMergeableSince, v.EvidenceReadAt)
		in.Verdict = &w
	}
	return in
}

type wFactCall struct {
	Fn     string   `json:"fn"`
	PR     wPR      `json:"pr"`
	Input  wInput   `json:"input"`
	Heads  []string `json:"heads"`
	Clocks []wTime  `json:"clocks"`
	Since  wTime    `json:"since"`
}

func (c *clockWire) factCall(pr wPR, f copyFact, heads []string, clocks []wTime) wFactCall {
	return wFactCall{Fn: "fact", PR: pr, Input: c.wire(f), Heads: heads, Clocks: clocks, Since: c.toWTime(f.since)}
}

type callLine struct {
	Calls []wFactCall `json:"calls"`
}

type (
	pushCalls struct {
		Dropped wDropped `json:"dropped"`
	}
	syncCalls struct {
		Late            bool  `json:"late"`
		NeedsHeadRead   bool  `json:"needsHeadRead"`
		MovesBy         bool  `json:"movesBy"`
		Latest          wTime `json:"latest"`
		AdvanceSince    wPR   `json:"advanceSince"`
		NameMove        wPR   `json:"nameMove"`
		KeptOriginalRun bool  `json:"keptOriginalRun"`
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

type factAnswer struct {
	After            wPR         `json:"after"`
	Calls            any         `json:"calls"`
	JudgementChanged bool        `json:"judgementChanged"`
	Predicates       wPredicates `json:"predicates"`
}

func (wire *clockWire) goFact(t testing.TB, pr record.PullRequest, f copyFact) (record.PullRequest, any, []record.PullRequest) {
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
		needsHeadRead := SynchronizeNeedsHeadRead(pr, named)
		if late {
			after = NameMove(pr, named)
		} else if !needsHeadRead || !f.at.Equal(pr.HeadUpdatedAt) {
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
		calls = syncCalls{Late: late, NeedsHeadRead: needsHeadRead, MovesBy: MovesBy(pr, f.head), Latest: wire.toWTime(LatestClock(pr.HeadUpdatedAt, f.at)),
			AdvanceSince: wire.toWPR(advanced), NameMove: wire.toWPR(moved), KeptOriginalRun: moved.Run == pr.Run}
	case "close":
		late := LateLifecycle(f.at, pr.HeadUpdatedAt)
		calls = closeCalls{Late: late, Repeated: RepeatedClose(pr, f.at), Latest: wire.toWTime(LatestClock(pr.HeadUpdatedAt, f.at))}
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
			SettlementFor: ciAnswer{wire.toWCI(stood), stands}, ApplySettlement: ciAnswer{wire.toWCI(applied), ok}, Changed: changed}
	case "reopen":
		late := LateLifecycle(f.at, pr.HeadUpdatedAt)
		carried := Reopen(pr, f.head)
		records = append(records, carried)
		calls = reopenCalls{Late: late, Reopen: wire.toWPR(carried), Latest: wire.toWTime(LatestClock(pr.HeadUpdatedAt, f.at))}
		if !late && !(pr.State == record.PullRequestOpen && !f.at.After(pr.HeadUpdatedAt)) {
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

const copyDeadline = 2 * time.Minute

type copyHistory struct {
	start  record.PullRequest
	facts  []copyFact
	heads  []string
	clocks []time.Time
	check  func(testing.TB, record.PullRequest)
}

func (h copyHistory) probes() ([]string, []time.Time) {
	heads := append([]string{"", copyDeleteSHA1, copyDeleteSHA256, "never"}, h.start.HeadSHA)
	clocks := []time.Time{{}, h.start.HeadUpdatedAt}
	if h.start.ForwardRead != nil {
		heads = append(heads, h.start.ForwardRead.From)
	}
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

func compareHistory(t testing.TB, h copyHistory, seen *coverage) int {
	t.Helper()
	type goStep struct {
		fact          copyFact
		index         int
		before, after record.PullRequest
		answer        []byte
	}
	heads, clocks := h.probes()
	var wire clockWire
	var steps []goStep
	var calls []wFactCall
	watchdog := time.AfterFunc(copyDeadline, func() {
		panic(fmt.Sprintf("the Go fold did not end one history of %d facts within %v: a fault that loops", len(h.facts), copyDeadline))
	})
	defer watchdog.Stop()
	pr := h.start
	for index, f := range h.facts {
		if f.kind == "store" {
			if seen != nil {
				seen.add("the store's round trip")
			}
			fence, task := pr.MergeReadFence, pr.Task
			pr = stored(t, pr)
			pr.Task = task
			if !fence.IsZero() {
				pr.MergeReadFence = fence.Truncate(time.Microsecond).In(time.Local)
			}
			continue
		}
		beforeWire := wire.toWPR(pr)
		outsideBefore := outsideTheFold(pr)
		outsideJSON := mustJSON(outsideBefore)
		after, goCalls, records := wire.goFact(t, pr, f)
		answer, err := json.Marshal(factAnswer{After: wire.toWPR(after), Calls: goCalls,
			JudgementChanged: JudgementChanged(pr, after), Predicates: goPredicates(after, heads, clocks)})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			outside := outsideTheFold(r)
			if !reflect.DeepEqual(outside, outsideBefore) || mustJSON(outside) != outsideJSON {
				t.Fatalf("the fold changed a field outside it on %v: before %s, after %s", f, outsideJSON, mustJSON(outside))
			}
		}
		steps = append(steps, goStep{fact: f, index: index, before: pr, after: after, answer: answer})
		calls = append(calls, wire.factCall(beforeWire, f, heads, slice(clocks, wire.toWTime)))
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
		leanAfter := wire.fromWPR(answer.After, s.before)
		where := ""
		if !reflect.DeepEqual(leanAfter, s.after) {
			where = "the record after it: " + firstDifference(wire.toWPR(s.after), wire.toWPR(leanAfter))
			if where == "the record after it: " {
				where = fmt.Sprintf("the record after it, outside the wire: go %#v, lean %#v", s.after, leanAfter)
			}
		} else if !bytes.Equal(bytes.TrimSpace(s.answer), bytes.TrimSpace(lean.Answers[i])) {
			where = firstDifference(json.RawMessage(s.answer), lean.Answers[i])
		}
		if where != "" {
			t.Fatalf("Go and the Lean copy differ at fact %d of %d, %v, on %s\nthe facts before it:\n%s\nthe record before it: %s",
				i, len(steps), s.fact, where, historyText(h.facts[:s.index]), mustJSON(wire.toWPR(s.before)))
		}
	}
	if h.check != nil {
		h.check(t, pr)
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

func firstDifference(goValue, leanValue any) string {
	return differenceAt(jsonValue(goValue), jsonValue(leanValue), "")
}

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
			if r.AppID != 0 {
				c.add("a run with a GitHub App ID")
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
		noteList(c, "concluded", s.Concluded)
		if len(s.Concluded) != 0 {
			c.add("an older concluded run")
		}
		for _, r := range after.CheckRuns {
			if r.Verdict.ID != 0 {
				c.add("a kept run verdict")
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
		if commitid.Zero(f.push.SHA) {
			c.add("a deletion push")
			if len(f.push.SHA) == len(copyDeleteSHA256) {
				c.add("a SHA-256 deletion push")
			}
		}
	case "sync":
		named := record.Named{Before: f.before, SHA: f.head, Sender: f.sender, At: f.at}
		if SynchronizeNeedsHeadRead(pr, named) {
			if f.at.Equal(pr.HeadUpdatedAt) {
				c.add("an ambiguous sync at the record's clock")
			} else {
				c.add("an ambiguous sync newer than the record's clock")
			}
		}
	}
	if !pr.MergeReadFence.IsZero() {
		c.add("a record with a merge-read fence")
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

func noteList[T any](c *coverage, name string, s []T) {
	switch {
	case s == nil:
		c.add("a record's nil list: " + name)
	case len(s) == 0:
		c.add("a record's empty list: " + name)
	}
}

var copyCoverageRequired = []string{
	"fact push", "fact sync", "fact close", "fact settle", "fact reopen", "fact read", "the store's round trip",
	"a skipped run", "a cancelled run", "a commit status", "a nil list: check runs", "a nil list: failing",
	"a nil list: cancelled", "a nil list: statuses", "a CI result that arrives again", "a generation that restarts lower",
	"a head run opened", "a run whose report names another commit", "a list that names a check twice",
	"a check name JSON escapes", "a run with a GitHub App ID", "an older concluded run", "a kept run verdict",
	"a record's nil list: concluded", "a record's empty list: concluded", "a SHA-256 deletion push",
	"an ambiguous sync at the record's clock", "an ambiguous sync newer than the record's clock", "a record with a merge-read fence",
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

const copyDeleteSHA1 = "0000000000000000000000000000000000000000"
const copyDeleteSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"

var (
	copyHeads = []string{"h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3",
		"h6", "h7", "h8", "h9", "h10", "h11", "h12", "h13", "h14", "h15", "h16", "h17", "h18", "h19", copyDeleteSHA1, ""}
	copyPushSHAs  = slices.Concat(copyHeads, []string{copyDeleteSHA256})
	copyBefores   = slices.Concat(copyHeads, []string{"", "", "", ""})
	copySenders   = []string{"", "a", "b", "c", "a", "b"}
	copyClocks    = []int64{0, 1e9, 2e9, 3e9, 4e9, 5e9, 6e9, 7e9, 8e9, 9e9, 10e9, 11e9, 12e9, 3e9 + 1, 5e9 + 1, 0, 2e9 + 5e8, clockEpoch, clockBeforeEpoch}
	copyNames     = []string{"A", "B", "C", "D", "agg", "é", "q\"\\", "n\n<>&\u2028😀"}
	copyIDs       = []int64{1, 2, 3, 4, 5, 6, 1, 2, 0, math.MaxInt64}
	copyGens      = []int64{0, 1, 2, 3, 4, 5, 1, 2, -1, math.MaxInt64}
	copyConcl     = []record.RunConclusion{"", "", "", record.RunSkipped, record.RunSucceeded, record.RunFailed}
	copyGitHub    = []string{"", "success", "skipped", "neutral", "cancelled"}
	copySnaps     = []string{"s0", "s1", "s2", "s3"}
	copyContext   = []string{"x", "y", "z", "c\"\\\t\u2029"}
	copyRunHeads  = []string{"", "", "", "h1", "h2", "h9"}
	copyStates    = []record.CommitStatusState{record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError}
	copyCreated   = []int64{1e9, 2e9, 3e9, 4e9, 2e9 + 1, 3e9 + 1, 0, 5e9}
	copyMerge     = []record.Mergeability{"", record.MergeabilityMergeable, record.MergeabilityConflicting, record.MergeabilityUnknown}
	copyMState    = []record.MergeState{"", record.MergeStateClean, record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateUnstable}
	copyChecks    = []record.HeadChecks{"", record.HeadChecksRunning, record.HeadChecksConcluded}
	copyApps      = []int64{0, 1, 13, math.MaxInt64}
	copyRunGitHub = []string{"", "success", "failure", "cancelled", "skipped", "neutral"}
	copyBase      = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	maxCopyFacts  = 200
)

const (
	maxSeedRuns     = 4
	maxSeedStatuses = 3
)

const extendedHistory = 0x80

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
	b        []byte
	i        int
	extended bool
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

func (s *byteSrc) head(pool []string, current string) string {
	b := s.u8()
	if b&0x80 != 0 {
		return current
	}
	return pool[int(b)%len(pool)]
}

func (s *byteSrc) clock() time.Time { return clockAt(pick(s, copyClocks)) }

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

func reshaped(names []string, twice, reverse bool) []string {
	if twice && len(names) > 0 {
		names = append(names, names[0])
	}
	if reverse {
		slices.Reverse(names)
	}
	return names
}

func (s *byteSrc) candidate(current string, prev []SettlementCandidate) SettlementCandidate {
	mode := s.u8()
	if mode&0x80 != 0 && len(prev) > 0 {
		return prev[int(mode&0x3f)%len(prev)]
	}
	c := SettlementCandidate{Head: s.head(copyHeads, current)}
	if n := int(s.u8() % (maxSeedRuns + 1)); n > 0 || mode&0x01 != 0 {
		c.CheckRuns = []record.AttemptRun{}
		for range n {
			c.CheckRuns = append(c.CheckRuns, s.run())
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
	if s.extended {
		n := s.u8()
		if n != 0 {
			c.Concluded = []record.AttemptRun{}
			for range int(n&0x7f) % (maxSeedRuns + 1) {
				c.Concluded = append(c.Concluded, s.run())
			}
		}
	}
	return c
}

func (s *byteSrc) run() record.AttemptRun {
	github := copyGitHub
	if s.extended {
		github = copyRunGitHub
	}
	r := record.AttemptRun{Name: pick(s, copyNames), ID: pick(s, copyIDs), Conclusion: pick(s, copyConcl),
		GitHubConclusion: pick(s, github), Head: pick(s, copyRunHeads)}
	if s.extended {
		r.AppID = pick(s, copyApps)
	}
	return r
}

func (s *byteSrc) renumbered(prev []SettlementCandidate) (SettlementCandidate, bool) {
	i := int(s.u8())
	extra, lower := pick(s, copyNames), int64(1+s.u8()%3)
	if len(prev) == 0 {
		return SettlementCandidate{}, false
	}
	c := prev[i%len(prev)]
	c.CheckRuns = append(clone(c.CheckRuns), record.AttemptRun{Name: extra, ID: 1})
	c.Generation = max(-1, c.Generation-lower)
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

func openedAs(pr record.PullRequest) record.PullRequest {
	pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.State = "LEGION-1", "o/r", 7, "b", "main", record.PullRequestOpen
	pr.BaseMoved, pr.ConflictingHead, pr.MergeSHA = "b0", "h9", "m0"
	pr.Task, pr.Linked, pr.Draft = "main-task", true, true
	pr.DraftAt, pr.DraftChangedAt = copyBase.Add(-2*time.Hour), copyBase.Add(-time.Hour)
	pr.MergedAt, pr.MergedAsOwn = copyBase.Add(-time.Minute), true
	pr.DismissedReviewIDs = []int64{45}
	pr.ReviewApplied, pr.ReviewAppliedHead = record.ReviewOrder{ID: 40, SubmittedAt: copyBase.Add(-time.Hour)}, "h0"
	pr.ReviewFences = map[string]record.ReviewOrder{"h0": pr.ReviewApplied}
	pr.ReviewDecision = &record.ReviewDecision{State: "approved", Head: "h0"}
	pr.DirectReview = &record.DirectReview{Head: "h0", Order: pr.ReviewApplied, Decision: pr.ReviewDecision}
	pr.ForwardRead = &record.ForwardRead{Clean: true}
	pr.ReviewSeen = record.ReviewOrder{ID: 41, SubmittedAt: copyBase.Add(-time.Hour)}
	pr.ConflictRead = &record.ConflictRead{Head: "h9", Base: "main", At: copyBase.Add(-2 * time.Hour)}
	pr.ConflictNotice = &record.ConflictNoticeState{Head: "h9", Generation: 2, Phase: phase.Reviewing, Delivered: true}
	return pr
}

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

func decodeHistory(data []byte) copyHistory {
	s := &byteSrc{b: data}
	kind := s.u8()
	s.extended = kind&extendedHistory != 0
	head := pick(s, copyHeads)
	h := copyHistory{start: startRecord(kind, head, s.clock())}
	pushSHAs := copyHeads
	if s.extended {
		pushSHAs = copyPushSHAs
		h.start.MergeReadFence = s.clock()
	}
	current := h.start.HeadSHA
	var pushes []record.ClassifiedPush
	var cands []SettlementCandidate
	for !s.done() && len(h.facts) < maxCopyFacts {
		var f copyFact
		switch op := s.u8() % 20; {
		case op <= 3:
			f = copyFact{kind: "push", push: record.ClassifiedPush{SHA: pick(s, pushSHAs)}}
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
		current = headAfter(current, f)
	}
	return h
}

func headAfter(current string, f copyFact) string {
	switch f.kind {
	case "sync", "close", "reopen":
		if f.head != "" {
			return f.head
		}
	}
	return current
}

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

func TestClassifyCopyAgreesOnCurrentRegressions(t *testing.T) {
	requireClassifyCopy(t)
	seeds := copySeeds()
	wantRunVerdict := func(t testing.TB, pr record.PullRequest) {
		t.Helper()
		want := record.RunVerdict{ID: 1, Conclusion: record.RunFailed, GitHubConclusion: "failure"}
		if len(pr.CheckRuns) != 1 || pr.CheckRuns[0].ID != 2 || pr.CheckRuns[0].Verdict != want || !slices.Equal(pr.Failing, []string{"A"}) {
			t.Fatalf("a skipped rerun must keep run 1's failure: runs %+v, failing %v", pr.CheckRuns, pr.Failing)
		}
	}
	for _, tc := range []struct {
		seed  string
		check func(testing.TB, record.PullRequest)
	}{
		{"settlement-concluded-verdict", wantRunVerdict},
		{"fence-kept-verdict", wantRunVerdict},
		{"ambiguous-sync-same-clock", func(t testing.TB, pr record.PullRequest) {
			if pr.HeadSHA != "h1" || !pr.HeadUpdatedAt.Equal(clockAt(3e9+1)) || !pr.MergeReadFence.Equal(clockAt(2e9)) || pr.Run != nil {
				t.Fatalf("ambiguous same-clock synchronize must leave the row unchanged: %s", mustJSON(toWPR(pr)))
			}
		}},
		{"ambiguous-sync-newer-clock", func(t testing.TB, pr record.PullRequest) {
			if pr.HeadSHA != "h3" || !pr.HeadUpdatedAt.Equal(clockAt(3e9+1)) || !pr.MergeReadFence.Equal(clockAt(2e9)) {
				t.Fatalf("newer ambiguous synchronize must update the head and preserve the merge-read fence: %s", mustJSON(toWPR(pr)))
			}
		}},
		{"sha256-deletion", func(t testing.TB, pr record.PullRequest) {
			if CodeOnItsWay(pr) || !ApprovalStands(pr, "h1") {
				t.Fatalf("a SHA-256 deletion must not look like code on its way from h1: %s", mustJSON(toWPR(pr)))
			}
		}},
		{"replay-read-clock", func(t testing.TB, pr record.PullRequest) {
			if pr.HeadSHA != "h2" || pr.Run != nil || pr.MergeState != record.MergeStateUnread ||
				pr.Mergeability != record.MergeabilityMergeable || !pr.StateReadAt.Equal(clockAt(3e9)) || !pr.MergeReadFence.Equal(clockAt(1e9)) {
				t.Fatalf("replay must keep h2's recorded answer even without a merge state: %s", mustJSON(toWPR(pr)))
			}
		}},
		{"reopen-read-fence", func(t testing.TB, pr record.PullRequest) {
			if pr.HeadSHA != "h1" || pr.State != record.PullRequestOpen || pr.MergeState != record.MergeStateUnread ||
				!pr.StateReadAt.IsZero() || !pr.MergeReadFence.Equal(clockAt(1e9)) {
				t.Fatalf("reopening must clear the verdict without clearing the stored read fence: %s", mustJSON(toWPR(pr)))
			}
		}},
	} {
		t.Run(tc.seed, func(t *testing.T) {
			h := decodeHistory(seeds[tc.seed])
			h.check = tc.check
			if compareHistory(t, h, nil) == 0 {
				t.Fatal("the regression seed compared no facts")
			}
		})
	}
	t.Run("replay-unread-fence", func(t *testing.T) {
		at := clockAt(2e9)
		start := startRecord(0, "h1", at)
		start.MergeReadFence = at
		start.Run = &record.HeadRun{
			Anchor: record.Judgement{HeadSHA: "h1", MergeState: record.MergeStateBlocked, StateReadAt: clockAt(1e9)},
			Steps:  []record.RunStep{{Head: "h1", SyncedAt: at}},
		}
		compareHistory(t, copyHistory{
			start: start,
			facts: []copyFact{{kind: "store"}, {kind: "push", push: record.ClassifiedPush{Before: "h1", SHA: "h2"}}},
			check: func(t testing.TB, pr record.PullRequest) {
				if pr.HeadSHA != "h1" || pr.MergeState != record.MergeStateUnread || !pr.StateReadAt.IsZero() ||
					!pr.MergeReadFence.Equal(at) || pr.Run == nil || pr.Run.Anchor.MergeState != record.MergeStateUnread {
					t.Fatalf("replay must keep the row unread, including the new anchor: %s", mustJSON(toWPR(pr)))
				}
			},
		}, nil)
	})
	t.Run("fixed-offset clocks", func(t *testing.T) {
		east, alsoEast := time.FixedZone("east", 3600), time.FixedZone("east", 3600)
		at := time.Unix(-1, 123456789).In(east)
		same := at.In(alsoEast)
		if at == same || !at.Equal(same) {
			t.Fatal("fixture must have equal instants with distinct locations")
		}
		pr := startRecord(0, "h1", at)
		next := same.Add(time.Nanosecond)
		compareHistory(t, copyHistory{start: pr, facts: []copyFact{
			{kind: "sync", before: "h1", sender: "a", head: "h2", at: same},
			{kind: "read", verdict: record.PullRequest{StateReadAt: at, NullMergeableSince: same, EvidenceReadAt: next}},
			{kind: "close", at: next},
		}, check: func(t testing.TB, got record.PullRequest) {
			if got.HeadUpdatedAt != next || got.StateReadAt != at || got.NullMergeableSince != same {
				t.Fatalf("fold did not keep the clocks: %s", mustJSON(toWPR(got)))
			}
		}}, nil)
	})
	t.Run("wire-only NUL name", func(t *testing.T) {
		pr := startRecord(0, "h1", clockAt(1e9))
		p := SettlementCandidate{Head: pr.HeadSHA, Generation: 1, CheckRuns: []record.AttemptRun{{Name: "ci\x00name", ID: 1}}}
		compareHistory(t, copyHistory{start: pr, facts: []copyFact{{kind: "settle", settlement: p}}}, nil)
	})
	t.Run("forward-merge-review", func(t *testing.T) {
		at := clockAt(2e9)
		start := startRecord(0, "h2", at)
		read := record.ForwardMergeRead{Repo: start.Repo, Number: start.Number, BaseBranch: start.Base, Head: start.HeadSHA, Task: start.Task, From: "h1"}
		outOfScope := func(change func(*record.ForwardMergeRead)) record.ForwardRead {
			modified := read
			change(&modified)
			return record.ForwardRead{ForwardMergeRead: modified, Clean: true, Answer: &dispatch.ForwardMergeAnswer{}}
		}
		carry := read
		carry.Carry = true
		for _, tc := range []struct {
			name             string
			read             record.ForwardRead
			push             bool
			stands, setAside bool
		}{
			{name: "clean", read: record.ForwardRead{ForwardMergeRead: read, Clean: true, Answer: &dispatch.ForwardMergeAnswer{}}, stands: true},
			{name: "pending", read: record.ForwardRead{ForwardMergeRead: read}},
			{name: "pending-carry", read: record.ForwardRead{ForwardMergeRead: carry}, setAside: true},
			{name: "answered-not-clean", read: record.ForwardRead{ForwardMergeRead: read, Answer: &dispatch.ForwardMergeAnswer{}}, setAside: true},
			{name: "wrong-head", read: outOfScope(func(read *record.ForwardMergeRead) { read.Head = "h9" }), setAside: true},
			{name: "wrong-repo", read: outOfScope(func(read *record.ForwardMergeRead) { read.Repo = "other/repo" }), setAside: true},
			{name: "wrong-number", read: outOfScope(func(read *record.ForwardMergeRead) { read.Number++ }), setAside: true},
			{name: "wrong-base", read: outOfScope(func(read *record.ForwardMergeRead) { read.BaseBranch = "other" }), setAside: true},
			{name: "wrong-task", read: outOfScope(func(read *record.ForwardMergeRead) { read.Task = "other" }), setAside: true},
			{name: "code-on-its-way", read: record.ForwardRead{ForwardMergeRead: read, Clean: true, Answer: &dispatch.ForwardMergeAnswer{}}, push: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pr := start
				pr.ForwardRead = &tc.read
				fact := copyFact{kind: "read"}
				if tc.push {
					fact = copyFact{kind: "push", push: record.ClassifiedPush{Before: "h2", SHA: "h3"}}
				}
				compareHistory(t, copyHistory{start: pr, facts: []copyFact{{kind: "store"}, fact}, check: func(t testing.TB, got record.PullRequest) {
					if ApprovalStands(got, "h1") != tc.stands || ApprovalSetAside(got, "h1") != tc.setAside {
						t.Fatalf("review of h1: want stands=%t, setAside=%t; record %s", tc.stands, tc.setAside, mustJSON(toWPR(got)))
					}
				}}, nil)
			})
		}
	})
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
				c.Concluded = []record.AttemptRun{}
				for i := range c.CheckRuns {
					run := &c.CheckRuns[i]
					run.AppID = int64(1 + rng.IntN(2))
					if run.ID > 1 && rng.IntN(2) == 0 {
						outcomes := []record.RunConclusion{record.RunSucceeded, record.RunFailed, record.RunCancelled}
						c.Concluded = append(c.Concluded, record.AttemptRun{Name: run.Name, ID: run.ID - 1, AppID: run.AppID, Conclusion: outcomes[rng.IntN(len(outcomes))]})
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
			c.Generation = max(-1, c.Generation-int64(1+rng.IntN(2)))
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

type seedBuilder struct {
	b            []byte
	n            int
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

func fencedSeed(h string, at, fence int64) *seedBuilder {
	sb := newSeed(extendedHistory, h, at)
	sb.b = append(sb.b, idxOf(copyClocks, fence))
	return sb
}

func (sb *seedBuilder) push(sha, before, sender string, app bool) *seedBuilder {
	sb.n++
	pushSHAs := copyHeads
	if sb.b[0]&extendedHistory != 0 {
		pushSHAs = copyPushSHAs
	}
	sb.b = append(sb.b, 0, idxOf(pushSHAs, sha))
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
	stamp   string
}

type seedLists struct{ runs, failing, cancelled, statuses bool }

func (sb *seedBuilder) settle(head string, lists seedLists, runs []seedRun, failing, cancelled []string, gen int64, snap string, sts []seedStatus) *seedBuilder {
	attempts := slice(runs, func(r seedRun) record.AttemptRun {
		return record.AttemptRun{Name: r.name, ID: r.id, Conclusion: r.conclusion}
	})
	return sb.settleEvidence(head, lists, attempts, nil, failing, cancelled, gen, snap, sts)
}

func (sb *seedBuilder) settleEvidence(head string, lists seedLists, runs, concluded []record.AttemptRun, failing, cancelled []string, gen int64, snap string, sts []seedStatus) *seedBuilder {
	extended := sb.b[0]&extendedHistory != 0
	if len(concluded) > maxSeedRuns || (!extended && concluded != nil) {
		panic("concluded runs need an extended history and must fit the run bound")
	}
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
	writeRun := func(r record.AttemptRun) int {
		github := copyGitHub
		if extended {
			github = copyRunGitHub
		}
		sb.b = append(sb.b, idxOf(copyNames, r.Name), idxOf(copyIDs, r.ID), idxOf(copyConcl, r.Conclusion),
			idxOf(github, r.GitHubConclusion), idxOf(copyRunHeads, r.Head))
		headIndex := len(sb.b) - 1
		if extended {
			sb.b = append(sb.b, idxOf(copyApps, r.AppID))
		}
		return headIndex
	}
	sb.b = append(sb.b, byte(len(runs)))
	sb.lastRunHeads = sb.lastRunHeads[:0]
	for _, r := range runs {
		sb.lastRunHeads = append(sb.lastRunHeads, writeRun(r))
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
	if extended {
		n := byte(len(concluded))
		if concluded != nil {
			n |= 0x80
		}
		sb.b = append(sb.b, n)
		for _, r := range concluded {
			writeRun(r)
		}
	}
	return sb
}

func (sb *seedBuilder) runHeads(heads ...string) *seedBuilder {
	if len(heads) != len(sb.lastRunHeads) {
		panic(fmt.Sprintf("%d run heads for a settlement of %d runs", len(heads), len(sb.lastRunHeads)))
	}
	for i, h := range heads {
		sb.b[sb.lastRunHeads[i]] = idxOf(copyRunHeads, h)
	}
	return sb
}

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
	add("start-legacy-red", newSeed(1, "h1", 1e9).settle(cur, none, red, nil, nil, 1, "s1", nil).settle(cur, none, red, nil, nil, 2, "s1", nil))
	add("start-nil", newSeed(2, "h1", 0).settle(cur, none, nil, nil, nil, 0, "s0", nil).reopen("h1", 0))
	add("start-closed", newSeed(3, "h1", 1e9).close("h1", 1e9).reopen("h2", 1e9).reopen("h2", 2e9))
	add("clocks", newSeed(0, "h1", clockBeforeEpoch).sync("h2", "h1", "a", clockEpoch, clockBeforeEpoch).
		sync("h3", "h2", "a", 2e9+5e8, 0).sync("h4", "h3", "a", 3e9+1, 2e9+5e8).close("h4", 0))
	add("conclusions", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, record.RunSkipped}, {"B", 1, ""}, {"C", 2, record.RunSkipped},
		{"D", 1, record.RunSucceeded}}, []string{"C", "agg"}, []string{"B", "C", "é"}, 1, "s1",
		[]seedStatus{{"x", record.CommitStatusSuccess, 1e9, "h3"}, {"y", record.CommitStatusError, 1e9, ""}}))
	add("nil-lists", newSeed(0, "h1", 1e9).settle(cur, none, nil, nil, nil, 1, "s1", nil).settle(cur, all, nil, nil, nil, 2, "s1", nil).
		settle(cur, seedLists{runs: true}, nil, nil, nil, 3, "s2", nil).settle(cur, seedLists{statuses: true}, red, nil, nil, 4, "s2", nil))
	add("run-heads", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, ""}, {"B", 2, record.RunSkipped}, {"C", 1, ""}}, []string{"C"}, nil, 1, "s1", nil).
		runHeads("", "h1", "h9").sync("h2", "h1", "a", 2e9, 0).settle("h2", all, []seedRun{{"A", 2, ""}}, nil, nil, 1, "s1", nil).runHeads("h1"))
	add("list-shapes", newSeed(0, "h1", 1e9).settle(cur, all, []seedRun{{"A", 1, ""}, {"agg", 1, ""}}, []string{"A", "C", "agg"}, []string{"B", "D"}, 1, "s1", nil).
		reshape(true, true, true).settle(cur, all, []seedRun{{"B", 2, ""}}, []string{"A"}, []string{"B", "C"}, 2, "s2", nil).reshape(true, false, false))
	add("escaped-strings", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 1e9).
		settle(cur, all, []seedRun{{"q\"\\", 1, ""}, {"n\n<>&\u2028😀", 2, ""}}, []string{"n\n<>&\u2028😀"}, []string{"q\"\\"}, 1, "s1",
			[]seedStatus{{"c\"\\\t\u2029", record.CommitStatusFailure, 1e9, ""}}).store().push("h2", "h1", "a", false).store())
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
	add("named-gap", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 3e9, 0).sync("h2", "h1", "a", 2e9, 0).push("h4", "h3", "a", false).sync("h4", "h3", "a", 3e9, 0))
	add("named-gap-zero", newSeed(0, "h1", 0).push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 0, 0).sync("h2", "h1", "a", 0, 0).sync("h3", "h2", "b", 0, 0))
	add("return-loop", newSeed(0, "h1", 0).sync("h2", "h1", "a", 1e9, 0).sync("h3", "h2", "a", 2e9, 0).sync("h2", "h3", "a", 3e9, 0).
		push("h2", "h1", "a", false).push("h3", "h2", "a", false).push("h2", "h3", "a", false).
		push(copyDeleteSHA1, "h2", "a", false).push("h4", "", "b", true).sync("h4", "", "", 4e9, 0))
	add("settlements", newSeed(0, "h1", 1e9).
		settle(cur, all, []seedRun{{"A", 2, ""}, {"B", 1, ""}}, []string{"A"}, nil, 2, "s2", []seedStatus{{"x", record.CommitStatusSuccess, 2e9, ""}}).
		settle(cur, all, []seedRun{{"A", 1, ""}}, nil, nil, 1, "s1", []seedStatus{{"x", record.CommitStatusFailure, 3e9, ""}}).
		settle(cur, all, []seedRun{{"A", 3, ""}, {"B", 1, ""}}, nil, []string{"B"}, 1, "s1", nil).
		settle("h2", none, nil, []string{"C"}, nil, 4, "s0", nil).
		sync("h2", "h1", "a", 2e9, 0).settle(cur, all, red, nil, nil, 1, "s0", nil).
		sync("h1", "h2", "a", 3e9, 0).redeliverSettle(1).redeliverSettle(0).
		settle(cur, all, []seedRun{{"A", 3, ""}, {"B", 1, ""}}, nil, []string{"B"}, 1, "s2", nil))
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
	add("before-no-sender", newSeed(0, "h1", 0).push("h2", "h1", "a", false).sync("h2", "h1", "a", 1e9, 0).
		push("h1", "h2", "a", false).sync("h1", "h2", "a", 2e9, 0).push("h2", "h1", "b", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "", 3e9, 0).sync("h4", "h3", "", 4e9, 0).push("h4", "h3", "a", false))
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
	add("named-again", newSeed(0, "h1", 0).push("h2", "h1", "a", false).sync("h3", "h2", "b", 3e9, 0).
		sync("h2", "h1", "a", 2e9, 0).sync("h2", "h1", "a", 2e9, 0).push("h3", "h2", "b", false))
	add("gap-ties", newSeed(0, "h1", 0).sync("h4", "h3", "b", 5e9, 3e9).sync("h3", "h2", "b", 3e9, 0).
		sync("h2", "h1", "a", 3e9, 0).push("h3", "h2", "b", false).push("h2", "h1", "a", false).push("h4", "h3", "b", false).
		sync("h5", "h4", "c", 6e9, 5e9).push("h5", "h4", "c", false))
	add("verdict-replay", newSeed(0, "h1", 1e9).sync("h2", "h1", "a", 2e9, 0).read(record.MergeabilityMergeable, record.MergeStateBlocked, 3e9).
		push("h2", "h1", "a", false).sync("h3", "h2", "a", 4e9, 0).read(record.MergeabilityConflicting, record.MergeStateDirty, 5e9).
		push("h3", "h2", "a", false))
	add("code-on-its-way", newSeed(0, "h1", 1e9).push("h2", "h1", "a", false).push("h9", "", "b", false).sync("h2", "h1", "a", 2e9, 0).
		push(copyDeleteSHA1, "h2", "a", false).push("h3", "h2", "a", true))
	failed := record.AttemptRun{Name: "A", ID: 1, AppID: 13, Conclusion: record.RunFailed, GitHubConclusion: "failure"}
	skipped := record.AttemptRun{Name: "A", ID: 2, AppID: 13, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"}
	add("settlement-concluded-verdict", fencedSeed("h1", 1e9, 0).
		settleEvidence(cur, all, []record.AttemptRun{skipped}, []record.AttemptRun{failed}, nil, nil, 1, "s1", nil))
	add("fence-kept-verdict", fencedSeed("h1", 1e9, 0).
		settleEvidence(cur, all, []record.AttemptRun{failed}, nil, []string{"A"}, nil, 1, "s1", nil).
		settleEvidence(cur, all, []record.AttemptRun{skipped}, []record.AttemptRun{}, nil, nil, 2, "s2", nil))
	add("ambiguous-sync-same-clock", fencedSeed("h1", 3e9+1, 2e9).sync("h3", "h2", "a", 3e9+1, 0))
	add("ambiguous-sync-newer-clock", fencedSeed("h1", 3e9, 2e9).store().sync("h3", "h2", "a", 3e9+1, 0))
	add("sha256-deletion", fencedSeed("h1", 1e9, 0).push(copyDeleteSHA256, "h1", "a", false))
	add("replay-read-clock", fencedSeed("h1", 1e9, 1e9).sync("h2", "h1", "a", 2e9, 0).
		read(record.MergeabilityMergeable, record.MergeStateUnread, 3e9).store().push("h2", "h1", "a", false))
	add("reopen-read-fence", fencedSeed("h1", 1e9, 1e9).read(record.MergeabilityMergeable, record.MergeStateClean, 2e9).
		close("h1", 3e9).reopen("h1", 4e9).store().push(copyDeleteSHA1, "h1", "a", false))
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
