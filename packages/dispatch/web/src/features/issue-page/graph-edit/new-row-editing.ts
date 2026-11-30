import type * as ProseMirrorState from "@milkdown/kit/prose/state";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useMemo, useRef } from "react";

import type { Actor, BlockSchema } from "../../../api/types";
import { inputMethodKey } from "../../../lib/input-method-key";
import { editorBlockSchema } from "../../doc/schema";
import { importWhenOnline } from "../../shell/DeploymentResilience";
import { focusOnDocument } from "../../shell/roving";
import type { TreeNode } from "../issue-tree";
import { loadEditsHold, moveKeyOf, NEW_ROW_FIELD_ATTRIBUTE } from "../node-caret";
import { rowSelectorOf } from "../tree-focus";
import { type DrawnRow, placeOf, placesAlong } from "../tree-fold";
import { rowKeyOf } from "../tree-keys";
import type { TreeAnswer } from "../tree-read/tree-read";
import {
  abortOnReaderAct,
  type EditedRow,
  editableIn,
  type MoveKeyBridge,
  type NodeEditing,
} from "../useNodeEditing";
import { moveToRow } from "../useTreeKeymap";
import {
  closeNewRowField,
  drawNewRow,
  drawnWithNewRows,
  dropNewRow,
  dropUnopenedNewRow,
  heldWithNewRows,
  holdNewRowField,
  keepUnopenedNewRow,
  leaveNewRowField,
  type NewRow,
  nameNewRow,
  newRowField,
  newRowLine,
  newRowsOf,
  newRowUnplaced,
  subscribeNewRows,
  subscribeRefusedPlacings,
  typeInNewRowField,
  typeNewRow,
  unopenedNewRow,
  unopenedNewRowLine,
} from "./new-rows";
import { heldRead, type NewEntry, readAfterRoomWrite } from "./node-writes";
import { ownPathTo, ownPathWhere } from "./own-path";
import {
  type NewPlace,
  type PlaceLine,
  type RetypeAttributes,
  type RetypeKind,
  rowReadIds,
} from "./placement";
import { caretAtBlockEnd, retypeKinds, writeNewBlock, writeRetype } from "./room-writes";
import type { NewRowFieldActs, RowEditor, RowReveal } from "./row-edits";

/**
 * How Graph's outline makes and edits a new row (this part's R3), and retypes a prose block (R5),
 * with the tree's own editing (`useNodeEditing.ts`) and the issue's one room: the room editor the
 * node menu and the editor's keys are given (`row-edits.tsx`' `RowEditor`), the editing's way of
 * putting the caret in a row whose block the room does not hold yet (`MoveKeyBridge`'s `fresh`
 * and `write`), and what it tells of a caret it has put in (`MoveKeyBridge.caretIn`).
 *
 * A pick of New row below or New row under, or Enter at the end of a block R2 admits, draws a new
 * row at the place `placement.ts` gave it (`new-rows.ts`' `withNewRows`, which `IssueTree.tsx`
 * draws the tree through), with a block id the page chooses. In the render that draws it, the
 * row takes the focus and its editing begins, as Enter's does, in the tree artifact - the issue's
 * own fragment, whose editor the page draws for it (`room-target.ts`), one read and one socket
 * where none is open - with no row's caret needed first: an ask, a comment or a message takes New
 * row under from its row alone. While the room holds no block of the row's id, the editor's box
 * stays shut and its editable holds the focus, and no edit goes in (`holdEditsToBlock`); the
 * reader's first character is written as the block, one paragraph at the end of the fragment
 * (`room-writes.ts`), which the editor's hold then holds them to, so the next letter follows it.
 * A row left before its first character - Escape, a press elsewhere, the focus going to another
 * row - goes, with nothing written, and the focus it held goes back to the row it was made from.
 *
 * A placing `PATCH` that is not taken leaves the node where the server keeps it: the focus the
 * reader held on the row goes with it (`RowReveal.kept`), and where the row keeps its key but is
 * drawn elsewhere among its siblings, the focus the move dropped comes back to it.
 *
 * A pick of a kind in Retype's submenu (R5) - the kinds the editor's schema for the issue lets it
 * make, the schema the page gives that editor (`doc/schema.ts`' `editorBlockSchema`: a child that
 * is a view of its ancestor's spec makes no statement) - asks the tree's own editing for the caret
 * in the node's own row, as Enter does (part Y's first Enter, one read and one socket where none is
 * open), and once the caret is in the node's block, retypes the block there with the editor's
 * typed-block commands, made for this page's meta key (`room-writes.ts`' `writeRetype`). It sends
 * no request of its own. Once the editor has taken it, the outline reads are read again once (R7,
 * `node-writes.ts`' `readAfterRoomWrite`), and the editing it opened ends with the focus on the
 * row, as Escape leaves it, which draws the new kind once a read answers it. A reader who acts
 * before the retype is written has moved on, and it is not written.
 */

