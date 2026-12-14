package api

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"
)

// apiWorkClass is how a site of the API's own work runs under row security.
type apiWorkClass string

const (
	// apiSystemWork is the server's own work: a context taken from the server's lifetime or from a
	// background loop's, which carries the system-work mark (store.WithSystemWork) and no viewer,
	// so the request store's pool runs its statements on the system pool; or a statement on the
	// system store itself (s.deps.System).
	apiSystemWork apiWorkClass = "system work"
	// apiRequestWork is work a request starts that keeps the request's context values (a
	// goroutine reading beside the request, a context.WithoutCancel of it, a mark of its own over
	// it), so its statements run under the viewer the request resolved.
	apiRequestWork apiWorkClass = "request work"
	// apiViewerRead is a read that must run under a viewer, where a forgotten viewer would read as
	// the owner or as system work: a socket's read on a context taken from a lifetime
	// (server.subscribeLive), or a hedged search's two reads, which run beside the request that made
	// the search and must never run as system work. Its function must call store.RequireViewer, which
	// refuses a context with no viewer whatever its mark.
	apiViewerRead apiWorkClass = "a read under a viewer on a lifetime context (store.RequireViewer)"
)

// apiWorkSite is one entry of the reviewed list: the class of a site and why.
type apiWorkSite struct {
	class apiWorkClass
	why   string
}

// The reasons the list repeats, worded once.
const (
	whyLifetimeEnded  = "reads only whether the server's lifetime has ended, and no row"
	whyRequestCopy    = "a copy of the request's context that its cancel does not end, so it keeps the viewer the request resolved"
	whyRollbackCopy   = "the rollback of the request's own transaction, on a copy of its context its cancel does not end"
	whyRequestRead    = "a read beside the request on a connection mark of its own, over the request's context and its viewer"
	whyRequestWorker  = "a goroutine reading for the request, on the request's context and its viewer"
	whyHubLoop        = "the delivery hub's own loop on its generation's context, taken from the hub's lifetime: system work under the mark, reading the whole change log"
	whyRelayLoop      = "the event stream relay's own loop on a context taken from its lifetime: system work under the mark"
	whyMentionSender  = "the mention sender's own loop on a context taken from the server's lifetime: system work under the mark"
	whyTestHooks      = "the test hooks' fan-out on its own lifetime: system work under the mark"
	whyKeyedLayer     = "the keyed layer's bookkeeping of the request's own key (request_keys, class N), on a copy of the request's context that keeps its viewer"
	whySystemStore    = "a statement on the system store itself, which the work before the viewer and the API's own work run on"
	whyMarkedLoopOrRe = "runs on the context its caller gives: a request's copy, which keeps the request's viewer, or a background loop's, which carries the system-work mark"
	whyMarkedEntry    = "an exported entry of the server's own work marks the context its caller hands it, so no caller's discipline decides whether its statements run on the system pool or are refused (store.ErrNoViewer)"
	whyWriteAudience  = "no exit answers what these reads return unmasked: a fresh answer (shownWriteRecipients) and a replay (maskedWriteRecipients) each mask the audience with maskWriteAudience on the request store before the answer is delivered, which keeps only the event ids the reader may read (readableWriteEvents; none, with known false, where that read fails), folds the items again from the origins of those events alone wherever the reader may not read an event of the write (foldWriteRecipients), so no item holds what an event the reader may not read supplied, and judges every session left with hiddenDeliverySessionsOfAnswer and every person and role with writeRecipientPartiesQuery; a replay's hydrated answer, masked so by the exit that read it again, is judged once more (maskWriteRecipients), and the key keeps the write's record unmasked (writeKept), which a replay reads again and masks before it answers (refreshWriteRecipients)"
)

