package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	partsState  = `{"request":"ask the harbour crew to check the timetable again"}`
	partsTarget = "value:target"
	partsShort  = "op:message"
)

func rosterSession(n int) string {
	return fmt.Sprintf("ses-%04d", n)
}

func longRoster(n int) Question {
	options := map[string]string{"none": "None of these: `request` names no session here.", "nobody": "Nobody: `request` asks that no session does it."}
	for i := range n {
		options[rosterSession(i)] = fmt.Sprintf("%s: Harbour crew %d, who checks the ferry timetable of the north quay each winter and writes down each late sailing of the night boats", rosterSession(i), i)
	}
	criteria, _ := json.Marshal(options)
	return Question{Type: "choice", Instructions: "Which agent session does `request` mean for its target?", Criteria: criteria, Kept: []string{"nobody"}, None: "none"}
}

func shortQuestion() Question {
	return Question{Type: "noul", Instructions: "Does `request` ask to send a message?"}
}

func noneOf(options map[string]string, sure float64) Decision {
	shares := map[string]float64{"none": sure}
	for _, key := range slices.Sorted(maps.Keys(options)) {
		if strings.HasPrefix(key, "ses-") {
			shares[key] = 0.05
			break
		}
	}
	return Decision{Type: "choice", Choice: "none", Confidence: sure, Probabilities: shares}
}

func picked(key string, sure float64) Decision {
	return Decision{Type: "choice", Choice: key, Confidence: sure, Probabilities: map[string]float64{key: sure, "none": 1 - sure}}
}

type partsModel struct {
	guard   sync.Mutex
	asked   []map[string]Question
	tries   map[string]int
	flying  int
	most    int
	hold    time.Duration
	answer  func(id string, options map[string]string, try int) (Decision, Fault)
	another atomic.Int32
}

func (m *partsModel) parts() Parts {
	return Parts{Ask: m.ask, State: len(partsState), Tries: 3, Pause: time.Millisecond, Clear: 0.7,
		Place:   func(context.Context) (func(), error) { return func() {}, nil },
		Another: func(context.Context) error { m.another.Add(1); return nil }}
}

func (m *partsModel) ask(ctx context.Context, questions map[string]Question) (DecideResult, error) {
	m.guard.Lock()
	m.asked = append(m.asked, questions)
	m.flying++
	m.most = max(m.most, m.flying)
	m.guard.Unlock()
	defer func() {
		m.guard.Lock()
		m.flying--
		m.guard.Unlock()
	}()
	if m.hold > 0 {
		select {
		case <-time.After(m.hold):
		case <-ctx.Done():
			return DecideResult{}, ctx.Err()
		}
	}
	m.guard.Lock()
	defer m.guard.Unlock()
	if m.tries == nil {
		m.tries = map[string]int{}
	}
	result := DecideResult{Answers: map[string]Decision{}, Usage: Usage{Input: 10, Output: 1}}
	var fault Fault
	for _, id := range slices.Sorted(maps.Keys(questions)) {
		var options map[string]string
		_ = json.Unmarshal(questions[id].Criteria, &options)
		m.tries[id]++
		answer, failed := m.answer(id, options, m.tries[id])
		fault = firstFault(fault, failed)
		result.Answers[id] = answer
	}
	if fault != "" {
		return DecideResult{Fault: fault, Detail: "the decision went past 1s", Usage: result.Usage}, nil
	}
	return result, nil
}

func firstFault(a, b Fault) Fault {
	if a != "" {
		return a
	}
	return b
}

func (m *partsModel) partRequests() [][]string {
	m.guard.Lock()
	defer m.guard.Unlock()
	var requests [][]string
	for _, asked := range m.asked {
		if ids := slices.Sorted(maps.Keys(asked)); strings.Contains(strings.Join(ids, " "), PartOf) {
			requests = append(requests, ids)
		}
	}
	return requests
}

func questionSize(question Question) int {
	return len(partsState) + len(question.Instructions) + len(question.Criteria)
}

