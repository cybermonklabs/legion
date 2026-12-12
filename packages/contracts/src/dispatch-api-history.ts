import { z } from "zod";
import type { GraphNode } from "./dispatch-api.generated";
import { ActorSchema, DisplayTreeSchema } from "./dispatch-api-core";
import { ASK_URGENCIES, NODE_VISIBILITIES } from "./dispatch-tools";
import { lazySchema } from "./lazy-schema";

/**
 * The issue tree of one view at a stored version of the view's document, as
 * `GET /api/v1/issues/{key}/tree?view=<view>&v=<n>` is to answer it: the historical tree
 * contract. This module and `dispatch-api-history-absent.ts` are its one definition. `bun run
 * gen:go` writes its constants and its inventory of the answer's members into Go, and
 * `TestHistoricalTreeFieldInventory` holds Go's `displaymodel.HistoricalIssueTreeRead` to that inventory
 * and writes the Go encoding of five example answers into `fixtures/historical-tree/`.
 *
 * The answer leaves out a member only as its class lets it (`HISTORICAL_TREE_MEMBER_CLASSES`),
 * and names in `Dispatch-As-Of-Absent` (`DISPATCH_AS_OF_ABSENT_HEADER`) each member the version
 * does not record, so a reader reads the body with its pointers
 * (`HistoricalIssueTreeAnswerSchema`). The deployed default schemas (`AnchorSchema`,
 * `CommentSchema`, `ActorSchema` and the event payloads) are not widened for it; every object
 * here is its own strict object.
 */

/** The rule every projection-only identity of a stored version's block follows, and the text that
 *  opens one: the identity of a block whose saved id does not name it alone. */
export const HISTORY_IDENTITY_RULE = "history:v1";

/** What the block id opens with that the rule chooses for a block whose version saved none: the
 *  block's path follows it, then `-c1`, `-c2` and so on where the version holds that id already. */
export const HISTORY_BLOCK_ID_PREFIX = "history-v1-p";

const UUID_TEXT = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const PATH_TEXT = "(?:0|[1-9][0-9]*)(?:\\.(?:0|[1-9][0-9]*))*";

/** A whole projection-only identity: the rule, the document's UUID in lower case, the version's
 *  number, and `p` with the block's path in the version's whole parse, decimal indexes joined by
 *  dots. It holds no `#`, which every store address of a block holds, so it names no node a write
 *  can reach. */
export const HISTORY_PROJECTION_ID_PATTERN = new RegExp(
  `^${HISTORY_IDENTITY_RULE}:${UUID_TEXT}:[1-9][0-9]*:p${PATH_TEXT}$`
);

/** What a version row records, read from that row alone: Markdown, which is parsed, `""` an empty
 *  document; a file's bytes, never fetched or parsed; nothing, whose type no record gives; or a
 *  node-store version, read at its commit position. */
export const HISTORICAL_TREE_CONTENTS = ["markdown", "file", "missing", "nodes"] as const;

/** What bounds the version: its own recording event, no event, or a node-store commit position. */
export const HISTORICAL_TREE_BOUNDARIES = ["recording_event", "none", "commit_position"] as const;

/** Whether every candidate record the reader may see was admitted or excluded. */
export const HISTORICAL_TREE_MEMBERSHIPS = ["complete", "incomplete"] as const;

/** The parts of an answer whose membership can be incomplete. */
export const HISTORICAL_TREE_PARTS = ["query", "context", "comments"] as const;

/** Why a part is incomplete: no recording event bounds the version, a write with no event could
 *  change the record's membership, the record belongs to another owner with no pin and no shared
 *  boundary, or membership rests on a relation whose state at the boundary no event records. */
export const HISTORICAL_TREE_REASONS = [
  "no_recording_event",
  "unrecorded_write",
  "other_owner",
  "relation_history",
] as const;

