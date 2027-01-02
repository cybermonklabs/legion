import type { TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import type { MarkdownTableView, MarkdownTableViews } from "./markdown-table-state";

interface ColumnWidthBounds {
  readonly current: number;
  readonly floor: number;
  readonly start: number;
}

const drags = new WeakMap<TableFrameHost, () => void>();

function resizedWidth(width: number, { floor, start }: ColumnWidthBounds): number | undefined {
  const clamped = Math.max(floor, width);
  return Math.abs(clamped - start) < 0.5 ? undefined : clamped;
}

function startWidths(
  host: TableFrameHost,
  keys: readonly string[],
  stored: MarkdownTableView["starts"]
): number[] {
  const measured = keys.every((key) => stored?.has(key)) ? [] : host.measureColumns();
  return keys.map((key, index) => stored?.get(key) ?? measured[index] ?? 0);
}

export function columnWidthBounds(
  host: TableFrameHost,
  keys: readonly string[],
  view: MarkdownTableView
): readonly ColumnWidthBounds[] {
  const starts = startWidths(host, keys, view.starts);
  return host.headers.map(({ cell }, index) => {
    const style = getComputedStyle(cell);
    const pixels = (value: string) => Number.parseFloat(value) || 0;
    const textFloor = 3 * (pixels(style.fontSize) || 16);
    const cellFloor =
      textFloor +
      pixels(style.paddingLeft) +
      pixels(style.paddingRight) +
      pixels(style.borderLeftWidth) +
      pixels(style.borderRightWidth);
    const start = starts[index] ?? 0;
    return {
      current: view.widths.get(keys[index]) ?? start,
      floor: Math.max(textFloor, Math.min(cellFloor, start)),
      start,
    };
  });
}

export function applyColumnWidths(
  host: TableFrameHost,
  keys: readonly string[],
  view: Pick<MarkdownTableView, "starts" | "widths">
): void {
  if (!keys.some((key) => view.widths.has(key))) {
    host.setWidths(null);
    return;
  }
  const starts = startWidths(host, keys, view.starts);
  host.setWidths(keys.map((key, index) => view.widths.get(key) ?? starts[index]));
}

function writeWidth(
  host: TableFrameHost,
  keys: readonly string[],
  key: string,
  width: number | undefined,
  starts: ReadonlyMap<string, number> | undefined,
  views: MarkdownTableViews,
  stateKey: string
): void {
  views.update(stateKey, (previous) => {
    if (previous.widths.get(key) === width) return previous;
    const widths = new Map(previous.widths);
    if (width === undefined) widths.delete(key);
    else widths.set(key, width);
    const view = {
      ...previous,
      starts: widths.size === 0 ? undefined : (starts ?? previous.starts),
      widths,
    };
    applyColumnWidths(host, keys, view);
    return view;
  });
}

export function setWidth(
  host: TableFrameHost,
  keys: readonly string[],
  column: number,
  width: number,
  views: MarkdownTableViews,
  stateKey: string
): void {
  const key = keys[column];
  if (key === undefined || !Number.isFinite(width)) return;
  const bounds = columnWidthBounds(host, keys, views.read(stateKey));
  const bound = bounds[column];
  if (bound === undefined) return;
  const kept = resizedWidth(width, bound);
  const starts = new Map(keys.map((id, index) => [id, bounds[index].start]));
  writeWidth(host, keys, key, kept, starts, views, stateKey);
}

export function resetWidth(
  host: TableFrameHost,
  keys: readonly string[],
  column: number,
  views: MarkdownTableViews,
  stateKey: string
): void {
  const key = keys[column];
  if (key !== undefined) writeWidth(host, keys, key, undefined, undefined, views, stateKey);
}

export function cancelColumnDrag(host: TableFrameHost): void {
  drags.get(host)?.();
}

export function beginColumnDrag(
  host: TableFrameHost,
  column: number,
  event: PointerEvent,
  views: MarkdownTableViews,
  stateKey: string,
  keys: readonly string[]
): void {
  const key = keys[column];
  const edge = host.headers[column]?.resize;
  if (
    key === undefined ||
    edge === undefined ||
    drags.has(host) ||
    (event.pointerType === "mouse" && event.button !== 0)
  )
    return;
  const bounds = columnWidthBounds(host, keys, views.read(stateKey));
  const bound = bounds[column];
  const starts = new Map(keys.map((id, index) => [id, bounds[index].start]));
  const header = host.node.firstChild;
  const { pointerId, clientX } = event;
  const controller = new AbortController();
  const options = { signal: controller.signal };
  const cancel = () => {
    drags.delete(host);
    controller.abort();
    edge.removeAttribute("data-resizing");
    if (edge.hasPointerCapture(pointerId)) edge.releasePointerCapture(pointerId);
  };
  const finish = (end: PointerEvent) => {
    if (end.pointerId === pointerId) cancel();
  };

  event.preventDefault();
  edge.setPointerCapture(pointerId);
  drags.set(host, cancel);
  edge.setAttribute("data-resizing", "");
  edge.addEventListener(
    "pointermove",
    (move) => {
      if (move.pointerId !== pointerId) return;
      if (move.buttons === 0 || host.node.firstChild !== header || !host.table.contains(edge)) {
        cancel();
        return;
      }
      const kept = resizedWidth(bound.current + move.clientX - clientX, bound);
      writeWidth(host, keys, key, kept, starts, views, stateKey);
    },
    options
  );
  edge.addEventListener("pointerup", finish, options);
  edge.addEventListener("pointercancel", finish, options);
  edge.addEventListener("lostpointercapture", finish, options);
}
