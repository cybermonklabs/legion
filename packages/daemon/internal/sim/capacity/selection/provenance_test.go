package selection

//ci:reads .github/workflows/ci.yaml TestAQueueCreatedEventTakesItsSourcesRecordedCounterpart checks counterpart runs against the head's ci.yaml and a scratch copy of it without merge_group

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/sim/collect"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

const zeroSHA = "0000000000000000000000000000000000000000"

// at is a time of 2026-11-25, the scratch rows' day, as hh:mm:ss.
func at(clock string) time.Time {
	moment, err := time.Parse(time.RFC3339, "2026-11-25T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return moment
}

// scratch is a scratch git repository a test builds commit by commit with plumbing, and the
// collector's git over it, which the selection asks.
type scratch struct {
	t      *testing.T
	runner fixturegit.Runner
	dir    string
	tmp    string
	git    *collect.SelectionGit
}

func newScratch(t *testing.T) *scratch {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "clone")
	runner := fixturegit.Isolated(t, filepath.Join(root, "home"))
	runner.Run(root, fixturegit.InitWorkTree(dir, "main")...)
	return &scratch{t: t, runner: runner, dir: dir, tmp: root, git: collect.NewSelectionGit(t.Context(), dir)}
}

// commit is a commit of parent ("" for a root) with files written ("" deletes one), at when.
func (s *scratch) commit(parent string, files map[string]string, when time.Time) string {
	s.t.Helper()
	index := filepath.Join(s.tmp, "index")
	date := fmt.Sprintf("@%d +0000", when.Unix())
	r := s.runner.With("GIT_INDEX_FILE="+index, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	_ = os.Remove(index)
	if parent == "" {
		r.Run(s.dir, "git", "read-tree", "--empty")
	} else {
		r.Run(s.dir, "git", "read-tree", parent)
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if files[path] == "" {
			r.Run(s.dir, "git", "update-index", "--force-remove", path)
			continue
		}
		file := filepath.Join(s.tmp, "blob")
		if err := os.WriteFile(file, []byte(files[path]), 0o644); err != nil {
			s.t.Fatal(err)
		}
		blob := r.Run(s.dir, "git", "hash-object", "-w", file)
		r.Run(s.dir, "git", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	}
	tree := r.Run(s.dir, "git", "write-tree")
	argv := []string{"git", "commit-tree", tree, "-m", "scratch " + when.Format(time.TimeOnly)}
	if parent != "" {
		argv = append(argv, "-p", parent)
	}
	return r.Run(s.dir, argv...)
}

func (s *scratch) branch(name, commit string) {
	s.t.Helper()
	s.runner.Run(s.dir, "git", "update-ref", "refs/heads/"+name, commit)
}

func provenanceFile(t *testing.T, name string) []byte {
	t.Helper()
	return readFile(t, filepath.Join("testdata", "provenance", name))
}

func capturedRun(t *testing.T, name string) raw.Run {
	t.Helper()
	run, err := raw.ParseRun(provenanceFile(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return run
}

func move(id int64, ref, before, after string, when time.Time, kind string) raw.Activity {
	return raw.Activity{ID: id, Before: before, After: after, Ref: "refs/heads/" + ref, At: when, Type: kind}
}

const scratchWorkflow = `name: Scratch
on:
  pull_request:
    types: [opened, synchronize, labeled]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo one
  call:
    uses: ./.github/workflows/called.yaml
`

const scratchCalled = `name: Called
on:
  workflow_call:
jobs:
  inner:
    runs-on: ubuntu-24.04
    steps:
      - run: echo inner
`

func TestTheWorkflowRevisionOfEachEventIsProven(t *testing.T) {
	t.Parallel()
	rec := Record{Repository: repository, DefaultBranch: "main"}
	for _, row := range []struct {
		file, event, revision string
	}{
		{"run-47579106172.json", "schedule", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"},
		{"run-47646447509.json", "delete", "213d0c339d6b936cf04434e3537654369fa8be38"},
		{"run-47645731186.json", "workflow_run", "213d0c339d6b936cf04434e3537654369fa8be38"},
	} {
		run := capturedRun(t, row.file)
		p := Prove(run, rec)
		if run.Event != row.event || p.Status != Exact || p.WorkflowRevision.Commit != row.revision || p.WorkflowRevision.Source != SourceHeadSHA ||
			p.ExecutionTree.Commit != row.revision {
			t.Errorf("%s run %d: %+v, want the head_sha %s, exact", row.event, run.ID, p, row.revision)
		}
	}
	t.Run("pull_request_review from its referenced workflows", func(t *testing.T) {
		merge, err := ParseCommit(provenanceFile(t, "commit-2c439512.json"))
		if err != nil {
			t.Fatal(err)
		}
		p := Prove(capturedRun(t, "run-46195915320.json"), Record{Repository: repository, DefaultBranch: "main",
			Commits: map[string]Commit{merge.SHA: merge}})
		if p.Status != Exact || p.WorkflowRevision.Commit != "2c439512d765dd64a910bdf2e45408e6a3942a1b" || p.WorkflowRevision.Source != SourceReferenced ||
			p.EventBase.Commit != "0df3d3062dc605a25bdb22a9660f24348cf1ec90" || p.PullRequestHead.Commit != "0fd24ce05888c56880b4d8dcf5f25f0d73135e49" ||
			p.PullRequest != 6097 {
			t.Errorf("run 46195915320: %+v", p)
		}
	})
	t.Run("pull_request from its job's checkout lines", func(t *testing.T) {
		log, err := raw.ParseCheckoutLog(provenanceFile(t, "checkout-139139044228.json"))
		if err != nil {
			t.Fatal(err)
		}
		run := capturedRun(t, "run-45595123202.json")
		p := Prove(run, Record{Repository: repository, DefaultBranch: "main", CheckoutLogs: map[int64]raw.CheckoutLog{run.ID: log}})
		if p.Status != Exact || p.WorkflowRevision.Commit != "521986c74361c6db9055e103aeb47d3740ff67fc" || p.WorkflowRevision.Source != SourceCheckout ||
			p.EventBase.Commit != "ac1c9a332ea27d81fe4d6d972f6268f1139941c0" || p.PullRequestHead.Commit != "401e2f65ae03bb8b81699780f76b0f67efc68834" ||
			p.PullRequest != 5496 || p.WorkflowRevision.Evidence.LogDigest != log.Digest {
			t.Errorf("run 45595123202: %+v", p)
		}
	})
	// Scratch rows: the same event's runs, one with no source of its own.
	head, base := strings.Repeat("1", 40), strings.Repeat("2", 40)
	merge, other := strings.Repeat("3", 40), strings.Repeat("4", 40)
	created := at("09:00:00")
	unproven := raw.Run{ID: 1, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: head, HeadBranch: "topic", Attempt: 1, Created: created}
	sibling := func(id int64, commit string) raw.Run {
		r := unproven
		r.ID, r.Created = id, created.Add(400*time.Millisecond)
		r.ReferencedWorkflows = []raw.ReferencedWorkflow{{Path: repository + "/.github/workflows/called.yaml@" + commit, Ref: "refs/pull/77/merge", SHA: commit}}
		return r
	}
	commits := map[string]Commit{merge: {SHA: merge, Parents: []string{base, head}}, other: {SHA: other, Parents: []string{base, head}}}
	t.Run("one sibling names a merge commit", func(t *testing.T) {
		p := Prove(unproven, Record{Repository: repository, DefaultBranch: "main", Runs: []raw.Run{unproven, sibling(2, merge)}, Commits: commits})
		if p.Status != Exact || p.WorkflowRevision.Commit != merge || p.WorkflowRevision.Source != SourceSibling ||
			!slices.Equal(p.WorkflowRevision.Evidence.SiblingRuns, []int64{2}) {
			t.Errorf("%+v", p)
		}
	})
	t.Run("siblings that name two commits", func(t *testing.T) {
		p := Prove(unproven, Record{Repository: repository, DefaultBranch: "main", Runs: []raw.Run{unproven, sibling(2, merge), sibling(3, other)}, Commits: commits})
		if p.Status != Incomplete || p.Reason != ReasonDisagree {
			t.Errorf("%+v, want %s", p, ReasonDisagree)
		}
	})
	t.Run("a merge commit whose second parent is not head_sha", func(t *testing.T) {
		own := sibling(2, merge)
		p := Prove(own, Record{Repository: repository, DefaultBranch: "main", Commits: map[string]Commit{merge: {SHA: merge, Parents: []string{base, other}}}})
		if p.Status != Incomplete || p.Reason != ReasonSecondParent {
			t.Errorf("%+v, want %s", p, ReasonSecondParent)
		}
	})
	t.Run("a pull_request_target commit outside the default-branch event bound", func(t *testing.T) {
		tipA, tipB := strings.Repeat("5", 40), strings.Repeat("6", 40)
		target := raw.Run{ID: 4, Event: "pull_request_target", Path: ".github/workflows/scratch.yaml", HeadSHA: head, HeadBranch: "topic", Attempt: 1, Created: created,
			ReferencedWorkflows: []raw.ReferencedWorkflow{{Path: repository + "/.github/workflows/called.yaml@" + other, Ref: "refs/heads/main", SHA: other}}}
		p := Prove(target, Record{Repository: repository, DefaultBranch: "main", EventTimes: map[int64]time.Time{4: at("08:59:50")},
			Activity: []raw.Activity{move(1, "main", zeroSHA, tipA, at("08:00:00"), "branch_creation"), move(2, "main", tipA, tipB, at("08:59:55"), "push")}})
		if p.Status != Incomplete || p.Reason != ReasonNotDefault {
			t.Errorf("%+v, want %s", p, ReasonNotDefault)
		}
	})
	t.Run("scratch: a head in no ref of the clone whose push the record lacks", func(t *testing.T) {
		s := newScratch(t)
		s.branch("main", s.commit("", map[string]string{".github/workflows/scratch.yaml": scratchWorkflow}, at("08:00:00")))
		lost := unproven
		lost.PullRequestRefs = []raw.RunPullRequest{{Number: 77, Base: raw.RunRef{Ref: "main"}}}
		p := Prove(lost, Record{Repository: repository, DefaultBranch: "main", Git: s.git})
		if p.Status != Incomplete || p.Reason != ReasonUnrecoverable {
			t.Errorf("%+v, want %s", p, ReasonUnrecoverable)
		}
	})
	t.Run("a push of release.yaml reads its activity entry", func(t *testing.T) {
		run := capturedRun(t, "run-45722774484.json")
		activity, err := raw.ParseActivity(provenanceFile(t, "activity-45722774484.json"))
		if err != nil {
			t.Fatal(err)
		}
		entry, err := PushEntry(run, activity)
		if err != nil || entry.ID != 51896870321 || entry.Before != "b38d7da9582b244958c3445efe2934c221e6c0d2" || entry.After != run.HeadSHA {
			t.Fatalf("the push's entry is %+v, %v", entry, err)
		}
		p := Prove(run, Record{Repository: repository, DefaultBranch: "main", Activity: activity})
		if p.Status != Exact || p.WorkflowRevision.Commit != "5d3e9b84219b208592b54698029b0c8360aceed1" || p.EventBase == nil ||
			p.EventBase.Commit != entry.Before || zeroCommit(p.EventBase.Commit) {
			t.Fatalf("the push's provenance is %+v; its event base is the entry's before, never the check suite's zeros", p)
		}
		// git diff --name-only b38d7da9 5d3e9b84, read in a clone: release.yaml at 5d3e9b84 starts on it.
		paths := strings.Fields(string(provenanceFile(t, "push-45722774484-paths.txt")))
		w, err := ParseWorkflow(run.Path, provenanceFile(t, "release-5d3e9b84.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if decision := w.Starts(TriggerEvent{Name: "push", Branch: "main", BranchRead: true, Paths: paths, PathsRead: true}); !decision.Starts {
			t.Errorf("release.yaml at 5d3e9b84 does not start on %v: %s", paths, decision.Reason)
		}
		// A push that created its branch has no before to measure its paths from.
		created := run
		created.HeadBranch = "new-branch"
		if _, read, gap := PushPaths(created, []raw.Activity{move(9, "new-branch", zeroSHA, run.HeadSHA, run.Created, "branch_creation")}, nil); read || !strings.HasPrefix(gap, "branch_creation") {
			t.Errorf("a branch creation's paths are read = %v (%s)", read, gap)
		}
	})
}

func TestAWorkflowAbsentFromThePullRequestHeadIsReadAtItsProvenRevision(t *testing.T) {
	t.Parallel()
	run := capturedRun(t, "run-46195915320.json")
	merge, err := ParseCommit(provenanceFile(t, "commit-2c439512.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := Prove(run, Record{Repository: repository, DefaultBranch: "main", Commits: map[string]Commit{merge.SHA: merge}})
	if p.Status != Exact || p.WorkflowRevision.Commit != merge.SHA || p.WorkflowRevision.Evidence.Referenced.Ref != "refs/pull/6097/merge" ||
		p.PullRequest != 6097 || p.WorkflowRevision.Evidence.Parents[1] != run.HeadSHA {
		t.Fatalf("run 46195915320's provenance %+v", p)
	}
	// The contents read of the workflow at the pull request head answered 404.
	if first, _, _ := strings.Cut(string(provenanceFile(t, "large-pr-lanes-at-0fd24ce0.http")), "\n"); !strings.Contains(first, " 404 ") {
		t.Fatalf("the read at the head answered %q", first)
	}
	var asked []string
	files := revisionFiles{asked: &asked, files: map[string][]byte{merge.SHA + ":" + run.Path: provenanceFile(t, "large-pr-lanes-2c439512.yaml")}}
	if blob := raw.BlobSHA(files.files[merge.SHA+":"+run.Path]); blob != "04b3427cad8a9e0a3a98addc52e9d2d84dcf39f3" {
		t.Fatalf("the captured file's blob is %s", blob)
	}
	review := pullRequestEvent("submitted", 6097, []string{"large-pr"}, false)
	review.Name = "pull_request_review"
	sel := Select(Request{Workflow: run.Path, Revision: p.WorkflowRevision.Commit, Event: review, Files: files, Referenced: run.ReferencedWorkflows})
	if !sel.Trigger.Starts {
		t.Fatalf("pull_request_review submitted does not start large-pr-lanes.yaml at 2c439512: %+v", sel.Trigger)
	}
	for _, read := range asked {
		if strings.HasPrefix(read, run.HeadSHA) {
			t.Errorf("the selection read %s, at the head where the file is absent", read)
		}
	}
}

// boundFixture is a real source-(4) row, written from a clone with CAPTURED.md's commands: the run,
// its event, the activity entries of its base and head branches, each candidate tip's merged tree,
// the blob of each input there and each blob's bytes.
type boundFixture struct {
	Run        int64          `json:"run"`
	Workflow   string         `json:"workflow"`
	Event      string         `json:"event"`
	Action     string         `json:"action"`
	Label      *string        `json:"label"`
	Number     int            `json:"number"`
	Head       string         `json:"head"`
	HeadBranch string         `json:"head_branch"`
	Branch     string         `json:"branch"`
	CreatedAt  time.Time      `json:"created_at"`
	Activity   []raw.Activity `json:"activity"`
	ForkPoint  *struct {
		MergeBase    string   `json:"merge_base"`
		FirstParents []string `json:"first_parents"`
	} `json:"fork_point"`
	Candidates []struct {
		Tip        string `json:"tip"`
		MergedTree string `json:"merged_tree"`
		Clean      bool   `json:"clean"`
	} `json:"candidates"`
	Files      map[string]map[string]string `json:"files"`
	Blobs      map[string]string            `json:"blobs"`
	Controlled bool                         `json:"controlled"`
}

// boundRepository answers a proof's git questions from a bound fixture's captured answers alone.
type boundRepository struct{ f boundFixture }

var errNotCaptured = errors.New("the captured bound holds no answer to this")

func (b boundRepository) HasCommit(string) (bool, error) {
	return false, errNotCaptured
}

func (b boundRepository) Parents(string) ([]string, error) {
	return nil, errNotCaptured
}

func (b boundRepository) OnFirstParents(string, string) (bool, error) {
	return false, errNotCaptured
}

func (b boundRepository) Tree(string) (string, error) {
	return "", errNotCaptured
}

func (b boundRepository) ChangedPaths(string, string) ([]string, error) {
	return nil, errNotCaptured
}

func (b boundRepository) CommitTree(string, []string, string, time.Time) (string, error) {
	return "", errNotCaptured
}

func (b boundRepository) ReverseApply(string, string, string, string, time.Time) (string, bool, error) {
	return "", false, errNotCaptured
}

func (b boundRepository) MergeBase(head, _ string) (string, bool, error) {
	if b.f.ForkPoint == nil || head != b.f.Head {
		return "", false, errNotCaptured
	}
	return b.f.ForkPoint.MergeBase, true, nil
}

func (b boundRepository) FirstParents(string, string, time.Time) ([]string, error) {
	if b.f.ForkPoint == nil {
		return nil, errNotCaptured
	}
	return b.f.ForkPoint.FirstParents, nil
}

func (b boundRepository) MergeTree(base, head string) (string, bool, error) {
	for _, c := range b.f.Candidates {
		if c.Tip == base && head == b.f.Head {
			return c.MergedTree, c.Clean, nil
		}
	}
	return "", false, errNotCaptured
}

func (b boundRepository) Blob(tree, path string) (string, bool, error) {
	files, held := b.f.Files[tree]
	if !held {
		return "", false, errNotCaptured
	}
	blob, held := files[path]
	return blob, held, nil
}

func (b boundRepository) ListTree(string, string) (map[string]string, bool, error) {
	return nil, false, errNotCaptured
}

func (b boundRepository) Contents(blob string) ([]byte, error) {
	content, held := b.f.Blobs[blob]
	if !held {
		return nil, errNotCaptured
	}
	return []byte(content), nil
}

func proveFixture(t *testing.T, name string) Proof {
	t.Helper()
	var f boundFixture
	if err := json.Unmarshal(provenanceFile(t, name), &f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	run := raw.Run{ID: f.Run, Event: f.Event, Path: f.Workflow, HeadSHA: f.Head, HeadBranch: f.HeadBranch, Attempt: 1, Created: f.CreatedAt}
	ev := pullRequestEvent(f.Action, f.Number, nil, false)
	ev.Name = f.Event
	if f.Label != nil {
		ev.Payload["label"] = map[string]any{"name": *f.Label}
	}
	req := BoundRequest{Repository: repository, Run: run, Workflow: f.Workflow, Kind: BoundMergeRef, Branch: f.Branch, Head: f.Head,
		Closes: f.CreatedAt, Activity: f.Activity, Git: boundRepository{f}, Controlled: f.Controlled,
		Evaluate: func(files Files, set InputSet) Selection {
			return Select(Request{Workflow: f.Workflow, Revision: set.Tree, Event: ev, Files: files})
		}}
	if push := headPush(run, f.Activity); push != nil {
		req.Opens, req.OpensBy, req.OpenedBy = push.At, OpensAtHeadPush, push
	} else {
		req.OpensBy = OpensAtForkPoint
	}
	return ProveBound(req)
}

// scratchBound is a scratch repository whose main has a tip per commit given, and the head of a
// pull request branched from main's first commit.
type scratchBound struct {
	s        *scratch
	root     string
	head     string
	tips     []string
	activity []raw.Activity
}

// newScratchBound builds main's tips, each with its own files over the root, and a head that
// changes headFiles; main's records are the creation at 08:00, then one push a minute from 09:01,
// with the head pushed at 09:00:30 and the run created at the last tip's second.
func newScratchBound(t *testing.T, base map[string]string, tips []map[string]string, headFiles map[string]string) scratchBound {
	t.Helper()
	s := newScratch(t)
	b := scratchBound{s: s}
	b.root = s.commit("", base, at("08:00:00"))
	b.activity = append(b.activity, move(1, "main", zeroSHA, b.root, at("08:00:00"), "branch_creation"))
	b.head = s.commit(b.root, headFiles, at("08:30:00"))
	b.activity = append(b.activity, move(2, "topic", zeroSHA, b.head, at("09:00:30"), "branch_creation"))
	previous := b.root
	for i, files := range tips {
		when := at(fmt.Sprintf("09:%02d:00", i+1))
		tip := s.commit(previous, files, when)
		b.activity = append(b.activity, move(int64(10+i), "main", previous, tip, when, "push"))
		b.tips = append(b.tips, tip)
		previous = tip
	}
	s.branch("main", previous)
	return b
}

func (b scratchBound) prove(t *testing.T, paths []string) Proof {
	t.Helper()
	closes := b.activity[len(b.activity)-1].At
	run := raw.Run{ID: 99, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: b.head, HeadBranch: "topic", Attempt: 1, Created: closes}
	ev := pullRequestEvent("synchronize", 77, nil, false)
	ev.Paths, ev.PathsRead = paths, true
	push := headPush(run, b.activity)
	return ProveBound(BoundRequest{Repository: repository, Run: run, Workflow: run.Path, Kind: BoundMergeRef, Branch: "main", Head: b.head,
		Opens: push.At, OpensBy: OpensAtHeadPush, OpenedBy: push, Closes: closes, Activity: b.activity, Git: b.s.git,
		Evaluate: func(files Files, set InputSet) Selection {
			return Select(Request{Workflow: run.Path, Revision: set.Tree, Event: ev, Files: files})
		}})
}

func baseFiles() map[string]string {
	return map[string]string{".github/workflows/scratch.yaml": scratchWorkflow, ".github/workflows/called.yaml": scratchCalled, "README.md": "base\n"}
}

func TestASelectionIsProvenAcrossEveryPossibleBase(t *testing.T) {
	t.Parallel()
	pushed := at("09:00:30")
	created := at("09:10:00")
	t.Run("the bound's tips", func(t *testing.T) {
		a, b, c, d, e := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
		activity := []raw.Activity{
			move(1, "main", zeroSHA, a, at("08:00:00"), "branch_creation"),
			// The push's own second: the tip in force when the head was pushed.
			move(2, "main", a, b, pushed.Add(300*time.Millisecond), "pr_merge"),
			move(3, "main", b, c, at("09:05:00"), "force_push"),
			move(4, "main", c, d, at("09:06:00"), "merge_queue_merge"),
			move(5, "main", d, e, at("09:07:00"), "a_type_github_adds_later"),
			// No tip moves.
			move(6, "main", e, e, at("09:07:30"), "push"),
			move(7, "main", e, zeroSHA, at("09:08:00"), "branch_deletion"),
			// The run's own second, then the second after it.
			move(8, "main", zeroSHA, a, created.Add(700*time.Millisecond), "branch_creation"),
			move(9, "main", a, c, created.Add(time.Second), "push"),
		}
		tips, started := baseTips(activity, "main", pushed, created)
		got := make([]string, len(tips))
		for i, tip := range tips {
			got[i] = tip.Commit
		}
		if want := []string{b, c, d, e, "", a}; !started || !slices.Equal(got, want) {
			t.Errorf("tips %v (started %v), want %v", got, started, want)
		}
		if tips[4].Type != "branch_deletion" || tips[2].Type != "merge_queue_merge" {
			t.Errorf("the tips keep their activity types: %+v", tips)
		}
	})
	t.Run("one workflow blob and one reusable blob across every tip: content_proven", func(t *testing.T) {
		b := newScratchBound(t, baseFiles(), []map[string]string{{"README.md": "one\n"}, {"README.md": "two\n"}}, map[string]string{"docs/x.md": "x\n"})
		proof := b.prove(t, []string{"docs/x.md"})
		if proof.Status != ContentProven || len(proof.InputSets) != 1 {
			t.Fatalf("%s: %s %s", proof.Status, proof.Reason, proof.Detail)
		}
		set := proof.InputSets[0]
		if len(set.Inputs) != 2 || set.Inputs[0].Blob != raw.BlobSHA([]byte(scratchWorkflow)) || set.Inputs[1].Blob != raw.BlobSHA([]byte(scratchCalled)) ||
			!slices.Equal(set.Tips, []string{b.root, b.tips[0], b.tips[1]}) || set.Tree != "" {
			t.Errorf("the input set %+v", set)
		}
		if len(proof.Bound.Tips) != 3 || proof.Bound.OpensBy != OpensAtHeadPush || proof.Bound.OpenedBy == nil {
			t.Errorf("the bound %+v", proof.Bound)
		}
	})
	t.Run("the head changed the file and the base side did not", func(t *testing.T) {
		changed := strings.Replace(scratchWorkflow, "echo one", "echo head", 1)
		b := newScratchBound(t, baseFiles(), []map[string]string{{"README.md": "one\n"}}, map[string]string{".github/workflows/scratch.yaml": changed})
		proof := b.prove(t, []string{".github/workflows/scratch.yaml"})
		if proof.Status != ContentProven || proof.InputSets[0].Inputs[0].Blob != raw.BlobSHA([]byte(changed)) {
			t.Errorf("%s with %+v, want content_proven with the head's blob", proof.Status, proof.InputSets)
		}
	})
	t.Run("a tip that changes a step's run and a service's options: one selection", func(t *testing.T) {
		other := strings.Replace(scratchWorkflow, "    steps:\n      - run: echo one\n",
			"    services:\n      db:\n        image: postgres\n        options: --shm-size=1g\n    steps:\n      - run: echo two\n", 1)
		b := newScratchBound(t, baseFiles(), []map[string]string{{".github/workflows/scratch.yaml": other}}, map[string]string{"docs/x.md": "x\n"})
		proof := b.prove(t, []string{"docs/x.md"})
		if proof.Status != SelectionDetermined || len(proof.InputSets) != 2 || !proof.SameSelection ||
			!slices.Equal(proof.InputSets[0].Tips, []string{b.root}) || !slices.Equal(proof.InputSets[1].Tips, []string{b.tips[0]}) {
			t.Errorf("%s %+v, want selection_determined over the root then the tip", proof.Status, proof.InputSets)
		}
	})
	t.Run("a tip that changes only the called workflow is a candidate of its own", func(t *testing.T) {
		called := strings.Replace(scratchCalled, "echo inner", "echo changed", 1)
		b := newScratchBound(t, baseFiles(), []map[string]string{{".github/workflows/called.yaml": called}}, map[string]string{"docs/x.md": "x\n"})
		proof := b.prove(t, []string{"docs/x.md"})
		if proof.Status != SelectionDetermined || len(proof.InputSets) != 2 || proof.InputSets[1].Inputs[1].Blob != raw.BlobSHA([]byte(called)) {
			t.Errorf("%s %+v", proof.Status, proof.InputSets)
		}
		if want := []string{"build", "call / inner"}; !slices.Equal(proof.InputSets[1].Jobs, want) {
			t.Errorf("the called workflow's candidate selects %v, want %v", proof.InputSets[1].Jobs, want)
		}
	})
	t.Run("a tip whose paths filter the event's paths miss: two selections", func(t *testing.T) {
		filtered := strings.Replace(scratchWorkflow, "    types: [opened, synchronize, labeled]\n", "    types: [opened, synchronize, labeled]\n    paths: ['packages/**']\n", 1)
		b := newScratchBound(t, baseFiles(), []map[string]string{{".github/workflows/scratch.yaml": filtered}}, map[string]string{"docs/x.md": "x\n"})
		proof := b.prove(t, []string{"docs/x.md"})
		if proof.Status != Incomplete || proof.Reason != ReasonAmbiguous || len(proof.InputSets) != 2 || proof.InputSets[1].Starts ||
			!strings.Contains(proof.Detail, b.root) || !strings.Contains(proof.Detail, b.tips[0]) || !strings.Contains(proof.Detail, "no run") {
			t.Errorf("%s %s: %s", proof.Status, proof.Reason, proof.Detail)
		}
	})
	t.Run("a tip that lacks the workflow file", func(t *testing.T) {
		b := newScratchBound(t, baseFiles(), []map[string]string{{".github/workflows/scratch.yaml": ""}}, map[string]string{"docs/x.md": "x\n"})
		proof := b.prove(t, []string{"docs/x.md"})
		if proof.Status != Incomplete || proof.Reason != ReasonUnreadable || len(proof.Candidates) != 2 {
			t.Errorf("%s %s: %s", proof.Status, proof.Reason, proof.Detail)
		}
	})
	t.Run("a workflow that reads the generator: one candidate a tree, each its own capture", func(t *testing.T) {
		generated := scratchGeneratorWorkflow()
		files := map[string]string{".github/workflows/scratch.yaml": generated, "README.md": "base\n"}
		b := newScratchBound(t, files, []map[string]string{{"README.md": "other\n"}}, map[string]string{"docs/x.md": "x\n"})
		var asked []Need
		var captures SelectionInput
		run := raw.Run{ID: 99, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: b.head, HeadBranch: "topic", Attempt: 1, Created: b.activity[len(b.activity)-1].At}
		ev := pullRequestEvent("synchronize", 77, nil, false)
		evaluate := func(files Files, set InputSet) Selection {
			id, attempt, digest, tip := run.ID, run.Attempt, set.Digest, set.Tips[0]
			need := Need{Kind: NeedCandidate, Repository: repository, Run: &id, Attempt: &attempt, InputSet: &digest, Tree: set.Tree, Base: &tip}
			asked = append(asked, need)
			return Select(Request{Workflow: run.Path, Revision: set.Tree, Event: ev, Files: files,
				Changes: &Changes{Paths: []string{"docs/x.md"}, PathsRead: true, RecordedBase: &tip,
					Resolve: func(string) (*Entry, error) { return captures.Find(need) }}})
		}
		push := headPush(run, b.activity)
		req := BoundRequest{Repository: repository, Run: run, Workflow: run.Path, Kind: BoundMergeRef, Branch: "main", Head: b.head,
			Opens: push.At, OpensBy: OpensAtHeadPush, OpenedBy: push, Closes: run.Created, Activity: b.activity, Git: b.s.git, Evaluate: evaluate}
		// With no capture at all, each candidate's selection is incomplete, never another's filters.
		if proof := ProveBound(req); proof.Status != Incomplete || len(proof.InputSets) != 2 || proof.InputSets[0].Tree == proof.InputSets[1].Tree {
			t.Fatalf("with no captures: %s, %d input sets", proof.Status, len(proof.InputSets))
		}
		captures = SelectionInput{SchemaVersion: InputVersion, Entries: []Entry{}}
		for i, need := range asked[:1] {
			captures.Entries = append(captures.Entries, candidateCapture(t, fmt.Sprintf("candidate-%d", i), need))
		}
		asked = nil
		if proof := ProveBound(req); proof.Status != Incomplete || !strings.Contains(proof.Detail, "no generator run answers") {
			t.Fatalf("with one of two captures: %s %s", proof.Status, proof.Detail)
		}
		captures.Entries = captures.Entries[:0]
		for i, need := range asked {
			captures.Entries = append(captures.Entries, candidateCapture(t, fmt.Sprintf("candidate-%d", i), need))
		}
		proof := ProveBound(req)
		if proof.Status != SelectionDetermined || proof.InputSets[0].Generator != "candidate-0" || proof.InputSets[1].Generator != "candidate-1" {
			t.Errorf("with both captures: %s %s %+v", proof.Status, proof.Detail, proof.InputSets)
		}
	})
	t.Run("a fork's pull request and a head push the record lacks: the fork-point range", func(t *testing.T) {
		filtered := strings.Replace(scratchWorkflow, "    types: [opened, synchronize, labeled]\n", "    types: [opened, synchronize, labeled]\n    paths: ['packages/**']\n", 1)
		b := newScratchBound(t, baseFiles(), []map[string]string{{".github/workflows/scratch.yaml": filtered}}, map[string]string{"docs/x.md": "x\n"})
		run := raw.Run{ID: 99, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: b.head, HeadBranch: "fork-topic", Attempt: 1, Created: at("09:10:00")}
		ev := pullRequestEvent("synchronize", 77, nil, false)
		ev.Paths, ev.PathsRead = []string{"docs/x.md"}, true
		proof := ProveBound(BoundRequest{Repository: repository, Run: run, Workflow: run.Path, Kind: BoundMergeRef, Branch: "main", Head: b.head,
			OpensBy: OpensAtForkPoint, Closes: run.Created, Activity: b.activity, Git: b.s.git,
			Evaluate: func(files Files, set InputSet) Selection {
				return Select(Request{Workflow: run.Path, Revision: set.Tree, Event: ev, Files: files})
			}})
		if proof.Bound.OpensBy != OpensAtForkPoint || len(proof.Bound.Tips) != 2 || proof.Status != Incomplete || proof.Reason != ReasonAmbiguous {
			t.Errorf("%s %s over %+v", proof.Status, proof.Reason, proof.Bound.Tips)
		}
	})
	t.Run("a stacked pull request's bound is its own base branch's record", func(t *testing.T) {
		s := newScratch(t)
		root := s.commit("", baseFiles(), at("08:00:00"))
		stack := s.commit(root, map[string]string{"README.md": "stack\n"}, at("08:10:00"))
		head := s.commit(stack, map[string]string{"docs/x.md": "x\n"}, at("08:20:00"))
		main := s.commit(root, map[string]string{"README.md": "main\n"}, at("09:05:00"))
		activity := []raw.Activity{
			move(1, "main", zeroSHA, root, at("08:00:00"), "branch_creation"),
			move(2, "stack", zeroSHA, stack, at("08:10:00"), "branch_creation"),
			move(3, "topic", zeroSHA, head, at("09:00:30"), "branch_creation"),
			move(4, "main", root, main, at("09:05:00"), "push"),
		}
		run := raw.Run{ID: 99, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: head, HeadBranch: "topic", Attempt: 1, Created: at("09:06:00"),
			PullRequestRefs: []raw.RunPullRequest{{Number: 77, Base: raw.RunRef{Ref: "stack"}}}}
		p := Prove(run, Record{Repository: repository, DefaultBranch: "main", Activity: activity, Git: s.git,
			Evaluate: func(run raw.Run, files Files, set InputSet) Selection {
				return Select(Request{Workflow: run.Path, Revision: set.Tree, Event: pullRequestEvent("synchronize", 77, nil, false), Files: files})
			}})
		if p.Proof == nil || p.Proof.Bound.Branch != "stack" || len(p.Proof.Bound.Tips) != 1 || p.Proof.Bound.Tips[0].Commit != stack || p.Status != ContentProven {
			t.Errorf("%s %s: %+v", p.Status, p.Detail, p.Proof)
		}
	})
	// The real rows, each as the record measures it (testdata/provenance/CAPTURED.md). Run
	// 45766172009's bound holds one tip, 930a5348: main did not move between its head push at
	// 06:03:30 and its creation at 06:08:47. The scratch rows above hold selection_determined.
	for _, row := range []struct {
		file, workflow, blob string
	}{
		{"bound-45724786186.json", ".github/workflows/e2e.yaml", "61cc673f"},
		{"bound-45724793949.json", ".github/workflows/tests-closed.yaml", "e7080b7b"},
		{"bound-45766172009.json", ".github/workflows/e2e.yaml", "61cc673f"},
	} {
		t.Run(row.file, func(t *testing.T) {
			proof := proveFixture(t, row.file)
			if proof.Status != ContentProven || len(proof.InputSets) != 1 || proof.Controlled {
				t.Fatalf("%s (%s), %d input sets; want %s with 1", proof.Status, proof.Detail, len(proof.InputSets), ContentProven)
			}
			if proof.InputSets[0].Inputs[0].Path != row.workflow || !strings.HasPrefix(proof.InputSets[0].Inputs[0].Blob, row.blob) {
				t.Errorf("the input set %+v, want %s at %s…", proof.InputSets[0].Inputs, row.workflow, row.blob)
			}
		})
	}
	// The controlled negative: the captured run and activity of 45766172009 with one competing
	// input whose blob changes the selected jobs. A controlled input, never an observed run.
	t.Run("bound-controlled.json (controlled)", func(t *testing.T) {
		proof := proveFixture(t, "bound-controlled.json")
		if !proof.Controlled || proof.Status != Incomplete || proof.Reason != ReasonAmbiguous || proof.SameSelection {
			t.Fatalf("the controlled negative: %s %s, controlled %v", proof.Status, proof.Reason, proof.Controlled)
		}
		if len(proof.InputSets) < 2 || proof.InputSets[0].Selection == proof.InputSets[len(proof.InputSets)-1].Selection {
			t.Errorf("the controlled candidates' selections do not differ: %+v", proof.InputSets)
		}
	})
}

// scratchGeneratorWorkflow is a workflow whose changes job runs the paths filter over the
// generator's output, so its selection reads the generator.
func scratchGeneratorWorkflow() string {
	return `name: Generated
on:
  pull_request:
jobs:
  changes:
    runs-on: ubuntu-24.04
    outputs:
      docs: ${{ steps.filter.outputs.docs }}
    steps:
      - id: generate
        env:
          CI_FILTERS_BASE: ${{ github.sha }}
        run: .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"
      - id: filter
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          predicate-quantifier: some-with-excludes
          filters: ${{ runner.temp }}/ci-filters.yaml
  docs:
    needs: changes
    if: needs.changes.outputs.docs == 'true'
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
}

// candidateCapture is a scratch generator capture answering need: a test's own record, whose
// filters select docs.
func candidateCapture(t *testing.T, directory string, need Need) Entry {
	t.Helper()
	hash := strings.Repeat("9", 40)
	record := RunRecord{TreeCommit: strings.Repeat("8", 40), TreeHash: hash, BaseCommit: need.Base, BaseTreeHash: &hash, BaseKind: BaseEvent,
		GeneratorBlobs: &GeneratorBlobs{Generate: hash, Check: hash, Coverage: hash}, Toolchain: &Toolchain{Go: "scratch"},
		ExitStatus: new(int), PrecisionLabel: Precise, Seconds: nil, Need: &need,
		Environment: map[string]*string{"CI_FILTERS_BASE": need.Base, "CI_FILTERS_LIMIT": nil, "CI_FILTERS_BASE_COMPUTED": nil}}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	empty := ""
	return Entry{Directory: directory, RunJSON: string(data), Out: generatedHead + "scratch\ndocs:\n  - 'docs/**'\n", Computed: &empty, Inputs: &empty,
		GitHubOutput: []string{}, Log: &empty}
}

func TestAnUnrecoverableWorkflowRevisionIsIncomplete(t *testing.T) {
	t.Parallel()
	s := newScratch(t)
	s.branch("main", s.commit("", baseFiles(), at("08:00:00")))
	// A scratch run: its head is in no ref of the clone and the activity record lacks its push.
	run := raw.Run{ID: 7, Event: "pull_request", Path: ".github/workflows/scratch.yaml", HeadSHA: strings.Repeat("7", 40), HeadBranch: "lost",
		Attempt: 1, Created: at("09:00:00"), PullRequestRefs: []raw.RunPullRequest{{Number: 77, Base: raw.RunRef{Ref: "main"}}}}
	rec := Record{Repository: repository, DefaultBranch: "main", Git: s.git, Runs: []raw.Run{run}}
	p := Prove(run, rec)
	if p.Status != Incomplete || p.Reason != ReasonUnrecoverable {
		t.Fatalf("%+v", p)
	}
	var asked []string
	checked := CheckRecorded(run, p, RecordedEvent(run, rec, p, nil), revisionFiles{asked: &asked, files: map[string][]byte{}})
	if checked.Status != StatusIncomplete || !strings.Contains(checked.Reason, ReasonUnrecoverable) || len(asked) != 0 {
		t.Errorf("the run checks as %s (%s), reading %v; want incomplete and no workflow read", checked.Status, checked.Reason, asked)
	}
	// Its mode's comparison names the run and the reason, and is no fault.
	repo := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: repository}, DefaultBranch: "main", Runs: []raw.Run{run},
		Jobs: map[int64][]raw.Job{}}
	doc, err := SelectRecorded(map[string]*raw.CapacityRepository{repository: repo},
		map[string]*Facts{repository: {Provenance: []Provenance{p}, Paths: []RunPaths{}}}, SelectionInput{SchemaVersion: InputVersion, Entries: []Entry{}}, WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Events) != 1 || doc.Events[0].Status != StatusIncomplete || doc.Events[0].Runs[0].Run != run.ID ||
		!strings.Contains(doc.Events[0].Runs[0].Reason, ReasonUnrecoverable) {
		t.Errorf("the comparison: %+v", doc.Events)
	}
}

func TestEachRecordedRunIsCheckedAgainstItsProvenWorkflow(t *testing.T) {
	t.Parallel()
	log, err := raw.ParseCheckoutLog(provenanceFile(t, "checkout-139139044228.json"))
	if err != nil {
		t.Fatal(err)
	}
	run := capturedRun(t, "run-45595123202.json")
	p := Prove(run, Record{Repository: repository, DefaultBranch: "main", CheckoutLogs: map[int64]raw.CheckoutLog{run.ID: log}})
	revision := "521986c74361c6db9055e103aeb47d3740ff67fc"
	if p.Status != Exact || p.WorkflowRevision.Commit != revision {
		t.Fatalf("%+v", p)
	}
	codeql := provenanceFile(t, "codeql-521986c7.yaml")
	if blob := raw.BlobSHA(codeql); blob != "b1f275b089356a923af8963300050f87b5199fd3" {
		t.Fatalf("codeql.yaml's captured blob is %s", blob)
	}
	ev := pullRequestEvent("synchronize", 5496, nil, false)
	var asked []string
	checked := CheckRecorded(run, p, ev, revisionFiles{asked: &asked, files: map[string][]byte{revision + ":" + run.Path: codeql}})
	if checked.Status != StatusRun {
		t.Fatalf("run 45595123202 checks as %s: %s", checked.Status, checked.Reason)
	}
	removed := strings.Replace(string(codeql), "  pull_request:\n    branches: [main]\n", "", 1)
	if removed == string(codeql) {
		t.Fatal("codeql.yaml at 521986c7 holds no `pull_request: branches: [main]` trigger")
	}
	checked = CheckRecorded(run, p, ev, revisionFiles{asked: &asked, files: map[string][]byte{revision + ":" + run.Path: []byte(removed)}})
	if checked.Status != StatusFault || !strings.Contains(checked.Reason, "run 45595123202") {
		t.Errorf("without pull_request the run checks as %s: %s; want a fault naming it", checked.Status, checked.Reason)
	}
}

func TestTargetWorkflowUsesTheDefaultBranchAtTheEvent(t *testing.T) {
	t.Parallel()
	target := `name: Target
on:
  pull_request_target:
    types: [labeled]
jobs:
  label:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
	s := newScratch(t)
	files := map[string]string{".github/workflows/target.yaml": target}
	w := s.commit("", files, at("09:00:00"))
	stack := s.commit(w, map[string]string{"README.md": "stack\n"}, at("09:01:00"))
	head := s.commit(stack, map[string]string{"docs/x.md": "x\n"}, at("09:02:00"))
	x := s.commit(w, map[string]string{"README.md": "x\n"}, at("09:10:00"))
	y := s.commit(x, map[string]string{"README.md": "y\n"}, at("09:15:00"))
	z := s.commit(y, map[string]string{"README.md": "z\n"}, at("09:22:00"))
	s.branch("main", z)
	activity := []raw.Activity{
		move(1, "main", zeroSHA, w, at("09:00:00"), "branch_creation"),
		move(2, "stack", zeroSHA, stack, at("09:01:00"), "branch_creation"),
		move(3, "topic", zeroSHA, head, at("09:05:00"), "branch_creation"),
		// After the head push and before the event: not in force at it.
		move(4, "main", w, x, at("09:10:00"), "push"),
		// In force at the event.
		move(5, "main", x, y, at("09:15:00"), "push"),
		// The run's own second.
		move(6, "main", y, z, at("09:22:00").Add(300*time.Millisecond), "push"),
	}
	run := raw.Run{ID: 8, Event: "pull_request_target", Path: ".github/workflows/target.yaml", HeadSHA: head, HeadBranch: "topic", Attempt: 1,
		Created: at("09:22:00"), PullRequestRefs: []raw.RunPullRequest{{Number: 88, Base: raw.RunRef{Ref: "stack"}}}}
	ev := labeledEvent("ready")
	ev.Name, ev.Ref = "pull_request_target", "refs/heads/main"
	rec := Record{Repository: repository, DefaultBranch: "main", Activity: activity, Git: s.git,
		Timelines: map[int][]raw.TimelineEvent{88: {{Kind: raw.EventLabeled, ID: 1, At: at("09:20:00"), Label: "ready"}}},
		Evaluate: func(run raw.Run, files Files, set InputSet) Selection {
			return Select(Request{Workflow: run.Path, Revision: set.Tips[0], Event: ev, Files: files})
		}}
	p := Prove(run, rec)
	if p.Status != ContentProven || p.Proof.Bound.Branch != "main" || p.Proof.Bound.OpensBy != OpensAtEvent || !p.Proof.Bound.Opens.Equal(at("09:20:00")) {
		t.Fatalf("%s %s: %+v", p.Status, p.Detail, p.Proof)
	}
	var tips []string
	for _, candidate := range p.Proof.Candidates {
		tips = append(tips, candidate.Tip)
		tree, err := s.git.Tree(candidate.Tip)
		if err != nil || candidate.Tree != tree {
			t.Errorf("the candidate %s reads %s, not its own tree %s: the head is never merged", candidate.Tip, candidate.Tree, tree)
		}
	}
	if !slices.Equal(tips, []string{y, z}) {
		t.Errorf("candidates %v, want the tip in force at the event (y) and the one at the run's second (z)", tips)
	}
	// With no event of the run in the record, its bound has no lower end.
	rec.Timelines = nil
	if p := Prove(run, rec); p.Status != Incomplete || p.Reason != ReasonTargetTime {
		t.Errorf("%+v, want %s", p, ReasonTargetTime)
	}
}

func TestAQueueCreatedEventTakesItsSourcesRecordedCounterpart(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("1", 40), strings.Repeat("2", 40)
	branch := func(sha string) string { return "gh-readonly-queue/main/pr-7001-" + sha }
	group := func(id int64, sha, path string, created time.Time) raw.Run {
		return raw.Run{ID: id, Event: "merge_group", Path: path, HeadSHA: strings.Repeat(sha[:1], 39) + "f", HeadBranch: branch(sha), Attempt: 1,
			Created: created, Group: &raw.QueueGroup{Base: "main", PullRequest: 7001, BaseSHA: sha}}
	}
	merge := strings.Repeat("9", 40)
	runs := []raw.Run{
		group(12, second, ciWorkflow, at("10:20:00")), group(11, first, ciWorkflow, at("10:00:00")), group(13, first, ".github/workflows/pr-title.yaml", at("10:00:01")),
		{ID: 21, Event: "push", Path: ".github/workflows/release.yaml", HeadBranch: "main", HeadSHA: merge, Attempt: 1, Created: at("10:40:00")},
		{ID: 22, Event: "push", Path: ".github/workflows/release.yaml", HeadBranch: "main", HeadSHA: strings.Repeat("8", 40), Attempt: 1, Created: at("10:41:00")},
		{ID: 31, Event: "delete", Path: ".github/workflows/merge-group-removed.yaml", HeadBranch: "main", HeadSHA: merge, DisplayTitle: branch(first), Attempt: 1, Created: at("10:15:00")},
		{ID: 32, Event: "delete", Path: ".github/workflows/merge-group-removed.yaml", HeadBranch: "main", HeadSHA: merge, DisplayTitle: branch(second), Attempt: 1, Created: at("10:45:00")},
	}
	one, held := GroupCounterpart(runs, 7001, 1)
	if !held || one.Branch != branch(first) || len(one.Runs) != 2 || one.Runs[0].ID != 11 || one.Runs[1].ID != 13 {
		t.Fatalf("the first group takes %+v", one)
	}
	two, held := GroupCounterpart(runs, 7001, 2)
	if !held || two.Branch != branch(second) || len(two.Runs) != 1 || two.Runs[0].ID != 12 {
		t.Fatalf("the second group takes %+v", two)
	}
	if _, held := GroupCounterpart(runs, 7001, 3); held {
		t.Error("a third group took a counterpart the source never had")
	}
	if pushes := MergeCounterpart(runs, "main", merge); len(pushes) != 1 || pushes[0].ID != 21 {
		t.Errorf("the merge takes %+v", pushes)
	}
	if deletes := DeleteCounterpart(runs, one.Branch); len(deletes) != 1 || deletes[0].ID != 31 {
		t.Errorf("the first group's deletion takes %+v", deletes)
	}
	// Each counterpart is checked against its own proven revision: with merge_group removed from a
	// scratch copy of the second group's ci.yaml, that group starts no ci.yaml run.
	head := readFile(t, filepath.Join(repoRoot(), ".github", "workflows", "ci.yaml"))
	removed := strings.Replace(string(head), "  merge_group:\n    types: [checks_requested]\n", "", 1)
	if removed == string(head) {
		t.Fatal("ci.yaml no longer holds `merge_group: types: [checks_requested]`")
	}
	var asked []string
	files := revisionFiles{asked: &asked, files: map[string][]byte{}}
	files.files[one.Runs[0].HeadSHA+":"+ciWorkflow] = head
	files.files[two.Runs[0].HeadSHA+":"+ciWorkflow] = []byte(removed)
	ev := mergeGroupEvent(1, strings.Repeat("c", 40))
	rec := Record{Repository: repository, DefaultBranch: "main"}
	if taken := TakeCounterparts(one.Runs[:1], ev, rec, files); taken[0].Status != StatusRun {
		t.Errorf("the first group's ci.yaml run: %+v", taken[0])
	}
	if taken := TakeCounterparts(two.Runs, ev, rec, files); taken[0].Status != StatusNoRun {
		t.Errorf("without merge_group the second group's ci.yaml run is %s, want no run", taken[0].Status)
	}
}

func TestAnEventWithNoCounterpartIsEvaluatedOnItsOwnTree(t *testing.T) {
	t.Parallel()
	s := newScratch(t)
	root := s.commit("", map[string]string{"README.md": "root\n", "a.txt": "a\n"}, at("08:00:00"))
	head := s.commit(root, map[string]string{"b.txt": "head\n"}, at("08:30:00"))
	ready := s.commit(root, map[string]string{"README.md": "main at ready\n"}, at("09:00:00"))
	later := s.commit(ready, map[string]string{"README.md": "main later\n"}, at("09:30:00"))
	activity := []raw.Activity{
		move(1, "main", zeroSHA, root, at("08:00:00"), "branch_creation"),
		move(2, "main", root, ready, at("09:00:00"), "push"),
		move(3, "main", ready, later, at("09:30:00"), "push"),
	}
	own := BuildOwnTree(s.git, activity, "main", []string{head}, at("09:10:00"))
	if own.Status != StatusRun || own.Base != ready {
		t.Fatalf("the source that never entered the queue: %+v; want main at its ready second", own)
	}
	parents, err := s.git.Parents(own.Commit)
	if err != nil || !slices.Equal(parents, []string{ready, head}) {
		t.Fatalf("the own tree's commit has parents %v, %v", parents, err)
	}
	tree, clean, err := s.git.MergeTree(ready, head)
	if err != nil || !clean || tree != own.Tree {
		t.Errorf("the own tree %s, the merge %s (%v, %v)", own.Tree, tree, clean, err)
	}
	need := own.Need(repository)
	if need.Kind != NeedNoCounterpart || need.Tree != own.Commit || *need.Base != ready {
		t.Errorf("its generator need %+v, want an event run at its tree against %s", need, ready)
	}
	if _, err := filtersInput(t).Find(need); err == nil {
		t.Error("another run's filters answered the own tree's need")
	}
	// A merge that conflicts is incomplete, named.
	conflict := s.commit(root, map[string]string{"README.md": "head's own\n"}, at("08:40:00"))
	if own := BuildOwnTree(s.git, activity, "main", []string{conflict}, at("09:10:00")); own.Status != StatusIncomplete || !strings.HasPrefix(own.Reason, ReasonMergeConflict) {
		t.Errorf("a conflicting merge: %+v", own)
	}
	// A group of several entries needs an aggregate tree and capture no preparation is decided for.
	if own := BuildOwnTree(s.git, activity, "main", []string{head, conflict}, at("09:10:00")); own.Status != StatusIncomplete || !strings.HasPrefix(own.Reason, ReasonAggregateCapture) {
		t.Errorf("a group of two entries: %+v", own)
	}
}

func TestEachModeEmitsItsSelectedWorkloadCommit(t *testing.T) {
	t.Parallel()
	b := newScratchBound(t, baseFiles(), []map[string]string{{"README.md": "one\n"}}, map[string]string{"docs/x.md": "x\n"})
	proof := b.prove(t, []string{"docs/x.md"})
	if proof.Status != ContentProven {
		t.Fatalf("the scratch proof is %s: %s", proof.Status, proof.Detail)
	}
	recorded := strings.Repeat("4", 40)
	final := b.s.commit(b.tips[0], map[string]string{"README.md": "final\n"}, at("12:00:00"))
	exact := Provenance{Repository: repository, Run: 1, Status: Exact, WorkflowRevision: &Revision{Commit: recorded, Source: SourceReferenced}}
	proven := Provenance{Repository: repository, Run: 2, Status: ContentProven, Proof: &proof}
	// Recorded-schedule mode keeps each recorded proof as it is and names no commit it did not record.
	if template := TemplateOf(exact); template.Revision != recorded || template.Status != Exact {
		t.Errorf("the recorded exact run keeps %+v", template)
	}
	if template := TemplateOf(proven); template.Revision != "" || template.Status != ContentProven || template.Proof != &proof {
		t.Errorf("the recorded content-proven run keeps %+v", template)
	}
	if _, err := WorkloadFor(ModeRecordedSchedule, exact, nil); err == nil {
		t.Error("recorded-schedule mode made a simulated run")
	}
	workloads := PrepareWorkloads([]Provenance{exact, proven}, final, b.s.git)
	again := PrepareWorkloads([]Provenance{exact, proven}, final, b.s.git)
	// Candidate mode runs the final workload commit, whatever its template names.
	for _, source := range []Provenance{exact, proven} {
		w, err := WorkloadFor(ModeCandidate, source, workloads)
		if err != nil || w.Commit != final || w.RevisionStatus != Exact || w.Provenance != SourceSimulated || w.Template.Run != source.Run ||
			w.Template.Status != source.Status {
			t.Errorf("candidate from run %d: %+v, %v", source.Run, w, err)
		}
	}
	// Simulated historical mode runs the counterpart's recorded commit where it is exact.
	if w, err := WorkloadFor(ModeSimulatedHistorical, exact, workloads); err != nil || w.Commit != recorded || w.Prepared != nil {
		t.Errorf("historical from the exact run: %+v, %v", w, err)
	}
	// Where the source's proof names no commit, a deterministic model commit from the bound's
	// earliest base merged with the head, and the source proof unchanged inside the template.
	w, err := WorkloadFor(ModeSimulatedHistorical, proven, workloads)
	if err != nil || w.Prepared == nil || w.Commit != w.Prepared.Commit || w.RevisionStatus != Exact || w.Template.Proof != &proof || w.Template.Revision != "" {
		t.Fatalf("historical from the content-proven run: %+v, %v", w, err)
	}
	if !slices.Equal(w.Prepared.Parents, []string{b.root, b.head}) || w.Prepared.Identity != PreparedIdentity || !w.Prepared.At.Equal(proof.Bound.Closes) {
		t.Errorf("the model commit was prepared as %+v", w.Prepared)
	}
	if again[HistoricalKey(2)].Commit != w.Commit {
		t.Errorf("one preparation made %s and %s", w.Commit, again[HistoricalKey(2)].Commit)
	}
	// Each group's mapping takes that run's exact commit, never its template's proof.
	if revision, err := MappingRevision(w); err != nil || revision != w.Commit {
		t.Errorf("the mapping takes %s, %v", revision, err)
	}
	copied := w
	copied.RevisionStatus, copied.Commit = w.Template.Status, w.Template.Revision
	if _, err := MappingRevision(copied); err == nil {
		t.Error("a run that copied its template's status and revision was mapped")
	}
}
