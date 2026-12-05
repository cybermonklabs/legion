import { useEffect, useLayoutEffect, useMemo, useRef, useSyncExternalStore } from "react";

import { compareTimestamps } from "../../lib/timestamps";
import { CONTENTS_PANE } from "./IssueContents";
import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { conversationItem, type OutlineWriter, useOutlineWriter } from "./outline-writer";
import type { NodeType } from "./page-words";
import { useSubscribeWhileShown } from "./pane-shown";
import { publishedValue } from "./published-value";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";

/**
 * The conversation's current point on the issue page's outline: the one node the reader's next
 * turn answers, and the drawn rows that carry its mark. Pure but for `useCurrentPoint`, over the
 * tree `issue-tree.ts` builds and the rows `tree-fold.ts` draws, so the rows and a unit test ask
 * the same question of the same model.
 *
 * The point is, in this order: what the line at the foot is aimed at, while the reader has aimed
 * it (`OutlineWriter`): the entry a reply answers, or the statement a comment is on; else the
 * first open question that waits on the reader, which is the row the page opens on
 * (`IssueTree.tsx`); else the node of the newest act on the issue. A reader who has aimed the
 * line has said what their next turn answers, so nothing else is the point while they hold it,
 * not even a question that waits on them; with nothing aimed, a question that waits on them is
 * the turn that is theirs, whatever was said after it; and with neither, the conversation stands
 * where it last moved. An answer the writer holds aims nothing (`OutlineWriter.answer`).
 *
 * A node drawn under several parents is one placement per parent: every placement but its edited
 * place is transcluded, and the branch under a transcluded placement repeats the edited place's
 * own nodes. Every walk here passes a transcluded placement by, with all it holds, so the point is
 * found once and its path ends at its edited place: the mark is on one row, never on a copy.
 */

/** How a drawn row carries the current point: its own row, or a row above it on its path while
 *  its own row is folded away. A folded branch still says where the conversation is, so the
 *  reader can open their way down to it. */
export type PointMark = "here" | "path";

/** The writer's two targets as `OutlineWriter` holds them (outline-writer.tsx): the entry the
 *  line replies to and the statement it comments on. Nothing else the writer holds - its kind, an
 *  answer, an edit, a landing - says what the reader's next turn answers. */
export type PointAim = Pick<OutlineWriter, "reply" | "statement">;

/** One edited placement of the tree, with the ids from the root down to it, its own id last. */
interface Placement {
  readonly node: TreeNode;
  readonly path: readonly string[];
}

/** Every edited placement of `root` in reading order, the root first: a parent before its
 *  children, the children in their own order, and no transcluded placement nor anything under
 *  it, since all of that repeats nodes whose edited place is elsewhere in the tree. */
function editedPlacements(root: TreeNode): Placement[] {
  const found: Placement[] = [];
  const walk = (node: TreeNode, above: readonly string[]): void => {
    if (node.transcluded) return;
    const path = [...above, node.id];
    found.push({ node, path });
    for (const child of node.children) walk(child, path);
  };
  walk(root, []);
  return found;
}

/**
 * Whether a node is what the line is aimed at, where the reader has aimed it; undefined while
 * they have not. The line holds one target at a time - setting either ends the other
 * (`OutlineWriter.statement`) - so the order they are read in here never decides between two.
 */
function aimedAt(aim: PointAim): ((node: TreeNode) => boolean) | undefined {
  const { reply, statement } = aim;
  // The statement's row, by the node id a held send keeps of it as well, so a line that mounted
  // again over a refused comment on a statement still points at that statement's row.
  if (statement !== undefined) return (node) => node.id === statement.row;
  // The entry by its own id and kind, which is all a reply carries of its row: a reply taken up
  // from a held send names no node id, and a comment and a message may share an id.
  if (reply !== null) {
    return (node) => {
      const item = conversationItem(node);
      return item !== undefined && item.id === reply.id && item.kind === reply.parentKind;
    };
  }
  return undefined;
}

