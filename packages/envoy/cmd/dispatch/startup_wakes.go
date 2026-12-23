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
	appCfg, mergeWindow := state.appCfg, state.mergeWindow
	boot, backlinks := state.boot, state.backlinks
	// This process's one shared LISTEN connection. Its name is what makes this process a member:
	// the other envoy-dispatch processes read it in pg_stat_activity (docs/room_sync.go), and only
	// one connection per process can answer for that, so the woken loops' wakes and the document
	// rooms' room sync are registered on the one hub. The delivery hub and the event stream relay
	// still hold listener connections of their own (store.Pool.Listener).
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
	var embeddingsWake, settingsWake, legionSettingsWake, gitHubReadsWake <-chan struct{}
	var gitHubAuthorityWake, privateProjectsWake <-chan struct{}
	if embedder != nil {
		embeddingsWake = listenerHub.Wake(embedqueue.WakeChannel)
	}
	excerptsWake := listenerHub.Wake(docs.ExcerptsOwedChannel)
	editNoticesWake := listenerHub.Wake(docs.EditNoticesChannel)
	eventsWake := listenerHub.Wake(api.EventsChannel)
	checkStatesWake := listenerHub.Wake(api.CheckStatesOwedChannel)
	// The Legion facts consumer reads three feeds, so it registers a wake of its own on each:
	// the events it recomputes an issue from, the Legion state intake's records of a daemon's
	// state (each batch of state events it applied and each whole read, legion.StateChannel), and
	// the delivery changes that carry a pull request's merge time (legionfacts.Run). It reads a
	// fourth and a fifth input with no cursor, an issue's plans and its runs: a plan write signals
	// its issue's key on workflowstore.PlansChannel and a run write on workflowstore.RunsChannel,
	// which the consumer's workflow feed takes, and each connection of this hub owes the feed the
	// compare that finds a signal sent while it had none (legionfacts.ListenForWorkflow).
	factsEventsWake := listenerHub.Wake(api.EventsChannel)
	factsStateWake := listenerHub.Wake(legion.StateChannel)
	factsChangesWake := listenerHub.Wake(delivery.ChangesChannel)
	factsWorkflow := legionfacts.ListenForWorkflow(listenerHub)
	// The block schema's own wake. It is a Wake and not a Handle because the reinstall reads
	// the store, which a handler on Run's goroutine must not do (schemanodes.Installer).
	schemaWake := schemanodes.RegisterWake(listenerHub)
	if natsClient != nil && appCtx.GitHub() != nil {
		settingsWake = listenerHub.Wake(delivery.SettingsChannel)
	}
	if natsClient != nil {
		legionSettingsWake = listenerHub.Wake(legion.SettingsChannel)
		// The private-projects bucket's writer (startPrivateProjects) wakes on every event commit,
		// whose project.access_changed events include each switch of a project's visibility.
		privateProjectsWake = listenerHub.Wake(api.EventsChannel)
	}
	if appCfg != nil {
		gitHubReadsWake = listenerHub.Wake(githubreads.Channel)
		gitHubAuthorityWake = listenerHub.Wake(store.GitHubAuthorityChannel)
	}
	if goingRunEvents := appCtx.APIDeps().GoingRunEvents; goingRunEvents != nil {
		listenerHub.Handle(goingrun.EventsChannel, goingRunEvents.Notify)
		listenerHub.OnConnected(goingRunEvents.Wake)
	}
	var windowRefreshWake <-chan struct{}
	var mergeWindowWakes []<-chan struct{}
	if len(mergeWindow) > 0 {
		windowRefreshWake = listenerHub.Wake(delivery.MergeWindowRefreshChannel)
		// The evaluator wakes on writes of window facts and on events, which carry every change
		// that can move a delivery rank: a board rank, a status to or from done, a blocked_by
		// link, and an issue link (mergewindow.MergeWindowChannel).
		mergeWindowWakes = []<-chan struct{}{listenerHub.Wake(mergewindow.MergeWindowChannel), listenerHub.Wake(api.EventsChannel)}
	}
	// The merge-group cancel's worker wakes on each event the delivery intake records, or opens
	// again, for it (mergecancel.Channel), and at each due time its passes return; registered only
	// where DISPATCH_MERGE_GROUP_CANCELS names an entry and the App's key is present, the one case
	// the worker runs.
	var mergeGroupCancelWake <-chan struct{}
	if len(state.boot.MergeGroupCancels) > 0 && appCtx.GitHub() != nil {
		mergeGroupCancelWake = listenerHub.Wake(mergecancel.Channel)
	}
	// The deploy fan-out's wake: a deploy write that owes deploy.recorded events signals it at
	// its commit, and each process's worker takes the deploys that owe them (delivery.RunDeployFanOut).
	deployFanOutWake := listenerHub.Wake(delivery.DeployFanOutChannel)
	// The keyword fill's own wakes (textversions.Run): a commit that wrote an event wakes its
	// holder's next pass, and a hold's release its standby's next try for the hold. A Wake is a
	// channel of its own with one buffered signal, which one reader takes, so the fill registers
	// its own on api.EventsChannel rather than reading the suggestion sweep's eventsWake.
	textVersionsEventsWake := listenerHub.Wake(api.EventsChannel)
	textVersionsReleasedWake := listenerHub.Wake(duty.HoldReleasedChannel)
	// The backlink count's wakes. The identity loop (refs.RunBacklinkIdentity) reads the catalog
	// again at each change of the registry's members, since a release's processes join it once the
	// release's migrations have committed; it runs in every process, the mark loop off or not, and
	// registers a membership wake of its own, since a wake has one reader. The mark loop
	// (refs.RunBacklinkMarks) wakes on each write the count reads, which notifies
	// refs.BacklinkMarksChannel at its commit, and on a change of the registry's members, when a
	// claim a departed process's backend held is let go. A count that stored a changed part set
	// notifies refs.BacklinkCountsChannel at its commit, and a release that notified no count
	// notifies refs.BacklinkClaimsChannel where a mark of its issue waits, in any process; both
	// handlers wake a mark loop whose last pass skipped an issue a claim held, a fill whose last
	// round counted nothing and a fill pass that found no free slot
	// (refs.BacklinkIdentity.CountCommitted, which only signals and so never blocks the hub), and the
	// hub runs it after each LISTEN too, since Postgres replays no notice sent while nothing
	// listened. A process the test hooks run with no mark loop (DISPATCH_TEST_BACKLINK_WORKER=0)
	// registers none of the mark loop's on this shared hub; its socket relay listens separately.
	backlinkIdentityMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	var backlinkMarksWake, backlinkMarksMembershipWake <-chan struct{}
	if !boot.BacklinkWorkerOff {
		backlinkMarksWake = listenerHub.Wake(refs.BacklinkMarksChannel)
		backlinkMarksMembershipWake = listenerHub.Wake(processes.MembershipChannel)
		listenerHub.Handle(refs.BacklinkCountsChannel, func(string) { backlinks.CountCommitted() })
		listenerHub.Handle(refs.BacklinkClaimsChannel, func(string) { backlinks.CountCommitted() })
		listenerHub.OnConnected(backlinks.CountCommitted)
	}
	// The search items worker drains its queue on each commit that notifies api.EventsChannel, which
	// a statement that queued a row does (api.RunSearchItemsWorker); it takes a wake of its own on
	// that channel, as the keyword fill does above.
	searchItemsEventsWake := listenerHub.Wake(api.EventsChannel)
	// The task progress reconciliation's two wakes: a commit that owed an issue its count
	// (docs.TaskProgressOwedChannel), and a change of the registry's members, after which it owes the
	// stamps of another build's rule (docs.Service.RunTaskProgressReconciliation).
	taskProgressOwedWake := listenerHub.Wake(docs.TaskProgressOwedChannel)
	taskProgressMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	// The build announcer's two wakes (startup.Announcer): a change of the registry's members, and
	// an announcement's insert. It registers a membership wake of its own beside task progress's,
	// since a wake has one reader.
	announcerMembershipWake := listenerHub.Wake(processes.MembershipChannel)
	announcerAnnouncedWake := listenerHub.Wake(startup.AnnouncedChannel)
	// The kept backlink counts' worker (refs.KeptCounts): the marking triggers notify at each
	// writer's commit that wrote a mark or a pending row.
	keptCountsWake := listenerHub.Wake(refs.KeptCountsChannel)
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
		backlinkIdentity:       backlinkIdentityMembershipWake,
		backlinkMarks:          backlinkMarksWake,
		backlinkMarksMembers:   backlinkMarksMembershipWake,
		keptCounts:             keptCountsWake,
	}
}
