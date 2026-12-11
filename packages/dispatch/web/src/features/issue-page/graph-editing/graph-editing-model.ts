/**
 * Graph's structural edits (R20): the node menu's entries, and the four structural acts - a new
 * node, a retype, a move and a delete - as pure state over the answers of the structural
 * transport the host supplies (INFRA-8072's node operations, R20.43). `useGraphEditing` runs the
 * writes these states ask for; `GraphNodeMenu`, `GraphEditStatus`, `GraphDraftNode` and
 * `GraphDeleteDialog` draw them.
 *
 * - The menu (R20.1-R20.12): on a node-mode owner nine entries in R20.3's order; on a
 *   document-mode owner Lens alone (D5). A grey entry keeps its place and its reason and writes
 *   nothing, and no entry is grey for who wrote the node.
 * - A new node (R20.13-R20.18, `graph-create/*`): a draft prose block opens at its place and
 *   stores nothing before its first character; that character sends one create with its
 *   placement, the reader as author; a refusal keeps the words and says why.
 * - A retype (R20.19-R20.22): only on a prose block of one paragraph, to a criterion, statement,
 *   check or plan task, with the attribute that keeps the node where it stands.
 * - Moves (R20.23-R20.27, `graph-move/*`): one write each with the placement version read at the
 *   press, one at a time per node; a refusal drops every queued move and counts them.
 * - A delete (R20.28-R20.32, `graph-menu/open-and-count`, `graph-delete/*`): one dry run as the
 *   menu opens on an admitted node; the confirm names its count and sends it as `expected_count`
 *   with the placement version the dry run answered; a moved count reopens the confirm.
 * - Refusals (R20.36-R20.39): one line per code, "not made" with the code and a retry for any
 *   other answer; a 412 reads again, and a gone node leaves Graph.
 */

import { type GraphRow, graphKind } from "../graph-view/graph-model";
import type { NodeSaveAnswer, NodeText, OwnerMode } from "../node-editor/node-editor-state";
import { graphMenuAdmission, lensEligibility, type OutlineKind } from "../outline/node-kind-tables";
import type { OutlineNode, OutlineSource } from "../outline/outline-source";

/** The node menu's entries, in R20.3's order. */
export type GraphMenuEntryId =
  | "new-below"
  | "new-under"
  | "retype"
  | "indent"
  | "outdent"
  | "move-up"
  | "move-down"
  | "delete"
  | "lens";

/** A move of one node among the rows: Tab, Shift+Tab, Alt+Shift+↑ and Alt+Shift+↓ (R20.23). */
export type MoveDirection = "indent" | "outdent" | "up" | "down";

/** The four kinds Retype offers, by their storage kinds (R20.20). */
export type RetypeKind = "criterion" | "requirement" | "check" | "plan_task";

/** The page's words for Graph's structural edits. */
export const GRAPH_EDIT_WORDS = Object.freeze({
  /** The control on a row that opens its node menu (R20.1). */
  menu: "Node menu",
  entries: Object.freeze({
    "new-below": "New node below",
    "new-under": "New node under",
    retype: "Retype",
    indent: "Indent",
    outdent: "Outdent",
    "move-up": "Move up",
    "move-down": "Move down",
    delete: "Delete",
    lens: "Lens",
  } as const satisfies Readonly<Record<GraphMenuEntryId, string>>),
  /** Why an entry is grey (R20.7, R20.8, R20.12, R20.21). */
  reasons: Object.freeze({
    otherIssue: "edited on its own issue",
    closed: "closed",
    secondServes: "moves from its own row",
    kind: "not on this kind of node",
    unavailable: "not available here yet",
    noLens: "takes no lens",
    retypeShape: "only on a prose block of one paragraph",
    criterionAbove: "needs a question, comment or message above",
    statementAncestor: "not on an ancestor's spec",
  }),
  retype: Object.freeze({
    criterion: "Criterion",
    requirement: "Statement",
    check: "Check",
    plan_task: "Plan task",
  } as const satisfies Readonly<Record<RetypeKind, string>>),
  /** What a key at a grey edge says on the row, and writes nothing (R20.24). */
  edges: Object.freeze({
    indent: "Cannot indent: no node above it to go under.",
    outdent: "Cannot outdent: it is at the top.",
    up: "Cannot move up: it is first.",
    down: "Cannot move down: it is last.",
  } as const satisfies Readonly<Record<MoveDirection, string>>),
  /** One line for each code of the structural operations, in the page's own words (R20.36). */
  refusals: Object.freeze({
    moved: "Moved since this page read it.",
    gone: "This node is gone.",
    holdsResult: "A node that holds a result is never deleted.",
    containerNamed: "This would leave its container empty:",
    container: "This would leave its container empty.",
    countMoved: "The count changed since it was read.",
  }),
  counting: "counting…",
  countFailed: "could not count",
  retry: "Retry",
  moving: "Moving…",
  retyping: "Retyping…",
  deleting: "Deleting…",
  cancel: "Cancel",
  confirm: "Delete",
  /** What the confirm says stays where the server keeps it (R20.34). */
  stays: "Its comments, messages and child issues stay.",
  /** A reference to a node the server holds gone (R20.35). */
  deleted: "Deleted",
});

/** "1 node", "3 nodes": a delete's count (R20.29, R20.30). */
export function nodesWord(count: number): string {
  return count === 1 ? "1 node" : `${count} nodes`;
}

/** The moves still waiting behind the one that is out (R20.27). */
export function queuedWord(count: number): string {
  return `${count} more queued.`;
}

/** The moves a refusal dropped from the queue (R20.27). */
export function droppedWord(count: number): string {
  return `${count} queued ${count === 1 ? "move" : "moves"} dropped.`;
}

/** Any answer that is no code of the operation's own: "not made", with its code (R20.36). */
export function notMadeWord(code: string | undefined): string {
  return code === undefined ? "Not made." : `Not made: ${code}.`;
}

/** What the confirm says it deletes (R20.30). */
export function deleteBody(count: number): string {
  return `This deletes ${nodesWord(count)}: this node and everything under it.`;
}

/** The confirm's title, which names the count. */
export function deleteTitle(count: number): string {
  return `${GRAPH_EDIT_WORDS.confirm} ${nodesWord(count)}?`;
}

/** The version of a node's placement a read answered (`placement_seq`), which a structural
 *  write carries as its precondition (`If-Match`, or the operation's own field; R20.25). */
