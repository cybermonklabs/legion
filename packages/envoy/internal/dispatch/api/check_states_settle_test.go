// check_states_settle_test.go holds how a settle starts and runs (check_states.go): the trigger of
// each table a state reads marks the issue owed, whoever wrote the row; the writer's commit wakes
// the loop and the background pass settles a mark no wake started; two writers and two settlers
// end with the state Dispatch computes; a settle asks GitHub nothing about a check it publishes no
// state of; the lease pool counts the loop; and a held hook ends with its test. The rig is
// check_states_test.go's.
package api

//ci:reads packages/envoy/cmd/dispatch/main.go TestTheLeasePoolCountsTheCheckStatesLoop parses ../../../cmd/dispatch/main.go for the lease pool's reservations it counts

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes: two settlers, A and B, as
// two processes, each on a lease connection of its own. Writer 1 records a pass of k1 at H1 as the
// implementer, writer 2 retracts it, and the settles run in a fixed order, held at the settler's
// hooks. After each step the published state of k1 at H1 is the one a fresh computation gives and
// no mark of ACME-1 is left, and the events of k1 at H1 are yes, no, yes, no and no for fail. The
// hooks also count A's computes and read the marks each of A's rounds read (dueMarksOf, the read
// the round has just made, with nothing between): in step 2 A computes twice and publishes nothing
// while it is held; in step 4 one compute settles the marks of both writes; in step 5 writer 3's
// mark has the lower id, A's first round reads the mark of k2 alone and its second the mark of
// writer 3, which the first round left. Each of these is asserted after the step's stored-state
// comparison, so a fault that changes the step's events still fails at its events first.
func TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes(t *testing.T) {
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	a, b := rig.settler, rig.newSettler(t, "check states of a second process")
	settleOwedBy(t, rig, b)
	ctx := store.WithTransactionTracking(t.Context())
	var k1 []checkStatesEvent
	// computes counts A's computes; read holds the ids of the marks each of A's rounds read. The
	// hooks run on A's goroutine, and the test reads both once A's settle has answered.
	var computes atomic.Int32
	var read [][]int64
	var readErr error
	readMarks := func(issue string) {
		marks, _, err := dueMarksOf(context.Background(), rig.database.Pool, issue)
		if err != nil && readErr == nil {
			readErr = err
		}
		slices.Sort(marks) // dueMarksOf aggregates in no order; the marks compared with are in id order
		read = append(read, marks)
	}

	// 1. B publishes the first state of k1 at H1.
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatalf("step 1: a state of k1 at H1 is published before #70 is at H1: %s/%s", row.state, row.reason)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "step 1", eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1), stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "step 1", rig, "k1", eachHeadH1)

	// 2. Writer 1 records; A computes yes and is held; writer 2 retracts; B skips, since A holds
	// the lease; A publishes yes, and its next round computes no and publishes it.
	pass := eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	hold := newHoldOnce(t)
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after := lastEventID(t, rig.database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 2: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("step 2: while A is held after its compute, the stored state of k1 at H1 is %s/%s (held %v), want no/no_result, step 1's", row.state, row.reason, held)
	}
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if ran, _, _ := b.settle(ctx, rig.issue); ran {
		t.Fatal("B settled ACME-1 while A held its lease")
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterCompute = nil
	// The retraction committed before A was released, so the yes A publishes first is the state A
	// computed before it was held, from writer 1's pass.
	step := eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k1", eachHeadH1)
	wantEvents(t, "step 2", step, stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 2", rig, "k1", eachHeadH1)
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 2: A computed %d times, want twice: yes before writer 2's retraction, and no after it", n)
	}

	// 3. Writer 1 records again and A settles it; writer 2 retracts and B settles it.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	step = eventsOfCheck(settleBy(t, rig, a), "k1", eachHeadH1)
	wantEvents(t, "step 3, A", step, stateWant{"k1", eachHeadH1, "yes", ""})
	k1 = append(k1, step...)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass again."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's second retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	step = eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1)
	wantEvents(t, "step 3, B", step, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 3", rig, "k1", eachHeadH1)

	// 4. Writers 1 and 2 record and retract before any settle: each write leaves its marks, and
	// one compute reads them all and publishes no event.
	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	recorded := marksHeld(t, rig.database, rig.issue)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts before a settle."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's third retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	both := marksHeld(t, rig.database, rig.issue)
	if len(recorded) == 0 || len(both) <= len(recorded) {
		t.Fatalf("step 4: writer 1's record left %d marks of %s and writer 2's retraction %d more, want marks of each before a settle",
			len(recorded), rig.issue, len(both)-len(recorded))
	}
	computes.Store(0)
	read = nil
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(string) { computes.Add(1) }
	if events := settleBy(t, rig, a); len(events) != 0 {
		t.Fatalf("step 4: a record and its retraction settled together published %v, want nothing", eventLines(events))
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	wantPublishedIsComputed(t, "step 4", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 4: read the marks A read: %v", readErr)
	}
	if n := computes.Load(); n != 1 || len(read) != 1 || !slices.Equal(read[0], markIDs(both)) {
		t.Fatalf("step 4: A computed %d times over rounds that read the marks %v, want one compute over the marks of both writes, %v", n, read, markIDs(both))
	}

	// 5. Writer 3's fail of k1, inserted in a transaction held open, draws the lower mark id; the
	// implementer's pass of k2 commits. A reads the mark of k2 alone, computes and is held while
	// writer 3 commits, publishes k2, and its next round reads the mark of writer 3, which the
	// first round left, and publishes k1, no for fail.
	writer3, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin writer 3: %v", err)
	}
	t.Cleanup(func() { _ = writer3.Rollback(context.Background()) })
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := writer3.Exec(ctx, sql, args...)
		return err
	}, "k1", eachHeadH1)
	// Step 4 left no mark of ACME-1, so the marks writer 3's own transaction sees are its own.
	var writer3Marks []int64
	if err := writer3.QueryRow(context.Background(),
		`select coalesce(array_agg(id order by id), '{}') from check_states_owed where issue_key = $1`, rig.issue).Scan(&writer3Marks); err != nil {
		t.Fatalf("read writer 3's marks: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k2", "implementer", "pass", eachHeadH1)
	k2Marks := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(writer3Marks) == 0 || len(k2Marks) == 0 || writer3Marks[len(writer3Marks)-1] >= k2Marks[0] {
		t.Fatalf("step 5: writer 3's marks are %v and the marks of k2's pass %v, want marks of each, writer 3's of the lower ids", writer3Marks, k2Marks)
	}
	computes.Store(0)
	read = nil
	hold = newHoldOnce(t)
	a.hooks.afterMarks = readMarks
	a.hooks.afterCompute = func(issue string) {
		computes.Add(1)
		hold.hook(issue)
	}
	after = lastEventID(t, rig.database)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle of k2")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 5: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if err := writer3.Commit(context.Background()); err != nil {
		t.Fatalf("commit writer 3: %v", err)
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle in step 5 answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterMarks, a.hooks.afterCompute = nil, nil
	events := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "step 5", events, stateWant{"k2", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "fail"})
	k1 = append(k1, eventsOfCheck(events, "k1", eachHeadH1)...)
	wantPublishedIsComputed(t, "step 5", rig, "k1", eachHeadH1)
	if readErr != nil {
		t.Fatalf("step 5: read the marks A read: %v", readErr)
	}
	if len(read) != 2 || !slices.Equal(read[0], k2Marks) || !slices.Equal(read[1], writer3Marks) {
		t.Fatalf("step 5: A's rounds read the marks %v, want the marks of k2 alone, %v, then writer 3's, %v, which the first round left", read, k2Marks, writer3Marks)
	}
	if n := computes.Load(); n != 2 {
		t.Fatalf("step 5: A computed %d times, want twice: k2's change, then writer 3's", n)
	}

	wantEvents(t, "the events of k1 at H1 after step 1", k1,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "no", "fail"})
}

