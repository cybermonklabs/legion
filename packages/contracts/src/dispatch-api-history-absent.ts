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

/** One member of an object of the answer: its class, the shape of the object it holds, or of
 *  each element of the list it holds, and the reason the version's records may not give it, or
 *  the contract never carries it. */
export type HistoricalTreeMemberRule = {
  readonly class: HistoricalTreeMemberClass;
  readonly shape?: string;
  readonly list?: true;
  readonly reason?: string;
};

/** One object of the answer, by the name of the Go type that writes it: its members, or, for an
 *  object written as one of several forms, those forms. */
export type HistoricalTreeShapeRule =
  | { readonly members: Readonly<Record<string, HistoricalTreeMemberRule>> }
  | { readonly arms: readonly string[] };

/** Why a member may be unknown, each naming the record the version does not hold, and why an
 *  excluded member is never carried. */
const WHY = {
  viewOf:
    "No record pinned to the version, and no ancestry proved at its recording event, gives the issue's view.",
  roleDocuments:
    "No record of the issue's documents at the version's boundary gives this role's document, and today's kind and role are no record of it.",
  issueMembers: "No record of the issue's own members at the version is proved.",
  tuples:
    "Some applicable relation class has no complete history at the version's boundary, so no complete set of tuples is known.",
  remaining:
    "The answer's membership is incomplete, so no count of the nodes after the page is exact.",
  olderComments:
    "The answer's comments are incomplete and no older admitted comment remains, so no position names the end of the comments.",
  supertag: "No pinned or event record gives the type of a node that is no block of the version.",
  ownership: "No pinned record gives the issue the node belonged to at the version.",
  placement:
    "No record pins the node's placement at the version: stored nesting proves a block's place in its document alone.",
  author:
    "No record attributes the node to its authors at the version; the version's authors are the document version's, not each block's.",
  nodeValue:
    "No value of the node proved within the version's cut gives this member, and a block of the version is no proof of it.",
  madeAt:
    "No creation record linked to the node's identity is proved; the version's time is no block's creation.",
  postMarks: "No historical edit or deletion record of the post is proved at the version.",
  attributes:
    "The node's whole value map at the version is not recorded; its saved attributes stay in its text.",
  words: "No record of the node's whole words at the version is proved.",
  chain: "The node's parent chain at the version is not proved.",
  documentOrder: "The role document's identity or its block order at the version is not proved.",
  askWording:
    "No trustworthy record gives the ask's wording at the version: a restore with no event can change it.",
  askParts: "No writer recorded the ids of an ask's parts.",
  askAnswer: "No event proves the ask's answered state at the version.",
  ownWords: "The decision's own words at the version are not recorded.",
  decisionValue: "No saved attribute or qualified value gives this decision value at the version.",
  wordsChanged:
    "No run of saved versions of the same block proves the version its words last changed in.",
  settledAsks: "No recorded from_ask linkage proves the asks the decision settled.",
  links: "No original shaped event and version proves the decision's links or this member of one.",
  keep: "No Keep event proved within the version's cut gives the Keep, and today's Keep is no record of it.",
  keptAt: "A Keep event gives no kept_at: only the original kept_by record does.",
  review: "A Keep event holds no sum, and no recorded sum of the kept words is proved.",
  waitingChange:
    "The decision's comments, their parentage, their times or its last Keep at the version are not all proved.",
  checkWords:
    "No saved version history proves the check's words or the version they last changed in.",
  result:
    "No immutable result record, or no recording or retraction event within the version's cut, gives this member.",
  planOrder: "The global dependency closure, order or closed state at the version is not proved.",
  planValues: "The task's saved values at the version are not recorded.",
  coverage:
    "No common recorded cut proves the serving relations, the checks and their states across documents.",
  title:
    "No provenance-qualified event gives the session's stamped title; today's title is no record of it.",
  anchor:
    "No anchor record of the comment pinned to the version, or proved within its cut, gives the anchor.",
  anchorBlock:
    "An undated backfill wrote the anchor's block, so no record gives whether it named a block at the version.",
  orphaned: "An undated mutation of the anchor leaves its orphaned state at the version unknown.",
  occurrence:
    "No saved mark, and no unique match of the quote in a pinned block, gives which occurrence the anchor named.",
  container:
    "The ancestry or the id of the anchor's containing block at the version is not proved.",
  anchorNode:
    "No record gives the anchored node's state, or the anchor's segments, at the version; the live anchor pool is no record of it.",
  blockAnchor: "Only a later undated backfill gives the block the ask's anchor names.",
  linkedNode:
    "No original record, event or version gives this member of the linked node at the version.",
  pin: "No comparison of the pinned version with the version's cut is proved.",
  frames: "Only a run of the command bar carries frames, and no run is a decision's link target.",
  readerDocument:
    "The historical contract never carries a current read's reader-specific question-map document binding.",
} as const;

