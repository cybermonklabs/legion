package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const goalBuildTester = "build"

type goalMainRun struct {
	Commit     string           `json:"commit"`
	IntendedAt *time.Time       `json:"intended_at"`
	Build      *json.RawMessage `json:"build"`
}

func goalBuildOutcome(raw *json.RawMessage) (dispatchBuildRun, gaps, string) {
	if raw == nil {
		return dispatchBuildRun{}, nil, ""
	}
	run, unread := decodeStrict[dispatchBuildRun]("build", *raw, true)
	if run.Result == nil || slices.ContainsFunc(unread, func(g gap) bool {
		return g.path == "" || g.path == "result" || g.path == "result.outcome"
	}) {
		return run, unread, ""
	}
	return run, unread, run.Result.Outcome
}

type goalBuildSelection struct {
	run     dispatchBuildRun
	unread  gaps
	commit  string
	name    string
	where   string
	summary string
}

func goalAcceptedMainRun(s stagingRead, commit string) (goalBuildSelection, error) {
	for i, run := range s.MainRuns {
		var missing []string
		if run.Commit == "" {
			missing = append(missing, "commit")
		}
		if run.IntendedAt == nil || run.IntendedAt.IsZero() {
			missing = append(missing, "intended_at")
		}
		if run.Build == nil {
			missing = append(missing, "build")
		}
		switch {
		case len(missing) > 0:
			return goalBuildSelection{}, fmt.Errorf("launch %d of the staging's main_runs has no %s", i+1, strings.Join(missing, " or "))
		case i > 0 && run.IntendedAt.Before(*s.MainRuns[i-1].IntendedAt):
			return goalBuildSelection{}, fmt.Errorf("launch %d of the staging's main_runs, at %s, is listed after launch %d at %s, so the list is not oldest first", i+1, run.IntendedAt.UTC().Format(time.RFC3339), i, s.MainRuns[i-1].IntendedAt.UTC().Format(time.RFC3339))
		}
	}
	var accepted goalBuildSelection
	count := 0
	var others []string
	launches := 0
	for i, launch := range s.MainRuns {
		if launch.Commit != commit {
			if !slices.Contains(others, launch.Commit) {
				others = append(others, launch.Commit)
			}
			continue
		}
		launches++
		run, unread, outcome := goalBuildOutcome(launch.Build)
		switch outcome {
		case "":
			return goalBuildSelection{}, fmt.Errorf("launch %d of main at landed commit %s has no readable outcome", i+1, commit)
		case "passed", "failed":
			count++
			accepted = goalBuildSelection{run: run, unread: unread, commit: commit, name: "the full run of main at " + commit, where: "of the full run of main at that commit"}
		}
	}
	switch {
	case count == 1:
		return accepted, nil
	case count > 1:
		return goalBuildSelection{}, fmt.Errorf("%d full runs of main at landed commit %s have an accepted result, so which one Dispatch accepted is unknown", count, commit)
	case launches > 0:
		return goalBuildSelection{}, fmt.Errorf("none of the %d full runs of main at landed commit %s has an accepted result", launches, commit)
	case len(others) > 0:
		return goalBuildSelection{}, fmt.Errorf("the recorded full run of main tested %s, not landed commit %s", strings.Join(others, ", "), commit)
	default:
		return goalBuildSelection{}, fmt.Errorf("no full run of main at landed commit %s is recorded", commit)
	}
}

type goalBuildObjectRead struct {
	Run        string `json:"run"`
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	Data       []byte `json:"data,omitempty"`
	ReadError  string `json:"read_error,omitempty"`
}

func goalBuildStagingPush(s stagingRead) (stagingPushRead, error) {
	for i, push := range s.Pushes {
		if push.N <= 0 {
			return stagingPushRead{}, fmt.Errorf("push %d of %d of staging %s has no push number n, so its last push is ambiguous", i+1, len(s.Pushes), s.ID)
		}
	}
	if _, repeated := uniqueBy("pushes", s.Pushes, func(p stagingPushRead) int { return p.N }); len(repeated) > 0 {
		return stagingPushRead{}, fmt.Errorf("staging %s has more than one push numbered %s, so its last push is ambiguous", s.ID, repeated[0].scope)
	}
	latest := stagingPushRead{}
	if len(s.Pushes) > 0 {
		latest = slices.MaxFunc(s.Pushes, func(a, b stagingPushRead) int { return cmp.Compare(a.N, b.N) })
	}
	if latest.Build == nil {
		return stagingPushRead{}, fmt.Errorf("staging %s's last push %d has no build-service run", s.ID, latest.N)
	}
	return latest, nil
}

