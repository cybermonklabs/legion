package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The kinds of a candidate-mode difference from its baseline (task cr-compare, candidate mode), one
// for each difference and never two: a change of the final implementation, shown by its two named
// revisions, the files that differ between them and an independent comparison (a); the selected
// load, a difference between the candidate's own streams at the recorded and at the target load (b);
// and a discrepancy simulated historical mode already reported of the same class and sign (c). A
// difference of none of them fails; a causal label alone is no evidence of any.
const (
	ExplainedByImplementation = "implementation"
	ExplainedByLoad           = "load"
	ExplainedByHistorical     = "historical discrepancy"
)

// Candidate is what candidate mode reads beside its stream: the final workload commit (Head) and
// the final head's selection document (task cr-select, `capacity select --workload <head>`); the
// baseline, the simulated historical stream of the same seed and scenario, whose identity-keyed
// draws cancel the queue's chance, with its own comparison with the record; whether the stream
// plays the target load, and then the candidate's own stream of the same seed and scenario at the
// recorded load (nil where none was played); and each runner pool's capacity, by pool id, which
// every start the stream makes is held to; and the SHA-256 of the runner and the cancellation
// policy the baseline played under, the canonical bytes `capacity policies --workload historical`
// would write of them, so a reader can build the baseline's inputs again.
type Candidate struct {
	Head           string
	Selection      selection.Document
	Baseline       Stream
	BaselineReport Report
	Target         bool
	RecordedLoad   *Stream
	Pools          map[string]int
	Policies       *BaselinePolicies
}

// own is the candidate's stream at the recorded load, the one its differences from the baseline
// (which plays the recorded load) are of: s itself at the recorded load, else the recorded-load
// stream given beside it, and false where none was.
func (c *Candidate) own(s Stream) (Stream, bool) {
	switch {
	case !c.Target:
		return s, true
	case c.RecordedLoad != nil:
		return *c.RecordedLoad, true
	}
	return Stream{}, false
}

// CandidateScheduling is candidate mode's scheduling group. Against the baseline, each count of
// the candidate's stream at the recorded load: the runs created in the span of each (workflow,
// event) class of each kind of a repository, and the job instances of each name those runs hold;
// each difference explained by one kind (countRows). At the target load, each such count against
// the candidate's own stream at the recorded load, the selected load's difference (loadRows).
// Whatever kind a difference is, each runner pool's slots held at once against its capacity, a
// start beyond it a scheduling fault that fails (slotRows), and each fact of the run's own that
// leaves its scheduling not comparable (runGapRows).
func CandidateScheduling(in Inputs, s Stream) Group {
	g := Group{Name: GroupScheduling}
	c := in.Candidate
	if c == nil {
		g.Rows = append(g.Rows, Row{Class: "differences from the simulated historical baseline", Verdict: VerdictIncomplete,
			Reason: "no simulated historical stream of the same seed and scenario was given, so no difference of the candidate's is explained"})
	} else if own, held := c.own(s); !held {
		g.Rows = append(g.Rows, missingRecordedLoad("differences from the simulated historical baseline"))
	} else {
		g.Rows = append(g.Rows, explainer{in: in, c: c}.countRows(own)...)
		if c.Target {
			g.Rows = append(g.Rows, loadRows(countTallies(*c.RecordedLoad), countTallies(s))...)
		}
	}
	g.Rows = append(g.Rows, slotRows(c, s)...)
	g.Rows = append(g.Rows, runGapRows(s)...)
	g.settle()
	return g
}

// CandidateAPI is candidate mode's rows of the API group, beside the API comparison its mode shares
// (API). Against the baseline, the requests the candidate's stream at the recorded load plays of each
// job (repository, workflow and job key), over the job instances both streams ran, each difference
// explained by one kind (apiRows); at the target load, the requests of each job against the
// candidate's own stream at the recorded load (loadRows); and, whatever kind a difference is, each
// budget's busiest rolling 60 minutes as the stream's accounting reports it against the stream's own
// requests and background events, a mismatch an accounting fault that fails (accountingRows).
func CandidateAPI(in Inputs, s Stream) []Row {
	var rows []Row
	if c := in.Candidate; c != nil {
		if own, held := c.own(s); held {
			rows = append(rows, explainer{in: in, c: c}.apiRows(own)...)
			if c.Target {
				rows = append(rows, loadRows(requestTallies(*c.RecordedLoad, nil), requestTallies(s, nil))...)
			}
		} else {
			rows = append(rows, missingRecordedLoad("api requests against the simulated historical baseline"))
		}
	}
	return append(rows, accountingRows(in, s)...)
}

func missingRecordedLoad(class string) Row {
	return Row{Class: class, Verdict: VerdictIncomplete, Reason: "the stream plays the target load, and no stream of the candidate at the recorded load was given, " +
		"so its differences from the baseline, which plays the recorded load, are not compared"}
}

