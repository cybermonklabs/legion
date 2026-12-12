//go:build e2e

package main

// TestCIParityOnTheServer proves the results read's comparison of its CI answer from GitHub with
// Dispatch's copy of intake's CI evidence (internal/dispatch/api's results_ci_parity.go), beside
// the base commit's build, which has no copy, on recorded revisions and GitHub's answers for the
// same heads. The revisions are the messages intake published, each a subject and a payload whose
// bytes the test publishes unchanged, whichever text of the contract they hold. It shortens the CI
// head backfill's period from five minutes (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL).

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// ciParityBaseBinEnv names a build of the base commit's envoy-dispatch for TestCIParityOnTheServer,
// in the form of served_addresses_e2e_test.go's e2eBaseBinEnv. Unset, the test builds the merge base
// of HEAD with origin's main itself (ciParityBaseBuild), so a run repeated against one base names the
// build it made once.
const ciParityBaseBinEnv = "CI_PARITY_E2E_BASE_BIN"

// The fixture TestCIParityOnTheServer reads, from this package's directory: intake's revisions,
// each line one message as the recorder beside the file
// (internal/dispatch/delivery/testdata/ci-revisions-recorder) pulled it from a durable on the
// stream, the JSON object {"subject":…,"data":…} whose data is the standard base64 of the exact
// payload, and GitHub's check runs (<sha>.json) and statuses (<sha>-statuses.json) of each head
// they carry, read when the revisions were recorded. A payload can hold any byte, a newline among
// them, since a revision's text can be compressed, so the file keeps no payload as a line of its
// own.
const (
	ciParityRevisionsFile = "../../internal/dispatch/delivery/testdata/ci-revisions.jsonl"
	ciParityGitHubDir     = "../../internal/dispatch/api/testdata/ci-parity"
)

// The repair each fixture diagnostic names. ciParityRecordRevisions records the revisions file
// with the recorder, which writes that file alone and runs from packages/envoy against the NATS
// server --server names. ciParityRepairGitHub points to capture.txt beside GitHub's check runs
// and statuses of each head, which says how each file was made: one statuses list is derived
// from other heads' statuses, not read from GitHub.
const (
	ciParityRecordRevisions = "record it from packages/envoy with go run ./internal/dispatch/delivery/testdata/ci-revisions-recorder --server <URL>"
	ciParityRepairGitHub    = "make GitHub's files as " + ciParityGitHubDir + "/capture.txt describes"
)

// ciParityBackfillInterval is the CI head backfill's period in this checkout's process
// (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL), in place of a deployment's five minutes: a pass then
// falls due at each tick of the registry prune it runs beside, a minute apart
// (processes.PruneInterval).
const ciParityBackfillInterval = time.Second

// ciParityMismatchLine is the message of the line the comparison logs for each difference that is
// new or changed (internal/dispatch/api's ciParityMismatchLine).
const ciParityMismatchLine = "ci_parity_mismatch"

