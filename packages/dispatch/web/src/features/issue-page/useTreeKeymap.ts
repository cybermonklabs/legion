import { type RefObject, useEffect, useRef } from "react";

import { HELD } from "../../components/focus-place";
import { KEPT_SCROLLER } from "../../components/scroll-box-names";
import {
  appKeymap,
  isEditableTarget,
  type KeyBinding,
  LIST_TRIGGER,
  useKeymap,
} from "../../hooks/keymap";
import { focusOnDocument } from "../../lib/roving";
import { quotableSelection } from "../threads/quote-reply";
import { type RowAction, rowActionSelector } from "./DecisionActions";
import { bringOnScreen } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { type OutlineWriter, replyItemOf, takesAnswer } from "./outline-writer";
import { KEY_REPORTS } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { focusedTreeItem } from "./tree-focus";
import { type DrawnRow, pathTo } from "./tree-fold";
import { decisionBehind, nextQuestion, rowKeyOf } from "./tree-keys";

export interface TreeKeyboard {
  readonly container: RefObject<HTMLElement | null>;
  readonly editing: boolean;
  readonly holdsEscape: boolean;
  readonly onChildren?: () => void;
  readonly onCycle: () => void;
  readonly onEdit: (row: string, node: TreeNode) => void;
  readonly onEditEnd: () => void;
  readonly onFold: (id: string, open: boolean) => void;
  readonly onMove?: (row: HTMLElement) => void;
  readonly onOpenDeeper: (id: string) => void;
  readonly onPin: (row: string) => void;
  readonly onReport: (line: string) => void;
  readonly onReveal: (id: string) => void;
  readonly onZoom: (id: string) => void;
  readonly oneNodeAtATime: boolean;
  readonly readsHeld: boolean;
  readonly rows: readonly DrawnRow[];
  readonly root: TreeNode;
  readonly zoom: string | undefined;
  readonly writer: OutlineWriter | undefined;
}

type NodeRow = Extract<DrawnRow, { kind: "node" }>;

const NODE_ROW = "[data-node-row]";

const END = Number.MAX_SAFE_INTEGER;

const KEPT_SCROLLER_SELECTOR = `[${KEPT_SCROLLER}]`;

const SCROLL_KEYS: Record<string, true> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
};

const KEYED_CONTROLS = [
  "[data-node-bullet]",
  rowActionSelector("keep"),
  rowActionSelector("change"),
  '[data-row-act="reply"]',
  '[data-row-act="answer"]',
].join(", ");

const ROW_FIELDS = "[data-markdown-table-bar] input";
const TABLE_LIST_TRIGGER = `[data-markdown-table-frame] ${LIST_TRIGGER}`;

function pressedByAKey(control: HTMLElement): boolean {
  if (control.matches(KEYED_CONTROLS)) return true;
  const words = control.textContent;
  return words === CONTROL_LABELS.keep_open || words === CONTROL_LABELS.let_close;
}

export interface TreeEntry {
  armed: boolean;
}

export function useTreeEntry(): TreeEntry {
  const entry = useRef<TreeEntry>({ armed: true }).current;
  useEffect(() => {
    const tabbed = (event: KeyboardEvent): void => {
      if (event.key === "Tab" && !focusOnDocument()) entry.armed = false;
    };
    window.addEventListener("keydown", tabbed, true);
    return () => window.removeEventListener("keydown", tabbed, true);
  }, [entry]);
  return entry;
}

export function treeEnterKey({
  entry,
  moveTo,
  rows,
}: {
  readonly entry: TreeEntry;
  readonly rows: () => readonly HTMLElement[];
  readonly moveTo: (index: number) => void;
}): KeyBinding {
  return {
    effect: "moves the reader",
    id: "tree-enter",
    keys: ["Tab", "Shift+Tab"],
    label: "Move into the tree",
    palette: false,
    run: () => {
      entry.armed = false;
      const stop = rows().findIndex((row) => row.tabIndex === 0);
      moveTo(stop === -1 ? 0 : stop);
    },
    when: () => entry.armed && focusOnDocument() && rows().length > 0,
  };
}

