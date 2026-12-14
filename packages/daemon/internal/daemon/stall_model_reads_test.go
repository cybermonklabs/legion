package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The reads the model owes (stall_notice.qnt's LADDER, HANDOFF, START and ONCE). ONCE is the one
// read a push to the base owes an issue in merging (classify.MergeStateReadOnce, BaseRead.Once).
const (
	smLadder  = "ladder"
	smHandoff = "handoff"
	smStart   = "start"
	smOnce    = "once"
)

// The model's steps after which the code's read scheduler reads: each names the request the code
// makes for it.
const (
	// applyHeadEvent: the synchronize (or the opened, before the record holds the pull request),
	// which asks a ladder of one pull request (workflow's askMergeState, queueMergeState).
	smHeadEvent = "head event"
	// reopen: the reopened pull request's opened, which asks a ladder too.
	smReopen = "reopen"
	// applyBaseEvent: the push to the base, which asks the base's batch for each open pull request
	// of an issue in the workflow (workflow's basePush, queueBaseMergeStates).
	smBasePush = "base push"
	// advance, moveBack and review: a worker's completion, which reads its issue's pull request once
	// (handoffCompleted, readHandedOff).
	smHandoffRead = "handoff"
	// restart: the daemon's start, which reads every open pull request once (readIssuesAtStart).
	smStartRead = "start"
	// confirmRow: the durable second read of a first CONFLICTING read (conflictConfirm).
	smSecondRead = "second read"
)

func smContains(owed []string, read string) bool { return slices.Contains(owed, read) }

// smHeadMoveRead is the model's headMoveRead under the rules that merge (MAIN_RULES false).
func smHeadMoveRead(p string) bool { return p != "done" }

// smBasePushRead is the model's basePushRead under the rules that merge.
func smBasePushRead(p string) bool { return p != "done" }

// smAnswerOf is the model's answerOf: GitHub's answer for the head it holds.
func smAnswerOf(g smGitHub) smAnswer {
	m := "MERGEABLE"
	switch {
	case !g.computed:
		m = "UNKNOWN"
	case g.conflicts:
		m = "CONFLICTING"
	}
	return smAnswer{head: g.head, mergeable: m, ci: g.ci}
}

// smOwedBy is what the model's step from pre adds to the reads owed, the step's own and nothing of
// what was owed before it: applyHeadEvent and reopen a ladder where the pull request is open (a
// reopen's is) and the issue in the workflow; applyBaseEvent a ladder of a recorded open pull
// request of an issue in the workflow; a move or a technical review the handoff's read; a restart
// the start read of an open pull request, or of the branch of a task that has started with none
// recorded (startOwes).
func smOwedBy(action string, pre smState, selected ...int) []string {
	k := 0
	if len(selected) != 0 {
		k = selected[0]
	}
	x := pre.rec
	switch action {
	case "applyHeadEvent":
		if x.prState == "open" && smHeadMoveRead(x.phase) {
			return []string{smLadder}
		}
	case "reopen":
		if smHeadMoveRead(x.phase) {
			return []string{smLadder}
		}
	case "applyBaseEvent":
		if x.head >= 0 && x.prState == "open" && smBasePushRead(x.phase) && len(pre.netBases) > k && pre.netBases[k] != x.baseMoved {
			if x.phase == "merging" && !smContains(pre.owed, smLadder) {
				return []string{smOnce}
			}
			return []string{smLadder}
		}
	case "advance", "moveBack", "review":
		if smWorkerCompletion(action, pre) {
			return []string{smHandoff}
		}
	case "restart":
		if x.prState == "open" && (x.head >= 0 || slices.Contains(pre.line, x.phase)) {
			return []string{smStart}
		}
	}
	return nil
}

func smSelectedEvent(s smState) int {
	if _, ok := s.picks["k"]; !ok {
		return 0
	}
	d := &smDecoder{}
	return d.int(d.pick(s, "k"))
}

func smUnion(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	if out == nil {
		out = []string{}
	}
	return out
}

// smReadStep is the model's readWith from pre, with the rules read failing or not: the reads owed
// after it, the answer it holds, and whether it followed the head.
func smReadStep(pre smState, ruleFail bool) (owed []string, ans smAnswer, follows bool) {
	x, g := pre.rec, pre.gh
	ans = smAnswerOf(g)
	ans.rulesUnread = ruleFail && ans.mergeable == "CONFLICTING"
	follows = g.head > x.head
	owed = []string{}
	if (ans.mergeable == "UNKNOWN" && (smContains(pre.owed, smLadder) || smContains(pre.owed, smStart) || smContains(pre.owed, smOnce))) || (follows && smHeadMoveRead(x.phase)) {
		owed = []string{smLadder}
	}
	return owed, ans, follows
}

// smLeft is the model's confirmRowWith's left: the second read ends with no read.
func smLeft(x smRecord, g smGitHub) bool {
	return x.prState != "open" || x.head != x.firstHead || g.state != "open"
}

// smMergeComesNext is the model's mergeComesNext on line.
func smMergeComesNext(p string, line []string) bool {
	switch p {
	case "retro", "merging":
		return true
	case "accepting":
		at := slices.Index(line, "accepting")
		return at >= 0 && at+1 < len(line) && (line[at+1] == "retro" || line[at+1] == "merging")
	}
	return false
}

// readsHeadChecks is classify.ConflictReadsHeadChecks in the model's terms: wherever the base's
// rules decide a confirmed conflict (no round defers it and the merge does not come next), and in
// reviewing itself after a technical handoff at the head.
func (x smRecord) readsHeadChecks() bool {
	if x.phase != "testing" && x.phase != "reviewing" && !smMergeComesNext(x.phase, x.line) {
		return true
	}
	return !x.held && x.phase == "reviewing" && x.reviewed == x.head
}

// smHeadChecksCall is whether the code's read of x's pull request that answers ans makes a second
// call to GitHub, for the whole GraphQL answer with the head's checks (readMergeabilityAnswer): a
// CONFLICTING answer of the record's head, where the record holds a first conflicting read or
// names the head conflicting, and the decision reads those checks. The model's read is one read
// either way, and its answer carries the head's checks.
func smHeadChecksCall(x smRecord, ans smAnswer) bool {
	return ans.mergeable == "CONFLICTING" && ans.head == x.head && (x.conflicting == x.head || x.firstHead >= 0) && x.readsHeadChecks()
}

// smApplied is x once the code applied ans as the model's readMergeability does, in the fields
// smHeadChecksCall reads of a later read: the first conflicting read and the conflicting head.
func smApplied(x smRecord, ans smAnswer) smRecord {
	if ans.head != x.head {
		return x
	}
	switch ans.mergeable {
	case "CONFLICTING":
		if x.conflicting != x.head && x.firstHead != x.head {
			x.firstHead = x.head
		}
	case "MERGEABLE":
		if x.conflicting == x.head {
			x.conflicting = -1
		}
		x.firstHead = -1
	}
	return x
}

// smWay is how the code makes the first of the reads a step owes. A head event's and a reopen's
// climb the pull request's own ladder, which climbs again once that read is applied for the ladder
// a followed head's synchronize owes (mergeStateRun.asked). A handoff's, the start's and the second
// read are one read of their own (readRecordedPullRequest, conflictConfirm), and a base push's is
// the base's batch (readChunk); the ladder a head they follow owes climbs beside them at once. The
// base's batch makes no call for the head's checks: its answer carries them.
type smWay int

const (
	smClimb smWay = iota
	smOwnRead
	smBatch
)

// smWayOf is the way the code makes the first read after a step of trigger.
func smWayOf(trigger string) smWay {
	switch trigger {
	case smHeadEvent, smReopen:
		return smClimb
	case smBasePush:
		return smBatch
	}
	return smOwnRead
}

// smReads is what the code's reads of GitHub come to by the model's reads (smPredict). answers is
// the model's reads, each of which the code hands the engine as one merge state. headChecks is the
// fewest and the most calls the code makes beside them for the head's checks (smHeadChecksCall),
// which hand the engine nothing: a read beside another makes one wherever the record held a first
// conflicting read or named the head conflicting before either read, and may where only the other
// read's answer gives it one, as that answer can be applied before or after it looks. forever is a
// ladder that reads for as long as GitHub answers unknown.
type smReads struct {
	answers    int
	headChecks [2]int
	forever    bool
}

// smPredict is the model's reads from record x with GitHub held at g and only owed owed, the first
// made the way way names: how many it makes before nothing is owed, with the calls for the head's
// checks the code makes beside them, or forever when a ladder reads an `unknown` answer, which it
// then reads again for as long as GitHub answers it. A read is enabled while the record and GitHub
// hold the pull request open (readWith).
func smPredict(x smRecord, g smGitHub, owed []string, way smWay) smReads {
	var r smReads
	unapplied := x
	for len(owed) > 0 {
		if x.prState != "open" || g.state != "open" {
			return r
		}
		next, ans, follows := smReadStep(smState{rec: x, gh: g, owed: owed}, false)
		if follows {
			x.head, unapplied.head = g.head, g.head
		}
		switch {
		case r.answers == 0 && way == smBatch:
			// The batch's answer carries the head's checks.
		case smHeadChecksCall(unapplied, ans), way == smClimb && smHeadChecksCall(x, ans):
			r.headChecks[0]++
			r.headChecks[1]++
		case smHeadChecksCall(x, ans):
			r.headChecks[1]++
		}
		r.answers++
		if ans.mergeable == "UNKNOWN" && slices.Equal(next, []string{smLadder}) && slices.Equal(owed, []string{smLadder}) {
			r.forever = true
			return r
		}
		x = smApplied(x, ans)
		owed = next
	}
	return r
}

// smCheckOwedStep holds the Go statement of the reads a step owes, and of readWith and
// confirmRowWith, to the model's own step from pre to post.
func smCheckOwedStep(pre, post smState) error {
	d := &smDecoder{}
	switch post.action {
	case "applyHeadEvent", "reopen", "applyBaseEvent", "advance", "moveBack", "review":
		if want := smUnion(pre.owed, smOwedBy(post.action, pre, smSelectedEvent(post))); !slices.Equal(want, post.owed) {
			return fmt.Errorf("the Go statement says the step owes %v, so %v; the model's step left %v", smOwedBy(post.action, pre), want, post.owed)
		}
	case "restart":
		if want := smUnion(nil, smOwedBy(post.action, pre)); !slices.Equal(want, post.owed) {
			return fmt.Errorf("the Go statement says a restart owes %v; the model's step left %v", want, post.owed)
		}
	case "read":
		ruleFail := d.bool(d.pick(post, "ruleFail"))
		if d.err != nil {
			return d.err
		}
		owed, ans, follows := smReadStep(pre, ruleFail)
		if !slices.Equal(owed, post.owed) || len(post.inflight) != len(pre.inflight)+1 {
			return fmt.Errorf("the Go statement of readWith leaves %v owed and one answer more; the model's step left %v owed and %d answers after %d",
				owed, post.owed, len(post.inflight), len(pre.inflight))
		}
		got := post.inflight[len(post.inflight)-1]
		if got.head != ans.head || got.mergeable != ans.mergeable || got.rulesUnread != ans.rulesUnread {
			return fmt.Errorf("the Go statement of readWith answers %+v; the model's step holds %+v", ans, got)
		}
		if wantHead := pre.rec.head; follows {
			wantHead = pre.gh.head
			if post.rec.head != wantHead {
				return fmt.Errorf("the Go statement of readWith follows the head to %d; the model's record holds %d", wantHead, post.rec.head)
			}
		}
	case "confirmRow":
		giveUp := d.bool(d.pick(post, "giveUp"))
		if d.err != nil {
			return d.err
		}
		x := pre.rec
		ans := smAnswerOf(pre.gh)
		// A read that finds GitHub at a newer head follows it first, and the synchronize it
		// applies owes a ladder of its own, as readWith's does.
		follows := !smLeft(x, pre.gh) && pre.gh.head > x.head
		followOwed := pre.owed
		if follows && smHeadMoveRead(x.phase) {
			followOwed = smUnion(pre.owed, []string{smLadder})
		}
		if follows && post.rec.head != pre.gh.head {
			return fmt.Errorf("the Go statement of confirmRowWith follows the head to %d; the model's record holds %d", pre.gh.head, post.rec.head)
		}
		switch {
		case smLeft(x, pre.gh):
			if post.rec.firstRow || len(post.inflight) != len(pre.inflight) || !slices.Equal(post.owed, pre.owed) {
				return fmt.Errorf("the Go statement of confirmRowWith ends the row with no read; the model's step left row %t, %d answers, %v owed",
					post.rec.firstRow, len(post.inflight), post.owed)
			}
		case ans.mergeable == "UNKNOWN":
			wantOwed, wantFirst := followOwed, x.firstHead
			if giveUp {
				wantOwed, wantFirst = smUnion(followOwed, []string{smLadder}), -1
			}
			if !slices.Equal(smUnion(nil, wantOwed), post.owed) || post.rec.firstHead != wantFirst || len(post.inflight) != len(pre.inflight) {
				return fmt.Errorf("the Go statement of confirmRowWith reads unknown (give up %t): %v owed, first read %d; the model's step left %v, %d, %d answers",
					giveUp, wantOwed, wantFirst, post.owed, post.rec.firstHead, len(post.inflight))
			}
		default:
			if post.rec.firstRow || len(post.inflight) != len(pre.inflight)+1 || post.inflight[len(post.inflight)-1].mergeable != ans.mergeable ||
				!slices.Equal(smUnion(nil, followOwed), post.owed) {
				return fmt.Errorf("the Go statement of confirmRowWith reads %s, owes %v and ends the row; the model's step left row %t, %v owed and answers %+v",
					ans.mergeable, followOwed, post.rec.firstRow, post.owed, post.inflight)
			}
		}
	}
	return nil
}

// smReadCase is one step of the model after which the code reads: the step's trigger, the model's
// states before and after it, the head a head event names, and what the step owes.
type smReadCase struct {
	trigger   string
	pre, post smState
	head      int
	owes      []string
	where     string
}

func (c smReadCase) key() string {
	p := func(x smRecord) string {
		return fmt.Sprintf("%s/%s/%d/%d/%d/%t/%+v/held=%t/base=%d", x.phase, x.prState, x.head, x.conflicting, x.firstHead, x.firstRow, x.ask, x.held, x.baseMoved)
	}
	return fmt.Sprintf("%s|%s|%s|%+v|%d|%v", c.trigger, p(c.pre.rec), p(c.post.rec), c.pre.gh, c.head, c.owes)
}

// smWorkerCompletion is whether the model's move from pre is a worker's completion, which the API's
// handoff route records and after which it asks the read of the issue's pull request
// (api's handoff, handoffCompleted): the implementer's, the tester's and the retro's completion,
// the tester's fail, and the reviewer's technical review. A review's approval or request for changes
// (PullRequestReview), the architect's sign-off or return, the implementer's move back from its
// retro, and the first phase's start are no completion of the handoff route.
func smWorkerCompletion(action string, pre smState) bool {
	switch action {
	case "review":
		return true
	case "advance":
		return slices.Contains([]string{"planning", "implementing", "testing", "retro"}, pre.rec.phase)
	case "moveBack":
		return pre.rec.phase == "testing"
	}
	return false
}

// TestStallNoticeReadsAgreeWithTheModel holds the daemon's read scheduler to the reads the
// stall-notice model owes (dispatch://INFRA-6565/spec#b-r-conformance, the reads' part): the ladder
// of one pull request (queueMergeState, climbMergeState, then followOnBase), the base's batch
// (queueBaseMergeStates, climbBase, readBase, followBase), the handoff's read (readHandedOff,
// readIssuePullRequest, followHead), the start read (readIssuesAtStart) and the second read of a
// first CONFLICTING read (conflictConfirm, conflictReadLeft).
//
// For each step of the model's conformance traces after which the code reads - a head event, a
// reopen, a push to the base, a worker's completion, a restart, a second read - a database holds the
// model's record, a GitHub stand-in answers each read as the model's GitHub stands (`unknown` until
// it computed the head, then CONFLICTING or MERGEABLE for the head it holds), and the code takes
// the step as the daemon takes it: the fact through the workflow engine wired to the runtime's
// queues, handoffCompleted, readIssuesAtStart, or the second read's outbox row. The reads it then
// makes of GitHub, with GitHub held, are compared with the reads the model owes from that step with
// GitHub held (smPredict): none, one, two (a read that follows a head, then the ladder the followed
// synchronize owes), or reads that never end while GitHub answers `unknown`. The code hands the
// engine one merge state for each of the model's reads, and makes no other call of GitHub's merge
// state but the call for the head's checks that a read finding the head conflicting makes where
// the decision reads them (smHeadChecksCall), which the model's read carries in its one answer.
// Every answer it hands the engine (intake.PullRequestMergeability) must be GitHub's answer for the
// head GitHub holds, and a followed head must be applied, as the synchronize its webhook would have
// carried, before the answer. The model's rules are stated here in Go, and each step of the traces
// that owes, reads or confirms checks that statement against the model's own transition.
func TestStallNoticeReadsAgreeWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("TestStallNoticeReadsAgreeWithTheModel needs PostgreSQL: set LEGION_TEST_PG_DSN; the model replay does not skip")
	}
	traces := smTraces(t)
	cases := map[string]smReadCase{}
	var order []string
	checked := map[string]int{}
	for _, trace := range traces {
		for i := 1; i < len(trace.states); i++ {
			pre, post := trace.states[i-1], trace.states[i]
			if err := smCheckOwedStep(pre, post); err != nil {
				t.Fatalf("%s state %d (%s): %v\n  record before %+v\n  GitHub %+v", trace.name, post.index, post.action, err, pre.rec, pre.gh)
			}
			checked[post.action]++
			c := smReadCase{pre: pre, post: post, head: -1, owes: smOwedBy(post.action, pre, smSelectedEvent(post)), where: fmt.Sprintf("%s state %d", trace.name, post.index)}
			switch post.action {
			case "applyHeadEvent":
				c.trigger, c.head = smHeadEvent, pre.netHeads[smSelectedEvent(post)]
			case "reopen":
				c.trigger = smReopen
			case "applyBaseEvent":
				c.trigger = smBasePush
			case "advance", "moveBack", "review":
				c.trigger = smHandoffRead
			case "restart":
				c.trigger = smStartRead
			case "confirmRow":
				c.trigger = smSecondRead
			default:
				continue
			}
			if _, seen := cases[c.key()]; !seen {
				cases[c.key()] = c
				order = append(order, c.key())
			}
		}
	}
	for _, step := range []string{"applyHeadEvent", "applyBaseEvent", "read", "confirmRow", "restart", "advance", "review"} {
		if checked[step] == 0 {
			t.Fatalf("the traces take no %s step, so the Go statement of its reads was checked against nothing", step)
		}
	}
	t.Logf("the Go statement of the reads each step owes agrees with the model's steps %v; %d distinct steps to read after", checked, len(cases))

	var mu sync.Mutex
	count := map[string]map[string]int{}
	reads := map[string][2]int{}
	start := time.Now()
	t.Run("steps", func(t *testing.T) {
		for n, key := range order {
			c := cases[key]
			t.Run(fmt.Sprintf("%03d %s in %s", n, c.trigger, c.post.rec.phase), func(t *testing.T) {
				t.Parallel()
				outcome, rest, batch := smReadOnce(t, c)
				mu.Lock()
				if count[c.trigger] == nil {
					count[c.trigger] = map[string]int{}
				}
				count[c.trigger][outcome]++
				total := reads[c.trigger]
				total[0], total[1] = total[0]+rest, total[1]+batch
				reads[c.trigger] = total
				mu.Unlock()
			})
		}
	})
	t.Logf("read after %d steps in %s", len(order), time.Since(start).Round(time.Millisecond))
	var lines []string
	for _, trigger := range []string{smHeadEvent, smReopen, smBasePush, smHandoffRead, smStartRead, smSecondRead} {
		lines = append(lines, fmt.Sprintf("%s: %v; reads REST=%d batch=%d", trigger, count[trigger], reads[trigger][0], reads[trigger][1]))
	}
	t.Logf("reads compared, by step and by what the model owed:\n  %s", strings.Join(lines, "\n  "))
	var none []string
	for _, want := range []struct{ trigger, outcome string }{
		{smHeadEvent, "no read"}, {smHeadEvent, "one read"}, {smHeadEvent, "reads while unknown"},
		{smBasePush, "no read"}, {smBasePush, "one read"}, {smBasePush, "reads while unknown"},
		{smHandoffRead, "one read"}, {smHandoffRead, "two reads"}, {smStartRead, "one read"}, {smStartRead, "reads while unknown"},
		{smSecondRead, "no read"}, {smSecondRead, "one read"}, {smSecondRead, "reads while unknown"},
	} {
		if count[want.trigger][want.outcome] == 0 {
			none = append(none, want.trigger+" with "+want.outcome)
		}
	}
	if len(none) > 0 && !t.Failed() {
		t.Errorf("the traces reached no %s", strings.Join(none, "; "))
	}
	t.Run("running histories", smReadHistories)
}

