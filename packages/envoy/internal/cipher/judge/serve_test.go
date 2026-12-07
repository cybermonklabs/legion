// packages/envoy/internal/cipher/judge/serve_test.go
// cipher-judge serve's loop (Runner.Serve): each second it reads the whole set cipherd holds for
// the judge, page by page, offers each record to the scheduler, reads each record again before the
// model, and refuses to skip its checks beside a production store.
package judge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// grantsOf waits until broker has n grants and runner runs nothing.
func grantsOf(t *testing.T, broker *fakeBroker, runner *Runner, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d grants with nothing running", n), func() (int, bool) {
		granted, _ := broker.rows()
		return len(granted), len(granted) == n && schedulerIdle(runner.sched)
	})
}

// servingLines is how many "judge serving" lines records holds.
func servingLines(records *logtest.Recorder) int {
	n := 0
	for _, r := range records.Records() {
		if r.Message == "judge serving" && r.Level == slog.LevelInfo {
			n++
		}
	}
	return n
}

// TestServeStartsOneRunForEachNewHeldRecord: serve's first poll reads every page of the held answer
// (here two records a page: the page after nothing, then the page after the second record), logs
// "judge serving" once, and starts one run, and posts one verdict, for each record. A second later
// its next poll reads the set again, which still holds those three beside a fourth held since:
// only the fourth starts a run. Every record gets one run and one verdict over every poll, and the
// line is never logged again.
func TestServeStartsOneRunForEachNewHeldRecord(t *testing.T) {
	var records logtest.Recorder
	logtest.SetDefault(t, &records)
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	fake, opts := onFake(t, dispatch, model, broker)
	broker.holding = []pendingRequest{heldRequest(1, "enrollment-1"), heldRequest(2, "enrollment-2"), heldRequest(3, "enrollment-3")}
	broker.pageSize = 2
	runner := New(t.Context(), opts)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx) }()

	grantsOf(t, broker, runner, 3)
	second := fake.Now().Add(pollEvery)
	fake.AwaitArmedAt(t, "serve's wait for its next poll", second)
	broker.mu.Lock()
	afters := slices.Clone(broker.afters)
	broker.holding = append(broker.holding, heldRequest(4, "enrollment-4"))
	broker.mu.Unlock()
	if want := []string{"", "record-2"}; !slices.Equal(afters, want) {
		t.Errorf("the first poll read the pages after %q; want %q, every page of the set", afters, want)
	}
	if n := servingLines(&records); n != 1 {
		t.Errorf("serve logged \"judge serving\" %d times after its first poll; want once", n)
	}

	fake.Set(second)
	grantsOf(t, broker, runner, 4)
	fake.AwaitArmedAt(t, "serve's wait for the poll after", second.Add(pollEvery))
	if model.asked() != 4 {
		t.Errorf("the model got %d calls over two polls of four records; want one for each record", model.asked())
	}
	perRecord := map[string]int{}
	for _, v := range broker.verdicts() {
		perRecord[v.RecordID]++
	}
	for _, p := range broker.holding {
		if perRecord[p.RecordID] != 1 {
			t.Errorf("record %s got %d verdicts over two polls; want one", p.RecordID, perRecord[p.RecordID])
		}
	}
	if n := servingLines(&records); n != 1 {
		t.Errorf("serve logged \"judge serving\" %d times; want once", n)
	}
	cancel()
	if err := testwait.Receive(t, "serve to return once its context ended", served); err != nil {
		t.Errorf("Serve = %v; want nil once its context ended", err)
	}
}

