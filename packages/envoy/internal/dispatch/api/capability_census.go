//go:build ignore

package api

const (
	apiPath          = "github.com/sjawhar/envoy/internal/dispatch/api"
	handlerErrorName = "api.server.writeHandlerError"
	notFoundName     = "github.com/jackc/pgx/v5.ErrNoRows"
	pgErrorName      = "github.com/jackc/pgx/v5/pgconn.PgError"
	cutEnd           = "store.endRead"
	atCallForm       = "ruleAtCallOf"
)

var Stops = Census{
	Walk:            walkStops,
	Sites:           siteStops,
	OneRow:          oneRowStops,
	Built:           builtStops,
	SameRead:        sameReadStops,
	Routes:          routeStops,
	AtCalls:         atCalls,
	AtCallReasons:   atCallReasons,
	Callbacks:       callbacks,
	Held:            stopsHeld,
	Origins:         unreadOrigins,
	RowIndependent:  rowIndependent,
	WriterReads:     writerReads,
	BindingStops:    bindingStops,
	JudgeStepCalls:  judgeStepCalls,
	LayerVerdicts:   layerVerdicts,
	StatusAnswerers: statusAnswerers,
	StatusReaders:   statusReaders,
	NoStatus:        noStatus,
	ServeHTTP:       serveHTTP,
	ResultOnly:      resultOnly,
	ThirdParty:      thirdParty,
	Calls:           depsCalls,
	Resolution:      resolutionWrites,
	Triggers:        resolutionTriggers,
	OutboundReads:   outboundReads,
	AtCut:           atCut,
	ValueMethods:    valueMethods,
	ResolutionCalls: resolutionCalls,
	BuiltReads:      builtReads,
	ParamSent:       paramSent,
	Views:           viewCalls,
	ReadFunctions:   readOnlyFunctions,
	CheckLayers: []string{
		"api.server.drainBeforeAnswer", "api.server.varyOnDisplayTreesLayer", "api.server.refuseLimitedToken", "api.server.asOfGate",
		"api.server.readV2QueryLayer", "api.server.refuseUnstorableParametersLayer", "api.server.resolveIDPrefixes", "api.server.withinSeenTarget",
		"api.server.refuseChangedLoginLayer", "api.server.writeNeedsASignedInPerson", "api.server.withinSessionScope",
		"api.server.holdToSight",
		"api.server.withinProjectScope", "api.server.gateDelegatedWriteLayer", "api.server.withinGoingRunLayer", "api.server.readV2BodyLayer",
		"api.server.gateCredentialCreationStates", "api.server.gateApproveOnlyStates", "api.server.gateV2Authorities",
		"api.server.readV2UploadLayer", "api.server.withinSeenDocument", "api.server.reportsContextEndLayer",
	},
	Seams:          testSeams,
	BatchCallbacks: batchCallbacks,
	UnsharedWork:   unsharedWork,
	Unfollowed:     unfollowedCalls,
	Renderings:     renderings,
	Admission:      admission,
	NotFoundReads:  notFoundReads,
	Mappings:       mappings,
	CarryHelpers:   carryHelpers,
	Translations:   carryTranslations,
	Results:        carryResults,
	Rewrites:       carryRewrites,
	Contexts:       carryContexts,
	DepsFields:     depsFields,
	MainHashes:     mainHashes,
	DepsReads:      depsReads,
	Implementers:   implementers,
	DocsReads:      nil,
	Joins:          nil,
	UnreadDeletes:  nil,
}

var viewCalls = map[string][]string{
	"ci_lane_serving": {}, "ci_receipt_uncovered": {}, "ci_repair_needs": {}, "graph_edges": {},
	"merge_window_current_file_lists": {}, "pull_request_serving_window_checks": {},
}

var readOnlyFunctions = []string{
	"artifact_review_carried_version", "artifact_review_named_version", "artifact_version_search", "artifact_version_text_sha256", "ask_search_suffix",
	"asks_approved_review_identity_readable", "backlink_ask_of_part", "block_id_key", "block_pointer_targets", "block_ref_listed",
	"check_states_issue_repo", "ci_evidence_repository_id", "ci_suite_current", "ci_suite_newest_attempt", "ci_suite_short",
	"ci_window_evidence_current", "ci_window_evidence_stamp", "decisions_documents", "issue_embedding_spec", "issue_embedding_text",
	"meaning_vectors_owner", "meaning_vectors_partition_name", "merge_bot_claim_candidates", "merge_bot_claimed_heads", "merge_bot_claimed_issue",
	"merge_bot_linked_issue", "owner_lock_fleet_read", "pull_request_head_in_repo", "pull_request_heads_moves_to", "search_coverage_issue_inputs",
	"search_document_text", "search_items_bm25_config", "search_items_bm25_min_bytes", "search_text", "session_clause_visible", "session_content_visible",
	"user_threads_login",
}
