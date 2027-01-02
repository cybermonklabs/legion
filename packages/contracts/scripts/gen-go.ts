import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, resolve } from "node:path";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SUBJECT_PREFIX,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WORK_LIMITS,
} from "../src/agent-stream";
import { AGENT_STREAM_TOOL_LIMITS } from "../src/agent-stream-tools";
import {
  ASSIGNEE_ACCEPTANCE_GENERATION,
  ASSIGNEE_ACCEPTANCE_KIND,
  ASSIGNEE_ACCEPTANCE_PLACE,
  ASSIGNEE_ACCEPTANCE_ROLE,
  ASSIGNEE_ACCEPTANCE_TASK,
} from "../src/assignee-acceptance";
import {
  BROKER_REQUEST_REASON_MAX,
  CAUSE_SESSION_PATTERN,
  CHECK_CI_CASES_ENDED,
  CHECK_CI_CASES_NOT_ENDED,
  CHECK_STATES_UNSETTLED,
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  DEFAULT_ISSUE_PAGE_LIMIT,
  DEFAULT_THREAD_PAGE_LIMIT,
  DELETED_POST_DELIVERY_ERROR,
  DELIVERY_ACCEPT_WINDOW_MS,
  DELIVERY_DUPLICATE_WINDOW_MS,
  DISPATCH_APPROVE_ONLY_TOKEN,
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_FILLED_THROUGH_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_AS_OF_SEARCH_NOT_FILLED,
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
  DISPATCH_DELEGATION_ONLY_TOKEN,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
  DISPATCH_EVENT_TYPES,
  DISPATCH_EXPLICIT_ONLY_SCOPES,
  DISPATCH_INVALID_AS_OF,
  DISPATCH_INVOCATION_DIGEST_HEADER,
  DISPATCH_INVOCATION_ID_HEADER,
  DISPATCH_LOGIN_CHANGED,
  DISPATCH_LOGIN_HEADER,
  DISPATCH_READ_ONLY_TOKEN,
  DISPATCH_SERVER_STARTED_SUBJECT,
  DISPATCH_SIGN_IN_REQUIRED,
  DISPATCH_SIGN_IN_SCOPES,
  DISPATCH_WEB_BUILD_HEADER,
  DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE,
  DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON,
  DOCUMENT_BUSY_CLOSE_CODE,
  DOCUMENT_BUSY_CLOSE_REASON,
  DOCUMENT_CLIENT_ID_MESSAGE_PREFIX,
  DOCUMENT_CLIENT_ID_PARAMETER,
  DOCUMENT_CLIENT_ID_REFUSED_CLOSE_REASON,
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_DELETED_CLOSE_REASON,
  DOCUMENT_NEEDS_REBUILD_CLOSE_REASON,
  DOCUMENT_NEWER_CONTENT_CLOSE_CODE,
  DOCUMENT_NEWER_CONTENT_CLOSE_REASON,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_SCHEMA_CLOSE_CODE,
  DOCUMENT_SCHEMA_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_TOO_LARGE_CLOSE_REASON,
  DOCUMENT_TOO_TANGLED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
  EPOCH_NOT_RAISED_CODE,
  FENCE_BUSY_CODE,
  FENCE_NOT_CHECKED_CODE,
  GITHUB_SNIPPET_REPOSITORY_ID_HEADER,
  GITHUB_SNIPPET_VALIDITY_MS_HEADER,
  HANDOFF_BODIES_MAX_BYTES,
  HANDOFF_BODIES_MAX_IDS,
  HIDDEN_DELIVERY_CAUSE,
  HISTORICAL_TREE_BOUNDARIES,
  HISTORICAL_TREE_CONTENTS,
  HISTORICAL_TREE_MEMBER_CLASSES,
  HISTORICAL_TREE_MEMBERSHIPS,
  HISTORICAL_TREE_PARTS,
  HISTORICAL_TREE_REASONS,
  HISTORICAL_TREE_SHAPES,
  HISTORY_BLOCK_ID_PREFIX,
  HISTORY_IDENTITY_RULE,
  HISTORY_PROJECTION_ID_PATTERN,
  type HistoricalTreeShapeRule,
  ID_AMBIGUOUS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_INVALID,
  IDEMPOTENCY_KEY_MAX,
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_KEY_TTL_MS,
  IDEMPOTENCY_LEASE_MS,
  IDEMPOTENCY_REPLAYED_HEADER,
  IDEMPOTENCY_RUN_LIMIT_MS,
  ISSUE_CHECKS_CHANGED,
  ISSUE_CHECKS_NOT_PASSING,
  ISSUE_CHECKS_UNREADABLE,
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  ISSUE_CLOSE_BASIS_CHANGED,
  ISSUE_LABEL_MAX,
  ISSUE_TITLE_MAX,
  JSON_REQUEST_MAX_BYTES,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  KNOWN_SESSIONS_MAX,
  LEGION_EPOCH_HEADER,
  LIVE_SOCKET_BUILD_RETIRED_CLOSE,
  LIVE_SOCKET_MAX_AGE_CLOSE,
  LIVE_SOCKET_MAX_AGE_MS,
  LIVE_SOCKET_MAX_SUBSCRIPTIONS,
  LIVE_SOCKET_MIN_AGE_MS,
  LIVE_SOCKET_WEB_BUILD_PARAM,
  MARKDOWN_DOCUMENT_MAX_BYTES,
  MARKDOWN_DOCUMENT_TOO_LARGE,
  MAX_BROADCAST_RECIPIENTS,
  MAX_ISSUE_ADVANCES,
  MAX_ISSUE_BLOCKERS,
  MAX_ISSUE_COMPONENTS,
  MAX_ISSUE_LABELS,
  MAX_ISSUE_PAGE_LIMIT,
  MAX_THREAD_PAGE_LIMIT,
  NO_LIVE_SESSION,
  NO_REQUIREMENTS_GAP,
  NO_ROUTE_RETRY_DELAYS_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  POSSIBLY_DELIVERED_CAUSES,
  POST_HISTORY_PAGE_LIMIT,
  PRIORITY_ID_MAX,
  PROJECT_NAME_MAX,
  RECEIPT_TIMEOUT_CAUSE,
  REFERENCE_TARGETS_MAX,
  RESULT_CARRY_REASON_MAX,
  ROLE_HOLDERS_CHANGED_CODE,
  ROLE_SEND_UNCONFIRMED_CAUSE,
  ROLE_SEND_UNREAD_CAUSE,
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_OPERATOR_EXCLUDE,
  SEARCH_OPERATOR_OR,
  SEARCH_OPERATOR_PHRASE,
  SESSION_WRITES_SINCE_HUMAN_MAX,
  SPEC_CHECK_OBSERVED_CUT_NOTE,
  SPEC_CHECK_OBSERVED_END,
  SPEC_CHECK_OBSERVED_MAX,
  SPEC_CHECK_OBSERVED_START,
  SPEC_CHECK_RESULT_BOUND_MS,
  STALE_EPOCH_CODE,
  STORE_UNCONFIRMED_CAUSE,
  TEXT_REFUSAL_HEADER,
  UNCOUNTED_IMAGE_ATTRIBUTES,
  USER_TURN_ACCEPT_TIMEOUT_MS,
  WITHHELD_EVENT_TYPE,
} from "../src/dispatch-api";
import {
  ASK_COMPARISON_LIMIT_MS,
  DISPATCH_AGENT_HISTORY_PROBE_HEADER,
  DISPATCH_FILE_PICKER_UPLOAD_SOURCE,
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
  DISPATCH_TIMING_POST_ROUTES,
  DISPATCH_UPLOAD_SOURCE_FIELD,
  DISPATCH_WEB_BROWSER_HEADER,
  DISPATCH_WEB_CAPABILITIES_HEADER,
  DISPATCH_WEB_READ_HEADER,
  DISPATCH_WEB_READS,
  DISPATCH_WEB_TAB_HEADER,
  MINUTES_ATTRIBUTE_MAX,
  PUSH_DEVICE_LABEL_MAX_RUNES,
  SOCKET_WEB_BROWSER_PARAM,
  SOCKET_WEB_TAB_PARAM,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
  WEB_CAPABILITY_SEND_AT_COMMIT,
  WEB_CAPABILITY_UNSUBSCRIBE_REQUEST,
} from "../src/dispatch-api-limits";
import {
  COMMIT_ID_FORMATS,
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
  COMMIT_ID_SHA1,
  COMMIT_ID_SHA256,
  DISPATCH_BLOCK_UNITS,
  DISPATCH_EVENT_BODY_MAX,
  DISPATCH_HANDOFF_BODY_MAX,
  DISPATCH_ITEM_BLOCKS,
  HANDOFF_PHASE_PATTERN,
  HANDOFF_PHASE_RULE_WORDS,
  MAX_COMMENT_MENTIONS,
  PLAN_INPUT_CODE,
  PLAN_OTHER_ISSUE_CODE,
  PLANNED_STEP_STATES,
  PROJECT_KEY_RULE,
  SEARCH_KIND_DEPTH,
  SEARCH_OWN_WINDOW_COMMENT_WINDOWS,
  SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS,
  SEARCH_QUERY_HINT,
  SEARCH_QUERY_MAX,
  SEARCH_RANKED_WORDS_MAX,
  SEARCH_TOTAL_CAP,
  STEP_AGENT_TEXT_PATTERN,
  STEP_AGENT_TEXT_RULE_WORDS,
  STEP_ANSWERS_MAX,
  STEP_INPUT_CODE,
  STEP_KINDS,
  STEP_OTHER_ISSUE_CODE,
  STEP_RESULTS,
  STEP_TASK_MAX,
  STEP_TASK_PATTERN,
  STEP_TASK_RULE_WORDS,
  STEP_WRITER_CODE,
} from "../src/dispatch-tools";
import {
  ISSUE_NUMBER_SHAPE,
  PROJECT_KEY_PATTERN,
  PROJECT_NUMBER_SHAPE,
} from "../src/dispatch-tools-constants";
import { GITHUB_PUSH_FORCED_FIELD, MINTED_DEDUPE_KEY_PATTERN } from "../src/envelope";
import {
  BUS_UNANSWERED_PREFIX,
  LISTENER_CALL_ATTEMPTS,
  LISTENER_CALL_RETRY_DELAY_MS,
  LISTENER_CALL_TIMEOUT_MS,
  SESSION_HEARTBEAT_MS,
  SESSION_LIVE_WINDOW_MS,
} from "../src/envoy-session";
import {
  GOING_ANSWER_WORD_MAX,
  GOING_ERROR_ANSWER_DID_NOT_ARRIVE,
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
  GOING_ERROR_SEARCH_FAILED,
  GOING_ERROR_SERVER_BUSY,
  GOING_ERROR_SERVER_RESTARTED,
  GOING_EVENT_CHANGED,
  GOING_EVENT_CUT,
  GOING_EVENT_END,
  GOING_EVENT_ERROR,
  GOING_EVENT_ITEM,
  GOING_EVENT_NONE,
  GOING_EVENT_REPLACE,
  GOING_EVENT_TEXT,
  GOING_EVENT_WAIT,
  GOING_HIT_RUNE_MAX,
  GOING_MODEL_CALL_MAX,
  GOING_REQUEST_RUNE_MAX,
  GOING_REQUEST_TTL_MS,
  GOING_RUN_HEADER,
  GOING_RUN_MS,
  GOING_SEARCH_MAX,
  GOING_WORDS_MAX,
} from "../src/going";
import { WORKER_TEXT_SHA256_PATTERN } from "../src/legion-api";
import {
  controllerToken,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
  roleTopic,
} from "../src/legion-roles";
import {
  AGENT_TOPIC_PREFIX,
  agentSubject,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  DISPATCH_RECORD_TOPIC_PREFIX,
  dispatchDocumentSubject,
  dispatchIssueSubject,
  dispatchProjectSubject,
  dispatchRecordSubject,
  GITHUB_CI_KIND,
  GITHUB_CI_REPAIR,
  githubCIRepairSubject,
  githubFilter,
  keptRoleSubject,
  LEGION_WORKER_SUFFIX,
  legacyAgentSubject,
  legacyDispatchIssueSubject,
  legionControllerNoticeSubject,
  legionStateSubject,
  legionWakeSubject,
  legionWorkerSubject,
  MESSAGE_NOT_SENT_PREFIX,
  mergeBotRunSubject,
  NO_PROJECT,
  PRIVATE_PREFIX,
  roleSubject,
  SHORT_TOPIC_NAMESPACES,
  SUBJECT_MAX_BYTES,
  SUBJECT_SEGMENT_REPLACED,
  uncapturedTopicWarning,
} from "../src/subject";
import {
  integerRule,
  readEnvelopeSchema,
  renderEnvelopeDecoderGo,
  renderEnvelopeReaderGo,
  renderEnvelopeTypescript,
} from "./gen-envelope";
import { renderDaemonStateGo } from "./gen-go-daemon-state";
import {
  renderDispatchFrameSchema,
  renderDispatchFrameSchemaGo,
  renderDispatchFrameVerdicts,
} from "./gen-go-dispatch-frame";
import { renderEnvoyDispatchEndpointsGo } from "./gen-go-envoy-dispatch-endpoints";
import { renderEnvoyNativeCopyGo } from "./gen-go-envoy-native-copy";
import { renderEnvoyNativeFanoutGo } from "./gen-go-envoy-native-fanout";
import { renderEnvoyNativeFramesGo } from "./gen-go-envoy-native-frames";
import { renderEnvoyNativeHeartbeatGo } from "./gen-go-envoy-native-heartbeat";
import { renderEnvoyNativeNumbers } from "./gen-go-envoy-native-numbers";
import { renderEnvoyNativeRecordsGo } from "./gen-go-envoy-native-records";
import { renderEnvoyNativeRoleCallsGo } from "./gen-go-envoy-native-role-calls";
import { renderEnvoyNativeRoleChainGo } from "./gen-go-envoy-native-role-chain";
import { renderEnvoyNativeRoleQuestionGo } from "./gen-go-envoy-native-role-question";
import { renderEnvoyNativeRoleServiceGo } from "./gen-go-envoy-native-role-service";
import { renderEnvoyNativeRolesGo } from "./gen-go-envoy-native-roles";
import { renderEnvoyNativeSessionListGo } from "./gen-go-envoy-native-session-list";
import { renderEnvoyNativeSessionMailGo } from "./gen-go-envoy-native-session-mail";
import { renderEnvoyNativeSessionReadGo } from "./gen-go-envoy-native-session-read";
import { renderEnvoyNativeSessionSendGo } from "./gen-go-envoy-native-session-send";
import { renderEnvoyNativeSubjectsGo } from "./gen-go-envoy-native-subjects";
import { renderEnvoyNativeTokenGo } from "./gen-go-envoy-native-token";
import { renderLauncherGo, renderLauncherTypescript } from "./gen-go-launcher";
import { renderLegionProjectTokenGo } from "./gen-go-legion-project-token";
import { renderLegionWakeReportGo } from "./gen-go-legion-wake-report";
import { renderDispatchTools } from "./gen-go-tools";
import {
  blockComment,
  goASCIIString,
  goConcat,
  goNamedValues,
  splitAtSentinels,
} from "./gen-go-words";

type ScalarKind = "string" | "integer" | "boolean";

type Prop = {
  type?: ScalarKind | "array" | "object";
  enum?: (string | boolean)[];
  minLength?: number;
  minimum?: number;
  maximum?: number;
  properties?: Record<string, Prop>;
  required?: string[];
  items?: Prop;
  additionalProperties?: Prop | false;
  "x-go-type"?: string;
  "x-time"?: string;
};

type Schema = {
  type: "object";
  required?: string[];
  properties: Record<string, Prop>;
  additionalProperties?: boolean;
};

const envelopeFile = resolve(import.meta.dir, "../schemas/envelope.schema.json");
const blockSchemaFile = resolve(import.meta.dir, "../schemas/block-schema.schema.json");
const launcherFile = resolve(import.meta.dir, "../schemas/launcher.schema.json");
const dashboardPagesFile = resolve(import.meta.dir, "../src/dashboard-pages.json");

const map = {
  string: "string",
  integer: "int64",
  boolean: "bool",
} satisfies Record<ScalarKind, string>;

const projectSentinel = "zzprojectzz";
const [legionNoticeTopicPrefix, controllerNoticeSuffix] = splitAtSentinels(
  legionControllerNoticeSubject(projectSentinel),
  projectSentinel
);
const controllerRoleToken = goConcat(
  splitAtSentinels(controllerToken(projectSentinel), projectSentinel),
  ["project"]
);
const topicSentinel = "zztopiczz";
const sessionSentinel = "zzsessionzz";
const uncapturedTopicWarningText = goConcat(
  splitAtSentinels(
    uncapturedTopicWarning(topicSentinel, sessionSentinel),
    topicSentinel,
    sessionSentinel
  ),
  ["topic", "sessionID"]
);