// TestCIParityOnTheServer runs the results read's comparison of its CI answer from GitHub with
// Dispatch's copy of intake's CI evidence in the real envoy-dispatch of this checkout, on a
// database of its own and the rig's NATS server as the Dispatch user under natsgrant.Dispatch's
// grant, beside the base commit's envoy-dispatch on a database of its own and no NATS. Both read
// one fake GitHub that answers each head of the fixture as GitHub answered it (ciParityGitHub). The
// test plays intake: it publishes each of the fixture's messages on the stream, its payload
// unchanged on its subject, but holds back those of the head it seeds as merged 30 days ago
// (ciParityMergedHead) until the backfill asks for that head. It seeds the same issues on both
// servers, one for each head, and reads each with `dispatch results --json`, which must answer
// alike on both, three times: with that head absent from the copy, which counts head_absent and
// every other comparison match; once the backfill has brought it, when every comparison counts
// match; and once the fake has moved one run's conclusion to another that proves nothing
// (plantCIParityRun), which counts one mismatch, logs one line ci_parity_mismatch and records one
// row, each with both values. Last, the copy's statuses of each head are the fixture's, the newest
// of each context.
func TestCIParityOnTheServer(t *testing.T) {
	t.Parallel()
	heads := loadCIParityHeads(t)
	merged := ciParityMergedHead(t, heads)
	planted := plantCIParityRun(t, heads, merged)
	for index, head := range heads {
		t.Logf("head %d: %s, %d revisions, %d check runs of %d names, %d statuses", index, head.head, len(head.revisions), len(head.runs), len(head.names), len(head.statuses))
	}
	t.Logf("seeded merged 30 days ago: head %d; the planted run: %d (%q) at head %d, its check %s, %s moved to %s",
		merged, planted.runID, planted.name, planted.head, planted.block, planted.from, planted.to)
	base := ciParityBaseBuild(t)

	// Two Dispatch processes at once: this checkout's and the base commit's.
	dispatchSlots.reserve(t, 2)
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	ciStore := rig.makeCIStore(t)
	github := newCIParityGitHub(heads)
	_, pemText := githubapptest.Key(t)
	app := map[string]string{
		"DISPATCH_APP_CLIENT_ID":   "Iv1.ciparitye2e",
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": githubtest.Server(t, githubtest.Spec{Handle: github.handler(t)}),
	}
	maps.Copy(app, ciParityStill)
	settings := maps.Clone(app)
	settings["DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL"] = ciParityBackfillInterval.String()
	rig.startDispatch(t, cievidence.DispatchDurable, settings)
	baseDatabase := storetest.Open(t)
	baseProcess := startDispatchProcessWith(t, baseDatabase.Pool.Config().ConnString(), dispatchOptions{Binary: base, Env: app})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the base commit's output:\n%s", baseProcess.Output.String())
		}
	})
	baseProcess.waitHealthy(t)
	awaitStill(t, rig.process)
	awaitStill(t, baseProcess)

	seededAt := time.Now().UTC().Truncate(time.Second)
	mergedAt := seededAt.Add(-30 * 24 * time.Hour)
	servers := ciParityServers{branch: rig.process, base: baseProcess,
		issues: seedCIParity(t, rig.process, rig.database, heads, merged, seededAt, mergedAt)}
	if issues := seedCIParity(t, baseProcess, baseDatabase, heads, merged, seededAt, mergedAt); !slices.Equal(issues, servers.issues) {
		t.Fatalf("the base commit's server keyed the issues %v, this checkout's %v: want one seed on both", issues, servers.issues)
	}
	var checks int64
	for _, head := range heads {
		checks += int64(len(head.names))
	}
	mergedChecks := int64(len(heads[merged].names))

	for index, head := range heads {
		if index != merged {
			for _, recorded := range head.revisions {
				rig.publishRecorded(t, recorded)
			}
		}
	}
	for index, head := range heads {
		if index != merged {
			rig.awaitHeadAt(t, head.head, head.newest())
		}
	}
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold every published revision acknowledged", settled)
	wantCounted(t, "the first read, the head merged 30 days ago absent from the copy",
		servers.readAlike(t, "the first read"), map[string]int64{"match": checks - mergedChecks, "head_absent": mergedChecks})

	rig.answerAsk(t, ciStore, heads[merged])
	rig.awaitHeadAt(t, heads[merged].head, heads[merged].newest())
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold the answer to the backfill's read request acknowledged", settled)
	wantCounted(t, "the second read, after the backfill brought the head merged 30 days ago",
		servers.readAlike(t, "the second read"), map[string]int64{"match": checks})

	rowsBefore := ciParityRows(t, rig.database)
	linesBefore := len(rig.process.logLines("msg=" + ciParityMismatchLine))
	head := heads[planted.head].head
	github.conclude(t, head.SHA, planted.runID, planted.to)
	wantCounted(t, fmt.Sprintf("the third read, run %d (%s) of %s concluded %s in GitHub and %s in the copy", planted.runID, planted.name, head, planted.to, planted.from),
		servers.readAlike(t, "the third read"), map[string]int64{"match": checks - 1, "mismatch": 1})
	want := ciParityRow{
		issue: servers.issues[planted.head], check: planted.block, repo: strings.ToLower(head.Owner + "/" + head.Repo), head: head.SHA,
		field: "ci.case", copyValue: planted.from, githubValue: planted.to,
	}
	newRows := func() []ciParityRow {
		return slices.DeleteFunc(ciParityRows(t, rig.database), func(row ciParityRow) bool { return slices.Contains(rowsBefore, row) })
	}
	testwait.Until(t, "the record of the planted difference: its row of ci_parity_mismatches and its line "+ciParityMismatchLine,
		func() (withOutput[string], bool) {
			rows, lines := newRows(), rig.process.logLines("msg=" + ciParityMismatchLine)[linesBefore:]
			return readWith(fmt.Sprintf("new rows %+v, new lines %q", rows, lines), rig.process.Output), len(rows) > 0 && len(lines) > 0
		})
	// The record commits its rows in one transaction and logs a line for each after the commit, so
	// once one line is logged every row of the record is there to read.
	if rows := newRows(); len(rows) != 1 || rows[0] != want {
		t.Errorf("the planted difference recorded the rows %+v, want the one %+v", rows, want)
	}
	lines := rig.process.logLines("msg=" + ciParityMismatchLine)[linesBefore:]
	if len(lines) != 1 {
		t.Errorf("the planted difference logged %d lines %s, want one: %q", len(lines), ciParityMismatchLine, lines)
	} else {
		line := logAttributes(lines[0])
		for name, value := range map[string]string{
			"level": "INFO", "issue": want.issue, "check": want.check, "repo": want.repo, "head": want.head,
			"field": want.field, "copy": want.copyValue, "github": want.githubValue,
		} {
			if line[name] != value {
				t.Errorf("the line %s holds %s=%q, want %q: %s", ciParityMismatchLine, name, line[name], value, lines[0])
			}
		}
	}

	for _, head := range heads {
		rig.wantStatuses(t, head)
	}
}

