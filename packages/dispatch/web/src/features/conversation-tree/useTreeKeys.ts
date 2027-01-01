import { useEffect, useRef } from "react";

import { ASK_OPTION_KEYS } from "../inbox/option-digits";
import { appKeymap, type KeyBinding, useKeymap } from "../shell/keymap";
import { quotableSelection, useSelectionBarKeys } from "../threads/quote-reply";
import { type AssembledTree, isProposalKind, isRemoved, type TreeRow } from "./assemble";
import { ANSWERING } from "./TreeAnswer";
import { rowDomId } from "./TreeRow";
import { TREE_WORDS } from "./tree-words";
import { zoomAbove } from "./tree-zoom";
import type { NodeActs } from "./useNodeActs";
import { decisionBehind } from "./views/tree-views";

export const TREE_SCOPE = "tree";

const LETTERS: readonly string[] = [..."abcdefghijklmnopqrstuvwxyz"].flatMap((letter) => [
  letter,
  `Shift+${letter.toUpperCase()}`,
]);

export interface TreeKeys {
  readonly acts: Pick<NodeActs, "accept" | "notes" | "reject" | "say" | "undo" | "undoSteps">;
  readonly unsaved: ReadonlySet<string>;
  readonly editing: false | "proposal" | "own";
  readonly enter: () => void;
  readonly folded: ReadonlySet<string>;
  readonly leave: () => void;
  readonly next: () => void;
  readonly list: HTMLElement | null;
  readonly option: (key: string) => boolean;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly select: (id: string, scroll?: boolean) => void;
  readonly selected: string | null;
  readonly show: (id: string) => void;
  readonly shown: readonly string[];
  readonly startEdit: (row: TreeRow) => void;
  readonly toggleFold: (id: string, open?: boolean) => void;
  readonly tree: AssembledTree;
  readonly moveRow: (id: string, way: "indent" | "outdent") => void;
  readonly zoom: string | null;
  readonly zoomTo: (id: string | null) => void;
}

const OWN_CONTROL =
  'a[href], button, input, select, textarea, summary, [role="link"], [role="button"]';

function onOwnControl(): boolean {
  const active = document.activeElement;
  return active instanceof HTMLElement && active.matches(OWN_CONTROL);
}

function inAnswer(): boolean {
  return document.activeElement?.closest(`[${ANSWERING}]`) != null;
}

const ROW_STOPS =
  'a[href], button, summary, input, select, textarea, [role="button"], [role="link"]';

const KEYED_STOPS = "[data-fold-mark], [data-tree-act]";

function rowStops(row: HTMLElement | null): HTMLElement[] {
  if (row === null) return [];
  return [...row.querySelectorAll<HTMLElement>(ROW_STOPS)].filter(
    (stop) =>
      !stop.matches(KEYED_STOPS) &&
      !stop.matches(":disabled") &&
      stop.getAttribute("aria-disabled") !== "true" &&
      stop.closest("[hidden], [inert]") === null
  );
}

function tabOf(list: HTMLElement | null): HTMLElement | null {
  const panel = list?.closest('[role="tabpanel"]');
  const named = panel?.getAttribute("aria-labelledby");
  const tab = named == null ? null : document.getElementById(named);
  if (tab?.getAttribute("role") === "tab") return tab;
  return document.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
}

export function treeBindings(keys: () => TreeKeys): KeyBinding[] {
  return rowBindings(keys).map((binding) => ({
    ...binding,
    when: () => (binding.fallback === true || !inAnswer()) && (binding.when?.() ?? true),
  }));
}

