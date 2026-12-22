package experiment

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestHashRecordsTheSameWeightedArmsAsOhMyPi(t *testing.T) {
	start := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	experiment := config.Experiment{
		Name: "live-v1", Mode: "hash", Unit: config.ExperimentIssue, StartsAt: start,
		Variants: []config.Variant{{Name: "current", Weight: 3}, {Name: "rewrite", Weight: 7}},
	}
	var arms [1000]byte
	for i := range arms {
		key := fmt.Sprintf("DEMO-%d", i+1)
		records := &fakeRecords{issues: map[string]record.Issue{key: {Key: key}}}
		if err := DrawAndRecord(context.Background(), nil, records, key, []config.Experiment{experiment}, config.ExperimentIssue, nil, start, start); err != nil {
			t.Fatal(err)
		}
		if len(records.puts) != 1 || records.puts[0].issue != key || len(records.puts[0].rows) != 1 {
			t.Fatalf("%s: recorded %+v, want its one assignment", key, records.puts)
		}
		row := records.puts[0].rows[0]
		if row.Mode != "hash" || row.Experiment != "live-v1" || row.Unit != "issue" {
			t.Fatalf("%s: recorded the wrong experiment, mode or unit: %+v", key, row)
		}
		switch row.Variant {
		case "current":
			arms[i] = 'A'
		case "rewrite":
			arms[i] = 'B'
		default:
			t.Fatalf("%s: unknown arm %q", key, row.Variant)
		}
	}
	// Both implementations check the ordered arms against the same independent GrowthBook fixture.
	const want = "ab32d35c94e9850f0511b8e2de19e38eb0fcc7253dc19395e97610594f78ecb8"
	if got := fmt.Sprintf("%x", sha256.Sum256(arms[:])); got != want {
		t.Fatalf("1,000 ordered arms hash to %s, want %s", got, want)
	}
	t.Logf("1,000 ordered arms: %s", want)
}

func TestHashUsesTheUpperArmAtAnExactWeightBoundary(t *testing.T) {
	experiment := config.Experiment{
		Name: "live-v1", Mode: config.ExperimentHash, Unit: config.ExperimentIssue,
		Variants: []config.Variant{{Name: "a", Weight: 1}, {Name: "b", Weight: 2}, {Name: "c", Weight: 7}},
	}
	// GrowthBook v2 supplies bucket 3000; a cumulative weight of 3/10 excludes it.
	if arm, err := Draw(experiment, "DEMO-659", nil); err != nil || arm != "c" {
		t.Fatalf("bucket at 3/10 drew %q, %v; want c", arm, err)
	}
}
