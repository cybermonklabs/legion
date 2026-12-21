package sandbox

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// Exercise the real wake classifier, FIFO pacer and pod-template builder. Neither their Claim
// nor SpawnSpec inputs carry Dispatch priority; the issue-to-runtime producer lives in daemon.
// Priority-bearing producer coverage therefore belongs to the separate daemon scenario, not a
// loop over record.Issue values that never reach these consumers.
func TestNoLevelWeightsAWakeOrMarksAPod(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var due time.Time
	var fire func()
	pacer := wakepace.NewPacer(wakepace.New(60, 1, nil), func() time.Time { return now }, func(at time.Time, f func()) {
		due, fire = at, f
	})
	pacer.Join(wakepace.Second) // Spend the initial burst; every issue below must wait its turn.
	var released, want []string
	// Every ordinary issue joins behind the same exhausted burst.
	for i := range 5 {
		key := fmt.Sprintf("LEGION-%d", 850+i)
		spec := rootSpec(t)
		spec.Issue, spec.Tree = key, key
		spec.Claim, err = claim.NewToken(spec.Project, spec.Tree, spec.Role)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role}
		if queue := supervise.WakeQueue(&c); queue != wakepace.Second {
			t.Fatalf("%s joined %s, want the ordinary wake queue", key, queue)
		}
		name := key
		want = append(want, name)
		if _, out := pacer.Join(supervise.WakeQueue(&c)).Bind(func(wakepace.Let) { released = append(released, name) }); out {
			t.Fatal("an issue wake bypassed the exhausted burst")
		}
		pod := podOf(t, r, spec)
		if pod.PriorityClassName != "legion" || pod.Priority != nil {
			t.Errorf("%s rendered class %q and priority %v, want only the operator's class",
				key, pod.PriorityClassName, pod.Priority)
		}
		c.MessageMarkAt = now
		if supervise.WakeQueue(&c) != wakepace.First {
			t.Fatal("a message wake lost its first-queue classification")
		}
		c.MessageMarkAt, c.DeathCharged = time.Time{}, true
		if supervise.WakeQueue(&c) != wakepace.First {
			t.Fatal("a charged process-death wake lost its first-queue classification")
		}
	}
	for range want {
		if fire == nil {
			t.Fatal("the queue stranded an issue wake")
		}
		now = due
		f := fire
		fire = nil
		f()
	}
	if !reflect.DeepEqual(released, want) {
		t.Fatalf("wake order %v, want ordinary issue FIFO %v", released, want)
	}
	controller := podOf(t, r, controllerSpec(t))
	if controller.PriorityClassName != "legion" {
		t.Fatalf("controller class %q, want the retained operator-configured class legion", controller.PriorityClassName)
	}
}
