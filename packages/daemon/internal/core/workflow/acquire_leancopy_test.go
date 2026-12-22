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
	{"ignoreSilent", func(r AcquireRequest) AcquireDecision {
		r.Claims = slices.DeleteFunc(slices.Clone(r.Claims), func(c AcquireClaim) bool { return !c.Unstarted && c.State != "ready" })
		return Acquire(r)
	}},
	{"ignoreActing", func(r AcquireRequest) AcquireDecision {
		r.Starts = slices.Clone(r.Starts)
		for i := range r.Starts {
			if r.Starts[i].Kind == AcquireManages {
				r.Starts[i].Acting = false
			}
		}
		return Acquire(r)
	}},
	{"ignorePlan", func(r AcquireRequest) AcquireDecision {
		r.PlannedBy = nil
		return Acquire(r)
	}},
	{"ignoreAcknowledgedTree", func(r AcquireRequest) AcquireDecision {
		r.Acknowledgements = slices.Clone(r.Acknowledgements)
		for i := range r.Acknowledgements {
			r.Acknowledgements[i].Tree = r.Tree
		}
		return Acquire(r)
	}},
	{"ignoreRevision", func(r AcquireRequest) AcquireDecision {
		r.Acknowledgements = slices.Clone(r.Acknowledgements)
		for i := range r.Acknowledgements {
			r.Acknowledgements[i].Revision = r.Revision
		}
		return Acquire(r)
	}},
	{"workerHolds", func(r AcquireRequest) AcquireDecision {
		r.Claims = slices.Clone(r.Claims)
		for i := range r.Claims {
			if r.Claims[i].Kind == AcquireWorks {
				r.Claims[i].Kind = AcquireHolds
			}
		}
		return Acquire(r)
	}},
}

// startUnselected is TakenInMayStart with its check dropped, the plant of the same name in
// Cores/Workflow/Faults/Acquire.lean: a taken-in issue starts before a plan is selected for it.
func startUnselected(bool, bool) bool { return true }

// Acquire and TakenInMayStart agree with their Lean copy, Cores/Workflow/Acquire.lean, on every row of
// the take-in and takeover table, on every request of a small domain, on seeded random requests with wider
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
		goDecision := Acquire(r)
		if goDecision != lean {
			differ("%s: %+v: Go %+v, Lean %+v", where, r, goDecision, lean)
		}
		for i, p := range acquirePlants {
			if got := p.rule(r); got != lean {
				caught[i]++
				if caught[i] == 1 {
					fmt.Printf("plant %s, %s: Go %+v, Lean %+v, plant %+v\n", p.name, where, goDecision, lean, got)
				}
				if planted {
					differ("plant %s, %s: %+v: plant %+v, Lean %+v", p.name, where, r, got, lean)
				}
			}
		}
	}
	for _, row := range acquireRows() {
		compare("row "+row.name, row.request())
	}
	// The Go table covers every acknowledgement field except Issue. Check that mismatch too.
	wrongIssue := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Operation: acquireOperation,
		Parent: acquireTree, Revision: 3, Claims: []AcquireClaim{{Kind: AcquireManages, Session: "ses-b"}}}
	ack := acquireAck(wrongIssue, "ses-b")
	ack.Issue = "ACME-9"
	wrongIssue.Acknowledgements = []AcquireAcknowledgement{ack}
	if got := Acquire(wrongIssue).Outcome; got != AcquireUnacknowledged {
		differ("an acknowledgement of another issue: Go %s, want %s", got, AcquireUnacknowledged)
	}
	compare("an acknowledgement of another issue is no acknowledgement", wrongIssue)
	fmt.Printf("compared %d acquisition table rows and one additional issue-mismatch case\n", cases-1)
	forEachAcquireRequest(func(r AcquireRequest) { compare("domain", r) })
	for seed := range uint64(acquireSeeds) {
		compare(fmt.Sprintf("seed %d", seed), randomAcquireRequest(rand.New(rand.NewPCG(seed, 0))))
	}
	fmt.Printf("compared %d acquisition random requests\n", acquireSeeds)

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
				fmt.Printf("plant startUnselected(%t, %t): Go %t, Lean %t, plant %t\n",
					takenIn, selected, TakenInMayStart(takenIn, selected), lean, got)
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
		w.String(string(c.Kind))
	}
	w.Len(len(r.Starts))
	for _, s := range r.Starts {
		w.String(s.Issue)
		w.String(s.Role)
		w.Bool(s.Acting)
		w.String(string(s.Kind))
	}
	w.String(r.Operation)
	w.String(r.Parent)
	w.Int64(int64(r.Revision))
	w.Len(len(r.Acknowledgements))
	for _, a := range r.Acknowledgements {
		w.String(a.Operation)
		w.String(a.Issue)
		w.String(a.Tree)
		w.String(a.Parent)
		w.String(a.Session)
		w.Int64(int64(a.Revision))
	}
	b, err := acquirelean.Copy.RoundTrip(0, w.Bytes())
	if err != nil {
		t.Fatalf("the copy's decision of %+v: %v", r, err)
	}
	rd := leancodec.NewReader(b)
	outcome := AcquireOutcome(rd.String())
	holder := rd.String()
	if err := rd.Done(); err != nil {
		t.Fatalf("read the copy's decision of %+v: %v", r, err)
	}
	return AcquireDecision{Outcome: outcome, Holder: holder}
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

