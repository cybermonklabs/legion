import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { z } from "zod";
import * as contract from "./dispatch-api";

/**
 * The approval reader inventory: every reader and writer, deployed or exported, of a document's
 * review, its approval and the `artifact.approved` and `artifact.changes_requested` payload, with
 * the way each one parses what Dispatch sends it, as one executable table.
 *
 * The ids are the inventory's: G for Dispatch's own Go shapes, writers and wrappers, D for the
 * Legion daemon's reads, C for this package's contracts and the published OpenAPI documents, T for
 * the deployed TypeScript readers. Each entry names the source it describes, how it parses
 * (`mode`), the tests in this tree that replay what Dispatch's own routes answered through it
 * (`held`), and the tests the change that alters its shape adds (`later`, named so that change
 * knows what it owes).
 *
 * Two kinds of test keep it whole. A source read guards completeness: a new exported parser that
 * reaches these shapes, a new route or wrapper of either OpenAPI document that answers them, and a
 * deployed file that starts parsing them with a contract schema each fail here until the table
 * names them. Real parser replay proves each parse mode: the captured answers under
 * `fixtures/approval-readers` are what this build's routes answered
 * (`TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`),
 * and each entry's replay reads the captured value it names through its contract parser, as
 * captured and with a member no release names yet.
 */

/** The packages directory, which every path of the table is relative to. */
const PACKAGES = path.join(import.meta.dir, "..", "..");

type Json = Record<string, unknown>;

/** One captured fixture's answers, by scenario. */
function captured(name: string): Record<string, Json> {
  return JSON.parse(
    readFileSync(new URL(`../fixtures/approval-readers/${name}`, import.meta.url), "utf8")
  ) as Record<string, Json>;
}

/** The answer of `scenario` in the captured fixture `name`, failing where it holds none. */
function answer(name: string, scenario: string): Json {
  const held = captured(name)[scenario];
  if (held === undefined) throw new Error(`${name} holds no ${scenario}`);
  return held;
}

/** The payload of the captured event `scenario`. */
function payloadOf(scenario: string): Json {
  return answer("events.json", scenario).payload as Json;
}

/** How a reader takes a member it does not declare. */
type Mode =
  | "go typed"
  | "go json tolerant"
  | "go frame schema"
  | "ts json"
  | "zod strict"
  | "zod strip"
  | "zod loose"
  | "zod passthrough"
  | "types only"
  | "json schema open"
  | "json schema closed";

/** A contract parser of an entry, replayed by name over a captured value: `at` is the path to the
 *  object a member no release names is added to, and `mode` what the parser does with it. */
interface Replay {
  readonly schema: string;
  readonly value: () => unknown;
  readonly at: readonly string[];
  readonly mode: "strict" | "strip" | "passthrough";
}

interface Reader {
  readonly id: string;
  readonly reads: string;
  /** `[file, text]`: the source the entry describes, by its file, relative to `packages/`, and
   *  the text it cites there. */
  readonly anchors: readonly (readonly [string, string])[];
  readonly mode: Mode;
  /** Tests in this tree that hold the entry: each `[file, name]` names a test the file defines. */
  readonly held: readonly (readonly [string, string])[];
  /** Tests the change that alters the entry's shape adds. */
  readonly later: readonly string[];
  readonly replays?: readonly Replay[];
}

const API = "envoy/internal/dispatch/api";
const DOCS = "envoy/internal/dispatch/docs";
const MODEL = "envoy/internal/dispatch/model/model.go";
const DAEMON = "daemon/internal";
const DOCUMENTS = "contracts/src/dispatch-api-documents.ts";
const WEB = "dispatch/web/src";
const CLIENT = "envoy-client/src";
const THIS_FILE = "contracts/src/approval-readers.test.ts";
const CLIENT_READS = "envoy-client/src/__tests__/approval-readers.test.ts";
const WRITE_ROWS = "envoy-client/src/__tests__/dispatch-write-rows.test.ts";
const ADVICE_TESTS = `${API}/standing_review_advice_test.go`;
const HASH_TESTS = `${DOCS}/approval_review_content_test.go`;
const DAEMON_READS = `${DAEMON}/dispatch/approval_readers_test.go`;
const INTAKE_READS = `${DAEMON}/intake/approval_readers_test.go`;
/**
 * The five routes that answer the review a person or a plan review gives (G15), each with the API
 * version whose document declares it. Each is a Go route of `envoy/internal/dispatch/api` that
 * declares `Response: model.ArtifactReview{}`: `route_api_v1_artifacts_{id}_reviews+post.go`,
 * `route_api_v1_artifacts_{id}_versions_{number}_reviews+post.go`,
 * `route_api_v1_artifacts_{id}_plan-reviews+post.go`, `route_api_v2_artifacts_{id}_reviews+post.go`
 * and `route_api_v2_artifacts_{id}_plan-reviews+post.go`. The inventory reads them through the two
 * documents the route table generates rather than through those files: the route table writes
 * each route's answer into both documents; `TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites`
 * and envoy-go-build's `go run ./cmd/dispatch openapi --check` fail while a committed document is
 * not what the route table writes; and G15's own test fails while a committed document lacks one
 * of these routes or answers its 201 with anything but the review this build writes.
 */
const REVIEW_ROUTES = [
  ["v1", "/api/v1/artifacts/{id}/reviews"],
  ["v1", "/api/v1/artifacts/{id}/versions/{number}/reviews"],
  ["v1", "/api/v1/artifacts/{id}/plan-reviews"],
  ["v2", "/api/v2/artifacts/{id}/reviews"],
  ["v2", "/api/v2/artifacts/{id}/plan-reviews"],
] as const;
/** Each version's generated document, relative to `packages/`. */
const DOCUMENT_FILES = {
  v1: "contracts/schemas/dispatch-openapi.json",
  v2: "contracts/schemas/dispatch-openapi-v2.json",
} as const;
/** The Go test that holds both committed documents to what the route table writes. */
const OPENAPI_DRIFT: readonly [string, string] = [
  `${API}/openapi_test.go`,
  "TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites",
];
const WIRE_PROJECTIONS: readonly [string, string] = [
  "envoy/internal/dispatch/model/approval_wire_test.go",
  "TestApprovalWireProjections",
];
const DOCUMENT_VERDICTS: readonly [string, string] = [
  CLIENT_READS,
  "the baseline v1 document admits added approval members and the closed v2 document refuses them",
];
const DOCUMENT_CLOSURES: readonly [string, string] = [
  THIS_FILE,
  "the published documents close what each one closes",
];

