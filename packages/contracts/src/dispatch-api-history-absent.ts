import { z } from "zod";
import {
  HISTORICAL_TREE_ISSUE_MEMBERS,
  type HistoricalIssueTreeRead,
  HistoricalIssueTreeReadSchema,
  type HistoricalTreeMemberClass,
} from "./dispatch-api-history";

/**
 * Which members of an answer at a version (`dispatch-api-history.ts`) may be left out, and how a
 * reader holds an answer's `Dispatch-As-Of-Absent` pointers to its body.
 */

/** One member of an object of the answer: its class, and the shape of the object it holds, or of
 *  each element of the list it holds. */
export type HistoricalTreeMemberRule = {
  readonly class: HistoricalTreeMemberClass;
  readonly shape?: string;
  readonly list?: true;
};

/** One object of the answer, by the name of the Go type that writes it: its members, or, for an
 *  object written as one of several forms, those forms. */
export type HistoricalTreeShapeRule =
  | { readonly members: Readonly<Record<string, HistoricalTreeMemberRule>> }
  | { readonly arms: readonly string[] };

const R = { class: "required" } as const;
const U = { class: "unknown" } as const;
const N = { class: "inapplicable" } as const;
const UN = { class: "unknown_or_inapplicable" } as const;
const X = { class: "excluded" } as const;

function of<const Rule extends HistoricalTreeMemberRule>(rule: Rule, shape: string) {
  return { ...rule, shape };
}

function listOf<const Rule extends HistoricalTreeMemberRule>(rule: Rule, shape: string) {
  return { ...rule, shape, list: true as const };
}

/**
 * Every member of every object of the answer and its class (`HISTORICAL_TREE_MEMBER_CLASSES`),
 * keyed by the Go type that writes the object. It is the api package's `historicalTreeShapes`,
 * whose reasons it leaves out; `fixtures/historical-tree/fields.json`, which that package's
 * `TestHistoricalTreeFieldInventory` writes from the Go types, holds the two equal. A class is the
 * member's across every object of its shape; where the object, or the answer around it, shows
 * whether the member applies, `historicalTreeAbsentProblems` holds the answer to that (`classIn`).
 */
