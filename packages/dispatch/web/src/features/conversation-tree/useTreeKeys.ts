import { useEffect, useRef } from "react";

import { ASK_OPTION_KEYS } from "../inbox/option-digits";
import { appKeymap, type KeyBinding, useKeymap } from "../shell/keymap";
import { quotableSelection, useSelectionBarKeys } from "../threads/quote-reply";
import { type AssembledTree, isProposalKind, isRemoved, type TreeRow } from "./assemble";
import { ANSWERING } from "./TreeAnswer";
import { zoomAbove } from "./tree-zoom";
import type { NodeActs } from "./useNodeActs";

export const TREE_SCOPE = "tree";

/** Every letter, small and capital: the prototype keeps each letter typed on a row in the tree. */
const LETTERS: readonly string[] = [..."abcdefghijklmnopqrstuvwxyz"].flatMap((letter) => [
  letter,
  `Shift+${letter.toUpperCase()}`,
]);

export interface TreeKeys {
  readonly acts: Pick<NodeActs, "accept" | "reject" | "say" | "undo" | "undoSteps">;
  readonly editing: false | "proposal" | "own";
  readonly enter: () => void;
  readonly folded: ReadonlySet<string>;
  readonly leave: () => void;
  /** Saves the words of the reader's own row and starts a new row after it. */
  readonly next: () => void;
  readonly list: HTMLElement | null;
  readonly option: (key: string) => boolean;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly select: (id: string) => void;
  readonly selected: string | null;
  readonly shown: readonly string[];
  readonly startEdit: (row: TreeRow) => void;
  readonly toggleFold: (id: string, open?: boolean) => void;
  readonly tree: AssembledTree;
  readonly moveRow: (id: string, way: "indent" | "outdent") => void;
  readonly zoom: string | null;
  readonly zoomTo: (id: string | null) => void;
}

function inAnswer(): boolean {
  return document.activeElement?.closest(`[${ANSWERING}]`) != null;
}

/** Inside an answer form the tree's own keys stand aside for the form's; a fallback, which takes
    only the keys nobody else uses, stays on, so a letter typed on an option stays in the tree. */
export function treeBindings(keys: () => TreeKeys): KeyBinding[] {
  return rowBindings(keys).map((binding) => ({
    ...binding,
    when: () => (binding.fallback === true || !inAnswer()) && (binding.when?.() ?? true),
  }));
}

