package api

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_concurrent_discovery_test.go holds what a results read answers while another read of
// the same issue learns the pull request headed at one of its results' commits. Read A, a
// writer's, claims the commit, asks GitHub and stores the pull request it names; read B asks about
// the same commit before, during and after that. Whatever the order, B answers as a read alone
// would: the pull request a read is finding is one of B's heads, and a read refused the claim never
// answers as though that head were not there. Where A's ask fails, B, refused by A's claim, answers
// the result not known for read_failed, and names A's read: its log_id, its moment and its error.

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
		run  func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string)
	}{
		{
			// B has passed the stored-heads check and waits at its claim while A takes the claim
			// and waits before its store; B goes on, is refused, and answers, and only then does A
			// store.
			name: "B is refused the claim while A holds it, and A stores after B answers",
			run: func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string) {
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
				wantLearnedHead(t, rig.discoveryRig, read, head)
			},
		},
		{
			// As above, but A stores and answers before B, still waiting at its claim, goes on and
			// is refused.
			name: "B is refused the claim after A has stored",
			run: func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string) {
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
				wantLearnedHead(t, rig.discoveryRig, read, head)
			},
		},
		{
			// B has read its bases and waits before the stored-heads check while A claims, stores
			// and answers; B's check then finds A's head and returns before any claim.
			name: "B's stored-heads check finds the head A stored after B read its bases",
			run: func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string) {
				bReading := gates.hold(raceReadingThrough, raceB)
				bAnswer := rig.start(t, raceRead(t.Context(), raceB), b)
				testwait.Receive(t, "B to reach the stored-heads check of the commit", bReading.arrived)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				bReading.open()
				read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), b, "B's read")
				wantLearnedHead(t, rig.discoveryRig, read, head)
			},
		},
		{
			// A claims before B plans, so B's planning takes the commit as a join-only pair of A's
			// fetch, which has landed (commitPullFlights). B is refused the claim while A waits before
			// its store, answers from A's answer for its own request alone, asks GitHub nothing for the
			// commit and stores nothing; A's store then stands.
			name: "A claims before B plans, so B takes A's fetch and asks GitHub nothing",
			run: func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string) {
				aClaimed := gates.hold(raceClaimed, raceA)
				aAnswer := rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)
				testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
				before := rig.github.snapshot()
				read := rig.finish(t, testwait.Receive(t, "B's answer", rig.start(t, raceRead(t.Context(), raceB), b)), b, "B's read")
				asked := rig.github.since(before)
				t.Logf("B, while A held the claim, asked GitHub %v", asked)
				if stored := learnedHeadRows(t, rig.discoveryRig); stored != 0 {
					t.Errorf("while A held the claim, Dispatch stored %d rows of pull request 61, want none: B stores nothing", stored)
				}
				aClaimed.open()
				rig.finish(t, testwait.Receive(t, "A's answer", aAnswer), discoveryWriter, "A's read")
				wantLearnedHead(t, rig.discoveryRig, read, head)
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				if stored := learnedHeadRows(t, rig.discoveryRig); stored != 1 {
					t.Errorf("after A's read Dispatch stores %d rows of pull request 61, want A's one", stored)
				}
			},
		},
		{
			// A's ask fails, and A's read answers before B starts, so B waits on nothing: B,
			// refused by the claim A's failed ask took, asks GitHub nothing and answers the result
			// not known for read_failed, as each check whose heads that discovery could add to. A's
			// line names A's failure under A's log_id, and B's line names A's read as the read its
			// answer rests on: A's log_id, the moment A's claim was granted, and A's error.
			name: "A's ask fails, and B, refused by A's claim, answers read_failed",
			run: func(t *testing.T, rig *diagnosticsRig, gates *raceGates, b discoveryCaller, head string) {
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				mark, aAt := rig.logged.Len(), rig.clock.now()
				rig.finish(t, testwait.Receive(t, "A's answer", rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)), discoveryWriter, "A's read")
				aLines := logtest.JSONLines(t, rig.logged.String()[mark:])
				aID := rig.logID(t, aLines)
				pulls := map[string]any{"repo": parityRepo, "commit": unheadedCommit}
				wantCause(t, aLines, aID, causeWant{dependencyCommitPulls, pulls, "500"})
				before := rig.github.snapshot()
				read, bID, bLines := rig.readLogged(t, b, "B's read")
				asked := rig.github.since(before)
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				if bID == aID {
					t.Fatalf("A and B name one log_id %s, want one each", aID)
				}
				wantEarlier(t, bLines, bID, causeWant{dependencyCommitPulls, pulls, "claim"}, earlierAt(aID, aAt, "500"))
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, b discoveryCaller) {
				rig, head := newLoggedDiscoveryIssue(t, fixtureAppPEM(t))
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
				gates := newRaceGates(t)
				gates.install(rig.served)
				row.run(t, rig, gates, b, head)
			})
		})
	}
}

