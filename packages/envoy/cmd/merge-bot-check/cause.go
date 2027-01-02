package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func causeCommand() subcommand {
	command := newSubcommand("cause", `Replays a completed staging run's cause for the given pull requests at their tested heads. It prints the failed targets left out using recorded base attempts, the members that reach other failures, and the cause verdict. It reads GitHub and Dispatch without starting a run.`, collectCause, checkCause)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		var members string
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.IntVar(&o.attempt, "attempt", 1, "exact attempt to replay")
		fs.StringVar(&members, "members", "", "staging pull requests as number@full-commit-SHA, separated by commas")
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if o.run <= 0 || o.attempt <= 0 {
			return errors.New("cause requires --run and a positive --attempt")
		}
		var err error
		o.members, err = parseCauseMembers(fs.Lookup("members").Value.String())
		return err
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateReplayArguments(fs,
			replayArgument{"run", o.run > 0, "be a positive workflow run ID"},
			replayArgument{"attempt", o.attempt > 0, "be a positive run attempt number"},
		); err != nil {
			return err
		}
		if !suppliedFlag(fs, "members") {
			return nil
		}
		var err error
		o.members, err = parseCauseMembers(fs.Lookup("members").Value.String())
		return err
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*causeRecord)
		if o.fromFile != "" {
			if err := prepareCauseSelectors(r, o, fs); err != nil {
				return err
			}
		}
		var err error
		r.Actions, err = actionsForReplay(r.Actions, o.actions)
		return err
	}
	return command
}

type causeMember struct {
	number int
	head   string
}

func parseCauseMembers(value string) ([]causeMember, error) {
	var members []causeMember
	seen := map[int]bool{}
	for word := range strings.SplitSeq(value, ",") {
		n, head, found := strings.Cut(word, "@")
		number, err := strconv.Atoi(n)
		if !found || err != nil || number <= 0 || !commitid.Valid(head) || seen[number] {
			return nil, errors.New("--members must list distinct pull requests as number@full-commit-SHA with positive pull request numbers")
		}
		seen[number] = true
		members = append(members, causeMember{number, head})
	}
	return members, nil
}

func causeMembersSelector(members []causeMember) string {
	list := make([]string, 0, len(members))
	for _, member := range members {
		list = append(list, strconv.Itoa(member.number)+"@"+member.head)
	}
	slices.Sort(list)
	return strings.Join(list, ",")
}

func prepareCauseSelectors(r *causeRecord, o options, fs *flag.FlagSet) error {
	if r.Repo == "" {
		r.Repo = o.repo
	}
	if err := replayRepo(r.Repo, o); err != nil {
		return err
	}
	if err := replayNumberSelector(&r.Run.ID, o.run, fs, "run"); err != nil {
		return err
	}
	if err := replayNumberSelector(&r.Run.Attempt, o.attempt, fs, "attempt"); err != nil {
		return err
	}
	if !suppliedFlag(fs, "members") {
		return nil
	}
	supplied := fs.Lookup("members").Value.String()
	members := o.members
	if r.Members == "" {
		if len(r.Changes) != 0 {
			recordedNumbers := make([]int, len(r.Changes))
			for i, change := range r.Changes {
				recordedNumbers[i] = change.Number
			}
			suppliedNumbers := make([]int, len(members))
			for i, member := range members {
				suppliedNumbers[i] = member.number
			}
			slices.Sort(recordedNumbers)
			slices.Sort(suppliedNumbers)
			if !slices.Equal(recordedNumbers, suppliedNumbers) {
				return fmt.Errorf("--members %q differs from the recorded pull request numbers %s. The record has no member heads to compare", supplied, listed(recordedNumbers))
			}
		}
		r.Members = causeMembersSelector(members)
		return nil
	}
	recorded, err := parseCauseMembers(r.Members)
	if err == nil && causeMembersSelector(recorded) == causeMembersSelector(members) {
		return nil
	}
	_, err = replaySelector(r.Members, supplied, "--members")
	return err
}

func replayNumberSelector[T int | int64](recorded *T, supplied T, fs *flag.FlagSet, name string) error {
	if !suppliedFlag(fs, name) {
		return nil
	}
	if *recorded == 0 {
		*recorded = supplied
		return nil
	}
	_, err := replaySelector(strconv.FormatInt(int64(*recorded), 10), strconv.FormatInt(int64(supplied), 10), "--"+name)
	return err
}

