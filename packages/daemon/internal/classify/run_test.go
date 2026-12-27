package classify

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type runFact struct {
	head       string
	before     string
	sender     string
	at         time.Time
	late       bool
	made       int
	settlement *SettlementCandidate
	reopen     string
	push       *record.ClassifiedPush
}

func (f runFact) String() string {
	switch {
	case f.head != "" && f.late:
		return fmt.Sprintf("late %s>%s by %s", f.before, f.head, f.sender)
	case f.head != "":
		return fmt.Sprintf("head %s>%s by %s", f.before, f.head, f.sender)
	case f.settlement != nil:
		runs := make([]string, 0, len(f.settlement.CheckRuns))
		for _, run := range f.settlement.CheckRuns {
			runs = append(runs, fmt.Sprintf("%s=%d", run.Name, run.ID))
		}
		return fmt.Sprintf("settle %s g%d %v %v", f.settlement.Head, f.settlement.Generation, runs, f.settlement.Failing)
	case f.reopen != "":
		return "reopen " + f.reopen
	default:
		return "push " + f.push.Before + ".." + f.push.SHA
	}
}

func (f runFact) apply(pr record.PullRequest) record.PullRequest {
	switch {
	case f.head != "" && f.late:
		pr = NameMove(pr, record.Named{Before: f.before, SHA: f.head, Sender: f.sender, At: f.at})
		pr.HeadUpdatedAt = LatestClock(pr.HeadUpdatedAt, f.at)
		return pr
	case f.head != "":
		pr = AdvancePullRequestHead(pr, Arrival{Before: f.before, Sender: f.sender, At: f.at}, f.head)
		pr.HeadUpdatedAt = LatestClock(pr.HeadUpdatedAt, f.at)
		return pr
	case f.settlement != nil:
		pr, _ = ApplyCheckSettlement(pr, *f.settlement)
		return pr
	case f.reopen != "":
		return Reopen(pr, f.reopen)
	default:
		return ApplyPush(pr, *f.push)
	}
}

func stored(t *testing.T, pr record.PullRequest) record.PullRequest {
	t.Helper()
	pr.Failing, pr.Cancelled = append([]string{}, pr.Failing...), append([]string{}, pr.Cancelled...)
	pr.Statuses = readEach(pr.Statuses, readStatus)
	pr.Report = readReport(pr.Report)
	pr.Pushes = append([]record.ClassifiedPush{}, pr.Pushes...)
	pr.Moves = readEach(pr.Moves, readMove)
	pr.SettledHeads = storedSettled(pr.SettledHeads)
	if pr.Run != nil {
		run := readRun(*pr.Run)
		run.Settled = storedSettled(pr.Run.Settled)
		pr.Run = &run
	}
	return pr
}

func storedSettled(settled []record.Settlement) []record.Settlement {
	if len(settled) == 0 {
		return nil
	}
	read := make([]record.Settlement, len(settled))
	for i, entry := range settled {
		entry.CheckRuns, entry.Failing, entry.Cancelled = clone(entry.CheckRuns), clone(entry.Failing), clone(entry.Cancelled)
		entry.Statuses = readListed(entry.Statuses, readStatus)
		entry.Report = readReport(entry.Report)
		read[i] = entry
	}
	return read
}

func readEach[T any](list []T, read func(T) T) []T {
	each := make([]T, len(list))
	for i, v := range list {
		each[i] = read(v)
	}
	return each
}

func readListed[T any](list []T, read func(T) T) []T {
	if list == nil {
		return nil
	}
	return readEach(list, read)
}

func readOmitted[T any](list []T, read func(T) T) []T {
	if len(list) == 0 {
		return nil
	}
	return readEach(list, read)
}

func itself[T any](v T) T { return v }

func readTime(at time.Time) time.Time {
	if at.Location() == time.UTC {
		return at
	}
	read, err := time.Parse(time.RFC3339Nano, at.Format(time.RFC3339Nano))
	if err != nil {
		panic(fmt.Sprintf("the store cannot write %v: %v", at, err))
	}
	return read
}

func readStatus(s record.CommitStatus) record.CommitStatus {
	s.CreatedAt = readTime(s.CreatedAt)
	return s
}

func readMove(m record.Move) record.Move {
	m.Repeats = readOmitted(m.Repeats, itself[record.ClassifiedPush])
	return m
}

func readNamed(n record.Named) record.Named {
	n.At = readTime(n.At)
	return n
}

func readReport(report *record.CheckRunReport) *record.CheckRunReport {
	if report == nil {
		return nil
	}
	read := *report
	read.Details, read.Hidden = readOmitted(read.Details, itself[record.CheckRunDetail]), readOmitted(read.Hidden, itself[record.CheckRunDetail])
	read.Superseded = readOmitted(read.Superseded, itself[int64])
	read.NamedOnly = readOmitted(read.NamedOnly, itself[record.NamedOutcome])
	return &read
}