const issueSentinel = "zzissuezz";
const typeSentinel = "zztypezz";
const slugSentinel = "zzslugzz";
const filterSentinel = "zzfilterzz";
const dispatchDocumentSubjectText = goConcat(
  splitAtSentinels(
    dispatchDocumentSubject(projectSentinel, slugSentinel, typeSentinel),
    projectSentinel,
    slugSentinel,
    typeSentinel
  ),
  ["project", "slug", "typ"]
);
const dispatchProjectSubjectText = goConcat(
  splitAtSentinels(
    dispatchProjectSubject(projectSentinel, typeSentinel),
    projectSentinel,
    typeSentinel
  ),
  ["project", "typ"]
);
const githubFilterText = goConcat(splitAtSentinels(githubFilter(filterSentinel), filterSentinel), [
  "pattern",
]);
const roleSentinel = "zzrolezz";
const dispatchIssueSubjectText = goConcat(
  splitAtSentinels(
    dispatchIssueSubject(projectSentinel, issueSentinel, typeSentinel),
    projectSentinel,
    issueSentinel,
    typeSentinel
  ),
  ["project", "issueKey", "typ"]
);
const dispatchRecordSubjectText = goConcat(
  splitAtSentinels(
    dispatchRecordSubject(projectSentinel, issueSentinel, typeSentinel),
    projectSentinel,
    issueSentinel,
    typeSentinel
  ),
  ["project", "issueKey", "typ"]
);
const agentSubjectText = goConcat(
  splitAtSentinels(
    agentSubject(projectSentinel, sessionSentinel),
    projectSentinel,
    sessionSentinel
  ),
  ["project", "session"]
);
const legacyAgentSubjectText = goConcat(
  splitAtSentinels(legacyAgentSubject(sessionSentinel), sessionSentinel),
  ["session"]
);
const legacyDispatchIssueSubjectText = goConcat(
  splitAtSentinels(
    legacyDispatchIssueSubject(issueSentinel, typeSentinel),
    issueSentinel,
    typeSentinel
  ),
  ["issueKey", "typ"]
);
const roleSubjectText = goConcat(
  splitAtSentinels(roleSubject(projectSentinel, roleSentinel), projectSentinel, roleSentinel),
  ["project", "role"]
);
const roleTopicText = goConcat(splitAtSentinels(roleTopic(roleSentinel), roleSentinel), ["token"]);
const keptRoleSubjectText = goConcat(
  splitAtSentinels(keptRoleSubject(roleSentinel), roleSentinel),
  ["role"]
);
const ownerSentinel = "zzownerzz";
const repoSentinel = "zzrepozz";
const githubCIRepairSubjectText = goConcat(
  splitAtSentinels(githubCIRepairSubject(ownerSentinel, repoSentinel), ownerSentinel, repoSentinel),
  ["SanitizeSubjectSegment(owner)", "SanitizeSubjectSegment(repo)"]
);
const legionWakeSubjectText = goConcat(
  splitAtSentinels(legionWakeSubject(projectSentinel), projectSentinel),
  ["token"]
);
const legionStateSubjectText = goConcat(
  splitAtSentinels(legionStateSubject(projectSentinel), projectSentinel),
  ["token"]
);
const legionWorkerSubjectText = goConcat(
  splitAtSentinels(legionWorkerSubject(projectSentinel), projectSentinel),
  ["token"]
);
const mergeBotRunSubjectText = goConcat(
  splitAtSentinels(
    mergeBotRunSubject(projectSentinel, typeSentinel),
    projectSentinel,
    typeSentinel
  ),
  ["token", "event"]
);

const checkCICaseJobRecorded = CHECK_CI_CASES_ENDED.find((ciCase) => ciCase === "job_recorded");
if (checkCICaseJobRecorded === undefined) {
  throw new Error(
    "CHECK_CI_CASES_ENDED holds no job_recorded: the generator writes it into Go as CheckCICaseJobRecorded"
  );
}

