package selection

//ci:reads .github/workflows/*.yaml TestTheChangesJobGatesEachEvent and the selection tests evaluate the head's ci.yaml, e2e.yaml and merge-group-removed.yaml with the calls they make
//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** TestTheSelectionOfARecordedEventMatchesItsRecordedJobs reads each recorded run's jobs from its captured listing

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// finalHead is the final workload head the filter fixtures were generated at; the workspace's
// .github/workflows hold its workflows.
const (
	finalHead  = "d2be904b3782997453a94aa02f696d46a20c3af4"
	repository = "cybermonklabs/legion"
	ciWorkflow = ".github/workflows/ci.yaml"
)

// evaluateInventoryMember is the inventory's adapter (inventoryEvaluateExpression): a context of
// contexts.json as a Scope, with the job's needs, steps, inputs and matrix strict, read through the
// evaluator as the member's field reads it.
func evaluateInventoryMember(member expressionMember, context expressionContext) (any, error) {
	scope := &Scope{Contexts: map[string]any{}, Status: Status{
		NeedsSucceeded: context.Status == "success", Cancelled: context.Status == "cancelled", Failed: context.Status == "failure"}}
	for name, value := range context.Values {
		switch name {
		case "inputs", "matrix", "needs", "steps":
			object, _ := value.(map[string]any)
			scope.Contexts[name] = Strict(object)
		default:
			scope.Contexts[name] = value
		}
	}
	switch {
	case member.Field == "if":
		return Condition(member.Text, scope, true)
	case strings.HasSuffix(member.Field, ".cancel-in-progress"):
		return Flag(member.Text, member.YAMLTag, scope)
	case member.Field == "oracle":
		return EvaluateExpression(member.Text, scope)
	}
	return Text(member.Text, scope)
}

func repoRoot() string { return filepath.Join("..", "..", "..", "..", "..", "..") }

// dirFiles reads workflow files from a directory that holds a tree's .github/workflows, whatever
// revision is asked: the head's own (the repository root) or a fixture's at its proven revision.
type dirFiles string

func (d dirFiles) Workflow(_, path, _ string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), filepath.FromSlash(path)))
}

// revisionFiles serves files by path and revision, for a test that holds two revisions apart, and
// remembers each revision it was asked for.
type revisionFiles struct {
	files map[string][]byte
	asked *[]string
}

func (f revisionFiles) Workflow(_, path, revision string) ([]byte, error) {
	*f.asked = append(*f.asked, revision+":"+path)
	data, held := f.files[revision+":"+path]
	if !held {
		return nil, errors.New("absent: " + revision + ":" + path)
	}
	return data, nil
}

// overlayFiles is a test's own scratch copies of some files over another source.
type overlayFiles struct {
	base  Files
	files map[string][]byte
}

