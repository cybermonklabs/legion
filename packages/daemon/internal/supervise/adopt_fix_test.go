package supervise

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The heads a fix's task names: the head the fix's working copy is made at, and the head the
// task's working copy moves to first; and the fix's own branch.
const (
	fixFromHead   = "c0de000000000000000000000000000000000001"
	moveToHead    = "c0de000000000000000000000000000000000002"
	fixBranchName = "legion-beside/LEGION-208/5/default/fix-1/implementer"
)

// olderShimLine is the one line a send writes when the issue's pod runs a shim built before an
// adoption named a fix's commit or the task's move: the task waits, charged nothing, for the pod's
// update round. It is pinned whole, as the adoption's other lines are (adoptedLine).
const olderShimLine = "supervise: the issue's pod runs a shim that does not make a fix's working copy or move the task's; the task waits, charged nothing, until the pod's update round replaces it"

// adoptingBot is the App identity the adopting harnesses mint for the implementer.
var adoptingBot = runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}

// fixTask is a fix's task as the start executor hands it to its claim (the daemon's startTask):
// phase implementing, run 5, fix 1, the head the fix's working copy is made at, the fix's own
// branch and the head the task's working copy moves to.
func fixTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "Fix the CI check k-ci, which failed at " + fixFromHead + ".",
		Phase: phase.Implementing, Generation: 5, Fix: 1, FixFrom: fixFromHead, FixBranch: fixBranchName, MoveTo: moveToHead}
}

// promptCountingRuntime is the fake runtime with one thing more: each adoption it is asked for
// notes how many prompts the agent's connection had been sent when it was asked, so a test reads
// whether the adoption came before the task's send.
type promptCountingRuntime struct {
	*fake.Runtime
	conn *fake.Conn

	mu   sync.Mutex
	sent []int
}

func (r *promptCountingRuntime) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, adoption runtime.Adoption) (runtime.Adopted, error) {
	r.mu.Lock()
	r.sent = append(r.sent, len(r.conn.Prompts()))
	r.mu.Unlock()
	return r.Runtime.AdoptWorkingCopy(ctx, loc, id, adoption)
}

// promptsAtAdoptions is how many prompts had been sent at each adoption, in order.
func (r *promptCountingRuntime) promptsAtAdoptions() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

// fixAdoptingHarness is adoptingHarness over the prompt-counting runtime: a ready claim whose
// role has an App identity to adopt its working copy with, holding nothing.
func fixAdoptingHarness(t *testing.T) (*harness, *promptCountingRuntime) {
	t.Helper()
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return adoptingBot, nil }
	counting := &promptCountingRuntime{Runtime: h.rt, conn: h.conn}
	h.deps.Runtime = counting
	h.restart()
	h.reach(StateReady)
	return h, counting
}

// A fix's task carries its fix, the head its working copy is made at, the fix's own branch and the
// head the task's working copy moves to, from the start that queued it into the delivery the claim
// holds. The send adopts first: the runtime is asked to make the fix's working copy at that head,
// or at the branch where origin holds it, and to move the task's, under the role's identity, before
// the task's prompt goes out, and the task is sent once the shim echoes them.
func TestAFixDeliveryAdoptsItsCopyFirst(t *testing.T) {
	h, counting := fixAdoptingHarness(t)

	h.must(fixTask())

	prompts := h.wantPrompts(1)
	p := h.pending()
	if p.Fix != 1 || p.FixFrom != fixFromHead || p.MoveTo != moveToHead || p.FixBranch != fixBranchName {
		t.Fatalf("the pending delivery holds fix %d from %q on %q moving to %q, want fix 1 from %s on %s moving to %s",
			p.Fix, p.FixFrom, p.FixBranch, p.MoveTo, fixFromHead, fixBranchName, moveToHead)
	}
	if prompts[0].DeliveryID != p.ID {
		t.Fatalf("the prompt carries delivery %s, want the fix's task %s", prompts[0].DeliveryID, p.ID)
	}
	adoptions := h.rt.CallsOf("AdoptWorkingCopy")
	want := runtime.Adoption{FixFrom: fixFromHead, MoveTo: moveToHead, FixBranch: fixBranchName}
	if len(adoptions) != 1 || adoptions[0].Adoption != want || adoptions[0].Identity != adoptingBot {
		t.Fatalf("adoptions = %+v, want one naming %+v under %v", adoptions, want, adoptingBot)
	}
	if sent := counting.promptsAtAdoptions(); !slices.Equal(sent, []int{0}) {
		t.Fatalf("the adoptions were asked with %v prompts sent, want one adoption, asked before any prompt", sent)
	}
	if lines := h.records.of(olderShimLine); len(lines) != 0 {
		t.Fatalf("%q was written %d times for a shim that echoed both members, want none", olderShimLine, len(lines))
	}
}

