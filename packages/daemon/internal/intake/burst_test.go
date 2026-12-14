package intake

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// burstTrees is how many issue trees the burst names, each a recorded root with a pull request
	// on its branch.
	burstTrees = 4
	// burstEach is how many Dispatch issue events, and how many checks settlements of its pull
	// request, the burst holds for each tree.
	burstEach = 4
	// burstHold is how long each fact holds what its transaction takes, on the test clock: the
	// handler's work, which the clock stands for.
	burstHold = time.Second
	// burstQuiet is how long, in real time, the driver waits for one more fact to start holding
	// before it moves the clock with fewer holding than could. It is what lets a run whose facts wait
	// for one another end with a measurement instead of a hang; where every fact that can hold has
	// started, the driver moves the clock at once.
	burstQuiet = time.Second
)

// A burst of Dispatch and GitHub events for several issue trees reaches the daemon's facts within
// its bound. Each fact holds its transaction for burstHold on the test clock, so the burst's cost is
// counted in holds: facts of one tree write that tree's rows and apply one after another, so the
// burst cannot end in fewer holds than its busiest tree has events (2*burstEach), and the bound
// allows two holds more. Facts of different trees apply at the same time, each consumer fetching
// and working several messages at once, so the burst ends near that floor. A daemon whose facts all
// take one lock, and whose consumers each handle one message at a time, ends the burst only after
// every one of its facts has held in turn: burstTrees*2*burstEach holds.
//
// The driver moves the clock one hold at a time: at once where a fact of every tree that still has
// events is holding, and after burstQuiet of real time where fewer are (burstQuiet). The test clock
// measures; the real clock only decides when to stop waiting for another fact to start.
func TestABurstOfEventsOfSeveralTreesAppliesWithinItsBound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := testJetStream(t)
	feed := newDispatchFeed()
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	// A hang guard, not the subject: a fact held on the test clock is held in real time for as long
	// as the driver takes to move it, and its acknowledgement window must not lapse meanwhile.
	spec.AckWait = testwait.Remaining(t)
	trees := seedBurstTrees(t, pool)

	clk := clocktest.New(time.Now())
	burst := newBurstLedger(trees)
	handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		tree, ok := burst.treeOf(fact)
		if !ok {
			return Result{}, nil
		}
		if err := clk.Sleep(ctx, burstHold); err != nil {
			return Result{}, err
		}
		store.OnCommit(ctx, func() { burst.applied(tree, clk.Now()) })
		return Result{}, nil
	})
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	defer runConsumers(t, consumers, handler)()

	start := clk.Now()
	publishBurst(t, js, feed, trees)
	quiet := driveBurst(t, clk, burst)

	last := burst.last().Sub(start)
	floor := 2 * burstEach * burstHold
	bound := floor + 2*burstHold
	serial := burstTrees * 2 * burstEach * burstHold
	t.Logf("the burst of %d events of %d trees: last fact applied at %s on the test clock; floor %s, bound %s, one fact at a time %s; the clock moved %d times with fewer facts holding than could",
		burstTrees*2*burstEach, burstTrees, last, floor, bound, serial, quiet)
	if last > bound {
		t.Fatalf("the burst's last fact applied at %s on the test clock, past its bound %s (its busiest tree's %d events and two holds more): facts of different trees did not apply at the same time; one fact at a time ends at %s, and the clock moved %d times with fewer facts holding than could",
			last, bound, 2*burstEach, serial, quiet)
	}
}

// burstTree is one tree of the burst: its root issue and the number of its pull request.
type burstTree struct {
	issue  string
	number int
}

// seedBurstTrees records burstTrees roots, each a tree of its own in the consumers' project, each
// with an open pull request on its branch, so their checks settlements are of recorded pull
// requests and apply.
func seedBurstTrees(t *testing.T, pool *pgxpool.Pool) []burstTree {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	trees := make([]burstTree, burstTrees)
	for i := range trees {
		tree := burstTree{issue: fmt.Sprintf("CAPTURE-%d", 700+i), number: 700 + i}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := records.PutIssue(ctx, tx, record.Issue{Key: tree.issue, Tree: tree.issue, Project: "CAPTURE", Title: tree.issue,
				Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 5,
				Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"}); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: tree.issue, Repo: "sjawhar/legion", Number: tree.number,
				Branch: "legion/" + tree.issue, Base: "main", HeadSHA: statusesHead, State: record.PullRequestOpen, Generation: 1})
		}); err != nil {
			t.Fatalf("seed %s and its pull request #%d: %v", tree.issue, tree.number, err)
		}
		trees[i] = tree
	}
	return trees
}

