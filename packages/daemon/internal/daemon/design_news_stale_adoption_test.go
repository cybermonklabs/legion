package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A phase task that carries news of the approved design is rendered anew at every send from the
// start's own text its news holds (designNews, renderNews), not from the text the delivery held.
// The commit in which the adoption's update of a stale working copy left the edits that no jj
// command had recorded is recorded on the claim after that adoption (supervise's LeftEdits), and
// the sentence that names it is composed into every prompt from that record, after the render
// (supervise's Delivery.message): the tester's phase task, carrying the news of version 5, is sent
// naming the commit, its prompt is refused, and the next send of the same task, whose adoption
// names no commit and whose text the render writes again, still names it, with the news. The
// tester is the role here because a reviewer's task adopts no working copy (supervise's adopts).
func TestAStaleAdoptionsCommitStaysInEverySendOfATaskThatCarriesNews(t *testing.T) {
	t.Parallel()
	const commit = "c45ff7e33d4899a2b99db849241fe128115021b0"
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.sup.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-reviewer[bot]", Email: "reviewer@example.com"}, nil
	}
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)

	// The implementer completes, and a person approves version 5 before the tester's start runs:
	// the reconcile leaves the news to that start, whose phase task carries it.
	r.complete(pathRoot)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	starts := r.run(startOf(pathRoot, claim.RoleTester, false))
	if len(starts) != 1 {
		t.Fatalf("the tester's phase starts = %d, want one", len(starts))
	}

	// The tester comes up with its working copy stale: the adoption answers the commit that holds
	// the edits, and the agent refuses the prompt.
	r.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{commit}})
	token := mustClaimToken(t, pathRoot, claim.RoleTester)
	tester, found := r.sup.Machine(token)
	if !found {
		t.Fatal("the tester's start created no claim")
	}
	conn := fake.NewConn()
	conn.RefusePrompt("the model provider refused the request")
	r.conns.Register(token, conn)
	tester.Wait()
	generation := tester.Claim().Generation
	session := "ses-legion-800-tester"
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl",
			CapabilityHash: []byte("capability-of-" + session)},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := tester.Handle(r.ctx, ev); err != nil {
			t.Fatalf("handle %T of %s: %v", ev, token, err)
		}
	}
	tester.Wait()

	says := func(when string, message string) {
		t.Helper()
		for _, want := range []string{
			"Before this task, the working copy was stale.",
			"left the edits that no jj command had recorded in commit " + commit + ", and they are no longer on disk",
			"The approved design of LEGION-800 changed for LEGION-800, which you hold in testing:",
			"version 5, since version 4, which your phase last took",
		} {
			if !strings.Contains(message, want) {
				t.Fatalf("%s, the tester was prompted %q, want it to say %q", when, message, want)
			}
		}
	}
	first := conn.Prompts()
	if len(first) != 1 {
		t.Fatalf("the tester's prompts = %+v, want the phase task, once", first)
	}
	says("at the first send", first[0].Message)

	// The next send of the same task: its adoption names no commit, and the render writes its text
	// again from the news it carries.
	r.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	conn.FailPrompt(nil)
	r.hello(tester)
	again := promptsAfter(conn, 1)
	if len(again) != 1 {
		t.Fatalf("the tester's prompts after the refused one = %+v, want the task sent again, once", again)
	}
	says("at the send after the refused one", again[0].Message)
	if left := tester.Claim().LeftEdits; !left.Tells() || len(left.Commits) != 1 || left.Commits[0] != commit {
		t.Fatalf("the tester's claim records %+v, want %s untold: no turn has taken a prompt that named it", left, commit)
	}
}
