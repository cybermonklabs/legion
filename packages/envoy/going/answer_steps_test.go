package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stepsLine is the steps field of a run that makes a read, then two model calls, the second asked
// again: the seeding search, the model call that calls the read, the read by its tool's name, the
// model call whose reply the check refused, and the call that asks again, each with its start and
// end in milliseconds and each model call with what the pacer drew for it and what it spent.
var stepsLine = regexp.MustCompile(`^search (\d+)-(\d+); ` +
	`model (\d+)-(\d+) drew (\d+) spent 1100; read_progress (\d+)-(\d+); ` +
	`model (\d+)-(\d+) drew (\d+) spent 2200; model (\d+)-(\d+) drew (\d+) spent 3300 asked again$`)

// TestTheShortAnswerLogsEachFieldOfItsSteps: a run logs one line, "going: the short answer's
// steps", as it returns. For a run that makes a read and then two model calls, the second asked
// again, the line's fields are each field it writes and no other: its steps in order (stepsLine),
// each starting where the step before it ended, a model call where the one before it ended; the
// run's total in milliseconds, past the last step's end; its 3 model calls and its 1 read; the
// tokens the pacer drew in all, the sum of each call's, and the 6,600 the calls spent, the sum of
// the usage each reported; the pacer's share of the deployment's tokens a minute where the
// answerer has a quota, and no such field where it has none, which draws nothing; that the run
// asked again; and that it answered, with no code.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsEachFieldOfItsSteps(t *testing.T) {
	usage := func(prompt, completion int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, prompt, completion, prompt+completion))
	}
	replies := []goingtest.Reply{
		{ToolCalls: []goingtest.ToolCall{{ID: "call_progress", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}, Usage: usage(1000, 100)},
		// A count no read returned, which the check refuses.
		{Final: &goingtest.Final{Answer: "DEMO has 42 issues in progress."}, Usage: usage(2000, 200)},
		{Final: &goingtest.Final{Answer: "DEMO has 8 issues in progress."}, Usage: usage(3000, 300)},
	}
	for _, c := range []struct {
		name string
		// tokensPerMinute is the deployment's quota, none where zero.
		tokensPerMinute int
		fields          []string
	}{
		{
			name:            "with a quota",
			tokensPerMinute: testTokensPerMinute,
			fields:          []string{"asked_again", "calls", "code", "drew", "ended", "level", "msg", "pacer_tokens_a_minute", "reads", "spent", "steps", "time", "total_ms"},
		},
		{
			name:   "with no quota",
			fields: []string{"asked_again", "calls", "code", "drew", "ended", "level", "msg", "reads", "spent", "steps", "time", "total_ms"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
			model := goingtest.NewModel(t, replies...)
			answerer, err := going.NewAnswerer(going.AnswererConfig{Model: testModel(model), Pace: testPace(c.tokensPerMinute/4, nil)})
			if err != nil {
				t.Fatalf("NewAnswerer: %v", err)
			}
			stream := &answerStream{}
			request := testReads().request("how many DEMO issues are in progress", stream)
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"statuses": {{"status": "in_progress", "count": 8}}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			stream.ended(t)
			if got := len(model.Requests()); got != len(replies) {
				t.Fatalf("model served %d calls, want %d", got, len(replies))
			}

			line := stepsRecord(t, logged.String())
			if got := slices.Sorted(maps.Keys(line)); !slices.Equal(got, c.fields) {
				t.Errorf("the line's fields are %v, want %v: %v", got, c.fields, line)
			}

			steps, _ := line["steps"].(string)
			match := stepsLine.FindStringSubmatch(steps)
			if match == nil {
				t.Fatalf("steps = %q, want the seeding search, a model call, the read, a model call and the call that asks again (%s)", steps, stepsLine)
			}
			number := func(at int) int {
				n, _ := strconv.Atoi(match[at])
				return n
			}
			// Each step's start and end, in the order stepsLine writes them: each step starts where
			// the one before it ended, the read where the model call that called it ended.
			times := []int{number(1), number(2), number(3), number(4), number(6), number(7), number(8), number(9), number(11), number(12)}
			if !slices.IsSorted(times) || times[2] != times[1] || times[4] != times[3] || times[6] != times[5] || times[8] != times[7] {
				t.Errorf("steps = %q, want each step to start where the one before it ended", steps)
			}
			drew := number(5) + number(10) + number(13)
			if paced := c.tokensPerMinute > 0; paced != (number(5) > 0 && number(10) > 0 && number(13) > 0) || !paced && drew != 0 {
				t.Errorf("steps = %q, want each model call to draw tokens where the answerer has a quota (%t), and none where it has none", steps, paced)
			}
			want := map[string]any{
				"calls": 3.0, "reads": 1.0, "drew": float64(drew), "spent": 6600.0,
				"asked_again": true, "ended": "answered", "code": "",
			}
			if c.tokensPerMinute > 0 {
				// The answerer's share of the deployment's quota is a quarter of it.
				want["pacer_tokens_a_minute"] = float64(c.tokensPerMinute / 4)
			}
			for field, value := range want {
				if line[field] != value {
					t.Errorf("%s = %v, want %v", field, line[field], value)
				}
			}
			if total, _ := line["total_ms"].(float64); int(total) < times[len(times)-1] {
				t.Errorf("total_ms = %v, want at least the last step's end, %d", line["total_ms"], times[len(times)-1])
			}
		})
	}
}