/** One new row this outline made: the key of the row the focus was on as it was made, and how
 *  far its editing has come - asked for once the row is drawn (`starting`), asked for (`asked`,
 *  with the folded branches above it opened and its place named once where they kept it from being
 *  drawn), then under way in its row (`edited`), with `revealed` naming the row key last named for
 *  a placed row drawn past a parent's drawn children, and `caret` the offset its field opens its
 *  caret at: the start of the words Enter left after a field's caret, and the end of any other
 *  words the row opens with. */
interface Made {
  readonly origin: string | undefined;
  readonly caret?: number;
  phase: "asked" | "edited" | "starting";
  key?: string;
  revealed?: string;
  unfolded?: true;
}

/** A retype the node menu asked for (R5), until the caret its editing asked for goes into the row
 *  of key `key`: the node's read id, the kind and the attributes `placement.ts` gave, the schema
 *  the page gives the editor, and what the reader's first act since aborts. */
interface Retyping {
  readonly acts: AbortController;
  readonly attributes: RetypeAttributes;
  readonly key: string;
  readonly kind: RetypeKind;
  readonly node: string;
  readonly schema: BlockSchema;
}

/** The ProseMirror state module the editor's hold is built of (`loadEditsHold`), once loaded: the
 *  first character's write is made with it, in the key's own task. */
let proseState: typeof ProseMirrorState | undefined;

/** The drawn row of the new row `blockId`: its own, never a second row under another node. */
function drawnRowOf(
  rows: readonly DrawnRow[],
  blockId: string
): Extract<DrawnRow, { kind: "node" }> | undefined {
  return rows.find(
    (row): row is Extract<DrawnRow, { kind: "node" }> =>
      row.kind === "node" && row.node.id === blockId && !row.node.transcluded
  );
}

/** `place` as the outline draws it among the children of the row `under`: right after the row
 *  that its `after`, a node of `held`, is drawn in, named by the read id that row carries. The
 *  outline draws an ask and the block it was asked on in one row, read as the first of the two
 *  the read's walk reaches, so the block the place names can be drawn in a row read as the ask
 *  (`placement.ts`' `rowReadIds`); a row read as the node itself is the one it is drawn after. */
function drawnPlace(place: NewPlace, under: TreeNode, held: TreeAnswer | undefined): NewPlace {
  if (place.after === null || held === undefined) return place;
  for (const after of rowReadIds(held, place.after)) {
    const drawn = under.children.some(
      (child) => !child.transcluded && (child.readId ?? child.id) === after
    );
    if (drawn) return after === place.after ? place : { ...place, after };
  }
  return place;
}

/** Whether the new row `row`, left before its first character, waits for the room's editor all
 *  the same (R3): its field holds words the reader typed - Enter made a row below it, and took
 *  the editing there - and the editing is open on the issue's own fragment, whose editor writes
 *  the block of every waiting field as it is made (`MoveKeyBridge.handOver`). Any other row left
 *  before its first character goes. */
function waitsForRoom(
  row: NewRow,
  editing: EditedRow | undefined,
  client: QueryClient,
  issue: string
): boolean {
  return (
    row.field !== undefined &&
    row.words.trim() !== "" &&
    editing?.artifactId === heldRead(client, issue)?.tree
  );
}

/**
 * Graph's new rows and retypes for the outline of `issue` (Graph's alone: undefined anywhere else,
 * where nothing is set): sets `bridge`'s `fresh`, `write` and `caretIn`, starts the editing of each
 * row the menu or a key made once it is drawn, and drops each such row left before its first
 * character. Answers the room editor the node menu and the editor's keys take, over `newRows`, the
 * issue's new rows as the tree drew them (`useNewRows`).
 */