const R = { class: "required" } as const;
const N = { class: "inapplicable" } as const;

function U(reason: string) {
  return { class: "unknown", reason } as const;
}

function UN(reason: string) {
  return { class: "unknown_or_inapplicable", reason } as const;
}

function X(reason: string) {
  return { class: "excluded", reason } as const;
}

function of<const Rule extends HistoricalTreeMemberRule>(rule: Rule, shape: string) {
  return { ...rule, shape };
}

function listOf<const Rule extends HistoricalTreeMemberRule>(rule: Rule, shape: string) {
  return { ...rule, shape, list: true as const };
}

/**
 * Every member of every object of the answer, keyed by the Go type that writes the object, with
 * its class (`HISTORICAL_TREE_MEMBER_CLASSES`) and, for one that may be unknown or is excluded,
 * why: the one inventory of the answer. `bun run gen:go` writes it into the api package's tests
 * (`historicalTreeShapes`), which hold the Go types to it. Where an object shows whether a member
 * applies, `classIn` decides the member's class there.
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
      view_of: U(WHY.viewOf),
      documents: of(U(WHY.roleDocuments), "HistoricalTreeDocuments"),
      nodes: listOf(R, "HistoricalTreeNode"),
      tuples: listOf(U(WHY.tuples), "HistoricalTreeTuple"),
      cursor: R,
      remaining: UN(WHY.remaining),
      comments_before: U(WHY.olderComments),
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
  HistoricalTreeDocuments: {
    members: {
      spec: U(WHY.roleDocuments),
      verification: U(WHY.roleDocuments),
      plan: U(WHY.roleDocuments),
    },
  },
  HistoricalTreeTuple: {
    members: { kind: R, from: of(R, "HistoricalTreeEnd"), to: of(R, "HistoricalTreeEnd") },
  },
  HistoricalTreeEnd: { members: { kind: R, id: R } },
  HistoricalTreeNode: {
    members: {
      kind: R,
      id: R,
      block_id: N,
      supertag: U(WHY.supertag),
      issue: UN(WHY.ownership),
      read_only: N,
      role: R,
      parent: of(U(WHY.placement), "HistoricalTreeParent"),
      rank: U(WHY.placement),
      placement_seq: U(WHY.placement),
      author: listOf(U(WHY.author), "Actor"),
      state: U(WHY.nodeValue),
      visibility: U(WHY.nodeValue),
      made_at: U(WHY.madeAt),
      edited_at: UN(WHY.postMarks),
      deleted_at: UN(WHY.postMarks),
      deleted_by: of(UN(WHY.postMarks), "Actor"),
      attributes: U(WHY.attributes),
      text: U(WHY.words),
      text_tree: UN(WHY.words),
      no_conversation: UN(WHY.chain),
      document: of(UN(WHY.documentOrder), "HistoricalTreeDocument"),
      ask: of(UN(WHY.askWording), "HistoricalTreeAsk"),
      decision: of(UN(WHY.ownWords), "HistoricalTreeDecision"),
      result: of(UN(WHY.result), "HistoricalTreeResult"),
      check: of(UN(WHY.checkWords), "HistoricalTreeCheck"),
      plan: of(UN(WHY.planOrder), "HistoricalTreePlan"),
      checks: UN(WHY.coverage),
      title: UN(WHY.title),
      anchor: of(UN(WHY.anchor), "HistoricalTreeAnchor"),
      block_anchor: of(UN(WHY.blockAnchor), "HistoricalTreeBlockAnchor"),
      converted: UN(WHY.issueMembers),
      tree: UN(WHY.issueMembers),
      view_of: UN(WHY.viewOf),
      documents: of(UN(WHY.roleDocuments), "HistoricalTreeDocuments"),
    },
  },
  HistoricalTreeParent: {
    members: {
      kind: R,
      id: R,
      supertag: U(WHY.supertag),
      first_line: U(WHY.words),
      issue: UN(WHY.ownership),
    },
  },
  HistoricalTreeDocument: {
    members: {
      artifact_id: R,
      slug: R,
      position: U(WHY.documentOrder),
    },
  },
  HistoricalTreeAsk: {
    members: {
      options: listOf(U(WHY.askWording), "AskOption"),
      urgency: U(WHY.askWording),
      multiple: U(WHY.askWording),
      answer: U(WHY.askAnswer),
      answer_tree: UN(WHY.askAnswer),
      selected: U(WHY.askAnswer),
      answered_by: U(WHY.askAnswer),
      answered_at: U(WHY.askAnswer),
    },
  },
  AskOption: {
    members: {
      id: U(WHY.askParts),
      label: U(WHY.askWording),
      description: UN(WHY.askWording),
    },
  },
  HistoricalTreeDecision: {
    members: {
      block_id: R,
      heading: R,
      ref: R,
      text: U(WHY.ownWords),
      text_tree: UN(WHY.ownWords),
      text_sha256: U(WHY.ownWords),
      kind: R,
      unsure: U(WHY.decisionValue),
      replaced: U(WHY.decisionValue),
      asks: U(WHY.settledAsks),
      links: listOf(U(WHY.links), "DecisionLink"),
      changed_version: U(WHY.wordsChanged),
      changed_at: U(WHY.wordsChanged),
      kept: of(U(WHY.keep), "DecisionKeep"),
      waiting_review: U(WHY.review),
      uncertainty: U(WHY.decisionValue),
      uncertainty_reason: U(WHY.decisionValue),
      waiting_change: of(U(WHY.waitingChange), "HistoricalTreeWaitingChange"),
      question_document: X(WHY.readerDocument),
    },
  },
  DecisionLink: {
    members: {
      from_block: U(WHY.links),
      to: of(R, "GraphNode"),
      created_version: U(WHY.links),
      created_at: U(WHY.links),
      stale: U(WHY.links),
      changed_since_tie: U(WHY.links),
      event: UN(WHY.links),
      text_changed_event: UN(WHY.links),
      text_changed_at: UN(WHY.links),
    },
  },
  GraphNode: {
    members: {
      kind: R,
      id: R,
      block_id: UN(WHY.linkedNode),
      issue_key: UN(WHY.linkedNode),
      project: UN(WHY.linkedNode),
      ref: UN(WHY.linkedNode),
      document: UN(WHY.linkedNode),
      changed_version: UN(WHY.linkedNode),
      made_by: listOf(U(WHY.linkedNode), "Actor"),
      made_at: U(WHY.linkedNode),
      changed_by: listOf(U(WHY.linkedNode), "Actor"),
      changed_at: U(WHY.linkedNode),
      edited_at: UN(WHY.linkedNode),
      deleted_at: UN(WHY.linkedNode),
      deleted_by: of(UN(WHY.linkedNode), "Actor"),
      parent: of(U(WHY.linkedNode), "NodeParent"),
      parent_version: U(WHY.linkedNode),
      state: U(WHY.linkedNode),
      visibility: U(WHY.linkedNode),
      text: UN(WHY.linkedNode),
      pin: of(UN(WHY.pin), "BlockPin"),
      frames: X(WHY.frames),
      question_document: X(WHY.readerDocument),
    },
  },
  NodeParent: { members: { kind: R, id: R, ref: N, question_document: X(WHY.readerDocument) } },
  BlockPin: {
    members: {
      version: R,
      ref: R,
      text: U(WHY.linkedNode),
      state: U(WHY.pin),
      removed_version: UN(WHY.pin),
    },
  },
  DecisionKeep: {
    members: {
      artifact_id: R,
      block_id: R,
      changed_version: R,
      kept_by: R,
      kept_at: U(WHY.keptAt),
    },
  },
  HistoricalTreeWaitingChange: { members: { comment_id: R, created_at: R } },
  HistoricalTreeResult: {
    members: {
      verdict: U(WHY.result),
      retracted: of(UN(WHY.result), "CheckResultRetracted"),
      check_version: U(WHY.result),
      check_sha256: U(WHY.result),
    },
  },
  CheckResultRetracted: { members: { reason: R, actor: of(R, "Actor"), created_at: R } },
  HistoricalTreeCheck: {
    members: {
      text_sha256: U(WHY.checkWords),
      changed_version: U(WHY.checkWords),
    },
  },
  HistoricalTreePlan: {
    members: {
      position: U(WHY.planOrder),
      needs: listOf(U(WHY.planOrder), "HistoricalTreeNeed"),
      size: UN(WHY.planValues),
      skills: U(WHY.planValues),
      docs: U(WHY.planValues),
      cycle: U(WHY.planOrder),
      start: of(UN(WHY.planOrder), "HistoricalTreePlan"),
      done: of(UN(WHY.planOrder), "HistoricalTreePlan"),
    },
  },
  HistoricalTreeNeed: { members: { kind: R, id: R, half: UN(WHY.planOrder) } },
  HistoricalTreeAnchor: { arms: ["HistoricalTreeDocumentAnchor", "HistoricalTreeNodeAnchor"] },
  HistoricalTreeDocumentAnchor: {
    members: {
      artifact_id: R,
      block_id: U(WHY.anchorBlock),
      mark_id: R,
      version: R,
      quote: R,
      orphaned: U(WHY.orphaned),
      occurrence: UN(WHY.occurrence),
      container_node_id: UN(WHY.container),
    },
  },
  HistoricalTreeNodeAnchor: {
    members: {
      node: of(R, "HistoricalTreeAnchorNode"),
      quote: R,
      occurrence: U(WHY.anchorNode),
      orphaned: U(WHY.anchorNode),
      segments: listOf(UN(WHY.anchorNode), "HistoricalTreeSegment"),
    },
  },
  HistoricalTreeAnchorNode: {
    members: {
      kind: R,
      id: R,
      state: U(WHY.anchorNode),
    },
  },
  HistoricalTreeSegment: { members: { block: R, from: R, to: R } },
  HistoricalTreeBlockAnchor: { members: { artifact_id: R, block_id: R } },
  // An actor is copied as it was recorded: each optional member it lacks stays left out, and none
  // is ever unknown on its own; an actor no record gives is the unknown member holding it.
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
    members: {
      session: N,
      session_proven: N,
      token_id: N,
      token_name: N,
      scopes: N,
      agent: N,
      run: N,
    },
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

/** The class a member takes in its object where the object, or the answer around it, decides
 *  whether the member applies (`inapplicable` where it does not), and undefined elsewhere, where
 *  the member keeps its own class. */
