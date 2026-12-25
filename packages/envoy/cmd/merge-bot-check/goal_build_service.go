package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const goalBuildTester = "build"

type goalBuildRun struct {
	Jobs   []goalBuildJob   `json:"jobs"`
	Result *goalBuildResult `json:"result"`
}

type goalBuildJob struct {
	Name       string            `json:"name"`
	Run        string            `json:"run,omitempty"`
	Role       string            `json:"role"`
	Part       int               `json:"part"`
	End        string            `json:"end"`
	LostReason string            `json:"lost_reason,omitempty"`
	GroupExit  string            `json:"group_exit,omitempty"`
	Objects    []goalBuildObject `json:"objects,omitempty"`
}

type goalBuildResult struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

type goalBuildObject struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	SHA256     string `json:"sha256"`
}

type goalMainRun struct {
	Commit     string        `json:"commit"`
	IntendedAt *time.Time    `json:"intended_at"`
	Build      *goalBuildRun `json:"build"`
}

func goalAcceptedMainRun(s stagingRead, commit string) (*goalBuildRun, string) {
	for i, run := range s.MainRuns {
		var missing []string
		if run.Commit == "" {
			missing = append(missing, "commit")
		}
		if run.IntendedAt == nil {
			missing = append(missing, "intended_at")
		}
		if run.Build == nil {
			missing = append(missing, "build")
		}
		switch {
		case len(missing) > 0:
			return nil, fmt.Sprintf("launch %d of the staging's main_runs has no %s", i+1, strings.Join(missing, " or "))
		case i > 0 && run.IntendedAt.Before(*s.MainRuns[i-1].IntendedAt):
			return nil, fmt.Sprintf("launch %d of the staging's main_runs, at %s, is listed after launch %d at %s, so the list is not oldest first", i+1, run.IntendedAt.UTC().Format(time.RFC3339), i, s.MainRuns[i-1].IntendedAt.UTC().Format(time.RFC3339))
		}
	}
	var accepted []*goalBuildRun
	var others []string
	launches := 0
	for _, run := range s.MainRuns {
		if run.Commit != commit {
			if !slices.Contains(others, run.Commit) {
				others = append(others, run.Commit)
			}
			continue
		}
		launches++
		if run.Build.Result != nil && (run.Build.Result.Outcome == "passed" || run.Build.Result.Outcome == "failed") {
			accepted = append(accepted, run.Build)
		}
	}
	switch {
	case len(accepted) == 1:
		return accepted[0], ""
	case len(accepted) > 1:
		return nil, fmt.Sprintf("%d full runs of main at landed commit %s have an accepted result, so which one Dispatch accepted is unknown", len(accepted), commit)
	case launches > 0:
		return nil, fmt.Sprintf("none of the %d full runs of main at landed commit %s has an accepted result", launches, commit)
	case len(others) > 0:
		return nil, fmt.Sprintf("the recorded full run of main tested %s, not landed commit %s", strings.Join(others, ", "), commit)
	default:
		return nil, fmt.Sprintf("no full run of main at landed commit %s is recorded", commit)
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
	var latest stagingPushRead
	seen := map[int]bool{}
	for i, push := range s.Pushes {
		switch {
		case push.N <= 0:
			return stagingPushRead{}, fmt.Errorf("push %d of %d of staging %s has no push number n, so its last push is ambiguous", i+1, len(s.Pushes), s.ID)
		case seen[push.N]:
			return stagingPushRead{}, fmt.Errorf("staging %s has more than one push numbered %d, so its last push is ambiguous", s.ID, push.N)
		}
		seen[push.N] = true
		if push.N > latest.N {
			latest = push
		}
	}
	if latest.Build == nil {
		return stagingPushRead{}, fmt.Errorf("staging %s's last push %d has no build-service run", s.ID, latest.N)
	}
	return latest, nil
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
			switch {
			case push.Build == nil || push.Build.Result == nil:
				unknown = append(unknown, run+" has no end yet")
			case push.Build.Result.Outcome == "none":
				cancelled++
			case push.Build.Result.Outcome != "passed" && push.Build.Result.Outcome != "failed":
				unknown = append(unknown, fmt.Sprintf("%s ended with outcome %q, neither passed, failed nor none", run, push.Build.Result.Outcome))
			}
		}
	}
	return runs, cancelled, unknown
}

func (run goalBuildRun) failedParts() (failed []goalBuildJob, unknown []string) {
	accepted := 0
	for _, job := range run.Jobs {
		if job.Role != "part" || job.End != "complete" {
			continue
		}
		accepted++
		if job.Run == "" {
			unknown = append(unknown, fmt.Sprintf("complete part %d job %s of the accepted result has no run key, so its objects cannot be found", job.Part, job.Name))
			continue
		}
		fields := strings.Fields(job.GroupExit)
		if len(fields) == 0 {
			unknown = append(unknown, fmt.Sprintf("part job %s of the accepted result records no Bazel exit (group_exit)", job.Run))
			continue
		}
		exit, err := strconv.Atoi(fields[0])
		switch {
		case err != nil:
			unknown = append(unknown, fmt.Sprintf("part job %s of the accepted result has Bazel exit %q, not a number", job.Run, fields[0]))
		case exit == 0 || exit == 4:
		case exit == 1 || exit == 3:
			failed = append(failed, job)
		default:
			unknown = append(unknown, fmt.Sprintf("part job %s of the accepted result has Bazel exit %d, neither a pass nor a failed build or test", job.Run, exit))
		}
	}
	if accepted == 0 {
		unknown = append(unknown, "the accepted result has no part job that ended complete")
	}
	return failed, unknown
}