// countClass is a class of the counts candidate mode holds its streams to: the runs of one
// (workflow, event) class of one kind of a repository, or, with a name, the job instances of that
// check name those runs hold. Each run takes the kind its stream gives it (streamKind), the same in
// both streams.
type countClass struct {
	runs historicalClass
	name string
}

func (c countClass) String() string {
	if c.name == "" {
		return c.runs.String()
	}
	return fmt.Sprintf("jobs named %q of %s", c.name, c.runs)
}

func (c countClass) unit() string {
	if c.name == "" {
		return UnitRuns
	}
	return UnitJobs
}

func compareCountClasses(a, b countClass) int {
	return cmp.Or(strings.Compare(a.runs.repository, b.runs.repository), strings.Compare(a.runs.workflow, b.runs.workflow), strings.Compare(a.runs.event, b.runs.event),
		strings.Compare(a.runs.kind, b.runs.kind), strings.Compare(a.name, b.name))
}

// countsOf is each count class of s: the runs it created in its span, and the job instances of each
// name those runs hold (a competing repository's recorded job is of no run of the stream's).
func countsOf(s Stream) map[countClass]int64 {
	within := func(t time.Time) bool { return !t.Before(s.From) && t.Before(s.End) }
	out := map[countClass]int64{}
	attempts := map[[2]string]historicalClass{}
	for _, run := range s.Runs {
		if !within(run.At) {
			continue
		}
		class := historicalClass{run.Repository, run.Workflow, run.Event, streamKind(run)}
		out[countClass{runs: class}]++
		attempts[[2]string{run.Repository, run.Attempt}] = class
	}
	for _, job := range s.Jobs {
		if class, held := attempts[[2]string{job.Repository, job.Attempt}]; held && !job.Recorded {
			out[countClass{runs: class, name: job.Name}]++
		}
	}
	return out
}

// tally is one class of one side's counts, by its name and unit, with its key and its value.
type tally struct {
	class string
	unit  string
	key   any
	value int64
}

// countTallies is every count class of s with its count, in class order.
func countTallies(s Stream) []tally {
	counts := countsOf(s)
	var out []tally
	for _, class := range slices.SortedFunc(maps.Keys(counts), compareCountClasses) {
		out = append(out, tally{class: class.String(), unit: class.unit(), key: class, value: counts[class]})
	}
	return out
}

// paired is one class of two sides' counts, each side's value of it (0 where it has none).
type paired struct {
	tally
	base, cand int64
}

// pairUp is the classes of two sides, base and cand, in base's class order and then cand's own.
func pairUp(base, cand []tally) []paired {
	out := make([]paired, 0, len(base))
	at := map[string]int{}
	for _, t := range base {
		at[t.class] = len(out)
		out = append(out, paired{tally: t, base: t.value})
	}
	for _, t := range cand {
		i, held := at[t.class]
		if !held {
			i = len(out)
			out = append(out, paired{tally: t})
		}
		out[i].cand = t.value
	}
	return out
}

// loadRows are the selected load's rows, kind (b): each class of the candidate's own stream at the
// target load (cand) against its stream of the same seed and scenario at the recorded load (base),
// each difference reported per class, in rows apart from the differences from the baseline.
func loadRows(base, cand []tally) []Row {
	var rows []Row
	for _, c := range pairUp(base, cand) {
		row := valueRow("at the target load against the recorded load: "+c.class, c.unit, new(c.base), new(c.cand))
		if *row.Difference == 0 {
			row.Verdict = VerdictPass
		} else {
			row.Kind, row.Verdict = ExplainedByLoad, VerdictReported
			row.Reason = fmt.Sprintf("kind (b), the selected load: the candidate's own stream at the target load has %d, %s%d %s from its stream of the same seed and scenario at "+
				"the recorded load", c.cand, signPrefix(*row.Difference), *row.Difference, c.unit)
		}
		rows = append(rows, row)
	}
	return rows
}

func signPrefix(d int64) string {
	if d > 0 {
		return "+"
	}
	return ""
}

// explainer explains the differences of the candidate's stream at the recorded load from the
// baseline.
type explainer struct {
	in Inputs
	c  *Candidate
}

// countRows are the count classes of the candidate's stream at the recorded load (own) against the
// baseline's, each a row whose recorded value is the baseline's: an equal count passes, and a
// difference is explained (explain).
func (x explainer) countRows(own Stream) []Row {
	hist, head := selectionsOf(x.in.Selection), selectionsOf(x.c.Selection)
	var rows []Row
	for _, c := range pairUp(countTallies(x.c.Baseline), countTallies(own)) {
		row := valueRow(c.class, c.unit, new(c.base), new(c.cand))
		class := c.key.(countClass)
		x.explain(&row, func() evidence { return x.selectionEvidence(class, hist, head) })
		rows = append(rows, row)
	}
	return rows
}

