import type { OutlineNode } from "./outline-source";

export type RowRendererFamily =
  | "ask-card"
  | "decision-card"
  | "node-row"
  | "child-row"
  | "callout-row"
  | "check-row"
  | "requirement-row"
  | "criterion-row"
  | "plan-task-row"
  | "lens-row"
  | "risk-row"
  | "constraint-row"
  | "reading-row"
  | "result-row"
  | "no-row";

export interface NodeRendererDescriptor {
  readonly family: RowRendererFamily;
  readonly label: string;
  readonly glyph: string;
}

/** Storage kinds and block supertags share dispositions, not stored identities. */
export const nodeRenderers = {
  issue: { family: "child-row", label: "Child issue", glyph: "child-issue" },
  artifact: { family: "no-row", label: "Resource", glyph: "document" },
  ask: { family: "ask-card", label: "Question", glyph: "ask" },
  comment: { family: "node-row", label: "Comment", glyph: "comment" },
  message: { family: "node-row", label: "Message", glyph: "message" },
  component: { family: "no-row", label: "Component", glyph: "block" },
  block: { family: "node-row", label: "Text", glyph: "block" },
  ask_block: { family: "no-row", label: "Question text", glyph: "ask" },
  comment_block: { family: "no-row", label: "Comment text", glyph: "comment" },
  message_block: { family: "no-row", label: "Message text", glyph: "message" },
  person: { family: "no-row", label: "Person", glyph: "author-person" },
  session: { family: "no-row", label: "Session", glyph: "author-agent" },
  role: { family: "no-row", label: "Role", glyph: "plan-role" },
  page: { family: "no-row", label: "Page", glyph: "document" },
  lens_kind: { family: "no-row", label: "Lens kind", glyph: "lens" },
  constraint: { family: "constraint-row", label: "Constraint", glyph: "constraint" },
  lens: { family: "lens-row", label: "Lens", glyph: "lens" },
  lens_block: { family: "node-row", label: "Finding", glyph: "finding" },
  risk: { family: "risk-row", label: "Risk", glyph: "risk" },
  interaction: { family: "no-row", label: "Interaction", glyph: "message" },
  supertag: { family: "no-row", label: "Node kind", glyph: "block" },
  attribute: { family: "no-row", label: "Attribute", glyph: "block" },
  document: { family: "no-row", label: "Document", glyph: "document" },
  "document version": { family: "no-row", label: "Document version", glyph: "document" },
  result: { family: "result-row", label: "Result", glyph: "result" },
  criterion: { family: "criterion-row", label: "Criterion", glyph: "criterion" },
  delivery_attempt: { family: "no-row", label: "Delivery attempt", glyph: "message" },
  callout: { family: "callout-row", label: "Note", glyph: "callout" },
  requirement: { family: "requirement-row", label: "Statement", glyph: "requirement" },
  plan_task: { family: "plan-task-row", label: "Plan task", glyph: "plan-task" },
  check: { family: "check-row", label: "Check", glyph: "check" },
  decision: { family: "decision-card", label: "Decision", glyph: "decision" },
  reading: { family: "reading-row", label: "Reading", glyph: "reading" },
  plan_role: { family: "no-row", label: "Plan role", glyph: "plan-role" },
  memo: { family: "no-row", label: "Issue summary", glyph: "callout" },
  check_result: { family: "no-row", label: "Result data", glyph: "result" },
} as const satisfies Readonly<Record<string, NodeRendererDescriptor>>;

export type OutlineKind = keyof typeof nodeRenderers;
type KindTable<T> = Readonly<Record<OutlineKind, T>>;