func readSettlement(s record.Settlement) record.Settlement {
	s.CheckRuns, s.Failing, s.Cancelled = readListed(s.CheckRuns, itself[record.AttemptRun]), readListed(s.Failing, itself[string]), readListed(s.Cancelled, itself[string])
	s.Concluded, s.Statuses = readOmitted(s.Concluded, itself[record.AttemptRun]), readOmitted(s.Statuses, readStatus)
	s.Report = readReport(s.Report)
	return s
}

func readStep(s record.RunStep) record.RunStep {
	s.SyncedAt = readTime(s.SyncedAt)
	if s.Settlement != nil {
		settlement := readSettlement(*s.Settlement)
		s.Settlement = &settlement
	}
	return s
}

func readJudgement(j record.Judgement) record.Judgement {
	j.Failing, j.Cancelled, j.CheckRuns = readListed(j.Failing, itself[string]), readListed(j.Cancelled, itself[string]), readListed(j.CheckRuns, itself[record.AttemptRun])
	j.Statuses, j.Moves = readOmitted(j.Statuses, readStatus), readOmitted(j.Moves, readMove)
	j.Report = readReport(j.Report)
	if j.ReviewsRequested != nil {
		requested := *j.ReviewsRequested
		j.ReviewsRequested = &requested
	}
	j.NullMergeableSince, j.EvidenceReadAt, j.StateReadAt = readTime(j.NullMergeableSince), readTime(j.EvidenceReadAt), readTime(j.StateReadAt)
	return j
}

func readRun(run record.HeadRun) record.HeadRun {
	run.Anchor = readJudgement(run.Anchor)
	run.Pushes, run.Names = readListed(run.Pushes, itself[record.ClassifiedPush]), readOmitted(run.Names, readNamed)
	run.Since, run.Settled, run.Steps = readTime(run.Since), nil, readListed(run.Steps, readStep)
	return run
}

func TestStoredReadsBackWhatTheStoresJSONReadsBack(t *testing.T) {
	t.Parallel()
	for _, sizes := range [][2]int{{-1, -1}, {0, 0}, {1, 0}, {2, 2}} {
		var statuses []record.CommitStatus
		var moves []record.Move
		var run record.HeadRun
		n := 0
		for _, v := range []any{&statuses, &moves, &run} {
			fill(t, reflect.ValueOf(v).Elem(), sizes, false, &n)
		}
		for _, c := range []struct {
			what      string
			got, want any
		}{
			{"commit statuses", readEach(statuses, readStatus), throughJSON(t, append([]record.CommitStatus{}, statuses...))},
			{"moves", readEach(moves, readMove), throughJSON(t, append([]record.Move{}, moves...))},
			{"head run", readRun(run), throughJSON(t, run)},
		} {
			if !reflect.DeepEqual(c.got, c.want) {
				t.Errorf("lists of %d, and of %d in a list's items: the %s read back as\n %+v\nwhere the store's JSON gives\n %+v",
					sizes[0], sizes[1], c.what, c.got, c.want)
			}
		}
	}
}

func throughJSON[T any](t *testing.T, v T) T {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var read T
	if err := json.Unmarshal(encoded, &read); err != nil {
		t.Fatal(err)
	}
	return read
}