const keep = `func ValidateWire(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, field := range []string{"in_reply_to", "supersedes", "urgency", "expects_reply"} {
		if err := validateWireNonEmpty(fields, field, field); err != nil {
			return err
		}
	}
	senderRaw, found := fields["sender"]
	if !found {
		return nil
	}
	var sender map[string]json.RawMessage
	if err := json.Unmarshal(senderRaw, &sender); err != nil {
		return err
	}
	return validateWireNonEmpty(sender, "session_id", "sender.session_id")
}

func validateWireNonEmpty(fields map[string]json.RawMessage, field, path string) error {
	raw, found := fields[field]
	if !found {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value == "" {
		return fmt.Errorf("%s must not be empty", path)
	}
	return nil
}

const AgentTopicPrefix = ${JSON.stringify(AGENT_TOPIC_PREFIX)}
const RoleTopicPrefix = "notifications.role."

// ShortTopicNamespaces are the first words of a topic that an agent may name without "notifications.".
// Generated from SHORT_TOPIC_NAMESPACES in packages/contracts.
var ShortTopicNamespaces = []string{${SHORT_TOPIC_NAMESPACES.map((name) => JSON.stringify(name)).join(", ")}}

// DispatchIssueTopicPrefix begins every issue's event, in either form. Generated from
// DISPATCH_ISSUE_TOPIC_PREFIX in packages/contracts.
const DispatchIssueTopicPrefix = ${JSON.stringify(DISPATCH_ISSUE_TOPIC_PREFIX)}

// DispatchRecordTopicPrefix begins each issue's record subjects.
const DispatchRecordTopicPrefix = ${JSON.stringify(DISPATCH_RECORD_TOPIC_PREFIX)}

// PrivatePrefix begins a private project's physical subject wrapper.
const PrivatePrefix = ${JSON.stringify(PRIVATE_PREFIX)}

const DispatchServerStartedSubject = ${JSON.stringify(DISPATCH_SERVER_STARTED_SUBJECT)}

// NoProject is the project token of a message name that belongs to no project: an agent message
// or a role lane outside every project. No project key (ProjectKeyPattern) can be it. Generated
// from NO_PROJECT in packages/contracts.
const NoProject = ${JSON.stringify(NO_PROJECT)}

// GithubTopicPrefix begins every GitHub subject, before the repository's owner and name.
const GithubTopicPrefix = "notifications.github."

// LegionNoticeTopicPrefix opens every Legion daemon notice subject, ControllerNoticeSuffix ends
// the one subject of that family naming a project's controller rather than an issue, so project
// <p>'s notice lane is LegionNoticeTopicPrefix + <p> + ControllerNoticeSuffix, and
// ControllerRoleToken is the Legion role token whose holder that lane is for. Generated from
// legionControllerNoticeSubject and controllerToken in packages/contracts: a rename there that Go
// did not follow would leave the listener refusing the holder's registration of its own lane
// (bus.ReachesPrivateStreamSubject would read a role token no claim names) and the controller
// would receive no notice, with nothing else failing.
const LegionNoticeTopicPrefix = ${JSON.stringify(legionNoticeTopicPrefix)}
const ControllerNoticeSuffix = ${JSON.stringify(controllerNoticeSuffix)}

func ControllerRoleToken(project string) string {
	return ${controllerRoleToken}
}

// MessageNotSentPrefix opens the error of the 503 POST /v1/messages/send and POST
// /v1/messages/publish answer for a message the listener never published: one the bus refused
// before it sent anything, because the deployed stream does not capture a topic this build stores
// (bus.ErrSubjectNotDeployed), a send whose lookup of its idempotency_key's message id got no
// answer, and one refused because the listener is at the end of its stop. Nothing was stored, and
// the same message may be sent again: after a refused topic once the stream captures it, after a
// stop once a listener runs. Generated from MESSAGE_NOT_SENT_PREFIX in packages/contracts, which
// envoy-client's transport reads to tell this answer from a 5xx after which the message may have
// been stored, so the listener and the client cannot word it apart.
const MessageNotSentPrefix = ${JSON.stringify(MESSAGE_NOT_SENT_PREFIX)}

// DeliveryDuplicateWindow is how long a repeated delivery is recognised as a duplicate, by the
// notification stream and by every host that reads it. Generated from
// DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts, whose doc comment says which repeats this
// window drops, so the stream, the hosts and the dashboard read one number.
const DeliveryDuplicateWindow = ${DELIVERY_DUPLICATE_WINDOW_MS} * time.Millisecond

// DeliveryAcceptWindowInterval is how long after an attempt opens Dispatch takes a session's
// accept of it as fresh, as a Postgres interval. A later accept is refused (409 ACCEPT_STALE) for a
// connected-only message or a session switch, and otherwise unless the session proves it was
// handed the message within the last minute. Generated from DELIVERY_ACCEPT_WINDOW_MS in
// packages/contracts, which the agent live view also reads: in the page that sent a person's Send,
// it decides how long the Send waits below the session's streamed rows while no row carries it.
const DeliveryAcceptWindowInterval = "${DELIVERY_ACCEPT_WINDOW_MS} milliseconds"

// IssueClaimUnresponsiveGrace is how long an issue claim is held for a holder the Envoy registry
// calls unresponsive: a session that missed its heartbeats keeps the issue it is working until it
// was last seen longer ago than this, and only then may another agent take or release the claim
// without a person's force. Generated from ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS in
// packages/contracts, whose doc comment states the rule, so the server's refusal and the wait a
// client predicts are one number.
const IssueClaimUnresponsiveGrace = ${ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS} * time.Millisecond

// MintedDedupeKeyPattern is the shape of a dedupe key minted once for its message, by the listener
// or by the shared transport's idempotency key, which DedupeKeyNamesTheUpstreamEvent counts as
// naming its event. Generated from MINTED_DEDUPE_KEY_PATTERN in packages/contracts, which the
// hosts' dedupe reads too, so the stream and the hosts answer one question the same way.
const MintedDedupeKeyPattern = ${JSON.stringify(MINTED_DEDUPE_KEY_PATTERN)}

// GithubPushForcedField is the optional force flag in the GitHub push payload.
const GithubPushForcedField = ${JSON.stringify(GITHUB_PUSH_FORCED_FIELD)}

// ReceiptTimeoutCause is what a delivery attempt records when the listener never answered its
// send. Generated from RECEIPT_TIMEOUT_CAUSE in packages/contracts so the string Dispatch writes
// and the string the dashboard keys its retry wording on cannot drift apart.
const ReceiptTimeoutCause = ${JSON.stringify(RECEIPT_TIMEOUT_CAUSE)}

// NoLiveSession opens the listener's refusal of a session it will not answer for ("no live
// session <id>", noLiveSession in cmd/listener) and is the failure Dispatch records for such a
// session itself. Generated from NO_LIVE_SESSION in packages/contracts so the listener, Dispatch
// and every reader that keys on the words spell them once.
const NoLiveSession = ${JSON.stringify(NO_LIVE_SESSION)}

// CauseSessionPattern matches where a stored delivery cause calls the agent a session: "${"$"}{1} agent"
// in place of a match gives the words of a reader. The server gives it Dispatch's own sentences
// alone. The page and the dispatch command also read causes with another program's words, so they
// leave session before one of a closed list of nouns, but not after "no live", where an id follows,
// and they name the agent before an id and in a listener's refusal of a mode. Generated from CAUSE_SESSION_PATTERN in packages/contracts.
const CauseSessionPattern = ${JSON.stringify(CAUSE_SESSION_PATTERN)}

// NoRequirementsGap is what a spec's coverage answers for a spec that marks no statement.
// Generated from NO_REQUIREMENTS_GAP in packages/contracts, which the dispatch command compares with.
const NoRequirementsGap = ${JSON.stringify(NO_REQUIREMENTS_GAP)}

// DeletedPostDeliveryError is what a delete settles each send of its post still pending with.
// Generated from DELETED_POST_DELIVERY_ERROR in packages/contracts so the string Dispatch writes
// and the string the dashboard reads a delete's receipts and attempts by cannot drift apart.
const DeletedPostDeliveryError = ${JSON.stringify(DELETED_POST_DELIVERY_ERROR)}

// StoreUnconfirmedCause is what a delivery attempt records when the listener answered its send
// 503 with the code that says the message may be stored (listenerwire.CodeMaybeStored). Generated
// from STORE_UNCONFIRMED_CAUSE in packages/contracts so the string Dispatch writes and the string
// the dashboard keys its retry wording on cannot drift apart.
const StoreUnconfirmedCause = ${JSON.stringify(STORE_UNCONFIRMED_CAUSE)}

// KeptForwardUnconfirmedCause is what a delivery attempt of a post to a role records when the copy
// the listener kept for the role ended after a forward of it to the role's holder began and was
// never confirmed (bus.KeptCopyExpiry.ForwardUnconfirmed). Generated from
// KEPT_FORWARD_UNCONFIRMED_CAUSE in packages/contracts so the string Dispatch writes and the
// string the dashboard keys its retry wording on cannot drift apart.
const KeptForwardUnconfirmedCause = ${JSON.stringify(KEPT_FORWARD_UNCONFIRMED_CAUSE)}

// HiddenDeliveryCause is the reason of a failed delivery for a reader who may not see the agent.
// Generated from HIDDEN_DELIVERY_CAUSE in packages/contracts so the string Dispatch writes and the
// string the dashboard keys its retry wording on cannot drift apart.
const HiddenDeliveryCause = ${JSON.stringify(HIDDEN_DELIVERY_CAUSE)}

// MaxBroadcastRecipients is the most sessions one broadcast sends to. Generated from
// MAX_BROADCAST_RECIPIENTS in packages/contracts so the server's limit and the dashboard's
// cannot drift apart.
const MaxBroadcastRecipients = ${MAX_BROADCAST_RECIPIENTS}

// MaxCommentMentions is the most delivery targets one comment may mention. Generated from
// MAX_COMMENT_MENTIONS in packages/contracts so the server, comment tool and Inbox agree.
const MaxCommentMentions = ${MAX_COMMENT_MENTIONS}

// KnownSessionsMax is the most session ids one GET /api/v1/agents/known names. Generated from
// KNOWN_SESSIONS_MAX in packages/contracts so the server's refusal and the dashboard's batches
// cannot drift apart.
const KnownSessionsMax = ${KNOWN_SESSIONS_MAX}

// ReferenceTargetsMax is the most references one GET /api/v1/reference-targets may name. Generated
// from REFERENCE_TARGETS_MAX in packages/contracts so the server's refusal and the dashboard's
// batches are one number.
const ReferenceTargetsMax = ${REFERENCE_TARGETS_MAX}

// HandoffBodiesMaxIDs is the most handoff ids one GET /api/v1/issues/{key}/handoffs/bodies names.
// Generated from HANDOFF_BODIES_MAX_IDS in packages/contracts so the server's refusal and the
// page's batches are one number.
const HandoffBodiesMaxIDs = ${HANDOFF_BODIES_MAX_IDS}

// HandoffBodiesMaxBytes is the most bytes the entries of one GET
// /api/v1/issues/{key}/handoffs/bodies answer come to, each entry's body as a JSON string as the
// encoder sends it and its field trees where it carries them; the first id asked is answered
// whatever its size. Generated from HANDOFF_BODIES_MAX_BYTES in packages/contracts so the route
// and the page's loader read one number.
const HandoffBodiesMaxBytes = ${HANDOFF_BODIES_MAX_BYTES}

// MinutesAttributeMax is the most minutes a write may set a typed block's minutes attribute to, a
// plan task's size among them, and a write sets at least one. Generated from MINUTES_ATTRIBUTE_MAX
// in packages/contracts so the server's refusal and the document editor's are one number.
const MinutesAttributeMax = ${MINUTES_ATTRIBUTE_MAX}

// SearchQueryMax is the longest GET /api/v1/search query, in UTF-16 units. Generated from
// SEARCH_QUERY_MAX in packages/contracts so the server's refusal and the \`dispatch search\`
// command's cannot drift apart.
const SearchQueryMax = ${SEARCH_QUERY_MAX}

// SearchQueryHint follows a refusal over SearchQueryMax, saying what to send instead. Generated
// from SEARCH_QUERY_HINT in packages/contracts so the server and the tool word it once.
const SearchQueryHint = ${JSON.stringify(SEARCH_QUERY_HINT)}

// ProjectKeyRule says the project-key pattern's rule in words; every refusal of a key that is not
// a project key gives it. Generated from PROJECT_KEY_RULE in packages/contracts so the server and
// the tool word it once.
const ProjectKeyRule = ${JSON.stringify(PROJECT_KEY_RULE)}

// ProjectKeyPattern is a whole project key, as the server creates them and the projects.key check
// constraint holds. Generated from PROJECT_KEY_PATTERN in packages/contracts, which the dispatch
// command checks a key against, so the two accept the same keys.
const ProjectKeyPattern = ${JSON.stringify(PROJECT_KEY_PATTERN.source)}

// SearchKindDepth is how many of its best matches each kind of content puts into a list of
// GET /api/v1/search that is cut by kind; a match that no list holds counts in the total and no
// offset returns it. Generated from SEARCH_KIND_DEPTH in packages/contracts.
const SearchKindDepth = ${SEARCH_KIND_DEPTH}

// SearchRankedWordsMax is the most different words that the keyword half of a search of the present
// ranks by. Generated from SEARCH_RANKED_WORDS_MAX in packages/contracts so the server's limit and the
// one that the \`dispatch search\` command's help names are one number.
const SearchRankedWordsMax = ${SEARCH_RANKED_WORDS_MAX}

// SearchTotalCap is how many items a search of the present (GET /api/v1/search) counts at most:
// the items that match the query under every narrowing of the search and the reader's visibility,
// those that hold a word the query ranks by and meet the conditions it writes, or, where it ranks by
// no word (the -ferry), those that meet its conditions; a query with neither counts none. Past it
// total_capped is true, and total is the cap and the reachable hits that count leaves out, so it
// may exceed the cap. A count that runs out of the search's time also sets total_capped, and total is
// then the reachable hits. Generated from SEARCH_TOTAL_CAP in packages/contracts so the server's count
// and the \`dispatch search\` command's account of it cannot drift apart.
const SearchTotalCap = ${SEARCH_TOTAL_CAP}

// SearchOwnWindowDocumentWindows is the document window budget of a meaning search of the
// present: the most document vectors one search reads to rank its keyword-matched documents with
// the meaning of their own windows. To decide which documents fit, the search counts at most one
// window more than this of the windows the reader may see; a window the reader may not see is
// inspected and not counted. Generated from SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS in
// packages/contracts so the server's budget and the tools' account of it cannot drift apart.
const SearchOwnWindowDocumentWindows = ${SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS}

// SearchOwnWindowCommentWindows is the comment window budget of a meaning search of the present,
// apart from the document one. Generated from SEARCH_OWN_WINDOW_COMMENT_WINDOWS in
// packages/contracts.
const SearchOwnWindowCommentWindows = ${SEARCH_OWN_WINDOW_COMMENT_WINDOWS}

// SearchDegradedEmbedderUnavailable is GET /api/v1/search's SearchResponse.degraded value when
// the meaning half did not run for this request, because no query embedding came back or because
// every meaning-search slot stayed held through the search's short wait for one, and search fell
// back to keyword-only ranking. A busy search shares it because every released client reads it as
// keyword-only (packages/envoy-client's search-answer.test.ts holds that); its search record tells
// the two apart by its shape (the api package's searchShapeKeywordDegraded and
// searchShapeKeywordBusy).
// Generated from SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE in packages/contracts so the string
// Dispatch writes and the string search-answer.ts compares against cannot drift apart.
const SearchDegradedEmbedderUnavailable = ${JSON.stringify(SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE)}

// SearchDegradedMeaningTimeout marks keyword results after the meaning statement timed out.
const SearchDegradedMeaningTimeout = ${JSON.stringify(SEARCH_DEGRADED_MEANING_TIMEOUT)}

// SearchDegradedIndexesBuilding marks the answer of a search of the present that ran while a
// search index it reads was missing or still being built: it answered from the indexes that were
// built; runSearch marks the answer. An answer already marked for its meaning half keeps that
// mark. Generated from SEARCH_DEGRADED_INDEXES_BUILDING.
const SearchDegradedIndexesBuilding = ${JSON.stringify(SEARCH_DEGRADED_INDEXES_BUILDING)}

// SearchDegradedMeaningPartial marks the answer of a search of the present whose meaning half
// left out a slice: a document or comment slice whose graph no search may walk yet, a slice whose
// walk outran its share of the search's time, a failed reach read or a graph a rebuild swapped in
// (the api package's meaningQueue.degraded, whose causes the search record keeps).
// runMeaningSearch marks the answer, and SearchDegradedIndexesBuilding does not replace the mark.
// Generated from SEARCH_DEGRADED_MEANING_PARTIAL.
const SearchDegradedMeaningPartial = ${JSON.stringify(SEARCH_DEGRADED_MEANING_PARTIAL)}

// SearchOperatorPhrase, SearchOperatorOr and SearchOperatorExclude are the operator forms
// GET /api/v1/search reads in a person's words and names in its answer's query.operators: a
// quoted phrase, the OR between two words, and a -word it leaves out. Generated from
// SEARCH_OPERATOR_PHRASE, SEARCH_OPERATOR_OR and SEARCH_OPERATOR_EXCLUDE in packages/contracts so
// the strings Dispatch answers and the strings a client reads them by cannot drift apart.
const (
	SearchOperatorPhrase  = ${JSON.stringify(SEARCH_OPERATOR_PHRASE)}
	SearchOperatorOr      = ${JSON.stringify(SEARCH_OPERATOR_OR)}
	SearchOperatorExclude = ${JSON.stringify(SEARCH_OPERATOR_EXCLUDE)}
)

// The names of the frames one answer's stream carries: text as the answer arrives, item for each
// thing the answer cites, cut when the answer reached its word cap, changed when the server did
// not pass the answer on as the model wrote it, none when the model produced no answer text at
// all, replace when the server's check refused an answer that had begun to stream or the model
// began its answer again, which voids every text, item, cut, changed and none frame before it,
// wait while a model call of the run waits out a 429 the model service answered, with the moment
// the wait ends, and with none once it ended, and end and error, the two that end a stream. A text
// frame carries plain text, every ASCII punctuation byte of it backslash-escaped, which closes
// markdown's own constructs, so a renderer makes no link, image, tag or code span of any of it; an
// escape closes none of GFM's literal autolinks, so a word a renderer would link on its own is
// dropped from the answer rather than sent; and an item frame is where the links of an answer
// live, each carrying a cited item's own href.
// Generated from GOING_EVENT_TEXT, GOING_EVENT_ITEM, GOING_EVENT_CUT,
// GOING_EVENT_CHANGED, GOING_EVENT_NONE, GOING_EVENT_REPLACE, GOING_EVENT_WAIT, GOING_EVENT_END
// and GOING_EVENT_ERROR in packages/contracts so the frames the server writes and the frames the
// page reads cannot drift apart.
const GoingEventText = ${JSON.stringify(GOING_EVENT_TEXT)}
const GoingEventItem = ${JSON.stringify(GOING_EVENT_ITEM)}
const GoingEventCut = ${JSON.stringify(GOING_EVENT_CUT)}
const GoingEventChanged = ${JSON.stringify(GOING_EVENT_CHANGED)}
const GoingEventNone = ${JSON.stringify(GOING_EVENT_NONE)}
const GoingEventReplace = ${JSON.stringify(GOING_EVENT_REPLACE)}
const GoingEventWait = ${JSON.stringify(GOING_EVENT_WAIT)}
const GoingEventEnd = ${JSON.stringify(GOING_EVENT_END)}
const GoingEventError = ${JSON.stringify(GOING_EVENT_ERROR)}

// The codes an error frame carries: the run's window ended while a model call waited on its reply,
// the deployment has no text model configured, the model service refused or failed, the run's own
// search or a read of the items it found failed, a post the run was given was deleted after it, and
// the run ended with no model call waiting on its reply, Dispatch too busy to finish its answer: its
// window ended so, or the quota's pacer, or a 429 the model service answered that agentloop did not
// or could not wait out, left the call no time.
// Generated from GOING_ERROR_ANSWER_DID_NOT_ARRIVE, GOING_ERROR_NO_MODEL_CONFIGURED,
// GOING_ERROR_ANSWER_FAILED, GOING_ERROR_ANSWER_WITHDRAWN, GOING_ERROR_SEARCH_FAILED,
// GOING_ERROR_SERVER_BUSY and GOING_ERROR_SERVER_RESTARTED in
// packages/contracts so the code the server writes and the wording the page keys on it cannot
// drift apart.
const GoingErrorAnswerDidNotArrive = ${JSON.stringify(GOING_ERROR_ANSWER_DID_NOT_ARRIVE)}
const GoingErrorNoModelConfigured = ${JSON.stringify(GOING_ERROR_NO_MODEL_CONFIGURED)}
const GoingErrorAnswerFailed = ${JSON.stringify(GOING_ERROR_ANSWER_FAILED)}
const GoingErrorAnswerWithdrawn = ${JSON.stringify(GOING_ERROR_ANSWER_WITHDRAWN)}
const GoingErrorSearchFailed = ${JSON.stringify(GOING_ERROR_SEARCH_FAILED)}
const GoingErrorServerBusy = ${JSON.stringify(GOING_ERROR_SERVER_BUSY)}
const GoingErrorServerRestarted = ${JSON.stringify(GOING_ERROR_SERVER_RESTARTED)}

// GoingAnswerWordMax is the most words an answer carries, past which the stream cuts it and says
// so. Generated from GOING_ANSWER_WORD_MAX in packages/contracts so the server's cut and the
// page's account of it cannot drift apart.
const GoingAnswerWordMax = ${GOING_ANSWER_WORD_MAX}

// GoingHitRuneMax is the most of one hit's own text the model is shown, and GoingRequestRuneMax
// the most hit text one run shows it in total; a hit past the total is still named to the model
// with no body, and stays something the answer may cite.
// Generated from GOING_HIT_RUNE_MAX and GOING_REQUEST_RUNE_MAX in packages/contracts so the
// server's bounds and the page's account of them cannot drift apart.
const GoingHitRuneMax = ${GOING_HIT_RUNE_MAX}
const GoingRequestRuneMax = ${GOING_REQUEST_RUNE_MAX}

// GoingSearchMax is the most searches one run makes, the server's own seeding search counting as
// the first, and GoingModelCallMax the most calls it makes to the model, which bounds a model
// that keeps searching instead of answering. Generated from GOING_SEARCH_MAX and
// GOING_MODEL_CALL_MAX in packages/contracts so the server's bounds and the page's account of
// them cannot drift apart.
const GoingSearchMax = ${GOING_SEARCH_MAX}
const GoingModelCallMax = ${GOING_MODEL_CALL_MAX}

// GoingWordsMax is the longest question the route accepts, in UTF-16 units. Generated from
// GOING_WORDS_MAX in packages/contracts so the server's refusal and the page's own cannot drift
// apart.
const GoingWordsMax = ${GOING_WORDS_MAX}

// GoingRunWindow is how long one run may take, measured from the POST that started it: its end
// ends a run ANSWER_DID_NOT_ARRIVE where a model call waits on its reply, and SERVER_BUSY where
// none does: the run waits on the pacer, a read runs out of time, or the window is spent before
// the next model call. Generated from GOING_RUN_MS in packages/contracts so the server's window
// and the page's account of it cannot drift apart.
const GoingRunWindow = ${GOING_RUN_MS} * time.Millisecond

// GoingRequestTTL is how long a run is readable, from its POST, by its going_requests row's
// created_at: then the sweep states the run's node gone and removes its rows, and the node, its
// words and its frames stay in the store. Generated from GOING_REQUEST_TTL_MS in packages/contracts.
const GoingRequestTTL = ${GOING_REQUEST_TTL_MS} * time.Millisecond

// GoingRunHeader is the request header a write made for a run names the run in: its uuid. The
// server holds the run to the caller's whole credential and to its window before the write runs,
// and the nodes a write it accepts creates or changes each carry a changed_by_run tuple to the
// run's interaction. A write sent again under the Idempotency-Key of a write already committed is
// answered that committed answer, even after the run has ended, and nothing runs again. The key's
// comparison of the two requests includes this header, so the key reused with another run, or
// with none, is 422 KEY_REUSED. Generated from GOING_RUN_HEADER in packages/contracts so the
// server's check and every caller that sends the header name it once.
const GoingRunHeader = ${JSON.stringify(GOING_RUN_HEADER)}

// MaxIssueBlockers is the limit on the blockers of one issue. The server's write rule says which it
// counts. Generated from MAX_ISSUE_BLOCKERS in packages/contracts so the server and tool schemas
// share the limit.
const MaxIssueBlockers = ${MAX_ISSUE_BLOCKERS}

// MaxIssueAdvances bounds the \`advances\` input of an issue write before deduplication: the most
// priorities one issue states it advances, its own relations alone. Generated from
// MAX_ISSUE_ADVANCES in packages/contracts so the server's refusal and every client's bound are
// one number.
const MaxIssueAdvances = ${MAX_ISSUE_ADVANCES}

// MaxIssueLabels is the most labels one issue holds, and the most one labels or labels_add input
// names before deduplication, and IssueLabelMax the longest label, in UTF-16 units. Generated from
// MAX_ISSUE_LABELS and ISSUE_LABEL_MAX in packages/contracts so the server's refusals and the
// issue tools' bounds are one number each.
const MaxIssueLabels = ${MAX_ISSUE_LABELS}
const IssueLabelMax = ${ISSUE_LABEL_MAX}

const PushDeviceLabelMaxRunes = ${PUSH_DEVICE_LABEL_MAX_RUNES}

// MaxIssueComponents bounds the ids of a components input of mode explicit before deduplication.
// Generated from MAX_ISSUE_COMPONENTS in packages/contracts so the server's refusal and the issue
// tools' bound are one number.
const MaxIssueComponents = ${MAX_ISSUE_COMPONENTS}

// MaxIssuePageLimit is the most issues one page of GET /api/v1/issues holds, and
// DefaultIssuePageLimit the page size when a caller pages with offset alone. Generated from
// MAX_ISSUE_PAGE_LIMIT and DEFAULT_ISSUE_PAGE_LIMIT in packages/contracts so the server's bounds
// and the \`dispatch issues\` command's cannot drift apart.
const MaxIssuePageLimit = ${MAX_ISSUE_PAGE_LIMIT}
const DefaultIssuePageLimit = ${DEFAULT_ISSUE_PAGE_LIMIT}

// SpecCheckObservedMax is the most runes of what a CI job observed that a result of a spec check
// keeps. A longer text is kept as its first SpecCheckObservedStart runes, then
// SpecCheckObservedCutNote, which says that the middle was cut, then its last
// SpecCheckObservedEnd runes, SpecCheckObservedMax runes in all. Generated from
// SPEC_CHECK_OBSERVED_MAX, SPEC_CHECK_OBSERVED_START, SPEC_CHECK_OBSERVED_CUT_NOTE and
// SPEC_CHECK_OBSERVED_END in packages/contracts, so the text Dispatch keeps and the text
// \`dispatch result --project\` sends are cut by one rule.
const SpecCheckObservedMax = ${SPEC_CHECK_OBSERVED_MAX}
const SpecCheckObservedStart = ${SPEC_CHECK_OBSERVED_START}
const SpecCheckObservedCutNote = ${JSON.stringify(SPEC_CHECK_OBSERVED_CUT_NOTE)}
const SpecCheckObservedEnd = ${SPEC_CHECK_OBSERVED_END}

// SpecCheckResultBound is the one bound of a CI job's \`dispatch result --project\`: the command
// ends every call it makes within it, answered or not. Generated from SPEC_CHECK_RESULT_BOUND_MS in
// packages/contracts, so a Go program that runs the command reads the command's own bound from the
// one source, whatever that bound becomes.
const SpecCheckResultBound = ${SPEC_CHECK_RESULT_BOUND_MS} * time.Millisecond

// AskComparisonLimit is how long the comparison of a new ask with the answered ones may take: the
// server answers then that it is not made. Generated from ASK_COMPARISON_LIMIT_MS in
// packages/contracts, since \`dispatch ask\` waits a little longer, to hear that answer.
const AskComparisonLimit = ${ASK_COMPARISON_LIMIT_MS} * time.Millisecond

// SessionWritesSinceHumanMax is the most writes a write's advice counts in
// session_writes_since_human: the read stops at it and answers it for any count at or above it,
// so it means that many writes or more. Generated from SESSION_WRITES_SINCE_HUMAN_MAX in
// packages/contracts, so Dispatch's read and the \`dispatch\` command's "or more" stop at one
// number.
const SessionWritesSinceHumanMax = ${SESSION_WRITES_SINCE_HUMAN_MAX}

// MaxThreadPageLimit is the most threads one page of an issue's threads holds, and
// DefaultThreadPageLimit the page size when a caller names no limit: GET
// /api/v1/issues/{key}/comments, GET /api/v1/issues/{key}/messages and GET
// /api/v1/issues/{key}/asks under order=activity. Generated from MAX_THREAD_PAGE_LIMIT and
// DEFAULT_THREAD_PAGE_LIMIT in packages/contracts so the server's bounds and every client's cannot
// drift apart.
const MaxThreadPageLimit = ${MAX_THREAD_PAGE_LIMIT}
const DefaultThreadPageLimit = ${DEFAULT_THREAD_PAGE_LIMIT}

// PostHistoryPageLimit is the most rows one answer of GET /api/v1/comments/{id}/history or
// GET /api/v1/messages/{id}/history holds, newest first. Generated from POST_HISTORY_PAGE_LIMIT
// in packages/contracts so the page the server reads and the full page on which the
// \`dispatch read --history\` command names the read of older rows cannot drift apart.
const PostHistoryPageLimit = ${POST_HISTORY_PAGE_LIMIT}

// IssueTitleMax is the longest issue title, in UTF-16 units, that POST /api/v1/issues and
// PATCH /api/v1/issues/{key} accept. Generated from ISSUE_TITLE_MAX in packages/contracts so the
// server's refusal and the dashboard's title fields cannot drift apart.
const IssueTitleMax = ${ISSUE_TITLE_MAX}

// ResultCarryReasonMax is the maximum number of Unicode characters in the reason for carrying a pass.
const ResultCarryReasonMax = ${RESULT_CARRY_REASON_MAX}

// PriorityIDMax is the longest priority id, in characters, that POST /api/v2/priorities writes:
// the bound of an id the caller names and the length the id it derives from a title is cut to.
// Generated from PRIORITY_ID_MAX in packages/contracts so the server's refusal and the server's
// cut cannot drift apart.
const PriorityIDMax = ${PRIORITY_ID_MAX}

// DispatchBlockUnits is the longest one block of a comment, comment edit, message, broadcast or
// ask part may be, in UTF-16 units. Generated from DISPATCH_BLOCK_UNITS in packages/contracts;
// the server enforces it, names it in its refusal, and publishes it through GET /api/v1/limits.
const DispatchBlockUnits = ${DISPATCH_BLOCK_UNITS}

// DispatchItemBlocks is the most blocks one body may hold. Generated from DISPATCH_ITEM_BLOCKS in
// packages/contracts; the server enforces it, names it in its refusal, and publishes it through
// GET /api/v1/limits.
const DispatchItemBlocks = ${DISPATCH_ITEM_BLOCKS}

// DispatchEventBodyMax is the longest body an event carries whole, in UTF-16 units, and the bound
// on an ask's question and its options together. Generated from DISPATCH_EVENT_BODY_MAX in
// packages/contracts; the server enforces it, names it in its refusal, and publishes it through
// GET /api/v1/limits.
const DispatchEventBodyMax = ${DISPATCH_EVENT_BODY_MAX}

// DispatchEventTypes is every event type Dispatch writes to its log, sorted: the members of the
// DispatchEvent union. Generated from DISPATCH_EVENT_TYPES in packages/contracts, which the
// TypeScript compiler holds to that union, so a Go reader of every type learns of a new type from
// it.
var DispatchEventTypes = []string{
${DISPATCH_EVENT_TYPES.map((type) => `\t${JSON.stringify(type)},`).join("\n")}
}

// DispatchWithheldEvent is the type of the row that one issue's event list shows in place of a child event whose child its reader
// may not see. Dispatch writes no event of this type. Generated from WITHHELD_EVENT_TYPE in packages/contracts, which Dispatch's web
// app reads to draw no line for the row.
const DispatchWithheldEvent = ${JSON.stringify(WITHHELD_EVENT_TYPE)}

// CheckCICaseJobRecorded and CheckCICasesNotEnded are the cases a check.state_changed of a check a
// CI job runs may name in ci_case that are no conclusion GitHub writes. CheckCICaseJobRecorded is
// the one such case where the job ended at the head: a run beside which the job recorded a result
// of its own for the check. CheckCICasesEnded are all the cases where it ended: that one and the
// conclusions GitHub writes, which a program asks cievidence for (Conclusion.Ended).
// CheckCICasesNotEnded are the cases where the job has not ended at the head, or its end could not
// be read. Generated from CHECK_CI_CASES_ENDED and CHECK_CI_CASES_NOT_ENDED in packages/contracts,
// the lists the event's schema closes ci_case to; github.com/sjawhar/envoy/cicase says which list
// a case is of.
const CheckCICaseJobRecorded = ${JSON.stringify(checkCICaseJobRecorded)}

var CheckCICasesEnded = []string{
${CHECK_CI_CASES_ENDED.map((ciCase) => `\t${JSON.stringify(ciCase)},`).join("\n")}
}

var CheckCICasesNotEnded = []string{
${CHECK_CI_CASES_NOT_ENDED.map((ciCase) => `\t${JSON.stringify(ciCase)},`).join("\n")}
}

// DispatchSignInScopes are the Dispatch scopes a person may approve for a Dispatch sign-in, in the
// order a page lists them. Generated from DISPATCH_SIGN_IN_SCOPES in packages/contracts, so the
// broker that takes a sign-in's scopes, the verifier that reads its tokens and the clients and
// page that ask for them hold one list.
var DispatchSignInScopes = []string{
${DISPATCH_SIGN_IN_SCOPES.map((scope) => `\t${JSON.stringify(scope)},`).join("\n")}
}

// DispatchExplicitOnlyScopes are granted only when the mint explicitly names them.
var DispatchExplicitOnlyScopes = []string{
${DISPATCH_EXPLICIT_ONLY_SCOPES.map((scope) => `\t${JSON.stringify(scope)},`).join("\n")}
}

// BrokerRequestReasonMax is the most characters, counted as Unicode code points, the reason of a
// request to the secrets broker may carry. Generated from BROKER_REQUEST_REASON_MAX in
// packages/contracts, so the broker's refusal (record.MaxReasonRunes) and each client's check
// before it asks hold one bound.
const BrokerRequestReasonMax = ${BROKER_REQUEST_REASON_MAX}

// DispatchHandoffBodyMax is the longest phase handoff body, in UTF-8 bytes, that
// POST /api/v1/issues/{key}/handoffs/{phase} accepts. Generated from DISPATCH_HANDOFF_BODY_MAX in
// packages/contracts so the server's 413 and the \`dispatch handoff-write\` command's pre-send
// refusal cannot drift apart.
const DispatchHandoffBodyMax = ${DISPATCH_HANDOFF_BODY_MAX}

// JSONRequestMaxBytes is the most bytes of a request's JSON body Dispatch reads on every route
// whose body has no limit of its own; a body past it is 413 REQUEST_TOO_LARGE. Generated from
// JSON_REQUEST_MAX_BYTES in packages/contracts so the server's refusal and the dashboard's bound
// on a write of a priority's text cannot drift apart.
const JSONRequestMaxBytes = ${JSON_REQUEST_MAX_BYTES}

// MarkdownDocumentMaxBytes is the most bytes of markdown one document may hold, and
// MarkdownDocumentTooLarge what the 413 CAP_EXCEEDED of an upload past it says. Generated from
// MARKDOWN_DOCUMENT_MAX_BYTES and MARKDOWN_DOCUMENT_TOO_LARGE in packages/contracts so the
// server's refusal and the one \`dispatch artifact\` makes before it sends cannot drift apart.
const MarkdownDocumentMaxBytes = ${MARKDOWN_DOCUMENT_MAX_BYTES}
const MarkdownDocumentTooLarge = ${JSON.stringify(MARKDOWN_DOCUMENT_TOO_LARGE)}

// TextRefusalHeader is the response header the markdown round trips put on their refusal of a
// text for the text alone, whatever the refusal's status: a mark, with one value, that says the
// answer is the refusal of the text (writeTextRefusal), so a client reads only that it is there.
// Generated from TEXT_REFUSAL_HEADER in packages/contracts so the routes and \`dispatch artifact\`,
// which reads an answer carrying it as the call's own refusal, name it once.
const TextRefusalHeader = ${JSON.stringify(TEXT_REFUSAL_HEADER)}

// GitHubSnippetRepositoryIDHeader identifies the numeric repository on an answer containing lines.
const GitHubSnippetRepositoryIDHeader = ${JSON.stringify(GITHUB_SNIPPET_REPOSITORY_ID_HEADER)}

// GitHubSnippetValidityMSHeader gives remaining authority in whole milliseconds from request start.
const GitHubSnippetValidityMSHeader = ${JSON.stringify(GITHUB_SNIPPET_VALIDITY_MS_HEADER)}

// PlanRatingLeast and PlanRatingMost are the scale of a retro's rating of the plan its issue ran,
// from the plan cost the work to the plan fit the work, and PlanReasonMax the most characters,
// counted as Unicode code points, the rating's reason holds. Generated from
// LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST and LEGION_PLAN_REASON_MAX in
// packages/contracts, so Dispatch's record of the retro and the Legion daemon's completion route,
// which both hold a rating to CheckPlanRating (the daemon through github.com/sjawhar/envoy/steprecord),
// and the plugins' tools hold one scale.
const PlanRatingLeast = ${LEGION_PLAN_RATING_LEAST}
const PlanRatingMost = ${LEGION_PLAN_RATING_MOST}
const PlanReasonMax = ${LEGION_PLAN_REASON_MAX}

// HandoffPhaseRule says the handoff-phase pattern's rule in words; every refusal of a phase that is
// not a handoff phase gives it. Generated from HANDOFF_PHASE_RULE_WORDS in packages/contracts so
// the server and the tool word it once.
const HandoffPhaseRule = ${JSON.stringify(HANDOFF_PHASE_RULE_WORDS)}

// HandoffPhasePattern is a handoff's phase, the {phase} segment of the handoff routes, which the
// handoffs.phase check constraint holds too. Generated from HANDOFF_PHASE_PATTERN in
// packages/contracts, which the dispatch command checks a phase against, so the two accept the
// same phases.
const HandoffPhasePattern = ${JSON.stringify(HANDOFF_PHASE_PATTERN.source)}

// The kinds of a run a step record names: a step a plan names, at its place from 1, and the retro
// and the merge, which no plan names, at the place 0. The results of a run that ended. The codes of
// the step write's refusals that no retry changes. Generated from STEP_KINDS, STEP_RESULTS and the
// STEP_*_CODE constants in packages/contracts: Dispatch's store and route use them, and the Legion
// daemon reads them through github.com/sjawhar/envoy/steprecord, so no word is written twice.
const (
	StepKindStep       = ${JSON.stringify(STEP_KINDS[0])}
	StepKindRetro      = ${JSON.stringify(STEP_KINDS[1])}
	StepKindMerge      = ${JSON.stringify(STEP_KINDS[2])}
	StepResultPassed   = ${JSON.stringify(STEP_RESULTS[0])}
	StepResultFailed   = ${JSON.stringify(STEP_RESULTS[1])}
	StepResultStopped  = ${JSON.stringify(STEP_RESULTS[2])}
	StepInputCode      = ${JSON.stringify(STEP_INPUT_CODE)}
	StepWriterCode     = ${JSON.stringify(STEP_WRITER_CODE)}
	StepOtherIssueCode = ${JSON.stringify(STEP_OTHER_ISSUE_CODE)}
)

const (
	AssigneeAcceptanceTask       = ${JSON.stringify(ASSIGNEE_ACCEPTANCE_TASK)}
	AssigneeAcceptancePlace      = ${ASSIGNEE_ACCEPTANCE_PLACE}
	AssigneeAcceptanceKind       = ${JSON.stringify(ASSIGNEE_ACCEPTANCE_KIND)}
	AssigneeAcceptanceRole       = ${JSON.stringify(ASSIGNEE_ACCEPTANCE_ROLE)}
	AssigneeAcceptanceGeneration = ${ASSIGNEE_ACCEPTANCE_GENERATION}
)

// The states of a step of an issue's plan in the steps read beside the results of a run that
// ended: not started before any run of it, and running while its newest run has no end.
// Generated from PLANNED_STEP_STATES in packages/contracts: Dispatch's steps read writes them.
const (
	PlannedStepNotStarted = ${JSON.stringify(PLANNED_STEP_STATES[0])}
	PlannedStepRunning    = ${JSON.stringify(PLANNED_STEP_STATES[1])}
)

// The codes of the plan write's refusals that no retry changes: a value outside its form, and an id
// whose plan is the plan of another issue (a writer that is not the daemon's session is refused
// StepWriterCode). Generated from PLAN_INPUT_CODE and PLAN_OTHER_ISSUE_CODE in packages/contracts:
// Dispatch's plan route answers them, and the Legion daemon reads them through
// github.com/sjawhar/envoy/steprecord.
const (
	PlanInputCode      = ${JSON.stringify(PLAN_INPUT_CODE)}
	PlanOtherIssueCode = ${JSON.stringify(PLAN_OTHER_ISSUE_CODE)}
)

// StepAgentTextPattern is the form of the agent, the session and the model a step record names:
// printable ASCII with no space, from 1 to 128 characters. Generated from STEP_AGENT_TEXT_PATTERN in
// packages/contracts: Dispatch's step write refuses text outside it, and the Legion daemon, through
// github.com/sjawhar/envoy/steprecord, leaves such text out of the records it writes.
const StepAgentTextPattern = ${JSON.stringify(STEP_AGENT_TEXT_PATTERN.source)}

// StepAgentTextRule says StepAgentTextPattern's rule in words, which Dispatch's refusal gives.
// Generated from STEP_AGENT_TEXT_RULE_WORDS in packages/contracts.
const StepAgentTextRule = ${JSON.stringify(STEP_AGENT_TEXT_RULE_WORDS)}

// StepAnswersMax is the most models a step record's answers names, each with its count of calls.
// Generated from STEP_ANSWERS_MAX in packages/contracts: Dispatch's step write refuses more, and the
// Legion daemon, through github.com/sjawhar/envoy/steprecord, writes no more.
const StepAnswersMax = ${STEP_ANSWERS_MAX}

// StepTaskPattern is the form of the id of a task a step record names, which is also the id of a
// plan_task block of an owner's plan: lowercase letters, digits and hyphens, the first a letter or
// a digit, at most StepTaskMax bytes. StepTaskRule says it in words, which the refusal of either
// side gives. Generated from STEP_TASK_PATTERN, STEP_TASK_MAX and STEP_TASK_RULE_WORDS in
// packages/contracts: Dispatch's step write and plan write refuse a task outside it, and the
// Legion daemon, through github.com/sjawhar/envoy/steprecord, refuses a plan whose task block has
// such an id, whose steps Dispatch could record none of.
const StepTaskPattern = ${JSON.stringify(STEP_TASK_PATTERN.source)}
const StepTaskMax = ${STEP_TASK_MAX}
const StepTaskRule = ${JSON.stringify(STEP_TASK_RULE_WORDS)}

// CommitIDPattern is the form of a whole commit id as GitHub and git name one: lowercase
// hexadecimal, 40 digits in a repository whose objects are named in SHA-1 and 64 in one named in
// SHA-256. CommitIDRule says it in words, which the refusal of either side gives. Generated from
// COMMIT_ID_PATTERN and COMMIT_ID_RULE_WORDS in packages/contracts; ValidCommitID holds every
// Dispatch route, reader and writer of a commit to them, so client and server cannot drift.
const CommitIDPattern = ${JSON.stringify(COMMIT_ID_PATTERN.source)}
const CommitIDRule = ${JSON.stringify(COMMIT_ID_RULE_WORDS)}

// CommitIDSHA1 and CommitIDSHA256 are git's names of the object formats that name a commit in SHA-1
// and in SHA-256. Generated from COMMIT_ID_SHA1 and COMMIT_ID_SHA256 in packages/contracts.
const CommitIDSHA1 = ${JSON.stringify(COMMIT_ID_SHA1)}
const CommitIDSHA256 = ${JSON.stringify(COMMIT_ID_SHA256)}

// CommitIDFormats holds each object format that CommitIDPattern takes, by git's name of it and the
// count of hexadecimal digits in its ids. Generated from COMMIT_ID_FORMATS in packages/contracts,
// from which CommitIDPattern and CommitIDRule are made too.
var CommitIDFormats = []struct {
	Name      string
	HexLength int
}{
${COMMIT_ID_FORMATS.map(({ name, hexLength }) => `\t{${JSON.stringify(name)}, ${hexLength}},`).join("\n")}
}

// ProjectNameMax is the longest project name, in UTF-16 units, that POST /api/v1/projects
// accepts. Generated from PROJECT_NAME_MAX in packages/contracts so the server's refusal, the
// Settings name field and the dispatch command cannot drift apart.
const ProjectNameMax = ${PROJECT_NAME_MAX}

// DocumentSchemaCloseCode and DocumentSchemaCloseReason close a document websocket whose room is
// outside the Proof schema, before any sync. The code also closes a browser that hands back the
// history a rebuild of its document replaced, with DocumentRebuiltCloseReason. Generated from
// DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_SCHEMA_CLOSE_REASON and DOCUMENT_REBUILT_CLOSE_REASON in
// packages/contracts so the server's close and the dashboard's reading of it cannot drift apart.
const DocumentSchemaCloseCode = ${DOCUMENT_SCHEMA_CLOSE_CODE}
const DocumentSchemaCloseReason = ${JSON.stringify(DOCUMENT_SCHEMA_CLOSE_REASON)}
const DocumentRebuiltCloseReason = ${JSON.stringify(DOCUMENT_REBUILT_CLOSE_REASON)}

// DocumentDeletedCloseCode and DocumentDeletedCloseReason close a document websocket of a page with
// the document-delete capability that is not of the document its page read: the page carries a
// lower count of deletes than the document's own, or none at a count above 0, so it read the
// document before a delete that has committed since, or the room it joined is stale, loaded before
// such a delete or holding an update the gate refused. The server sends them in place of any sync
// when the socket's admission finds the count lower, before any answer to the socket's token when
// the count has moved since its admission, and where a delete closes the socket's room; an earlier
// page is sent DocumentAdmissionRevokedCloseCode there instead. The page stops the provider, drops
// its copy of the document and reads it again. Generated from DOCUMENT_DELETED_CLOSE_CODE and
// DOCUMENT_DELETED_CLOSE_REASON in packages/contracts so the server's close and the dashboard's
// reading of it cannot drift apart.
const DocumentDeletedCloseCode = ${DOCUMENT_DELETED_CLOSE_CODE}
const DocumentDeletedCloseReason = ${JSON.stringify(DOCUMENT_DELETED_CLOSE_REASON)}

// DocumentTooLargeCloseCode, 4413, is permanent: with DocumentTooLargeCloseReason or one of the
// reasons that follow it (too tangled, needs rebuild, update refused, client id refused), it is to
// close a browser whose update the document refuses. The server sends only the update-refused
// reason, for a page update whose own apply inserts a node, mark or attribute the Proof schema
// never admits at its place, including the node-depth and decoded attribute-value nesting bounds.
// It does not send that refusal for a deletion, a child count or order rule, an update that only
// waits for a predecessor, or a value the decoder could not decode. A later refusal of a parked
// part closes no page. No server sends the other reasons yet.
// DocumentBusyCloseCode, 4503, is transient: with DocumentBusyCloseReason it closes a browser whose
// document does not fit within the process's memory limit for open documents for now, and one past
// the process's cap on document connections, whose document may be open. Either close comes before
// any other frame. The browser is to connect again by itself.
// Generated from DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_TOO_LARGE_CLOSE_REASON,
// DOCUMENT_TOO_TANGLED_CLOSE_REASON, DOCUMENT_NEEDS_REBUILD_CLOSE_REASON,
// DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
// DOCUMENT_CLIENT_ID_REFUSED_CLOSE_REASON, DOCUMENT_BUSY_CLOSE_CODE and
// DOCUMENT_BUSY_CLOSE_REASON in packages/contracts so the server's closes and the dashboard's
// reading of them cannot drift apart.
const DocumentTooLargeCloseCode = ${DOCUMENT_TOO_LARGE_CLOSE_CODE}
const DocumentTooLargeCloseReason = ${JSON.stringify(DOCUMENT_TOO_LARGE_CLOSE_REASON)}
const DocumentTooTangledCloseReason = ${JSON.stringify(DOCUMENT_TOO_TANGLED_CLOSE_REASON)}
const DocumentNeedsRebuildCloseReason = ${JSON.stringify(DOCUMENT_NEEDS_REBUILD_CLOSE_REASON)}
const DocumentUpdateRefusedCloseReason = ${JSON.stringify(DOCUMENT_UPDATE_REFUSED_CLOSE_REASON)}
const DocumentClientIdRefusedCloseReason = ${JSON.stringify(DOCUMENT_CLIENT_ID_REFUSED_CLOSE_REASON)}
const DocumentBusyCloseCode = ${DOCUMENT_BUSY_CLOSE_CODE}
const DocumentBusyCloseReason = ${JSON.stringify(DOCUMENT_BUSY_CLOSE_REASON)}

// DocumentClientIdParameter is the query parameter a document websocket's page is to present the
// Yjs client id it holds for that document under, and DocumentClientIdMessagePrefix starts the
// stateless message that socket is to be sent first, naming the client id Dispatch gives the page.
// No server reads the parameter or sends the message yet.
// Generated from DOCUMENT_CLIENT_ID_PARAMETER and DOCUMENT_CLIENT_ID_MESSAGE_PREFIX in
// packages/contracts so the server's admission and the dashboard's reading of it cannot drift
// apart.
const DocumentClientIdParameter = ${JSON.stringify(DOCUMENT_CLIENT_ID_PARAMETER)}
const DocumentClientIdMessagePrefix = ${JSON.stringify(DOCUMENT_CLIENT_ID_MESSAGE_PREFIX)}

// DocumentUpdateRefusedMessagePrefix starts the Hocuspocus stateless message the server sends
// after earlier answers and before SyncStatus(0) and the update-refused close. Its payload is a
// JSON array of numeric [client, clock] pairs, each Yjs client with a refused item once at its
// smallest refused clock. Older pages ignore it. Generated from
// DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX in packages/contracts.
const DocumentUpdateRefusedMessagePrefix = ${JSON.stringify(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX)}

// DocumentNewerContentCloseCode and DocumentNewerContentCloseReason close a document websocket
// whose room holds an element this build cannot read, before any sync. The Hocuspocus provider
// reconnects on the code. Generated from DOCUMENT_NEWER_CONTENT_CLOSE_CODE and
// DOCUMENT_NEWER_CONTENT_CLOSE_REASON in packages/contracts so the server's close and the
// dashboard's reading of it cannot drift apart.
const DocumentNewerContentCloseCode = ${DOCUMENT_NEWER_CONTENT_CLOSE_CODE}
const DocumentNewerContentCloseReason = ${JSON.stringify(DOCUMENT_NEWER_CONTENT_CLOSE_REASON)}

// DocumentAdmissionRevokedCloseCode and DocumentAdmissionRevokedCloseReason close an open writable
// document socket whose page the live server processes no longer admit, once the message in flight
// on it is out, one that they alone held read-only once they admit its page, an open document
// socket whose upgrade's Identity-Aware Proxy assertion has expired, every document socket of a
// room whose store failed, or did not hold within the delivery limit, an edit the socket was to
// receive, and an earlier page's socket whose document was deleted since its admission. The
// Hocuspocus provider reconnects on the code, and the reconnect is admitted again and reads the
// document the store holds.
// Generated from DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE and DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON
// in packages/contracts so the server's close and the dashboard's reading of it cannot drift
// apart.
const DocumentAdmissionRevokedCloseCode = ${DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE}
const DocumentAdmissionRevokedCloseReason = ${JSON.stringify(DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON)}

// UncountedImageAttributes are the attributes of an image that schema_creatable leaves out
// (pmdoc.SchemaCreatable), although a build creates them: the link around a picture and its title.
// An editor built before them drops them from its copy of a document and takes no text with them,
// so it is judged by the document: it is read-only where one held a linked picture when its page
// connected, and writes everywhere else. This is an exception for these two. The number guards
// every other element, and an attribute whose loss costs text does not belong here. Generated from
// UNCOUNTED_IMAGE_ATTRIBUTES in packages/contracts, so each server and each page count alike.
var UncountedImageAttributes = []string{
${UNCOUNTED_IMAGE_ATTRIBUTES.map((name) => `\t${JSON.stringify(name)},`).join("\n")}
}

// LiveSocketMaxAgeClose is the close code Dispatch ends a live socket with once the socket reaches
// its age, a random point in [LiveSocketMinAge, LiveSocketMaxAge), or once its upgrade's
// Identity-Aware Proxy assertion expires, and LiveSocketMaxSubscriptions the most subscriptions one
// live socket holds. Generated from LIVE_SOCKET_MAX_AGE_CLOSE, LIVE_SOCKET_MIN_AGE_MS,
// LIVE_SOCKET_MAX_AGE_MS and LIVE_SOCKET_MAX_SUBSCRIPTIONS in packages/contracts so the server's
// close and limit and the dashboard's reading of them cannot drift apart.
const LiveSocketMaxAgeClose = ${LIVE_SOCKET_MAX_AGE_CLOSE}
const LiveSocketMinAge = ${LIVE_SOCKET_MIN_AGE_MS} * time.Millisecond
const LiveSocketMaxAge = ${LIVE_SOCKET_MAX_AGE_MS} * time.Millisecond
const LiveSocketMaxSubscriptions = ${LIVE_SOCKET_MAX_SUBSCRIPTIONS}

// LiveSocketBuildRetiredClose is the close code Dispatch ends a live socket with at once when its
// page is of a retired build, which the page answers with Reload rather than a reconnect.
// DashboardEntryChunkPattern is the path of a dashboard build's entry chunk, which a page names its
// build by and dashboard_builds.entry records. DispatchWebBuildHeader is the request header a
// dashboard page names its build in on every request, and LiveSocketWebBuildParam the query
// parameter its live socket names it in, since a browser sets no header on a websocket; the
// request's log line writes it as web_build. Generated from LIVE_SOCKET_BUILD_RETIRED_CLOSE,
// DASHBOARD_ENTRY_CHUNK_PATTERN, DISPATCH_WEB_BUILD_HEADER and LIVE_SOCKET_WEB_BUILD_PARAM in
// packages/contracts so the server and the dashboard name them once.
const LiveSocketBuildRetiredClose = ${LIVE_SOCKET_BUILD_RETIRED_CLOSE}
const DashboardEntryChunkPattern = ${JSON.stringify(DASHBOARD_ENTRY_CHUNK_PATTERN.source)}
const DispatchWebBuildHeader = ${JSON.stringify(DISPATCH_WEB_BUILD_HEADER)}
const LiveSocketWebBuildParam = ${JSON.stringify(LIVE_SOCKET_WEB_BUILD_PARAM)}

// DispatchWebBrowserHeader, DispatchWebTabHeader and DispatchWebReadHeader are the request headers
// a dashboard page names its browser, its tab and the purpose of the request in, and
// SocketWebBrowserParam and SocketWebTabParam the query parameters its live and document sockets
// name the browser and the tab in. DispatchWebReads are the purposes. The access log writes them
// and nothing grants by them. Generated from DISPATCH_WEB_BROWSER_HEADER, DISPATCH_WEB_TAB_HEADER,
// DISPATCH_WEB_READ_HEADER, SOCKET_WEB_BROWSER_PARAM, SOCKET_WEB_TAB_PARAM and DISPATCH_WEB_READS in
// packages/contracts.
const DispatchWebBrowserHeader = ${JSON.stringify(DISPATCH_WEB_BROWSER_HEADER)}
const DispatchWebTabHeader = ${JSON.stringify(DISPATCH_WEB_TAB_HEADER)}
const DispatchWebReadHeader = ${JSON.stringify(DISPATCH_WEB_READ_HEADER)}
const SocketWebBrowserParam = ${JSON.stringify(SOCKET_WEB_BROWSER_PARAM)}
const SocketWebTabParam = ${JSON.stringify(SOCKET_WEB_TAB_PARAM)}

var DispatchWebReads = []string{${DISPATCH_WEB_READS.map((read) => JSON.stringify(read)).join(", ")}}

// DispatchWebCapabilitiesHeader is the request header a page names what its code can do in on
// every request, and WebCapabilitiesParam the query parameter its document socket names it in:
// tokens separated by commas, each trimmed of spaces and matched exactly, every value counted. A
// page that names its build and not WebCapabilityDocumentDelete is an earlier page
// (internal/dispatch/webcaps). Generated from DISPATCH_WEB_CAPABILITIES_HEADER,
// WEB_CAPABILITIES_PARAM and WEB_CAPABILITY_DOCUMENT_DELETE in packages/contracts so the server
// and the pages name them once.
const DispatchWebCapabilitiesHeader = ${JSON.stringify(DISPATCH_WEB_CAPABILITIES_HEADER)}
const WebCapabilitiesParam = ${JSON.stringify(WEB_CAPABILITIES_PARAM)}
const WebCapabilityDocumentDelete = ${JSON.stringify(WEB_CAPABILITY_DOCUMENT_DELETE)}

// WebCapabilitySendAtCommit opts a direct browser Send in to the pending attempt at commit.
const WebCapabilitySendAtCommit = ${JSON.stringify(WEB_CAPABILITY_SEND_AT_COMMIT)}

// DispatchTimingHeader opts a dashboard request in to browser timing. DispatchTimingIDHeader
// returns the fresh ID the request's access-log line names as request_id.
const DispatchTimingHeader = ${JSON.stringify(DISPATCH_TIMING_HEADER)}
const DispatchTimingIDHeader = ${JSON.stringify(DISPATCH_TIMING_ID_HEADER)}

// AllowsDispatchTiming reports whether method and route pattern can carry a browser timing ID.
func AllowsDispatchTiming(method, route string) bool {
	switch method {
	case "GET":
		switch route {
		case ${Object.values(DISPATCH_TIMING_GET_ROUTES)
      .map((route) => JSON.stringify(route))
      .join(", ")}:
			return true
		}
	case "POST":
		switch route {
		case ${Object.values(DISPATCH_TIMING_POST_ROUTES)
      .map((route) => JSON.stringify(route))
      .join(", ")}:
			return true
		}
	}
	return false
}

// The direct session message header and the v1 session upload field are optional source
// markers. These are generated from packages/contracts so the dashboard and server use
// the same field names and values in requests and the server's access log.
const DispatchMessageSourceHeader = ${JSON.stringify(DISPATCH_MESSAGE_SOURCE_HEADER)}
const DispatchLiveViewMessageSource = ${JSON.stringify(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)}
const DispatchUploadSourceField = ${JSON.stringify(DISPATCH_UPLOAD_SOURCE_FIELD)}
const DispatchFilePickerUploadSource = ${JSON.stringify(DISPATCH_FILE_PICKER_UPLOAD_SOURCE)}

// IdempotencyKeyHeader is the request header a write names its intent with, the same on every
// retry of that intent, and IdempotencyReplayedHeader the response header (?1) on an answer
// replayed from the first request under the key rather than run again. Generated from
// IDEMPOTENCY_KEY_HEADER and IDEMPOTENCY_REPLAYED_HEADER in packages/contracts so the server, the
// dashboard and the agents' client name them once.
const IdempotencyKeyHeader = ${JSON.stringify(IDEMPOTENCY_KEY_HEADER)}
const IdempotencyReplayedHeader = ${JSON.stringify(IDEMPOTENCY_REPLAYED_HEADER)}

const DispatchInvocationIDHeader = ${JSON.stringify(DISPATCH_INVOCATION_ID_HEADER)}
const DispatchInvocationDigestHeader = ${JSON.stringify(DISPATCH_INVOCATION_DIGEST_HEADER)}

// IdempotencyKeyMax is the longest key and IdempotencyKeyPattern a whole one. Generated from
// IDEMPOTENCY_KEY_MAX and IDEMPOTENCY_KEY_PATTERN in packages/contracts so the server's refusal and
// the keys every client mints cannot drift apart.
const IdempotencyKeyMax = ${IDEMPOTENCY_KEY_MAX}
const IdempotencyKeyPattern = ${JSON.stringify(IDEMPOTENCY_KEY_PATTERN.source)}

// The codes of a keyed write's refusals and of a replay whose first answer was not kept: a key
// used for another request (422), a key whose first request still runs (409), a key whose write
// landed and whose answer was lost (409), a header that is not a key (400), and a first answer
// Dispatch gives no copy of (IDEMPOTENCY_ANSWER_NOT_KEPT names when). Generated from IDEMPOTENCY_KEY_REUSED, IDEMPOTENCY_KEY_IN_FLIGHT,
// IDEMPOTENCY_KEY_COMMITTED, IDEMPOTENCY_KEY_INVALID and IDEMPOTENCY_ANSWER_NOT_KEPT in
// packages/contracts so the server's codes and the clients' reading of them cannot drift apart.
const IdempotencyKeyReused = ${JSON.stringify(IDEMPOTENCY_KEY_REUSED)}
const IdempotencyKeyInFlight = ${JSON.stringify(IDEMPOTENCY_KEY_IN_FLIGHT)}
const IdempotencyKeyCommitted = ${JSON.stringify(IDEMPOTENCY_KEY_COMMITTED)}
const IdempotencyKeyInvalid = ${JSON.stringify(IDEMPOTENCY_KEY_INVALID)}
const IdempotencyAnswerNotKept = ${JSON.stringify(IDEMPOTENCY_ANSWER_NOT_KEPT)}

// NoRouteRetryDelaysMS are the waits, in milliseconds, before each new attempt of a request a
// Dispatch process answered with no route, and NoRouteRollingReleaseMessage what a client says
// once every attempt met such an answer. Generated from NO_ROUTE_RETRY_DELAYS_MS and
// NO_ROUTE_ROLLING_RELEASE_MESSAGE in packages/contracts so the GitHub link's relay page retries
// as the page and the dispatch command do.
var NoRouteRetryDelaysMS = []int{${NO_ROUTE_RETRY_DELAYS_MS.join(", ")}}

const NoRouteRollingReleaseMessage = ${JSON.stringify(NO_ROUTE_ROLLING_RELEASE_MESSAGE)}

// UserTurnAcceptLongest is the longest a session waits for the accept of a post before the post
// arrives as a card: the listener tries that long to record a first handling, and Dispatch waits
// for the record no longer. Generated from USER_TURN_ACCEPT_TIMEOUT_MS in packages/contracts.
const UserTurnAcceptLongest = ${Math.max(...Object.values(USER_TURN_ACCEPT_TIMEOUT_MS))} * time.Millisecond

// CheckStatesUnsettled is the code of the 503 a test handoff answers, in a release whose test
// handoff waits for its issue's check states, when the check states its issue's results changed
// are not all published within its wait: nothing is recorded. The keyed layer stores it under the
// request's Idempotency-Key, so a repeat under that key is answered it again and never writes the
// handoff after a later settle. Generated from CHECK_STATES_UNSETTLED in packages/contracts so the
// server's code and the clients' reading of it cannot drift apart.
const CheckStatesUnsettled = ${JSON.stringify(CHECK_STATES_UNSETTLED)}

// Close refusal codes shared by Dispatch and its clients.
const (
	IssueChecksChanged = ${JSON.stringify(ISSUE_CHECKS_CHANGED)}
	IssueChecksNotPassing = ${JSON.stringify(ISSUE_CHECKS_NOT_PASSING)}
	IssueChecksUnreadable = ${JSON.stringify(ISSUE_CHECKS_UNREADABLE)}
	IssueCloseBasisChanged = ${JSON.stringify(ISSUE_CLOSE_BASIS_CHANGED)}
)

// IdempotencyKeyTTL is how long Dispatch keeps a key's answer, and IdempotencyLease how long a
// key's first request holds it before a repeat may run it again. Generated from
// IDEMPOTENCY_KEY_TTL_MS and IDEMPOTENCY_LEASE_MS in packages/contracts so the server's windows and
// the clients' account of them cannot drift apart.
const IdempotencyKeyTTL = ${IDEMPOTENCY_KEY_TTL_MS} * time.Millisecond
const IdempotencyLease = ${IDEMPOTENCY_LEASE_MS} * time.Millisecond

// IdempotencyRunLimit bounds a keyed handler after its client's cancellation is taken off.
// Generated from IDEMPOTENCY_RUN_LIMIT_MS in packages/contracts so clients wait for the same run
// limit the server enforces, plus IdempotencyLease for the last renewal to lapse.
const IdempotencyRunLimit = ${IDEMPOTENCY_RUN_LIMIT_MS} * time.Millisecond

// DispatchAsOfNotServed is the code of the 400 for an as_of that a route cannot answer. A route
// that answers as_of can refuse with this code a filter parameter that it cannot evaluate at that
// time. The message names that parameter. Generated from DISPATCH_AS_OF_NOT_SERVED in
// packages/contracts so the server's refusal and every client's reading of it cannot drift apart.
const DispatchAsOfNotServed = ${JSON.stringify(DISPATCH_AS_OF_NOT_SERVED)}

// DispatchInvalidAsOf is the code of the 400 for an as_of that Dispatch cannot read: a value that
// is not an RFC 3339 time, a time later than the server's present time, or an as_of that the
// request sends more than once. Generated from DISPATCH_INVALID_AS_OF in packages/contracts so the
// server's refusal and every client's reading of it cannot drift apart.
const DispatchInvalidAsOf = ${JSON.stringify(DISPATCH_INVALID_AS_OF)}

// DispatchAsOfSearchNotFilled is the code of the 409 for a search at a past time that the fill of
// the keyword table has not reached. Where the fill has reached a time, the message and
// DispatchAsOfFilledThroughHeader name that time; where it has reached no time yet, the message
// says so and the answer has no such header. Generated from DISPATCH_AS_OF_SEARCH_NOT_FILLED in
// packages/contracts so the server's refusal and every client's reading of it cannot drift apart.
const DispatchAsOfSearchNotFilled = ${JSON.stringify(DISPATCH_AS_OF_SEARCH_NOT_FILLED)}

// DispatchAsOfHeader is the response header on every answer that Dispatch gives as of a past time
// (the cut), for an as_of in the request or for a token that carries a cut. The value is the cut
// in RFC 3339, with six fractional digits, in UTC. Generated from DISPATCH_AS_OF_HEADER in
// packages/contracts so the server and every client name the header once.
const DispatchAsOfHeader = ${JSON.stringify(DISPATCH_AS_OF_HEADER)}

// DispatchAsOfAbsentHeader is the response header that names each member that a past-time answer
// omits because the records at the cut cannot give it. The value is a comma-separated list of
// RFC 6901 JSON Pointers, in which a segment * stands for every member of an array, such as
// /open_asks/*/referenced_by_count. Generated from DISPATCH_AS_OF_ABSENT_HEADER in
// packages/contracts so the server and every client name the header once.
const DispatchAsOfAbsentHeader = ${JSON.stringify(DISPATCH_AS_OF_ABSENT_HEADER)}

// DispatchAsOfFilledThroughHeader is the response header on a 409 DispatchAsOfSearchNotFilled when
// the fill of the keyword table has reached a time. The value is that time, in RFC 3339; a refusal
// whose fill has reached no time yet has no such header. Generated from
// DISPATCH_AS_OF_FILLED_THROUGH_HEADER in packages/contracts so the server and every client name
// the header once.
const DispatchAsOfFilledThroughHeader = ${JSON.stringify(DISPATCH_AS_OF_FILLED_THROUGH_HEADER)}

// HistoryIdentityRule is the rule every projection-only identity of a stored version's block
// follows, and the text that opens one; HistoryBlockIDPrefix opens the block id the rule chooses
// for a block its version saved no id for, its path following; HistoryProjectionIDPattern is one
// whole projection-only identity. docs.BuildLegacySourceView, which only a build with the tag
// testhooks holds, builds every such identity from the first two, and no store address of a block
// matches the third. Generated from HISTORY_IDENTITY_RULE, HISTORY_BLOCK_ID_PREFIX and
// HISTORY_PROJECTION_ID_PATTERN in packages/contracts, whose schema of the issue tree at a stored
// version reads them, so the identities that function builds and the ones a client reads are
// spelled once.
const HistoryIdentityRule = ${JSON.stringify(HISTORY_IDENTITY_RULE)}
const HistoryBlockIDPrefix = ${JSON.stringify(HISTORY_BLOCK_ID_PREFIX)}
const HistoryProjectionIDPattern = ${JSON.stringify(HISTORY_PROJECTION_ID_PATTERN.source)}

// The closed values of the history member of the issue tree answered at a stored version: what
// the version row records (HistoricalTreeContent*), what bounds the version
// (HistoricalTreeBoundary*), whether its membership is complete (HistoricalTreeMembership*), and
// each part that is not (HistoricalTreePart*) with why (HistoricalTreeReason*); and the classes of
// the answer's members (HistoricalTreeMember*), which the api package's inventory of them names.
// Generated from HISTORICAL_TREE_CONTENTS, HISTORICAL_TREE_BOUNDARIES, HISTORICAL_TREE_MEMBERSHIPS,
// HISTORICAL_TREE_PARTS, HISTORICAL_TREE_REASONS and HISTORICAL_TREE_MEMBER_CLASSES in
// packages/contracts, so the answer the server writes and the schema a client reads it with
// spell each value once.
const (
${goNamedValues("HistoricalTreeContent", HISTORICAL_TREE_CONTENTS)}
${goNamedValues("HistoricalTreeBoundary", HISTORICAL_TREE_BOUNDARIES)}
${goNamedValues("HistoricalTreeMembership", HISTORICAL_TREE_MEMBERSHIPS)}
${goNamedValues("HistoricalTreePart", HISTORICAL_TREE_PARTS)}
${goNamedValues("HistoricalTreeReason", HISTORICAL_TREE_REASONS)}
${goNamedValues("HistoricalTreeMember", HISTORICAL_TREE_MEMBER_CLASSES)}
)

// SessionHeartbeat is how often a pane's pi-envoy plugin refreshes its listener registration, and
// SessionLiveWindow how long a session's last registration keeps it live to the listener. Three
// heartbeats plus one whole listener call fit inside the live window, so two refreshes may fail
// and the third still completes before the session stops reading live. Generated from
// SESSION_HEARTBEAT_MS and SESSION_LIVE_WINDOW_MS in packages/contracts, whose doc comments state
// that arrangement, so the pane's refresh and the listener's window cannot drift apart.
const SessionHeartbeat = ${SESSION_HEARTBEAT_MS} * time.Millisecond
const SessionLiveWindow = ${SESSION_LIVE_WINDOW_MS} * time.Millisecond

// ListenerCallTimeout is how long one attempt of an envoy-client call waits for the listener,
// ListenerCallRetryDelay the longest wait before the next attempt, which the client draws
// uniformly from half of it to all of it, and ListenerCallAttempts how many attempts one call
// makes. Together they give the most a whole call takes, its budget, which the heartbeat interval
// is set to leave room for. Generated from LISTENER_CALL_TIMEOUT_MS, LISTENER_CALL_RETRY_DELAY_MS
// and LISTENER_CALL_ATTEMPTS in packages/contracts so the client's timing and every check of that
// budget are computed from one set of numbers.
const ListenerCallTimeout = ${LISTENER_CALL_TIMEOUT_MS} * time.Millisecond
const ListenerCallRetryDelay = ${LISTENER_CALL_RETRY_DELAY_MS} * time.Millisecond
const ListenerCallAttempts = ${LISTENER_CALL_ATTEMPTS}

// BusUnansweredPrefix opens the error of the 503 the listener answers when its message bus did not
// answer a request, except a send whose lookup of its idempotency_key's message id got no answer,
// which published nothing and opens with MessageNotSentPrefix. Generated from
// BUS_UNANSWERED_PREFIX in packages/contracts, which envoy-client's isBusUnanswered reads, so the
// words the listener writes and the words a client tells that answer by cannot drift apart.
const BusUnansweredPrefix = ${JSON.stringify(BUS_UNANSWERED_PREFIX)}

// DispatchLoginHeader is the request header a page puts on every write it makes, naming the login
// of the person who pressed it, and DispatchLoginChanged the code of the 409 for one whose caller
// is anyone else: nothing ran. Generated from DISPATCH_LOGIN_HEADER and DISPATCH_LOGIN_CHANGED in
// packages/contracts so the server's check and the page's header cannot drift apart.
const DispatchLoginHeader = ${JSON.stringify(DISPATCH_LOGIN_HEADER)}
const DispatchLoginChanged = ${JSON.stringify(DISPATCH_LOGIN_CHANGED)}

// LegionEpochHeader is the request header that names a Legion daemon write's project and epoch
// (<project>/<epoch>), which Dispatch compares with the project's fence; a daemon write without it
// is at epoch 0. The codes beside it are the fence's refusals a client can act on: StaleEpochCode,
// a write below the fence or with no header above 0; EpochNotRaisedCode, a write above the fence;
// FenceBusyCode and FenceNotCheckedCode, a raise of the fence, answered with a Retry-After. Beside
// them, RoleHoldersChangedCode refuses a write of an issue's role-holder set whose
// expected_revision is not the stored set's, once its epoch passed the fence's first check. Generated from LEGION_EPOCH_HEADER and the *_CODE constants beside it in
// packages/contracts, so the server's answers and every client's reading of them cannot drift apart.
const (
	LegionEpochHeader      = ${JSON.stringify(LEGION_EPOCH_HEADER)}
	StaleEpochCode         = ${JSON.stringify(STALE_EPOCH_CODE)}
	EpochNotRaisedCode     = ${JSON.stringify(EPOCH_NOT_RAISED_CODE)}
	FenceBusyCode          = ${JSON.stringify(FENCE_BUSY_CODE)}
	FenceNotCheckedCode    = ${JSON.stringify(FENCE_NOT_CHECKED_CODE)}
	RoleHoldersChangedCode = ${JSON.stringify(ROLE_HOLDERS_CHANGED_CODE)}
)

// DispatchAsksHeader is the request header a reader of the text routes (and /api/v2 artifact reads
// with include=text) sends, as Dispatch-Asks: 1, to say that it reads their asks member and should
// be served markdown with none of an ask block's eight server-owned attributes. Generated from
// DISPATCH_ASKS_HEADER in packages/contracts so the server and every client name it once.
const DispatchAsksHeader = ${JSON.stringify(DISPATCH_ASKS_HEADER)}

// DispatchDocumentRetiredHeader is the response header on a read of one document whose retirement
// record holds it at the read's cut (GET /api/v1/artifacts/{id} and the issue and project slug
// forms), and DispatchDocumentRetiredValue its value, a structured-field true. A retired document
// is in no list of its owner's documents and takes no new text, and each version it saved stays
// readable. The fact rides in a header, never in the strict JSON body a client of an earlier
// release reads, and a refusal carries none. Generated from DISPATCH_DOCUMENT_RETIRED_HEADER and
// DISPATCH_DOCUMENT_RETIRED_VALUE in packages/contracts so the server and every client name it
// once.
const DispatchDocumentRetiredHeader = ${JSON.stringify(DISPATCH_DOCUMENT_RETIRED_HEADER)}
const DispatchDocumentRetiredValue = ${JSON.stringify(DISPATCH_DOCUMENT_RETIRED_VALUE)}

// IDAmbiguous is the code of the 409 an id written as a prefix two items or more carry is
// refused with, on a page address, a dispatch:// reference and a dashboard address in text, and
// on a route that takes an id in its path; the refusal's candidates list the items it names.
// Generated from ID_AMBIGUOUS in packages/contracts so the server's refusal and the page that
// lists its candidates cannot drift apart.
const IDAmbiguous = ${JSON.stringify(ID_AMBIGUOUS)}

// DispatchSignInRequired is the code of the 403 for a write by a broker-issued access token that
// names a session and a service but no person under the project scope person: the machine
// holding it has signed nobody in. A job's token, under named or public, and an exchange account
// entry's token naming no person, under named, write as their service.
// Generated from DISPATCH_SIGN_IN_REQUIRED in packages/contracts so the server's refusal and
// every client's reading of it cannot drift apart.
const DispatchSignInRequired = ${JSON.stringify(DISPATCH_SIGN_IN_REQUIRED)}

// DispatchReadOnlyToken is the code of the 403 for a request by a read-only token (any token that
// holds read, a broker's or a personal one) to a route outside the read class and the
// caller-introspection routes: the route ran nothing, and the request wrote only the record of
// the token's use. Generated from DISPATCH_READ_ONLY_TOKEN in packages/contracts so the
// server's refusal and every client's reading of it cannot drift apart.
const DispatchReadOnlyToken = ${JSON.stringify(DISPATCH_READ_ONLY_TOKEN)}

// DispatchApproveOnlyToken is the code of the 403 for a request by an approve-only token - the
// token the secrets broker mints for a person's approve grant and spends through Cipher's proxy -
// to a route outside the approve list and the caller-introspection routes, or for its answer
// of an ask that is not an approval request: nothing ran, and the request wrote only the record
// of the token's use. Generated from DISPATCH_APPROVE_ONLY_TOKEN in packages/contracts so the
// server's refusal and every client's reading of it cannot drift apart.
const DispatchApproveOnlyToken = ${JSON.stringify(DISPATCH_APPROVE_ONLY_TOKEN)}

// DispatchDelegationOnlyToken is the code of a 403 when a delegated session token requests an
// operation, body or project outside its delegation policy. Generated from
// DISPATCH_DELEGATION_ONLY_TOKEN so the server and its clients share the refusal code.
const DispatchDelegationOnlyToken = ${JSON.stringify(DISPATCH_DELEGATION_ONLY_TOKEN)}

// DispatchAsOfTokenNotServed is the code of the 403 for a request by a read-only token that
// carries a cut (as_of) to GET /ws/live, to GET /ws/doc/{room} or to a read that holds no past
// answer, except GET /api/v1/whoami, GET /api/v2/me and the caller-introspection routes. A route
// that answers as_of answers as of the cut, the two identity reads name the cut, and
// caller-introspection routes answer with no cut. The refused route ran nothing rather than
// answer with the present.
// Generated from DISPATCH_AS_OF_TOKEN_NOT_SERVED in packages/contracts so the server's refusal and
// every client's reading of it cannot drift apart.
const DispatchAsOfTokenNotServed = ${JSON.stringify(DISPATCH_AS_OF_TOKEN_NOT_SERVED)}

func NowMillis() int64 {
	return time.Now().UnixMilli()
}

// DispatchIssueSubject names an issue's event under its project and then its key
// (notifications.dispatch.issue.INFRA.INFRA-12.comment.created), AgentSubject one session's
// message under its project, RoleSubject a role's lane under the project it works for, each with
// NoProject for none, and LegionWakeSubject the wake lane of the Legion deployment whose project
// token is token. LegacyAgentSubject is a session's agent subject in the old form, with no
// project, which every reader takes too until the old form is refused (subject_project.go).
// Generated from dispatchIssueSubject, agentSubject, roleSubject, legionWakeSubject and
// legacyAgentSubject in packages/contracts, so the two languages write one name.
func DispatchIssueSubject(project, issueKey, typ string) string {
	return ${dispatchIssueSubjectText}
}

// DispatchDocumentSubject names a document event under its project and slug.
func DispatchDocumentSubject(project, slug, typ string) string {
	return ${dispatchDocumentSubjectText}
}

// DispatchProjectSubject names an event of a project.
func DispatchProjectSubject(project, typ string) string {
	return ${dispatchProjectSubjectText}
}

func AgentSubject(project, session string) string {
	return ${agentSubjectText}
}

func LegacyAgentSubject(session string) string {
	return ${legacyAgentSubjectText}
}

func LegacyDispatchIssueSubject(issueKey, typ string) string {
	return ${legacyDispatchIssueSubjectText}
}

// DispatchRecordSubject names a record of an issue (step.recorded, plan.recorded, milestone.recorded)
// under the issue's project and then its key
// (notifications.dispatch.record.ACME.ACME-12.step.recorded): a row of Dispatch's event log that
// no issue owns, which the outbox publishes on this family alone, and which no Legion daemon's
// durable filter takes. It takes any type, since this package cannot import model: the outbox's
// envelope (internal/dispatch/outbox) refuses a record row of a type outside
// model.RecordEventTypes. Generated from dispatchRecordSubject in packages/contracts, so the two
// languages write one name.
func DispatchRecordSubject(project, issueKey, typ string) string {
	return ${dispatchRecordSubjectText}
}

func RoleSubject(project, role string) string {
	return ${roleSubjectText}
}

// RoleTopic names the legacy role lane from its unchanged claim token.
func RoleTopic(token string) string {
	return ${roleTopicText}
}

// KeptRoleSubject names the lane where a role's messages wait until the role has a holder. The role
// keeps its spelling, as RoleTopic writes it.
func KeptRoleSubject(role string) string {
	return ${keptRoleSubjectText}
}

func LegionWakeSubject(token string) string {
	return ${legionWakeSubjectText}
}

// LegionStateSubject names one deployment's lane, or every deployment's lane for token "*".
func LegionStateSubject(token string) string {
	return ${legionStateSubjectText}
}

const LegionWorkerSuffix = ${JSON.stringify(LEGION_WORKER_SUFFIX)}

func LegionWorkerSubject(token string) string {
	return ${legionWorkerSubjectText}
}

// MergeBotRunSubject is an event of a merge bot runner's run for the Legion deployment whose
// project token is token: started, finished or unavailable, as
// notifications.legion.<token>.mergebot.run.<event>. The family is the runner's to publish, and
// this build reads it nowhere; "*" in both places names the whole family, as a grant writes it.
// Generated from mergeBotRunSubject in packages/contracts, so a publish and a filter name one family.
func MergeBotRunSubject(token, event string) string {
	return ${mergeBotRunSubjectText}
}

// GithubFilter names a GitHub subject filter without sanitizing its wildcards.
func GithubFilter(pattern string) string {
	return ${githubFilterText}
}

// GithubRepositoryPrefix begins every GitHub subject with its repository's owner and name, each one
// segment: a name may hold a dot, which a NATS subject splits on. Mirrored on the TS side as
// \`githubRepositoryPrefix\`.
func GithubRepositoryPrefix(owner, repo string) string {
	return GithubTopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo)
}

func GithubSubject(owner string, repo string, kind string) string {
	return GithubRepositoryPrefix(owner, repo) + "." + kind
}

// GithubCIKind is the kind token, after a repository, under which every CI subject of GitHub's lane
// sits: notifications.github.<owner>.<repo>.ci.>. The copy GitHub's lane carries of a CI delivery
// (GithubCICopy), notifications.github.<owner>.<repo>.ci.<event>.<token>, is one of them.
// check_run and check_suite are named by it in githubEventKinds too, and the listener publishes no
// other envelope of either: a pull request's CI folds into the CI store, and a finished Actions job
// is also published as job.<run_id>.completed.
const GithubCIKind = ${JSON.stringify(GITHUB_CI_KIND)}

// GithubCIRepair is the last token of GithubCIRepairSubject.
const GithubCIRepair = ${JSON.stringify(GITHUB_CI_REPAIR)}

// GithubCIRepairSubject names the lane of the repair messages of one repository's CI events.
func GithubCIRepairSubject(owner, repo string) string {
	return ${githubCIRepairSubjectText}
}

func SlackSubject(team string, channel string, kind string) string {
	return "notifications.slack." + team + "." + channel + "." + kind
}

// SanitizeSubjectSegment makes a value one NATS subject segment: each character that
// native.ValidSubjectToken refuses, a dot, the wildcards * and >, white space and control
// characters, becomes an underscore, and so does each run of bytes that are not UTF-8. A slash is
// kept, and an empty value stays empty. Generated from SUBJECT_SEGMENT_REPLACED in
// packages/contracts, which \`sanitizeSubjectSegment\` reads too, so what the listener publishes and
// what a consumer expects cannot drift apart.
func SanitizeSubjectSegment(value string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(subjectSegmentReplaced, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(value, "_"))
}

const subjectSegmentReplaced = ${goASCIIString(SUBJECT_SEGMENT_REPLACED.join(""))}

func SlackThreadSubject(team, channel, threadTs, kind string) string {
	return "notifications.slack." + team + "." + channel + ".thread." + SanitizeSubjectSegment(threadTs) + "." + kind
}

// SubjectMaxBytes is the longest subject the bus publishes on, in bytes: bus's maxSubjectBytes, the
// NATS server's 4 KiB max control line less the rest of the longest protocol line nats.go sends.
// The bus refuses a longer subject before sending it, since the server would close the connection
// over it. Generated from SUBJECT_MAX_BYTES in packages/contracts.
const SubjectMaxBytes = ${SUBJECT_MAX_BYTES}

// GithubPushSubject names a push by its ref name, one segment, sanitized. The ref is the one part of
// a GitHub subject that GitHub bounds only as git does, which is not at all, so a subject past
// SubjectMaxBytes keeps of the segment what fits, cut between runes, followed by ~ and the first 16
// hex digits of the SHA-256 of the whole ref name, and is then at most SubjectMaxBytes: the bus
// publishes it, and two refs that share the kept text still have two subjects. Git refuses ~ in a
// ref, so a cut segment is never another ref's whole one. A consumer that needs the exact ref reads
// the payload's ref. Mirrored on the TS side as \`githubPushSubject\`.
func GithubPushSubject(owner, repo, refType, refName string) string {
	prefix := GithubRepositoryPrefix(owner, repo) + ".push." + refType + "."
	segment := SanitizeSubjectSegment(refName)
	if len(prefix)+len(segment) <= SubjectMaxBytes {
		return prefix + segment
	}
	digest := sha256.Sum256([]byte(refName))
	suffix := "~" + hex.EncodeToString(digest[:8])
	keep := max(SubjectMaxBytes-len(prefix)-len(suffix), 0)
	for keep > 0 && !utf8.RuneStart(segment[keep]) {
		keep--
	}
	return prefix + segment[:keep] + suffix
}

func GithubWorkflowSubject(owner, repo, workflowFilename, action string) string {
	return GithubRepositoryPrefix(owner, repo) + ".workflow." + SanitizeSubjectSegment(workflowFilename) + "." + action
}

// GithubDefaultBranchWorkflowSubject is the second subject of a run of a workflow on its
// repository's default branch, of the repository's own head: its workflow file, its action and its
// trigger event, each one segment, sanitized. Mirrored on the TS side as
// \`githubDefaultBranchWorkflowSubject\`.
func GithubDefaultBranchWorkflowSubject(owner, repo, workflowFilename, action, event string) string {
	return GithubRepositoryPrefix(owner, repo) + ".default_branch.workflow." + SanitizeSubjectSegment(workflowFilename) + "." + SanitizeSubjectSegment(action) + "." + SanitizeSubjectSegment(event)
}

// GithubJobSubject names a finished GitHub Actions job on the default branch, of a run with no pull
// request, by its run. Mirrored on the TS side as \`githubJobSubject\`.
func GithubJobSubject(owner, repo, runID, action string) string {
	return GithubRepositoryPrefix(owner, repo) + ".job." + SanitizeSubjectSegment(runID) + "." + action
}

func GithubResourceSubject(owner string, repo string, resourceType string, resourceNumber string) string {
	return GithubRepositoryPrefix(owner, repo) + "." + resourceType + "." + resourceNumber
}

const GhostWisprTopicPrefix = "notifications.ghostwispr."

func GhostWisprSubject(sessionId string, kind string) string {
	return GhostWisprTopicPrefix + sessionId + "." + kind
}

// AgentStreamSubjectPrefix roots the live agent conversation stream. Generated from
// AGENT_STREAM_SUBJECT_PREFIX in packages/contracts so the session that publishes its own turns
// and the Dispatch relay that forwards them to a browser cannot drift apart. It sits outside
// "notifications." deliberately: that family is what the notification stream captures, so every
// frame travels over core NATS and the bus retains none of it.
const AgentStreamSubjectPrefix = ${JSON.stringify(AGENT_STREAM_SUBJECT_PREFIX)}

const (
	AgentStreamProtocol = ${AGENT_STREAM_PROTOCOL}
	AgentStreamHistoryCursorBytes = ${AGENT_STREAM_HISTORY_CURSOR_BYTES}
	AgentStreamHistoryMessages = ${AGENT_STREAM_LIMITS.historyMessages}
	AgentStreamHistoryBytes = ${AGENT_STREAM_LIMITS.historyBytes}
)

// The live stream's limits on one row and on the lists beside the rows. Characters are UTF-16 code units,
// as the page counts them.
const (
	AgentStreamPartChars = ${AGENT_STREAM_LIMITS.partChars}
	AgentStreamToolChars = ${AGENT_STREAM_LIMITS.toolChars}
	AgentStreamToolTitleChars = ${AGENT_STREAM_LIMITS.toolTitleChars}
	AgentStreamToolLineChars = ${AGENT_STREAM_TOOL_LIMITS.lineChars}
	AgentStreamToolDiffLines = ${AGENT_STREAM_TOOL_LIMITS.diffLines}
	AgentStreamToolDiffChars = ${AGENT_STREAM_TOOL_LIMITS.diffChars}
	AgentStreamToolViewBytes = ${AGENT_STREAM_TOOL_LIMITS.viewBytes}
	AgentStreamModelChars = ${AGENT_STREAM_LIMITS.modelChars}
	AgentStreamCommands = ${AGENT_STREAM_LIMITS.commands}
	AgentStreamCommandNameChars = ${AGENT_STREAM_LIMITS.commandNameChars}
	AgentStreamCommandDescriptionChars = ${AGENT_STREAM_LIMITS.commandDescriptionChars}
	AgentStreamImages = ${AGENT_STREAM_LIMITS.images}
	AgentStreamImageTypeChars = ${AGENT_STREAM_LIMITS.imageTypeChars}
	AgentStreamSnapshotIntervalMS = ${AGENT_STREAM_LIMITS.snapshotIntervalMs}
	AgentStreamPlanEntries = ${AGENT_STREAM_WORK_LIMITS.planEntries}
	AgentStreamSubagents = ${AGENT_STREAM_WORK_LIMITS.subagents}
	AgentStreamWorkTextChars = ${AGENT_STREAM_WORK_LIMITS.textChars}
	AgentStreamTruncationSuffix = ${JSON.stringify(AGENT_STREAM_TRUNCATION_SUFFIX)}
)

// AgentStreamHistoryProbe is the history cursor that asks whether a session serves history pages
// at all, without reading turns.
const AgentStreamHistoryProbe = ${JSON.stringify(AGENT_STREAM_HISTORY_PROBE)}

// DispatchAgentHistoryProbeHeader is the request header a history probe sends as "true" to be
// answered 200 with supported:false, rather than 409 AGENT_HISTORY_NO_ANSWER, when the session's
// reply is missing, timed out or invalid. Generated from DISPATCH_AGENT_HISTORY_PROBE_HEADER in
// packages/contracts so the server and the dashboard name it once.
const DispatchAgentHistoryProbeHeader = ${JSON.stringify(DISPATCH_AGENT_HISTORY_PROBE_HEADER)}

// The live stream's stop timeout and limits, shared with the session and the viewer.
// Turn IDs and reasons are counted as Unicode code points.
const (
	AgentStreamInterruptAnswerMS = ${AGENT_STREAM_INTERRUPT_ANSWER_MS}
	AgentStreamInterruptLateAnswerMS = ${AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS}
	AgentStreamTurnIDChars = ${AGENT_STREAM_LIMITS.turnIdChars}
	AgentStreamStopReasonChars = ${AGENT_STREAM_LIMITS.stopReasonChars}
	AgentStreamWithdrawnMessages = ${AGENT_STREAM_LIMITS.withdrawnMessages}
)

func AgentStreamFramesSubject(sessionID string) string {
	return AgentStreamSubjectPrefix + sessionID + ".frames"
}

func AgentStreamControlSubject(sessionID string) string {
	return AgentStreamSubjectPrefix + sessionID + ".control"
}

func WhatsappSubject(phone, jid, kind string) string {
	return "notifications.whatsapp." + phone + "." + jid + "." + kind
}`;