func (f overlayFiles) Workflow(repo, path, revision string) ([]byte, error) {
	if data, held := f.files[path]; held {
		return data, nil
	}
	return f.base.Workflow(repo, path, revision)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func filtersInput(t *testing.T) SelectionInput {
	t.Helper()
	in, err := BuildSelectionInput(filepath.Join("testdata", "filters"))
	if err != nil {
		t.Fatalf("the filter fixtures: %v", err)
	}
	return in
}

func entryOf(t *testing.T, in SelectionInput, directory string) *Entry {
	t.Helper()
	for i := range in.Entries {
		if in.Entries[i].Directory == directory {
			return &in.Entries[i]
		}
	}
	t.Fatalf("no filter fixture %s", directory)
	return nil
}

// fixedChanges is a changes job input that reads entry for the event's paths, its filter base the
// one the entry was generated against.
func fixedChanges(t *testing.T, entry *Entry, paths []string) *Changes {
	t.Helper()
	record, err := entry.Record()
	if err != nil {
		t.Fatal(err)
	}
	return &Changes{Paths: paths, PathsRead: true, RecordedBase: record.BaseCommit,
		Resolve: func(string) (*Entry, error) { return entry, nil }}
}

func pullRequestEvent(action string, number int, labels []string, draft bool) Event {
	names := make([]any, len(labels))
	for i, label := range labels {
		names[i] = map[string]any{"name": label}
	}
	return Event{Repository: repository, Name: "pull_request", Action: action, Ref: "refs/pull/" + strconv.Itoa(number) + "/merge",
		SHA: strings.Repeat("a", 40), RunID: "9001", Attempt: 1, Branch: "main", BranchRead: true,
		Payload: map[string]any{"action": action, "repository": map[string]any{"default_branch": "main"},
			"pull_request": map[string]any{"number": float64(number), "draft": draft, "labels": names,
				"head": map[string]any{"repo": map[string]any{"id": float64(1)}}, "base": map[string]any{"repo": map[string]any{"id": float64(1)}},
				"changed_files": float64(1), "additions": float64(1), "deletions": float64(0)}}}
}

func mergeGroupEvent(attempt int, head string) Event {
	return Event{Repository: repository, Name: "merge_group", Action: "checks_requested",
		Ref: "refs/heads/gh-readonly-queue/main/pr-101-" + strings.Repeat("b", 40), SHA: head, RunID: "9002", Attempt: attempt,
		Branch: "main", BranchRead: true, Payload: map[string]any{"action": "checks_requested",
			"repository":  map[string]any{"default_branch": "main"},
			"merge_group": map[string]any{"head_sha": head, "base_sha": strings.Repeat("c", 40)}}}
}

func selectCI(t *testing.T, ev Event, changes *Changes) Selection {
	t.Helper()
	return Select(Request{Workflow: ciWorkflow, Revision: finalHead, Event: ev, Files: dirFiles(repoRoot()), Changes: changes})
}

func jobStatus(sel Selection, key string) string {
	if job := sel.Job(key); job != nil {
		return job.Status
	}
	return "absent"
}

func TestTheChangesJobGatesEachEvent(t *testing.T) {
	t.Parallel()
	in := filtersInput(t)
	self := entryOf(t, in, "final-head-self")
	daemon := []string{"packages/daemon/internal/sim/run.go"}
	docs := []string{"docs/site/src/content/docs/legion/simulator.md"}
	legs := []string{"daemon-go / daemon-go (leg 1)", "daemon-go / daemon-go (leg 2)", "daemon-go / daemon-go (leg 3)",
		"daemon-go / daemon-go-race (leg 1)", "daemon-go / daemon-go-race (leg 2)", "daemon-go / daemon-go-race (leg 3)", "daemon-go / daemon-go-race (leg 4)"}
	for _, row := range []struct {
		name  string
		event Event
		paths []string
		want  string
	}{
		{"a merge group's daemon change", mergeGroupEvent(1, finalHead), daemon, JobSelected},
		{"a merge group's docs-only change", mergeGroupEvent(1, finalHead), docs, JobSkipped},
		{"a pull request's daemon change without the lane label", pullRequestEvent("synchronize", 101, nil, false), daemon, JobSkipped},
		{"a pull request's daemon change with lane:daemon_go_tests", pullRequestEvent("synchronize", 101, []string{"lane:daemon_go_tests"}, false), daemon, JobSelected},
	} {
		t.Run(row.name, func(t *testing.T) {
			sel := selectCI(t, row.event, fixedChanges(t, self, row.paths))
			if got := jobStatus(sel, "daemon-go"); got != row.want {
				t.Fatalf("daemon-go is %s, want %s (incomplete: %v)", got, row.want, sel.Incomplete)
			}
			names := sel.Names()
			for _, leg := range legs {
				if slices.Contains(names, leg) != (row.want == JobSelected) {
					t.Errorf("%s selected = %v, want %v", leg, slices.Contains(names, leg), row.want == JobSelected)
				}
			}
			if sel.Filters == nil || sel.Filters.Directory != "final-head-self" || sel.Filters.Label != Precise {
				t.Errorf("the selection read %+v, want final-head-self, precise", sel.Filters)
			}
		})
	}
	// A revision whose base step runs edited-migrations-base.sh for a merge group measures the
	// change from main as that step reads it: main moved from m0 to q after the group was made,
	// so the step at 12:03 reads q, and a step before the move would have read m0.
	t.Run("the filter base is main at the base step's time", func(t *testing.T) {
		s := newScratch(t)
		m0 := s.commit("", map[string]string{"README.md": "m0\n"}, at("12:00:00"))
		q := s.commit(m0, map[string]string{"a.txt": "earlier entry\n"}, at("12:00:30"))
		group := s.commit(q, map[string]string{"b.txt": "this entry\n"}, at("12:01:00"))
		activity := []raw.Activity{
			{ID: 1, Before: zeroSHA, After: m0, Ref: "refs/heads/main", At: at("12:00:00"), Type: "branch_creation"},
			{ID: 2, Before: m0, After: q, Ref: "refs/heads/main", At: at("12:02:00"), Type: "merge_queue_merge"},
		}
		tipAt := func(moment time.Time) (string, bool) { return TipAt(activity, "main", moment) }
		w, err := ParseWorkflow(ciWorkflow, readFile(t, filepath.Join("testdata", "filters", "merge-group-47635160871", "workflows", ".github", "workflows", "ci.yaml")))
		if err != nil {
			t.Fatal(err)
		}
		ev := mergeGroupEvent(1, group)
		for _, step := range []struct {
			at   time.Time
			want string
		}{{at("12:03:00"), q}, {at("12:01:30"), m0}} {
			base, err := FilterBase(w, ev, BaseAtStep(s.git, group, tipAt, step.at))
			if err != nil || base != step.want {
				t.Errorf("the base step at %s reads %s, %v; want %s", step.at.Format(time.TimeOnly), base, err, step.want)
			}
		}
	})
}

func TestADraftPullRequestSelectsOnlyTheUngatedJobs(t *testing.T) {
	t.Parallel()
	self := entryOf(t, filtersInput(t), "final-head-self")
	sel := selectCI(t, pullRequestEvent("synchronize", 101, nil, true), fixedChanges(t, self, []string{"packages/daemon/internal/sim/run.go"}))
	// The draft skips changes and every job its outputs gate; changelog-fragments reads only the
	// event, and ci-ok runs always().
	want := []string{"changelog-fragments", "ci-ok"}
	if got := sel.Names(); !slices.Equal(got, want) {
		t.Fatalf("a draft selects %v, want %v (incomplete: %v)", got, want, sel.Incomplete)
	}
	if got := jobStatus(sel, "changes"); got != JobSkipped {
		t.Errorf("changes is %s on a draft, want skipped", got)
	}
}

func TestASecondAttemptSkipsTheChangesJob(t *testing.T) {
	t.Parallel()
	self := entryOf(t, filtersInput(t), "final-head-self")
	for attempt, want := range map[int]string{1: JobSelected, 2: JobSkipped} {
		sel := selectCI(t, mergeGroupEvent(attempt, finalHead), fixedChanges(t, self, []string{"README.md"}))
		if got := jobStatus(sel, "changes"); got != want {
			t.Errorf("attempt %d: changes is %s, want %s", attempt, got, want)
		}
	}
}

func labeledEvent(label string) Event {
	ev := pullRequestEvent("labeled", 101, []string{label}, false)
	ev.Payload["label"] = map[string]any{"name": label}
	return ev
}

func TestTheE2eLabelGatesItsSelectJob(t *testing.T) {
	t.Parallel()
	e2e := ".github/workflows/e2e.yaml"
	for _, row := range []struct {
		name  string
		event Event
		want  string
	}{
		{"a push to the pull request", pullRequestEvent("synchronize", 101, nil, false), "absent"},
		{"the e2e label", labeledEvent("e2e"), JobSelected},
		{"another label", labeledEvent("docs"), JobSkipped},
	} {
		sel := Select(Request{Workflow: e2e, Revision: finalHead, Event: row.event, Files: dirFiles(repoRoot())})
		if got := jobStatus(sel, "select"); got != row.want {
			t.Errorf("%s: select is %s, want %s (status %s, %v)", row.name, got, row.want, sel.Status, sel.Trigger)
		}
		if row.want == "absent" && sel.Status != StatusNoRun {
			t.Errorf("%s: e2e.yaml's selection is %s, want no run", row.name, sel.Status)
		}
	}
}

func TestTheRemovalWorkflowRunsOnAQueueBranchDelete(t *testing.T) {
	t.Parallel()
	removal := ".github/workflows/merge-group-removed.yaml"
	for _, row := range []struct {
		ref, refType, want string
	}{
		{"gh-readonly-queue/main/pr-6862-c8826048bcb118258f2680a6ff18b54c021ee168", "branch", JobSelected},
		{"gh-readonly-queue/main/pr-6862-c8826048bcb118258f2680a6ff18b54c021ee168", "tag", JobSkipped},
		{"feature/removed", "branch", JobSkipped},
	} {
		ev := Event{Repository: repository, Name: "delete", Ref: "refs/heads/main", SHA: strings.Repeat("d", 40), RunID: "9003", Attempt: 1,
			Payload: map[string]any{"ref": row.ref, "ref_type": row.refType, "repository": map[string]any{"default_branch": "main"}}}
		sel := Select(Request{Workflow: removal, Revision: finalHead, Event: ev, Files: dirFiles(repoRoot())})
		if got := jobStatus(sel, "cancel-removed-group"); got != row.want {
			t.Errorf("a delete of %s %s: cancel-removed-group is %s, want %s", row.refType, row.ref, got, row.want)
		}
	}
}

const staticMatrix = `name: Static
on:
  pull_request:
jobs:
  build:
    runs-on: ubuntu-24.04
    strategy:
      matrix:
        os: [linux, mac]
        go: [1, 2]
        exclude:
          - os: mac
            go: 1
        include:
          - os: linux
            go: 2
            extra: x
          - os: windows
            go: 3
    steps:
      - run: "true"
`

func TestReusableAndStaticMatricesExpand(t *testing.T) {
	t.Parallel()
	t.Run("a static matrix expands to its legs in axis order", func(t *testing.T) {
		files := overlayFiles{base: dirFiles(repoRoot()), files: map[string][]byte{".github/workflows/static.yaml": []byte(staticMatrix)}}
		sel := Select(Request{Workflow: ".github/workflows/static.yaml", Revision: finalHead, Event: pullRequestEvent("opened", 101, nil, false), Files: files})
		// The product of os and go, less mac/1, with linux/2 taking extra and windows/3 a leg of its own.
		want := []string{"build (linux, 1)", "build (linux, 2, x)", "build (mac, 2)", "build (windows, 3)"}
		if got := sel.Names(); !slices.Equal(got, want) {
			t.Errorf("legs %v, want %v", got, want)
		}
	})
	t.Run("a reusable job is named caller / job at its referenced revision", func(t *testing.T) {
		older := strings.Repeat("e", 40)
		head, err := os.ReadFile(filepath.Join(repoRoot(), ".github", "workflows", "ci-job-daemon-go.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		// The referenced revision's copy of the called file runs two legs where the head's runs three.
		called := strings.Replace(string(head), "leg: [1, 2, 3]", "leg: [1, 2]", 1)
		if called == string(head) {
			t.Fatal("ci-job-daemon-go.yaml's daemon-go-legs matrix is no longer leg: [1, 2, 3]")
		}
		var asked []string
		files := revisionFiles{asked: &asked, files: map[string][]byte{}}
		files.files[finalHead+":"+ciWorkflow] = readFile(t, filepath.Join(repoRoot(), ".github", "workflows", "ci.yaml"))
		files.files[older+":.github/workflows/ci-job-daemon-go.yaml"] = []byte(called)
		self := entryOf(t, filtersInput(t), "final-head-self")
		sel := Select(Request{Workflow: ciWorkflow, Revision: finalHead, Event: mergeGroupEvent(1, finalHead), Files: files,
			Changes:    fixedChanges(t, self, []string{"packages/daemon/internal/sim/run.go"}),
			Referenced: []raw.ReferencedWorkflow{{Path: repository + "/.github/workflows/ci-job-daemon-go.yaml@" + older, Ref: "refs/heads/main", SHA: older}}})
		var daemon []string
		for _, name := range sel.Names() {
			if strings.HasPrefix(name, "daemon-go / ") {
				daemon = append(daemon, name)
			}
		}
		want := []string{"daemon-go / daemon-go (leg 1)", "daemon-go / daemon-go (leg 2)", "daemon-go / daemon-go-race (leg 1)",
			"daemon-go / daemon-go-race (leg 2)", "daemon-go / daemon-go-race (leg 3)", "daemon-go / daemon-go-race (leg 4)"}
		if !slices.Equal(daemon, want) {
			t.Errorf("daemon-go's jobs %v, want %v", daemon, want)
		}
		if slices.Contains(asked, finalHead+":.github/workflows/ci-job-daemon-go.yaml") {
			t.Error("the called file was read at the head, not at its referenced revision")
		}
	})
}

func TestADynamicMatrixWithNoRunIsIncomplete(t *testing.T) {
	t.Parallel()
	e2e := ".github/workflows/e2e.yaml"
	headData := readFile(t, filepath.Join(repoRoot(), ".github", "workflows", "e2e.yaml"))
	head, err := ParseWorkflow(e2e, headData)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := GeneratorDigest(head, "proof")
	if err != nil {
		t.Fatal(err)
	}
	// An older revision whose generating step ran another script records its legs under its own digest.
	changed := strings.Replace(string(headData), "run: .github/scripts/select-e2e-proofs.sh", "run: .github/scripts/select-e2e-proofs-old.sh", 1)
	if changed == string(headData) {
		t.Fatal("e2e.yaml's read step no longer runs select-e2e-proofs.sh")
	}
	older, err := ParseWorkflow(e2e, []byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	olderDigest, err := GeneratorDigest(older, "proof")
	if err != nil || olderDigest == digest {
		t.Fatalf("the changed step's digest %s equals the head's (%v)", olderDigest, err)
	}
	recorded := map[MatrixKey]RecordedMatrix{{Workflow: e2e, Job: "proof", Generator: olderDigest}: {Run: 1, Names: []string{"child-adoption"}}}
	sel := Select(Request{Workflow: e2e, Revision: finalHead, Event: labeledEvent("e2e"), Files: dirFiles(repoRoot()), Matrices: recorded})
	if got := jobStatus(sel, "proof"); got != JobIncomplete || sel.Status != StatusIncomplete {
		t.Fatalf("proof is %s and the selection %s, want both incomplete", got, sel.Status)
	}
	// A run of the head's own step records its legs, and they stand.
	recorded[MatrixKey{Workflow: e2e, Job: "proof", Generator: digest}] = RecordedMatrix{Run: 2, Names: []string{"child-adoption", "pool-port"}}
	sel = Select(Request{Workflow: e2e, Revision: finalHead, Event: labeledEvent("e2e"), Files: dirFiles(repoRoot()), Matrices: recorded})
	if got := sel.Names(); !slices.Equal(got, []string{"select", "child-adoption", "pool-port"}) || sel.Status != StatusRun {
		t.Errorf("with the head's run recorded: %v (%s), want select, child-adoption, pool-port", got, sel.Status)
	}
}

func TestFailOpenAndForcedFiltersSelect(t *testing.T) {
	t.Parallel()
	in := filtersInput(t)
	t.Run("fail open", func(t *testing.T) {
		entry := entryOf(t, in, "final-head-fail-open")
		docsOnly := []string{"docs/plans/README.md"}
		req := Request{Workflow: ciWorkflow, Revision: finalHead, Event: mergeGroupEvent(1, finalHead), Files: dirFiles(repoRoot()),
			Changes: fixedChanges(t, entry, docsOnly)}
		sel := Select(req)
		if sel.Filters == nil || sel.Filters.Label != FailOpen {
			t.Fatalf("the selection read %+v, want fail_open", sel.Filters)
		}
		// docs/plans/README.md matches no precise filter of the head, yet every filter is '**'.
		for _, key := range []string{"daemon-go", "envoy-go", "docs", "text-checks", "test", "typecheck", "dispatch-browser", "ci-filters", "airlock-lean"} {
			if got := jobStatus(sel, key); got != JobSelected {
				t.Errorf("%s is %s under the fail-open filters, want selected", key, got)
			}
		}
		outputs, gaps := ChangesOutputs(req)
		if outputs["matched_filters"] != "all" || len(gaps) != 0 {
			t.Errorf("matched_filters is %q (%v), want all", outputs["matched_filters"], gaps)
		}
	})
	t.Run("a partial FORCED file", func(t *testing.T) {
		entry := entryOf(t, in, "forced-partial")
		for _, row := range []struct {
			paths    []string
			selected []string
			skipped  []string
		}{
			// envoy_go_build and text_checks are '**'; no precise filter matches docs/plans/README.md.
			{[]string{"docs/plans/README.md"}, []string{"envoy-go-build", "text-checks"}, []string{"daemon-go", "envoy-go", "docs"}},
			// The precise daemon_go_tests matches the daemon's own path as written.
			{[]string{"packages/daemon/internal/sim/run.go"}, []string{"envoy-go-build", "text-checks", "daemon-go"}, []string{"docs"}},
		} {
			sel := Select(Request{Workflow: ciWorkflow, Revision: finalHead, Event: mergeGroupEvent(1, finalHead), Files: dirFiles(repoRoot()),
				Changes: fixedChanges(t, entry, row.paths)})
			if sel.Filters == nil || sel.Filters.Label != Forced {
				t.Fatalf("the selection read %+v, want forced", sel.Filters)
			}
			for _, key := range row.selected {
				if got := jobStatus(sel, key); got != JobSelected {
					t.Errorf("%v: %s is %s, want selected", row.paths, key, got)
				}
			}
			for _, key := range row.skipped {
				if got := jobStatus(sel, key); got != JobSkipped {
					t.Errorf("%v: %s is %s, want skipped", row.paths, key, got)
				}
			}
		}
	})
}

func TestACopyReadsItsGeneratorRunByBaseKind(t *testing.T) {
	t.Parallel()
	in := filtersInput(t)
	inputsList := strings.Fields(*entryOf(t, in, "final-head-self").Inputs)
	// PR #6396 changed package.json: a resolution file, so its copy reads the event run whose base
	// is the final head with that change reversed (6e167c86, made in the generator's clone).
	if event, touched := CopyReadsEvent([]string{"package.json", "docs/plans/README.md"}, inputsList); !event || !slices.Equal(touched, []string{"package.json"}) {
		t.Fatalf("a package.json change reads an event run = %v (%v), want true (package.json)", event, touched)
	}
	reversed := "6e167c869564fa63b294a954b9a84248e5af654a"
	entry, err := in.Find(Need{Kind: NeedCopy, Repository: repository, Tree: finalHead, Base: &reversed})
	if err != nil || entry.Directory != "final-head-event-package-json" {
		t.Fatalf("the copy's event need finds %v, %v; want final-head-event-package-json", entry, err)
	}
	// A docs-only copy touches nothing the filters are computed with and reads the self run.
	if event, _ := CopyReadsEvent([]string{"docs/plans/README.md"}, inputsList); event {
		t.Fatal("a docs-only change reads an event run")
	}
	need, gap := CopyNeed(nil, repository, finalHead, "", "", []string{"docs/plans/README.md"}, inputsList, time.Time{})
	if gap != "" {
		t.Fatal(gap)
	}
	if entry, err := in.Find(need); err != nil || entry.Directory != "final-head-self" {
		t.Fatalf("the docs-only copy finds %v, %v; want final-head-self", entry, err)
	}
	// A reverse that does not apply, over a scratch repository: the final head rewrote the line the
	// source added, so taking the source's change back out of it conflicts.
	s := newScratch(t)
	base := s.commit("", map[string]string{"package.json": "{\"name\": \"base\"}\n"}, at("10:00:00"))
	source := s.commit(base, map[string]string{"package.json": "{\"name\": \"source\"}\n"}, at("10:01:00"))
	final := s.commit(source, map[string]string{"package.json": "{\"name\": \"final\"}\n"}, at("10:02:00"))
	if _, gap := CopyNeed(s.git, repository, final, base, source, []string{"package.json"}, inputsList, at("10:03:00")); !strings.HasPrefix(gap, ReasonMergeConflict) {
		t.Errorf("a reverse that does not apply gives %q, want %s", gap, ReasonMergeConflict)
	}
	// And one that applies is a local commit of the final head with the change taken back out.
	other := s.commit(source, map[string]string{"README.md": "final\n"}, at("10:02:30"))
	need, gap = CopyNeed(s.git, repository, other, base, source, []string{"package.json"}, inputsList, at("10:03:00"))
	if gap != "" || need.Kind != NeedCopy || need.Base == nil {
		t.Fatalf("a reverse that applies gives %+v, %q", need, gap)
	}
	if blob, _, _ := s.git.Blob(*need.Base, "package.json"); blob != raw.BlobSHA([]byte("{\"name\": \"base\"}\n")) {
		t.Errorf("the reversed base's package.json is %s, want the base's", blob)
	}
}

// copyFixture copies a filter fixture's files into a directory of its own under root, with its
// run.json rewritten by edit, for a row that refuses a mutated record.
func copyFixture(t *testing.T, root, directory string, edit func(map[string]any)) {
	t.Helper()
	from := filepath.Join("testdata", "filters", directory)
	to := filepath.Join(root, directory)
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{OutFile, ComputedFile, ComputedInputs, GitHubOutputFile, LogFile} {
		data, err := os.ReadFile(filepath.Join(from, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var record map[string]any
	if err := json.Unmarshal(readFile(t, filepath.Join(from, RunFile)), &record); err != nil {
		t.Fatal(err)
	}
	edit(record)
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(to, RunFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTheSelectionInputRecordsItsRunsWhole(t *testing.T) {
	t.Parallel()
	in := filtersInput(t)
	for _, entry := range in.Entries {
		if want := string(readFile(t, filepath.Join("testdata", "filters", entry.Directory, RunFile))); entry.RunJSON != want {
			t.Errorf("%s keeps another run.json than its own", entry.Directory)
		}
	}
	for _, row := range []struct {
		name, directory string
		edit            func(map[string]any)
	}{
		{"a self run whose two commits differ", "final-head-self", func(r map[string]any) { r["base_commit"] = strings.Repeat("1", 40) }},
		{"an event run whose base is its head", "final-head-event-package-json", func(r map[string]any) { r["base_commit"] = r["tree_commit"] }},
		{"a run with no precision label", "final-head-self", func(r map[string]any) { r["precision_label"] = "" }},
		{"a label <out>'s first line does not state", "final-head-self", func(r map[string]any) { r["precision_label"] = Forced }},
	} {
		root := t.TempDir()
		copyFixture(t, root, row.directory, row.edit)
		if _, err := BuildSelectionInput(root); err == nil {
			t.Errorf("%s was accepted", row.name)
		}
	}
	// A fail-open run is kept, but no replay reads it; a precise one is read as it is.
	if err := entryOf(t, in, "final-head-fail-open").Replayable(); err == nil {
		t.Error("a fail_open run is replayable")
	}
	if err := entryOf(t, in, "final-head-self").Replayable(); err != nil {
		t.Error(err)
	}
	// The committed filters file of 58f30a67 answers its recorded run's need, never a need of a
	// generator run.
	committed, err := entryOf(t, in, "merge-group-44994579769").Record()
	if err != nil || committed.PrecisionLabel != Committed || committed.BaseKind != BaseCommitted {
		t.Fatalf("merge-group-44994579769 reads as %+v, %v", committed, err)
	}
	if _, err := in.Find(*committed.Need); err != nil {
		t.Error(err)
	}
	generator := *committed.Need
	generator.Kind = NeedCandidate
	if _, err := in.Find(generator); err == nil {
		t.Error("a committed filters file answered a generator run's need")
	}
	// The file round-trips byte for byte, and a copy indented otherwise is refused.
	dir := t.TempDir()
	first, err := WriteSelectionInput(filepath.Join(dir, "first.json"), in)
	if err != nil {
		t.Fatal(err)
	}
	read, digest, err := ReadSelectionInput(filepath.Join(dir, "first.json"))
	if err != nil || digest != first {
		t.Fatalf("read back %s, %v; want %s", digest, err, first)
	}
	second, err := WriteSelectionInput(filepath.Join(dir, "second.json"), read)
	if err != nil || second != first || string(readFile(t, filepath.Join(dir, "second.json"))) != string(readFile(t, filepath.Join(dir, "first.json"))) {
		t.Fatalf("the second write differs: %s, %v", second, err)
	}
	var loose any
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "first.json")), &loose); err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(loose)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compact.json"), compact, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadSelectionInput(filepath.Join(dir, "compact.json")); err == nil {
		t.Error("a copy that is not the canonical encoding was accepted")
	}
}

func TestAGeneratorRunIsReusedOnlyForIdenticalInputs(t *testing.T) {
	t.Parallel()
	base, err := ParseRunRecord(readFile(t, filepath.Join("testdata", "filters", "final-head-self", RunFile)))
	if err != nil {
		t.Fatal(err)
	}
	clone := func(edit func(*RunRecord)) RunRecord {
		data, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		var r RunRecord
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		edit(&r)
		return r
	}
	computed := "/tmp/ci-filters-base"
	otherBase, otherTree := strings.Repeat("2", 40), strings.Repeat("3", 40)
	needs := []RunRecord{
		base,
		clone(func(r *RunRecord) { r.TreeCommit = strings.Repeat("4", 40); r.Need.Kind = NeedCopy }), // another commit of the same trees
		clone(func(r *RunRecord) { r.Toolchain.Go = "go version go1.27.2 linux/amd64" }),
		clone(func(r *RunRecord) { r.Environment["CI_FILTERS_BASE_COMPUTED"] = &computed }),
		clone(func(r *RunRecord) {
			r.BaseKind, r.BaseCommit, r.BaseTreeHash = BaseEvent, &otherBase, &otherTree
			r.Environment["CI_FILTERS_BASE"] = &otherBase
		}),
		clone(func(r *RunRecord) { r.GeneratorBlobs.Check = strings.Repeat("5", 40) }),
	}
	want := [][]int{{0, 1}, {2}, {3}, {4}, {5}}
	got := PlanRuns(needs)
	if len(got) != len(want) {
		t.Fatalf("plan %v, want %v", got, want)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("plan %v, want %v", got, want)
		}
	}
}

func TestConcurrencyGroupsAreEvaluated(t *testing.T) {
	t.Parallel()
	group := func(ev Event) Group {
		sel := selectCI(t, ev, nil)
		if sel.Concurrency == nil {
			t.Fatalf("no workflow group for %s: %v", ev.Name, sel.Incomplete)
		}
		return *sel.Concurrency
	}
	first, second := pullRequestEvent("opened", 9101, nil, false), pullRequestEvent("synchronize", 9101, nil, false)
	if a, b := group(first), group(second); a != b || a != (Group{Group: "ci-9101", CancelInProgress: true}) {
		t.Errorf("two pull_request events of one copy: %+v and %+v, want ci-9101 cancelling both", a, b)
	}
	groupHead := strings.Repeat("f", 40)
	if got := group(mergeGroupEvent(1, groupHead)); got != (Group{Group: "ci-" + groupHead, CancelInProgress: false}) {
		t.Errorf("a merge group's group is %+v, want its commit", got)
	}
	// Two copies of one source are two pull requests, each numbered its own.
	if a, b := group(pullRequestEvent("opened", 9101, nil, false)), group(pullRequestEvent("opened", 9102, nil, false)); a.Group == b.Group {
		t.Errorf("two copies share the group %s", a.Group)
	}
}

func TestAnUnreadPathSetIsIncomplete(t *testing.T) {
	t.Parallel()
	self := entryOf(t, filtersInput(t), "final-head-self")
	unread := &Changes{PathsGap: "the head's path set was not read (PathSet -1)", RecordedBase: fixedChanges(t, self, nil).RecordedBase,
		Resolve: func(string) (*Entry, error) { return self, nil }}
	sel := selectCI(t, mergeGroupEvent(1, finalHead), unread)
	if sel.Status != StatusIncomplete || jobStatus(sel, "daemon-go") != JobIncomplete {
		t.Fatalf("an unread path set selects %s with daemon-go %s, want both incomplete", sel.Status, jobStatus(sel, "daemon-go"))
	}
	named := false
	for _, gap := range sel.Incomplete {
		named = named || strings.Contains(gap.Reason, "PathSet -1")
	}
	if !named {
		t.Errorf("no gap names the unread path set: %v", sel.Incomplete)
	}
	// A push that a paths filter reads is incomplete, never a fault, without its paths.
	push := Event{Repository: repository, Name: "push", Ref: "refs/heads/main", SHA: finalHead, RunID: "9004", Attempt: 1,
		Branch: "main", BranchRead: true, PathsGap: "the head's path set was not read (PathSet -1)", Payload: map[string]any{}}
	release := Select(Request{Workflow: ".github/workflows/release.yaml", Revision: finalHead, Event: push, Files: dirFiles(repoRoot())})
	if release.Status != StatusIncomplete || release.Trigger.Starts {
		t.Errorf("release.yaml on an unread push is %s (%+v), want incomplete", release.Status, release.Trigger)
	}
}

func TestStatusFunctionsKeepSkippedDependencyAncestry(t *testing.T) {
	t.Parallel()
	const path = ".github/workflows/status-ancestry.yaml"
	const workflow = `on: pull_request
jobs:
  ancestor:
    if: always()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  middle:
    needs: ancestor
    if: "false"
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  cancelled-leaf:
    needs: middle
    if: cancelled() && needs.middle.result == 'skipped'
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  failure-leaf:
    needs: middle
    if: failure() && needs.middle.result == 'skipped'
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  not-cancelled-leaf:
    needs: middle
    if: ${{ !cancelled() && needs.middle.result == 'skipped' }}
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  success-leaf:
    needs: middle
    if: success()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  always-leaf:
    needs: [ancestor, middle]
    name: results-${{ needs.ancestor.result }}-${{ needs.middle.result }}
    if: always() && needs.middle.result == 'skipped'
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  successful-control:
    needs: ancestor
    if: success()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
	for _, tc := range []struct {
		name, outcome                                                   string
		cancelled                                                       bool
		cancelledLeaf, failureLeaf, notCancelledLeaf, successfulControl string
	}{
		{"a cancelled ancestor survives a skipped intermediary", "cancelled", true, JobSelected, JobSkipped, JobSkipped, JobSkipped},
		{"a failing ancestor survives a skipped intermediary", "failure", false, JobSkipped, JobSelected, JobSelected, JobSkipped},
		{"a successful ancestor does not make a skipped need successful", "success", false, JobSkipped, JobSkipped, JobSelected, JobSelected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := overlayFiles{files: map[string][]byte{path: []byte(workflow)}}
			// Failure comes from the recorded outcome. The cancellation case supplies a
			// deterministic lifecycle fact, not an observation captured from GitHub.
			sel := Select(Request{Workflow: path, Revision: finalHead, Event: pullRequestEvent("opened", 101, nil, false),
				Files: files, Results: map[string]string{"ancestor": tc.outcome}, Cancelled: tc.cancelled,
				CancellationAt: map[string]bool{path + ":ancestor": tc.cancelled}})
			if sel.Status != StatusRun || len(sel.Incomplete) != 0 {
				t.Fatalf("selection %s, gaps %v, want a complete workflow-logic selection", sel.Status, sel.Incomplete)
			}
			for key, want := range map[string]string{
				"ancestor": JobSelected, "middle": JobSkipped, "cancelled-leaf": tc.cancelledLeaf,
				"failure-leaf": tc.failureLeaf, "not-cancelled-leaf": tc.notCancelledLeaf,
				"success-leaf": JobSkipped, "always-leaf": JobSelected, "successful-control": tc.successfulControl,
			} {
				if got := jobStatus(sel, key); got != want {
					t.Errorf("%s is %s, want %s", key, got, want)
				}
			}
			leaf := sel.Job("always-leaf")
			if want := "results-" + tc.outcome + "-skipped"; leaf == nil || leaf.Name != want {
				t.Errorf("needs-result leaf %+v, want name %s", leaf, want)
			}
			if leaf != nil && !slices.Equal(leaf.Needs, []string{"ancestor", "middle"}) {
				t.Errorf("leaf needs %v, want only its direct needs [ancestor middle]", leaf.Needs)
			}
		})
	}
	t.Run("a cancelled job conclusion does not establish workflow cancellation ordering", func(t *testing.T) {
		files := overlayFiles{files: map[string][]byte{path: []byte(workflow)}}
		sel := Select(Request{Workflow: path, Revision: finalHead, Event: pullRequestEvent("opened", 101, nil, false),
			Files: files, Results: map[string]string{"ancestor": "cancelled"}, Cancelled: true})
		if sel.Status != StatusIncomplete || len(sel.Incomplete) != 2 {
			t.Fatalf("selection %s, gaps %v, want two undecided conditions", sel.Status, sel.Incomplete)
		}
		for _, key := range []string{"cancelled-leaf", "not-cancelled-leaf"} {
			if job := sel.Job(key); job == nil || job.Status != JobIncomplete || job.Reason != ReasonCancellationOrderUnknown {
				t.Errorf("%s is %+v, want an undecided condition", key, job)
			}
		}
		if leaf := sel.Job("always-leaf"); leaf == nil || leaf.Status != JobSelected || leaf.Name != "results-cancelled-skipped" {
			t.Errorf("direct needs-result leaf %+v, want selected results-cancelled-skipped", leaf)
		}
	})
	t.Run("known-before evidence cannot contradict a known-after ancestor", func(t *testing.T) {
		files := overlayFiles{files: map[string][]byte{path: []byte(workflow)}}
		sel := Select(Request{Workflow: path, Revision: finalHead, Event: pullRequestEvent("opened", 101, nil, false),
			Files: files, Cancelled: true, CancellationAt: map[string]bool{path + ":ancestor": true, path + ":middle": false}})
		middle := sel.Job("middle")
		if sel.Status != StatusIncomplete || middle == nil || middle.Status != JobIncomplete || !strings.Contains(middle.Reason, "cancellation_evidence_inconsistent") {
			t.Errorf("selection %s, middle %+v, want inconsistent evidence to stay incomplete", sel.Status, middle)
		}
	})
	t.Run("unobserved cancellation ordering never uses materialization as a tie breaker", func(t *testing.T) {
		const uncertainWorkflow = `on: pull_request
jobs:
  early:
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  plain-success:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  ancestor:
    if: always()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  middle:
    needs: ancestor
    if: "false"
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  cancelled-leaf:
    needs: middle
    if: cancelled() && needs.middle.result == 'skipped'
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  gated:
    needs: ancestor
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  recorded-result:
    needs: early
    name: result-${{ needs.early.result }}
    if: always()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
  stable:
    if: always() || cancelled()
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
		files := overlayFiles{files: map[string][]byte{path: []byte(uncertainWorkflow)}}
		req := Request{Workflow: path, Revision: finalHead, Event: pullRequestEvent("opened", 101, nil, false), Files: files,
			Results: map[string]string{"early": "success", "plain-success": "success", "ancestor": "success"}, Cancelled: true}
		sel := Select(req)
		// Recorded outcomes establish direct needs results, not the timing of condition evaluation.
		unknown := []string{"early", "plain-success", "cancelled-leaf", "gated"}
		if sel.Status != StatusIncomplete || len(sel.Incomplete) != len(unknown) {
			t.Fatalf("selection %s, gaps %v, want four undecided conditions", sel.Status, sel.Incomplete)
		}
		for _, key := range unknown {
			if job := sel.Job(key); job == nil || job.Status != JobIncomplete || job.Reason != ReasonCancellationOrderUnknown {
				t.Errorf("%s is %+v, want incomplete with %s", key, job, ReasonCancellationOrderUnknown)
			}
		}
		for _, gap := range sel.Incomplete {
			if !slices.Contains(unknown, gap.Subject) || gap.Reason != ReasonCancellationOrderUnknown || gap.Missing != cancellationOrderEvidence {
				t.Errorf("unexpected cancellation-order gap %+v", gap)
			}
		}
		for key, want := range map[string]string{
			"ancestor": JobSelected, "middle": JobSkipped, "recorded-result": JobSelected, "stable": JobSelected,
		} {
			if got := jobStatus(sel, key); got != want {
				t.Errorf("%s is %s, want %s", key, got, want)
			}
		}
		if leaf := sel.Job("recorded-result"); leaf == nil || leaf.Name != "result-success" {
			t.Errorf("recorded needs-result leaf %+v, want result-success", leaf)
		}
		// Supplied known-before facts are distinct from the missing evidence above.
		req.CancellationAt = map[string]bool{path + ":early": false, path + ":plain-success": false}
		before := Select(req)
		if before.Status != StatusIncomplete || len(before.Incomplete) != 2 {
			t.Fatalf("known-before selection %s, gaps %v, want only the two dependent conditions undecided", before.Status, before.Incomplete)
		}
		for _, key := range []string{"early", "plain-success"} {
			if got := jobStatus(before, key); got != JobSelected {
				t.Errorf("known-before %s is %s, want selected", key, got)
			}
		}
		for _, key := range []string{"cancelled-leaf", "gated"} {
			if job := before.Job(key); job == nil || job.Status != JobIncomplete || job.Reason != ReasonCancellationOrderUnknown {
				t.Errorf("dependent %s is %+v, want its own cancellation order to remain unknown", key, job)
			}
		}
	})
}

// recordedFixture is one recorded run the filter fixtures hold: the subtest name that says what
// its row proves, its directory (the run as GitHub gave it, its event as the record holds it, its
// changed paths and its workflows at its proven revision), the recorded jobs' file, the selected
// jobs whose materialization is unknown, and possible jobs whose conditions and materialization
// the cancelled record cannot decide.
type recordedFixture struct {
	name, directory, jobs string
	unmaterialized        []string
	conditionOnly         []string
}

func TestTheSelectionOfARecordedEventMatchesItsRecordedJobs(t *testing.T) {
	t.Parallel()
	in := filtersInput(t)
	captured := filepath.Join("..", "..", "raw", "testdata", "captured", "github")
	for _, fixture := range []recordedFixture{
		// dispatch-browser.yaml's merge has `if: ${{ !cancelled() }}`.
		// Evaluation before workflow cancellation selects it. Evaluation after cancellation skips it.
		// The record does not place that evaluation in either history. Absence is not timing evidence.
		{"merge-group-47635160871 leaves condition ordering and ci-ok's materialization incomplete", "merge-group-47635160871", "jobs-legion-47635160871.json", []string{"ci-ok"}, []string{"dispatch-browser / merge"}},
		{"merge-group-47635913693", "merge-group-47635913693", "jobs-legion-47635913693.json", nil, nil},
		{"merge-group-44994579769", "merge-group-44994579769", "jobs-reported-44994579769.json", nil, nil},
		{"pull-request-47637618811", "pull-request-47637618811", "jobs-rerun-47637618811.json", nil, nil},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			dir := filepath.Join("testdata", "filters", fixture.directory)
			run, err := raw.ParseRun(readFile(t, filepath.Join(dir, "run.github.json")))
			if err != nil {
				t.Fatal(err)
			}
			entry := entryOf(t, in, fixture.directory)
			record, err := entry.Record()
			if err != nil {
				t.Fatal(err)
			}
			if run.Event == "merge_group" {
				// A merge group's run is its head_sha, which is the tree the fixture ran over.
				p := Prove(run, Record{Repository: repository, DefaultBranch: "main"})
				if p.Status != Exact || p.WorkflowRevision.Commit != record.Need.Tree {
					t.Fatalf("the run's provenance %+v names no workflow revision %s", p.WorkflowRevision, record.Need.Tree)
				}
			}
			var event struct {
				Action  string   `json:"action"`
				Labels  []string `json:"labels"`
				Draft   bool     `json:"draft"`
				Number  *int     `json:"number"`
				BaseRef string   `json:"base_ref"`
			}
			if err := json.Unmarshal(readFile(t, filepath.Join(dir, "event.json")), &event); err != nil {
				t.Fatal(err)
			}
			paths := strings.Fields(string(readFile(t, filepath.Join(dir, "changed-paths.txt"))))
			ev := Event{Repository: repository, Name: run.Event, Action: event.Action, SHA: record.Need.Tree, RunID: strconv.FormatInt(run.ID, 10),
				Attempt: run.Attempt, Branch: event.BaseRef, BranchRead: true, Inputs: map[string]any{}}
			payload := map[string]any{"action": event.Action, "repository": map[string]any{"default_branch": "main"}}
			if run.Event == "merge_group" {
				ev.Ref = "refs/heads/" + run.HeadBranch
				payload["merge_group"] = map[string]any{"head_sha": run.HeadSHA, "base_sha": Unheld{What: "the payload's base_sha"}}
			} else {
				labeled := pullRequestEvent(event.Action, *event.Number, event.Labels, event.Draft)
				ev.Ref = labeled.Ref
				payload["pull_request"] = labeled.Payload["pull_request"]
			}
			ev.Payload = payload
			changes := &Changes{Paths: paths, PathsRead: true, RecordedBase: record.BaseCommit,
				Resolve: func(base string) (*Entry, error) {
					attempt := *record.Need.Attempt
					return in.Find(Need{Kind: NeedRecorded, Repository: repository, Run: record.Need.Run, Attempt: &attempt,
						Tree: record.Need.Tree, Base: record.BaseCommit})
				}}
			pages := strings.Split(strings.TrimSpace(string(readFile(t, filepath.Join(captured, fixture.jobs)))), "\n")
			var jobs []raw.Job
			for _, page := range pages {
				_, listed, err := raw.ParseJobs([]byte(page))
				if err != nil {
					t.Fatal(err)
				}
				jobs = append(jobs, listed...)
			}
			// Recorded outcomes can establish needs results even where the condition's
			// cancellation ordering is unknown. They never choose the condition's answer.
			sel, reproduced := ReproduceRecorded(Request{Workflow: run.Path, Revision: record.Need.Tree, Event: ev, Changes: changes,
				Files: dirFiles(filepath.Join(dir, "workflows")), Referenced: run.ReferencedWorkflows}, run, jobs)
			got := sel.Names()
			slices.Sort(got)
			materialized := RecordedNames(jobs, run.Attempt)
			var conditionUnknown, possible []string
			for _, job := range sel.Jobs {
				if job.Calls != "" || job.Status == JobSkipped {
					continue
				}
				possible = append(possible, job.Name)
				if job.Status == JobIncomplete && job.Reason == ReasonCancellationOrderUnknown {
					conditionUnknown = append(conditionUnknown, job.Name)
				}
			}
			// Compare every determinate selection with the corresponding recorded checks.
			if want := difference(materialized, conditionUnknown); !slices.Equal(got, want) {
				t.Errorf("selected %d determinate jobs, GitHub recorded %d\nselected only: %v\nrecorded only: %v", len(got), len(want), difference(got, want), difference(want, got))
			}
			// The possible selections account for every recorded check and each named
			// possible-but-unmaterialized job. This is an inventory check, never exact reproduction.
			slices.Sort(possible)
			wantPossible := append(slices.Clone(materialized), fixture.unmaterialized...)
			wantPossible = append(wantPossible, fixture.conditionOnly...)
			slices.Sort(wantPossible)
			if !slices.Equal(possible, wantPossible) {
				t.Errorf("possible jobs %v, want %v", possible, wantPossible)
			}
			for _, name := range fixture.conditionOnly {
				if !slices.Contains(conditionUnknown, name) {
					t.Errorf("%s must remain a possible selection with unknown cancellation ordering", name)
				}
			}
			if len(fixture.unmaterialized) == 0 {
				// A fully evidenced run is reproduced exactly.
				if reproduced != ReproducedExact || sel.Status != StatusRun {
					t.Errorf("the reproduction is %s, with the selection %s: %v; want exact", reproduced, sel.Status, sel.Incomplete)
				}
				return
			}
			// In a run that ended cancelled, a selected job GitHub did not materialize stays
			// incomplete, naming the evidence the record lacks; the row is never a match.
			if run.Conclusion != "cancelled" {
				t.Fatalf("run %d ended %s, not cancelled", run.ID, run.Conclusion)
			}
			if reproduced != ReproducedIncomplete || sel.Status != StatusIncomplete {
				t.Errorf("the reproduction is %s and the selection %s, want both incomplete", reproduced, sel.Status)
			}
			var unmaterialized, conditionSubjects []string
			for _, gap := range sel.Incomplete {
				if gap.Missing == "" {
					t.Errorf("gap %+v does not name its missing evidence", gap)
				}
				switch gap.Reason {
				case ReasonMaterializationUnknown:
					unmaterialized = append(unmaterialized, gap.Subject)
				case ReasonCancellationOrderUnknown:
					conditionSubjects = append(conditionSubjects, gap.Subject)
				default:
					t.Errorf("unexpected gap %+v", gap)
				}
			}
			if !slices.Equal(unmaterialized, fixture.unmaterialized) {
				t.Errorf("the unmaterialized jobs are %v, want %v", unmaterialized, fixture.unmaterialized)
			}
			// These observed jobs cannot resolve their own cancellation-dependent conditions.
			// changes has implicit success(), and lint and priority-conflicts use !cancelled().
			for _, key := range []string{"changes", "lint", "priority-conflicts"} {
				if job := sel.Job(key); job == nil || job.Status != JobIncomplete || job.Reason != ReasonCancellationOrderUnknown || !slices.Contains(conditionSubjects, key) {
					t.Errorf("%s is %+v, want an explicit cancellation-order gap", key, job)
				}
			}
			for _, name := range fixture.unmaterialized {
				// Each of these jobs is keyed by its own check name.
				if job := sel.Job(name); job == nil || job.Status != JobIncomplete || job.Reason != ReasonMaterializationUnknown {
					t.Errorf("%s is %+v, want incomplete with %s", name, job, ReasonMaterializationUnknown)
				}
			}
		})
	}
}

func difference(a, b []string) []string {
	var out []string
	for _, item := range a {
		if !slices.Contains(b, item) {
			out = append(out, item)
		}
	}
	return out
}
