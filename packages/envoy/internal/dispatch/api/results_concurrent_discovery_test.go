package api

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReadRefusedTheClaimNeverAnswersWithoutTheHeadAnotherReadFinds runs two reads of an issue
// whose pull request 41 is open at headCommit, where k1 holds a pass and k3 a fail, and whose k1
// holds a pass at unheadedCommit, for which GitHub names pull request 61 of the issue, open and
// headed there, which no envelope announced. Read A is a writer's; read B is, in one subtest of
// each row, a writer's and a read-only caller's, on a Dispatch of its own. The test holds each read
// at a point of its read-through of unheadedCommit (server.resultsReadingThrough, resultsClaiming,
// resultsClaimed) to make each order the rows name, and reads B's answer through the route.
//
// In every row where A's ask succeeds, B's answer is the oracle, the answer a read alone gives once
// the head is learned: pull request 61 is a basis and a subject of both checks, the pass at
// unheadedCommit stands there, k1 answers yes and k3 no. The control is that oracle itself: an
// answer of B's with pull request 61 missing from its bases and subjects, or with read_failed,
// fails the row.
func TestAReadRefusedTheClaimNeverAnswersWithoutTheHeadAnotherReadFinds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string)
	}{
		{
			name: "B is refused the claim while A holds it, and A stores after B answers",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.hold(raceClaiming, raceB)
				aClaimed := gates.hold(raceClaimed, raceA)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				bClaiming.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B is refused the claim after A has stored",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bClaiming := gates.hold(raceClaiming, raceB)
				aClaimed := gates.hold(raceClaimed, raceA)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the claim of the commit", bClaiming.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bClaiming.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "B's stored-heads check finds the head A stored after B read its bases",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				bReading := gates.hold(raceReadingThrough, raceB)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the stored-heads check of the commit", bReading.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bReading.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig, read, head)
			},
		},
		{
			name: "A claims before B's speculative reads, so B asks GitHub itself",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				aClaimed := gates.hold(raceClaimed, raceA)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				before := rig.github.snapshot()
				read := rig.finish(t, testwait.Receive(t, "B's answer", rig.start(t, raceRead(t.Context(), raceB), b)), b, "B's read")
				asked := rig.github.since(before)
				t.Logf("B, while A held the claim, asked GitHub %v", asked)
				if stored := learnedHeadRows(t, rig); stored != 0 {
					t.Errorf("while A held the claim, Dispatch stored %d rows of pull request 61, want none: B stores nothing", stored)
				}
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig, read, head)
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				if stored := learnedHeadRows(t, rig); stored != 1 {
					t.Errorf("after A's read Dispatch stores %d rows of pull request 61, want A's one", stored)
				}
			},
		},
		{
			name: "A's ask fails, and B, refused by A's claim, answers read_failed",
			run: func(t *testing.T, rig *discoveryRig, gates *raceGates, b discoveryCaller, head string) {
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				rig.finish(t, testwait.Receive(t, "A's answer", rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)), discoveryWriter, "A's read")
				read, asked := rig.read(t, b, "B's read")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, b discoveryCaller) {
				rig, head := newDiscoveryIssue(t, fixtureAppPEM(t), false)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
				gates := newRaceGates(t)
				gates.install(rig.served)
				row.run(t, rig, gates, b, head)
			})
		})
	}
}

func wantLearnedHead(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

func learnedHeadRows(t *testing.T, rig *discoveryRig) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull request 61: %v", err)
	}
	return count
}

type raceReadKey struct{}

const (
	raceA = "A"
	raceB = "B"
)

func raceRead(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, raceReadKey{}, name)
}

type racePoint int

const (
	raceReadingThrough racePoint = iota
	raceClaiming
	raceClaimed
)

type raceGates struct {
	t     *testing.T
	gates map[racePoint]map[string]*claimGate
}

type claimGate struct {
	arrived chan struct{}
	release chan struct{}
	reached sync.Once
	opened  sync.Once
}

func newRaceGates(t *testing.T) *raceGates {
	return &raceGates{t: t, gates: map[racePoint]map[string]*claimGate{}}
}

func (g *raceGates) hold(point racePoint, name string) *claimGate {
	if g.gates[point] == nil {
		g.gates[point] = map[string]*claimGate{}
	}
	gate := &claimGate{arrived: make(chan struct{}), release: make(chan struct{})}
	g.gates[point][name] = gate
	return gate
}

func (g *raceGates) install(served *server) {
	served.resultsReadingThrough = g.hook(raceReadingThrough)
	served.resultsClaiming = g.hook(raceClaiming)
	served.resultsClaimed = g.hook(raceClaimed)
}

func (g *raceGates) hook(point racePoint) func(ctx context.Context, repo, sha string) {
	return func(ctx context.Context, _, sha string) {
		name, _ := ctx.Value(raceReadKey{}).(string)
		gate := g.gates[point][name]
		if gate == nil || sha != unheadedCommit {
			return
		}
		gate.reached.Do(func() { close(gate.arrived) })
		select {
		case <-gate.release:
		case <-ctx.Done():
		case <-g.t.Context().Done():
		}
	}
}

func (g *claimGate) open() {
	g.opened.Do(func() { close(g.release) })
}
