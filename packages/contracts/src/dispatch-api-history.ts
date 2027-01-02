import { z } from "zod";
import { ActorSchema, DisplayTreeSchema } from "./dispatch-api-core";
import type { GraphNode } from "./dispatch-api-v2.generated";
import { ASK_URGENCIES, NODE_VISIBILITIES } from "./dispatch-tools-constants";
import { lazySchema } from "./lazy-schema";

export const HISTORY_IDENTITY_RULE = "history:v1";

export const HISTORY_BLOCK_ID_PREFIX = "history-v1-p";

const UUID_TEXT = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const PATH_TEXT = "(?:0|[1-9][0-9]*)(?:\\.(?:0|[1-9][0-9]*))*";

export const HISTORY_PROJECTION_ID_PATTERN = new RegExp(
  `^${HISTORY_IDENTITY_RULE}:${UUID_TEXT}:[1-9][0-9]*:p${PATH_TEXT}$`
);

export const HISTORICAL_TREE_CONTENTS = ["markdown", "file", "missing", "nodes"] as const;

export const HISTORICAL_TREE_BOUNDARIES = ["recording_event", "none", "commit_position"] as const;

export const HISTORICAL_TREE_MEMBERSHIPS = ["complete", "incomplete"] as const;

export const HISTORICAL_TREE_PARTS = ["query", "context", "comments"] as const;

export const HISTORICAL_TREE_REASONS = [
  "no_recording_event",
  "unrecorded_write",
  "other_owner",
  "relation_history",
] as const;

export const HISTORICAL_TREE_MEMBER_CLASSES = [
  "required",
  "unknown",
  "inapplicable",
  "unknown_or_inapplicable",
  "excluded",
] as const;

export const HISTORICAL_TREE_VIEWS = ["spec", "verification", "plan", "decisions"] as const;

export const HISTORICAL_TREE_ROLES = ["tree", "query", "context"] as const;

export const HISTORICAL_TREE_ISSUE_MEMBERS = ["converted", "tree", "view_of", "documents"] as const;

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

export const HistoricalTreeLinkParentSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeLinkParentSchema",
  () => z.strictObject({ kind: z.string(), id: z.string(), ref: z.string().optional() }).readonly()
);

export const HistoricalTreeBlockPinSchema = /* @__PURE__ */ lazySchema(
  "HistoricalTreeBlockPinSchema",
  () =>
    z
      .strictObject({
        version: sequence,
        ref: z.string(),
        text: z.string().optional(),
        state: z.enum(["unchanged", "changed", "removed", "saved"]).optional(),
        removed_version: sequence.optional(),
      })
      .readonly()
);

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
        text_tree: DisplayTreeSchema.optional(),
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