// A refused claim write rebuilds the machine over the claim's row (rebuild, build), which writes
// the whole claim, and it can do so while a send's adoption is in flight: the send's goroutine
// holds no lock of the machine. So that goroutine reads none of the machine's claim: the claim's
// token, issue, role and locator are the ones startSend took under the lock, and the error of an
// older shim's answer names the token taken there. The test holds the machine's lock as the
// decision of the refused write does, lets the adoption through to an older shim's answer while it
// holds it, and rebuilds the machine over the row as that decision does (giveBackHeld, rebuild);
// the outcome then holds the task for the pod's update round, charged nothing. The older shim's
// hello says nothing of a fix's working copy (fake.Conn's HelloAsAnOlderShim), as such a shim's
// does. Its red, under -race, is the claim's token read off the machine in that error (adopt): the
// race detector reports that read against the rebuild's write of the claim.
func TestARebuildWhileAFixsAdoptionIsInFlightWritesNothingTheSendReads(t *testing.T) {
	h := newBareHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return adoptingBot, nil }
	gated := &gatedAdoption{Runtime: h.rt, entered: make(chan string, 1), release: make(chan struct{}, 1)}
	h.deps.Runtime = gated
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.rt.AnswerAdoptionsAsAnOlderShim(true)
	h.conn.HelloAsAnOlderShim(true)

	if err := h.m.Handle(h.ctx, fixTask()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the fix's adoption", gated.entered)

	h.m.mu.Lock()
	gated.release <- struct{}{}
	h.m.giveBackHeld()
	h.m.rebuild(h.ctx, h.store.load(h.token))
	h.m.mu.Unlock()
	h.m.Wait()

	h.wantPrompts(0)
	h.wantBudgets(Budgets{})
	if lines := h.records.of(olderShimLine); len(lines) != 1 {
		t.Fatalf("%q was written %d times for the older shim's answer after the rebuild, want once", olderShimLine, len(lines))
	}
}

