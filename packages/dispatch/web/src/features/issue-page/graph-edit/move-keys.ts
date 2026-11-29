import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useMemo, useRef, useState } from "react";

import { focusOnDocument } from "../../shell/roving";
import type { TreeNode } from "../issue-tree";
import type { EndKey } from "../node-caret";
import { rowSelectorOf } from "../tree-focus";
import { type DrawnRow, placeOf, placesAlong } from "../tree-fold";
import { rowKeyOf } from "../tree-keys";
import type { EditedRow, MoveKeyBridge } from "../useNodeEditing";
import { takeToRow } from "../useTreeKeymap";
import { queueNewRowMove } from "./new-rows";
import { useNodeActs } from "./node-writes";
import { ownPathTo } from "./own-path";
import { isTyped, type MoveEntry, NOT_ADMITTED } from "./placement";
import {
  type NodeDrawnRow,
  placementRowOf,
  placeNewRow,
  type RowEditor,
  readIdsOf,
  verdictsFor,
  writesIssueOf,
  zoomReadOf,
} from "./row-edits";

/**
 * Graph's move keys in a row's editor (this part's R4): with the caret in the text of a block R2
 * admits, Tab indents the node, Shift+Tab outdents it, Alt+Shift+Up moves it up and Alt+Shift+Down
 * moves it down, in a list item of the block too. The row's editor hands each such key here before
 * the editor or the browser acts on it (`node-caret.ts`' `confineKey`, through `useNodeEditing.ts`'
 * `MoveKeyBridge`); Conversation and every filter give it nowhere, and keep today's keys.
 *
 * A key reads the node menu's own verdict for the node, from Graph's read as the page draws it,
 * each move pressed and not answered yet drawn over it, on the row the caret is in
 * (`row-edits.tsx`' `verdictsFor`, as `RowMenu.tsx` reads it): a move goes into the node's queue
 * (`node-writes.ts`' `move`), which draws it at its new place at the press and makes its body
 * again as its turn comes, as the menu's entries do; at a grey edge the key writes nothing, the
 * caret stays, and the row draws the entry's reason (`NodeWrites.grey`). While an act of the node
 * is out or waiting in that queue (`NodeWrites.busy`), a key the drawn read greys goes into the
 * queue all the same, drawn nowhere, and the queue judges it at its turn from the answer before
 * it: where its entry is grey by then, it writes nothing and the row draws that entry's reason. A
 * block R2 does not admit - a kind it does not edit, a node of another issue, a closed issue -
 * takes none of the keys, which do there what they do today.
 *
 * A move draws the node under its new parent at the press, or past the children its parent draws
 * ("N more rows", part T's R15), which is a row of another key (`rowKeyOf`) or past a parent's
 * drawn page: where a folded branch above that row or a parent's page keeps it from being drawn,
 * the branch is unfolded (`unfoldPath`) and the row's place named (`drawTo`) in the same render,
 * so the render that follows draws it and no render draws the tree with the edited row gone,
 * which would end the editing (`IssueTree.tsx`). Once the node's own row is drawn, the editing
 * follows it there in that render (`MoveKeyBridge.follow`), with the document's one editor and the
 * caret where the reader had it, so the reader goes on typing. The row moves again where its
 * answer names another place, or a refusal or a drop puts it back, and the editing follows it
 * there the same way. A move key of a new row whose placing has not gone is kept with the row,
 * drawn where it puts the row at once, and goes after the placing (`new-rows.ts`'
 * `queueNewRowMove`).
 *
 * Two keys of a new row (R3) go the same way, with the caret at the end of the block's text:
 * Enter makes a new row below, as the menu's New row below does, through the room editor the
 * outline gives (`RowEditor.newRow`), and is grey where that entry is, the row showing why - on a
 * block of the Verification document or the plan; on a new row not placed yet it makes one, whose
 * placing waits for that row's; and Shift+Enter in a typed block makes a paragraph inside it,
 * which Enter does there today. Enter elsewhere in the text, and both keys on a block R2 does not
 * admit, do what they do today. No word of this file is a literal: the reasons are
 * `ANSWER_LINES`'.
 */

/** The bridge between a tree's row editing and its move keys, one for the tree's life. */
export function useMoveKeyBridge(): MoveKeyBridge {
  return useState<MoveKeyBridge>(() => ({}))[0];
}