export const HISTORICAL_TREE_SHAPES = {
  HistoricalIssueTreeRead: {
    members: {
      issue: R,
      view: R,
      version: R,
      converted: R,
      tree: R,
      history: of(R, "HistoricalTreeHistory"),
      view_of: U,
      documents: of(U, "HistoricalTreeDocuments"),
      nodes: listOf(R, "HistoricalTreeNode"),
      document_nodes: listOf(UN, "HistoricalTreeDocumentNode"),
      tuples: listOf(U, "HistoricalTreeTuple"),
      cursor: R,
      remaining: UN,
      comments_before: U,
    },
  },
  HistoricalTreeHistory: {
    members: {
      content: R,
      boundary: R,
      membership: R,
      incomplete: listOf(R, "HistoricalTreeIncomplete"),
    },
  },
  HistoricalTreeIncomplete: { members: { part: R, reason: R } },
  HistoricalTreeDocuments: { members: { spec: U, verification: U, plan: U } },
  HistoricalTreeDocumentNode: { members: { artifact_id: R, slug: R, block_count: U } },
  HistoricalTreeTuple: {
    members: { kind: R, from: of(R, "HistoricalTreeEnd"), to: of(R, "HistoricalTreeEnd") },
  },
  HistoricalTreeEnd: { members: { kind: R, id: R } },
  HistoricalTreeNode: {
    members: {
      kind: R,
      id: R,
      block_id: N,
      supertag: U,
      issue: UN,
      read_only: N,
      role: R,
      parent: of(U, "HistoricalTreeParent"),
      rank: U,
      placement_seq: U,
      author: listOf(U, "Actor"),
      state: U,
      visibility: U,
      made_at: U,
      edited_at: UN,
      deleted_at: UN,
      deleted_by: of(UN, "Actor"),
      attributes: U,
      text: U,
      text_tree: UN,
      no_conversation: UN,
      document: of(UN, "HistoricalTreeDocument"),
      ask: of(UN, "HistoricalTreeAsk"),
      decision: of(UN, "HistoricalTreeDecision"),
      result: of(UN, "HistoricalTreeResult"),
      check: of(UN, "HistoricalTreeCheck"),
      plan: of(UN, "HistoricalTreePlan"),
      checks: UN,
      title: UN,
      anchor: of(UN, "HistoricalTreeAnchor"),
      block_anchor: of(UN, "HistoricalTreeBlockAnchor"),
      converted: UN,
      tree: UN,
      view_of: UN,
      documents: of(UN, "HistoricalTreeDocuments"),
    },
  },
  HistoricalTreeParent: {
    members: { kind: R, id: R, supertag: U, first_line: U, issue: UN },
  },
  HistoricalTreeDocument: { members: { artifact_id: R, slug: R, position: U } },
  HistoricalTreeAsk: {
    members: {
      options: listOf(U, "AskOption"),
      urgency: U,
      multiple: U,
      answer: U,
      answer_tree: UN,
      selected: U,
      answered_by: U,
      answered_at: U,
    },
  },
  AskOption: { members: { id: U, label: U, description: UN } },
  HistoricalTreeDecision: {
    members: {
      block_id: R,
      heading: R,
      ref: R,
      text: U,
      text_tree: UN,
      text_sha256: U,
      kind: R,
      unsure: U,
      replaced: U,
      asks: U,
      links: listOf(U, "DecisionLink"),
      changed_version: U,
      changed_at: U,
      kept: of(U, "DecisionKeep"),
      waiting_review: U,
      uncertainty: U,
      uncertainty_reason: U,
      waiting_change: of(U, "HistoricalTreeWaitingChange"),
    },
  },
  DecisionLink: {
    members: {
      from_block: U,
      to: of(R, "GraphNode"),
      created_version: U,
      created_at: U,
      stale: U,
      changed_since_tie: U,
      event: UN,
      text_changed_event: UN,
      text_changed_at: UN,
    },
  },
  GraphNode: {
    members: {
      kind: R,
      id: R,
      block_id: UN,
      issue_key: UN,
      project: UN,
      ref: UN,
      document: UN,
      changed_version: UN,
      made_by: listOf(U, "Actor"),
      made_at: U,
      changed_by: listOf(U, "Actor"),
      changed_at: U,
      edited_at: UN,
      deleted_at: UN,
      deleted_by: of(UN, "Actor"),
      parent: of(U, "NodeParent"),
      parent_version: U,
      state: U,
      visibility: U,
      text: UN,
      pin: of(UN, "BlockPin"),
      frames: X,
    },
  },
  NodeParent: { members: { kind: R, id: R, ref: N } },
  BlockPin: { members: { version: R, ref: R, text: U, state: U, removed_version: UN } },
  DecisionKeep: {
    members: { artifact_id: R, block_id: R, changed_version: R, kept_by: R, kept_at: U },
  },
  HistoricalTreeWaitingChange: { members: { comment_id: R, created_at: R } },
  HistoricalTreeResult: {
    members: {
      verdict: U,
      retracted: of(UN, "CheckResultRetracted"),
      check_version: U,
      check_sha256: U,
    },
  },
  CheckResultRetracted: { members: { reason: R, actor: of(R, "Actor"), created_at: R } },
  HistoricalTreeCheck: { members: { text_sha256: U, changed_version: U } },
  HistoricalTreePlan: {
    members: {
      position: U,
      needs: listOf(U, "HistoricalTreeNeed"),
      size: UN,
      skills: U,
      docs: U,
      cycle: U,
      start: of(UN, "HistoricalTreePlan"),
      done: of(UN, "HistoricalTreePlan"),
    },
  },
  HistoricalTreeNeed: { members: { kind: R, id: R, half: UN } },
  HistoricalTreeAnchor: { arms: ["HistoricalTreeDocumentAnchor", "HistoricalTreeNodeAnchor"] },
  HistoricalTreeDocumentAnchor: {
    members: {
      artifact_id: R,
      block_id: U,
      mark_id: R,
      version: R,
      quote: R,
      orphaned: U,
      occurrence: UN,
      container_node_id: UN,
    },
  },
  HistoricalTreeNodeAnchor: {
    members: {
      node: of(R, "HistoricalTreeAnchorNode"),
      quote: R,
      occurrence: U,
      orphaned: U,
      segments: listOf(UN, "HistoricalTreeSegment"),
    },
  },
  HistoricalTreeAnchorNode: { members: { kind: R, id: R, state: U } },
  HistoricalTreeSegment: { members: { block: R, from: R, to: R } },
  HistoricalTreeBlockAnchor: { members: { artifact_id: R, block_id: R } },
  Actor: {
    members: {
      kind: R,
      id: R,
      origin: of(N, "ActorOrigin"),
      owner: N,
      service: N,
      project: N,
      act: of(N, "ActorAct"),
      proven: N,
    },
  },
  ActorOrigin: {
    members: { host: N, machine: N, cwd: N, tmux: N, pane: N, session_title: N },
  },
  ActorAct: {
    members: { session: N, session_proven: N, token_id: N, token_name: N, scopes: N },
  },
} as const satisfies Readonly<Record<string, HistoricalTreeShapeRule>>;