function title(text: string) {
  if (text === "id") return "ID";
  return (text[0]?.toUpperCase() + text.slice(1)).replace(/Id$/, "ID");
}

function name(key: string) {
  return key.split("_").map(title).join("");
}

function mapValues(prop: Prop): Prop | undefined {
  if (prop.type !== "object" || prop.properties) return undefined;
  return prop.additionalProperties === false ? undefined : prop.additionalProperties;
}

function envelopeKind(prop: Prop, req: Set<string>, key: string) {
  const goType = prop["x-go-type"];
  if (goType) return goType;
  if (prop.type === "object") {
    const values = mapValues(prop);
    if (values) {
      if (values.type !== "string") throw new Error(`unsupported map values for ${key}`);
      return "map[string]string";
    }
    if (!prop.properties) throw new Error(`missing object properties for ${key}`);
    return `*Envelope${name(key)}`;
  }
  if (prop.type === "array") {
    if (prop.items?.type !== "string") {
      throw new Error(`unsupported array items for ${key}`);
    }
    return "[]string";
  }
  if (!prop.type) throw new Error(`${key} has no type and no x-go-type`);
  const base = map[prop.type];
  if (req.has(key) || prop.type === "string") return base;
  return `*${base}`;
}

function envelopeField(key: string, prop: Prop, req: Set<string>, wide: number, types: number) {
  const n = name(key);
  const t = envelopeKind(prop, req, key);
  const tag = req.has(key) ? key : `${key},omitempty`;
  return `\t${n.padEnd(wide)} ${t.padEnd(types)} \`json:"${tag}"\``;
}

