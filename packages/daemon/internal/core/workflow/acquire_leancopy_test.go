//go:build leancopy

package workflow

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/acquirelean"
)

// acquireSeeds is the count of seeded random requests, seeds 0 to acquireSeeds-1.
const acquireSeeds = 20000

// acquirePlants are Acquire with one check dropped, the Go of the planted rules of
// Cores/Workflow/Faults/Acquire.lean, each of which the Lean refutes.
var acquirePlants = []struct {
	name string
	rule func(AcquireRequest) AcquireDecision
}{
	{"ignoreSilent (a started claim whose session is not ready is passed over)", func(r AcquireRequest) AcquireDecision {
		r.Claims = slices.DeleteFunc(slices.Clone(r.Claims), func(c AcquireClaim) bool { return !c.Unstarted && c.State != "ready" })
		return Acquire(r)
	}},
	{"ignoreActing (a start a lane runs now is held like the others)", func(r AcquireRequest) AcquireDecision {
		r.Starts = slices.Clone(r.Starts)
		for i := range r.Starts {
			r.Starts[i].Acting = false
		}
		return Acquire(r)
	}},
	{"dropHeld (a take leaves its last held start out)", func(r AcquireRequest) AcquireDecision {
		d := Acquire(r)
		if len(d.Hold) > 0 {
			d.Hold = d.Hold[:len(d.Hold)-1]
		}
		return d
	}},
	{"ignorePlan (another tree's plan is passed over)", func(r AcquireRequest) AcquireDecision {
		r.PlannedBy = nil
		return Acquire(r)
	}},
}

// startUnselected is TakenInMayStart with its check dropped, the plant of the same name in
// Cores/Workflow/Faults/Acquire.lean: a taken-in issue starts before a plan is selected for it.
func startUnselected(bool, bool) bool { return true }

// Acquire and TakenInMayStart agree with their Lean copy, Cores/Workflow/Acquire.lean, on every row of
// the take-in's table, on every request of a small domain, on seeded random requests with wider
// strings and longer lists, and on TakenInMayStart's four inputs. Each plant must differ from the
// copy somewhere, or the comparison could not catch it; LEANCOMPARE_PLANT=1 counts those differences
// too, so the run fails. The last line is the counted runner's: seeds counts every compared input,
// and first_seed and last_seed name the random seeds.
func TestAcquireAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Fatal("no Lean archive is linked; link Cores.Workflow.Acquire.Link with cgo")
	}
	planted := os.Getenv("LEANCOMPARE_PLANT") == "1"
	started := time.Now()
	cases, differences := 0, 0
	defer func() {
		fmt.Printf("leancompare: target=acquire_compare seeds=%d differences=%d first_seed=0 last_seed=%d seconds=%.3f\n",
			cases, differences, acquireSeeds-1, time.Since(started).Seconds())
	}()
	differ := func(format string, args ...any) {
		differences++
		if differences <= 20 {
			t.Errorf(format, args...)
		}
	}

	caught := make([]int, len(acquirePlants))
	compare := func(where string, r AcquireRequest) {
		cases++
		lean := acquireWithLean(t, r)
		if got := Acquire(r); !sameAcquireDecision(got, lean) {
			differ("%s: %+v: Go %+v, Lean %+v", where, r, got, lean)
		}
		for i, p := range acquirePlants {
			if got := p.rule(r); !sameAcquireDecision(got, lean) {
				caught[i]++
				if planted {
					differ("plant %s, %s: %+v: plant %+v, Lean %+v", p.name, where, r, got, lean)
				}
			}
		}
	}
	for _, row := range acquireRows() {
		compare("row "+row.name, row.request())
	}
	forEachAcquireRequest(func(r AcquireRequest) { compare("domain", r) })
	for seed := range uint64(acquireSeeds) {
		compare(fmt.Sprintf("seed %d", seed), randomAcquireRequest(rand.New(rand.NewPCG(seed, 0))))
	}

	unselectedCaught := 0
	for _, takenIn := range []bool{false, true} {
		for _, selected := range []bool{false, true} {
			cases++
			lean := takenInMayStartWithLean(t, takenIn, selected)
			if got := TakenInMayStart(takenIn, selected); got != lean {
				differ("TakenInMayStart(%t, %t): Go %t, Lean %t", takenIn, selected, got, lean)
			}
			if got := startUnselected(takenIn, selected); got != lean {
				unselectedCaught++
				if planted {
					differ("plant startUnselected(%t, %t): plant %t, Lean %t", takenIn, selected, got, lean)
				}
			}
		}
	}

	for i, p := range acquirePlants {
		if caught[i] == 0 {
			t.Errorf("the plant %s agrees with the copy on every input, so the comparison cannot catch it", p.name)
		}
	}
	if unselectedCaught == 0 {
		t.Error("the plant startUnselected agrees with the copy on every input, so the comparison cannot catch it")
	}
}