func fill(t *testing.T, v reflect.Value, sizes [2]int, inList bool, n *int) {
	t.Helper()
	*n++
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), sizes, inList, n)
		return
	}
	if v.Kind() == reflect.Struct && v.Type() != reflect.TypeFor[time.Time]() {
		for i := range v.NumField() {
			if !v.Type().Field(i).IsExported() {
				t.Fatalf("fill cannot set %s.%s, which is unexported", v.Type(), v.Type().Field(i).Name)
			}
			fill(t, v.Field(i), sizes, inList, n)
		}
		return
	}
	if sizes[0] < 0 {
		return
	}
	switch v.Kind() {
	case reflect.Slice:
		size := sizes[0]
		if inList {
			size = sizes[1]
		}
		v.Set(reflect.MakeSlice(v.Type(), size, size))
		for i := range size {
			fill(t, v.Index(i), sizes, true, n)
		}
	case reflect.String:
		v.SetString(fmt.Sprint("v", *n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Struct:
		at := time.Now().Add(time.Duration(*n))
		if *n%2 == 0 {
			at = time.Date(2026, 10, 1, 0, 0, *n, *n, time.UTC)
		}
		v.Set(reflect.ValueOf(at))
	default:
		t.Fatalf("fill has no value for a %s", v.Type())
	}
}

func sameSettled(a, b []record.Settlement) bool {
	return slices.EqualFunc(a, b, func(x, y record.Settlement) bool { return sameSettlement(x, y) && same(x.CheckRuns, y.CheckRuns) })
}

func settles(head string, id int64, failing ...string) runFact {
	return runFact{settlement: &SettlementCandidate{Head: head, CheckRuns: []record.AttemptRun{{Name: "ci", ID: id}}, Generation: id,
		Snapshot: fmt.Sprintf("%s-%d", head, id), Failing: append([]string{}, failing...)}}
}

func ran(name string, id int64) record.AttemptRun { return record.AttemptRun{Name: name, ID: id} }

func reports(head string, generation int64, runs []record.AttemptRun, failing ...string) runFact {
	return runFact{settlement: &SettlementCandidate{Head: head, CheckRuns: clone(runs), Generation: generation,
		Snapshot: fmt.Sprintf("%s-%d-%v-%v", head, generation, reportedRuns(runs), failing), Failing: append([]string{}, failing...)}}
}

type reportedRun struct {
	Name             string
	ID               int64
	Head             string
	Conclusion       record.RunConclusion
	GitHubConclusion string
}

func reportedRuns(runs []record.AttemptRun) []reportedRun {
	reported := make([]reportedRun, len(runs))
	for i, run := range runs {
		reported[i] = reportedRun{Name: run.Name, ID: run.ID, Head: run.Head, Conclusion: run.Conclusion, GitHubConclusion: run.GitHubConclusion}
	}
	return reported
}

func arrives(head string) runFact { return runFact{head: head} }

func arrivesFrom(before, head string) runFact { return runFact{head: head, before: before} }

func pushed(p record.ClassifiedPush) runFact { return runFact{push: &p} }

func interleavings(facts []runFact, pushes []record.ClassifiedPush) [][]runFact {
	var all [][]runFact
	for _, order := range pushOrders(pushes) {
		var place func(done []runFact, f, p int)
		place = func(done []runFact, f, p int) {
			if f == len(facts) && p == len(order) {
				all = append(all, append([]runFact{}, done...))
				return
			}
			if f < len(facts) {
				place(append(done, facts[f]), f+1, p)
			}
			if p < len(order) {
				place(append(done, pushed(order[p])), f, p+1)
			}
		}
		place(nil, 0, 0)
	}
	return all
}

func TestEveryOrderOfThePushesGivesTheJudgementOfThePushesFirst(t *testing.T) {
	shapes := []struct {
		name   string
		pushes []record.ClassifiedPush
	}{
		{"red tests, then red tests", []record.ClassifiedPush{{SHA: "h3", Before: "h2", ByReviewApp: true}, {SHA: "h4", Before: "h3", ByReviewApp: true}}},
		{"code, then red tests", []record.ClassifiedPush{{SHA: "h3", Before: "h2"}, {SHA: "h4", Before: "h3", ByReviewApp: true}}},
		{"code, then code", []record.ClassifiedPush{{SHA: "h3", Before: "h2"}, {SHA: "h4", Before: "h3"}}},
		{"red tests, then code", []record.ClassifiedPush{{SHA: "h3", Before: "h2", ByReviewApp: true}, {SHA: "h4", Before: "h3"}}},
		{"red tests past an unrecorded h3", []record.ClassifiedPush{{SHA: "h3", Before: "h2", ByReviewApp: true}, {SHA: "h4", Before: "h3", ByReviewApp: true}}},
		{"code, then red tests past an unrecorded h3", []record.ClassifiedPush{{SHA: "h3", Before: "h2"}, {SHA: "h4", Before: "h3", ByReviewApp: true}}},
	}
	sequences := []struct {
		name  string
		facts []runFact
	}{
		{"h3, h4", []runFact{arrives("h3"), arrives("h4")}},
		{"h3 red, h4", []runFact{arrives("h3"), settles("h3", 2, "ci"), arrives("h4")}},
		{"h3 green, h4", []runFact{arrives("h3"), settles("h3", 2), arrives("h4")}},
		{"h3, h4 red", []runFact{arrives("h3"), arrives("h4"), settles("h4", 3, "ci")}},
		{"h3 red, h4 red", []runFact{arrives("h3"), settles("h3", 2, "ci"), arrives("h4"), settles("h4", 3, "ci")}},
		{"h3, reopened at h4, h4 red", []runFact{arrives("h3"), {reopen: "h4"}, settles("h4", 3, "ci")}},
		{"h4 past h3, h4 red", []runFact{arrives("h4"), settles("h4", 3, "ci")}},
		{"h3, h4 red, renumbered, h4 red again", []runFact{arrives("h3"), arrives("h4"), reports("h4", 5, []record.AttemptRun{ran("ci", 7)}, "ci"),
			reports("h4", 3, []record.AttemptRun{ran("ci", 7), ran("lint", 9)}), reports("h4", 5, []record.AttemptRun{ran("ci", 7)}, "ci")}},
		{"h3, reopened at h4, renumbered, h4 green again", []runFact{arrives("h3"), {reopen: "h4"}, reports("h4", 5, []record.AttemptRun{ran("ci", 7)}),
			reports("h4", 3, []record.AttemptRun{ran("ci", 7), ran("lint", 9)}, "lint"), reports("h4", 5, []record.AttemptRun{ran("ci", 7)})}},
		{"h3 red twice over, h4 renumbered, h3 again", []runFact{arrives("h3"), reports("h3", 2, []record.AttemptRun{ran("ci", 11), ran("lint", 4)}, "lint"),
			arrives("h4"), reports("h4", 1, []record.AttemptRun{ran("ci", 12), ran("lint", 4)}), reports("h3", 2, []record.AttemptRun{ran("ci", 11), ran("lint", 4)}, "lint")}},
		{"h3, h4 red, a rerun, h4 red again", []runFact{arrives("h3"), arrives("h4"), reports("h4", 4, []record.AttemptRun{ran("ci", 12), ran("lint", 5)}, "lint"),
			reports("h4", 2, []record.AttemptRun{ran("lint", 6)}), reports("h4", 4, []record.AttemptRun{ran("ci", 12), ran("lint", 5)}, "lint")}},
		{"h4 past h3, h4 red, renumbered, h4 red again", []runFact{arrives("h4"), reports("h4", 5, []record.AttemptRun{ran("ci", 7)}, "ci"),
			reports("h4", 3, []record.AttemptRun{ran("ci", 7), ran("lint", 9)}), reports("h4", 5, []record.AttemptRun{ran("ci", 7)}, "ci")}},
	}
	for _, shape := range shapes {
		for _, sequence := range sequences {
			if strings.Contains(shape.name, "unrecorded") != strings.HasPrefix(sequence.name, "h4 past") {
				continue
			}
			t.Run(fmt.Sprintf("%s; %s", shape.name, sequence.name), func(t *testing.T) {
				red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
					CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
				want := red
				for _, p := range shape.pushes {
					want = stored(t, ApplyPush(want, p))
				}
				for _, fact := range sequence.facts {
					want = stored(t, fact.apply(want))
				}
				for _, order := range interleavings(sequence.facts, shape.pushes) {
					got := red
					for _, fact := range order {
						got = stored(t, fact.apply(got))
					}
					if got.Run != nil {
						t.Errorf("%v: the head run is open after every push arrived: %+v", order, got.Run)
					}
					if JudgementChanged(want, got) || !sameSettled(want.SettledHeads, got.SettledHeads) {
						t.Errorf("%v: %+v; pushes first: %+v; settled heads %+v, pushes first %+v", order, judgementOf(got),
							judgementOf(want), got.SettledHeads, want.SettledHeads)
					}
				}
			})
		}
	}
}

func TestAPushForAHeadNotYetArrivedChangesNoJudgement(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	prior := stored(t, AdvancePullRequestHead(red, Arrival{}, "h3"))
	prior = stored(t, settles("h3", 2, "ci").apply(prior))
	if prior.Run == nil || prior.CheckedHead != "h3" || len(prior.Failing) != 1 {
		t.Fatalf("h3's settlement before its push = %+v, want its run open and the settlement standing for h3", prior)
	}
	after := ApplyPush(prior, record.ClassifiedPush{SHA: "h4", Before: "h3"})
	if JudgementChanged(prior, after) {
		t.Fatalf("a push for h4, not arrived, changed the judgement: before %+v, after %+v", judgementOf(prior), judgementOf(after))
	}
}

func tenChecks(head int) []record.AttemptRun {
	runs := make([]record.AttemptRun, 10)
	for i := range runs {
		runs[i] = record.AttemptRun{Name: fmt.Sprintf("check-%d", i), ID: int64(head*10 + i)}
	}
	return runs
}

func sha(i int) string { return fmt.Sprintf("%040x", i) }

func TestAHeadRunStaysBounded(t *testing.T) {
	encoded := func(v any) int {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return len(b)
	}
	for _, tc := range []struct {
		name                string
		lost                int
		pushFirst           bool
		maxSteps, maxPushes int
	}{
		{"every push three heads late", -1, false, 8, 4},
		{"the fifth push lost", 5, false, maxRunSteps, maxRunSteps},
		{"every push before its head", -1, true, 8, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := record.PullRequest{HeadSHA: sha(0), CheckedHead: sha(0), Failing: []string{"check-0"}, CheckRuns: tenChecks(0)}
			largestRun, largestMoves, largestRow := 0, 0, 0
			for i := 1; i <= 200; i++ {
				if tc.pushFirst {
					pr = ApplyPush(pr, record.ClassifiedPush{SHA: sha(i), Before: sha(i - 1), ByReviewApp: i%2 == 0})
				}
				pr = AdvancePullRequestHead(pr, Arrival{}, sha(i))
				settlement := SettlementCandidate{Head: sha(i), CheckRuns: tenChecks(i), Generation: int64(i + 1),
					Snapshot: fmt.Sprintf("s%d", i), Failing: []string{"check-0"}}
				pr, _ = ApplyCheckSettlement(pr, settlement)
				steps := 0
				if pr.Run != nil {
					steps = len(pr.Run.Steps)
				}
				if pr, _ = ApplyCheckSettlement(pr, settlement); pr.Run != nil && len(pr.Run.Steps) != steps {
					t.Fatalf("after %d heads the redelivered settlement took a step: %d steps, want %d", i, len(pr.Run.Steps), steps)
				}
				if late := i - 3; !tc.pushFirst && late >= 1 && late != tc.lost {
					pr = ApplyPush(pr, record.ClassifiedPush{SHA: sha(late), Before: sha(late - 1), ByReviewApp: late%2 == 0})
				}
				if pr.Run != nil {
					largestRun = max(largestRun, encoded(pr.Run))
					if len(pr.Run.Steps) > tc.maxSteps || len(pr.Run.Pushes) > tc.maxPushes {
						t.Fatalf("after %d heads the head run holds %d steps and %d pushes, want at most %d and %d",
							i, len(pr.Run.Steps), len(pr.Run.Pushes), tc.maxSteps, tc.maxPushes)
					}
				}
				distinct := map[[2]string]bool{}
				for _, m := range pr.Moves {
					distinct[[2]string{m.Before, m.SHA}] = true
				}
				if len(pr.Moves) > maxMoves || len(distinct) != len(pr.Moves) || len(distinct) != min(i, maxMoves) {
					t.Fatalf("after %d heads the record holds %d moves, %d distinct, want %d, each once", i, len(pr.Moves), len(distinct), min(i, maxMoves))
				}
				largestMoves = max(largestMoves, encoded(pr.Moves))
				largestRow = max(largestRow, encoded(pr.Run)+encoded(pr.Moves)+encoded(pr.Pushes))
			}
			t.Logf("largest stored head run: %d bytes; largest stored moves: %d bytes; largest run, moves and pushes together: %d bytes; pushes kept at the end: %d (%d bytes)",
				largestRun, largestMoves, largestRow, len(pr.Pushes), encoded(pr.Pushes))
		})
	}
}

