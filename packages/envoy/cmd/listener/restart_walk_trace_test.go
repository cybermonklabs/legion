package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

// lookTrace says what one call read and did, and what it ended on, in the words that the walk and
// the rows on a real server share.
func lookTrace(look consumerLook) string {
	var steps []string
	var found, made time.Time
	for _, step := range look.steps {
		switch step.Kind {
		case bus.ConsumerFound:
			found = step.CreatedAt
			steps = append(steps, "found one")
		case bus.ConsumerMissing:
			steps = append(steps, fmt.Sprintf("found none, a replacement open: %t", step.Open))
		case bus.ConsumerReplaced:
			steps = append(steps, "began a replacement")
		case bus.ConsumerCreateSent:
			end := "made nothing"
			if made = step.Create.MadeAt(); !made.IsZero() {
				end = "was answered"
			} else if step.Create.Open() {
				end = "got no answer"
			}
			steps = append(steps, "sent a create that "+end)
		}
	}
	end := "another consumer"
	switch ends := look.start.CreatedAt; {
	case ends.IsZero():
		end = "no consumer"
	case ends.Equal(found):
		end = "the found one"
	case ends.Equal(made):
		end = "its create's"
	}
	by := map[consumerLooker]string{lookRestart: "restart", lookRegistration: "registration", lookRepair: "repair", lookRepairAfterDelete: "repair after a delete", lookDelete: "delete"}[look.by]
	return fmt.Sprintf("%s: %s; ends on %s", by, strings.Join(steps, ", "), end)
}

var walkTraces = map[consumernames.Mode]func() map[string]struct{}{
	consumernames.ModeFixed: sync.OnceValue(func() map[string]struct{} { return tracesOf(walkFixed) }),
	consumernames.ModeFresh: sync.OnceValue(func() map[string]struct{} { return tracesOf(walkFresh) }),
}

// tracesOf is every call of the orders of two choices and of the named orders.
func tracesOf(mode walkMode) map[string]struct{} {
	traces := searchWalk(mode, 2).traces
	for _, row := range walkRows {
		if slices.Contains(row.modes, mode) {
			w := newWalk(mode)
			w.p.relays.looks.onLook = func(look consumerLook) { traces[lookTrace(look)] = struct{}{} }
			w.playsRow(row)
		}
	}
	return traces
}

// playsWhatTheWalkPlays fails a row on a real server whose calls read or do what the walk never
// plays: the walk would then judge a listener that no server makes.
func (r *landedCreateRig) playsWhatTheWalkPlays(t *testing.T, mode consumernames.Mode) {
	var mu sync.Mutex
	seen := map[string]struct{}{}
	r.relays.looks.mu.Lock()
	r.relays.looks.onLook = func(look consumerLook) {
		mu.Lock()
		defer mu.Unlock()
		seen[lookTrace(look)] = struct{}{}
	}
	r.relays.looks.mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for trace := range seen {
			if _, plays := walkTraces[mode]()[trace]; !plays {
				t.Errorf("with %s names the walk never plays this call: %s", mode, trace)
			}
		}
	})
}
