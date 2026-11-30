package classify

// Spike INFRA-6532 (B): FuzzClassifyModel drives the head and CI-settlement fold of this package
// and its Lean model (lean/Classify/Model.lean, built as the classify-model program
// CLASSIFY_MODEL names) with the same random input sequence, and compares every field of
// record.PullRequest the fold reads or writes, the returned flags and Dropped, the direct answers
// of ClassifySettlement, CompareAttemptSets, EffectiveOutcome, SettlementFor and ApplySettlement
// on each settlement, and the predicates, after every step. The fields the fold does not touch
// must stay as they started. The protocol and the subprocess are the airlock's
// (packages/envoy/internal/cipher/proxyrules/airlock_fuzz_test.go), with the state held by the
// model across lines.

import (
	"bytes"
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ---- The Lean model as a long-lived subprocess ------------------------------------------

func classifyModelPath() string {
	bin := os.Getenv("CLASSIFY_MODEL")
	if bin == "" {
		return ""
	}
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		return ""
	}
	return bin
}

type classifyModel struct {
	mu  sync.Mutex
	in  *bufio.Writer
	out *bufio.Reader
}

var (
	classifyModelOnce sync.Once
	theClassifyModel  *classifyModel
	classifyModelErr  error
)

func leanClassifyModel(t testing.TB) *classifyModel {
	classifyModelOnce.Do(func() {
		cmd := exec.Command(classifyModelPath())
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
		if err != nil {
			classifyModelErr = err
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			classifyModelErr = err
			return
		}
		if classifyModelErr = cmd.Start(); classifyModelErr != nil {
			return
		}
		theClassifyModel = &classifyModel{in: bufio.NewWriter(stdin), out: bufio.NewReaderSize(stdout, 1<<22)}
	})
	if classifyModelErr != nil {
		t.Fatalf("start lean model %s: %v", classifyModelPath(), classifyModelErr)
	}
	return theClassifyModel
}

// ask sends one command and answers the model's line as it printed it. Lean's Json.compress
// prints an object's keys sorted, and every wire struct below declares its fields in that order,
// so the Go answer marshalled is the same bytes when the two sides agree.
func (m *classifyModel) ask(t testing.TB, c wCmd) []byte {
	line, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal command: %v", err)
	}
	m.in.Write(line)
	m.in.WriteByte('\n')
	if err := m.in.Flush(); err != nil {
		t.Fatalf("write to model: %v", err)
	}
	resp, err := m.out.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read from model: %v", err)
	}
	resp = resp[:len(resp)-1]
	if bytes.HasPrefix(resp, []byte(`{"error":`)) {
		t.Fatalf("model could not take command %s: %s", line, resp)
	}
	return resp
}

// ---- Wire shapes: the Lean model's structures, field for field ---------------------------
//
// A field the Go tells nil from empty in (CheckRuns, the run, ReviewsRequested, a settlement
// step, Dropped's Repeat and Copy) is null when nil; every other list is never nil on the wire,
// since the model has no nil list there and the Go reads none of them as nil. Fields are
// declared in the byte order of their keys, the order Lean's Json.compress prints them in.

type wPush struct {
	Before      string `json:"before"`
	ByReviewApp bool   `json:"byReviewApp"`
	Sender      string `json:"sender"`
	SHA         string `json:"sha"`
}

type wMove struct {
	Before  string  `json:"before"`
	Pushed  bool    `json:"pushed"`
	Repeats []wPush `json:"repeats"`
	SHA     string  `json:"sha"`
}

type wNamed struct {
	Before string `json:"before"`
	Sender string `json:"sender"`
	SHA    string `json:"sha"`
	Time   int64  `json:"time"`
}

type wAttemptRun struct {
	Conclusion       string `json:"conclusion"`
	GitHubConclusion string `json:"githubConclusion"`
	Head             string `json:"head"`
	ID               int64  `json:"id"`
	Name             string `json:"name"`
}

type wStatus struct {
	Context   string `json:"context"`
	CreatedAt int64  `json:"createdAt"`
	Head      string `json:"head"`
	State     string `json:"state"`
}

type wSettlement struct {
	Cancelled  []string      `json:"cancelled"`
	CheckRuns  []wAttemptRun `json:"checkRuns"`
	Failing    []string      `json:"failing"`
	Generation int64         `json:"generation"`
	Head       string        `json:"head"`
	Snapshot   string        `json:"snapshot"`
	Statuses   []wStatus     `json:"statuses"`
}

type wFence struct {
	Cancelled   []string      `json:"cancelled"`
	CheckRuns   []wAttemptRun `json:"checkRuns"`
	CheckedHead string        `json:"checkedHead"`
	Failing     []string      `json:"failing"`
	Generation  int64         `json:"generation"`
	Snapshot    string        `json:"snapshot"`
	Statuses    []wStatus     `json:"statuses"`
}