// loadCIParityHeads reads the fixture: each head its revisions carry, in the order of the head's
// first revision, with GitHub's check runs and statuses of it. A file that is missing fails the
// test at once, naming it, and so does a line of the revisions file that readCIParityLine refuses,
// naming the file and the line, and a fixture that holds no context with two statuses, the newer
// of which the last step reads in the copy.
func loadCIParityHeads(t *testing.T) []*ciParityHead {
	t.Helper()
	byHead := map[cievidence.Head]*ciParityHead{}
	var heads []*ciParityHead
	for number, line := range bytes.Split(readCIParityFixture(t, ciParityRevisionsFile), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		recorded, err := readCIParityLine(line)
		if err != nil {
			t.Fatalf("%s:%d: %v", ciParityRevisionsFile, number+1, err)
		}
		head := byHead[recorded.revision.Head()]
		if head == nil {
			head = loadCIParityGitHub(t, recorded.revision.Head())
			byHead[recorded.revision.Head()] = head
			heads = append(heads, head)
		}
		head.revisions = append(head.revisions, recorded)
	}
	if len(heads) < 2 {
		t.Fatalf("%s carries %d heads, want one the test seeds merged 30 days ago and one at least it seeds open: %s",
			ciParityRevisionsFile, len(heads), ciParityRecordRevisions)
	}
	if !slices.ContainsFunc(heads, func(head *ciParityHead) bool { return len(head.statuses) > len(newestStatuses(head.statuses)) }) {
		t.Fatalf("no head of the fixture holds two statuses of one context, the newer of which the copy keeps: %s", ciParityRepairGitHub)
	}
	return heads
}