// evidence is kind (a)'s evidence of one difference: whether the independent comparison shows a
// difference of its own (gives) and which (shown), the files that differ between the recorded
// revision and the head, each named with both, the text that names the comparison's two sides, a
// fault the comparison finds (a faulty trigger evaluation), and why the evidence is not complete.
// It names the first shownEvidence files, deliveries and gaps of each and counts the rest, which
// the stream's own rows do not repeat.
type evidence struct {
	shown       int64
	gives       bool
	files       []string
	moreFiles   int
	seen        map[string]bool
	text        []string
	moreText    int
	fault       string
	unexplained []string
	unknown     []string
	moreUnknown int
}

// shownEvidence is how many files, deliveries and gaps a row's evidence names of each.
const shownEvidence = 5

// miss takes in why the evidence is not complete.
func (ev *evidence) miss(reason string) {
	if len(ev.unknown) < shownEvidence {
		ev.unknown = append(ev.unknown, reason)
	} else {
		ev.moreUnknown++
	}
}

// note takes in what one delivery of the comparison shows.
func (ev *evidence) note(text string) {
	if len(ev.text) < shownEvidence {
		ev.text = append(ev.text, text)
	} else {
		ev.moreText++
	}
}

// differs takes in one file that differs between its recorded revision and the head, once.
func (ev *evidence) differs(file string) {
	if ev.seen == nil {
		ev.seen = map[string]bool{}
	}
	switch {
	case ev.seen[file]:
	case len(ev.files) < shownEvidence:
		ev.files = append(ev.files, file)
	default:
		ev.moreFiles++
	}
	ev.seen[file] = true
}

// texts is the evidence's files and text, each with the count of those it does not name.
func (ev evidence) texts() []string {
	out := slices.Clone(ev.files)
	if ev.moreFiles > 0 {
		out = append(out, fmt.Sprintf("and %d more differing files", ev.moreFiles))
	}
	out = append(out, ev.text...)
	if ev.moreText > 0 {
		out = append(out, fmt.Sprintf("and %d more deliveries", ev.moreText))
	}
	return out
}

// gaps is why the evidence is not complete, the count of the gaps it does not name last.
func (ev evidence) gaps() string {
	text := strings.Join(ev.unknown, "; ")
	if ev.moreUnknown > 0 {
		text += fmt.Sprintf("; and %d more", ev.moreUnknown)
	}
	return text
}

// explain sets the verdict of a difference row: equal sides pass; a fault the independent
// comparison finds fails, whatever kind the difference would be; else kind (a) where the evidence
// is complete, names a differing file and shows exactly the difference; else kind (c) where the
// baseline's own comparison reported a discrepancy of the same class and sign; else the row is
// incomplete where kind (a)'s evidence is not complete, and fails where it is: a change in a file
// with no difference in the comparison explains nothing, and nor does a label.
func (x explainer) explain(row *Row, of func() evidence) {
	if *row.Difference == 0 {
		row.Verdict = VerdictPass
		return
	}
	ev := of()
	reported, historical := x.historical(*row)
	switch {
	case ev.fault != "":
		row.Verdict, row.Reason = VerdictFail, ev.fault
	case len(ev.unknown) == 0 && ev.gives && ev.shown == *row.Difference && len(ev.unexplained) == 0 && len(ev.files) > 0:
		row.Kind, row.Verdict = ExplainedByImplementation, VerdictReported
		row.Reason = "kind (a), a change of the final implementation: " + strings.Join(ev.texts(), "; ")
	case historical:
		row.Kind, row.Verdict = ExplainedByHistorical, VerdictReported
		row.Reason = "kind (c), a discrepancy simulated historical mode already reported of the same class and sign: " + reported
	case len(ev.unknown) > 0:
		row.Verdict, row.Reason = VerdictIncomplete, "kind (a)'s evidence is not complete, so no kind is shown: "+ev.gaps()
	default:
		var why string
		switch {
		case !ev.gives:
			why = "the independent comparison shows no difference of its own"
		case ev.shown != *row.Difference:
			why = fmt.Sprintf("the independent comparison shows %s%d, and the streams differ by %s%d", signPrefix(ev.shown), ev.shown, signPrefix(*row.Difference),
				*row.Difference)
		case len(ev.unexplained) > 0:
			why = strings.Join(ev.unexplained, "; ")
		default:
			why = "no file it read differs between its recorded revision and the head"
		}
		row.Verdict, row.Reason = VerdictFail, "no kind explains it: "+strings.Join(slices.Concat([]string{why}, ev.texts()), "; ")
	}
}

