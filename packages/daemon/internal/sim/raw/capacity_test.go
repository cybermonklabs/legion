package raw_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func capacityCapture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "captured", "github", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func capacityPages(t *testing.T, name string) []json.RawMessage {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(capacityCapture(t, name)))
	var pages []json.RawMessage
	for {
		var page json.RawMessage
		err := decoder.Decode(&page)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page)
	}
	return pages
}

func capacityJobs(t *testing.T, name string) []raw.Job {
	t.Helper()
	var jobs []raw.Job
	for _, page := range capacityPages(t, name) {
		_, more, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, more...)
	}
	return jobs
}

func capacityRoundTrip(t *testing.T, r *raw.CapacityRepository) *raw.CapacityRepository {
	t.Helper()
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	in := capacity.Inputs{SchemaVersion: capacity.InputVersion, SourceDigest: strings.Repeat("a", 64), WindowDigest: strings.Repeat("b", 64), ProducerRevision: strings.Repeat("c", 40), From: from, End: from.Add(24 * time.Hour), Repositories: map[string]*raw.CapacityRepository{"cybermonklabs/legion": r}, Missing: []capacity.InputGap{}}
	file := filepath.Join(t.TempDir(), "capacity.json.gz")
	digest, _, err := capacity.WriteInputs(file, in)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := capacity.ReadInputs(file, digest)
	if err != nil {
		t.Fatal(err)
	}
	return out.Repositories["cybermonklabs/legion"]
}

func TestAJobRanOnlyWithARunnerAndSteps(t *testing.T) {
	jobs := capacityJobs(t, "jobs-legion-47635160871.json")
	var skipped, cancelled, ran int
	for _, job := range jobs {
		if job.Conclusion != nil && *job.Conclusion == "skipped" {
			skipped++
			if job.Ran() {
				t.Errorf("skipped job acquired a runner: %+v", job)
			}
		}
		if job.ID == 146040129003 {
			cancelled++
			if job.Started == nil || job.Ran() || job.RunnerID == nil || *job.RunnerID != 0 || job.RunnerName == nil || *job.RunnerName != "" || len(job.Steps) != 0 {
				t.Fatalf("queued-cancelled job = %+v", job)
			}
		}
		if job.Ran() {
			ran++
		}
	}
	if len(jobs) != 107 || skipped == 0 || cancelled != 1 || ran == 0 {
		t.Fatalf("jobs=%d skipped=%d queued-cancelled=%d ran=%d", len(jobs), skipped, cancelled, ran)
	}
	id, name := int64(1), "runner"
	for _, job := range []raw.Job{{RunnerID: &id}, {RunnerName: &name}, {Steps: []raw.Step{{Name: "step"}}}} {
		if job.Ran() {
			t.Error("runner alone or steps alone were counted as work")
		}
	}
	posted, aggregate := false, false
	for _, job := range capacityJobs(t, "jobs-reported-44994579769.json") {
		switch job.ID {
		case 137122973497:
			posted = true
			if job.Ran() || job.RunnerID != nil || job.RunnerName != nil || len(job.Steps) != 0 {
				t.Fatal("a custom posted check became a runner job")
			}
		case 137127486246:
			aggregate = true
			if !job.Ran() || len(job.Steps) != 8 {
				t.Fatal("the actual aggregate job lost its runner or steps")
			}
		}
	}
	if !posted || !aggregate {
		t.Fatal("the jobs listing lost a custom post or the distinct aggregate job")
	}
}