// A pod built before a fix ran beside the other steps runs a shim that ignores the adoption's
// members, says nothing of a fix's working copy in its hello, and answers ok with no echo. The
// daemon reads the missing echo as that pod: the task is not sent, the claim's prompt budget is not
// charged, and one WARN line names the claim and the pod. Nor is that pod asked the adoption again:
// the sweep and the shim's hello that follow send it no second adoption, since each would have
// that shim adopt the shared working copy again and change nothing else (Machine.olderShimPod).
// The task stays pending, unconfirmed, and goes once the claim's process runs in another pod, as
// the pod its update round builds, whose shim says it makes the fix's copy and echoes. A task that
// only moves the task's working copy is held the same way, and so is a fix's task that names its
// own branch and moves nothing, whose echo is the fix's working copy. The control is the same task
// to a shim that echoes: it is sent at once, so the hold is the missing echo's.
func TestAnOlderShimHoldsTheFixWithoutCharge(t *testing.T) {
	moveOnly := fixTask()
	moveOnly.Fix, moveOnly.FixFrom, moveOnly.FixBranch, moveOnly.Task = 0, "", "", "Implement the plan. Move to "+moveToHead+" first."
	branchOnly := fixTask()
	branchOnly.MoveTo = ""
	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
	}{
		{name: "a fix's task", deliver: fixTask()},
		{name: "a task that moves the task's working copy alone", deliver: moveOnly},
		{name: "a fix's task that names its own branch and moves nothing", deliver: branchOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := fixAdoptingHarness(t)
			h.rt.AnswerAdoptionsAsAnOlderShim(true)
			h.conn.HelloAsAnOlderShim(true)

			h.must(tc.deliver)

			h.wantPrompts(0)
			h.wantBudgets(Budgets{})
			p := h.pending()
			if p.Task != tc.deliver.Task || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the task still queued and unread", p)
			}
			if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 1 ||
				adoptions[0].Adoption != (runtime.Adoption{FixFrom: tc.deliver.FixFrom, MoveTo: tc.deliver.MoveTo, FixBranch: tc.deliver.FixBranch}) {
				t.Fatalf("adoptions = %+v, want the one adoption naming the task's members", adoptions)
			}
			lines := h.records.of(olderShimLine)
			if len(lines) != 1 || lines[0].level != slog.LevelWarn {
				t.Fatalf("%q was written %d times, want once at WARN: %+v", olderShimLine, len(lines), lines)
			}
			for _, want := range []struct{ key, value string }{
				{"claim", string(h.token)},
				{"pod", h.claim().Locator.Incarnation},
				{"delivery", p.ID},
			} {
				if got, ok := lines[0].attr(want.key); !ok || got.String() != want.value {
					t.Fatalf("%q carries %s %v (present %v), want %s", olderShimLine, want.key, got, ok, want.value)
				}
			}
			if refusals := h.records.of(adoptRefusedLine); len(refusals) != 0 {
				t.Fatalf("%q was written %d times, want none: the shim refused nothing", adoptRefusedLine, len(refusals))
			}

			// The sweep and the shim's hello that follow find the same pod: no adoption is asked
			// of it again, nothing is sent and nothing is charged.
			h.observe(runtime.Alive)
			h.connect()
			h.wantPrompts(0)
			h.wantBudgets(Budgets{})
			if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 1 {
				t.Fatalf("adoptions after a sweep and a hello of the same pod = %+v, want the first alone", adoptions)
			}
			if lines := h.records.of(olderShimLine); len(lines) != 1 {
				t.Fatalf("%q was written %d times after a sweep and a hello of the same pod, want once", olderShimLine, len(lines))
			}

			// The pod its update round builds runs this release's shim, which says it makes the
			// fix's copy and echoes: the claim's process in it is sent the task, its prompt budget
			// still uncharged.
			h.rt.AnswerAdoptionsAsAnOlderShim(false)
			h.conn.HelloAsAnOlderShim(false)
			h.observe(runtime.Gone)
			h.relaunched()
			if prompts := h.wantPrompts(1); prompts[0].DeliveryID != h.pending().ID {
				t.Fatalf("the prompt carries delivery %s, want the held task %s", prompts[0].DeliveryID, h.pending().ID)
			}
			if budgets := h.budgets(); budgets.PromptFailures != 0 || budgets.PromptRetires != 0 {
				t.Fatalf("budgets = %+v, want the prompt budget uncharged", budgets)
			}
			if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 2 || adoptions[1].Locator.Incarnation == adoptions[0].Locator.Incarnation {
				t.Fatalf("adoptions = %+v, want a second one, of the process in the new pod", adoptions)
			}
		})
	}

	t.Run("control: the same fix's task to a shim that echoes is sent at once", func(t *testing.T) {
		h, _ := fixAdoptingHarness(t)

		h.must(fixTask())

		h.wantPrompts(1)
		h.wantBudgets(Budgets{})
		if lines := h.records.of(olderShimLine); len(lines) != 0 {
			t.Fatalf("%q was written %d times, want none", olderShimLine, len(lines))
		}
	})
}

// A task of no fix and no move adopts as it did before either member existed: the adoption names
// neither, and the task is sent, also to a shim built before them, which echoes nothing because
// nothing was asked of it.
func TestADeliveryWithNoFixAdoptsAsToday(t *testing.T) {
	for _, older := range []bool{false, true} {
		name := "a shim of this release"
		if older {
			name = "a shim built before a fix ran beside the other steps"
		}
		t.Run(name, func(t *testing.T) {
			h, counting := fixAdoptingHarness(t)
			h.rt.AnswerAdoptionsAsAnOlderShim(older)

			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})

			h.wantPrompts(1)
			h.wantBudgets(Budgets{})
			if p := h.pending(); p.Fix != 0 || p.FixFrom != "" || p.MoveTo != "" {
				t.Fatalf("the pending delivery holds fix %d from %q moving to %q, want none of them", p.Fix, p.FixFrom, p.MoveTo)
			}
			adoptions := h.rt.CallsOf("AdoptWorkingCopy")
			if len(adoptions) != 1 || adoptions[0].Adoption != (runtime.Adoption{}) || adoptions[0].Identity != adoptingBot {
				t.Fatalf("adoptions = %+v, want one naming no fix and no move under %v", adoptions, adoptingBot)
			}
			if sent := counting.promptsAtAdoptions(); !slices.Equal(sent, []int{0}) {
				t.Fatalf("the adoptions were asked with %v prompts sent, want one adoption, asked before any prompt", sent)
			}
			if lines := h.records.of(adoptedLine); len(lines) != 1 {
				t.Fatalf("%q was written %d times, want once", adoptedLine, len(lines))
			}
		})
	}
}