// readCIParityLine reads one line of the revisions file, the JSON object {"subject":…,"data":…}
// the recorder writes: strictly, with both members, no other and nothing after the object, data
// the standard base64 of the payload. It takes the payload as the bytes intake published and reads
// it as a revision of the head the line's subject names (cievidence.DecodeRevision), whichever text
// of the contract it holds. DecodeRevision refuses a payload that is no revision of the head its
// subject names, so the replay, which publishes each payload on its line's subject, replays no
// message intake could not have sent.
func readCIParityLine(line []byte) (ciParityRecorded, error) {
	var given struct {
		Subject *string `json:"subject"`
		Data    *[]byte `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		return ciParityRecorded{}, fmt.Errorf("is no line {subject, data}: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ciParityRecorded{}, errors.New("holds more than the one object {subject, data}")
	}
	switch {
	case given.Subject == nil:
		return ciParityRecorded{}, errors.New("holds no member subject")
	case given.Data == nil:
		return ciParityRecorded{}, errors.New("holds no member data")
	}
	revision, err := cievidence.DecodeRevision(*given.Subject, *given.Data)
	if err != nil {
		return ciParityRecorded{}, err
	}
	return ciParityRecorded{subject: *given.Subject, data: *given.Data, revision: revision}, nil
}

// loadCIParityGitHub is head as GitHub lists it: its check runs, every one of them, and its
// statuses.
func loadCIParityGitHub(t *testing.T, head cievidence.Head) *ciParityHead {
	t.Helper()
	path := filepath.Join(ciParityGitHubDir, head.SHA+".json")
	var listed struct {
		TotalCount int               `json:"total_count"`
		CheckRuns  []json.RawMessage `json:"check_runs"`
	}
	if err := json.Unmarshal(readCIParityFixture(t, path), &listed); err != nil {
		t.Fatalf("read GitHub's check runs %s: %v", path, err)
	}
	if listed.TotalCount != len(listed.CheckRuns) {
		t.Fatalf("%s lists %d of the %d check runs GitHub holds at %s: record every page", path, len(listed.CheckRuns), listed.TotalCount, head)
	}
	fixture := &ciParityHead{head: head}
	names := map[string]bool{}
	for _, raw := range listed.CheckRuns {
		var run struct {
			ID          int64     `json:"id"`
			Name        string    `json:"name"`
			Status      string    `json:"status"`
			Conclusion  string    `json:"conclusion"`
			StartedAt   time.Time `json:"started_at"`
			CompletedAt time.Time `json:"completed_at"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("read a check run of %s: %v", path, err)
		}
		moved := run.StartedAt
		if run.CompletedAt.After(moved) {
			moved = run.CompletedAt
		}
		fixture.runs = append(fixture.runs, githubCheckRun{raw: raw, id: run.ID, name: run.Name, status: run.Status, conclusion: run.Conclusion, movedAt: moved})
		names[run.Name] = true
	}
	fixture.names = slices.Sorted(maps.Keys(names))
	path = filepath.Join(ciParityGitHubDir, head.SHA+"-statuses.json")
	fixture.rawStatuses = readCIParityFixture(t, path)
	if err := json.Unmarshal(fixture.rawStatuses, &fixture.statuses); err != nil {
		t.Fatalf("read GitHub's statuses %s: %v", path, err)
	}
	return fixture
}

func readCIParityFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		repair := ciParityRepairGitHub
		if path == ciParityRevisionsFile {
			repair = ciParityRecordRevisions
		}
		t.Fatalf("the fixture's file %s is missing: %s", path, repair)
	}
	if err != nil {
		t.Fatalf("read the fixture's file %s: %v", path, err)
	}
	return data
}

// ciParityMergedHead is the index of the head the test seeds as the one merged 30 days ago and
// holds the revisions of back until the backfill asks for it: of the heads GitHub lists a run at,
// the one whose runs last moved earliest, the head of the fixture longest settled.
func ciParityMergedHead(t *testing.T, heads []*ciParityHead) int {
	t.Helper()
	merged, earliest := -1, time.Time{}
	for index, head := range heads {
		if len(head.runs) == 0 {
			continue
		}
		var moved time.Time
		for _, run := range head.runs {
			if run.movedAt.After(moved) {
				moved = run.movedAt
			}
		}
		if merged < 0 || moved.Before(earliest) {
			merged, earliest = index, moved
		}
	}
	if merged < 0 {
		t.Fatalf("GitHub lists no check run at any head of the fixture: %s", ciParityRepairGitHub)
	}
	return merged
}

// ciParityPlanted is the run the third read finds changed in GitHub: run runID, named name, at the
// head of index head, whose check is block of its issue, concluded from in GitHub's fixture and in
// the copy, which the fake moves to to.
type ciParityPlanted struct {
	head        int
	runID       int64
	name, block string
	from, to    string
}

// plantCIParityRun chooses the run whose conclusion the fake moves: at a head the test seeds open,
// in the order of the heads and then of the names, the run GitHub's read chooses of its name (the
// highest id), completed with a conclusion that proves nothing (cievidence.Conclusion's class no
// result or cancelled), moved to another that proves nothing, neutral, or skipped from neutral. So
// the two answers differ in their case alone (ci.case), where a conclusion that decides makes the
// state, the verdict and the observed text too, each a row of its own.
func plantCIParityRun(t *testing.T, heads []*ciParityHead, merged int) ciParityPlanted {
	t.Helper()
	for index, head := range heads {
		if index == merged {
			continue
		}
		chosen := map[string]githubCheckRun{}
		for _, run := range head.runs {
			if held, ok := chosen[run.name]; !ok || run.id > held.id {
				chosen[run.name] = run
			}
		}
		for block, name := range head.names {
			run := chosen[name]
			class := cievidence.Conclusion(run.conclusion).Class()
			if run.status != string(cievidence.RunCompleted) || (class != cievidence.ClassNoResult && class != cievidence.ClassCancelled) {
				continue
			}
			to := cievidence.ConclusionNeutral
			if run.conclusion == string(to) {
				to = cievidence.ConclusionSkipped
			}
			return ciParityPlanted{head: index, runID: run.id, name: name, block: fmt.Sprintf("c%d", block+1), from: run.conclusion, to: string(to)}
		}
	}
	t.Fatalf("no head of the fixture but the one seeded merged holds a completed run, chosen of its name, whose conclusion proves nothing (skipped, neutral or cancelled): %s", ciParityRepairGitHub)
	return ciParityPlanted{}
}

