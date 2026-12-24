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
	boot, backlinks := state.boot, state.backlinks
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
	textVersionsEventsWake := listenerHub.Wake(api.EventsChannel)
	textVersionsReleasedWake := listenerHub.Wake(duty.HoldReleasedChannel)
	backlinkIdentityMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	var backlinkMarksWake, backlinkMarksMembershipWake <-chan struct{}
	if !boot.BacklinkWorkerOff {
		backlinkMarksWake = listenerHub.Wake(refs.BacklinkMarksChannel)
		backlinkMarksMembershipWake = listenerHub.Wake(processes.MembershipChannel)
		listenerHub.Handle(refs.BacklinkCountsChannel, func(string) { backlinks.CountCommitted() })
		listenerHub.Handle(refs.BacklinkClaimsChannel, func(string) { backlinks.CountCommitted() })
		listenerHub.OnConnected(backlinks.CountCommitted)
	}
	var pushEvents, pushReleased <-chan struct{}
	if state.boot.Push.key != nil {
		pushEvents = listenerHub.Wake(api.EventsChannel)
		pushReleased = listenerHub.Wake(duty.HoldReleasedChannel)
	}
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
		pushEvents:             pushEvents,
		pushReleased:           pushReleased,
		searchItemsEvents:      searchItemsEventsWake,
		taskProgressOwed:       taskProgressOwedWake,
		taskProgressMembership: taskProgressMembershipWake,
		announcerMembership:    announcerMembershipWake,
		announcerAnnounced:     announcerAnnouncedWake,
		privateProjects:        privateProjectsWake,
		backlinkIdentity:       backlinkIdentityMembershipWake,
		backlinkMarks:          backlinkMarksWake,
		backlinkMarksMembers:   backlinkMarksMembershipWake,
		eventStore:             eventStoreWake,
		keptCounts:             keptCountsWake,
	}
}