func TestAChoiceThatOneQuestionTakesIsAskedOnceAsItIs(t *testing.T) {
	t.Parallel()
	m := &partsModel{answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		return picked(rosterSession(7), 0.8), ""
	}}
	questions := map[string]Question{partsTarget: longRoster(150), partsShort: shortQuestion()}
	if size := questionSize(questions[partsTarget]); size > QuestionBytes {
		t.Fatalf("the choice holds %d bytes, more than one question takes", size)
	}
	result, err := m.parts().Batch(t.Context(), questions)
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if len(m.asked) != 1 || !slices.Equal(slices.Sorted(maps.Keys(m.asked[0])), []string{partsShort, partsTarget}) {
		t.Errorf("a choice of 152 options was asked in %d requests, want one with both questions", len(m.asked))
	}
	if got := result.Answers[partsTarget]; got.Choice != rosterSession(7) || got.Confidence != 0.8 {
		t.Errorf("the answer is %+v, want the model's own", got)
	}
}

func TestALongChoiceIsAskedInPartsAFewAtOnceWithinTheServicesBounds(t *testing.T) {
	t.Parallel()
	const sessions = 3000
	m := &partsModel{hold: 100 * time.Millisecond, answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		if options[rosterSession(2345)] != "" {
			return picked(rosterSession(2345), 0.7), ""
		}
		return noneOf(options, 0.9), ""
	}}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(sessions), partsShort: shortQuestion()})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if got := result.Answers[partsTarget].Choice; got != rosterSession(2345) {
		t.Errorf("the choice is %q, want %s, which one part named", got, rosterSession(2345))
	}
	seen, parts, paired := map[string]int{}, 0, false
	for _, asked := range m.asked {
		total := 0
		for id, question := range asked {
			total += questionSize(question)
			if !strings.Contains(id, PartOf) {
				continue
			}
			parts++
			var options map[string]string
			if err := json.Unmarshal(question.Criteria, &options); err != nil {
				t.Fatal(err)
			}
			if len(options) > MaxChoices || questionSize(question) > QuestionBytes {
				t.Errorf("%s offers %d options in %d bytes, more than one question takes (%d options, %d bytes)", id, len(options), questionSize(question), MaxChoices, QuestionBytes)
			}
			if options["none"] == "" || options["nobody"] == "" {
				t.Errorf("%s does not offer the kept options none and nobody", id)
			}
			for key := range options {
				seen[key]++
			}
		}
		if strings.Contains(strings.Join(slices.Collect(maps.Keys(asked)), " "), PartOf) {
			if total > RequestBytes {
				t.Errorf("a request of parts holds %d bytes, more than the %d of one request", total, RequestBytes)
			}
			if _, short := asked[partsShort]; short {
				t.Errorf("the short question was asked with parts of the long one")
			}
			paired = paired || len(asked) > 1
		}
	}
	for n := range sessions {
		if seen[rosterSession(n)] != 1 {
			t.Errorf("%s was offered in %d parts, want 1", rosterSession(n), seen[rosterSession(n)])
			break
		}
	}
	if !paired {
		t.Errorf("no request holds two parts: %v", m.partRequests())
	}
	if len(m.asked) <= PartsAtOnce || m.most != PartsAtOnce {
		t.Errorf("%d requests were asked, at most %d at once; want %d (PartsAtOnce) at once", len(m.asked), m.most, PartsAtOnce)
	}
	if parts < sessions/MaxChoices {
		t.Errorf("the choice was asked in %d parts", parts)
	}
	if n := m.another.Load(); n != 0 {
		t.Errorf("a last question was asked %d times although one part alone named a session", n)
	}
}

func TestOnePartThatNamesASessionGivesItWithTheSurestPartsAnswer(t *testing.T) {
	t.Parallel()
	m := &partsModel{answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		if options[rosterSession(900)] != "" {
			return picked(rosterSession(900), 0.75), ""
		}
		return noneOf(options, 0.9), ""
	}}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if got, want := result.Answers[partsTarget], picked(rosterSession(900), 0.75); got.Choice != want.Choice || got.Confidence != want.Confidence || got.Probabilities["none"] != want.Probabilities["none"] {
		t.Errorf("the answer is %+v, want the naming part's own %+v", got, want)
	}
	if m.another.Load() != 0 {
		t.Errorf("a last question was asked")
	}
	both := &partsModel{answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		switch {
		case options[rosterSession(10)] != "":
			return picked("nobody", 0.6), ""
		case options[rosterSession(900)] != "":
			return picked("nobody", 0.8), ""
		}
		return noneOf(options, 0.9), ""
	}}
	result, err = both.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if got := result.Answers[partsTarget]; got.Choice != "nobody" || got.Confidence != 0.8 || both.another.Load() != 0 {
		t.Errorf("two parts that name one kept option give %+v after %d last questions, want the surer part's answer and none", got, both.another.Load())
	}
}