func goalSelectBuildLanding(s stagingRead, land landedRecord) (goalBuildSelection, error) {
	push, err := goalBuildStagingPush(s)
	switch {
	case err != nil:
		return goalBuildSelection{}, err
	case land.Tree == "":
		return goalBuildSelection{}, fmt.Errorf("its last commit %s has no tree read", land.Commit)
	case s.Tree == "":
		return goalBuildSelection{}, errors.New("the staging records no tested tree")
	case land.Tree != s.Tree:
		selected, err := goalAcceptedMainRun(s, land.Commit)
		if err != nil {
			return goalBuildSelection{}, fmt.Errorf("main's tree after its merges differs from the tested tree, and %w", err)
		}
		selected.summary = fmt.Sprintf("staging %s: main's tree %s after its merges is not the tested tree %s; judged on the accepted result of the full run of main at landed commit %s", s.ID, land.Tree, s.Tree, land.Commit)
		return selected, nil
	}
	run, unread, outcome := goalBuildOutcome(push.Build)
	name := fmt.Sprintf("its full run's push %d", push.N)
	if outcome != "passed" && outcome != "failed" {
		if outcome == "" {
			outcome = "none recorded"
		} else if run.Result.Reason != "" {
			outcome += " (" + run.Result.Reason + ")"
		}
		return goalBuildSelection{}, fmt.Errorf("%s has no accepted result: outcome %s", name, outcome)
	}
	return goalBuildSelection{run: run, unread: unread, commit: s.SHA, name: name, where: "of its staging's full run",
		summary: fmt.Sprintf("staging %s is judged on the accepted result of its full run, push %d", s.ID, push.N)}, nil
}

func goalBuildGroupRuns(r *goalRecord) (runs, cancelled int, unknown []string) {
	from, end := r.From, r.end()
	for _, s := range r.Stagings {
		if s.Tester != goalBuildTester {
			continue
		}
		for _, push := range s.Pushes {
			run := fmt.Sprintf("build-service group run of staging %s push %d", s.ID, push.N)
			switch {
			case push.IntendedAt.IsZero():
				unknown = append(unknown, run+" has no time")
				continue
			case push.IntendedAt.Before(from) || !push.IntendedAt.Before(end):
				continue
			}
			runs++
			build, _, outcome := goalBuildOutcome(push.Build)
			switch {
			case build.Result == nil:
				unknown = append(unknown, run+" has no end yet")
			case outcome == "":
				unknown = append(unknown, run+" has no readable outcome")
			case outcome == "none":
				cancelled++
			}
		}
	}
	return runs, cancelled, unknown
}

func (selected goalBuildSelection) planObject() (dispatchBuildJob, dispatchBuildObject, error) {
	for _, g := range selected.unread {
		_, key, jobField := strings.Cut(g.path, "].")
		if g.path == "jobs" || strings.HasPrefix(g.path, "jobs[") && jobField && (key == "role" || key == "end") {
			return dispatchBuildJob{}, dispatchBuildObject{}, fmt.Errorf("%s %s", g.path, g.reason)
		}
	}
	if repeated := dispatchBuildIdentityGaps("", selected.run); len(repeated) > 0 {
		return dispatchBuildJob{}, dispatchBuildObject{}, fmt.Errorf("%s %s", repeated[0].path, repeated[0].reason)
	}
	var plan dispatchBuildJob
	for _, job := range selected.run.Jobs {
		if job.Run == "" {
			return dispatchBuildJob{}, dispatchBuildObject{}, fmt.Errorf("%s %s %d job %s of the accepted result has no run key", job.End, job.Role, job.Part, job.Name)
		}
		if job.Role == "plan" && job.End == "complete" {
			if plan.Run != "" {
				return dispatchBuildJob{}, dispatchBuildObject{}, fmt.Errorf("the accepted result has more than one complete plan Job: %s and %s", plan.Run, job.Run)
			}
			plan = job
		}
	}
	if plan.Run == "" {
		return dispatchBuildJob{}, dispatchBuildObject{}, errors.New("the accepted result has no complete plan Job")
	}
	object, ok := goalJobObject(plan, "plan.json")
	if !ok {
		return dispatchBuildJob{}, dispatchBuildObject{}, fmt.Errorf("accepted plan job %s stored no plan.json", plan.Run)
	}
	return plan, object, nil
}