/** What an answer does with a member of an object, by the member's class. A `required` member is
 *  always written. An `unknown` one is written where the version records it, and otherwise left
 *  out and named in `Dispatch-As-Of-Absent` by its concrete RFC 6901 pointer, such as
 *  `/nodes/2/rank`, never one with `*`. An `inapplicable` one is never unknown: it is left out,
 *  and named nowhere, where it does not apply. An `unknown_or_inapplicable` one may be either;
 *  where its object shows which, it takes that class there. An `excluded` one is a member of a
 *  reused Go type that the contract never carries. `null`, `false`, `0`, `""` and `[]` are values
 *  the version records, never a member left out. */
export const HISTORICAL_TREE_MEMBER_CLASSES = [
  "required",
  "unknown",
  "inapplicable",
  "unknown_or_inapplicable",
  "excluded",
] as const;

/** The views a version is read in. */
export const HISTORICAL_TREE_VIEWS = ["spec", "verification", "plan", "decisions"] as const;

/** What a node is to the answer: a node of the tree, of the view's query, or context for one. */
export const HISTORICAL_TREE_ROLES = ["tree", "query", "context"] as const;

/** The members only an issue node carries. */
export const HISTORICAL_TREE_ISSUE_MEMBERS = ["converted", "tree", "view_of", "documents"] as const;

/** A node's state, as the graph names it. */
const NODE_STATES = [
  "live",
  "gone",
  "proposed",
  "settled",
  "overtaken",
] as const satisfies readonly NonNullable<GraphNode["state"]>[];

export type HistoricalTreeContent = (typeof HISTORICAL_TREE_CONTENTS)[number];
export type HistoricalTreeBoundary = (typeof HISTORICAL_TREE_BOUNDARIES)[number];
export type HistoricalTreeMembership = (typeof HISTORICAL_TREE_MEMBERSHIPS)[number];
export type HistoricalTreePart = (typeof HISTORICAL_TREE_PARTS)[number];
export type HistoricalTreeReason = (typeof HISTORICAL_TREE_REASONS)[number];
export type HistoricalTreeMemberClass = (typeof HISTORICAL_TREE_MEMBER_CLASSES)[number];

const sha256Hex = /* @__PURE__ */ lazySchema("sha256Hex", () => z.string().regex(/^[0-9a-f]{64}$/));
const count = /* @__PURE__ */ lazySchema("count", () => z.number().int().nonnegative());
const sequence = /* @__PURE__ */ lazySchema("sequence", () => z.number().int().positive());
const nodeState = /* @__PURE__ */ lazySchema("nodeState", () => z.enum(NODE_STATES));

export const HistoricalTreeIncompleteSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeIncompleteSchema",
  () =>
    z
      .strictObject({
        part: z.enum(HISTORICAL_TREE_PARTS),
        reason: z.enum(HISTORICAL_TREE_REASONS),
      })
      .readonly()
);

/** What the version records (`history`): every answer at a version carries it, and no answer of
 *  the head does. `incomplete` names each part and reason once, sorted by part and then by
 *  reason, and is `[]` exactly where the membership is complete. A node-store version, and only
 *  one, is bounded by its commit position, and only a version no event recorded misses its
 *  recording event. */
export const HistoricalTreeHistorySchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeHistorySchema",
  () =>
    z
      .strictObject({
        content: z.enum(HISTORICAL_TREE_CONTENTS),
        boundary: z.enum(HISTORICAL_TREE_BOUNDARIES),
        membership: z.enum(HISTORICAL_TREE_MEMBERSHIPS),
        incomplete: z.array(HistoricalTreeIncompleteSchema).readonly(),
      })
      .superRefine((history, context) => {
        if ((history.membership === "complete") !== (history.incomplete.length === 0)) {
          context.addIssue({
            code: "custom",
            path: ["incomplete"],
            message: "incomplete is [] exactly where the membership is complete",
          });
        }
        const pairs = history.incomplete.map(({ part, reason }) => `${part} ${reason}`);
        if (pairs.some((pair, index) => index > 0 && pair <= (pairs[index - 1] ?? ""))) {
          context.addIssue({
            code: "custom",
            path: ["incomplete"],
            message:
              "incomplete holds each part and reason once, sorted by part and then by reason",
          });
        }
        if ((history.content === "nodes") !== (history.boundary === "commit_position")) {
          context.addIssue({
            code: "custom",
            path: ["boundary"],
            message: "a node-store version, and only one, is bounded by its commit position",
          });
        }
        const unrecorded = history.incomplete.some(({ reason }) => reason === "no_recording_event");
        if (unrecorded && history.boundary !== "none") {
          context.addIssue({
            code: "custom",
            path: ["incomplete"],
            message: "no_recording_event names a version no event recorded (boundary none)",
          });
        }
      })
      .readonly()
);

/** The issue's role documents at the version, by artifact id, each null where it held none. */
export const HistoricalTreeDocumentsSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDocumentsSchema",
  () =>
    z
      .strictObject({
        spec: z.string().nullable().optional(),
        verification: z.string().nullable().optional(),
        plan: z.string().nullable().optional(),
      })
      .readonly()
);

export const HistoricalTreeEndSchema = /* @__PURE__ */ lazySchema("HistoricalTreeEndSchema", () =>
  z.strictObject({ kind: z.string(), id: z.string() }).readonly()
);

/** One relation between two returned nodes, each end named by its store kind and id. */
export const HistoricalTreeTupleSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeTupleSchema",
  () =>
    z
      .strictObject({
        kind: z.string(),
        from: HistoricalTreeEndSchema,
        to: HistoricalTreeEndSchema,
      })
      .readonly()
);

/** The node a node stands under, with its own first line at the version. */
export const HistoricalTreeParentSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeParentSchema",
  () =>
    z
      .strictObject({
        kind: z.string(),
        id: z.string(),
        supertag: z.string().optional(),
        first_line: z.string().optional(),
        issue: z.string().optional(),
      })
      .readonly()
);

/** Where a block of a role document stands in the version's block list, from 0. */
export const HistoricalTreeDocumentSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDocumentSchema",
  () =>
    z
      .strictObject({ artifact_id: z.string(), slug: z.string(), position: count.optional() })
      .readonly()
);

export const HistoricalTreeAskOptionSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeAskOptionSchema",
  () =>
    z
      .strictObject({
        id: z.string().optional(),
        label: z.string().optional(),
        description: z.string().optional(),
      })
      .readonly()
);

/** An ask's wording and its answered state at the version; the answer's members are null on an
 *  ask the version proves open or declined, and `answer_tree` stands beside an answer's words
 *  alone. */
export const HistoricalTreeAskSchema = /* @__PURE__ */ lazySchema("HistoricalTreeAskSchema", () =>
  z
    .strictObject({
      options: z.array(HistoricalTreeAskOptionSchema).readonly().optional(),
      urgency: z.enum(ASK_URGENCIES).optional(),
      multiple: z.boolean().optional(),
      answer: z.string().nullable().optional(),
      answer_tree: DisplayTreeSchema.optional(),
      selected: z.array(z.string()).readonly().nullable().optional(),
      answered_by: z.string().nullable().optional(),
      answered_at: z.string().nullable().optional(),
    })
    .superRefine((ask, context) => {
      if (ask.answer_tree !== undefined && typeof ask.answer !== "string") {
        context.addIssue({
          code: "custom",
          path: ["answer_tree"],
          message: "answer_tree stands beside an answer's words alone",
        });
      }
    })
    .readonly()
);

/** The node a decision link's target stands under: its kind, its id and its address, where it has
 *  one. */
export const HistoricalTreeLinkParentSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeLinkParentSchema",
  () => z.strictObject({ kind: z.string(), id: z.string(), ref: z.string().optional() }).readonly()
);

