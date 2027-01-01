package going_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
)

func TestAnswerTextReadsTheSharedFramesAsTheWebAppDoes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/answer-text.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name   string
		Frames []struct {
			Event string
			Data  struct{ Text string }
		}
		Text string
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("testdata/answer-text.json holds %d rows (%v)", len(rows), err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			var answer going.AnswerText
			for _, frame := range row.Frames {
				answer.Add(frame.Event, frame.Data.Text)
			}
			if got := answer.String(); got != row.Text {
				t.Errorf("the answer reads %q, want %q", got, row.Text)
			}
		})
	}
}