function check(access: string, path: string, prop: Prop, depth = 1) {
  const indent = "\t".repeat(depth);
  if (prop.type === "string") {
    return `${indent}if strings.TrimSpace(${access}) == "" {\n${indent}\treturn fmt.Errorf("${path} is required")\n${indent}}`;
  }
  if (prop.type === "integer") {
    return `${indent}if ${access} == 0 {\n${indent}\treturn fmt.Errorf("${path} must be set")\n${indent}}`;
  }
  throw new Error(`unsupported required envelope type for ${path}`);
}

function valueChecks(key: string, prop: Prop, optional: boolean) {
  if (prop["x-go-type"]) {
    return `\tif err := e.${name(key)}.Validate(); err != nil {\n\t\treturn err\n\t}`;
  }
  if (!prop.enum?.length) return "";
  const n = name(key);
  const indent = optional ? "\t\t" : "\t";
  const list = prop.enum
    .map((item) => {
      if (typeof item !== "string") {
        throw new Error(`${key}'s enum holds ${JSON.stringify(item)} and names no x-go-type`);
      }
      return `"${item}"`;
    })
    .join(", ");
  const body = [
    `${indent}switch e.${n} {`,
    `${indent}case ${list}:`,
    `${indent}default:`,
    `${indent}\treturn fmt.Errorf("${key} must be one of: ${prop.enum.join(", ")}")`,
    `${indent}}`,
  ].join("\n");
  if (!optional) return body;
  return `\tif e.${n} != "" {\n${body}\n\t}`;
}

