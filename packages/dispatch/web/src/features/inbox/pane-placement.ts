import { columnMoves } from "../../lib/column-moves";
import { READER_ACTS } from "../../lib/reader-acts";
import { thePageLeftItAtThisTop, whereThePageLeftIt } from "../../lib/readers-offset";
import { mermaidDrawsWaiting } from "../refs/mermaid-diagrams";
import { AnchoringHold } from "../shell/native-anchoring";
import { COLUMN_LIMIT_MS, COLUMN_QUIET_MS } from "./column-limit";

export const PANE_READER_MOVE = "inbox:reader-scroll";

const STILL_FRAMES = 2;

export interface SectionHold {
  readonly drawing: () => void;
  readonly release: () => void;
  readonly writes: () => boolean;
}

const columnHolds = new WeakMap<HTMLElement, Set<() => void>>();

function holdsOn(column: HTMLElement): Set<() => void> {
  const known = columnHolds.get(column);
  if (known !== undefined) {
    return known;
  }
  const holds = new Set<() => void>();
  columnHolds.set(column, holds);
  const letGo = () => {
    for (const release of [...holds]) {
      release();
    }
  };
  const moved = columnMoves(column);
  let theirs: number | undefined;
  let still = 0;
  const aFrame = () => {
    still += 1;
    theirs = still < STILL_FRAMES ? window.requestAnimationFrame(aFrame) : undefined;
  };
  const acted = () => {
    still = 0;
    theirs ??= window.requestAnimationFrame(aFrame);
    letGo();
  };
  const scrolled = (event: Event) => {
    if (event.target !== column) {
      return;
    }
    const move = moved();
    if (move === undefined) {
      return;
    }
    if (theirs !== undefined) {
      still = 0;
      return;
    }
    if (move.clamped) {
      return;
    }
    letGo();
  };
  for (const type of [...READER_ACTS, PANE_READER_MOVE]) {
    column.addEventListener(type, acted, { capture: true, passive: true });
  }
  column.addEventListener("scroll", scrolled, { passive: true });
  return holds;
}

export function holdSection(
  column: HTMLElement,
  options?: { limitMs?: number; opening?: () => boolean; quietMs?: number }
): SectionHold {
  const limitMs = options?.limitMs ?? COLUMN_LIMIT_MS;
  const quietMs = options?.quietMs ?? COLUMN_QUIET_MS;
  const opening = options?.opening ?? (() => false);
  const holds = holdsOn(column);
  const anchoring = new AnchoringHold();
  let writes = true;
  let quiet: number | undefined;
  let limit: number | undefined;
  const release = () => {
    if (!writes) {
      return;
    }
    writes = false;
    window.clearTimeout(quiet);
    window.clearTimeout(limit);
    holds.delete(release);
    anchoring.release();
    keepWherePlaced(column);
  };
  const settled = () => {
    if (!writes) {
      return;
    }
    if (mermaidDrawsWaiting() || opening()) {
      quiet = window.setTimeout(settled, quietMs);
      return;
    }
    release();
  };
  const limited = () => {
    if (!writes) {
      return;
    }
    if (opening()) {
      limit = window.setTimeout(limited, quietMs);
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
    limit ??= window.setTimeout(limited, limitMs);
  };
  holds.add(release);
  anchoring.hold(column);
  return { drawing, release, writes: () => writes };
}

const placedAt = new WeakMap<HTMLElement, number>();

function keepWherePlaced(column: HTMLElement): void {
  const left = whereThePageLeftIt(column);
  if (left !== undefined && thePageLeftItAtThisTop(column)) placedAt.set(column, left);
  else placedAt.delete(column);
}

export function thePlacementLeftItThere(column: HTMLElement): boolean {
  if (!thePageLeftItAtThisTop(column)) {
    placedAt.delete(column);
    return false;
  }
  if ((columnHolds.get(column)?.size ?? 0) > 0) return true;
  if (placedAt.get(column) === column.scrollTop) return true;
  placedAt.delete(column);
  return false;
}
