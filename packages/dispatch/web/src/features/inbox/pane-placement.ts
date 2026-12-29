import { mermaidDrawsWaiting } from "../refs/mermaid-diagrams";
import { COLUMN_LIMIT_MS, COLUMN_QUIET_MS } from "./column-limit";

export const PANE_READER_MOVE = "inbox:reader-scroll";

const READER_ACTIONS = ["pointerdown", "wheel", "touchstart", "keydown", PANE_READER_MOVE] as const;

const sectionPlaces = new WeakMap<HTMLElement, number>();
const heldColumns = new WeakMap<HTMLElement, number>();

export function recordSectionPlacement(column: HTMLElement, before: number): void {
  if (column.scrollTop !== before) sectionPlaces.set(column, column.scrollTop);
}

export function takeSectionPlacement(column: HTMLElement): boolean {
  const placed = sectionPlaces.get(column);
  sectionPlaces.delete(column);
  return placed === column.scrollTop || (heldColumns.get(column) ?? 0) > 0;
}

export interface SectionHold {
  readonly drawing: () => void;
  readonly release: () => void;
  readonly writes: () => boolean;
}

export function holdSection(
  column: HTMLElement,
  bounds?: { limitMs?: number; quietMs?: number }
): SectionHold {
  const limitMs = bounds?.limitMs ?? COLUMN_LIMIT_MS;
  const quietMs = bounds?.quietMs ?? COLUMN_QUIET_MS;
  let writes = true;
  let quiet: number | undefined;
  let limit: number | undefined;
  const release = () => {
    if (!writes) {
      return;
    }
    writes = false;
    heldColumns.set(column, (heldColumns.get(column) ?? 1) - 1);
    window.clearTimeout(quiet);
    window.clearTimeout(limit);
    for (const type of READER_ACTIONS) {
      column.removeEventListener(type, release, true);
    }
  };
  const settled = () => {
    if (!writes) {
      return;
    }
    if (mermaidDrawsWaiting()) {
      quiet = window.setTimeout(settled, quietMs);
      return;
    }
    release();
  };
  const drawing = () => {
    if (!writes) {
      return;
    }
    window.clearTimeout(quiet);
    quiet = window.setTimeout(settled, quietMs);
    limit ??= window.setTimeout(release, limitMs);
  };
  heldColumns.set(column, (heldColumns.get(column) ?? 0) + 1);
  for (const type of READER_ACTIONS) {
    column.addEventListener(type, release, { capture: true, passive: true });
  }
  return { drawing, release, writes: () => writes };
}