// historical is the baseline comparison's row of the same class and sign that simulated historical
// mode reported, and whether there is one.
func (x explainer) historical(row Row) (string, bool) {
	for _, g := range x.c.BaselineReport.Groups {
		for _, r := range g.Rows {
			if r.Class == row.Class && r.Verdict == VerdictReported && r.Difference != nil && r.Sign == row.Sign {
				return fmt.Sprintf("%s, %s%d %s against the record (%s)", r.Class, signPrefix(*r.Difference), *r.Difference, r.Unit, r.Reason), true
			}
		}
	}
	return "", false
}

// delivery is one recorded event as GitHub delivered it, the runs it made: its repository, name,
// head commit and branch and the second its runs were made in (Unix seconds), the key of the
// selection documents' events.
type delivery struct {
	repository, event, head, branch string
	created                         int64
}

func deliveryOf(repository string, run raw.Run) delivery {
	return delivery{repository, run.Event, run.HeadSHA, run.HeadBranch, run.Created.Unix()}
}

func (d delivery) String() string {
	return fmt.Sprintf("the %s delivery of %s at head %s on %s, %s", d.event, d.repository, d.head, d.branch, stamp(time.Unix(d.created, 0)))
}

// selectionsOf is each run of each event of doc, by its delivery: every event of one delivery's,
// a document that holds one event of each run of a repository it holds no prepared facts of among
// them.
func selectionsOf(doc selection.Document) map[delivery][]selection.RunSelection {
	out := map[delivery][]selection.RunSelection{}
	for _, e := range doc.Events {
		d := delivery{e.Repository, e.Event, e.HeadSHA, e.HeadBranch, e.Created.Unix()}
		out[d] = append(out[d], e.Runs...)
	}
	return out
}

// runSelectionOf is the run of workflow among a delivery's runs, nil where it holds none.
func runSelectionOf(runs []selection.RunSelection, workflow string) *selection.RunSelection {
	for i, run := range runs {
		if run.Workflow == workflow {
			return &runs[i]
		}
	}
	return nil
}

// selectionEvidence is kind (a)'s evidence of a count class's difference, the independent
// comparison for a selection difference: for each recorded delivery of the class's event that the
// baseline played (each run of the baseline follows a recorded run), the record's side (GitHub's run
// of the workflow and its recorded jobs, a run its workflow at its proven revision would not start
// counting none) against the final head's selection of the same delivery (task cr-select's
// evaluator under the head's workflows and selection-input entry), each as often as the baseline
// played the delivery; and, for each delivery whose two sides differ, the files that selection read
// (the workflow and each workflow its jobs are of), named with their blobs at the recorded run's
// exact workflow revision and at the head. A recorded run whose evaluated selection under its
// recorded revision is not GitHub's recorded jobs is a faulty trigger evaluation, which fails.
func (x explainer) selectionEvidence(class countClass, hist, head map[delivery][]selection.RunSelection) evidence {
	var ev evidence
	repo, workflow := class.runs.repository, class.runs.workflow
	r := x.in.Capacity.Repositories[repo]
	if r == nil {
		ev.miss("the capacity input holds no record of " + repo)
		return ev
	}
	recorded := map[int64]raw.Run{}
	for _, run := range r.Runs {
		recorded[run.ID] = run
	}
	b := x.c.Baseline
	plays := map[delivery]map[string]int64{}
	var order []delivery
	for _, run := range b.Runs {
		if run.Repository != repo || run.Event != class.runs.event || run.At.Before(b.From) || !run.At.Before(b.End) {
			continue
		}
		source, held := recorded[run.SourceRun]
		if !held {
			if run.Workflow == workflow {
				ev.miss(fmt.Sprintf("the baseline's run %s follows no recorded run of %s, so its delivery is not known", run.Run, repo))
			}
			continue
		}
		d := deliveryOf(repo, source)
		if plays[d] == nil {
			plays[d] = map[string]int64{}
			order = append(order, d)
		}
		plays[d][run.Workflow]++
	}
	changed := 0
	for _, d := range order {
		n := slices.Max(slices.Collect(maps.Values(plays[d])))
		recordedRuns, held := hist[d]
		headRuns, headHeld := head[d]
		if !held || !headHeld {
			ev.miss(fmt.Sprintf("the historical or the head's selection document holds no selection of %s", d))
			continue
		}
		h, k := runSelectionOf(recordedRuns, workflow), runSelectionOf(headRuns, workflow)
		switch {
		case h != nil && h.Status == selection.StatusIncomplete:
			ev.miss(fmt.Sprintf("the historical selection of recorded run %d (%s on %s) is incomplete: %s", h.Run, workflow, d, h.Reason))
			continue
		case h != nil && h.Status == selection.StatusRun && h.Reproduced == selection.ReproducedDiffers && h.Selection != nil:
			ev.fault = fmt.Sprintf("a faulty trigger evaluation: under its recorded revision %s the evaluator selects %v of recorded run %d (%s on %s), and GitHub recorded %v, "+
				"so the evaluator explains no difference, whatever its label", h.Selection.Revision, h.Selection.Names(), h.Run, workflow, d.event, h.Recorded)
			return ev
		case h != nil && h.Status == selection.StatusRun && h.Reproduced != selection.ReproducedExact:
			ev.miss(fmt.Sprintf("the evaluator's selection of recorded run %d under its recorded revision is not held to GitHub's recorded jobs (%s)", h.Run,
				cmp.Or(h.Reproduced, "not evaluated")))
		}
		if k != nil && k.Status == selection.StatusIncomplete {
			ev.miss(fmt.Sprintf("the head's selection of %s on %s is incomplete: %s", workflow, d, k.Reason))
			continue
		}
		recordedSide, recordedText := sideOf(h, class.name, true)
		headSide, headText := sideOf(k, class.name, false)
		ev.shown += n * (headSide - recordedSide)
		if headSide == recordedSide {
			continue
		}
		changed++
		ev.note(fmt.Sprintf("on %s, played %d times by the baseline, the record has %s, and the head's selection %s", d, n, recordedText, headText))
		revision := recordedRevision(recordedRuns, h)
		if revision == "" {
			ev.miss(fmt.Sprintf("no recorded run of %s is proven at an exact workflow revision, so the files its selection read are not named", d))
			continue
		}
		paths := []string{workflow}
		for _, side := range []*selection.RunSelection{h, k} {
			if side != nil && side.Selection != nil {
				for _, job := range side.Selection.Jobs {
					paths = append(paths, job.Workflow)
				}
			}
		}
		slices.Sort(paths)
		ev.compareFiles(x.in.Capacity, repo, revision, x.c.Head, slices.Compact(paths))
	}
	ev.gives = changed > 0
	ev.text = append(ev.text, fmt.Sprintf("the two sides' selections of the %d deliveries the baseline played give %s%d %s", len(order), signPrefix(ev.shown), ev.shown,
		class.unit()))
	return ev
}