export type HistoricalTreeShapeName = keyof typeof HISTORICAL_TREE_SHAPES;

/** Where an object of the answer stands: the view the answer reads, the node that holds the
 *  object, and, for a plan, whether it is one of an issue's two halves. */
type HistoricalTreePlace = {
  readonly view: string;
  readonly node?: Readonly<Record<string, unknown>>;
  readonly half?: true;
};

/** The kinds of node that carry a post's marks: a comment, a message, and a block of either, which
 *  carries its post's marks. */
const POST_KINDS: readonly unknown[] = ["comment", "message", "comment_block", "message_block"];

/** A post's marks: when its author last edited it, and when and by whom it was deleted. */
const POST_MARKS: readonly string[] = ["edited_at", "deleted_at", "deleted_by"];

/** What a graph node that is a block carries beside its id: its block id, its document, and the
 *  version of the document its text last changed in. */
const BLOCK_MEMBERS: readonly string[] = ["block_id", "document", "changed_version"];

/**
 * The class a member takes in its object where the object, or the answer around it, decides
 * whether the member applies; elsewhere, and where a record the answer does not hold decides it,
 * its own class. A member that applies is `unknown`: the answer writes it, or leaves it out and
 * names it. One that does not apply is `inapplicable`: the answer leaves it out and names it
 * nowhere.
 *
 * - `remaining` applies beside a cursor alone, and `document_nodes` to no answer of a view, which
 *   every answer here is.
 * - A node's members follow what the node is (`nodeClass`).
 * - A plan's `start` and `done` are an issue's two halves, so they apply to an issue's plan alone,
 *   and a half has none of its own; a need's `half` applies to an issue alone.
 * - A decision link's target that is a block carries its block id, its document and the version
 *   its text last changed in, and only a post, or a block of one, carries a post's marks. A pin's
 *   `removed_version` applies to a pin of a removed block alone.
 * - An ask the version proves open or declined has no `answer_tree`.
 * - A document anchor that is not orphaned answers its quote's occurrence and no containing node,
 *   and an orphaned one its containing node and no occurrence; where the version does not record
 *   whether it is orphaned, either may be unknown or not apply.
 */
function classIn(
  shape: HistoricalTreeShapeName,
  member: string,
  rule: HistoricalTreeMemberRule,
  object: Readonly<Record<string, unknown>>,
  place: HistoricalTreePlace
): HistoricalTreeMemberClass {
  switch (shape) {
    case "HistoricalIssueTreeRead":
      if (member === "remaining") return object.cursor === null ? "inapplicable" : "unknown";
      if (member === "document_nodes") return "inapplicable";
      break;
    case "HistoricalTreeNode":
      return nodeClass(member, rule, object, place.view);
    case "HistoricalTreePlan":
      if (member !== "start" && member !== "done") break;
      return place.half !== true && place.node?.kind === "issue" ? "unknown" : "inapplicable";
    case "HistoricalTreeNeed":
      if (member === "half") return object.kind === "issue" ? "unknown" : "inapplicable";
      break;
    case "GraphNode":
      if (BLOCK_MEMBERS.includes(member) && object.kind === "block") return "unknown";
      if (POST_MARKS.includes(member) && !POST_KINDS.includes(object.kind)) return "inapplicable";
      break;
    case "BlockPin":
      if (member !== "removed_version" || typeof object.state !== "string") break;
      return object.state === "removed" ? "unknown" : "inapplicable";
    case "HistoricalTreeAsk":
      if (member === "answer_tree" && object.answer === null) return "inapplicable";
      break;
    case "HistoricalTreeDocumentAnchor":
      if (typeof object.orphaned !== "boolean") break;
      if (member === "occurrence") return object.orphaned ? "inapplicable" : "unknown";
      if (member === "container_node_id") return object.orphaned ? "unknown" : "inapplicable";
      break;
  }
  return rule.class;
}

