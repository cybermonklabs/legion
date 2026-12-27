//go:build ignore

package api

var walkStops = map[string]WalkStop{
	"api.checkGoingArguments": {Kind: Holds, Reason: "the tool schema judges a going call's arguments: the capability route refuses a step whose " +
		"arguments it refuses 400 INVALID_BODY before any step, and a command-bar agent's candidate read (goingReadCandidates), a GET no step " +
		"stands for, refuses them before it reads"},
	"api.server.keyedWrites":                   {Kind: Holds, Reason: "the keyed layer judges the request's Idempotency-Key, which no step sends"},
	"api.server.refuseChangedLogin":            {Kind: Holds, Reason: "it judges the request's Dispatch-Login header, which no step sends"},
	"api.server.withinGoingRun":                {Kind: Holds, Reason: "a step is judged as the call made for no going run"},
	"api.goingRouteMutation.prepareIssueWrite": {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.checkIssue":        {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.guardDocument":     {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.keepEffect":        {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.keepIssue":         {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.checkFollower":     {Kind: Holds, Reason: noGoingMutationReason},
	"api.goingRouteMutation.keepFollower":      {Kind: Holds, Reason: noGoingMutationReason},
	"api.server.goingIssueCommit": {Kind: Holds, Reason: "createIssueFrom and both writeIssueAttempt commit paths construct their local " +
		"CommitReading callback only for a non-nil goingMutation; an ordinary step passes nil, and this helper also returns before loadIssue " +
		"or keepIssue where its mutation is nil. " + noGoingMutationReason},
	"api.server.asOfGate":      {Kind: Holds, Reason: "it answers an as_of query, which the going call never sends"},
	"api.server.optionalActor": {Kind: Holds, Reason: "the caller's own resolution, which runs for the capability request itself"},
	"api.server.queueIssueComment": {Kind: Holds, Reason: "the comment a write of this process leaves on an issue, at a visibility the code fixes: on a route a step can be " +
		"planned for it is the system actor's comment of a status change, whose graph writes are over a node and words the server builds, which policy.actor reaches " +
		"only as a code span cut to 64 runes; the outage route's join puts its body's kind, subject and last_error into the words (outageJoinComment), but no step " +
		"can be planned for POST /api/v2/projects/{key}/legion-outages, which no going tool writes and no CLI binding names, and POST /api/v2/issues hands " +
		"createIssueFrom no outage"},
	"api.server.missingDocumentAnswer": {Kind: Holds, Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.missingAskAnswer":             {Kind: Holds, Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.seenBy":                       {Kind: Holds, Reason: "a viewer filter: its access predicate (access.CredentialCovers) leaves out of an answer's body what the caller may not read, and answers no not-found"},
	"docs.LoggedError":                 {Kind: Holds, Reason: "it renders an error for the operator's log line, and refuses nothing"},
	"api.server.readThroughPullRequests": {Kind: Drops, Reason: "it stores what GitHub says about a commit's pull requests after the result's own transaction committed " +
		"(delivery.Attributor.ReadThroughCommitPulls), and a failure is only logged: its writes are the pull requests, their heads and former heads, their link " +
		"and commit reads, the branch's commits, the check states it moves to a head's new key, the effects it applies once (applied_deliveries), and the " +
		"owner locks and events that record them, with the newest event of each issue (issue_last_event)", UnreadWrites: map[string]string{
		"delivery.Attributor.HeadAttributedTo":                                "21bafedfcf069d76",
		"delivery.upsertHeadRow":                                              "bc37efe27c946194",
		"delivery.upsertPullRequestHeadInTx":                                  "6692d9e71829dd28",
		"events.Broker.QueueAppendWithLogins":                                 "751c1c4b672b86de",
		"events.lockEventOwner":                                               "1ab14c505aee1f65",
		"store.QueueLockWait":                                                 "575a5370f31c4a60",
		"store.WriteBatch.QueueLockWait":                                      "04a0d4d1a87a9b75",
		"store.WriteBatch.Send":                                               "e1fbc8c3fdcdfc9a",
		"store.argumentReleaser.TraceRelease":                                 "ab08b7549859ae36",
		"store.lockOwnersAt":                                                  "16c51268220218a3",
		"the function literal #1 in store.WriteBatch.QueueLockWait":           "40008c8346333a9e",
		"the function literal #1 in delivery.writeHeadAttributionAndLinkRead": "a88250755cb1d56b",
	}},
	"api.blockContent": {Kind: Drops, Reason: "a typed block's content for its tree, rendered apart from its document: a content pmdoc.Render refuses is logged " +
		"and answered empty, so it refuses nothing"},
	"api.searchHitSnippet": {Kind: Drops, Reason: "a search hit's snippet and its tree, which scanSearchRows reads into an answer's body, as the related-item check of a " +
		"write's advice does after its commit: pmdoc.SearchSnippet answers its cut and no error, and a trace of the hit's source that fails or that the parse " +
		"refuses is logged and the hit answered with its snippet's plain tree and no ordinals, so it refuses nothing"},
	"api.storedMarkdown":     {Kind: Drops, Reason: "the near-copy gate's reading of a spec as the store would hold it: markdown the parse or the render refuses is handed back as it came, so it refuses nothing"},
	"api.readDocumentBlocks": {Kind: Drops, Reason: "the advice's count of a document's blocks: markdown the parse refuses leaves the count out of the advice, so it refuses nothing"},
	"api.server.anchorBlock": {Kind: Drops, Reason: "the anchor's block position in a comment's or an ask's answer: a document it cannot read leaves the answer without " +
		"the position, naming the read's code in anchor_block_error, and it answers no error, only whether its read failed once the request had ended, which each " +
		"caller answers as that end (ctx.Err()), so it refuses nothing"},
	"api.decodeV2Body":       {Kind: Holds, Reason: "the decoder judges the request's shape, and judgeStep decodes the step's body through it"},
	"api.builtDisplayTree":   {Kind: Drops, Reason: "it answers a text's display tree and drops any refusal of pmdoc.DisplayJSONOf's parse, so no refusal beneath it reaches an answer"},
	"api.judgedDisplayExact": {Kind: Drops, Reason: "it answers whether the parse takes a text whole and drops any refusal of pmdoc.DisplayExact's parse, so no refusal beneath it reaches an answer"},
	"pmdoc.ReadBodyReferences": {Kind: Drops, Reason: "it answers the body's references and no error: text.ExtractAtWithReferenceImages drops " +
		"extractSpans' error, and the display read drawnBodyReferenceImages makes (readForDisplay, displayDocument) answers markdown its parse or " +
		"render refuses as literal text, the whole document's or the refused block's (displaySpanNodes), and a panic as the literal document, so " +
		"no refusal beneath it reaches an answer"},
	"api.server.storeDisplayTreesIn": {Kind: Drops, Reason: "it hands the store of the display trees of the texts a committed write stored to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.server.storeEventDisplayTrees": {Kind: Drops, Reason: "it hands the store of the display trees of the texts the published events carry to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.displayTreeReader.storeOf": {Kind: Drops, Reason: "it hands the store of the display trees a read built for itself to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.discardLedger": {Kind: Drops, Reason: "it ends the request's ledger (docs.Ledger.Discard), whose one work that can refuse is the document settlement it " +
		"arms for a live write whose settlement waited on it (finishLiveWrite, scheduleSettleAfterLocked): that settlement runs on the timer goroutine of the " +
		"document service's clock (AfterFunc), independently of the request's answer, and followUpSettlement logs a failed one (retrySettle), so no refusal beneath it " +
		"is the call's answer"},
	"api.server.scheduleSettlement": {Kind: Drops, Reason: "it queues the document's settlement once the request's transaction has committed " +
		"(docs.Service.ScheduleSettlement, scheduleSettleAfterLocked): that settlement runs on the timer goroutine of the document service's clock (AfterFunc) " +
		"independently of the request's answer, and followUpSettlement logs a failed one (retrySettle), so no refusal beneath it is the call's answer"},
	"docs.Service.scheduleSettleAfterLocked": {Kind: Drops, Reason: "it arms the room's settlement on a timer of the document service's clock " +
		"(s.clock.AfterFunc) and answers nothing: the settlement runs on that timer's goroutine independently of the request's answer, wherever a write or a " +
		"read (a fork's forkPoint) scheduled it, and followUpSettlement logs a failed one and arms it again (retrySettle), so no refusal beneath it is " +
		"the call's answer"},
	"api.drainingWriter.begin": {Kind: Holds, Reason: "the drain replaces an answer to a body past the route's limit (BodyLimit) with that limit's 413, " +
		"except a 401, which bodyBoundKeepsStatus preserves. For a caller that the capability route has authenticated, only the limited-token gate " +
		"answers 401 before body decoding; judgeBodyDrain asks that gate first and preserves the same status through bodyBoundKeepsStatus, then " +
		"holds the body to bodyBoundOf's same limit and refusal. An upload's step comes in a capability request held to a JSON body's limit, below an upload's"},
}

const noGoingMutationReason = "only serveGoingWrite installs goingMutationKey on its internal command-run request; a planned step stands for " +
	"the ordinary call with no such value, so goingMutation returns nil and this helper returns before any command mutation check or callback"

var siteStops = map[string]map[string]SiteStop{
	"api.lockPatchOwnersAndParent": {
		"PARENT_CONTENDED": {Count: 2, Reason: "a bounded retry whose target, the issue's parent or the issues above it, another writer moved at every attempt, which no read can judge"},
		"NOT_FOUND": {Count: 2, Code: "45fca9dfdd9d3c14", Reason: "its reads of the path's issue by its key, before the locks and under them " +
			"(lockChainRead or authorityLockChainRead), which the judge's issueProject, loadIssue or readStatusChange read first by the same key " +
			"and refused where missing; each statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign " +
			"key cascades into issues"},
	},
	"api.server.createDeployV2":   {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.planStatusChange": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.answerContendedClaim": {
		"CLAIM_CONTENDED": {Count: 1, Reason: "a bounded retry whose claim holder another writer moved at every attempt, which no read can judge"},
	},
	"api.server.recordResultWithFreshWords": {"CHECK_CONTENDED": {Count: 1, Reason: "a bounded retry whose check another writer reworded at every attempt, which no read can judge"}},
	"api.server.writeComment":               {"ROUTE_CHANGED": {Count: 1, Reason: "a bounded retry whose delivery route another writer moved at every attempt (resolveThenLock), which no read can judge"}, "": {Count: 21, Reason: unreadOriginsReason}},
	"api.server.writeIssueWithRank":         {"RANK_CONTENDED": {Count: 1, Reason: "a bounded retry whose board placement another writer moved at every attempt, which no read can judge"}},
	"api.server.writeIssueAttempt": {
		"ISSUE_CLOSE_BASIS_CHANGED": {Count: 1, Reason: "the close's recheck after its own transaction writes the links, repository or parent " +
			"(recheckCloseBasis): the judge refuses first, through startCloseCheckRead, a close whose preview of those writes against the stored " +
			"heads moves the basis, and a basis the preview leaves in place is the one the writes leave, so only another writer's change between " +
			"the call's reads makes it refuse, which no read can judge"},
	},
	"api.writeReasoningNodes": {
		"NODE_GONE": {Count: 1, Reason: "the store's write finds the document a lens stands on removed while the write waited for the issue's owner lock (graphstore.NoDocumentRowError), another writer's change, which no read can judge"},
	},
	"api.server.syncProjectSources": {
		"SOURCE_NOT_FOUND": {Count: 1, Reason: "the import's own listing of the project's sources, which the sync reaches only after projectSourcesRefusal read them: only another writer's removal of every source in between makes it refuse, which no read can judge"},
	},
	"api.writeExternalLinks": {
		"EXTERNAL_LINK_TAKEN": {Count: 1, Reason: "the unique index's own branch, the answer to a race after refuseTakenExternalLinks read the links' owners in the write's read phase"},
	},
	"api.server.createProjectFrom": {
		"":               {Count: 1, Reason: unreadOriginsReason},
		"PROJECT_EXISTS": {Count: 2, Reason: "each unique index's own branch, the answer to a race after heldProjectKeyRefusal read both rows the indexes guard in the write's transaction"},
	},
	"api.markStatusChangeFinished":   {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.resumedStatusChange": {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.replayedUploadV1": {"NOT_FOUND": {Count: 1, Reason: "the keyed layer's replay of an /api/v1 upload whose Idempotency-Key a committed " +
		"upload holds, which reads the version that upload stored (uploadRecovery): the layer judges the request's Idempotency-Key, which no step sends"}},
	"api.server.readIssueCreate": {
		"access.CredentialCovers": {Count: 1, Reason: "the read of the body-named project, a target readStepTargets judges, which answers at-call TARGET_NOT_READABLE where it is missing or unreadable"},
	},
	"api.server.createIssueFrom": {
		"":                      {Count: 16, Reason: unreadOriginsReason},
		"ROLE_HOLDER_FORBIDDEN": {Count: 1, Reason: "the refusal of an outage create (outage set) whose caller is not the project's proven daemon: only the outage route sets one, and POST /api/v2/issues passes none, so no step meets it"},
	},
	"api.FindNodeUnderIssue": {
		"NOT_FOUND": {Count: 2, Reason: "the read of a lens's on or triggered_by, which judgeLensInvocation reads at the call's place and turns into errStepTargetUnreadable through missingNodeUnreadable, answering an address that decodes to no node, a missing node and one the caller may not see alike"},
	},
	"api.writeDesignGates": {
		"NOT_FOUND": {Count: 1, Code: "33305db593a346d4", Insert: "design_gate_publications", Upsert: true, Reason: "both forms of the statement its QueryRow builds INSERT one " +
			"VALUES tuple into design_gate_publications ON CONFLICT (issue) DO UPDATE with no WHERE, RETURNING, which returns the inserted row or the one " +
			"it updated: a VALUES tuple answers one row whatever a request gives, and no tuple at all is a syntax error, not pgx.ErrNoRows; the WITH's " +
			"inserts into design_gates and design_gate_changes add no row to its RETURNING, and design_gate_publications has no trigger, rule or row " +
			"security that drops the row"},
	},
	"api.server.resolvePathValue":     {"": {Count: 1, Reason: targetReason}},
	"api.server.requireIssueV2":       {"ISSUE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskV2":         {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.askV2ByID":            {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentV2":     {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageV2":     {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadMessageV2": {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadCommentV2": {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadAskV2":     {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadResultV2":  {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.readRetractedResult":         {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.loadArtifactRowByIDWith":     {"ARTIFACT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.loadProject":          {"PROJECT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.callerReads":          {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentReads":  {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageReads":  {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskReads":      {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.hiddenRowRefusal": {
		"PROJECT_SCOPE":         {Count: 1, Reason: hiddenScopeReason},
		"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: hiddenScopeReason},
	},
	"api.server.readsDocumentProjectOf": {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.projectNamedPeople": {"api.viewerReads": {Count: 1, Reason: "its one call of viewerReads refuses nothing: where the viewer does not read the " +
		"project it reads the people of no project instead (project = \"\"), whom projectNamedPeopleSQL names as the viewer's own person alone, the " +
		"answer it gives for a project no row holds; it answers no refusal of its own"}},
	"api.v2Decoder.readJSONBytes": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated text answer's body that is no JSON text: " +
		"a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps), which judgeStep reads without a content type"}},
	"api.readDelegatedV1Body": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated /api/v1 text answer's body that is no JSON text, " +
		"and no step is a /api/v1 route's: the census covers the going catalogue's /api/v2 bindings and the non-GET /api/v2 rows with a CLI binding alone " +
		"(checker.rows), and a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps)"}},
	"api.writeRecipientWriter.writeJSON": {"": {Count: 1, Reason: answerEncodingReason}},
	"api.server.writeUnrecordedImport": {"": {Count: 1, Reason: "the end of an architecture import its request's cancel cut short, context.Canceled " +
		"itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its client where the client left " +
		"(accesslog.ClosedByClient)"}},
	"api.server.answerIssueWrite":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.answerMessageDelivery":            {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.applyEdits":                       {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.changeIssueStatusFrom":            {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.claimCycle":                       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.commentActionAs":                  {"": {Count: 22, Reason: unreadOriginsReason}},
	"api.server.deleteCommentAs":                  {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.deleteMessageAs":                  {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.editCommentAs":                    {"": {Count: 7, Reason: unreadOriginsReason}},
	"api.server.editMessageAs":                    {"": {Count: 6, Reason: unreadOriginsReason}},
	"api.server.handAskOn":                        {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.invokeLensFrom":                   {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.lockedCommentForCorrection":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.lockedMessageForCorrection":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.openArtifactWrite":                {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.openAsk":                          {"": {Count: 14, Reason: unreadOriginsReason}},
	"api.server.postIssueMessage":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.putAskStateV2":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.readResultRequest":                {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.recordAnswer":                     {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordCheckResultFrom":            {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordDecline":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordHandoffInput":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordPlanReview":                 {"": {Count: 4, Reason: unreadOriginsReason}},
	"api.server.recordResolution":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.removeArtifact":                   {"": {Count: 11, Reason: unreadOriginsReason}},
	"api.server.reopenCommentAs":                  {"": {Count: 7, Reason: unreadOriginsReason}},
	"api.server.requestApproval":                  {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.respondWithExistingExternalIssue": {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.retractCheckResultAs": {
		"":                 {Count: 3, Reason: unreadOriginsReason},
		"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason},
	},
	"api.server.rewordAsk": {
		"": {Count: 6, Reason: unreadOriginsReason},
		"ASK_ID_INPUT": {Count: 1, Reason: "on PATCH /api/v2/asks/{id} the read check before it (requireReadAskV2's readSightRow) answers an " +
			"id that is no uuid as an id no ask has, so this 400 is never that route's answer; judgeStep answers such an id TARGET_NOT_READABLE (heldV2)"},
	},
	"api.server.sendAgentMessage":          {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.storeArtifact":             {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.syncArchitectureV2":        {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.writeAskFollower":          {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.statusChangeRun.answer":           {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.writtenAskV2.writeUnchanged":      {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.writtenAskV2.write":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.editAskV2":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.requestArtifactApprovalV2": {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.createArtifactAskV2":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.createIssueAskV2":          {"": {Count: 1, Reason: unreadOriginsReason}},
	"the function literal #1 in api.queueDeletedPostSettlement": {"DELETE_CONTENDED": {Count: 1, Code: "1532f9316f2d62f1",
		Reason: "the settle's Query callback refuses a send another writer moved while the delete was written, which no read can judge"}},
	"the function literal #3 in api.server.commentActionAs": {"ALREADY_ACTIONED": {Count: 1, Code: "438fcd34576d9f86", Reason: "the update's Exec callback " +
		"answers a race over its affected-row count; the inline check of a decided suggestion before it is the stored-row rule"}},
	"the function literal #1 in api.server.refreshResultPin": {
		"UNKNOWN_CHECK": {Count: 1, Code: "620dd1308d141372", Reason: "the pinned retry reads " +
			"the check's document again by the id resolveCheck found it under: on this route refreshResultPin runs only where the write found the check's " +
			"index or newest version moved since that read (errStaleResolution, or CHECK_CONTENDED at every attempt, recordResultWithFreshWords), and the " +
			"read finds no row only where the document was removed since (removeArtifact's delete from artifacts), so only another writer's change between " +
			"the write's reads decides it, which no read can judge"},
		"NOT_FOUND": {Count: 1, Code: "620dd1308d141372", Reason: "the read of the same document by the id resolveCheck found, with only left " +
			"joins beyond the issue and project its foreign keys keep: no row means another writer removed the document between the reads. The " +
			"literal answers that pgx.ErrNoRows as UNKNOWN_CHECK before returning any read error; its later reuse of err for resolveCheckPin " +
			"does not let the earlier scan's pgx.ErrNoRows reach a writer"},
	},
	"the function literal #1 in api.server.recordResultWithFreshWords": {"UNKNOWN_CHECK": {Count: 1, Code: "6131ea923d430dfa", Reason: "the unpinned " +
		"retry resolves the check again only on resolveThenLock's later attempts (resolved answers the check resolveCheck found on the first), which " +
		"run only where the write found under the owner locks that the check's index moved since that read (lockedCheckBasis, errStaleResolution); it " +
		"refuses where the check's block has left the index (indexedCheckBlock answers version 0) and no approved Verification version holds it, which " +
		"only another writer's change between the write's reads decides, which no read can judge"}},
	"the function literal #1 in api.queueRequestKeyRecovery": {"KEY_IN_FLIGHT": {Count: 1, Code: "74946726e456cafe", Reason: keyedReason}},
	"the function literal #1 in api.queueStatusChangeStep":   {"KEY_IN_FLIGHT": {Count: 1, Code: "58b20f7355b446ad", Reason: keyedReason}},
	"the function literal #1 in api.markRequestKeyCommitted": {"KEY_IN_FLIGHT": {Count: 1, Code: "34e99e6cef442360", Reason: "the commit hook refuses a " +
		"request whose Idempotency-Key another attempt took over while it ran (errRequestKeyTakenOver), which only that concurrent writer decides, and the " +
		"hook runs only as a write's transaction commits, which the check's rolled-back transaction never does"}},
	"the function literal #1 in api.server.refuseUploadToAClosedIssue": {
		"ISSUE_NOT_FOUND": {Count: 1, Code: "dcb63dd5be2a4af7", Reason: "the upload gate's not-found of its issue is the target's answer, which judgeStep " +
			"answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
		"NOT_FOUND": {Count: 1, Code: "dcb63dd5be2a4af7", Reason: "the upload gate's not-found of its issue on /api/v1, pgx.ErrNoRows, is the target's " +
			"answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
	},
	"the function literal #1 in api.server.gateApproveOnlyAskAnswer": {
		"NOT_FOUND": {Count: 1, Code: "9b9b84c9a6da7b2c", Reason: "an approve-only credential's ask it may not read is answered on /api/v1 as a missing " +
			"one, pgx.ErrNoRows (hiddenRowRefusal): readStepTargets reads the ask through the same readSightRow and answers at-call TARGET_NOT_READABLE " +
			"where it is missing or unreadable"},
		"ASK_NOT_FOUND": {Count: 1, Code: "9b9b84c9a6da7b2c", Reason: "an approve-only token's answer for an ask its credential may not read is what an " +
			"id no ask has (askNotFoundV2); readStepTargets reads the ask through the same readSightRow and answers at-call TARGET_NOT_READABLE where it " +
			"is missing or unreadable"},
	},
	"the function literal #1 in api.server.readV2Body":   {"": {Count: 1, Code: "2ab4e288b41c0ff6", Reason: unreadOriginsReason}},
	"the function literal #1 in api.server.readV2Upload": {"": {Count: 1, Code: "222a9c141d617c30", Reason: unreadOriginsReason}},
}

const unreadOriginsReason = "each of these refusals is an origin the census cannot read that the function hands a writer, held by its origin pin " +
	"(Census.Held's unread lines) under its kind, whose reason Census.Origins gives: why an origin of the kind carries no error a writer maps, or the " +
	"refusal the judge reaches for it"

const targetReason = "the resolution of a path target, which judgeStep reads through the same core and answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"

const hiddenScopeReason = "a credential that names a project is answered for a row it may not read what it is answered for an id no row has, " +
	"the project-scope layer's refusal (outsideScopeRefusal), which that layer (projectScopeRefusal) gives first on every route that sets " +
	"HidesRow, and which judgeStep judges by the same check"

var unreadOrigins = map[string]string{
	"built encoding/json.UnmarshalTypeError": githubappReason,
	"built github.com/sjawhar/envoy/internal/dispatch/docs.UndecodableAskError": "an ask value that did not decode (ScanAsk, api's scanAskRead), " +
		"wrapping encoding/json's error of a model type, model.DecodeAnchor's or asks.ReadNodeAnswer's (asks.ErrNodeAnswerUnreadable over json and " +
		"time errors): model imports only oauthwire, contracts, blockwire, text and fold, and its UnmarshalJSON methods answer json's errors or fmt.Errorf " +
		"texts, so writeHandlerError maps none of them",
	"built github.com/sjawhar/envoy/internal/dispatch/envoy.callWindowError": envoyReason,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.KeptBlocksDoNotFitError": "pmdoc.ErrKeptBlocksDoNotFit beside keptBreak's ErrSchema " +
		"refusal or Validate's (ErrSchema refusals, unknownElementError and a time.ParseError under ErrSchema): " + pmdocMapped,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.MoveDoesNotFitError": "a move's rule break, whose Unwrap is pmdoc.ErrSchema alone and " +
		"whose embedded RuleBreak and OuterBlock are data: " + pmdocMapped,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.nestingError": "a nestingError, whose Unwrap is pmdoc.ErrSchema alone and whose fields " +
		"are data: " + pmdocMapped,
	"built net/url.Error":   githubappReason,
	"built time.ParseError": githubappReason,
	"call context.Context.Err": "context.Canceled or context.DeadlineExceeded: no context of the standard library answers another, nor does the " +
		"one context type of the module with an Err of its own, clocktest's deadlineContext, a test package no production package imports, and " +
		"writeHandlerError maps neither",
	"call crypto/rsa.SignPKCS1v15": "crypto/rsa's own errors of a signature by the private key githubappjwt's keySigner holds, a function of the " +
		"standard library that runs no code of the module, which writeHandlerError maps none of",
	"call encoding/json.Decoder.Decode": "a json.Decoder over a bytes.Reader or a strings.Reader (replaceFieldsRefusal, interactionFrames), which " +
		"answer no error but io.EOF, into api's jsonMember, whose UnmarshalJSON answers nil, or model.GraphFrame, which has none: encoding/json's " +
		"own errors, which writeHandlerError maps none of",
	"call encoding/json.Unmarshal": "encoding/json's own errors and what an UnmarshalJSON method of the destination's types returns: the module's " +
		"return encoding/json's errors or fmt.Errorf texts with no %w, so writeHandlerError maps none of them",
	"call encoding/json/jsontext.Decoder.ReadToken": jsontextReason,
	"call encoding/json/jsontext.Decoder.SkipValue": jsontextReason,
	"call encoding/json.Marshal": "json.Marshal's own errors (an unsupported type or value, a RawMessage that is no JSON) and, wrapped in a " +
		"MarshalerError, what a MarshalJSON method of the value's types returns: the module's return encoding/json's errors, errors.New and fmt.Errorf " +
		"texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so writeHandlerError maps none of them",
	"call encoding/json/v2.Marshal": "json/v2's own errors of graphstore's, schemanodes' and prioritystore's attribute structs (encodeAttributes), " +
		"whose fields are strings, numbers, bools, string lists, pmdoc's string types and BlockAttributeSchema's values read from JSON, none of a " +
		"type with a marshal method, which writeHandlerError maps none of",
	"call encoding/json/v2.Unmarshal": "json/v2's own errors of a byte slice read into graphstore's, schemanodes' and prioritystore's attribute " +
		"structs (decodeAttributes), none of whose fields has an unmarshal method, which writeHandlerError maps none of",
	"call github.com/google/go-github/v93/github.Client.Do":         githubappReason,
	"call github.com/google/go-github/v93/github.Client.NewRequest": githubappReason,
	"call github.com/jackc/pgx/v5.Rows.Scan": "the Scan of a row of a Query (refs.loadReasoningNodes and api.scanCommentSideTables), which answers " +
		"pgx's own scan and decode errors and never pgx.ErrNoRows, into destinations of built-in types, model fields with no Scan method, " +
		"and pgtype.Bool, whose Scan returns only its own conversion error: " +
		"writeHandlerError maps none of them",
	"call github.com/jackc/pgx/v5/pgxpool.NewWithConfig": "pgxpool's refusal of its config, puddle's errors.New of a MaxSize below one: it " +
		"connects nowhere, since its idle connections are made on a goroutine of its own, so it runs no connect hook of the module, and " +
		"writeHandlerError maps none of it",
	"call github.com/reearth/ygo/crdt.ApplyUpdateV1":            ygoApplyReason,
	"call github.com/reearth/ygo/crdt.CutUpdateV1":              ygoMergeReason,
	"call github.com/reearth/ygo/crdt.DiffUpdateV1":             ygoMergeReason,
	"call github.com/reearth/ygo/crdt.Doc.ApplyGuardedUpdateV1": ygoApplyReason,
	"call github.com/reearth/ygo/crdt.MergeUpdatesV1":           ygoMergeReason,
	"call github.com/reearth/ygo/persistence.VersionedPersistence.Load": "the error of the module's one implementation, docs.PgVersioned.Load, " +
		"whose fold refuses a history it cannot merge or decode with ErrDocumentUnloadable, made in mergedThrough or documentThrough, which the walk " +
		"runs beneath the call as it runs the interface's implementation, so the census counts that refusal there. Its holders hand it on so: " +
		"rebuildFork only under docs.ErrServiceUnavailable, which writeHandlerError answers 503 before any branch that reads the cause (only api's " +
		"own types and refs.ErrPrefixAmbiguous, which no docs error carries, come before it); coldFork as it stands only where it is a context's end " +
		"or ErrDocumentUnloadable, and otherwise under ErrServiceUnavailable; loadRoomHistory as it stands, to loadTree, which hands on a context's " +
		"end as it stands and any other error under ErrServiceUnavailable, and to the persistence adapter's LoadDoc, whose error ygo's Apply wraps " +
		"back to its callers (docTree, VerifyMark, captureLiveTextAndAuthors, warmLiveDocument), where it is ErrDocumentUnloadable or carries no " +
		"error a writer maps",
	"call github.com/reearth/ygo/provider/websocket.Server.Apply": "ygo's own errors of the inject (inject.go:306): ctx.Err's context errors, " +
		"ErrServerShutdown, ErrInvalidRoomName, ErrTooManyRooms, ErrNoChanges, ErrUpdateTooLarge, a merge error, and its wraps of a room load's " +
		"failure; package api imports no ygo package, so no writer tests for them, and the errors of the module's functions it runs and wraps " +
		"(its OnInject and OnLoadDocument fields, its persistence adapter's LoadDoc) are followed into those functions (program.ReadHook)",
	"call github.com/yuin/goldmark/ast.Walk": "the error of the walker ast.Walk runs, which it returns as it is: browserListSpacing's and " +
		"refuseBlocks's (blockRefusal's), ErrSchema-wrapped fmt.Errorf texts, ErrBlockHTML, itself ErrSchema-wrapped, and a wide table row " +
		"wrapped beside ErrSchema, whose type has no Unwrap or Is; CountTasksMarkdown's walker answers no error: " + pmdocMapped,
	"call internal/dispatch/api.committer.Commit": "the error of the Commit commitUnderBound runs on the transaction removeArtifact, its only " +
		"production caller, hands it: the pgx.Tx s.begin opened, pgx's own transaction or store's trackedTx or cutTx over it, of which only trackedTx " +
		"declares a Commit, running the request's before-commit steps, which the walk runs beneath the call as it runs the module's implementation, " +
		"so the census counts their refusals there, and then pgx's; what is left is pgx's and pgconn's commit errors and the context's end: a COMMIT " +
		"reads no row, so it never answers pgx.ErrNoRows, and writeHandlerError maps none of them to a refusal, only, through transactionTimeoutError, " +
		"to 503 TRANSACTION_TIMEOUT or TRANSACTION_OUTCOME_UNKNOWN",
	"call internal/dispatch/cichecks.Querier.Query": "the error of ReadHeads' one row-set Query, whose production callers hand it the store's " +
		"pool (ciAtHeadsOf, checkStatesSettler.compute and the result's requireEventCIAbsence or requireListenerCIAbsence) or the capability judge's " +
		"read-only transaction (requireStoredCIAbsence or requireListenerCIAbsence): pgx's and pgconn's errors, store.Pool's poolguard refusal and cutTx's asof.Bind error, " +
		"none of which writeHandlerError maps to a refusal. A Query answers no pgx.ErrNoRows for an empty set. If judgeStep replaces the " +
		"transaction with unreadTargetQueryer, its errStepTargetUnreadable is answered TARGET_NOT_READABLE by judgeStep, not by a writer",
	"call internal/dispatch/delivery.dbWriter.Exec": "the error of RequestCIWholeReads' UPDATE on the pool or transaction its callers hand it: " +
		"pgx's and pgconn's errors and store.Pool's poolguard refusal, none of which writeHandlerError maps to a refusal. Exec reads no row, " +
		"so it never answers pgx.ErrNoRows. No judge reaches the UPDATE: the close judges stop after startCloseCheckRead, before the checks' " +
		"outside reads and whole-read request",
	"call internal/dispatch/graphstore.attributeShape.decode": "the error of the one implementation of the unexported interface, " +
		"attributeShapeOf.decode, decodeAttributes's: its fmt.Errorf text, refuseNullAttributes's (jsontextReason's errors and a fmt.Errorf text) " +
		"and json/v2.Unmarshal's of a byte slice, none of which writeHandlerError maps",
	"call internal/dispatch/refs.Execer.Exec": "the error of an Exec on the transaction the removal route hands refs.ForgetDocument: pgx's and " +
		"pgconn's, and, of the module's implementations, store.Pool's poolguard refusal and cutTx's asof.Bind error; an Exec reads no row, so " +
		"it never answers pgx.ErrNoRows, and writeHandlerError maps none of them",
	"call internal/dispatch/store.OwnerLocker.Query": "the error of a Query on the locker lockOwnersAt is handed: pgx's and pgconn's, and, of the " +
		"module's implementations, store.Pool's poolguard refusal, cutTx's asof.Bind error and closureBudget's errClosureBudgetSpent; a Query " +
		"reads no row, so it never answers pgx.ErrNoRows, and writeHandlerError maps none of them",
	"call io.ReadAll": "the os or io error of reading an upload's spooled file part, which multipart.FileHeader.Open opened (readUpload), " +
		"which writeHandlerError maps none of",
	"call mime/multipart.FileHeader.Open": "the os error of opening an upload's spooled file part (readUpload), which writeHandlerError maps none of",
	"call mime/multipart.Reader.ReadForm": "the error of reading a multipart body, which readUpload hands on only where it holds an *fs.PathError, " +
		"the os error of its spool file, and otherwise answers as limit.TooLarge, CAP_EXCEEDED or an INVALID_BODY text that formats it with %v",
	"call net/http.Client.Do": "net/http's error of envoy's listener call (roundTrip), over a clone of Go's own transport (listenerTransport; nothing " +
		"outside tests calls WithHTTPClient): the standard library's net, tls, x509 and context errors, which writeHandlerError maps none of (a " +
		"context's end answers 500)",
	"call net/http.Request.MultipartReader": "net/http's refusal of a body that is no multipart body (ErrNotMultipart, ErrMissingBoundary), " +
		"which readUpload formats with %v into its INVALID_BODY refusal and writeHandlerError maps none of",
	"field docs.askedRead.err": "the error of the read askedFrom's callers, askedText and askedTexts, run themselves before they call it: " +
		"storedText's (ask_text.go:207), coldRead's (:128) or coldReadAt's (:166): " + countedWhereMade,
	"field docs.batchTree.err": "pmdoc.ValidateDocument's refusal of the batch's tree, ErrSchema refusals and unknownElementError: " + pmdocMapped,
	"field docs.coldFold.treeErr": "written only by foldLoaded (read_cache.go:456), with documentSchemaError of pmdoc.ReadUnshared's refusal, " +
		"both of which coldReadAt's flight runs (foldDocument): " + countedWhereMade,
	"field docs.residentReadFlight.err": "the leading reader's own error, residentRead's named result, which its defer writes as the flight " +
		"ends: validOwnedTree's documentSchemaError of the snapshot's read or validation, the one error that path returns: " + countedWhereMade,
	"field docs.renderedDocument.tokenErr": "written only by assembleRenderedBlocks (mutation.go:2095) with documentTokens' documentErr " +
		"(edits.go:1006), pmdoc.ValidDocument.TokenJSON's error: the token encoder's json.Marshal errors, which have their own reason, and " +
		"its ErrSchema-wrapped texts: " + pmdocMapped,
	"field docs.roomState.failed": "a failed room's cause, which its readers hand on only beside docs.ErrServiceUnavailable (failureLocked's " +
		"errRoomFailed, awaitRoomRecovery's %w): writeHandlerError answers it 503 DOC_SERVICE_UNAVAILABLE whatever failed the room, since " +
		"documentErrorCode tests ErrServiceUnavailable first and only api's own types and refs.ErrPrefixAmbiguous, which api alone resolves, " +
		"come before it",
	"field docs.textRefusalError.error": "the error of parseWrittenReplacing or renderTreeWithLayout, which ReplaceText's literal calls itself " +
		"and wraps as it stands (mutation.go:1174, :1204): " + countedWhereMade,
	"field docs.treeTokens.blocksErr": "nodeToken's error, pmdoc.EncodeTokenJSON's: Validate's ErrSchema refusals and the token encoder's " +
		"json.Marshal errors, of which pmdoc's are no error a writer maps and json.Marshal's have their own reason",
	"field envoy.googleMint.err":                                   envoyReason,
	"field githubapp.restAnswer.limited *githubapp.RateLimitError": githubappReason,
	"field githubapp.restCall.readErr":                             githubappReason,
	"field githubapp.restReadError.error":                          githubappReason,
	"field pmdoc.BlockReadBack.Read": "written only by pmdoc.ReadBackBlock, with readBlockAlone's refusal, which each holder runs itself: " +
		"docs' blockReadBacks.read through blockReadBacks.of, which calls ReadBackBlock, and pmdoc's refusedAlone: " + countedWhereMade,
	"field pmdoc.BlockReadBack.Shape": "written only by pmdoc.ReadBackBlock, with readBlockAlone's refusal or readsBackAs's ErrSchema text, " +
		"which its one holder, docs' blockReadBacks.shape, runs itself through blockReadBacks.of, which calls ReadBackBlock: " + countedWhereMade,
	"field pmdoc.MarkWriter.err": "the one value Mark gives it, yTextRanges's error: ErrSchema-wrapped fmt.Errorf texts of its own, of " +
		"yFragmentLocations, treeDepthError and yTextDeltaInTransaction: " + pmdocMapped,
	"field pmdoc.QuoteFinder.err": "the finder's document's Validate refusal, the one value prepare gives it: " + pmdocMapped,
	"field pmdoc.renderer.err":    "the renderer's ErrSchema refusals, its own and renderTypedAttributes's: " + pmdocMapped,
	"field singleflight.Result.Err": "the error of the function DoChan runs. In docs.Service.coldReadAt it is foldDocument's, which coldReadAt " +
		"hands on as it stands only where it is ErrDocumentUnloadable, made in the fold its flight runs (LoadDocument): " + countedWhereMade +
		"; it hands on any other only under ErrServiceUnavailable (503). In githubapp.ttlCache.get it is the fetch's: " + githubappReason,
	"field url.Error.Err": "the error net/http wraps in a *url.Error, which redact.printedCause hands back alone: redact's callers are envoy's " +
		"listener client (a clone of Go's transport), embed's and rerank's Azure clients (http.DefaultClient, as nothing outside tests sets their " +
		"HTTPClient, whose redirect refusal http.ErrUseLastResponse answers the response) and brokertokens' Probe (a clone of Go's transport whose " +
		"Proxy answers errNoGrant, called by cmd/dispatch's merge bot and merge-window label writer): standard library errors and errNoGrant, which writeHandlerError maps none of",
	"local err": "markdownReader.parse's table-padding refusal, a type assertion of the parser context's tablePaddingErrorKey, which only " +
		"recordTablePadding sets, with WriteBudget.add's fmt.Errorf of ErrTablePadding, itself ErrSchema-wrapped: " + pmdocMapped,
	"local reason": "the reason askReadability hands refuseBrokenAsks's literal, which it wraps in docs.ErrInvalidAskBlock: a fmt.Errorf text " +
		"with no %w, askReadability's own (a duplicate id), parseAskBlock's, pmdoc.AskContentError's or askWordingTooLong's, none of which " +
		"writeHandlerError maps, so documentErrorCode's earlier tests find nothing in it",
	"local refused pmdoc.nestingError": "nestingRefusal's type assertion of the parser context's nestingRefusalKey to a nestingError, " +
		"whose Unwrap is pmdoc.ErrSchema alone and whose fields are data: " + pmdocMapped,
	"parameter a function literal captures": "the error graphstore.queueRefusal's build literal answers once store.WriteBatch.Send reaches the " +
		"statement it queued: QueueWrite, QueueNodes and QueueCaused, its only callers, hand it only the refusal of checkBaseValues, checkHeldValues " +
		"or planPointerCheck, which they make themselves as the write is queued, so the census counts each where that entry is called, or a route " +
		"stop of that entry holds it with its reason; the origin pins hold the holders this names alone",
	"row scanned into destinations its call does not give inert": "the Scan of the one version row versions.Version or versions.Newest reads, " +
		"through scanStored, into that row's columns and the destinations Newest's caller adds (an *int and an int64), of which the module " +
		"declares no Scan method: pgx's own scan and decode errors, and SQLSTATE XX001 wrapped in versions.ErrCorruptVersion, which " +
		"writeHandlerError maps none of; pgx.ErrNoRows, a version no row holds, the origin pins hold under the stop of each holder, whose " +
		"reason gives why the version it reads stands (docs.Service.ClosedIssueVersions)",
	"row the census cannot follow": "the Scan of a pgx.Rows of a Query, or of the pgx.CollectableRow pgx.CollectRows hands its callback, that each " +
		"holder passes as the row: it answers pgx's own scan and decode errors and never pgx.ErrNoRows, into destinations of built-in and model " +
		"types, of which the module declares no Scan method",
	"var context.Canceled": "context.Canceled itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its " +
		"client where the client left (accesslog.ClosedByClient)",
	"var github.com/reearth/ygo/provider/websocket.ErrInjectRefused": ygoSentinelReason,
	"var github.com/reearth/ygo/provider/websocket.ErrNoChanges":     ygoSentinelReason,
}

const envoyReason = "an error of package envoy, which wraps only its own errors and those of the packages it imports (fileerr, clock, contracts, " +
	"googleidentity, nettimeout, redact, listenerwire, roleholder) and of the standard library: of all of them a writer maps only envoy.RefillingError " +
	"and envoy.ErrUnavailable, which writeEnvoyError answers 503 (ENVOY_REFILLING, ENVOY_UNAVAILABLE), no refusal"

const countedWhereMade = "each refusal it can carry is made in a function the walk runs there, where the census counts it as a rule " +
	"the route's judge must reach; the origin pins hold the holders this names alone"

const githubappReason = "an error of githubapp's REST and token calls: go-github's, net/http's and encoding/json's errors and githubapp's own types " +
	"over them (RateLimitError, ResponseTooLargeError, ResponseReadError, restReadError, noAnswerError, shownError, and ShownErr's copies of " +
	"url.Error, time.ParseError and json.UnmarshalTypeError), while the rate-limit store's errors never leave the package (heldLimit, " +
	"recordRESTLimit and recordGraphQLLimit log them): writeHandlerError and the forwarding writers map no type or sentinel of any of them"

const pmdocMapped = "pmdoc imports no package whose errors a writer maps, and of its own a writer maps only ErrTargetNotFound, " +
	"ErrTargetSpansBlocks, ErrTableWidth, ErrTargetAmbiguous, ErrBlockPointer and ErrTooManyElements, none of which this error carries"

const ygoApplyReason = "ygo's own error of decoding and integrating the update, or, on a document docs gives an apply check " +
	"(installPageUpdateCheck, restoreGuardedScratch), the crdt.RefusedItemsError of insertedMembershipCheck, whose cause names pmdoc's schema " +
	"refusals alone: that check is the one callback of the module whose error ygo returns from an apply, and writeHandlerError maps none of these"

const ygoMergeReason = "ygo's own error of decoding the updates it is handed, from a function that runs no code of the module, which " +
	"writeHandlerError maps none of"

const ygoSentinelReason = "ygo's errors.New sentinel itself, which no code of the module assigns and no writer tests for"

const jsontextReason = "the error of a jsontext.Decoder graphstore reads attributes with, which reads a byte slice alone (refuseNullAttributes " +
	"decodes a bytes.Buffer of the attributes, and walkAttributeNulls reads the decoder its callers, refuseNullAttributes and itself, hand it): " +
	"jsontext's own syntactic errors and io.ErrUnexpectedEOF, since a bytes.Buffer answers no error but io.EOF and the decoder runs no code of " +
	"the module, none of which writeHandlerError maps"

var rowIndependent = map[string]string{
	"api.requireUUIDPath":             "it refuses a path id that is no UUID, the request's shape",
	"api.parseAskID":                  "it parses the path's ask id, the request's shape",
	"api.missingCommentV2":            "it builds the missing-comment refusal from the supplied path id and reads no row",
	"api.missingMessageV2":            "it builds the missing-message refusal from the supplied path id and reads no row",
	"api.askNotFoundV2":               "it builds the missing-ask refusal from the supplied path id and reads no row",
	"api.missingResultV2":             "it builds the missing-result refusal from the supplied path id and reads no row",
	"api.retractedResultMissing":      "it builds the missing-result refusal from constants and reads no row",
	"api.decodeJSON":                  "it decodes the request's body, the request's shape",
	"api.server.decodeOptionalJSON":   "it decodes the request's body where it has one, the request's shape",
	"api.v2Body":                      "it answers the body the body layer decoded for the route, the request's shape",
	"api.v2BodyArm":                   "it answers the arm of the body the body layer decoded for the route, the request's shape",
	"pmdoc.LineFeeds":                 "it rewrites a text of the request's body with line feeds alone, the request's shape",
	"api.readBodyParties":             "it reads references already parsed from the request's body into the supplied parties and deduplication map, the request's shape",
	"text.ExtractAt":                  "it parses references and their offsets from the supplied text against configured origins, the request's shape",
	"pmdoc.ReadBodyReferences":        "it parses references from the supplied markdown and excludes reference-image alt text against configured origins, the request's shape",
	"api.retractionReasonRefusal":     "it refuses a retraction reason by its text, the request's shape",
	"api.retractionReason":            "it rewrites the body's retraction reason with line feeds alone, trimmed, the request's shape",
	"api.messageBody":                 "it refuses a blank or an over-bound message body by its text, the request's shape",
	"api.rewordInputRefusal":          "it refuses an ask edit that names no field, the request's shape",
	"api.personPodRequest":            "it reads whether the request's credential is a person's pod's token, the caller's class",
	"api.actsAsPerson":                "it reads the supplied person-scope and person-pod flags, the caller's class and scopes",
	"api.askCloserActsAsPerson":       "it reads the supplied actor's kind and person-scope and person-pod flags, the caller's class and scopes",
	"api.personPodDecisionRefusal":    "it refuses a person's pod's token a person's own decision, the caller's class",
	"api.server.callerHoldsScope":     "it reads whether the request's credential holds a scope, the caller's scopes",
	"api.validateAskQuestion":         "it refuses a blank ask question by the body's text, the request's shape",
	"api.validateAskOptions":          "it refuses too many, blank or repeated option labels by the body's text, the request's shape",
	"api.normalizeAskUrgency":         "it refuses an urgency the body names that is none of low, med, high and blocking, the request's shape",
	"api.server.actSessionFromBody":   "it refuses a body's actor session that differs from the session the credential acts for (actSessionOf), the caller's class",
	"api.askedOfRefusal":              "it refuses an empty asked_of by the body's text, the request's shape",
	"api.handOnMissingV1":             "it reads only the people table, for the person the body names, and the caller's sight; it is handed no ask, so it answers the same for every ask id",
	"api.askEventBodyRefusal":         "it refuses a text of the body over the event body's bound by its length, the request's shape",
	"api.answerPreconditions":         "it parses the body's expected_edited_at and expected_answer_at, the request's shape",
	"api.approveOnlyRequest":          "it reads whether the request's credential is approve-only, the caller's class",
	"api.answerPartiesOf":             "it reads the parties the answer's text names against the configured origins (pmdoc.ReadBodyReferences, readBodyParties), and none for an approve-only credential, the request's shape and the caller's class",
	"api.answerTextOf":                "it rewrites the body's answer text with line feeds alone and refuses one over the event body's bound (askEventBodyRefusal), the request's shape",
	"api.editAskInput.lineFed":        "it rewrites the body's question with line feeds alone and each option's label and description through askLineFed, the request's shape",
	"api.resolutionInput":             "it trims the body's resolution kind and rewrites its reason with line feeds alone, trimmed, the request's shape",
	"api.declineNote":                 "it rewrites the body's decline note with line feeds alone, trimmed, or \"\" where it names none, the request's shape",
	"api.answerTransition":            "it builds the transition's closures, which run inside the transition after its check, and runs nothing itself",
	"api.resolutionInputRefusal":      "it refuses a resolution kind or reason by the body's text, the request's shape",
	"api.editCommentRefusal":          "it refuses an empty or over-bound comment body, or blocks with no base_revision, by the body's text, the request's shape",
	"api.server.callerProject":        "it reads the one project the request's credential names (brokerCredentialActor), the caller's scopes",
	"api.server.requireAuthenticated": "it refuses a request with no credential, the caller's class",
	"api.server.requireActor":         "it resolves the writer from the request's credential and its body's actor, the caller's class",
	"api.server.correctionActor":      "it resolves the writer of a correction from the request's credential and its body's actor, the caller's class",
	"api.server.actingPerson":         "it resolves the person the request's credential acts for, the caller's class",
	"api.server.personWithAgent":      "it resolves the credential's person through actingPerson and checks the body's actor session through actSessionFromBody, the caller's class",
	"api.server.writeHandlerError": "it writes the error its caller hands it, and reads rows only in the functions Census.WriterReads names, each of " +
		"whose reads refuses nothing and only narrows what the handed error names (the census reports any other read of an error writer): a " +
		"refusal that depends on the row needs a read of the row, which the rule reports",
	"api.writeError":              "it writes the code and the text its caller hands it, constants at every call before a read check",
	"api.errorf":                  "it builds an apiError of the code and the text its caller hands it",
	"api.server.refuseKeyed":      "it writes the refusal its caller hands it, through the route's keyed refuse or as an authentication error",
	"api.server.writeKeyInFlight": "it refuses 409 KEY_IN_FLIGHT a request whose key a first request still holds, read off the key's own record",
	"api.heldRequestKey.answeredBeforeReadCheck": "the keyed layer's flag on a kept answer, true only where the answer was made before the route's read " +
		"check passed: a refusal by the request's shape or its caller's class and scopes, which read no row; the flag is read off the key's row, " +
		"not the route's",
	"api.server.replayAnswer under api.heldRequestKey.answeredBeforeReadCheck": "under the flag the kept answer is a refusal, whose stored success " +
		"is none, so replayAnswer reads no row (answerEndedByDelete answers at once) and writes the kept refusal again as it was",
}

const askStateRoute = "PUT /api/v2/asks/{id}/state"

const (
	askStateReasonHead = "this branch of putAskStateV2 calls "
	askStateReasonMid  = ", which hands " +
		"closeAsk the askTransition it builds; closeAsk passes it to closeAskTx and closeAskTx to transitionAskTx, which call its Apply, Payload " +
		"and After only on the transition they are handed, so the write of this branch runs none of the functions "
	askStateReasonTail = " stores in the " +
		"transition it builds, which the branch of "
	askStateReasonEnd = " runs and its judge is held to"
)

const (
	askStateAnswerCase  = "d9586422a317f48c"
	askStateResolveCase = "29809cb36e226d9b"
	askStateDeclineCase = "745ed4bc82867971"
	askStateAnswerTrans = "b8e3022eaeb9f596"
	askStateRecordAns   = "bac65c3ec80dc43d"
	askStateRecordRes   = "65a0761dfa8318da"
	askStateRecordDec   = "26a86c3fe7b03fed"
	askStateCloseAsk    = "a4286ec7a68d9e31"
	askStateCloseAskTx  = "64d6cad2626796dc"
	askStateTransition  = "beb2241828212ea3"
)

var bindingStops = map[BindingKey]BindingStop{
	{Route: askStateRoute, Judge: "api.server.judgeAskAnswer", Leaves: "api.server.recordResolution"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case answerAskStateInput": askStateAnswerCase,
			"api.answerTransition":                              askStateAnswerTrans,
			"api.server.recordAnswer":                           askStateRecordAns,
			"api.server.recordResolution":                       askStateRecordRes,
			"api.server.closeAsk":                               askStateCloseAsk,
			"api.server.closeAskTx":                             askStateCloseAskTx,
			"api.server.transitionAskTx":                        askStateTransition,
		},
		Reason: askStateReasonHead + "recordAnswer" + askStateReasonMid + "recordResolution" + askStateReasonTail + "api.server.judgeAskResolve" + askStateReasonEnd,
	},
	{Route: askStateRoute, Judge: "api.server.judgeAskAnswer", Leaves: "api.server.recordDecline"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case answerAskStateInput": askStateAnswerCase,
			"api.answerTransition":                              askStateAnswerTrans,
			"api.server.recordAnswer":                           askStateRecordAns,
			"api.server.recordDecline":                          askStateRecordDec,
			"api.server.closeAsk":                               askStateCloseAsk,
			"api.server.closeAskTx":                             askStateCloseAskTx,
			"api.server.transitionAskTx":                        askStateTransition,
		},
		Reason: askStateReasonHead + "recordAnswer" + askStateReasonMid + "recordDecline" + askStateReasonTail + "api.server.judgeAskDecline" + askStateReasonEnd,
	},
	{Route: askStateRoute, Judge: "api.server.judgeAskResolve", Leaves: "api.server.recordAnswer"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case resolveAskStateInput": askStateResolveCase,
			"api.server.recordResolution":                        askStateRecordRes,
			"api.server.recordAnswer":                            askStateRecordAns,
			"api.answerTransition":                               askStateAnswerTrans,
			"api.server.closeAsk":                                askStateCloseAsk,
			"api.server.closeAskTx":                              askStateCloseAskTx,
			"api.server.transitionAskTx":                         askStateTransition,
		},
		Reason: askStateReasonHead + "recordResolution" + askStateReasonMid + "recordAnswer" + askStateReasonTail + "api.server.judgeAskAnswer" + askStateReasonEnd,
	},
	{Route: askStateRoute, Judge: "api.server.judgeAskResolve", Leaves: "api.server.recordDecline"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case resolveAskStateInput": askStateResolveCase,
			"api.server.recordResolution":                        askStateRecordRes,
			"api.server.recordDecline":                           askStateRecordDec,
			"api.server.closeAsk":                                askStateCloseAsk,
			"api.server.closeAskTx":                              askStateCloseAskTx,
			"api.server.transitionAskTx":                         askStateTransition,
		},
		Reason: askStateReasonHead + "recordResolution" + askStateReasonMid + "recordDecline" + askStateReasonTail + "api.server.judgeAskDecline" + askStateReasonEnd,
	},
	{Route: askStateRoute, Judge: "api.server.judgeAskDecline", Leaves: "api.server.recordAnswer"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case declineAskStateInput": askStateDeclineCase,
			"api.server.recordDecline":                           askStateRecordDec,
			"api.server.recordAnswer":                            askStateRecordAns,
			"api.answerTransition":                               askStateAnswerTrans,
			"api.server.closeAsk":                                askStateCloseAsk,
			"api.server.closeAskTx":                              askStateCloseAskTx,
			"api.server.transitionAskTx":                         askStateTransition,
		},
		Reason: askStateReasonHead + "recordDecline" + askStateReasonMid + "recordAnswer" + askStateReasonTail + "api.server.judgeAskAnswer" + askStateReasonEnd,
	},
	{Route: askStateRoute, Judge: "api.server.judgeAskDecline", Leaves: "api.server.recordResolution"}: {
		Transition: "api.askTransition",
		Code: map[string]string{
			"api.server.putAskStateV2 case declineAskStateInput": askStateDeclineCase,
			"api.server.recordDecline":                           askStateRecordDec,
			"api.server.recordResolution":                        askStateRecordRes,
			"api.server.closeAsk":                                askStateCloseAsk,
			"api.server.closeAskTx":                              askStateCloseAskTx,
			"api.server.transitionAskTx":                         askStateTransition,
		},
		Reason: askStateReasonHead + "recordDecline" + askStateReasonMid + "recordResolution" + askStateReasonTail + "api.server.judgeAskResolve" + askStateReasonEnd,
	},
}

var writerReads = map[string]WriterRead{
	"api.server.visibleLostEdit": {Code: "bd8967e5c113ff10", Reason: "it refuses nothing, and what it reads only narrows the participants of the " +
		"*docs.ErrEditLost it is handed: where restrictedPersonViewer answers no restricted member (the request's viewer is open, or not read yet: " +
		"cachedViewerFrom) it reads nothing and answers the error as handed; for a restricted member, of an error that names participants, it " +
		"answers a copy with none, except that it reads the project of the edit's document (graphstore.ScopeOf) and, only where the viewer reads " +
		"that project (viewerReads), the people the viewer may name in it (projectNamedPeople, which takes the viewer), and keeps the participants " +
		"among them; where either read fails it logs the failure and keeps none. So a row it reads names no person of a project the viewer does " +
		"not read, and the 409 EDIT_LOST_TO_CONCURRENT_CHANGE stays the error's",
		Beneath: map[string]string{"graphstore.ScopeOf": "1fdea350875993aa", "api.projectNamedPeople": "7dad55056562ab5e"}},
	"api.server.projectStatusChangeKeys": {Code: "4b68dbe6ad26f47c", Reason: "it refuses nothing and returns nothing, and what it reads only " +
		"blanks keys: where viewerHidesRows answers false (the request's viewer sees every row, or is not read yet) it reads nothing and leaves the " +
		"issue and the entries it is handed as they are; otherwise it hands their parent and priority-from issue keys to projectIssueKeyFields, " +
		"which reads which of them the viewer may not see (hiddenIssueKeys, through seenIssueKeys' read of the keys the viewer sees) and blanks " +
		"those, and every key where that read fails. So a row it reads adds nothing to the answer, and the refusal writeStatusChangeRefusal " +
		"writes keeps the handed error's code",
		Beneath: map[string]string{"api.projectIssueKeyFields": "37b0a10e0d25782c", "api.hiddenIssueKeys": "98c47ef4d55d429f",
			"api.seenIssueKeys": "5b87a343d3f73b2e"}},
	"api.displayTreeReader.storedTrees": {Code: "9697c0556ba28460", Reason: "it reads only the stored display trees of the texts its caller " +
		"hands the reader, each by the text's own sum and mode at the current display parser version (texttrees.Table.ReadKeys of text_trees, " +
		"the cache of a text's rendering), and nothing for a reader that is primed or holds no server: the reader shapeBuilt makes " +
		"(builtDisplayTrees), which writeAmbiguousID's answer uses, holds none. A failed read is logged and the trees are built from the texts. " +
		"So it decides no refusal and adds to an answer only the rendering of texts the answer already holds",
		Beneath: map[string]string{"texttrees.Table.ReadKeys": "a4551d4a013e2b48"}},
	"api.writeRecipientWriter.writeJSON": {Code: "04952f15f2a5c9df", Reason: "the answer layer's writer of every write's JSON answer: WriteJSON " +
		"hands it the answer through jsonAnswerWriter, and its own WriteHeader hands it a 204. It reads rows only for a status from 200 to 299, " +
		"and hands any other status at once to WriteJSON on the writer it wraps, so it reads nothing for a refusal. For a success it reads only " +
		"where the answer is an object, the keyed layer keeps it or the request prefers recipients, and then only the recipients of the events " +
		"the request's own write committed (capture.finish, writeRecipients): through ResolveWriteDestinations (Census.DepsFields' entry), " +
		"recordedWriteRecipients (the deliveries of the write's own comment or message, the people of its thread who replied and see its " +
		"project, humanWriteRecipients, and the person an ask waits on where the ask is in that person's inbox, read as that person by " +
		"access.RecordedViewer) and, for a restricted member's person recipients, projectNamedPeople under that member's viewer " +
		"(namedPeopleFilter.names). The failure of any of these reads marks the recipients unknown (Known false) and refuses nothing, and the " +
		"error it hands writeHandlerError is json.Marshal's (Census.Sites' entry of it), no read's. So what it reads decides no refusal, is read " +
		"for no refusal a writer writes, and adds to a success answer only the recipients of the caller's own write",
		Beneath: map[string]string{"api.server.writeRecipients": "618112ca8faf22d7", "api.server.recordedWriteRecipients": "d0cff589539f8a3c",
			"api.server.humanWriteRecipients": "be984e806c061acd", "access.RecordedViewer": "64b0d89f84709b81",
			"api.namedPeopleFilter.names": "4a6cba88f385df09", "api.projectNamedPeople": "7dad55056562ab5e"}},
}

var judgeStepCalls = map[string]string{
	"(*" + apiPath + ".server).handlerRefusalOf": "the read of the status, the code and the words the call answers a refusal with: a refusal is the step's denial, or from 500 up the check's own failure",
	apiPath + ".deniedStep":                      "the verdict of a step a layer or the judge refuses",
	apiPath + ".inputRefusedStep":                "the verdict of a step whose body the decoder refuses",
	apiPath + ".unreadableTargetStep":            "the verdict of a step whose target is missing or one the caller cannot read",
	apiPath + ".atCallStep":                      "the verdict of a step that meets a rule the check cannot judge",
	apiPath + ".allowedStep":                     "the verdict of a step that no layer and not the judge refuses",
	"(" + apiPath + ".ruleStep).leftOutRefusal":  "the refusal where it rests on a body member the step's request leaves out, which makes it the step's at-call and not its denial",
	"errors.As":  "the read of the body member a refusal of the body names",
	"errors.Is":  "the read of the judge's answer that a target is missing or unreadable (errStepTargetUnreadable)",
	"fmt.Errorf": "the check's own failure, where a judge answers both a rule at call and an error",
}

var layerVerdicts = map[string]string{
	"api.layerJudgement.refusal": "the refusal the call answers at this layer, which judgeStep answers as the step's denial: the call stops there, " +
		"and meets no layer after it",
	"api.layerJudgement.inputRefusal": "the decoder's refusal of the call's body, which judgeStep answers at-call INPUT_REFUSED: the call stops at " +
		"the decoder, and meets no layer after it",
	"api.layerJudgement.unreadable": "a target the call answers as not found, or one the caller cannot read, which judgeStep answers at-call " +
		"TARGET_NOT_READABLE: the call answers it at this layer, and meets no layer after it",
	"api.layerJudgement.atCall": "a rule the layer applies that the check cannot judge, which judgeStep answers at-call: whether the call goes " +
		"past this layer is what the check cannot read, so it judges no layer after it",
}

const answerEncodingReason = "the error of json.Marshal of a 2xx answer's body: encoding/json's own (an unsupported type or value, a RawMessage that is " +
	"no JSON) and, wrapped in a MarshalerError, what a MarshalJSON method of the body's types returns; the module's return encoding/json's errors, " +
	"errors.New and fmt.Errorf texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so " +
	"writeHandlerError maps none of them and answers 500 INTERNAL"

const keyedReason = "the keyed layer's refusal of a request whose Idempotency-Key another request holds, which no step sends"

var oneRowStops = map[string]map[string]OneRowStop{
	"api.askWaitingOnPerson": {"f85f01576f0ad2bb": {Reason: "it selects from one row of its parameters (select $1, $2, $3) with only left joins, so it answers that row; " +
		"a person no join finds reads as null, which fails the Scan with its own error"}},
	"api.insertCheckResultRetraction": {"999103cd175770c2": {Reason: oneValuesRow, Insert: "check_result_retractions"}},
	"delivery.RecordDeploy":           {"364e5bca5f6fb913": {Reason: oneValuesRow, Insert: "deploys"}},
	"api.insertHandoff": {"3338a9160d273af9": {Insert: "handoffs", Reason: "it inserts the one row its SELECT answers and returns it: " +
		"coalesce(max(version), 0) + 1 over the issue's handoffs of the phase, an aggregate with no GROUP BY, HAVING, LIMIT or ON CONFLICT, " +
		"which answers one row over no rows too; no trigger or rule of handoffs drops a row"}},
	"api.replyThreadTarget": {"26caf98a43569420": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"api.server.createProjectFrom": {"33ef5d429938fe3a": {Reason: oneValuesRow, Insert: "projects"}},
	"api.server.writeNearCopyCheck": {"b598827efaad2a54": {Reason: "it reads, in the insert's transaction, the row whose id the insert just before it conflicted on: " +
		"that insert returns no row only where a row of the id exists and its update's WHERE refused, and no statement deletes a near_copy_checks row"}},
	"api.threadRootDelivery": {"f7325e21a1fb6fd1": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"api.readThreadFollowState": {"0000000000000000": {Reason: "it selects from (select 1) with only a left join on the primary key of comment_thread_follows, beside a scalar subselect, " +
		"so it answers that one row, a session with no place in the thread reading as null"}},
	"asks.PlanFollowAuthor":                   {"64547c5c638ba776": {Reason: "it selects from (select 1) with only a left join, so it answers that one row"}},
	"api.server.insertMessageDeliveryAttempt": {"1f99403242075852": {Reason: oneValuesRow, Insert: "message_deliveries"}},
	"docs.Service.admitConditionalEdit": {"9f887d903c9da826": {Reason: "its WITH only deletes, and its select over the queue is " +
		"coalesce(sum(queued), 0) with no GROUP BY, an aggregate, which answers one row over no rows too"}},
	"docs.readRoomQueryMembers": {"2e6c745f0f3b7df9": {Reason: roomMembersRow}},
	"graphstore.CommentScopeOf": {"8adbf49fe3e78e9f": {Reason: "it selects from (select 1) with only a left join, beside scalar subselects, " +
		"so it answers that one row, a missing comment or artifact reading as null"}},
	"graphstore.ScopeOf": {"aa6d7cac1d3eba27": {Reason: "it selects from (select 1) with only a left join, beside a scalar subselect, " +
		"so it answers that one row, a missing issue or artifact reading as null"}},
}

const oneValuesRow = "an INSERT ... RETURNING of one VALUES row with no ON CONFLICT inserts the row and returns it, or fails with its own error; " +
	"no trigger or rule of its table drops a row"

const roomMembersRow = "its select list is coalesce(array_agg(…), '{}') and a boolean that reads no column of its FROM, over " +
	"pg_stat_activity with no GROUP BY: an aggregate, which answers one row over no rows too"

var builtStops = map[string]map[string]string{
	"access.Resolve": {"1807440d847cf45a": "its FROM is one VALUES row, the credential, cross joined to a lateral select whose WITH reads one " +
		"viewer row from selects with no FROM, and whose select over viewer, left-joined to projects, groups by viewer's columns alone, so it " +
		"answers one row"},
	"api.heldV2": {"66c378a22f8b3b13": "each statement its callers hand it is select exists (…) with no FROM, which answers one row; an id " +
		"that is no uuid, or one ctx marks hidden (hidesID), is not read"},
	"access.RecordedViewer": {"64b0d89f84709b81": "its statement is access.Resolve's VisibleProjectsSQL: its FROM is one VALUES row cross " +
		"joined to a lateral select whose WITH reads one viewer row from selects with no FROM, and whose select over viewer, left-joined to " +
		"projects, groups by viewer's columns alone, so it answers one row"},
	"api.server.openAsk": {"fb2e75a262ba6ade": "its select has no FROM: gen_random_uuid(), now() and refs.IssueSpec's scalar subselect, " +
		"so it answers one row"},
	"api.deferredCarryViewer": {"056fb17abca92125": "carryContributorsSQL selects two array(…) subselects, the limited people among the carried " +
		"version's authors and the actors its copy carries, and the projects every one of them sees, with no FROM at its top, so it answers one " +
		"row; the read before it, of the carried version's authors in artifact_versions where the ledger has not queued that version " +
		"(docs.QueuedVersionAuthors), answers pgx.ErrNoRows as no authors (errors.Is), never as an error"},
	"docs.rewriteApprovalAsk": {"d9a7d9382561d274": "its select has no FROM: clock_timestamp() and refs.IssueSpec's scalar subselect, so it answers one row"},
	"events.ThreadLogins":     {"8eddf5fdcba7d22a": "its select list is coalesce(array_agg(…), '{}') with no GROUP BY, an aggregate, which answers one row"},
	"refs.IssueAncestors":     {"34fdcfe0a413e4e5": "its select has no FROM, only IssueAncestorsTerm's scalar subselect of the ancestors, so it answers one row"},
	"api.sameProjectAncestors": {"8f1694bac7b961ab": "its select has no FROM, only sameProjectAncestorsTerm's scalar subselect, " +
		"coalesce(array_agg(key order by depth), '{}') over the recursive WITH with no GROUP BY, an aggregate, so it answers one row"},
	"api.legionManagedStatusBy": {"3bffabb98f5a9bd5": "each statement its callers hand it, legionManagedStatusSQL and the claim's walk " +
		"(claimWalkStatement, which only a test makes another), selects exists (…) over a recursive WITH with no FROM at its top, which answers one row"},
	"api.readChildStatusScope": {"508075cab9d62b44": "its statement, childStatusScopeSQL, selects from root cross joined to a lateral holder read: " +
		"root's max(depth) and the holder's bool_or and array_agg have no GROUP BY, so each answers one row over no rows too and their cross join answers one row"},
}

var sameReadStops = map[string]map[string]SameReadStop{
	"api.server.loadAskAnchorArtifact": {"044113bb8165712b": {Earlier: map[string]string{"api.server.readAnchorArtifact": ""},
		Reason: "the judge's anchorDocument reads the anchor's artifact row first (readAnchorArtifact) and refuses a missing one, and this read selects " +
			"that row by the id the earlier read answered (where id = $1), which finds it"}},
	"api.server.ownerAddress": {"cca53657b73aa617": {Earlier: map[string]string{"api.loadArtifactRowByID": ""},
		Reason: "on the routes that run it the owner is the path's document, which documentOwnerFromRequest reads first by the same id " +
			"(loadArtifactRowByID) and refuses where missing, and this read selects that row by that id (where id = $1), which finds it"}},
	"api.messageThreadRoot":  {"87d596a0fee6f2b7": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.directThreadLogins": {"d9100d663cac250c": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.planMessageNode":    {"d3dbaf304b21a3d1": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.loadStoredSuggestion": {"bf55e690fdfac662": {Earlier: map[string]string{"api.server.correctedComment": "", "api.server.loadComment": ""},
		Reason: "it reads again, by its id, the path's comment, which the judge's correctedComment (loadComment) found, as readStepTargets did before it; " +
			"the statement filters on nothing beyond the id, no write of this server deletes a comment (a delete marks it), and no foreign key cascades " +
			"into comments"}},
	"api.server.putResultStateV2": {"48c26184cbb2b1ea": {Earlier: map[string]string{"api.readRetractedResult": ""},
		Reason: "it reads back, by its id, the result the judge's readRetractedResult found, as readStepTargets did before it; only a concurrent removal " +
			"of the check's Verification artifact (artifact_removal.go), cascading through check_results.check_artifact_id (on delete cascade), deletes the " +
			"row between the retraction's commit and this read, a race the check, which reads on one snapshot, cannot see; issue_key and check_issue_key " +
			"cascade from issues, which no write deletes"}},
	"api.server.loadAskOwnerForTransition": {"ccb1ce75e2f90b97": {Earlier: map[string]string{"api.server.loadAsk": ""},
		Reason: "it reads, by its id, the path's ask, which the judge's loadAsk found, as readStepTargets did before it; the statement filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks. An id ctx marks hidden reads nothing here " +
			"(hidesID): loadAsk answers it as missing first, by the same mark, in the handler and in the judge"}},
	"api.server.commentEventPayload": {"cca53657b73aa617": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "the judge's ownerStatus reads the comment's artifact row first, by the same id, and refuses a missing one; the comment's artifact_id " +
			"references artifacts(id) with no delete action (0009_project_artifacts.up.sql:44), so the row this read selects by that id exists"}},
	"docs.documentOwner": {"9e7c166a6e8f4236": {
		Earlier: map[string]string{"api.server.readAskForTransition": "", "api.commentAnchorDocument": "", "api.loadArtifactRowByIDWith": "",
			"api.lookupArtifactByNameOrSlug": ""},
		ForeignKeys: []ForeignKey{{Constraint: "asks_block_artifact_id_fkey", Column: "asks.block_artifact_id", Key: "artifacts.id", Nullable: true}},
		Reason: "it reads, by its id, the owner of a document the judge read first and refused where missing: the document an answer's ask " +
			"blocks are in, through the ask's block_artifact_id (blockAskDocument, which reads it only where it is set), which the judge's " +
			"readAskForTransition joins (ba), whose foreign key keeps the document while the ask stands; the anchor document a comment's " +
			"suggestion is applied to, which the comment judges read (commentAnchorDocument); the path's or the anchor's document a mark or " +
			"an edit writes, which the judges read by its id (documentOwnerOf, loadLiveArtifactRowByID, through loadArtifactRowByIDWith); " +
			"and an upload's document, which the upload judge finds by its name (uploadDestinationOf, lookupArtifactByNameOrSlug), a new one " +
			"being pending (Ledger.RegisterPendingArtifact), which documentOwner answers with no read; the statement filters on nothing beyond " +
			"the id, and a removal that deletes the row between the two reads is the race the stops cover"}},
	"api.server.createIssueFrom": {
		"78ffd62071f8492a": {Earlier: map[string]string{"api.server.judgeIssueCreateWrite": "dc933c1caf5eae2c"},
			Reason: "it updates, by its key, the body's project, whose row the judge's read of next_number (judgeIssueCreateWrite, the same key) found, as " +
				"readStepTargets did before it, and which the write read under the project's owner lock in its own transaction; the statement filters on " +
				"nothing beyond the key, no write of this server deletes a project, and no foreign key cascades into projects"},
		"23fc2ddcd0bff675": {Earlier: map[string]string{"api.server.judgeIssueCreateWrite": "dc933c1caf5eae2c"},
			Reason: "it reads, by its key and under the project's owner lock, the body's project, whose row the judge's read of next_number " +
				"(judgeIssueCreateWrite, the same key and the same condition) found; the statement filters on nothing beyond the key, no write of this " +
				"server deletes a project, and no foreign key cascades into projects"},
	},
	"api.server.respondWithExistingExternalIssue": {"b36fcb3c7ed52499": {Earlier: map[string]string{"api.server.readIssueCreate": "4d6c9c0a17348244"},
		Reason: "it reads, by its key, the issue the body's GitHub link names: the one readIssueCreate, which the judge runs, resolved and read first " +
			"by the same key and the same condition, answering its not-found where missing, or, where a concurrent create linked that issue first and " +
			"the link's insert met the unique index, the one resolveIssueRef then reads in issue_external_links, whose issue_key references " +
			"issues(key); the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"}},
	"the function literal #1 in api.lockedOwnerRead": {
		"ddcc776f164b3dbc": {Earlier: map[string]string{"api.ownerStatus": "", "api.issueStatus": ""}, Code: "4287412eb15e7a0d",
			Reason: "it reads again, under the owner's lock and by its key, the owner's issue (issueStatusRead), which the judge's issueStatus " +
				"(ownerStatus) read first through pooledOwnerRead by the same statement, answering its not-found where missing; the statement " +
				"filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"},
		"d20f398164fcbe91": {Earlier: map[string]string{"api.ownerStatus": ""}, Code: "4287412eb15e7a0d",
			Reason: "it reads again, under the owner's lock and by its id, the owner's document no issue owns (unlinkedArtifactRead), which the " +
				"judge's ownerStatus read first through pooledOwnerRead by the same statement and refused where missing (refuseMissingArtifact); the " +
				"one statement that deletes an artifact, the removal's (artifact_removal.go), refuses every artifact no issue owns and every one that " +
				"is no document (artifactRowIsUntouched), and no statement sets an artifact's issue_key, so the row this read selects stands"},
	},
	"api.server.lockIssue": {"ddcc776f164b3dbc": {Earlier: map[string]string{"api.server.loadMessage": "", "api.server.deliveredMessage": "", "api.issueHeld": ""},
		ForeignKeys: []ForeignKey{{Constraint: "messages_issue_key_fkey", Column: "messages.issue_key", Key: "issues.key", Nullable: true}},
		Reason: "it reads, under the issue's owner lock and by its key, the issue of a message write: the issue of the path's message, which the " +
			"judge read first by the same id and refused where missing (loadMessage for an edit or a delete, deliveredMessage for a reply), whose " +
			"issue_key messages_issue_key_fkey keeps while the message stands, and which the write locks only where the message names one; or the " +
			"path's issue a new message is posted under, which judgeMessageCreate read first (issueHeld, as the handler's requireIssueV2 does) and " +
			"refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key " +
			"cascades into issues"}},
	"boardrank.NewIssueRank": {"39e70f21209b5607": {Earlier: map[string]string{"api.readCreateParent": "49adfcdbbf8ad389"},
		Reason: "its anchor selects the parent by its key and its project (p.key = $1 and p.project_key = $2), and createIssueFrom hands it a parent " +
			"only where readCreateParent, which the judge runs first by the same key, read that parent in the project the issue is made in; nothing " +
			"moves an issue between projects and no write of this server deletes an issue, so the anchor answers one row and the select over it one"}},
	"api.server.handAskOn": {
		"9c01c73345f24868": {Earlier: askTransitionReads, Reason: "it reads, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; its joins are left joins (askedOfPersonJoins), so it filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks"},
		"d8561793121a9697": {Earlier: askTransitionReads, Reason: "it updates, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; the statement filters on nothing beyond the id, no BEFORE UPDATE trigger " +
			"of asks fires on asked_of, asked_of_by or asked_of_at, no write of this server deletes an ask, and no foreign key cascades into asks"},
	},
	"api.server.lockCommentOwner": {"bb06c12f8e23b4bf": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the comment's issue, which the judge's ownerStatus (issueStatusRead, whose condition is the same key) " +
			"found, as readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters on nothing " +
			"beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; on POST /api/v2/artifacts/{id}/comments " +
			"the owner is a project document (documentOwnerOf), so route.checked stays false and the read does not run"}},
	"api.server.storeArtifact": {"4d6c9c0a17348244": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the path's issue, which judgeUpload's ownerStatus (issueStatusRead, the same key) found, as " +
			"closedOwnerRefusal and readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters " +
			"on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; a project's or a " +
			"conversation's upload has no issue, so the read does not run there"}},
	"api.server.readIssueClaim": {"ae70ccfff0f523b4": {Earlier: map[string]string{"api.server.loadIssue": ""},
		Reason: "it reads, by its key, the path's issue, which the claim judges' loadIssue read first by the same key and refused where missing; " +
			"the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"}},
	"api.lockPatchOwnersAndParent": {"8c8de6aec9617949": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": "", "api.readStatusChange": ""},
		Reason: "it reads, by its key, the path's issue, which the judge's issueProject, loadIssue or readStatusChange read first by the same key " +
			"and refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key " +
			"cascades into issues"}},
	"boardrank.PlanMove": {"31919576ffdb65a5": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": ""},
		Reason: "its read of the moved issue (selfStatement) selects, by its key, the path's issue, which the judge's issueProject and loadIssue read " +
			"first by the same key and refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an " +
			"issue, and no foreign key cascades into issues; its reads of the neighbours test pgx.ErrNoRows and answer it themselves"}},
	"api.server.writeIssueAttempt": {
		"4d6c9c0a17348244": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": "", "api.readIssueWriteRows": ""},
			Reason: "it reads, by its key, the issue the write writes: the path's issue, which the judge's issueProject and loadIssue found, or a " +
				"child a status change unlinks, which the judge's readIssueWriteRows read with the plan; each of those statements selects by the key " +
				"with at most an inner join to the project, so its condition implies this one's; the statement filters on nothing beyond the key, no " +
				"write of this server deletes an issue, and no foreign key cascades into issues, so a child the call's plan reads that the check did " +
				"not still stands"},
		"0647534c53611f19": {Earlier: map[string]string{"api.readStatusChange": "", "api.server.loadIssue": ""},
			Reason: "it reads, by its key, the issue the status change names, the path's issue, which the judge's readStatusChange and loadIssue " +
				"found; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"},
		"56c56d61aa4fee7c": {Earlier: map[string]string{"api.issueProject": ""},
			Reason: "it reads, by the issue's project_key, the issue's project, the row the judge's issueProject join (p.key = i.project_key) read " +
				"first by the same key; issues.project_key is not null and references projects(key) with no delete action (0001_init.up.sql:10), " +
				"nothing moves an issue between projects, and no write of this server deletes a project, so the row this read selects by that key exists"},
	},
}

var askTransitionReads = map[string]string{"api.server.loadAsk": "", "api.server.readAskForTransition": ""}

var messageEarlierReads = map[string]string{"api.loadMessageReplyParent": "", "api.server.deliveredMessage": "", "api.server.loadMessage": ""}

const messageThreadReason = "it walks up in_reply_to from a message an earlier read of the check found (the post's in_reply_to, the path's message or the " +
	"answer a follow-up goes under); messages_in_reply_to_fkey holds every message the walk reaches, in_reply_to is set once at insert and names an older " +
	"row, and no write of this server deletes a message, so the walk finds a root wherever its first message stands"
