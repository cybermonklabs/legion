// The inventory of every GET route the server serves, classified by how it touches stored
// artifact_versions rows. A GET route added later fails TestEveryGETRowIsClassifiedForVersionText
// until someone reads its handler and classes it here.
// TestADeltaRowReadsAsItsWholeRow ranges over the returnsVersionText entries of versionTextRoutes.

package api

import (
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// versionTextClass is how one GET row of the route table touches artifact_versions.
// returnsVersionText and parsesStoredVersion combine with | where one route does both;
// versionMetadata and noVersion stand alone.
type versionTextClass uint8

const (
	// returnsVersionText marks a GET row that returns stored version text, size, hash, or values
	// derived from stored version text.
	returnsVersionText versionTextClass = 1 << iota
	// parsesStoredVersion marks a GET row that reaches a parse of a stored version that can refuse it.
	parsesStoredVersion
	// versionMetadata marks a GET row that reads version metadata alone (number, size, dates,
	// authors) and returns no version text, size or hash.
	versionMetadata
	// noVersion marks a GET row that reads no artifact_versions row.
	noVersion
)

// versionTextRoute is one production GET row of the route table with its classification and the
// handler function the table dispatches it to.
type versionTextRoute struct {
	route   string
	class   versionTextClass
	handler string
}

func (r versionTextRoute) returnsText() bool {
	return r.class&returnsVersionText != 0
}

// versionTextRoutes classes every production GET row mounted by (&server{}).routes() (test hooks
// excluded, since Deps.TestHooksEnabled is false and test hooks are never served in production).
// Entries are ordered by pattern, matching the route table's order.
var versionTextRoutes = []versionTextRoute{
	// /api/v1 routes.
	{route: "GET /api/v1", class: noVersion, handler: "(*server).getRouteIndex"},
	// Reads people and the project access rows for the secrets broker's answer; no artifact or version.
	{route: "GET /api/v1/access/person", class: noVersion, handler: "(*server).getPersonAccessAnswer"},
	{route: "GET /api/v1/agents", class: noVersion, handler: "(*server).listAgents"},
	{route: "GET /api/v1/agents/known", class: noVersion, handler: "(*server).listKnownSessions"},
	{route: "GET /api/v1/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v1/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswers"},
	{route: "GET /api/v1/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifacts"},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	// An agent conversation holds no document (artifacts.go), so this twin stays a file read of the version, with no parse of its blocks (serveArtifactVersion).
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", class: returnsVersionText, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessages"},
	{route: "GET /api/v1/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	{route: "GET /api/v1/artifacts/{id}", class: returnsVersionText, handler: "(*server).getArtifact"},
	// Calls documentOwnerForHandler -> loadArtifact (runs artifactVersionsStatement, discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/asks", class: versionMetadata, handler: "(*server).listArtifactAsks"},
	// Refuses as_of (asOfNoHistory), so artifactBlocksAtTheCut/versionAtTheCut is unreachable; loadArtifact reads and discards artifact.Versions, and live blocks come from Docs.Blocks.
	{route: "GET /api/v1/artifacts/{id}/blocks", class: versionMetadata, handler: "(*server).getArtifactBlocks"},
	// Calls loadArtifactForRequest -> loadArtifact (discards artifact.Versions) and Docs.BlockPath on live tree.
	{route: "GET /api/v1/artifacts/{id}/blocks/{block_id}", class: versionMetadata, handler: "(*server).getArtifactBlockPath"},
	{route: "GET /api/v1/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChanges"},
	// Calls documentOwnerForHandler -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactComments"},
	// Reads the artifact.version event diff appended by POST /api/v1/artifacts/{id}/versions (also runs loadArtifact via documentOwnerForHandler).
	{route: "GET /api/v1/artifacts/{id}/events", class: returnsVersionText, handler: "(*server).listArtifactEvents"},
	// Handler calls refs.Outgoing (versions.SizeOf) and returns cited artifacts' version sizes.
	{route: "GET /api/v1/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).getArtifactReferences"},
	// Calls loadArtifact (discards artifact.Versions) and loadReviews on artifact_reviews.
	{route: "GET /api/v1/artifacts/{id}/reviews", class: versionMetadata, handler: "(*server).listArtifactReviews"},
	{route: "GET /api/v1/artifacts/{id}/spec-form", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactSpecForm"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribers"},
	{route: "GET /api/v1/artifacts/{id}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactTextByID"},
	{route: "GET /api/v1/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/asks/open", class: noVersion, handler: "(*server).listOpenAsks"},
	{route: "GET /api/v1/asks/{id}", class: noVersion, handler: "(*server).getAsk"},
	{route: "GET /api/v1/asks/{id}/followers", class: noVersion, handler: "(*server).listAskFollowers"},
	// Reads the ask's project (askProject) and its run's draft in ask_rewrites (askRewriteDraftStatement).
	{route: "GET /api/v1/asks/{id}/rewrites/stream", class: noVersion, handler: "(*server).streamAskRewrite"},
	// Calls refs.Node("artifact") and refs.BlockLinks -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v1/block-links", class: versionMetadata, handler: "(*server).getBlockLinks"},
	{route: "GET /api/v1/broadcasts", class: noVersion, handler: "(*server).listBroadcasts"},
	{route: "GET /api/v1/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v1/ci-reconcile/passes", class: noVersion, handler: "(*server).listCIReconcilePasses"},
	{route: "GET /api/v1/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	{route: "GET /api/v1/comments/{id}", class: noVersion, handler: "(*server).getComment"},
	{route: "GET /api/v1/comments/{id}/blocks", class: noVersion, handler: "(*server).getCommentBlocks"},
	// Calls readCommentThreadFollowers -> threadreach.RecipientsQuery and specCredits -> threadreach.PrimaryDocumentAuthorsQuery, both over threadreach.DocumentCreditsSQL (v.number, v.authors).
	{route: "GET /api/v1/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v1/comments/{id}/history", class: noVersion, handler: "(*server).getCommentHistory"},
	{route: "GET /api/v1/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v1/credential-grants", class: noVersion, handler: "(*server).listCredentialGrants"},
	{route: "GET /api/v1/credential-requests", class: noVersion, handler: "(*server).listCredentialPending"},
	{route: "GET /api/v1/credentials/capabilities", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v1/dashboard/builds", class: noVersion, handler: "(*server).getDashboardBuilds"},
	{route: "GET /api/v1/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	{route: "GET /api/v1/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v1/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v1/delivery/runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v1/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v1/deploys", class: noVersion, handler: "(*server).listDeploys"},
	{route: "GET /api/v1/events/log", class: noVersion, handler: "(*server).listEventLog"},
	{route: "GET /api/v1/github/app-installation/{owner}/{repo}", class: noVersion, handler: "(*server).getAppInstallation"},
	{route: "GET /api/v1/going/capability", class: noVersion, handler: "(*server).getGoingCapability"},
	{route: "GET /api/v1/going/catalogue", class: noVersion, handler: "(*server).getGoingCatalogue"},
	{route: "GET /api/v1/going/requests/{id}/stream", class: noVersion, handler: "(*server).streamGoingAnswer"},
	{route: "GET /api/v1/handoffs/{id}", class: noVersion, handler: "(*server).getHandoff"},
	{route: "GET /api/v1/inbox", class: noVersion, handler: "(*server).listInbox"},
	// At ?as_of= (asOfAnswers) it calls readIssueListing -> issueSummariesAtTheCut -> tasksAtTheCut (v.markdown).
	{route: "GET /api/v1/issues", class: returnsVersionText, handler: "(*server).listIssues"},
	{route: "GET /api/v1/issues/resolve", class: noVersion, handler: "(*server).resolveIssue"},
	// At ?as_of= returns the task counts at the cut (tasksAtTheCut); also returns artifacts[].versions[].size via readIssueDetails -> artifactVersionsStatement, as the artifact reads do.
	{route: "GET /api/v1/issues/{key}", class: returnsVersionText, handler: "(*server).getIssue"},
	{route: "GET /api/v1/issues/{key}/artifacts", class: returnsVersionText, handler: "(*server).listArtifacts"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	// Refuses as_of (asOfNoHistory), so VersionAskedText is unreachable; reaches storedText, versionOfText and storedAskedText.
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/issues/{key}/asks", class: noVersion, handler: "(*server).listIssueAsks"},
	{route: "GET /api/v1/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	{route: "GET /api/v1/issues/{key}/collaborators", class: noVersion, handler: "(*server).getIssueCollaborators"},
	{route: "GET /api/v1/issues/{key}/comments", class: noVersion, handler: "(*server).listComments"},
	// issueConstraintsQuery reads graph_tuples and graph_nodes (and artifacts through the constraint predicate's StaleSQL); requireIssueExists reads issues.
	{route: "GET /api/v1/issues/{key}/constraints", class: noVersion, handler: "(*server).listIssueConstraints"},
	{route: "GET /api/v1/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverage"},
	{route: "GET /api/v1/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getIssueDecisions"},
	{route: "GET /api/v1/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEvents"},
	{route: "GET /api/v1/issues/{key}/handoffs", class: noVersion, handler: "(*server).listHandoffs"},
	{route: "GET /api/v1/issues/{key}/handoffs/bodies", class: noVersion, handler: "(*server).getHandoffBodies"},
	{route: "GET /api/v1/issues/{key}/handoffs/{phase}/latest", class: noVersion, handler: "(*server).getLatestHandoff"},
	{route: "GET /api/v1/issues/{key}/legion", class: noVersion, handler: "(*server).getLegionIssue"},
	{route: "GET /api/v1/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	{route: "GET /api/v1/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessages"},
	{route: "GET /api/v1/issues/{key}/messages/{id}", class: noVersion, handler: "(*server).getMessage"},
	// Calls refs.ExcerptedNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes/loadAskNodes (v.authors, v.created_at) and loadReasoningNodes -> pinnedParentSQL (max(v.number)); a block's excerpt is document_blocks.excerpt. With Dispatch-Trees: 1, proposedFootnotes -> calledFootnotes reads the latest text of each document an excerpt that calls a footnote is cut from, with the schema version it declares (documentVersionAt -> TextWithSchemaVersion -> storedText), and parses it after its admission (footnoteParseOf).
	{route: "GET /api/v1/issues/{key}/proposed", class: parsesStoredVersion, handler: "(*server).listIssueProposed"},
	// Handler calls issueReferenceMembers -> loadArtifactsByRefKey (named columns, versionColumns/versions.SizeOf) and returns member versions' sizes.
	{route: "GET /api/v1/issues/{key}/references", class: returnsVersionText, handler: "(*server).getIssueReferences"},
	{route: "GET /api/v1/issues/{key}/results", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listCheckResults"},
	{route: "GET /api/v1/issues/{key}/role-holders", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v1/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueSteps"},
	{route: "GET /api/v1/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribers"},
	// Reads max(v.number) via summaryLatestVersion.
	{route: "GET /api/v1/issues/{key}/summary", class: versionMetadata, handler: "(*server).getIssueSummary"},
	// readLenses calls refs.Node -> resolveNodes (v.authors, v.created_at), refs.PinnedParent (max(v.number)) and, for a pinned block, refs.BlockTextAt (the version's existence; block text from document_block_texts, not returned) and RemovedBlockNode (v.authors, v.created_at).
	{route: "GET /api/v1/lenses", class: versionMetadata, handler: "(*server).listLenses"},
	{route: "GET /api/v1/limits", class: noVersion, handler: "(*server).getLimits"},
	{route: "GET /api/v1/machine-logins", class: noVersion, handler: "(*server).listMachineLogins"},
	{route: "GET /api/v1/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokens"},
	{route: "GET /api/v1/me/agents/state", class: noVersion, handler: "(*server).getUserAgentState"},
	// readMyAgreements reads answer_agreements, asks, events, agent_tokens and the ask's graph_tuples (asks.NodeAnswerColumn); no artifact or version.
	{route: "GET /api/v1/me/agreements", class: noVersion, handler: "(*server).listMyAgreements"},
	{route: "GET /api/v1/me/answers", class: noVersion, handler: "(*server).listMyAnswers"},
	{route: "GET /api/v1/me/asks/by-session", class: noVersion, handler: "(*server).getSessionAskCounts"},
	{route: "GET /api/v1/me/asks/waiting-count", class: noVersion, handler: "(*server).getAsksWaitingCount"},
	{route: "GET /api/v1/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	// Calls loadArtifact (discards artifact.Versions) and reads user_document_reads.
	{route: "GET /api/v1/me/documents/{id}/read", class: versionMetadata, handler: "(*server).getDocumentRead"},
	{route: "GET /api/v1/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	{route: "GET /api/v1/me/replies", class: noVersion, handler: "(*server).listMyReplies"},
	{route: "GET /api/v1/me/reviews", class: noVersion, handler: "(*server).listMyReviews"},
	{route: "GET /api/v1/me/state", class: noVersion, handler: "(*server).getUserState"},
	{route: "GET /api/v1/members", class: noVersion, handler: "(*server).listMembers"},
	// getMergeWindowTail reads the merge window's queue facts alone (delivery.ReadWindowTail), no artifact or version.
	{route: "GET /api/v1/merge-window/repos/{owner}/{name}/tail", class: noVersion, handler: "(*server).getMergeWindowTail"},
	{route: "GET /api/v1/messages/{id}", class: noVersion, handler: "(*server).getMessageThread"},
	{route: "GET /api/v1/messages/{id}/blocks", class: noVersion, handler: "(*server).getMessageBlocks"},
	{route: "GET /api/v1/messages/{id}/history", class: noVersion, handler: "(*server).getMessageHistory"},
	{route: "GET /api/v1/near-copy-checks", class: noVersion, handler: "(*server).getNearCopyChecks"},
	{route: "GET /api/v1/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheck"},
	{route: "GET /api/v1/people", class: noVersion, handler: "(*server).listPeople"},
	{route: "GET /api/v1/people/{login}/nodes", class: noVersion, handler: "(*server).listPersonNodes"},
	{route: "GET /api/v1/priorities", class: noVersion, handler: "(*server).listPriorities"},
	{route: "GET /api/v1/priorities/{id}/history", class: noVersion, handler: "(*server).priorityHistory"},
	{route: "GET /api/v1/projects", class: noVersion, handler: "(*server).listProjects"},
	// Reads the project's owner, visibility, list and Slack channels (access.ReadProject); no artifact or version.
	{route: "GET /api/v1/projects/{key}/access", class: noVersion, handler: "(*server).getProjectAccess"},
	{route: "GET /api/v1/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTree"},
	{route: "GET /api/v1/projects/{key}/architecture-source", class: noVersion, handler: "(*server).getArchitectureSource"},
	{route: "GET /api/v1/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSources"},
	{route: "GET /api/v1/projects/{key}/artifacts", class: returnsVersionText, handler: "(*server).listProjectArtifacts"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	// Reads max(v.number) via summaryLatestVersion.
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/summary", class: versionMetadata, handler: "(*server).getProjectDocumentSummary"},
	// Refuses as_of (asOfNoHistory), so VersionAskedText is unreachable; reaches storedText, versionOfText and storedAskedText.
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/projects/{key}/asks/waiting-count", class: noVersion, handler: "(*server).getProjectAsksWaitingCount"},
	{route: "GET /api/v1/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	{route: "GET /api/v1/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v1/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	// Reads legion_observations alone (LegionObservationsCountQuery, LegionObservationsPageQuery), after legionProject's read of projects.
	{route: "GET /api/v1/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	// Reads the project access rows for the secrets broker's answer; no artifact or version.
	{route: "GET /api/v1/projects/{key}/membership", class: noVersion, handler: "(*server).getProjectAccessAnswer"},
	{route: "GET /api/v1/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlans"},
	{route: "GET /api/v1/projects/{key}/related", class: returnsVersionText, handler: "(*server).getRelated"},
	{route: "GET /api/v1/projects/{key}/results", class: noVersion, handler: "(*server).listSpecCheckResults"},
	// listProjectSpecSources reads spec_sources and projects alone (no artifact or version).
	{route: "GET /api/v1/projects/{key}/spec-sources", class: noVersion, handler: "(*server).listProjectSpecSources"},
	// Answers each member with what its single read's own route answers (referenceRead, through referenceReadRoutes), and those include getArtifact of an agent's file and the reference-targets, references and references/questions reads.
	{route: "GET /api/v1/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	{route: "GET /api/v1/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferenceTargets"},
	{route: "GET /api/v1/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferences"},
	{route: "GET /api/v1/references/questions", class: returnsVersionText, handler: "(*server).getReferenceQuestions"},
	{route: "GET /api/v1/related-checks", class: noVersion, handler: "(*server).getRelatedChecks"},
	// Reads projects and issues (projectsNameRepositoryQuery), the snippet authority and cache rows (store.GitHubSnippets) and GitHub; no artifact or version.
	{route: "GET /api/v1/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
	{route: "GET /api/v1/schema/blocks", class: noVersion, handler: "(*server).getBlockSchema"},
	{route: "GET /api/v1/search", class: returnsVersionText, handler: "(*server).search"},
	// Calls readSearchRecordItems -> refs.TargetNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v1/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	{route: "GET /api/v1/search/coverage", class: noVersion, handler: "(*server).searchCoverage"},
	{route: "GET /api/v1/search/results", class: returnsVersionText, handler: "(*server).search"},
	{route: "GET /api/v1/server-processes", class: noVersion, handler: "(*server).listServerProcesses"},
	{route: "GET /api/v1/settings/architecture-sources", class: noVersion, handler: "(*server).listArchitectureSources"},
	{route: "GET /api/v1/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
	{route: "GET /api/v1/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
	{route: "GET /api/v1/settings/project-default-assignees", class: noVersion, handler: "(*server).listProjectDefaultAssignees"},
	{route: "GET /api/v1/signins", class: noVersion, handler: "(*server).listSignIns"},
	{route: "GET /api/v1/users", class: noVersion, handler: "(*server).listUsers"},
	{route: "GET /api/v1/whoami", class: noVersion, handler: "(*server).whoami"},
	{route: "GET /api/v1/words", class: noVersion, handler: "(*server).getReaderWords"},

	// /api/v2 routes.
	{route: "GET /api/v2", class: noVersion, handler: "(*server).getRouteIndexV2"},
	{route: "GET /api/v2/access/person", class: noVersion, handler: "(*server).getPersonAccessAnswer"},
	{route: "GET /api/v2/access/projects/{key}/repositories", class: noVersion, handler: "(*server).getProjectRepositories"},
	{route: "GET /api/v2/agents", class: noVersion, handler: "(*server).listAgentsV2"},
	{route: "GET /api/v2/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v2/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswersV2"},
	{route: "GET /api/v2/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifactsV2"},
	{route: "GET /api/v2/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessagesV2"},
	{route: "GET /api/v2/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/artifacts/{id}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v2/artifacts/{id}/asks", class: versionMetadata, handler: "(*server).listArtifactAsksV2"},
	{route: "GET /api/v2/artifacts/{id}/blocks/{block_id}", class: noVersion, handler: "(*server).getArtifactBlockPathV2"},
	// loadLiveArtifactRowByID reads the artifacts row alone, and Docs.BlockReadiness takes the block from the live tree (readDocumentMode), as getArtifactBlockPathV2 does.
	{route: "GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness", class: noVersion, handler: "(*server).getArtifactBlockReadinessV2"},
	{route: "GET /api/v2/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChangesV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v2/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactCommentsV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions) and reads events.
	{route: "GET /api/v2/artifacts/{id}/events", class: versionMetadata, handler: "(*server).listArtifactEventsV2"},
	// With direction=out handler calls refs.Outgoing (versions.SizeOf) -> citedArtifactV2 -> newArtifactV2 (returns latest_version_size).
	{route: "GET /api/v2/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).listArtifactReferencesV2"},
	{route: "GET /api/v2/artifacts/{id}/reviews", class: noVersion, handler: "(*server).listArtifactReviewsV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v2/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribersV2"},
	{route: "GET /api/v2/artifacts/{id}/versions", class: returnsVersionText, handler: "(*server).listArtifactVersionsV2"},
	{route: "GET /api/v2/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersionV2"},
	// With ?source= it calls readQuestionMap -> refs.QuestionMap -> documentQuestions (versions.TextOf), the /api/v2 successor of GET /api/v1/references/questions.
	{route: "GET /api/v2/asks", class: returnsVersionText, handler: "(*server).listAsksV2"},
	{route: "GET /api/v2/asks/{id}", class: noVersion, handler: "(*server).getAskV2"},
	// Reads the ask's project (askProject) and its run's draft in ask_rewrites (askRewriteDraftStatement).
	{route: "GET /api/v2/asks/{id}/rewrites/stream", class: noVersion, handler: "(*server).streamAskRewrite"},
	// Calls refs.Node("artifact") and refs.BlockLinks -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v2/block-links", class: versionMetadata, handler: "(*server).getBlockLinksV2"},
	// getBlockSchemaBytes writes the pre-rendered pmdoc.SchemaJSON bytes and reads no table.
	{route: "GET /api/v2/block-schema", class: noVersion, handler: "(*server).getBlockSchemaBytes"},
	{route: "GET /api/v2/broadcasts", class: noVersion, handler: "(*server).listBroadcastsV2"},
	{route: "GET /api/v2/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v2/ci-reconcile-passes", class: noVersion, handler: "(*server).listCIReconcilePassesV2"},
	{route: "GET /api/v2/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	{route: "GET /api/v2/comments/{id}", class: noVersion, handler: "(*server).getCommentV2"},
	{route: "GET /api/v2/comments/{id}/body", class: noVersion, handler: "(*server).getCommentBodyV2"},
	{route: "GET /api/v2/comments/{id}/corrections", class: noVersion, handler: "(*server).listCommentCorrectionsV2"},
	// Calls readCommentThreadFollowers -> threadreach.RecipientsQuery and specCredits -> threadreach.PrimaryDocumentAuthorsQuery, both over threadreach.DocumentCreditsSQL (v.number, v.authors).
	{route: "GET /api/v2/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v2/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v2/credential-grants", class: noVersion, handler: "(*server).listCredentialGrantsV2"},
	{route: "GET /api/v2/credential-requests", class: noVersion, handler: "(*server).listCredentialRequestsV2"},
	{route: "GET /api/v2/dashboard-builds", class: noVersion, handler: "(*server).listDashboardBuildsV2"},
	{route: "GET /api/v2/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	{route: "GET /api/v2/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v2/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v2/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v2/deploy-runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v2/deploys", class: noVersion, handler: "(*server).listDeploysV2"},
	{route: "GET /api/v2/design-gate-changes", class: noVersion, handler: "(*server).getDesignGateChanges"},
	{route: "GET /api/v2/events", class: noVersion, handler: "(*server).listEventLogV2"},
	// readIssueEventPagesV2 reads issues and events (seq, type, created_at, actor), no payload.
	{route: "GET /api/v2/events/pages", class: noVersion, handler: "(*server).listEventPagesV2"},
	{route: "GET /api/v2/going-actions", class: noVersion, handler: "(*server).listGoingActionsV2"},
	{route: "GET /api/v2/going-requests/{id}/stream", class: noVersion, handler: "(*server).streamGoingAnswer"},
	{route: "GET /api/v2/going-runs/{id}", class: noVersion, handler: "(*server).getGoingRun"},
	{route: "GET /api/v2/going-runs/{id}/events", class: noVersion, handler: "(*server).streamGoingRunEvents"},
	{route: "GET /api/v2/going-runs/{id}/plan", class: noVersion, handler: "(*server).getGoingPlan"},
	{route: "GET /api/v2/handoffs/{id}", class: noVersion, handler: "(*server).getHandoffV2"},
	// Shares readIssueListing, but Read.AsOf is asOfNoHistory (v2AsOf), so tasksAtTheCut is unreachable.
	{route: "GET /api/v2/issues", class: noVersion, handler: "(*server).listIssuesV2"},
	// Calls readIssueParts -> readIssueDetails -> queueArtifactDetails -> artifactVersionsStatement -> artifactRowsV2 -> newArtifactV2 (returns artifacts[].latest_version_size).
	{route: "GET /api/v2/issues/{key}", class: returnsVersionText, handler: "(*server).getIssueV2"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/issues/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueArtifactsV2"},
	{route: "GET /api/v2/issues/{key}/asks", class: noVersion, handler: "(*server).listIssueAsksV2"},
	{route: "GET /api/v2/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	// Read.AsOf is asOfNoHistory (declaredRead -> v2AsOf) and issueChecksV2Query does not declare as_of; asOfGate refuses as_of so checkBlocksAtTheCut and versionAtTheCut are unreachable and only live Docs.TextWithBlocks runs.
	{route: "GET /api/v2/issues/{key}/checks", class: noVersion, handler: "(*server).listIssueChecksV2"},
	{route: "GET /api/v2/issues/{key}/collaborators", class: noVersion, handler: "(*server).listIssueCollaboratorsV2"},
	{route: "GET /api/v2/issues/{key}/comments", class: noVersion, handler: "(*server).listIssueCommentsV2"},
	{route: "GET /api/v2/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverageV2"},
	{route: "GET /api/v2/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueDecisionsV2"},
	{route: "GET /api/v2/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEventsV2"},
	{route: "GET /api/v2/issues/{key}/handoffs", class: noVersion, handler: "(*server).listIssueHandoffsV2"},
	{route: "GET /api/v2/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	{route: "GET /api/v2/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessagesV2"},
	// Calls referenceRowsV2 -> loadReferenceRowsV2 -> referenceRowsV2Statement (versions.SizeOf) and returns items[].artifact.latest_version_size.
	{route: "GET /api/v2/issues/{key}/references", class: returnsVersionText, handler: "(*server).listIssueReferencesV2"},
	// getRoleHolders -> readIssueRoleHolderSet reads issues and issue_role_session_holders only.
	{route: "GET /api/v2/issues/{key}/role-holder-session-set", class: noVersion, handler: "(*server).getIssueRoleHolderSessionSet"},
	{route: "GET /api/v2/issues/{key}/role-holder-set", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v2/issues/{key}/step-tasks", class: noVersion, handler: "(*server).listIssueStepTasksV2"},
	{route: "GET /api/v2/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueStepsV2"},
	{route: "GET /api/v2/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribersV2"},
	{route: "GET /api/v2/known-sessions", class: noVersion, handler: "(*server).listKnownSessionsV2"},
	// legion.ListAdmissionBlocks reads legion_settings and legion_current; AdmissionOf decodes stored JSON.
	{route: "GET /api/v2/legion/admission-blocks", class: noVersion, handler: "(*server).getLegionAdmissionBlocks"},
	// refs.LensCatalogue reads lens-kind and constraint graph_nodes and their tuples; the display trees are of the kinds' words.
	{route: "GET /api/v2/lens-kinds", class: noVersion, handler: "(*server).listLensKindsV2"},
	// The v1 read's readLenses (answerLenses), with the whole-chain walk over lens graph_nodes; a result node reads check_results alone (refs.loadResultNodes).
	{route: "GET /api/v2/lenses", class: versionMetadata, handler: "(*server).listLensesV2"},
	{route: "GET /api/v2/limit-set", class: noVersion, handler: "(*server).getLimits"},
	{route: "GET /api/v2/machine-logins", class: noVersion, handler: "(*server).listMachineLoginsV2"},
	{route: "GET /api/v2/me", class: noVersion, handler: "(*server).getMeV2"},
	{route: "GET /api/v2/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokensV2"},
	{route: "GET /api/v2/me/answers", class: noVersion, handler: "(*server).listMyAnswersV2"},
	{route: "GET /api/v2/me/asks/by-session", class: noVersion, handler: "(*server).getSessionAskCounts"},
	{route: "GET /api/v2/me/asks/waiting-count", class: noVersion, handler: "(*server).getAsksWaitingCount"},
	{route: "GET /api/v2/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	{route: "GET /api/v2/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	{route: "GET /api/v2/me/inbox", class: noVersion, handler: "(*server).listMyInboxV2"},
	{route: "GET /api/v2/me/marks", class: noVersion, handler: "(*server).listMarksV2"},
	{route: "GET /api/v2/me/marks/{kind}/{id}", class: noVersion, handler: "(*server).getMarkV2"},
	{route: "GET /api/v2/me/signins", class: noVersion, handler: "(*server).listSignInsV2"},
	{route: "GET /api/v2/me/threads", class: noVersion, handler: "(*server).listMyThreadsV2"},
	{route: "GET /api/v2/members", class: noVersion, handler: "(*server).listMembers"},
	{route: "GET /api/v2/merge-bot/groups", class: noVersion, handler: "(*server).getMergeBotGroups"},
	{route: "GET /api/v2/merge-bot/journal", class: noVersion, handler: "(*server).getMergeBotJournal"},
	{route: "GET /api/v2/merge-bot/shadow", class: noVersion, handler: "(*server).getMergeBotShadow"},
	{route: "GET /api/v2/merge-bot/staging", class: noVersion, handler: "(*server).getMergeBotStaging"},
	{route: "GET /api/v2/merge-bot/tree-checks", class: noVersion, handler: "(*server).getMergeBotTreeChecks"},
	{route: "GET /api/v2/merge-window/decisions", class: noVersion, handler: "(*server).getMergeWindowDecisions"},
	{route: "GET /api/v2/messages/{id}", class: noVersion, handler: "(*server).getMessageV2"},
	{route: "GET /api/v2/messages/{id}/corrections", class: noVersion, handler: "(*server).listMessageCorrectionsV2"},
	{route: "GET /api/v2/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheckV2"},
	{route: "GET /api/v2/nodes", class: noVersion, handler: "(*server).listPersonNodesV2"},
	// getOpenAPIV2 writes the OpenAPI document servedOpenAPI.load renders once from the mounted route declarations (renderV2OpenAPIDocument) and reads no table.
	{route: "GET /api/v2/openapi", class: noVersion, handler: "(*server).getOpenAPIV2"},
	{route: "GET /api/v2/priorities", class: noVersion, handler: "(*server).listPrioritiesV2"},
	{route: "GET /api/v2/priorities/{id}/acts", class: noVersion, handler: "(*server).listPriorityActsV2"},
	{route: "GET /api/v2/projects", class: noVersion, handler: "(*server).listProjectsV2"},
	{route: "GET /api/v2/projects/{key}/access", class: noVersion, handler: "(*server).getProjectAccess"},
	{route: "GET /api/v2/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTreeV2"},
	{route: "GET /api/v2/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSourcesV2"},
	// Returns latest_version_size, as the artifact reads do, and with include=text reaches documentText -> storedText/versionOfText + storedAskedText; refuses as_of so VersionAskedText is unreachable.
	{route: "GET /api/v2/projects/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listProjectArtifactsV2"},
	{route: "GET /api/v2/projects/{key}/asks/waiting-count", class: noVersion, handler: "(*server).getProjectAsksWaitingCount"},
	{route: "GET /api/v2/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	// Reads the event store's views alone (telemetry.Reader), which carry no version text.
	{route: "GET /api/v2/projects/{key}/delivery", class: noVersion, handler: "(*server).getProjectDelivery"},
	// Reads projects, project_access, access_group_members and people (projectExclusionRosterSQL).
	{route: "GET /api/v2/projects/{key}/exclusion-roster", class: noVersion, handler: "(*server).getProjectExclusionRoster"},
	// Shares readIssueListing, but Read.AsOf is asOfNoHistory (v2AsOf), so tasksAtTheCut is unreachable.
	{route: "GET /api/v2/projects/{key}/issues", class: noVersion, handler: "(*server).listProjectIssuesV2"},
	{route: "GET /api/v2/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v2/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	// Reads legion_observations alone (LegionObservationsCountQuery, LegionObservationsPageQuery), after legionProject's read of projects.
	{route: "GET /api/v2/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	{route: "GET /api/v2/projects/{key}/membership", class: noVersion, handler: "(*server).getProjectAccessAnswer"},
	{route: "GET /api/v2/projects/{key}/near-copy-checks", class: noVersion, handler: "(*server).listNearCopyChecksV2"},
	// Reads the event store's views alone (telemetry.Reader), which carry no version text.
	{route: "GET /api/v2/projects/{key}/pipeline", class: noVersion, handler: "(*server).getProjectPipeline"},
	{route: "GET /api/v2/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlansV2"},
	// The v1 read of several records under the v2 mount: each member is its single read's own answer (referenceRead).
	{route: "GET /api/v2/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	{route: "GET /api/v2/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceTargetsV2"},
	{route: "GET /api/v2/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferencesV2"},
	{route: "GET /api/v2/related-check-stats", class: noVersion, handler: "(*server).getRelatedCheckStatsV2"},
	{route: "GET /api/v2/repositories/{owner}/{repo}/app-installation", class: noVersion, handler: "(*server).getAppInstallation"},
	// Reads the base branch from GitHub and the pair from the conflict worker; no artifact or version.
	{route: "GET /api/v2/repositories/{owner}/{repo}/forward-merge", class: noVersion, handler: "(*server).getForwardMerges"},
	// Reads projects and issues (projectsNameRepositoryQuery), the snippet authority and cache rows (store.GitHubSnippets) and GitHub; no artifact or version.
	{route: "GET /api/v2/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
	{route: "GET /api/v2/search-coverage", class: noVersion, handler: "(*server).searchCoverage"},
	// Calls readSearchRecordItems -> refs.TargetNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v2/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	// Returns the present texts (searchPresentTexts); refuses as_of because Read.AsOf is asOfNoHistory (declaredRead -> v2AsOf).
	{route: "GET /api/v2/search-results", class: returnsVersionText, handler: "(*server).searchResultsV2"},
	{route: "GET /api/v2/server-processes", class: noVersion, handler: "(*server).listServerProcesses"},
	{route: "GET /api/v2/settings/credential-broker", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v2/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
	{route: "GET /api/v2/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
	{route: "GET /api/v2/settings/text-model", class: noVersion, handler: "(*server).getTextModelSetting"},
	{route: "GET /api/v2/source-maps/{file}", class: noVersion, handler: "(*server).getSourceMap"},
	{route: "GET /api/v2/users", class: noVersion, handler: "(*server).listUsersV2"},
	{route: "GET /api/v2/words", class: noVersion, handler: "(*server).getReaderWords"},
	// Reads workflow_tuples, workflow_nodes and issues (workflowChangesStatement).
	{route: "GET /api/v2/workflow-changes", class: noVersion, handler: "(*server).getWorkflowChanges"},
}

// handlerFuncName returns the package-local Go function name for handler (e.g. "(*server).getArtifact").
func handlerFuncName(handler any) string {
	fn := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimPrefix(name, "api.")
	return strings.TrimSuffix(name, "-fm")
}

// productionGETHandlers returns every non-hook GET row's dispatched handler name by "<method> <pattern>",
// read directly from routeRegistry (excluding TestHook declarations) and (&server{}).routeRows().
func productionGETHandlers() map[string]string {
	served := &server{}
	handlers := make(map[string]string)
	for _, decl := range routeRegistry {
		if decl.TestHook || decl.Method != http.MethodGet {
			continue
		}
		handlers[decl.Method+" "+decl.Pattern] = handlerFuncName(decl.Handler)
	}
	for _, row := range served.routeRows() {
		if row.Method != http.MethodGet {
			continue
		}
		name := handlerFuncName(row.Handler)
		for _, mounted := range mountRow(row) {
			handlers[mounted.Method+" "+mounted.Pattern] = name
		}
	}
	return handlers
}

// TestEveryGETRowIsClassifiedForVersionText holds the classification table (versionTextRoutes) to
// the production route table ((&server{}).routes(), which excludes test hooks because
// Deps.TestHooksEnabled is false). A GET row added to the server fails here until someone reads
// its handler and classes it, and an entry naming a removed route fails too.
func TestEveryGETRowIsClassifiedForVersionText(t *testing.T) {
	t.Parallel()

	// (&server{}).routes() mounts every /api/v1 declaration with TestHook == false and every
	// /api/v2 routeRow (at /api/v2 and, unless onlyV2, /api/v1), leaving out test hooks.
	mounted := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet {
			continue
		}
		mounted[route.Method+" "+route.Pattern] = true
	}
	if len(mounted) == 0 {
		t.Fatal("the production route table holds no GET route, so the walk read nothing")
	}

	handlers := productionGETHandlers()
	var problems []string
	seen := make(map[string]bool, len(versionTextRoutes))
	var returnsOnly, both, parsesOnly, metadata, none int

	for _, entry := range versionTextRoutes {
		if seen[entry.route] {
			problems = append(problems, entry.route+": listed more than once in versionTextRoutes")
			continue
		}
		seen[entry.route] = true

		if !mounted[entry.route] {
			problems = append(problems, entry.route+": in versionTextRoutes, but names no production GET row of the route table")
			continue
		}

		// Validate the entry's class flags.
		validFlags := returnsVersionText | parsesStoredVersion | versionMetadata | noVersion
		switch {
		case entry.class == 0 || entry.class&^validFlags != 0:
			problems = append(problems, entry.route+": invalid versionTextClass")
		case entry.class&(versionMetadata|noVersion) != 0 && entry.class != versionMetadata && entry.class != noVersion:
			problems = append(problems, entry.route+": versionMetadata and noVersion cannot combine with another class")
		}

		wantHandler := handlers[entry.route]
		if entry.handler == "" {
			problems = append(problems, entry.route+": missing handler name")
		} else if entry.handler != wantHandler {
			problems = append(problems, entry.route+": handler "+entry.handler+", route table dispatches to "+wantHandler)
		}

		switch entry.class {
		case returnsVersionText:
			returnsOnly++
		case returnsVersionText | parsesStoredVersion:
			both++
		case parsesStoredVersion:
			parsesOnly++
		case versionMetadata:
			metadata++
		case noVersion:
			none++
		}
	}

	for name := range mounted {
		if !seen[name] {
			problems = append(problems, name+": production GET row is not classified in versionTextRoutes (dispatches to "+handlers[name]+")")
		}
	}

	slices.Sort(problems)
	t.Logf("walked %d production GET rows (test hooks excluded): %d returnsVersionText (%d alone, %d also parsesStoredVersion), %d parsesStoredVersion alone, %d versionMetadata, %d noVersion",
		len(mounted), returnsOnly+both, returnsOnly, both, parsesOnly, metadata, none)
	if len(problems) > 0 {
		t.Errorf("versionTextRoutes has %d problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}
}