func TestARunOneLostPushOpenedClosesAtItsBound(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	first, back := record.ClassifiedPush{SHA: "h1", Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: "h1"}
	for _, tc := range []struct {
		name  string
		facts []runFact
	}{
		{"h1's push lost", []runFact{arrivesFrom("h0", "h1")}},
		{"the push of h1 made again lost", []runFact{pushed(first), arrivesFrom("h0", "h1"), pushed(back), arrivesFrom("h1", "h0"), arrivesFrom("h0", "h1")}},
	} {
		for _, settled := range []bool{false, true} {
			pr := red
			for _, f := range tc.facts {
				pr = stored(t, deliver(f, pr))
			}
			if pr.Run == nil {
				t.Fatalf("%s: no head run waits for h1", tc.name)
			}
			want := maxRunSteps
			if settled {
				want = maxRunSteps / 2
			}
			prev, closedAt, reopened := "h1", 0, 0
			for i := 1; i <= 2*maxRunSteps; i++ {
				head := fmt.Sprintf("n%d", i)
				pr = stored(t, deliver(pushed(record.ClassifiedPush{SHA: head, Before: prev}), pr))
				pr = stored(t, deliver(arrivesFrom(prev, head), pr))
				if settled {
					pr = stored(t, deliver(settles(head, int64(i+1), "ci"), pr))
				}
				prev = head
				switch {
				case pr.Run == nil && closedAt == 0:
					closedAt = i
				case pr.Run != nil && closedAt != 0 && reopened == 0:
					reopened = i
				}
			}
			if closedAt != want || reopened != 0 {
				got := fmt.Sprintf("never closed in %d heads", 2*maxRunSteps)
				if closedAt != 0 {
					got = fmt.Sprintf("closed after n%d", closedAt)
				}
				if reopened != 0 {
					got += fmt.Sprintf(", opened again after n%d", reopened)
				}
				if pr.Run != nil {
					got += fmt.Sprintf(", %d steps open at the end", len(pr.Run.Steps))
				}
				t.Errorf("%s, settled %v: the run %s, want it closed after n%d and never again", tc.name, settled, got, want)
			}
		}
	}
}