// ciParityBaseBuild answers the base commit's envoy-dispatch: the build ciParityBaseBinEnv names,
// or one built here from the tree of the merge base of HEAD with origin's main, taken out of the
// repository with `git archive` into a directory of the test's own, so the build is that commit's
// and not this working copy's (as cmd/dispatch's basebuild tests' baseBuildOf builds one). A build
// that fails fails the test, naming the commit in the binary's name.
func ciParityBaseBuild(t *testing.T) string {
	t.Helper()
	if binary := os.Getenv(ciParityBaseBinEnv); binary != "" {
		t.Logf("the base commit's envoy-dispatch is %s=%s", ciParityBaseBinEnv, binary)
		return binary
	}
	root := ciParityGit(t, "-C", testcheckout.Dir(t), "rev-parse", "--show-toplevel")
	commit := ciParityGit(t, "-C", root, "merge-base", "HEAD", "refs/remotes/origin/main")
	source := t.TempDir()
	archive := ciParityGitCommand(t, "-C", root, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	// The archive's stdout is the pipe tar reads, so its own failure is read from its stderr alone.
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Run(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-dispatch-" + commit, Dir: filepath.Join(source, "packages", "envoy"), Target: "./cmd/dispatch",
	})
	t.Logf("the base commit's envoy-dispatch is %s, built from %s, the merge base of HEAD with origin's main", binary, commit)
	return binary
}

// ciParityGitCommand is git with args, standing in a directory of the test's own and with no
// variable of git's or jj's in its environment: a pod's would name another repository or
// configuration than the one -C names (docs/testing.md, "A test that starts jj or git").
func ciParityGitCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = t.TempDir()
	cmd.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_") || strings.HasPrefix(variable, "JJ_")
	})
	return cmd
}

// ciParityGit runs git with args (ciParityGitCommand) and answers what it printed, trimmed.
func ciParityGit(t *testing.T, args ...string) string {
	t.Helper()
	cmd := ciParityGitCommand(t, args...)
	var problems strings.Builder
	cmd.Stderr = &problems
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, problems.String())
	}
	return strings.TrimSpace(string(out))
}