// sideOf is what one side's run of a delivery gives a count class, with its text: for a class of
// runs, 1 where the run starts (the recorded side's run its workflow would not start gives none);
// for a class of jobs, how many of its jobs bear the class's name, GitHub's recorded jobs on the
// recorded side and the evaluated selection's on the head's.
func sideOf(run *selection.RunSelection, name string, recorded bool) (int64, string) {
	if run == nil || run.Status != selection.StatusRun {
		return 0, "no run of it"
	}
	jobs := run.Recorded
	if !recorded {
		jobs = nil
		if run.Selection != nil {
			jobs = run.Selection.Names()
		}
	}
	text := fmt.Sprintf("a run with the jobs %v", jobs)
	if recorded {
		text = fmt.Sprintf("run %d with the jobs %v", run.Run, jobs)
	}
	if name == "" {
		return 1, text
	}
	var n int64
	for _, job := range jobs {
		if job == name {
			n++
		}
	}
	return n, text
}

// recordedRevision is the exact workflow revision of the delivery's recorded run of the class's
// workflow, else, where the workflow has none there, of another of the delivery's recorded runs
// (runs); "" where none is proven exact.
func recordedRevision(runs []selection.RunSelection, run *selection.RunSelection) string {
	exact := func(r *selection.RunSelection) string {
		if r != nil && r.Provenance != nil && r.Provenance.Status == selection.Exact && r.Provenance.WorkflowRevision != nil {
			return r.Provenance.WorkflowRevision.Commit
		}
		return ""
	}
	if run != nil {
		return exact(run)
	}
	for i := range runs {
		if revision := exact(&runs[i]); revision != "" {
			return revision
		}
	}
	return ""
}

// compareFiles names each of paths of repository whose blob differs between the recorded revision
// and the head, as `git diff <recorded>..<head> --` names it, and each whose blob the capacity input
// does not hold at either.
func (ev *evidence) compareFiles(in capacity.Inputs, repository, recorded, head string, paths []string) {
	for _, path := range paths {
		from, to := in.BlobOf(repository, recorded, path), in.BlobOf(repository, head, path)
		switch {
		case from == "" || to == "":
			ev.miss(fmt.Sprintf("the capacity input holds no blob of %s at the recorded revision %s or at the head %s", path, recorded, head))
		case from != to:
			ev.differs(fmt.Sprintf("%s is blob %s at the recorded revision %s and %s at the head %s (git diff %s..%s -- %s)", path, from, recorded, to, head, recorded, head,
				path))
		}
	}
}

// jobClass is one job of a repository's workflow, by its job key: the class of the requests the job
// instances of that job play.
type jobClass struct {
	repository, workflow, key string
}

func (c jobClass) String() string {
	return fmt.Sprintf("api requests of job %s of %s %s", c.key, c.repository, c.workflow)
}