export type PlacementVersion = number | string;

/** The placement version the read holds for `node`, where it holds one. */
export function placementVersionOf(node: OutlineNode): PlacementVersion | undefined {
  const value = node.placement_seq;
  return typeof value === "number" || typeof value === "string" ? value : undefined;
}

/** Where the node stands among its stored siblings, which the acts read (R20.12). */
export interface StoredPosition {
  /** The node's stored parent, or null for none. */
  readonly parentId: string | null;
  /** Whether no drawn node stands above it: its parent is the issue, or no row. */
  readonly top: boolean;
  /** The stored sibling right before it, which an indent puts it under. */
  readonly previousId: string | undefined;
  /** The stored sibling right after it. */
  readonly nextId: string | undefined;
}

/** What Retype reads of the node's place (R20.20, R20.21). */
export interface RetypePlace {
  readonly parentId: string | null;
  readonly parentKind: OutlineKind | undefined;
  /** Whether a question, comment or message stands anywhere above the node. */
  readonly underThread: boolean;
  /** Whether a node of another issue stands above it: a child's view of an ancestor's spec. */
  readonly underAncestor: boolean;
}

/** Everything the menu, the keys and the acts read of one drawn row. */
export interface GraphNodeFacts {
  readonly nodeId: string;
  readonly kind: OutlineKind;
  readonly ownerMode: OwnerMode;
  /** The node belongs to another issue (R20.7). */
  readonly otherIssue: boolean;
  /** The issue is done (R20.7). */
  readonly closed: boolean;
  /** Whether the host holds a structural transport (R20.43). */
  readonly transportReady: boolean;
  /** The row is a placement under a node it serves, not its own row (R20.12). */
  readonly secondServes: boolean;
  /** The node is a prose block of one paragraph (R20.19). */
  readonly oneParagraphProse: boolean;
  /** The placement version the node was read at, if the read holds one. */
  readonly placement: PlacementVersion | undefined;
  readonly position: StoredPosition;
  readonly retype: RetypePlace;
}

/** What the page knows of the owner and the issue, the same for every row. */
export interface GraphEditContext {
  readonly issueKey: string;
  readonly ownerMode: OwnerMode;
  readonly closed: boolean;
  readonly transportReady: boolean;
}

/** A question, a comment or a message: the kinds New node under also takes, and a criterion's
 *  `parent` (R20.9, R20.20). */
function isThreadKind(kind: OutlineKind | undefined): boolean {
  return kind === "ask" || kind === "comment" || kind === "message";
}

/** The nodes up the read's stored parent chain from `parentId`, nearest first. */
function storedAncestors(source: OutlineSource, parentId: string | null): readonly OutlineNode[] {
  const chain: OutlineNode[] = [];
  const seen = new Set<string>();
  let id = parentId;
  while (id !== null && !seen.has(id)) {
    seen.add(id);
    const held = source.nodes.get(id);
    if (held === undefined) break;
    chain.push(held);
    id = held.parent?.id ?? null;
  }
  return chain;
}

/** The ids of the nodes stored under `parentId`, in the read's order: their own placements, not
 *  a check's under a statement it serves. */
function storedSiblings(source: OutlineSource, parentId: string | null): readonly string[] {
  const ids: string[] = [];
  for (const placement of source.childrenByParent.get(parentId) ?? []) {
    const own = (placement.node.parent?.id ?? null) === parentId;
    if (own && !ids.includes(placement.nodeId)) ids.push(placement.nodeId);
  }
  return ids;
}

/** A serves placement and the rows below it cannot move from that duplicate branch. Graph
 *  constructs placement paths from the source's JSON keys, joined with `>`; compare whole
 *  path entries, never an index among the drawn rows. */
function servesRow(source: OutlineSource, row: Pick<GraphRow, "placementKey">): boolean {
  for (const placement of source.placements) {
    if (placement.parentId === (placement.node.parent?.id ?? null)) continue;
    const key = placement.placementKey;
    const path = row.placementKey;
    if (
      path === key ||
      path.startsWith(`${key}>`) ||
      path.includes(`>${key}>`) ||
      path.endsWith(`>${key}`)
    ) {
      return true;
    }
  }
  return false;
}

/** Whether `node` is a prose block of one paragraph: a block of no kind the tables name, with
 *  words and no blank line between them (R20.19). */
export function isOneParagraphProse(
  node: Pick<OutlineNode, "kind" | "supertag" | "text">
): boolean {
  if (node.kind !== "block" || graphKind(node) !== "block") return false;
  const text = node.text.trim();
  return text !== "" && !/\n\s*\n/.test(text);
}

/** The facts of one drawn row, from the read's stored parent and siblings (R20.12). */
export function graphNodeFacts(
  row: Pick<GraphRow, "kind" | "node" | "nodeId" | "placementKey">,
  source: OutlineSource,
  context: GraphEditContext
): GraphNodeFacts {
  const { node } = row;
  const parentId = node.parent?.id ?? null;
  const siblings = storedSiblings(source, parentId);
  const at = siblings.indexOf(node.id);
  const parent = parentId === null ? undefined : source.nodes.get(parentId);
  let underAncestor = false;
  let underThread = false;
  for (const above of storedAncestors(source, parentId)) {
    if (isThreadKind(graphKind(above))) underThread = true;
    const drawn = !source.noRowNodes.has(above.id);
    if (drawn && above.issue !== undefined && above.issue !== context.issueKey) {
      underAncestor = true;
    }
  }
  return {
    closed: context.closed,
    kind: row.kind,
    nodeId: row.nodeId,
    oneParagraphProse: isOneParagraphProse(node),
    otherIssue: node.issue !== undefined && node.issue !== context.issueKey,
    ownerMode: context.ownerMode,
    placement: placementVersionOf(node),
    position: {
      nextId: at === -1 ? undefined : siblings[at + 1],
      parentId,
      previousId: at > 0 ? siblings[at - 1] : undefined,
      top: parent === undefined || source.noRowNodes.has(parent.id),
    },
    retype: {
      parentId,
      parentKind: parent === undefined ? undefined : graphKind(parent),
      underAncestor,
      underThread,
    },
    secondServes: servesRow(source, row),
    transportReady: context.transportReady,
  };
}