const READERS: readonly Reader[] = [
  {
    id: "G1",
    reads: "model.ArtifactReview, the review every route and list answers",
    anchors: [[MODEL, "type ArtifactReview struct {"]],
    mode: "go typed",
    held: [WIRE_PROJECTIONS],
    later: ["model#TestApprovalWireProjections with carried_from_version"],
  },
  {
    id: "G2",
    reads: "docs.ScanReview and ReviewColumns, every newest, approved and person-review read",
    anchors: [
      [`${DOCS}/approval_review.go`, "func ScanReview("],
      [`${DOCS}/approval_review.go`, "const ReviewColumns ="],
    ],
    mode: "go typed",
    held: [],
    later: ["docs#TestReviewCarryScannersAgree"],
  },
  {
    id: "G3",
    reads: "the review list and the approval built from the latest review",
    anchors: [
      [`${API}/reviews.go`, "func (s *server) loadReviews("],
      [`${API}/reviews.go`, "func applyApprovals("],
    ],
    mode: "go typed",
    held: [],
    later: ["api#TestApprovalReadsUseTheCommonVerdict"],
  },
  {
    id: "G4",
    reads: "the review and approval wrappers that add the reason's tree for Dispatch-Trees: 1",
    anchors: [
      [`${API}/display_trees.go`, "type artifactReviewRead struct {"],
      [`${API}/display_trees.go`, "type artifactApprovalRead struct {"],
      [`${API}/display_trees.go`, "type artifactRead struct {"],
    ],
    mode: "go typed",
    held: [],
    later: ["api#TestApprovalDetailsAcrossResponseWrappers"],
  },
  {
    id: "G5",
    reads: "the /api/v2 artifact row and its approval wrapper",
    anchors: [
      [`${API}/v2_documents.go`, "type artifactV2 struct {"],
      [`${API}/openapi_tables.go`, '"ArtifactApprovalWithTrees"'],
    ],
    mode: "go typed",
    held: [],
    later: ["api#TestApprovalDetailsAcrossV1AndV2"],
  },
  {
    id: "G6",
    reads: "the ledger's pending review and the readers of it before the batch runs",
    anchors: [
      [`${DOCS}/ledger.go`, "func (l *Ledger) PendingReview("],
      [`${API}/standing_review_advice.go`, "ledger.PendingReview(artifactID)"],
    ],
    mode: "go typed",
    held: [],
    later: ["docs#TestPendingCarryHasTheSameProvenanceAsItsStoredReview"],
  },
  {
    id: "G7",
    reads: "the carry's writer and the reader of the version a carried reason names",
    anchors: [
      [`${DOCS}/approval_carry.go`, "func writeCarriedReview("],
      [`${DOCS}/approval_carry.go`, "func CarriedFromVersion(reason string) (int, bool) {"],
    ],
    mode: "go typed",
    held: [],
    later: ["docs#TestEveryCarryWritesItsSourceInItsTransaction"],
  },
  {
    id: "G8",
    reads: "an ask's standing-review advice, whose carried_from_version is omitted for an own act",
    anchors: [
      [`${API}/standing_review_advice.go`, "type standingReview struct {"],
      [`${API}/standing_review_advice.go`, 'json:"carried_from_version,omitempty"'],
    ],
    mode: "go typed",
    held: [
      [ADVICE_TESTS, "TestAskAdviceNamesThePersonsReviewOfTheCurrentVersion"],
      [ADVICE_TESTS, "TestAskAdviceNamesACarriedReviewAndTheVersionItsReasonGives"],
      [ADVICE_TESTS, "TestAskAdviceNamesTheApprovalAnAnchorsSnapshotCarries"],
    ],
    later: ["api#TestStandingReviewAdviceKeepsItsOmission"],
  },
  {
    id: "G9",
    reads: "a document's approval read at a past cut",
    anchors: [[`${API}/document_as_of.go`, "func approvalAtTheCut("]],
    mode: "go typed",
    held: [],
    later: ["api#TestApprovalVerdictAtSavedPosition"],
  },
  {
    id: "G10",
    reads: "model.ArtifactApproval, the approval of every document read",
    anchors: [[MODEL, "type ArtifactApproval struct {"]],
    mode: "go typed",
    held: [WIRE_PROJECTIONS],
    later: ["model#TestApprovalWireProjections with the approval's added members"],
  },
  {
    id: "G11",
    reads: "model.ArtifactReviewEventPayload, one type for artifact.approved and changes_requested",
    anchors: [[MODEL, "type ArtifactReviewEventPayload struct {"]],
    mode: "go typed",
    held: [WIRE_PROJECTIONS],
    later: ["docs#TestReviewEventsKeepTheirPinsAndProvenance"],
  },
  {
    id: "G12",
    reads: "the one writer of a review's row and its event, with the immutable content hash",
    anchors: [[`${DOCS}/approval_review.go`, "func queueReview("]],
    mode: "go typed",
    held: [
      [HASH_TESTS, "TestTheReviewHashIsTheVersionsUTF8Bytes"],
      [HASH_TESTS, "TestAReviewInsertCannotChooseItsHashOrItsSource"],
      [HASH_TESTS, "TestAReviewsHashNeverChanges"],
      [HASH_TESTS, "TestFillReviewContentHashesFillsOldRowsOnceAsBackfill"],
      [HASH_TESTS, "TestAReviewOfAVersionWithNoTextIsRecordedWithANullHash"],
    ],
    later: ["docs#TestReviewEventsKeepTheirPinsAndProvenance"],
  },
  {
    id: "G13",
    reads: "the outbox, which reads any payload into a map and publishes the whole event",
    anchors: [
      [
        "envoy/internal/dispatch/outbox/batch_read.go",
        "json.Unmarshal(payload, &item.event.Payload)",
      ],
      ["envoy/internal/dispatch/outbox/publisher.go", "func publishBatch("],
    ],
    mode: "go json tolerant",
    held: [],
    later: ["outbox#TestReviewAndDigestEventsSurviveTheRealOutbox"],
  },
  {
    id: "G14",
    reads: "the edge listener's Dispatch frame check, whose event payload takes any member",
    anchors: [
      ["envoy/internal/contracts/dispatch_frame_generated.go", "const dispatchFrameSchemaJSON"],
      ["envoy/cmd/listener/edge_frames.go", "contracts.DispatchPayloadIsEvent(payload)"],
      ["contracts/scripts/gen-go-dispatch-frame.ts", "DispatchEventSchema"],
    ],
    mode: "go frame schema",
    held: [
      [
        "envoy/internal/contracts/approval_frame_test.go",
        "TestApprovalEventsCrossTheBaselineFrameValidator",
      ],
    ],
    later: [],
  },
  {
    id: "G15",
    reads: "the review routes of both versions and the plan-review routes, which answer a review",
    anchors: REVIEW_ROUTES.map(
      ([version, route]) => [DOCUMENT_FILES[version], `"${route}"`] as const
    ),
    mode: "go typed",
    held: [
      [THIS_FILE, "each review route answers the review in both generated documents"],
      [
        THIS_FILE,
        "a document whose review route answers another shape or none fails the route check",
      ],
      OPENAPI_DRIFT,
    ],
    later: ["api#TestApprovalDetailsAcrossV1AndV2"],
  },
  {
    id: "D1",
    reads: "HTTPClient.Approval, GET /api/v1/artifacts/{id} with no query and no added header",
    anchors: [
      [`${DAEMON}/dispatch/client.go`, "func (c *HTTPClient) Approval("],
      [`${DAEMON}/dispatch/wire.go`, "type approvalResponse struct {"],
    ],
    mode: "go json tolerant",
    held: [
      [`${DAEMON}/dispatch/hash_gate_test.go`, "TestHashGateApprovalReadsTheVerdict"],
      [DAEMON_READS, "TestBaselineApprovalReadReplaysTheCapturedAnswers"],
      [THIS_FILE, "the baseline daemon's captured approval read is the unparameterized one"],
    ],
    later: [],
  },
  {
    id: "D2",
    reads: "HTTPClient.Reviews and ApprovedVersionBefore over GET /api/v1/artifacts/{id}/reviews",
    anchors: [
      [`${DAEMON}/dispatch/wire.go`, "type reviewResponse struct {"],
      [`${DAEMON}/dispatch/client.go`, "func (c *HTTPClient) Reviews("],
      [`${DAEMON}/dispatch/client.go`, "func (c *HTTPClient) ApprovedVersionBefore("],
    ],
    mode: "go json tolerant",
    held: [[DAEMON_READS, "TestBaselineReviewsAcceptCarryProvenance"]],
    later: [],
  },
  {
    id: "D3",
    reads: "the daemon's artifact.approved and changes_requested decoder and its carry prefix",
    anchors: [
      [`${DAEMON}/intake/decode.go`, 'case "artifact.approved", "artifact.changes_requested":'],
      [`${DAEMON}/intake/facts.go`, "const CarriedApprovalReasonPrefix ="],
    ],
    mode: "go json tolerant",
    held: [[INTAKE_READS, "TestBaselineReviewEventsAcceptCarryProvenance"]],
    later: [],
  },
  {
    id: "D4",
    reads: "the daemon's artifact.version decoder",
    anchors: [[`${DAEMON}/intake/decode.go`, 'case "artifact.version":']],
    mode: "go json tolerant",
    held: [
      [`${DAEMON}/intake/hash_gate_test.go`, "TestHashGateDecodesDigestEvents"],
      [INTAKE_READS, "TestBaselineReviewEventsAcceptCarryProvenance"],
    ],
    later: [],
  },
  {
    id: "D5",
    reads: "the daemon's artifact.digest decoder",
    anchors: [[`${DAEMON}/intake/decode.go`, 'case "artifact.digest":']],
    mode: "go json tolerant",
    held: [[`${DAEMON}/intake/hash_gate_test.go`, "TestHashGateDecodesDigestEvents"]],
    later: ["workflow#TestRealDispatchDigestDrivesTheBaselineGate"],
  },
  {
    id: "D6",
    reads: "the verdict's consumers after decoding: Stands, the gate's fact and its rule",
    anchors: [
      [`${DAEMON}/dispatch/types.go`, "func (a Approval) Stands() bool {"],
      [`${DAEMON}/workflow/gate.go`, "func gateFactOf("],
      [`${DAEMON}/classify/hash_gate.go`, "func ApplyGateFact("],
    ],
    mode: "go typed",
    held: [[`${DAEMON}/workflow/hash_gate_test.go`, "TestHashGateFollowsDispatchApprovalVerdict"]],
    later: [],
  },
  {
    id: "C1",
    reads: "ArtifactApprovalSchema, exported and invoked by no deployed reader",
    anchors: [[DOCUMENTS, "export const ArtifactApprovalSchema = z"]],
    mode: "zod strict",
    held: [[THIS_FILE, "baseline strict approval schema rejects undeclared members"]],
    later: [],
    replays: [
      {
        schema: "ArtifactApprovalSchema",
        value: () => answer("v1-artifact.json", "own").approval,
        at: [],
        mode: "strict",
      },
    ],
  },
  {
    id: "C2",
    reads: "ArtifactSchema, nested in the created, renamed and removed payloads",
    anchors: [
      [DOCUMENTS, "export const ArtifactSchema = z.strictObject("],
      [DOCUMENTS, "export const WrittenArtifactCreatedEventPayloadSchema = z"],
      [DOCUMENTS, "export const ArtifactRenamedEventPayloadSchema = z"],
      [DOCUMENTS, "export const ArtifactRemovedEventPayloadSchema = z"],
      [DOCUMENTS, "export const ArtifactCreatedEventPayloadSchema = z.object({"],
    ],
    mode: "zod strict",
    held: [[THIS_FILE, "nested artifact surfaces use the selected approval projection"]],
    later: [],
    replays: [
      {
        schema: "ArtifactSchema",
        value: () => answer("v1-artifact.json", "own"),
        at: ["approval"],
        mode: "strict",
      },
      {
        schema: "WrittenArtifactCreatedEventPayloadSchema",
        value: () => payloadOf("draft_created"),
        at: ["artifact"],
        mode: "strict",
      },
      {
        schema: "ArtifactCreatedEventPayloadSchema",
        value: () => payloadOf("draft_created"),
        at: ["artifact"],
        mode: "strip",
      },
    ],
  },
  {
    id: "C3",
    reads: "VersionSchema and the version event's written and bus readings",
    anchors: [
      [DOCUMENTS, "export const VersionSchema = z.strictObject("],
      [DOCUMENTS, "export const WrittenArtifactVersionEventPayloadSchema = z"],
      [DOCUMENTS, "export const ArtifactVersionEventPayloadSchema = z.object({"],
    ],
    mode: "zod strict",
    held: [[THIS_FILE, "version digest is separate from byte sha256"]],
    later: [],
    replays: [
      {
        schema: "VersionSchema",
        value: () => payloadOf("carried_version").version,
        at: [],
        mode: "strict",
      },
      {
        schema: "WrittenArtifactVersionEventPayloadSchema",
        value: () => payloadOf("carried_version"),
        at: ["version"],
        mode: "strict",
      },
      {
        schema: "ArtifactVersionEventPayloadSchema",
        value: () => payloadOf("carried_version"),
        at: ["version"],
        mode: "strip",
      },
    ],
  },
  {
    id: "C4",
    reads: "WrittenArtifactReviewEventPayloadSchema, the producer's own review payload",
    anchors: [[DOCUMENTS, "export const WrittenArtifactReviewEventPayloadSchema = z"]],
    mode: "zod strict",
    held: [[THIS_FILE, "written review payloads match the producer"]],
    later: [],
    replays: [
      {
        schema: "WrittenArtifactReviewEventPayloadSchema",
        value: () => payloadOf("carried_approved"),
        at: [],
        mode: "strict",
      },
    ],
  },
  {
    id: "C5",
    reads: "ArtifactReviewEventPayloadSchema, the bus's reading of a review payload",
    anchors: [[DOCUMENTS, "export const ArtifactReviewEventPayloadSchema = z.object({"]],
    mode: "zod strip",
    held: [[THIS_FILE, "tolerant review parsing keeps declared provenance and accepts old frames"]],
    later: [],
    replays: [
      {
        schema: "ArtifactReviewEventPayloadSchema",
        value: () => payloadOf("carried_approved"),
        at: [],
        mode: "strip",
      },
    ],
  },
  {
    id: "C6",
    reads: "DispatchEventSchema and readDispatchPayload, the general event and frame readers",
    anchors: [
      ["contracts/src/dispatch-api-events.ts", "export const DispatchEventSchema = z.object({"],
      ["contracts/src/dispatch-api-targeted.ts", "export function readDispatchPayload("],
    ],
    mode: "zod passthrough",
    held: [[THIS_FILE, "baseline general event reader accepts added review members"]],
    later: [],
    replays: [
      {
        schema: "DispatchEventSchema",
        value: () => answer("events.json", "carried_approved"),
        at: ["payload"],
        mode: "passthrough",
      },
      {
        schema: "DispatchEventSchema",
        value: () => answer("events.json", "carried_approved"),
        at: [],
        mode: "strip",
      },
    ],
  },
  {
    id: "C7",
    reads: "the generated ArtifactReview and ArtifactApproval types of both documents",
    anchors: [
      ["contracts/src/dispatch-api.ts", 'export type * from "./dispatch-api.generated";'],
      ["contracts/src/dispatch-api-v2.ts", 'export type * from "./dispatch-api-v2.generated";'],
    ],
    mode: "types only",
    held: [[THIS_FILE, "generated review and approval types keep old members"]],
    later: [],
  },
  {
    id: "C8",
    reads: "the /api/v1 document's review, approval, wrapper and version schemas",
    anchors: [[DOCUMENT_FILES.v1, '"ArtifactApprovalWithTrees"']],
    mode: "json schema open",
    held: [DOCUMENT_VERDICTS, DOCUMENT_CLOSURES],
    later: ["api#TestApprovalDetailsAcrossV1AndV2"],
  },
  {
    id: "C9",
    reads: "the /api/v2 document's review, approval, wrapper and version schemas",
    anchors: [
      [DOCUMENT_FILES.v2, '"ArtifactApprovalWithTrees"'],
      [`${API}/openapi.go`, "additionalProperties"],
    ],
    mode: "json schema closed",
    held: [DOCUMENT_VERDICTS, DOCUMENT_CLOSURES],
    later: ["api#TestApprovalDetailsAcrossV1AndV2"],
  },
  {
    id: "C10",
    reads: "the standing-review advice schema's optional carried_from_version",
    anchors: [
      [DOCUMENT_FILES.v1, '"StandingReview"'],
      [DOCUMENT_FILES.v2, '"StandingReview"'],
    ],
    mode: "json schema open",
    held: [DOCUMENT_CLOSURES],
    later: ["api#TestStandingReviewAdviceKeepsItsOmission"],
  },
  {
    id: "T1",
    reads: "the web app's artifact and review reads and its review write",
    anchors: [
      [`${WEB}/api/client.ts`, "getArtifact(id: string) {"],
      [`${WEB}/api/client.ts`, "listArtifactReviews(id: string) {"],
      [`${WEB}/api/client.ts`, "createArtifactReview(id: string, input: CreateArtifactReviewInput"],
      [`${WEB}/api/types.ts`, "ArtifactApproval,"],
    ],
    mode: "ts json",
    held: [
      [
        `${WEB}/api/approval-readers.test.ts`,
        "baseline web client reads own and carried approvals",
      ],
    ],
    later: [],
  },
  {
    id: "T2",
    reads: "the web app's approval chip and review popover, and the reads a review refetches",
    anchors: [
      [`${WEB}/features/doc/ApprovalChip.tsx`, "ArtifactApproval"],
      [`${WEB}/features/doc/review-reads.ts`, "export function reviewReadKeys("],
    ],
    mode: "ts json",
    held: [],
    later: [
      "ApprovalChip.test.tsx#carried review is not shown as a new person act",
      "ApprovalChip.test.tsx#approved at an older equal-digest version",
    ],
  },
  {
    id: "T3",
    reads: "the web app's other readers of a document's approval",
    anchors: [
      [`${WEB}/features/dashboard/useWaitingItems.ts`, "approval"],
      [`${WEB}/features/issue/ApprovalSteps.tsx`, "approval"],
      [`${WEB}/features/issue/IssueHeader.tsx`, "approval"],
      [`${WEB}/features/issue-page/IssuePropertiesRow.tsx`, "approval"],
      [`${WEB}/features/doc/form-refusals.ts`, "ArtifactApproval"],
      [`${WEB}/features/inbox/ApprovalRequestReview.tsx`, "approval"],
      [`${WEB}/components/Pill.tsx`, "ArtifactApproval"],
    ],
    mode: "ts json",
    held: [],
    later: [
      "web approval-readers.test.ts#every web approval consumer reads the selected projection",
    ],
  },
  {
    id: "T4",
    reads: "the web app's event text and refresh of a review event",
    anchors: [
      [`${WEB}/features/activity/activity-model.ts`, 'case "artifact.approved":'],
      [`${WEB}/features/issue/event-description.ts`, 'case "artifact.approved":'],
      [`${WEB}/api/event-refresh.ts`, '"artifact.approved"'],
    ],
    mode: "ts json",
    held: [],
    later: ["event-refresh.test.ts#digest refreshes approval without a synthetic review"],
  },
  {
    id: "T5",
    reads: "envoy-client's artifact and event reads, shared by the CLI and the plugins",
    anchors: [
      [
        `${CLIENT}/dispatch-http.ts`,
        "async getArtifact(id: string, read: AsOfRead = {}): Promise<Artifact> {",
      ],
      [`${CLIENT}/dispatch-http.ts`, "async getIssueEvents("],
    ],
    mode: "ts json",
    held: [[CLIENT_READS, "baseline HTTP reads tolerate approval additions"]],
    later: [],
  },
  {
    id: "T6",
    reads: "envoy-client's review, plan-review and approval-request writes and their rows",
    anchors: [
      [`${CLIENT}/dispatch-write-rows.ts`, "reviewArtifact: z.looseObject({"],
      [`${CLIENT}/dispatch-write-rows.ts`, "planApprove: z.looseObject({"],
      [`${CLIENT}/dispatch-write-rows.ts`, "requestApproval: z.looseObject({"],
    ],
    mode: "zod loose",
    held: [[WRITE_ROWS, "review and approval answers retain unknown additive members"]],
    later: [],
  },
  {
    id: "T7",
    reads: "the CLI's review output and its approval and event rendering",
    anchors: [
      [`${CLIENT}/dispatch-commands/reviews.ts`, "approval"],
      [`${CLIENT}/dispatch-commands/document-targets.ts`, "approval"],
      [`${CLIENT}/dispatch-commands/render-issue.ts`, "approval"],
      [`${CLIENT}/dispatch-commands/documents.ts`, "approval"],
      [`${CLIENT}/dispatch-commands/advice.ts`, "carried_from_version"],
    ],
    mode: "ts json",
    held: [],
    later: ["CLI approval-readers.test.ts#review provenance and digest are printed separately"],
  },
  {
    id: "T8",
    reads: "the shared inbound renderer, which reads a frame through readDispatchPayload",
    anchors: [
      [`${CLIENT}/delivery.ts`, "const reading = readDispatchPayload(value);"],
      [
        `${CLIENT}/delivery.ts`,
        "ArtifactVersionEventPayloadSchema as ArtifactVersionPayloadSchema",
      ],
    ],
    mode: "zod passthrough",
    held: [
      [
        `${CLIENT}/__tests__/delivery.test.ts`,
        "baseline own and carried review frames stay readable",
      ],
    ],
    later: [],
  },
  {
    id: "T9",
    reads: "pi-envoy, which renders through T8 and runs the envoy-client CLI",
    anchors: [
      ["pi-envoy/extensions/envoy.ts", "renderInbound(relayed.data, session, relayed.subject"],
    ],
    mode: "zod passthrough",
    held: [],
    later: ["pi-envoy baseline plugin bundle replay of the captured review frames"],
  },
  {
    id: "T10",
    reads: "claude-envoy and the Codex plugin built from it, through T8 and T5",
    anchors: [
      ["claude-envoy/src/envoy-channel-server.ts", "renderInbound,"],
      [
        "claude-envoy/src/codex/codex-server.ts",
        'import { DispatchClient } from "@legion/envoy-client/dispatch-http"',
      ],
    ],
    mode: "zod passthrough",
    held: [],
    later: ["Claude and Codex baseline bundle replay of review events and CLI output"],
  },
  {
    id: "T11",
    reads: "pi-legion's tools, which read Dispatch through envoy-client's DispatchClient",
    anchors: [
      [
        "pi-legion/src/tools.ts",
        'import type { DispatchClient } from "@legion/envoy-client/dispatch-http";',
      ],
    ],
    mode: "ts json",
    held: [
      [CLIENT_READS, "baseline HTTP reads tolerate approval additions"],
      [WRITE_ROWS, "review and approval answers retain unknown additive members"],
    ],
    later: [],
  },
  {
    id: "T12",
    reads: "the other transports, which carry the frame and never parse a review payload",
    anchors: [
      [`${CLIENT}/consumer-delivery.ts`, "export function createConsumerDelivery("],
      ["envoy/cmd/listener/edge_frames.go", "contracts.DispatchPayloadIsEvent(payload)"],
    ],
    mode: "zod passthrough",
    held: [],
    later: ["baseline transport chain test with the real outbox"],
  },
];