func TestTwoPartsThatNameSessionsAreAskedAgainAmongThemInACallOfItsOwn(t *testing.T) {
	t.Parallel()
	var last map[string]string
	m := &partsModel{}
	m.answer = func(id string, options map[string]string, _ int) (Decision, Fault) {
		if id == partsTarget {
			last = options
			return picked(rosterSession(900), 0.8), ""
		}
		switch {
		case options[rosterSession(10)] != "":
			return picked(rosterSession(10), 0.6), ""
		case options[rosterSession(900)] != "":
			return picked(rosterSession(900), 0.7), ""
		}
		return noneOf(options, 0.9), ""
	}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if n := m.another.Load(); n != 1 {
		t.Errorf("the last question reserved %d calls, want 1", n)
	}
	if got := slices.Sorted(maps.Keys(last)); !slices.Equal(got, []string{"nobody", "none", rosterSession(10), rosterSession(900)}) {
		t.Errorf("the last question offers %v, want the two named sessions and the kept options", got)
	}
	if got := result.Answers[partsTarget]; got.Choice != rosterSession(900) || got.Confidence != 0.8 {
		t.Errorf("the answer is %+v, want the last question's", got)
	}
	if _, part := result.Answers[partsTarget+PartOf+"1"]; part {
		t.Errorf("the answers hold the parts: %v", slices.Sorted(maps.Keys(result.Answers)))
	}
}

func TestNoPartThatNamesASessionGivesNoneAtTheLeastSurePartsShare(t *testing.T) {
	t.Parallel()
	m := &partsModel{answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		if options[rosterSession(300)] != "" {
			return noneOf(options, 0.7), ""
		}
		return noneOf(options, 0.9), ""
	}}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	want := Decision{Type: "choice", Choice: "none", Confidence: 0.7, Probabilities: map[string]float64{"none": 0.7}}
	if got := result.Answers[partsTarget]; got.Choice != want.Choice || got.Confidence != want.Confidence || len(got.Probabilities) != 1 || got.Probabilities["none"] != 0.7 {
		t.Errorf("the answer is %+v, want %+v", got, want)
	}
	if m.another.Load() != 0 {
		t.Errorf("a last question was asked although no session came near")
	}
}

func TestASessionThatAPartPutsNearIsAskedAgainAmongTheBestOfEachPart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		share float64
		asked bool
	}{
		{"at the share of the named sessions that no part chose", 0.23, true},
		{"at the share of the names that nobody has", 0.18, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var last map[string]string
			m := &partsModel{}
			m.answer = func(id string, options map[string]string, _ int) (Decision, Fault) {
				if id == partsTarget {
					last = options
					return picked(rosterSession(700), 0.6), ""
				}
				answer := noneOf(options, 0.7)
				if options[rosterSession(700)] != "" {
					answer.Probabilities[rosterSession(700)] = tc.share
				}
				return answer, ""
			}
			result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
			if err != nil || result.Fault != "" {
				t.Fatalf("Batch = %+v, %v", result, err)
			}
			if asked := m.another.Load() == 1; asked != tc.asked {
				t.Fatalf("a last question was asked: %v, want %v", asked, tc.asked)
			}
			if !tc.asked {
				if got := result.Answers[partsTarget].Choice; got != "none" {
					t.Errorf("the choice is %q, want none", got)
				}
				return
			}
			parts := 0
			for _, ids := range m.partRequests() {
				parts += len(ids)
			}
			if last[rosterSession(700)] == "" || last["none"] == "" || last["nobody"] == "" || len(last) != 2+parts {
				t.Errorf("the last question offers %v, want the best session of each part beside none and nobody", slices.Sorted(maps.Keys(last)))
			}
			if got := result.Answers[partsTarget].Choice; got != rosterSession(700) {
				t.Errorf("the choice is %q, want the last question's %s", got, rosterSession(700))
			}
		})
	}
}