// requestsOf is the requests (request events, not responses) s plays of each job class, over the
// job instances keep holds (every one where keep is nil), by the instance's repository and identity.
func requestsOf(s Stream, keep map[[2]string]bool) map[jobClass]int64 {
	classes := map[string]jobClass{}
	for _, job := range s.Jobs {
		if keep == nil || keep[[2]string{job.Repository, job.Instance}] {
			classes[job.Instance] = jobClass{job.Repository, job.Workflow, job.Key}
		}
	}
	out := map[jobClass]int64{}
	for _, q := range s.Requests {
		if class, held := classes[q.Instance]; held && q.Event == EventRequest {
			out[class]++
		}
	}
	return out
}

func compareJobClasses(a, b jobClass) int {
	return cmp.Or(strings.Compare(a.repository, b.repository), strings.Compare(a.workflow, b.workflow), strings.Compare(a.key, b.key))
}

// requestTallies is the requests of each job class of s, over the job instances keep holds (every
// one where keep is nil), in class order.
func requestTallies(s Stream, keep map[[2]string]bool) []tally {
	counts := requestsOf(s, keep)
	var out []tally
	for _, class := range slices.SortedFunc(maps.Keys(counts), compareJobClasses) {
		out = append(out, tally{class: class.String(), unit: UnitRequests, key: class, value: counts[class]})
	}
	return out
}

// apiRows are the requests of each job class the candidate's stream at the recorded load (own) and
// the baseline play, over the job instances both ran, paired by their own identity (repository and
// instance), each a row whose recorded value is the baseline's: an equal count passes, and a
// difference is explained (explain), its independent comparison the final head's traces of that job
// against the recorded observations of the same job (traceEvidence). An instance one stream ran and
// the other did not is a difference of the job counts (countRows), not of its requests.
func (x explainer) apiRows(own Stream) []Row {
	ran := map[[2]string]bool{}
	for _, job := range own.Jobs {
		ran[[2]string{job.Repository, job.Instance}] = true
	}
	both := map[[2]string]bool{}
	instances := map[jobClass][]string{}
	for _, job := range x.c.Baseline.Jobs {
		if key := [2]string{job.Repository, job.Instance}; ran[key] && !both[key] {
			both[key] = true
			class := jobClass{job.Repository, job.Workflow, job.Key}
			instances[class] = append(instances[class], job.Instance)
		}
	}
	base, cand := playedJobs(x.c.Baseline), playedJobs(own)
	var rows []Row
	for _, c := range pairUp(requestTallies(x.c.Baseline, both), requestTallies(own, both)) {
		row := valueRow(c.class, c.unit, new(c.base), new(c.cand))
		class := c.key.(jobClass)
		x.explain(&row, func() evidence { return x.traceEvidence(class, instances[class], base, cand) })
		rows = append(rows, row)
	}
	return rows
}

// playedJob is what one stream plays of one job instance: the trace its requests are of ("" where
// it plays none), its requests (request events, not responses), the units each budget they charge
// takes, and why a charge is not known.
type playedJob struct {
	trace   string
	units   map[capacity.BudgetKey]int64
	unknown []string
}

// playedJobs is what s plays of each of its job instances, by instance.
func playedJobs(s Stream) map[string]*playedJob {
	out := map[string]*playedJob{}
	for _, q := range s.Requests {
		if q.Event != EventRequest {
			continue
		}
		p := out[q.Instance]
		if p == nil {
			p = &playedJob{units: map[capacity.BudgetKey]int64{}}
			out[q.Instance] = p
		}
		units, why := requestUnits(q.Request)
		if why != "" {
			p.unknown = append(p.unknown, fmt.Sprintf("%s: %s", q.Key(), why))
		}
		p.trace, p.units[q.Request.Budget()] = cmp.Or(p.trace, q.TraceID), p.units[q.Request.Budget()]+units
	}
	return out
}