export function moveToRow(target: HTMLElement, options?: FocusOptions): void {
  if (target.contains(document.activeElement)) bringOnScreen(target);
  target.focus(options);
}

export function useTreeKeymap(tree: TreeKeyboard): void {
  const entry = useTreeEntry();
  const pressing = useRef<KeyboardEvent | null>(null);
  const leftSearch = useRef<{ row: HTMLElement; field: Element } | null>(null);
  useEffect(() => {
    const note = (event: KeyboardEvent): void => {
      pressing.current = event;
      const target = event.target;
      if (
        !event.defaultPrevented &&
        event.key.toLowerCase() === "f" &&
        !event.altKey &&
        !event.ctrlKey &&
        !event.metaKey &&
        !event.shiftKey &&
        target instanceof HTMLElement &&
        target.matches(TABLE_LIST_TRIGGER) &&
        tree.container.current?.contains(target)
      ) {
        appKeymap.handleKeyDown(event);
        if (event.defaultPrevented) event.stopPropagation();
      }
    };
    const leave = (event: FocusEvent): void => {
      if (event.target === leftSearch.current?.row) leftSearch.current = null;
    };
    window.addEventListener("keydown", note, true);
    window.addEventListener("focusout", leave, true);
    return () => {
      window.removeEventListener("keydown", note, true);
      window.removeEventListener("focusout", leave, true);
    };
  }, [tree.container]);
  const scrollsABlock = (): boolean => {
    const event = pressing.current;
    return (
      event !== null &&
      event.eventPhase !== Event.NONE &&
      SCROLL_KEYS[event.key] === true &&
      event.target instanceof Element &&
      event.target.closest(KEPT_SCROLLER_SELECTOR) !== null
    );
  };

  const drawn = (): { elements: HTMLElement[]; rows: NodeRow[] } => ({
    elements: [...(tree.container.current?.querySelectorAll<HTMLElement>(NODE_ROW) ?? [])],
    rows: tree.rows.filter((row): row is NodeRow => row.kind === "node"),
  });
  const at = (elements: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : elements.findIndex((row) => row.contains(active));
  };
  const onRowItself = (elements: readonly HTMLElement[]): number =>
    elements.indexOf(document.activeElement as HTMLElement);
  const inTheTree = (): boolean => {
    const active = document.activeElement;
    return active !== null && tree.container.current?.contains(active) === true;
  };
  const reading = (): boolean => focusOnDocument() || inTheTree();
  const focusedRow = (): NodeRow | undefined => {
    const { elements, rows } = drawn();
    return rows[at(elements)];
  };
  const rowElement = (): HTMLElement | null => {
    const { elements } = drawn();
    return elements[at(elements)] ?? null;
  };
  const focusedItem = (): HTMLElement | null => {
    const container = tree.container.current;
    return rowElement() ?? (container === null ? null : focusedTreeItem(container));
  };
  const rowAction = (action: RowAction): HTMLButtonElement | null => {
    const control = rowElement()?.querySelector<HTMLButtonElement>(rowActionSelector(action));
    return control == null || control.disabled ? null : control;
  };
  const focusedMargin = () => {
    const margin = document.activeElement?.closest("[data-text-margin]");
    return margin != null && tree.container.current?.contains(margin) ? margin : undefined;
  };
  const marginReplyButton = (margin: Element) =>
    margin.querySelector<HTMLButtonElement>("button[data-thread-reply]");
  const marginReplyField = (margin: Element) =>
    margin.querySelector<HTMLTextAreaElement>("[data-thread-reply-editor] textarea:not(:disabled)");
  const rowStops = (): HTMLElement[] => {
    const row = focusedItem();
    if (row === null) return [];
    const chips = [...row.querySelectorAll<HTMLElement>("[data-node-chip] a[href]")];
    const rest = [...row.querySelectorAll<HTMLElement>("a[href]")];
    const controls = [...row.querySelectorAll<HTMLElement>("button, summary")].filter(
      (control) =>
        control.tabIndex < 0 &&
        (control === document.activeElement || !control.matches(HELD)) &&
        !pressedByAKey(control)
    );
    const fields = [...row.querySelectorAll<HTMLInputElement>(ROW_FIELDS)].filter(
      (field) => field.tabIndex < 0 && !field.disabled
    );
    return [
      ...chips,
      ...rest.filter((link) => !chips.includes(link)),
      ...controls,
      ...fields,
    ].filter((stop) => stop.closest("[hidden]") === null);
  };
  const moveTo = (index: number, atTheEnd?: string): void => {
    const { elements } = drawn();
    if (elements.length === 0) return;
    const target = elements[Math.min(Math.max(index, 0), elements.length - 1)];
    if (target === undefined) return;
    tree.onReport(atTheEnd !== undefined && target === document.activeElement ? atTheEnd : "");
    moveToRow(target);
    tree.onMove?.(target);
  };
  const goTo = (id: string): void => {
    tree.onReport("");
    tree.onReveal(id);
  };

  useKeymap("issue", [
    treeEnterKey({ entry, moveTo, rows: () => drawn().elements }),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const { elements } = drawn();
        const on = at(elements);
        moveTo(on === -1 ? 0 : on + 1, KEY_REPORTS.last_row);
      },
      when: () => reading() && !scrollsABlock() && drawn().elements.length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const { elements } = drawn();
        const on = at(elements);
        moveTo(on === -1 ? 0 : on - 1, KEY_REPORTS.first_row);
      },
      when: () => reading() && !scrollsABlock() && drawn().elements.length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "Move to the first row",
      palette: false,
      run: () => moveTo(0, KEY_REPORTS.first_row),
      when: () => inTheTree() && !scrollsABlock(),
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Move to the last row",
      palette: false,
      run: () => moveTo(END, KEY_REPORTS.last_row),
      when: () => inTheTree() && !scrollsABlock(),
    },
    {
      effect: "moves the reader",
      id: "tree-unfold",
      keys: "ArrowRight",
      label: "Unfold the focused row, or move into it",
      palette: false,
      run: () => {
        const { elements, rows } = drawn();
        const on = at(elements);
        const row = rows[on];
        if (row === undefined) return;
        tree.onReport("");
        if (row.expanded === undefined) {
          tree.onReport(KEY_REPORTS.nothing_under);
          return;
        }
        if (tree.oneNodeAtATime && row.node.id !== tree.zoom) {
          tree.onZoom(row.node.id);
          return;
        }
        if (row.expanded === false) {
          tree.onFold(row.node.id, true);
          return;
        }
        if ((rows[on + 1]?.level ?? 0) > row.level) moveTo(on + 1);
        else tree.onOpenDeeper(row.node.id);
      },
      when: () => !scrollsABlock() && at(drawn().elements) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-fold",
      keys: "ArrowLeft",
      label: "Fold the focused row, or move to its parent",
      palette: false,
      run: () => {
        const { elements, rows } = drawn();
        const on = at(elements);
        const row = rows[on];
        if (row === undefined) return;
        tree.onReport("");
        if (tree.oneNodeAtATime) {
          const parent = row.trail.at(-1);
          if (parent === undefined) return;
          if (parent === tree.zoom) {
            tree.onReport(
              parent === tree.root.id ? KEY_REPORTS.whole_tree : KEY_REPORTS.parent_zoomed
            );
            return;
          }
          tree.onZoom(parent);
          return;
        }
        if (row.node.id === tree.zoom) {
          tree.onReport(KEY_REPORTS.already_zoomed);
          return;
        }
        if (row.expanded === true) {
          tree.onFold(row.node.id, false);
          return;
        }
        for (let above = on - 1; above >= 0; above -= 1) {
          if ((rows[above]?.level ?? 0) === row.level - 1) {
            moveTo(above);
            return;
          }
        }
        if (tree.zoom === undefined && row.trail.at(-1) === tree.root.id) {
          tree.onReport(KEY_REPORTS.whole_tree);
        }
      },
      when: () => !scrollsABlock() && at(drawn().elements) !== -1,
    },
    {
      effect: "moves nothing",
      id: "tree-pin",
      keys: "o",
      label: "Keep the focused row's body open",
      palette: false,
      run: () => {
        const row = focusedRow();
        if (row === undefined) return;
        tree.onReport("");
        tree.onPin(rowKeyOf(row));
      },
      when: () => at(drawn().elements) !== -1,
    },
    {
      effect: "moves nothing",
      id: "tree-keep",
      keys: "Shift+K",
      label: `${CONTROL_LABELS.keep_decision} the focused decision`,
      run: () => {
        const control = rowAction("keep");
        if (control === null) return;
        tree.onReport("");
        control.click();
      },
      when: () => rowAction("keep") !== null,
    },
    {
      effect: "moves the reader",
      id: "tree-change",
      keys: "Shift+C",
      label: `${CONTROL_LABELS.change_decision} the focused decision`,
      run: () => {
        const control = rowAction("change");
        if (control === null) return;
        tree.onReport("");
        control.click();
      },
      when: () => rowAction("change") !== null,
    },
    {
      effect: "moves the reader",
      id: "tree-link",
      inEditable: true,
      keys: "f",
      label: "Move to the next link or control on the focused row",
      palette: false,
      run: () => {
        const stops = rowStops();
        if (stops.length === 0) return;
        tree.onReport("");
        const active = document.activeElement;
        const search = leftSearch.current;
        leftSearch.current = null;
        const from = search !== null && active === search.row ? search.field : active;
        const on = stops.indexOf(from as HTMLElement);
        for (let offset = 1; offset <= stops.length; offset += 1) {
          const stop = stops[(on + offset) % stops.length];
          if (stop === active) return;
          stop?.focus();
          if (document.activeElement !== active) return;
        }
      },
      when: () => {
        const active = document.activeElement;
        return (
          (!isEditableTarget(active) || active?.matches(LIST_TRIGGER) === true) &&
          rowStops().length > 0
        );
      },
    },
    {
      effect: "moves the reader",
      id: "tree-zoom-in",
      keys: ".",
      label: "Zoom into the focused row",
      palette: false,
      run: () => {
        const row = focusedRow();
        if (row === undefined) return;
        if (row.node.id === tree.zoom) {
          tree.onReport(KEY_REPORTS.already_zoomed);
          return;
        }
        tree.onReport("");
        tree.onZoom(row.node.id);
        tree.onReveal(row.node.id);
      },
      when: () => at(drawn().elements) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-zoom-out",
      keys: ",",
      label: "Zoom back out one level",
      run: () => {
        const zoomed = tree.zoom;
        if (zoomed === undefined || zoomed === tree.root.id) {
          tree.onReport(KEY_REPORTS.whole_tree);
          return;
        }
        tree.onReport("");
        const above = pathTo(tree.root, zoomed)?.at(-2)?.id ?? tree.root.id;
        tree.onZoom(tree.oneNodeAtATime ? above : tree.root.id);
        tree.onReveal(zoomed);
      },
      when: reading,
    },
    {
      effect: "moves the reader",
      id: "tree-question",
      keys: "q",
      label: "Move to the next open question",
      run: () => {
        const question = nextQuestion(tree.root, focusedRow()?.node.id);
        if (question === undefined) {
          tree.onReport(tree.readsHeld ? KEY_REPORTS.no_next_question : "");
          return;
        }
        goTo(question.id);
      },
      when: () => reading() && quotableSelection() === null,
    },
    {
      effect: "moves the reader",
      id: "tree-decision",
      keys: "w",
      label: "Move into the decision behind the focused row",
      run: () => {
        const node = focusedRow()?.node;
        const decision = node === undefined ? undefined : decisionBehind(tree.root, node.id);
        if (decision === undefined) {
          tree.onReport(tree.readsHeld ? KEY_REPORTS.no_decision : "");
          return;
        }
        goTo(decision.id);
      },
      when: reading,
    },
    {
      effect: "moves the reader",
      id: "tree-reply",
      keys: "r",
      label: `${CONTROL_LABELS.reply} to the focused row`,
      run: () => {
        const margin = focusedMargin();
        if (margin != null) {
          const button = marginReplyButton(margin);
          if (button !== null) button.click();
          else marginReplyField(margin)?.focus();
          return;
        }
        const node = focusedRow()?.node;
        const item = node === undefined ? undefined : replyItemOf(node);
        if (item === undefined || tree.writer === undefined) return;
        tree.onReport("");
        tree.writer.replyTo(item);
      },
      when: () => {
        const margin = focusedMargin();
        if (margin != null) {
          return marginReplyButton(margin) !== null || marginReplyField(margin) !== null;
        }
        const node = focusedRow()?.node;
        return tree.writer !== undefined && node !== undefined && replyItemOf(node) !== undefined;
      },
    },
    {
      effect: "moves nothing",
      id: "tree-answer",
      keys: "a",
      label: `${CONTROL_LABELS.answer} the focused question`,
      run: () => {
        const node = focusedRow()?.node;
        if (node === undefined || tree.writer === undefined) return;
        tree.onReport("");
        tree.writer.answerNode(node);
      },
      when: () => {
        const node = focusedRow()?.node;
        return tree.writer !== undefined && node !== undefined && takesAnswer(node);
      },
    },
    {
      effect: "moves the reader",
      id: "tree-cycle",
      keys: "z",
      label: "Cycle how much of the tree is drawn",
      run: () => {
        tree.onReport("");
        tree.onCycle();
      },
      when: reading,
    },
    {
      effect: "moves the reader",
      id: "tree-children",
      keys: "t h",
      label: "Move to the issue's children",
      run: () => {
        tree.onReport("");
        tree.onChildren?.();
      },
      when: () => tree.onChildren !== undefined,
    },
    {
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Put the caret in the focused row",
      palette: false,
      run: () => {
        const { elements, rows } = drawn();
        const on = onRowItself(elements);
        const row = rows[on];
        if (row === undefined) return;
        tree.onReport("");
        tree.onEdit(rowKeyOf(row), row.node);
      },
      when: () => onRowItself(drawn().elements) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-leave-caret",
      inEditable: true,
      keys: "Escape",
      label: "Leave the row's text",
      palette: false,
      run: () => {
        (document.activeElement as HTMLElement | null)?.blur();
        tree.onEditEnd();
      },
      when: () => {
        const editable = document.activeElement?.closest('[contenteditable="true"]');
        return (
          tree.editing && editable != null && tree.container.current?.contains(editable) === true
        );
      },
    },
    {
      effect: "moves the reader",
      id: "tree-leave",
      inEditable: true,
      keys: "Escape",
      label: "Leave the control, then the tree",
      palette: false,
      run: () => {
        const item = focusedItem();
        const active = document.activeElement;
        leftSearch.current =
          item !== null && active?.matches(ROW_FIELDS) === true && item.contains(active)
            ? { row: item, field: active }
            : null;
        if (item === active) {
          entry.armed = true;
          item?.blur();
        } else item?.focus();
      },
      when: () => {
        const active = document.activeElement;
        if (isEditableTarget(active) && active?.matches(`${ROW_FIELDS}, ${LIST_TRIGGER}`) !== true)
          return false;
        const item = focusedItem();
        if (item === null) return false;
        if (item !== document.activeElement) return true;
        return item.matches(NODE_ROW) && !tree.holdsEscape;
      },
    },
  ]);
}