// A shim of this release echoes the fix's working copy for the fix's commit alone, which the fix's
// own branch only rides with (shim's runAdoption, fake.Echo), so an adoption that names the branch
// and no commit is answered with no echo, and that answer is no older shim's: the task is sent at
// once, charged nothing, and no WARN line is written. The rule reads the members the shim
// echoes, so a task naming one is never held for an echo no shim gives.
// Its red is the echo asked for the branch too: the task is then held as for an older shim.
func TestAFixBranchAloneAsksNoEchoOfTheFixsCopy(t *testing.T) {
	h, _ := fixAdoptingHarness(t)
	task := fixTask()
	task.FixFrom, task.MoveTo = "", ""

	h.must(task)

	if prompts := h.wantPrompts(1); prompts[0].DeliveryID != h.pending().ID {
		t.Fatalf("the prompt carries delivery %s, want the task %s", prompts[0].DeliveryID, h.pending().ID)
	}
	h.wantBudgets(Budgets{})
	if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 1 || adoptions[0].Adoption != (runtime.Adoption{FixBranch: fixBranchName}) {
		t.Fatalf("adoptions = %+v, want one naming the fix's branch alone", adoptions)
	}
	if lines := h.records.of(olderShimLine); len(lines) != 0 {
		t.Fatalf("%q was written %d times for a shim of this release, want none", olderShimLine, len(lines))
	}
}

// An adoption that names a fix's head alone rewrites only the fix's own working copy where the
// pod's shim makes that copy, and the shared copy where the shim was built before the members and
// ignores the head. The shim says which it is in its hello (runtime.Conn.MakesFixCopy): a shim of
// this release says that it makes the fix's copy, and an older one says nothing. So the fix's task
// of an older shim waits for another claim's turn in the shared copy, as an adoption of that copy
// does, and is published as touching both copies; it goes once that turn ends, and the older
// shim's answer, with no echo, holds it unsent, still counting the shared copy. The fix's task of a
// shim of this release is adopted and sent at once beside that turn, and published as touching the
// fix's copy alone. Its red is the hold of copiesOf as it read the members alone, ignoring the
// hello: the older shim's adoption then goes at once, under the other claim's turn in the copy that
// shim rewrites.
func TestAFixAdoptionWaitsForTheSharedCopyOnlyWhereTheShimSaysNothingOfTheFixsCopy(t *testing.T) {
	other := claim.Token("legion-legion-legion-208-tester")
	for _, tc := range []struct {
		name  string
		older bool
	}{
		{name: "a shim that says it makes the fix's copy"},
		{name: "a shim built before the members, which says nothing", older: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return adoptingBot, nil }
			sharedTurn := true
			h.deps.IssueInTurn = func(issue string, except claim.Token, copies WorkingCopies) (claim.Token, bool) {
				if sharedTurn && copies&CopyIssue != 0 {
					return other, true
				}
				return "", false
			}
			h.restart()
			h.reach(StateReady)
			h.rt.AnswerAdoptionsAsAnOlderShim(tc.older)
			h.conn.HelloAsAnOlderShim(tc.older)
			task := fixTask()
			task.MoveTo = ""

			h.must(task)

			if !tc.older {
				if prompts := h.wantPrompts(1); prompts[0].DeliveryID != h.pending().ID {
					t.Fatalf("the prompt carries delivery %s, want the fix's task %s", prompts[0].DeliveryID, h.pending().ID)
				}
				h.wantCalls("AdoptWorkingCopy", 1)
				if copies := h.m.View().Copies; copies != CopyFix {
					t.Fatalf("the claim is published touching copies %b beside the turn in the shared copy, want the fix's alone (%b)", copies, CopyFix)
				}
				return
			}
			h.wantPrompts(0)
			h.wantCalls("AdoptWorkingCopy", 0)
			if copies := h.m.View().Copies; copies != CopyFix|CopyIssue {
				t.Fatalf("the claim is published touching copies %b while the older shim's task waits, want both (%b)", copies, CopyFix|CopyIssue)
			}

			sharedTurn = false
			h.must(IssueTurnEnded{Claim: testToken})

			h.wantCalls("AdoptWorkingCopy", 1)
			h.wantPrompts(0)
			if copies := h.m.View().Copies; copies != CopyFix|CopyIssue {
				t.Fatalf("the claim is published touching copies %b after an older shim's answer, want both (%b)", copies, CopyFix|CopyIssue)
			}
		})
	}
}

