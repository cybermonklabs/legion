package admit

import (
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestRankOnlyEventTakesTheFreeSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, "LEGION-1", "A")
	seedWaiting(t, pool, "LEGION-2", "B")
	seedWaiting(t, pool, "LEGION-3", "C")
	if got, want := waitingLine(t, pool, testProject, nil), []string{"LEGION-2", "LEGION-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the line before the rank event = %#v, want %#v", got, want)
	}

	apply(t, pool, admission, "rerank", intake.DispatchIssue{Key: "LEGION-2", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-2", Rank: "D", HandedOver: handed}, engine)

	if got := issue(t, pool, "LEGION-2"); got.Rank != "D" || got.Status != "todo" {
		t.Fatalf("the re-ranked record = %#v, want rank D at todo, the status it already held", got)
	}
	assertWaiting(t, pool, []string{"LEGION-2"})
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-3", Index: 1, AdmittedAt: fixedNow},
	})
}