// traceEvidence is kind (a)'s evidence of a job's difference in requests, the independent comparison
// for an API difference: over the job instances both streams ran, the final head's trace each
// candidate instance plays (the candidate's replay templates) against the recorded observation of
// the same job its baseline instance plays (`--recorded-observations`), each by its requests and the
// units each budget they charge takes, summed over those instances; and the files the job reads (its
// workflow, the local actions its steps use and the scripts its `run:` steps invoke) at each
// recorded observation's execution revision and at the head. The traces show the streams'
// difference only where they give its size, in requests and in each budget's units: a part they do
// not account for is unexplained. An instance that plays no request plays the one trace of its job
// the export holds, or one of several of one count; a trace, a charge, a revision or a file the
// inputs do not hold leaves the evidence incomplete.
func (x explainer) traceEvidence(class jobClass, instances []string, base, cand map[string]*playedJob) evidence {
	var ev evidence
	job := fmt.Sprintf("job %s of %s", class.key, class.workflow)
	if x.in.Recorded == nil {
		ev.miss(fmt.Sprintf("the recorded observations hold no trace of %s, so the head's trace has no recorded observation of the same job to be compared with", job))
		return ev
	}
	traceOf := func(m capacity.TraceManifest, played *playedJob, what string) (capacity.TraceJob, bool) {
		var matching []capacity.TraceJob
		for _, t := range m.Jobs {
			switch {
			case played != nil && played.trace != "" && t.TraceID == played.trace:
				return t, true
			case t.Repository == class.repository && t.WorkflowPath == class.workflow && t.JobKey == class.key:
				matching = append(matching, t)
			}
		}
		switch {
		case played != nil && played.trace != "":
			ev.miss(fmt.Sprintf("the %s hold no trace %s, which the stream plays", what, played.trace))
		case len(matching) == 0:
			ev.miss(fmt.Sprintf("the %s hold no trace of %s, so the head's trace has no recorded observation of the same job to be compared with", what, job))
		case slices.ContainsFunc(matching, func(t capacity.TraceJob) bool { return len(t.Requests) != len(matching[0].Requests) }):
			ev.miss(fmt.Sprintf("an instance of %s plays no request, and the %s hold %d traces of it of different requests, so the trace it plays is not known", job, what,
				len(matching)))
		default:
			return matching[0], true
		}
		return capacity.TraceJob{}, false
	}
	charge := func(t capacity.TraceJob, sign int64, into map[capacity.BudgetKey]int64) {
		for _, q := range t.Requests {
			units, why := requestUnits(q)
			if why != "" {
				ev.miss(fmt.Sprintf("request %d of trace %s: %s", q.RequestSeq, t.TraceID, why))
			}
			into[q.Budget()] += sign * units
		}
	}
	traced, streamed := map[capacity.BudgetKey]int64{}, map[capacity.BudgetKey]int64{}
	revisions, pairs := map[string]bool{}, map[string]bool{}
	for _, instance := range instances {
		head, headHeld := traceOf(x.in.Templates.Manifest, cand[instance], "replay templates")
		recorded, recordedHeld := traceOf(x.in.Recorded.Manifest, base[instance], "recorded observations")
		for _, side := range []struct {
			sign   int64
			played *playedJob
		}{{1, cand[instance]}, {-1, base[instance]}} {
			if side.played == nil {
				continue
			}
			for _, why := range side.played.unknown {
				ev.miss(why)
			}
			for k, units := range side.played.units {
				streamed[k] += side.sign * units
			}
		}
		if !headHeld || !recordedHeld {
			continue
		}
		ev.shown += int64(len(head.Requests) - len(recorded.Requests))
		charge(head, 1, traced)
		charge(recorded, -1, traced)
		pairs[fmt.Sprintf("%s (%d requests) against %s (%d requests)", head.TraceID, len(head.Requests), recorded.TraceID, len(recorded.Requests))] = true
		id, err := strconv.ParseInt(recorded.SourceRunID, 10, 64)
		run, held := x.in.Capacity.TracedRun(class.repository, id)
		if err != nil || !held {
			ev.miss(fmt.Sprintf("the capacity input holds no run %s of %s, the recorded observation %s's, so its revision is not known", recorded.SourceRunID, class.repository,
				recorded.TraceID))
			continue
		}
		revisions[run.HeadSHA] = true
	}
	ev.gives = true
	named := slices.Sorted(maps.Keys(pairs))
	if len(named) > shownEvidence {
		named = append(named[:shownEvidence], fmt.Sprintf("and %d more pairs of traces", len(named)-shownEvidence))
	}
	ev.text = append(ev.text, fmt.Sprintf("over the %d job instances both streams ran, the head's trace of %s against the recorded observation of the same job gives %s%d requests: %s",
		len(instances), job, signPrefix(ev.shown), ev.shown, strings.Join(named, "; ")))
	budgets := slices.Collect(maps.Keys(traced))
	for k := range streamed {
		if _, held := traced[k]; !held {
			budgets = append(budgets, k)
		}
	}
	slices.SortFunc(budgets, func(a, b capacity.BudgetKey) int { return strings.Compare(a.String(), b.String()) })
	for _, k := range budgets {
		if streamed[k] != traced[k] {
			ev.unexplained = append(ev.unexplained, fmt.Sprintf("the units budget %s is charged differ by %s%d between the streams and by %s%d between the traces", k,
				signPrefix(streamed[k]), streamed[k], signPrefix(traced[k]), traced[k]))
		}
	}
	for _, revision := range slices.Sorted(maps.Keys(revisions)) {
		var paths []string
		for _, at := range []string{revision, x.c.Head} {
			read, unresolved, why := x.in.Capacity.JobFiles(class.repository, at, class.workflow, class.key)
			switch {
			case why != "":
				ev.miss(fmt.Sprintf("at %s, %s", at, why))
			case len(unresolved) > 0:
				ev.miss(fmt.Sprintf("at %s the job invokes what no literal path names: %s", at, strings.Join(unresolved, "; ")))
			}
			paths = append(paths, read...)
		}
		slices.Sort(paths)
		ev.compareFiles(x.in.Capacity, class.repository, revision, x.c.Head, slices.Compact(paths))
	}
	return ev
}