function rowBindings(keys: () => TreeKeys): KeyBinding[] {
  const current = (): TreeRow | undefined => {
    const { selected, tree } = keys();
    return selected === null ? undefined : tree.rows.get(selected);
  };
  const step = (by: number) => {
    const { selected, shown, select } = keys();
    if (shown.length === 0) return;
    const at = selected === null ? -1 : shown.indexOf(selected);
    const next = at === -1 ? 0 : Math.min(shown.length - 1, Math.max(0, at + by));
    const id = shown[next];
    if (id !== undefined) select(id);
  };
  /** The next row of the whole tree that answers the test, from the row the reader is on, round
      to the top and back: the prototype's nextWhere. A folded or zoomed-out row is unfolded. With
      no such row the key does nothing and says nothing. */
  const goTo = (wanted: (row: TreeRow) => boolean) => {
    const { select, selected, tree, zoomTo } = keys();
    const order = tree.order;
    const at = selected === null ? -1 : order.indexOf(selected);
    const found =
      order.slice(at + 1).find((id) => {
        const row = tree.rows.get(id);
        return row !== undefined && wanted(row);
      }) ??
      order.slice(0, at + 1).find((id) => {
        const row = tree.rows.get(id);
        return row !== undefined && wanted(row);
      });
    if (found === undefined) return;
    clearWords();
    const { folded, toggleFold, zoom } = keys();
    for (let up = tree.rows.get(found)?.parent; up != null; up = tree.rows.get(up)?.parent) {
      if (folded.has(up)) toggleFold(up, true);
    }
    if (zoom !== null && zoom !== found) {
      const inside = (() => {
        for (let up = tree.rows.get(found)?.parent; up != null; up = tree.rows.get(up)?.parent) {
          if (up === zoom) return true;
        }
        return false;
      })();
      if (!inside) zoomTo(null);
    }
    select(found);
    requestAnimationFrame(() => select(found));
  };
  const waiting = (): TreeRow | undefined => {
    const row = current();
    return row !== undefined &&
      keys().maySettle &&
      isProposalKind(row.kind) &&
      row.state === "proposed"
      ? row
      : undefined;
  };
  /** Words a refused move left on the row go when a key moves the reader. */
  const clearWords = () => {
    const { acts, selected } = keys();
    if (selected !== null) acts.say(selected, undefined);
  };
  return [
    {
      effect: "moves the reader",
      id: "tree-zoom-in",
      keys: ".",
      label: "Zoom into the row",
      palette: false,
      run: () => {
        const { selected, tree, zoom, zoomTo } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        if (zoom === selected) return;
        clearWords();
        zoomTo(selected);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-zoom-out",
      keys: ",",
      label: "Zoom back out one level",
      run: () => {
        const { tree, zoom, zoomTo } = keys();
        if (zoom === null) return;
        clearWords();
        zoomTo(zoomAbove(tree, zoom));
      },
    },
    {
      effect: "moves nothing",
      id: "tree-indent",
      keys: "Tab",
      label: "Put the row under the one above it",
      palette: false,
      run: () => {
        const { moveRow, selected, tree } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        moveRow(selected, "indent");
      },
    },
    {
      effect: "moves nothing",
      id: "tree-outdent",
      keys: "Shift+Tab",
      label: "Put the row out, under its parent's parent",
      palette: false,
      run: () => {
        const { moveRow, selected, tree } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        moveRow(selected, "outdent");
      },
    },
    {
      effect: "moves the reader",
      id: "tree-next-waiting",
      keys: "n",
      label: "Next proposal that waits for you",
      run: () => {
        const { maySettle } = keys();
        goTo((row) => maySettle && isProposalKind(row.kind) && row.state === "proposed");
      },
    },
    {
      effect: "moves the reader",
      id: "tree-next-question",
      keys: "q",
      label: "Next open question",
      /** While words stand selected, q quotes them, as it does everywhere else in Dispatch. */
      when: () => quotableSelection() === null,
      run: () =>
        goTo(
          (row) =>
            row.kind === "question" &&
            row.node.answer === undefined &&
            row.node.resolution === undefined &&
            !isRemoved(row.state)
        ),
    },
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Next row",
      run: () => step(1),
    },
    {
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Row above",
      run: () => step(-1),
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "First row",
      run: () => step(-Number.MAX_SAFE_INTEGER),
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Last row",
      run: () => step(Number.MAX_SAFE_INTEGER),
    },
    {
      effect: "moves the reader",
      id: "tree-fold",
      keys: "ArrowLeft",
      label: "Fold, or go to the row above it",
      run: () => {
        const row = current();
        if (row === undefined) return;
        const { folded, select, toggleFold } = keys();
        if (row.children.length > 0 && !folded.has(row.id)) toggleFold(row.id, false);
        else if (row.parent !== null) select(row.parent);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-unfold",
      keys: "ArrowRight",
      label: "Unfold, or go to the first row under it",
      run: () => {
        const row = current();
        if (row === undefined || row.children.length === 0) return;
        const { folded, select, toggleFold } = keys();
        if (folded.has(row.id)) toggleFold(row.id, true);
        else if (row.children[0] !== undefined) select(row.children[0]);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-accept",
      keys: "a",
      label: "Accept the proposal",
      run: () => {
        const row = waiting();
        if (row !== undefined) keys().acts.accept(row);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-edit",
      keys: "e",
      label: "Edit the proposal's words",
      run: () => {
        const row = current();
        if (row !== undefined && keys().mayWrite) keys().startEdit(row);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-enter",
      keys: "Enter",
      label: "Answer, or write under the row",
      run: () => {
        if (!keys().editing) keys().enter();
      },
    },
    {
      effect: "moves nothing",
      id: "tree-reject",
      keys: "r",
      label: "Reject the proposal",
      run: () => {
        const row = waiting();
        if (row !== undefined) keys().acts.reject(row);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-option",
      keys: ASK_OPTION_KEYS,
      label: "Pick an option of the question",
      run: (event) => {
        keys().option(event.key);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-undo",
      keys: ["$mod+z", "u"],
      label: "Undo the last act",
      run: () => keys().acts.undo(),
      when: () => keys().acts.undoSteps.length > 0,
    },
    {
      effect: "moves nothing",
      fallback: true,
      help: false,
      id: "tree-letters",
      keys: LETTERS,
      label: "A letter the tree does not use stays in the tree",
      run: () => {},
    },
    {
      effect: "moves nothing",
      id: "tree-leave-editor",
      inEditable: true,
      keys: ["Escape", "$mod+Enter"],
      label: "Save the words and stop editing",
      run: () => keys().leave(),
      when: () => keys().editing !== false,
    },
    {
      effect: "moves nothing",
      id: "tree-save-enter",
      inEditable: true,
      keys: "Enter",
      label: "Save the words; after your own row, start the next row",
      run: () => (keys().editing === "proposal" ? keys().leave() : keys().next()),
      when: () => keys().editing !== false,
    },
  ];
}

export function useTreeKeys(keys: TreeKeys): void {
  const latest = useRef(keys);
  latest.current = keys;
  const bindings = useRef<KeyBinding[] | null>(null);
  bindings.current ??= treeBindings(() => latest.current);
  useKeymap(TREE_SCOPE, bindings.current);
  /** q quotes the words a reader selected in a row, as it does in a thread. */
  useSelectionBarKeys(TREE_SCOPE, { asks: false });
  const { list } = keys;
  useEffect(() => {
    if (list === null) return undefined;
    let leaveScope: (() => void) | null = null;
    const enter = () => {
      leaveScope ??= appKeymap.pushScope(TREE_SCOPE);
    };
    const leave = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && list.contains(event.relatedTarget)) return;
      leaveScope?.();
      leaveScope = null;
    };
    list.addEventListener("focusin", enter);
    list.addEventListener("focusout", leave);
    if (list.contains(document.activeElement)) enter();
    return () => {
      list.removeEventListener("focusin", enter);
      list.removeEventListener("focusout", leave);
      leaveScope?.();
    };
  }, [list]);
}