/** One entry of the node menu as drawn. */
export interface GraphMenuEntry {
  readonly id: GraphMenuEntryId;
  readonly label: string;
  /** Whether a pick acts. A grey entry keeps its place, the arrows reach it, and it writes
   *  nothing (R20.8, R20.10). */
  readonly enabled: boolean;
  /** Why it is grey, drawn after its label. */
  readonly reason: string | undefined;
  /** What it names after its label while it acts: Delete's count. */
  readonly detail: string | undefined;
  /** Whether a pick or → opens a submenu: Retype and Lens. */
  readonly submenu: boolean;
}

function menuEntry(
  id: GraphMenuEntryId,
  reason: string | undefined,
  detail?: string
): GraphMenuEntry {
  return {
    detail,
    enabled: reason === undefined,
    id,
    label: GRAPH_EDIT_WORDS.entries[id],
    reason,
    submenu: id === "retype" || id === "lens",
  };
}

function deleteEntry(acts: string | undefined, remove: DeleteState | undefined): GraphMenuEntry {
  if (acts !== undefined) return menuEntry("delete", acts);
  if (remove === undefined) return menuEntry("delete", GRAPH_EDIT_WORDS.counting);
  switch (remove.phase) {
    case "counting":
      return menuEntry("delete", GRAPH_EDIT_WORDS.counting);
    case "counted":
      return menuEntry("delete", undefined, nodesWord(remove.count));
    case "count-refused":
      return menuEntry("delete", remove.refusal.sentence);
    case "count-failed": {
      const { sentence, detail } = remove.refusal;
      const reason = `${GRAPH_EDIT_WORDS.countFailed}: ${sentence}`;
      return menuEntry("delete", detail === undefined ? reason : `${reason} ${detail}`);
    }
    case "confirming":
    case "deleting":
      return { ...menuEntry("delete", undefined, nodesWord(remove.count)), enabled: false };
  }
}

/**
 * The node menu of one row. On a document-mode owner it holds Lens alone and no structural entry
 * (D5, R20.4). On a node-mode owner it holds R20.3's nine entries in order, where the kind admits
 * a menu at all: the structural acts on this issue's criterion, statement, check, plan task or
 * prose block, New node under also on its questions, comments and messages, and every other
 * entry grey with its reason (R20.6-R20.12). Without a structural transport every structural
 * entry stays grey, so nothing is written through a document. `remove` is the node's delete,
 * which Delete names: counting, its count, or grey with the refusal (R20.29, R20.39).
 */
export function buildGraphNodeMenu(
  facts: GraphNodeFacts,
  remove: DeleteState | undefined
): readonly GraphMenuEntry[] {
  const { reasons } = GRAPH_EDIT_WORDS;
  const lensTaken = lensEligibility[facts.kind];
  const lens = menuEntry("lens", lensTaken ? undefined : reasons.noLens);
  if (facts.ownerMode !== "node") return lensTaken ? [lens] : [];
  const admission = graphMenuAdmission[facts.kind];
  if (admission === "none") return [];
  let held: string | undefined;
  if (facts.otherIssue) held = reasons.otherIssue;
  else if (facts.closed) held = reasons.closed;
  const ready = facts.transportReady ? undefined : reasons.unavailable;
  const structural = admission === "structural";
  const acts = held ?? (structural ? undefined : reasons.kind) ?? ready;
  const takesUnder = structural || admission === "new-under";
  const under = held ?? (takesUnder ? undefined : reasons.kind) ?? ready;
  const unplaced = facts.placement === undefined ? reasons.unavailable : undefined;
  const moves = acts ?? (facts.secondServes ? reasons.secondServes : undefined) ?? unplaced;
  let retype = menuEntry("retype", acts);
  if (acts === undefined && !facts.oneParagraphProse) {
    retype = menuEntry("retype", reasons.retypeShape);
  }
  return [
    menuEntry("new-below", acts),
    menuEntry("new-under", under),
    retype,
    menuEntry("indent", moves),
    menuEntry("outdent", moves),
    menuEntry("move-up", moves),
    menuEntry("move-down", moves),
    deleteEntry(acts, remove),
    lens,
  ];
}

/** Whether the entry `id` of the node's menu takes a pick now. */
export function entryEnabled(facts: GraphNodeFacts, id: GraphMenuEntryId): boolean {
  return buildGraphNodeMenu(facts, undefined).some((entry) => entry.id === id && entry.enabled);
}

/** Whether opening the menu on the node sends the delete's one dry run (R20.28, R20.42): a
 *  structural node of this issue on a node-mode owner, with a structural transport. */
export function deleteAdmitted(facts: GraphNodeFacts): boolean {
  return (
    facts.ownerMode === "node" &&
    graphMenuAdmission[facts.kind] === "structural" &&
    !facts.otherIssue &&
    !facts.closed &&
    facts.transportReady
  );
}

/** Whether the row takes the move keys at all: a node-mode owner's structural kind. Elsewhere,
 *  as in Conversation and the filters, Tab keeps its ordinary meaning (R20.23). */
export function movesTakeKeys(facts: GraphNodeFacts): boolean {
  return facts.ownerMode === "node" && graphMenuAdmission[facts.kind] === "structural";
}

/** The menu entry of each move. */
export const MOVE_ENTRIES = Object.freeze({
  indent: "indent",
  outdent: "outdent",
  up: "move-up",
  down: "move-down",
} as const satisfies Readonly<Record<MoveDirection, GraphMenuEntryId>>);

/** The move an entry picks, if it picks one. */
export function moveOfEntry(id: GraphMenuEntryId): MoveDirection | undefined {
  switch (id) {
    case "indent":
      return "indent";
    case "outdent":
      return "outdent";
    case "move-up":
      return "up";
    case "move-down":
      return "down";
    default:
      return undefined;
  }
}

/** The keys of a key press that name a move. */
export type MoveKeyPress = Pick<
  KeyboardEvent,
  "altKey" | "ctrlKey" | "key" | "metaKey" | "shiftKey"
>;

/** The move a key asks for in Graph: Tab, Shift+Tab, Alt+Shift+↑ and Alt+Shift+↓ (R20.23). */
export function graphMoveKey(event: MoveKeyPress): MoveDirection | undefined {
  if (event.ctrlKey || event.metaKey) return undefined;
  if (event.key === "Tab" && !event.altKey) return event.shiftKey ? "outdent" : "indent";
  if (!event.altKey || !event.shiftKey) return undefined;
  if (event.key === "ArrowUp") return "up";
  if (event.key === "ArrowDown") return "down";
  return undefined;
}

