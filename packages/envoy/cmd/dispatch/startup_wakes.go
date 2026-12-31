package main

import (
	"log/slog"

	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

const eventWakeFailuresMetric = "envoy_dispatch_event_wake_read_failures_total"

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
	eventsWake := wakeFor(jobSuggestionOutcomeSweep, events.EventsChannel)
	checkStatesWake := wakeFor(jobCheckStates, apiMoveDelivery.CheckStatesOwedChannel)
	factsEventsWake := wakeFor(jobLegionFacts, events.EventsChannel)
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
	if natsClient != nil && state.deliveryGitHubReader() != nil {
		settingsWake = wakeFor(jobDeliveryIntakes, delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = wakeFor(jobLegionIntake, legion.SettingsChannel)
		privateProjectsWake = wakeFor(jobPrivateProjects, events.EventsChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = wakeFor(jobGitHubReadsCopy, githubreads.Channel)
		gitHubAuthorityWake = wakeFor(jobGitHubSnippetEvictions, store.GitHubAuthorityChannel)
	}
	if state.boot.ClickHouse.Enabled() {
		eventStoreWake = wakeFor(jobEventStoreMigrations, events.EventsChannel)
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
			mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(events.EventsChannel)}
		}
	}
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = wakeFor(jobMergeGroupCancel, mergecancel.Channel)
	}
	deployFanOutWake := wakeFor(jobDeployFanOut, delivery.DeployFanOutChannel)
	var textVersionsEventsWake, textVersionsReleasedWake <-chan struct{}
	if !boot.SearchFillOff {
		textVersionsEventsWake = wakeFor(jobKeywordFill, events.EventsChannel)
		textVersionsReleasedWake = wakeFor(jobKeywordFill, duty.HoldReleasedChannel)
	}
	var pushEvents, pushReleased <-chan struct{}
	if boot.Push.key != nil {
		pushEvents = wakeFor(jobPushSender, events.EventsChannel)
		pushReleased = wakeFor(jobPushSender, duty.HoldReleasedChannel)
	}
	searchItemsEventsWake := wakeFor(jobSearchItemsWorker, events.EventsChannel)
	fileTextWakes := documents.FileTextWakes{
		Fresh:   wakeFor(jobFileTextExtractor, events.EventsChannel),
		Backlog: wakeFor(jobFileTextExtractor, events.EventsChannel),
		// kept for one release: file-search-roll-repair
		Membership: wakeFor(jobFileTextExtractor, processes.MembershipChannel),
	}
	outboxEventsWake := wakeFor(jobOutboxPublisher, events.EventsChannel)
	if runner.allows(jobEventWakes) {
		state.configureLogWaker()
	}
	taskProgressOwedWake := wakeFor(jobTaskProgressReconciliation, docs.TaskProgressOwedChannel)
	taskProgressMembershipWake := wakeFor(jobTaskProgressReconciliation, processes.MembershipChannel)
	announcerMembershipWake := wakeFor(jobStartupAnnouncer, processes.MembershipChannel)
	announcerAnnouncedWake := wakeFor(jobStartupAnnouncer, startup.AnnouncedChannel)
	keptCountsWake := wakeFor(jobKeptCounts, refs.KeptCountsChannel)
	upkeepWake := wakeFor(jobSearchUpkeep, upkeep.Channel)
	state.wakes = startupWakes{
		ciServing:              wakeFor(jobCIReconcile, cievents.ServingChannel),
		embeddings:             embeddingsWake,
		settings:               settingsWake,
		legionSettings:         legionSettingsWake,
		gitHubReads:            gitHubReadsWake,
		gitHubAuthority:        gitHubAuthorityWake,
		excerpts:               excerptsWake,
		editNotices:            editNoticesWake,
		blockIndexTest:         blockIndexTestWakeOf(boot, wakeFor),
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
		fileText:               fileTextWakes,
		outboxEvents:           outboxEventsWake,
		taskProgressOwed:       taskProgressOwedWake,
		taskProgressMembership: taskProgressMembershipWake,
		announcerMembership:    announcerMembershipWake,
		announcerAnnounced:     announcerAnnouncedWake,
		privateProjects:        privateProjectsWake,
		eventStore:             eventStoreWake,
		keptCounts:             keptCountsWake,
		upkeep:                 upkeepWake,
	}
}

func (state *startupState) configureLogWaker() {
	pool, err := state.database.Pool.EventWakes()
	if err != nil {
		slog.Error("dispatch: open the event wakes' pool", "error", err)
		state.exitBoot()
	}
	failures := state.met.NewCounter(eventWakeFailuresMetric,
		"Reads of how far the event log has come that failed. The process's readers of the log are woken by the next read that succeeds")
	failures.Declare()
	waker := events.NewLogWaker(pool)
	waker.Readers = func() { state.listenerHub.Signal(events.EventsChannel) }
	waker.Failed = func() { failures.Inc() }
	state.logWaker = waker
}