// apiOwnWork is the reviewed list of every site TestTheAPIsSystemCallsAreTheListedOnes finds in the
// api package's non-test files, keyed "<file> <enclosing function> <kind>#<ordinal>": the kind is
// System (a reference to the system store, s.deps.System or NewDeps' input.System), go, Go
// (a WaitGroup, errgroup or duty.Work start), a call of goReadWorker, ForConcurrentWorker,
// ForConcurrentRead, readContext, store.WithSystemWork or ListInterests (a raw listener snapshot),
// lifetime (a context taken from a lifetime field), context.Background or context.WithoutCancel;
// the ordinal counts the sites of that kind in that function in source order. The walker, not
// this list, is the authority: a site it finds that the list does not hold fails, and so does an
// entry it does not find.
var apiOwnWork = map[string]apiWorkSite{
	// The system store's sites: credential resolution and access.Resolve before any
	// request-pool statement, the relay's reads of the whole log and its horizon, and the
	// listener dials.
	"server.go NewDeps System#1":                                      {apiSystemWork, "whether the input names a system store, which the GitHub client's limits read and write on"},
	"server.go NewDeps System#2":                                      {apiSystemWork, "the GitHub client's limits (ratelimit.New), which the delivery intakes and the importer's runs share on no request's viewer"},
	"server.go NewDeps System#3":                                      {apiSystemWork, "NewDeps hands the system store on to Deps.System"},
	"server.go NewDeps System#4":                                      {apiSystemWork, "the architecture importer, which architecture.Run and the delivery intakes also run on no request's viewer"},
	"server.go register System#1":                                     {apiSystemWork, "register's refusal of a Deps whose Store is set with no system store beside it; it reads no row"},
	"server.go register context.Background#1":                         {apiSystemWork, "the exit deadline of the server's NATS waits (natsExitWait), which ends a queued publish's and an agent-stream join's wait at shutdown; no statement runs on it, and it reads no row"},
	"server.go server.withViewer System#1":                            {apiSystemWork, "whether there is a system store to resolve the request's caller and its viewer on (resolveViewer), before any request-pool statement"},
	"server.go server.resolveViewer System#1":                         {apiSystemWork, "access.ResolveCaller on the complete current database, retaining the caller's credential: request admission (withViewer), live socket refreshes (refreshSight), related-check access callbacks under their allowance, and answer-run searches and frame writes each resolve through this one system-store boundary"},
	"router_access.go Deps.RepositoryGate System#1":                   {apiSystemWork, "the GitHub proxy's refusal while no system store exists to resolve its browser viewer; it reads no row"},
	"router_access.go Deps.RepositoryGate System#2":                   {apiSystemWork, "resolve the browser's viewer before the GitHub proxy's repository visibility query runs on the request store under that viewer"},
	"agent_tokens.go server.personalTokenActor System#1":              {apiSystemWork, "credential resolution: the personal token's row, before the viewer is resolved"},
	"agent_tokens.go server.personalTokenActor System#2":              {apiSystemWork, "credential resolution: the token's last use (update agent_tokens), before the viewer is resolved"},
	"access_answer.go server.accessAnswerQuery System#1":              {apiSystemWork, "the access answer's refusal while the system store is absent; it reads no row"},
	"access_answer.go server.accessAnswerQuery System#2":              {apiSystemWork, "the same refusal while the system store's pool is absent"},
	"access_answer.go server.accessAnswerQuery System#3":              {apiSystemWork, "the access answer of a verified service account (DISPATCH_ACCESS_ACCOUNTS), read on the system store for the person it names, not for its caller"},
	"project_metadata.go server.projectMetadataPool System#1":         {apiSystemWork, "privacy metadata for a directly verified declared confirmer after the handler's caller check"},
	"project_privacy.go server.putClosingConfirmation System#1":       {apiSystemWork, "the authorized confirmer's refusal while the system store is absent; it reads no row"},
	"project_privacy.go server.putClosingConfirmation System#2":       {apiSystemWork, "the same refusal while the system pool is absent"},
	"project_privacy.go server.putClosingConfirmation System#3":       {apiSystemWork, "the declared confirmer's generation-locked proof write after confirmationSubject authenticates that stopper; it reads privacy metadata, not project content"},
	"project_privacy.go server.putReturnConfirmation System#1":        {apiSystemWork, "the authorized return confirmer's refusal while the system store is absent; it reads no row"},
	"project_privacy.go server.putReturnConfirmation System#2":        {apiSystemWork, "the same refusal while the system pool is absent"},
	"project_privacy.go server.putReturnConfirmation System#3":        {apiSystemWork, "the daemon's or store fence's generation-locked return proof write after confirmationSubject authenticates it; it reads privacy metadata, not project content"},
	"project_closing.go server.completeSwitch System#1":               {apiSystemWork, "the closing completion's refusal while the system store is absent; it reads no row"},
	"project_closing.go server.completeSwitch System#2":               {apiSystemWork, "the same refusal while the system pool is absent"},
	"project_closing.go server.completeSwitch System#3":               {apiSystemWork, "the server's closing completion on the complete current generation and confirmations, after an owner's switch or an authorized proof, or from its lifetime loop; the final owner-locked transaction records the switch as the project's owner"},
	"project_closing.go server.completeClosingSwitchesEvery System#1": {apiSystemWork, "the process's closing-completion loop lists closing project keys on its system-work lifetime, so no caller's viewer hides an owed completion"},
	"project_closing.go RunClosingCompletions System#1":               {apiSystemWork, "whether the lifetime loop has a system store; it reads no row"},
	"project_closing.go RunClosingCompletions System#2":               {apiSystemWork, "whether the lifetime loop's system store has a pool; it reads no row"},
	// The handler error log's record (handler_errors.go).
	"handler_errors.go logHandlerError context.Background#1": {apiSystemWork, "the context of the log record logHandlerError writes for a handler's refusal (slog.Log); no statement runs on it, and it reads no row"},
	// The public catalogue routes read only deployment-owned nodes of no project.
	"schema.go server.cataloguePool System#1":                             {apiSystemWork, "the block schema and lens-kinds routes' choice of the system store, while the server has one; it reads no row"},
	"schema.go server.cataloguePool System#2":                             {apiSystemWork, "the same choice, while the system store has a pool; it reads no row"},
	"schema.go server.cataloguePool System#3":                             {apiSystemWork, "the block schema's store types and both versions' lens catalogue, read on the system store: a caller with no credential reads them as a signed-in viewer does; these nodes belong to no project (migrations write the supertag and attribute nodes, and graphstore.AddLensKind writes its lens kind and constraint with no project and is the only Go writer of a constrained_by tuple out of a lens kind), so no project's content reaches them; and the catalogue reads only nodes of no project (refs.LensCatalogue)"},
	"comment_delivery.go server.privateProjectOf System#1":                {apiSystemWork, "whether the project a send of Dispatch's names is closing or private, read at each send on the system store, which meets no policy"},
	"event_stream_relay.go eventStreamRelay.startLocked System#1":         {apiSystemWork, "the relay's Listener dial"},
	"event_stream_relay.go eventStreamRelay.page System#1":                {apiSystemWork, "the relay's one page of the event log for every subscriber at once"},
	"event_stream_relay.go eventStreamRelay.resetCursor System#1":         {apiSystemWork, "the relay's reset read of the whole log's shape"},
	"event_stream_relay.go server.firstRelayCursor System#1":              {apiSystemWork, "the relay's start read of the whole log's shape, on the first subscriber's context"},
	"event_stream_relay.go server.horizon System#1":                       {apiSystemWork, "the horizon's fallback reader"},
	"event_stream_relay.go server.horizon System#2":                       {apiSystemWork, "the Horizon side pool, which also answers /auth/whoami's event_head"},
	"delivery_live_hub.go newDeliveryHub System#1":                        {apiSystemWork, "the delivery hub's Listener dial"},
	"test_hooks_fanout.go testHookFanout.dial System#1":                   {apiSystemWork, "the test hooks' Listener dial"},
	"search.go server.search System#1":                                    {apiSystemWork, "the keyword table's reach at a search's cut (TextVersionsAt): the fill's row, the newest event and the open transactions, the deployment's machinery and no content of the caller's, which the request role reads under the caller's viewer and so computes no reach while the newest event is hidden from it"},
	"search_bm25.go server.searchIndexesMissing System#1":                 {apiSystemWork, "which of the search indexes are missing deployment-wide, from pg_index and pg_class only; no item, id or rank is read"},
	"search_bm25.go server.searchItemsReady System#1":                     {apiSystemWork, "the search items fill's singleton done flag (store.SearchItemsFillDone), as deployment bookkeeping; no item, id or rank is read"},
	"search_bm25.go server.drainSearchItemsBeforeSearch System#1":         {apiSystemWork, "where no worker runs, the worker's own queue drain updates search_items from the complete current database on the system store and returns only the number drained, never item ids, text or ranks; the subsequent BM25 read and page remain request-role work"},
	"search_coverage.go server.completeReader System#1":                   {apiSystemWork, "the single complete-universe admission boolean (completeReaderSQL, access.EveryProjectClause) of the search coverage report and the merge bot's reports, bound to the caller's viewer: row security must not hide a project the caller cannot read from this test; it reads no coverage count, report row or item content, which remain request-role work under that viewer, as does the merge bot's repository gate"},
	"priority_queries.go server.priorityMembersFilled System#1":           {apiSystemWork, "the priorities read's check of the fill of priority_members (store.PriorityMembersFillDone): the deployment's machinery and no content of the caller's, read as the server's own work on the system store"},
	"priority_queries.go server.priorityMembersFieldsFilled System#1":     {apiSystemWork, "the stored-fields fill's progress, read only on the system store. The progress table is class X and the request role has no grant"},
	"priority_queries.go server.priorityMembersOrderFilled System#1":      {apiSystemWork, "a priority page's check of the fill of the order priority_members stores (store.PriorityMembersOrderFillDone): the deployment's machinery and no content of the caller's, read as the server's own work on the system store, as priorityMembersFieldsFilled reads its own"},
	"issue_resolved_fill.go server.issueResolvedFilled System#1":          {apiSystemWork, "the listings' check of the fill of issue_resolved (store.IssueResolvedFillDone), asked only for a reader that sees every row (listingSource): the deployment's machinery and no content of the caller's, read as the server's own work on the system store"},
	"session_sight.go server.sightPool System#1":                          {apiSystemWork, "a session's sight and a delivery's project, read as the server (403 SESSION_OUTSIDE_PROJECT): the session's ties, the listener record, its token's recorded list and the issue or document a send belongs to, which neither the writer's nor the sender's viewer may narrow"},
	"broker_token.go server.recordSessionToken System#1":                  {apiSystemWork, "the tie of a broker-issued token's session to the person the token names (access.TieSession), for each non-approve-only token, dated or undated, its list's private projects as ones the session reached (access.RecordListedReach), and, for a dated non-approve-only token that expires later than the one recorded, its project list and expiry for its session (access.RecordTokenProjects): the server's own record of a credential it verified, written before the request's work and under no viewer, since the caller's viewer may not see the session rows they bound"},
	"live_events.go server.feedEvents System#1":                           {apiSystemWork, "the events view's read of the log's shape (eventSubscriptionCheck: max(id), the cursor row, and the gap of a viewer that sees every project): positions in the whole log, which a hidden newest event or cursor row would read as a reset under the viewer (row L11)"},
	"live_events.go server.resumeAfterOverflow System#1":                  {apiSystemWork, "the same read of the log's shape for an overflow's catch-up (row L11)"},
	"events.go server.eventLogUnbrokenThrough System#1":                   {apiSystemWork, "the ids unbroken from 1 of a log reset beneath the relay: an id is missing only where no event holds it, never where a viewer may not read the event that does"},
	"write_recipients.go server.writeRecipients System#1":                 {apiSystemWork, "the selection-only outbox resolver's supplied store: events and complete current routing, follower, author, mention, role and recipient-session sight reads run on the system store, as the publisher's do, so a hidden routing row never becomes a known smaller audience, and the selector sends, settles and keeps nothing; " + whyWriteAudience},
	"write_recipients.go server.writeRecipients ListInterests#1":          {apiRequestWork, "the listener's raw subscription snapshot on the request context, which row security cannot filter; " + whyWriteAudience},
	"write_recipients.go server.addRecordedWriteRecipients System#1":      {apiSystemWork, "the comment's complete recorded delivery attempts from comment_deliveries; " + whyWriteAudience},
	"write_recipients.go server.addRecordedWriteRecipients System#2":      {apiSystemWork, "the message's complete recorded delivery attempts from messages joined to message_deliveries; " + whyWriteAudience},
	"write_recipients.go server.addRecordedWriteRecipients System#3":      {apiSystemWork, "the ask's asked-of person through writeRecipientAskedOfQuery, without request row security hiding the ask; " + whyWriteAudience},
	"write_recipients.go server.addHumanWriteRecipients System#1":         {apiSystemWork, "the complete Inbox people of the thread from user_threads; " + whyWriteAudience},
	"write_recipients.go server.addHumanWriteRecipients System#2":         {apiSystemWork, "the root author of the session's direct-message thread from messages; " + whyWriteAudience},
	"subscribers.go server.subscribersOf ListInterests#1":                 {apiRequestWork, "the existing subscriber reader's listener snapshot on the request context, filtered by hiddenSubscriberSessions before the list is answered"},
	"artifact_removal.go server.deleteArtifactAs context.WithoutCancel#1": {apiRequestWork, "the post-commit room close outlives its client and keeps the request's viewer; only docs' own bounded mark recheck closes a room"},

	// The reads on a context taken from a lifetime or a socket, and a hedged search's two reads
	// beside the request that made it:
	"delivery_live_hub_worker.go deliveryHub.read readContext#1":     {apiSystemWork, "the delivery hub's view recompute, on the hub's read context, which carries the mark: the change position and the open P0 issues, positions in the whole change log, are system work; a view keyed by a viewer that does not see every project reads its body under that viewer (deliveryLiveSpec.sighted, rows V1, V2), and a view of a viewer that sees every project reads it as system work, as on main"},
	"live_subscriptions.go server.subscribeLive ForConcurrentRead#1": {apiViewerRead, "a live subscription's start, under the socket's viewer (row L1)"},
	"search.go server.runHedgedMeaningSearch ForConcurrentRead#1":    {apiViewerRead, "a hedged search's meaning read, on a hold mark of its own over the request's context, so it runs as dispatch_app under the viewer of the request that made the search and never as system work"},
	"search.go server.runHedgedMeaningSearch ForConcurrentRead#2":    {apiViewerRead, "a hedged search's keyword read, on a hold mark of its own over the request's context, so it runs as dispatch_app under the viewer of the request that made the search and never as system work"},
	"search.go server.runHedgedMeaningSearch go#1":                   {apiViewerRead, "the goroutine of a hedged search's keyword read, on that read's mark over the request's context and its viewer, beside the meaning read; never system work"},

	"agent_interrupts.go server.createAgentInterrupt Go#1":                          {apiRequestWork, "the stop's log on a detached copy of the request's context; it writes no database row"},
	"agent_interrupts.go server.waitForAgentStop Go#1":                              {apiRequestWork, "the stop's coordinator, including a late withdrawal, on a detached copy of the request's context and viewer"},
	"ask_rewrite.go server.startAskRewrite Go#1":                                    {apiSystemWork, "the Rewrite run on postContext, the server's marked lifetime with no request values"},
	"broadcasts.go server.sendBroadcast Go#1":                                       {apiRequestWork, "the broadcast's deliveries on a detached copy of the request's context and viewer"},
	"broadcasts.go server.sendOwedBroadcastRecipients Go#1":                         {apiRequestWork, "the broadcast's owed recipients on a detached copy of the replay request's context and viewer"},
	"agent_interrupts.go server.readPressTime ForConcurrentWorker#1":                {apiRequestWork, "the stop's database-clock read, on a hold mark of its own over the stop request's detached context (detachedFrom): " + whyRequestCopy},
	"agent_interrupts.go server.readPressTime goReadWorker#1":                       {apiRequestWork, "the stop's database-clock read on the request store, bounded by the stop's answer deadline and using its own hold mark over the detached request context: " + whyRequestCopy},
	"agent_interrupts.go server.recordLateAgentStop ForConcurrentWorker#1":          {apiRequestWork, "a late stop answer's withdrawal write, on a hold mark of its own over the copy of the stop request's context (detachedFrom) that the stop's coordinator runs on, so it runs as dispatch_app under the viewer of the person who sent the stop, but for recordWithdrawals' owner sections (a rule of ownerReadRules): " + whyRequestCopy},
	"agent_interrupts.go server.waitForAgentStop go#1":                              {apiRequestWork, "the stop request's transport (AgentStream.Interrupt) on the stop's wait and reply contexts, copies of the request's: it sends on NATS and runs no statement"},
	"agent_interrupts.go server.waitForAgentStop lifetime#1":                        {apiSystemWork, whyLifetimeEnded},
	"agent_interrupts.go server.waitForAgentStop lifetime#2":                        {apiSystemWork, "the cancel of a late stop's collection and withdrawal at shutdown (context.AfterFunc): " + whyLifetimeEnded},
	"agent_interrupts.go server.waitForAgentStop lifetime#3":                        {apiSystemWork, whyLifetimeEnded},
	"agents.go server.rosterSessions lifetime#1":                                    {apiSystemWork, whyLifetimeEnded},
	"ask_rewrite.go server.postContext lifetime#1":                                  {apiSystemWork, "the Rewrite run, its writing-check record, both successful and failed definition side-question finalizers, and the test-only ask repair, on the server's lifetime, which register marks as system work; postContext adds transaction tracking without request values"},
	"ask_rewrite.go server.postContext context.Background#1":                        {apiSystemWork, "the same server-owned work's unmarked fallback for a directly constructed server with no lifetime; unreachable on a registered server because register rejects nil lifetimes; WithTransactionTracking adds no system-work mark"},
	"broadcasts.go server.deliverBroadcast ForConcurrentRead#1":                     {apiRequestWork, "each delivery worker's mark, over the context the broadcast's send runs on: the request's copy (createBroadcast, replayBroadcast)"},
	"broadcasts.go server.deliverBroadcast ForConcurrentWorker#1":                   {apiRequestWork, "the delivery's own hold mark, over the request's copy it runs on"},
	"broadcasts.go server.deliverBroadcast go#1":                                    {apiRequestWork, "a delivery worker, on the request's copy the send runs on"},
	"comment_create.go server.writeComment context.WithoutCancel#1":                 {apiRequestWork, "the comment's mention sends: " + whyRequestCopy},
	"comment_create.go server.replayComment context.WithoutCancel#1":                {apiRequestWork, "the owed mention sends of a keyed replay: " + whyRequestCopy},
	"comment_delivery.go server.retryCommentMention context.WithoutCancel#1":        {apiRequestWork, "a comment delivery's send: " + whyRequestCopy},
	"comment_delivery.go server.retryCommentMention context.WithoutCancel#2":        {apiRequestWork, "a held mention's enqueue: " + whyRequestCopy},
	"comment_mention_claims.go mentionSender.keepClaims lifetime#1":                 {apiSystemWork, whyMentionSender},
	"comment_mention_sender.go mentionSender.queueLocked Go#1":                      {apiSystemWork, whyMentionSender},
	"comment_mention_sender.go mentionSender.stoppedLocked lifetime#1":              {apiSystemWork, whyLifetimeEnded},
	"comment_mention_sender.go mentionSender.unpark Go#1":                           {apiSystemWork, whyMentionSender},
	"comment_mention_sender.go mentionSender.wait context.WithoutCancel#1":          {apiSystemWork, "the release of the sender's claims at shutdown, on a copy of its lifetime: system work under the mark"},
	"comment_mention_sender.go mentionSender.wait lifetime#1":                       {apiSystemWork, "the release of the sender's claims at shutdown, on a copy of its lifetime: system work under the mark"},
	"comment_mention_sender.go newMentionSenderOn context.WithoutCancel#1":          {apiSystemWork, whyMentionSender},
	"comment_mention_sender.go newMentionSenderOn Go#1":                             {apiSystemWork, whyMentionSender},
	"comment_mention_sender.go server.startMentionSender lifetime#1":                {apiSystemWork, whyMentionSender},
	"delivery_live_hub.go deliveryHub.Subscribe lifetime#1":                         {apiSystemWork, "the oldest change of the whole delivery change log, on the hub's lifetime: system work under the mark"},
	"delivery_live_hub.go deliveryHub.Subscribe lifetime#2":                         {apiSystemWork, whyLifetimeEnded},
	"delivery_live_hub.go deliveryHub.startLocked go#1":                             {apiSystemWork, whyHubLoop},
	"delivery_live_hub.go deliveryHub.startLocked go#2":                             {apiSystemWork, whyHubLoop},
	"delivery_live_hub.go deliveryHub.startLocked go#3":                             {apiSystemWork, whyHubLoop},
	"delivery_live_hub.go deliveryHub.startLocked lifetime#1":                       {apiSystemWork, whyHubLoop},
	"delivery_live_hub_freshness.go deliveryHub.readFreshness readContext#1":        {apiSystemWork, "the read of the delivery freshness row after each LISTEN of the hub's listener, on the hub's read context, which carries the mark: system work under the mark, reading delivery_settings, machinery no viewer narrows"},
	"delivery_live_hub_intake.go deliveryHub.catchUpChanges readContext#1":          {apiSystemWork, whyHubLoop},
	"delivery_live_hub_intake.go deliveryHub.readChangeCursor readContext#1":        {apiSystemWork, whyHubLoop},
	"delivery_live_hub_intake.go deliveryHub.seedEvents Go#1":                       {apiSystemWork, whyHubLoop},
	"delivery_live_hub_intake.go deliveryHub.seedEvents readContext#1":              {apiSystemWork, whyHubLoop},
	"delivery_live_hub_intake.go deliveryHub.seedEvents readContext#2":              {apiSystemWork, whyHubLoop},
	"delivery_sweep.go server.resumeOwedDeliveries ForConcurrentRead#1":             {apiSystemWork, "the maintenance sweep's resumed sends, on the sweep's context, which cmd/dispatch marks as system work"},
	"delivery_sweep.go server.resumeOwedDeliveries context.WithoutCancel#1":         {apiSystemWork, "the maintenance sweep's resumed sends, on the sweep's context, which cmd/dispatch marks as system work"},
	"delivery_sweep.go server.resumeOwedDeliveries Go#1":                            {apiSystemWork, "the maintenance sweep's WaitGroup workers, on the detached system-work context; each takes its own ForConcurrentRead mark before resuming a message, mention or definition side question"},
	"broadcasts.go server.resolveBroadcastSessions Go#1":                            {apiRequestWork, "the errgroup's listener reads on a bounded copy of the broadcast request's context; no database connection is taken"},
	"comment_create.go server.resolveCommentDeliveries Go#1":                        {apiRequestWork, "the WaitGroup's mention lookups on the request's context; they call only the listener and take no database connection"},
	"comment_create.go server.resolveCommentDeliveries Go#2":                        {apiRequestWork, "the WaitGroup's route lookup on the same request context; it calls only the listener and takes no database connection"},
	"results_ci.go server.readCIHeads Go#1":                                         {apiRequestWork, "the errgroup's GitHub check-run reads on the results request's bounded context"},
	"results_comparison.go fetchSideBySide Go#1":                                    {apiRequestWork, "each speculative GitHub fetch runs beside the results request, with no shared reader-map writes or database application"},
	"results_comparison.go fetchSideBySide ForConcurrentRead#1":                     {apiRequestWork, "each fetch's own connection hold mark over the results request's context and viewer; its stored-head and branch reads stay under that viewer"},
	"suggestions.go server.decisionBlockChecks Go#1":                                {apiRequestWork, "each WaitGroup worker's related-item check on its own ForConcurrentRead mark over the edit's shared allowance-bounded request context; runRelatedCheck binds the shared access callback's resolved viewer before its stages read"},
	"display_trees.go buildDisplayTrees go#1":                                       {apiRequestWork, whyRequestWorker},
	"duplicates.go server.readDuplicateCandidates context.WithoutCancel#1":          {apiRequestWork, whyRollbackCopy},
	"event_stream_relay.go eventStreamRelay.startLocked go#1":                       {apiSystemWork, whyRelayLoop},
	"event_stream_relay.go eventStreamRelay.startLocked go#2":                       {apiSystemWork, whyRelayLoop},
	"event_stream_relay.go eventStreamRelay.startLocked lifetime#1":                 {apiSystemWork, whyRelayLoop},
	"event_stream_relay.go eventStreamRelay.subscribe lifetime#1":                   {apiSystemWork, whyLifetimeEnded},
	"event_stream_relay.go eventStreamRelay.subscribe lifetime#2":                   {apiSystemWork, whyLifetimeEnded},
	"event_stream_relay.go server.takeBootMark go#1":                                {apiSystemWork, "the event log's boot mark, on the server's lifetime: system work under the mark"},
	"event_stream_relay.go server.takeBootMark lifetime#1":                          {apiSystemWork, "the event log's boot mark, on the server's lifetime: system work under the mark"},
	"event_stream_relay.go server.takeBootMark lifetime#2":                          {apiSystemWork, whyLifetimeEnded},
	"going_routes.go server.createGoingRequestFrom ForConcurrentRead#1":             {apiRequestWork, "the going run's answer, on a mark of its own over " + whyRequestCopy},
	"going_routes.go server.createGoingRequestFrom Go#1":                            {apiRequestWork, "the answer run on its own hold mark over the detached request's context, re-resolving its original caller's viewer before each search and frame write"},
	"issue_claim.go server.claimLegionManagedStatus context.WithoutCancel#1":        {apiRequestWork, "the savepoint of the request's own transaction, on " + whyRequestCopy},
	"references_budget.go server.inJITOffRead context.WithoutCancel#1":              {apiRequestWork, whyRollbackCopy},
	"issue_route_status.go server.readRouteRoster goReadWorker#1":                   {apiSystemWork, "the listener answer's fetch (fetchRouteRoster) on the server's lifetime, which stores route_roster: system work under the mark"},
	"issue_route_status.go server.readRouteRoster lifetime#1":                       {apiSystemWork, "the listener answer's fetch (fetchRouteRoster) on the server's lifetime, which stores route_roster: system work under the mark"},
	"live_agent.go server.relayAgentConversation go#1":                              {apiRequestWork, "the agent subscription's re-arm replay (replayAgentStream), on retryCtx, a cancellable copy of the socket's context and its viewer; it requests the session's transcript through AgentStream and runs no statement"},
	"live_socket.go server.serveLiveSocket go#1":                                    {apiRequestWork, "the socket's writer, on the upgrade request's context and the viewer the upgrade resolved"},
	"live_socket.go server.serveLiveSocket go#2":                                    {apiRequestWork, "the socket's sight watcher (watchSight), on the socket's context: it reads only its caller's viewer, on the system store (resolveViewer)"},
	"live_socket.go server.serveLiveSocket lifetime#1":                              {apiSystemWork, whyLifetimeEnded},
	"live_socket.go server.watchSight ForConcurrentWorker#1":                        {apiRequestWork, "the sight watcher's own pool mark over the socket's context, beside its read loop and subscriptions"},
	"live_subscriptions.go runSubscription go#1":                                    {apiRequestWork, "a subscription's run, on the socket's context and its viewer"},
	"live_subscriptions.go server.endLive go#1":                                     {apiRequestWork, "the stop of one subscription's run, which reads nothing"},
	"message_delivery.go server.retryMessageDelivery context.WithoutCancel#1":       {apiRequestWork, "a message delivery's send: " + whyRequestCopy},
	"messages.go server.createStoredMessage context.WithoutCancel#1":                {apiRequestWork, "the message's send: " + whyRequestCopy + "; Background.PostSystemMessage marks its own context as system work"},
	"messages.go server.sendHeldMessageOn context.WithoutCancel#1":                  {apiRequestWork, "a keyed replay's held send: " + whyRequestCopy},
	"near_copy_checks.go server.recordNearCopyCheck context.WithoutCancel#1":        {apiRequestWork, "the near-copy check's record: " + whyRequestCopy},
	"near_copy_checks.go server.recordNearCopyRefusal context.WithoutCancel#1":      {apiRequestWork, "the near-copy refusal's record: " + whyRequestCopy},
	"related_other_projects.go server.relatedOtherProjects context.WithoutCancel#1": {apiRequestWork, whyRollbackCopy},
	"related_terms.go refreshSearchTermStats context.WithoutCancel#1":               {apiSystemWork, "the rollback of the term statistics refresh, which runs on the server's lifetime (ensureSearchTermStats)"},
	"related_terms.go server.ensureSearchTermStats lifetime#1":                      {apiSystemWork, "the term statistics refresh of a whole project, on the server's lifetime: system work under the mark"},
	"request_keys.go outlivingTheClient context.WithoutCancel#1":                    {apiRequestWork, whyKeyedLayer},
	"request_keys.go server.answerFromKeyAlone context.WithoutCancel#1":             {apiRequestWork, whyKeyedLayer},
	"request_keys.go server.claimRequestKey context.WithoutCancel#1":                {apiRequestWork, whyKeyedLayer},
	"request_keys.go server.keyedWrites context.WithoutCancel#1":                    {apiRequestWork, "the keyed write's handler, run detached from its client on a copy of the request's context that keeps the viewer withViewer attached outside the keyed layer"},
	"request_keys.go server.releaseRequestKey context.WithoutCancel#1":              {apiRequestWork, whyKeyedLayer},
	"request_keys.go server.renewRequestKey context.Background#1":                   {apiSystemWork, "the keyed write's lease renewer, which renews request_keys (class N) on a context of its own: system work, marked as such"},
	"request_keys.go server.renewRequestKeyLease go#1":                              {apiSystemWork, "the keyed write's lease renewer: system work, marked as such"},
	"request_keys.go server.settleRequestKey context.WithoutCancel#1":               {apiRequestWork, whyKeyedLayer},
	"request_keys.go server.writeUnjudgedKeyInFlight context.WithoutCancel#1":       {apiRequestWork, whyKeyedLayer},
	"search_record.go server.storeSearchRecord ForConcurrentWorker#1":               {apiRequestWork, "the search's record (search_records, class SR), stored detached from the search once it has answered, as dispatch_app under the searcher's viewer: " + whyRequestCopy},
	"search_record.go server.storeSearchRecord Go#1":                                {apiRequestWork, "the search record on its own hold mark over a detached copy of the searcher's context and viewer"},
	"search.go server.beginSearchScan context.WithoutCancel#1":                      {apiRequestWork, whyRollbackCopy},
	"search.go server.beginSearchScan context.WithoutCancel#2":                      {apiRequestWork, whyRollbackCopy},
	"search.go server.runKeywordSearch context.WithoutCancel#1":                     {apiRequestWork, whyRollbackCopy},
	"search.go server.runMeaningSearch context.WithoutCancel#1":                     {apiRequestWork, whyRollbackCopy},
	"server.go detachedFrom context.WithoutCancel#1":                                {apiRequestWork, "the copy of a request's context that the work it leaves running takes (createBroadcast, sendOwedBroadcastRecipients, createGoingRequest, displayTreeReader.storeOf): " + whyRequestCopy},
	"server.go server.goReadWorker go#1":                                            {apiRequestWork, "a read stage that can outlive its request: " + whyMarkedLoopOrRe},
	"server.go server.goReadWorker Go#1":                                            {apiRequestWork, "the counted form of the same read stage: " + whyMarkedLoopOrRe},
	"server.go server.whileCallerResolves go#1":                                     {apiSystemWork, "a socket's heartbeat, which resolves the admitting credential again, and for a document socket asks the document service whether its person still reads its room: credential resolution and access.Resolve on the system store, and the room's read on the request store under that person's viewer (docs.Service.StillReads)"},
	"session_actor_sight.go answerSight.mask context.WithoutCancel#1":               {apiRequestWork, "the read of which sessions an answer's actors name that the request's viewer does not see (maskAnswerActors), so an answer a keyed write finishes for a client that left reads the same sight: " + whyRequestCopy},
	"session_sight.go server.refreshSightRecord lifetime#1":                         {apiSystemWork, "the refresh of the stored listener record before a session's sight is judged by its lists, on a context of the server's lifetime that ends with its caller's: system work under the mark, which a request's viewer would otherwise win over"},
	"suggestion_outcomes.go judgeSuggestionPageInTransaction context.Background#1":  {apiSystemWork, "the rollback of the suggestion outcome sweep's transaction, a background loop cmd/dispatch marks as system work"},
	"suggestions.go server.decisionBlockChecks ForConcurrentRead#1":                 {apiRequestWork, "the shared caller-access callback's own mark over the edit's allowance-bounded request context, evaluated once through sync.OnceValues and separate from concurrent checks and overflow records; the callback uses canonical system-store viewer resolution"},
	"suggestions.go server.decisionBlockChecks ForConcurrentRead#2":                 {apiRequestWork, "each block check's own mark over the edit's allowance-bounded request context, separate from the shared access callback and the other checks; runRelatedCheck binds the callback's resolved viewer before its stage reads"},
	"suggestions.go server.insertRelatedChecks context.WithoutCancel#1":             {apiRequestWork, "the rollback of the related checks' record: on the request's copy (recordRelatedChecks), or on the server's lifetime when retried (retryRecord), which carries the mark"},
	"suggestions.go server.recordRelatedChecks context.WithoutCancel#1":             {apiRequestWork, "the related checks' record: " + whyRequestCopy},
	"suggestions.go server.relatedMeaningSearch context.WithoutCancel#1":            {apiRequestWork, whyRollbackCopy},
	"suggestions.go server.relatedMeaningStage goReadWorker#1":                      {apiRequestWork, whyRequestWorker},
	"suggestions.go server.retryRecord lifetime#1":                                  {apiSystemWork, "a record's retry, run detached on the server's lifetime: system work under the mark"},
	"suggestions.go server.retryRecord Go#1":                                        {apiSystemWork, "a record's retry on the server's marked lifetime, with no request values"},
	"suggestions.go server.runRelatedCheck ForConcurrentRead#1":                     {apiRequestWork, "the keyword stage's own mark over the allowance-bounded request context after it is rebound to the access callback's resolved viewer"},
	"suggestions.go server.runRelatedCheck ForConcurrentRead#2":                     {apiRequestWork, "the meaning stage's own mark over its deadline-bounded copy of the request context carrying the access callback's resolved viewer"},
	"suggestions.go server.runRelatedCheck ForConcurrentRead#3":                     {apiRequestWork, "the cross-project leg's own mark over that same meaning deadline and resolved viewer, separate from the keyword and same-project meaning reads"},
	"suggestions.go server.runRelatedCheck goReadWorker#1":                          {apiRequestWork, whyRequestWorker},
	"suggestions.go server.runRelatedCheck goReadWorker#2":                          {apiRequestWork, whyRequestWorker},
	"test_hooks_fanout.go startTestHookFanout go#1":                                 {apiSystemWork, whyTestHooks},
	"test_hooks_fanout.go testHookFanout.acknowledge lifetime#1":                    {apiSystemWork, whyTestHooks},
	"test_hooks_fanout.go testHookFanout.dial context.Background#1":                 {apiSystemWork, "the close of the test hooks' listening connection: " + whyTestHooks},
	"test_hooks_fanout.go testHookFanout.heard lifetime#1":                          {apiSystemWork, whyTestHooks},
	"text_trees.go server.storeTreesDetached ForConcurrentWorker#1":                 {apiRequestWork, "the store of a display tree (text_trees, class N), detached from its read or committed write: " + whyRequestCopy},
	"text_trees.go server.storeTreesDetached Go#1":                                  {apiRequestWork, "a display tree store on its own hold mark over the detached caller's context and viewer, or the server's marked lifetime for system work"},

	// The system-work marks: each context the server marks as its own work.
	"server.go register WithSystemWork#1":                                       {apiSystemWork, "the server's lifetime, so every context taken from it is system work (plan D3)"},
	"server.go Register WithSystemWork#1":                                       {apiSystemWork, "Background.ResumeDeliveries, the delivery sweep's pass: " + whyMarkedEntry},
	"system_message.go server.postSystemMessage WithSystemWork#1":               {apiSystemWork, "Background.PostSystemMessage, which the outbox calls on the outbox's own context: " + whyMarkedEntry},
	"issue_route_status.go server.refreshListenerRecord WithSystemWork#1":       {apiSystemWork, "Background.RefreshListenerRecord, which the outbox calls on the outbox's own context before it judges a session by an expired listener record: " + whyMarkedEntry},
	"request_keys.go server.renewRequestKey WithSystemWork#1":                   {apiSystemWork, "the keyed write's lease renewer, which renews request_keys (class N) on a context of its own"},
	"suggestions.go server.recordRelatedChecks WithSystemWork#1":                {apiSystemWork, "the first attempt of the related checks' record (related_checks) whose context carries no viewer, as a check whose caller's access read ended before one was resolved leaves it: the server's own record of its own check, under the mark its retry runs under (retryRecord)"},
	"maintenance.go RunMaintenanceSweep WithSystemWork#1":                       {apiSystemWork, whyMarkedEntry},
	"suggestion_outcomes.go RunSuggestionOutcomeSweep WithSystemWork#1":         {apiSystemWork, whyMarkedEntry},
	"related_terms.go RefreshEverySearchTermStats WithSystemWork#1":             {apiSystemWork, "the term statistics pass, which RunSearchTermStatsRefresh and cmd/dispatch-seed run: " + whyMarkedEntry},
	"related_terms.go RunSearchTermStatsRefresh WithSystemWork#1":               {apiSystemWork, whyMarkedEntry},
	"embedding_project_key_fill.go RunEmbeddingProjectKeyFill WithSystemWork#1": {apiSystemWork, whyMarkedEntry},
	"search_items.go RunSearchItemsWorker WithSystemWork#1":                     {apiSystemWork, whyMarkedEntry},
	"search_items.go RunSearchItemsFill WithSystemWork#1":                       {apiSystemWork, whyMarkedEntry},
	"priority_members_fill.go RunPriorityMembersFill WithSystemWork#1":          {apiSystemWork, whyMarkedEntry},
	"priority_members_fill.go RunPriorityMembersFieldsFill WithSystemWork#1":    {apiSystemWork, whyMarkedEntry},
	"priority_members_fill.go RunPriorityMembersOrderFill WithSystemWork#1":     {apiSystemWork, whyMarkedEntry},
	"issue_resolved_fill.go RunIssueResolvedFill WithSystemWork#1":              {apiSystemWork, whyMarkedEntry},
	"issue_ask_repair.go RepairIssueAsks WithSystemWork#1":                      {apiSystemWork, "the boot's pass of the ask repair (cmd/dispatch repairIssueAsks): " + whyMarkedEntry},
	"issue_ask_repair.go RunIssueAskRepair WithSystemWork#1":                    {apiSystemWork, whyMarkedEntry},
	"issue_ask_repair.go server.repairIssueAsksHook WithSystemWork#1":           {apiSystemWork, "the test-process-only hook, mounted only with TestHooksEnabled, reproduces boot and interval repair on postContext's tracked server lifetime without the request viewer; the explicit mark also covers the directly constructed-server fallback"},
	"parent_status_fix.go RunParentStatusFixAtBoot WithSystemWork#1":            {apiSystemWork, whyMarkedEntry},
}