/** The kinds whose node is an act on the issue among the rows the conversation draws: a comment,
 *  a question asked or answered, and a message, at the time the node carries. A block of a
 *  document is no turn of the conversation, and neither is a check's result, a decision's last
 *  change nor the issue's own creation. */
const ACTS: Readonly<Partial<Record<NodeType, true>>> = {
  ask: true,
  comment: true,
  message: true,
};

/**
 * The placement of the newest act on the issue: of the nodes `ACTS` names, the one made last, or
 * the ask answered last, by its answer's time. A tie goes to the node later in reading order,
 * which is the one drawn lower, nearer the line the reader writes in. Undefined where no act
 * carries a time.
 */
function newestAct(placements: readonly Placement[]): Placement | undefined {
  let newest: { readonly at: string; readonly placement: Placement } | undefined;
  const consider = (placement: Placement, at: string | undefined): void => {
    if (at !== undefined && (newest === undefined || compareTimestamps(at, newest.at) >= 0)) {
      newest = { at, placement };
    }
  };
  for (const placement of placements) {
    if (ACTS[placement.node.type] !== true) continue;
    consider(placement, placement.node.at);
    // An answer is part of its ask and no node of its own (`NodeAnswer`), so giving it is an act
    // on the ask's node; only an ask carries one.
    consider(placement, placement.node.answer?.at);
  }
  return newest?.placement;
}

/**
 * The ids from the root down to the current point, the root first; undefined where there is none.
 *
 * While the reader has aimed the line, the point is the node it is aimed at, and undefined where
 * the tree holds no such node - an entry not read yet, a statement a new version took out -
 * rather than a node the reader did not aim at. Else it is the first question in reading order
 * that waits on the reader, which is where the page opens (`IssueTree.tsx`); else the node of the
 * newest act on the issue (`newestAct`). The path never runs through a transcluded placement.
 */
export function currentPath(root: TreeNode, aim: PointAim): readonly string[] | undefined {
  const placements = editedPlacements(root);
  const aimed = aimedAt(aim);
  if (aimed !== undefined) return placements.find(({ node }) => aimed(node))?.path;
  const question = placements.find(({ node }) => node.type === "ask" && node.waiting);
  return (question ?? newestAct(placements))?.path;
}

/**
 * The depth on `path` of the node `row` stands for: its own id at that depth, and the ids it sits
 * under the path's ids above it, since one node is drawn under several parents and only its edited
 * placement is on the path. Undefined for a row that stands for none of them: a row of another
 * branch, and a transcluded placement of a node on the path.
 */
function depthOnPath(row: DrawnRow, path: readonly string[]): number | undefined {
  const depth = row.trail.length;
  if (row.node.id !== path[depth]) return undefined;
  return row.trail.every((id, index) => id === path[index]) ? depth : undefined;
}

/**
 * Each drawn row that carries the mark, by its row key (`rowKeyOf` of tree-keys.ts). The point's
 * own row, where it is drawn, carries `here` and is the only row marked. Where it is folded away
 * or not drawn, every drawn row above it on its path carries `path` instead, so the reader sees
 * which branch to open; a row of the path that is not drawn carries nothing.
 *
 * The rows are matched by their trails, never by their place in the list, so the rows of a zoomed
 * outline match as the whole tree's do and the issue's own row may be missing (`IssueTree.tsx`
 * draws none for it).
 */
export function pointMarks(
  rows: readonly DrawnRow[],
  path: readonly string[] | undefined
): ReadonlyMap<string, PointMark> {
  const marks = new Map<string, PointMark>();
  if (path === undefined) return marks;
  const point = rows.find((row) => depthOnPath(row, path) === path.length - 1);
  if (point !== undefined) return marks.set(rowKeyOf(point), "here");
  for (const row of rows) {
    if (depthOnPath(row, path) !== undefined) marks.set(rowKeyOf(row), "path");
  }
  return marks;
}