// smReadUnit is the read scheduler's wait between two reads in the test (mergeStateRetry), and
// smQuiet how long a scheduler that owes no more reads is watched for one: past the longest wait
// of the reads after a ladder (mergeStateFollowWaits of the unit), with room for a busy box.
const (
	smReadUnit = 5 * time.Millisecond
	smQuiet    = 2*mergeStateFollowWaits*smReadUnit + 400*time.Millisecond
)

// smIssue is the issue every read is of: readRuntime's CAPTURE-1, its pull request #86 on main of
// acme/widgets.
const smIssue = "CAPTURE-1"

// smFact is one fact the code handed the engine: its kind, the head it names and, for a merge
// state, `mergeable`.
type smFact struct {
	number          int
	kind, mergeable string
	head            int
	base            string
	rules           *smRules
}

// smFacts records each fact the runtime applies before the engine applies it (intake.Handler).
type smFacts struct {
	mu    sync.Mutex
	facts []smFact
}

func (h *smFacts) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	var f smFact
	switch fact := fact.(type) {
	case intake.PullRequestMergeability:
		f = smFact{kind: "mergeability", head: smHeadOf(fact.HeadSHA), mergeable: string(fact.Mergeable)}
		f.number = fact.Number
		f.base = fact.Base
		if fact.Rules != nil {
			f.rules = &smRules{unread: fact.Rules.Unread != "", strict: fact.Rules.Strict, required: len(fact.Rules.Required) > 0}
		}
	case intake.PullRequestSynchronized:
		f = smFact{kind: "synchronize", head: smHeadOf(fact.HeadSHA)}
		f.number = fact.Number
	case intake.PullRequestOpened:
		f = smFact{kind: "opened", head: smHeadOf(fact.HeadSHA)}
		f.number = fact.Number
	case intake.ConflictConfirmDone:
		f = smFact{kind: "second read done", head: smHeadOf(fact.Head)}
	default:
		return intake.Result{}, nil
	}
	h.mu.Lock()
	h.facts = append(h.facts, f)
	h.mu.Unlock()
	return intake.Result{}, nil
}