function classIn(
  shape: HistoricalTreeShapeName,
  member: string,
  rule: HistoricalTreeMemberRule,
  object: Readonly<Record<string, unknown>>,
  place: HistoricalTreePlace
): HistoricalTreeMemberClass | undefined {
  switch (shape) {
    case "HistoricalIssueTreeRead":
      if (member === "remaining") return object["cursor"] === null ? "inapplicable" : "unknown";
      break;
    case "HistoricalTreeNode":
      return nodeClass(member, rule, object, place.view);
    case "HistoricalTreePlan":
      // An issue's plan has two halves, and a half has none of its own.
      if (member !== "start" && member !== "done") break;
      return place.half !== true && place.node?.["kind"] === "issue" ? "unknown" : "inapplicable";
    case "HistoricalTreeNeed":
      if (member === "half") return object["kind"] === "issue" ? "unknown" : "inapplicable";
      break;
    case "GraphNode":
      if (BLOCK_MEMBERS.includes(member)) {
        if (object["kind"] === "block") return "unknown";
        if (member === "block_id" && object["kind"] === "lens_block") return "unknown";
        return "inapplicable";
      }
      if (POST_MARKS.includes(member) && !POST_KINDS.includes(object["kind"])) {
        return "inapplicable";
      }
      break;
    case "BlockPin":
      if (member !== "removed_version" || typeof object["state"] !== "string") break;
      return object["state"] === "removed" ? "unknown" : "inapplicable";
    case "HistoricalTreeAsk":
      if (member === "answer_tree" && object["answer"] === null) return "inapplicable";
      break;
    case "HistoricalTreeDocumentAnchor":
      if (typeof object["orphaned"] !== "boolean") break;
      if (member === "occurrence") return object["orphaned"] ? "inapplicable" : "unknown";
      if (member === "container_node_id") return object["orphaned"] ? "unknown" : "inapplicable";
      break;
  }
  return undefined;
}