/** What a move at a grey edge says; undefined where the move can be made (R20.24). */
export function moveEdge(position: StoredPosition, direction: MoveDirection): string | undefined {
  const { edges } = GRAPH_EDIT_WORDS;
  switch (direction) {
    case "indent":
      return position.previousId === undefined ? edges.indent : undefined;
    case "outdent":
      return position.top ? edges.outdent : undefined;
    case "up":
      return position.previousId === undefined ? edges.up : undefined;
    case "down":
      return position.nextId === undefined ? edges.down : undefined;
  }
}

/**
 * What the row says for a move key that writes nothing: the grey entry's reason, or the edge it
 * stands at while no move of the node is out (R20.10, R20.24). Undefined where the move goes. A
 * move pressed behind one that is out is queued without an edge read, since the drawn place is
 * the one before the moves; the server answers it.
 */
export function movePressLine(
  facts: GraphNodeFacts,
  direction: MoveDirection,
  queue: MoveQueue
): string | undefined {
  const id = MOVE_ENTRIES[direction];
  const entry = buildGraphNodeMenu(facts, undefined).find((one) => one.id === id);
  if (entry === undefined) return GRAPH_EDIT_WORDS.reasons.kind;
  if (!entry.enabled) {
    return `${entry.label}: ${entry.reason ?? ""}`;
  }
  return queue.out === undefined ? moveEdge(facts.position, direction) : undefined;
}

/** The attribute that keeps a retyped node where it stands (R20.20). */
export interface RetypeAttribute {
  readonly name: "parent" | "serves";
  readonly value: string;
}

/** One kind of the Retype submenu. */
export interface RetypeOption {
  readonly kind: RetypeKind;
  readonly label: string;
  readonly attribute: RetypeAttribute | undefined;
  readonly enabled: boolean;
  readonly reason: string | undefined;
}

const RETYPE_KINDS: readonly RetypeKind[] = ["criterion", "requirement", "check", "plan_task"];

/** The attribute that keeps a node of this place where it stands: `parent` under a question, a
 *  comment or a message, `serves` under a criterion or a statement (R20.20). */
function keepingAttribute(place: RetypePlace): RetypeAttribute | undefined {
  const { parentId, parentKind } = place;
  if (parentId === null) return undefined;
  if (isThreadKind(parentKind)) return { name: "parent", value: parentId };
  if (parentKind === "criterion" || parentKind === "requirement") {
    return { name: "serves", value: parentId };
  }
  return undefined;
}

/** Why a kind of the Retype submenu is grey at this place, if it is (R20.21). */
function retypeReason(kind: RetypeKind, place: RetypePlace): string | undefined {
  if (kind === "criterion" && !place.underThread) return GRAPH_EDIT_WORDS.reasons.criterionAbove;
  if (kind === "requirement" && place.underAncestor) {
    return GRAPH_EDIT_WORDS.reasons.statementAncestor;
  }
  return undefined;
}

/**
 * The Retype submenu: criterion, statement, check and plan task, each with the attribute that
 * keeps the node in its place. Criterion is grey where no question, comment or message stands
 * above, and statement on a child's view of an ancestor's spec (R20.20, R20.21).
 */
export function retypeOptions(facts: GraphNodeFacts): readonly RetypeOption[] {
  const attribute = keepingAttribute(facts.retype);
  return RETYPE_KINDS.map((kind) => {
    const reason = retypeReason(kind, facts.retype);
    return {
      attribute,
      enabled: reason === undefined,
      kind,
      label: GRAPH_EDIT_WORDS.retype[kind],
      reason,
    };
  });
}

/** The container a delete would leave empty, its words and address only where the reader may
 *  see it (R20.37). */
export interface ContainerLink {
  readonly words: string;
  readonly href: string;
}

/** Hidden containers carry no words or address. Only an explicitly visible reference links. */
export type ContainerReference =
  | (ContainerLink & { readonly visible: true })
  | { readonly visible: false };

/** A structural operation's refusal as the transport answers it. */
export interface StructuralRefusalAnswer {
  readonly kind: "refused";
  readonly status: number;
  readonly code?: string;
  /** The server's own sentence. */
  readonly error?: string;
  /** `DELETE_COUNT_MOVED`: how many nodes the delete removes now. */
  readonly count?: number;
  /** `DELETE_COUNT_MOVED`: the placement version that count was read at. */
  readonly placement_seq?: PlacementVersion;
  /** `CONTAINER_WOULD_EMPTY`: the container, where the reader may see it. */
  readonly container?: ContainerReference;
}

/** No answer at all: the write did not reach the server, or its answer did not come back. */
export interface NoAnswer {
  readonly kind: "failed";
  readonly reason: string;
}

/** A create and its placement, one act (R20.18). */
export interface CreateWrite {
  readonly text: string;
  readonly parentId: string | null;
  /** The sibling it goes right after; null for first among the parent's children (R20.16). */
  readonly afterId: string | null;
  /** The reader, whom the server records as the new node's author (R20.15). */
  readonly author: string | undefined;
}

export type CreateAnswer =
  | { readonly kind: "created"; readonly nodeId: string; readonly revision: string }
  | StructuralRefusalAnswer;

/** One move, with the placement version the node was read at (R20.25, R20.26). */
export interface MoveWrite {
  readonly nodeId: string;
  readonly direction: MoveDirection;
  readonly placement_seq: PlacementVersion;
  /** The node an indent puts it under, where the page knew it at the press: unfolded once the
   *  move is taken (R20.25). */
  readonly under: string | undefined;
}

export type MoveAnswer =
  | {
      readonly kind: "moved";
      readonly placement_seq: PlacementVersion;
      /** Supply the accepted new parent for queued indents, whose destination was not known
       *  when the key was pressed, so the host unfolds that parent (R20.25). */
      readonly parentId?: string | null;
    }
  | StructuralRefusalAnswer;

export interface RetypeWrite {
  readonly nodeId: string;
  readonly kind: RetypeKind;
  readonly attribute: RetypeAttribute | undefined;
}

export type RetypeAnswer = { readonly kind: "retyped" } | StructuralRefusalAnswer;

export type DryRunAnswer =
  | { readonly kind: "counted"; readonly count: number; readonly placement_seq: PlacementVersion }
  | StructuralRefusalAnswer;

