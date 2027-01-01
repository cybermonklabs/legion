//go:build testhooks

package main

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldTeller struct {
	pool             *store.Pool
	entered, release chan struct{}
	enter            sync.Once
	wrote            chan error
}

func (h *heldTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	h.enter.Do(func() { close(h.entered) })
	<-h.release
	_, err := h.pool.Exec(context.WithoutCancel(ctx), `insert into held_tell_writes (staging, number) values ($1, $2)`, left.Staging.String(), left.Number)
	select {
	case h.wrote <- err:
	default:
	}
	return err == nil, err
}

func seedUntoldDeparture(t *testing.T, database *store.Store) mergebot.StagingLeft {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	group := mergebot.Group{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Mode: mergebot.ModeStage, Size: 4, PassAt: now,
		Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: 2, Head: strings.Repeat("b", 40)}}}
	records := mergebotstore.New(database.Pool)
	if ok, err := records.RecordGroup(ctx, group); err != nil || !ok {
		t.Fatalf("record the group: %t %v", ok, err)
	}
	staging := mergebot.Staging{Repo: group.Repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members}
	if ok, err := records.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("start the staging: %t %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: group.Repo, Staging: staging.ID, Number: 2, Head: group.Members[0].Head, Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	if ok, err := records.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatalf("end the staging: %t %v", ok, err)
	}
	return left
}

func TestShutdownWaitsForTheMergeBotsHeldTellBeforeItClosesThePool(t *testing.T) {
	t.Parallel()
	router := newInterruptRouter(t, agentstream.NewMemory())
	database := router.database
	left := seedUntoldDeparture(t, database)
	if _, err := database.Pool.Exec(t.Context(), `create table held_tell_writes (staging text not null, number int not null)`); err != nil {
		t.Fatal(err)
	}
	teller := &heldTeller{pool: database.Pool, entered: make(chan struct{}), release: make(chan struct{}), wrote: make(chan error, 1)}
	releaseTeller := sync.OnceFunc(func() { close(teller.release) })
	t.Cleanup(releaseTeller)
	bot := newMergeBot(bootConfig{MergeBotModes: mergebot.Modes{left.Repo: mergebot.ModeStage}, MergeBotGroupSizes: mergebot.GroupSizes{left.Repo: 4}},
		database.Pool, nil, core.Deps{Store: database}, conflicts.NewClient("http://127.0.0.1:1", nil), mergeBotWriter{}, nil)
	bot.Teller = teller

	state := shutdownStateOf(t, router)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state.startMergeBot(ctx, bot, []string{left.Repo})
	bot.OnEvaluation(ctx, left.Repo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
	testwait.Receive(t, "the merge bot's tell of the staging departure, held before it takes a connection", teller.entered)

	cancel()
	router.stop()
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	router.background.ArmExit(exitDeadline)
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		shutdown(state.planShutdown(new(sync.WaitGroup), func() {}).withTimingDefaults(), exitDeadline)
	}()
	t.Cleanup(func() {
		releaseTeller()
		testwait.Receive(t, "shutdown to return at the test's end", done)
	})
	pkg := reflect.TypeFor[startupState]().PkgPath() + "."
	joins := fmt.Sprintf("created by %sstartJoins in goroutine %d\n", pkg, testwait.Receive(t, "the shutdown to start", ids))
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "shutdown's merge_bot step to wait on the merge bot's loop", func() (string, bool) {
		select {
		case <-done:
			t.Fatal("shutdown returned with the merge bot's tell still held")
		default:
		}
		for _, stack := range goroutinetest.Traces() {
			if strings.Contains(stack, joins) && strings.Contains(stack, pkg+"(*startupState).startMergeBot.func1()") && strings.Contains(stack, pkg+"waitForJob(") {
				return stack, true
			}
		}
		return "", false
	})
	t.Logf("shutdown's joins wait in the merge_bot step:\n%s", trace)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed while the merge bot's tell was held: %v", err)
	}

	releaseTeller()
	if err := testwait.Receive(t, "the held tell's write through the pool once released", teller.wrote); err != nil {
		t.Fatalf("the merge bot's tell could not write once released, so the pool closed under it: %v", err)
	}
	testwait.Receive(t, "shutdown to return once the merge bot returned", done)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open after the merge bot returned")
	}
}
