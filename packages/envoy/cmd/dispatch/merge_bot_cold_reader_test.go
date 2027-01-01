package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMergeBotRunCancelsAColdCIReaderBehindAStalledPublisher(t *testing.T) {
	t.Parallel()
	testMergeBotReaderCancellation(t, false)
}

func TestMergeBotRunCancelsABoundCIReaderBehindAStalledPublisher(t *testing.T) {
	t.Parallel()
	testMergeBotReaderCancellation(t, true)
}

func testMergeBotReaderCancellation(t *testing.T, warm bool) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name this test's isolated PostgreSQL server")
	}
	testnats.RequireSocketQueues(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	listener := makeCIStateBucket(t, url)
	t.Cleanup(listener.StopWatch)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	locked := make(chan func(), 1)
	var stall sync.Once
	readerClock := clocktest.WithNow(clock.Real(), func() time.Time {
		stall.Do(func() {
			release := hold.HoldStalledWrite(t, publisher.Connection())
			locked <- release
		})
		return time.Now()
	})
	_, records := ciRecordReaders(publisher)
	if warm {
		_, records = ciRecordReaders(publisher, cistore.WithReaderClock(readerClock))
	}

	const issue, repo = "COLD-1", "acme/widgets"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if warm {
		if _, found, err := records.Head(testwait.Context(t), "acme", "widgets", "7", head); err != nil || found {
			t.Fatalf("warm the reader on the empty bucket: found %t, %v", found, err)
		}
		if _, err := listener.Record(testwait.Context(t), contracts.CIObservation{
			Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "go-checks", CheckRunID: 901,
			Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{
		`insert into projects(key,name,default_assignee,default_repo,visibility,owner) values('COLD','Cold','alice','acme/widgets','public','alice')`,
		`insert into issues(key,project_key,number,title,status,repo,assignee,created_by,rank) values('COLD-1','COLD',1,'Cold','todo','acme/widgets','alice','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 7, HeadSHA: head, HeadRef: "b7", BaseRef: "main", State: "open",
		IssueKey: new(issue), AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	var artifact string
	actor := model.Actor{Kind: "user", ID: "alice"}
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts(issue_key,project_key,slug,name,kind,role,created_by)
		values('COLD-1','COLD','verification-md','verification.md','doc','verification',$1)
		returning id::text`, actor).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	t.Cleanup(func() {
		if err := documents.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down documents: %v", err)
		}
	})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	joined, ledger := documents.Join(t.Context(), tx)
	defer ledger.Discard()
	const verification = ":::check{#build when=\"before_merge\" negative_control=\"A failing build.\" ci_check=\"go-checks\"}\nThe build passes.\n:::\n"
	if _, err := docs.WriteDocumentText(joined, documents, artifact, verification, actor, nil, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{repo: mergebot.ModePrint}}, database.Pool, nil,
		core.Deps{Store: database, Docs: documents, Attributor: delivery.NewAttributor(), StagedCI: true, CIRecords: records}, nil, mergeBotWriter{}, nil)
	pr := mergewindow.PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b7", BaseRef: "main",
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Rank:             mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue}}
	mergewindowtest.SetGitHubInputs(&pr, base)
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	bot.OnEvaluation(t.Context(), repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: base, GitHubReadinessCompleteAt: &at, PullRequests: []mergewindow.PullRequest{pr}},
		mergewindow.Evaluation{Judgement: storetest.Judgement(t, database.Pool, at), PassAt: at,
			Admissions: []mergewindow.Admission{{Number: 7, Head: head, Kind: mergewindow.Free}}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var release func()
	if !warm {
		release = hold.HoldStalledWrite(t, publisher.Connection())
		if t.Failed() {
			return
		}
	}
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		bot.Run(ctx)
	}()
	id := testwait.Receive(t, "the merge bot to start", ids)
	if warm {
		release = testwait.Receive(t, "the publisher write to stall before the bound reader's MaxAge read", locked)
		if t.Failed() {
			return
		}
	}
	t.Cleanup(func() {
		cancel()
		release()
		testwait.ReceiveInCleanup(t, "the merge bot to join", done)
	})
	trace := testwait.UntilPolling(t, 10*time.Millisecond, "Bot.Run to wait on its settler reader", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("Bot.Run ended before cancellation")
		default:
		}
		trace := traceOf(goroutinetest.Traces(), id)
		frame := "cistore.OpenReader"
		if warm {
			frame = "cistore.(*Reader).Head"
		}
		return trace, strings.Contains(trace, frame) && strings.Contains(trace, "mergebot.(*Bot).Run")
	})
	t.Logf("Bot.Run reached its settler reader on the publisher (already bound %t):\n%s", warm, trace)
	if warm {
		testwait.Until(t, "the merge bot's own MaxAge read to wait on the stalled publisher's lock", func() (string, bool) {
			return goroutinetest.LockWaitUnder(id, "github.com/nats-io/nats%2ego.", "bus.KeyValue.ReadStreamState")
		})
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("Bot.Run did not end within one second of cancellation during its CI read (already bound %t):\n%s", warm, traceOf(goroutinetest.Traces(), id))
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	if err := documents.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("shut down documents after Bot.Run joined: %v", err)
	}
	database.Pool.Close()
	release()
	t.Log("Bot.Run joined before the pool closed; its read-only transport tail was released afterward")
}

func TestConcurrentColdCIReaderBindWaitHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	listener := makeCIStateBucket(t, url)
	t.Cleanup(listener.StopWatch)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	_, records := ciRecordReaders(publisher)
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	secondCtx, cancelSecond := context.WithCancel(t.Context())
	defer cancelSecond()
	release := hold.HoldStalledWrite(t, publisher.Connection())
	if t.Failed() {
		return
	}
	start := func(ctx context.Context) (uint64, <-chan error) {
		ids, done := make(chan uint64, 1), make(chan error, 1)
		joined := make(chan struct{})
		go func() {
			defer close(joined)
			ids <- goroutinetest.ID()
			_, _, err := records.Head(ctx, "acme", "widgets", "7", strings.Repeat("a", 40))
			done <- err
		}()
		t.Cleanup(func() {
			cancelFirst()
			cancelSecond()
			release()
			testwait.ReceiveInCleanup(t, "the CI read to join", joined)
		})
		return testwait.Receive(t, "the CI read to start", ids), done
	}
	first, firstDone := start(firstCtx)
	testwait.UntilPolling(t, 10*time.Millisecond, "the first caller to enter the cold bind", func() (string, bool) {
		trace := traceOf(goroutinetest.Traces(), first)
		return trace, strings.Contains(trace, "cistore.OpenReader")
	})
	second, secondDone := start(secondCtx)
	testwait.UntilPolling(t, 10*time.Millisecond, "the second caller to wait behind the cold bind", func() (string, bool) {
		trace := traceOf(goroutinetest.Traces(), second)
		return trace, strings.Contains(trace, "cistore.(*ClientReader).bind") && !strings.Contains(trace, "cistore.OpenReader")
	})
	cancelSecond()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled bind waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("the concurrent CI bind waiter did not end within one second of cancellation:\n%s", traceOf(goroutinetest.Traces(), second))
	}
	select {
	case err := <-firstDone:
		t.Fatalf("canceling the waiter ended the first caller's bind: %v", err)
	default:
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	cancelFirst()
	select {
	case err := <-firstDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled cold bind returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("the first CI bind did not end within one second of cancellation:\n%s", traceOf(goroutinetest.Traces(), first))
	}
	release()
	if _, found, err := records.Head(testwait.Context(t), "acme", "widgets", "7", strings.Repeat("a", 40)); err != nil || found {
		t.Fatalf("retry after cancellation = found %t, %v; want a readable empty bucket", found, err)
	}
}