func (selected goalBuildSelection) failedParts(land landedRecord, plan dispatchBuildJob, object dispatchBuildObject) ([]dispatchBuildJob, error) {
	label := "plan.json of accepted job " + plan.Run
	data, err := goalPinnedBuildObject(land, plan, object, label)
	if err != nil {
		return nil, err
	}
	doc, unread := decodeStrict[struct {
		Commit string `json:"commit"`
		Parts  []struct {
			Part int `json:"part"`
		} `json:"parts"`
	}](label, data, false)
	if len(unread) > 0 {
		return nil, fmt.Errorf("%s: %s %s", label, unread[0].path, unread[0].reason)
	}
	if doc.Commit == "" || doc.Commit != selected.commit {
		return nil, fmt.Errorf("%s names commit %q, want %q", label, doc.Commit, selected.commit)
	}
	for i, part := range doc.Parts {
		if part.Part != i+1 {
			return nil, fmt.Errorf("%s lists part %d at position %d", label, part.Part, i+1)
		}
	}
	count := len(doc.Parts)
	for _, job := range selected.run.Jobs {
		if job.Role == "part" && (job.Part <= 0 || job.Part > count) {
			return nil, fmt.Errorf("job %s names part %d outside the plan's %d parts", job.Run, job.Part, count)
		}
	}
	accepted, partGaps := acceptedParts("parts", selected.run.Jobs, count)
	if len(partGaps) > 0 {
		return nil, fmt.Errorf("%s %s", partGaps[0].path, partGaps[0].reason)
	}
	var failed []dispatchBuildJob
	for i := 1; i <= count; i++ {
		job := accepted[i]
		job.GroupExit = strings.TrimSpace(job.GroupExit)
		exit, unread := buildExit(job, "group_exit")
		if len(unread) > 0 {
			return nil, fmt.Errorf("part job %s of the accepted result: %s %s", job.Run, unread[0].path, unread[0].reason)
		}
		switch exit {
		case 0, 4:
		case 1, 3:
			failed = append(failed, job)
		default:
			return nil, fmt.Errorf("part job %s of the accepted result has Bazel exit %d, neither a pass nor a failed build or test", job.Run, exit)
		}
	}
	if selected.run.Result.Outcome == "failed" && len(failed) == 0 {
		return nil, fmt.Errorf("%s failed, and no part job of its accepted result has a failed Bazel exit", selected.name)
	}
	return failed, nil
}

func goalJobObject(job dispatchBuildJob, name string) (dispatchBuildObject, bool) {
	i := slices.IndexFunc(job.Objects, func(o dispatchBuildObject) bool { return o.Name == name })
	if i < 0 {
		return dispatchBuildObject{}, false
	}
	return job.Objects[i], true
}

func goalReadBuildObject(ctx context.Context, prefix, job string, object dispatchBuildObject) ([]byte, error) {
	url := fmt.Sprintf("%s/%s/%s#%d", strings.TrimSuffix(prefix, "/"), job, object.Name, object.Generation)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "gcloud", "storage", "cat", url)
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		message, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("gcloud storage cat exited %d: %s", exit.ExitCode(), message)
	}
	return data, err
}

