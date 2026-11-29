import { type RefObject, useEffect, useMemo, useRef, useState } from "react";

import type { TreeNode } from "../issue-tree";
import { focusIsLoose, rowSelectorOf } from "../tree-focus";
import { placeOf } from "../tree-fold";
import { rowKeyOf } from "../tree-keys";
import { abortOnReaderAct } from "../useNodeEditing";
import { moveToRow, takeToRow } from "../useTreeKeymap";
import { ownPathTo } from "./own-path";
import type { RowDelete, RowReveal } from "./row-edits";

/** What the outline waits for to take the reader to a row of a node `id` (`TreeNode.id`): a move
 *  that was taken, until the outline draws the node under a row read as one of `parents`, the read
 *  ids that name its new parent's row (`moved`); a write of the node that was refused or dropped,
 *  each time the outline draws the node's own row at another place, or under another key, than
 *  the row the focus is on stands at and under (`kept`: `at`, the place of the node's own row
 *  `tree-fold.ts`' `placeOf` gives, and `from`, that row's key, which a node drawn at one place
 *  keeps through a move); then the key of the row that takes the focus once it is drawn, where it
 *  stands, and the node it goes on following there where it came from `kept` (`focus`). */
type Pending =
  | { readonly kind: "moved"; readonly id: string; readonly parents: readonly string[] }
  | { readonly kind: "kept"; readonly id: string; readonly at: string; readonly from: string }
  | {
      readonly kind: "focus";
      readonly key: string;
      readonly at: string;
      readonly kept?: string;
    };

interface DeleteWatch extends RowDelete {
  readonly update: (root: TreeNode) => void;
}

const NODE_ROW = "[data-node-row]";

/** The node the tree read gives the read id `readId`, in the tree under `node`. */
function nodeOfRead(node: TreeNode, readId: string): TreeNode | undefined {
  if (node.readId === readId) return node;
  for (const child of node.children) {
    const found = nodeOfRead(child, readId);
    if (found !== undefined) return found;
  }
  return undefined;
}

/**
 * How Graph's node menu (`graph-edit/RowMenu.tsx`) takes the reader to a row of the outline
 * (`IssueTree.tsx`, whose `body`, `reach`, `root` and `unfoldPath` these are).
 *
 * After a taken move (R4), the outline is drawn from the held read the move's answer was written
 * into, in a render after the answer. So `moved` waits for the tree that draws the node under its
 * new parent. After a write of the node that was refused or dropped, with the focus on the node's
 * row (R8, and this issue's R2: the focus stays where it was), `kept` follows the node's own row
 * to each other key the outline draws it under: a move drawn at its new place from its press
 * moves back to its held place in the render of its refusal, and where the refusal was a
 * `412 PRECONDITION_FAILED` the read after it moves the row once more, where the server holds it,
 * under another parent. It never waits for a read that lacks the node, whose row's focus the
 * outline's drop rule gives the nearest row, as for every drop. In the render that draws the
 * node's row, the row takes the focus as a key's move gives it, and is brought on screen in the
 * frame after that render (`takeToRow`), before the drop rule, which runs after this in the same
 * commit and leaves a focus a row holds where it is; where a folded branch above it or a parent's
 * drawn page ("N more rows", part T's R15) keeps the
 * row from being drawn, every branch above the node's own row is unfolded (`unfoldPath`, the
 * reader's folds otherwise as they left them) and the row's place is named (`drawTo`), and the
 * row takes the focus in the next render, which draws it. The row a move takes out of the tree
 * drops the focus meanwhile, which the drop rule gives the nearest row; the node's row takes it
 * back. The reader's first act since lets it go, so a reader who moved on stays where they went.
 *
 * A delete confirm remembers where its row was drawn before it took focus. At the confirm's press,
 * which takes the row out of the drawing (this issue's R1), it checks again after the dialog
 * restores focus, and where the row is still drawn the same check runs when the outline next
 * changes, which hands the focus to the nearest row once the row is gone. Neither path depends on
 * the outline's `heldRow`.
 *
 * `toRow` takes the reader to the row of a node by its read id, as the outline's keys do
 * (`reach`: the row where it is drawn, else the path to it unfolded and drawn).
 */
