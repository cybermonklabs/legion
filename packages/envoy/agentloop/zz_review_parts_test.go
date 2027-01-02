package agentloop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReviewPartsOfALongRequest(t *testing.T) {
	options := map[string]string{"none": "None of these."}
	for n := range 3000 {
		options[fmt.Sprintf("session-%04d", n)] = strings.Repeat("ferry ", 12)
	}
	criteria, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []int{1_000, 20_000, 29_000, 30_000} {
		t.Run(fmt.Sprintf("state_%d", state), func(t *testing.T) {
			var requests, parts atomic.Int64
			p := Parts{State: state, Tries: 1, Clear: 0.7, Ask: func(_ context.Context, questions map[string]Question) (DecideResult, error) {
				requests.Add(1)
				parts.Add(int64(len(questions)))
				answers := map[string]Decision{}
				for id := range questions {
					answers[id] = Decision{Type: "choice", Choice: "none", Confidence: 1, Probabilities: map[string]float64{"none": 1}}
				}
				return DecideResult{Answers: answers}, nil
			}}
			if _, err := p.Batch(t.Context(), map[string]Question{"session": {Type: "choice", Instructions: "Which session?", Criteria: criteria, None: "none"}}); err != nil {
				t.Fatal(err)
			}
			t.Logf("state of %d bytes, 3,000 sessions: %d parts in %d requests", state, parts.Load(), requests.Load())
			if requests.Load() > 100 {
				t.Errorf("one decision sends %d requests to the model", requests.Load())
			}
		})
	}
}
