package main

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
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