func TestARequestThatFailsIsRepeatedAloneAndTheOthersKeepTheirAnswers(t *testing.T) {
	t.Parallel()
	failing := ""
	m := &partsModel{}
	m.answer = func(id string, options map[string]string, try int) (Decision, Fault) {
		if options[rosterSession(500)] != "" {
			if failing == "" {
				failing = id
			}
			if try == 1 {
				return Decision{}, FaultTime
			}
			return picked(rosterSession(500), 0.8), ""
		}
		return noneOf(options, 0.9), ""
	}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(3000)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch = %+v, %v", result, err)
	}
	if got := result.Answers[partsTarget].Choice; got != rosterSession(500) {
		t.Errorf("the choice is %q, want %s from the repeated part", got, rosterSession(500))
	}
	var with []string
	for _, ids := range m.partRequests() {
		if slices.Contains(ids, failing) {
			with = ids
		}
	}
	for id, tries := range m.tries {
		if want := 1 + btoi(slices.Contains(with, id)); tries != want {
			t.Errorf("%s was asked %d times, want %d", id, tries, want)
		}
	}
	if result.Usage.Input != 10*len(m.asked) {
		t.Errorf("the usage counts %d input tokens, want %d, those of every request", result.Usage.Input, 10*len(m.asked))
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestAPartThatStaysFailedFailsTheDecisionWithNoAnswer(t *testing.T) {
	t.Parallel()
	m := &partsModel{}
	m.answer = func(id string, options map[string]string, try int) (Decision, Fault) {
		switch {
		case options[rosterSession(500)] != "":
			return Decision{}, FaultTime
		case options[rosterSession(10)] != "":
			return picked(rosterSession(10), 0.9), ""
		}
		return noneOf(options, 0.9), ""
	}
	result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(3000), partsShort: shortQuestion()})
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultTime || len(result.Answers) != 0 {
		t.Errorf("Batch = %+v, want the fault %s and no answer", result, FaultTime)
	}
	for id, tries := range m.tries {
		if strings.Contains(id, PartOf) && tries > 3 {
			t.Errorf("%s was asked %d times, more than 3 tries", id, tries)
		}
	}
	if m.another.Load() != 0 {
		t.Errorf("a last question was asked beside a failed part")
	}
}

func TestAStopEndsEveryPartAndTheDecision(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	var started atomic.Int32
	m := &partsModel{hold: time.Minute}
	m.answer = func(string, map[string]string, int) (Decision, Fault) { return Decision{}, "" }
	parts := m.parts()
	ask := parts.Ask
	parts.Ask = func(ctx context.Context, questions map[string]Question) (DecideResult, error) {
		if started.Add(1) == 2 {
			stop()
		}
		return ask(ctx, questions)
	}
	began := time.Now()
	if _, err := parts.Batch(ctx, map[string]Question{partsTarget: longRoster(3000)}); !errors.Is(err, context.Canceled) {
		t.Errorf("Batch after a stop = %v, want the stop", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("Batch took %s after the stop", took)
	}
}

func TestMoreRequestsWaitForAPlaceAndStopWaitingWhenNoneIsLeft(t *testing.T) {
	t.Parallel()
	var waited, gave atomic.Int32
	m := &partsModel{hold: 10 * time.Millisecond, answer: func(id string, options map[string]string, _ int) (Decision, Fault) {
		return noneOf(options, 0.9), ""
	}}
	parts := m.parts()
	parts.Place = func(ctx context.Context) (func(), error) {
		waited.Add(1)
		<-ctx.Done()
		gave.Add(1)
		return nil, ctx.Err()
	}
	result, err := parts.Batch(t.Context(), map[string]Question{partsTarget: longRoster(3000)})
	if err != nil || result.Fault != "" {
		t.Fatalf("Batch with no place beside its own = %+v, %v", result, err)
	}
	if m.most != 1 || len(m.asked) < 2 {
		t.Errorf("%d requests were asked, %d at once; want them one at a time in the call's own place", len(m.asked), m.most)
	}
	if waited.Load() == 0 || gave.Load() != waited.Load() {
		t.Errorf("%d waits for a place began and %d ended when Batch returned", waited.Load(), gave.Load())
	}
}

func TestALastQuestionWithNoCallLeftIsNotAsked(t *testing.T) {
	t.Parallel()
	spent := errors.New("the run made every call its level may")
	m := &partsModel{}
	m.answer = func(id string, options map[string]string, _ int) (Decision, Fault) {
		switch {
		case id == partsTarget:
			t.Errorf("the last question was asked with no call left")
		case options[rosterSession(10)] != "":
			return picked(rosterSession(10), 0.6), ""
		case options[rosterSession(900)] != "":
			return picked(rosterSession(900), 0.7), ""
		}
		return noneOf(options, 0.9), ""
	}
	parts := m.parts()
	parts.Another = func(context.Context) error { return spent }
	if result, err := parts.Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)}); !errors.Is(err, spent) || len(result.Answers) != 0 {
		t.Errorf("Batch = %+v, %v; want no answer and %v", result, err, spent)
	}
}

