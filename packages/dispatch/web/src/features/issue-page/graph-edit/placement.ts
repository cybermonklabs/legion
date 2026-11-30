import { blockFragment } from "../../refs/block-reference";
import type { ANSWER_LINES } from "../page-words";
import type { TreeAnswer, TreeAnswerNode } from "../tree-read/tree-read";

/**
 * Which entry of the node menu is grey, and the body of each write that is not (R2 to R5 of
 * this part's spec, its Design's "Which entry is grey"). One pure module: the verdicts read the
 * held tree read (`PlacementInput.held`, every page the page has loaded merged into it, with each
 * taken move drawn over it), the nodes whose children may go on past the loaded pages as the
 * server's walk of its own read stands them (`PlacementInput.open`), whether a taken move left the
 * node right after a sibling past those pages (`PlacementInput.placeUnread`), and the nodes `held`
 * draws at a place the server's read does not show (`PlacementInput.unshown`), and nothing else.
 * It imports no React, and holds no word a reader sees - each grey reason is a key of
 * `ANSWER_LINES` (`page-words-r.ts`) that starts `grey_`.
 *
 * It reads, for each node, `kind`, `supertag`, `parent`, `rank`, `document`, `block_id`,
 * `placement_seq`, `read_only`, `issue`, `role`, `state` and `text_tree`, and for the answer
 * `issue`, `converted`, `view_of`, `cursor` and `tuples`; never the page's own `TreeNode`.
 * `document` is set on a typed block of the spec, the Verification document or the plan and
 * gives that block's band; it is absent on a block of the issue's own fragment, which is the
 * band of the issue's own fragment. Under one
 * parent the blocks stand in the order the tree model's R7 gives - spec, the issue's own fragment,
 * Verification, plan - and a rank stays within its document's band, so a move names a sibling of
 * the node's own document alone.
 *
 * It decides nothing that only the server can decide: whether a parent is in the walk, whether a
 * move empties a container and whether a delete is possible come back as refusals (R8), and
 * Delete on a node R2 admits is answered `{ kind: "ask" }`, for the dry run to settle. Where a
 * body names a sibling or a last child that may stand on a page the page has not loaded (its
 * parent is among `open`, `placeUnread` holds, or the sibling it names or passes is among
 * `unshown`), the answer is `{ kind: "read_next" }`: the caller reads the next page and asks
 * again. A caller that draws a move at its press asks for a body to draw there instead
 * (`PlacementInput.provisional`): one made from the pages it holds, marked `provisional`, which
 * is never sent.
 */

/** The entries of the node menu this module answers: R1's, in R1's order, but Lens, R1's last,
 *  which is part W's act, drawn where part W offers it (`RowMenu.tsx`' `lensOf`). The word of an
 *  entry is `CONTROL_LABELS["edit_" + entry]` (`page-words-r.ts`). */
export const ENTRIES = [
  "new_below",
  "new_under",
  "retype",
  "indent",
  "outdent",
  "move_up",
  "move_down",
  "delete",
] as const satisfies readonly (keyof Placement)[];

export type Entry = (typeof ENTRIES)[number];

/** The four moves of a node that Graph's editor keys make (R4), as the node menu's entries name
 *  them: Indent, Outdent, Move up and Move down. */
export type MoveEntry = Extract<Entry, "indent" | "move_down" | "move_up" | "outdent">;

/** The kinds Retype offers (R5), in order. `statement` is the tree read's supertag `requirement`. */
export const RETYPE_KINDS = ["criterion", "statement", "check", "plan_task"] as const;

export type RetypeKind = (typeof RETYPE_KINDS)[number];

/** A reason an entry is grey: a key of `ANSWER_LINES` that starts `grey_`. */
export type GreyReason = Extract<keyof typeof ANSWER_LINES, `grey_${string}`>;

/** The line a new row carries where it stands after the spec's blocks (a key of `ANSWER_LINES`). */
export type PlaceLine = Extract<keyof typeof ANSWER_LINES, "spec_band">;

/** The row the menu opens from: the node's own row, or its second row under the node of that
 *  read id that it `serves` (part T). */
export type PlacementRow = "own" | { readonly under: string };

export interface PlacementInput {
  /** The outline read the page holds, every page it has loaded merged into it. */
  readonly held: TreeAnswer;
  /** The node's read id (`TreeAnswerNode.id`). */
  readonly node: string;
  /** Whether the issue is closed. */
  readonly closed: boolean;
  readonly row?: PlacementRow;
  /** The read id of the row Graph is zoomed to (`TreeNode.readId`), which can draw two nodes
   *  (`rowReadIds`). */
  readonly zoomRoot?: string;
  /** The kinds the editor's schema for the fragment lets the editor make (default: all four). */
  readonly kinds?: readonly RetypeKind[];
  /** Whether the node is a new row the reader made whose placing `PATCH` the server has not taken
   *  yet (this issue's R1): its moves and both new rows are offered from where its row is drawn -
   *  its node stands there in `held`, as one of its parent's ranked children for its own verdicts
   *  (`markNewRow`), whatever its rank - and Delete alone is grey with `grey_not_placed`, since a
   *  delete needs its confirm and the dry run's count of a node the server has placed. */
  readonly unplaced: boolean;
  /** The nodes whose children may go on past the loaded pages, as the server's walk of the read
   *  the cache holds stands them (`openOf` of that read). `held` can be another read made of it -
   *  one with a node moved, or one added - whose last node says nothing of where the server's
   *  walk stopped, so the verdicts read this and never `held`'s own walk. */
  readonly open: ReadonlySet<string>;
  /** Whether a taken move put the node right after a sibling no loaded page holds, at a place
   *  the server's read does not show (`node-writes.ts`' `unreadPlace`): `held` draws it where the
   *  move's body asked, which says nothing of its siblings past the loaded pages, so Indent, Move
   *  up and Move down, which name a sibling, read the next page first (R4); Outdent names none. */
  readonly placeUnread: boolean;
  /** The nodes whose latest taken move the server's read does not show, while that read names a
   *  next page (`node-writes.ts`' `Reading.unshown`). A move that names or passes one of them as
   *  a sibling reads the next page first (R4): Move down whose sibling below is one, Move up whose
   *  sibling above, or the one above that, is one, and Indent whose new parent, or its last child
   *  the body names, is one. */
  readonly unshown: ReadonlySet<string>;
  /** Whether a move whose body names a sibling or a last child that may stand past the loaded
   *  pages is drawn rather than read for (`node-writes.ts`' press): it is answered with a body made
   *  as if the pages held every sibling - last under the parent where its children may go on, and
   *  as the pages show it where a node of `unshown` or `placeUnread` would read first - marked
   *  `provisional`, which the page draws at the press and never sends. Its act reads those pages
   *  and makes its body again at its turn. */
  readonly provisional?: boolean;
}