/** The text of `file`, relative to `packages/`. */
function source(file: string): string {
  return readFileSync(path.join(PACKAGES, file), "utf8");
}

/** The member no release names that the parse-mode replays add. */
const UNNAMED = "a_member_no_release_names";

/** `value` with `member` set to `set` on the object at `at`. */
function withMember(value: unknown, at: readonly string[], member: string, set: unknown): unknown {
  const copy = structuredClone(value) as Json;
  let object = copy;
  for (const step of at) object = object[step] as Json;
  object[member] = set;
  return copy;
}

/** The value at `at` in `value`, or undefined. */
function valueAt(value: unknown, at: readonly string[]): unknown {
  let held: unknown = value;
  for (const step of at) {
    if (held === null || typeof held !== "object") return undefined;
    held = (held as Json)[step];
  }
  return held;
}

/** Whether `value` is a zod schema. */
function isSchema(value: unknown): value is z.ZodType {
  return value !== null && typeof value === "object" && "_zod" in value;
}

/** What `schema` does with a member it does not declare on the object at `at` of `value`, which
 *  it must read as it stands: refuse it (strict), drop it (strip) or keep it (passthrough). */
function measuredMode(schema: z.ZodType, value: unknown, at: readonly string[]): string {
  const read = schema.safeParse(value);
  if (!read.success) return `refuses the captured value: ${read.error.message}`;
  const added = schema.safeParse(withMember(value, at, UNNAMED, true));
  if (!added.success) {
    const refusesTheMember = added.error.issues.some(
      (issue) =>
        issue.code === "unrecognized_keys" &&
        issue.keys.includes(UNNAMED) &&
        issue.path.join(".") === at.join(".")
    );
    return refusesTheMember ? "strict" : `refuses it otherwise: ${added.error.message}`;
  }
  const kept = valueAt(added.data, at);
  const holds = kept !== null && typeof kept === "object" && UNNAMED in kept;
  return holds ? "passthrough" : "strip";
}