func TestARedeliveryThatChangesNothingAfterAHeadTakesNoStep(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	p3, p4 := record.ClassifiedPush{SHA: "h3", Before: "h2"}, record.ClassifiedPush{SHA: "h4", Before: "h3"}
	h3red := settles("h3", 2, "ci")
	want := delivered(t, red, pushed(p3), pushed(p4), arrives("h3"), h3red, arrives("h4"), h3red)
	got := delivered(t, red, arrives("h3"), h3red, arrives("h4"))
	if got.Run == nil {
		t.Fatal("no head run is open after h3 and h4 arrived before their pushes: the case needs one")
	}
	after, changed := ApplyCheckSettlement(got, *h3red.settlement)
	if changed || !reflect.DeepEqual(stored(t, after), got) {
		t.Fatalf("h3's settlement delivered again at h4: changed %t, run steps %d, want nothing changed from %d steps",
			changed, runSteps(after), runSteps(got))
	}
	got = delivered(t, after, pushed(p3), pushed(p4))
	if got.Run != nil || JudgementChanged(want, got) || !sameSettled(want.SettledHeads, got.SettledHeads) {
		t.Fatalf("pushes last: %+v, run open %t; pushes first: %+v", judgementOf(got), got.Run != nil, judgementOf(want))
	}
}

