import type { Actor } from "../../../api/types";
import { outlineKind } from "../outline/node-kind-tables";
import {
  CHILDREN_INITIAL_WINDOW,
  type OutlineNode,
  type OutlinePlacement,
  type OutlineSource,
  type OutlineView,
} from "../outline/outline-source";

/** These projections consume the host's canonical read. They make no criteria-specific read,
 * infer no producing exchange, and retain each original node, including its whole text. */
export interface CriterionItem extends OutlinePlacement {
  readonly statements: readonly OutlinePlacement[];
}

export interface ReadingItem extends OutlinePlacement {
  /** The reading's own agent, never its parent's author or the question's answerer. */
  readonly author: Actor | undefined;
}

export interface ChildPlanTaskItem extends OutlinePlacement {
  readonly issueKey: string;
  readonly identity: string;
  readonly servedStatements: readonly string[];
}

/** Only recorded actors are named. A reading cannot borrow a person's attribution. */
export function criterionNodeAuthor(node: OutlineNode, agentOnly = false): Actor | undefined {
  const author = node.author.find(
    (value) => !agentOnly || value.kind === "session" || value.kind === "agent"
  );
  if (author === undefined || typeof author.id !== "string" || typeof author.kind !== "string")
    return undefined;
  const kind =
    author.kind === "person" ? "user" : author.kind === "agent" ? "session" : author.kind;
  const origin = author.origin;
  const title =
    origin !== null && typeof origin === "object" && "session_title" in origin
      ? origin.session_title
      : undefined;
  return {
    id: author.id,
    kind,
    ...(typeof author.project === "string" ? { project: author.project } : {}),
    ...(typeof title === "string" ? { origin: { session_title: title } } : {}),
  };
}

export function projectCriteria(source: OutlineSource): readonly CriterionItem[] {
  return source.placements.flatMap((placement) =>
    outlineKind(placement.node) === "criterion"
      ? [
          {
            ...placement,
            statements: (source.childrenByParent.get(placement.nodeId) ?? []).filter(
              (child) => outlineKind(child.node) === "requirement"
            ),
          },
        ]
      : []
  );
}

function answeredAsk(node: OutlineNode): boolean {
  const ask = node.ask;
  return (
    outlineKind(node) === "ask" &&
    ask !== null &&
    typeof ask === "object" &&
    "answer_state" in ask &&
    ask.answer_state === "answered"
  );
}

function agentDecision(node: OutlineNode, makerKind: string | undefined): boolean {
  if (makerKind !== undefined) return makerKind === "session";
  const decision = node.decision;
  if (decision !== null && typeof decision === "object" && "decided_by" in decision) {
    const maker = decision.decided_by;
    if (maker !== null && typeof maker === "object" && "kind" in maker)
      return maker.kind === "session";
  }
  return criterionNodeAuthor(node)?.kind === "session";
}

export function projectReadings(source: OutlineSource, view: OutlineView): readonly ReadingItem[] {
  const makers = new Map<string, string>();
  for (const tuple of source.tuples) {
    if (tuple.kind === "decided_by") makers.set(tuple.from.id, tuple.to.kind);
  }
  return source.placements.flatMap((placement) => {
    if (outlineKind(placement.node) !== "reading" || placement.parentId === null) return [];
    const parentId = source.restated.get(placement.parentId) ?? placement.parentId;
    const parent = source.nodes.get(parentId);
    if (parent === undefined) return [];
    const decision = outlineKind(parent) === "decision";
    if (!decision && !answeredAsk(parent)) return [];
    if (view === "decisions" && (!decision || !agentDecision(parent, makers.get(parent.id))))
      return [];
    return [
      {
        ...placement,
        parentId,
        placementKey: JSON.stringify([parentId, placement.nodeId]),
        author: criterionNodeAuthor(placement.node, true),
      },
    ];
  });
}

export type ChildPlanTaskContext =
  | { readonly view: "graph" }
  | {
      readonly view: "plan";
      /** The host's existing planOrder/writtenOrder result, using full canonical node ids.
       * Child tasks participate in that order, rather than in a second dependency algorithm. */
      readonly orderedNodeIds: readonly string[];
    };

/** Graph places a child's task under each served statement, not under its child summary.
 * Plan draws it once in the host's Plan order. Full ids and owning issues keep same-block-id
 * tasks distinct; neither this projection nor the row imports a parent's size or step records. */
export function projectChildPlanTasks(
  source: OutlineSource,
  context: ChildPlanTaskContext
): readonly ChildPlanTaskItem[] {
  const issue = source.pages[0]?.issue;
  const servedByTask = new Map<string, Set<string>>();
  for (const tuple of source.tuples) {
    if (tuple.kind !== "serves") continue;
    const target = source.nodes.get(tuple.to.id);
    if (target === undefined || (target.issue ?? issue) !== issue) continue;
    const kind = outlineKind(target);
    if (kind !== "requirement" && kind !== "criterion") continue;
    const served = servedByTask.get(tuple.from.id) ?? new Set<string>();
    served.add(target.id);
    servedByTask.set(tuple.from.id, served);
  }
  const tasks: ChildPlanTaskItem[] = [];
  for (const node of source.nodes.values()) {
    const served = servedByTask.get(node.id);
    if (
      outlineKind(node) !== "plan_task" ||
      source.noRowNodes.has(node.id) ||
      node.issue === undefined ||
      node.issue === issue ||
      served === undefined
    )
      continue;
    const identity = JSON.stringify([node.issue, node.id]);
    const servedStatements = [...served];
    for (const parentId of context.view === "graph" ? served : [node.parent?.id ?? null]) {
      tasks.push({
        identity,
        issueKey: node.issue,
        node,
        nodeId: node.id,
        parentId,
        placementKey: JSON.stringify([parentId, node.issue, node.id]),
        servedStatements,
      });
    }
  }
  if (context.view === "plan") {
    const positions = new Map(context.orderedNodeIds.map((id, index) => [id, index]));
    const lastPosition = context.orderedNodeIds.length;
    tasks.sort(
      (one, other) =>
        (positions.get(one.nodeId) ?? lastPosition) -
        (positions.get(other.nodeId) ?? lastPosition)
    );
  }
  return tasks;
}