// noReplyLine is the steps field of a run whose one model call was out as its attempt ended short
// of an answer: the seeding search, then that call, marked as one that left no step, with what the
// pacer drew for it.
var noReplyLine = regexp.MustCompile(`^search (\d+)-(\d+); model (\d+)-(\d+) drew (\d+) no reply$`)

// TestTheShortAnswerLogsTheCallOutAsItsAttemptEnds: a run whose deadline passes while the model
// holds its one call ends its attempt short of an answer with that call out, so the call left no
// step. Its line logs the call all the same (noReplyLine), from the seeding search's end to the
// attempt's, marked as one that left no step, with the tokens the pacer drew for it, which the
// line's drew counts, and nothing spent; and the run ended on the fault ANSWER_DID_NOT_ARRIVE.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsTheCallOutAsItsAttemptEnds(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	model := goingtest.NewModel(t, goingtest.Reply{Silent: true})
	answerer := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(testTokensPerMinute/4, nil)})
	stream := &answerStream{}
	ctx := newEndableDeadline(t, time.Now().Add(20*time.Second))
	ran := make(chan error, 1)
	go func() {
		ran <- answerer.Run(ctx, testReads().request("who owns the broadcast order", stream), stream.emit)
	}()
	testwait.Eventually(t, "the model to take the run's call", func() bool { return model.Calls() == 1 })
	ctx.end()
	if err := testwait.Receive(t, "the run to end once its deadline passed", ran); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := stream.code(t); got != contracts.GoingErrorAnswerDidNotArrive {
		t.Errorf("error code = %s, want %s", got, contracts.GoingErrorAnswerDidNotArrive)
	}

	line := stepsRecord(t, logged.String())
	steps, _ := line["steps"].(string)
	match := noReplyLine.FindStringSubmatch(steps)
	if match == nil {
		t.Fatalf("steps = %q, want the seeding search and the model call out as the attempt ended, marked as one that left no step (%s)", steps, noReplyLine)
	}
	number := func(at int) int {
		n, _ := strconv.Atoi(match[at])
		return n
	}
	if times := []int{number(1), number(2), number(3), number(4)}; !slices.IsSorted(times) || times[2] != times[1] {
		t.Errorf("steps = %q, want the model call to start where the seeding search ended", steps)
	}
	drew := number(5)
	if drew == 0 {
		t.Errorf("steps = %q, want the model call to carry the tokens the pacer drew for it", steps)
	}
	want := map[string]any{"calls": 1.0, "drew": float64(drew), "spent": 0.0, "ended": "fault", "code": contracts.GoingErrorAnswerDidNotArrive}
	for field, value := range want {
		if line[field] != value {
			t.Errorf("%s = %v, want %v", field, line[field], value)
		}
	}
}