// markIDs is the ids of marks, in their order.
func markIDs(marks []checkStateMark) []int64 {
	ids := make([]int64, 0, len(marks))
	for _, mark := range marks {
		ids = append(ids, mark.id)
	}
	return ids
}

// TestAMarkThatNoStartSettledIsSettledByTheBackgroundPass: the loop runs with a wake that nothing
// signals, as in a process whose listener lost the notification of a write, and with a sweep of
// 200 ms. A fail the tester records after the loop's start is published by the pass at its due
// time within 2 s, and no mark is left. A loop started after the write, as a process starts after
// a crash, publishes it in its first pass.
func TestAMarkThatNoStartSettledIsSettledByTheBackgroundPass(t *testing.T) {
	t.Run("a write after the loop's start", func(t *testing.T) {
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		rig.settler.schedule.sweep = 200 * time.Millisecond
		runCheckStatesLoop(t, rig.settler, make(chan struct{}))
		// The loop's first pass finds nothing due; the write comes after it.
		time.Sleep(2 * rig.settler.schedule.minGap)
		after := lastEventID(t, rig.database)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		events := awaitEvents(t, rig, after, 2*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 })
		wantEvents(t, "the background pass", events, stateWant{"k1", eachHeadH1, "no", "fail"})
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("the background pass left %d marks of %s", left, rig.issue)
		}
	})
	t.Run("a write before the loop's start", func(t *testing.T) {
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		after := lastEventID(t, rig.database)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		// A sweep far past the wait, so only the loop's first pass can publish within it.
		rig.settler.schedule.sweep = 10 * time.Minute
		runCheckStatesLoop(t, rig.settler, make(chan struct{}))
		events := awaitEvents(t, rig, after, 2*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 })
		wantEvents(t, "the first pass", events, stateWant{"k1", eachHeadH1, "no", "fail"})
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("the first pass left %d marks of %s", left, rig.issue)
		}
	})
}