/** A block reference pinned to a version, compared at the answer's version, never today's. */
export const HistoricalTreeBlockPinSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeBlockPinSchema",
  () =>
    z
      .strictObject({
        version: sequence,
        ref: z.string(),
        text: z.string().optional(),
        state: z.enum(["unchanged", "changed", "removed"]).optional(),
        removed_version: sequence.optional(),
      })
      .readonly()
);

/** A decision link's target as the version's records give it: each member no record gives is left
 *  out. It never carries a run's frames. */
export const HistoricalTreeGraphNodeSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeGraphNodeSchema",
  () =>
    z
      .strictObject({
        kind: z.string(),
        id: z.string(),
        block_id: z.string().optional(),
        issue_key: z.string().optional(),
        project: z.string().optional(),
        ref: z.string().optional(),
        document: z.string().optional(),
        changed_version: sequence.optional(),
        made_by: z.array(ActorSchema).readonly().optional(),
        made_at: z.string().nullable().optional(),
        changed_by: z.array(ActorSchema).readonly().optional(),
        changed_at: z.string().nullable().optional(),
        edited_at: z.string().optional(),
        deleted_at: z.string().optional(),
        deleted_by: ActorSchema.optional(),
        parent: HistoricalTreeLinkParentSchema.nullable().optional(),
        parent_version: sequence.nullable().optional(),
        state: nodeState.optional(),
        visibility: z.enum(NODE_VISIBILITIES).optional(),
        text: z.string().optional(),
        pin: HistoricalTreeBlockPinSchema.optional(),
      })
      .readonly()
);

export const HistoricalTreeDecisionLinkSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDecisionLinkSchema",
  () =>
    z
      .strictObject({
        from_block: z.string().optional(),
        to: HistoricalTreeGraphNodeSchema,
        created_version: sequence.optional(),
        created_at: z.string().optional(),
        stale: z.boolean().optional(),
        changed_since_tie: z.boolean().optional(),
        event: sequence.optional(),
        text_changed_event: sequence.optional(),
        text_changed_at: z.string().optional(),
      })
      .readonly()
);

/** The last Keep proved at the version; `kept_at` only where the original kept_by record gives it,
 *  since a Keep event does not. */
export const HistoricalTreeDecisionKeepSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDecisionKeepSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        block_id: z.string(),
        changed_version: sequence,
        kept_by: z.string(),
        kept_at: z.string().optional(),
      })
      .readonly()
);

export const HistoricalTreeWaitingChangeSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeWaitingChangeSchema",
  () => z.strictObject({ comment_id: z.string(), created_at: z.string() }).readonly()
);

/** The decision a decision block, or an ask a person answered, is at the version. `unsure` is
 *  whether the uncertainty is high. */
export const HistoricalTreeDecisionSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDecisionSchema",
  () =>
    z
      .strictObject({
        block_id: z.string(),
        heading: z.string(),
        ref: z.string(),
        text: z.string().optional(),
        text_tree: DisplayTreeSchema.optional(),
        text_sha256: sha256Hex.optional(),
        kind: z.enum(["agent", "person"]),
        unsure: z.boolean().optional(),
        replaced: z.boolean().optional(),
        asks: z.array(z.string()).readonly().optional(),
        links: z.array(HistoricalTreeDecisionLinkSchema).readonly().optional(),
        changed_version: sequence.optional(),
        changed_at: z.string().nullable().optional(),
        kept: HistoricalTreeDecisionKeepSchema.nullable().optional(),
        waiting_review: z.boolean().optional(),
        uncertainty: z.enum(["low", "medium", "high"]).nullable().optional(),
        uncertainty_reason: z.string().nullable().optional(),
        waiting_change: HistoricalTreeWaitingChangeSchema.nullable().optional(),
      })
      .superRefine((decision, context) => {
        if (decision.unsure === undefined || decision.uncertainty === undefined) return;
        if (decision.unsure !== (decision.uncertainty === "high")) {
          context.addIssue({
            code: "custom",
            path: ["unsure"],
            message: "unsure is whether the uncertainty is high",
          });
        }
      })
      .readonly()
);