// sameAcquireDecision compares two decisions as the encoding carries them, where a nil Hold and an
// empty one are the same list.
func sameAcquireDecision(a, b AcquireDecision) bool {
	return a.Outcome == b.Outcome && a.Holder == b.Holder && slices.Equal(a.Hold, b.Hold)
}

// acquireWithLean is the copy's decision of r: type number 0 of Cores.Workflow.Acquire.Link.
func acquireWithLean(t *testing.T, r AcquireRequest) AcquireDecision {
	t.Helper()
	var w leancodec.Writer
	w.String(r.Issue)
	w.String(r.Tree)
	w.String(r.Within)
	w.Bool(r.Done)
	w.String(r.Pending)
	w.Len(len(r.PlannedBy))
	for _, tree := range r.PlannedBy {
		w.String(tree)
	}
	w.Len(len(r.Children))
	for _, child := range r.Children {
		w.String(child)
	}
	w.Bool(r.IncludeChildren)
	w.Len(len(r.Claims))
	for _, c := range r.Claims {
		w.String(c.Token)
		w.String(c.Issue)
		w.String(c.Role)
		w.String(c.Session)
		w.String(c.State)
		w.Bool(c.Unstarted)
	}
	w.Len(len(r.Starts))
	for _, s := range r.Starts {
		w.Int64(s.Row)
		w.String(s.Issue)
		w.String(s.Role)
		w.Bool(s.Acting)
	}
	b, err := acquirelean.Copy.RoundTrip(0, w.Bytes())
	if err != nil {
		t.Fatalf("the copy's decision of %+v: %v", r, err)
	}
	rd := leancodec.NewReader(b)
	outcome := AcquireOutcome(rd.String())
	holder := rd.String()
	hold := leancodec.ReadList(rd, (*leancodec.Reader).Int64)
	if err := rd.Done(); err != nil {
		t.Fatalf("read the copy's decision of %+v: %v", r, err)
	}
	return AcquireDecision{Outcome: outcome, Holder: holder, Hold: hold}
}

// takenInMayStartWithLean is the copy's TakenInMayStart: type number 1 of Cores.Workflow.Acquire.Link.
func takenInMayStartWithLean(t *testing.T, takenIn, selected bool) bool {
	t.Helper()
	var w leancodec.Writer
	w.Bool(takenIn)
	w.Bool(selected)
	b, err := acquirelean.Copy.RoundTrip(1, w.Bytes())
	if err != nil {
		t.Fatalf("the copy's TakenInMayStart(%t, %t): %v", takenIn, selected, err)
	}
	rd := leancodec.NewReader(b)
	may := rd.Bool()
	if err := rd.Done(); err != nil {
		t.Fatalf("read the copy's TakenInMayStart(%t, %t): %v", takenIn, selected, err)
	}
	return may
}

// acquireLists is every list of at most most elements of values.
func acquireLists[T any](values []T, most int) [][]T {
	lists := [][]T{nil}
	for last := lists; most > 0; most-- {
		var longer [][]T
		for _, list := range last {
			for _, v := range values {
				longer = append(longer, append(slices.Clone(list), v))
			}
		}
		lists = append(lists, longer...)
		last = longer
	}
	return lists
}