func (h *smFacts) snapshot() []smFact {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.facts)
}

// smReadRig is the code's read scheduler over a database holding a model state's record, against
// a GitHub stand-in that answers as the model's GitHub stands, counting the reads of the pull
// request's merge state: REST reads of #86 and batch queries that ask for it.
type smReadRig struct {
	t      *testing.T
	pool   *store.Pool
	w      *workflowRuntime
	runner *outbox
	logs   *syncBuffer
	facts  *smFacts
	rest   atomic.Int32
	batch  atomic.Int32
	lookup atomic.Int32
}

func (r *smReadRig) reads() int { return int(r.rest.Load() + r.batch.Load()) }

// answers is how many merge states the code has handed the engine (intake.PullRequestMergeability).
func (r *smReadRig) answers() int {
	n := 0
	for _, f := range r.facts.snapshot() {
		if f.kind == "mergeability" {
			n++
		}
	}
	return n
}

// smPullJSON is GitHub's REST answer for #86 as the model's GitHub g stands, its clock one second
// on for each head.
func smPullJSON(g smGitHub, numbers ...int) string {
	number := smNumber
	if len(numbers) != 0 {
		number = numbers[0]
	}
	mergeable, state := "null", "unknown"
	if g.computed {
		mergeable, state = "true", "clean"
		if g.conflicts {
			mergeable, state = "false", "dirty"
		}
	}
	open, merged := "open", false
	if g.state != "open" {
		open, merged = "closed", g.state == "merged"
	}
	updated := smClock.Add(time.Duration(g.head+1) * time.Second).Format(time.RFC3339)
	return fmt.Sprintf(`{"number":%d,"state":%q,"merged":%t,"base":{"ref":"main","repo":{"full_name":%q}},"head":{"ref":"legion/%s","sha":%q,"repo":{"full_name":%q}},"mergeable":%s,"mergeable_state":%q,"requested_reviewers":[],"requested_teams":[],"updated_at":%q}`,
		number, open, merged, smRepo, smIssue, smSHA(g.head), smRepo, mergeable, state, updated)
}