type wVerdict struct {
	EvidenceReadAt     int64  `json:"evidenceReadAt"`
	HeadChecks         string `json:"headChecks"`
	MergeState         string `json:"mergeState"`
	Mergeability       string `json:"mergeability"`
	NullMergeableReads int    `json:"nullMergeableReads"`
	NullMergeableSince int64  `json:"nullMergeableSince"`
	ReviewsRequested   *int   `json:"reviewsRequested"`
	StateReadAt        int64  `json:"stateReadAt"`
}

type wJudgement struct {
	Fence   wFence   `json:"fence"`
	Head    string   `json:"head"`
	Moves   []wMove  `json:"moves"`
	Verdict wVerdict `json:"verdict"`
}

type wRunStep struct {
	Before     string       `json:"before"`
	Head       string       `json:"head"`
	Reopened   bool         `json:"reopened"`
	Sender     string       `json:"sender"`
	Settlement *wSettlement `json:"settlement"`
	SyncedAt   int64        `json:"syncedAt"`
}

type wHeadRun struct {
	Anchor  wJudgement    `json:"anchor"`
	Names   []wNamed      `json:"names"`
	Pushes  []wPush       `json:"pushes"`
	Settled []wSettlement `json:"settled"`
	Since   int64         `json:"since"`
	Steps   []wRunStep    `json:"steps"`
}

type wCI struct {
	Fence   wFence        `json:"fence"`
	Head    string        `json:"head"`
	Settled []wSettlement `json:"settled"`
}

type wPR struct {
	CI            wCI       `json:"ci"`
	HeadUpdatedAt int64     `json:"headUpdatedAt"`
	Moves         []wMove   `json:"moves"`
	Pushes        []wPush   `json:"pushes"`
	Run           *wHeadRun `json:"run"`
	Verdict       wVerdict  `json:"verdict"`
}

type wDropped struct {
	Copy       *wPush  `json:"copy"`
	RepeatPush *wPush  `json:"repeatPush"`
	Waiting    []wPush `json:"waiting"`
}

type wStateOK struct {
	OK    bool `json:"ok"`
	State wPR  `json:"state"`
}

type wPreds struct {
	ApprovalSetAside      []bool        `json:"approvalSetAside"`
	ApprovalStands        []bool        `json:"approvalStands"`
	ChecksConcludedOnHead bool          `json:"checksConcludedOnHead"`
	CodeOnItsWay          bool          `json:"codeOnItsWay"`
	HeadPushKnown         []bool        `json:"headPushKnown"`
	HeadRuns              []wAttemptRun `json:"headRuns"`
	MovesBy               []bool        `json:"movesBy"`
	Settled               bool          `json:"settled"`
}

// wAnswer is one line of the model's answers; a key the step does not answer is left out.
type wAnswer struct {
	ApplySettlement *wStateOK  `json:"applySettlement,omitempty"`
	Changed         *bool      `json:"changed,omitempty"`
	Classified      *string    `json:"classified,omitempty"`
	Compare         *string    `json:"compare,omitempty"`
	Dropped         *wDropped  `json:"dropped,omitempty"`
	Effective       [][]string `json:"effective,omitempty"`
	Preds           wPreds     `json:"preds"`
	SettlementFor   *wStateOK  `json:"settlementFor,omitempty"`
	State           wPR        `json:"state"`
}

type wCmd struct {
	Op      string       `json:"op"`
	Push    *wPush       `json:"push"`
	Head    string       `json:"head"`
	Before  string       `json:"before"`
	Sender  string       `json:"sender"`
	Time    int64        `json:"time"`
	Cand    *wSettlement `json:"cand"`
	Verdict *wVerdict    `json:"verdict"`
	Probe   []string     `json:"probe"`
}

