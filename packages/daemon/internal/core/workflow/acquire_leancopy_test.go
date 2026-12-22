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
		r.Claims = slices.Clone(r.Claims)
		for i := range r.Claims {
			if r.Claims[i].State != "ready" {
				r.Claims[i].Kind = AcquireWorks
			}
		}
		return Acquire(r)
	}},
	{"ignoreActing", func(r AcquireRequest) AcquireDecision {
		r.Starts = slices.Clone(r.Starts)
		for i := range r.Starts {
			if r.Starts[i].Kind == AcquireManages {
				r.Starts[i].Kind = AcquireWorks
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
		if _, stale := staleAcknowledgement(r); stale {
			return Acquire(r)
		}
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
	{"liveIgnored", func(r AcquireRequest) AcquireDecision {
		r.Claims = slices.Clone(r.Claims)
		for i := range r.Claims {
			r.Claims[i].Live = true
		}
		return Acquire(r)
	}},
	{"staleIgnored", func(r AcquireRequest) AcquireDecision {
		r.Acknowledgements = slices.DeleteFunc(slices.Clone(r.Acknowledgements), func(a AcquireAcknowledgement) bool {
			return a.Operation == r.Operation && a.Revision != r.Revision
		})
		return Acquire(r)
	}},
	{"parentIgnored", func(r AcquireRequest) AcquireDecision {
		if d := Acquire(r); d.Outcome != AcquireParentRequired {
			return d
		}
		return AcquireDecision{Outcome: AcquireTake}
	}},
}

var acknowledgementPlants = []struct {
	name string
	rule func(AcquireRequest, string, uint64) AcknowledgeOutcome
}{
	{"ackIgnoreStaleRevision", func(r AcquireRequest, session string, _ uint64) AcknowledgeOutcome {
		return AcknowledgeTakeover(r, session, r.Revision)
	}},
	{"ackAllowEmptySession", func(r AcquireRequest, session string, revision uint64) AcknowledgeOutcome {
		if revision == r.Revision && session == "" && slices.ContainsFunc(r.Claims, func(c AcquireClaim) bool {
			return c.Kind == AcquireManages && !c.Unstarted && c.Live && c.Session == session
		}) {
			return AcknowledgeRecord
		}
		return AcknowledgeTakeover(r, session, revision)
	}},
	{"ackIgnoreManager", func(r AcquireRequest, session string, revision uint64) AcknowledgeOutcome {
		if revision == r.Revision && session != "" {
			return AcknowledgeRecord
		}
		return AcknowledgeTakeover(r, session, revision)
	}},
	{"ackRejectRecord", func(r AcquireRequest, session string, revision uint64) AcknowledgeOutcome {
		if outcome := AcknowledgeTakeover(r, session, revision); outcome != AcknowledgeRecord {
			return outcome
		}
		return AcknowledgeNotManager
	}},
}

// startUnselected is TakenInMayStart with its check dropped, the plant of the same name in
// Cores/Workflow/Faults/Acquire.lean: a taken-in issue starts before a plan is selected for it.
func startUnselected(bool, bool) bool { return true }

// Acquire, AcknowledgeTakeover and TakenInMayStart agree with their Lean copy in Cores/Workflow/Acquire.lean.
// The comparison covers the take-in and takeover table, a finite domain, seeded random requests,
// the three acknowledgement outcomes, and TakenInMayStart's four inputs. Each plant must differ from the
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
	compare := func(where string, r AcquireRequest) AcquireDecision {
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
		return lean
	}
	for _, row := range acquireRows() {
		compare("row "+row.name, row.request())
	}
	// The Go table covers every acknowledgement field except Issue. Check that mismatch too.
	wrongIssue := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Operation: acquireOperation,
		Parent: acquireTree, Revision: 3, Claims: []AcquireClaim{{Kind: AcquireManages, Session: "ses-b", Live: true}}}
	ack := acquireAck(wrongIssue, "ses-b")
	ack.Issue = "ACME-9"
	wrongIssue.Acknowledgements = []AcquireAcknowledgement{ack}
	if got := Acquire(wrongIssue).Outcome; got != AcquireUnacknowledged {
		differ("an acknowledgement of another issue: Go %s, want %s", got, AcquireUnacknowledged)
	}
	compare("an acknowledgement of another issue is no acknowledgement", wrongIssue)
	fmt.Printf("compared %d acquisition table rows and one additional issue-mismatch case\n", cases-1)
	oldReceipt := acquireAck(wrongIssue, "ses-b")
	oldReceipt.Revision--
	otherSession := acquireAck(wrongIssue, "other")
	wrongRevision := wrongIssue
	wrongRevision.Acknowledgements = []AcquireAcknowledgement{oldReceipt}
	compare("an old acknowledgement with no current receipt is stale", wrongRevision)
	wrongRevision.Acknowledgements = append(wrongRevision.Acknowledgements, otherSession)
	compare("a current receipt for a different session does not authorize the manager", wrongRevision)
	children := AcquireRequest{Tree: acquireTree, Children: []string{"ACME-3"}}
	for _, row := range []struct {
		name string
		req  AcquireRequest
		want AcquireDecision
	}{
		{"open children before any work", children, AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3"}},
		{"open children with a started worker", AcquireRequest{
			Tree: children.Tree, Children: children.Children, Claims: []AcquireClaim{{Kind: AcquireWorks}},
		}, AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3", ExistingWork: true}},
		{"open children with an acting worker start", AcquireRequest{
			Tree: children.Tree, Children: children.Children, Starts: []AcquireStart{{Kind: AcquireWorks, Acting: true}},
		}, AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3", ExistingWork: true}},
		{"takeover with a started worker", AcquireRequest{
			Tree: children.Tree, Children: children.Children, Claims: []AcquireClaim{{Kind: AcquireWorks}}, IncludeChildren: true,
		}, AcquireDecision{Outcome: AcquireTakeOver}},
	} {
		if got := compare(row.name, row.req); got != row.want {
			differ("%s: Lean %+v, want %+v", row.name, got, row.want)
		}
	}
	forEachAcquireRequest(func(r AcquireRequest) { compare("domain", r) })
	ackCaught := make([]int, len(acknowledgementPlants))
	compareAcknowledgement := func(where string, r AcquireRequest, session string, revision uint64) AcknowledgeOutcome {
		cases++
		lean := acknowledgeTakeoverWithLean(t, r, session, revision)
		goOutcome := AcknowledgeTakeover(r, session, revision)
		if lean != goOutcome {
			differ("AcknowledgeTakeover %s: Go %q, Lean %q", where, goOutcome, lean)
		}
		for i, p := range acknowledgementPlants {
			if got := p.rule(r, session, revision); got != lean {
				ackCaught[i]++
				if ackCaught[i] == 1 {
					fmt.Printf("plant %s, %s: Go %q, Lean %q, plant %q\n", p.name, where, goOutcome, lean, got)
				}
				if planted {
					differ("plant %s, %s: plant %q, Lean %q", p.name, where, got, lean)
				}
			}
		}
		return goOutcome
	}
	manager := AcquireClaim{Kind: AcquireManages, Session: "live", Live: true}
	failed, unstarted, worker, empty := manager, manager, manager, manager
	failed.Session, failed.Live = "failed", false
	unstarted.Session, unstarted.Unstarted = "queued", true
	worker.Session, worker.Kind = "worker", AcquireWorks
	empty.Session = ""
	eligibility := AcquireRequest{Revision: 1 << 63, Claims: []AcquireClaim{manager, failed, unstarted, worker, empty}}
	ackRows := []struct {
		name, session string
		revision      uint64
		want          AcknowledgeOutcome
	}{
		{"stale manager", "live", eligibility.Revision - 1, "stale"},
		{"stale unknown session", "other", eligibility.Revision - 1, "stale"},
		{"stale empty session", "", eligibility.Revision - 1, "stale"},
		{"current live manager", "live", eligibility.Revision, "record"},
		{"current failed manager", "failed", eligibility.Revision, "not_manager"},
		{"current unstarted manager", "queued", eligibility.Revision, "not_manager"},
		{"current worker", "worker", eligibility.Revision, "not_manager"},
		{"current unknown session", "other", eligibility.Revision, "not_manager"},
		{"current empty session", "", eligibility.Revision, "not_manager"},
	}
	for _, row := range ackRows {
		if got := compareAcknowledgement(row.name, eligibility, row.session, row.revision); got != row.want {
			differ("AcknowledgeTakeover %s: Go %q, want %q", row.name, got, row.want)
		}
	}
	for seed := range uint64(acquireSeeds) {
		r := randomAcquireRequest(rand.New(rand.NewPCG(seed, 0)))
		where := fmt.Sprintf("seed %d", seed)
		compare(where, r)
		session := "unknown"
		if len(r.Claims) != 0 {
			session = r.Claims[seed%uint64(len(r.Claims))].Session
		}
		revision := r.Revision
		if seed%2 != 0 {
			revision ^= 1
		}
		compareAcknowledgement(where, r, session, revision)
	}
	fmt.Printf("compared %d acquisition random requests and %d acknowledgement inputs\n", acquireSeeds, acquireSeeds+len(ackRows))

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
	for i, p := range acknowledgementPlants {
		if ackCaught[i] == 0 {
			t.Errorf("the plant %s agrees with the copy on every input, so the comparison cannot catch it", p.name)
		}
	}
	if unselectedCaught == 0 {
		t.Error("the plant startUnselected agrees with the copy on every input, so the comparison cannot catch it")
	}
}

func writeAcquireRequest(w *leancodec.Writer, r AcquireRequest) {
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
		w.Bool(c.Live)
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
}

// acquireWithLean is the copy's decision of r: type number 0 of Cores.Workflow.Acquire.Link.
func acquireWithLean(t *testing.T, r AcquireRequest) AcquireDecision {
	t.Helper()
	var w leancodec.Writer
	writeAcquireRequest(&w, r)
	b, err := acquirelean.Copy.RoundTrip(0, w.Bytes())
	if err != nil {
		t.Fatalf("the copy's decision of %+v: %v", r, err)
	}
	rd := leancodec.NewReader(b)
	outcome := AcquireOutcome(rd.String())
	holder := rd.String()
	existingWork := rd.Bool()
	if err := rd.Done(); err != nil {
		t.Fatalf("read the copy's decision of %+v: %v", r, err)
	}
	return AcquireDecision{Outcome: outcome, Holder: holder, ExistingWork: existingWork}
}

// acknowledgeTakeoverWithLean checks a request, session and revision: type number 2 of Cores.Workflow.Acquire.Link.
func acknowledgeTakeoverWithLean(t *testing.T, r AcquireRequest, session string, revision uint64) AcknowledgeOutcome {
	t.Helper()
	var w leancodec.Writer
	writeAcquireRequest(&w, r)
	w.String(session)
	w.Int64(int64(revision))
	b, err := acquirelean.Copy.RoundTrip(2, w.Bytes())
	if err != nil {
		t.Fatalf("the copy's AcknowledgeTakeover(%+v, %q, %d): %v", r, session, revision, err)
	}
	rd := leancodec.NewReader(b)
	outcome := AcknowledgeOutcome(rd.String())
	if err := rd.Done(); err != nil {
		t.Fatalf("read the copy's AcknowledgeTakeover(%+v, %q, %d): %v", r, session, revision, err)
	}
	return outcome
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
// lists. It also crosses those lists with missing or named parents, and acknowledgements for the
// current or another revision, operation or session.
func forEachAcquireRequest(f func(AcquireRequest)) {
	claims := []AcquireClaim{
		{Kind: AcquireManages, Session: "ses-b", State: "ready", Live: true},
		{Kind: AcquireManages, Session: "ses-c", State: "idle", Live: true},
		{Kind: AcquireManages, State: "ready", Live: true},
		{Kind: AcquireManages, Session: "ses-b", State: "failed"},
		{Kind: AcquireManages, Unstarted: true, Live: true},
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
											Claims: cs, Starts: ss, Parent: acquireTree})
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
			for _, parent := range []string{"", "ACME-6"} {
				r := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Operation: acquireOperation,
					Parent: parent, Revision: ^uint64(0), Claims: cs, Starts: ss}
				b, c, empty := acquireAck(r, "ses-b"), acquireAck(r, "ses-c"), acquireAck(r, "")
				first, last, unrelated := b, c, b
				first.Revision, last.Revision = 0, r.Revision-1
				unrelated.Operation, unrelated.Revision = "another", 5
				for _, acks := range [][]AcquireAcknowledgement{
					nil, {b}, {c}, {empty}, {empty, c, b}, {first}, {first, last, unrelated},
					{first, b, last}, {b, last}, {unrelated},
				} {
					r.Acknowledgements = acks
					f(r)
				}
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
			State: word(), Unstarted: rng.IntN(4) != 0, Live: rng.IntN(2) == 0, Kind: kind()})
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
