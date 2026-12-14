import { SHELL_MAIN_INSET_STEPS, SHELL_RAIL_INSET_STEPS } from "../../theme/shell-classes";

// At 1440px the sidebar and main insets leave 807px for the panes at the default width.
export const DEFAULT_COLUMN_WIDTH = 240;
export const MIN_COLUMN_WIDTH = 200;
export const MAX_COLUMN_WIDTH = 480;
export const WORKSPACE_WIDTH_STEP = 24;

// 390px is the width the live conversation is tested at. The gap matches the Inbox's columns.
export const MIN_PANE_WIDTH = 390;
export const PANE_GAP = 24;
export const MIN_TWO_PANE_WIDTH = 2 * MIN_PANE_WIDTH + PANE_GAP;
export const DEFAULT_PANE_SHARE = 0.5;

const SPLIT_COLUMN_RESERVE = MIN_TWO_PANE_WIDTH + PANE_GAP;

// Apply the same limit in CSS before a resize observer delivers the new measurements.
export const splitColumnMaxWidth = `clamp(${MIN_COLUMN_WIDTH}px, calc(100% - ${SPLIT_COLUMN_RESERVE}px), ${MAX_COLUMN_WIDTH}px)`;

export function clampColumnWidth(width: number): number {
  return Number.isFinite(width)
    ? Math.min(MAX_COLUMN_WIDTH, Math.max(MIN_COLUMN_WIDTH, width))
    : DEFAULT_COLUMN_WIDTH;
}

/** The extra shell inset that becomes available when the rail expands into a column. */
export function railInsetRoom(spacing: number): number {
  return (SHELL_RAIL_INSET_STEPS - SHELL_MAIN_INSET_STEPS) * spacing;
}

/** Room is the expanded column and its gap, or the extra inset reserved by the rail. */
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
