package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/startup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	blockIndexWakeSetting     = "DISPATCH_TEST_BLOCK_INDEX_WAKE"
	blockIndexTestWakeChannel = "dispatch_test_block_index"
)

func (state *startupState) configureWakes() {
	embedder, natsClient, appCtx := state.embedder, state.natsClient, state.appCtx
	appCfg, mergeWindow, boot, runner := state.appCfg, state.mergeWindow, state.boot, &state.runner
	listenerHub := state.listenerHub
	wakeFor := func(id jobID, channel string) <-chan struct{} {
		if runner.allows(id) {
			return listenerHub.Wake(channel)
		}
		return nil
	}
	var embeddingsWake, settingsWake, legionSettingsWake, gitHubReadsWake <-chan struct{}
	var gitHubAuthorityWake, privateProjectsWake, eventStoreWake <-chan struct{}
	if embedder != nil {
		embeddingsWake = wakeFor(jobEmbeddingQueue, embedqueue.WakeChannel)
	}
	excerptsWake := wakeFor(jobReferenceExcerptReconciliation, docs.ExcerptsOwedChannel)
	editNoticesWake := wakeFor(jobEditNotices, docs.EditNoticesChannel)
	var blockIndexTestWake <-chan struct{}
	if state.boot.BlockIndexTestWake {
		blockIndexTestWake = wakeFor(jobBlockIndexReconciliation, blockIndexTestWakeChannel)
	}
	eventsWake := wakeFor(jobSuggestionOutcomeSweep, api.EventsChannel)
	checkStatesWake := wakeFor(jobCheckStates, api.CheckStatesOwedChannel)
	factsEventsWake := wakeFor(jobLegionFacts, api.EventsChannel)
	factsStateWake := wakeFor(jobLegionFacts, legion.StateChannel)
	factsChangesWake := wakeFor(jobLegionFacts, delivery.ChangesChannel)
	var factsWorkflow *legionfacts.WorkflowSignals
	if runner.allows(jobLegionFacts) {
		factsWorkflow = legionfacts.ListenForWorkflow(listenerHub)
	}
	var schemaWake <-chan struct{}
	if runner.allows(jobSchemaInstaller) {
		schemaWake = schemanodes.RegisterWake(listenerHub)
	}
	if natsClient != nil && appCtx.GitHub() != nil {
		settingsWake = wakeFor(jobDeliveryIntakes, delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = wakeFor(jobLegionIntake, legion.SettingsChannel)
		privateProjectsWake = wakeFor(jobPrivateProjects, api.EventsChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = wakeFor(jobGitHubReadsCopy, githubreads.Channel)
		gitHubAuthorityWake = wakeFor(jobGitHubSnippetEvictions, store.GitHubAuthorityChannel)
	}
	if state.boot.ClickHouse.Enabled() {
		eventStoreWake = wakeFor(jobEventStoreMigrations, api.EventsChannel)
	}
	if goingRunEvents := appCtx.APIDeps().GoingRunEvents; goingRunEvents != nil {
		listenerHub.Handle(goingrun.EventsChannel, goingRunEvents.Notify)
		listenerHub.Handle(goingrun.RunsChannel, goingRunEvents.NotifyRunChanged)
		listenerHub.OnConnected(goingRunEvents.Wake)
	}
	var windowRefreshWake <-chan struct{}
	var mergeWindowWakes []<-chan struct{}
	if len(mergeWindow) > 0 {
		windowRefreshWake = wakeFor(jobMergeWindowReconcile, delivery.MergeWindowRefreshChannel)
		if runner.allows(jobMergeWindow) {
			mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(api.EventsChannel)}
		}
	}
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = wakeFor(jobMergeGroupCancel, mergecancel.Channel)
	}
	deployFanOutWake := wakeFor(jobDeployFanOut, delivery.DeployFanOutChannel)
	var textVersionsEventsWake, textVersionsReleasedWake <-chan struct{}
	if !boot.SearchFillOff {
		textVersionsEventsWake = wakeFor(jobKeywordFill, api.EventsChannel)
		textVersionsReleasedWake = wakeFor(jobKeywordFill, duty.HoldReleasedChannel)
	}
	var pushEvents, pushReleased <-chan struct{}
	if boot.Push.key != nil {
		pushEvents = wakeFor(jobPushSender, api.EventsChannel)
		pushReleased = wakeFor(jobPushSender, duty.HoldReleasedChannel)
	}
	searchItemsEventsWake := wakeFor(jobSearchItemsWorker, api.EventsChannel)
	taskProgressOwedWake := wakeFor(jobTaskProgressReconciliation, docs.TaskProgressOwedChannel)
	taskProgressMembershipWake := wakeFor(jobTaskProgressReconciliation, processes.MembershipChannel)
	announcerMembershipWake := wakeFor(jobStartupAnnouncer, processes.MembershipChannel)
	announcerAnnouncedWake := wakeFor(jobStartupAnnouncer, startup.AnnouncedChannel)
	keptCountsWake := wakeFor(jobKeptCounts, refs.KeptCountsChannel)
	state.wakes = startupWakes{
		ciServing:              wakeFor(jobCIReconcile, cievents.ServingChannel),
		embeddings:             embeddingsWake,
		settings:               settingsWake,
		legionSettings:         legionSettingsWake,
		gitHubReads:            gitHubReadsWake,
		gitHubAuthority:        gitHubAuthorityWake,
		excerpts:               excerptsWake,
		editNotices:            editNoticesWake,
		blockIndexTest:         blockIndexTestWake,
		events:                 eventsWake,
		checkStates:            checkStatesWake,
		factsEvents:            factsEventsWake,
		factsState:             factsStateWake,
		factsChanges:           factsChangesWake,
		factsWorkflow:          factsWorkflow,
		schema:                 schemaWake,
		windowRefresh:          windowRefreshWake,
		mergeWindow:            mergeWindowWakes,
		mergeGroupCancel:       mergeGroupCancelWake,
		deployFanOut:           deployFanOutWake,
		textVersionsEvents:     textVersionsEventsWake,
		textVersionsReleased:   textVersionsReleasedWake,
		pushEvents:             pushEvents,
		pushReleased:           pushReleased,
		searchItemsEvents:      searchItemsEventsWake,
		taskProgressOwed:       taskProgressOwedWake,
		taskProgressMembership: taskProgressMembershipWake,
		announcerMembership:    announcerMembershipWake,
		announcerAnnounced:     announcerAnnouncedWake,
		privateProjects:        privateProjectsWake,
		eventStore:             eventStoreWake,
		keptCounts:             keptCountsWake,
	}
}