// TestServeReReadsTheRecordBeforeTheModel: a run's checks read the record a poll answered, and the
// run reads it again (GET /v1/judge/held?record=) after its reads of Dispatch and before the model.
// A record cipherd no longer holds then (404) ends the run: no model call and nothing posted. A
// record it still holds is what the model is shown: here its key's guidance moved between the poll
// and the read again, and the model is shown the guidance the read again answered, which the
// admitted-keys file names, and the read came before the model call.
func TestServeReReadsTheRecordBeforeTheModel(t *testing.T) {
	t.Run("a record cipherd no longer holds", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		runner := New(t.Context(), testOptions(t, dispatch, model, broker))
		p := heldRequest(1, "enrollment-1")
		broker.holding = []pendingRequest{p}
		broker.onRecord = func() {
			broker.mu.Lock()
			defer broker.mu.Unlock()
			broker.gone[p.RecordID] = true
		}
		if err := runner.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the run to read the record again and end", func() (int, bool) {
			reads := len(broker.reads())
			return reads, reads == 1 && schedulerIdle(runner.sched)
		})
		if model.asked() != 0 || len(broker.verdicts()) != 0 {
			t.Errorf("the model got %d calls and %d verdicts were posted; want none of either for a record cipherd no longer holds", model.asked(), len(broker.verdicts()))
		}
		if len(dispatch.got()) == 0 {
			t.Errorf("Dispatch got no read; want the run's reads of Dispatch made before the read again")
		}
	})

	t.Run("a record cipherd still holds", func(t *testing.T) {
		const again = "grant for the payroll export job, as the owner wrote it since"
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		opts := testOptions(t, dispatch, model, broker)
		moved := judgedPolicy(t, again)
		opts.Admitted = admittedOf(moved.Get())
		p := heldRequest(1, "enrollment-1")
		broker.holding = []pendingRequest{p}
		broker.onRecord = func() {
			broker.mu.Lock()
			defer broker.mu.Unlock()
			broker.policy = moved
		}
		handler := model.server.Config.Handler
		readFirst := make(chan bool, 1)
		model.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			readFirst <- slices.Equal(broker.reads(), []string{p.RecordID})
			handler.ServeHTTP(w, r)
		})
		runner := New(t.Context(), opts)
		if err := runner.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		grantsOf(t, broker, runner, 1)
		if !testwait.Receive(t, "the model's call", readFirst) {
			t.Errorf("the model was called before the record was read again")
		}
		if data := model.data(t); len(data.Keys) != 1 || data.Keys[0].Guidance != again {
			t.Errorf("the model was shown %+v; want the key's guidance as the read again answered it", data.Keys)
		}
	})
}

// TestServeRefusesSkipChecksOnAProductionStore: serve honours BROKER_JUDGE_TEST_SKIP_CHECKS only
// beside a cipherd whose held answer says test_store true. Beside one that says false, serve ends
// at its first poll with ErrSkipChecksOnAProductionStore, which names the setting, having started
// no run, read nothing again and posted nothing. Beside a development store it serves, and the
// checks are skipped; with the setting unset, a production store is served as ever.
func TestServeRefusesSkipChecksOnAProductionStore(t *testing.T) {
	for _, c := range []struct {
		name             string
		skip, testStore  bool
		refused, skipped bool
	}{
		{name: "skip-checks beside a production store", skip: true, refused: true},
		{name: "skip-checks beside a development store", skip: true, testStore: true, skipped: true},
		{name: "no skip-checks beside a production store"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			opts := testOptions(t, dispatch, model, broker)
			opts.SkipChecks = c.skip
			// A request past the class's fifteen minutes, which the lifetime check alone stops.
			p := heldRequest(1, "enrollment-1")
			if c.skip {
				p.LifetimeSeconds = new(3600)
			}
			broker.holding, broker.testStore = []pendingRequest{p}, c.testStore
			runner := New(t.Context(), opts)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			served := make(chan error, 1)
			go func() { served <- runner.Serve(ctx) }()
			if c.refused {
				err := testwait.Receive(t, "serve to refuse at its first poll", served)
				if !errors.Is(err, ErrSkipChecksOnAProductionStore) || !strings.Contains(err.Error(), "BROKER_JUDGE_TEST_SKIP_CHECKS") {
					t.Errorf("Serve = %v; want %v, naming BROKER_JUDGE_TEST_SKIP_CHECKS", err, ErrSkipChecksOnAProductionStore)
				}
				if model.asked() != 0 || len(broker.verdicts()) != 0 || len(broker.reads()) != 0 || len(dispatch.got()) != 0 {
					t.Errorf("the refused serve asked the model %d times, posted %d verdicts, read %d records again and Dispatch %d times; want nothing", model.asked(), len(broker.verdicts()), len(broker.reads()), len(dispatch.got()))
				}
				return
			}
			grantsOf(t, broker, runner, 1)
			cancel()
			if err := testwait.Receive(t, "serve to return once its context ended", served); err != nil {
				t.Errorf("Serve = %v; want nil", err)
			}
			v := broker.verdicts()[0]
			if lifetime := slices.ContainsFunc(v.Checks, func(c wire.JudgeCheck) bool { return c.Check == checkLifetime && !c.Passed }); lifetime != c.skipped {
				t.Errorf("the verdict's checks are %+v; want the lifetime check failed and skipped: %v", v.Checks, c.skipped)
			}
		})
	}
}