function objectChecks(key: string, prop: Prop) {
  if (prop.type !== "object" || !prop.properties) {
    throw new Error(`missing object properties for ${key}`);
  }
  const access = `e.${name(key)}`;
  const checks = (prop.required ?? []).map((nestedKey) => {
    const nestedProp = prop.properties?.[nestedKey];
    if (!nestedProp) throw new Error(`missing property for required field ${key}.${nestedKey}`);
    return check(`${access}.${name(nestedKey)}`, `${key}.${nestedKey}`, nestedProp, 2);
  });
  if (!checks.length) return "";
  return `\tif ${access} != nil {\n${checks.join("\n")}\n\t}`;
}

function boundChecks(owner: string, path: string, schema: Pick<Prop, "properties" | "required">) {
  const required = new Set(schema.required ?? []);
  return Object.entries(schema.properties ?? {}).flatMap(([key, prop]): string[] => {
    const access = `${owner}.${name(key)}`;
    if (prop.type !== "object" || !prop.properties) {
      return [boundCheck(access, path + key, prop, !required.has(key), path ? 2 : 1)].filter(
        Boolean
      );
    }
    const nested = boundChecks(access, `${key}.`, prop);
    return nested.length ? [`\tif ${access} != nil {\n${nested.join("\n")}\n\t}`] : [];
  });
}