/** The members `schema` refuses as undeclared on the object at `at` of `value`, or undefined
 *  where it reads `value`. */
function refused(
  schema: z.ZodType,
  value: unknown,
  at: readonly (string | number)[] = []
): string[] | undefined {
  const read = schema.safeParse(value);
  if (read.success) return undefined;
  return read.error.issues.flatMap((issue) =>
    issue.code === "unrecognized_keys" && issue.path.join(".") === at.join(".") ? issue.keys : []
  );
}

const ENTRIES = [
  ...Array.from({ length: 15 }, (_, index) => `G${index + 1}`),
  ...Array.from({ length: 6 }, (_, index) => `D${index + 1}`),
  ...Array.from({ length: 10 }, (_, index) => `C${index + 1}`),
  ...Array.from({ length: 12 }, (_, index) => `T${index + 1}`),
];

describe("the approval reader inventory", () => {
  test("names every reader once, G1 to G15, D1 to D6, C1 to C10 and T1 to T12", () => {
    expect(READERS.map((reader) => reader.id)).toEqual(ENTRIES);
  });

  test("each contract parser's parse mode is what the inventory says, by replay", () => {
    const replays = READERS.flatMap((reader) =>
      (reader.replays ?? []).map((replay) => {
        const schema = (contract as Record<string, unknown>)[replay.schema];
        if (!isSchema(schema)) throw new Error(`the contract exports no schema ${replay.schema}`);
        const what = `${reader.id} ${replay.schema} at ${replay.at.join(".") || "the top"}`;
        const mode = measuredMode(schema, replay.value(), replay.at);
        return { measured: `${what}: ${mode}`, declared: `${what}: ${replay.mode}` };
      })
    );
    expect(replays.map(({ measured }) => measured)).toEqual(
      replays.map(({ declared }) => declared)
    );
  });
});

