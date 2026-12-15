package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// pullRequestHead is the head of an issue's pull request as a test's record holds it: the daemon
// reads it at each reviewer launch (specs.reviewCommits) and at each send to a reviewer
// (supervise.Deps.ReviewHead), as workflowRuntime.reviewCommits and workflowRuntime.reviewHead
// serve them in production from one record (recordedReviewPR).
type pullRequestHead struct {
	mu   sync.Mutex
	head string
}

func (p *pullRequestHead) set(head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.head = head
}

func (p *pullRequestHead) read(context.Context, string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.head, nil
}

// A reviewer process can outlive its round. If the pull request head moves,
// the supervisor starts a process at the new head before it sends the next
// round. The first process never receives that round.
func TestAReviewersNextRoundWaitsForAProcessAtTheNewHead(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const first, second = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	recorded := &pullRequestHead{head: first}
	var mu sync.Mutex
	var clones []string
	cloned := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(clones)
	}
	repo := ghrepo.MustParse("acme/widgets")
	builder := specs{
		stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits: func(ctx context.Context, issue string, _ time.Time) (string, string, error) {
			head, err := recorded.read(ctx, issue)
			return head, "", err
		},
		prepareReview: func(_ context.Context, _ string, _ ghrepo.Repository, _, _, at string) error {
			mu.Lock()
			defer mu.Unlock()
			clones = append(clones, at)
			return nil
		},
		reviewGit: "/usr/bin/git",
	}

	ctx := context.Background()
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "legion", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: builder, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		ReviewHead:     recorded.read,
	}
	t.Cleanup(sup.stop)
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	conn := fake.NewConn()
	conns.Register(token, conn)
	handle := func(events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		machine.Wait()
	}
	ready := func() {
		t.Helper()
		generation := machine.Claim().Generation
		handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer",
			SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
	}

	handle(supervise.RequestSpawn{Claim: token})
	ready()
	handle(supervise.RequestDeliver{Claim: token, Task: "review round one", Phase: phase.Reviewing, Generation: 1})
	handle(supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token})
	if got := cloned(); !slices.Equal(got, []string{first}) {
		t.Fatalf("the reviewer prepared %q, want once at the first head", got)
	}
	if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, "review round one") {
		t.Fatalf("the reviewer was sent %+v, want round one", prompts)
	}

	// The implementer pushes the review's fixes; the reviewer's next round is handed to it.
	recorded.set(second)
	handle(supervise.RequestDeliver{Claim: token, Task: "review round two", Phase: phase.Reviewing, Generation: 1})
	if prompts := conn.Prompts(); len(prompts) != 1 {
		t.Fatalf("round two reached the process launched at the first head: %+v", prompts)
	}
	if got := cloned(); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("the reviewer prepared %q, want the first head and then the second", got)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != second || resumes[0].Spec.ResumeSessionFile != "/sessions/reviewer.jsonl" {
		t.Fatalf("the reviewer was resumed %+v, want once, on its session, at the second head", resumes)
	}

	ready()
	prompts := conn.Prompts()
	if len(prompts) != 2 || !strings.Contains(prompts[1].Message, "review round two") {
		t.Fatalf("the reviewer was sent %+v, want round two once its process at the second head is ready", prompts)
	}
}

// headSpecs builds every launch as outboxSpecs does, giving a reviewer the head its record holds
// at that build, as the daemon's own spec builder does (specs.reviewCommits).
type headSpecs struct{ recorded *pullRequestHead }

func (s headSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := outboxSpecs{}.SpawnSpec(ctx, c)
	if err != nil || c.Role != claim.RoleReviewer {
		return spec, err
	}
	spec.ReviewHead, err = s.recorded.read(ctx, c.Issue)
	return spec, err
}