// forEachAcquireRequest calls f with every request of a small domain, one value of each field for
// each way Acquire can read it: each taking tree and recorded tree, done or not, a waiting take-in or
// none, plans of up to two trees, up to two children, include_children or not, up to two claims,
// live or silent and started or not, and up to three starts, acting or not.
func forEachAcquireRequest(f func(AcquireRequest)) {
	var kinds []AcquireClaim
	for _, unstarted := range []bool{false, true} {
		kinds = append(kinds, AcquireClaim{Session: "ses-b", State: "ready", Unstarted: unstarted},
			AcquireClaim{State: "idle", Unstarted: unstarted})
	}
	// acquireLists clones each list it extends, so each list owns its elements.
	claimLists := acquireLists(kinds, 2)
	for _, list := range claimLists {
		for i := range list {
			list[i].Token, list[i].Issue, list[i].Role = fmt.Sprintf("acme-acme-2-architect-%d", i), acquireIssue, Architect
		}
	}
	var startLists [][]AcquireStart
	for _, list := range acquireLists([]bool{false, true}, 3) {
		var ss []AcquireStart
		for i, acting := range list {
			s := AcquireStart{Row: int64(7 + i), Issue: acquireIssue, Role: Architect, Acting: acting}
			if i%2 == 1 {
				s.Issue, s.Role = "ACME-3", Implementer
			}
			ss = append(ss, s)
		}
		startLists = append(startLists, ss)
	}
	plans := acquireLists([]string{acquireTree, "ACME-5"}, 2)
	children := [][]string{nil, {"ACME-3"}, {"ACME-3", "ACME-4"}}
	for _, tree := range []string{"", acquireTree} {
		for _, within := range []string{"", acquireTree, "ACME-7"} {
			for _, done := range []bool{false, true} {
				for _, pending := range []string{"", "ACME-9"} {
					for _, plannedBy := range plans {
						for _, open := range children {
							for _, include := range []bool{false, true} {
								for _, cs := range claimLists {
									for _, ss := range startLists {
										f(AcquireRequest{Issue: acquireIssue, Tree: tree, Within: within, Done: done,
											Pending: pending, PlannedBy: plannedBy, Children: open, IncludeChildren: include,
											Claims: cs, Starts: ss})
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

// acquireWords are the strings of random requests: trees, sessions and states, and text a holder must
// keep byte for byte.
var acquireWords = []string{"", acquireTree, acquireIssue, "ACME-5", "ses-b", "ready", "idle", "é", "%s", ", ",
	"a\u00fcb", "架构"}

// randomAcquireRequest is a request whose fields are drawn from rng, weighted so that each check of
// Acquire passes often enough for the ones after it to be reached.
func randomAcquireRequest(rng *rand.Rand) AcquireRequest {
	word := func() string { return acquireWords[rng.IntN(len(acquireWords))] }
	r := AcquireRequest{Issue: word(), Tree: word(), Done: rng.IntN(4) == 0, IncludeChildren: rng.IntN(2) == 0}
	if rng.IntN(4) == 0 {
		r.Within = r.Tree
	} else {
		r.Within = word()
	}
	if rng.IntN(4) == 0 {
		r.Pending = word()
	}
	for range rng.IntN(4) {
		if rng.IntN(2) == 0 {
			r.PlannedBy = append(r.PlannedBy, r.Tree)
		} else {
			r.PlannedBy = append(r.PlannedBy, word())
		}
	}
	if rng.IntN(2) == 0 {
		for range rng.IntN(4) {
			r.Children = append(r.Children, word())
		}
	}
	for range rng.IntN(4) {
		r.Claims = append(r.Claims, AcquireClaim{Token: word(), Issue: word(), Role: word(), Session: word(),
			State: word(), Unstarted: rng.IntN(4) != 0})
	}
	for range rng.IntN(5) {
		r.Starts = append(r.Starts, AcquireStart{Row: int64(rng.Uint64()), Issue: word(), Role: word(),
			Acting: rng.IntN(4) == 0})
	}
	return r
}