// A fix runs beside the review (R7a of dispatch://INFRA-3570/spec), and a shim of this release says
// in its hello that it makes the fix's working copy (shim.go's hello; fake.Conn's default). So the
// first fix in a fresh pod, where no adoption has been made before it and so no shim has echoed a
// fix's copy, is adopted and sent at once while the reviewer's turn in the shared working copy is
// open: its hold asks only of turns in the fix's copy, and the claim is published touching that
// copy alone. Its red is the hold keyed on the pod's echo of the fix's copy (count the shared copy
// until the pod has once echoed it): the first fix then waits for the reviewer's turn.
func TestACurrentShimsFirstFixInAFreshPodStartsAtOnceBesideTheReviewersTurn(t *testing.T) {
	reviewer := claim.Token("legion-legion-legion-208-reviewer")
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return adoptingBot, nil }
	var mu sync.Mutex
	var asked []WorkingCopies
	h.deps.IssueInTurn = func(issue string, except claim.Token, copies WorkingCopies) (claim.Token, bool) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, copies)
		if copies&CopyIssue != 0 {
			return reviewer, true
		}
		return "", false
	}
	h.restart()
	h.reach(StateReady)
	h.wantCalls("AdoptWorkingCopy", 0)
	task := fixTask()
	task.MoveTo = ""

	h.must(task)

	if prompts := h.wantPrompts(1); prompts[0].DeliveryID != h.pending().ID {
		t.Fatalf("the prompt carries delivery %s, want the fix's task %s", prompts[0].DeliveryID, h.pending().ID)
	}
	want := runtime.Adoption{FixFrom: fixFromHead, FixBranch: fixBranchName}
	if adoptions := h.rt.CallsOf("AdoptWorkingCopy"); len(adoptions) != 1 || adoptions[0].Adoption != want {
		t.Fatalf("adoptions = %+v, want the one adoption of the fix's copy, naming %+v", adoptions, want)
	}
	mu.Lock()
	held := slices.Clone(asked)
	mu.Unlock()
	if len(held) == 0 || slices.ContainsFunc(held, func(copies WorkingCopies) bool { return copies != CopyFix }) {
		t.Fatalf("the hold asked of turns in copies %v, want the fix's copy alone (%b), never the shared copy the reviewer's turn is in", held, CopyFix)
	}
	if copies := h.m.View().Copies; copies != CopyFix {
		t.Fatalf("the claim is published touching copies %b beside the reviewer's turn, want the fix's alone (%b)", copies, CopyFix)
	}
}

// Deps.IssueInTurn keeps the two-argument shape beside the three-argument one for the callers that
// still pass two arguments: they report an issue's turn in any of its working copies, as main does.
// A nil function of either shape, which an any holds as no nil any, names no claim in a turn, as
// nil does. Any other value panics naming both shapes.
func TestIssueInTurnOldShape(t *testing.T) {
	t.Run("old two-argument shape answers as main does", func(t *testing.T) {
		var gotIssue string
		var gotExcept claim.Token
		wantIssue := queuedClaim().Issue
		other := claim.Token("legion-legion-legion-208-tester")
		m := &Machine{
			claim: Claim{Issue: wantIssue, Token: testToken},
			deps: Deps{
				IssueInTurn: func(issue string, except claim.Token) (claim.Token, bool) {
					gotIssue, gotExcept = issue, except
					return other, true
				},
			},
		}
		tok, busy := m.issueInTurn(CopyIssue)
		if gotIssue != wantIssue || gotExcept != testToken || tok != other || !busy {
			t.Fatalf("issueInTurn = (%q, %t) with args (%q, %q), want (%q, true) with (%q, %q)",
				tok, busy, gotIssue, gotExcept, other, wantIssue, testToken)
		}
	})

	t.Run("a nil function of either shape names no claim in a turn", func(t *testing.T) {
		for _, answer := range []struct {
			shape string
			nil   any
		}{
			{"three arguments", (func(string, claim.Token, WorkingCopies) (claim.Token, bool))(nil)},
			{"two arguments", (func(string, claim.Token) (claim.Token, bool))(nil)},
		} {
			m := &Machine{claim: Claim{Issue: queuedClaim().Issue, Token: testToken}, deps: Deps{IssueInTurn: answer.nil}}
			if tok, busy := m.issueInTurn(CopyIssue); tok != "" || busy {
				t.Errorf("issueInTurn with a nil function of %s = (%q, %t), want no claim", answer.shape, tok, busy)
			}
		}
	})

	t.Run("unknown non-nil shape panics naming both shapes", func(t *testing.T) {
		m := &Machine{claim: Claim{Issue: queuedClaim().Issue, Token: testToken}, deps: Deps{IssueInTurn: "wrong"}}
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("issueInTurn did not panic on wrong Deps.IssueInTurn type")
			}
			msg, _ := r.(string)
			if !strings.Contains(msg, "WorkingCopies") || !strings.Contains(msg, "claim.Token)") {
				t.Fatalf("panic %q does not name both IssueInTurn shapes", msg)
			}
		}()
		_, _ = m.issueInTurn(CopyIssue)
	})
}
