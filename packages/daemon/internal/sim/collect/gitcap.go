package collect

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// mergeCappedDetail is what a missing input of a merge past the cap on each head's merges says
// (raw.GitMergeCapped): the cap, which merges under it the collection made, and the resume that
// makes this one.
func mergeCappedDetail(n int) string {
	return fmt.Sprintf("the collection makes at most %d of each head's merges, the nearest the bases its reads "+
		"stand at first, and a resume under a larger cap makes this one", n)
}

// cappedBases is the base commits of one head's chain that a collection making at most n of each
// head's merges merges the head with: chain is every first-parent commit of the tip after the
// head's merge base, oldest first, bases those of them that touch the head, in that order, reads
// the moment of each read of a merge state that names the head, and merged the moment each
// commit of the window's merges merged into the branch.
//
// A run that moves no read asks git for one verdict of each read: the one at its own base, the
// last base of the chain that touches the head at or before the commit the branch stood at when
// the read was made (sim's gitVerdict), whose merge is the head's merge with the branch as it
// stood. So every read gets its own base before any read gets a second one, the earliest read
// first, which is the read a cap of one keeps; then each read in turn, the earliest first, gets
// the nearest of the bases it has not got, until n are chosen or none is left. A read whose
// branch stood before every base that touches the head merges clean with no merge at all, so its
// first base is the nearest after it, in the second turn. Two reads standing at one commit ask
// the same verdicts and count once.
//
// A base is nearer a read the fewer commits of the chain the read's base must move for the
// verdict at that base to answer it: a later base answers once the branch reaches it, and an
// earlier one while the branch stands from it up to the next base touching the head. On a tie the
// later base comes first, since a rule that holds the read's work back reads it at a later base.
func cappedBases(chain, bases []string, reads []time.Time, merged map[string]time.Time, n int) map[string]bool {
	place := make(map[string]int, len(chain))
	for at, sha := range chain {
		place[sha] = at
	}
	touching := make([]int, 0, len(bases))
	for _, base := range bases {
		touching = append(touching, place[base])
	}
	type reading struct {
		own  int
		rest []int
		next int
	}
	var turns []reading
	// The branch stands at the last commit of the chain merged by a read's moment, so where it
	// stands only moves on as the moments do: one sweep of the reads, earliest first, over the
	// chain's merges, earliest first, places every read. Two reads standing at one commit stand
	// side by side in that sweep.
	type mergedPlace struct {
		at    time.Time
		place int
	}
	merges := make([]mergedPlace, 0, len(chain))
	for at, sha := range chain {
		if when, held := merged[sha]; held {
			merges = append(merges, mergedPlace{at: when, place: at})
		}
	}
	slices.SortStableFunc(merges, func(a, b mergedPlace) int { return a.at.Compare(b.at) })
	stand, next, last := -1, 0, -2
	for _, moment := range slices.SortedFunc(slices.Values(reads), time.Time.Compare) {
		for ; next < len(merges) && !merges[next].at.After(moment); next++ {
			stand = max(stand, merges[next].place)
		}
		if stand == last {
			continue
		}
		last = stand
		own, rest := byNearness(touching, stand)
		turns = append(turns, reading{own: own, rest: rest})
	}
	chosen := make(map[int]bool, min(n, len(touching)))
	for _, turn := range turns {
		if len(chosen) == n {
			break
		}
		if turn.own >= 0 {
			chosen[turn.own] = true
		}
	}
	for took := true; took && len(chosen) < n; {
		took = false
		for i := range turns {
			if len(chosen) == n {
				break
			}
			turn := &turns[i]
			for turn.next < len(turn.rest) && chosen[turn.rest[turn.next]] {
				turn.next++
			}
			if turn.next < len(turn.rest) {
				chosen[turn.rest[turn.next]] = true
				turn.next++
				took = true
			}
		}
	}
	keeps := make(map[string]bool, len(chosen))
	for at := range chosen {
		keeps[chain[at]] = true
	}
	return keeps
}

// byNearness is the places of the bases touching the head, touching in the chain's order, as a
// read whose branch stood at the place stand takes them (cappedBases): own, the last at or before
// stand, whose verdict answers the read where it stands, -1 where none is; then every other, the
// nearest first.
func byNearness(touching []int, stand int) (int, []int) {
	own := -1
	for _, at := range touching {
		if at <= stand {
			own = at
		}
	}
	// How many commits the read's base moves for the verdict at touching[i] to answer it: a later
	// base answers from its own place on, and an earlier one up to the place before the next.
	moves := func(i int) int {
		if touching[i] > stand {
			return touching[i] - stand
		}
		return stand - touching[i+1] + 1
	}
	others := make([]int, 0, len(touching))
	for i, at := range touching {
		if at != own {
			others = append(others, i)
		}
	}
	slices.SortFunc(others, func(a, b int) int {
		return cmp.Or(cmp.Compare(moves(a), moves(b)), cmp.Compare(touching[b], touching[a]))
	})
	rest := make([]int, 0, len(others))
	for _, i := range others {
		rest = append(rest, touching[i])
	}
	return own, rest
}

// mergedAt is the moment each commit of the window's merges merged into the base branch branch,
// which a capped collection reads the base each read stood at from (cappedBases): the moment the
// walk of that branch gives, and for a commit no walk of it holds, the moment another branch's
// walk gives. A merge the record gives no moment of is none of these.
func mergedAt(merges []raw.RawMerge, branch string) map[string]time.Time {
	moments := make(map[string]time.Time, len(merges))
	for _, merge := range merges {
		if merge.At.IsZero() {
			continue
		}
		if _, held := moments[merge.SHA]; !held || merge.Branch == branch {
			moments[merge.SHA] = merge.At
		}
	}
	return moments
}