/**
 * The class of a node's member where what the node is decides it: a block by its type of typed
 * block (its supertag), so an ask block is an ask, and any other node by its kind. The issue's own
 * members and `checks`, `check`, `result`, `ask`, `decision`, `plan`, `title`, `anchor` and
 * `block_anchor` are each carried by one kind of node and do not apply to any other; a post's
 * marks apply to a post alone, and `document` to a block alone. A member applies on its own kind,
 * so the answer writes it or names it, where the node alone shows that: a requirement's `checks`,
 * a check's `check`, a result's `result`, an ask's `ask`, the `decision` of a decision block and
 * of an ask whose answer the version records, a plan task's `plan` in an answer of the plan view,
 * and an issue's own members. An ask the version proves open or declined is no decision.
 * Elsewhere on its own kind a member keeps its class, since a record the answer does not hold
 * decides whether it applies: a session's `title`, a comment's `anchor`, an ask's `block_anchor`,
 * a post's marks, a block's `document`, and the `plan` of a plan role, of an issue or of a task
 * outside the plan view.
 */
function nodeClass(
  member: string,
  rule: HistoricalTreeMemberRule,
  node: Readonly<Record<string, unknown>>,
  view: string
): HistoricalTreeMemberClass {
  if ((HISTORICAL_TREE_ISSUE_MEMBERS as readonly string[]).includes(member)) {
    return node.kind === "issue" ? "unknown" : "inapplicable";
  }
  if (POST_MARKS.includes(member)) {
    return POST_KINDS.includes(node.kind) ? rule.class : "inapplicable";
  }
  const type = node.kind === "block" ? node.supertag : node.kind;
  // A member a node of one of types carries: there it takes the class given, on a node of another
  // type it does not apply, and where the version does not record the type it keeps its class.
  const carriedBy = (types: readonly string[], there: HistoricalTreeMemberClass) => {
    if (typeof type !== "string") return rule.class;
    return types.includes(type) ? there : "inapplicable";
  };
  switch (member) {
    case "checks":
      return carriedBy(["requirement"], "unknown");
    case "check":
      return carriedBy(["check"], "unknown");
    case "result":
      return carriedBy(["result"], "unknown");
    case "ask":
      return carriedBy(["ask"], "unknown");
    case "block_anchor":
      return carriedBy(["ask"], rule.class);
    case "decision":
      if (type === "ask") return askDecision(node.ask, rule);
      return carriedBy(["decision"], "unknown");
    case "plan":
      return carriedBy(
        ["plan_task", "plan_role", "issue"],
        view === "plan" && type === "plan_task" ? "unknown" : rule.class
      );
    case "title":
      return carriedBy(["session"], rule.class);
    case "anchor":
      return carriedBy(["comment"], rule.class);
    case "document":
      return node.kind === "block" ? rule.class : "inapplicable";
  }
  return rule.class;
}

/** Whether an ask, by the `ask` it carries, is a decision: an ask a person answered is one, an ask
 *  the version proves open or declined is none, and one whose answered state the version does not
 *  record, or that carries no `ask`, may be either. */
function askDecision(ask: unknown, rule: HistoricalTreeMemberRule): HistoricalTreeMemberClass {
  if (ask === null || typeof ask !== "object" || !("answer" in ask)) return rule.class;
  if (typeof ask.answer === "string") return "unknown";
  return ask.answer === null ? "inapplicable" : rule.class;
}

/** Where the objects a member holds stand: a node's below that node, and a plan's `start` and
 *  `done` as an issue's halves. */
function placeWithin(
  shape: HistoricalTreeShapeName,
  member: string,
  object: Readonly<Record<string, unknown>>,
  place: HistoricalTreePlace
): HistoricalTreePlace {
  if (shape === "HistoricalTreeNode") return { view: place.view, node: object };
  if (shape === "HistoricalTreePlan" && (member === "start" || member === "done")) {
    return { ...place, half: true };
  }
  return place;
}

/** The form of an object written as one of several that value is: the first arm whose required
 *  members it holds. */
function armOf(
  arms: readonly string[],
  value: Readonly<Record<string, unknown>>
): HistoricalTreeShapeName | undefined {
  return arms.find((arm) => {
    const rule: HistoricalTreeShapeRule = HISTORICAL_TREE_SHAPES[arm as HistoricalTreeShapeName];
    return (
      "members" in rule &&
      Object.entries(rule.members).every(
        ([member, { class: kind }]) => kind !== "required" || value[member] !== undefined
      )
    );
  }) as HistoricalTreeShapeName | undefined;
}