/** Invocation targets include item blocks accepted by the Lens API; those parts draw no control. */
export const lensEligibility = {
  issue: true,
  artifact: true,
  ask: true,
  comment: true,
  message: true,
  component: false,
  block: true,
  ask_block: true,
  comment_block: true,
  message_block: true,
  person: false,
  session: false,
  role: false,
  page: false,
  lens_kind: false,
  constraint: true,
  lens: true,
  lens_block: true,
  risk: true,
  interaction: false,
  supertag: false,
  attribute: false,
  document: true,
  "document version": false,
  result: true,
  criterion: true,
  delivery_attempt: false,
  callout: true,
  requirement: true,
  plan_task: true,
  check: true,
  decision: true,
  reading: true,
  plan_role: false,
  memo: true,
  check_result: false,
} as const satisfies KindTable<boolean>;

/** A true entry still requires held text, a ready anchor and non-author-only visibility. */
export const commentTargets = {
  issue: false,
  artifact: false,
  ask: true,
  comment: true,
  message: true,
  component: false,
  block: true,
  ask_block: true,
  comment_block: true,
  message_block: true,
  person: false,
  session: false,
  role: false,
  page: false,
  lens_kind: false,
  constraint: true,
  lens: true,
  lens_block: true,
  risk: true,
  interaction: false,
  supertag: false,
  attribute: false,
  document: false,
  "document version": false,
  result: true,
  criterion: true,
  delivery_attempt: false,
  callout: true,
  requirement: true,
  plan_task: true,
  check: true,
  decision: true,
  reading: true,
  plan_role: false,
  memo: true,
  check_result: false,
} as const satisfies KindTable<boolean>;

export type NodeMarkWord = "Proposed" | "Overtaken" | "Only you" | "Gone";
const NODE_MARKS = ["Proposed", "Overtaken", "Only you", "Gone"] as const;
const NO_MARKS = [] as const;
export const lifeVisibilityMarks = {
  issue: NODE_MARKS,
  artifact: NO_MARKS,
  ask: NODE_MARKS,
  comment: NODE_MARKS,
  message: NODE_MARKS,
  component: NO_MARKS,
  block: NODE_MARKS,
  ask_block: NO_MARKS,
  comment_block: NO_MARKS,
  message_block: NO_MARKS,
  person: NO_MARKS,
  session: NO_MARKS,
  role: NO_MARKS,
  page: NO_MARKS,
  lens_kind: NO_MARKS,
  constraint: NODE_MARKS,
  lens: NODE_MARKS,
  lens_block: NODE_MARKS,
  risk: NODE_MARKS,
  interaction: NO_MARKS,
  supertag: NO_MARKS,
  attribute: NO_MARKS,
  document: NO_MARKS,
  "document version": NO_MARKS,
  result: NODE_MARKS,
  criterion: NODE_MARKS,
  delivery_attempt: NO_MARKS,
  callout: NODE_MARKS,
  requirement: NODE_MARKS,
  plan_task: NODE_MARKS,
  check: NODE_MARKS,
  decision: NODE_MARKS,
  reading: NODE_MARKS,
  plan_role: NO_MARKS,
  memo: NO_MARKS,
  check_result: NO_MARKS,
} as const satisfies KindTable<readonly NodeMarkWord[]>;

export type GraphMenuAdmission = "structural" | "new-under" | "read-only" | "lens-only" | "none";
export const graphMenuAdmission = {
  issue: "read-only",
  artifact: "none",
  ask: "new-under",
  comment: "new-under",
  message: "new-under",
  component: "none",
  block: "structural",
  ask_block: "none",
  comment_block: "none",
  message_block: "none",
  person: "none",
  session: "none",
  role: "none",
  page: "none",
  lens_kind: "none",
  constraint: "read-only",
  lens: "read-only",
  lens_block: "read-only",
  risk: "read-only",
  interaction: "none",
  supertag: "none",
  attribute: "none",
  document: "none",
  "document version": "none",
  result: "read-only",
  criterion: "structural",
  delivery_attempt: "none",
  callout: "read-only",
  requirement: "structural",
  plan_task: "structural",
  check: "structural",
  decision: "read-only",
  reading: "read-only",
  plan_role: "none",
  memo: "none",
  check_result: "none",
} as const satisfies KindTable<GraphMenuAdmission>;