export interface CriterionCreateInput {
  readonly issueKey: string;
  readonly parentId: string;
  readonly type: "criterion";
  readonly text: string;
}

export interface CreatedCriterion {
  readonly nodeId: string;
}

export type CriterionCreateAnswer =
  | { readonly kind: "created"; readonly criterion: CreatedCriterion }
  | {
      readonly kind: "refused";
      readonly reason: string;
      readonly code?: string;
      readonly retryable?: boolean;
    };

/** The host adapts Task 24's native typed-node writer through the existing keyed write path.
 * It must preserve text and placement, let the server supply authorship, and keep the same
 * idempotency key for an interrupted write's Retry. There is no document-text writer here. */
export interface CriterionCreationTransport {
  createCriterion(input: CriterionCreateInput): Promise<CriterionCreateAnswer>;
}

export interface CriterionWriteGateInput {
  readonly ownerMode: "node" | "document";
  readonly issueKey: string;
  readonly targetIssue: string;
  readonly targetKind: string;
  readonly transport: CriterionCreationTransport | undefined;
}

export type CriterionWriteGate =
  | { readonly writable: true; readonly transport: CriterionCreationTransport }
  | {
      readonly writable: false;
      readonly reason: "document-mode" | "transport-unavailable" | "foreign-issue" | "target-kind";
    };

export function canWriteCriterion(input: CriterionWriteGateInput): CriterionWriteGate {
  if (input.ownerMode !== "node") return { writable: false, reason: "document-mode" };
  if (input.transport === undefined) return { writable: false, reason: "transport-unavailable" };
  if (input.targetIssue !== input.issueKey) return { writable: false, reason: "foreign-issue" };
  if (!["ask", "comment", "message"].includes(input.targetKind))
    return { writable: false, reason: "target-kind" };
  return { writable: true, transport: input.transport };
}

export interface CriterionLanding extends CreatedCriterion {
  readonly issueKey: string;
  readonly parentId: string;
  readonly reason: "write";
}

/** Reveal all preceding children, including a newly written child beyond the initial fifty.
 * The host also uses landing.reason to load a later canonical page when the node is unread. */
export function criterionChildrenWindow(
  childIds: readonly string[],
  nodeId: string,
  shown = CHILDREN_INITIAL_WINDOW
): number {
  return Math.min(
    childIds.length,
    Math.max(CHILDREN_INITIAL_WINDOW, shown, childIds.indexOf(nodeId) + 1)
  );
}

export type CriterionWriteState =
  | { readonly phase: "criterion/write-idle"; readonly draft: string }
  | { readonly phase: "criterion/write-draft"; readonly draft: string }
  | { readonly phase: "criterion/write-pending"; readonly draft: string }
  | {
      readonly phase: "criterion/write-success";
      readonly draft: "";
      readonly criterion: CreatedCriterion;
      readonly notice?: string;
    }
  | {
      readonly phase: "criterion/write-refused";
      readonly draft: string;
      readonly reason: string;
      readonly code?: string;
      readonly retryable?: boolean;
    };

export type CriterionWriteAction =
  | { readonly type: "open" }
  | { readonly type: "change"; readonly draft: string }
  | { readonly type: "submit" }
  | { readonly type: "close" }
  | { readonly type: "succeeded"; readonly criterion: CreatedCriterion; readonly notice?: string }
  | {
      readonly type: "refused";
      readonly reason: string;
      readonly code?: string;
      readonly retryable?: boolean;
    };

export const INITIAL_CRITERION_WRITE_STATE: CriterionWriteState = {
  phase: "criterion/write-idle",
  draft: "",
};

export function criterionWriteReducer(
  state: CriterionWriteState,
  action: CriterionWriteAction
): CriterionWriteState {
  switch (action.type) {
    case "open":
      return state.phase === "criterion/write-idle" || state.phase === "criterion/write-success"
        ? { phase: "criterion/write-draft", draft: state.draft }
        : state;
    case "change":
      return state.phase === "criterion/write-draft" || state.phase === "criterion/write-refused"
        ? { phase: "criterion/write-draft", draft: action.draft }
        : state;
    case "close":
      return state.phase === "criterion/write-pending"
        ? state
        : { phase: "criterion/write-idle", draft: state.draft };
    case "submit":
      if (state.phase !== "criterion/write-draft" && state.phase !== "criterion/write-refused")
        return state;
      return state.draft.trim() === ""
        ? {
            phase: "criterion/write-refused",
            draft: state.draft,
            reason: "Write a criterion first.",
          }
        : { phase: "criterion/write-pending", draft: state.draft };
    case "succeeded":
      return state.phase === "criterion/write-pending"
        ? { ...action, phase: "criterion/write-success", draft: "" }
        : state;
    case "refused":
      return state.phase === "criterion/write-pending"
        ? { ...action, phase: "criterion/write-refused", draft: state.draft }
        : state;
  }
}