// TestTheWritersCommitStartsTheSettle: the loop runs on a real listener hub on the test database,
// with a sweep of 10 minutes, so only a notification can start a pass. A recorded result publishes
// its event within 2 s. A result inserted in a transaction the test rolls back leaves no mark and
// publishes nothing.
func TestTheWritersCommitStartsTheSettle(t *testing.T) {
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	wake := listenForCheckStates(t, rig)
	rig.settler.schedule.sweep = 10 * time.Minute
	runCheckStatesLoop(t, rig.settler, wake)
	// The loop's first pass and the pass the hub's signal after its LISTEN earned find nothing.
	time.Sleep(4 * rig.settler.schedule.minGap)

	after := lastEventID(t, rig.database)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	events := awaitEvents(t, rig, after, 2*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 })
	wantEvents(t, "the commit's notification", events, stateWant{"k1", eachHeadH1, "no", "fail"})

	after = lastEventID(t, rig.database)
	rolled, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the rolled-back writer: %v", err)
	}
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := rolled.Exec(ctx, sql, args...)
		return err
	}, "k2", eachHeadH1)
	if err := rolled.Rollback(context.Background()); err != nil {
		t.Fatalf("roll the writer back: %v", err)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("a rolled-back result left %d marks of %s", left, rig.issue)
	}
	if events := awaitEvents(t, rig, after, 2*time.Second, func(events []checkStatesEvent) bool { return len(events) > 0 }); len(events) != 0 {
		t.Fatalf("a rolled-back result published %v", eventLines(events))
	}
}