// smClock is the clock of the record's head (record.PullRequest.HeadUpdatedAt): GitHub's updated_at
// of each head is after it.
var smClock = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)

// newSMReadRig seeds x, the model's record, and answers GitHub as g stands under the base's rules.
func newSMReadRig(t *testing.T, x smRecord, g smGitHub, rules smRules) *smReadRig {
	t.Helper()
	r := &smReadRig{t: t, pool: isolatedOutboxPool(t), logs: &syncBuffer{}, facts: &smFacts{}}
	smSeedRecord(t, r.pool, x)
	pull := smPullJSON(g)
	rulesBody := `[]`
	if rules.required || rules.strict {
		checks := `[]`
		if rules.required {
			checks = `[{"context":"ci"}]`
		}
		rulesBody = fmt.Sprintf(`[{"type":"required_status_checks","parameters":{"required_status_checks":%s,"strict_required_status_checks_policy":%t}}]`, checks, rules.strict)
	}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			r.rest.Add(1)
			_, _ = io.WriteString(w, pull)
		case "/repos/acme/widgets/pulls":
			r.lookup.Add(1)
			if g.state == "open" {
				_, _ = io.WriteString(w, "["+pull+"]")
			} else {
				_, _ = io.WriteString(w, `[]`)
			}
		case "/graphql":
			asked := readBatchRequest(t, req)
			if slices.Contains(asked, smNumber) {
				r.batch.Add(1)
			}
			status, body := graphQLAnswerOf(t, pullAnswer{body: pull}, asked)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case "/repos/acme/widgets/pulls/86/reviews":
			_, _ = io.WriteString(w, `[]`)
		case "/repos/acme/widgets/activity":
			_, _ = io.WriteString(w, `[]`)
		case "/repos/acme/widgets/rules/branches/main":
			if rules.unread {
				http.Error(w, "rules unavailable", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, rulesBody)
		case "/repos/acme/widgets/branches/main":
			_, _ = io.WriteString(w, `{"name":"main","protected":false}`)
		default:
			http.NotFound(w, req)
		}
	}})
	r.w = readRuntime(r.pool, api, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.w.handedOff = newWakeSetBy(compareTaskReads)
	r.w.mergeStateRetry = smReadUnit
	r.w.handlers = []intake.Handler{r.facts, r.w.engine}
	r.runner = secondReadRunner(r.w)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.w.readMergeStates(ctx)
	go r.w.readHandedOff(ctx)
	return r
}

// smSeedRecord records CAPTURE-1 as the model's record x holds it: in its phase on the model's line,
// its implementer's completion recorded once the issue is past implementing, and its pull request
// at the model's head with the model's first read, confirmed conflict and merge forward.
func smSeedRecord(t *testing.T, pool *store.Pool, x smRecord) {
	t.Helper()
	smSeedRecordAt(t, pool, x, smIssue, smNumber)
}