// newLoggedDiscoveryIssue is newDiscoveryIssue's issue with its pull request 41 open, on a Dispatch
// whose lines go to a JSON log of its own (newDiagnosticsRig).
func newLoggedDiscoveryIssue(t *testing.T, appKey string) (*diagnosticsRig, string) {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, "FDQ", nil)
	rig.upload(t, siblingChecks)
	storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, failAtHead, "k3", "fail", headCommit)
	return rig, fmt.Sprintf("pull request 41 at %.7s", headCommit)
}

// wantLearnedHead asserts the oracle of TestAReadRefusedTheClaimNeverAnswersWithoutTheHeadAnotherReadFinds
// on newDiscoveryIssue's issue, whose stored head's basis is head: pull request 61, open at
// unheadedCommit, is a basis and a subject of both checks, k1's pass there stands at it, k1 answers
// yes with a pass at each head, and k3 no.
func wantLearnedHead(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

// learnedHeadRows is how many rows of pull request 61 the rig's database holds.
func learnedHeadRows(t *testing.T, rig *discoveryRig) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull request 61: %v", err)
	}
	return count
}

// raceReadKey is the key of the name a read of a row that orders reads carries on its request's
// context (raceRead), which the server's read-through hooks read to tell the reads apart.
type raceReadKey struct{}

// The names of the two reads.
const (
	raceA = "A"
	raceB = "B"
)

// raceRead is ctx carrying the read's name.
func raceRead(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, raceReadKey{}, name)
}

// racePoint is a point of a read's read-through of one commit where a gate can hold it: each of the
// server's read-through hooks.
type racePoint int

const (
	// raceReadingThrough is before the read asks whether a stored head is the commit
	// (server.resultsReadingThrough).
	raceReadingThrough racePoint = iota
	// raceClaiming is before the read takes or reads the commit's claim (server.resultsClaiming).
	raceClaiming
	// raceClaimed is after a writer's read was granted the claim and before it stores
	// (server.resultsClaimed).
	raceClaimed
	// raceStored is after a writer's read stored GitHub's answer under its claim and before it ends
	// the claim (server.resultsStored), keepFetched's store among them.
	raceStored
)

// raceGates is each gate a row holds a read at, by point and by the read's name, and the read id
// each named read carried at a hook (id). A row registers every gate (hold, holdAt) before it
// starts a read, so the hooks only read the map of gates.
type raceGates struct {
	t     *testing.T
	gates map[racePoint]map[string]*claimGate
	mu    sync.Mutex
	ids   map[string]string
}

// claimGate holds each read that reaches it on one of its commits until the test opens it, and
// lets every read through from then on; arrived is closed at the first.
type claimGate struct {
	commits []string
	arrived chan struct{}
	release chan struct{}
	reached sync.Once
	opened  sync.Once
}

func newRaceGates(t *testing.T) *raceGates {
	return &raceGates{t: t, gates: map[racePoint]map[string]*claimGate{}, ids: map[string]string{}}
}

// hold registers the gate that holds the read named name at point, on unheadedCommit.
func (g *raceGates) hold(point racePoint, name string) *claimGate {
	return g.holdAt(point, name, unheadedCommit)
}

// holdAt registers the gate that holds the read named name at point, on each of commits.
func (g *raceGates) holdAt(point racePoint, name string, commits ...string) *claimGate {
	if g.gates[point] == nil {
		g.gates[point] = map[string]*claimGate{}
	}
	gate := &claimGate{commits: commits, arrived: make(chan struct{}), release: make(chan struct{})}
	g.gates[point][name] = gate
	testcleanup.Add(g.t, gate.open)
	return gate
}

// install sets the server's read-through hooks to the gates, before any read of the row starts.
func (g *raceGates) install(served *server) {
	served.resultsReadingThrough = g.hook(raceReadingThrough)
	served.resultsClaiming = g.hook(raceClaiming)
	served.resultsClaimed = g.hook(raceClaimed)
	served.resultsStored = g.hook(raceStored)
}

// id is the read id (delivery.ReadIDOf), its request's log_id, that the read named name carried
// at the first hook it reached.
func (g *raceGates) id(name string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ids[name]
}