// publishBurst publishes, tree after tree, burstEach Dispatch issue events of each tree's root and
// burstEach checks settlements of its pull request, each under an event id of its own. feed stores
// each Dispatch event before it is published.
func publishBurst(t *testing.T, js jetstream.JetStream, feed *dispatchFeed, trees []burstTree) {
	t.Helper()
	for i, tree := range trees {
		for j := range burstEach {
			id := 70000 + i*burstEach + j
			publish(t, js, "notifications.dispatch.issue."+tree.issue+".issue.updated", feed.published(t,
				fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},`+
					`"payload":{"key":%q,"status":"in_progress","title":"a burst event","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`,
					id, tree.issue, 10+j, tree.issue)))
			payload := settlementPayload([]record.AttemptRun{{Name: "build", ID: int64(1 + j)}}, nil, nil)
			payload["number"] = fmt.Sprint(tree.number)
			payload["generation"] = 3 + j
			payload["snapshot"] = fmt.Sprintf("snapshot-%d", 3+j)
			publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d.checks", tree.number),
				settlementEnvelope(t, fmt.Sprintf("burst-checks-%d-%d", tree.number, j), payload))
		}
	}
}

// burstLedger counts, for each tree, the burst's facts still to apply, and keeps the test-clock
// time each one applied at.
type burstLedger struct {
	mu        sync.Mutex
	byIssue   map[string]string
	byNumber  map[int]string
	remaining map[string]int
	at        []time.Time
}

func newBurstLedger(trees []burstTree) *burstLedger {
	ledger := &burstLedger{byIssue: map[string]string{}, byNumber: map[int]string{}, remaining: map[string]int{}}
	for _, tree := range trees {
		ledger.byIssue[tree.issue] = tree.issue
		ledger.byNumber[tree.number] = tree.issue
		ledger.remaining[tree.issue] = 2 * burstEach
	}
	return ledger
}

// treeOf is the burst's tree fact names, and false for a fact that is not the burst's.
func (l *burstLedger) treeOf(fact Fact) (string, bool) {
	switch fact := fact.(type) {
	case DispatchIssue:
		tree, ok := l.byIssue[fact.Key]
		return tree, ok
	case PullRequestChecks:
		tree, ok := l.byNumber[fact.Number]
		return tree, ok
	}
	return "", false
}

func (l *burstLedger) applied(tree string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remaining[tree]--
	l.at = append(l.at, at)
}

// open is how many trees still have facts to apply: as many facts as could hold at once, one of
// each such tree.
func (l *burstLedger) open() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	open := 0
	for _, left := range l.remaining {
		if left > 0 {
			open++
		}
	}
	return open
}

func (l *burstLedger) last() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.MaxFunc(l.at, time.Time.Compare)
}

// driveBurst moves clk one hold at a time until every fact of the burst has applied, and answers how
// many of those moves it made with fewer facts holding than trees still open (burstQuiet).
func driveBurst(t *testing.T, clk *clocktest.Fake, burst *burstLedger) int {
	t.Helper()
	quiet := 0
	for burst.open() > 0 {
		want := burst.open()
		armed, changed := 0, time.Now()
		full := testwait.Until(t, "a fact of the burst holding", func() (bool, bool) {
			if burst.open() == 0 {
				return true, true
			}
			n := len(clk.Armed())
			if n != armed {
				armed, changed = n, time.Now()
			}
			if n >= want {
				return true, true
			}
			return false, n > 0 && time.Since(changed) >= burstQuiet
		})
		if burst.open() == 0 {
			break
		}
		if !full {
			quiet++
		}
		clk.Advance(burstHold)
	}
	return quiet
}