/** Each exported contract schema that reaches the three shapes: the approval, the artifact that
 *  nests it, the version, or a field of the review payload or of the version. */
const SHAPE_PARSERS = [
  "ArtifactApprovalSchema",
  "ArtifactRemovedEventPayloadSchema",
  "ArtifactRenamedEventPayloadSchema",
  "ArtifactReviewEventPayloadSchema",
  "ArtifactSchema",
  "ArtifactVersionEventPayloadSchema",
  "VersionSchema",
  "WrittenArtifactCreatedEventPayloadSchema",
  "WrittenArtifactReviewEventPayloadSchema",
  "WrittenArtifactVersionEventPayloadSchema",
];

/** Whether `schema` is one of `targets` or holds one at any depth of its definition. */
function reaches(schema: unknown, targets: ReadonlySet<unknown>, seen: Set<unknown>): boolean {
  if (targets.has(schema)) return true;
  if (!isSchema(schema) || seen.has(schema)) return false;
  seen.add(schema);
  const def: unknown = Reflect.get(schema, "def");
  if (def === null || typeof def !== "object") return false;
  return Object.values(def).some((field) => {
    const inner = Array.isArray(field)
      ? field
      : field !== null && typeof field === "object" && !isSchema(field)
        ? Object.values(field)
        : [field];
    return inner.some((child) => reaches(child, targets, seen));
  });
}

/** Each `$ref` to a component schema anywhere inside `node`, by the schema's name. */
function refsIn(node: unknown, into = new Set<string>()): Set<string> {
  if (Array.isArray(node)) {
    for (const item of node) refsIn(item, into);
  } else if (node !== null && typeof node === "object") {
    const ref: unknown = Reflect.get(node, "$ref");
    if (typeof ref === "string" && ref.startsWith("#/components/schemas/")) {
      into.add(ref.slice("#/components/schemas/".length));
    }
    for (const value of Object.values(node)) refsIn(value, into);
  }
  return into;
}

interface OpenApiDocument {
  readonly components: { readonly schemas: Record<string, Json> };
  readonly paths: Record<string, Record<string, { readonly responses?: Json }>>;
}

const V1 = JSON.parse(source(DOCUMENT_FILES.v1)) as OpenApiDocument;
const V2 = JSON.parse(source(DOCUMENT_FILES.v2)) as OpenApiDocument;
const V1_SHAPES = [
  "ArtifactApproval",
  "ArtifactApprovalWithTrees",
  "ArtifactReview",
  "ArtifactReviewRead",
  "Version",
];
const V2_SHAPES = ["ArtifactApprovalWithTrees", "ArtifactReview", "ArtifactReviewRead", "Version"];

/** Every component schema of `document` that holds one of `targets`, at any depth of `$ref`s,
 *  and every 2xx answer of a route that answers one, as `METHOD path status`. */
function answering(document: OpenApiDocument, targets: readonly string[]) {
  const holding = new Set(targets);
  for (let grew = true; grew; ) {
    grew = false;
    for (const [name, schema] of Object.entries(document.components.schemas)) {
      if (holding.has(name)) continue;
      if ([...refsIn(schema)].some((ref) => holding.has(ref))) {
        holding.add(name);
        grew = true;
      }
    }
  }
  const routes = Object.entries(document.paths).flatMap(([route, operations]) =>
    Object.entries(operations).flatMap(([method, operation]) =>
      Object.entries(operation.responses ?? {}).flatMap(([status, answered]) =>
        status.startsWith("2") && [...refsIn(answered)].some((ref) => holding.has(ref))
          ? [`${method.toUpperCase()} ${route} ${status}`]
          : []
      )
    )
  );
  return {
    wrappers: [...holding].filter((name) => !targets.includes(name)).sort(),
    routes: routes.sort(),
  };
}

/** The deployed TypeScript sources a contract parser of the three shapes may be named in. */
const DEPLOYED_SOURCES = [
  "envoy-client/src",
  "dispatch/web/src",
  "pi-envoy/extensions",
  "pi-envoy/src",
  "pi-legion/extensions",
  "pi-legion/src",
  "pi-shared/src",
  "claude-envoy/src",
];

/** Each file under `root`, relative to `packages/`, whose name `named` takes and whose text
 *  `holds` takes, tests and test data left out. */
function filesUnder(
  root: string,
  named: (file: string) => boolean,
  holds: (text: string) => boolean
): string[] {
  return (readdirSync(path.join(PACKAGES, root), { recursive: true }) as string[])
    .map((file) => `${root}/${file.split(path.sep).join("/")}`)
    .filter(
      (file) =>
        named(file) &&
        !/\.test\.tsx?$|_test\.go$/.test(file) &&
        !file.includes("/__tests__/") &&
        !file.includes("/test/") &&
        !file.includes("/testdata/") &&
        holds(source(file))
    );
}

/** The daemon's Go files that decode a JSON member named `approval` of a shape that is not a
 *  document's approval, each with what it is. */
const OTHER_APPROVALS: Record<string, string> = {
  "daemon/internal/intake/decode.go": "an ask's approval request (askPayload), beside D3's decoder",
  "daemon/internal/record/close_wait.go": "a check's approval (CheckApproval), no document's",
};

