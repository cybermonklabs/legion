package selection

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The kinds of bound: a merge-ref event's (pull_request and pull_request_review), whose candidates
// are each base tip merged with the head, and a default-branch event's (pull_request_target),
// whose candidates are the tips themselves.
const (
	BoundMergeRef      = "merge_ref"
	BoundDefaultBranch = "default_branch"
)

// What opens a bound: the head's push, the event itself (pull_request_target), or the fork point
// of the head where the record lacks the push or the base tip at it.
const (
	OpensAtHeadPush  = "head_push"
	OpensAtEvent     = "event"
	OpensAtForkPoint = "fork_point"
)

// Tip is one base tip of a bound: its commit, "" where a deletion left the branch absent, and the
// activity entry that made it, which a fork-point range has none of.
type Tip struct {
	Commit   string    `json:"commit"`
	At       time.Time `json:"at"`
	Activity int64     `json:"activity"`
	Type     string    `json:"activity_type"`
}

// Bound is the evidence that sets a source-(4) proof's candidates: the branch, the head, what
// opens it and when, the run's creation that closes it, and every base tip in force between them.
type Bound struct {
	Kind     string        `json:"kind"`
	Branch   string        `json:"branch"`
	Head     string        `json:"head"`
	Opens    time.Time     `json:"opens"`
	OpensBy  string        `json:"opens_by"`
	OpenedBy *raw.Activity `json:"opened_by"`
	Closes   time.Time     `json:"closes"`
	Tips     []Tip         `json:"tips"`
}

// Candidate is one tip of a bound: the tree a run on it would have read (the merge's, or the tip's
// own), the digest of its input set, and why it cannot be read where it cannot.
type Candidate struct {
	Tip        string `json:"tip"`
	Tree       string `json:"tree"`
	InputSet   string `json:"input_set"`
	Unreadable string `json:"unreadable,omitempty"`
}

// InputBlob is one input of a candidate: a workflow file and its blob.
type InputBlob struct {
	Path string `json:"path"`
	Blob string `json:"blob"`
}

// InputSet is one distinct set of the inputs a selection reads: the workflow file's blob and each
// local reusable workflow's it calls, and for a workflow whose selection reads the filter
// generator the merged tree whole with its exact generator capture. Tips are the candidates that
// hold it; the selection, whether it starts and its jobs are its evaluation. The set's files are
// read from the tree of the first candidate that holds it (read), whose inputs are every holder's.
type InputSet struct {
	Digest    string      `json:"digest"`
	Inputs    []InputBlob `json:"inputs"`
	Tree      string      `json:"tree,omitempty"`
	Generator string      `json:"generator,omitempty"`
	Tips      []string    `json:"tips"`
	Selection string      `json:"selection"`
	Starts    bool        `json:"starts"`
	Jobs      []string    `json:"jobs"`

	read string
}

// Proof is source (4): a selection proven over every candidate of its bound, naming no commit.
// content_proven holds one input set; selection_determined two or more, in order, that all give
// one selection. Input equality, not selection equality, makes candidates one; both decisions are
// kept (len(InputSets) and SameSelection). A controlled proof is a test's built input, never an
// observed run.
type Proof struct {
	Status        string      `json:"status"`
	Reason        string      `json:"reason,omitempty"`
	Detail        string      `json:"detail,omitempty"`
	Controlled    bool        `json:"controlled,omitempty"`
	Bound         Bound       `json:"bound"`
	Candidates    []Candidate `json:"candidates"`
	InputSets     []InputSet  `json:"input_sets"`
	SameSelection bool        `json:"same_selection"`
}

// BoundRequest is one source-(4) proof's inputs.
type BoundRequest struct {
	Repository string
	Run        raw.Run
	Workflow   string
	Kind       string
	Branch     string
	Head       string
	Opens      time.Time
	OpensBy    string
	OpenedBy   *raw.Activity
	Closes     time.Time
	Activity   []raw.Activity
	Git        Repository
	Evaluate   func(files Files, set InputSet) Selection
	Controlled bool
}