// A reviewer holding no task whose pod an idle release took at the head its process was launched
// at, and which a message over Envoy wakes once its pull request's head has moved, is launched at
// the moved head, and the first prompt that process is sent gives it the Legion footer of that
// head, as intake reads it off a review that ends with it. Without it the reviewer's newest footer
// names the head it was released at, and the round refuses each review it ends with it. The
// control is the same wake at the head it was released at: its launch records nothing, and it is
// sent nothing, since any footer a prompt gave it before names that head.
func TestAReviewerWokenAtAMovedHeadAfterAnIdleReleaseIsGivenItsFooter(t *testing.T) {
	t.Parallel()
	const released, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, woken := range []string{moved, released} {
		t.Run("woken at "+woken, func(t *testing.T) {
			t.Parallel()
			recorded := &pullRequestHead{head: released}
			ctx := context.Background()
			conns := fake.NewConns()
			sup := newSupervisor(ctx, nil, "legion", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{
				Runtime: fake.NewRuntime(), Conns: conns, Store: &outboxClaimStore{}, Specs: headSpecs{recorded: recorded}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				RefreshGate:    supervise.NewRefreshGate(0),
				ReviewHead:     recorded.read,
			}
			t.Cleanup(sup.stop)
			token := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-209", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the reviewer's claim: %v", err)
			}
			conn := fake.NewConn()
			conns.Register(token, conn)
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := machine.Handle(ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
				machine.Wait()
			}
			ready := func() {
				t.Helper()
				generation := machine.Claim().Generation
				handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer",
					SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()})
				handle(supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
			}

			handle(supervise.RequestSpawn{Claim: token})
			ready()
			if prompts := conn.Prompts(); len(prompts) != 0 {
				t.Fatalf("the reviewer holding no task was sent %+v at its first launch, want nothing", prompts)
			}
			handle(supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Reason: "the issue's pod was idle"})
			recorded.set(woken)
			handle(supervise.RequestRuleResume{Claim: token, Reason: "a message over Envoy reached the released reviewer"})
			if c := machine.Claim(); c.ReviewLaunchHead != woken || c.Generation != 2 {
				t.Fatalf("the woken reviewer was launched at %q, generation %d, want %s, generation 2", c.ReviewLaunchHead, c.Generation, woken)
			}
			ready()
			prompts := conn.Prompts()
			if woken == released {
				if len(prompts) != 0 {
					t.Fatalf("the reviewer woken at %s, the head it was released at, was sent %+v, want nothing", released, prompts)
				}
				return
			}
			if len(prompts) == 0 {
				t.Fatalf("the reviewer woken at %s was sent nothing, so the newest footer it was given names %s: want its first prompt to give the footer of %s", moved, released, moved)
			}
			if footer := (intake.PullRequestReview{Body: prompts[0].Message}); footer.LegionHead() != moved || footer.LegionSession() != "ses-reviewer" {
				t.Fatalf("the first prompt to the reviewer woken at %s gives a footer of head %q and session %q, want %s and ses-reviewer: %q",
					moved, footer.LegionHead(), footer.LegionSession(), moved, prompts[0].Message)
			}
		})
	}
}

// A message the daemon holds for a reviewer — a merge forward's hold or landed message — reaches
// the reviewer's session through Envoy, not through a send of the reviewer's machine, so it is held
// to the same rule as a task: while the process the reviewer runs was launched at another head than
// the one its record holds, the row publishes nothing and waits, the reviewer is started again at
// the record's head, and the row publishes once that process is ready. The reviewer here is
// re-adopted from a row that records no launch head, as an earlier release's launch leaves it
// (supervise.Claim.ReviewLaunchHead), so it is started again too. The message it is told ends with
// the rules of a deciding round and the footer of the head the new process reads, since it comes
// back with no task to carry them.
func TestAMessageHeldForAReviewerWaitsForAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	const before, landed = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	publisher := &holderPublisher{}
	runner, sup, _ := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
	recorded := &pullRequestHead{head: landed}
	sup.deps.ReviewHead = recorded.read
	sup.deps.Specs = headSpecs{recorded: recorded}
	rt := sup.deps.Runtime.(*fake.Runtime)
	conns := sup.deps.Conns.(*fake.Conns)

	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	live := liveClaim(1, token, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "LEGION-208", "LEGION-208", claim.RoleReviewer, supervise.StateIdle
	machine, _, err := sup.Create(ctx, live, "")
	if err != nil {
		t.Fatalf("create the re-adopted reviewer's claim: %v", err)
	}
	conns.Register(token, fake.NewConn())

	payload := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardLanded, Head: before, Landed: landed,
		Base: "main", Phase: phase.Reviewing, PullRequest: 86}
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now())
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	held := heldMessage{issue: issue, token: token, role: claim.RoleReviewer, what: "the merge-forward landed message of LEGION-208",
		message: "read what changed since " + before + " and go on at " + landed, attributes: []any{"row", row.ID},
		claimEnded: "ended", delivered: "delivered"}
	attempt := func() error {
		t.Helper()
		err := runner.deliverHeld(ctx, row, held)
		machine.Wait()
		return err
	}
	if err := attempt(); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the first attempt = %v, want a wait for the reviewer at %s", err, landed)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the first attempt published %d times to the reviewer at an unknown head, want none", attempts)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != landed {
		t.Fatalf("the reviewer was resumed %+v, want once, at %s", resumes, landed)
	}
	if err := attempt(); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the attempt while the reviewer launches = %v, want a wait", err)
	}

	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: live.Session, SessionFile: live.SessionFile, PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: generation, Session: live.Session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	machine.Wait()
	if err := attempt(); err != nil {
		t.Fatalf("the attempt once the reviewer is ready at %s = %v, want the message published", landed, err)
	}
	want := held.message + reviewround.Contract(live.Session, landed, live.GivenEntry, nil) + "\n\n" + reviewround.LaunchHeadLabel + ": " + landed + "."
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].message != want {
		t.Fatalf("delivered %+v, want once %q: the message, then the contract filled in for the reviewer's session and %s", delivered, want, landed)
	}
	if resumes := rt.CallsOf("Resume"); len(resumes) != 1 {
		t.Fatalf("the reviewer was resumed %d times, want once", len(resumes))
	}
}