// hook is the server's hook for point: it holds the read its context names at the gate registered
// for that read and point, where the commit is one of the gate's.
func (g *raceGates) hook(point racePoint) func(ctx context.Context, repo, sha string) {
	return func(ctx context.Context, _, sha string) {
		name, _ := ctx.Value(raceReadKey{}).(string)
		g.mu.Lock()
		if name != "" && g.ids[name] == "" {
			g.ids[name] = delivery.ReadIDOf(ctx)
		}
		g.mu.Unlock()
		gate := g.gates[point][name]
		if gate == nil || !slices.Contains(gate.commits, sha) {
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

// open lets the read the gate holds, and every later one, through.
func (g *claimGate) open() {
	g.opened.Do(func() { close(g.release) })
}

// TestLearnReadsTheAnsweredRecordsBeforeTheHeads: k1 holds a pass at unheadedCommit, for which
// GitHub names pull request 61 of the issue, open and headed past it at pastHeadCommit. At the
// read's first read of the issue's heads, another process begins to store pull request 61 and
// record GitHub's answer for the commit as stored for every process (storeBesideTheHeadsRead),
// which commits once a statement of the read waits on it, or once the read has ended. A read that
// read the answered records after the heads would wait on that store and take the record without
// pull request 61 among its bases. The read then either compares k1 with pull request 61 or asks
// GitHub for the commit: it never holds the commit off GitHub while pull request 61 is missing from
// its bases. The other process's store lands in both cases.
func TestLearnReadsTheAnsweredRecordsBeforeTheHeads(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	learned := fmt.Sprintf("pull request 61 at %.7s", pastHeadCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newDiscoveryIssue(t, appKey, false)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, pastHeadCommit, rig.issue)))
		end := storeBesideTheHeadsRead(t, rig, 61, pastHeadCommit, unheadedCommit)
		read, asked := rig.read(t, caller, "the read beside another process's store")
		if !end() {
			t.Error("the other process's store of pull request 61 and its record did not land: the read's first read of the heads began none")
		}
		bases := parityBases(checkOf(t, read, "k1"))
		if asked[pullsKey(parityRepo, unheadedCommit)] == 0 && !slices.Contains(bases, learned) {
			t.Errorf("the read held %s off GitHub while k1 compares with %v, without %s", unheadedCommit, bases, learned)
		}
	})
}

// storeBesideTheHeadsRead lands another process's write of pull request number of parityRepo, open
// at head and attributed to the rig's issue with a whole read's marker, and its record that GitHub's
// answer for sha is stored (delivery.RecordCommitPullAnswered), from the rig's next read's first read
// of the issue's heads (server.resultsReadContext). There a transaction of the test's takes
// commit_pull_reads, so a read or a write of the records waits on it, and writes the pull request,
// which no other transaction sees before the commit. It runs on a connection of its own
// (store.Pool.Dedicated), so it holds none of the connections the read takes from the server's
// pool. Once a backend waits on the transaction (pg_blocking_pids), or once end is called, it writes
// the record and commits. end returns once the transaction has ended, and answers whether it
// committed.
func storeBesideTheHeadsRead(t *testing.T, rig *discoveryRig, number int, head, sha string) (end func() bool) {
	t.Helper()
	pool := rig.stack.rig.database.Pool
	notBefore, learnedAt := rig.clock.now().Add(delivery.CommitPullSettledFor), rig.clock.now().Add(-time.Minute)
	done, ended := make(chan struct{}), make(chan struct{})
	var begun, stopped sync.Once
	var committed atomic.Bool
	hold := func() {
		ctx := context.Background()
		conn, err := pool.Dedicated(ctx, "the other process")
		if err != nil {
			t.Errorf("open the other process's connection: %v", err)
			close(ended)
			return
		}
		finish := func() {
			_ = conn.Close(ctx)
			close(ended)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Errorf("begin the other process's transaction: %v", err)
			finish()
			return
		}
		var pid int64
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Errorf("read the other process's backend: %v", err)
			_ = tx.Rollback(ctx)
			finish()
			return
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`lock table commit_pull_reads in access exclusive mode`, nil},
			{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
				attribution_whole_read_at)
			values ($1, $2, $3, 'legion/x', 'main', 'open', $4, $5, $5, clock_timestamp())`,
				[]any{parityRepo, number, head, rig.issue, learnedAt}},
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				t.Errorf("the other process's write %q: %v", statement.sql, err)
				_ = tx.Rollback(ctx)
				finish()
				return
			}
		}
		go func() {
			defer finish()
			for waiting := false; !waiting; {
				if err := tx.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
					where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Errorf("read what waits on the other process's transaction: %v", err)
					_ = tx.Rollback(ctx)
					return
				}
				if waiting {
					break
				}
				select {
				case <-done:
					waiting = true
				case <-time.After(10 * time.Millisecond):
				}
			}
			if _, err := tx.Exec(ctx, `insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at)
				values ($1, $2, $3, true, clock_timestamp())`, parityRepo, sha, notBefore); err != nil {
				t.Errorf("record the other process's answer: %v", err)
				_ = tx.Rollback(ctx)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit the other process's store: %v", err)
				return
			}
			committed.Store(true)
		}()
	}
	rig.served.resultsReadContext = func(ctx context.Context, dependency string) context.Context {
		if dependency == dependencyIssueHeads {
			begun.Do(hold)
		}
		return ctx
	}
	end = func() bool {
		begun.Do(func() { close(ended) })
		stopped.Do(func() { close(done) })
		<-ended
		return committed.Load()
	}
	testcleanup.Add(t, func() { end() })
	return end
}