// TestAWriteOfTheReleaseBeforeIsPublished: a pull_request_heads row and a check_results row
// inserted with plain SQL, as the release before this one writes them with no code of this build,
// each publish their states: the triggers mark the issue whoever wrote the row.
func TestAWriteOfTheReleaseBeforeIsPublished(t *testing.T) {
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, 70, $2, 'legion/work', 'main', 'open', $3, now(), now())`, ciJobRepository, eachHeadH1, rig.issue); err != nil {
		t.Fatalf("insert the head of #70: %v", err)
	}
	wantEventSet(t, "a head row of the release before", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})

	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := rig.database.Pool.Exec(ctx, sql, args...)
		return err
	}, "k1", eachHeadH1)
	wantEvents(t, "a result row of the release before", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "fail"})
}

// TestASettleAsksNoBranchAboutACheckItPublishesNoStateOf: ACME-1's Verification document holds k1,
// a `before_merge` check, beside k8, a `default_branch` check, and k9, an `after_merge` check, and
// #70 is open at H1. The tester records a pass of k1 at H1, and a pass of k8 and of k9 at H2, a
// commit no branch of the stand-in for GitHub carries. The settles publish k1's state at H1 and ask
// GitHub nothing about H2 and the default branch, and store no answer of where H2 stands: the
// settler publishes the states of `before_merge` checks alone, and a "not on the branch" it stored
// would decide what the results route answers once the repository cannot be read. The results route
// then compares k8 and k9 as it always did, one compare read of main...H2 whose answer it stores,
// so this count sees a compare read wherever one is made.
func TestASettleAsksNoBranchAboutACheckItPublishesNoStateOf(t *testing.T) {
	rig := newCheckStatesRig(t, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check.")+"\n"+
		checkStatesBlock("k8", `when="default_branch" `+ciCheckOrdinary, "Production answers on the trunk.")+"\n"+
		checkStatesBlock("k9", `when="after_merge" `+ciCheckOrdinary, "Production answers at the merged commit."))
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	eachHeadResult(t, rig.handler, rig.issue, "k8", "tester", "pass", eachHeadH2)
	eachHeadResult(t, rig.handler, rig.issue, "k9", "tester", "pass", eachHeadH2)
	stored := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from branch_commits where sha = $1`, eachHeadH2).Scan(&count); err != nil {
			t.Fatalf("count the stored branch answers of H2: %v", err)
		}
		return count
	}

	wantEvents(t, "the settles of the three results", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "yes", ""})
	if reads, answers := rig.github.compareReadsOf("main", eachHeadH2), stored(); reads != 0 || answers != 0 {
		t.Fatalf("the settles read the comparison main...H2 %d times and stored %d answers of where H2 stands, want none: they publish no state of k8 or k9", reads, answers)
	}

	readResults(t, rig.handler, rig.issue)
	if reads, answers := rig.github.compareReadsOf("main", eachHeadH2), stored(); reads != 1 || answers != 1 {
		t.Fatalf("the results route read the comparison main...H2 %d times and stored %d answers of where H2 stands, want one of each", reads, answers)
	}
}

// TestEveryTableAStateReadsHasItsTrigger is the inventory of the writes that mark an issue owed:
// each table the state of a check at a head is computed from holds an enabled trigger whose
// function marks the issue (check_states_owe_*). A table that a later change adds to the state's
// computation joins this list.
func TestEveryTableAStateReadsHasItsTrigger(t *testing.T) {
	database := storetest.Open(t)
	tables := []string{"check_results", "ci_check_results", "check_result_retractions", "ci_check_result_retractions", "document_blocks", "pull_request_heads"}
	rows, err := database.Pool.Query(context.Background(), `
		select distinct c.relname from pg_trigger g
		join pg_class c on c.oid = g.tgrelid
		join pg_proc p on p.oid = g.tgfoid
		where not g.tgisinternal and g.tgenabled <> 'D' and p.proname like 'check\_states\_owe\_%' and c.relname = any($1)`, tables)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	var marked []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatalf("read a trigger's table: %v", err)
		}
		marked = append(marked, table)
	}
	rows.Close()
	for _, table := range tables {
		if !slices.Contains(marked, table) {
			t.Errorf("%s holds no enabled trigger of a check_states_owe_ function: a write to it changes a state and marks no issue owed", table)
		}
	}
}