func TestTheJobStepsAreKept(t *testing.T) {
	jobs := capacityJobs(t, "jobs-legion-47635913693.json")
	var hold *raw.Job
	for i := range jobs {
		if jobs[i].ID == 146055700627 {
			hold = &jobs[i]
		}
	}
	if hold == nil {
		t.Fatal("captured hold job is missing")
	}
	if len(hold.Steps) != 10 || hold.Steps[6].Name != "Hold a failing verdict until this group is the front of the queue" || hold.Steps[6].Started.Format(time.RFC3339) != "2026-12-06T11:05:02Z" || hold.Steps[6].Completed.Format(time.RFC3339) != "2026-12-06T11:10:06Z" {
		t.Fatalf("captured hold step = %+v", hold.Steps)
	}
	round := capacityRoundTrip(t, &raw.CapacityRepository{Jobs: map[int64][]raw.Job{47635913693: jobs}})
	if !reflect.DeepEqual(round.Jobs[47635913693], jobs) {
		t.Fatal("a job or step field was lost entering the capacity input")
	}
	untimed := []byte(`{"total_count":1,"jobs":[{"id":1,"name":"untimed","run_id":2,"run_attempt":1,"status":"completed","runner_id":1,"steps":[{"number":1,"name":"work","status":"completed","conclusion":"success","completed_at":"2026-12-06T11:00:00Z"}]}]}`)
	_, read, err := raw.ParseJobs(untimed)
	if err != nil {
		t.Fatal(err)
	}
	if !read[0].Ran() || read[0].Steps[0].Timed() || read[0].Steps[0].Started != nil {
		t.Fatal("an untimed step was dropped or given a guessed start")
	}
	round = capacityRoundTrip(t, &raw.CapacityRepository{Jobs: map[int64][]raw.Job{2: read}})
	if round.Jobs[2][0].Steps[0].Timed() {
		t.Fatal("round-trip invented missing step timing")
	}
	// The attempt listing includes custom check posts as ci-ok rows too. Keep
	// their check times distinct from the actual aggregate job's later end.
	reportedJobs := capacityJobs(t, "jobs-reported-44994579769.json")
	var checks []raw.CheckRun
	for _, page := range capacityPages(t, "check-runs-reported-44994579769.json") {
		_, read, err := raw.ParseCheckRuns(page)
		if err != nil {
			t.Fatal(err)
		}
		checks = append(checks, read...)
	}
	const head = "58f30a673a598aa1a7f8be5d1e7c351cbb149335"
	reported := capacityRoundTrip(t, &raw.CapacityRepository{
		Jobs:      map[int64][]raw.Job{44994579769: reportedJobs},
		CheckRuns: map[string][]raw.CheckRun{head: checks},
	})
	if !reflect.DeepEqual(reported.Jobs[44994579769], reportedJobs) || !reflect.DeepEqual(reported.CheckRuns[head], checks) {
		t.Fatal("posted checks or job facts changed entering the capacity input")
	}
	var postTime, aggregateEnd *time.Time
	for _, check := range reported.CheckRuns[head] {
		if check.ID == 137122973497 {
			if check.ExternalID == nil || *check.ExternalID != "ci-ok-post:44994579769" {
				t.Fatal("the early post lost its source marker")
			}
			postTime = check.Completed
		}
	}
	for _, job := range reported.Jobs[44994579769] {
		if job.ID == 137127486246 {
			aggregateEnd = job.Completed
		}
	}
	if postTime == nil || aggregateEnd == nil || postTime.Format(time.RFC3339) != "2026-11-22T06:38:51Z" || aggregateEnd.Format(time.RFC3339) != "2026-11-22T07:00:51Z" || !postTime.Before(*aggregateEnd) {
		t.Fatal("an early check post became a fabricated early aggregate end")
	}
}

func TestTheRunProvenanceFieldsAreKept(t *testing.T) {
	run, err := raw.ParseRun(capacityCapture(t, "run-46195915320.json"))
	if err != nil {
		t.Fatal(err)
	}
	if run.ID != 46195915320 || run.Path != ".github/workflows/large-pr-lanes.yaml" || run.HeadSHA != "0fd24ce05888c56880b4d8dcf5f25f0d73135e49" || run.HeadBranch == "" || len(run.ReferencedWorkflows) != 45 || run.PullRequestRefs == nil || len(run.PullRequestRefs) != 0 {
		t.Fatalf("run provenance = %+v", run)
	}
	for _, w := range run.ReferencedWorkflows {
		if w.SHA != "2c439512d765dd64a910bdf2e45408e6a3942a1b" || w.Ref != "refs/pull/6097/merge" || !strings.Contains(w.Path, "/.github/workflows/") {
			t.Errorf("referenced workflow = %+v", w)
		}
	}
	round := capacityRoundTrip(t, &raw.CapacityRepository{Runs: []raw.Run{run}})
	if !reflect.DeepEqual(round.Runs, []raw.Run{run}) {
		t.Fatal("run provenance changed entering the capacity input")
	}
}

