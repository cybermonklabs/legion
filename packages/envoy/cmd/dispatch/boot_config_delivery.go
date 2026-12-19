package main

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
)

// deliveryBootConfig holds the delivery module's part of bootConfig.
type deliveryBootConfig struct {
	// ClosePullRequests is true only when DISPATCH_CLOSE_PULL_REQUESTS is set to on.
	ClosePullRequests bool
	// MergeWindowRepos is DISPATCH_MERGE_WINDOW_REPOS, the repositories whose merge window facts
	// the intake records, the merge window reconcile reads and the window's evaluator judges
	// (mergeWindowRepos); empty turns the window off.
	MergeWindowRepos []string
	// MergeWindowWorkerURL is DISPATCH_MERGE_WINDOW_WORKER_URL, the conflict worker shared by the
	// merge window's evaluator and the forward-merge API read (mergeWindowWorkerURL); set whenever
	// MergeWindowRepos names a repository.
	MergeWindowWorkerURL string
	// MergeWindowQueueCaps is DISPATCH_MERGE_WINDOW_QUEUE_CAPS, each repository's configured queue
	// cap: the most entries its merge queue holds before the window's evaluator frees no more pull
	// requests (mergeWindowQueueCaps). A cap applies only while the recorded base-branch required
	// checks include the exact name merge-window; otherwise the effective cap is 0.
	// A repository it does not name has no cap.
	MergeWindowQueueCaps mergewindow.QueueCaps
	// MergeBotModes is DISPATCH_MERGE_BOT_MODES, each repository's merge bot mode (mergeBotModes);
	// a repository it does not name is off.
	MergeBotModes mergebot.Modes
	// MergeBotGroupSizes is the configured maximum N for each enabled repository.
	MergeBotGroupSizes mergebot.GroupSizes
	// MergeBotStacks is DISPATCH_MERGE_BOT_STACKS, the repositories whose stack route is proven
	// (mergeBotStacks); land mode leaves every layer of a GitHub stack out elsewhere.
	MergeBotStacks mergebot.Stacks
	// MergeBotRetryRecord is off unless identical-input retries are explicitly enabled.
	MergeBotRetryRecord string
	// MergeBotBroker is DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE
	// (mergeBotBroker): the broker the merge bot's GitHub writes take their profiles from, zero for
	// none.
	MergeBotBroker brokertokens.Config
	// MergeWindowApprovalCheck is DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and
	// DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID, the approval check whose run by that App is approval
	// in a repository whose rules require it, as the window's evaluator judges
	// (mergeWindowApprovalCheck); Name "" when unset, every repository then in review mode.
	MergeWindowApprovalCheck mergewindow.ApprovalCheck
	// MergeGroupCancels is DISPATCH_MERGE_GROUP_CANCELS, the repositories and workflow files the
	// merge-group cancel acts on (mergeGroupCancels); empty turns the cancel off, and builds no
	// cancel App client (mergeGroupCancelClient). It is apart from MergeWindowRepos.
	MergeGroupCancels []mergecancel.Entry
	// CancelApp is the merge-group cancel's own App, the DISPATCH_CANCEL_APP_* settings
	// (cancelApp): set whenever MergeGroupCancels names an entry, and nil where no such setting is.
	CancelApp *auth.AppConfig
	// DeliveryReconcileInterval is how often the delivery reconcile pass runs, zero for
	// delivery.ReconcileInterval's five minutes; only DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL,
	// under the test hooks, sets it, since no end-to-end test can wait five minutes for a pass.
	DeliveryReconcileInterval time.Duration
	// ReconcileAtStart makes the delivery reconcile run one pass as it starts rather than only after
	// its jittered first tick; only DISPATCH_TEST_RECONCILE_AT_START=1, under the test hooks, sets
	// it.
	ReconcileAtStart bool
	// MergeBotFast gives the merge bot mergebot.FastIntervals in place of a deployment's pauses;
	// only DISPATCH_TEST_MERGE_BOT_FAST=1, under the test hooks, sets it.
	MergeBotFast bool
}

func resolveBootDeliveryFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.MergeWindowRepos, err = mergeWindowRepos(env, boot.NATSDisabled); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeWindowWorkerURL, err = mergeWindowWorkerURL(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeWindowQueueCaps, err = mergeWindowQueueCaps(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeBotModes, err = mergeBotModes(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeBotGroupSizes, err = mergeBotGroupSizes(env, boot.MergeWindowRepos, boot.MergeBotModes); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeBotStacks, err = mergeBotStacks(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	switch value := env.get("DISPATCH_MERGE_BOT_RETRY_RECORD"); value {
	case "", "off":
		boot.MergeBotRetryRecord = "off"
	case "on":
		boot.MergeBotRetryRecord = "on"
	default:
		return bootConfig{}, errors.New("DISPATCH_MERGE_BOT_RETRY_RECORD must be off, on or unset")
	}
	if boot.MergeBotBroker, err = mergeBotBroker(env, boot.TestHooksEnabled); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeWindowApprovalCheck, err = mergeWindowApprovalCheck(env, boot.MergeWindowRepos); err != nil {
		return bootConfig{}, err
	}
	if boot.MergeGroupCancels, err = mergeGroupCancels(env, boot.NATSDisabled); err != nil {
		return bootConfig{}, err
	}
	if boot.CancelApp, err = cancelApp(env, boot.MergeGroupCancels); err != nil {
		return bootConfig{}, err
	}
	if value, set := env.lookup("DISPATCH_CLOSE_PULL_REQUESTS"); set {
		if value != "on" {
			return bootConfig{}, errors.New(`DISPATCH_CLOSE_PULL_REQUESTS must be unset or set to "on"`)
		}
		boot.ClosePullRequests = true
	}
	return boot, nil
}
