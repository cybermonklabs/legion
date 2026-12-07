package selection

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

// The workload modes of a capacity run.
const (
	ModeRecordedSchedule    = "recorded_schedule"
	ModeSimulatedHistorical = "simulated_historical"
	ModeCandidate           = "candidate"
)

// PreparedIdentity is the fixed author and committer of every model commit a preparation makes,
// so identical preparation makes identical bytes.
const PreparedIdentity = "legion-sim <legion-sim@example.invalid>"

// CandidateKey is the simulated_workloads key of candidate mode's final workload commit.
const CandidateKey = "candidate"

// HistoricalKey is the simulated_workloads key of the workload simulated historical mode takes
// for the recorded run id.
func HistoricalKey(run int64) string { return "historical/" + strconv.FormatInt(run, 10) }

// Template is a recorded source run's revision and proof, kept as evidence only: never the
// revision of a simulated run made from it. Revision is "" for a proof that names no commit.
type Template struct {
	Run      int64  `json:"run"`
	Revision string `json:"revision"`
	Status   string `json:"status"`
	Proof    *Proof `json:"proof"`
}

// TemplateOf is a recorded run's provenance as a source template.
func TemplateOf(p Provenance) Template {
	t := Template{Run: p.Run, Status: p.Status, Proof: p.Proof}
	if p.Status == Exact && p.WorkflowRevision != nil {
		t.Revision = p.WorkflowRevision.Commit
	}
	return t
}

// Prepared is a model commit a preparation made in the clone, kept whole: its tree, parents,
// identity, time and the commit itself.
type Prepared struct {
	Tree     string    `json:"tree"`
	Parents  []string  `json:"parents"`
	Identity string    `json:"identity"`
	At       time.Time `json:"at"`
	Message  string    `json:"message"`
	Commit   string    `json:"commit"`
}

// Workload is the commit a simulated run's mode selects, an explicit model input and no claim
// about what GitHub ran: exact, with simulated provenance, the source template kept apart and, for
// a commit a preparation made, how it was made. An unproven source has no workload and says why.
type Workload struct {
	Mode           string    `json:"mode"`
	Commit         string    `json:"commit"`
	RevisionStatus string    `json:"revision_status"`
	Provenance     string    `json:"provenance"`
	Template       *Template `json:"template"`
	Prepared       *Prepared `json:"prepared"`
	Status         string    `json:"status"`
	Reason         string    `json:"reason,omitempty"`
}

// PrepareWorkloads is the simulated_workloads map: candidate mode's final workload commit, and for
// each recorded run the workload simulated historical mode takes for a run made from it: its own
// recorded commit where that is exact, and where its proof names none, one deterministic model
// commit from the earliest candidate base of its bound, merged with the source head for a
// merge-ref event or that base as it is for a default-branch event. An unproven run is incomplete.
func PrepareWorkloads(provenances []Provenance, finalHead string, git Repository) map[string]Workload {
	out := map[string]Workload{
		CandidateKey: {Mode: ModeCandidate, Commit: finalHead, RevisionStatus: Exact, Provenance: SourceSimulated, Status: StatusRun},
	}
	for _, p := range provenances {
		template := TemplateOf(p)
		w := Workload{Mode: ModeSimulatedHistorical, Provenance: SourceSimulated, Template: &template}
		switch p.Status {
		case Exact:
			w.Commit, w.RevisionStatus, w.Status = template.Revision, Exact, StatusRun
		case ContentProven, SelectionDetermined:
			prepared, err := prepareModelCommit(p.Proof, git)
			if err != nil {
				w.Status, w.Reason = StatusIncomplete, err.Error()
				break
			}
			w.Commit, w.RevisionStatus, w.Prepared, w.Status = prepared.Commit, Exact, prepared, StatusRun
		default:
			w.Status, w.Reason = StatusIncomplete, fmt.Sprintf("run %d's revision is unproven: %s", p.Run, p.Reason)
		}
		out[HistoricalKey(p.Run)] = w
	}
	return out
}

func prepareModelCommit(proof *Proof, git Repository) (*Prepared, error) {
	if proof == nil || proof.Status == Incomplete {
		return nil, errors.New("the source's selection is not proven across its bound")
	}
	if git == nil {
		return nil, errors.New("no clone to prepare the model commit in")
	}
	earliest := ""
	for _, tip := range proof.Bound.Tips {
		if tip.Commit != "" {
			earliest = tip.Commit
			break
		}
	}
	if earliest == "" {
		return nil, errors.New("the bound holds no candidate base")
	}
	at := proof.Bound.Closes.UTC()
	if proof.Bound.Kind == BoundDefaultBranch {
		tree, err := git.Tree(earliest)
		if err != nil {
			return nil, err
		}
		parents, err := git.Parents(earliest)
		if err != nil {
			return nil, err
		}
		return &Prepared{Tree: tree, Parents: parents, At: at, Commit: earliest}, nil
	}
	tree, clean, err := git.MergeTree(earliest, proof.Bound.Head)
	if err != nil {
		return nil, err
	}
	if !clean {
		return nil, fmt.Errorf("%s: %s does not merge cleanly onto %s", ReasonMergeConflict, proof.Bound.Head, earliest)
	}
	parents := []string{earliest, proof.Bound.Head}
	message := fmt.Sprintf("Merge %s into %s", proof.Bound.Head, earliest)
	commit, err := git.CommitTree(tree, parents, message, at)
	if err != nil {
		return nil, err
	}
	return &Prepared{Tree: tree, Parents: parents, Identity: PreparedIdentity, At: at, Message: message, Commit: commit}, nil
}

// WorkloadFor is the workload a run made from a recorded source takes in a simulated mode: the
// mode's own selected commit, exact and simulated, with the source's revision and proof kept in
// its template and never copied into the run. Recorded-schedule mode makes no simulated run, and
// its recorded runs keep their own proof (TemplateOf).
func WorkloadFor(mode string, source Provenance, workloads map[string]Workload) (Workload, error) {
	var w Workload
	var held bool
	switch mode {
	case ModeCandidate:
		w, held = workloads[CandidateKey]
	case ModeSimulatedHistorical:
		w, held = workloads[HistoricalKey(source.Run)]
	case ModeRecordedSchedule:
		return Workload{}, errors.New("recorded-schedule mode makes no simulated run; its recorded runs keep their own proof")
	default:
		return Workload{}, fmt.Errorf("no workload mode %q", mode)
	}
	if !held {
		return Workload{}, fmt.Errorf("the simulated workloads hold no %s workload for run %d", mode, source.Run)
	}
	if w.Status == StatusIncomplete {
		return w, fmt.Errorf("run %d's %s workload is incomplete: %s", source.Run, mode, w.Reason)
	}
	template := TemplateOf(source)
	w.Mode, w.Template = mode, &template
	return w, nil
}

// MappingRevision is the revision a group's required-check mapping takes from a simulated run's
// workload: its exact commit, never its template's proof.
func MappingRevision(w Workload) (string, error) {
	if w.RevisionStatus != Exact || w.Provenance != SourceSimulated || !isCommit(w.Commit) {
		return "", fmt.Errorf("a mapping takes one exact simulated commit, not %s %s", w.RevisionStatus, w.Commit)
	}
	return w.Commit, nil
}
