package workflow

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestReviewReplayConverges(t *testing.T) {
	replayVotesAuthors(t)
	replayVotesWaits(t)
	replayVotesAuthority(t)
	replayVotesRejoin(t)
}

// replayOrders leaves the expected decision to the caller. It only chooses delivery orders.
func replayOrders(t *testing.T, labels []string, run func(*testing.T, []int)) {
	t.Helper()
	const seed = 12741
	order := make([]int, len(labels))
	for i := range order {
		order[i] = i
	}
	seen := make(map[string]bool)
	visit := func(order []int) {
		key := fmt.Sprint(order)
		if seen[key] {
			return
		}
		seen[key] = true
		arrivals := make([]string, len(order))
		for i, idx := range order {
			arrivals[i] = labels[idx]
		}
		t.Run(strings.Join(arrivals, ","), func(t *testing.T) {
			t.Logf("seed %d, delivery indexes %v", seed, order)
			run(t, slices.Clone(order))
		})
	}
	if len(order) <= 4 {
		var permute func(int)
		permute = func(i int) {
			if i == len(order) {
				visit(order)
				return
			}
			for j := i; j < len(order); j++ {
				order[i], order[j] = order[j], order[i]
				permute(i + 1)
				order[i], order[j] = order[j], order[i]
			}
		}
		permute(0)
		return
	}
	visit(order)
	slices.Reverse(order)
	visit(order)
	rng := rand.New(rand.NewPCG(seed, uint64(len(t.Name()))))
	for len(seen) < 26 {
		visit(rng.Perm(len(order)))
	}
}