// pacedLine is the steps field of a run whose one model call the pacer held first: the seeding
// search, the pacer's hold, and the call, which starts where the hold ended.
var pacedLine = regexp.MustCompile(`^search (\d+)-(\d+); pacer (\d+)-(\d+); model (\d+)-(\d+) drew (\d+) spent 0$`)

// TestTheShortAnswerLogsThePacersHoldBeforeItsCall: where the pacer holds a run's model call, the
// run's line logs the hold as a step of its own, between the seeding search and the call, which
// starts where the hold ended (pacedLine). The pacer runs on a clock of its own that moves only
// as the pacer sleeps (modelpace.Config's Now and Sleep), so the hold is the debt and the charge
// alone, however long the run took to reach the pacer on the wall clock: the answerer's share of
// 1,200,000 tokens a minute refills 20 tokens a millisecond, and it owes 2,000 tokens past its
// whole before the run, so the call, which draws its prompt's estimate on top of them, is held
// (2,000 + drew) / 20 ms. Each sleep takes as long on the wall clock, which the run times its
// steps on, so the line logs the hold where it was taken. A run the pacer serves at once logs no
// such step (TestTheShortAnswerLogsEachFieldOfItsSteps).
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsThePacersHoldBeforeItsCall(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	const share, owed = 1_200_000, 2_000
	var mu sync.Mutex
	clock, slept := time.Now(), time.Duration(0)
	pace := modelpace.New(modelpace.Config{
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return clock
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			clock, slept = clock.Add(d), slept+d
			mu.Unlock()
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}).Join(modelpace.Share{TokensPerMinute: share, StatesQuota: true})
	debt, err := pace.Reserve(t.Context(), 0, 0)
	if err != nil {
		t.Fatalf("reserve nothing on the full share: %v", err)
	}
	debt.Settle(share + owed)
	model := goingtest.NewModel(t, answer("Dispatch holds no answer to that question."))
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: testModel(model), Pace: pace})
	if err != nil {
		t.Fatalf("NewAnswerer: %v", err)
	}
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), (&reads{}).request("port", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	steps, _ := stepsRecord(t, logged.String())["steps"].(string)
	match := pacedLine.FindStringSubmatch(steps)
	if match == nil {
		t.Fatalf("steps = %q, want the seeding search, the pacer's hold and the model call (%s)", steps, pacedLine)
	}
	number := func(at int) int {
		n, _ := strconv.Atoi(match[at])
		return n
	}
	drew := number(7)
	want := time.Duration(owed+drew) * time.Minute / share
	mu.Lock()
	held := slept
	mu.Unlock()
	if held < want || held > want+time.Microsecond {
		t.Errorf("the pacer held the call %s, want %s: the %d tokens owed and the %d the call drew, at %d a minute", held, want, owed, drew, share)
	}
	// Each end of a step is logged in whole milliseconds of the wall clock, so the hold's length
	// there is the hold's whole milliseconds, or one more.
	if length, whole := number(4)-number(3), int(want/time.Millisecond); (length != whole && length != whole+1) || number(5) != number(4) {
		t.Errorf("steps = %q, want a pacer step of the %s the pacer held, and the model call to start where it ended", steps, want)
	}
}

// stepsRecord is the fields of the one "going: the short answer's steps" line that logged holds.
func stepsRecord(t *testing.T, logged string) map[string]any {
	t.Helper()
	var line map[string]any
	for text := range strings.Lines(logged) {
		var record map[string]any
		if json.Unmarshal([]byte(text), &record) != nil || record["msg"] != "going: the short answer's steps" {
			continue
		}
		if line != nil {
			t.Fatalf("the run logged its steps twice:\n%s", logged)
		}
		line = record
	}
	if line == nil {
		t.Fatalf("the run logged no line of its steps:\n%s", logged)
	}
	return line
}
