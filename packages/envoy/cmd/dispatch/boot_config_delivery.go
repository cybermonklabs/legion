package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type deliveryBootConfig struct {
	ClosePullRequests             bool
	MergeWindowRepos              []string
	MergeWindowWorkerURL          string
	MergeWindowQueueCaps          mergewindow.QueueCaps
	MergeWindowCIGate             []string
	MergeBotModes                 mergebot.Modes
	MergeBotGroupSizes            mergebot.GroupSizes
	MergeBotStacks                mergebot.Stacks
	MergeBotBroker                brokertokens.Config
	MergeGroupCancels             []mergecancel.Entry
	CancelApp                     *auth.AppConfig
	MergeWindowApprovalCheck      mergewindow.ApprovalCheck
	DeliveryShortHolds            bool
	DeliveryStandbyReports        bool
	DeliveryReconcileInterval     time.Duration
	DeliveryReconcilePassDeadline clock.Deadline
	ParentPullRequestReadEvery    time.Duration
	ReconcileAtStart              bool
	MergeBotFast                  bool
}

func collectBootDeliveryReconcileInterval(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", testHookDuration(env, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", boot.TestHooksEnabled, &boot.DeliveryReconcileInterval))
	return boot
}

func collectBootDeliveryParentPullRequestReadEvery(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", testHookDuration(env, "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", boot.TestHooksEnabled, &boot.ParentPullRequestReadEvery))
	return boot
}

func collectBootDeliveryTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.DeliveryReconcilePassDeadline))
	return boot
}

func collectBootDeliveryIntakeHolds(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_DELIVERY_SHORT_HOLDS", testHookBool(env, "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", boot.TestHooksEnabled, &boot.DeliveryShortHolds))
	problems.invalid("DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", testHookBool(env, "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", boot.TestHooksEnabled, &boot.DeliveryStandbyReports))
	return boot
}

func collectBootDeliveryFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.MergeWindowRepos, err = mergeWindowRepos(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_WINDOW_REPOS", err)
	mergeWindowReposValid := err == nil
	boot.MergeWindowWorkerURL, err = mergeWindowWorkerURL(env, boot.MergeWindowRepos)
	problems.invalid("DISPATCH_MERGE_WINDOW_WORKER_URL", err)
	// A refused repository list withholds membership checks, not the settings' own syntax,
	// values or uniqueness rules.
	if mergeWindowReposValid {
		boot.MergeWindowQueueCaps, err = mergeWindowQueueCaps(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowQueueCapsWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", err)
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
		boot.MergeWindowCIGate, err = mergeWindowCIGate(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowCIGateWithoutRepos(env)
	}
	problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", err)
	boot.MergeBotBroker = mergeBotBroker(env, boot.TestHooksEnabled, problems)
	boot.MergeGroupCancels, err = mergeGroupCancels(env, boot.NATSDisabled)
	problems.invalid("DISPATCH_MERGE_GROUP_CANCELS", err)
	boot.CancelApp = cancelApp(env, boot.MergeGroupCancels, problems)
	if mergeWindowReposValid {
		boot.MergeWindowApprovalCheck, err = mergeWindowApprovalCheck(env, boot.MergeWindowRepos)
	} else {
		err = mergeWindowApprovalCheckWithoutRepos(env)
	}
	problems.group("invalid", err, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")
	if value, set := env.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
		if value != "on" {
			problems.invalid("DISPATCH_CLOSE_PULL_REQUESTS", errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`))
		} else {
			boot.ClosePullRequests = true
		}
	}
	return boot
}

func collectBootDeliveryReconcileAtStart(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_RECONCILE_AT_START", testHookBool(env, "DISPATCH_TEST_RECONCILE_AT_START", boot.TestHooksEnabled, &boot.ReconcileAtStart))
	return boot
}

func collectBootDeliveryMergeBotFast(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_MERGE_BOT_FAST", testHookBool(env, "DISPATCH_TEST_MERGE_BOT_FAST", boot.TestHooksEnabled, &boot.MergeBotFast))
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
	if err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES")); err != nil {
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

func mergeWindowApprovalCheck(env settingValues, repos []string) (mergewindow.ApprovalCheck, error) {
	check, err := mergewindow.ParseApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), env.get("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID"), repos)
	if err != nil {
		return mergewindow.ApprovalCheck{}, fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return check, nil
}

func mergeWindowApprovalCheckWithoutRepos(env settingValues) error {
	if err := mergewindow.CheckApprovalCheck(env.get("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK"), env.get("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")); err != nil {
		return fmt.Errorf("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: %w", err)
	}
	return nil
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
	var id int64
	var idErr error
	if raw := strings.TrimSpace(env.get("DISPATCH_CANCEL_APP_ID")); raw != "" {
		if id, idErr = strconv.ParseInt(raw, 10, 64); idErr != nil || id <= 0 {
			idErr = fmt.Errorf("DISPATCH_CANCEL_APP_ID=%q (expected the cancel App's numeric ID, a positive decimal number)", raw)
		}
		problems.invalid("DISPATCH_CANCEL_APP_ID", idErr)
	}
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