func TestOnePartThatNamesASessionUnsurelyBesideANearSessionIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		sure  float64
		near  float64
		asked bool
	}{
		{"named below clear, another part near", 0.55, 0.3, true},
		{"named clearly, another part near", 0.75, 0.3, false},
		{"named below clear, no other part near", 0.55, 0.15, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var last map[string]string
			m := &partsModel{}
			m.answer = func(id string, options map[string]string, _ int) (Decision, Fault) {
				switch {
				case id == partsTarget:
					last = options
					return picked(rosterSession(10), 0.8), ""
				case options[rosterSession(900)] != "":
					return picked(rosterSession(900), tc.sure), ""
				}
				answer := noneOf(options, 0.6)
				if options[rosterSession(10)] != "" {
					answer.Probabilities[rosterSession(10)] = tc.near
				}
				return answer, ""
			}
			result, err := m.parts().Batch(t.Context(), map[string]Question{partsTarget: longRoster(1001)})
			if err != nil || result.Fault != "" {
				t.Fatalf("Batch = %+v, %v", result, err)
			}
			if asked := m.another.Load() == 1; asked != tc.asked {
				t.Fatalf("a last question was asked: %v, want %v", asked, tc.asked)
			}
			want := rosterSession(900)
			if tc.asked {
				want = rosterSession(10)
				if got := slices.Sorted(maps.Keys(last)); !slices.Equal(got, []string{"nobody", "none", rosterSession(10), rosterSession(900)}) {
					t.Errorf("the last question offers %v, want the named session, the near one and the kept options", got)
				}
			}
			if got := result.Answers[partsTarget].Choice; got != want {
				t.Errorf("the choice is %q, want %s", got, want)
			}
		})
	}
}

func ferrySessions(n int) Question {
	options := map[string]string{"none": "None of these."}
	for i := range n {
		options[fmt.Sprintf("session-%04d", i)] = strings.Repeat("ferry ", 12)
	}
	criteria, _ := json.Marshal(options)
	return Question{Type: "choice", Instructions: "Which session?", Criteria: criteria, None: "none"}
}

func answeredNone(requests, parts *atomic.Int64) func(context.Context, map[string]Question) (DecideResult, error) {
	return func(_ context.Context, questions map[string]Question) (DecideResult, error) {
		requests.Add(1)
		parts.Add(int64(len(questions)))
		answers := map[string]Decision{}
		for id := range questions {
			answers[id] = Decision{Type: "choice", Choice: "none", Confidence: 1, Probabilities: map[string]float64{"none": 1}}
		}
		return DecideResult{Answers: answers}, nil
	}
}