/** A result's retraction, recorded within the version's cut. */
export const HistoricalTreeRetractionSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeRetractionSchema",
  () =>
    z.strictObject({ reason: z.string(), actor: ActorSchema, created_at: z.string() }).readonly()
);

export const HistoricalTreeResultSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeResultSchema",
  () =>
    z
      .strictObject({
        verdict: z.enum(["pass", "fail"]).optional(),
        retracted: HistoricalTreeRetractionSchema.optional(),
        check_version: sequence.optional(),
        check_sha256: sha256Hex.optional(),
      })
      .readonly()
);

export const HistoricalTreeCheckSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeCheckSchema",
  () =>
    z
      .strictObject({ text_sha256: sha256Hex.optional(), changed_version: sequence.optional() })
      .readonly()
);

/** A node a plan node needs; `half` names the half an issue's wait reaches, on an issue alone. */
export const HistoricalTreeNeedSchema = /* @__PURE__ */ lazySchema("HistoricalTreeNeedSchema", () =>
  z
    .strictObject({
      kind: z.string(),
      id: z.string(),
      half: z.enum(["start", "done"]).optional(),
    })
    .superRefine((need, context) => {
      if (need.half !== undefined && need.kind !== "issue") {
        context.addIssue({ code: "custom", path: ["half"], message: "only an issue has halves" });
      }
    })
    .readonly()
);

export type HistoricalTreeNeed = z.output<typeof HistoricalTreeNeedSchema>;

/** What the plan view answers of a node: its place in the one order, null in a cycle or once
 *  overtaken; what it needs; its size, left out where its author gave none; its skills and docs;
 *  whether it stands in a cycle; and an issue's two halves, each a plan of its own. */
export type HistoricalTreePlan = {
  readonly position?: number | null | undefined;
  readonly needs?: readonly HistoricalTreeNeed[] | undefined;
  readonly size?: string | undefined;
  readonly skills?: readonly string[] | undefined;
  readonly docs?: readonly string[] | undefined;
  readonly cycle?: boolean | undefined;
  readonly start?: HistoricalTreePlan | undefined;
  readonly done?: HistoricalTreePlan | undefined;
};

export const HistoricalTreePlanSchema: z.ZodType<HistoricalTreePlan> = /* @__PURE__ */ lazySchema(
  "HistoricalTreePlanSchema",
  () =>
    z.lazy(() =>
      z
        .strictObject({
          position: count.nullable().optional(),
          needs: z.array(HistoricalTreeNeedSchema).readonly().optional(),
          size: z.string().optional(),
          skills: z.array(z.string()).readonly().optional(),
          docs: z.array(z.string()).readonly().optional(),
          cycle: z.boolean().optional(),
          start: HistoricalTreePlanSchema.optional(),
          done: HistoricalTreePlanSchema.optional(),
        })
        .readonly()
    )
);

/** An anchor on a document's text, pinned to a version: the six members of the default anchor
 *  (`AnchorSchema`), whose strict shape it does not change, and beside them the occurrence of the
 *  quote, on an anchor that is not orphaned, and the containing node, on one that is. */
export const HistoricalTreeDocumentAnchorSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeDocumentAnchorSchema",
  () =>
    z
      .strictObject({
        artifact_id: z.string(),
        block_id: z.string().nullable().optional(),
        mark_id: z.string(),
        version: sequence,
        quote: z.string(),
        orphaned: z.boolean().optional(),
        occurrence: count.optional(),
        container_node_id: z.string().optional(),
      })
      .superRefine((anchor, context) => {
        if (anchor.orphaned === true && anchor.occurrence !== undefined) {
          context.addIssue({
            code: "custom",
            path: ["occurrence"],
            message: "an orphaned anchor answers no occurrence",
          });
        }
        if (anchor.orphaned === false && anchor.container_node_id !== undefined) {
          context.addIssue({
            code: "custom",
            path: ["container_node_id"],
            message: "only an orphaned anchor answers its containing node",
          });
        }
      })
      .readonly()
);

export const HistoricalTreeAnchorNodeSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeAnchorNodeSchema",
  () => z.strictObject({ kind: z.string(), id: z.string(), state: nodeState.optional() }).readonly()
);

/** One run a quote covers in one block: the block's store id and the UTF-16 range [from, to) in
 *  its plain words. */
export const HistoricalTreeSegmentSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeSegmentSchema",
  () =>
    z
      .strictObject({ block: z.string(), from: count, to: count })
      .refine((segment) => segment.from <= segment.to, {
        message: "a segment ends where it starts or later",
      })
      .readonly()
);

/** An anchor on a node's text; its segments only for a reader that opted in. */
export const HistoricalTreeNodeAnchorSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeNodeAnchorSchema",
  () =>
    z
      .strictObject({
        node: HistoricalTreeAnchorNodeSchema,
        quote: z.string(),
        occurrence: count.optional(),
        orphaned: z.boolean().optional(),
        segments: z.array(HistoricalTreeSegmentSchema).readonly().optional(),
      })
      .readonly()
);

export const HistoricalTreeAnchorSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeAnchorSchema",
  () => z.union([HistoricalTreeDocumentAnchorSchema, HistoricalTreeNodeAnchorSchema])
);

export const HistoricalTreeBlockAnchorSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeBlockAnchorSchema",
  () => z.strictObject({ artifact_id: z.string(), block_id: z.string() }).readonly()
);

/** One node of an answer at a version. Its `id` is its store id, or the projection-only identity
 *  of a block whose saved id does not name it alone (`HISTORY_PROJECTION_ID_PATTERN`): such a node
 *  is a block, and holds no placement revision a write could name. A block names its block id
 *  apart from its node id, and only an issue node carries the issue's own members. */
export const HistoricalTreeNodeSchema = /* @__PURE__ */ lazySchema("HistoricalTreeNodeSchema", () =>
  z
    .strictObject({
      kind: z.string(),
      id: z.string(),
      block_id: z.string().optional(),
      supertag: z.string().optional(),
      issue: z.string().optional(),
      read_only: z.literal(true).optional(),
      role: z.enum(HISTORICAL_TREE_ROLES),
      parent: HistoricalTreeParentSchema.nullable().optional(),
      rank: z.string().nullable().optional(),
      placement_seq: z.number().int().nullable().optional(),
      author: z.array(ActorSchema).readonly().optional(),
      state: nodeState.optional(),
      visibility: z.enum(NODE_VISIBILITIES).optional(),
      made_at: z.string().nullable().optional(),
      edited_at: z.string().optional(),
      deleted_at: z.string().optional(),
      deleted_by: ActorSchema.optional(),
      attributes: z.record(z.string(), z.string()).optional(),
      text: z.string().optional(),
      text_tree: DisplayTreeSchema.optional(),
      no_conversation: z.literal(true).optional(),
      document: HistoricalTreeDocumentSchema.optional(),
      ask: HistoricalTreeAskSchema.optional(),
      decision: HistoricalTreeDecisionSchema.optional(),
      result: HistoricalTreeResultSchema.optional(),
      check: HistoricalTreeCheckSchema.optional(),
      plan: HistoricalTreePlanSchema.optional(),
      checks: count.optional(),
      title: z.string().optional(),
      anchor: HistoricalTreeAnchorSchema.optional(),
      block_anchor: HistoricalTreeBlockAnchorSchema.optional(),
      converted: z.boolean().optional(),
      tree: z.string().nullable().optional(),
      view_of: z.string().nullable().optional(),
      documents: HistoricalTreeDocumentsSchema.nullable().optional(),
    })
    .superRefine((node, context) => {
      const projected = HISTORY_PROJECTION_ID_PATTERN.test(node.id);
      if (projected && node.kind !== "block") {
        context.addIssue({
          code: "custom",
          path: ["kind"],
          message: "a projection-only identity names a block",
        });
      }
      if (projected && node.placement_seq !== undefined) {
        context.addIssue({
          code: "custom",
          path: ["placement_seq"],
          message: "a projection-only block holds no placement revision a write could name",
        });
      }
      if (node.kind === "block" && node.block_id === undefined) {
        context.addIssue({
          code: "custom",
          path: ["block_id"],
          message: "a block names its block id apart from its node id",
        });
      }
      if (node.kind !== "issue") {
        for (const member of HISTORICAL_TREE_ISSUE_MEMBERS) {
          if (node[member] !== undefined) {
            context.addIssue({
              code: "custom",
              path: [member],
              message: `only an issue node carries ${member}`,
            });
          }
        }
      }
    })
    .readonly()
);