function rowBindings(keys: () => TreeKeys): KeyBinding[] {
  let reported: { readonly row: string; readonly words: string } | undefined;
  const report = (words: string) => {
    const { acts, selected } = keys();
    if (selected === null) return;
    acts.say(selected, words);
    reported = { row: selected, words };
  };
  const unsay = () => {
    const said = reported;
    reported = undefined;
    if (said === undefined) return;
    const { acts } = keys();
    if (acts.notes.get(said.row) === said.words) acts.say(said.row, undefined);
  };
  const current = (): TreeRow | undefined => {
    const { selected, tree } = keys();
    return selected === null ? undefined : tree.rows.get(selected);
  };
  const rowElement = (): HTMLElement | null => {
    const { selected } = keys();
    return selected === null ? null : document.getElementById(rowDomId(selected));
  };
  const step = (by: number) => {
    const { selected, shown, select } = keys();
    if (shown.length === 0) return;
    const at = selected === null ? -1 : shown.indexOf(selected);
    const next = at === -1 ? 0 : Math.min(shown.length - 1, Math.max(0, at + by));
    const id = shown[next];
    if (id === undefined) return;
    select(id);
    if (next === at) report(by < 0 ? TREE_WORDS.reports.firstRow : TREE_WORDS.reports.lastRow);
  };
  const goTo = (wanted: (row: TreeRow) => boolean): boolean => {
    const { selected, show, tree } = keys();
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
    if (found === undefined) return false;
    clearWords();
    show(found);
    return true;
  };
  const waiting = (): TreeRow | undefined => {
    const row = current();
    return row !== undefined &&
      keys().maySettle &&
      isProposalKind(row.kind) &&
      row.state === "proposed" &&
      !keys().unsaved.has(row.id)
      ? row
      : undefined;
  };
  const clearWords = () => {
    const { acts, selected } = keys();
    if (selected !== null) acts.say(selected, undefined);
  };
  const bindings: KeyBinding[] = [
    {
      effect: "moves the reader",
      id: "tree-zoom-in",
      keys: ".",
      label: "Zoom into the row",
      palette: false,
      run: () => {
        const { selected, tree, zoom, zoomTo } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        if (zoom === selected) {
          report(TREE_WORDS.reports.alreadyZoomed);
          return;
        }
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
        if (zoom === null) {
          report(TREE_WORDS.reports.wholeTree);
          return;
        }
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
        const found = goTo(
          (row) => maySettle && isProposalKind(row.kind) && row.state === "proposed"
        );
        if (!found) report(TREE_WORDS.reports.noWaiting);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-next-question",
      keys: "q",
      label: "Next open question",
      when: () => quotableSelection() === null,
      run: () => {
        const found = goTo(
          (row) =>
            row.kind === "question" &&
            row.node.answer === undefined &&
            row.node.resolution === undefined &&
            !isRemoved(row.state)
        );
        if (!found) report(TREE_WORDS.reports.noQuestion);
      },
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
        else report(TREE_WORDS.reports.topLevel);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-unfold",
      keys: "ArrowRight",
      label: "Unfold, or go to the first row under it",
      run: () => {
        const row = current();
        if (row === undefined) return;
        if (row.children.length === 0) {
          report(TREE_WORDS.reports.nothingUnder);
          return;
        }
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
        if (row === undefined) keys().enter();
        else if (keys().mayWrite) keys().startEdit(row);
      },
    },
    {
      effect: "moves nothing",
      id: "tree-enter",
      keys: "Enter",
      label: "Answer; write beside a post, under a post you zoomed into, or under any other row",
      run: () => {
        if (!keys().editing) keys().enter();
      },
      when: () => !onOwnControl(),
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
      effect: "moves the reader",
      id: "tree-link",
      keys: "f",
      label: "Move to the next link or control on the row",
      run: () => {
        const stops = rowStops(rowElement());
        if (stops.length === 0) {
          report(TREE_WORDS.reports.noStop);
          return;
        }
        const active = document.activeElement;
        const on = active instanceof HTMLElement ? stops.indexOf(active) : -1;
        stops[(on + 1) % stops.length]?.focus();
      },
    },
    {
      effect: "moves the reader",
      id: "tree-decision",
      keys: "w",
      label: "Move to the decision behind the row, or to the requirement a check serves",
      run: () => {
        const row = current();
        if (row === undefined) return;
        const behind = decisionBehind(keys().tree, row);
        if (behind === undefined) {
          report(TREE_WORDS.reports.noDecision);
          return;
        }
        clearWords();
        keys().show(behind);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-leave",
      keys: "Escape",
      label: "Leave the control, then the tree",
      run: () => {
        const { list, select, selected } = keys();
        const row = rowElement();
        const active = document.activeElement;
        if (selected !== null && row !== null && active !== row && row.contains(active)) {
          select(selected, false);
          return;
        }
        const tab = tabOf(list);
        if (tab !== null) tab.focus();
        else if (active instanceof HTMLElement) active.blur();
      },
      when: () => keys().editing === false,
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
  return bindings.map((binding) => ({
    ...binding,
    run: (event: KeyboardEvent) => {
      unsay();
      binding.run(event);
    },
  }));
}

export function useTreeKeys(keys: TreeKeys): void {
  const latest = useRef(keys);
  latest.current = keys;
  const bindings = useRef<KeyBinding[] | null>(null);
  bindings.current ??= treeBindings(() => latest.current);
  useKeymap(TREE_SCOPE, bindings.current);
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