// forEachAcquireRequest crosses the early exits, foreign plans, children and ordered claim and start
// lists. The acknowledgement cases also cross each kind of claim list with matching, missing and
// empty-session acknowledgements.
func forEachAcquireRequest(f func(AcquireRequest)) {
	claims := []AcquireClaim{
		{Kind: AcquireManages, Session: "ses-b", State: "ready"},
		{Kind: AcquireManages, Session: "ses-c", State: "idle"},
		{Kind: AcquireManages, State: "ready"},
		{Kind: AcquireManages, Unstarted: true},
		{Kind: AcquireWorks, State: "working"},
		{Kind: AcquireHolds, State: "claimed"},
		{State: "idle"},
	}
	claimLists := acquireLists(claims, 2)
	for _, list := range claimLists {
		for i := range list {
			list[i].Token, list[i].Issue, list[i].Role = fmt.Sprintf("acme-acme-2-%d", i), acquireIssue, Architect
		}
	}
	startLists := acquireLists([]AcquireStart{
		{Issue: acquireIssue, Role: Architect, Kind: AcquireManages},
		{Issue: acquireIssue, Role: Architect, Acting: true, Kind: AcquireManages},
		{Issue: "ACME-3", Role: Implementer, Acting: true, Kind: AcquireWorks},
		{Issue: "ACME-4", Role: "holder", Acting: true},
	}, 2)
	children := [][]string{nil, {"ACME-3"}, {"ACME-3", "ACME-4"}}
	for _, tree := range []string{"", acquireTree} {
		for _, within := range []string{"", acquireTree, "ACME-7"} {
			for _, done := range []bool{false, true} {
				for _, pending := range []string{"", "ACME-9"} {
					for _, plannedBy := range [][]string{nil, {tree}, {"ACME-5"}, {tree, "ACME-5"}} {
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
	for _, cs := range claimLists {
		for _, ss := range startLists {
			r := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Operation: acquireOperation,
				Parent: "ACME-6", Revision: ^uint64(0), Claims: cs, Starts: ss}
			b, c, empty := acquireAck(r, "ses-b"), acquireAck(r, "ses-c"), acquireAck(r, "")
			for _, acks := range [][]AcquireAcknowledgement{{b}, {c}, {empty}, {empty, c, b}} {
				r.Acknowledgements = acks
				f(r)
			}
		}
	}
}

func acquireAck(r AcquireRequest, session string) AcquireAcknowledgement {
	return AcquireAcknowledgement{Operation: r.Operation, Issue: r.Issue, Tree: r.Tree,
		Parent: r.Parent, Session: session, Revision: r.Revision}
}

// acquireWords are the strings of random requests: trees, sessions and states, and text a holder must
// keep byte for byte.
var acquireWords = []string{"", acquireTree, acquireIssue, "ACME-5", "ses-b", "ready", "idle", "é", "%s", ", ",
	"a\u00fcb", "架构"}

// randomAcquireRequest is a request whose fields are drawn from rng, weighted so that each check of
// Acquire passes often enough for the ones after it to be reached.
func randomAcquireRequest(rng *rand.Rand) AcquireRequest {
	word := func() string { return acquireWords[rng.IntN(len(acquireWords))] }
	kinds := []AcquireKind{AcquireManages, AcquireWorks, AcquireHolds, "", "other"}
	kind := func() AcquireKind { return kinds[rng.IntN(len(kinds))] }
	r := AcquireRequest{Issue: word(), Tree: word(), Done: rng.IntN(4) == 0, IncludeChildren: rng.IntN(2) == 0,
		Operation: word(), Parent: word(), Revision: rng.Uint64()}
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
			State: word(), Unstarted: rng.IntN(4) != 0, Kind: kind()})
	}
	for range rng.IntN(5) {
		r.Starts = append(r.Starts, AcquireStart{Issue: word(), Role: word(), Acting: rng.IntN(4) == 0, Kind: kind()})
	}
	for range rng.IntN(5) {
		session := word()
		if len(r.Claims) > 0 && rng.IntN(4) != 0 {
			session = r.Claims[rng.IntN(len(r.Claims))].Session
		}
		a := acquireAck(r, session)
		switch rng.IntN(12) {
		case 0:
			a.Operation = word()
		case 1:
			a.Issue = word()
		case 2:
			a.Tree = word()
		case 3:
			a.Parent = word()
		case 4:
			a.Session = word()
		case 5:
			a.Revision = rng.Uint64()
		}
		r.Acknowledgements = append(r.Acknowledgements, a)
	}
	return r
}