/**
 * Graph's move keys for the rows `rows` of the tree `root` (`IssueTree.tsx`): sets the bridge's
 * `take` in Graph alone, where `issue` is the key of the issue Graph draws (undefined anywhere
 * else), follows a node a move key moved to its new row and brings that row on screen. `body` is
 * the outline's own element, which the moved row is found in. `closed` is the set of places of
 * the rows the outline draws folded (`tree-fold.ts`' `OpenedBranches`), and `unfoldPath` how it
 * unfolds a path; `zoomRoot` is the id of the node the outline is zoomed to (`TreeNode.id`);
 * `editor` is the room editor the outline gives its rows (`RowEditor`), which Enter's new row is
 * made through.
 */
export function useMoveKeys({
  body,
  bridge,
  closed,
  drawTo,
  editing,
  editor,
  isClosed,
  issue: key,
  root,
  rows,
  unfoldPath,
  zoomRoot,
}: {
  readonly body: RefObject<HTMLElement | null>;
  readonly bridge: MoveKeyBridge;
  readonly closed: ReadonlySet<string>;
  readonly drawTo: (place: string) => void;
  readonly editing: EditedRow | undefined;
  readonly editor: RowEditor | undefined;
  readonly isClosed: boolean;
  readonly issue: string | undefined;
  readonly root: TreeNode;
  readonly rows: readonly DrawnRow[];
  readonly unfoldPath: (above: readonly string[]) => void;
  readonly zoomRoot: string | undefined;
}): void {
  const client = useQueryClient();
  const readIds = useMemo(() => readIdsOf(rows), [rows]);
  const issue = writesIssueOf(key ?? "", isClosed, zoomReadOf(readIds, zoomRoot));
  const writes = useNodeActs(issue);
  // The node a move key of the edited row went for (`TreeNode.id`), the row it is edited in now,
  // and the row key we last asked the outline to draw past a parent's page (`revealed`), so a
  // render that still cannot draw it (outside a zoom) asks at most once.
  const moving = useRef<{ readonly id: string; revealed?: string; row: string } | undefined>(
    undefined
  );
  // Whether the next commit is one a move draws: a row a move moved in the page - at its press,
  // and again where its answer, a refusal or a drop moves it - or one the editing followed, which
  // drops the focus as the editor's box leaves the page (`restore`).
  const restoreNext = useRef(false);
  // Whether the row of the move a key pressed is still to be brought on screen (`landNext`): the
  // row keeps its key through the move (`tree-keys.ts`' `rowKeyOf`), so it is the element it was
  // and its own placing, which places a row as it takes the focus (`NodeRow.tsx`'s
  // `useRowOnScreen`), does not run; and the editing keeps the focus in the row's editor, which
  // no landing of the node menu's takes. A move that draws the row past a parent's page lands it
  // in the commit that draws it, the one after the press.
  const landNext = useRef(false);
  const drawn = (rowKey: string) =>
    rows.some((row) => row.kind === "node" && rowKeyOf(row) === rowKey);

  bridge.take =
    key === undefined
      ? undefined
      : (rowKey: string, move: MoveEntry | EndKey, words?: string): boolean => {
          const row = rows.find(
            (each): each is NodeDrawnRow => each.kind === "node" && rowKeyOf(each) === rowKey
          );
          // A new row the read does not hold yet is named by the block id the page chose for it.
          const readId =
            row === undefined ? undefined : (row.node.readId ?? editor?.readIdOf?.(row.node.id));
          if (row === undefined || readId === undefined) return false;
          // A second row of a node stands under a node it serves, which the verdicts name by its
          // read id, as the menu's row does (`row-edits.tsx`).
          const from = placementRowOf(row, readIds);
          // The verdicts from Graph's read as the page draws it, with each move pressed and not
          // answered yet and the new rows it does not hold yet (`RowEditor.held`), or undefined
          // where it does not hold the node.
          const verdictsNow = () =>
            verdictsFor(
              client,
              { editor, issue },
              { node: readId, row: from, unplaced: editor?.unplaced?.(readId) === true }
            );
          const now = verdictsNow();
          if (now === undefined) return false;
          if (move === "paragraph") {
            const below = now.verdicts.new_below;
            const node = now.held.nodes?.find((each) => each.id === readId);
            return (
              node !== undefined &&
              isTyped(node) &&
              !(below.kind === "grey" && NOT_ADMITTED[below.reason] === true)
            );
          }
          const verdict = now.verdicts[move];
          if (verdict.kind === "grey") {
            if (NOT_ADMITTED[verdict.reason] === true) return false;
            // A move the drawn read greys while an act of the node is out or waiting is judged at
            // its turn, from the answer before it, as a menu pick is, and drawn nowhere until then
            // (`NodeWrites.busy`).
            if (move === "new_below" || !writes.busy(readId)) {
              writes.grey(readId, verdict.reason);
              return true;
            }
          }
          if (move === "new_below") {
            if (editor === undefined) return false;
            // A place on a page the page has not read is asked again once that page is read, as
            // the menu's entry does. `words` are the words Enter in a new row's field left after
            // its caret, which the row it makes opens with (R3, `new-row-editing.ts`).
            void placeNewRow(
              client,
              key,
              editor,
              readId,
              move,
              () => verdictsNow()?.verdicts.new_below,
              words
            ).catch(() => undefined);
            return true;
          }
          moving.current = { id: row.node.id, row: rowKey };
          const press = { closed: issue.closed, entry: move, row: from, zoomRoot: issue.zoomRoot };
          const unplaced = editor?.unplaced?.(readId) === true;
          const queued = unplaced ? queueNewRowMove(client, key, readId, press) : undefined;
          void (queued ?? writes.move(readId, move, from)).then(() => {
            restoreNext.current = true;
          });
          // The move is drawn at its press: the commit the press asks for moves the row, and the
          // row is brought on screen once that commit, or the one that draws it past a parent's
          // page, has drawn it.
          restoreNext.current = true;
          landNext.current = true;
          return true;
        };

  // The editing follows the node a move key moved, in this render: where the edited row is no
  // longer drawn and the node's own row is, under another key, the editing goes there; where a
  // folded branch above that row or a parent's drawn page keeps it from being drawn, the branch is
  // unfolded and the row's place named (`drawTo`), and the render that draws it follows. Each
  // update is made only where it changes what is drawn, so the render it asks for asks for none.
  if (editing === undefined) {
    moving.current = undefined;
    landNext.current = false;
  }
  const held = moving.current;
  if (key !== undefined && held !== undefined && editing?.row === held.row && !drawn(held.row)) {
    const path = ownPathTo(root, held.id);
    const node = path?.at(-1);
    if (path !== undefined && node !== undefined) {
      const trail = path.slice(0, -1).map((above) => above.id);
      // A node the path down to it draws under more than one parent is drawn at more than one
      // place, and its rows are told apart by their place alone (`tree-fold.ts`' `shared`).
      const shared = path.some((one) => one.alsoUnder.length > 0);
      const to = rowKeyOf({ kind: "node", level: path.length, node, shared, trail });
      const drawnPlace = placeOf(trail, node.id);
      if (to !== held.row && drawn(to)) {
        const from = held.row;
        held.row = to;
        restoreNext.current = true;
        bridge.follow?.(from, to);
      } else {
        if (placesAlong(trail).some((place) => closed.has(place))) unfoldPath(trail);
        // `drawTo` names the row by its place, which is what the drawing reads.
        if (held.revealed !== drawnPlace) {
          held.revealed = drawnPlace;
          drawTo(drawnPlace);
        }
      }
    }
  }

  // The commit a move draws takes the editor's box out of the page and puts it back - in the row
  // the editing followed, or in its own row moved among its siblings - which drops the focus to the
  // page. It comes back in this commit's effects, with the caret where the reader had it: after the
  // row's editing listens on the row it follows (`useNodeEditing.ts`, whose effects the tree runs
  // first), so the focus coming into that row ends nothing, and before the tree's drop rule, which
  // would read a focus fallen to nothing as the reader's row gone (`IssueTree.tsx`).
  useEffect(() => {
    if (!restoreNext.current) return;
    restoreNext.current = false;
    if (focusOnDocument()) bridge.restore?.();
  });

  // The row the move drew, brought on screen in the frame after the commit that drew it
  // (`takeToRow`, `landNext`): the move can draw it far down the page - past its new parent's
  // drawn children, or after the last row the outline draws, where its place stands past the
  // loaded pages - and nothing else places it, since the row keeps its key and the focus it
  // holds. This runs after the restore above, so the caret is back in the row's editor by then
  // and the row is the one that holds it.
  useEffect(() => {
    if (!landNext.current) return;
    const moved = moving.current?.row;
    if (moved === undefined) {
      landNext.current = false;
      return;
    }
    const row = body.current?.querySelector<HTMLElement>(rowSelectorOf(moved));
    if (row === null || row === undefined) return;
    landNext.current = false;
    takeToRow(row);
  });
}