export function useNewRowEditing({
  body,
  bridge,
  closed,
  drawTo,
  edit,
  editing,
  holdFocus,
  issue,
  newRows,
  reader,
  reveal,
  root,
  rows,
  stopEditing,
  unfoldPath,
}: {
  /** The tree's own box, which the rows are found inside. */
  readonly body: RefObject<HTMLElement | null>;
  readonly bridge: MoveKeyBridge;
  /** The places of the rows the outline draws folded (`tree-fold.ts`' `OpenedBranches`). */
  readonly closed: ReadonlySet<string>;
  readonly drawTo: (place: string) => void;
  readonly edit: NodeEditing["edit"];
  readonly editing: EditedRow | undefined;
  /** Holds the outline's focus on the row of this key, as the focus coming to it does
   *  (`IssueTree.tsx`'s `holdFocus`): a new row is held from the render that draws it, and the
   *  focus moved into it after that commit draws no row again for it (this issue's R1). */
  readonly holdFocus: (row: string) => void;
  readonly issue: string | undefined;
  readonly newRows: readonly NewRow[];
  /** The reader, the author of each row they make. */
  readonly reader: string | undefined;
  readonly reveal: RowReveal | undefined;
  /** The tree the outline draws, its new rows among it. */
  readonly root: TreeNode;
  readonly rows: readonly DrawnRow[];
  readonly stopEditing: NodeEditing["stopEditing"];
  readonly unfoldPath: (above: readonly string[]) => void;
}): RowEditor | undefined {
  const client = useQueryClient();
  const made = useRef(new Map<string, Made>());
  // The key of the row a refused placing left the focus on, for the render that draws its node
  // where the server keeps it.
  const kept = useRef<string | undefined>(undefined);
  // The retype waiting for its caret, and what it reads as the editing goes on: the rows drawn,
  // the tree's own editing and the row it edits.
  const retyping = useRef<Retyping | undefined>(undefined);
  // What the latest drawing gave this hook, read at the act that needs it and held in no list of
  // deps: the editor it answers is one object while the outline draws the same issue, and so is
  // each row's `edit` (`row-edits.tsx`' `useRowEdits`, which makes every `RowEdit` again with the
  // editor). The drawn tree changes at each move, a delete and a refusal, and an act of the
  // editor's that read it through a dep list would make the editor anew at each of them.
  const latest = useRef({ edit, editing, root, rows, stopEditing });
  latest.current = { edit, editing, root, rows, stopEditing };
  // The schema the page gives the editor of the issue's documents, from what Graph's read answers
  // as `view_of`.
  const schema = editorBlockSchema(
    issue === undefined ? undefined : heldRead(client, issue)?.view_of
  );
  // The row the caret goes to the end of the text of once the room's editor is made: the row
  // before a new row Backspace took out of a field with no words (R3).
  const caretAtEnd = useRef<string | undefined>(undefined);

  /** The row of key `key` in the tree's box, or null where the outline draws none. */
  const rowOf = useCallback(
    (key: string | undefined) =>
      key === undefined
        ? null
        : (body.current?.querySelector<HTMLElement>(rowSelectorOf(key)) ?? null),
    [body]
  );

  /** The new row of `issue` the row of key `row` draws with a field of its own; undefined for
   *  every other row. */
  const fieldRow = useCallback(
    (row: string) =>
      issue === undefined
        ? undefined
        : newRowsOf(client, issue).find((each) => each.rowKey === row && each.field !== undefined),
    [client, issue]
  );

  /** Takes the new row `blockId` out of the drawing, the focus on the row of key `to` where it
   *  holds it - the row it was made from where none is named - as a row left before its first
   *  character goes (the effect below). */
  const dropRow = useCallback(
    (blockId: string, to: string | undefined) => {
      if (issue === undefined) return;
      const mine = made.current.get(blockId);
      const drawn = rowOf(mine?.key);
      const back = rowOf(to ?? mine?.origin);
      if (back !== null && drawn?.contains(document.activeElement) === true) moveToRow(back);
      made.current.delete(blockId);
      dropNewRow(client, issue, blockId);
    },
    [client, issue, rowOf]
  );

  /**
   * The outline's keys in the field of the new row `blockId` (R3), which act at once and reach
   * neither the field nor the page's keys: Tab, Shift+Tab, Alt+Shift+Up and Alt+Shift+Down are
   * drawn where they put the row and go after its placing, in press order (`bridge.take`); Enter
   * makes a new row below with the words after the caret, which leave this field once that row is
   * made (`newRow`) - the bridge may make none, and the field keeps its words and its caret then;
   * and Backspace in a field with no words takes the row out and puts the focus on the row before
   * it, whose caret goes to the end of its text once the room's editor is made (`bridge.caretIn`).
   * Escape is the editing's to hand here (`bridge.fieldKey`), and every other key is the field's
   * own.
   */
  const fieldKey = useCallback(
    (blockId: string, event: KeyboardEvent) => {
      if (issue === undefined || event.defaultPrevented) return;
      const at = newRowsOf(client, issue).find((each) => each.blockId === blockId);
      const held = newRowField(client, issue, blockId);
      const row = at?.rowKey;
      if (at?.field === undefined || held === undefined || row === undefined) return;
      const words = held.element.value;
      const caret = held.element.selectionStart;
      const move = moveKeyOf(event);
      if (move !== undefined) {
        event.preventDefault();
        // The row drawn under another key draws its field anew, with the words and the caret the
        // row holds (the effect below), so they are noted before the move is drawn.
        typeInNewRowField(client, issue, blockId, words, caret);
        bridge.take?.(row, move);
        return;
      }
      // A key held with Alt, Ctrl or Meta, and an input method's own, types in the field or does
      // nothing there, as it does in a row's editor (`node-caret.ts`' `heldOrComposing`).
      const plain = !(event.altKey || event.ctrlKey || event.metaKey || inputMethodKey(event));
      if (event.key === "Enter" && !event.shiftKey && plain) {
        event.preventDefault();
        bridge.take?.(row, "new_below", words.slice(caret));
        return;
      }
      if (event.key === "Backspace" && words === "" && plain) {
        event.preventDefault();
        const drawn = latest.current.rows;
        const mine = drawn.findIndex((each) => each.kind === "node" && rowKeyOf(each) === row);
        const before = drawn
          .slice(0, Math.max(mine, 0))
          .reverse()
          .find((each): each is Extract<DrawnRow, { kind: "node" }> => each.kind === "node");
        const to = before === undefined ? undefined : rowKeyOf(before);
        dropRow(blockId, to);
        if (before !== undefined && to !== undefined) {
          caretAtEnd.current = to;
          latest.current.edit(to, before.node);
        }
      }
    },
    [bridge, client, dropRow, issue]
  );

  // Each row this outline made, drawn now for the first time: its editing opens on it in this
  // render, and the outline holds the focus on it from this render (`holdFocus`), so the row,
  // the editing in it and the focus on it are drawn in one commit (this issue's R1). The focus
  // and the caret are moved into the drawn row in the effect below, which the commit has drawn
  // it for, and find the outline holding the row already, so no row is drawn again for them. A
  // row the drawing does not hold yet - a folded branch or a parent's drawn page hides its
  // place - stays `starting`, and that effect opens the way to it.
  if (issue !== undefined) {
    for (const [blockId, mine] of made.current) {
      if (mine.phase !== "starting") continue;
      const drawn = drawnRowOf(rows, blockId);
      if (drawn === undefined) continue;
      mine.phase = "asked";
      mine.key = rowKeyOf(drawn);
      // A row under a node that sits under more than one parent is drawn under its place, and
      // not under the block id it was made with (`rowKeyOf`): the store hears that key before the
      // editing opens on it, and hears nothing of the key it holds already (`nameNewRow`).
      nameNewRow(client, issue, blockId, mine.key);
      holdFocus(mine.key);
      edit(mine.key, drawn.node);
    }
  }

  // A placed node: its row leaves the new rows once the PATCH is taken, and the outline draws the
  // node where the answer put it in the held read. Where that is under another key than the row
  // edited - a place the answer gives other than the one the row stood at - the editing follows
  // the node's own row there in this render, with the document's one editor and the caret where
  // the reader had it, as after a taken move (`move-keys.ts`), before the tree's drop rule reads
  // the edited row as gone and ends the editing (`IssueTree.tsx`). A refused placing lets its row
  // go first (below).
  if (issue !== undefined && editing !== undefined) {
    for (const [blockId, mine] of made.current) {
      if (mine.phase !== "edited" || mine.key !== editing.row) continue;
      if (newRows.some((row) => row.blockId === blockId)) continue;
      if (rows.some((row) => row.kind === "node" && rowKeyOf(row) === mine.key)) continue;
      const drawn = drawnRowOf(rows, blockId);
      if (drawn !== undefined) {
        const from = mine.key;
        mine.key = rowKeyOf(drawn);
        bridge.follow?.(from, mine.key);
        continue;
      }
      // The placed node stands in the tree but no row draws it yet: a folded branch above it or a
      // parent's drawn page ("N more rows") hides it. Unfold and name its place in this render so
      // the next draws it before the drop rule ends the editing.
      const path = ownPathTo(root, blockId);
      if (path === undefined) continue;
      const trail = path.slice(0, -1).map((above) => above.id);
      const to = placeOf(trail, blockId);
      if (placesAlong(trail).some((place) => closed.has(place))) unfoldPath(trail);
      if (mine.revealed !== to) {
        mine.revealed = to;
        drawTo(to);
      }
    }
  }

  bridge.fresh =
    issue === undefined
      ? undefined
      : (row) => newRowsOf(client, issue).some((each) => each.rowKey === row);
  bridge.write =
    issue === undefined
      ? undefined
      : (row, words, view) => {
          const at = newRowsOf(client, issue).find((each) => each.rowKey === row);
          // A first key that types no word - a space - writes no block, which would be empty.
          if (at?.stage !== "drawn" || words.trim() === "" || proseState === undefined) {
            return false;
          }
          if (!writeNewBlock(view, proseState, at.blockId, words)) return false;
          typeNewRow(client, issue, at.blockId, words);
          return true;
        };
  bridge.handOver =
    issue === undefined
      ? undefined
      : (row, _blockId, view) => {
          const at = fieldRow(row);
          if (at === undefined) return undefined;
          const held = newRowField(client, issue, at.blockId);
          // An input method's composition ends in the field before the editor takes its words:
          // the field keeps them, and the row is looked at again as it ends (`composing`).
          if (held?.composing === true) return "waits";
          if (proseState === undefined) {
            void loadEditsHold().then(([state]) => {
              proseState = state;
              bridge.look?.();
            }, undefined);
            return "waits";
          }
          // Every row that holds a field writes its block now, in the order the rows were made
          // and this one last, so the caret ends in it: a row Enter left behind as it made this
          // one, and one the reader escaped with words in it, wait for this editor as this row
          // does. A field with no words writes nothing, and its row takes the caret with no block
          // drawn, as a new row made with the room open does: the reader's first character writes
          // its block (`bridge.write`).
          const fields = newRowsOf(client, issue).filter((each) => each.field !== undefined);
          for (const each of [...fields.filter((one) => one.blockId !== at.blockId), at]) {
            const field = newRowField(client, issue, each.blockId);
            const words = field?.element.value ?? each.words;
            const caret = field?.element.selectionStart ?? each.caret ?? words.length;
            if (
              words.trim() !== "" &&
              writeNewBlock(view, proseState, each.blockId, words, caret)
            ) {
              typeNewRow(client, issue, each.blockId, words);
              if (each.blockId === at.blockId && at.escaped !== true) view.focus();
            }
            closeNewRowField(client, issue, each.blockId);
          }
          return at.escaped === true ? "ended" : "taken";
        };
  bridge.fieldKey =
    issue === undefined
      ? undefined
      : (row, event) => {
          const at = fieldRow(row);
          const held = at === undefined ? undefined : newRowField(client, issue, at.blockId);
          if (at === undefined || held === undefined) return false;
          if (!(event.target instanceof Node) || !held.element.contains(event.target)) return false;
          event.preventDefault();
          const words = held.element.value;
          // Escape with no words takes the row out, as a row left before its first character
          // goes, and the focus goes back to the row it was made from.
          if (words.trim() === "") {
            dropRow(at.blockId, undefined);
            return true;
          }
          // With words it lets the caret go and keeps the row: the room writes its block with
          // those words when its editor is made (`handOver`).
          typeInNewRowField(client, issue, at.blockId, words, held.element.selectionStart);
          leaveNewRowField(client, issue, at.blockId);
          held.element.blur();
          rowOf(row)?.focus();
          return true;
        };
  bridge.unheld =
    issue === undefined
      ? undefined
      : (row) => {
          const at = fieldRow(row);
          if (at === undefined || at.stage !== "drawn") return;
          const held = newRowField(client, issue, at.blockId);
          const words = held?.element.value ?? at.words;
          keepUnopenedNewRow(client, issue, {
            ask: {
              ...(at.author === undefined ? {} : { author: at.author }),
              blockId: at.blockId,
              entry: at.entry,
              field: true,
              from: at.from,
              ...(at.line === undefined ? {} : { line: at.line }),
              parent: at.parent,
              place: at.place,
              under: at.under,
              words,
            },
            origin: made.current.get(at.blockId)?.origin,
          });
        };
  bridge.caretIn =
    issue === undefined
      ? undefined
      : (row, blockId, view) => {
          // The row before a new row Backspace took out of a field with no words takes the caret
          // at the end of its text (R3), where the editing has just put it at the block's start.
          if (caretAtEnd.current === row) {
            caretAtEnd.current = undefined;
            if (proseState !== undefined) caretAtBlockEnd(view, proseState, blockId);
          }
          const asked = retyping.current;
          if (asked?.key !== row) return;
          retyping.current = undefined;
          // The editor library's typed-block commands sit behind the editor's own `import()`
          // (`doc/editor.ts`), loaded already where a row's editor has been made of it.
          const commands = importWhenOnline(() => import("@legion/proof-editor"));
          void Promise.all([loadEditsHold(), commands]).then(
            ([[state], { createTypedBlockCommands: create }]) => {
              // A reader who acted since the retype was asked has moved on from it.
              const movedOn = asked.acts.signal.aborted;
              asked.acts.abort();
              if (movedOn) return;
              const { attributes, kind, node, schema: given } = asked;
              if (writeRetype(view, state, create, given, blockId, kind, attributes)) {
                readAfterRoomWrite(client, issue, node);
              }
              // The editing the retype opened ends with the focus on the row, as Escape leaves it.
              if (latest.current.editing?.row !== row) return;
              const drawn = body.current?.querySelector<HTMLElement>(rowSelectorOf(row));
              if (drawn?.contains(document.activeElement) === true) {
                (document.activeElement as HTMLElement | null)?.blur();
                drawn.focus();
              }
              latest.current.stopEditing();
            },
            () => asked.acts.abort()
          );
        };

  const retype = useCallback(
    (node: string, kind: RetypeKind, attributes: RetypeAttributes) => {
      // The node's own row, never a second row under another node: by the read id the read gives
      // it, or by the block id of a new row the read holds none of (`RowEditor.readIdOf`).
      const row = latest.current.rows.find(
        (each): each is Extract<DrawnRow, { kind: "node" }> =>
          each.kind === "node" &&
          !each.node.transcluded &&
          (each.node.readId ?? each.node.id) === node
      );
      if (row === undefined) return;
      const key = rowKeyOf(row);
      retyping.current?.acts.abort();
      retyping.current = { acts: abortOnReaderAct(), attributes, key, kind, node, schema };
      latest.current.edit(key, row.node);
    },
    [schema]
  );

  const newRow = useCallback(
    (
      node: string,
      entry: NewEntry,
      place: NewPlace,
      line: PlaceLine | undefined,
      words?: string
    ) => {
      if (issue === undefined) return;
      // The read the verdicts read, the new rows drawn in it, so a row made from a new row not
      // placed yet finds that row's parent where its row is drawn (this issue's R1).
      const held = drawnWithNewRows(client, issue);
      const parent =
        entry === "new_under" ? node : held?.nodes?.find((each) => each.id === node)?.parent?.id;
      // The row is drawn under the row the tree draws its place's parent in, found from the own
      // row of the node it is made from, by the drawn id that the read's `parent` need not share:
      // the node the read gives that read id, or a new row named by its block id while the read
      // holds none of it (`RowEditor.readIdOf`); and right after the row its place names there.
      // The tree is the one the outline draws as the row is made, read here through `latest`.
      const path = ownPathWhere(latest.current.root, (each) => (each.readId ?? each.id) === node);
      const under = (entry === "new_under" ? path : path?.slice(0, -1))?.at(-1);
      if (parent === undefined || under === undefined) return;
      // Made by Enter in the field of the new row `node` with the words after its caret: they leave
      // that field, and its stored words, now that this row is made with them, where the field
      // still ends with them.
      const source = newRowField(client, issue, node)?.element;
      if (words !== undefined && source?.value.endsWith(words) === true) {
        const kept = source.value.slice(0, source.value.length - words.length);
        source.value = kept;
        typeInNewRowField(client, issue, node, kept, kept.length);
      }
      const blockId = crypto.randomUUID();
      const from = document.activeElement?.closest<HTMLElement>("[data-node-row]") ?? null;
      const origin = body.current?.contains(from) === true ? from?.dataset.rowKey : undefined;
      // Enter in a field makes this row with the words after its caret, where the caret opens.
      made.current.set(blockId, {
        origin,
        phase: "starting",
        ...(words === undefined ? {} : { caret: 0 }),
      });
      void loadEditsHold().then(
        ([state]) => {
          proseState = state;
        },
        // The row's editing answers for a hold that did not load (`useNodeEditing.ts`).
        () => undefined
      );
      const author: Actor | undefined =
        reader === undefined ? undefined : { id: reader, kind: "user" };
      // A row made where no editor of the issue's own fragment is drawn draws a field of its own
      // and takes the reader's typing there at once (R3): where none is drawn at all, and where the
      // one drawn is another document's - Enter at the end of a statement of the spec - which the
      // row's editing lets go of for a room that may still be opening. One made with that
      // fragment's editor open - Enter at the end of its block, a pick on a row being edited in it -
      // takes the caret in that editor, as it does today.
      const field =
        body.current !== null &&
        (editableIn(body.current) === null ||
          latest.current.editing?.artifactId !== heldRead(client, issue)?.tree);
      drawNewRow(client, issue, {
        ...(author === undefined ? {} : { author }),
        blockId,
        entry,
        ...(field ? { field: true } : {}),
        from: node,
        ...(line === undefined ? {} : { line }),
        parent,
        place: drawnPlace(place, under, held),
        under: under.id,
        ...(words === undefined ? {} : { words }),
      });
    },
    [body, client, issue, reader]
  );

  // Each render: the focus a refused placing's move dropped comes back to its row, each new row
  // the render before drew takes the focus and its caret, and each left before its first
  // character goes.
  useEffect(() => {
    if (issue === undefined) return;
    const keep = rowOf(kept.current);
    kept.current = undefined;
    if (keep !== null && focusOnDocument()) moveToRow(keep);
    for (const [blockId, mine] of made.current) {
      const row = newRows.find((each) => each.blockId === blockId);
      if (row === undefined) {
        made.current.delete(blockId);
        continue;
      }
      const left = () => {
        const origin = rowOf(mine.origin);
        if (rowOf(mine.key)?.contains(document.activeElement) === true && origin !== null) {
          moveToRow(origin);
        }
        made.current.delete(blockId);
        dropNewRow(client, issue, blockId);
      };
      if (mine.phase === "starting") {
        // No row of the drawing holds it (the render above takes every drawn one): a folded
        // branch above the row's place, or a parent's drawn page ("N more rows"), is opened
        // once; a place the outline draws nowhere - outside the zoom - takes no row.
        const path = ownPathTo(root, blockId);
        if (mine.unfolded === undefined && path !== undefined) {
          const above = path.slice(0, -1).map((each) => each.id);
          const to = placeOf(above, blockId);
          if (placesAlong(above).some((place) => closed.has(place))) unfoldPath(above);
          drawTo(to);
          mine.unfolded = true;
        } else {
          left();
        }
        continue;
      }
      if (mine.phase === "asked" && editing?.row === mine.key) {
        // The commit that drew the row opened its editing on it (the render above): the focus
        // goes into it now, where the outline holds it already, and the caret with it.
        const element = rowOf(mine.key);
        mine.phase = "edited";
        // A row drawn with a field of its own takes the focus in the field itself, in one move -
        // never the row and then the field, which would reach the row's `onFocus` twice - and the
        // caret there: at the start of the words Enter left after its own caret, else at their
        // end, so the reader types at once. The pick opens the room all the same, and the editor
        // made of it takes those words and that caret (R3, `bridge.handOver`). The row places
        // itself on screen as the outline's hold draws it focused (`useRowOnScreen`).
        const field = element?.querySelector<HTMLTextAreaElement>(`[${NEW_ROW_FIELD_ATTRIBUTE}]`);
        if (field !== null && field !== undefined) {
          caretInField(field, mine.caret ?? field.value.length);
        } else if (element !== null && !element.contains(document.activeElement)) {
          moveToRow(element);
        }
        continue;
      }
      // A move key drew the row under another key: the row's key follows it there, as the
      // editing does (`move-keys.ts`), so its field and its first character are still this row's
      // (`bridge.fresh`). The row's own element is new, and so is its field: the caret goes back
      // into it where the reader had it, the focus having fallen to the page as the old element
      // left it.
      const drawn = drawnRowOf(rows, blockId);
      const key = drawn === undefined ? undefined : rowKeyOf(drawn);
      if (key !== undefined) {
        mine.key = key;
        // A row under a node that sits under more than one parent is drawn under its place and
        // not under the block id the row was made with, which the store hears of here; a key the
        // store holds already tells nothing (`nameNewRow`).
        nameNewRow(client, issue, blockId, key);
      }
      if (editing?.row === mine.key) {
        mine.phase = "edited";
        const field = rowOf(mine.key)?.querySelector<HTMLTextAreaElement>(
          `[${NEW_ROW_FIELD_ATTRIBUTE}]`
        );
        if (field !== null && field !== undefined && focusOnDocument()) {
          caretInField(field, row.caret ?? field.value.length);
        }
      } else if (row.stage === "drawn" && !waitsForRoom(row, editing, client, issue)) {
        // Edited and left, or never edited - a row its editing refused.
        left();
      }
    }
  });

  // A placing `PATCH` that was not taken: the row is no longer this outline's to follow (above),
  // and the focus on it goes with its node to where the server keeps it (`RowReveal.kept`), or
  // comes back to its row where a move drew it elsewhere under the same key (above).
  useEffect(() => {
    if (issue === undefined) return;
    return subscribeRefusedPlacings(client, issue, (node, blockId) => {
      made.current.delete(blockId);
      const focused = document.activeElement?.closest<HTMLElement>("[data-node-row]");
      if (focused?.dataset.nodeId !== blockId) return;
      kept.current = focused.dataset.rowKey;
      reveal?.kept(node);
    });
  }, [client, issue, reveal]);

  // The outline going takes each row it made and nobody has typed in with it.
  useEffect(() => {
    const mine = made.current;
    return () => {
      if (issue === undefined) return;
      for (const blockId of mine.keys()) {
        const row = newRowsOf(client, issue).find((each) => each.blockId === blockId);
        if (row?.stage === "drawn") dropNewRow(client, issue, blockId);
      }
    };
  }, [client, issue]);
  // The outline going takes with it a retype still waiting for its caret.
  useEffect(() => () => retyping.current?.acts.abort(), []);

  // What the field of a new row draws and does (`row-edits.tsx`' `NewRowFieldActs`): one object
  // while the outline draws the same issue, so a row drawn again holds the same field.
  const field = useMemo<NewRowFieldActs>(
    () => ({
      composing: (blockId, open) => {
        if (issue === undefined) return;
        const held = newRowField(client, issue, blockId);
        if (held === undefined) return;
        held.composing = open;
        // The editor made while a composition was open takes the field's words once it ends.
        if (!open) bridge.look?.();
      },
      hold: (blockId, element) => {
        if (issue !== undefined) holdNewRowField(client, issue, blockId, element);
      },
      key: fieldKey,
      of: (node) => {
        if (issue === undefined) return undefined;
        const row = newRowsOf(client, issue).find((each) => each.blockId === node.id);
        return row?.field === undefined ? undefined : { blockId: row.blockId, words: row.words };
      },
      typed: (blockId, words, caret) => {
        if (issue !== undefined) typeInNewRowField(client, issue, blockId, words, caret);
      },
    }),
    [bridge, client, fieldKey, issue]
  );

  // The editor reads the issue's new rows from their store as it is asked (`newRowsOf`), as
  // `field` does, and holds none of them: it is one object while the outline draws the same issue,
  // so a pick of a new row hands no row a new `edit` (`row-edits.tsx`' `useRowEdits`), and draws
  // no row's card again but the new row's and the picked row's (`NodeRow.tsx`' `RowCard`). A new
  // row's own card is drawn again at each change of it while the read holds no node of it, which
  // makes its node anew (`new-rows.ts`' `withNewRows`); a row's line and the focused row's menu
  // read the store again as it changes (`subscribe`).
  return useMemo(() => {
    if (issue === undefined) return undefined;
    // Graph's held read with the new rows, made once for each answer while the rows stand: every
    // row of the outline reads it on each draw (`RowMenu.tsx`' `RowMenuPlace`).
    const views = new WeakMap<
      TreeAnswer,
      { readonly rows: readonly NewRow[]; readonly view: TreeAnswer }
    >();
    const editor: RowEditor = {
      field,
      held: (answer) => {
        const rows = newRowsOf(client, issue);
        const drawn = views.get(answer);
        if (drawn?.rows === rows) return drawn.view;
        const view = heldWithNewRows(answer, rows);
        views.set(answer, { rows, view });
        return view;
      },
      kinds: retypeKinds(schema),
      lineOf: (node) =>
        unopenedNewRowLine(client, issue, node.readId ?? node.id) ??
        newRowLine(newRowsOf(client, issue), node.id),
      newRow,
      readIdOf: (id) =>
        newRowsOf(client, issue).some((row) => row.blockId === id) ? id : undefined,
      retype,
      rowAgain: (node) => {
        const from = node.readId ?? node.id;
        const kept = unopenedNewRow(client, issue, from);
        if (kept === undefined) return undefined;
        return () => {
          dropUnopenedNewRow(client, issue, from);
          made.current.set(kept.ask.blockId, { origin: kept.origin, phase: "starting" });
          void loadEditsHold().then(([state]) => {
            proseState = state;
          }, undefined);
          drawNewRow(client, issue, kept.ask);
        };
      },
      subscribe: (listener) => subscribeNewRows(client, listener),
      unplaced: (node) => newRowUnplaced(newRowsOf(client, issue), heldRead(client, issue), node),
    };
    return editor;
  }, [client, field, issue, newRow, retype, schema]);
}

/** Puts the caret in a new row's `field` at `at`, taking the focus into the field itself where it
 *  is not there, in one move. */
function caretInField(field: HTMLTextAreaElement, at: number): void {
  if (document.activeElement !== field) field.focus({ preventScroll: true });
  field.setSelectionRange(at, at);
}
