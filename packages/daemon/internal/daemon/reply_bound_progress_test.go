package daemon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAFactGoesOnAtTheReplyBoundWhileItsAgentInATurnHoldsItsAnswer(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.take()
	architect := r.worker(claim.RoleArchitect)
	clock, reading := holdAnswersOf(r, planner, architect, supervise.StateWorking)
	answered := planner.readsAnswered()
	_, streamBefore := clock.armed(streamDrainBound)

	first := r.publishComment(clock, planner, "the first review comment", len(reading))
	first.heldAtTheReplyBound()
	fresh := r.publishComment(clock, planner, "a fresh review comment published while the first is held", len(reading))
	first.goesOn()
	fresh.heldAtTheReplyBound()
	fresh.goesOn()

	if got := planner.readsAnswered(); got != answered {
		t.Fatalf("the planner answered %d reads of its calls while it held its answers, want %d: the facts went on past an answer, not past the reply bound", got, answered)
	}
	if state := r.d.claim(planner.token).State; state != string(supervise.StateWorking) {
		t.Fatalf("%s is %s once both facts applied, want %s: the reply bound ends the wait of an agent in a turn", planner.token, state, supervise.StateWorking)
	}
	var atTheReplyBound []emptyRead
	for _, line := range r.emptyReads() {
		if line.Claim != string(planner.token) {
			continue
		}
		switch line.Reason {
		case "no answer within the reply bound":
			atTheReplyBound = append(atTheReplyBound, line)
		case "no answer within the bound":
			t.Fatalf("a read of %s ended at the fact's bound (%+v), though the test never fired %s: want each read of the held agent in a turn ended at the reply bound", planner.token, line, streamDrainBound)
		}
	}
	if len(atTheReplyBound) < 2 {
		t.Fatalf("the planner's reads that gave no totals at the reply bound are %+v, want one for each of the two facts", atTheReplyBound)
	}
	for _, line := range atTheReplyBound {
		if line.Waited != totalsReplyBound {
			t.Fatalf("a read of %s that the reply bound ended waited %s on the held clock (%+v), want exactly the reply bound, %s", planner.token, line.Waited, line, totalsReplyBound)
		}
	}
	if !testwait.Holds(progressWait(t), 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
		live, total := clock.armed(streamDrainBound)
		t.Fatalf("%d of the %d fact bounds (%s) armed on the held clock stay armed after both facts applied, want each stopped with none fired", live, total, streamDrainBound)
	}
	if _, total := clock.armed(streamDrainBound); total < streamBefore+2 {
		t.Fatalf("the two facts armed %d fact bounds (%s) on the held clock, want one each: a fact that read no calls proves nothing of the reply bound", total-streamBefore, streamDrainBound)
	}
	t.Logf("both review comments of %s applied while %s, in a turn, held every answer, each at its reply bound of %s with no fact bound (%s) fired: %d reads of the planner ended at the reply bound",
		r.key, planner.token, totalsReplyBound, streamDrainBound, len(atTheReplyBound))
}

func TestAFactWaitsForItsBoundWhileItsAgentInNoTurnHoldsItsAnswer(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.take()
	architect := r.worker(claim.RoleArchitect)
	clock, reading := holdAnswersOf(r, architect, planner, supervise.StateReady)
	answered := architect.readsAnswered()

	comment := r.publishComment(clock, architect, "a review comment read while the architect, in no turn, holds its answer", len(reading))
	comment.heldAtTheReplyBound()
	clock.advance(totalsReplyBound)
	if fired := clock.fire(totalsReplyBound); fired == 0 {
		t.Fatalf("no reply bound of the reads of %s (%s) stood armed when the test fired it", comment.what, comment.id)
	}
	if testwait.Holds(time.Second, 20*time.Millisecond, comment.applied) {
		t.Fatalf("%s (%s) of %s applied once its reply bound fired, though %s, whose answer it waits for, is in no turn: want it held to the fact's bound, %s",
			comment.what, comment.id, r.key, architect.token, streamDrainBound)
	}
	if state := r.d.claim(architect.token).State; state != string(supervise.StateReady) {
		t.Fatalf("%s is %s while the fact waits for its answer, want %s: the arm is of an agent in no turn", architect.token, state, supervise.StateReady)
	}
	if live := readBoundsArmed(clock); live != 1 {
		t.Fatalf("%d fact bounds (%s) stand armed on the held clock once the reply bound fired, want the one of the held fact", live, streamDrainBound)
	}
	clock.advance(streamDrainBound - totalsReplyBound)
	if fired := clock.fire(streamDrainBound); fired != 1 {
		t.Fatalf("firing the fact bound (%s) ran %d timers, want the one of the held fact", streamDrainBound, fired)
	}
	bound := progressWait(t)
	if !testwait.Holds(bound, 20*time.Millisecond, comment.applied) {
		t.Fatalf("%s (%s) of %s did not apply within %s of its fact bound (%s) firing", comment.what, comment.id, r.key, bound, streamDrainBound)
	}

	if got := architect.readsAnswered(); got != answered {
		t.Fatalf("the architect answered %d reads of its calls while it held its answers, want %d", got, answered)
	}
	var atTheBound []emptyRead
	for _, line := range r.emptyReads() {
		if line.Claim != string(architect.token) {
			continue
		}
		switch line.Reason {
		case "no answer within the bound":
			atTheBound = append(atTheBound, line)
		case "no answer within the reply bound":
			t.Fatalf("a read of %s, in no turn, ended at the reply bound (%+v), want it held to the fact's bound, %s", architect.token, line, streamDrainBound)
		}
	}
	if len(atTheBound) == 0 {
		t.Fatalf("no read of %s gave no totals at the fact's bound; its reads that gave none are %+v", architect.token, r.emptyReads())
	}
	for _, line := range atTheBound {
		if line.Waited != streamDrainBound {
			t.Fatalf("a read of %s, in no turn, waited %s on the held clock (%+v), want exactly the fact's bound, %s", architect.token, line.Waited, line, streamDrainBound)
		}
	}
	t.Logf("the review comment of %s waited for the fact's bound of %s while %s, in no turn, held its answer, and went on only once that bound fired", r.key, streamDrainBound, architect.token)
}

