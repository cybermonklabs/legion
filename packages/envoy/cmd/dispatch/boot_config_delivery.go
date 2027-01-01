package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotbuild"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type deliveryBootConfig struct {
	ClosePullRequests              bool
	MergeWindowRepos               []string
	MergeWindowWorkerURL           string
	MergeWindowContentsTokens      githubapp.RepositoryTokenSource
	MergeWindowQueueCaps           mergewindow.QueueCaps
	MergeWindowRunningHolderLimits mergewindow.RunningHolderLimits
	MergeWindowCIGate              []string
	MergeBotModes                  mergebot.Modes
	MergeBotMainFailureDocument    string
	MergeBotGroupSizes             mergebot.GroupSizes
	MergeBotStacks                 mergebot.Stacks
	MergeBotProfiles               brokertokens.MergeBotProfiles
	MergeBotStagingChecks          mergebot.StagingCheckLists
	MergeBotCheckWait              time.Duration
	MergeBotBroker                 brokertokens.Config
	MergeGroupCancels              []mergecancel.Entry
	CancelApp                      *auth.AppConfig
	MergeBotNewStagingTester       string
	MergeBotBuildTester            *mergebotbuild.Loaded
	MergeBotSecondRun              bool
	IntakeTakeDeadline             clock.Deadline
	DeliveryReconcileInterval      time.Duration
	ParentPullRequestReadEvery     time.Duration
}

func collectBootDeliveryFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.MergeWindowRepos, err = mergeWindowRepos(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_WINDOW_REPOS", err)
	mergeWindowReposValid := err == nil
	boot.MergeWindowWorkerURL, err = mergeWindowWorkerURL(env, boot.MergeWindowRepos)
	problems.invalid("DISPATCH_MERGE_WINDOW_WORKER_URL", err)
	if mergeWindowReposValid {
		boot.MergeWindowQueueCaps, err = mergeWindowQueueCaps(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowQueueCapsWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", err)
	if mergeWindowReposValid {
		boot.MergeWindowRunningHolderLimits, err = mergeWindowRunningHolderLimits(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowRunningHolderLimitsWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", err)
	if mergeWindowReposValid {
		boot.MergeBotModes, err = mergeBotModes(env, boot.MergeWindowRepos)
	} else {
		err = mergeBotModesWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_BOT_MODES", err)
	if mergeWindowReposValid {
		// A refused modes setting yields no recording repositories to require a size for;
		// explicit sizes are still checked against the valid repository list.
		boot.MergeBotGroupSizes, err = mergeBotGroupSizes(env, boot.MergeWindowRepos, boot.MergeBotModes)
	} else {
		err = mergeBotGroupSizesWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_BOT_GROUP_SIZES", err)
	if mergeWindowReposValid {
		boot.MergeBotStacks, err = mergeBotStacks(env, boot.MergeWindowRepos)
	} else {
		err = mergeBotStacksWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_BOT_STACKS", err)
	if mergeWindowReposValid {
		boot.MergeBotStagingChecks, err = mergeBotStagingChecks(env, boot.MergeWindowRepos)
	} else {
		err = mergeBotStagingChecksWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_BOT_STAGING_CHECKS", err)
	boot.MergeBotCheckWait, err = mergeBotCheckWait(env)
	problems.invalid("DISPATCH_MERGE_BOT_CHECK_WAIT", err)
	boot.MergeBotNewStagingTester, err = mergeBotNewStagingTester(env)
	problems.invalid("DISPATCH_MERGE_BOT_NEW_STAGING_TESTER", err)
	boot.MergeBotBuildTester, err = mergeBotBuildTester(env, boot.MergeBotNewStagingTester)
	problems.invalid("DISPATCH_MERGE_BOT_BUILD_TESTER_FILE", err)
	const mainFailureDocument = "DISPATCH_MERGE_BOT_MAIN_FAILURE_DOCUMENT"
	if raw := strings.TrimSpace(env.get(mainFailureDocument)); raw != "" {
		document, err := uuid.Parse(raw)
		if err != nil || document == uuid.Nil {
			problems.invalid(mainFailureDocument, errors.New("want the UUID of the main failure document"))
		} else {
			boot.MergeBotMainFailureDocument = document.String()
		}
	} else if boot.MergeBotBuildTester != nil || boot.MergeBotNewStagingTester == mergebot.TesterBuild {
		for _, mode := range boot.MergeBotModes {
			if mode == mergebot.ModeLand {
				problems.add(mainFailureDocument, "required", errors.New(mainFailureDocument+" is required when the build tester is configured and a repository is in land mode"))
				break
			}
		}
	}
	switch strings.TrimSpace(env.get("DISPATCH_MERGE_BOT_SECOND_RUN")) {
	case "", "off":
	case "on":
		boot.MergeBotSecondRun = true
	default:
		problems.invalid("DISPATCH_MERGE_BOT_SECOND_RUN", errors.New(`DISPATCH_MERGE_BOT_SECOND_RUN must be unset, empty, "off" or "on"`))
	}
	if mergeWindowReposValid {
		boot.MergeBotProfiles, err = mergeBotProfiles(env, boot.MergeWindowRepos)
	} else {
		err = mergeBotProfilesWithoutRepos(env)
	}
	problems.invalid(mergeBotProfilesSetting, err)
	if mergeWindowReposValid {
		boot.MergeWindowCIGate, err = mergeWindowCIGate(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowCIGateWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", err)
	boot.MergeBotBroker = mergeBotBroker(env, problems)
	boot.MergeGroupCancels, err = mergeGroupCancels(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_GROUP_CANCELS", err)
	boot.CancelApp = cancelApp(env, boot.MergeGroupCancels, problems)
	if !mergeWindowReposValid && boot.NATSDisabled && !problems.stop() {
		collectMergeWindowMembership(env, nil, problems)
	}
	if value, set := env.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
		if value != "on" {
			problems.invalid("DISPATCH_CLOSE_PULL_REQUESTS", errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`))
		} else {
			boot.ClosePullRequests = true
		}
	}
	return boot
}

func mergeWindowRepos(env settingValues, natsDisabled bool) ([]string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_REPOS"))
	if raw == "" {
		return nil, nil
	}
	if natsDisabled {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS requires NATS; unset DISPATCH_NATS_DISABLED")
	}
	var repos []string
	seen := map[string]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		value = strings.ToLower(entry)
		if err := conflicts.CheckRepo(value); err != nil {
			return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_REPOS: repository %q: %w", entry, err)
		}
		if !seen[value] {
			repos = append(repos, value)
			seen[value] = true
		}
	}
	return repos, nil
}

func mergeWindowQueueCaps(env settingValues, repos []string) (mergewindow.QueueCaps, error) {
	caps, err := mergewindow.ParseQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return caps, nil
}

func mergeWindowQueueCapsWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckQueueCaps(env.get("DISPATCH_MERGE_WINDOW_QUEUE_CAPS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_QUEUE_CAPS: %w", err)
	}
	return nil
}

func mergeWindowRunningHolderLimits(env settingValues, repos []string) (mergewindow.RunningHolderLimits, error) {
	limits, err := mergewindow.ParseRunningHolderLimits(env.get("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: %w", err)
	}
	return limits, nil
}

func mergeWindowRunningHolderLimitsWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckRunningHolderLimits(env.get("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: %w", err)
	}
	return nil
}

func mergeBotModes(env settingValues, repos []string) (mergebot.Modes, error) {
	modes, err := mergebot.ParseModes(env.get("DISPATCH_MERGE_BOT_MODES"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return modes, nil
}

func mergeWindowCIGate(env settingValues, repos []string) ([]string, error) {
	gated, err := mergewindow.ParseCIGate(env.get("DISPATCH_MERGE_WINDOW_CI_GATE"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: %w", err)
	}
	return gated, nil
}

func mergeWindowCIGateWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckCIGate(env.get("DISPATCH_MERGE_WINDOW_CI_GATE")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_CI_GATE: %w", err)
	}
	return nil
}

func mergeBotModesWithoutRepos(env settingValues) error {
	if _, err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_MODES: %w", err)
	}
	return nil
}

func mergeBotGroupSizes(env settingValues, repos []string, modes mergebot.Modes) (mergebot.GroupSizes, error) {
	sizes, err := mergebot.ParseGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES"), repos, modes)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return sizes, nil
}

func mergeBotGroupSizesWithoutRepos(env settingValues) error {
	if err := mergebot.CheckGroupSizes(env.get("DISPATCH_MERGE_BOT_GROUP_SIZES")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_GROUP_SIZES: %w", err)
	}
	return nil
}

func mergeBotStacks(env settingValues, repos []string) (mergebot.Stacks, error) {
	stacks, err := mergebot.ParseStacks(env.get("DISPATCH_MERGE_BOT_STACKS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return stacks, nil
}

func mergeBotStacksWithoutRepos(env settingValues) error {
	if err := mergebot.CheckStacks(env.get("DISPATCH_MERGE_BOT_STACKS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_STACKS: %w", err)
	}
	return nil
}

func mergeBotStagingChecks(env settingValues, repos []string) (mergebot.StagingCheckLists, error) {
	lists, err := mergebot.ParseStagingCheckLists(env.get("DISPATCH_MERGE_BOT_STAGING_CHECKS"), repos)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_MERGE_BOT_STAGING_CHECKS: %w", err)
	}
	return lists, nil
}

func mergeBotStagingChecksWithoutRepos(env settingValues) error {
	if err := mergebot.CheckStagingCheckLists(env.get("DISPATCH_MERGE_BOT_STAGING_CHECKS")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_BOT_STAGING_CHECKS: %w", err)
	}
	return nil
}

func mergeBotCheckWait(env settingValues) (time.Duration, error) {
	wait, err := mergebot.ParseCheckWait(env.get("DISPATCH_MERGE_BOT_CHECK_WAIT"))
	if err != nil {
		return 0, fmt.Errorf("DISPATCH_MERGE_BOT_CHECK_WAIT: %w", err)
	}
	return wait, nil
}

func mergeWindowWorkerURL(env settingValues, repos []string) (string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_WORKER_URL"))
	if raw == "" {
		if len(repos) > 0 {
			return "", fmt.Errorf("DISPATCH_MERGE_WINDOW_WORKER_URL is required beside DISPATCH_MERGE_WINDOW_REPOS: the merge window asks its conflict worker")
		}
		return "", nil
	}
	return httpURLSetting("DISPATCH_MERGE_WINDOW_WORKER_URL", "the merge window's conflict worker", raw)
}

var workflowFile = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

func mergeGroupCancels(env settingValues, natsDisabled bool) ([]mergecancel.Entry, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_MERGE_GROUP_CANCELS"))
	if raw == "" {
		return nil, nil
	}
	if natsDisabled {
		return nil, errors.New("DISPATCH_MERGE_GROUP_CANCELS requires NATS; unset DISPATCH_NATS_DISABLED")
	}
	var cancels []mergecancel.Entry
	seen := map[mergecancel.Entry]bool{}
	for _, value := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(value)
		owner, rest, _ := strings.Cut(entry, "/")
		name, workflow, ok := strings.Cut(rest, "/")
		if !ok {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: entry %q: must be owner/name/workflow file, such as acme/widgets/ci.yaml", entry)
		}
		repo := strings.ToLower(owner + "/" + name)
		if err := conflicts.CheckRepo(repo); err != nil {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: repository %q: %w", owner+"/"+name, err)
		}
		if !workflowFile.MatchString(workflow) {
			return nil, fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS: workflow %q of entry %q: must be a workflow's file name ending .yaml or .yml, with no directory", workflow, entry)
		}
		parsed := mergecancel.Entry{Repo: repo, Workflow: workflow}
		if !seen[parsed] {
			cancels = append(cancels, parsed)
			seen[parsed] = true
		}
	}
	return cancels, nil
}

var cancelAppSettings = []string{"DISPATCH_CANCEL_APP_CLIENT_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_CANCEL_APP_PEM_B64"}

func cancelApp(env settingValues, cancels []mergecancel.Entry, problems *settingProblems) *auth.AppConfig {
	var unset []string
	for _, name := range cancelAppSettings {
		if strings.TrimSpace(env.get(name)) == "" {
			unset = append(unset, name)
		}
	}
	switch {
	case len(unset) == len(cancelAppSettings) && len(cancels) == 0:
		return nil
	case len(unset) == len(cancelAppSettings):
		problems.invalid("DISPATCH_MERGE_GROUP_CANCELS", fmt.Errorf("DISPATCH_MERGE_GROUP_CANCELS needs the merge-group cancel's own App: set %s", strings.Join(cancelAppSettings, ", ")))
		return nil
	case len(unset) > 0:
		err := fmt.Errorf("the merge-group cancel's App is set only in part: set %s too, or unset every DISPATCH_CANCEL_APP_* setting", strings.Join(unset, " and "))
		for _, name := range unset {
			problems.invalid(name, err)
		}
	}
	id, _, idErr := integerSetting(env, "DISPATCH_CANCEL_APP_ID")
	problems.invalid("DISPATCH_CANCEL_APP_ID", idErr)
	var pem string
	var pemErr error
	if raw := env.get("DISPATCH_CANCEL_APP_PEM_B64"); strings.TrimSpace(raw) != "" {
		pem, pemErr = auth.AppKey("DISPATCH_CANCEL_APP_PEM_B64", raw)
		problems.invalid("DISPATCH_CANCEL_APP_PEM_B64", pemErr)
	}
	if len(unset) > 0 || idErr != nil || pemErr != nil {
		return nil
	}
	return &auth.AppConfig{ID: id, ClientID: strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_CLIENT_ID")), PEM: pem}
}