// makeCIStore makes intake's CI store (cievidence.BucketName) as the listener makes it
// (internal/cistore's Open: one replica, file storage, seven days a key), where Dispatch's backfill
// puts its read requests, and answers the admin's handle of it.
func (rig *revisionsRig) makeCIStore(t *testing.T) natsgo.KeyValue {
	t.Helper()
	bucket, err := rig.admin.CreateKeyValue(&natsgo.KeyValueConfig{
		Bucket: cievidence.BucketName, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("make the CI store %s: %v", cievidence.BucketName, err)
	}
	return bucket
}

// publishRecorded publishes a recorded revision as intake published it: its line's payload,
// unchanged, on its line's subject.
func (rig *revisionsRig) publishRecorded(t *testing.T, recorded ciParityRecorded) {
	t.Helper()
	if _, err := rig.admin.Publish(recorded.subject, recorded.data); err != nil {
		t.Fatalf("publish revision %d of %s on %s: %v", recorded.revision.Seq, recorded.revision.Head(), recorded.subject, err)
	}
}

// answerAsk plays intake for head: once the read request for the head waits at its key of the CI
// store (cievidence.AskKey of the head as Dispatch's copy keys it, the repository lower-cased),
// it publishes the head's recorded revisions and deletes the request, as intake does once it has
// answered one.
func (rig *revisionsRig) answerAsk(t *testing.T, bucket natsgo.KeyValue, head *ciParityHead) {
	t.Helper()
	key := cievidence.AskKey(cievidence.Head{Owner: strings.ToLower(head.head.Owner), Repo: strings.ToLower(head.head.Repo), SHA: head.head.SHA})
	var asked natsgo.KeyValueEntry
	testwait.Until(t, "the CI head backfill to ask intake for "+head.head.String()+" at "+key, func() (withOutput[string], bool) {
		rig.requireRunning(t)
		entry, err := bucket.Get(key)
		if errors.Is(err, natsgo.ErrKeyNotFound) {
			return readWith("no read request", rig.process.Output), false
		}
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		asked = entry
		return readWith(string(entry.Value()), rig.process.Output), true
	})
	var request cievidence.ReadRequest
	if err := json.Unmarshal(asked.Value(), &request); err != nil || request.Head.SHA != head.head.SHA || request.Reason == "" {
		t.Fatalf("the read request at %s is %s (%v), want one asking for %s with a reason", key, asked.Value(), err, head.head)
	}
	for _, recorded := range head.revisions {
		rig.publishRecorded(t, recorded)
	}
	if err := bucket.Delete(key, natsgo.LastRevision(asked.Revision())); err != nil {
		t.Fatalf("delete the answered read request %s: %v", key, err)
	}
}

// wantStatuses fails the test unless the copy's statuses of head are GitHub's, one for each
// context, the newest of each (newestStatuses), each field the copy keeps.
func (rig *revisionsRig) wantStatuses(t *testing.T, head *ciParityHead) {
	t.Helper()
	got := rig.statuses(t, delivery.CIHeadOf(refs.Renames{}, head.head.Owner+"/"+head.head.Repo, head.head.SHA))
	want := newestStatuses(head.statuses)
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Errorf("ci_head_statuses holds the contexts %v of %s, want GitHub's %v", slices.Sorted(maps.Keys(got)), head.head, slices.Sorted(maps.Keys(want)))
		return
	}
	at := func(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }
	for context, status := range want {
		copied := got[context]
		for _, field := range []struct {
			name      string
			got, want any
		}{
			{"state", copied.State, cievidence.StatusState(status.State)},
			{"target url", copied.TargetURL, status.TargetURL},
			{"description", copied.Description, status.Description},
			{"created at", at(copied.CreatedAt), at(status.CreatedAt)},
			{"status id", copied.ID, status.ID},
			{"creator login", copied.CreatorLogin, status.Creator.Login},
			{"creator id", copied.CreatorID, status.Creator.ID},
		} {
			if field.got != field.want {
				t.Errorf("ci_head_statuses holds %s %v for %s of %s, want GitHub's newest status's %v", field.name, field.got, context, head.head, field.want)
			}
		}
	}
}

// newestStatuses is the newest of statuses of each context, by the contract's order of two statuses
// of one context (cievidence.CompareStatus): the status the copy keeps of the context.
func newestStatuses(statuses []githubStatus) map[string]githubStatus {
	contract := func(status githubStatus) cievidence.Status {
		return cievidence.Status{ID: status.ID, Context: status.Context, State: cievidence.StatusState(status.State), CreatedAt: status.CreatedAt}
	}
	newest := map[string]githubStatus{}
	for _, status := range statuses {
		if held, ok := newest[status.Context]; !ok || cievidence.CompareStatus(contract(held), contract(status)) == cievidence.Newer {
			newest[status.Context] = status
		}
	}
	return newest
}

// ciParityServers is the two servers of TestCIParityOnTheServer, this checkout's, whose
// comparisons the test counts, and the base commit's, which has no copy, and the issues both hold.
type ciParityServers struct {
	branch, base *dispatchProcess
	issues       []string
}

// readAlike reads each issue's results with the dispatch command through both servers, and fails
// the test where the two answers differ, what naming the reads. It answers what this checkout's
// server's comparisons counted over the reads, by outcome.
func (s ciParityServers) readAlike(t *testing.T, what string) map[string]int64 {
	t.Helper()
	before := ciParityCounts(t, s.branch)
	for _, issue := range s.issues {
		got := withMintedIDsNumbered(ciParityResults(t, s.branch, issue))
		want := withMintedIDsNumbered(ciParityResults(t, s.base, issue))
		if difference := ciParityDifference("", got, want); difference != "" {
			t.Errorf("%s: dispatch results --issue %s --json answers otherwise through this checkout's server than through the base commit's at %s", what, issue, difference)
		}
	}
	counted := map[string]int64{}
	for outcome, count := range ciParityCounts(t, s.branch) {
		if added := count - before[outcome]; added != 0 {
			counted[outcome] = added
		}
	}
	return counted
}