func TestARedeliveryWhoseCopyTheBoundCutIsAStepOfItsOwn(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	c := reports("h1", 2, []record.AttemptRun{ran("ci", 5)}, "ci")
	copied := func(pr record.PullRequest) bool {
		return pr.Run != nil && slices.ContainsFunc(pr.Run.Steps, func(s record.RunStep) bool {
			return s.Settlement != nil && sameSettlement(*s.Settlement, record.Settlement(*c.settlement))
		})
	}
	pr := delivered(t, red, arrivesFrom("h0", "h1"), c, arrivesFrom("h1", "w"))
	if !copied(pr) {
		t.Fatal("c is no step of the run h1 opened: the case needs it there")
	}
	for i, prev := 1, "w"; copied(pr); i++ {
		if i > 2*maxRunSteps {
			t.Fatalf("c is still a step after %d heads: the bound never cut it", i)
		}
		head := fmt.Sprintf("n%d", i)
		pr = delivered(t, pr, pushed(record.ClassifiedPush{SHA: head, Before: prev}), arrivesFrom(prev, head))
		prev = head
	}
	if pr.Run == nil {
		t.Fatal("the run closed when the bound cut c: w no longer waits, and the case needs it to")
	}
	steps := runSteps(pr)
	again, _ := ApplyCheckSettlement(pr, *c.settlement)
	again = stored(t, again)
	if !copied(again) || runSteps(again) != steps+1 || JudgementChanged(pr, again) {
		t.Fatalf("c delivered again once the bound cut its copy: copied %t, %d steps (want %d), judgement changed %t; want a step of its own that changes no judgement",
			copied(again), runSteps(again), steps+1, JudgementChanged(pr, again))
	}
	if once, changed := ApplyCheckSettlement(again, *c.settlement); changed || !reflect.DeepEqual(stored(t, once), again) {
		t.Fatalf("c delivered once more: changed %t, %d steps, want nothing changed from %d", changed, runSteps(once), runSteps(again))
	}
}

func runSteps(pr record.PullRequest) int {
	if pr.Run == nil {
		return 0
	}
	return len(pr.Run.Steps)
}

func TestOneHeadRecordsItsMoveOnce(t *testing.T) {
	want := []record.Move{{Before: "h0", SHA: "h1", Pushed: true}}
	push := record.ClassifiedPush{SHA: "h1", Before: "h0"}
	fresh := func() record.PullRequest {
		return record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{}}
	}
	first := AdvancePullRequestHead(ApplyPush(fresh(), push), Arrival{}, "h1")
	if !reflect.DeepEqual(first.Moves, want) {
		t.Errorf("the push before its head left moves %+v, want %+v", first.Moves, want)
	}
	late := ApplyPush(AdvancePullRequestHead(fresh(), Arrival{}, "h1"), push)
	if !reflect.DeepEqual(late.Moves, want) {
		t.Errorf("the push after its head left moves %+v, want %+v", late.Moves, want)
	}
}

