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
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/logtest"
)

// stepsLine is the steps field of a run that makes two model calls, the second asked again: the
// seeding search, the model call whose reply the check refused, and the call that asks again,
// each with its start and end in milliseconds and each model call with what the pacer drew for it
// and what it spent.
var stepsLine = regexp.MustCompile(`^search (\d+)-(\d+); ` +
	`model (\d+)-(\d+) drew (\d+) spent 2200; model (\d+)-(\d+) drew (\d+) spent 3300 asked again$`)

// TestTheShortAnswerLogsEachFieldOfItsSteps: a run logs one line, "going: the short answer's
// steps", as it returns. For a run that makes two model calls, the second asked again, the line's
// fields are each field it writes and no other: its steps in order (stepsLine), each starting
// where the step before it ended; the run's total in milliseconds, past the last step's end; its 2
// model calls; the tokens the pacer drew in all, the sum of each call's, and the 5,500 the calls
// spent, the sum of the usage each reported; the pacer's share of the deployment's tokens a minute
// where the answerer has a quota, and no such field where it has none, which draws nothing; that
// the run asked again; and that it answered, with no code.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsEachFieldOfItsSteps(t *testing.T) {
	usage := func(prompt, completion int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, prompt, completion, prompt+completion))
	}
	replies := []goingtest.Reply{
		// A count no item gave, which the check refuses.
		{Final: &goingtest.Final{Answer: "DEMO has 42 issues in progress."}, Usage: usage(2000, 200)},
		{Final: &goingtest.Final{Answer: "The DEMO issues in progress are on DEMO's board."}, Usage: usage(3000, 300)},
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
			fields:          []string{"asked_again", "calls", "code", "drew", "ended", "level", "msg", "pacer_tokens_a_minute", "spent", "steps", "time", "total_ms"},
		},
		{
			name:   "with no quota",
			fields: []string{"asked_again", "calls", "code", "drew", "ended", "level", "msg", "spent", "steps", "time", "total_ms"},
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
			request := testReads().request("chart how many DEMO issues are in progress", stream)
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
				t.Fatalf("steps = %q, want the seeding search, a model call and the call that asks again (%s)", steps, stepsLine)
			}
			number := func(at int) int {
				n, _ := strconv.Atoi(match[at])
				return n
			}
			// Each step's start and end, in the order stepsLine writes them: each step starts where
			// the one before it ended.
			times := []int{number(1), number(2), number(3), number(4), number(6), number(7)}
			if !slices.IsSorted(times) || times[2] != times[1] || times[4] != times[3] {
				t.Errorf("steps = %q, want each step to start where the one before it ended", steps)
			}
			drew := number(5) + number(8)
			if paced := c.tokensPerMinute > 0; paced != (number(5) > 0 && number(8) > 0) || !paced && drew != 0 {
				t.Errorf("steps = %q, want each model call to draw tokens where the answerer has a quota (%t), and none where it has none", steps, paced)
			}
			want := map[string]any{
				"calls": 2.0, "drew": float64(drew), "spent": 5500.0,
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
	synctest.Test(t, checkCallOutAtDeadline)
}

func checkCallOutAtDeadline(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	model := inProcessModel(t, goingtest.Reply{Silent: true})
	answerer := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(testTokensPerMinute/4, nil)})
	stream := &answerStream{}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ran := make(chan error, 1)
	go func() {
		ran <- answerer.Run(ctx, testReads().request("who owns the broadcast order", stream), stream.emit)
	}()
	synctest.Wait()
	if got := model.Calls(); got != 1 {
		t.Fatalf("the model received %d calls before the deadline, want one held call", got)
	}
	if err := <-ran; err != nil {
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

var pacedLine = regexp.MustCompile(`pacer (\d+)-(\d+); model (\d+)-`)

// The steps record includes the pacer's hold, followed by the model call. Both the
// pacer and the steps record read virtual time.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsThePacersHoldBeforeItsCall(t *testing.T) {
	synctest.Test(t, checkPacerHold)
}

func checkPacerHold(t *testing.T) {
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
	}).Join(modelpace.Share{TokensPerMinute: share})
	debt, err := pace.Reserve(t.Context(), 0, 0)
	if err != nil {
		t.Fatalf("reserve nothing on the full share: %v", err)
	}
	debt.Settle(share + owed)
	model := inProcessModel(t, answer("Dispatch holds no answer to that question."))
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: testModel(model), Pace: pace})
	if err != nil {
		t.Fatalf("NewAnswerer: %v", err)
	}
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), (&reads{}).request("port", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	if got := model.Calls(); got != 1 {
		t.Errorf("the model received %d calls after the hold, want one", got)
	}
	line := stepsRecord(t, logged.String())
	steps, _ := line["steps"].(string)
	match := pacedLine.FindStringSubmatch(steps)
	if match == nil {
		t.Fatalf("steps = %q, want the seeding search, the pacer's hold and the model call (%s)", steps, pacedLine)
	}
	number := func(at int) int {
		n, _ := strconv.Atoi(match[at])
		return n
	}
	drew, _ := line["drew"].(float64)
	if drew <= 0 {
		t.Fatalf("the steps record has no pacer charge: %v", line)
	}
	want := time.Duration(owed+int(drew)) * time.Minute / share
	mu.Lock()
	held := slept
	mu.Unlock()
	if held < want || held > want+time.Microsecond {
		t.Errorf("the pacer held the call %s, want %s: %d tokens owed and %.0f drawn, at %d a minute", held, want, owed, drew, share)
	}
	if duration, whole := number(2)-number(1), int(want/time.Millisecond); duration != whole || number(3) != number(2) {
		t.Errorf("steps = %q, want a pacer hold of %s and the model call to start where it ended", steps, want)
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