/** A delete under its count and its placement precondition (R20.31). */
export interface DeleteWrite {
  readonly nodeId: string;
  readonly expected_count: number;
  readonly placement_seq: PlacementVersion;
}

export type DeleteAnswer = { readonly kind: "deleted" } | StructuralRefusalAnswer;

/**
 * The structural write path, INFRA-8072's node operations (R20.43). Each call is one write, or
 * the delete's one read, and answers with the operation's own answer or its refusal; a promise
 * that rejects is read as no answer, or as the refusal its error's `status` and `code` name. The
 * host writes it through the page's write store, which keeps each request with its precondition.
 */
export interface GraphEditTransport {
  /** Creates one prose block with its initial text and placement in one transaction. */
  createNode(write: CreateWrite): Promise<CreateAnswer>;
  /** The one-node text path, for edits made during and after the create acknowledgment. */
  saveNode(nodeId: string, write: NodeText): Promise<NodeSaveAnswer>;
  moveNode(write: MoveWrite): Promise<MoveAnswer>;
  retypeNode(write: RetypeWrite): Promise<RetypeAnswer>;
  dryRunDelete(nodeId: string): Promise<DryRunAnswer>;
  deleteNode(write: DeleteWrite): Promise<DeleteAnswer>;
}

/** What a refusal does past its line: nothing, a fresh read, or the node leaving Graph (R20.38). */
export type RefusalEffect = "keep" | "reread" | "gone";

/** A refusal as the row says it (R20.36-R20.38). */
export interface StructuralRefusal {
  readonly status: number | undefined;
  readonly code: string | undefined;
  /** The page's own words for the code. */
  readonly sentence: string;
  /** The server's own words, drawn after the sentence. */
  readonly detail: string | undefined;
  /** No code of the operation's own: the row offers a retry. */
  readonly notMade: boolean;
  /** `CONTAINER_WOULD_EMPTY`'s container, linked where the reader may see it (R20.37). */
  readonly container: ContainerLink | undefined;
  readonly effect: RefusalEffect;
}

/** The refusal a rejected promise is: the one its error's `status` and `code` name, or no
 *  answer at all. */
export function answerFromError(error: unknown): StructuralRefusalAnswer | NoAnswer {
  const reason = error instanceof Error ? error.message : String(error);
  const held = typeof error === "object" && error !== null ? error : {};
  const status: unknown = Reflect.get(held, "status");
  const code: unknown = Reflect.get(held, "code");
  if (typeof status !== "number") return { kind: "failed", reason };
  if (typeof code !== "string") return { error: reason, kind: "refused", status };
  return { code, error: reason, kind: "refused", status };
}

/** The page's own line for an answer's code, and what the refusal does past it (R20.38). */
function ownLine(answer: StructuralRefusalAnswer): readonly [string, RefusalEffect] | undefined {
  const words = GRAPH_EDIT_WORDS.refusals;
  if (answer.status === 412) return [words.moved, "reread"];
  if (answer.status === 404 || answer.code === "NODE_GONE") return [words.gone, "gone"];
  switch (answer.code) {
    case "NODE_HOLDS_RESULT":
      return [words.holdsResult, "keep"];
    case "CONTAINER_WOULD_EMPTY":
      return [answer.container?.visible === true ? words.containerNamed : words.container, "keep"];
    case "DELETE_COUNT_MOVED":
      return [words.countMoved, "keep"];
    default:
      return undefined;
  }
}

/**
 * The row's line for a refusal, one per code (R20.36): a 412 moved since this page read it, and
 * reads again; a 404 or `NODE_GONE` gone, and leaves Graph; `NODE_HOLDS_RESULT` never deleted;
 * `CONTAINER_WOULD_EMPTY` naming its container with a link where the reader may see it;
 * `DELETE_COUNT_MOVED` the count changed. Any other answer, no answer among them, is "not made"
 * with its code, and offers a retry.
 */
export function structuralRefusal(answer: StructuralRefusalAnswer | NoAnswer): StructuralRefusal {
  if (answer.kind === "failed") {
    return {
      code: undefined,
      container: undefined,
      detail: answer.reason.trim() === "" ? undefined : answer.reason,
      effect: "keep",
      notMade: true,
      sentence: notMadeWord(undefined),
      status: undefined,
    };
  }
  const own = ownLine(answer);
  const detail = answer.error?.trim() === "" ? undefined : answer.error;
  return {
    code: answer.code,
    container: answer.container?.visible === true ? answer.container : undefined,
    detail: answer.container?.visible === false ? undefined : detail,
    effect: own === undefined ? "keep" : own[1],
    notMade: own === undefined,
    sentence: own === undefined ? notMadeWord(answer.code ?? String(answer.status)) : own[0],
    status: answer.status,
  };
}

/** One node's moves: the one write that is out, the keys pressed behind it in order, and the
 *  placement version the last taken move answered (R20.27). */
export interface MoveQueue {
  readonly out: MoveWrite | undefined;
  readonly queued: readonly MoveDirection[];
  /** The version the last taken move answered, which the next move is sent with while the page
   *  has not read the node again (R20.25, GE-26). */
  readonly accepted: PlacementVersion | undefined;
  /** The read's version as the run of moves began: a read that answers another one is fresher
   *  than `accepted`. */
  readonly readAt: PlacementVersion | undefined;
}

export const IDLE_MOVES: MoveQueue = {
  accepted: undefined,
  out: undefined,
  queued: [],
  readAt: undefined,
};

export interface MoveStep {
  readonly queue: MoveQueue;
  /** The write to send now, if one goes. */
  readonly send: MoveWrite | undefined;
}

/**
 * A move key or entry (`graph-move/first`, `graph-move/ordered-queue`): with no move of the node
 * out, one write with the placement version read for this intent - the read's, or the version
 * the last taken move answered while the page has not read the node again; behind a move that is
 * out, the move waits in key order and nothing is sent.
 */
export function moveRequested(
  queue: MoveQueue,
  nodeId: string,
  direction: MoveDirection,
  read: PlacementVersion,
  under: string | undefined
): MoveStep {
  if (queue.out !== undefined) {
    return { queue: { ...queue, queued: [...queue.queued, direction] }, send: undefined };
  }
  const accepted = read === queue.readAt ? queue.accepted : undefined;
  const write: MoveWrite = { direction, nodeId, placement_seq: accepted ?? read, under };
  return { queue: { accepted, out: write, queued: [], readAt: read }, send: write };
}

