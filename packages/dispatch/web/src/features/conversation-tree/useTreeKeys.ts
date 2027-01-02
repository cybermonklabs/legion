import { moveKeys } from "@legion/proof-editor/outliner-keys";
import { rowKeys } from "@legion/proof-editor/row-keys";
import { useEffect, useRef } from "react";

import { focusableIn } from "../../components/focus-place";
import { appKeymap, type KeyBinding, useKeymap } from "../../hooks/keymap";
import { ASK_OPTION_KEYS } from "../inbox/option-digits";
import { quotableSelection, useSelectionBarKeys } from "../threads/quote-reply";
import { type AssembledTree, isProposalKind, isRemoved, type TreeRow } from "./assemble";
import { ROW_ATTRIBUTE } from "./row-name";
import { IN_ANSWER } from "./TreeAnswer";
import type { MoveWay } from "./tree-move-places";
import type { NodeActs } from "./tree-node-acts";
import type { OptionEdits } from "./tree-option-context";
import { zoomAbove } from "./tree-zoom";

export const TREE_SCOPE = "tree";

const LETTERS: readonly string[] = [..."abcdefghijklmnopqrstuvwxyz"].flatMap((letter) => [
  letter,
  `Shift+${letter.toUpperCase()}`,
]);

export interface TreeKeys {
  readonly acts: Pick<NodeActs, "accept" | "reject" | "say" | "undo" | "undoSteps">;
  readonly cut: (event: KeyboardEvent) => boolean;
  readonly unsaved: ReadonlySet<string>;
  readonly editing: false | "proposal" | "own";
  readonly edited: string | undefined;
  readonly mayMove: (id: string, way: MoveWay) => boolean;
  readonly enter: () => void;
  readonly folded: ReadonlySet<string>;
  readonly foldUnder: (id: string) => void;
  readonly leave: () => void;
  readonly next: () => void;
  readonly list: HTMLElement | null;
  readonly option: (key: string) => boolean;
  readonly options: Pick<OptionEdits, "into" | "reaches">;
  readonly maySettle: boolean;
  readonly mayWrite: boolean;
  readonly openMenu: (id: string) => void;
  readonly openUnder: (id: string) => void;
  readonly select: (id: string) => void;
  readonly selected: string | null;
  readonly show: (id: string) => void;
  readonly shown: readonly string[];
  readonly startEdit: (row: TreeRow) => void;
  readonly toggleFold: (id: string, open?: boolean) => void;
  readonly tree: AssembledTree;
  readonly unfoldAll: () => void;
  readonly unfoldUnder: (id: string) => void;
  readonly moveRow: (id: string, way: MoveWay) => void;
  readonly several: boolean;
  readonly taken: {
    readonly delete: () => void;
    readonly drop: () => void;
    readonly move: (way: MoveWay) => void;
    readonly takeIn: (by: 1 | -1) => void;
  };
  readonly zoom: string | null;
  readonly zoomTo: (id: string | null) => void;
}

const OWN_CONTROL =
  'a[href], button, input, select, textarea, summary, [role="link"], [role="button"]';

function onOwnControl(): boolean {
  const active = document.activeElement;
  return active instanceof HTMLElement && active.matches(OWN_CONTROL);
}

function inAnswerForm(): boolean {
  return document.activeElement?.closest(IN_ANSWER) != null;
}

function inAnswer(): boolean {
  return inAnswerForm() && document.activeElement?.matches(BODY_LINKS) !== true;
}

const ROW = `[${ROW_ATTRIBUTE}]`;

const BODY_LINKS = ["words", "choices", "fields"]
  .flatMap((part) => [`[data-tree-${part}] a[href]`, `[data-tree-${part}] [role="link"]`])
  .join(", ");

function rowHolding(list: HTMLElement | null): HTMLElement | null {
  const row = document.activeElement?.closest<HTMLElement>(ROW) ?? null;
  return row !== null && list?.contains(row) === true ? row : null;
}

function leaveTree(list: HTMLElement, row: HTMLElement): void {
  for (const stop of focusableIn(document.body)) {
    if (list.contains(stop)) continue;
    if (!(list.compareDocumentPosition(stop) & Node.DOCUMENT_POSITION_FOLLOWING)) continue;
    stop.focus();
    if (document.activeElement === stop) return;
  }
  row.blur();
}

function caretAtStart(): boolean {
  const box = document.activeElement;
  return box instanceof HTMLTextAreaElement && box.selectionStart === 0 && box.selectionEnd === 0;
}