describe("the inventory is complete", () => {
  test("every exported contract parser of the three shapes is an entry's", () => {
    const targets = new Set<unknown>([
      contract.ArtifactApprovalSchema,
      contract.ArtifactSchema,
      contract.VersionSchema,
      contract.artifactReviewEventPayloadFields.content_sha256,
      contract.versionFields.number,
    ]);
    const exported = Object.entries(contract as Record<string, unknown>)
      .filter(([, value]) => isSchema(value) && reaches(value, targets, new Set()))
      .map(([name]) => name)
      .sort();
    expect(exported).toEqual(SHAPE_PARSERS);
    const anchored = READERS.flatMap((reader) => reader.anchors.map(([, text]) => text));
    const unanchored = SHAPE_PARSERS.filter(
      (name) => !anchored.some((text) => text.includes(`export const ${name} =`))
    );
    expect(unanchored).toEqual([]);
  });

  test("every wrapper and route of both documents that answers the shapes is known", () => {
    expect(answering(V1, V1_SHAPES)).toEqual({
      wrappers: [
        "ApprovalRequestResponse",
        "Artifact",
        "ArtifactReferences",
        "ArtifactUploadResponse",
        "ArtifactWithTrees",
        "EditArtifactResponse",
        "IssueDetails",
        "IssueReferences",
        "OutgoingReference",
        "ReferenceMember",
      ],
      routes: [
        "GET /api/v1/agents/{session_id}/artifacts 200",
        "GET /api/v1/agents/{session_id}/artifacts/{slug} 200",
        "GET /api/v1/artifacts/{id} 200",
        "GET /api/v1/artifacts/{id}/references 200",
        "GET /api/v1/artifacts/{id}/reviews 200",
        "GET /api/v1/issues/{key} 200",
        "GET /api/v1/issues/{key}/artifacts 200",
        "GET /api/v1/issues/{key}/artifacts/{slug} 200",
        "GET /api/v1/issues/{key}/references 200",
        "GET /api/v1/projects/{key}/artifacts 200",
        "GET /api/v1/projects/{key}/artifacts/{slug} 200",
        "PATCH /api/v1/artifacts/{id} 200",
        "POST /api/v1/agents/{session_id}/artifacts 201",
        "POST /api/v1/artifacts/{id}/approval-requests 200",
        "POST /api/v1/artifacts/{id}/approval-requests 201",
        "POST /api/v1/artifacts/{id}/edits 200",
        "POST /api/v1/artifacts/{id}/plan-reviews 201",
        "POST /api/v1/artifacts/{id}/reviews 201",
        "POST /api/v1/artifacts/{id}/versions 201",
        "POST /api/v1/artifacts/{id}/versions/{number}/reviews 201",
        "POST /api/v1/issues/{key}/artifacts 201",
        "POST /api/v1/issues/{key}/artifacts/{slug}/edits 200",
        "POST /api/v1/issues/{key}/artifacts/{slug}/versions 201",
        "POST /api/v1/projects/{key}/artifacts 201",
        "POST /api/v1/projects/{key}/artifacts/{slug}/edits 200",
        "POST /api/v1/projects/{key}/artifacts/{slug}/versions 201",
      ],
    });
    expect(answering(V2, V2_SHAPES)).toEqual({
      wrappers: [
        "ApprovalRequestV2",
        "ArtifactReferenceV2",
        "ArtifactUploadV2",
        "ArtifactUploadV2WithDocumentWriteAdvice",
        "ArtifactUploadV2WithWriteAdviceOrDocumentWriteAdvice",
        "ArtifactV2",
        "EditArtifactResponse",
        "EditArtifactResponseWithWriteAdviceOrDocumentWriteAdvice",
        "IssueReadV2",
        "PageOfArtifactReferenceV2",
        "PageOfArtifactReviewRead",
        "PageOfArtifactV2",
        "PageOfReferenceRowV2",
        "PageOfVersion",
        "ReferenceRowV2",
      ],
      routes: [
        "GET /api/v2/agents/{session_id}/artifacts 200",
        "GET /api/v2/artifacts/{id} 200",
        "GET /api/v2/artifacts/{id}/references 200",
        "GET /api/v2/artifacts/{id}/reviews 200",
        "GET /api/v2/artifacts/{id}/versions 200",
        "GET /api/v2/issues/{key} 200",
        "GET /api/v2/issues/{key}/artifacts 200",
        "GET /api/v2/issues/{key}/references 200",
        "GET /api/v2/projects/{key}/artifacts 200",
        "PATCH /api/v2/artifacts/{id} 200",
        "POST /api/v2/agents/{session_id}/artifacts 201",
        "POST /api/v2/artifacts/{id}/approval-requests 200",
        "POST /api/v2/artifacts/{id}/approval-requests 201",
        "POST /api/v2/artifacts/{id}/edits 200",
        "POST /api/v2/artifacts/{id}/plan-reviews 201",
        "POST /api/v2/artifacts/{id}/reviews 201",
        "POST /api/v2/artifacts/{id}/versions 201",
        "POST /api/v2/issues/{key}/artifacts 201",
        "POST /api/v2/projects/{key}/artifacts 201",
      ],
    });
  });

  test("every deployed file that parses the shapes or decodes an approval is an entry's", () => {
    const anchored = new Set(READERS.flatMap((reader) => reader.anchors.map(([file]) => file)));
    const parserName = new RegExp(`\\b(${SHAPE_PARSERS.join("|")})\\b`);
    const tsReaders = DEPLOYED_SOURCES.flatMap((root) =>
      filesUnder(
        root,
        (file) => /\.tsx?$/.test(file),
        (text) => parserName.test(text)
      )
    );
    expect(tsReaders.filter((file) => !anchored.has(file))).toEqual([]);
    expect(tsReaders).toContain("envoy-client/src/delivery.ts");

    const goReaders = ["daemon/internal", "daemon/cmd"].flatMap((root) =>
      filesUnder(
        root,
        (file) => file.endsWith(".go"),
        (text) => /json:"approval[",]/.test(text)
      )
    );
    const unknown = goReaders.filter((file) => !anchored.has(file) && !(file in OTHER_APPROVALS));
    expect(unknown).toEqual([]);
    expect(goReaders).toContain("daemon/internal/dispatch/wire.go");
  });
});

/** The members of a review every route and list answers, in both documents and the generated
 *  type. */
const REVIEW_MEMBERS = [
  "id",
  "artifact_id",
  "version",
  "state",
  "kind",
  "actor",
  "reason",
  "ask_id",
  "created_at",
  "content_sha256",
  "content_sha256_source",
] as const satisfies readonly (keyof contract.ArtifactReview)[];

/** The 201 answer each review route declares: the review and nothing else. */
const REVIEW_ANSWER = {
  "application/json": { schema: { $ref: "#/components/schemas/ArtifactReview" } },
};

/** How each document closes the review: the v1 document leaves it open, the v2 document closes
 *  it. */
const REVIEW_CLOSED = { v1: undefined, v2: false } as const;

/** Each way `documents` differs from what G15 holds: a review route that is gone or whose 201
 *  answer is not exactly the review, and a review whose members or closure are not what this
 *  build's routes answer. */
function reviewRouteProblems(documents: Record<keyof typeof DOCUMENT_FILES, unknown>): string[] {
  const problems: string[] = [];
  for (const [version, route] of REVIEW_ROUTES) {
    const where = `${version} POST ${route} 201`;
    const answer = valueAt(documents[version], ["paths", route, "post", "responses", "201"]);
    const content = valueAt(answer, ["content"]);
    if (answer === undefined) problems.push(`${where}: no answer`);
    else if (!isDeepStrictEqual(content, REVIEW_ANSWER)) {
      problems.push(`${where}: answers ${JSON.stringify(content)}`);
    }
  }
  for (const version of ["v1", "v2"] as const) {
    const review = valueAt(documents[version], ["components", "schemas", "ArtifactReview"]);
    const members = Object.keys((valueAt(review, ["properties"]) ?? {}) as Json).sort();
    if (!isDeepStrictEqual(members, [...REVIEW_MEMBERS].sort())) {
      problems.push(`${version} ArtifactReview: members ${members.join(", ")}`);
    }
    const closed = valueAt(review, ["additionalProperties"]);
    if (closed !== REVIEW_CLOSED[version]) {
      problems.push(`${version} ArtifactReview: additionalProperties ${String(closed)}`);
    }
  }
  return problems;
}