function boundCheck(access: string, path: string, prop: Prop, pointer: boolean, depth: number) {
  if (prop["x-go-type"]) return "";
  const indent = "\t".repeat(depth);
  const refuse = (test: string, why: string) =>
    `${indent}if ${test} {\n${indent}\treturn fmt.Errorf("${path} ${why}")\n${indent}}`;
  if (prop.type === "integer") {
    const value = pointer ? `*${access}` : access;
    const past = `${value} < ${prop.minimum} || ${value} > ${prop.maximum}`;
    return refuse(pointer ? `${access} != nil && (${past})` : past, integerRule(prop));
  }
  if (prop.type === "string" && (prop.minLength ?? 0) > 1) {
    return refuse(
      `${access} != "" && utf8.RuneCountInString(${access}) < ${prop.minLength}`,
      `must hold at least ${prop.minLength} characters`
    );
  }
  return "";
}

function renderEnvelopeObject(key: string, prop: Prop) {
  if (prop.type !== "object" || !prop.properties) {
    throw new Error(`missing object properties for ${key}`);
  }
  const properties = prop.properties;
  const keys = Object.keys(properties);
  const req = new Set(prop.required ?? []);
  const wide = Math.max(...keys.map((nestedKey) => name(nestedKey).length));
  const types = Math.max(
    ...keys.map((nestedKey) => envelopeKind(properties[nestedKey], req, nestedKey).length)
  );
  const body = keys
    .map((nestedKey) => envelopeField(nestedKey, properties[nestedKey], req, wide, types))
    .join("\n");
  return `type Envelope${name(key)} struct {
${body}
}`;
}

function renderEnvelope(schema: Schema) {
  if (schema.type !== "object") throw new Error("envelope schema must be an object");
  const keys = Object.keys(schema.properties);
  const req = new Set(schema.required ?? []);
  const wide = Math.max(...keys.map((key) => name(key).length));
  const types = Math.max(
    ...keys.map((key) => envelopeKind(schema.properties[key], req, key).length)
  );
  const body = keys
    .flatMap((key) => [
      ...(key === "format"
        ? ['\tIgnoredFormat ignoredEnvelopeFormat `json:"FORMAT,omitzero"`']
        : []),
      envelopeField(key, schema.properties[key], req, wide, types),
    ])
    .join("\n");
  const checks = (schema.required ?? [])
    .map((key) => {
      const prop = schema.properties[key];
      if (!prop) throw new Error(`missing property for required field ${key}`);
      return check(`e.${name(key)}`, key, prop);
    })
    .join("\n");
  const optionalStringChecks = keys
    .flatMap((key) => {
      const prop = schema.properties[key];
      if (req.has(key) || prop.type !== "string" || (prop.minLength ?? 0) < 1) return [];
      const field = `e.${name(key)}`;
      return [
        `\tif ${field} != "" && strings.TrimSpace(${field}) == "" {\n\t\treturn fmt.Errorf("${key} must not be empty")\n\t}`,
      ];
    })
    .join("\n");
  const propertyChecks = keys
    .map((key) => valueChecks(key, schema.properties[key], !req.has(key)))
    .filter(Boolean)
    .join("\n");
  const objects = envelopeObjects(schema);
  const nestedChecks = objects
    .map((key) => objectChecks(key, schema.properties[key]))
    .filter(Boolean)
    .join("\n");
  const validate = [checks, optionalStringChecks, propertyChecks, nestedChecks, "\treturn nil"]
    .filter(Boolean)
    .join("\n");
  const nested = objects
    .map((key) => renderEnvelopeObject(key, schema.properties[key]))
    .join("\n\n");
  return `type Envelope struct {
${body}
}

${nested}

func (e *Envelope) field(key string) any {
	switch key {
${keys
  .filter((key) => key !== "format")
  .map((key) => `\tcase ${JSON.stringify(key)}:\n\t\treturn &e.${name(key)}`)
  .join("\n")}
	}
	return nil
}

func (e Envelope) Validate() error {
${validate}
}

// ValidateSend is Validate and each bound on a field that DecodeEnvelope and the TypeScript readers
// hold. It also passes a format they do not read yet. Validate alone takes a message that was stored
// before the bounds held.
func (e Envelope) ValidateSend() error {
	if err := e.Validate(); err != nil {
		return err
	}
${boundChecks("e", "", schema).join("\n")}
	return nil
}`;
}

function envelopeObjects(schema: Schema) {
  return Object.keys(schema.properties).filter(
    (key) => schema.properties[key].type === "object" && !mapValues(schema.properties[key])
  );
}

function renderDaemonKeyed() {
  return `// Code generated by scripts/gen-go.ts from packages/contracts. DO NOT EDIT.

package dispatch

// IdempotencyKeyHeader is the request header a write names its intent with, the same on every
// retry of that intent, and IdempotencyReplayedHeader the response header (?1) on an answer
// Dispatch replayed from the first request under the key rather than ran again. Generated from
// IDEMPOTENCY_KEY_HEADER and IDEMPOTENCY_REPLAYED_HEADER in packages/contracts.
const IdempotencyKeyHeader = ${JSON.stringify(IDEMPOTENCY_KEY_HEADER)}
const IdempotencyReplayedHeader = ${JSON.stringify(IDEMPOTENCY_REPLAYED_HEADER)}

// IdempotencyKeyMax is the longest key Dispatch takes. Generated from IDEMPOTENCY_KEY_MAX.
const IdempotencyKeyMax = ${IDEMPOTENCY_KEY_MAX}

// The codes of the keyed layer's own answers: a key used for another request (422), a key whose
// first request still runs (409), a key whose request committed and whose answer was lost (409),
// and a first answer that Dispatch gives no copy of. Generated from IDEMPOTENCY_KEY_REUSED,
// IDEMPOTENCY_KEY_IN_FLIGHT, IDEMPOTENCY_KEY_COMMITTED and IDEMPOTENCY_ANSWER_NOT_KEPT in
// packages/contracts.
const IdempotencyKeyReused = ${JSON.stringify(IDEMPOTENCY_KEY_REUSED)}
const IdempotencyKeyInFlight = ${JSON.stringify(IDEMPOTENCY_KEY_IN_FLIGHT)}
const IdempotencyKeyCommitted = ${JSON.stringify(IDEMPOTENCY_KEY_COMMITTED)}
const IdempotencyAnswerNotKept = ${JSON.stringify(IDEMPOTENCY_ANSWER_NOT_KEPT)}

// StaleEpochCode is the code of the 409 a daemon write answers when its epoch is below its project's
// fence. The keyed layer stores no answer for one refused at its commit, so where no part of the
// write had marked the key, the same key runs it again. Generated from STALE_EPOCH_CODE in
// packages/contracts.
const StaleEpochCode = ${JSON.stringify(STALE_EPOCH_CODE)}
// DispatchHandoffBodyMax is the longest handoff body, in UTF-8 bytes, that Dispatch takes: the
// most a completion's report may hold. Generated from DISPATCH_HANDOFF_BODY_MAX in
// packages/contracts.
const DispatchHandoffBodyMax = ${DISPATCH_HANDOFF_BODY_MAX}
`;
}

function renderHistoricalTreeShapes() {
  const shapes: Readonly<Record<string, HistoricalTreeShapeRule>> = HISTORICAL_TREE_SHAPES;
  const rows = Object.entries(shapes).map(([shape, rule]) => {
    if ("arms" in rule) {
      return `\t${JSON.stringify(shape)}: {arms: []string{${rule.arms.map((arm) => JSON.stringify(arm)).join(", ")}}},`;
    }
    const members = Object.entries(rule.members).map(([key, held]) => {
      const fields = [
        `class: contracts.HistoricalTreeMember${name(held.class)}`,
        ...(held.shape === undefined ? [] : [`shape: ${JSON.stringify(held.shape)}`]),
        ...(held.list === true ? ["list: true"] : []),
        ...(held.reason === undefined ? [] : [`reason: ${JSON.stringify(held.reason)}`]),
      ];
      return `\t\t${JSON.stringify(key)}: {${fields.join(", ")}},`;
    });
    return `\t${JSON.stringify(shape)}: {members: map[string]historicalTreeMember{\n${members.join("\n")}\n\t}},`;
  });
  return `//go:build testhooks

// Code generated by scripts/gen-go.ts from src/dispatch-api-history-absent.ts. DO NOT EDIT.

package apitest

import (
	"github.com/sjawhar/envoy/internal/contracts"
)

// historicalTreeShapes is every object of the issue tree answered at a stored version
// (displaymodel.HistoricalIssueTreeRead), by the Go type that writes it, with each member's class, the
// object it holds and, for a member that may be unknown or is excluded, why. Generated from
// HISTORICAL_TREE_SHAPES in packages/contracts, the one inventory of the answer's members.
var historicalTreeShapes = map[string]historicalTreeShape{
${rows.join("\n")}
}
`;
}