/** The body of the `PATCH` that moves a node, or places a new one. A node is named by its route
 *  id (`routeId`); `after` is absent where the body names no sibling, and null where the node
 *  becomes the first of its document under `parent`. */
export interface MoveBody {
  readonly parent: string;
  readonly after?: string | null;
}

/** A node's place, as the body of a new node's placing `PATCH` asks for it and as a taken move's
 *  answer names it (`NodeMoved`): under `parent`, right after the ranked sibling `after` names,
 *  first in its band where `after` is null. */
export interface Place extends MoveBody {
  readonly after: string | null;
}

/** A taken move's or placing's place: the one its answer names (`answer`), and the body that
 *  asked for it (`body`), which says what an answer's `after` that names a gone sibling stands
 *  for: the server answers a body's null `after` with the last ranked sibling of an earlier band,
 *  a body with no `after` with the last ranked sibling of the node's band or an earlier one, and
 *  a named `after` with that same sibling, and each can be a gone block that keeps its rank,
 *  which no tree read holds. `answer` is null for a move drawn before its answer, and for a write
 *  that landed with no answer to give: the place is then the body's. */
export interface TakenPlace {
  readonly answer: Place | null;
  readonly body: MoveBody;
}

/** Where a new block stands: `body` is the `PATCH` that gives it its place once it holds a rank
 *  and a `placement_seq`, `after` the read id of the row the new row is drawn right after under
 *  `body.parent`, null where it is that parent's first child. */
export interface NewPlace {
  readonly after: string | null;
  readonly body: Place;
}

/** The attributes of the block a retype makes, which keep the node where it stands: the
 *  `dispatch://` address of the node it stands under, as `parent` or as `serves`. */
export type RetypeAttributes = { readonly parent: string } | { readonly serves: string };

export type RetypeOption =
  | { readonly kind: "grey"; readonly reason: GreyReason }
  | { readonly kind: "to"; readonly attributes: RetypeAttributes };

/** An entry grey, with the reason it is. */
export interface GreyVerdict {
  readonly kind: "grey";
  readonly reason: GreyReason;
}

/** A body that names a sibling or a last child that may stand on a page the page has not loaded:
 *  the caller reads the next page and asks again. */
interface ReadNext {
  readonly kind: "read_next";
}

/** Indent, Outdent, Move up and Move down: grey, the `PATCH` that moves the node, or the next
 *  page first. A move marked `provisional` names a place past the loaded pages, made only to be
 *  drawn (`PlacementInput.provisional`). */
export type MoveVerdict =
  | GreyVerdict
  | { readonly kind: "move"; readonly body: MoveBody; readonly provisional?: true }
  | ReadNext;

/** New row below and New row under: grey, where the new row stands, or the next page first. */
export type NewVerdict =
  | GreyVerdict
  | { readonly kind: "new"; readonly place: NewPlace; readonly line?: PlaceLine }
  | ReadNext;

/** Retype: grey, or the kinds it offers. */
export type RetypeVerdict =
  | GreyVerdict
  | {
      readonly kind: "retype";
      /** One member for each kind of `PlacementInput.kinds`, in `RETYPE_KINDS`' order. */
      readonly kinds: Readonly<Partial<Record<RetypeKind, RetypeOption>>>;
    };

/** Delete: grey, or the server's to decide (the dry run). */
export type DeleteVerdict = GreyVerdict | { readonly kind: "ask" };

/** Each entry's verdict, typed by what that entry can be. */
export interface Placement {
  readonly new_below: NewVerdict;
  readonly new_under: NewVerdict;
  readonly retype: RetypeVerdict;
  readonly indent: MoveVerdict;
  readonly outdent: MoveVerdict;
  readonly move_up: MoveVerdict;
  readonly move_down: MoveVerdict;
  readonly delete: DeleteVerdict;
}

/** The held read, indexed once for one answer. */
interface Walk {
  /** Each node by its read id, the first the walk reaches where two share one. */
  readonly byId: ReadonlyMap<string, TreeAnswerNode>;
  /** The children of each parent, by its read id, in the walk's order, which is the order the read
   *  answers them in: no context and nothing gone. */
  readonly children: ReadonlyMap<string, readonly TreeAnswerNode[]>;
  /** The ranked children of each parent, by its read id, in the walk's order. Ranks of one page
   *  are no ranks of another, so the walk's order is the one order of siblings. */
  readonly ranked: ReadonlyMap<string, readonly TreeAnswerNode[]>;
  /** The nodes whose children may continue on a page not loaded: the last node the loaded pages
   *  hold that is no context, a copy of a node an earlier page held too among them, and each of
   *  its ancestors by the newest copy of each, while the answer names a next page. Empty
   *  otherwise. */
  readonly open: ReadonlySet<string>;
}

/** What one verdict is made of: the answer, its index, the node asked about, the nodes drawn at a
 *  place the server's read does not show (`PlacementInput.unshown`), and whether a move past the
 *  loaded pages is drawn rather than read for (`PlacementInput.provisional`). */
interface Focus {
  readonly held: TreeAnswer;
  readonly walk: Walk;
  readonly node: TreeAnswerNode;
  readonly unshown: ReadonlySet<string>;
  readonly provisional: boolean;
}

type Parent = NonNullable<TreeAnswerNode["parent"]>;

const NONE: readonly TreeAnswerNode[] = [];

/** No node whose latest taken move a read does not show (`siblingPlace`'s `unshown`,
 *  `PlacementInput.unshown`). */
export const NO_IDS: ReadonlySet<string> = new Set();

/** The tree model's bands (R7), in the order the server stands them under one parent. The band of
 *  other documents is last and never appears: the tree read leaves their blocks out. */
const BAND = { own: 1, plan: 3, spec: 0, verification: 2 } as const;

/** The slugs the model gives an issue's Verification document and plan (`model.ArtifactSlug*`);
 *  the tree read sets `document` on a typed block of the spec, of these two documents and of no
 *  other, so any other slug is the spec's. */