func (c *apiClient) readBuildLanding(ctx context.Context, o options, s stagingRead, land *landedRecord, readMainRecord func(*landedRecord) error) error {
	var err error
	if land.Tree, err = c.tree(ctx, o.repo, land.Commit); err != nil {
		return err
	}
	selected, err := goalSelectBuildLanding(s, *land)
	if err != nil {
		return err
	}
	plan, object, err := selected.planObject()
	if err != nil {
		return err
	}
	read := func(job dispatchBuildJob, object dispatchBuildObject) error {
		if object.Generation <= 0 {
			return nil
		}
		if o.buildObjects == "" {
			return fmt.Errorf("neither --build-objects nor BUILD_OBJECTS names the object prefix, so %s of accepted job %s cannot be read", object.Name, job.Run)
		}
		read := goalBuildObjectRead{Run: job.Run, Name: object.Name, Generation: object.Generation}
		var err error
		if read.Data, err = goalReadBuildObject(ctx, o.buildObjects, job.Run, object); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			read.ReadError = err.Error()
		}
		land.BuildObjects = append(land.BuildObjects, read)
		return nil
	}
	if err := read(plan, object); err != nil {
		return err
	}
	parts, err := selected.failedParts(*land, plan, object)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if object, ok := goalJobObject(part, mergebot.FailedTargetsName); ok {
			if err := read(part, object); err != nil {
				return err
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return readMainRecord(land)
}

func goalCheckBuildLanding(r *goalRecord, landing goalLanding, land landedRecord, weekUnknown func(string, ...any), out *result) {
	s, names := landing.staging, listed(landing.numbers)
	selected, err := goalSelectBuildLanding(s, land)
	if err != nil {
		weekUnknown("%v", err)
		return
	}
	out.summary = append(out.summary, selected.summary)
	plan, object, err := selected.planObject()
	if err != nil {
		weekUnknown("landed commit %s: %v", land.Commit, err)
		return
	}
	parts, err := selected.failedParts(land, plan, object)
	if err != nil {
		weekUnknown("landed commit %s: %v", land.Commit, err)
		return
	}
	if len(parts) == 0 {
		return
	}
	record, err := selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
	if err != nil {
		out.unread("landed commit %s record: %v", land.Commit, err)
		return
	}
	for _, part := range parts {
		file, why := goalBuildFailedTargets(land, part)
		if why != "" {
			out.unread("landed commit %s: %s", land.Commit, why)
			continue
		}
		if !file.Complete || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s accepted job %s has no complete failed-target file", land.Commit, part.Run)
			continue
		}
		for _, target := range file.Targets {
			if why := target.UnknownBuildFailure(); why != "" {
				out.unread("landed commit %s accepted job %s target %s failed to build %s", land.Commit, part.Run, target.Label, why)
				continue
			}
			who := fmt.Sprintf("landed commit %s, the last merge of staging %s (%s), in the accepted job %s %s,", land.Commit, s.ID, names, part.Run, selected.where)
			goalCheckFailureKeys(record, land.Commit, who, part.Run, target.Label, target.FailedInputKeys, out)
		}
	}
}

func goalBuildFailedTargets(land landedRecord, part dispatchBuildJob) (*mergebot.FailedTargetsFile, string) {
	object, ok := goalJobObject(part, mergebot.FailedTargetsName)
	if !ok {
		return nil, fmt.Sprintf("accepted job %s failed and stored no failed-target file, so its failed tests and their input keys cannot be read", part.Run)
	}
	label := "the failed-target file of accepted job " + part.Run
	data, err := goalPinnedBuildObject(land, part, object, label)
	if err != nil {
		return nil, err.Error()
	}
	evidence := mergebot.DecodeFailedTargets(data)
	if evidence.File == nil {
		return nil, fmt.Sprintf("%s at generation %d is not a failed-target file: %v", label, object.Generation, evidence.DecodeError)
	}
	return evidence.File, ""
}

func goalPinnedBuildObject(land landedRecord, job dispatchBuildJob, object dispatchBuildObject, label string) ([]byte, error) {
	if object.Generation <= 0 {
		return nil, fmt.Errorf("%s has no generation, so it cannot be told from another write of that file", label)
	}
	at := fmt.Sprintf("%s at generation %d", label, object.Generation)
	var match *goalBuildObjectRead
	for i := range land.BuildObjects {
		read := &land.BuildObjects[i]
		if read.Run != job.Run || read.Name != object.Name || read.Generation != object.Generation {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("%s was read more than once", at)
		}
		match = read
	}
	if match == nil {
		return nil, fmt.Errorf("%s was not read", at)
	}
	if match.ReadError != "" {
		return nil, fmt.Errorf("%s cannot be read: %s", at, match.ReadError)
	}
	sum := sha256.Sum256(match.Data)
	got := objectRead{Name: match.Name, Generation: match.Generation, Present: true, Size: int64(len(match.Data)), SHA256: hex.EncodeToString(sum[:])}
	if object.Size == 0 {
		object.Size = got.Size
	}
	if unread := readObject("object", object, got); len(unread) > 0 {
		last := unread[len(unread)-1]
		if last.path == "object.sha256" {
			return nil, fmt.Errorf("%s read with SHA-256 %s is not the accepted SHA-256 %s", at, got.SHA256, object.SHA256)
		}
		return nil, fmt.Errorf("%s %s", at, last.reason)
	}
	return match.Data, nil
}