export type NoRowRule =
  | "row"
  | "memo-surface"
  | "margin-thread"
  | "document-resource"
  | "check-result-data"
  | "schema-metadata"
  | "internal-block"
  | "unscheduled-role"
  | "identity-metadata"
  | "interaction-data"
  | "delivery-data"
  | "restated-answer";
export const noRowRules = {
  issue: "row",
  artifact: "document-resource",
  ask: "row",
  comment: "row",
  message: "row",
  component: "schema-metadata",
  block: "row",
  ask_block: "internal-block",
  comment_block: "internal-block",
  message_block: "internal-block",
  person: "identity-metadata",
  session: "identity-metadata",
  role: "identity-metadata",
  page: "document-resource",
  lens_kind: "schema-metadata",
  constraint: "row",
  lens: "row",
  lens_block: "row",
  risk: "row",
  interaction: "interaction-data",
  supertag: "schema-metadata",
  attribute: "schema-metadata",
  document: "document-resource",
  "document version": "document-resource",
  result: "row",
  criterion: "row",
  delivery_attempt: "delivery-data",
  callout: "row",
  requirement: "row",
  plan_task: "row",
  check: "row",
  decision: "row",
  reading: "row",
  plan_role: "unscheduled-role",
  memo: "memo-surface",
  check_result: "check-result-data",
} as const satisfies KindTable<NoRowRule>;

export function isOutlineKind(kind: string): kind is OutlineKind {
  return Object.hasOwn(nodeRenderers, kind);
}

export function outlineKind(node: Pick<OutlineNode, "kind" | "supertag">): OutlineKind | undefined {
  const kind = node.kind === "block" && node.supertag !== "" ? node.supertag : node.kind;
  return isOutlineKind(kind) ? kind : undefined;
}

export interface NodeDispositionContext {
  readonly ownerMode: "node" | "document";
  readonly anchorReady: boolean;
  readonly marginThread?: boolean;
  readonly restatesAnswer?: boolean;
  readonly otherIssue?: boolean;
  readonly closed?: boolean;
}

export interface NodeDisposition {
  readonly kind: OutlineKind;
  readonly renderer: NodeRendererDescriptor;
  readonly surface: NoRowRule;
  readonly lens: boolean;
  readonly menu: GraphMenuAdmission;
  readonly comment: boolean;
  readonly marks: readonly NodeMarkWord[];
}

/** Per-instance exceptions never discard the node's data or infer a different stored parent. */
export function resolveNodeDisposition(
  node: Pick<OutlineNode, "kind" | "supertag" | "text" | "visibility" | "memo">,
  context: NodeDispositionContext
): NodeDisposition {
  const kind = outlineKind(node);
  if (kind === undefined)
    throw new Error(`No outline disposition for node kind: ${node.kind}/${node.supertag}`);
  let surface: NoRowRule = noRowRules[kind];
  if (node.memo === true) surface = "memo-surface";
  else if (context.restatesAnswer === true) surface = "restated-answer";
  else if (context.marginThread === true) surface = "margin-thread";
  const lens = lensEligibility[kind] && surface !== "restated-answer";
  let menu: GraphMenuAdmission = graphMenuAdmission[kind];
  if (surface !== "row") menu = "none";
  else if (context.ownerMode === "document") menu = lens ? "lens-only" : "none";
  else if (context.otherIssue === true || context.closed === true) menu = "read-only";
  return {
    kind,
    renderer: nodeRenderers[kind],
    surface,
    lens,
    menu,
    comment:
      commentTargets[kind] &&
      node.visibility !== "author" &&
      node.text.trim() !== "" &&
      context.anchorReady &&
      surface !== "margin-thread" &&
      surface !== "restated-answer",
    marks: surface === "row" ? lifeVisibilityMarks[kind] : NO_MARKS,
  };
}
