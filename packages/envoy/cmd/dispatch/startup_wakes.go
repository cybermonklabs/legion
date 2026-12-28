package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const eventWakeFailuresMetric = "envoy_dispatch_event_wake_read_failures_total"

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
	eventsWake := wakeFor(jobSuggestionOutcomeSweep, events.LogChannel)
	checkStatesWake := wakeFor(jobCheckStates, api.CheckStatesOwedChannel)
	factsEventsWake := wakeFor(jobLegionFacts, events.LogChannel)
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
		privateProjectsWake = wakeFor(jobPrivateProjects, events.LogChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = wakeFor(jobGitHubReadsCopy, githubreads.Channel)
		gitHubAuthorityWake = wakeFor(jobGitHubSnippetEvictions, store.GitHubAuthorityChannel)
	}
	if state.boot.ClickHouse.Enabled() {
		eventStoreWake = wakeFor(jobEventStoreMigrations, events.LogChannel)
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
			mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(events.LogChannel)}
		}
	}
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = wakeFor(jobMergeGroupCancel, mergecancel.Channel)
	}
	deployFanOutWake := wakeFor(jobDeployFanOut, delivery.DeployFanOutChannel)
	var textVersionsEventsWake, textVersionsReleasedWake <-chan struct{}
	if !boot.SearchFillOff {
		textVersionsEventsWake = wakeFor(jobKeywordFill, events.LogChannel)
		textVersionsReleasedWake = wakeFor(jobKeywordFill, duty.HoldReleasedChannel)
	}
	var pushEvents, pushReleased <-chan struct{}
	if boot.Push.key != nil {
		pushEvents = wakeFor(jobPushSender, events.LogChannel)
		pushReleased = wakeFor(jobPushSender, duty.HoldReleasedChannel)
	}
	searchItemsQueued := make(chan struct{}, 1)
	var searchItemsEventsWake <-chan struct{}
	if runner.allows(jobSearchItemsWorker) {
		searchItemsEventsWake = duty.MergeWakes(state.ctx, listenerHub.Wake(events.LogChannel), searchItemsQueued)
	}
	outboxEventsWake := wakeFor(jobOutboxPublisher, events.LogChannel)
	if runner.allows(jobEventWakes) {
		state.configureLogWaker(searchItemsQueued)
	}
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
		outboxEvents:           outboxEventsWake,
		taskProgressOwed:       taskProgressOwedWake,
		taskProgressMembership: taskProgressMembershipWake,
		announcerMembership:    announcerMembershipWake,
		announcerAnnounced:     announcerAnnouncedWake,
		privateProjects:        privateProjectsWake,
		eventStore:             eventStoreWake,
		keptCounts:             keptCountsWake,
	}
}

func (state *startupState) configureLogWaker(searchItemsQueued chan<- struct{}) {
	pool, err := state.database.Pool.EventWakes()
	if err != nil {
		slog.Error("dispatch: open the event wakes' pool", "error", err)
		state.exitBoot()
	}
	failures := state.met.NewCounter(eventWakeFailuresMetric,
		"Reads of how far the event log has come that failed. The process's readers of the log are woken by the next read that succeeds")
	failures.Declare()
	waker := events.NewLogWaker(pool)
	waker.Readers = func() { state.listenerHub.Signal(events.LogChannel) }
	waker.SearchItems = func() {
		select {
		case searchItemsQueued <- struct{}{}:
		default:
		}
	}
	waker.Failed = func() { failures.Inc() }
	state.logWaker = waker
}