/** The class of a node's member where what the node is decides it: a block by its type of typed
 *  block (its supertag), so an ask block is an ask, and any other node by its kind; undefined
 *  where what the node is does not decide it. */
function nodeClass(
  member: string,
  rule: HistoricalTreeMemberRule,
  node: Readonly<Record<string, unknown>>,
  view: string
): HistoricalTreeMemberClass | undefined {
  if ((HISTORICAL_TREE_ISSUE_MEMBERS as readonly string[]).includes(member)) {
    return node["kind"] === "issue" ? "unknown" : "inapplicable";
  }
  if (POST_MARKS.includes(member)) {
    return POST_KINDS.includes(node["kind"]) ? rule.class : "inapplicable";
  }
  const type = node["kind"] === "block" ? node["supertag"] : node["kind"];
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
      if (type === "ask") return askDecision(node["ask"], rule);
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
    case "block_id":
      // A block always names its block id apart from its node id, and no other node holds one.
      return node["kind"] === "block" ? "required" : "inapplicable";
    case "document":
      return node["kind"] === "block" ? rule.class : "inapplicable";
  }
  return undefined;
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
 * The problems of an answer's `Dispatch-As-Of-Absent` pointers and of the members its body holds,
 * none where each member keeps its class where it stands (`classIn`): each pointer names, once, a
 * member the body leaves out that may be unknown there, every member the body leaves out that is
 * unknown there is named, and no member the body holds is one that does not apply there. A pointer
 * to a member the body holds, to an element of a list, to a member below one the body leaves out,
 * or to many members at once (`*`) is a problem too.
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
      const decided = classIn(shape, member, memberRule, object, place);
      const kind = decided ?? memberRule.class;
      if (held !== undefined) {
        if (named.has(pointer)) {
          reached.add(pointer);
          problems.push(`${pointer} names a member the answer holds`);
        }
        if (decided === "inapplicable") {
          problems.push(`${pointer} is held where it does not apply`);
          continue;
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