/** Why a pointer that names no member the walk reached is no pointer the header may name. */
function unreached(pointer: string): string {
  if (!pointer.startsWith("/")) return `${pointer} is no JSON pointer to a member`;
  const tokens = pointer.slice(1).split("/");
  if (tokens.includes("*")) {
    return `${pointer} stands for many members; the header names each by its concrete pointer`;
  }
  if (/^(?:0|[1-9][0-9]*)$/.test(tokens.at(-1) ?? "")) {
    return `${pointer} names an element of a list, not a member of an object`;
  }
  return `${pointer} names no member the answer may leave out`;
}

/**
 * The problems of an answer's `Dispatch-As-Of-Absent` pointers, none where they are exactly the
 * members the answer leaves out because the version does not record them: each pointer names,
 * once, a member of an object the answer holds that it leaves out and that may be unknown there,
 * and every member the answer leaves out that is unknown there is named: one that may only be
 * unknown, and one the object around it shows applies (`classIn`), such as a requirement's
 * `checks`. A pointer that names a member the answer holds, an element of a list, a member that is
 * never unknown (a node's `id`, `history`, `cursor`, a member that does not apply where it stands),
 * a member below one the answer leaves out, or many members at once (`*`) is a problem.
 */
export function historicalTreeAbsentProblems(
  body: HistoricalIssueTreeRead,
  pointers: readonly string[]
): string[] {
  const problems: string[] = [];
  const named = new Set<string>();
  for (const pointer of pointers) {
    if (named.has(pointer)) problems.push(`${pointer} is named twice`);
    named.add(pointer);
  }
  const reached = new Set<string>();
  const visit = (
    value: unknown,
    shape: HistoricalTreeShapeName,
    path: string,
    place: HistoricalTreePlace
  ): void => {
    if (value === null || typeof value !== "object") return;
    const object = value as Readonly<Record<string, unknown>>;
    const rule: HistoricalTreeShapeRule = HISTORICAL_TREE_SHAPES[shape];
    if ("arms" in rule) {
      const arm = armOf(rule.arms, object);
      if (arm !== undefined) visit(object, arm, path, place);
      return;
    }
    for (const [member, memberRule] of Object.entries(rule.members)) {
      const pointer = `${path}/${member.replaceAll("~", "~0").replaceAll("/", "~1")}`;
      const held = object[member];
      if (held !== undefined) {
        if (named.has(pointer)) {
          reached.add(pointer);
          problems.push(`${pointer} names a member the answer holds`);
        }
        const inner = memberRule.shape as HistoricalTreeShapeName | undefined;
        if (inner === undefined) continue;
        const within = placeWithin(shape, member, object, place);
        if (memberRule.list === true && Array.isArray(held)) {
          held.forEach((element, index) => {
            visit(element, inner, `${pointer}/${index}`, within);
          });
        } else {
          visit(held, inner, pointer, within);
        }
        continue;
      }
      const kind = classIn(shape, member, memberRule, object, place);
      if (named.has(pointer)) {
        reached.add(pointer);
        if (kind !== "unknown" && kind !== "unknown_or_inapplicable") {
          problems.push(`${pointer} names a member that is never unknown here`);
        }
      } else if (kind === "unknown") {
        problems.push(`${pointer} is left out and not named`);
      }
    }
  };
  visit(body, "HistoricalIssueTreeRead", "", { view: body.view });
  for (const pointer of named) {
    if (!reached.has(pointer)) problems.push(unreached(pointer));
  }
  return problems;
}

/**
 * An answer at a version read whole: its body (`HistoricalIssueTreeReadSchema`) and the pointers
 * its `Dispatch-As-Of-Absent` header names (`parseAsOfAbsent`), held to each other by
 * `historicalTreeAbsentProblems`. A reader parses this, never the body alone: only the pointers
 * tell a member the version does not record from one that does not apply.
 */
export const HistoricalIssueTreeAnswerSchema = z
  .strictObject({
    body: HistoricalIssueTreeReadSchema,
    absent: z.array(z.string()).readonly(),
  })
  .superRefine(({ body, absent }, context) => {
    for (const message of historicalTreeAbsentProblems(body, absent)) {
      context.addIssue({ code: "custom", path: ["absent"], message });
    }
  })
  .readonly();

export type HistoricalIssueTreeAnswer = z.output<typeof HistoricalIssueTreeAnswerSchema>;