/** `currentPath` over `root` for the writer the page holds (`useOutlineWriter`), memoised on the
 *  root and the writer's two targets. The writer is a new object whenever any of its fields
 *  changes - its kind, an answer, an edit, a landing - and none of those moves the point, so the
 *  aim is built inside from the two targets alone. Outside an issue page's body there is no
 *  writer, and the point is what it is with nothing aimed. */
export function useCurrentPoint(root: TreeNode): readonly string[] | undefined {
  const writer = useOutlineWriter();
  const reply = writer?.reply ?? null;
  const statement = writer?.statement;
  return useMemo(() => currentPath(root, { reply, statement }), [root, reply, statement]);
}

/**
 * The reader's place (design part 3.2, K7): the row at the top of the content column, and the
 * Contents entry the pane's and the sheet's current mark stands on for it - the nearest entry at
 * or before that row's node in the outline's order (`entriesAtOrBefore`), so a statement, a check,
 * a plan step or a child issue that stands under no entry marks the entry before it, and a row
 * before the outline's first entry marks none. It is no current point (above): that one is what
 * the reader's next turn answers, and this one is where the page is.
 */

/** The nearest Contents entry at or before each node of `root` in its reading order (`entries`,
 *  by id), by the node's id: the outline's order, a parent before its children, each node at its
 *  edited placement, so no transcluded placement nor anything under it is read. A node before
 *  every entry maps to undefined, and a node the tree does not hold is no key. One walk, which
 *  the Contents slot makes once per tree rather than once per row that reaches the top. */