func TestADecisionWhoseLongChoicesTakeMoreThanMaxPartsIsAskedNothing(t *testing.T) {
	t.Parallel()
	full := MaxChoices - 1
	for _, tc := range []struct {
		name      string
		state     int
		questions map[string]Question
		parts     int
		asked     bool
	}{
		{"3,000 sessions and 1,000 bytes of state", 1_000, map[string]Question{"session": ferrySessions(3000)}, 12, true},
		{"3,000 sessions and 20,000 bytes of state", 20_000, map[string]Question{"session": ferrySessions(3000)}, 28, true},
		{"3,000 sessions and 29,000 bytes of state", 29_000, map[string]Question{"session": ferrySessions(3000)}, 300, false},
		{"3,000 sessions and 30,000 bytes of state", 30_000, map[string]Question{"session": ferrySessions(3000)}, 3000, false},
		{"MaxParts full parts", 1_000, map[string]Question{"session": ferrySessions(MaxParts * full)}, MaxParts, true},
		{"one option more", 1_000, map[string]Question{"session": ferrySessions(MaxParts*full + 1)}, MaxParts + 1, false},
		{"two choices whose parts together are more", 1_000,
			map[string]Question{"a": ferrySessions(MaxParts/2*full + 1), "b": ferrySessions(MaxParts/2*full + 1)}, MaxParts + 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests, parts atomic.Int64
			p := Parts{State: tc.state, Tries: 1, Clear: 0.7, Ask: answeredNone(&requests, &parts)}
			result, err := p.Batch(t.Context(), tc.questions)
			if tc.asked {
				if err != nil || result.Fault != "" || len(result.Answers) != len(tc.questions) {
					t.Fatalf("Batch = %+v, %v; want an answer to each question", result, err)
				}
				if parts.Load() != int64(tc.parts) {
					t.Errorf("the decision was asked in %d parts in %d requests, want %d parts", parts.Load(), requests.Load(), tc.parts)
				}
				return
			}
			var over TooManyParts
			if !errors.As(err, &over) || over.Parts != tc.parts || requests.Load() != 0 || len(result.Answers) != 0 {
				t.Errorf("Batch = %+v, %v after %d requests of %d parts; want TooManyParts of %d parts, no answer and no request",
					result, err, requests.Load(), parts.Load(), tc.parts)
			}
		})
	}
}

func TestOneDecisionTakesAtMostPartsAtOncePlacesOfTheCallSlots(t *testing.T) {
	t.Parallel()
	const callSlots = 16
	for _, tc := range []struct {
		name  string
		state int
		parts int
		asked bool
	}{
		{"28 parts", 20_000, 28, true},
		{"300 parts", 29_000, 300, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			slots := make(chan struct{}, callSlots)
			slots <- struct{}{}
			var guard sync.Mutex
			held, most := 1, 1
			place := func(ctx context.Context) (func(), error) {
				select {
				case slots <- struct{}{}:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				guard.Lock()
				held++
				most = max(most, held)
				guard.Unlock()
				return func() {
					guard.Lock()
					held--
					guard.Unlock()
					<-slots
				}, nil
			}
			var requests, parts atomic.Int64
			answer := answeredNone(&requests, &parts)
			p := Parts{State: tc.state, Tries: 1, Clear: 0.7, Place: place, Ask: func(ctx context.Context, questions map[string]Question) (DecideResult, error) {
				select {
				case <-time.After(20 * time.Millisecond):
				case <-ctx.Done():
					return DecideResult{}, ctx.Err()
				}
				return answer(ctx, questions)
			}}
			_, err := p.Batch(t.Context(), map[string]Question{"session": ferrySessions(3000)})
			guard.Lock()
			defer guard.Unlock()
			if tc.asked {
				if err != nil || parts.Load() != int64(tc.parts) {
					t.Fatalf("Batch = %v after %d parts, want %d parts answered", err, parts.Load(), tc.parts)
				}
				if most != PartsAtOnce {
					t.Errorf("a decision of %d parts held %d of the %d call slots at once, the call's own among them; want %d (PartsAtOnce)",
						tc.parts, most, callSlots, PartsAtOnce)
				}
				return
			}
			if most != 1 || requests.Load() != 0 {
				t.Errorf("a decision of %d parts held %d of the %d call slots at once and asked %d requests (%v); want it refused with no place beside the call's own and no request",
					tc.parts, most, callSlots, requests.Load(), err)
			}
		})
	}
}
