package copyrules

import (
	"encoding/json"
	"os"
	"testing"
)

func TestTopicComparisonVectors(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/envoy-native/topic-comparison.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct{ Name, Subject, Topic, Refusal string }
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no topic comparison vectors")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := TopicRefusal(row.Subject, row.Topic); got != row.Refusal {
				t.Fatalf("topic comparison: got %q, want %q for stored %s, topic %s", got, row.Refusal, row.Subject, row.Topic)
			}
		})
	}
}