func smSeedRecordAt(t *testing.T, pool *store.Pool, x smRecord, key string, number int) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	issue := record.Issue{Key: key, Repo: smRepo, DefaultBranch: "main", GitHubRepo: smRepo, Tree: key, Project: "CAPTURE", Title: "root",
		Phase: phase.Phase(x.phase), Generation: 1, Status: smStatus(x.phase), Rank: "U"}
	if x.phase == "awaiting_children" && !x.held {
		waited := smClock
		issue.ChildrenWait, issue.ChildrenWaitedAt = &record.ChildrenWait{Start: phase.Testing, Task: "model held start", Reason: "model child wait", Since: waited}, &waited
	}
	if x.held {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Phase(x.phase)}
	}
	if !x.inWorkflow() {
		until := time.Now().Add(time.Hour)
		issue.Status, issue.LingerUntil = "done", &until
	}
	implementing := slices.Index(x.line, "implementing")
	past := x.phase == "done" || (implementing >= 0 && slices.Index(x.line, x.phase) > implementing)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		implementer := record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim"}
		if past {
			implementer.HandoffCommit = smSHA(0)
		}
		if err := records.PutPhase(ctx, tx, implementer); err != nil {
			return err
		}
		if x.phase == "reviewing" && x.reviewed >= 0 {
			// The reviewer's technical handoff at the model's reviewed head with no decision, which a
			// read that finds the head conflicting in reviewing reads (classify.ReviewedConflictingHead).
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "reviewer-claim",
				HandoffCommit: smSHA(x.reviewed), HandoffRecord: fmt.Sprintf("review-%d", x.reviewed), HandoffVersion: 1}); err != nil {
				return err
			}
		}
		// The task walks the model's line (env.line): the default steps whose phases the line holds.
		// An issue the model stands in a phase off its line has not started its task, as the model's
		// restart reads no branch of it.
		roles := planwords.BuiltinRoles()
		var steps []record.PlanStep
		place := record.TaskPlace{}
		for _, step := range (config.Project{}).RunsByDefault() {
			at := string(roles[step.Role].Phase)
			if !slices.Contains(x.line, at) {
				continue
			}
			position := len(steps) + 1
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "default", Position: position, Role: step.Role,
				AgentKey: step.Key, Type: roles[step.Role].Type})
			if at == x.phase {
				place = record.TaskPlace{Kind: record.PlaceStep, Position: position}
			}
		}
		switch x.phase {
		case "retro":
			place = record.TaskPlace{Kind: record.PlaceRetro}
		case "merging", "done":
			place = record.TaskPlace{Kind: record.PlaceMerge}
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: smClock}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "default", BlockText: "The project's default steps.", StepsByDefault: true, State: record.TaskWaiting}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if place.Kind != "" {
			state := record.TaskRunning
			if x.phase == "done" {
				state = record.TaskDone
			}
			if err := records.MoveTask(ctx, tx, key, 1, "default", place, state); err != nil {
				return err
			}
		}
		pr := smPullRequest(x, key)
		if pr == nil {
			return nil
		}
		pr.Number = number
		if x.baseMoved >= 0 {
			pr.BaseMoved = fmt.Sprintf("model-base-%d", x.baseMoved)
		}
		if x.firstHead >= 0 {
			pr.ConflictRead = &record.ConflictRead{Head: smSHA(x.firstHead), Base: "main", At: smFirstReadAt}
		}
		return records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatalf("seed the model's record %+v: %v", x, err)
	}
}

// smFirstReadAt is the time of the record's first CONFLICTING read: well over the minute before any
// second read (workflow's conflictConfirmWait).
var smFirstReadAt = time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)

// smReadOnce takes c's step as the code takes it, watches the reads that follow with GitHub held
// at the model's GitHub, compares them with the model's, and answers what the model owed.
func smReadOnce(t *testing.T, c smReadCase) (string, int, int) {
	t.Helper()
	ctx := context.Background()
	g := c.post.gh
	seed := c.pre.rec
	if c.trigger == smHandoffRead || c.trigger == smStartRead {
		// The move, the review and the restart are taken before the read: the read is of the
		// record as the step left it.
		seed = c.post.rec
	}
	r := newSMReadRig(t, seed, g, c.pre.rules)
	if c.trigger == smSecondRead {
		outcome := r.secondRead(c, g)
		return outcome, int(r.rest.Load()), int(r.batch.Load())
	}
	switch c.trigger {
	case smHeadEvent:
		var fact intake.Fact
		updated := smClock.Add(time.Duration(c.head+1) * time.Second)
		if c.pre.rec.head < 0 {
			fact = intake.PullRequestOpened{Repo: smRepo, Number: smNumber, Branch: "legion/" + smIssue, Base: "main", HeadSHA: smSHA(c.head), UpdatedAt: updated}
		} else {
			fact = intake.PullRequestSynchronized{Repo: smRepo, Number: smNumber, Branch: "legion/" + smIssue, Base: "main",
				Before: smSHA(c.head - 1), HeadSHA: smSHA(c.head), UpdatedAt: updated}
		}
		applyFact(t, r.pool, "github", "model-head-event", fact, r.w.handlers...)
	case smReopen:
		applyFact(t, r.pool, "github", "model-reopen", intake.PullRequestOpened{Repo: smRepo, Number: smNumber, Branch: "legion/" + smIssue, Base: "main",
			HeadSHA: smSHA(g.head), UpdatedAt: smClock.Add(time.Duration(g.head+1)*time.Second + time.Minute), Reopened: true}, r.w.handlers...)
	case smBasePush:
		applyFact(t, r.pool, "github", "model-base-push", intake.BasePush{Repo: smRepo, Branch: "main", After: fmt.Sprintf("model-base-%d", c.pre.netBases[smSelectedEvent(c.post)])}, r.w.handlers...)
	case smHandoffRead:
		if smWorkerCompletion(c.post.action, c.pre) {
			r.w.handoffCompleted(smIssue, "default")
		}
	case smStartRead:
		r.w.readIssuesAtStart(ctx)
	}
	outcome := r.watch(t, c, smPredict(c.post.rec, g, c.owes, smWayOf(c.trigger)), g)
	return outcome, int(r.rest.Load()), int(r.batch.Load())
}

// smOutcome names what the model owed, by the model's reads.
func smOutcome(want smReads) string {
	switch {
	case want.forever:
		return "reads while unknown"
	case want.answers == 0:
		return "no read"
	case want.answers == 1:
		return "one read"
	}
	return "two reads"
}

// watch watches the reads the code makes after c's step and holds them, and the merge states it
// hands the engine, to the model's reads: want and then none, or reads that never end.
func (r *smReadRig) watch(t *testing.T, c smReadCase, want smReads, g smGitHub) string {
	t.Helper()
	if !want.forever {
		r.settle(t, c, want, g)
		return smOutcome(want)
	}
	least := mergeStateLadderReads + 2
	testwait.Until(t, fmt.Sprintf("%s: %s keeps reading while GitHub answers unknown (at least %d reads), record %+v, GitHub %+v",
		c.where, c.trigger, least, c.post.rec, g), func() (int, bool) {
		got := r.reads()
		return got, got >= least
	})
	r.checkUnknownFacts(t, c, g)
	return smOutcome(want)
}

// settle waits for the code to hand the engine a merge state for each of the model's reads after
// c's step, watches the quiet after them for one more, and holds the code's reads to want: those
// merge states, and beside them only the calls for the head's checks the model's reads let it
// make. A call that hands the engine no merge state is such a call, as each REST read of the pull
// request and each batch that asks for it hands the engine GitHub's answer while the pull request
// is open, and a read makes its call for the head's checks before it hands its answer over.
func (r *smReadRig) settle(t *testing.T, c smReadCase, want smReads, g smGitHub) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: after the %s the code hands the engine the merge states of the model's %d reads", c.where, c.trigger, want.answers), func() (int, bool) {
		got := r.answers()
		return got, got >= want.answers
	})
	time.Sleep(smQuiet)
	answers, calls := r.answers(), r.reads()
	if answers != want.answers || calls-answers < want.headChecks[0] || calls-answers > want.headChecks[1] {
		t.Fatalf("%s: after the %s the model reads GitHub %d times, owing %v from a record %+v with GitHub %+v, and the code makes %d to %d calls for the head's checks beside them; the code handed the engine %d merge states in %d calls (REST %d, batch %d, branch lookups %d)\n%s",
			c.where, c.trigger, want.answers, c.owes, c.post.rec, g, want.headChecks[0], want.headChecks[1], answers, calls,
			r.rest.Load(), r.batch.Load(), r.lookup.Load(), smLogTail(r.logs))
	}
	r.checkFacts(t, c, g, answers)
}

