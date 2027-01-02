import type { Row } from "@tanstack/react-table";
import { type RefObject, useLayoutEffect, useRef } from "react";
import { type KeymapScope, useKeymap } from "../hooks/keymap";
import type { KeymapActionId } from "../hooks/keymap-catalogue";
import { closestMatching, watchFocusLeaving } from "../lib/roving";
import { CONTROL } from "./control-names";
import { abortOnReaderAct } from "./reader-acts";

export const TABLE_FRAME_ATTRIBUTE = "data-table-frame";

export const TABLE_FRAME_MARK = { [TABLE_FRAME_ATTRIBUTE]: "" };

export interface RowKeyBinding {
  readonly id: string;
  readonly keys: string;
  readonly label: string;
}

export type RowKey = KeymapActionId | RowKeyBinding;

export interface RowKeymap {
  readonly scope: KeymapScope;
  readonly next: RowKey;
  readonly previous: RowKey;
  readonly moveFrom?: "page" | "row";
  readonly open: RowKey;
  readonly openOnEnter: RowKey;
  readonly select?: RowKey;
}

function rowBinding(key: RowKey, palette: boolean) {
  return typeof key === "string" ? { action: key } : { ...key, palette };
}

export type FocusRow = (
  key: string,
  selector?: string,
  placement?: "nearest",
  onLand?: (element: HTMLElement) => void
) => () => void;

const NOTHING_PENDING = (): void => undefined;

export function useRowKeymap<TData>({
  displayRows,
  keymap,
  landNearest,
  linkAttribute,
  onMark,
  rowAttribute,
  rowsById,
  scrollRef,
  scrollToIndex,
}: {
  displayRows: readonly { row: Row<TData> }[];
  keymap: RowKeymap;
  landNearest: (element: HTMLElement, from?: number) => void;
  linkAttribute: string;
  onMark?: (key: string) => void;
  rowAttribute: string;
  rowsById: Record<string, Row<TData>>;
  scrollRef: RefObject<HTMLDivElement | null>;
  scrollToIndex: (index: number) => void;
}): FocusRow {
  const pendingFocus = useRef<{
    key: string;
    cancel: () => void;
    selector?: string;
    from?: number;
    onLand?: (element: HTMLElement) => void;
    acted?: AbortController;
  } | null>(null);
  useLayoutEffect(() => () => pendingFocus.current?.cancel(), []);
  const focusedRow = () => {
    const row = closestMatching(document.activeElement, `[${rowAttribute}]`);
    return row !== null && scrollRef.current?.contains(row) === true ? row : null;
  };
  const rowElement = (key: string) =>
    scrollRef.current?.querySelector<HTMLElement>(`[${rowAttribute}="${CSS.escape(key)}"]`);
  const focusRow: FocusRow = (key, selector, placement, onLand) => {
    pendingFocus.current?.cancel();
    const row = rowElement(key);
    if (row) {
      const element = selector === undefined ? row : row.querySelector<HTMLElement>(selector);
      if (element !== null) {
        if (placement === "nearest") landNearest(element);
        else element.focus();
        onLand?.(element);
      }
      return NOTHING_PENDING;
    }
    const index = displayRows.findIndex(({ row }) => row.id === key && !row.getIsGrouped());
    if (index === -1) return NOTHING_PENDING;
    const from = placement === "nearest" ? scrollRef.current?.scrollTop : undefined;
    const origin = document.activeElement;
    const pending: NonNullable<typeof pendingFocus.current> = {
      cancel: (): void => {
        stopWatching();
        pending.acted?.abort();
        if (pendingFocus.current === pending) pendingFocus.current = null;
      },
      from,
      key,
      onLand,
      selector,
    };
    const stopWatching = watchFocusLeaving((into) => into === origin, pending.cancel);
    pendingFocus.current = pending;
    scrollToIndex(index);
    return pending.cancel;
  };
  const moveFocus = (direction: 1 | -1) => {
    const leaves = displayRows.filter(({ row }) => !row.getIsGrouped());
    const current = leaves.findIndex(
      ({ row }) => row.id === focusedRow()?.getAttribute(rowAttribute)
    );
    const target =
      leaves[
        current < 0
          ? direction === 1
            ? 0
            : leaves.length - 1
          : Math.max(0, Math.min(leaves.length - 1, current + direction))
      ];
    if (target === undefined) return;
    focusRow(target.row.id);
    const pending = pendingFocus.current;
    if (pending !== null) pending.acted = abortOnReaderAct(pending.cancel);
  };
  useLayoutEffect(() => {
    const pending = pendingFocus.current;
    if (pending === null) return;
    if (!displayRows.some(({ row }) => row.id === pending.key && !row.getIsGrouped())) {
      pending.cancel();
      return;
    }
    const row = rowElement(pending.key);
    if (!row) return;
    pending.cancel();
    const element =
      pending.selector === undefined ? row : row.querySelector<HTMLElement>(pending.selector);
    if (element === null) return;
    if (pending.from !== undefined) landNearest(element, pending.from);
    else element.focus({ preventScroll: true });
    pending.onLand?.(element);
  });
  const openFocusedRow = () =>
    focusedRow()?.querySelector<HTMLElement>(`[${linkAttribute}]`)?.click();
  const canMove =
    keymap.moveFrom === "row"
      ? () => focusedRow() !== null
      : () => {
          const around = closestMatching(
            document.activeElement,
            `[${TABLE_FRAME_ATTRIBUTE}], [data-control="${CONTROL.dataTable}"]`
          );
          return (
            (around === null ||
              (scrollRef.current !== null && around.contains(scrollRef.current))) &&
            displayRows.some(({ row }) => !row.getIsGrouped())
          );
        };
  const { select } = keymap;
  useKeymap(keymap.scope, [
    {
      ...rowBinding(keymap.next, false),
      effect: "moves the reader",
      run: () => moveFocus(1),
      when: canMove,
    },
    {
      ...rowBinding(keymap.previous, false),
      effect: "moves the reader",
      run: () => moveFocus(-1),
      when: canMove,
    },
    {
      ...rowBinding(keymap.open, true),
      effect: "moves the reader",
      run: openFocusedRow,
      when: () => focusedRow() !== null,
    },
    {
      ...rowBinding(keymap.openOnEnter, false),
      effect: "moves the reader",
      run: openFocusedRow,
      when: () =>
        document.activeElement?.matches(`[${rowAttribute}]`) === true && focusedRow() !== null,
    },
    ...(select === undefined
      ? []
      : [
          {
            ...rowBinding(select, false),
            effect: "moves nothing" as const,
            run: () => {
              const key = focusedRow()?.getAttribute(rowAttribute);
              const row = key === null || key === undefined ? undefined : rowsById[key];
              if (row === undefined) return;
              if (!row.getIsSelected()) onMark?.(row.id);
              row.toggleSelected();
            },
            when: () => focusedRow() !== null,
          },
        ]),
  ]);
  return focusRow;
}