func holdAnswersOf(r *stepRecordsRig, holder, other *stepClaimant, state supervise.ClaimState) (*heldClock, []*stepClaimant) {
	t := r.t
	t.Helper()
	architect := r.worker(claim.RoleArchitect)
	architect.awaitAlone(architect.workedAlone())
	holder.waitState(state)
	reading := []*stepClaimant{holder, other}
	if len(r.claims) != len(reading) {
		t.Fatalf("the rig holds %d agents of %s, want its architect and its planner, whose calls each fact of %s reads", len(r.claims), r.key, r.key)
	}
	clock := holdReadClock(r)
	if !testwait.Holds(progressWait(t), 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
		t.Fatalf("%d bounds of a read stand armed on the held clock before any fact of the test, want none", readBoundsArmed(clock))
	}
	holder.holdReads.Store(true)
	t.Cleanup(func() {
		r.readClock.use(supervise.RealClock{})
		holder.holdReads.Store(false)
		clock.fire(totalsReplyBound)
		clock.fire(streamDrainBound)
	})
	t.Logf("%s is %s and answers no read of its calls; %s answers each", holder.token, state, other.token)
	return clock, reading
}

func progressWait(t *testing.T) time.Duration {
	return testwait.Bounded(t, stepRecordsWait, testwait.Margin)
}

type heldReview struct {
	r      *stepRecordsRig
	clock  *heldClock
	holder *stepClaimant
	what   string
	id     string
	base   int
	reads  int
}

func (r *stepRecordsRig) publishComment(clock *heldClock, holder *stepClaimant, what string, reads int) *heldReview {
	t := r.t
	t.Helper()
	_, base := clock.armed(totalsReplyBound)
	r.reviews++
	payload, err := json.Marshal(map[string]string{
		"action": "submitted", "kind": "review", "repo": liveRepo, "number": strconv.Itoa(r.number), "state": "COMMENTED",
		"commit_id": stepRecordsHead, "head_sha": stepRecordsHead, "author": stepRecordsPerson, "body": what,
		"review_id": strconv.Itoa(r.number*10 + r.reviews), "submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(ghrepo.MustParse(liveRepo)), r.number)
	id := r.publish(subject, "github", fmt.Sprintf("comment-%d-%d", r.number, r.reviews), string(payload))
	return &heldReview{r: r, clock: clock, holder: holder, what: what, id: id, base: base, reads: reads}
}

func (c *heldReview) heldAtTheReplyBound() {
	t := c.r.t
	t.Helper()
	want := c.base + c.reads
	bound := progressWait(t)
	var total int
	var applied bool
	testwait.Holds(bound, 20*time.Millisecond, func() bool {
		_, total = c.clock.armed(totalsReplyBound)
		applied = c.applied()
		return applied || total >= want
	})
	switch {
	case applied:
		t.Fatalf("%s (%s) of %s applied before a reply bound of its reads fired, with %d of the %d reply bounds of its reads armed, though %s answers no read: the fact read none of the held agent's calls",
			c.what, c.id, c.r.key, total-c.base, c.reads, c.holder.token)
	case total < want:
		t.Fatalf("%s (%s) of %s has not applied, and its reads armed %d reply bounds on the held clock within %s, want %d, one for each of its agents' reads once its request is written: %d fact bounds (%s) stand armed and none fired, so the fact waits for its fact bound while %s holds its answer",
			c.what, c.id, c.r.key, total-c.base, bound, c.reads, readBoundsArmed(c.clock), streamDrainBound, c.holder.token)
	}
	if c.applied() {
		t.Fatalf("%s (%s) of %s applied before the test fired its reply bound, though %s answers no read", c.what, c.id, c.r.key, c.holder.token)
	}
	t.Logf("%s (%s) of %s waits on the reply bound of each of its %d reads, with %d fact bounds (%s) armed", c.what, c.id, c.r.key, c.reads, readBoundsArmed(c.clock), streamDrainBound)
}

func (c *heldReview) goesOn() {
	t := c.r.t
	t.Helper()
	c.clock.advance(totalsReplyBound)
	if fired := c.clock.fire(totalsReplyBound); fired == 0 {
		t.Fatalf("no reply bound of the reads of %s (%s) stood armed when the test fired it", c.what, c.id)
	}
	bound := progressWait(t)
	if !testwait.Holds(bound, 20*time.Millisecond, c.applied) {
		live, total := c.clock.armed(streamDrainBound)
		t.Fatalf("%s (%s) of %s did not apply within %s of its reply bound firing, while %d of the %d fact bounds (%s) armed on the held clock stand armed and none fired",
			c.what, c.id, c.r.key, bound, live, total, streamDrainBound)
	}
	t.Logf("%s (%s) of %s applied once its reply bound fired, with no fact bound (%s) fired", c.what, c.id, c.r.key, streamDrainBound)
}

func (c *heldReview) applied() bool {
	c.r.t.Helper()
	applied, err := intake.Applied(c.r.t.Context(), c.r.st.Pool(), "github", []string{c.id})
	if err != nil {
		c.r.t.Fatalf("read whether %s (%s) applied: %v", c.what, c.id, err)
	}
	return applied[c.id]
}

func (c *stepClaimant) readsAnswered() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read
}