describe("the review routes' answers, as the route table generates them (G15)", () => {
  test("each review route answers the review in both generated documents", () => {
    expect(reviewRouteProblems({ v1: V1, v2: V2 })).toEqual([]);
  });

  // The negative control: copies of the committed documents, each with a change the route table
  // could make, which the check must name. The committed documents are left as they are.
  test("a document whose review route answers another shape or none fails the route check", () => {
    const gone = structuredClone(V1) as unknown;
    const paths = valueAt(gone, ["paths"]) as Json;
    Reflect.deleteProperty(paths, "/api/v1/artifacts/{id}/versions/{number}/reviews");
    const plan = valueAt(paths, ["/api/v1/artifacts/{id}/plan-reviews", "post", "responses"]);
    Reflect.deleteProperty(plan as Json, "201");
    expect(reviewRouteProblems({ v1: gone, v2: V2 })).toEqual([
      "v1 POST /api/v1/artifacts/{id}/versions/{number}/reviews 201: no answer",
      "v1 POST /api/v1/artifacts/{id}/plan-reviews 201: no answer",
    ]);

    const read = structuredClone(V2) as unknown;
    const schema = valueAt(read, [
      "paths",
      "/api/v2/artifacts/{id}/reviews",
      "post",
      "responses",
      "201",
      "content",
      "application/json",
      "schema",
    ]) as Json;
    schema.$ref = "#/components/schemas/ArtifactReviewRead";
    const readAnswer = {
      "application/json": { schema: { $ref: "#/components/schemas/ArtifactReviewRead" } },
    };
    expect(reviewRouteProblems({ v1: V1, v2: read })).toEqual([
      `v2 POST /api/v2/artifacts/{id}/reviews 201: answers ${JSON.stringify(readAnswer)}`,
    ]);

    const added = structuredClone(V2) as unknown;
    const properties = valueAt(added, ["components", "schemas", "ArtifactReview", "properties"]);
    (properties as Json).carried_from_version = { type: "integer" };
    const opened = valueAt(added, ["components", "schemas", "ArtifactReview"]) as Json;
    Reflect.deleteProperty(opened, "additionalProperties");
    expect(reviewRouteProblems({ v1: V1, v2: added })).toEqual([
      `v2 ArtifactReview: members ${[...REVIEW_MEMBERS, "carried_from_version"].sort().join(", ")}`,
      "v2 ArtifactReview: additionalProperties undefined",
    ]);
  });
});

/** The members a later Dispatch adds to an approval: none of them is declared at this baseline. */
const ADDED_APPROVAL_MEMBERS = ["carried_from_version", "current_sha256", "digest_owed"] as const;

/** The captured review events, a person's own approval, a carried one, a plan review's and a
 *  request for changes. */
const REVIEW_EVENTS = [
  "own_approved",
  "carried_approved",
  "plan_review_approved",
  "changes_requested",
];