func TestAMoveMadeAgainTakesItsPushWhicheverArrivesFirst(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	first, back, again := record.ClassifiedPush{SHA: "h1", Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: "h1"}, record.ClassifiedPush{SHA: "h1", Before: "h0"}
	s1, s2, s3 := settles("h1", 2, "ci"), settles("h0", 3, "ci"), settles("h1", 4, "ci")
	deliverAll := func(facts ...runFact) record.PullRequest {
		pr := red
		for _, f := range facts {
			pr = stored(t, deliver(f, pr))
		}
		return pr
	}
	want := deliverAll(pushed(first), arrivesFrom("h0", "h1"), s1, pushed(back), arrivesFrom("h1", "h0"), s2, pushed(again), arrivesFrom("h0", "h1"), s3)
	if want.Run != nil || want.CheckedHead != "h1" || len(want.Failing) != 1 {
		t.Errorf("pushes first: run open %v, checked=%q failing=%v, want no run and h1's own red settlement", want.Run != nil, want.CheckedHead, want.Failing)
	}
	for _, tc := range []struct {
		name  string
		facts []runFact
	}{
		{"every push late", []runFact{arrivesFrom("h0", "h1"), s1, pushed(first), arrivesFrom("h1", "h0"), s2, pushed(back), arrivesFrom("h0", "h1"), s3, pushed(again)}},
		{"the push made again late", []runFact{pushed(first), arrivesFrom("h0", "h1"), s1, pushed(back), arrivesFrom("h1", "h0"), s2, arrivesFrom("h0", "h1"), s3, pushed(again)}},
		{"the first push late, after the branch returned", []runFact{arrivesFrom("h0", "h1"), s1, pushed(back), arrivesFrom("h1", "h0"), s2, pushed(first), pushed(again), arrivesFrom("h0", "h1"), s3}},
	} {
		if got := deliverAll(tc.facts...); got.Run != nil || JudgementChanged(want, got) {
			t.Errorf("%s: run open %v, checked=%q failing=%v, want no run and the pushes-first checked=%q failing=%v",
				tc.name, got.Run != nil, got.CheckedHead, got.Failing, want.CheckedHead, want.Failing)
		}
	}
	if lost := deliverAll(pushed(first), arrivesFrom("h0", "h1"), s1, pushed(back), arrivesFrom("h1", "h0"), s2, arrivesFrom("h0", "h1"), s3); lost.Run == nil {
		t.Error("the push made again never delivered: the run closed, want it open waiting for that push")
	}
	if twice := deliverAll(pushed(first), arrives("h1"), s1, pushed(back), arrives("h0"), s2, pushed(first)); twice.Run != nil || CodeOnItsWay(twice) || len(twice.Pushes) != 0 {
		t.Errorf("the first push delivered twice, after the branch returned to h0: run open %v, code on its way %v, pushes %+v, want it spent by its move",
			twice.Run != nil, CodeOnItsWay(twice), twice.Pushes)
	}
	late := deliverAll(arrives("h1"), s1, pushed(back), arrives("h0"), s2, pushed(first))
	if late.Run != nil || CodeOnItsWay(late) || len(late.Pushes) != 0 {
		t.Errorf("the first push delivered after the branch returned to h0: run open %v, code on its way %v, pushes %+v, want it spent by its move",
			late.Run != nil, CodeOnItsWay(late), late.Pushes)
	}
}

func TestALateSettlementOfAHeadWhoseFenceWasResetChangesNothing(t *testing.T) {
	settlement := func(head string, id, generation int64, failing ...string) SettlementCandidate {
		return SettlementCandidate{Head: head, CheckRuns: []record.AttemptRun{{Name: "ci", ID: id}}, Generation: generation,
			Snapshot: fmt.Sprintf("%s-%d", head, generation), Failing: append([]string{}, failing...), Cancelled: []string{}}
	}
	settled, applied := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head", Failing: []string{}}, settlement("head", 5, 2))
	if !applied || len(settled.SettledHeads) != 1 || settled.SettledHeads[0].Head != "head" || len(settled.SettledHeads[0].CheckRuns) != 1 ||
		settled.SettledHeads[0].CheckRuns[0].ID != 5 {
		t.Fatalf("the first settlement of head applied %v and remembers %+v; want run 5 of ci on head", applied, settled.SettledHeads)
	}
	cleared := settled
	cleared.CheckedHead, cleared.Failing, cleared.Cancelled, cleared.CheckRuns, cleared.Statuses = "", []string{}, []string{}, []record.AttemptRun{}, []record.CommitStatus{}
	for name, reset := range map[string]record.PullRequest{"a reopen": Reopen(settled, "head"), "a new generation's clear": cleared} {
		if reset.CheckedHead == "head" || !reflect.DeepEqual(reset.SettledHeads, settled.SettledHeads) {
			t.Fatalf("after %s the fence stands at %q and the memory reads %+v; want the fence emptied and the memory kept", name, reset.CheckedHead, reset.SettledHeads)
		}
		if got, applied := ApplyCheckSettlement(reset, settlement("head", 4, 1, "ci")); applied || !reflect.DeepEqual(got, reset) {
			t.Errorf("after %s the earlier settlement of head applied %v and left %+v; want it stale, the pull request as it was", name, applied, got)
		}
		for _, again := range []SettlementCandidate{settlement("head", 5, 2), settlement("head", 6, 3)} {
			if got, applied := ApplyCheckSettlement(reset, again); !applied || got.CheckedHead != "head" {
				t.Errorf("after %s the settlement of run %d applied %v at %q; want it applied at head", name, again.CheckRuns[0].ID, applied, got.CheckedHead)
			}
		}
	}
	remembered := settled.SettledHeads
	for i := range maxSettledHeads - 1 {
		remembered = rememberSettled(remembered, record.PullRequest{CheckedHead: fmt.Sprintf("other-%d", i),
			CheckRuns: []record.AttemptRun{{Name: "ci", ID: int64(10 + i), Head: fmt.Sprintf("other-%d", i)}}})
	}
	late := func(remembered []record.Settlement) bool {
		_, applied := ApplyCheckSettlement(record.PullRequest{HeadSHA: "head", Failing: []string{}, SettledHeads: remembered}, settlement("head", 4, 1))
		return applied
	}
	if late(remembered) {
		t.Fatalf("with %d heads remembered head's memory is gone; want it kept", maxSettledHeads)
	}
	remembered = rememberSettled(remembered, record.PullRequest{CheckedHead: "one-more", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 99, Head: "one-more"}}})
	if !late(remembered) {
		t.Fatalf("with one more head than %d remembered head's memory still fences; want the oldest head gone", maxSettledHeads)
	}
}