const VERIFICATION_SLUG = "verification-md";
const PLAN_SLUG = "plan-md";

/** The slug of an issue's tree artifact, the issue room's own fragment. */
const TREE_SLUG = "tree";

/** The supertag the tree read gives a callout, which is the issue's memo where it is the issue's
 *  first child past its conversation (`memoOf`). */
const CALLOUT = "callout";

/** The kinds of node a person writes under as under a criterion (R3): an ask, a comment and a
 *  message. */
const ITEM_KINDS: Readonly<Record<string, true>> = { ask: true, comment: true, message: true };

/** An item's own blocks, drawn in the item's row, never in one of its own. */
export const ITEM_BLOCK_KINDS: Readonly<Record<string, true>> = {
  ask_block: true,
  comment_block: true,
  message_block: true,
};
/** The kinds of node the read answers first among a node's children, before every ranked one,
 *  whatever their rank: a conversation item's own blocks, then the conversation - an ask, a
 *  comment, a message, a lens and a risk (the server's `conversationKinds`,
 *  `refs/tree_walk.go`). */
const ANSWERED_FIRST_KINDS: Readonly<Record<string, true>> = {
  ...ITEM_KINDS,
  ...ITEM_BLOCK_KINDS,
  lens: true,
  risk: true,
};

const READ_NEXT: ReadNext = { kind: "read_next" };

function grey(reason: GreyReason): GreyVerdict {
  return { kind: "grey", reason };
}

function move(body: MoveBody): MoveVerdict {
  return { body, kind: "move" };
}

/** A move whose place may stand past the loaded pages: the next page first, or, where the move
 *  is drawn rather than read for (`Focus.provisional`), `body`, made from the pages the page
 *  holds, marked to be drawn and never sent. */
function readOrDraw({ provisional }: Focus, body: MoveBody): MoveVerdict {
  return provisional ? { body, kind: "move", provisional: true } : READ_NEXT;
}

/** Why R2 greys every editing entry of a node it does not admit (`refusal`). */
type Refusal = Extract<GreyReason, "grey_closed" | "grey_kind" | "grey_own_issue">;

/** The reasons R2 greys every editing entry of a block it does not admit (`refusal`): every other
 *  grey reason is an edge of a block it admits. The editor's keys (`move-keys.ts`) keep today's
 *  behaviour on a block of these, and write nothing at an edge of any other. */
export const NOT_ADMITTED: Readonly<Partial<Record<GreyReason, true>>> = {
  grey_closed: true,
  grey_kind: true,
  grey_own_issue: true,
} satisfies Readonly<Record<Refusal, true>>;

/** The entries of the menu with their verdicts for `input.node`, as the page asks them for the
 *  node's own row or its second row, with the nodes whose children may go on past the loaded
 *  pages that `input.open` gives. A node the held read lacks is a bug of the caller. */
export function placementOf(input: PlacementInput): Placement {
  const { held, open } = input;
  const read = { ...walkOf(held), open };
  const node = read.byId.get(input.node);
  if (node === undefined) throw new Error(`the held read holds no node ${input.node}`);
  const walk = input.unplaced ? withNewRowsRanked(read, node) : read;
  const focus: Focus = {
    held,
    node,
    provisional: input.provisional === true,
    unshown: input.unshown,
    walk,
  };
  const edit = refusal(focus, input.closed, "edit");
  const under = refusal(focus, input.closed, "under");
  const verdictOf = (entry: MoveEntry): MoveVerdict => {
    switch (entry) {
      case "indent":
        return indent(focus);
      case "outdent":
        return outdent(focus, input.zoomRoot);
      case "move_up":
        return moveUp(focus);
      case "move_down":
        return moveDown(focus);
    }
  };
  const moves = (entry: MoveEntry): MoveVerdict => {
    if (edit !== undefined) return grey(edit);
    if (input.row !== undefined && input.row !== "own") return grey("grey_own_row");
    // A new row not placed yet is moved from where its row is drawn, ranked or not.
    if (!hasRank(node) && !input.unplaced) return grey("grey_no_rank");
    if (!input.placeUnread || entry === "outdent") return verdictOf(entry);
    // A taken move left the node right after a sibling past the loaded pages: a move that names
    // a sibling reads the next page first, or, drawn rather than read for, is made as if the pages
    // showed where the node stands.
    if (!focus.provisional) return READ_NEXT;
    const verdict = verdictOf(entry);
    return verdict.kind === "move" ? readOrDraw(focus, verdict.body) : READ_NEXT;
  };
  return {
    new_below: edit !== undefined ? grey(edit) : newBelow(focus),
    new_under: under !== undefined ? grey(under) : newUnder(focus),
    retype: edit !== undefined ? grey(edit) : retype(focus, input.kinds ?? RETYPE_KINDS),
    indent: moves("indent"),
    outdent: moves("outdent"),
    move_up: moves("move_up"),
    move_down: moves("move_down"),
    delete:
      edit !== undefined ? grey(edit) : input.unplaced ? grey("grey_not_placed") : { kind: "ask" },
  };
}

/** The nodes a read made of Graph's held read stands for new rows the server has not placed yet
 *  (`markNewRow`): the node of each, at the place its row is drawn. */
const newRowNodes = new WeakSet<TreeAnswerNode>();

/** Marks `node`, a node of a read made of Graph's held read, as the node of a new row the server
 *  has not placed yet, standing where its row is drawn: a new row's own verdicts read each such
 *  node as one of its parent's ranked children, of the issue's own fragment
 *  (`withNewRowsRanked`), and every other node's verdicts read it as a node with no rank, so no
 *  move of a placed node names a block the server has not placed. Answers `node`. */
export function markNewRow(node: TreeAnswerNode): TreeAnswerNode {
  newRowNodes.add(node);
  return node;
}

/** `walk` as the verdicts of `node`, a new row not placed yet, read it: each new row's node
 *  (`markNewRow`), `node` among them, one of its parent's ranked children where its row is drawn,
 *  in the walk's order. Made for each such verdict, never kept with the read's own walk. */
function withNewRowsRanked(walk: Walk, node: TreeAnswerNode): Walk {
  const ranked = new Map(walk.ranked);
  const fresh = (child: TreeAnswerNode) => child === node || newRowNodes.has(child);
  for (const [parent, children] of walk.children) {
    if (!children.some(fresh)) continue;
    ranked.set(
      parent,
      children.filter((child) => hasRank(child) || fresh(child))
    );
  }
  return { ...walk, ranked };
}