function caretOnLastLine(): boolean {
  const box = document.activeElement;
  if (!(box instanceof HTMLTextAreaElement) || box.selectionStart !== box.selectionEnd)
    return false;
  return !box.value.slice(box.selectionEnd).includes("\n");
}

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
  const goTo = (wanted: (row: TreeRow) => boolean) => {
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
    if (found === undefined) return;
    clearWords();
    show(found);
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
  return [
    {
      effect: "moves the reader",
      id: rowKeys.zoomIn.id,
      keys: rowKeys.zoomIn.key,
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
      id: rowKeys.zoomOut.id,
      keys: rowKeys.zoomOut.key,
      label: "Zoom back out one level",
      run: () => {
        const { tree, zoom, zoomTo } = keys();
        if (zoom === null) return;
        clearWords();
        zoomTo(zoomAbove(tree, zoom));
      },
    },
    {
      effect: "moves the reader",
      id: "tree-menu",
      keys: ["Shift+F10", "ContextMenu"],
      label: "Open the row's menu",
      run: () => {
        const row = current();
        if (row !== undefined) keys().openMenu(row.id);
      },
      when: () => {
        const { editing, selected } = keys();
        return (
          editing === false &&
          selected !== null &&
          document.activeElement?.getAttribute(ROW_ATTRIBUTE) === selected
        );
      },
    },
    {
      effect: "moves nothing",
      id: rowKeys.indent.id,
      keys: rowKeys.indent.key,
      label: "Put the row under the one above it",
      palette: false,
      run: () => {
        const { selected, taken, tree } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        taken.move("indent");
      },
      when: () => !inAnswerForm(),
    },
    {
      effect: "moves nothing",
      id: rowKeys.outdent.id,
      keys: rowKeys.outdent.key,
      label: "Put the row out, under its parent's parent",
      palette: false,
      run: () => {
        const { selected, taken, tree } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        taken.move("outdent");
      },
      when: () => !inAnswerForm(),
    },
    ...(["up", "down"] as const).map(
      (way): KeyBinding => ({
        effect: "moves nothing",
        id: (way === "up" ? rowKeys.moveUp : rowKeys.moveDown).id,
        keys: moveKeys()[way],
        label:
          way === "up"
            ? "Move the row up past the row above it"
            : "Move the row down past the row below it",
        palette: false,
        run: () => {
          const { selected, taken, tree } = keys();
          if (selected === null || !tree.rows.has(selected)) return;
          taken.move(way);
        },
      })
    ),
    ...([1, -1] as const).map(
      (by): KeyBinding => ({
        effect: "moves nothing",
        id: (by === 1 ? rowKeys.takeNext : rowKeys.takeAbove).id,
        keys: (by === 1 ? rowKeys.takeNext : rowKeys.takeAbove).key,
        label: by === 1 ? "Take in the row below as well" : "Take in the row above as well",
        palette: false,
        run: () => keys().taken.takeIn(by),
        when: () => keys().selected !== null,
      })
    ),
    {
      effect: "moves nothing",
      ...rowKeys.delete,
      label: "Delete the row, or all the rows taken in",
      palette: false,
      run: () => {
        const { selected, taken, tree } = keys();
        if (selected === null || !tree.rows.has(selected)) return;
        taken.delete();
      },
      when: () => !onOwnControl(),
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
      ...rowKeys.next,
      label: "Next row",
      run: () => step(1),
    },
    {
      effect: "moves the reader",
      ...rowKeys.previous,
      label: "Row above",
      run: () => step(-1),
    },
    {
      effect: "moves the reader",
      id: rowKeys.first.id,
      keys: rowKeys.first.key,
      label: "First row",
      run: () => step(-Number.MAX_SAFE_INTEGER),
    },
    {
      effect: "moves the reader",
      id: rowKeys.last.id,
      keys: rowKeys.last.key,
      label: "Last row",
      run: () => step(Number.MAX_SAFE_INTEGER),
    },
    {
      effect: "moves the reader",
      id: rowKeys.fold.id,
      keys: rowKeys.fold.key,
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
      id: rowKeys.unfold.id,
      keys: rowKeys.unfold.key,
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
      id: rowKeys.foldToggle.id,
      keys: rowKeys.foldToggle.key,
      label: "Fold the row, or unfold it",
      run: () => {
        const row = current();
        if (row !== undefined && row.children.length > 0) keys().toggleFold(row.id);
      },
    },
    {
      effect: "moves nothing",
      id: rowKeys.foldDescendants.id,
      keys: rowKeys.foldDescendants.key,
      label: "Fold all under the row",
      run: () => {
        const row = current();
        if (row !== undefined) keys().foldUnder(row.id);
      },
    },
    {
      effect: "moves nothing",
      id: rowKeys.unfoldDescendants.id,
      keys: rowKeys.unfoldDescendants.key,
      label: "Unfold all under the row",
      run: () => {
        const row = current();
        if (row !== undefined) keys().unfoldUnder(row.id);
      },
    },
    {
      effect: "moves nothing",
      id: rowKeys.unfoldAll.id,
      keys: rowKeys.unfoldAll.key,
      label: "Unfold every row you folded",
      run: () => keys().unfoldAll(),
    },
    {
      effect: "moves the reader",
      id: rowKeys.nextLink.id,
      keys: rowKeys.nextLink.key,
      label: "Next link in the row",
      palette: false,
      run: () => {
        const row = rowHolding(keys().list);
        const links = [...(row?.querySelectorAll<HTMLElement>(BODY_LINKS) ?? [])];
        if (links.length === 0) return;
        const active = document.activeElement;
        const at = active instanceof HTMLElement ? links.indexOf(active) : -1;
        links[(at + 1) % links.length]?.focus();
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
      id: rowKeys.edit.id,
      keys: rowKeys.edit.key,
      label: "Edit the proposal's words",
      run: () => {
        const row = current();
        if (row === undefined) keys().enter();
        else if (keys().mayWrite) keys().startEdit(row);
      },
    },
    {
      effect: "moves nothing",
      id: rowKeys.enter.id,
      keys: rowKeys.enter.key,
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
      label: "Reject the proposal; on any other row, write a new row under it",
      run: () => {
        const row = current();
        if (row === undefined) return;
        if (!isProposalKind(row.kind) || row.state !== "proposed") {
          keys().openUnder(row.id);
          return;
        }
        const proposal = waiting();
        if (proposal !== undefined) keys().acts.reject(proposal);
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
      ...rowKeys.undo,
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
      effect: "moves the reader",
      id: rowKeys.leave.id,
      keys: rowKeys.leave.key,
      label:
        "Keep only the first of the rows taken in; else back to the row from a link or control in it, and from the row out of the tree",
      palette: false,
      run: () => {
        const { list, several, taken } = keys();
        if (several) {
          taken.drop();
          return;
        }
        const row = rowHolding(list);
        if (row === null || list === null) return;
        if (document.activeElement === row) leaveTree(list, row);
        else row.focus();
      },
      when: () => keys().editing === false && (keys().several || rowHolding(keys().list) !== null),
    },
    {
      effect: "moves nothing",
      id: rowKeys.leaveEditor.id,
      inEditable: true,
      keys: [rowKeys.leaveEditor.key, "$mod+Enter"],
      label: "Save the words and stop editing",
      run: () => keys().leave(),
      when: () => keys().editing !== false,
    },
    {
      effect: "moves nothing",
      id: rowKeys.split.id,
      inEditable: true,
      keys: rowKeys.split.key,
      label:
        "Save the words, or cut them in two at the caret; after your own row, start the next row",
      run: (event) => {
        if (keys().cut(event)) return;
        if (keys().editing === "proposal") keys().leave();
        else keys().next();
      },
      when: () => keys().editing !== false,
    },
    {
      effect: "moves nothing",
      id: rowKeys.join.id,
      inEditable: true,
      keys: rowKeys.join.key,
      label: "At the start of the words, give them to the row above",
      run: (event) => {
        keys().cut(event);
      },
      when: () => keys().editing !== false && caretAtStart(),
    },
    {
      effect: "moves nothing",
      help: false,
      id: "tree-into-options",
      inEditable: true,
      keys: "ArrowDown",
      label: "From the last line of your open question's words, into its options",
      palette: false,
      run: () => {
        const { edited, options } = keys();
        if (edited !== undefined) options.into(edited);
      },
      when: () => {
        const { edited, options } = keys();
        return edited !== undefined && caretOnLastLine() && options.reaches(edited);
      },
    },
    ...(["up", "down"] as const).map(
      (way): KeyBinding => ({
        effect: "moves nothing",
        help: false,
        id: (way === "up" ? rowKeys.moveUpEditing : rowKeys.moveDownEditing).id,
        inEditable: true,
        keys: moveKeys()[way],
        label:
          "Move the row whose words are being edited; where it cannot move, the key is the field's",
        palette: false,
        run: () => {
          const { edited, moveRow } = keys();
          if (edited !== undefined) moveRow(edited, way);
        },
        when: () => {
          const { edited, mayMove } = keys();
          return edited !== undefined && mayMove(edited, way);
        },
      })
    ),
  ];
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
    list.addEventListener("focusin", enter, true);
    list.addEventListener("focusout", leave);
    if (list.contains(document.activeElement)) enter();
    return () => {
      list.removeEventListener("focusin", enter, true);
      list.removeEventListener("focusout", leave);
      leaveScope?.();
    };
  }, [list]);
}
