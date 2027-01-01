package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const (
	eventWakeFailuresMetric       = "envoy_dispatch_event_wake_read_failures_total"
	searchQueueWakeFailuresMetric = "envoy_dispatch_search_queue_wake_read_failures_total"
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
	searchItemsQueueWake := wakeFor(jobSearchItemsWorker, events.SearchQueueChannel)
	fileTextWakes := documents.FileTextWakes{
		Fresh:   wakeFor(jobFileTextExtractor, events.SearchQueueChannel),
		Backlog: wakeFor(jobFileTextExtractor, events.SearchQueueChannel),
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
	var announcements startup.Publisher
	if natsClient != nil {
		announcements = natsClient
	}
	podName := state.boot.TestFleetPodName
	if podName == "" {
		podName, _ = os.Hostname()
	}
	state.announcer = startup.New(startup.Deps{
		Pool: state.database.Pool, Publisher: announcements, Commit: buildCommit, TupleKinds: refs.TupleKinds,
		MembershipWake: announcerMembershipWake, AnnouncedWake: announcerAnnouncedWake,
		PodReports: &startup.PodReportConfig{
			PodName:            podName,
			SigningKeys:        state.signingKey,
			RegistrationID:     func() string { return state.registered.Load().ID },
			DocumentDeleteFile: state.boot.DocumentDeleteFile,
		},
		Lists:  startup.BuildLists{Emits: model.RecordEventTypes, EmitsFields: model.RecordEventFields},
		Agreed: agreedOnBuild(buildCommit, issues.DeliveryRankCutover(core.Deps{Store: state.database, Events: state.broker}, buildCommit)),
	})
	if runner.allows(jobStartupAnnouncer) {
		listenerHub.Handle(startup.FleetPodChannel, state.announcer.NotifyFleetPod)
	}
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
		searchItemsQueue:       searchItemsQueueWake,
		fileText:               fileTextWakes,
		outboxEvents:           outboxEventsWake,
		taskProgressOwed:       taskProgressOwedWake,
		taskProgressMembership: taskProgressMembershipWake,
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
	queueFailures := state.met.NewCounter(searchQueueWakeFailuresMetric,
		"Reads of whether the search queue holds a row that failed. The process's readers of the queue are woken by the next event or the next read that succeeds")
	queueFailures.Declare()
	waker := events.NewLogWaker(pool)
	state.listenerHub.SignalOnly(events.EventsChannel)
	state.listenerHub.SignalOnly(events.SearchQueueChannel)
	waker.Readers = func() { state.listenerHub.Signal(events.EventsChannel) }
	waker.QueueReaders = func() { state.listenerHub.Signal(events.SearchQueueChannel) }
	waker.Failed = func() { failures.Inc() }
	waker.QueueFailed = func() { queueFailures.Inc() }
	state.logWaker = waker
}
