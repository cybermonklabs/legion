import { SHELL_MAIN_INSET_STEPS, SHELL_RAIL_INSET_STEPS } from "../../theme/shell-classes";

export const DEFAULT_COLUMN_WIDTH = 240;
export const MIN_COLUMN_WIDTH = 200;
export const MAX_COLUMN_WIDTH = 480;
export const WORKSPACE_WIDTH_STEP = 24;

export const MIN_PANE_WIDTH = 390;
export const PANE_GAP = 24;
export const MIN_TWO_PANE_WIDTH = 2 * MIN_PANE_WIDTH + PANE_GAP;
export const DEFAULT_PANE_SHARE = 0.5;

const SPLIT_COLUMN_RESERVE = MIN_TWO_PANE_WIDTH + PANE_GAP;

export const splitColumnMaxWidth = `clamp(${MIN_COLUMN_WIDTH}px, calc(100% - ${SPLIT_COLUMN_RESERVE}px), ${MAX_COLUMN_WIDTH}px)`;

export function clampColumnWidth(width: number): number {
  return Number.isFinite(width)
    ? Math.min(MAX_COLUMN_WIDTH, Math.max(MIN_COLUMN_WIDTH, width))
    : DEFAULT_COLUMN_WIDTH;
}

export function railInsetRoom(spacing: number): number {
  return (SHELL_RAIL_INSET_STEPS - SHELL_MAIN_INSET_STEPS) * spacing;
}

export function maxSplitColumnWidth(paneWidth: number, room: number): number {
  return Math.min(MAX_COLUMN_WIDTH, paneWidth + room - SPLIT_COLUMN_RESERVE);
}

export function fitsTwoPanes(width: number): boolean {
  return width >= MIN_TWO_PANE_WIDTH;
}

export function paneWidths(areaWidth: number, share: number): { left: number; right: number } {
  const available = areaWidth - PANE_GAP;
  const left = Math.min(available - MIN_PANE_WIDTH, Math.max(MIN_PANE_WIDTH, available * share));
  return { left, right: available - left };
}