/** What `placingOf` is asked: the new row's node and the place its entry made. */
export interface PlacingInput {
  /** The new node, as the caller found it in the held read (`new-rows.ts`' `readNodeOf`). */
  readonly node: TreeAnswerNode;
  readonly place: NewPlace;
}

export type Placing = { readonly kind: "wait" } | { readonly kind: "send"; readonly body: Place };

/** The new node's `PATCH` (R3): to wait until the held read holds `node` with a `rank` and a
 *  `placement_seq`, since the route refuses a node with no rank and the `PATCH` goes under that
 *  `placement_seq` (`node-writes.ts`' `placeNode`), and then the one body that places it. */
export function placingOf({ node, place }: PlacingInput): Placing {
  if (!hasRank(node)) return { kind: "wait" };
  const seq = node.placement_seq;
  if (seq === null || seq === undefined) return { kind: "wait" };
  return { body: place.body, kind: "send" };
}

/**
 * Whether `held` holds `node`, a new row's, where its placing `PATCH` of `body` put it, `answer`
 * the server's answer to it, null for a landing that gave none: ranked under the parent the answer
 * names; where no answer came, ranked under the body's parent at the body's place: right after the
 * child the body's `after` names, or first in the node's band where that `after` is null, which
 * for a node of the spec's band under the issue is right after a memo of the spec's band. The node
 * stands right before the issue's memo where that place stands before the memo by rank, else right
 * after the child the place follows or right before the child it stands before, and last where it
 * stands before no child `held` holds.
 *
 * Once an answer came, the parent it names alone decides. Its `after` can name a sibling no read
 * holds: the server answers a null `after` with the last ranked sibling of an earlier band it
 * holds, and a named one with that same sibling, and either can be a gone block that keeps its
 * rank. The body's place can be one the node never stands at: the server puts each placing with
 * a null `after` first in its band as it takes it, so of two that land together under one parent
 * the one it took first stands after the other, and a named `after` can be gone by the time the
 * `PATCH` goes.
 */
export function standsAt(
  held: TreeAnswer,
  node: TreeAnswerNode,
  body: Place,
  answer: Pick<Place, "parent"> | null
): boolean {
  const under = node.parent;
  if (under === null || !hasRank(node) || !names(under, (answer ?? body).parent)) return false;
  const walk = walkOf(held);
  const children = childrenIn(walk, under.id);
  const at = children.indexOf(node);
  if (at < 0) return false;
  if (answer !== null) return true;
  const asked = { answer: null, body };
  const place = placeAmong(held.issue, walk, under.id, node, asked, NO_IDS, walk);
  const { memo } = place;
  if (memo !== undefined && !memo.first) return children[at + 1] === memo.node;
  if (place.kind === "after") return children[at - 1] === place.child;
  return children[at + 1] === place.child;
}

/** The walk made of each read (`walkOf`). A read is never changed once it is made - a next page,
 *  an older comment page and a taken move each make a new read, and no code writes a read's
 *  `nodes`, its `cursor` or a field of one of its nodes in place - and a `Walk` is never changed
 *  once `walkOf` returns it (`placementOf` makes a new one to give it another `open`), so a walk
 *  holds for its read as long as the read is held. */
const walks = new WeakMap<TreeAnswer, Walk>();

/** Indexes `held`: its nodes by read id, each parent's children and its ranked children in the
 *  walk's order, and the nodes whose children may go on past the pages loaded; made once for each
 *  read (`walks`). */
function walkOf(held: TreeAnswer): Walk {
  const kept = walks.get(held);
  if (kept !== undefined) return kept;
  const byId = new Map<string, TreeAnswerNode>();
  const children = new Map<string, TreeAnswerNode[]>();
  const ranked = new Map<string, TreeAnswerNode[]>();
  // The newest copy of each node: a page read after a move holds the node again where the
  // server's walk stands it then, which `open` follows.
  const newest = new Map<string, TreeAnswerNode>();
  const add = (under: Map<string, TreeAnswerNode[]>, parent: string, node: TreeAnswerNode) => {
    const siblings = under.get(parent);
    if (siblings === undefined) under.set(parent, [node]);
    else siblings.push(node);
  };
  let last: TreeAnswerNode | undefined;
  for (const node of held.nodes ?? []) {
    newest.set(node.id, node);
    // The context the read carries stands in no issue's tree.
    if (node.role !== "context") last = node;
    if (byId.has(node.id)) continue;
    byId.set(node.id, node);
    if (node.role === "context" || node.state === "gone" || node.parent === null) continue;
    add(children, node.parent.id, node);
    if (hasRank(node)) add(ranked, node.parent.id, node);
  }
  const open = new Set<string>();
  if (typeof held.cursor === "string" && held.cursor !== "") {
    let id = last?.id;
    while (id !== undefined && !open.has(id)) {
      open.add(id);
      id = newest.get(id)?.parent?.id;
    }
  }
  const walk = { byId, children, open, ranked };
  walks.set(held, walk);
  return walk;
}

/** The nodes of `held` whose children may go on past the pages loaded (`Walk.open`), which a
 *  verdict read on another read made of it takes (`PlacementInput.open`). */
export function openOf(held: TreeAnswer): ReadonlySet<string> {
  return walkOf(held).open;
}

function hasRank(node: TreeAnswerNode): boolean {
  return typeof node.rank === "string";
}

function rankedChildren(walk: Walk, parent: string): readonly TreeAnswerNode[] {
  return walk.ranked.get(parent) ?? NONE;
}

/** The children of the node of read id `parent` that the walk holds, in its order
 *  (`Walk.children`). */
function childrenIn(walk: Walk, parent: string): readonly TreeAnswerNode[] {
  return walk.children.get(parent) ?? NONE;
}

/** The band of `node` among its parent's children (the tree model's R7).
 *  The first byte of a saved rank gives its band (`refs/block_nodes.go`). The tree read
 *  can omit `document` even for ranked blocks outside the issue's own fragment. */
export function bandOf(node: TreeAnswerNode): number {
  switch (node.rank?.[0]) {
    case "1":
      return BAND.spec;
    case "2":
      return BAND.own;
    case "3":
      return BAND.verification;
    case "4":
      return BAND.plan;
  }
  const slug = node.document?.slug;
  if (slug === undefined) return BAND.own;
  if (slug === VERIFICATION_SLUG) return BAND.verification;
  if (slug === PLAN_SLUG) return BAND.plan;
  return BAND.spec;
}

