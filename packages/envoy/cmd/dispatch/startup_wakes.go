package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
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
	eventsWake := listenerHub.Wake(api.EventsChannel)
	checkStatesWake := listenerHub.Wake(api.CheckStatesOwedChannel)
	factsEventsWake := listenerHub.Wake(api.EventsChannel)
	factsStateWake := listenerHub.Wake(legion.StateChannel)
	factsChangesWake := listenerHub.Wake(delivery.ChangesChannel)
	factsWorkflow := legionfacts.ListenForWorkflow(listenerHub)
	schemaWake := schemanodes.RegisterWake(listenerHub)
	if natsClient != nil && appCtx.GitHub() != nil {
		settingsWake = listenerHub.Wake(delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = listenerHub.Wake(legion.SettingsChannel)
		privateProjectsWake = listenerHub.Wake(api.EventsChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = listenerHub.Wake(githubreads.Channel)
		gitHubAuthorityWake = listenerHub.Wake(store.GitHubAuthorityChannel)
	}
	if state.boot.ClickHouse.Enabled() {
		eventStoreWake = listenerHub.Wake(api.EventsChannel)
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
		mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(api.EventsChannel)}
	}
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = listenerHub.Wake(mergecancel.Channel)
	}
	deployFanOutWake := listenerHub.Wake(delivery.DeployFanOutChannel)
	// A fixed process reads its cutover row before each take-over of a durable
	// (IntakeNaming.Converted) and again each time its database or NATS connection comes back
	// (delivery.WatchFixedMarker, started once the intakes are), and exits once either reads done: a
	// store another process converted while this one ran must not keep running the fixed names.
	// Both tell storeConverted without blocking; the server then shuts down.
	if state.boot.ConsumerNames != consumernames.ModeFresh {
		converted := make(chan error, 1)
		state.converted = converted
		state.storeConverted = func(err error) {
			select {
			case converted <- err:
			default:
			}
		}
		markerReconnected := make(chan struct{}, 1)
		state.markerReconnected = markerReconnected
		reconnected := func() {
			select {
			case markerReconnected <- struct{}{}:
			default:
			}
		}
		listenerHub.OnConnected(reconnected)
		if natsClient != nil {
			natsClient.AddReconnectHook(func(context.Context, *nats.Conn) error {
				reconnected()
				return nil
			})
		}
	}
	textVersionsEventsWake := listenerHub.Wake(api.EventsChannel)
	textVersionsReleasedWake := listenerHub.Wake(duty.HoldReleasedChannel)
	searchItemsEventsWake := listenerHub.Wake(api.EventsChannel)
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