describe("the contract parsers replayed over what Dispatch's routes answered", () => {
  // C1: `ArtifactApprovalSchema` is strict. It reads every approval the default read answered and
  // the /api/v2 read's approval, in every approval state, and refuses each member a later Dispatch
  // adds, each on its own, as it refuses the reason's tree the dashboard's read adds: no deployed
  // reader invokes it, so the change that adds a member declares it here in the same change. The
  // hash-gate example of the daemon's fixtures carries two of those members, which it refuses.
  test("baseline strict approval schema rejects undeclared members", () => {
    const schema = contract.ArtifactApprovalSchema;
    for (const name of ["v1-artifact.json", "v2-artifact.json"]) {
      for (const [scenario, read] of Object.entries(captured(name))) {
        const approval = read.approval as Json;
        expect(refused(schema, approval), `${name} ${scenario}`).toBeUndefined();
        for (const member of ADDED_APPROVAL_MEMBERS) {
          const added = { ...approval, [member]: null };
          expect(refused(schema, added), `${name} ${scenario} ${member}`).toEqual([member]);
        }
      }
    }
    const withTrees: string[] = [];
    for (const [scenario, read] of Object.entries(captured("v1-artifact-trees.json"))) {
      const approval = read.approval as Json;
      const tree = "reason_tree" in approval;
      if (tree) withTrees.push(scenario);
      expect(refused(schema, approval), scenario).toEqual(tree ? ["reason_tree"] : undefined);
    }
    expect(withTrees).toEqual(["carried", "changes_requested"]);
    const hashGate = JSON.parse(
      readFileSync(new URL("../fixtures/hash-gate/artifact.json", import.meta.url), "utf8")
    ) as Json;
    expect(refused(schema, hashGate.approval)).toEqual(["current_sha256", "digest_owed"]);
  });

  // C2: the strict artifact nests the strict approval, so a member added to the approval is refused
  // wherever an artifact is parsed whole: the artifact read, and the created, renamed and removed
  // payloads that carry an artifact. The default read's projection parses; the dashboard's adds the
  // reason's tree, which the strict artifact refuses on the approvals that carry a reason. The
  // bus's reading of artifact.created keeps three fields of the artifact and drops the rest.
  test("nested artifact surfaces use the selected approval projection", () => {
    const removed = contract.ArtifactRemovedEventPayloadSchema;
    const renamed = contract.ArtifactRenamedEventPayloadSchema;
    for (const [scenario, read] of Object.entries(captured("v1-artifact.json"))) {
      expect(refused(contract.ArtifactSchema, read), scenario).toBeUndefined();
      expect(refused(removed, { artifact: read }), scenario).toBeUndefined();
      expect(refused(renamed, { artifact: read, previous_name: "x.md" }), scenario).toBeUndefined();
      const added = { ...read, approval: { ...(read.approval as Json), carried_from_version: 1 } };
      expect(refused(contract.ArtifactSchema, added, ["approval"]), scenario).toEqual([
        "carried_from_version",
      ]);
      expect(refused(removed, { artifact: added }, ["artifact", "approval"]), scenario).toEqual([
        "carried_from_version",
      ]);
    }
    for (const [scenario, read] of Object.entries(captured("v1-artifact-trees.json"))) {
      const tree = "reason_tree" in (read.approval as Json);
      expect(refused(contract.ArtifactSchema, read, ["approval"]), scenario).toEqual(
        tree ? ["reason_tree"] : undefined
      );
    }

    const written = contract.WrittenArtifactCreatedEventPayloadSchema;
    const created = payloadOf("draft_created");
    const artifact = created.artifact as Json;
    const draft = answer("v1-artifact.json", "draft").approval as Json;
    expect(refused(written, created)).toBeUndefined();
    const withDraft = { ...created, artifact: { ...artifact, approval: draft } };
    expect(refused(written, withDraft)).toBeUndefined();
    const addedApproval = { ...draft, digest_owed: false };
    const withAdded = { ...created, artifact: { ...artifact, approval: addedApproval } };
    expect(refused(written, withAdded, ["artifact", "approval"])).toEqual(["digest_owed"]);
    const bus = contract.ArtifactCreatedEventPayloadSchema.safeParse(withAdded);
    expect(bus.success && bus.data).toEqual({
      artifact: { id: "00000000-0000-4000-8000-000000000012", slug: "draft-md", name: "draft.md" },
    });
  });

  // C3: a version's `sha256` is the hash of its stored bytes and is declared; a `digest` is not,
  // so the strict version refuses it, alone and nested in the version event, and the bus's
  // reading of artifact.version keeps the version's number and summary alone.
  test("version digest is separate from byte sha256", () => {
    const schema = contract.VersionSchema;
    const versions = [
      ...Object.values(captured("v1-artifact.json")).flatMap((read) => read.versions as Json[]),
      payloadOf("carried_version").version as Json,
    ];
    for (const version of versions) {
      expect(refused(schema, version)).toBeUndefined();
      expect(refused(schema, { ...version, sha256: "b".repeat(64) })).toBeUndefined();
      expect(refused(schema, { ...version, digest: "a".repeat(64) })).toEqual(["digest"]);
    }
    const written = contract.WrittenArtifactVersionEventPayloadSchema;
    const event = payloadOf("carried_version");
    const digest = "a".repeat(64);
    const withDigest = { ...event, version: { ...(event.version as Json), digest } };
    expect(refused(written, event)).toBeUndefined();
    expect(refused(written, withDigest, ["version"])).toEqual(["digest"]);
    const bus = contract.ArtifactVersionEventPayloadSchema.safeParse(withDigest);
    expect(bus.success && bus.data).toEqual({
      artifact_id: "00000000-0000-4000-8000-000000000004",
      name: "notes.md",
      version: { number: 3, summary: null },
    });
  });

  // C4: the written review payload is the producer's exact contract: every captured
  // artifact.approved and artifact.changes_requested payload, a person's own, a carried one, a plan
  // review's and a request for changes, is one it declares member for member, and it refuses the
  // carry's source version, which a later producer adds with its declaration here.
  test("written review payloads match the producer", () => {
    const schema = contract.WrittenArtifactReviewEventPayloadSchema;
    const declared = Object.keys(contract.artifactReviewEventPayloadFields).sort();
    for (const scenario of REVIEW_EVENTS) {
      const payload = payloadOf(scenario);
      expect(refused(schema, payload), scenario).toBeUndefined();
      expect(Object.keys(payload).sort(), scenario).toEqual(declared);
      for (const provenance of [1, null]) {
        const added = { ...payload, carried_from_version: provenance };
        expect(refused(schema, added), scenario).toEqual(["carried_from_version"]);
      }
    }
  });

  // C5: the bus's reading of a review payload declares every member optional and drops what it
  // does not declare: the reviewer's kind and a carry's source version among them. It keeps the
  // content hash and its source, which it declares, and reads frames an older Dispatch wrote, with
  // no kind and no hash (the envelopes the daemon's intake tests replay, captured from one).
  test("tolerant review parsing keeps declared provenance and accepts old frames", () => {
    const schema = contract.ArtifactReviewEventPayloadSchema;
    for (const scenario of REVIEW_EVENTS) {
      const payload = payloadOf(scenario);
      const parsed = schema.safeParse({ ...payload, carried_from_version: 1 });
      const { kind: _kind, ...declared } = payload;
      expect(parsed.success && parsed.data, scenario).toEqual(declared);
    }
    for (const file of ["artifact-approved.json", "artifact-changes-requested.json"]) {
      const envelope = JSON.parse(
        source(`daemon/internal/intake/testdata/dispatch/${file}`)
      ) as Json;
      const event = JSON.parse(String(envelope.payload)) as Json;
      const old = event.payload as Json;
      expect("content_sha256" in old || "kind" in old, file).toBe(false);
      const parsed = schema.safeParse(old);
      expect(parsed.success && parsed.data, file).toEqual(old);
    }
  });

  // C6: the general event reader keeps every member of an event's payload, so a review event with a
  // member a later Dispatch adds reads whole, by the event schema and by the frame reader every
  // renderer goes through, which also keeps the event as it arrived.
  test("baseline general event reader accepts added review members", () => {
    for (const [scenario, event] of Object.entries(captured("events.json"))) {
      const payload = { ...(event.payload as Json), carried_from_version: 1, digest_owed: false };
      const added = { ...event, payload };
      const parsed = contract.DispatchEventSchema.safeParse(added);
      expect(parsed.success && parsed.data.payload, scenario).toEqual(payload);
      const reading = contract.readDispatchPayload(added);
      expect(reading.kind, scenario).toBe("event");
      if (reading.kind === "event") {
        expect(reading.event.payload, scenario).toEqual(payload);
        expect(reading.wireEvent, scenario).toBe(added);
      }
    }
  });

  // C7: the generated types are types only, erased before a test runs: what holds them is the type
  // check, which compiles REVIEW_MEMBERS and each member list below against the generated type,
  // and the documents they are generated from, which must list each member and no other. So none
  // of the members a later Dispatch adds is declared at this baseline.
  test("generated review and approval types keep old members", () => {
    const reviewRead = [
      ...REVIEW_MEMBERS,
      "reason_tree",
    ] as const satisfies readonly (keyof contract.ArtifactReviewRead)[];
    const approval = [
      "state",
      "latest_version",
      "version",
      "by",
      "at",
      "seq",
      "reason",
      "ask_id",
      "content_sha256",
      "content_sha256_source",
      "requested_by",
      "waiting_on",
      "kind",
      "documents",
    ] as const satisfies readonly (keyof contract.ArtifactApproval)[];
    const approvalRead = [
      ...approval,
      "reason_tree",
    ] as const satisfies readonly (keyof contract.ArtifactApprovalWithTrees)[];
    const version = [
      "number",
      "named",
      "summary",
      "authors",
      "created_at",
      "size",
      "mime",
      "sha256",
      "token",
    ] as const satisfies readonly (keyof contract.Version)[];
    for (const [document, name, list] of [
      [V1, "ArtifactReview", REVIEW_MEMBERS],
      [V2, "ArtifactReview", REVIEW_MEMBERS],
      [V1, "ArtifactReviewRead", reviewRead],
      [V2, "ArtifactReviewRead", reviewRead],
      [V1, "ArtifactApproval", approval],
      [V1, "ArtifactApprovalWithTrees", approvalRead],
      [V2, "ArtifactApprovalWithTrees", approvalRead],
      [V1, "Version", version],
      [V2, "Version", version],
    ] as const) {
      const properties = (document.components.schemas[name]?.properties ?? {}) as Json;
      const members = Object.keys(properties).sort();
      expect(members, name).toEqual([...list].sort());
    }
  });

  // C8, C9 and C10: the /api/v1 document closes none of these objects and the /api/v2 document
  // closes each, which is the one place a validator of an old document refuses a member Dispatch
  // adds (envoy-client's approval-readers test replays it with a validator). The standing-review
  // advice already names an optional carried_from_version in both, which the approval's new member
  // does not change.
  test("the published documents close what each one closes", () => {
    for (const name of V1_SHAPES) {
      expect(V1.components.schemas[name]?.additionalProperties, name).toBeUndefined();
    }
    for (const name of V2_SHAPES) {
      expect(V2.components.schemas[name]?.additionalProperties, name).toBe(false);
    }
    for (const document of [V1, V2]) {
      const standing = document.components.schemas.StandingReview as {
        properties?: Record<string, Json>;
        required?: string[];
      };
      expect(standing.properties?.carried_from_version?.type).toBe("integer");
      expect(standing.required ?? []).not.toContain("carried_from_version");
    }
  });
});

describe("the baseline daemon's captured approval read (D1)", () => {
  // `daemon-approval-reads.json` is what the baseline daemon's own client sent for each captured
  // default read and what it decoded (`TestBaselineApprovalReadReplaysTheCapturedAnswers` in
  // `packages/daemon/internal/dispatch` writes it): one GET of the document with no query, no body
  // and no header beyond these four, so no new parameter or capability header selects another
  // shape, and no hash-gate verdict, so each approval stands by its version alone.
  test("the baseline daemon's captured approval read is the unparameterized one", () => {
    const reads = captured("daemon-approval-reads.json");
    const answers = captured("v1-artifact.json");
    expect(Object.keys(reads).sort()).toEqual(Object.keys(answers).sort());
    for (const [scenario, read] of Object.entries(reads)) {
      const request = read.request as Json;
      const headers = request.headers as Json;
      const approval = read.approval as Json;
      const served = answers[scenario] as Json;
      expect(request, scenario).toEqual({
        method: "GET",
        path: `/api/v1/artifacts/${String(served.id)}`,
        query: "",
        headers,
        body_bytes: 0,
      });
      expect(Object.keys(headers).sort(), scenario).toEqual([
        "Accept",
        "Accept-Encoding",
        "Authorization",
        "User-Agent",
      ]);
      expect([approval.CurrentSHA256, approval.DigestOwed], scenario).toEqual([null, null]);
      expect(read.stands, scenario).toBe(read.approved_latest !== 0);
      expect(approval.State, scenario).toBe((served.approval as Json).state);
    }
  });
});