/** Whether `child` stands at or past the first place of band `start` among its parent's children,
 *  in the server's order of a parent's children (`siblingClass` and `CompareSiblings`,
 *  `refs/tree_walk.go`): the conversation first (`ANSWERED_FIRST_KINDS`), then the ranked
 *  children by band and rank, then the unranked rest - a child issue, a constraint, a result, a
 *  block with no rank yet. So a ranked child of band `start` or a later one stands there, and so
 *  does each child of the rest; a conversation node never does. A new row's node (`markNewRow`)
 *  stands where its row is drawn, as a ranked child of the issue's own fragment. */
function atOrPastBand(child: TreeAnswerNode, start: number): boolean {
  if (Object.hasOwn(ANSWERED_FIRST_KINDS, child.kind)) return false;
  return (!hasRank(child) && !newRowNodes.has(child)) || bandOf(child) >= start;
}

/** The issue's memo among `children`, the children of the node of read id `parent` in the walk's
 *  order, the node of read id `node` aside, as the walk takes it (`memoFirst`,
 *  `docs/query_record.go`): the first child past the issue's conversation (`ANSWERED_FIRST_KINDS`),
 *  where it is a callout. The walk stands that callout first, before the conversation, though by
 *  its rank it stands after it. Undefined under any other parent than the issue `issue`, and where
 *  that child is no callout. */
function memoOf(
  issue: string,
  parent: string,
  children: readonly TreeAnswerNode[],
  node: string
): TreeAnswerNode | undefined {
  if (parent !== issue) return undefined;
  const first = children.find(
    (child) => child.id !== node && !Object.hasOwn(ANSWERED_FIRST_KINDS, child.kind)
  );
  return first?.kind === "block" && first.supertag === CALLOUT ? first : undefined;
}

/** The issue's memo `held` holds among the issue's children (`memoOf`), the node of read id `node`
 *  aside: the one a taken move or placing of that node may stand before by rank. */
export function memoIn(held: TreeAnswer, node: string): TreeAnswerNode | undefined {
  return memoOf(held.issue, held.issue, childrenIn(walkOf(held), held.issue), node);
}

/** A place among a parent's children that a held read holds, in the walk's order: right after the
 *  subtree of `child` (`after`), or right before `child` (`before`), which is undefined where the
 *  place stands past every child the read holds. `shown` says whether the read shows the place,
 *  with no node of `unshown` as the child the place stands after, or as the memo
 *  (`siblingPlace`): each node whose latest taken move the read did not show, which it holds
 *  where the server's walk stood it before that move. A place right after a child is shown where
 *  that child is no such node, or where the parent's children cannot go on past the loaded pages
 *  (`Walk.open`). A place right before a child, or past every child, is shown where the parent's
 *  children cannot go on; or where the read holds a child at or past the place's band other than
 *  the node and the memo, moved since or not, since a read holds every child that stands before a
 *  child it holds; or where it holds the node itself, under the parent at or past the place's
 *  band; or where the place is the first child past the issue's conversation - before the memo by
 *  rank, or right after it - and the read holds the memo at its rank rather than first: the
 *  conversation is then all held, and nothing ranks between the memo and either place. That memo
 *  shows no later place past it, since children of that place's band may go on past the
 *  loaded pages. `memo` is the issue's memo among the parent's children (`memoOf`), and whether it
 *  stands before the place by rank, so that the walk stands it `first` among the issue's
 *  children, or past it, so that the walk stands it right after the node's subtree. */
export type SiblingPlace = (
  | { readonly kind: "after"; readonly child: TreeAnswerNode }
  | { readonly kind: "before"; readonly child: TreeAnswerNode | undefined }
) & {
  readonly shown: boolean;
  readonly memo: { readonly node: TreeAnswerNode; readonly first: boolean } | undefined;
};

/**
 * Where a taken move or placing (`TakenPlace`) puts `node` among the children of the node of read
 * id `parent` that `held` holds, the node itself aside, in the order `atOrPastBand` says. Where
 * the answer names the parent the body named, or there is no answer - a move drawn before its
 * answer, a write that landed with none - it is the place the body asked for, where the page drew
 * the move at its press (this issue's R2): the answer's `after` moves the node nowhere, since
 * under that parent it stands for the body's own place, or for a gone sibling no read holds. That
 * place is right after the child the body's `after` names, first in the node's band where that
 * `after` is null, and last in it where the body names none or `held` holds no child it names.
 * Under another parent - another writer changed the tree first - it is right after the child the
 * answer's `after` names, first in the node's band where that `after` is null, and, where `held`
 * holds no such child, first in the band where the body's `after` was null and else last in it.
 * First in a band is right before the first child at or past that band, last in it right before
 * the first child at or past the next band. A place the body asked for that the server's read
 * does not show, which the answer's place is too and which that read shows, is shown: the place
 * is one, and no page need be read for it.
 *
 * The child an `after` names is looked up among the parent's children of `drawn`, a read made of
 * `held` with earlier taken moves written over it, where a shown move put a node under another
 * parent; `held` itself where none is given. Whether the parent's children may go on, and each
 * proof of a place before a child, are read on `held` alone.
 *
 * The issue's memo (`memoOf`) is never that child: the walk stands it first, before the issue's
 * conversation (`memoFirst`, `docs/query_record.go`). An `after` that names the memo is right
 * after it by rank: right before the first child past the memo, after the conversation. Any other
 * place the memo stands at or past by band is before it by rank - where the node and the memo are
 * both of the spec's band, a null `after` or a gone one means a gone block of the spec stood before
 * the memo - and makes the node the first child past the conversation, so the walk then stands the
 * memo right after it, not first.
 */
export function siblingPlace(
  held: TreeAnswer,
  parent: string,
  node: TreeAnswerNode,
  taken: TakenPlace,
  unshown: ReadonlySet<string> = NO_IDS,
  drawn: TreeAnswer = held
): SiblingPlace {
  const walk = walkOf(held);
  const drawnWalk = walkOf(drawn);
  const { answer, body } = taken;
  const under = walk.byId.get(parent);
  if (answer === null || under === undefined || !names(under, body.parent)) {
    return placeAmong(held.issue, walk, parent, node, taken, unshown, drawnWalk);
  }
  const asked = placeAmong(
    held.issue,
    walk,
    parent,
    node,
    { answer: null, body },
    unshown,
    drawnWalk
  );
  if (asked.shown) return asked;
  const answered = placeAmong(held.issue, walk, parent, node, taken, unshown, drawnWalk);
  return answered.shown && samePlace(walk, parent, node, asked, answered)
    ? { ...asked, shown: true }
    : asked;
}