// baseTips is every tip of branch from the one in force at opens, the `after` of the last record
// at or before opens' second, through each later record up to and including closes' second. A
// record moves the tip by its ref and a changed before/after, whatever its activity type; a
// deletion leaves the branch absent rather than its old tip in force. started is false where no
// record at or before opens holds the tip in force then.
func baseTips(activity []raw.Activity, branch string, opens, closes time.Time) ([]Tip, bool) {
	ref := "refs/heads/" + branch
	var moves []raw.Activity
	for _, a := range activity {
		if a.MovesTip(ref) {
			moves = append(moves, a)
		}
	}
	slices.SortStableFunc(moves, func(a, b raw.Activity) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	opens, closes = opens.Truncate(time.Second), closes.Truncate(time.Second)
	start := -1
	for i, a := range moves {
		if !a.At.Truncate(time.Second).After(opens) {
			start = i
		}
	}
	if start < 0 {
		return nil, false
	}
	var tips []Tip
	for _, a := range moves[start:] {
		if a.At.Truncate(time.Second).After(closes) {
			break
		}
		commit := a.After
		if zeroCommit(commit) {
			commit = ""
		}
		tips = append(tips, Tip{Commit: commit, At: a.At, Activity: a.ID, Type: a.Type})
	}
	return tips, true
}

// ProveBound proves a run's selection across every candidate of its bound: each tip merged with
// the head (or the tip itself), the input set each candidate reads, and the evaluation of each
// distinct set. A candidate that cannot be read or evaluated makes the proof incomplete, every
// candidate stays in it, and two selections make it ambiguous, naming the differing candidates.
func ProveBound(req BoundRequest) Proof {
	proof := Proof{Controlled: req.Controlled, Candidates: []Candidate{}, InputSets: []InputSet{},
		Bound: Bound{Kind: req.Kind, Branch: req.Branch, Head: req.Head, Opens: req.Opens, OpensBy: req.OpensBy,
			OpenedBy: req.OpenedBy, Closes: req.Closes, Tips: []Tip{}}}
	fail := func(reason, detail string) Proof {
		proof.Status, proof.Reason, proof.Detail = Incomplete, reason, detail
		return proof
	}
	if req.Git == nil {
		return fail(ReasonUnrecoverable, "no clone answers the bound's candidates")
	}
	if req.OpensBy == OpensAtHeadPush || req.OpensBy == OpensAtEvent {
		tips, started := baseTips(req.Activity, req.Branch, req.Opens, req.Closes)
		switch {
		case started:
			proof.Bound.Tips = tips
		case req.Kind == BoundMergeRef:
			proof.Bound.OpensBy = OpensAtForkPoint
		default:
			return fail(ReasonUnrecoverable, fmt.Sprintf("the activity record holds no tip of %s at or before %s", req.Branch, req.Opens.Format(time.RFC3339)))
		}
	}
	if proof.Bound.OpensBy == OpensAtForkPoint {
		fork, held, err := req.Git.MergeBase(req.Head, req.Branch)
		if err != nil || !held {
			return fail(ReasonUnrecoverable, fmt.Sprintf("the clone holds no fork point of %s on %s", req.Head, req.Branch))
		}
		commits, err := req.Git.FirstParents(req.Branch, fork, req.Closes)
		if err != nil {
			return fail(ReasonUnrecoverable, err.Error())
		}
		for _, commit := range commits {
			proof.Bound.Tips = append(proof.Bound.Tips, Tip{Commit: commit})
		}
	}
	seen := map[string]bool{}
	sets := map[string]int{}
	for _, tip := range proof.Bound.Tips {
		if tip.Commit == "" || seen[tip.Commit] {
			continue
		}
		seen[tip.Commit] = true
		candidate := Candidate{Tip: tip.Commit}
		if req.Kind == BoundMergeRef {
			tree, clean, err := req.Git.MergeTree(tip.Commit, req.Head)
			switch {
			case err != nil:
				candidate.Unreadable = err.Error()
			case !clean:
				candidate.Unreadable = fmt.Sprintf("the head %s does not merge cleanly onto %s", req.Head, tip.Commit)
			default:
				candidate.Tree = tree
			}
		} else if tree, err := req.Git.Tree(tip.Commit); err != nil {
			candidate.Unreadable = err.Error()
		} else {
			candidate.Tree = tree
		}
		if candidate.Unreadable == "" {
			set, err := inputSet(req.Git, candidate.Tree, req.Workflow)
			if err != nil {
				candidate.Unreadable = err.Error()
			} else {
				candidate.InputSet = set.Digest
				if at, held := sets[set.Digest]; held {
					proof.InputSets[at].Tips = append(proof.InputSets[at].Tips, tip.Commit)
				} else {
					set.Tips = []string{tip.Commit}
					sets[set.Digest] = len(proof.InputSets)
					proof.InputSets = append(proof.InputSets, set)
				}
			}
		}
		proof.Candidates = append(proof.Candidates, candidate)
	}
	for _, c := range proof.Candidates {
		if c.Unreadable != "" {
			reason := ReasonUnrecoverable
			if c.Tree != "" || strings.Contains(c.Unreadable, "holds no") {
				reason = ReasonUnreadable
			}
			return fail(reason, fmt.Sprintf("the candidate %s: %s", c.Tip, c.Unreadable))
		}
	}
	if len(proof.InputSets) == 0 {
		return fail(ReasonUnrecoverable, fmt.Sprintf("the bound holds no tip of %s in force", req.Branch))
	}
	if req.Evaluate == nil {
		return fail(ReasonUnrecoverable, "no evaluation of the candidates' selections")
	}
	for i := range proof.InputSets {
		set := &proof.InputSets[i]
		sel := req.Evaluate(treeFiles{git: req.Git, tree: set.read}, *set)
		if sel.Filters != nil {
			set.Generator = sel.Filters.Directory
		}
		if sel.Status == StatusIncomplete {
			reasons := make([]string, len(sel.Incomplete))
			for j, gap := range sel.Incomplete {
				reasons[j] = gap.Subject + ": " + gap.Reason
			}
			return fail(ReasonUnrecoverable, fmt.Sprintf("the input set %s (tips %s) cannot be evaluated: %s", set.Digest, strings.Join(set.Tips, ", "), strings.Join(reasons, "; ")))
		}
		set.Starts = sel.Status == StatusRun
		set.Jobs = sel.Names()
		if set.Jobs == nil {
			set.Jobs = []string{}
		}
		set.Selection = Fingerprint(sel)
	}
	proof.SameSelection = true
	for _, set := range proof.InputSets[1:] {
		if set.Selection != proof.InputSets[0].Selection {
			proof.SameSelection = false
		}
	}
	if !proof.SameSelection {
		var named []string
		for _, set := range proof.InputSets {
			verdict := "no run"
			if set.Starts {
				verdict = "jobs " + strings.Join(set.Jobs, ", ")
			}
			named = append(named, fmt.Sprintf("tips %s (%s)", strings.Join(set.Tips, ", "), verdict))
		}
		return fail(ReasonAmbiguous, "the candidates give different selections: "+strings.Join(named, "; "))
	}
	if len(proof.InputSets) == 1 {
		proof.Status = ContentProven
	} else {
		proof.Status = SelectionDetermined
	}
	return proof
}

// inputSet is the inputs a candidate's selection reads from tree: the workflow file, each local
// workflow it calls, through their calls, and the tree itself where one of them runs the paths
// filter over the generator's output.
func inputSet(git Repository, tree, workflow string) (InputSet, error) {
	set := InputSet{read: tree}
	queue := []string{workflow}
	seen := map[string]bool{}
	readsGenerator := false
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		blob, held, err := git.Blob(tree, path)
		if err != nil {
			return InputSet{}, err
		}
		if !held {
			return InputSet{}, fmt.Errorf("the tree %s holds no %s", tree, path)
		}
		data, err := git.Contents(blob)
		if err != nil {
			return InputSet{}, err
		}
		w, err := ParseWorkflow(path, data)
		if err != nil {
			return InputSet{}, err
		}
		set.Inputs = append(set.Inputs, InputBlob{Path: path, Blob: blob})
		readsGenerator = readsGenerator || w.ReadsGenerator()
		queue = append(queue, w.CalledFiles()...)
	}
	slices.SortFunc(set.Inputs[1:], func(a, b InputBlob) int { return strings.Compare(a.Path, b.Path) })
	digest := sha256.New()
	for _, input := range set.Inputs {
		fmt.Fprintf(digest, "%s %s\n", input.Path, input.Blob)
	}
	if readsGenerator {
		set.Tree = tree
		fmt.Fprintf(digest, "tree %s\n", tree)
	}
	set.Digest = hex.EncodeToString(digest.Sum(nil))
	return set, nil
}

// Fingerprint is the digest of what a selection decides: whether it runs, its concurrency, and
// each job it starts with its name and concurrency, in order.
func Fingerprint(s Selection) string {
	var text strings.Builder
	fmt.Fprintf(&text, "status %s\n", s.Status)
	if s.Concurrency != nil {
		fmt.Fprintf(&text, "group %q %t\n", s.Concurrency.Group, s.Concurrency.CancelInProgress)
	}
	for _, job := range s.Jobs {
		if job.Status != JobSelected || job.Calls != "" {
			continue
		}
		fmt.Fprintf(&text, "job %q", job.Name)
		if job.Concurrency != nil {
			fmt.Fprintf(&text, " group %q %t", job.Concurrency.Group, job.Concurrency.CancelInProgress)
		}
		text.WriteString("\n")
	}
	sum := sha256.Sum256([]byte(text.String()))
	return hex.EncodeToString(sum[:])
}