func TestASettlementStepIsFencedOnlyByWhatWasSettledBeforeIt(t *testing.T) {
	settlements := []SettlementCandidate{
		{Head: "h1", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 9}}, Generation: 1, Snapshot: "h1-1", Failing: []string{}, Cancelled: []string{},
			Statuses: []record.CommitStatus{statusOf("deploy", record.CommitStatusFailure, 2)}},
		{Head: "h1", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 10}}, Generation: 2, Snapshot: "h1-2", Failing: []string{}, Cancelled: []string{}},
		{Head: "h1", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 10}, {Name: "lint", ID: 3}}, Generation: 3, Snapshot: "h1-3", Failing: []string{},
			Cancelled: []string{}},
	}
	start := record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{}, Cancelled: []string{}, Generation: 1, Snapshot: "h0-1",
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 8, Head: "h0", Conclusion: record.RunSucceeded}}}
	push := record.ClassifiedPush{SHA: "h1", Before: "h0"}
	settleEach := func(pr record.PullRequest, candidates ...SettlementCandidate) record.PullRequest {
		for _, candidate := range candidates {
			pr, _ = ApplyCheckSettlement(pr, candidate)
			pr = stored(t, pr)
		}
		return pr
	}
	want := settleEach(stored(t, AdvancePullRequestHead(stored(t, ApplyPush(start, push)), Arrival{}, "h1")), settlements...)
	keptFailure := []record.CommitStatus{keptStatus("deploy", record.CommitStatusFailure, 2, "h1")}
	if want.Run != nil || want.Snapshot != "h1-3" || !reflect.DeepEqual(want.Statuses, keptFailure) {
		t.Fatalf("with the push first: run open %v, snapshot %q, statuses %+v; want no run, h1-3 and %+v: this test proves nothing without it",
			want.Run != nil, want.Snapshot, want.Statuses, keptFailure)
	}
	got := settleEach(stored(t, AdvancePullRequestHead(start, Arrival{}, "h1")), settlements...)
	if got.Run == nil || JudgementChanged(want, got) {
		t.Fatalf("under the run: run open %v, snapshot %q, statuses %+v; want it open and judged as with the push first: %q, %+v",
			got.Run != nil, got.Snapshot, got.Statuses, want.Snapshot, want.Statuses)
	}
	if got = stored(t, ApplyPush(got, push)); got.Run != nil || JudgementChanged(want, got) {
		t.Fatalf("once the push closed the run: run open %v, snapshot %q, statuses %+v; want it closed and judged as with the push first: %q, %+v",
			got.Run != nil, got.Snapshot, got.Statuses, want.Snapshot, want.Statuses)
	}

	returned := start
	returned.SettledHeads = want.SettledHeads
	opened := stored(t, AdvancePullRequestHead(returned, Arrival{}, "h1"))
	for _, earlier := range settlements[:2] {
		late := settleEach(opened, earlier)
		if late.Run == nil || JudgementChanged(opened, late) {
			t.Errorf("under the run the earlier settlement at %q changed the judgement to %q at %q; want it stale", earlier.Snapshot, late.Snapshot, late.CheckedHead)
		}
		if closed := stored(t, ApplyPush(late, push)); closed.Run != nil || closed.CheckedHead == "h1" {
			t.Errorf("once the push closed the run the earlier settlement at %q stands at %q, %q; want it stale", earlier.Snapshot, closed.CheckedHead, closed.Snapshot)
		}
	}
}

func BenchmarkReplayAtTheBound(b *testing.B) {
	pr := record.PullRequest{HeadSHA: sha(0), CheckedHead: sha(0), Failing: []string{"check-0"}, CheckRuns: tenChecks(0)}
	for i := 1; pr.Run == nil || len(pr.Run.Steps) < maxRunSteps; i++ {
		pr = AdvancePullRequestHead(pr, Arrival{}, sha(i))
		pr, _ = ApplyCheckSettlement(pr, SettlementCandidate{Head: sha(i), CheckRuns: tenChecks(i),
			Generation: int64(i + 1), Snapshot: fmt.Sprintf("s%d", i), Failing: []string{"check-0"}})
	}
	if len(pr.Run.Steps) != maxRunSteps {
		b.Fatalf("the run holds %d steps, want %d", len(pr.Run.Steps), maxRunSteps)
	}
	b.ResetTimer()
	for b.Loop() {
		replayRun(pr)
	}
}