/** Whether `left` and `right`, two places among the children of the node of read id `parent` that
 *  `walk` holds, put `node` at one index of the walk: before one child, the next past an `after`
 *  place's child with the node aside, with the memo standing as both say. */
function samePlace(
  walk: Walk,
  parent: string,
  node: TreeAnswerNode,
  left: SiblingPlace,
  right: SiblingPlace
): boolean {
  if (left.memo?.first !== right.memo?.first) return false;
  const children = childrenIn(walk, parent).filter((child) => child.id !== node.id);
  const before = (place: SiblingPlace) =>
    place.kind === "before" ? place.child : children[children.indexOf(place.child) + 1];
  return before(left) === before(right);
}

/** `siblingPlace` over `walk`, the index of a held read of the issue `issue`, and `drawnWalk`, the
 *  index the named child is looked up in, for the place the answer names, or, where `answer` is
 *  null, for the place the body asked for. A body's null `after` there is, for a node of the
 *  spec's band under the issue whose memo is of that band, right after the memo, as the server
 *  answers it (`placeAmongSiblings`, `api/node_move.go`); a body with no `after` is last in the
 *  node's band. */
function placeAmong(
  issue: string,
  walk: Walk,
  parent: string,
  node: TreeAnswerNode,
  { answer, body }: TakenPlace,
  unshown: ReadonlySet<string>,
  drawnWalk: Walk
): SiblingPlace {
  const band = bandOf(node);
  const children = childrenIn(walk, parent);
  const memo = memoOf(issue, parent, children, node.id);
  const memoAt = (first: boolean) => (memo === undefined ? undefined : { first, node: memo });
  // The memo held at its rank, not first, shows each child of the conversation before it.
  const atRank = memo !== undefined && children[0] !== memo && !unshown.has(memo.id);
  // `memoShows`: the place is the first child past the conversation, which such a memo shows.
  const beforeBand = (start: number, memoFirst: boolean, memoShows: boolean): SiblingPlace => {
    const past = (each: TreeAnswerNode) =>
      each.id !== node.id && each !== memo && atOrPastBand(each, start);
    const child = children.find(past);
    // A child, or the node, held where the server's walk stands it shows every child before it.
    const ownShows = children.some((each) => each.id === node.id) && atOrPastBand(node, start);
    const shown =
      child !== undefined || ownShows || (atRank && memoShows) || !walk.open.has(parent);
    return { child, kind: "before", memo: memoAt(memoFirst), shown };
  };
  const before = (start: number) => {
    const memoFirst = memo === undefined || !atOrPastBand(memo, start);
    return beforeBand(start, memoFirst, !memoFirst);
  };
  // Every child but the conversation stands past the memo, the first of the ranked children.
  const pastMemo = () => beforeBand(BAND.spec, true, true);
  const after = answer === null ? body.after : answer.after;
  if (after === null) {
    const afterMemo =
      answer === null && memo !== undefined && band === BAND.spec && bandOf(memo) === BAND.spec;
    return afterMemo ? pastMemo() : before(band);
  }
  const named =
    after === undefined
      ? undefined
      : childrenIn(drawnWalk, parent).find((child) => names(child, after));
  if (named === undefined) return before(body.after === null ? band : band + 1);
  if (named.id === memo?.id) return pastMemo();
  // Only the named child and a closed parent show a place right after that child.
  const shown = !unshown.has(named.id) || !walk.open.has(parent);
  return { child: named, kind: "after", memo: memoAt(true), shown };
}

/** Whether two nodes are blocks of one document: the artifact the read names, or the issue's own
 *  fragment where it names none. */
function sameDocument(left: TreeAnswerNode, right: TreeAnswerNode): boolean {
  const key = (node: TreeAnswerNode) => `${node.issue ?? ""}|${node.document?.artifact_id ?? ""}`;
  return key(left) === key(right);
}

/** Whether `parent`'s children of `band` may go on past the loaded pages: its children may
 *  continue there (`Walk.open`), and no child at or past the next band (`atOrPastBand`) has been
 *  read, which would show the children of `band` to be all held. */
function incomplete(walk: Walk, parent: string, band: number): boolean {
  return (
    walk.open.has(parent) &&
    !childrenIn(walk, parent).some((child) => atOrPastBand(child, band + 1))
  );
}

/** A node as the node routes name it (`{id}` of `PATCH /api/v1/issues/{key}/nodes/{id}`): a block
 *  by its read id, which holds its own `#`, any other node by `<kind>/<read id>`. */
function routeId({ id, kind }: { readonly id: string; readonly kind: string }): string {
  return kind === "block" || id.includes("#") ? id : `${kind}/${id}`;
}

/** Whether `address`, a node as the node routes answer it (a block by its read id, any other node
 *  by `<kind>/<read id>`, as `routeId` names one in a body), names `node`. */
export function names(node: Pick<TreeAnswerNode, "id" | "kind">, address: string): boolean {
  return node.id === address || `${node.kind}/${node.id}` === address;
}

function parentOf(node: TreeAnswerNode): Parent {
  if (node.parent === null) throw new Error(`the held read gives ${node.id} no parent`);
  return node.parent;
}

/** The `dispatch://` address of a block node: the spec's by its own form, any other document of
 *  the issue under `artifact/<slug>`, and a block of the issue's own fragment under the tree
 *  artifact. */
function blockAddress(node: TreeAnswerNode, held: TreeAnswer): string {
  const key = node.issue ?? held.issue;
  const block = blockFragment(node.block_id ?? node.id);
  const slug = node.document?.slug;
  if (slug === undefined) return `dispatch://${key}/artifact/${TREE_SLUG}${block}`;
  if (bandOf(node) === BAND.spec) return `dispatch://${key}/spec${block}`;
  return `dispatch://${key}/artifact/${encodeURIComponent(slug)}${block}`;
}

/** The kind of node R2 and R3 tell: a criterion, a statement, a check or a plan task (`typed`), a
 *  prose block (`prose`: a block that is no finding and opens no typed block), an ask, a comment
 *  or a message (`item`, which takes New node under alone), and any other node. */