// wantCounted fails the test unless counted, by outcome, is want, outcomes of no count left out.
func wantCounted(t *testing.T, what string, counted, want map[string]int64) {
	t.Helper()
	maps.DeleteFunc(want, func(_ string, count int64) bool { return count == 0 })
	if !maps.Equal(counted, want) {
		t.Fatalf("%s: envoy_dispatch_ci_parity_total counted %v over the reads, want %v", what, counted, want)
	}
	t.Logf("%s: envoy_dispatch_ci_parity_total counted %v over the reads", what, counted)
}

// ciParityMinted matches an id a server's own database mints, a UUID: a document's id, which an
// answer names as the Verification document's, each check's and each derived result's.
var ciParityMinted = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// withMintedIDsNumbered is answer with each id its server's database minted (ciParityMinted)
// replaced by the order it first appears in, the members of each object read in sorted order: two
// servers that made the same documents then answer the same numbers, each server's ids its own.
func withMintedIDsNumbered(answer any) any {
	numbers := map[string]string{}
	var number func(value any) any
	number = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			numbered := make(map[string]any, len(value))
			for _, key := range slices.Sorted(maps.Keys(value)) {
				numbered[key] = number(value[key])
			}
			return numbered
		case []any:
			numbered := make([]any, len(value))
			for index, item := range value {
				numbered[index] = number(item)
			}
			return numbered
		case string:
			if !ciParityMinted.MatchString(value) {
				return value
			}
			if _, seen := numbers[value]; !seen {
				numbers[value] = fmt.Sprintf("<minted id %d>", len(numbers)+1)
			}
			return numbers[value]
		}
		return value
	}
	return number(answer)
}

// ciParityDifference is the path of the first member at or below path where got, this checkout's
// server's answer, and want, the base commit's, differ, two decoded JSON values, with both values;
// "" where they are one value.
func ciParityDifference(path string, got, want any) string {
	shown := func(value any, present bool) string {
		if !present {
			return "no such member"
		}
		text, _ := json.Marshal(value)
		return string(text)
	}
	differ := func(path string, got any, inGot bool, want any, inWant bool) string {
		return fmt.Sprintf("%s: this checkout's server answers %s, the base commit's %s", cmp.Or(path, "the answer"), shown(got, inGot), shown(want, inWant))
	}
	switch got := got.(type) {
	case map[string]any:
		want, ok := want.(map[string]any)
		if !ok {
			break
		}
		members := maps.Collect(maps.All(want))
		maps.Copy(members, got)
		for _, key := range slices.Sorted(maps.Keys(members)) {
			gotValue, inGot := got[key]
			wantValue, inWant := want[key]
			if inGot != inWant {
				return differ(path+"."+key, gotValue, inGot, wantValue, inWant)
			}
			if difference := ciParityDifference(path+"."+key, gotValue, wantValue); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		want, ok := want.([]any)
		if !ok {
			break
		}
		for index := range max(len(got), len(want)) {
			at := fmt.Sprintf("%s[%d]", path, index)
			if index >= len(got) || index >= len(want) {
				return differ(at, nil, index < len(got), nil, index < len(want))
			}
			if difference := ciParityDifference(at, got[index], want[index]); difference != "" {
				return difference
			}
		}
		return ""
	default:
		if reflect.DeepEqual(got, want) {
			return ""
		}
	}
	return differ(path, got, true, want, true)
}

// ciParityRow is one row of ci_parity_mismatches: the issue, the check and the head of a
// difference, its field and both values.
type ciParityRow struct {
	issue, check, repo, head, field, copyValue, githubValue string
}

func ciParityRows(t *testing.T, database *store.Store) []ciParityRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, check_block_id, repo, head_sha, field, copy_value, github_value
		from ci_parity_mismatches order by issue_key, check_block_id, repo, head_sha, field`)
	if err != nil {
		t.Fatalf("read ci_parity_mismatches: %v", err)
	}
	defer rows.Close()
	var read []ciParityRow
	for rows.Next() {
		var row ciParityRow
		if err := rows.Scan(&row.issue, &row.check, &row.repo, &row.head, &row.field, &row.copyValue, &row.githubValue); err != nil {
			t.Fatalf("read ci_parity_mismatches: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ci_parity_mismatches: %v", err)
	}
	return read
}