func TestOnlyTheCheckoutLinesOfAJobLogAreKept(t *testing.T) {
	kept, err := raw.ParseCheckoutLog(capacityCapture(t, "checkout-139139044228.json"))
	if err != nil {
		t.Fatal(err)
	}
	if kept.JobID != 139139044228 || len(kept.Lines) != 3 || kept.Digest != "f0c44ff808ee61f863fbb6d13ced2931499946706d5d315b9b123fe9e7507a61" {
		t.Fatalf("checkout record = %+v", kept)
	}
	mixed := "unrelated private job output\n" + kept.Lines[0] + "\n" + kept.Lines[1] + "\n[command]/usr/bin/git log -1 --format=%H\n" + kept.Lines[2] + "\nother job output\n"
	read, err := raw.FilterCheckoutLog(kept.JobID, kept.ReadAt, strings.NewReader(mixed))
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(mixed))
	if !reflect.DeepEqual(read.Lines, kept.Lines) || read.Digest != hex.EncodeToString(want[:]) {
		t.Fatalf("filtered checkout = %+v", read)
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("private")) || bytes.Contains(encoded, []byte("other job output")) || bytes.Contains(encoded, []byte("log -1")) {
		t.Fatal("non-checkout log output was persisted")
	}
	full := capacityRoundTrip(t, &raw.CapacityRepository{CheckoutLogs: map[int64]raw.CheckoutLog{45595123202: kept}})
	if !reflect.DeepEqual(full.CheckoutLogs[45595123202], kept) {
		t.Fatal("checkout digest or lines changed")
	}
}

func TestTheActivityRecordKeepsEveryBaseTip(t *testing.T) {
	var entries []raw.Activity
	for _, page := range capacityPages(t, "activity-main.json") {
		read, err := raw.ParseActivity(page)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, read...)
	}
	want := map[string][2]string{
		"2026-01-31T23:01:10Z": {strings.Repeat("0", 40), "5b48442cf644d7132e56be3c53c16749403bd824"},
		"2026-01-31T23:10:11Z": {"5b48442cf644d7132e56be3c53c16749403bd824", "9779143b0df5a0448e50371161646c1b5fc541db"},
		"2026-11-06T19:34:41Z": {"eb69b0a7501b03a1f8faeca06a97cea7167b5c09", "a45b1bab1ef214bd489e54918b4d39b19c3d3729"},
	}
	for _, a := range entries {
		key := a.At.Format(time.RFC3339)
		if pair, held := want[key]; held {
			if a.Before != pair[0] || a.After != pair[1] || !a.MovesTip("refs/heads/main") {
				t.Fatalf("base transition = %+v", a)
			}
			delete(want, key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing base transitions: %v", want)
	}
	prMerge := false
	for _, page := range capacityPages(t, "activity-pr-merge.json") {
		read, err := raw.ParseActivity(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range read {
			if a.At.Format(time.RFC3339) == "2026-02-01T15:17:46Z" {
				prMerge = a.Type == "pr_merge" && strings.HasPrefix(a.Before, "18d58c5b") && strings.HasPrefix(a.After, "b622be5b")
			}
		}
	}
	if !prMerge {
		t.Fatal("real pr_merge transition was lost")
	}
	future := raw.Activity{Ref: "refs/heads/main", Before: strings.Repeat("a", 40), After: strings.Repeat("b", 40), Type: "future_tip_kind"}
	if !future.MovesTip("refs/heads/main") || future.MovesTip("refs/heads/other") {
		t.Fatal("tip movement depended on a known activity type")
	}
	future.After = future.Before
	if future.MovesTip("refs/heads/main") {
		t.Fatal("metadata-only activity moved a tip")
	}
}

func TestARawDirectoryWithoutCapacityFilesBuildsTheSameWindow(t *testing.T) {
	w, err := raw.Build(filepath.Join("testdata", "raw", "r2-complete"), raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Produced from an isolated archive of frozen simulator base
	// bc9a43e5f0a1f589bce4aa82f5b0727ac09e4b03, the base this branch last merged, without this change.
	const baseline = "2171f29869c2dcddc689f850b410aa13fa8eb00d8f8d504773db725a5cfba3b7"
	digest, size, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
	if err != nil {
		t.Fatal(err)
	}
	if digest != baseline || size != 3817 {
		t.Fatalf("baseline window changed: sha256 %s size %d; want %s size 3817", digest, size, baseline)
	}
}