export interface MoveAnswered extends MoveStep {
  /** Whether the answer is the one to the write that is out; any other changes nothing. */
  readonly current: boolean;
  readonly refusal: StructuralRefusal | undefined;
  /** The queued moves a refusal dropped. */
  readonly dropped: number;
}

/**
 * The answer to the move that is out. Taken: the next queued move goes with the placement
 * version this answer returned (`graph-move/queue-advance`). Refused: every queued move is
 * dropped and counted, and none is sent (`graph-move/refusal-drops-queue`).
 */
export function moveAnswered(
  queue: MoveQueue,
  write: MoveWrite,
  answer: MoveAnswer | NoAnswer
): MoveAnswered {
  if (queue.out !== write) {
    return { current: false, dropped: 0, queue, refusal: undefined, send: undefined };
  }
  if (answer.kind !== "moved") {
    return {
      current: true,
      dropped: queue.queued.length,
      queue: { ...queue, out: undefined, queued: [] },
      refusal: structuralRefusal(answer),
      send: undefined,
    };
  }
  const [next, ...rest] = queue.queued;
  let send: MoveWrite | undefined;
  if (next !== undefined) {
    send = {
      direction: next,
      nodeId: write.nodeId,
      placement_seq: answer.placement_seq,
      under: undefined,
    };
  }
  return {
    current: true,
    dropped: 0,
    queue: { accepted: answer.placement_seq, out: send, queued: rest, readAt: queue.readAt },
    refusal: undefined,
    send,
  };
}

/** A retry of a move that was not made: the same write, with the placement version it was read
 *  at and never a newly read one (R20.26), once no move of the node is out. */
export function moveRetried(queue: MoveQueue, write: MoveWrite): MoveStep {
  if (queue.out !== undefined) return { queue, send: undefined };
  return { queue: { ...queue, out: write, queued: [] }, send: write };
}

/** One node's delete, from the dry run the menu sends to the answer to the confirmed write. A
 *  node with none has no entry. */
export type DeleteState =
  | { readonly phase: "counting"; readonly run: number }
  | { readonly phase: "counted"; readonly count: number; readonly placement: PlacementVersion }
  | { readonly phase: "count-refused"; readonly refusal: StructuralRefusal }
  | { readonly phase: "count-failed"; readonly refusal: StructuralRefusal }
  | {
      readonly phase: "confirming";
      readonly count: number;
      readonly placement: PlacementVersion;
      /** The confirm was reopened on a moved count (`graph-delete/changed-count`). */
      readonly moved: boolean;
    }
  | {
      readonly phase: "deleting";
      readonly count: number;
      readonly placement: PlacementVersion;
      readonly moved: boolean;
    };

/** Whether a delete is past its count: confirming or out. Such a state outlives the menu. */
export function deletePastCount(state: DeleteState | undefined): boolean {
  return state?.phase === "confirming" || state?.phase === "deleting";
}

/** Every delete still at its count let go, as a menu closes: a count is read again on the next
 *  opening rather than trusted from an earlier one. */
export function droppedCounts(
  removes: ReadonlyMap<string, DeleteState>
): ReadonlyMap<string, DeleteState> {
  const kept = [...removes].filter(([, state]) => deletePastCount(state));
  return kept.length === removes.size ? removes : new Map(kept);
}

/** The dry run answered (`graph-delete/dry-run-answer`): the count and the placement version
 *  the answer holds; a refusal of the operation's own greys Delete with it, and any other answer
 *  greys it with a retry (`graph-delete/dry-run-failed`, R20.39). An answer to an earlier run
 *  changes nothing. */
export function countAnswered(
  state: DeleteState | undefined,
  run: number,
  answer: DryRunAnswer | NoAnswer
): DeleteState | undefined {
  if (state === undefined || state.phase !== "counting" || state.run !== run) return state;
  if (answer.kind === "counted") {
    return { count: answer.count, phase: "counted", placement: answer.placement_seq };
  }
  const refusal = structuralRefusal(answer);
  if (refusal.notMade) return { phase: "count-failed", refusal };
  return { phase: "count-refused", refusal };
}

/** Delete picked: the shared confirm opens naming the count (R20.30). */
export function deletePicked(state: DeleteState | undefined): DeleteState | undefined {
  if (state?.phase !== "counted") return state;
  return { count: state.count, moved: false, phase: "confirming", placement: state.placement };
}

/** Confirm pressed: the one delete write, with the count as `expected_count` and the placement
 *  version as its precondition (R20.31). */
export function deleteConfirmed(
  nodeId: string,
  state: DeleteState | undefined
): { readonly state: DeleteState; readonly write: DeleteWrite } | undefined {
  if (state?.phase !== "confirming") return undefined;
  return {
    state: { ...state, phase: "deleting" },
    write: { expected_count: state.count, nodeId, placement_seq: state.placement },
  };
}

/** Cancel pressed, or Escape: the confirm closes and nothing is written. A delete already out
 *  is not called back. */
export function deleteCancelled(state: DeleteState | undefined): DeleteState | undefined {
  return state?.phase === "confirming" ? undefined : state;
}

export interface DeleteAnswered {
  readonly current: boolean;
  readonly state: DeleteState | undefined;
  /** The delete was taken: the nodes leave Graph (R20.33). */
  readonly taken: boolean;
  readonly refusal: StructuralRefusal | undefined;
}

/**
 * The answer to the delete that is out. A moved count reopens the confirm with the new count,
 * and nothing more is sent until it is confirmed again (`graph-delete/changed-count`); a changed
 * placement under the same count is the 412 moved since read
 * (`graph-delete/same-count-new-revision`); every other refusal closes the confirm and says why
 * on the row (`graph-delete/protected-subtree`).
 */
export function deleteAnswered(
  state: DeleteState | undefined,
  answer: DeleteAnswer | NoAnswer
): DeleteAnswered {
  if (state?.phase !== "deleting") {
    return { current: false, refusal: undefined, state, taken: false };
  }
  if (answer.kind === "deleted") {
    return { current: true, refusal: undefined, state: undefined, taken: true };
  }
  if (
    answer.kind === "refused" &&
    answer.status !== 412 &&
    answer.code === "DELETE_COUNT_MOVED" &&
    answer.count !== undefined &&
    answer.count !== state.count &&
    answer.placement_seq !== undefined
  ) {
    const placement = answer.placement_seq;
    return {
      current: true,
      refusal: undefined,
      state: { count: answer.count, moved: true, phase: "confirming", placement },
      taken: false,
    };
  }
  return { current: true, refusal: structuralRefusal(answer), state: undefined, taken: false };
}