func (j goalBuildJob) failedTargetsObject() (goalBuildObject, bool) {
	i := slices.IndexFunc(j.Objects, func(o goalBuildObject) bool { return o.Name == mergebot.FailedTargetsName })
	if i < 0 {
		return goalBuildObject{}, false
	}
	return j.Objects[i], true
}

func goalReadBuildObject(ctx context.Context, prefix, job string, object goalBuildObject) ([]byte, error) {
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
	push, err := goalBuildStagingPush(s)
	if err != nil {
		return err
	}
	run := push.Build
	if land.Tree != s.Tree {
		if run, _ = goalAcceptedMainRun(s, land.Commit); run == nil {
			return nil
		}
	}
	if run.Result == nil {
		return nil
	}
	parts, _ := run.failedParts()
	for _, part := range parts {
		object, ok := part.failedTargetsObject()
		if !ok || object.Generation <= 0 {
			continue
		}
		if o.buildObjects == "" {
			return fmt.Errorf("neither --build-objects nor BUILD_OBJECTS names the object prefix, so the failed-target file of accepted job %s cannot be read", part.Run)
		}
		read := goalBuildObjectRead{Run: part.Run, Name: object.Name, Generation: object.Generation}
		if read.Data, err = goalReadBuildObject(ctx, o.buildObjects, part.Run, object); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			read.Data, read.ReadError = nil, err.Error()
		}
		land.BuildObjects = append(land.BuildObjects, read)
	}
	if len(parts) == 0 {
		return nil
	}
	return readMainRecord(land)
}

func goalCheckBuildLanding(r *goalRecord, landing goalLanding, land landedRecord, weekUnknown func(string, ...any), out *result) {
	s, names := landing.staging, listed(landing.numbers)
	push, err := goalBuildStagingPush(s)
	switch {
	case err != nil:
		weekUnknown("%v", err)
		return
	case land.Tree == "":
		weekUnknown("its last commit %s has no tree read", land.Commit)
		return
	case s.Tree == "":
		weekUnknown("the staging records no tested tree")
		return
	}
	run, where, name := push.Build, "of its staging's full run", fmt.Sprintf("its full run's push %d", push.N)
	if land.Tree == s.Tree {
		out.summary = append(out.summary, fmt.Sprintf("staging %s is judged on the accepted result of its full run, push %d", s.ID, push.N))
	} else {
		out.summary = append(out.summary, fmt.Sprintf("staging %s: main's tree %s after its merges is not the tested tree %s; judged on the accepted result of the full run of main at landed commit %s", s.ID, land.Tree, s.Tree, land.Commit))
		mainRun, why := goalAcceptedMainRun(s, land.Commit)
		if why != "" {
			weekUnknown("main's tree after its merges differs from the tested tree, and %s", why)
			return
		}
		run, where, name = mainRun, "of the full run of main at that commit", "the full run of main at "+land.Commit
	}
	if run.Result == nil || run.Result.Outcome != "passed" && run.Result.Outcome != "failed" {
		outcome := "none recorded"
		if run.Result != nil {
			outcome = run.Result.Outcome
			if run.Result.Reason != "" {
				outcome += " (" + run.Result.Reason + ")"
			}
		}
		weekUnknown("%s has no accepted result: outcome %s", name, outcome)
		return
	}
	parts, unknown := run.failedParts()
	for _, why := range unknown {
		out.unread("landed commit %s: %s", land.Commit, why)
	}
	if run.Result.Outcome == "failed" && len(parts) == 0 && len(unknown) == 0 {
		weekUnknown("%s failed, and no part job of its accepted result has a failed Bazel exit", name)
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
			who := fmt.Sprintf("landed commit %s, the last merge of staging %s (%s), in the accepted job %s %s,", land.Commit, s.ID, names, part.Run, where)
			goalCheckFailureKeys(record, land.Commit, who, part.Run, target.Label, target.FailedInputKeys, out)
		}
	}
}

func goalBuildFailedTargets(land landedRecord, part goalBuildJob) (*mergebot.FailedTargetsFile, string) {
	object, ok := part.failedTargetsObject()
	switch {
	case !ok:
		return nil, fmt.Sprintf("accepted job %s failed and stored no failed-target file, so its failed tests and their input keys cannot be read", part.Run)
	case object.Generation <= 0:
		return nil, fmt.Sprintf("the failed-target file of accepted job %s has no generation, so it cannot be told from another write of that file", part.Run)
	}
	at := fmt.Sprintf("the failed-target file of accepted job %s at generation %d", part.Run, object.Generation)
	i := slices.IndexFunc(land.BuildObjects, func(read goalBuildObjectRead) bool {
		return read.Run == part.Run && read.Name == object.Name && read.Generation == object.Generation
	})
	if i < 0 {
		return nil, at + " was not read"
	}
	read := land.BuildObjects[i]
	if read.ReadError != "" {
		return nil, at + " cannot be read: " + read.ReadError
	}
	sum := sha256.Sum256(read.Data)
	if got := hex.EncodeToString(sum[:]); got != object.SHA256 {
		return nil, fmt.Sprintf("%s read with SHA-256 %s is not the accepted SHA-256 %s", at, got, object.SHA256)
	}
	evidence := mergebot.DecodeFailedTargets(read.Data)
	if evidence.File == nil {
		return nil, fmt.Sprintf("%s is not a failed-target file: %v", at, evidence.DecodeError)
	}
	return evidence.File, ""
}