/** The whole body of an answer at a version. Beside a cursor `remaining` is the exact count of
 *  the nodes after the page where the membership is complete, and is left out where it is
 *  incomplete; it is never on the last page. `comments_before` is null only where the comments are
 *  complete and no older one remains. No two nodes share an id. */
export const HistoricalIssueTreeReadSchema = /* @__PURE__ */ lazySchema(
  "HistoricalIssueTreeReadSchema",
  () =>
    z
      .strictObject({
        issue: z.string(),
        view: z.enum(HISTORICAL_TREE_VIEWS),
        version: sequence,
        converted: z.boolean(),
        tree: z.string().nullable(),
        history: HistoricalTreeHistorySchema,
        view_of: z.string().nullable().optional(),
        documents: HistoricalTreeDocumentsSchema.nullable().optional(),
        nodes: z.array(HistoricalTreeNodeSchema).readonly(),
        tuples: z.array(HistoricalTreeTupleSchema).readonly().optional(),
        cursor: z.string().nullable(),
        remaining: sequence.optional(),
        comments_before: z.string().nullable().optional(),
      })
      .superRefine((answer, context) => {
        const complete = answer.history.membership === "complete";
        if (answer.remaining !== undefined && (answer.cursor === null || !complete)) {
          context.addIssue({
            code: "custom",
            path: ["remaining"],
            message:
              "remaining counts the nodes after a page beside a cursor, of a complete answer",
          });
        }
        if (answer.remaining === undefined && answer.cursor !== null && complete) {
          context.addIssue({
            code: "custom",
            path: ["remaining"],
            message: "beside a cursor, a complete answer counts the nodes after the page",
          });
        }
        const commentsComplete = answer.history.incomplete.every(({ part }) => part !== "comments");
        if (commentsComplete && answer.comments_before === undefined) {
          context.addIssue({
            code: "custom",
            path: ["comments_before"],
            message: "complete comments always say whether older comments remain",
          });
        }
        if (!commentsComplete && answer.comments_before === null) {
          context.addIssue({
            code: "custom",
            path: ["comments_before"],
            message: "comments_before is null only where the comments are complete",
          });
        }
        const ids = new Set<string>();
        answer.nodes.forEach((node, index) => {
          if (ids.has(node.id)) {
            context.addIssue({
              code: "custom",
              path: ["nodes", index, "id"],
              message: `two nodes share the id ${node.id}`,
            });
          }
          ids.add(node.id);
        });
      })
      .readonly()
);

export type HistoricalIssueTreeRead = z.output<typeof HistoricalIssueTreeReadSchema>;
export type HistoricalTreeNode = z.output<typeof HistoricalTreeNodeSchema>;
export type HistoricalTreeHistory = z.output<typeof HistoricalTreeHistorySchema>;
export type HistoricalTreeAnchor = z.output<typeof HistoricalTreeAnchorSchema>;
