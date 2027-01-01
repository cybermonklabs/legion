package copyrules

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

func TestTopicComparisonVectors(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/topic-comparison.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name, Subject, Topic, Mark, Refusal string
		StoredRole                          string `json:"stored_role"`
		Marked                              bool
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no topic comparison vectors")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			role, marked, refusal := StoredRole(row.Subject, row.Topic, row.Mark)
			if refusal != row.Refusal {
				t.Fatalf("topic comparison: got %q, want %q for stored %s, topic %s, role mark %q", refusal, row.Refusal, row.Subject, row.Topic, row.Mark)
			}
			if role != row.StoredRole || marked != row.Marked {
				t.Fatalf("stored role: got %q (marked %t), want %q (marked %t) for stored %s, topic %s, role mark %q", role, marked, row.StoredRole, row.Marked, row.Subject, row.Topic, row.Mark)
			}
			if refusal != "" {
				return
			}
			item := contracts.Envelope{Topic: row.Topic, Role: row.Mark}
			stored, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			frame, refused := ReadStoredFrame(row.Subject, stored)
			if named := roleframe.RoleOf(item); refused != "" || frame.Role() != named {
				t.Fatalf("an admitted frame's role: got %q (refusal %q), and its envelope names %q; want one role for stored %s, topic %s, role mark %q", frame.Role(), refused, named, row.Subject, row.Topic, row.Mark)
			}
		})
	}
}