// checkUnknownFacts is checkFacts for reads GitHub answers unknown for as long as they go on: no
// read makes a call for the head's checks after an unknown answer, so each call made so far hands
// the engine a merge state.
func (r *smReadRig) checkUnknownFacts(t *testing.T, c smReadCase, g smGitHub) {
	t.Helper()
	r.checkFacts(t, c, g, r.reads())
}

// checkFacts waits for the code to hand the engine answers merge states, and holds every merge
// state it handed the engine to GitHub's answer for the head GitHub holds, and a followed head to
// the synchronize applied before the first answer of it.
func (r *smReadRig) checkFacts(t *testing.T, c smReadCase, g smGitHub, answers int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: the code hands the engine %d merge states", c.where, answers), func() ([]smFact, bool) {
		observed := r.facts.snapshot()
		n := 0
		for _, f := range observed {
			if f.kind == "mergeability" {
				n++
			}
		}
		return observed, n >= answers
	})
	// The second read's row reads the record as the model's state before it holds it; every other
	// step's reads read the record as the step left it.
	before := c.post.rec.head
	if c.trigger == smSecondRead {
		before = c.pre.rec.head
	}
	want := smAnswerOf(g)
	followed := false
	for _, f := range r.facts.snapshot() {
		switch f.kind {
		case "synchronize", "opened":
			if f.head == g.head {
				followed = true
			}
		case "mergeability":
			if f.head != want.head || f.mergeable != want.mergeable {
				t.Fatalf("%s: the code handed the engine a merge state of head %d, %s; the model's GitHub answers head %d, %s", c.where, f.head, f.mergeable, want.head, want.mergeable)
			}
			if f.base != "main" {
				t.Fatalf("%s: mergeability fact names base %q, want main", c.where, f.base)
			}
			if want.mergeable == "CONFLICTING" {
				expected := c.pre.rules
				// Answer carries rulesUnread, not the unknowable rule flags after a failed rules read.
				if expected.unread {
					expected = smRules{unread: true}
				}
				if f.rules == nil || *f.rules != expected {
					t.Fatalf("%s: mergeability fact carries rules %+v, model read answer %+v", c.where, f.rules, expected)
				}
			} else if f.rules != nil {
				t.Fatalf("%s: %s fact carries rules %+v; model reads none", c.where, want.mergeable, *f.rules)
			}
			if g.head != before && g.head != c.head && !followed {
				t.Fatalf("%s: after the %s the code handed the engine GitHub's answer for head %d before it followed the record from head %d to it", c.where, c.trigger, g.head, before)
			}
		}
	}
}

// secondRead runs the second read's row as the outbox runs it, one attempt a minute, with GitHub
// held at g, and compares its reads with the model's confirmRowWith: none where the row has left
// its first read; one that ends the row on an answer and, where it followed a newer head, the
// ladder the followed synchronize owes, with the calls for the head's checks the code makes beside
// them; and, while GitHub answers unknown, a read at every attempt, then the end of the first read
// and the ladder it hands the head to.
func (r *smReadRig) secondRead(c smReadCase, g smGitHub) string {
	t := r.t
	t.Helper()
	x := c.pre.rec
	due := time.Now().Add(-time.Minute)
	row, err := record.NewOutboxRow(smIssue, record.ConflictConfirm{Number: smNumber, Head: smSHA(x.firstHead), FirstReadAt: smFirstReadAt}, due)
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, r.pool, record.NewStore(), row)
	if _, _, queued := secondReadRow(t, r.pool); !queued {
		t.Fatalf("%s: no second-read row was enumerated", c.where)
	}
	if ran := runSecondReads(t, r.runner, due.Add(-time.Microsecond)); ran != 0 || r.reads() != 0 {
		t.Fatalf("%s: model confirmRow refuses an unmatured row; code attempted %d rows and made %d reads", c.where, ran, r.reads())
	}
	attempts := 0
	for ; attempts < mergeStateLadderReads+1; attempts++ {
		if _, _, queued := secondReadRow(t, r.pool); !queued {
			break
		}
		if ran := runSecondReads(t, r.runner, time.Now().Add(time.Duration(attempts+1)*time.Minute)); ran != 1 {
			t.Fatalf("%s: attempt %d of the second read ran %d rows, want one", c.where, attempts+1, ran)
		}
	}
	if _, _, queued := secondReadRow(t, r.pool); queued {
		t.Fatalf("%s: the second read's row is still queued after %d attempts", c.where, attempts)
	}
	ans := smAnswerOf(g)
	follows := !smLeft(x, g) && g.head > x.head
	switch {
	case smLeft(x, g):
		time.Sleep(smQuiet)
		if r.reads() != 0 {
			t.Fatalf("%s: the model's second read ends with no read where the record %+v left its first read; the code read GitHub %d times\n%s", c.where, x, r.reads(), smLogTail(r.logs))
		}
		return "no read"
	case ans.mergeable == "UNKNOWN" && follows:
		// The first attempt followed the head, so the next finds the record at another head and
		// ends with no read, while the followed synchronize's ladder reads on.
		if attempts != 2 {
			t.Fatalf("%s: a second read that follows a newer head GitHub answers unknown for ends at its next attempt; the code made %d attempts\n%s",
				c.where, attempts, smLogTail(r.logs))
		}
		want := mergeStateLadderReads + 2
		testwait.Until(t, fmt.Sprintf("%s: the followed head's ladder reads while GitHub answers unknown (at least %d reads)", c.where, want), func() (int, bool) {
			got := r.reads()
			return got, got >= want
		})
		r.checkUnknownFacts(t, c, g)
		return "reads while unknown"
	case ans.mergeable == "UNKNOWN":
		if r.rest.Load() != mergeStateLadderReads || attempts != mergeStateLadderReads {
			t.Fatalf("%s: while GitHub answers unknown the second read reads at each of its %d attempts; the code made %d attempts and %d reads\n%s",
				c.where, mergeStateLadderReads, attempts, r.rest.Load(), smLogTail(r.logs))
		}
		_, pr := capturePhase(t, r.pool)
		if pr.ConflictRead != nil {
			t.Fatalf("%s: the model's give-up ends the first read; the record still holds %+v", c.where, pr.ConflictRead)
		}
		want := mergeStateLadderReads + 2
		testwait.Until(t, fmt.Sprintf("%s: confirmation give-up starts the model's unknown-read ladder (at least %d reads)", c.where, want), func() (int, bool) {
			got := r.reads()
			return got, got >= want
		})
		r.checkUnknownFacts(t, c, g)
		return "reads while unknown"
	}
	if attempts != 1 {
		t.Fatalf("%s: the model's second read, answered %s, ends its row at its first attempt; the code made %d attempts\n%s",
			c.where, ans.mergeable, attempts, smLogTail(r.logs))
	}
	// For an answer GitHub computed, the second read owes after it what a ladder's read owes
	// (confirmRowWith, readWith): the ladder of a head it followed.
	want := smPredict(x, g, []string{smLadder}, smOwnRead)
	r.settle(t, c, want, g)
	return smOutcome(want)
}