type causeRecord struct {
	Actions      *stagingConfig          `json:"actions,omitempty"`
	Repo         string                  `json:"repo,omitempty"`
	Members      string                  `json:"members,omitempty"`
	Run          workflowRun             `json:"run"`
	Changes      []mergebot.MemberChange `json:"changes"`
	Cancelled    bool                    `json:"cancelled"`
	Jobs         []causeJob              `json:"jobs"`
	BaseRuns     []mergebot.BaseRun      `json:"base_runs"`
	BaseEvidence []archivedBaseFile      `json:"base_evidence"`
}

type causeJob struct {
	Name  string                      `json:"name"`
	File  *mergebot.FailedTargetsFile `json:"file,omitempty"`
	Error string                      `json:"decode_error,omitempty"`
	Setup bool                        `json:"setup_only,omitempty"`
}

func (c *apiClient) pinnedWorkflowAttempt(ctx context.Context, repo, workflow string, id int64, attempt int) (workflowRun, error) {
	var run workflowRun
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d", repo, id, attempt), &run); err != nil {
		return run, err
	}
	if run.ID != id || run.Attempt != attempt || run.HeadSHA == "" || run.Path != workflowPath(workflow) || run.Status != "completed" {
		return run, fmt.Errorf("run %d attempt %d is not a completed %s attempt", id, attempt, workflow)
	}
	return run, nil
}

func collectCause(ctx context.Context, c *apiClient, o options, record *causeRecord) error {
	record.Actions = o.actions
	record.Repo = o.repo
	record.Members = causeMembersSelector(o.members)
	record.Run.ID, record.Run.Attempt = o.run, o.attempt
	if err := actionsEvidence(o.actions); err != nil {
		return err
	}
	if err := replayCauseAttempt(o.attempt); err != nil {
		return err
	}
	run, err := c.pinnedWorkflowAttempt(ctx, o.repo, o.actions.Workflow, o.run, o.attempt)
	if err != nil {
		return err
	}
	record.Run = run
	if run.Event != mergebot.StagingRunEvent || !stagingRef.MatchString(run.HeadBranch) {
		return fmt.Errorf("run %d does not identify a staging push", o.run)
	}
	// The branch prefix is the operator's, so only the bot's own tail is read: stagingRef has
	// just matched the staging's UUIDv7 and the push number as the last two segments.
	segments := strings.Split(run.HeadBranch, "/")
	id, ordinal := segments[len(segments)-2], segments[len(segments)-1]
	pushNumber, _ := strconv.Atoi(ordinal)
	stagingID, err := uuid.Parse(id)
	if err != nil {
		return err
	}
	seconds, nanos := stagingID.Time().UnixTime()
	created := time.Unix(seconds, nanos).UTC()
	staging, err := c.causeStaging(ctx, o.repo, id, run, created)
	if err != nil {
		return err
	}
	push := slices.IndexFunc(staging.Pushes, func(p stagingPushRead) bool { return p.N == pushNumber && p.Run == o.run })
	if push < 0 || staging.BaseSHA == "" {
		return fmt.Errorf("staging %s does not record the push for run %d and its base", id, o.run)
	}
	if len(staging.Members) != len(o.members) {
		return fmt.Errorf("--members does not list the members of staging %s", id)
	}
	for _, member := range o.members {
		if !slices.ContainsFunc(staging.Members, func(m goalMember) bool { return m.Number == member.number && m.Head == member.head }) {
			return fmt.Errorf("#%d at %s is not a member of staging %s", member.number, member.head, id)
		}
	}
	client, err := githubapp.NewRepositoryReader(c.github, func(_ context.Context, owner, name string) (string, int64, time.Time, error) {
		if owner+"/"+name != o.repo || c.githubToken == "" {
			return "", 0, time.Time{}, fmt.Errorf("GH_TOKEN is required for the GitHub reads of %s", o.repo)
		}
		return c.githubToken, 1, time.Now().Add(requestTimeout), nil
	}, githubapp.WithHTTPClient(c.http))
	if err != nil {
		return err
	}
	reads := mergebotgithub.New(client).ForStaging(nil)
	failures, err := reads.FailedTargets(ctx, o.repo, mergebot.GroupRun{
		ID: o.run, Attempt: o.attempt, HeadSHA: staging.SHA, BaseSHA: staging.BaseSHA, Completed: true, Conclusion: run.Conclusion,
	})
	if err != nil {
		return err
	}
	record.Cancelled = failures.Cancelled
	for _, job := range failures.Jobs {
		row := causeJob{Name: job.Name, File: job.Evidence.File, Setup: job.SetupOnly}
		if job.Evidence.DecodeError != nil {
			row.Error = job.Evidence.DecodeError.Error()
		}
		record.Jobs = append(record.Jobs, row)
	}
	for _, member := range o.members {
		change, err := reads.Changes(ctx, o.repo, member.number, member.head)
		if err != nil {
			return err
		}
		record.Changes = append(record.Changes, change)
	}
	record.BaseRuns = staging.Pushes[push].BaseRuns
	record.BaseEvidence, err = c.readRecordedBase(ctx, o.repo, staging.BaseSHA, o.actions.Workflow, record.BaseRuns, reads.FailedTargets)
	return err
}