/** Where a new node is drawn and stored: first among the anchor's children ("under"), or right
 *  after it among its siblings ("below") (R20.16). */
export type DraftWhere = "below" | "under";

export interface DraftSlot {
  readonly where: DraftWhere;
  /** The row the new node is drawn by. */
  readonly anchorId: string;
  readonly parentId: string | null;
  readonly afterId: string | null;
}

/** The draft of a new prose block (`graph-create/*`). */
export type DraftState =
  | { readonly phase: "closed" }
  | { readonly phase: "empty"; readonly slot: DraftSlot }
  | {
      readonly phase: "creating";
      readonly slot: DraftSlot;
      readonly write: CreateWrite;
      /** The words in the editor, which may have grown since the create was sent. */
      readonly text: string;
    }
  | {
      readonly phase: "create-refused";
      readonly slot: DraftSlot;
      readonly text: string;
      readonly refusal: StructuralRefusal;
    }
  | {
      readonly phase: "ready";
      readonly slot: DraftSlot;
      readonly nodeId: string;
      readonly revision: string;
      readonly text: string;
    }
  | {
      readonly phase: "saving";
      readonly slot: DraftSlot;
      readonly nodeId: string;
      readonly write: NodeText;
      readonly text: string;
    }
  | {
      readonly phase: "save-refused";
      readonly slot: DraftSlot;
      readonly nodeId: string;
      readonly revision: string;
      readonly text: string;
      readonly reason: string;
    };

export type OpenDraft = Exclude<DraftState, { readonly phase: "closed" }>;

export const CLOSED_DRAFT: DraftState = { phase: "closed" };

/** New node below or under: a draft prose block at its place, nothing stored (R20.13, R20.14). */
export function draftOpened(facts: GraphNodeFacts, where: DraftWhere): DraftState {
  const anchorId = facts.nodeId;
  if (where === "under") {
    return { phase: "empty", slot: { afterId: null, anchorId, parentId: anchorId, where } };
  }
  const parentId = facts.position.parentId;
  return { phase: "empty", slot: { afterId: anchorId, anchorId, parentId, where } };
}

/** What a draft asks the transport for next. */
export type DraftSend =
  | { readonly kind: "create"; readonly write: CreateWrite }
  | { readonly kind: "save"; readonly nodeId: string; readonly write: NodeText };

export interface DraftStep {
  readonly draft: DraftState;
  readonly send: DraftSend | undefined;
}

function createStep(slot: DraftSlot, text: string, author: string | undefined): DraftStep {
  const write: CreateWrite = { afterId: slot.afterId, author, parentId: slot.parentId, text };
  return { draft: { phase: "creating", slot, text, write }, send: { kind: "create", write } };
}

/**
 * The editor's words changed. The first character sends the one create with its placement and
 * the reader as author (`graph-create/first-character`); words typed while it is out wait in the
 * editor; after a refusal the next words send the create again, and words emptied before any
 * create was taken leave nothing stored.
 */
export function draftTyped(state: DraftState, text: string, author?: string): DraftStep {
  switch (state.phase) {
    case "closed":
      return { draft: state, send: undefined };
    case "empty":
    case "create-refused":
      if (text !== "") return createStep(state.slot, text, author);
      if (state.phase === "empty") return { draft: state, send: undefined };
      return { draft: { phase: "empty", slot: state.slot }, send: undefined };
    case "creating":
    case "saving":
      return { draft: state.text === text ? state : { ...state, text }, send: undefined };
    case "ready":
    case "save-refused": {
      const { nodeId, slot } = state;
      if (state.phase === "ready" && state.text === text) return { draft: state, send: undefined };
      const write: NodeText = { content: text, revision: state.revision };
      return {
        draft: { nodeId, phase: "saving", slot, text, write },
        send: { kind: "save", nodeId, write },
      };
    }
  }
}

/** Retry on a refused draft: its words sent again as they stand. */
export function draftRetried(state: DraftState, author?: string): DraftStep {
  if (state.phase === "create-refused" && state.text !== "") {
    return createStep(state.slot, state.text, author);
  }
  if (state.phase === "save-refused") return draftTyped(state, state.text, author);
  return { draft: state, send: undefined };
}

export interface DraftAnswered extends DraftStep {
  readonly current: boolean;
}

/** The create answered. An accepted create keeps the same editor and caret on its stored id;
 *  words typed while it was pending are saved next. A refusal keeps the draft and the reason
 *  (`graph-create/first-write-refused`, R20.38). */
export function draftCreated(
  state: DraftState,
  write: CreateWrite,
  answer: CreateAnswer | NoAnswer
): DraftAnswered {
  if (state.phase !== "creating" || state.write !== write) {
    return { current: false, draft: state, send: undefined };
  }
  const { slot, text } = state;
  if (answer.kind !== "created") {
    const refusal = structuralRefusal(answer);
    return {
      current: true,
      draft: { phase: "create-refused", refusal, slot, text },
      send: undefined,
    };
  }
  const { nodeId, revision } = answer;
  if (text === write.text) {
    return {
      current: true,
      draft: { nodeId, phase: "ready", revision, slot, text },
      send: undefined,
    };
  }
  const save: NodeText = { content: text, revision: answer.revision };
  return {
    current: true,
    draft: { nodeId, phase: "saving", slot, text, write: save },
    send: { kind: "save", nodeId, write: save },
  };
}

/** A saved create draft stays in its one-node editor, ready for the next character. The server
 *  revision advances only on an acknowledgment, never on a timer. */
export function draftSaved(
  state: DraftState,
  write: NodeText,
  answer: NodeSaveAnswer
): DraftAnswered {
  if (state.phase !== "saving" || state.write !== write) {
    return { current: false, draft: state, send: undefined };
  }
  const { nodeId, slot, text } = state;
  if (answer.kind !== "saved") {
    const { reason } = answer;
    return {
      current: true,
      draft: { nodeId, phase: "save-refused", reason, revision: write.revision, slot, text },
      send: undefined,
    };
  }
  if (text === write.content) {
    return {
      current: true,
      draft: { nodeId, phase: "ready", revision: answer.revision, slot, text },
      send: undefined,
    };
  }
  const next: NodeText = { content: text, revision: answer.revision };
  return {
    current: true,
    draft: { ...state, write: next },
    send: { kind: "save", nodeId, write: next },
  };
}