export function entriesAtOrBefore(
  root: TreeNode,
  entries: ReadonlySet<string>
): ReadonlyMap<string, string | undefined> {
  const nearest = new Map<string, string | undefined>();
  let last: string | undefined;
  const walk = (node: TreeNode): void => {
    if (node.transcluded) return;
    if (entries.has(node.id)) last = node.id;
    if (!nearest.has(node.id)) nearest.set(node.id, last);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return nearest;
}

/** The nearest Contents entry at or before node `node` in `root`'s reading order
 *  (`entriesAtOrBefore`). Undefined where `node` is, where the tree holds no such node, and where
 *  no entry stands at or before it. */
export function entryAtOrBefore(
  root: TreeNode,
  entries: ReadonlySet<string>,
  node: string | undefined
): string | undefined {
  return node === undefined ? undefined : entriesAtOrBefore(root, entries).get(node);
}

/**
 * Which row on the screen is the reader's place, of `shown`, the node ids of the rows between
 * what stays at the top of the screen and the box at its foot, in the order the page draws them:
 * the first, the row at the top of the content column, at the page's end too, where the heading
 * line under the view row names that row's node (design parts 3.2 and 5.1, which say the same);
 * and the row the address names (`addressed`) while it is on the screen, which is the row the
 * page landed the reader on, wherever the landing placed it.
 */
export function placeOnScreen({
  addressed,
  shown,
}: {
  addressed: string | undefined;
  shown: readonly string[];
}): string | undefined {
  if (addressed !== undefined && shown.includes(addressed)) return addressed;
  return shown[0];
}

/** The node of the reader's place on the page drawn now (`useWatchReaderPlace`), which every
 *  reader of it shares; undefined while no page watches it. */
const placeNode = publishedValue<string>();

/** The node id of the row the reader's place is on now (`placeOnScreen`), for a press that reads
 *  it as it happens; undefined while no row is on the screen or no page watches. */
export function readerPlaceNode(): string | undefined {
  return placeNode.current();
}

/** The Contents entry the reader's place stands on, for the pane's and the sheet's current
 *  mark: the entry `nearest` maps the place's node to (`entriesAtOrBefore`). The caller draws
 *  again only when that entry changes, and not at each row that reaches the column's top. In a
 *  Contents pane hidden under a view that draws none it hears no move of the place, and reads it
 *  again as the pane shows (`useSubscribeWhileShown`). */
export function useReaderPlaceEntry(
  nearest: ReadonlyMap<string, string | undefined>
): string | undefined {
  return useSyncExternalStore(
    useSubscribeWhileShown(placeNode.subscribe),
    () => {
      const node = placeNode.current();
      return node === undefined ? undefined : nearest.get(node);
    },
    () => undefined
  );
}

/** The rows the reader's place is read from: every row of the outline or of a view. */
const PLACE_ROWS = "[data-node-row]";

/** What holds rows that are no row of the content column: the Contents pane, and a heading line
 *  that names a row under the view row. */
const NOT_THE_COLUMN = `${CONTENTS_PANE}, [data-heading-line]`;

/**
 * Watches the reader's place on the issue page (`[data-issue-page]`) for as long as the caller is
 * mounted, once a page: one `IntersectionObserver` over the rows, whose root is the screen less
 * the band that stays at its top and the box at its foot (`IDENTITY_HEIGHT_PROPERTY`,
 * `FOOT_HEIGHT_PROPERTY`), so the rows it says intersect are the rows on the screen, and the first
 * of them, in the page's order, is the row at the column's top. The page's rows come and go as it
 * draws, so they are read again a frame after its elements change, and the observer is made
 * again where the band or the box changed height. `addressed` is the node the address names
 * (`placeOnScreen`). Without `IntersectionObserver` it watches nothing.
 *
 * The observer answers a frame after it first sees the rows, and with the rows of a long
 * conversation that frame came 133 to 150 ms after the one that drew them, so the pane's mark of
 * the reader's place drew after the rows (under Spec it is in the first frame, since its index
 * line stands for the place at a view's top). Where the reader stands at the page's top - `atTop`,
 * which the caller says in the commit that draws the rows, and where the address names no row -
 * the first row of the column is the row at its top, so the place is that row from that commit,
 * until the observer answers and says which rows are on the screen. A caller whose page lands
 * the reader elsewhere than the top says `atTop` false, and the place waits for the observer.
 *
 * Only a Contents list reads the place, the pane's or the sheet's, so a caller under a view that
 * draws none says `watched` false (`slots/view-row.tsx`): the watch then observes nothing and
 * holds no place, and the Contents pane hidden under that view has none computed for it (the
 * architect's ruling, dispatch://INFRA-6968/comment/1abef78c-6c52-498e-93de-e3b3dccdd366). Watched
 * again, it starts as it does at its mount and reads the place once from the observer, but seeds
 * no first row: the view it is watched for again is one turned on later.
 */
export function useWatchReaderPlace(
  addressed: string | undefined,
  atTop = false,
  watched = true
): void {
  const aimed = useRef(addressed);
  const opening = useRef(atTop);
  const read = useRef<(() => void) | undefined>(undefined);
  const seed = useRef<(() => void) | undefined>(undefined);
  // Whether the watch has stood paused (`watched` false) since its mount: a watch that starts
  // after that seeds no place.
  const paused = useRef(false);
  // The address's node, held for the observer's callbacks, and the place read again with it as
  // the address moves. It runs before the watch below in the commit that mounts them, so the
  // first reading holds it.
  useEffect(() => {
    aimed.current = addressed;
    read.current?.();
  }, [addressed]);
  // Before the browser paints the commit in which the caller says the reader is at the page's top,
  // so the pane's mark draws in that frame. Only that commit seeds the place: a view turned on
  // later, with the reader down the page, reads it from the observer.
  useLayoutEffect(() => {
    opening.current = atTop;
    if (atTop) seed.current?.();
  }, [atTop]);
  useEffect(() => {
    if (!watched) {
      paused.current = true;
      return;
    }
    const page = document.querySelector("[data-issue-page]");
    if (page === null || typeof IntersectionObserver === "undefined") return;
    const shown = new Set<Element>();
    let rows: readonly HTMLElement[] = [];
    let observer: IntersectionObserver | undefined;
    let margin = "";
    let frame = 0;
    // Whether the observer has said which rows are on the screen; until it has, `shown` is empty
    // and says nothing, so the place stands as it was: nothing, or the column's first row where
    // the reader stands at the page's top (`atTop`) and the address names no row.
    let told = false;
    const firstRow = () => {
      for (const row of page.querySelectorAll<HTMLElement>(PLACE_ROWS)) {
        if (row.closest(NOT_THE_COLUMN) === null) return row.dataset.nodeId;
      }
      return undefined;
    };
    const seedFirstRow = () => {
      if (!told && aimed.current === undefined) placeNode.publish(firstRow());
    };
    // The node ids of the rows on the screen, in the page's order; a row is keyed by its node,
    // so its element never comes to stand for another one.
    const publish = () => {
      if (!told) {
        // An address that names a row since the seed ends it: the place waits for the observer.
        if (aimed.current !== undefined) placeNode.publish(undefined);
        return;
      }
      const ids = rows.flatMap((row) => (shown.has(row) ? [row.dataset.nodeId ?? ""] : []));
      placeNode.publish(placeOnScreen({ addressed: aimed.current, shown: ids }));
    };
    const seen: IntersectionObserverCallback = (entries) => {
      told = true;
      for (const entry of entries) {
        if (entry.isIntersecting) shown.add(entry.target);
        else shown.delete(entry.target);
      }
      publish();
    };
    const watch = () => {
      frame = 0;
      // The two heights are published on the document element's own style
      // (`identity-block.ts`, `IssueComposer.tsx`), so its inline declaration holds the value a
      // computed style would answer, and reading it forces no style calculation from script: the
      // computed read made the browser calculate the style of the whole page at this pass, which
      // runs as the rows of a long conversation first draw.
      const published = document.documentElement.style;
      const height = (property: string) =>
        Math.round(Number.parseFloat(published.getPropertyValue(property)) || 0);
      const next = `-${height(IDENTITY_HEIGHT_PROPERTY)}px 0px -${height(FOOT_HEIGHT_PROPERTY)}px 0px`;
      const found = [...page.querySelectorAll<HTMLElement>(PLACE_ROWS)].filter(
        (row) => row.closest(NOT_THE_COLUMN) === null
      );
      if (observer === undefined || next !== margin) {
        observer?.disconnect();
        shown.clear();
        margin = next;
        observer = new IntersectionObserver(seen, { rootMargin: next });
        for (const row of found) observer.observe(row);
      } else {
        const now = new Set(found);
        const before = new Set(rows);
        for (const row of rows) {
          if (now.has(row)) continue;
          observer.unobserve(row);
          shown.delete(row);
        }
        for (const row of found) if (!before.has(row)) observer.observe(row);
      }
      rows = found;
      publish();
    };
    const later = () => {
      if (frame === 0) frame = requestAnimationFrame(watch);
    };
    // A change inside what holds no row of the column - the pane, the heading line - changes no
    // row the place is read from.
    const changes = new MutationObserver((records) => {
      if (
        records.some(
          ({ target }) => !(target instanceof Element) || target.closest(NOT_THE_COLUMN) === null
        )
      ) {
        later();
      }
    });
    changes.observe(page, { childList: true, subtree: true });
    changes.observe(document.documentElement, { attributeFilter: ["style"] });
    window.addEventListener("resize", later);
    read.current = publish;
    seed.current = seedFirstRow;
    watch();
    if (opening.current && !paused.current) seedFirstRow();
    return () => {
      cancelAnimationFrame(frame);
      changes.disconnect();
      observer?.disconnect();
      window.removeEventListener("resize", later);
      read.current = undefined;
      seed.current = undefined;
      placeNode.publish(undefined);
    };
  }, [watched]);
}