func (c *apiClient) causeStaging(ctx context.Context, repo, id string, run workflowRun, created time.Time) (stagingRead, error) {
	for day := 0; day <= 1; day++ {
		var stages stagingDay
		date := created.AddDate(0, 0, day).Format(time.DateOnly)
		if err := c.dispatchGet(ctx, "staging", repo, date, &stages); err != nil {
			return stagingRead{}, err
		}
		for _, stage := range stages.Stagings {
			if stage.ID == id && stage.SHA == run.HeadSHA {
				return stage, nil
			}
		}
	}
	return stagingRead{}, fmt.Errorf("no staging record identifies run %d at %s", run.ID, run.HeadSHA)
}

func replayCauseAttempt(attempt int) error {
	if attempt != 1 {
		return fmt.Errorf("the staging report records base attempts only for attempt 1, not attempt %d", attempt)
	}
	return nil
}

func checkCause(record *causeRecord, o options) result {
	var out result
	if record.Run.ID <= 0 || record.Run.Attempt <= 0 || len(record.Changes) == 0 {
		out.unread("the replay has no recorded run attempt or member changes")
		return out
	}
	if err := replayCauseAttempt(record.Run.Attempt); err != nil {
		out.unread("%v", err)
		return out
	}
	actions, err := actionsForReplay(record.Actions, o.actions)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	if actions != nil {
		if err := actionsEvidence(actions); err != nil {
			out.unread("%v", err)
			return out
		}
		if failBotNames(&out, actions) {
			return out
		}
		if record.Run.Path != workflowPath(actions.Workflow) {
			out.unread("staging run %d has workflow path %q, need %s", record.Run.ID, record.Run.Path, workflowPath(actions.Workflow))
			return out
		}
	}
	if len(record.Jobs) == 0 {
		out.unread("staging run %d attempt %d records no classified failed jobs", record.Run.ID, record.Run.Attempt)
		return out
	}
	base, err := filesForRecordedBase(record.BaseRuns, record.BaseEvidence)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	failures := mergebot.RunFailures{Cancelled: record.Cancelled}
	for _, job := range record.Jobs {
		evidence := mergebot.FailedTargetEvidence{File: job.File}
		if job.Error != "" {
			evidence.DecodeError = errors.New(job.Error)
		}
		failures.Jobs = append(failures.Jobs, mergebot.FailedJob{Name: job.Name, Evidence: evidence, SetupOnly: job.Setup})
	}
	cause := failures.StagingCause(record.Changes, base)
	if err := unmatchedRecordedBase(record.BaseRuns, cause.BaseRuns); err != nil {
		out.unread("%v", err)
		return out
	}
	for _, target := range cause.Omitted {
		var refs []string
		for _, ref := range target.BaseRuns {
			refs = append(refs, fmt.Sprintf("%d attempt %d", ref.Run, ref.Attempt))
		}
		out.summary = append(out.summary, fmt.Sprintf("left out %s (%s): base run %s", target.Label, target.Job, strings.Join(refs, ", ")))
	}
	for _, target := range cause.Targets {
		members := "no members"
		if len(target.Members) != 0 {
			members = listed(target.Members)
		}
		out.summary = append(out.summary, fmt.Sprintf("%s (%s): %s", target.Label, target.Status, members))
	}
	for _, job := range cause.NoResult {
		out.summary = append(out.summary, fmt.Sprintf("failed job %s has no result: its Bazel ended for a fault of the build service, or the build service lost an input of a failed target", job))
	}
	if cause.Unknown != "" {
		out.unread("%s", cause.Unknown)
	}
	verdict, _ := cause.Verdict()
	out.summary = append(out.summary, "verdict: "+string(verdict))
	return out
}