func mkTime(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func list[T, U any](s []T, f func(T) U) []U {
	out := make([]U, 0, len(s))
	for _, x := range s {
		out = append(out, f(x))
	}
	return out
}

// nilList is list keeping nil apart from empty.
func nilList[T, U any](s []T, f func(T) U) []U {
	if s == nil {
		return nil
	}
	return list(s, f)
}

func strs(s []string) []string { return list(s, func(x string) string { return x }) }

func toWPush(p record.ClassifiedPush) wPush {
	return wPush{SHA: p.SHA, Before: p.Before, ByReviewApp: p.ByReviewApp, Sender: p.Sender}
}

func fromWPush(p wPush) record.ClassifiedPush {
	return record.ClassifiedPush{SHA: p.SHA, Before: p.Before, ByReviewApp: p.ByReviewApp, Sender: p.Sender}
}

func toWRun(r record.AttemptRun) wAttemptRun {
	return wAttemptRun{Name: r.Name, ID: r.ID, Head: r.Head, Conclusion: string(r.Conclusion), GitHubConclusion: r.GitHubConclusion}
}

func toWStatus(s record.CommitStatus) wStatus {
	return wStatus{Context: s.Context, State: string(s.State), CreatedAt: nanos(s.CreatedAt), Head: s.Head}
}

func toWSettlement(s record.Settlement) wSettlement {
	return wSettlement{Head: s.Head, CheckRuns: nilList(s.CheckRuns, toWRun), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: strs(s.Failing), Cancelled: strs(s.Cancelled), Statuses: list(s.Statuses, toWStatus)}
}

func candWire(c SettlementCandidate) wSettlement {
	return toWSettlement(record.Settlement{Head: c.Head, CheckRuns: c.CheckRuns, Generation: c.Generation, Snapshot: c.Snapshot,
		Failing: c.Failing, Cancelled: c.Cancelled, Statuses: c.Statuses})
}

func toWMove(m record.Move) wMove {
	return wMove{Before: m.Before, SHA: m.SHA, Pushed: m.Pushed, Repeats: list(m.Repeats, toWPush)}
}

func toWNamed(n record.Named) wNamed {
	return wNamed{Before: n.Before, SHA: n.SHA, Sender: n.Sender, Time: nanos(n.At)}
}

func toWVerdict(mergeability record.Mergeability, state record.MergeState, readAt time.Time, reviews *int,
	checks record.HeadChecks, nulls int, nullSince, evidence time.Time) wVerdict {
	var rr *int
	if reviews != nil {
		v := *reviews
		rr = &v
	}
	return wVerdict{Mergeability: string(mergeability), MergeState: string(state), StateReadAt: nanos(readAt), ReviewsRequested: rr,
		HeadChecks: string(checks), NullMergeableReads: nulls, NullMergeableSince: nanos(nullSince), EvidenceReadAt: nanos(evidence)}
}

func toWJudgement(j record.Judgement) wJudgement {
	return wJudgement{Head: j.HeadSHA,
		Fence: wFence{CheckedHead: j.CheckedHead, Failing: strs(j.Failing), Cancelled: strs(j.Cancelled),
			CheckRuns: nilList(j.CheckRuns, toWRun), Generation: j.Generation, Snapshot: j.Snapshot, Statuses: list(j.Statuses, toWStatus)},
		Moves: list(j.Moves, toWMove),
		Verdict: toWVerdict(j.Mergeability, j.MergeState, j.StateReadAt, j.ReviewsRequested, j.HeadChecks, j.NullMergeableReads,
			j.NullMergeableSince, j.EvidenceReadAt)}
}

func toWRunStep(s record.RunStep) wRunStep {
	var st *wSettlement
	if s.Settlement != nil {
		v := toWSettlement(*s.Settlement)
		st = &v
	}
	return wRunStep{Head: s.Head, Before: s.Before, Sender: s.Sender, SyncedAt: nanos(s.SyncedAt), Settlement: st, Reopened: s.Reopened}
}

func toWPR(pr record.PullRequest) wPR {
	w := wPR{
		CI: wCI{Head: pr.HeadSHA,
			Fence: wFence{CheckedHead: pr.CheckedHead, Failing: strs(pr.Failing), Cancelled: strs(pr.Cancelled),
				CheckRuns: nilList(pr.CheckRuns, toWRun), Generation: pr.Generation, Snapshot: pr.Snapshot, Statuses: list(pr.Statuses, toWStatus)},
			Settled: list(pr.SettledHeads, toWSettlement)},
		HeadUpdatedAt: nanos(pr.HeadUpdatedAt),
		Pushes:        list(pr.Pushes, toWPush),
		Moves:         list(pr.Moves, toWMove),
		Verdict: toWVerdict(pr.Mergeability, pr.MergeState, pr.StateReadAt, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads,
			pr.NullMergeableSince, pr.EvidenceReadAt),
	}
	if pr.Run != nil {
		w.Run = &wHeadRun{Anchor: toWJudgement(pr.Run.Anchor), Pushes: list(pr.Run.Pushes, toWPush), Names: list(pr.Run.Names, toWNamed),
			Since: nanos(pr.Run.Since), Settled: list(pr.Run.Settled, toWSettlement), Steps: list(pr.Run.Steps, toWRunStep)}
	}
	return w
}

// untouched is pr with every field the fold reads or writes zeroed: what must stay as it started.
func untouched(pr record.PullRequest) record.PullRequest {
	pr.HeadSHA, pr.HeadUpdatedAt, pr.CheckedHead = "", time.Time{}, ""
	pr.Failing, pr.Cancelled, pr.CheckRuns, pr.Generation, pr.Snapshot, pr.Statuses = nil, nil, nil, 0, "", nil
	pr.SettledHeads, pr.Pushes, pr.Moves, pr.Run = nil, nil, nil, nil
	pr.Mergeability, pr.MergeState, pr.StateReadAt, pr.ReviewsRequested = "", "", time.Time{}, nil
	pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt = "", 0, time.Time{}, time.Time{}
	return pr
}

// ---- Input generator: a byte string decodes to a sequence of steps ------------------------

var (
	shaPool = []string{"h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3", "h4", "h5", "h0", "h1", "h2", "h3",
		"h6", "h7", "h8", "h9", "h10", "h11", "h12", "h13", "h14", "h15", "h16", "h17", "h18", "h19", record.NoCommit, ""}
	beforePool   = append(append([]string{}, shaPool...), "", "", "", "")
	senderPool   = []string{"", "a", "b", "c", "a", "b"}
	clockPool    = []int64{0, 1e9, 2e9, 3e9, 4e9, 5e9, 6e9, 7e9, 8e9, 9e9, 10e9, 11e9, 12e9, 3e9 + 1, 5e9 + 1, 0}
	namePool     = []string{"A", "B", "C", "D"}
	idPool       = []int64{1, 2, 3, 4, 5, 6, 1, 2}
	conclPool    = []record.RunConclusion{"", "", "", record.RunSkipped}
	ghPool       = []string{"", "success", "skipped", "neutral"}
	genPool      = []int64{0, 1, 2, 3, 4, 5, 1, 2}
	snapPool     = []string{"s0", "s1", "s2", "s3"}
	contextPool  = []string{"x", "y", "z"}
	statePool    = []record.CommitStatusState{record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError}
	createdPool  = []int64{1e9, 2e9, 3e9, 4e9, 2e9 + 1, 3e9 + 1, 0, 5e9}
	mergeabPool  = []record.Mergeability{"", record.MergeabilityMergeable, record.MergeabilityConflicting, record.MergeabilityUnknown}
	mstatePool   = []record.MergeState{"", record.MergeStateClean, record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateUnstable}
	hchecksPool  = []record.HeadChecks{"", record.HeadChecksRunning, record.HeadChecksConcluded}
	probeHeads   = []string{"", "h0", "h1", "h2", "h3", "h4", "h5", "h6", record.NoCommit}
	maxSpikeCmds = 200
)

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

// head reads a head: 0x80 is the record's current head, else a pick of pool.
func (s *byteSrc) head(pool []string, current string) string {
	b := s.u8()
	if b&0x80 != 0 {
		return current
	}
	return pool[int(b)%len(pool)]
}

// step is one generated input, as both sides take it.
type spikeStep struct {
	op      string
	push    record.ClassifiedPush
	head    string
	before  string
	sender  string
	at      int64
	cand    SettlementCandidate
	verdict wVerdict
}

func (s *byteSrc) candidate(current string, prev []SettlementCandidate) SettlementCandidate {
	mode := s.u8()
	if mode&0x80 != 0 && len(prev) > 0 {
		return prev[int(mode&0x3f)%len(prev)]
	}
	c := SettlementCandidate{Head: s.head(shaPool, current)}
	n := int(s.u8() % 4)
	if mode&0x04 == 0 {
		c.CheckRuns = []record.AttemptRun{}
	}
	for range n {
		c.CheckRuns = append(c.CheckRuns, record.AttemptRun{Name: pick(s, namePool), ID: pick(s, idPool), Conclusion: pick(s, conclPool),
			GitHubConclusion: pick(s, ghPool)})
	}
	fail, canc := s.u8(), s.u8()
	for k, name := range namePool {
		if fail&(1<<k) != 0 {
			c.Failing = append(c.Failing, name)
		}
		if canc&(1<<k) != 0 {
			c.Cancelled = append(c.Cancelled, name)
		}
	}
	c.Generation, c.Snapshot = pick(s, genPool), pick(s, snapPool)
	for k := int(s.u8() % 3); k > 0; k-- {
		st := record.CommitStatus{Context: pick(s, contextPool), State: pick(s, statePool), CreatedAt: mkTime(pick(s, createdPool))}
		if h := s.u8(); h&0xc0 == 0xc0 {
			st.Head = shaPool[int(h)%len(shaPool)]
		}
		c.Statuses = append(c.Statuses, st)
	}
	return c
}

// decodeStep reads one step; the record's current head is what 0x80 picks.
func (s *byteSrc) decodeStep(current string, pushes []record.ClassifiedPush, cands []SettlementCandidate) (spikeStep, bool) {
	switch op := s.u8() % 16; {
	case op <= 3:
		p := record.ClassifiedPush{SHA: pick(s, shaPool)}
		p.Before = s.head(beforePool, current)
		p.Sender = pick(s, senderPool)
		p.ByReviewApp = s.u8()&1 == 1
		return spikeStep{op: "push", push: p}, true
	case op <= 7:
		st := spikeStep{op: "sync", head: s.head(shaPool, current)}
		st.before = s.head(beforePool, current)
		st.sender = pick(s, senderPool)
		st.at = pick(s, clockPool)
		return st, true
	case op == 8:
		st := spikeStep{op: "close", head: s.head(shaPool, current)}
		st.at = pick(s, clockPool)
		return st, true
	case op <= 12:
		return spikeStep{op: "settle", cand: s.candidate(current, cands)}, true
	case op == 13:
		return spikeStep{op: "reopen", head: s.head(shaPool, current)}, true
	case op == 14:
		v := wVerdict{Mergeability: string(pick(s, mergeabPool)), MergeState: string(pick(s, mstatePool)), StateReadAt: pick(s, clockPool)}
		if r := s.u8(); r%4 != 0 {
			n := int(r % 3)
			v.ReviewsRequested = &n
		}
		v.HeadChecks = string(pick(s, hchecksPool))
		v.NullMergeableReads = int(s.u8() % 3)
		v.NullMergeableSince, v.EvidenceReadAt = pick(s, clockPool), pick(s, clockPool)
		return spikeStep{op: "read", verdict: v}, true
	default:
		i := s.u8()
		if len(pushes) == 0 {
			return spikeStep{}, false
		}
		return spikeStep{op: "push", push: pushes[int(i)%len(pushes)]}, true
	}
}

// ---- The Go side of a step ---------------------------------------------------------------

func goSettlementAnswers(pr record.PullRequest, c SettlementCandidate, a *wAnswer) {
	cls := string(ClassifySettlement(pr, c))
	order := string(CompareAttemptSets(pr.CheckRuns, c.CheckRuns))
	eff := EffectiveOutcome(pr, c)
	sf, sfOK := SettlementFor(pr, c)
	af, afOK := ApplySettlement(pr, c)
	a.Classified, a.Compare = &cls, &order
	a.Effective = [][]string{strs(eff.Failing), strs(eff.Cancelled)}
	a.SettlementFor = &wStateOK{OK: sfOK, State: toWPR(sf)}
	a.ApplySettlement = &wStateOK{OK: afOK, State: toWPR(af)}
}

func goPreds(pr record.PullRequest) wPreds {
	p := wPreds{Settled: Settled(pr), HeadRuns: list(HeadRuns(pr), toWRun), ChecksConcludedOnHead: ChecksConcludedOnHead(pr),
		CodeOnItsWay: CodeOnItsWay(pr)}
	for _, h := range probeHeads {
		p.ApprovalStands = append(p.ApprovalStands, ApprovalStands(pr, h))
		p.ApprovalSetAside = append(p.ApprovalSetAside, ApprovalSetAside(pr, h))
		p.HeadPushKnown = append(p.HeadPushKnown, HeadPushKnown(pr, h))
		p.MovesBy = append(p.MovesBy, MovesBy(pr, h))
	}
	return p
}

// goStep applies st as the workflow applies each fact (workflow/pullrequest.go, review.go), and
// answers the record after it and the answer the model's line must equal.
func goStep(pr record.PullRequest, st spikeStep) (record.PullRequest, wAnswer) {
	var a wAnswer
	switch st.op {
	case "push":
		// The record goes on through ApplyPush, the function the workflow's other callers use; what
		// the push let go is ApplyPushDropping's. The model's applyPush is applyPushDropping's first
		// half, so a difference between the two Go functions fails the comparison.
		_, d := ApplyPushDropping(pr, st.push)
		pr = ApplyPush(pr, st.push)
		wd := wDropped{Waiting: list(d.Waiting, toWPush)}
		if d.Repeat != nil {
			p := toWPush(*d.Repeat)
			wd.RepeatPush = &p
		}
		if d.Copy != nil {
			p := toWPush(*d.Copy)
			wd.Copy = &p
		}
		a.Dropped = &wd
	case "sync":
		at := mkTime(st.at)
		named := record.Named{Before: st.before, SHA: st.head, Sender: st.sender, At: at}
		if LateLifecycle(at, pr.HeadUpdatedAt) {
			pr = NameMove(pr, named)
			break
		}
		if MovesBy(pr, st.head) {
			pr = AdvancePullRequestHead(pr, Arrival{Before: st.before, Sender: st.sender, At: at}, st.head)
		} else {
			pr = NameMove(pr, named)
		}
		pr.HeadUpdatedAt = LatestClock(pr.HeadUpdatedAt, at)
	case "close":
		if st.head != "" && st.head != pr.HeadSHA {
			pr = AdvancePullRequestHead(pr, Arrival{}, st.head)
		}
		pr.HeadUpdatedAt = LatestClock(pr.HeadUpdatedAt, mkTime(st.at))
	case "settle":
		goSettlementAnswers(pr, st.cand, &a)
		var changed bool
		pr, changed = ApplyCheckSettlement(pr, st.cand)
		a.Changed = &changed
	case "reopen":
		pr = Reopen(pr, st.head)
	case "read":
		v := st.verdict
		pr.Mergeability, pr.MergeState, pr.StateReadAt = record.Mergeability(v.Mergeability), record.MergeState(v.MergeState), mkTime(v.StateReadAt)
		pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads = v.ReviewsRequested, record.HeadChecks(v.HeadChecks), v.NullMergeableReads
		pr.NullMergeableSince, pr.EvidenceReadAt = mkTime(v.NullMergeableSince), mkTime(v.EvidenceReadAt)
	}
	a.State = toWPR(pr)
	a.Preds = goPreds(pr)
	return pr, a
}

func stepCmd(st spikeStep) wCmd {
	c := wCmd{Op: st.op, Head: st.head, Before: st.before, Sender: st.sender, Time: st.at, Probe: probeHeads}
	switch st.op {
	case "push":
		p := toWPush(st.push)
		c.Push = &p
	case "settle":
		w := candWire(st.cand)
		c.Cand = &w
	case "read":
		v := st.verdict
		c.Verdict = &v
	}
	return c
}

// firstDiff is the offset of the first byte where a and b differ, for the failure message.
func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func spikeStart(head string) record.PullRequest {
	return record.PullRequest{Issue: "INFRA-1", Repo: "o/r", Number: 7, Branch: "b", Base: "main", HeadSHA: head,
		State: record.PullRequestOpen}
}

// runSpikeSequence decodes data and compares the two sides after every step. It answers the
// number of steps compared.
func runSpikeSequence(t testing.TB, data []byte) int {
	m := leanClassifyModel(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &byteSrc{b: data}
	head := pick(s, shaPool)
	pr := spikeStart(head)
	still := untouched(pr)
	m.ask(t, wCmd{Op: "reset", Head: head, Probe: probeHeads})
	var pushes []record.ClassifiedPush
	var cands []SettlementCandidate
	n := 0
	for !s.done() && n < maxSpikeCmds {
		st, ok := s.decodeStep(pr.HeadSHA, pushes, cands)
		if !ok {
			continue
		}
		switch st.op {
		case "push":
			pushes = append(pushes, st.push)
		case "settle":
			cands = append(cands, st.cand)
		}
		var goAns wAnswer
		pr, goAns = goStep(pr, st)
		want, err := json.Marshal(goAns)
		if err != nil {
			t.Fatalf("marshal Go answer: %v", err)
		}
		got := m.ask(t, stepCmd(st))
		if !bytes.Equal(want, got) {
			at := firstDiff(want, got)
			lo := max(0, at-300)
			t.Fatalf("step %d %s %+v: Go and model differ at byte %d\n go:    ...%s\n model: ...%s\n full go:    %s\n full model: %s",
				n, st.op, stepCmd(st), at, want[lo:min(len(want), at+200)], got[lo:min(len(got), at+200)], want, got)
		}
		if !reflect.DeepEqual(untouched(pr), still) {
			t.Fatalf("step %d %s changed a field outside the fold: %+v", n, st.op, untouched(pr))
		}
		n++
	}
	return n
}

func FuzzClassifyModel(f *testing.F) {
	if classifyModelPath() == "" {
		f.Skip("CLASSIFY_MODEL names no built model (lean/.lake/build/bin/classify-model)")
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		runSpikeSequence(t, data)
	})
}

// ---- Seeds ------------------------------------------------------------------------------

// seedBuilder writes the bytes decodeStep reads, so a seed is written as the steps it decodes to.
type seedBuilder struct{ b []byte }

func idxOf[T comparable](pool []T, v T) byte {
	for i, x := range pool {
		if x == v {
			return byte(i)
		}
	}
	panic(fmt.Sprintf("%v not in pool", v))
}

const cur = "\x00current"

func (sb *seedBuilder) head(pool []string, h string) {
	if h == cur {
		sb.b = append(sb.b, 0x80)
		return
	}
	sb.b = append(sb.b, idxOf(pool, h))
}

func (sb *seedBuilder) start(h string) *seedBuilder { sb.b = append(sb.b, idxOf(shaPool, h)); return sb }

func (sb *seedBuilder) push(sha, before, sender string, app bool) *seedBuilder {
	sb.b = append(sb.b, 0, idxOf(shaPool, sha))
	sb.head(beforePool, before)
	a := byte(0)
	if app {
		a = 1
	}
	sb.b = append(sb.b, idxOf(senderPool, sender), a)
	return sb
}

func (sb *seedBuilder) sync(head, before, sender string, at int64) *seedBuilder {
	sb.b = append(sb.b, 4)
	sb.head(shaPool, head)
	sb.head(beforePool, before)
	sb.b = append(sb.b, idxOf(senderPool, sender), idxOf(clockPool, at))
	return sb
}

func (sb *seedBuilder) close(head string, at int64) *seedBuilder {
	sb.b = append(sb.b, 8)
	sb.head(shaPool, head)
	sb.b = append(sb.b, idxOf(clockPool, at))
	return sb
}

type seedRun struct {
	name string
	id   int64
}

type seedStatus struct {
	ctx     string
	state   record.CommitStatusState
	created int64
}

func (sb *seedBuilder) settle(head string, nilRuns bool, runs []seedRun, failing, cancelled []string, gen int64, snap string, sts []seedStatus) *seedBuilder {
	mode := byte(0)
	if nilRuns {
		mode = 4
	}
	sb.b = append(sb.b, 9, mode)
	sb.head(shaPool, head)
	sb.b = append(sb.b, byte(len(runs)))
	for _, r := range runs {
		sb.b = append(sb.b, idxOf(namePool, r.name), idxOf(idPool, r.id), 0, 0)
	}
	mask := func(names []string) byte {
		var m byte
		for _, n := range names {
			m |= 1 << idxOf(namePool, n)
		}
		return m
	}
	sb.b = append(sb.b, mask(failing), mask(cancelled), idxOf(genPool, gen), idxOf(snapPool, snap), byte(len(sts)))
	for _, st := range sts {
		sb.b = append(sb.b, idxOf(contextPool, st.ctx), idxOf(statePool, st.state), idxOf(createdPool, st.created), 0)
	}
	return sb
}

func (sb *seedBuilder) redeliverSettle(i int) *seedBuilder {
	sb.b = append(sb.b, 9, 0x80|byte(i))
	return sb
}

func (sb *seedBuilder) redeliverPush(i int) *seedBuilder { sb.b = append(sb.b, 15, byte(i)); return sb }

func (sb *seedBuilder) reopen(head string) *seedBuilder {
	sb.b = append(sb.b, 13)
	sb.head(shaPool, head)
	return sb
}

func (sb *seedBuilder) read(mergeability record.Mergeability, state record.MergeState, at int64) *seedBuilder {
	sb.b = append(sb.b, 14, idxOf(mergeabPool, mergeability), idxOf(mstatePool, state), idxOf(clockPool, at), 1, 1, 1, 1, 1)
	return sb
}

// spikeSeeds are the committed corpus: each input kind, each branch the comparison is for, and
// each bound of the fold reached at least once.
func spikeSeeds() map[string][]byte {
	red := []seedRun{{"A", 1}}
	seeds := map[string][]byte{}
	add := func(name string, sb *seedBuilder) { seeds[name] = sb.b }

	// Each input kind on its own.
	add("push", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false))
	add("sync-chained", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).sync("h2", "h1", "a", 2e9))
	add("sync-run", (&seedBuilder{}).start("h1").sync("h2", "h1", "a", 2e9).push("h2", "h1", "a", false))
	add("close", (&seedBuilder{}).start("h1").close("h3", 3e9))
	add("settle", (&seedBuilder{}).start("h1").settle(cur, false, red, []string{"A"}, nil, 1, "s1", []seedStatus{{"x", record.CommitStatusFailure, 1e9}}))
	add("reopen", (&seedBuilder{}).start("h1").settle(cur, false, red, []string{"A"}, nil, 1, "s1", nil).reopen("h1").redeliverSettle(0))
	add("read", (&seedBuilder{}).start("h1").read(record.MergeabilityMergeable, record.MergeStateClean, 2e9).sync("h2", "h1", "a", 3e9))
	// The two histories that made the CI judgement depend on where a push fell before INFRA-6661:
	// a settlement delivered again after a renumbered one (redundantSettlement), and a reopen that
	// names no head where a push names none either (Reopen).
	gen5 := []seedRun{{"A", 1}}
	gen3 := []seedRun{{"A", 1}, {"B", 1}}
	add("redelivery-push-first", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).sync("h2", "h1", "a", 2e9).
		settle(cur, false, gen5, nil, nil, 5, "s3", nil).settle(cur, false, gen3, nil, nil, 3, "s1", nil).redeliverSettle(0))
	add("redelivery-push-last", (&seedBuilder{}).start("h1").sync("h2", "h1", "a", 2e9).
		settle(cur, false, gen5, nil, nil, 5, "s3", nil).settle(cur, false, gen3, nil, nil, 3, "s1", nil).redeliverSettle(0).
		push("h2", "h1", "a", false))
	add("empty-reopen-push-first", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).close("h2", 0).
		push("", "h2", "a", false).reopen(""))
	add("empty-reopen-push-last", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).close("h2", 0).
		reopen("").push("", "h2", "a", false))
	// Late synchronizes naming the moves they skipped (NameMove, gapPath's timed branch).
	add("named-gap", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 3e9).sync("h2", "h1", "a", 2e9).push("h4", "h3", "a", false).sync("h4", "h3", "a", 3e9))
	add("named-gap-zero", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "b", 0).sync("h2", "h1", "a", 0).sync("h3", "h2", "b", 0))
	// A branch returning to a commit, a loop, a deletion, a push that names no before.
	add("return-loop", (&seedBuilder{}).start("h1").sync("h2", "h1", "a", 1e9).sync("h3", "h2", "a", 2e9).sync("h2", "h3", "a", 3e9).
		push("h2", "h1", "a", false).push("h3", "h2", "a", false).push("h2", "h3", "a", false).
		push(record.NoCommit, "h2", "a", false).push("h4", "", "b", true).sync("h4", "", "", 4e9))
	// Settlements: stale, statuses only, mixed, of another head, remembered after a move back.
	add("settlements", (&seedBuilder{}).start("h1").
		settle(cur, false, []seedRun{{"A", 2}, {"B", 1}}, []string{"A"}, nil, 2, "s2", []seedStatus{{"x", record.CommitStatusSuccess, 2e9}}).
		settle(cur, false, []seedRun{{"A", 1}}, nil, nil, 1, "s1", []seedStatus{{"x", record.CommitStatusFailure, 3e9}}).
		settle(cur, false, []seedRun{{"A", 3}, {"B", 0 + 1}}, nil, []string{"B"}, 1, "s1", nil).
		settle("h2", true, nil, []string{"C"}, nil, 4, "s0", nil).
		sync("h2", "h1", "a", 2e9).settle(cur, false, red, nil, nil, 1, "s0", nil).
		sync("h1", "h2", "a", 3e9).redeliverSettle(1).redeliverSettle(0))
	// Bounds: more than maxWaitingPushes pairs, more than maxCopies copies (maxRepeats), more
	// than maxSettledHeads heads, more than maxRunSteps steps in one run, more than maxMoves moves.
	waiting := (&seedBuilder{}).start("h0")
	for i := range 19 {
		waiting.push(fmt.Sprintf("h%d", 1+(i%19)), fmt.Sprintf("h%d", 1+((i+5)%19)), "a", false)
	}
	add("bound-waiting", waiting)
	copies := (&seedBuilder{}).start("h0")
	for range 19 {
		copies.push("h2", "h1", "a", false)
	}
	copies.sync("h1", "h0", "a", 1e9).push("h1", "h0", "a", false).sync("h2", "h1", "a", 2e9)
	for range 19 {
		copies.redeliverPush(0)
	}
	add("bound-copies", copies)
	heads := (&seedBuilder{}).start("h0")
	for i := 1; i < 20; i++ {
		heads.close(fmt.Sprintf("h%d", i), 0).settle(cur, false, []seedRun{{"A", int64(1 + i%6)}}, nil, nil, 1, "s1", nil)
	}
	heads.close("h1", 0).settle(cur, false, red, nil, nil, 1, "s1", nil)
	add("bound-settled", heads)
	steps := (&seedBuilder{}).start("h0").sync("h1", "h0", "a", 1e9)
	for i := range 40 {
		steps.settle(cur, false, []seedRun{{"A", int64(1 + i%6)}}, nil, nil, int64(i%6), "s1", nil).close(fmt.Sprintf("h%d", 2+i%17), 0)
	}
	steps.push("h1", "h0", "a", false)
	add("bound-run", steps)
	moves := (&seedBuilder{}).start("h0")
	for i := range 40 {
		a, b := fmt.Sprintf("h%d", i%19), fmt.Sprintf("h%d", (i+1)%19)
		moves.push(b, a, "a", false).sync(b, a, "a", int64(1+i%12)*1e9)
	}
	add("bound-moves", moves)
	// A synchronize that names its before and no sender (beforeChain, oldestOfEachMove), taking
	// the oldest repeat of a move the branch made twice.
	add("before-no-sender", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).sync("h2", "h1", "a", 1e9).
		push("h1", "h2", "a", false).sync("h1", "h2", "a", 2e9).push("h2", "h1", "b", false).push("h3", "h2", "b", false).
		sync("h3", "h2", "", 3e9).sync("h4", "h3", "", 4e9).push("h4", "h3", "a", false))
	// A move's repeats past maxRepeats while a run is open (withoutCopies in ApplyPushDropping),
	// and a move made again whose earlier record queued repeats (withoutCopies in madeMoves).
	repeats := (&seedBuilder{}).start("h0").push("h1", "h0", "a", false).sync("h1", "h0", "a", 1e9)
	for range 18 {
		repeats.push("h2", "h1", "a", false)
	}
	repeats.sync("h2", "h1", "a", 2e9).sync("h3", "h2", "a", 3e9)
	for range 3 {
		repeats.redeliverPush(1)
	}
	repeats.push("h3", "h2", "a", false).push("h1", "h2", "b", false).sync("h1", "h2", "b", 4e9).sync("h2", "h1", "a", 5e9)
	add("repeats-in-run", repeats)
	// The same late synchronize delivered twice (namedAlready, sameName), and three skipped moves
	// whose late synchronizes arrive out of order, two of them in one GitHub second (gapPath's
	// tied orders).
	add("named-again", (&seedBuilder{}).start("h1").push("h2", "h1", "a", false).sync("h3", "h2", "b", 3e9).
		sync("h2", "h1", "a", 2e9).sync("h2", "h1", "a", 2e9).push("h3", "h2", "b", false))
	add("gap-ties", (&seedBuilder{}).start("h1").sync("h4", "h3", "b", 5e9).sync("h3", "h2", "b", 3e9).
		sync("h2", "h1", "a", 3e9).push("h3", "h2", "b", false).push("h2", "h1", "a", false).push("h4", "h3", "b", false).
		sync("h5", "h4", "c", 6e9).push("h5", "h4", "c", false))
	return seeds
}

// TestSpikeWriteSeeds writes the seed corpus when SPIKE_WRITE_SEEDS is set.
func TestSpikeWriteSeeds(t *testing.T) {
	if os.Getenv("SPIKE_WRITE_SEEDS") == "" {
		t.Skip("SPIKE_WRITE_SEEDS unset")
	}
	dir := "testdata/fuzz/FuzzClassifyModel"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, b := range spikeSeeds() {
		body := fmt.Sprintf("go test fuzz v1\n[]byte(%q)\n", b)
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
