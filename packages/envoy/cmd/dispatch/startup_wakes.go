package main

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (state *startupState) configureWakes() {
	database, documentService := state.database, state.documentService
	embedder, natsClient, appCtx := state.embedder, state.natsClient, state.appCtx
	appCfg, mergeWindow, boot, runner := state.appCfg, state.mergeWindow, state.boot, &state.runner
	// This process's one shared LISTEN connection. Its name is what makes this process a member:
	// the other envoy-dispatch processes read it in pg_stat_activity (docs/room_sync.go), and only
	// one connection per process can answer for that, so the woken loops' wakes and the document
	// rooms' room sync are registered on the one hub. The delivery hub and the event stream relay
	// still open listener connections of their own when subscribed (store.Pool.Dedicated).
	//
	// A wake is registered only for a loop that will read it: with no embedder embedqueue.Run
	// returns at once, without NATS or the GitHub App no delivery intake starts to route by the
	// delivery settings, without NATS no Legion state intake starts to read a project's daemon on
	// a write of its Legion setting, and without the GitHub App this process keeps no copy of the
	// GitHub reads' record (startGitHubLoops), so none of those channels is LISTENed on.
	listenerHub := &pglisten.Hub{
		Owner: "dispatch",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+documentService.ProcessID())
		},
	}
	wakeFor := func(id jobID, channel string) <-chan struct{} {
		if runner.allows(id) {
			return listenerHub.Wake(channel)
		}
		return nil
	}
	var embeddingsWake, settingsWake, legionSettingsWake, gitHubReadsWake <-chan struct{}
	var gitHubAuthorityWake, privateProjectsWake <-chan struct{}
	if embedder != nil {
		embeddingsWake = wakeFor(jobEmbeddingQueue, embedqueue.WakeChannel)
	}
	excerptsWake := wakeFor(jobReferenceExcerptReconciliation, docs.ExcerptsOwedChannel)
	editNoticesWake := wakeFor(jobEditNotices, docs.EditNoticesChannel)
	eventsWake := wakeFor(jobSuggestionOutcomeSweep, api.EventsChannel)
	checkStatesWake := wakeFor(jobCheckStates, api.CheckStatesOwedChannel)
	// The Legion facts consumer reads three feeds, so it registers a wake of its own on each:
	// the events it recomputes an issue from, the Legion state intake's records of a daemon's
	// state (each batch of state events it applied and each whole read, legion.StateChannel), and
	// the delivery changes that carry a pull request's merge time (legionfacts.Run). It reads a
	// fourth and a fifth input with no cursor, an issue's plans and its runs: a plan write signals
	// its issue's key on workflowstore.PlansChannel and a run write on workflowstore.RunsChannel,
	// which the consumer's workflow feed takes, and each connection of this hub owes the feed the
	// compare that finds a signal sent while it had none (legionfacts.ListenForWorkflow).
	factsEventsWake := wakeFor(jobLegionFacts, api.EventsChannel)
	factsStateWake := wakeFor(jobLegionFacts, legion.StateChannel)
	factsChangesWake := wakeFor(jobLegionFacts, delivery.ChangesChannel)
	var factsWorkflow *legionfacts.WorkflowSignals
	if runner.allows(jobLegionFacts) {
		factsWorkflow = legionfacts.ListenForWorkflow(listenerHub)
	}
	// The block schema's own wake. It is a Wake and not a Handle because the reinstall reads
	// the store, which a handler on Run's goroutine must not do (schemanodes.Installer).
	var schemaWake <-chan struct{}
	if runner.allows(jobSchemaInstaller) {
		schemaWake = schemanodes.RegisterWake(listenerHub)
	}
	if natsClient != nil && appCtx.GitHub() != nil {
		settingsWake = wakeFor(jobDeliveryIntakes, delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = wakeFor(jobLegionIntake, legion.SettingsChannel)
		// The private-projects bucket's writer (startPrivateProjects) wakes on every event commit,
		// whose project.access_changed events include each switch of a project's visibility.
		privateProjectsWake = wakeFor(jobPrivateProjects, api.EventsChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = wakeFor(jobGitHubReadsCopy, githubreads.Channel)
		gitHubAuthorityWake = wakeFor(jobGitHubSnippetEvictions, store.GitHubAuthorityChannel)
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
		// The evaluator wakes on writes of window facts and on events, which carry every change
		// that can move a delivery rank: a board rank, a status to or from done, a blocked_by
		// link, and an issue link (mergewindow.MergeWindowChannel).
		if runner.allows(jobMergeWindow) {
			mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(api.EventsChannel)}
		}
	}
	// The merge-group cancel's worker wakes on each event the delivery intake records, or opens
	// again, for it (mergecancel.Channel), and at each due time its passes return; registered only
	// where DISPATCH_MERGE_GROUP_CANCELS names an entry and the App's key is present, the one case
	// the worker runs.
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = wakeFor(jobMergeGroupCancel, mergecancel.Channel)
	}
	deployFanOutWake := wakeFor(jobDeployFanOut, delivery.DeployFanOutChannel)
	// The keyword fill's own wakes (textversions.Run): a commit that wrote an event wakes its
	// holder's next pass, and a hold's release its standby's next try for the hold. A Wake is a
	// channel of its own with one buffered signal, which one reader takes, so the fill registers
	// its own on api.EventsChannel rather than reading the suggestion sweep's eventsWake.
	var textVersionsEventsWake, textVersionsReleasedWake <-chan struct{}
	if !boot.SearchFillOff {
		textVersionsEventsWake = wakeFor(jobKeywordFill, api.EventsChannel)
		textVersionsReleasedWake = wakeFor(jobKeywordFill, duty.HoldReleasedChannel)
	}
	// The search items worker drains its queue on each commit that notifies api.EventsChannel, which
	// a statement that queued a row does (api.RunSearchItemsWorker); it takes a wake of its own on
	// that channel, as the keyword fill does above.
	searchItemsEventsWake := wakeFor(jobSearchItemsWorker, api.EventsChannel)
	// The task progress reconciliation's two wakes: a commit that owed an issue its count
	// (docs.TaskProgressOwedChannel), and a change of the registry's members, after which it owes the
	// stamps of another build's rule (docs.Service.RunTaskProgressReconciliation).
	taskProgressOwedWake := wakeFor(jobTaskProgressReconciliation, docs.TaskProgressOwedChannel)
	taskProgressMembershipWake := wakeFor(jobTaskProgressReconciliation, processes.MembershipChannel)
	// The build announcer's two wakes (startup.Announcer): a change of the registry's members, and
	// an announcement's insert. It registers a membership wake of its own beside task progress's,
	// since a wake has one reader.
	announcerMembershipWake := wakeFor(jobStartupAnnouncer, processes.MembershipChannel)
	announcerAnnouncedWake := wakeFor(jobStartupAnnouncer, startup.AnnouncedChannel)
	// The kept backlink counts' worker (refs.KeptCounts): the marking triggers notify at each
	// writer's commit that wrote a mark or a pending row.
	keptCountsWake := wakeFor(jobKeptCounts, refs.KeptCountsChannel)
	state.listenerHub = listenerHub
	state.wakes = startupWakes{
		embeddings:             embeddingsWake,
		settings:               settingsWake,
		legionSettings:         legionSettingsWake,
		gitHubReads:            gitHubReadsWake,
		gitHubAuthority:        gitHubAuthorityWake,
		excerpts:               excerptsWake,
		editNotices:            editNoticesWake,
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
