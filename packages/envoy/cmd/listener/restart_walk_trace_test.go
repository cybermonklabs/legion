package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func lookTrace(look consumerLook) string {
	var steps []string
	var found, made time.Time
	for _, step := range look.steps {
		switch step.Kind {
		case bus.ConsumerFound:
			if again := len(steps) > 0 && steps[len(steps)-1] == "found one" && step.CreatedAt.Equal(found); again {
				continue
			}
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

type walkPlayed struct {
	traces map[string]struct{}
	wrong  []string
}

var walkTraces = map[consumernames.Mode]func() walkPlayed{
	consumernames.ModeFixed: sync.OnceValue(func() walkPlayed { return tracesOf(walkFixed) }),
	consumernames.ModeFresh: sync.OnceValue(func() walkPlayed { return tracesOf(walkFresh) }),
}

func tracesOf(mode walkMode) walkPlayed {
	if _, wrong := newWalk(mode); len(wrong) > 0 {
		return walkPlayed{wrong: wrong}
	}
	traces := searchWalk(mode, 2).traces
	for _, row := range walkRows {
		if slices.Contains(row.modes, mode) {
			w, _ := newWalk(mode)
			w.p.relays.looks.onLook = func(look consumerLook) { traces[lookTrace(look)] = struct{}{} }
			w.playsRow(row)
		}
	}
	return walkPlayed{traces: traces}
}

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
		if len(seen) == 0 {
			t.Error("the row made no call that reaches the restart count, so it shows nothing of the walk")
		}
		played := walkTraces[mode]()
		if len(played.wrong) > 0 {
			t.Fatalf("with %s names the walk goes wrong at the relay's first pass: %s", mode, strings.Join(played.wrong, "; "))
		}
		for trace := range seen {
			if _, plays := played.traces[trace]; !plays {
				t.Errorf("with %s names the walk never plays this call: %s", mode, trace)
			}
		}
	})
}
