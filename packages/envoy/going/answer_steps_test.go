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

var stepsLine = regexp.MustCompile(`^search (\d+)-(\d+); ` +
	`model (\d+)-(\d+) drew (\d+) spent 2200; model (\d+)-(\d+) drew (\d+) spent 3300 asked again$`)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsEachFieldOfItsSteps(t *testing.T) {
	usage := func(prompt, completion int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, prompt, completion, prompt+completion))
	}
	replies := []goingtest.Reply{
		{Final: &goingtest.Final{Answer: "DEMO has 42 issues in progress."}, Usage: usage(2000, 200)},
		{Final: &goingtest.Final{Answer: "The DEMO issues in progress are on DEMO's board."}, Usage: usage(3000, 300)},
	}
	for _, c := range []struct {
		name            string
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

var noReplyLine = regexp.MustCompile(`^search (\d+)-(\d+); model (\d+)-(\d+) drew (\d+) no reply$`)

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

var lookedLine = regexp.MustCompile(`^search 0-(\d+); look (\d+)-(\d+); model `)

//nolint:paralleltest // it swaps the default logger.
func TestTheShortAnswerLogsHowLongItWaitedForItsLookAfterItsSearch(t *testing.T) {
	for _, c := range []struct {
		name           string
		look, search   time.Duration
		searched, wait int
	}{
		{name: "a look slower than the search", look: 300 * time.Millisecond, wait: 300},
		{name: "control: a search slower than the look", search: 300 * time.Millisecond, searched: 300},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logged logtest.Buffer
				logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
				model := inProcessModel(t, answer("Dispatch holds no answer to that question."))
				answerer := testAnswerer(t, model, going.AnswererConfig{})
				stream := &answerStream{}
				request := (&reads{}).request("port", stream)
				request.Look = func(context.Context) (going.Look, error) {
					time.Sleep(c.look)
					return going.Look{Records: true}, nil
				}
				search := request.Search
				request.Search = func(ctx context.Context, q string) (going.Found, error) {
					time.Sleep(c.search)
					return search(ctx, q)
				}
				if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
					t.Fatalf("Run: %v", err)
				}
				steps, _ := stepsRecord(t, logged.String())["steps"].(string)
				match := lookedLine.FindStringSubmatch(steps)
				if match == nil {
					t.Fatalf("steps = %q, want the search, the wait for the look and the model call (%s)", steps, lookedLine)
				}
				number := func(at int) int {
					n, _ := strconv.Atoi(match[at])
					return n
				}
				if searched, waited := number(1), number(3)-number(2); searched != c.searched || waited != c.wait || number(2) != searched {
					t.Errorf("steps = %q: the search took %d ms and the card waited %d ms for the look after it, want %d and %d", steps, searched, waited, c.searched, c.wait)
				}
			})
		})
	}
}