function renderListenerwireEnvelope(envelope: Schema) {
  return `// Code generated by scripts/gen-go.ts from packages/contracts. DO NOT EDIT.

package listenerwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

${renderEnvelope(envelope)}

const WorkerTextSHA256Pattern = ${JSON.stringify(WORKER_TEXT_SHA256_PATTERN.source)}
${renderEnvelopeDecoderGo(envelope)}

// UncapturedTopicWarning is the warning POST /v1/interests/subscribe answers for topic, a
// notification topic that no stream subject captures yet, that is no role lane and that reaches
// no private stream subject: the registration keeps it for sessionID in the row, and nothing is
// delivered on it until a stream subject captures it (uncapturedTopics in cmd/listener). Generated
// from uncapturedTopicWarning in packages/contracts, so the listener and the plugins read one
// sentence. A plugin hides the warning of a topic its caller did not name only when the warning is
// this exact text for that topic and the answer's session_id (warningsForNamedTopics in
// @legion/envoy-client). A plugin built on other words shows every such warning.
func UncapturedTopicWarning(topic, sessionID string) string {
	return ${uncapturedTopicWarningText}
}
`;
}

function renderContracts(envelope: Schema) {
  const aliases = [
    "Envelope",
    "EnvelopeFormat",
    "UnsupportedEnvelopeFormatError",
    ...envelopeObjects(envelope).map((key) => `Envelope${name(key)}`),
  ]
    .map((type) => `type ${type} = listenerwire.${type}`)
    .join("\n");
  return `// Code generated by packages/contracts/scripts/gen-go.ts from
// packages/contracts/schemas/envelope.schema.json. DO NOT EDIT.

package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire"
)

// The envelope and the types of its object properties are listenerwire's
// (listenerwire/envelope_generated.go), named here as well.
${aliases}

${keep}
`;
}

function renderKeyShapes() {
  const projectKeyShape = PROJECT_KEY_PATTERN.source.slice(1, -1);
  return `// Code generated by packages/contracts/scripts/gen-go.ts from
// packages/contracts/src/dispatch-tools-constants.ts. DO NOT EDIT.

package keyshape

// ProjectKeyPattern matches a whole project key.
const ProjectKeyPattern = ${JSON.stringify(PROJECT_KEY_PATTERN.source)}

// ProjectKeyShape matches a project key without anchors.
const ProjectKeyShape = ${JSON.stringify(projectKeyShape)}

// IssueNumberShape matches a positive issue number with no leading zero.
const IssueNumberShape = ${JSON.stringify(ISSUE_NUMBER_SHAPE)}

// IssueKeyShape matches an issue key without anchors.
const IssueKeyShape = ProjectKeyShape + "-" + IssueNumberShape

// ProjectNumberShape identifies a project followed by decimal digits, without validating an issue number.
const ProjectNumberShape = ${JSON.stringify(PROJECT_NUMBER_SHAPE)}
`;
}

type BlockProp = {
  description?: string;
  type?: "object" | "array" | "string" | "integer" | "boolean";
  $ref?: string;
  const?: string;
  default?: unknown;
  enum?: string[];
  items?: BlockProp;
  anyOf?: BlockProp[];
  properties?: Record<string, BlockProp>;
  required?: string[];
  additionalProperties?: BlockProp;
  "x-ordered"?: boolean;
  "x-go-type"?: string;
  "x-go-constants"?: Record<string, string>;
};

type BlockSchemaDocument = BlockProp & { title: string; $defs: Record<string, BlockProp> };

function blockRefName(ref: string) {
  const referenced = ref.split("/").pop();
  if (!referenced) throw new Error(`unsupported block schema $ref ${ref}`);
  return referenced;
}

function blockDescription(prop: BlockProp, what: string) {
  if (!prop.description) throw new Error(`block schema ${what} has no description`);
  return prop.description;
}

function blockDoc(text: string) {
  return ["/**", ...blockComment(text, " * "), " */"];
}

function blockGoType(prop: BlockProp): string {
  if (prop.$ref) return blockRefName(prop.$ref);
  if (prop.anyOf) return "any";
  switch (prop.type) {
    case "string":
      return "string";
    case "integer":
      return "int";
    case "boolean":
      return prop.default === true ? "*bool" : "bool";
    case "array":
      if (!prop.items) throw new Error("a block schema array has no items");
      return `[]${blockGoType(prop.items)}`;
    case "object": {
      const values = prop.additionalProperties;
      if (!values) throw new Error("a block schema object property needs additionalProperties");
      if (!prop["x-ordered"]) return `map[string]${blockGoType(values)}`;
      const goType = prop["x-go-type"];
      if (!goType) throw new Error("an ordered block schema object property needs x-go-type");
      return goType;
    }
    default:
      throw new Error(`unsupported block schema type ${prop.type}`);
  }
}

function blockTypeScriptType(prop: BlockProp): string {
  if (prop.$ref) return blockRefName(prop.$ref);
  if (prop.anyOf) return prop.anyOf.map(blockTypeScriptType).join(" | ");
  switch (prop.type) {
    case "string":
      return prop.const === undefined ? "string" : JSON.stringify(prop.const);
    case "integer":
      return "number";
    case "boolean":
      return "boolean";
    case "array":
      if (!prop.items) throw new Error("a block schema array has no items");
      return `readonly ${blockTypeScriptType(prop.items)}[]`;
    case "object": {
      const values = prop.additionalProperties;
      if (!values) throw new Error("a block schema object property needs additionalProperties");
      return `Readonly<Record<string, ${blockTypeScriptType(values)}>>`;
    }
    default:
      throw new Error(`unsupported block schema type ${prop.type}`);
  }
}

function blockFields(typeName: string, prop: BlockProp) {
  if (!prop.properties) throw new Error(`block schema object ${typeName} has no properties`);
  const req = new Set(prop.required ?? []);
  return Object.entries(prop.properties).map(([key, field]) => ({
    key,
    field,
    required: req.has(key),
  }));
}

function renderBlockGoStruct(typeName: string, prop: BlockProp) {
  const fields = blockFields(typeName, prop).map(({ key, field, required }) => {
    const tag = required ? key : `${key},omitempty`;
    const doc = field.$ref
      ? []
      : blockComment(blockDescription(field, `${typeName}.${key}`), "\t// ");
    return [...doc, `\t${name(key)} ${blockGoType(field)} \`json:"${tag}"\``].join("\n");
  });
  return [
    ...blockComment(blockDescription(prop, typeName), "// "),
    `type ${typeName} struct {`,
    ...fields,
    "}",
  ].join("\n");
}

function renderBlockGoEnum(typeName: string, prop: BlockProp) {
  const constants = prop["x-go-constants"];
  if (!prop.enum?.length || !constants) {
    throw new Error(`block schema enum ${typeName} needs enum values and x-go-constants`);
  }
  const values = prop.enum.map((value) => {
    const constant = constants[value];
    if (!constant) throw new Error(`block schema enum ${typeName} value ${value} has no constant`);
    return `\t${constant} ${typeName} = ${JSON.stringify(value)}`;
  });
  return [
    ...blockComment(blockDescription(prop, typeName), "// "),
    `type ${typeName} string`,
    "",
    "const (",
    ...values,
    ")",
  ].join("\n");
}

function renderBlockInterface(typeName: string, prop: BlockProp) {
  const fields = blockFields(typeName, prop).map(({ key, field, required }) => {
    const doc = field.$ref
      ? []
      : blockDoc(blockDescription(field, `${typeName}.${key}`)).map((line) => `  ${line}`);
    const optional = required ? "" : "?";
    return [...doc, `  readonly ${key}${optional}: ${blockTypeScriptType(field)};`].join("\n");
  });
  return [
    ...blockDoc(blockDescription(prop, typeName)),
    `export interface ${typeName} {`,
    ...fields,
    "}",
  ].join("\n");
}

function renderBlockUnion(typeName: string, prop: BlockProp) {
  if (!prop.enum?.length) throw new Error(`block schema enum ${typeName} has no values`);
  const values = prop.enum.map((value) => JSON.stringify(value));
  const line = `export type ${typeName} = ${values.join(" | ")};`;
  const body =
    line.length <= 100
      ? line
      : `export type ${typeName} =\n${values.map((value) => `  | ${value}`).join("\n")};`;
  return [...blockDoc(blockDescription(prop, typeName)), body].join("\n");
}

function renderBlockSchemaGo(document: BlockSchemaDocument) {
  const definitions = Object.entries(document.$defs).map(([typeName, definition]) =>
    definition.enum
      ? renderBlockGoEnum(typeName, definition)
      : renderBlockGoStruct(typeName, definition)
  );
  return `// Code generated by packages/contracts/scripts/gen-go.ts from
// packages/contracts/schemas/block-schema.schema.json. DO NOT EDIT.

package pmdoc

${renderBlockGoStruct(document.title, document)}

${definitions.join("\n\n")}
`;
}

function renderBlockSchemaTypes(document: BlockSchemaDocument) {
  const definitions = Object.entries(document.$defs).map(([typeName, definition]) =>
    definition.enum
      ? renderBlockUnion(typeName, definition)
      : renderBlockInterface(typeName, definition)
  );
  return `// Code generated by scripts/gen-go.ts from schemas/block-schema.schema.json. DO NOT EDIT.

${renderBlockInterface(document.title, document)}

${definitions.join("\n\n")}
`;
}

const checkOnly = process.argv.includes("--check");
const envoyWebOnly = process.argv.includes("--envoy-web-only");
if (checkOnly && envoyWebOnly) {
  throw new Error("gen-go --check checks every output: remove --envoy-web-only");
}

const envelope = readEnvelopeSchema(await Bun.file(envelopeFile).json()) as Schema;
const blockSchema = (await Bun.file(blockSchemaFile).json()) as BlockSchemaDocument;

const launcher = await Bun.file(launcherFile).json();

const dispatchFrameSchema = renderDispatchFrameSchema();
const renderedTools = renderDispatchTools();

function renderRoleSendCauses(): string {
  return `// Code generated by packages/contracts/scripts/gen-go.ts from src/dispatch-api-constants.ts. DO NOT EDIT.

package rolesend

// UnconfirmedCause is what a send to a role records when Envoy's role service did not say what became
// of it (MaybeStored).
const UnconfirmedCause = ${JSON.stringify(ROLE_SEND_UNCONFIRMED_CAUSE)}

// UnreadCause is what a send to a role records when Envoy's role service ended it because no session
// confirmed the message in time.
const UnreadCause = ${JSON.stringify(ROLE_SEND_UNREAD_CAUSE)}

// PossiblyDeliveredCauses are the causes whose send may already have reached the recipient.
var PossiblyDeliveredCauses = []string{
${POSSIBLY_DELIVERED_CAUSES.map((cause) => `\t${JSON.stringify(cause)},`).join("\n")}
}
`;
}

const daemonStateOutputs = envoyWebOnly
  ? []
  : [
      {
        path: resolve(
          import.meta.dir,
          "../../envoy/internal/dispatch/legion/state_wire_generated.go"
        ),
        rendered: await renderDaemonStateGo(),
        language: "go" as const,
      },
    ];

const outputs = [
  ...daemonStateOutputs,
  {
    path: resolve(import.meta.dir, "../../envoy/internal/contracts/generated.go"),
    rendered: renderContracts(envelope),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/contracts/keyshape/keyshape_generated.go"),
    rendered: renderKeyShapes(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/dispatch/webcaps/generated.go"),
    rendered: `// Code generated by packages/contracts/scripts/gen-go.ts from src/dispatch-api-limits.ts. DO NOT EDIT.

package webcaps

// UnsubscribeRequest names a page that shows an unsubscribe as requested until the session's own
// program reports it. A page that names its build and not this one would say "unsubscribed" for a
// request, so its press is refused.
const UnsubscribeRequest = ${JSON.stringify(WEB_CAPABILITY_UNSUBSCRIBE_REQUEST)}
`,
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/envelope_generated.go"),
    rendered: renderListenerwireEnvelope(envelope),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/envelope_generated.go"),
    rendered: renderEnvelopeReaderGo(envelope),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../src/envelope.generated.ts"),
    rendered: renderEnvelopeTypescript(envelope),
    language: "ts",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/dispatch/rolesend/causes_generated.go"),
    rendered: renderRoleSendCauses(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/dispatch/pmdoc/schema_generated.go"),
    rendered: renderBlockSchemaGo(blockSchema),
    language: "go",
  },
  ...Object.entries(renderedTools).map(([name, rendered]) => ({
    path: resolve(import.meta.dir, "../../envoy/internal/dispatch/toolspec", name),
    rendered,
    language: "go" as const,
  })),
  {
    path: resolve(import.meta.dir, "../src/block-schema.generated.ts"),
    rendered: renderBlockSchemaTypes(blockSchema),
    language: "ts",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/dispatch/text/dashboard-pages.json"),
    rendered: await Bun.file(dashboardPagesFile).text(),
    language: "json",
  },
  {
    path: resolve(import.meta.dir, "../schemas/dispatch-frame.schema.json"),
    rendered: dispatchFrameSchema,
    language: "json",
  },
  {
    path: resolve(import.meta.dir, "../fixtures/dispatch-frame-verdicts.json"),
    rendered: renderDispatchFrameVerdicts(),
    language: "json",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/internal/contracts/dispatch_frame_generated.go"),
    rendered: renderDispatchFrameSchemaGo(dispatchFrameSchema),
    language: "go",
  },
  {
    path: resolve(
      import.meta.dir,
      "../../envoy/internal/dispatch/api/apitest/issue_tree_history_fields_generated.go"
    ),
    rendered: renderHistoricalTreeShapes(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../daemon/internal/dispatch/keyed_generated.go"),
    rendered: renderDaemonKeyed(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/launcherwire/launcher_generated.go"),
    rendered: renderLauncherGo(launcher),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../src/launcher.generated.ts"),
    rendered: renderLauncherTypescript(launcher),
    language: "ts",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/legion_project_token_generated.go"),
    rendered: renderLegionProjectTokenGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/delegation_only_token_generated.go"),
    rendered: `// Code generated by packages/contracts/scripts/gen-go.ts from DISPATCH_DELEGATION_ONLY_TOKEN in
// src/dispatch-api-constants.ts. DO NOT EDIT.

package listenerwire

// CodeDelegationOnlyToken (403) is the code of the listener's refusal of a request that a
// delegated session token's policy does not permit; Dispatch refuses such a request under the same
// code.
const CodeDelegationOnlyToken = ${JSON.stringify(DISPATCH_DELEGATION_ONLY_TOKEN)}
`,
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/delivery_ready_generated.go"),
    rendered: renderLegionWakeReportGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/dispatch_endpoints_generated.go"),
    rendered: renderEnvoyDispatchEndpointsGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/subjects_generated.go"),
    rendered: renderEnvoyNativeSubjectsGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/records_generated.go"),
    rendered: renderEnvoyNativeRecordsGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/heartbeat_generated.go"),
    rendered: renderEnvoyNativeHeartbeatGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/session_send_generated.go"),
    rendered: renderEnvoyNativeSessionSendGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/frames_generated.go"),
    rendered: renderEnvoyNativeFramesGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/roles_generated.go"),
    rendered: renderEnvoyNativeRolesGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/role_calls_generated.go"),
    rendered: renderEnvoyNativeRoleCallsGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/role_chain_generated.go"),
    rendered: renderEnvoyNativeRoleChainGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/role_service_generated.go"),
    rendered: renderEnvoyNativeRoleServiceGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/session_list_generated.go"),
    rendered: renderEnvoyNativeSessionListGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/session_mail_generated.go"),
    rendered: renderEnvoyNativeSessionMailGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/session_read_generated.go"),
    rendered: renderEnvoyNativeSessionReadGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/rolecaller/question_generated.go"),
    rendered: renderEnvoyNativeRoleQuestionGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/token_generated.go"),
    rendered: renderEnvoyNativeTokenGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/copy_generated.go"),
    rendered: renderEnvoyNativeCopyGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../../envoy/listenerwire/native/fanout_generated.go"),
    rendered: renderEnvoyNativeFanoutGo(),
    language: "go",
  },
  {
    path: resolve(import.meta.dir, "../fixtures/envoy-native/fanout-numbers.json"),
    rendered: renderEnvoyNativeNumbers(),
    language: "json",
  },
] satisfies { path: string; rendered: string; language: "go" | "ts" | "json" }[];

function formatGo(gofmt: string, files: readonly string[]): void {
  const formatted = Bun.spawnSync({
    cmd: [gofmt, "-w", ...files],
    stderr: "inherit",
    stdout: "inherit",
  });
  if (formatted.exitCode !== 0) throw new Error("gofmt failed");
}

const toolDirectory = resolve(import.meta.dir, "../../envoy/internal/dispatch/toolspec");
if (!checkOnly) {
  mkdirSync(toolDirectory, { recursive: true });
}
const expectedTools = new Set(
  Object.keys(renderedTools).map((name) => resolve(toolDirectory, name))
);
for (const name of new Bun.Glob("dispatch_tool*_generated.go").scanSync(toolDirectory)) {
  const path = resolve(toolDirectory, name);
  if (expectedTools.has(path)) continue;
  if (checkOnly) {
    throw new Error(`${path} is stale: remove it with bun run gen:go`);
  }
  rmSync(path);
}
const fmt = Bun.which("gofmt");

if (checkOnly) {
  if (fmt === null) {
    throw new Error("gen-go --check needs gofmt: the committed Go files are gofmt-formatted");
  }
  const scratch = mkdtempSync(resolve(tmpdir(), "contracts-gofmt-"));
  try {
    const goFiles = new Map<string, string>();
    for (const [index, { path, rendered, language }] of outputs.entries()) {
      if (language !== "go") continue;
      const file = resolve(scratch, `${index}-${basename(path)}`);
      await Bun.write(file, rendered);
      goFiles.set(path, file);
    }
    formatGo(fmt, [...goFiles.values()]);
    for (const { path, rendered } of outputs) {
      const file = goFiles.get(path);
      const expected = file === undefined ? rendered : await Bun.file(file).text();
      if (expected === (await Bun.file(path).text())) continue;
      Bun.spawnSync({
        cmd: ["diff", "-u", path, "-"],
        stdin: new TextEncoder().encode(expected),
        stderr: "inherit",
        stdout: "inherit",
      });
      console.error(
        `${path} is stale: run \`bun run gen:go\` in packages/contracts and commit the result.`
      );
      process.exitCode = 1;
      break;
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
} else {
  for (const { path, rendered } of outputs) {
    mkdirSync(dirname(path), { recursive: true });
    await Bun.write(path, rendered);
  }

  if (fmt) {
    formatGo(
      fmt,
      outputs.filter(({ language }) => language === "go").map(({ path }) => path)
    );
  }
}
