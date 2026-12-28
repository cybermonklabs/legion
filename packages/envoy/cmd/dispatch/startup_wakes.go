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
	appCfg, mergeWindow := state.appCfg, state.mergeWindow
	listenerHub := state.listenerHub
	var embeddingsWake, settingsWake, legionSettingsWake, gitHubReadsWake <-chan struct{}
	var gitHubAuthorityWake, privateProjectsWake, eventStoreWake <-chan struct{}
	if embedder != nil {
		embeddingsWake = listenerHub.Wake(embedqueue.WakeChannel)
	}
	excerptsWake := listenerHub.Wake(docs.ExcerptsOwedChannel)
	editNoticesWake := listenerHub.Wake(docs.EditNoticesChannel)
	var blockIndexTestWake <-chan struct{}
	if state.boot.BlockIndexTestWake {
		blockIndexTestWake = listenerHub.Wake(blockIndexTestWakeChannel)
	}
	eventsWake := listenerHub.Wake(events.LogChannel)
	checkStatesWake := listenerHub.Wake(api.CheckStatesOwedChannel)
	factsEventsWake := listenerHub.Wake(events.LogChannel)
	factsStateWake := listenerHub.Wake(legion.StateChannel)
	factsChangesWake := listenerHub.Wake(delivery.ChangesChannel)
	factsWorkflow := legionfacts.ListenForWorkflow(listenerHub)
	schemaWake := schemanodes.RegisterWake(listenerHub)
	if natsClient != nil && appCtx.GitHub() != nil {
		settingsWake = listenerHub.Wake(delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = listenerHub.Wake(legion.SettingsChannel)
		privateProjectsWake = listenerHub.Wake(events.LogChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = listenerHub.Wake(githubreads.Channel)
		gitHubAuthorityWake = listenerHub.Wake(store.GitHubAuthorityChannel)
	}
	if state.boot.ClickHouse.Enabled() {
		eventStoreWake = listenerHub.Wake(events.LogChannel)
	}
	if goingRunEvents := appCtx.APIDeps().GoingRunEvents; goingRunEvents != nil {
		listenerHub.Handle(goingrun.EventsChannel, goingRunEvents.Notify)
		listenerHub.Handle(goingrun.RunsChannel, goingRunEvents.NotifyRunChanged)
		listenerHub.OnConnected(goingRunEvents.Wake)
	}
	var windowRefreshWake <-chan struct{}
	var mergeWindowWakes []<-chan struct{}
	if len(mergeWindow) > 0 {
		windowRefreshWake = listenerHub.Wake(delivery.MergeWindowRefreshChannel)
		mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(events.LogChannel)}
	}
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = listenerHub.Wake(mergecancel.Channel)
	}
	deployFanOutWake := listenerHub.Wake(delivery.DeployFanOutChannel)
	textVersionsEventsWake := listenerHub.Wake(events.LogChannel)
	textVersionsReleasedWake := listenerHub.Wake(duty.HoldReleasedChannel)
	var pushEvents, pushReleased <-chan struct{}
	if state.boot.Push.key != nil {
		pushEvents = listenerHub.Wake(events.LogChannel)
		pushReleased = listenerHub.Wake(duty.HoldReleasedChannel)
	}
	searchItemsQueued := make(chan struct{}, 1)
	searchItemsEventsWake := duty.MergeWakes(state.ctx, listenerHub.Wake(events.LogChannel), searchItemsQueued)
	outboxEventsWake := listenerHub.Wake(events.LogChannel)
	state.configureLogWaker(searchItemsQueued)
	taskProgressOwedWake := listenerHub.Wake(docs.TaskProgressOwedChannel)
	taskProgressMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	announcerMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	announcerAnnouncedWake := listenerHub.Wake(startup.AnnouncedChannel)
	keptCountsWake := listenerHub.Wake(refs.KeptCountsChannel)
	state.wakes = startupWakes{
		ciServing:              listenerHub.Wake(cievents.ServingChannel),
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