// TestTheLeasePoolCountsTheCheckStatesLoop: the lease pool's callers are complete with the
// reservations cmd/dispatch's main makes, read from its source: each reserve("...") call, and each
// call of a package's Reserve…Leases function, which reserves that package's own callers. It is
// incomplete with the check states settler's taken out.
func TestTheLeasePoolCountsTheCheckStatesLoop(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "..", "cmd", "dispatch", "main.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse cmd/dispatch/main.go: %v", err)
	}
	var names, packageCalls []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name != "reserve" {
				return true
			}
			if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
				if value, err := strconv.Unquote(literal.Value); err == nil {
					names = append(names, value)
				}
			}
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && strings.HasPrefix(fun.Sel.Name, "Reserve") && strings.HasSuffix(fun.Sel.Name, "Leases") {
				packageCalls = append(packageCalls, pkg.Name+"."+fun.Sel.Name)
			}
		}
		return true
	})
	if len(names) == 0 || len(packageCalls) == 0 {
		t.Fatalf("cmd/dispatch/main.go makes %d reserve(\"...\") calls and %d package Reserve…Leases calls the test can read, and it makes both", len(names), len(packageCalls))
	}
	if !slices.Contains(names, "check states") {
		t.Fatalf("cmd/dispatch/main.go reserves %v, and no connection for the check states settler", names)
	}
	// Go calls no function by the name its source gives, so each package reservation is a function
	// here, keyed by the call main.go makes. The test refuses a call main.go makes that has no entry,
	// and an entry main.go does not call: a package reservation main.go adds then fails here by name,
	// and does not leave the count short by its callers, as legion.ReserveLeases's three did when a
	// merge from main brought it.
	reservers := map[string]func(*store.LeaseCallers) error{
		"delivery.ReserveIntakeLeases": func(callers *store.LeaseCallers) error {
			_, err := delivery.ReserveIntakeLeases(callers)
			return err
		},
		"legion.ReserveLeases": func(callers *store.LeaseCallers) error {
			_, err := legion.ReserveLeases(callers)
			return err
		},
		"textversions.ReserveLeases": func(callers *store.LeaseCallers) error {
			_, err := textversions.ReserveLeases(callers)
			return err
		},
	}
	for _, call := range packageCalls {
		if reservers[call] == nil {
			t.Fatalf("cmd/dispatch/main.go calls %s, which this test cannot make: add it to reservers", call)
		}
	}
	for call := range reservers {
		if !slices.Contains(packageCalls, call) {
			t.Fatalf("this test reserves with %s, which cmd/dispatch/main.go no longer calls (it calls %v)", call, packageCalls)
		}
	}
	reserveAll := func(skip string) error {
		callers, err := storetest.Open(t).Pool.Leases()
		if err != nil {
			t.Fatalf("open the lease pool: %v", err)
		}
		for _, name := range names {
			if name == skip {
				continue
			}
			if _, err := callers.For(name); err != nil {
				t.Fatalf("reserve %q: %v", name, err)
			}
		}
		for _, call := range packageCalls {
			if err := reservers[call](callers); err != nil {
				t.Fatalf("reserve with %s: %v", call, err)
			}
		}
		return callers.Complete()
	}
	if err := reserveAll(""); err != nil {
		t.Fatalf("the build's reservations do not complete the lease pool: %v", err)
	}
	if err := reserveAll("check states"); err == nil {
		t.Fatal("the reservations without the check states settler's complete the lease pool: its connection is counted for nothing")
	}
}

// TestAHeldHookIsReleasedWhenItsTestEnds: a subtest that ends while its settle is held at a hook,
// as one whose assertion fails does, still ends: the hook returns once the subtest's context is
// cancelled, which comes before every cleanup, so the cleanup that stops the loop waits for no
// held settle. A watchdog releases the hook where it did not return, and the test then fails.
func TestAHeldHookIsReleasedWhenItsTestEnds(t *testing.T) {
	watchdog := make(chan bool, 1)
	t.Run("a subtest that ends with its settle held", func(t *testing.T) {
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		hold := newHoldOnce(t)
		rig.settler.hooks.afterMarks = hold.hook
		runCheckStatesLoop(t, rig.settler, make(chan struct{}))
		hold.await(t, "the loop's first settle")
		go func() {
			select {
			case <-hold.returned:
				watchdog <- false
			case <-time.After(10 * time.Second):
				watchdog <- true
				hold.release()
			}
		}()
	})
	if <-watchdog {
		t.Fatal("the subtest's cleanup waited for its held settle until a watchdog released the hook")
	}
}
