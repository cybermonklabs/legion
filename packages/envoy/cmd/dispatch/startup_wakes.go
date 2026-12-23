package main

import (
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
	// This is the shared LISTEN connection built by buildAppContext, where the server also
	// registers the relay's settle notices. Its name is what makes this process a member:
	// the other envoy-dispatch processes read it in pg_stat_activity (docs/room_sync.go), and only
	// one connection per process can answer for that, so the woken loops' wakes and the document
	// rooms' room sync are registered on the one hub. The delivery hub and the event stream relay
	// still hold listener connections of their own, from the same listener pool (store.Hijack).
	//
	// A wake is registered only for a loop that will read it: with no embedder embedqueue.Run
	// returns at once, without NATS or the GitHub App no delivery intake starts to route by the
	// delivery settings, without NATS no Legion state intake starts to read a project's daemon on
	// a write of its Legion setting, and without the GitHub App this process keeps no copy of the
	// GitHub reads' record (startGitHubLoops), so none of those channels is LISTENed on.
	listenerHub := state.listenerHub
	var embeddingsWake, settingsWake, legionSettingsWake, gitHubReadsWake <-chan struct{}
	var gitHubAuthorityWake, privateProjectsWake <-chan struct{}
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
		keptCounts:             keptCountsWake,
	}
}