function classOf(node: TreeAnswerNode): "item" | "other" | "prose" | "typed" {
  if (node.kind !== "block") return Object.hasOwn(ITEM_KINDS, node.kind) ? "item" : "other";
  switch (node.supertag) {
    case "criterion":
    case "requirement":
    case "check":
    case "plan_task":
      return "typed";
    case "ask":
      return "item";
    case "block":
    case "prose":
      return node.parent?.kind === "lens" ? "other" : "prose";
    default:
      return "other";
  }
}

/** Whether `node` is one of R2's typed blocks (`classOf`): a criterion, a statement, a check or a
 *  plan task, inside which Shift+Enter at the end makes a paragraph (R3). */
export function isTyped(node: TreeAnswerNode): boolean {
  return classOf(node) === "typed";
}

/** Why R2 greys an entry on the node, or undefined where it admits it. On a closed issue every
 *  editing entry says the issue is closed, whatever the node; on an open one the reason is the
 *  node's kind, then whose issue it is. `offered` is `under` for New node under, which an ask, a
 *  comment and a message take too. */
function refusal(
  { held, node }: Focus,
  closed: boolean,
  offered: "edit" | "under"
): Refusal | undefined {
  if (closed) return "grey_closed";
  const kind = classOf(node);
  if (!held.converted || kind === "other" || (kind === "item" && offered === "edit")) {
    return "grey_kind";
  }
  // The read marks a node of another issue with that issue, and `read_only`.
  if (node.read_only === true || (typeof node.issue === "string" && node.issue !== held.issue)) {
    return "grey_own_issue";
  }
  return undefined;
}

/** Indent: under the ranked sibling that stands above the node, after its last ranked child of
 *  the node's own document; the next page first where that sibling's children of the node's band
 *  may go on past the loaded pages, or where the server's read does not show the latest taken
 *  move of that sibling or that child (`Focus.unshown`). Drawn rather than read for, the first is
 *  last under that sibling, after the children the pages hold. */
function indent(focus: Focus): MoveVerdict {
  const { walk, node, unshown } = focus;
  const parent = parentOf(node);
  const siblings = rankedChildren(walk, parent.id);
  const above = siblings[siblings.indexOf(node) - 1];
  if (above === undefined) return grey("grey_no_sibling_above");
  if (incomplete(walk, above.id, bandOf(node))) {
    return readOrDraw(focus, { parent: routeId(above) });
  }
  const inside = rankedChildren(walk, above.id).filter((child) => sameDocument(child, node));
  const last = inside.at(-1);
  const body = { after: last === undefined ? null : routeId(last), parent: routeId(above) };
  if (unshown.has(above.id) || (last !== undefined && unshown.has(last.id))) {
    return readOrDraw(focus, body);
  }
  return move(body);
}

/** Outdent: under the parent's parent, after the old parent where that is a block of the node's
 *  own document; grey where the parent's row is the row Graph is zoomed to, read as either node
 *  that row draws (`rowReadIds`), and where the parent is an item of the issue no page holds - the
 *  head comment of a reply on an older comment page - since the tree draws the node directly under
 *  the issue then (`tree-nodes.ts`' `walkOf`), and the page knows no parent of that head until the
 *  reader reads the older comments. */
function outdent({ held, walk, node }: Focus, zoomRoot: string | undefined): MoveVerdict {
  const parent = parentOf(node);
  if (parent.id === held.issue) return grey("grey_directly_under_issue");
  if (zoomRoot !== undefined && rowReadIds(held, parent.id).includes(zoomRoot)) {
    return grey("grey_zoom_root");
  }
  const old = walk.byId.get(parent.id);
  if (old === undefined) {
    if (Object.hasOwn(ITEM_KINDS, parent.kind) && (parent.issue ?? held.issue) === held.issue) {
      return grey("grey_head_on_older_page");
    }
    throw new Error(`the held read holds no parent ${parent.id}`);
  }
  const above = routeId(parentOf(old));
  if (old.kind === "block" && sameDocument(old, node)) {
    return move({ after: routeId(old), parent: above });
  }
  return move({ parent: above });
}

/** The ranked siblings of the node's own document, in order, and the node's place among them. */
function siblingsOf(
  { walk, node }: Focus,
  parent: Parent
): { readonly at: number; readonly siblings: readonly TreeAnswerNode[] } {
  const siblings = rankedChildren(walk, parent.id).filter((each) => sameDocument(each, node));
  return { at: siblings.indexOf(node), siblings };
}

/** Move up: after the sibling that is to stand right before the node, null where it becomes the
 *  first; the next page first where the server's read does not show the latest taken move of the
 *  sibling it passes or the one it names (`Focus.unshown`). */
function moveUp(focus: Focus): MoveVerdict {
  const parent = parentOf(focus.node);
  const { at, siblings } = siblingsOf(focus, parent);
  if (at <= 0) return grey("grey_first");
  const before = siblings[at - 2];
  const passed = siblings[at - 1];
  const body = { after: before === undefined ? null : routeId(before), parent: routeId(parent) };
  if (focus.unshown.has(passed.id) || (before !== undefined && focus.unshown.has(before.id))) {
    return readOrDraw(focus, body);
  }
  return move(body);
}

/** Move down: after the sibling below the node; the next page first where that sibling is drawn
 *  at a place the server's read does not show (`Focus.unshown`), or where the node is the last of
 *  its band the pages hold and its parent's children may go on past them - drawn rather than read
 *  for, last under the parent. */
function moveDown(focus: Focus): MoveVerdict {
  const parent = parentOf(focus.node);
  const { at, siblings } = siblingsOf(focus, parent);
  const below = siblings[at + 1];
  if (below === undefined) {
    return incomplete(focus.walk, parent.id, bandOf(focus.node))
      ? readOrDraw(focus, { parent: routeId(parent) })
      : grey("grey_last");
  }
  const body = { after: routeId(below), parent: routeId(parent) };
  return focus.unshown.has(below.id) ? readOrDraw(focus, body) : move(body);
}

/** New node below (R3): right after the node where it is a block of the issue's own fragment;
 *  right after the last block of the spec under the parent where it is a block of the spec, which
 *  is the first place of the new block's own band (`after: null`, since a body with no `after`
 *  would put it after every ranked sibling of that band), with the line that says so where that
 *  is not right below the node; grey on a block of any other document, where a block of the
 *  issue's own fragment would stand above it. */