/** Escape, or a focus move off an empty draft (`graph-create/empty-cancel`, R20.14): the draft
 *  goes and nothing is stored. A draft whose create or save is out stays until it answers; one
 *  whose node is stored already closes on that node. */
export function draftCancelled(state: DraftState): {
  readonly draft: DraftState;
  readonly created: string | undefined;
} {
  switch (state.phase) {
    case "empty":
    case "create-refused":
      return { created: undefined, draft: CLOSED_DRAFT };
    case "ready":
    case "save-refused":
      return { created: state.nodeId, draft: CLOSED_DRAFT };
    default:
      return { created: undefined, draft: state };
  }
}

/** Whether Enter at `caret` in a block's `text` opens a new prose block below it: at the end of
 *  its words alone; Enter anywhere else never splits a node (R20.13, R20.17). */
export function entersDraftBelow(text: string, caret: number): boolean {
  return caret === text.length;
}

/** A write the row's Retry sends again as it was first sent (R20.26, R20.36). */
export type StructuralRetry =
  | { readonly act: "move"; readonly write: MoveWrite }
  | { readonly act: "retype"; readonly write: RetypeWrite }
  | { readonly act: "delete"; readonly write: DeleteWrite };

/** What the row's status line says beside its words. */
export type RowNotice =
  | { readonly kind: "said"; readonly sentence: string }
  | {
      readonly kind: "refused";
      readonly refusal: StructuralRefusal;
      /** The queued moves the refusal dropped (R20.27). */
      readonly dropped: number;
      readonly retry: StructuralRetry | undefined;
    };

/** Every structural edit of one drawn Graph, by node. */
export interface GraphEditState {
  /** The one open node menu, on the row its placement key names. */
  readonly menu: { readonly nodeId: string; readonly placementKey: string } | undefined;
  readonly removes: ReadonlyMap<string, DeleteState>;
  readonly moves: ReadonlyMap<string, MoveQueue>;
  readonly retyping: ReadonlySet<string>;
  readonly notices: ReadonlyMap<string, RowNotice>;
  readonly draft: DraftState;
  /** The node that last left Graph, by a taken delete or a gone answer: the focus goes to the
   *  nearest row, never back to it. */
  readonly gone: string | undefined;
}

export const INITIAL_GRAPH_EDIT_STATE: GraphEditState = {
  draft: CLOSED_DRAFT,
  gone: undefined,
  menu: undefined,
  moves: new Map(),
  notices: new Map(),
  removes: new Map(),
  retyping: new Set(),
};

/** `map` with `key` set to `value`, or let go for undefined; the same map where nothing changes. */
export function withEntry<V>(
  map: ReadonlyMap<string, V>,
  key: string,
  value: V | undefined
): ReadonlyMap<string, V> {
  if (value === undefined ? !map.has(key) : map.get(key) === value) return map;
  const next = new Map(map);
  if (value === undefined) next.delete(key);
  else next.set(key, value);
  return next;
}

/** `set` with `key` in it or not; the same set where nothing changes. */
export function withMember(
  set: ReadonlySet<string>,
  key: string,
  member: boolean
): ReadonlySet<string> {
  if (set.has(key) === member) return set;
  const next = new Set(set);
  if (member) next.add(key);
  else next.delete(key);
  return next;
}

/** The shared confirm as drawn: the node, its count, whether it reopened on a moved count, and
 *  whether its delete is out. */
export interface OpenConfirm {
  readonly nodeId: string;
  readonly count: number;
  readonly moved: boolean;
  readonly pending: boolean;
}

/** The delete whose confirm stands, if one does. */
export function confirmingDelete(state: GraphEditState): OpenConfirm | undefined {
  for (const [nodeId, remove] of state.removes) {
    if (remove.phase === "confirming" || remove.phase === "deleting") {
      const pending = remove.phase === "deleting";
      return { count: remove.count, moved: remove.moved, nodeId, pending };
    }
  }
  return undefined;
}

/** What the row says while a structural write of its node is out, if one is. */
export function pendingWords(state: GraphEditState, nodeId: string): string | undefined {
  const queue = state.moves.get(nodeId);
  if (queue?.out !== undefined) {
    const waiting = queue.queued.length;
    if (waiting === 0) return GRAPH_EDIT_WORDS.moving;
    return `${GRAPH_EDIT_WORDS.moving} ${queuedWord(waiting)}`;
  }
  if (state.removes.get(nodeId)?.phase === "deleting") return GRAPH_EDIT_WORDS.deleting;
  if (state.retyping.has(nodeId)) return GRAPH_EDIT_WORDS.retyping;
  return undefined;
}

/** A reference to a node the server holds gone, as drawn (R20.35). */
export type DeletedReferenceView =
  | { readonly kind: "link"; readonly words: string; readonly href: string }
  | { readonly kind: "plain"; readonly words: string };

export interface DeletedReferenceFacts {
  /** The address of the last version that held the node (`last_held`); the server sends it only
   *  to a reader who may see the node's name there. */
  readonly lastHeld: string | undefined;
  /** Whether the reader may see the node's name, as the read says. */
  readonly nameVisible: boolean;
}

/** "Deleted", as a link to the last version that held the node where the reader may see its
 *  name, and plain otherwise. Neither draws the node's name. */
export function deletedReferenceView(facts: DeletedReferenceFacts): DeletedReferenceView {
  const words = GRAPH_EDIT_WORDS.deleted;
  const { lastHeld } = facts;
  if (lastHeld === undefined || lastHeld === "" || !facts.nameVisible) {
    return { kind: "plain", words };
  }
  return { href: lastHeld, kind: "link", words };
}

/** The address a read's `last_held` names: the address itself, or an object's `href`. */
export function readLastHeld(value: unknown): string | undefined {
  if (typeof value === "string") return value === "" ? undefined : value;
  if (typeof value !== "object" || value === null) return undefined;
  const href: unknown = Reflect.get(value, "href");
  return typeof href === "string" && href !== "" ? href : undefined;
}
