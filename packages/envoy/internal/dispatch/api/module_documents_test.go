package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-documents holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-documents",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/issues/_test/task-progress-worker/pause",
	"DELETE /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"DELETE /api/v2/_test/issues/task-progress-worker/pause",
	"DELETE /api/v2/artifacts/{id}",
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/_test/schema-rechecks",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"GET /api/v1/artifacts/{id}/_test/yjs-state",
	"GET /api/v1/definitions/{id}",
	"GET /api/v1/issues/_test/task-progress-worker",
	"GET /api/v1/me/definitions",
	"GET /api/v1/words",
	"GET /api/v2/_test/artifacts/rooms",
	"GET /api/v2/_test/artifacts/schema-rechecks",
	"GET /api/v2/_test/artifacts/{id}/ask-attributes",
	"GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"GET /api/v2/_test/artifacts/{id}/room-counters",
	"GET /api/v2/_test/artifacts/{id}/yjs-state",
	"GET /api/v2/_test/issues/task-progress-worker",
	"GET /api/v2/agents/{session_id}/artifacts",
	"GET /api/v2/artifacts/{id}",
	"GET /api/v2/artifacts/{id}/blocks/{block_id}",
	"GET /api/v2/artifacts/{id}/changes",
	"GET /api/v2/artifacts/{id}/events",
	"GET /api/v2/artifacts/{id}/reviews",
	"GET /api/v2/artifacts/{id}/subscribers",
	"GET /api/v2/artifacts/{id}/versions",
	"GET /api/v2/artifacts/{id}/versions/{number}",
	"GET /api/v2/block-schema",
	"GET /api/v2/definitions/{id}",
	"GET /api/v2/issues/{key}/artifacts",
	"GET /api/v2/me/definitions",
	"GET /api/v2/projects/{key}/artifacts",
	"GET /api/v2/words",
	"PATCH /api/v2/artifacts/{id}",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/block-cut",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/stored-version",
	"POST /api/v1/artifacts/{id}/restores",
	"POST /api/v1/definitions",
	"POST /api/v2/_test/artifacts/quiesce",
	"POST /api/v2/_test/artifacts/{id}/block-cut",
	"POST /api/v2/_test/artifacts/{id}/emptied-task",
	"POST /api/v2/_test/artifacts/{id}/hold-persistence",
	"POST /api/v2/_test/artifacts/{id}/newer-content",
	"POST /api/v2/_test/artifacts/{id}/outside-schema",
	"POST /api/v2/_test/artifacts/{id}/stored-version",
	"POST /api/v2/agents/{session_id}/artifacts",
	"POST /api/v2/artifacts/{id}/edits",
	"POST /api/v2/artifacts/{id}/plan-reviews",
	"POST /api/v2/artifacts/{id}/rebuilds",
	"POST /api/v2/artifacts/{id}/restores",
	"POST /api/v2/artifacts/{id}/reviews",
	"POST /api/v2/artifacts/{id}/versions",
	"POST /api/v2/definitions",
	"POST /api/v2/issues/{key}/artifacts",
	"POST /api/v2/markdown-file-round-trips",
	"POST /api/v2/markdown-round-trips",
	"POST /api/v2/projects/{key}/artifacts",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"PUT /api/v1/issues/_test/task-progress-worker/pause",
	"PUT /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"PUT /api/v2/_test/issues/task-progress-worker/pause",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/artifacts/_test/rooms": {target: "/api/v1/artifacts/_test/rooms", fromMemory: testHookRead},
	"GET /api/v1/artifacts/_test/schema-rechecks": {target: "/api/v1/artifacts/_test/schema-rechecks",
		fromMemory: testHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/ask-attributes": {target: "/api/v1/artifacts/$spec/_test/ask-attributes",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/room-counters": {target: "/api/v1/artifacts/$spec/_test/room-counters",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/yjs-state": {target: "/api/v1/artifacts/$spec/_test/yjs-state",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/issues/_test/task-progress-worker": {target: "/api/v1/issues/_test/task-progress-worker",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v2/agents/{session_id}/artifacts": {target: "/api/v2/agents/$session/artifacts", statement: statementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/artifacts/{id}/versions":       {target: "/api/v2/artifacts/$notes/versions", statement: statementOf(`\bfrom\s+artifact_versions\s+v\s+where\b`)},
	"GET /api/v2/issues/{key}/artifacts":        {target: "/api/v2/issues/$issue/artifacts?include=text,blocks&limit=10", statement: statementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/projects/{key}/artifacts":      {target: "/api/v2/projects/$project/artifacts?include=text,blocks&limit=10", statement: statementOf(`\bfrom\s+artifacts\s+where\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":               {from: "GET /api/v1/artifacts/{id}/blocks/{block_id}"},
	"GET /api/v2/artifacts/{id}/events":                          {from: "GET /api/v1/artifacts/{id}/events"},
	"GET /api/v2/artifacts/{id}/reviews":                         {from: "GET /api/v1/artifacts/{id}/reviews"},
	"GET /api/v2/artifacts/{id}/subscribers":                     {from: "GET /api/v1/artifacts/{id}/subscribers"},
	"GET /api/v2/artifacts/{id}/versions/{number}":               {from: "GET /api/v1/artifacts/{id}/versions/{number}"},
	"GET /api/v2/artifacts/{id}":                                 {from: "GET /api/v1/artifacts/{id}/text", target: "/api/v2/artifacts/$notes?include=text,blocks"},
	"GET /api/v2/artifacts/{id}/changes":                         {from: "GET /api/v1/artifacts/{id}/changes", target: "/api/v2/artifacts/$notes/changes?version_from=1&version_to=2"},
	"GET /api/v2/block-schema":                                   {from: "GET /api/v1/schema/blocks", target: "/api/v2/block-schema"},
	"GET /api/v2/_test/artifacts/rooms":                          {from: "GET /api/v1/artifacts/_test/rooms", target: "/api/v2/_test/artifacts/rooms"},
	"GET /api/v2/_test/artifacts/schema-rechecks":                {from: "GET /api/v1/artifacts/_test/schema-rechecks", target: "/api/v2/_test/artifacts/schema-rechecks"},
	"GET /api/v2/_test/artifacts/{id}/ask-attributes":            {from: "GET /api/v1/artifacts/{id}/_test/ask-attributes", target: "/api/v2/_test/artifacts/$spec/ask-attributes"},
	"GET /api/v2/_test/artifacts/{id}/room-counters":             {from: "GET /api/v1/artifacts/{id}/_test/room-counters", target: "/api/v2/_test/artifacts/$spec/room-counters"},
	"GET /api/v2/_test/artifacts/{id}/yjs-state":                 {from: "GET /api/v1/artifacts/{id}/_test/yjs-state", target: "/api/v2/_test/artifacts/$spec/yjs-state"},
	"GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}": {from: "GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", target: "/api/v2/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms"},
	"GET /api/v2/_test/issues/task-progress-worker":              {from: "GET /api/v1/issues/_test/task-progress-worker", target: "/api/v2/_test/issues/task-progress-worker"},
})

var _ = AddReadRowDrives(driveAtBothVersions("/definitions/{id}", "/definitions/$definition", `\bfrom\s+definitions\s+where\s+id\b`))

var _ = AddReadRowDrives(driveAtBothVersions("/me/definitions", "/me/definitions", `\bfrom\s+definitions\s+where\s+person\b`))

var _ = AddReadRowDrives(driveAtBothVersions("/words", "/words?reader=$person", `\bfrom\s+word_questions\s+q\b`))

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/artifacts/{id}/_test/outside-schema":   noObject,
	"POST /api/v1/artifacts/{id}/_test/newer-content":    noObject,
	"POST /api/v1/artifacts/{id}/_test/emptied-task":     noObject,
	"POST /api/v1/artifacts/{id}/_test/stored-version":   noObject,
	"POST /api/v1/artifacts/{id}/_test/block-cut":        noObject,
	"POST /api/v1/artifacts/{id}/_test/hold-persistence": noObject,
	"POST /api/v1/definitions":                           noObject,
	"POST /api/v1/artifacts/_test/quiesce":               noObject,
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/artifacts":        {from: "POST /api/v1/issues/{key}/artifacts"},
	"POST /api/v2/projects/{key}/artifacts":      {from: "POST /api/v1/projects/{key}/artifacts"},
	"POST /api/v2/agents/{session_id}/artifacts": {from: "POST /api/v1/agents/{session_id}/artifacts"},
	"POST /api/v2/artifacts/{id}/edits":          {from: "POST /api/v1/artifacts/{id}/edits"},
	"POST /api/v2/artifacts/{id}/versions":       {from: "POST /api/v1/artifacts/{id}/versions"},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		from: "POST /api/v1/artifacts/{id}/rebuild",
		id:   func(f everyKindFixture) string { return f.unloadable },
	},
	// A restore is one routeRow served at both versions with no /api/v1 routeDecl in postCalls; this
	// Dispatch refuses every restore 409 RESTORE_NOT_AVAILABLE and writes nothing, creating no row of
	// a project-owned kind, so it gets the empty body as postCalls' non-creating writes do.
	"POST /api/v2/artifacts/{id}/restores": {postCall: noObject},
})