function newBelow({ walk, node }: Focus): NewVerdict {
  const parent = parentOf(node);
  switch (bandOf(node)) {
    case BAND.own:
      return {
        kind: "new",
        place: { after: node.id, body: { after: routeId(node), parent: routeId(parent) } },
      };
    case BAND.spec: {
      if (incomplete(walk, parent.id, BAND.spec)) return READ_NEXT;
      const end = rankedChildren(walk, parent.id)
        .filter((each) => sameDocument(each, node))
        .at(-1);
      const place: NewPlace = {
        after: end?.id ?? node.id,
        body: { after: null, parent: routeId(parent) },
      };
      return end === undefined || end === node
        ? { kind: "new", place }
        : { kind: "new", line: "spec_band", place };
    }
    default:
      return grey("grey_below_document");
  }
}

/** New node under (R3): first among the node's children of the issue's own fragment, drawn where
 *  the read answers the node once placed: right before the first child, in the walk's order, at
 *  or past that band (`atOrPastBand`). The new row is drawn right after the last child before
 *  that one that the outline draws in a row of its own, and first where there is none. */
function newUnder({ walk, node }: Focus): NewVerdict {
  if (incomplete(walk, node.id, BAND.own)) return READ_NEXT;
  let before: TreeAnswerNode | undefined;
  for (const child of childrenIn(walk, node.id)) {
    if (atOrPastBand(child, BAND.own)) break;
    if (!Object.hasOwn(ITEM_BLOCK_KINDS, child.kind)) before = child;
  }
  return {
    kind: "new",
    place: { after: before?.id ?? null, body: { after: null, parent: routeId(node) } },
  };
}

/** Whether the top node of the node's `text_tree` says it is one paragraph (R5): a `doc` with a
 *  single `paragraph`. */
function isOneParagraph(node: TreeAnswerNode): boolean {
  const tree = node.text_tree;
  if (tree === undefined || tree.type !== "doc" || !Array.isArray(tree.content)) return false;
  const content: readonly { readonly type?: unknown }[] = tree.content;
  return content.length === 1 && content[0]?.type === "paragraph";
}

/** The `dispatch://` address of the conversation item `parent` is, which a criterion and a
 *  statement under it name as their `parent` (R5): an ask, a comment or a message by its own node,
 *  and an ask by the block of a document it was asked on (its `asked_on` tuple). Graph draws the
 *  question once, in that block's row, read as the ask, the first of the two the read's walk
 *  reaches (`rowReadIds`): New node under on that row puts a node under the ask, and Indent of the
 *  ranked sibling right after the block puts one under the block, since the block is ranked and
 *  the ask is not. Undefined for any other parent. */
function itemAddress(parent: Parent, held: TreeAnswer): string | undefined {
  const issue = parent.issue ?? held.issue;
  if (Object.hasOwn(ITEM_KINDS, parent.kind))
    return `dispatch://${issue}/${parent.kind}/${parent.id}`;
  if (parent.kind !== "block" || parent.supertag !== "ask") return undefined;
  const asked = (held.tuples ?? []).find(
    (tuple) => tuple.kind === "asked_on" && tuple.from.kind === "ask" && tuple.to.id === parent.id
  );
  return asked === undefined ? undefined : `dispatch://${issue}/ask/${asked.from.id}`;
}

/** The read ids that name the row Graph draws the node of read id `id` in, `id` first: the node's
 *  own, and, for an ask and the block of supertag `ask` of a document its `asked_on` tuple names,
 *  the other of the two as well. The outline draws the ask by the block the asks read indexed it
 *  from, the block of the asks row, which is the block the store states that tuple to, and draws
 *  the block by its id in its document (`tree-nodes.ts`' `askNodeId`, `treeIdOfNode`): one row,
 *  read as the first of the two the read's walk reaches, so a stored parent of either is that row.
 *  An ask anchored on any other block states no `asked_on`, and a block the read gives no
 *  `document`, one of the issue's own fragment, is drawn by its block id alone: neither shares a
 *  row with an ask. */
export function rowReadIds(held: TreeAnswer, id: string): readonly string[] {
  for (const { from, kind, to } of held.tuples ?? []) {
    if (kind !== "asked_on" || from.kind !== "ask" || (from.id !== id && to.id !== id)) continue;
    const block = held.nodes?.find((node) => node.id === to.id);
    if (block?.supertag !== "ask" || block.document === undefined) continue;
    return [id, from.id === id ? to.id : from.id];
  }
  return [id];
}

/** Retype (R5): on a prose block that is one paragraph alone, each kind its place can give, with
 *  the attributes that keep the node where it stands. */
function retype({ held, walk, node }: Focus, kinds: readonly RetypeKind[]): RetypeVerdict {
  if (classOf(node) !== "prose" || !isOneParagraph(node)) return grey("grey_not_paragraph");
  const parent = parentOf(node);
  const address = (): string => {
    const above = walk.byId.get(parent.id);
    if (above === undefined) throw new Error(`the held read holds no parent ${parent.id}`);
    return blockAddress(above, held);
  };
  const item = itemAddress(parent, held);
  const to = (attributes: RetypeAttributes): RetypeOption => ({ attributes, kind: "to" });
  const refused = (reason: GreyReason): RetypeOption => ({ kind: "grey", reason });
  const view = typeof held.view_of === "string" && held.view_of !== "";
  const options: Readonly<Record<RetypeKind, () => RetypeOption>> = {
    // A child that is a view of its ancestor's spec has it written by its agent (root R32).
    criterion: () => {
      if (view) return refused("grey_view_criterion");
      return item === undefined ? refused("grey_criterion_parent") : to({ parent: item });
    },
    statement: () => {
      if (parent.supertag === "criterion") return to({ serves: address() });
      return item === undefined ? refused("grey_statement_parent") : to({ parent: item });
    },
    check: () =>
      parent.supertag === "requirement" ? to({ serves: address() }) : refused("grey_check_parent"),
    plan_task: () =>
      parent.supertag === "requirement"
        ? to({ serves: address() })
        : refused("grey_plan_task_parent"),
  };
  const offered: { -readonly [Kind in RetypeKind]?: RetypeOption } = {};
  for (const kind of RETYPE_KINDS) {
    if (kinds.includes(kind)) offered[kind] = options[kind]();
  }
  return { kind: "retype", kinds: offered };
}