// smHistory keeps several issues on one base in one running scheduler. The per-issue answer
// sequences and final records are exported by Quint, not synthesized by the HTTP stand-in.
type smHistory struct {
	name     string
	partial  bool
	split    bool
	unknown  int
	ruleFail bool
	clear    bool
	// merging stands the first issue, the one unknown reads, in merging, where a push to the base
	// owes it one read rather than a ladder.
	merging bool
	seeds   map[int]smState
	answers []map[int][]smState
	final   []map[int]smState
}

func smReadHistories(t *testing.T) {
	histories := smHistoryTraces(t)
	for _, h := range histories {
		t.Run(h.name, func(t *testing.T) { smRunHistory(t, h) })
	}
}

// smHistoryTraces asks Quint to execute each complete history before any production read runs.
// A failed or unavailable model is fatal. The script supplies only action metadata on export.
func smHistoryTraces(t *testing.T) []smHistory {
	t.Helper()
	modelreplay.Quint(t)
	histories := []smHistory{
		{name: "six issues exceed the production chunk"},
		{name: "partial answer retries only the missing issue", partial: true},
		{name: "timeout splits a batch into single reads", split: true},
		{name: "unknown becomes computed without restarting the scheduler", unknown: mergeStateLadderReads + 2},
		{name: "unknown to merging's one read is followed until GitHub computes the conflict", unknown: 1, merging: true},
		{name: "transient rules failure recovers on the next base event", ruleFail: true},
		{name: "conflicting becomes mergeable at the second read", clear: true},
	}
	issues := []string{"A", "B", "C", "D", "E", "F"}
	phases := []string{"implementing", "testing", "reviewing", "accepting", "retro", "admitted"}
	model, err := filepath.Abs("../../../../tests/models/stall-notice/stall_notice")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	from, err := filepath.Rel(scratch, model)
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	fmt.Fprintf(&source, `module scheduler_histories {
  import stall_notice(
    ISSUES = Set("A", "B", "C", "D", "E", "F"),
    LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set(), MAX_HEAD = 2, MAX_INFLIGHT = 1, MAIN_RULES = false, ALL_ROWS = true,
  ).* from %q
`, from)
	type action struct {
		name, issue string
		round       int
	}
	steps := make([][]action, len(histories))
	seedAt := make([]int, len(histories))
	for n := range histories {
		h := &histories[n]
		h.seeds = map[int]smState{}
		rounds := 1
		if h.ruleFail || h.clear {
			rounds = 2
		}
		for range rounds {
			h.answers = append(h.answers, map[int][]smState{})
			h.final = append(h.final, map[int]smState{})
		}
		var phaseMap, conflictMap []string
		for j, issue := range issues {
			at := phases[j]
			if h.merging && j == 0 {
				at = "merging"
			}
			phaseMap = append(phaseMap, fmt.Sprintf("%q -> %q", issue, at))
			conflictMap = append(conflictMap, fmt.Sprintf("%q -> true", issue))
		}
		fmt.Fprintf(&source, "  run history%dTest = initWith(Map(%s), Map(%s), { unread: false, strict: false, required: true })", n,
			strings.Join(phaseMap, ", "), strings.Join(conflictMap, ", "))
		add := func(call, name, issue string, round int) {
			fmt.Fprintf(&source, "\n    .then(%s)", call)
			steps[n] = append(steps[n], action{name, issue, round})
		}
		for _, issue := range issues {
			add(fmt.Sprintf("applyHeadEvent(%q)", issue), "applyHeadEvent", issue, -1)
		}
		seedAt[n] = len(steps[n])
		for round := range rounds {
			conflicts := strings.Join(conflictMap, ", ")
			if h.clear && round == 1 {
				add("tick", "tick", "", round)
				add("tick", "tick", "", round)
				conflicts = strings.ReplaceAll(conflicts, "true", "false")
			}
			add(fmt.Sprintf("pushBaseWith(Map(%s), false)", conflicts), "pushBase", "", round)
			if !h.clear || round == 0 {
				add("applyBaseEvent", "applyBaseEvent", "", round)
			}
			for j, issue := range issues {
				unknown := 0
				if j == 0 {
					unknown = h.unknown
				}
				for range unknown {
					add(fmt.Sprintf("readWith(%q, false)", issue), "read", issue, round)
					add(fmt.Sprintf("applyRead(%q, 0)", issue), "applyAny", issue, round)
				}
				add(fmt.Sprintf("compute(%q)", issue), "compute", issue, round)
				if h.clear && round == 1 {
					add(fmt.Sprintf("confirmRowWith(%q, false, false)", issue), "read", issue, round)
				} else {
					add(fmt.Sprintf("readWith(%q, %t)", issue, h.ruleFail && round == 0), "read", issue, round)
				}
				add(fmt.Sprintf("applyRead(%q, 0)", issue), "applyAny", issue, round)
			}
		}
		source.WriteByte('\n')
	}
	source.WriteString("}\n")
	file := filepath.Join(scratch, "scheduler_histories.qnt")
	if err := os.WriteFile(file, []byte(source.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	binary, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "test", file, "--main=scheduler_histories", "--match=Test$", "--backend=rust",
		"--out-itf="+filepath.Join(scratch, "out_{test}_{seq}.itf.json"))
	cmd.Dir = scratch
	cmd.Env = append(cmd.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Quint refused the running-scheduler histories: %v\n%s\n%s", err, out, source.String())
	}
	for n := range histories {
		h := &histories[n]
		files, err := filepath.Glob(filepath.Join(scratch, fmt.Sprintf("out_history%dTest_*.itf.json", n)))
		if err != nil || len(files) != 1 {
			t.Fatalf("history %d: exports %v (%v), want one", n, files, err)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&wire); err != nil {
			t.Fatal(err)
		}
		states, ok := wire["states"].([]any)
		if !ok || len(states) != len(steps[n])+1 {
			t.Fatalf("history %d: %d states, want %d", n, len(states), len(steps[n])+1)
		}
		for k, state := range states {
			name := "init"
			if k > 0 {
				name = steps[n][k-1].name
			}
			state.(map[string]any)["mbt::actionTaken"] = name
			state.(map[string]any)["mbt::nondetPicks"] = map[string]any{}
		}
		raw, err = json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		trace, err := modelreplay.ReadITF(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		for k, s := range trace.States {
			prefix, found := "", 0
			for name := range s.Vars {
				if name == "rec" || strings.HasSuffix(name, "::rec") {
					prefix, found = strings.TrimSuffix(name, "rec"), found+1
				}
			}
			if found != 1 {
				t.Fatalf("history %d state %d: %d record variables", n, k, found)
			}
			for j, issue := range issues {
				state, err := smDecodeIssue(s, prefix, issue)
				if err != nil {
					t.Fatalf("%s state %d issue %s: %v", h.name, k, issue, err)
				}
				number := smNumber + j
				if k == seedAt[n] {
					h.seeds[number] = state
				}
				if k == 0 {
					continue
				}
				a := steps[n][k-1]
				if a.round >= 0 {
					h.final[a.round][number] = state
					if a.name == "read" && a.issue == issue {
						h.answers[a.round][number] = append(h.answers[a.round][number], state)
					}
				}
			}
		}
		t.Logf("Quint accepted persistent history %q: %d issues, %d states", h.name, len(h.seeds), len(trace.States))
	}
	return histories
}

func smRunHistory(t *testing.T, h smHistory) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := isolatedOutboxPool(t)
	for number, seed := range h.seeds {
		smSeedRecordAt(t, pool, seed.rec, fmt.Sprintf("CAPTURE-%d", number-smNumber+1), number)
	}
	var mu sync.Mutex
	round := 0
	used := map[int]int{}
	var queries [][]int
	partial, split := false, false
	facts := &smFacts{}
	logs := &syncBuffer{}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/graphql":
			asked := readBatchRequest(t, req)
			mu.Lock()
			defer mu.Unlock()
			queries = append(queries, slices.Clone(asked))
			if h.split && !split && len(asked) > 1 {
				split = true
				http.Error(w, `{"message":"We couldn't respond to your request in time. Sorry about that."}`, http.StatusBadGateway)
				return
			}
			var nodes []map[string]any
			for j, number := range asked {
				if h.partial && !partial && j == 1 {
					partial = true
					continue
				}
				answers := h.answers[round][number]
				k := used[number]
				if k >= len(answers) {
					t.Errorf("%s round %d: scheduler reads #%d after the model owes no read (asked %v)", h.name, round, number, asked)
					continue
				}
				s := answers[k]
				used[number]++
				a := s.inflight[len(s.inflight)-1]
				mergeState := "DIRTY"
				if a.mergeable == "UNKNOWN" {
					mergeState = "UNKNOWN"
				}
				node := batchNode(number, smSHA(a.head), a.mergeable, mergeState)
				node["commits"] = rollupOf(smSHA(a.head), "")
				nodes = append(nodes, node)
			}
			_, _ = io.WriteString(w, batchAnswer(t, asked, nodes...))
		case "/repos/acme/widgets/rules/branches/main":
			mu.Lock()
			fail := h.ruleFail && round == 0
			mu.Unlock()
			if fail {
				http.Error(w, "transient rules failure", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci"}],"strict_required_status_checks_policy":false}}]`)
		case "/repos/acme/widgets/branches/main":
			_, _ = io.WriteString(w, `{"name":"main","protected":false}`)
		default:
			if h.clear && strings.HasPrefix(req.URL.Path, "/repos/acme/widgets/pulls/") {
				number, err := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/repos/acme/widgets/pulls/"))
				if err != nil {
					t.Error(err)
					http.NotFound(w, req)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				answers, k := h.answers[round][number], used[number]
				if k >= len(answers) {
					t.Errorf("%s #%d: unexpected REST read", h.name, number)
					http.NotFound(w, req)
					return
				}
				used[number]++
				_, _ = io.WriteString(w, smPullJSON(answers[k].gh, number))
				return
			}
			t.Errorf("%s: unexpected request %s; shared-base reads must remain batched", h.name, req.URL.Path)
			http.NotFound(w, req)
		}
	}})
	w := readRuntime(pool, api, slog.New(slog.NewJSONHandler(logs, nil)))
	w.mergeStateRetry = smReadUnit
	w.handlers = []intake.Handler{facts, w.engine}
	go w.readMergeStates(ctx)
	for next := range h.answers {
		mu.Lock()
		round, used = next, map[int]int{}
		mu.Unlock()
		if h.clear && next == 1 {
			runner := secondReadRunner(w)
			now := time.Now().Add(time.Hour)
			runner.now = func() time.Time { return now }
			for number := range h.seeds {
				key := fmt.Sprintf("CAPTURE-%d", number-smNumber+1)
				rows, err := runner.listDue(ctx, key, []record.OutboxKind{record.OutboxKindConflictConfirm}, now)
				if err != nil || len(rows) != 1 {
					t.Fatalf("%s #%d: model owes one second read, code rows=%v error=%v", h.name, number, rows, err)
				}
				if err := runner.runRow(ctx, rows[0]); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			pushOntoMain(t, pool, w, fmt.Sprintf("model-base-%d", next+1))
		}
		want := 0
		for _, answers := range h.answers[next] {
			want += len(answers)
		}
		type progress struct{ Facts, Running, Waiting int }
		testwait.Until(t, fmt.Sprintf("%s round %d: scheduler discharges the model's %d reads", h.name, next, want), func() (progress, bool) {
			count := 0
			for _, f := range facts.snapshot() {
				if f.kind == "mergeability" {
					count++
				}
			}
			running, waiting := ladders(w)
			return progress{Facts: count, Running: running, Waiting: waiting}, count >= want && running == 0 && waiting == 0
		})
		time.Sleep(smQuiet)
		byNumber := map[int][]smFact{}
		for _, f := range facts.snapshot() {
			if f.kind == "mergeability" {
				byNumber[f.number] = append(byNumber[f.number], f)
			}
		}
		for number, states := range h.answers[next] {
			got := byNumber[number]
			if len(got) != len(states) {
				t.Fatalf("%s round %d #%d: model %d reads, code %d (%+v)", h.name, next, number, len(states), len(got), got)
			}
			for k, state := range states {
				a := state.inflight[len(state.inflight)-1]
				f := got[k]
				if f.head != a.head || f.mergeable != a.mergeable || f.base != "main" {
					t.Fatalf("%s state %d #%d read %d: model %+v, engine fact %+v", h.name, state.index, number, k, a, f)
				}
				if a.mergeable == "CONFLICTING" {
					wantRules := state.rules
					if a.rulesUnread {
						wantRules = smRules{unread: true}
					}
					if f.rules == nil || *f.rules != wantRules {
						t.Fatalf("%s state %d #%d: model rules %+v, engine fact %+v", h.name, state.index, number, wantRules, f)
					}
				} else if f.rules != nil {
					t.Fatalf("%s state %d: unknown read carries rules %+v", h.name, state.index, f.rules)
				}
			}
			key := fmt.Sprintf("CAPTURE-%d", number-smNumber+1)
			pr := recordedPull(t, pool, key)
			x := h.final[next][number].rec
			if smHeadOf(pr.HeadSHA) != x.head || smHeadOf(pr.ConflictingHead) != x.conflicting || (pr.ConflictRead != nil) != x.firstRow {
				t.Fatalf("%s final round %d #%d: model head=%d conflict=%d firstRow=%t, code %+v", h.name, next, number, x.head, x.conflicting, x.firstRow, pr)
			}
		}
		t.Logf("%s round %d: %d model-owed reads compared with %d engine facts", h.name, next, want, len(facts.snapshot()))
		facts.mu.Lock()
		facts.facts = nil
		facts.mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) == 0 {
		t.Fatal("no base query was enumerated")
	}
	if !slices.Equal(queries[0], []int{86, 87, 88, 89, 90}) {
		t.Fatalf("first production-size batch %v, want [86 87 88 89 90]", queries[0])
	}
	if h.partial && !partial {
		t.Fatal("the partial-answer control was not exercised")
	}
	if h.split && (!split || len(queries) < 7 || len(queries[1]) != 1) {
		t.Fatalf("the timeout did not split the batch: %v", queries)
	}
	t.Logf("%s: GraphQL queries %v; one scheduler retained throughout", h.name, queries)
}