// slotRows are each runner pool's slots held at once, whatever kind explains a difference: over the
// stream's job instances of the pool, each holding its slot from its start to its effective end (to
// the stream's end where it has none), a slot freed at an instant before one taken then, the most
// held at once against the pool's capacity. A start beyond the capacity is a scheduling fault, which
// fails, naming the instance; a pool whose capacity was not given leaves its row incomplete.
func slotRows(c *Candidate, s Stream) []Row {
	type change struct {
		at       time.Time
		delta    int
		instance string
	}
	changes := map[string][]change{}
	for _, job := range s.Jobs {
		if job.Started == nil || job.Pool == "" {
			continue
		}
		end := s.End
		if job.Ended != nil {
			end = *job.Ended
		}
		changes[job.Pool] = append(changes[job.Pool], change{*job.Started, 1, job.Instance}, change{end, -1, job.Instance})
	}
	var rows []Row
	for _, pool := range slices.Sorted(maps.Keys(changes)) {
		limit, known := 0, false
		if c != nil {
			limit, known = c.Pools[pool]
		}
		list := changes[pool]
		slices.SortFunc(list, func(a, b change) int {
			return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.delta, b.delta), strings.Compare(a.instance, b.instance))
		})
		held, most := 0, 0
		var over *change
		for i, ch := range list {
			held += ch.delta
			most = max(most, held)
			if known && held > limit && over == nil {
				over = &list[i]
			}
		}
		class := fmt.Sprintf("slots of pool %s held at once", pool)
		if !known {
			rows = append(rows, Row{Class: class, Unit: UnitSlots, Replayed: new(int64(most)), Verdict: VerdictIncomplete,
				Reason: "no capacity of the pool was given, so its starts are not held to its slots"})
			continue
		}
		row := valueRow(class, UnitSlots, new(int64(limit)), new(int64(most)))
		row.Verdict = VerdictPass
		if over != nil {
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("job instance %s started at %s while all %d of the pool's slots were held: a scheduling fault, whatever kind "+
				"explains its difference", over.instance, stamp(over.at), limit)
		}
		rows = append(rows, row)
	}
	return rows
}

// accountingRows are each budget's busiest rolling 60 minutes as the stream's accounting reports it
// against the peak the stream's own requests and background events give, membership decided on
// integer instants: a budget of observed units alone reports exactly that peak, and one with bounded
// or modeled contributions at least it, since a bound or a model only adds. Any other peak is an
// accounting fault, which fails whatever kind explains its difference; a charge the stream does not
// know leaves the row incomplete. The reader App's budgets are the reader report's, and have none.
func accountingRows(in Inputs, s Stream) []Row {
	readers := map[capacity.BudgetKey]bool{}
	for _, c := range in.Background.Callers {
		if reader(c.CallerID) {
			readers[c.Budget()] = true
		}
	}
	var rows []Row
	for _, b := range s.Budgets {
		if readers[b.Budget] {
			continue
		}
		var points []point
		var why []string
		for _, q := range s.Requests {
			if q.Event != EventRequest || q.Request.Budget() != b.Budget {
				continue
			}
			units, unknown := requestUnits(q.Request)
			if unknown != "" {
				why = append(why, fmt.Sprintf("%s: %s", q.Key(), unknown))
			}
			points = append(points, point{q.At.UnixNano(), units})
		}
		for _, a := range s.Background {
			if a.Budget != b.Budget {
				continue
			}
			units, unknown := eventUnits(a.Event)
			if unknown != "" {
				why = append(why, fmt.Sprintf("background caller %s's event at %s: %s", a.CallerID, stamp(a.Event.At), unknown))
			}
			points = append(points, point{a.Event.At.UnixNano(), units})
		}
		row := valueRow(fmt.Sprintf("api %s busiest 60 minutes, as the stream's accounting reports it against its own requests and background events", b.Budget), UnitUnits,
			new(busiest(points)), new(b.RollingPeak.Ceil()))
		adds := len(b.Bounded) > 0 || b.RollingPeak.Modeled != nil
		switch {
		case len(why) > 0:
			row.Verdict, row.Reason = VerdictIncomplete, strings.Join(why, "; ")
		case *row.Difference == 0:
			row.Verdict = VerdictPass
		case adds && *row.Difference > 0:
			row.Verdict, row.Reason = VerdictPass, fmt.Sprintf("its bounded and modeled contributions add %d to its own requests' and events' peak", *row.Difference)
		default:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream's accounting reports %d, and its own requests and background events give %d: an accounting fault, "+
				"whatever kind explains its difference", *row.Replayed, *row.Recorded)
		}
		rows = append(rows, row)
	}
	return rows
}
