package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The minute line's exclusiveByType counts, by fact type, the facts that committed as an exclusive
// operation in that minute, each once. In one minute four facts apply: a base push of main, on which
// the rig's open recorded pull requests are based, finds them in its shared attempt (spec R2's
// condition) and commits as an exclusive operation; a GateRegistered falls back once after its
// shared attempt, through a planted write outside its held trees, and commits as an exclusive
// operation; a Dispatch fact commits shared; and a second base push of main fails in AfterTake at
// its exclusive take and rolls back, and its redelivery is held after its handlers. That minute's
// line reads {"BasePush": 1, "GateRegistered": 1}. The second base push then commits, and the next
// minute's line counts it once; a minute with no exclusive fact reads {}. The owed pass rests an
// hour and the controller tick and the entry sweep are held off, so no fact of the daemon's own
// runs as an exclusive operation in these minutes.
//
// The negative controls each count wrong: by the scope a fact's first attempt asked for, not the
// one it committed under (GateRegistered counts 0); at each exclusive attempt in place of each
// commit (the rolled-back base push counts in the first minute); and a minute with no exclusive
// fact writes no exclusiveByType (that line lacks the field).
func TestTheMinuteLineCountsExclusiveFactsByType(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook, and the minute's counts are the
	// process's.
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	clock := newWaveClock()
	second := strings.Repeat("e", 40)
	held := newTreesFactHold(func(fact intake.Fact) bool {
		push, ok := fact.(intake.BasePush)
		return ok && push.After == second
	})
	// Once armed, the next exclusive take that keeps the projects of an earlier shared attempt,
	// the second base push's after its shared attempt found the pull requests based on main, fails.
	// The daemon's own exclusive writes, such as the repository caches' read of the live records,
	// take the exclusive barrier with no earlier attempt and are not matched.
	var armed, failed atomic.Bool
	var failOnce sync.Once
	useTakeHolds(t, func(_ context.Context, scope treelock.Scope, _ []string) error {
		if !armed.Load() || scope.Kind != treelock.KindExclusive || len(scope.Projects) == 0 {
			return nil
		}
		var err error
		failOnce.Do(func() {
			failed.Store(true)
			err = errors.New("the test fails the second base push's first attempt")
		})
		return err
	})
	r.boot(func(o *overrides) {
		o.clock = clock
		o.owedRest = time.Hour
		o.afterFactHandlers = afterFactHolds(t, held)
	})
	defer held.let()
	// The boot's own exclusive facts, its repairs among them, and every earlier test's in this
	// process, count in the minutes before. A fact is counted just after its commit makes its mark
	// visible, so the second minute takes in one counted after the first was read.
	r.awaitApplied("daemon", "owners-acceptance-repair:%")
	r.awaitApplied("daemon", "cutover-merger-repair:%")
	r.nextMinuteLine(clock, time.Minute)
	r.nextMinuteLine(clock, time.Minute)

	first := r.publishPush("main", strings.Repeat("a", 40), strings.Repeat("c", 40))
	r.awaitApplied("github", first)
	r.awaitAcknowledged()
	if err := applyOutside(context.Background(), r.outsidePool(), "api", "gate-falls-back", intake.GateRegistered{Issue: a.key, ArtifactID: "artifact-" + a.key, Version: 1},
		treesHeldWrite{key: b.key, title: "written outside the registration's held trees"}); err != nil {
		t.Fatalf("the registration that falls back: %v", err)
	}
	issue := r.publishIssue(a, "in_progress")
	r.awaitApplied("dispatch", issue)
	armed.Store(true)
	rolled := r.publishPush("main", strings.Repeat("c", 40), second)
	held.await(t, "the second base push's redelivery")
	if !failed.Load() {
		t.Fatal("the second base push's first attempt was not failed")
	}
	// The rig's own setup opens its trees' lifecycles under another project's pool, which falls back
	// on the fence before any fact runs. Of the facts, the registration falls back once, for the
	// fence, and each attempt of a base push once, for its condition.
	var registrations, pushes []string
	for _, fallback := range r.fallbacks() {
		switch {
		case strings.HasPrefix(fallback, "intake.BasePush "):
			pushes = append(pushes, fallback)
		case strings.HasPrefix(fallback, "intake."):
			registrations = append(registrations, fallback)
		}
	}
	if !slices.Equal(registrations, []string{"intake.GateRegistered (fence)"}) ||
		!slices.Equal(pushes, []string{"intake.BasePush (condition)", "intake.BasePush (condition)", "intake.BasePush (condition)"}) {
		t.Fatalf("the facts' fallbacks %v and %v; want the registration's one, for the fence, and one for each of the three base push attempts, for the condition",
			registrations, pushes)
	}

	if got, want := r.nextMinuteLine(clock, time.Minute).ExclusiveByType, map[string]int{"BasePush": 1, "GateRegistered": 1}; !maps.Equal(got, want) {
		t.Fatalf("the minute of the four facts reads exclusiveByType %v, want %v", got, want)
	}
	held.let()
	r.awaitApplied("github", rolled)
	r.awaitAcknowledged()
	if got, want := r.nextMinuteLine(clock, time.Minute).ExclusiveByType, map[string]int{"BasePush": 1}; !maps.Equal(got, want) {
		t.Fatalf("the minute the second base push committed reads exclusiveByType %v, want %v", got, want)
	}
	if got := r.nextMinuteLine(clock, time.Minute).ExclusiveByType; len(got) != 0 {
		t.Fatalf("a minute with no exclusive fact reads exclusiveByType %v, want {}", got)
	}
}