// apiSite is one site the walker found.
type apiSite struct {
	file, function, kind string
	ordinal, line        int
}

func (site apiSite) key() string {
	return fmt.Sprintf("%s %s %s#%d", site.file, site.function, site.kind, site.ordinal)
}

// TestTheAPIsSystemCallsAreTheListedOnes: a go/ast walk of the api package's
// non-test files, as go/build's default context selects them, lists every reference to the
// system store (s.deps.System, and NewDeps' input.System), every goroutine start (a go statement,
// a WaitGroup, errgroup or duty.Work Go, goReadWorker, store.ForConcurrentWorker, store.ForConcurrentRead), every readContext(), every
// system-work mark (store.WithSystemWork), raw listener subscription read (ListInterests), and
// every context taken from a lifetime field, context.Background() or context.WithoutCancel.
// Each must be in apiOwnWork with its class; an
// unlisted site fails, and so does a listed one the walk does not find. Each site classed as a
// read under a viewer on a lifetime context must sit in a function that calls
// store.RequireViewer.
func TestTheAPIsSystemCallsAreTheListedOnes(t *testing.T) {
	t.Parallel()
	sites, requiring := apiWorkSites(t, ".")
	found := map[string]apiSite{}
	for _, site := range sites {
		found[site.key()] = site
		listed, ok := apiOwnWork[site.key()]
		if !ok {
			t.Errorf("%s (line %d) is in no reviewed list: class it in apiOwnWork as %s, %s or %s, with why",
				site.key(), site.line, apiSystemWork, apiRequestWork, apiViewerRead)
			continue
		}
		if listed.class == apiViewerRead && !requiring[site.file+" "+site.function] {
			t.Errorf("%s (line %d) is %s, and %s does not call store.RequireViewer: %s",
				site.key(), site.line, apiViewerRead, site.function, listed.why)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(apiOwnWork)) {
		if _, ok := found[key]; !ok {
			t.Errorf("apiOwnWork lists %s (%s: %s), which the walk does not find", key, apiOwnWork[key].class, apiOwnWork[key].why)
		}
	}
	t.Logf("the walk found %d sites of the API's own work in the api package's non-test files", len(sites))
}

// apiWorkSites is every site of the API's own work in the non-test Go files of the package in dir,
// and the functions ("<file> <function>") that call store.RequireViewer.
func apiWorkSites(t *testing.T, dir string) ([]apiSite, map[string]bool) {
	t.Helper()
	pkg, err := build.Default.ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("read the package in %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var sites []apiSite
	requiring := map[string]bool{}
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(fset, dir+"/"+name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			function := "package scope"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = declaredFunctionName(fn)
			}
			counts := map[string]int{}
			add := func(kind string, node ast.Node) {
				counts[kind]++
				sites = append(sites, apiSite{file: name, function: function, kind: kind, ordinal: counts[kind], line: fset.Position(node.Pos()).Line})
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.GoStmt:
					add("go", node)
				case *ast.SelectorExpr:
					switch node.Sel.Name {
					case "System":
						if systemStoreOwner(node.X) {
							add("System", node)
						}
					case "lifetime":
						add("lifetime", node)
					}
				case *ast.CallExpr:
					fun, ok := node.Fun.(*ast.SelectorExpr)
					if !ok {
						break
					}
					switch fun.Sel.Name {
					case "Go":
						add("Go", node)
					case "goReadWorker", "ForConcurrentWorker", "ForConcurrentRead", "readContext", "ListInterests":
						add(fun.Sel.Name, node)
					case "Background", "WithoutCancel":
						if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "context" {
							add("context."+fun.Sel.Name, node)
						}
					case "RequireViewer", "WithSystemWork":
						if pkg, ok := fun.X.(*ast.Ident); !ok || pkg.Name != "store" {
							break
						}
						if fun.Sel.Name == "WithSystemWork" {
							add(fun.Sel.Name, node)
						} else {
							requiring[name+" "+function] = true
						}
					}
				}
				return true
			})
		}
	}
	return sites, requiring
}

// declaredFunctionName is a function declaration's name, a method's as "<receiver type>.<name>".
func declaredFunctionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch typed := receiver.(type) {
	case *ast.IndexExpr:
		receiver = typed.X
	case *ast.IndexListExpr:
		receiver = typed.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// systemStoreOwner reports whether x, the operand of a .System selector, is what holds the system
// store: a deps field (s.deps, h.server.deps) or NewDeps' own input.
func systemStoreOwner(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.SelectorExpr:
		return x.Sel.Name == "deps"
	case *ast.Ident:
		return x.Name == "deps" || x.Name == "input"
	}
	return false
}