// A message the daemon holds for a reviewer ends with a Legion footer for each pull request the
// reviewer's task names beside its own, read through the supervisor's own read of the record
// (supervise.Deps.ReviewLinked) when the message goes: the footer intake reads off a review that
// ends with it names the linked pull request's head. A read that fails holds the row with that
// error, and nothing is published.
func TestAMessageHeldForAReviewerGivesTheFooterOfEachLinkedPullRequest(t *testing.T) {
	t.Parallel()
	const launched, linkedHead = "1111111111111111111111111111111111111111", "6990699069906990699069906990699069906990"
	publisher := &holderPublisher{}
	runner, sup, _ := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
	recorded := &pullRequestHead{head: launched}
	sup.deps.ReviewHead = recorded.read
	linked := []reviewround.Linked{{Name: "acme/deploy#6990", Head: linkedHead}}
	refused := errors.New("read the pull requests LEGION-208 links: the record is down")
	var mu sync.Mutex
	failing := true
	sup.deps.ReviewLinked = func(context.Context, string) ([]reviewround.Linked, error) {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return nil, refused
		}
		return linked, nil
	}

	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	live := liveClaim(1, token, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "LEGION-208", "LEGION-208", claim.RoleReviewer, supervise.StateIdle
	live.ReviewLaunchHead, live.ReviewLaunchGeneration = launched, live.Generation
	if _, _, err := sup.Create(ctx, live, ""); err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())

	row := mustOutboxRow(t, "LEGION-208", record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardHold, Head: launched,
		Base: "main", Phase: phase.Reviewing, PullRequest: 86, Why: record.ConflictCheckNotGreen}, time.Now())
	held := heldMessage{issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing},
		token: token, role: claim.RoleReviewer, what: "the merge-forward hold of LEGION-208", message: "hold the workspace",
		attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered"}
	if err := runner.deliverHeld(ctx, row, held); !errors.Is(err, refused) {
		t.Fatalf("the attempt whose read of the linked pull requests failed = %v, want that read's error", err)
	}
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the attempt whose read of the linked pull requests failed published %d times, want none", attempts)
	}

	mu.Lock()
	failing = false
	mu.Unlock()
	if err := runner.deliverHeld(ctx, row, held); err != nil {
		t.Fatalf("the attempt once the record answers = %v, want the message published", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 {
		t.Fatalf("delivered %+v, want the message once", delivered)
	}
	var heads []string
	for _, piece := range strings.SplitAfter(delivered[0].message, "-->") {
		heads = append(heads, (intake.PullRequestReview{Body: piece}).LegionHead())
	}
	if !slices.Contains(heads, launched) || !slices.Contains(heads, linkedHead) {
		t.Fatalf("the message held for the reviewer gives footers of the heads %q, want %s, its own, and %s, the linked one's: %q",
			heads, launched, linkedHead, delivered[0].message)
	}
}