var _ = AddTestHookNames([]string{
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/artifacts/{id}/_test/stored-version",
	"POST /api/v1/artifacts/{id}/_test/block-cut",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/_test/schema-rechecks",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"GET /api/v1/artifacts/{id}/_test/yjs-state",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/issues/_test/task-progress-worker",
	"PUT /api/v1/issues/_test/task-progress-worker/pause",
	"DELETE /api/v1/issues/_test/task-progress-worker/pause",
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	"POST /api/v1/definitions",
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}":                             byID("v2", "", nil),
	"PATCH /api/v2/artifacts/{id}":                           byID("v2", "", rename),
	"GET /api/v2/artifacts/{id}/events":                      byID("v2", "/events", nil),
	"GET /api/v2/artifacts/{id}/reviews":                     byID("v2", "/reviews", nil),
	"POST /api/v2/artifacts/{id}/reviews":                    byID("v2", "/reviews", fixed(walkReview)),
	"POST /api/v2/artifacts/{id}/edits":                      byID("v2", "/edits", fixed(walkEdit)),
	"POST /api/v2/artifacts/{id}/versions":                   byID("v2", "/versions", fixed(walkVersion)),
	"POST /api/v2/artifacts/{id}/plan-reviews":               byID("v2", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v2/artifacts/{id}/rebuilds":                   byID("v2", "/rebuilds", fixed(map[string]any{})),
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           byID("v2", "/blocks/{block_id}", nil),
	"GET /api/v2/artifacts/{id}/changes":                     byID("v2", "/changes?version_from=1&version_to=2", nil),
	"GET /api/v2/artifacts/{id}/versions":                    byID("v2", "/versions", nil),
	"GET /api/v2/artifacts/{id}/versions/{number}":           byID("v2", "/versions/1", nil),
	"GET /api/v2/artifacts/{id}/subscribers":                 byID("v2", "/subscribers", nil),
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": byID("v2", "/subscribers/ses-walk-0123456789", nil),
	"GET /api/v2/issues/{key}/artifacts":                     sentAt(issueDocument, issueTarget("v2", "/artifacts"), nil),
	"GET /api/v2/projects/{key}/artifacts":                   sentAt(bothDocuments, projectTarget("v2", "/artifacts"), nil),
	"POST /api/v2/issues/{key}/artifacts":                    sentAt(issueDocument, issueTarget("v2", "/artifacts"), upload),
	"POST /api/v2/projects/{key}/artifacts":                  sentAt(projectOnly, projectTarget("v2", "/artifacts"), upload),
	// A Define is refused for the deleted document before its model call (defineSubject): of the
	// document named by its id at /api/v1, and of its block ask at /api/v2.
	"POST /api/v1/definitions": sentAt(bothDocuments, fixedTarget("/api/v1/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"document": s.artifact.ID, "words": []string{"design"}}
	}),
	"POST /api/v2/definitions": sentAt(bothDocuments, fixedTarget("/api/v2/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"ask_id": s.ask, "words": []string{"store"}}
	}),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v2/issues/{key}/artifacts":   {listedIn("items"), true},
	"GET /api/v2/projects/{key}/artifacts": {listedIn("items"), true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	// A document by its id, at /api/v2. The restore is one routeRow, served at both versions.
	"POST /api/v1/artifacts/{id}/restores":                   answerRestore,
	"DELETE /api/v2/artifacts/{id}":                          answerDelete,
	"POST /api/v2/artifacts/{id}/restores":                   answerRestore,
	"GET /api/v2/artifacts/{id}":                             answer410,
	"PATCH /api/v2/artifacts/{id}":                           answer410,
	"GET /api/v2/artifacts/{id}/events":                      answerLive,
	"GET /api/v2/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v2/artifacts/{id}/reviews":                    answer410,
	"POST /api/v2/artifacts/{id}/edits":                      answer410,
	"POST /api/v2/artifacts/{id}/versions":                   answer410,
	"POST /api/v2/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v2/artifacts/{id}/rebuilds":                   answer410,
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           answer410,
	"GET /api/v2/artifacts/{id}/changes":                     answer410,
	"GET /api/v2/artifacts/{id}/versions":                    answer410,
	"GET /api/v2/artifacts/{id}/versions/{number}":           answer410,
	"GET /api/v2/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": answer410,
	// The lists of an issue's and a project's documents. An upload under the name or the slug of a
	// deleted document is refused, since the name stays held.
	"GET /api/v2/issues/{key}/artifacts":    answerListed,
	"GET /api/v2/projects/{key}/artifacts":  answerListed,
	"POST /api/v2/issues/{key}/artifacts":   answer410,
	"POST /api/v2/projects/{key}/artifacts": answer410,
	// A Define reads the text of the document it names or of the one its ask is held in, anchored
	// to or owned by (defineSubject).
	"POST /api/v1/definitions": answer410,
	"POST /api/v2/definitions": answer410,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v2/issues/{key}/artifacts",
	"GET /api/v2/projects/{key}/artifacts",
	"POST /api/v2/issues/{key}/artifacts",
	"POST /api/v2/projects/{key}/artifacts",
	"POST /api/v1/definitions",
	"POST /api/v2/definitions",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/artifacts/{id}/subscribers": "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/artifacts/{id}/changes":     "two stored versions of one document",

	// Served at both versions by one row each.
	"GET /api/v1/definitions/{id}": "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}": "a definition of alice's, which only a Define on a model group writes",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/agents/{session_id}/artifacts": {
		{Name: "the list, on a person's broker token, naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/artifacts/{id}/versions/{number}": {
		{Name: "the blocks of a version holding an element a newer build wrote", Change: refusalStoredVersion(tourNewerContentVersion), Code: apicode.DocNewerContent},
		{Name: "the blocks of a version outside the schema", Change: refusalStoredVersion(tourMarkdownRefused), Code: apicode.DocSchema},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "a precondition behind the document", Change: refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken}), Code: apicode.PreconditionFailed},
		{Name: "a precondition naming neither document nor blocks", Change: refusalBody("precondition", map[string]any{}), Code: apicode.InvalidPrecondition},
		{Name: "a quote the spec does not hold", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "words the tour never wrote", "with": "new words"}}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "a", "with": "the"}}), Code: apicode.TargetAmbiguous},
		{Name: "a check block that breaks a rule of a check CI proves", Change: refusalBody("ops", []map[string]any{{"op": "insert", "after": "end", "markdown": tourCICheckBroken}}), Code: apicode.InvalidCICheck},
	},
	"POST /api/v2/issues/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "an ask that breaks its content rule", Change: refusalBody("content", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a check that breaks a rule of a check CI proves", Change: refusalBody("content", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleIssueUpload, Code: apicode.PreconditionFailed},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/issues/{key}/artifacts"), Code: apicode.PreconditionFailed},
	},
	"POST /api/v2/projects/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleProjectUpload, Code: apicode.PreconditionFailed},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/projects/{key}/artifacts"), Code: apicode.PreconditionFailed},
	},
	"POST /api/v2/agents/{session_id}/artifacts": {
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/agents/{session_id}/artifacts"), Code: apicode.PreconditionFailed},
	},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v2/agents/{session_id}/artifacts": {
		"items.[].approval.reason":  noDocumentInAConversation,
		"items.[].markdown":         noDocumentInAConversation,
		"items.[].asks.[].answer":   noDocumentInAConversation,
		"items.[].asks.[].selected": noDocumentInAConversation,
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	{route: "GET /api/v1/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	{route: "GET /api/v1/words", class: noVersion, handler: "(*server).getReaderWords"},
	{route: "GET /api/v2/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifactsV2"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/artifacts/{id}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactV2"},
	{route: "GET /api/v2/artifacts/{id}/blocks/{block_id}", class: noVersion, handler: "(*server).getArtifactBlockPathV2"},
	{route: "GET /api/v2/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChangesV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions) and reads events.
	{route: "GET /api/v2/artifacts/{id}/events", class: versionMetadata, handler: "(*server).listArtifactEventsV2"},
	{route: "GET /api/v2/artifacts/{id}/reviews", class: noVersion, handler: "(*server).listArtifactReviewsV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v2/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribersV2"},
	{route: "GET /api/v2/artifacts/{id}/versions", class: returnsVersionText, handler: "(*server).listArtifactVersionsV2"},
	{route: "GET /api/v2/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersionV2"},
	// getBlockSchemaBytes writes the pre-rendered pmdoc.SchemaJSON bytes and reads no table.
	{route: "GET /api/v2/block-schema", class: noVersion, handler: "(*server).getBlockSchemaBytes"},
	{route: "GET /api/v2/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/issues/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueArtifactsV2"},
	{route: "GET /api/v2/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/projects/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listProjectArtifactsV2"},
	{route: "GET /api/v2/words", class: noVersion, handler: "(*server).getReaderWords"},
})

var _ = AddTourSteps("documents", documentsTourSteps)

// documentsTourSteps are the route tour's steps of the document routes: each route, the
// reads with what include= and the filters add, a file's version beside a document's, and the
// review with and without the version it guards.
func documentsTourSteps() []tourStep {
	alice := tourPerson("alice")
	documentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onSpec := func(query url.Values, body func(*testing.T, *routeTour, tourIssue) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := tourRequest{Path: map[string]string{"id": issue.Document}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	agentFiles := func(query func(slug string) url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			session := "session-tour-files-" + uuid.NewString()[:8]
			file := tour.agentFile(t, session)
			return tourRequest{Path: map[string]string{"session_id": session}, Query: query(file.Slug), As: alice}
		}
	}
	upload := func(name string) tourUpload {
		return tourUpload{
			Fields: map[string]string{"name": name}, Filename: name, ContentType: "text/plain", Content: []byte("A file the tour uploads.\n"),
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Status: http.StatusOK,
			Setup: agentFiles(func(string) url.Values { return nil }),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Name: "one file by its slug", Status: http.StatusOK,
			Setup: agentFiles(func(slug string) url.Values { return url.Values{"slug": {slug}} }),
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"session_id": "session-tour-files-" + uuid.NewString()[:8]},
					Body: upload("tour-report.txt"), As: alice,
				}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := emptyDocument(t, tour.handler, tour.issue(t).Key, "Tour scratch notes")
				awaitSettled(t, tour.database, document.ID)
				return tourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			// This Dispatch restores no document: a restore of a document a database holds marked
			// deleted is refused 409 RESTORE_NOT_AVAILABLE, as one of a live document is below.
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := emptyDocument(t, tour.handler, tour.issue(t).Key, "Tour deleted notes")
				awaitSettled(t, tour.database, document.ID)
				markDeleted(t, tour.database, document.ID, 1)
				return tourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Name: "a live document", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := emptyDocument(t, tour.handler, tour.issue(t).Key, "Tour live notes")
				awaitSettled(t, tour.database, document.ID)
				return tourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Name: "with its text and its blocks", Status: http.StatusOK,
			Setup: onSpec(url.Values{"include": {"text,blocks"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Name: "a file of an agent's conversation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				file := tour.agentFile(t, "session-tour-files-"+uuid.NewString()[:8])
				return tourRequest{Path: map[string]string{"id": file.ID}, Query: url.Values{"include": {"text"}}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/artifacts/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.issueDocument(t, tour.issue(t).Key, "Tour notes.md", "# Notes\n\nWhat the tour saw.\n")
				return tourRequest{Path: map[string]string{"id": document.ID}, Body: map[string]any{"name": "Tour notes, renamed.md"}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/blocks/{block_id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{Path: map[string]string{"id": issue.Document, "block_id": tour.firstBlock(t, issue.Document)}, As: alice}
			},
			Missing: append([]tourMissing{{Param: "block_id", Value: "no-such-block", Code: apicode.BlockNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/changes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key, name := tour.issue(t).Key, "Tour changes "+uuid.NewString()[:8]+".md"
				document := tour.issueDocument(t, key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote first.\n")
				tour.issueDocument(t, key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote next.\n")
				return tourRequest{
					Path: map[string]string{"id": document.ID}, Query: url.Values{"version_from": {"1"}, "version_to": {"2"}}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Status: http.StatusOK,
			Setup: onSpec(nil, func(*testing.T, *routeTour, tourIssue) any {
				return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/plan-reviews", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				plan := tour.issueDocument(t, tour.issue(t).Key, "plan.md", "# Plan\n\nThe tour's plan.\n")
				return tourRequest{
					Path: map[string]string{"id": plan.ID}, Body: map[string]any{"version": tour.latestVersion(t, plan.ID)}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.unloadableDocument(t)}, Body: map[string]any{}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/reviews", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *routeTour, tourIssue) any {
				return map[string]any{"state": "approved"}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "guarded by the version read", Status: http.StatusCreated,
			Setup: onSpec(nil, func(t *testing.T, tour *routeTour, issue tourIssue) any {
				return map[string]any{"state": "changes_requested", "reason": "The tour wants more.", "version": tour.latestVersion(t, issue.Document)}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.document(t)
				tour.subscribeToDocument(t, document)
				return tourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}/subscribers/{session_id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.document(t)
				return tourRequest{Path: map[string]string{"id": document, "session_id": tour.subscribeToDocument(t, document)}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions", Name: "newest first, a page of one", Status: http.StatusOK,
			Setup: onSpec(url.Values{"sort": {"-number"}, "limit": {"1"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/versions", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *routeTour, tourIssue) any {
				return map[string]any{"summary": "The version the tour names."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Status: http.StatusOK,
			Setup:   tourVersion(nil),
			Missing: append([]tourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "its Markdown, downloaded", Status: http.StatusOK,
			Setup:   tourVersion(url.Values{"download": {"true"}}),
			Missing: append([]tourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "a file's bytes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				file := tour.issueFile(t, tour.issue(t).Key)
				return tourRequest{Path: map[string]string{"id": file.ID, "number": "1"}, As: alice}
			},
			Missing: append([]tourMissing{{Param: "number", Value: "2", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Name: "the spec by its slug, with its text and its blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"slug": {tour.slugOf(t, issue.Document)}, "include": {"text,blocks"}},
					As:    alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.issue(t).Key},
					Body: map[string]any{"name": "tour-findings.md", "content": "# Findings\n\nWhat the tour found.\n"}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Name: "a file", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Body: upload("tour-log.txt"), As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				createProjectDocument(t, tour.handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return tourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Name: "its own document by its slug, with its text", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				document := createProjectDocument(t, tour.handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return tourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"issue": {"none"}, "slug": {document.Slug}, "include": {"text"}},
					As:    alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					Body: map[string]any{"name": "tour-design.md", "content": "# Design\n\nThe tour's design.\n"}, As: alice,
				}
			},
			Missing: projectMissing,
		},
	}
}

var _ = AddTourSteps("logs-documents", logsDocumentsTourSteps)

// logsDocumentsTourSteps is the route tour's step of a document's log, which the tour reads from a
// position alone.
func logsDocumentsTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.document(t)}, Query: url.Values{"after": {"0"}}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}},
		},
	}
}

var _ = AddTourSteps("misc-documents", miscDocumentsTourSteps)

// miscDocumentsTourSteps are the route tour's steps of the block schema and of the markdown round
// trips of a text and of a file.
func miscDocumentsTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/block-schema", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"markdown": "1. one\n1. two\n"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-file-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("rewrite-define", rewriteDefineTourSteps)

// rewriteDefineTourSteps are the route tour's steps of a person's Define and of the reader's
// words: a Define of words in an ask, the read of one definition and of the caller's definitions,
// and the read of a reader's words. A repeat of the Define under its Idempotency-Key is answered
// the stored definition, with no second model call: the replays subtest holds it, by the answer
// and by the events.
func rewriteDefineTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/definitions", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"ask_id": tour.ask(t, tour.issue(t)), "words": []string{"tour"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.definition(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.definition(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/words", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.definition(t)
				return tourRequest{Query: url.Values{"reader": {"alice"}}, As: alice}
			},
		},
	}
}

var _ = AddDelegationComputationRows(map[string]bool{
	"POST /api/v2/markdown-round-trips":      true,
	"POST /api/v2/markdown-file-round-trips": true,
})