export function useRowReveal({
  body,
  drawTo,
  reach,
  root,
  unfoldPath,
}: {
  readonly body: RefObject<HTMLElement | null>;
  readonly drawTo: (place: string) => void;
  readonly reach: (id: string) => void;
  readonly root: TreeNode;
  readonly unfoldPath: (above: readonly string[]) => void;
}): RowReveal {
  // What the hook waits for, in a ref: the landing itself - the focus on the row, the wait ended
  // or moved on - changes nothing the outline draws, so it sets no state and the outline draws no
  // commit of its own for it (R1). `asked` asks the effect again where no change of the tree
  // would: at the start of a wait, and where a fold was opened to draw the row. Each rides in the
  // batch of a change that is drawn anyway - the store's at the press or at the answer, and the
  // fold's - so neither adds a commit.
  const pending = useRef<Pending | undefined>(undefined);
  const [asked, setAsked] = useState(0);
  const acts = useRef<AbortController | undefined>(undefined);
  const deleting = useRef<DeleteWatch | undefined>(undefined);
  useEffect(
    () => () => {
      acts.current?.abort();
      deleting.current?.cancel();
    },
    []
  );
  // `asked` is in the list below and in no line of this effect: it is the tick that asks the
  // effect again where no change of the tree does - the start of a wait, and a fold opened to
  // draw the row.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the tick above
  useEffect(() => {
    deleting.current?.update(root);
    const waiting = pending.current;
    if (waiting === undefined) return;
    const rowOf = (key: string) => body.current?.querySelector<HTMLElement>(rowSelectorOf(key));
    // The node's row, drawn as `key` at the place `at`, takes the focus; the row of a write
    // refused or dropped (`kept`, its node's id) is followed on from there, to each other place
    // and key it is drawn at.
    const land = (row: HTMLElement, at: string, key: string, kept: string | undefined) => {
      if (kept === undefined) {
        acts.current?.abort();
        pending.current = undefined;
      } else {
        pending.current = { at, from: key, id: kept, kind: "kept" };
      }
      takeToRow(row);
    };
    if (waiting.kind === "focus") {
      const row = rowOf(waiting.key);
      if (row !== null && row !== undefined) {
        land(row, waiting.at, waiting.key, waiting.kept);
        return;
      }
      acts.current?.abort();
      pending.current = undefined;
      return;
    }
    const path = ownPathTo(root, waiting.id);
    const node = path?.at(-1);
    const parent = path?.at(-2);
    if (path === undefined || node === undefined || parent === undefined) {
      // A read that lacks the node: its row leaves, and the drop rule gives the focus on.
      if (waiting.kind === "kept") {
        acts.current?.abort();
        pending.current = undefined;
      }
      return;
    }
    const trail = path.slice(0, -1).map((above) => above.id);
    // The outline draws the node at more than one place where a node on the path down to it sits
    // under more than one parent, and those rows are told apart by their place alone
    // (`tree-fold.ts`' `shared`); every other row is told apart by its node.
    const shared = path.some((one) => one.alsoUnder.length > 0);
    const key = rowKeyOf({ kind: "node", level: path.length, node, shared, trail });
    // Where the node's own row stands, which a move changes whatever its key: the key of a node
    // the drawing holds at one place is that node's own id, and a move leaves it as it is.
    const at = placeOf(trail, node.id);
    // The issue is the tree's root, which the read names by its key, its `TreeNode.id`.
    if (waiting.kind === "moved" && !waiting.parents.includes(parent.readId ?? parent.id)) return;
    if (waiting.kind === "kept" && at === waiting.at && key === waiting.from) return;
    const kept = waiting.kind === "kept" ? waiting.id : undefined;
    const row = rowOf(key);
    if (row !== null && row !== undefined) {
      land(row, at, key, kept);
      return;
    }
    // The row is not drawn: the fold above it is opened and its place named, and the effect is
    // asked again in that same batch, since the tree it reads is the tree it read.
    unfoldPath(trail);
    // `drawTo` names the row by its place, which is what the drawing reads (`IssueTree.tsx`).
    drawTo(at);
    pending.current = { at, key, kind: "focus", ...(kept === undefined ? {} : { kept }) };
    setAsked((held) => held + 1);
  }, [asked, body, drawTo, root, unfoldPath]);
  const latest = useRef({ body, reach, root });
  latest.current = { body, reach, root };
  return useMemo((): RowReveal => {
    const wait = (next: Pending) => {
      acts.current?.abort();
      acts.current = abortOnReaderAct(() => {
        pending.current = undefined;
      });
      pending.current = next;
      setAsked((held) => held + 1);
    };
    return {
      deleting: (readId) => {
        deleting.current?.cancel();
        const tree = latest.current.body.current;
        const row = document.activeElement?.closest<HTMLElement>(NODE_ROW);
        if (tree === null || row?.dataset.nodeReadId !== readId || !tree.contains(row)) return;
        const key = row.dataset.rowKey;
        let index = [...tree.querySelectorAll<HTMLElement>(NODE_ROW)].indexOf(row);
        let reader: AbortController | undefined;
        const watch: DeleteWatch = {
          cancel: () => {
            reader?.abort();
            if (deleting.current === watch) deleting.current = undefined;
          },
          gone: () => {
            if (deleting.current !== watch) return;
            reader = abortOnReaderAct(watch.cancel);
            watch.update(latest.current.root);
          },
          update: (drawnRoot) => {
            const rows = [...tree.querySelectorAll<HTMLElement>(NODE_ROW)];
            const at = rows.findIndex((row) => row.dataset.rowKey === key);
            if (at >= 0) index = at;
            if (reader === undefined) return;
            const loose = focusIsLoose(tree);
            if (
              !loose &&
              document.activeElement?.closest<HTMLElement>(NODE_ROW)?.dataset.nodeReadId !== readId
            ) {
              watch.cancel();
              return;
            }
            if (at >= 0 || nodeOfRead(drawnRoot, readId) !== undefined) return;
            watch.cancel();
            // As in IssueTree, use the row now at that index, or the last row if it was at the end.
            const nearest = rows[Math.min(index, rows.length - 1)];
            if (nearest !== undefined && loose) moveToRow(nearest);
          },
        };
        deleting.current = watch;
        return watch;
      },
      kept: (readId) => {
        const id = nodeOfRead(latest.current.root, readId)?.id;
        const focused = document.activeElement?.closest<HTMLElement>(NODE_ROW);
        const from = focused?.dataset.rowKey;
        // Only the focus on a row of the node is kept: a reader who moved it elsewhere keeps it
        // where they put it.
        if (id === undefined || from === undefined || focused?.dataset.nodeId !== id) return;
        if (latest.current.body.current?.contains(focused) !== true) return;
        // Where the node's own row stands now, which the wait follows from (`Pending`).
        const path = ownPathTo(latest.current.root, id);
        if (path === undefined) return;
        const at = placeOf(
          path.slice(0, -1).map((above) => above.id),
          id
        );
        wait({ at, from, id, kind: "kept" });
      },
      moved: (id, parents) => wait({ id, kind: "moved", parents }),
      toRow: (node) => {
        const found = nodeOfRead(latest.current.root, node);
        if (found !== undefined) latest.current.reach(found.id);
      },
    };
  }, []);
}
