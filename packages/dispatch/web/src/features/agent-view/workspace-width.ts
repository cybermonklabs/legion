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

export function clampColumnWidth(width: number): number {
  return Number.isFinite(width)
    ? Math.min(MAX_COLUMN_WIDTH, Math.max(MIN_COLUMN_WIDTH, width))
    : DEFAULT_COLUMN_WIDTH;
}

/** Width the expanded column can take from the pane area's current room plus its own box. */
export function maxSplitColumnWidth(combinedWidth: number): number {
  return Math.min(MAX_COLUMN_WIDTH, combinedWidth - MIN_TWO_PANE_WIDTH);
}

export function fitsTwoPanes(width: number): boolean {
  return width >= MIN_TWO_PANE_WIDTH;
}

export function paneWidths(areaWidth: number, share: number): { left: number; right: number } {
  const available = areaWidth - PANE_GAP;
  const left = Math.min(available - MIN_PANE_WIDTH, Math.max(MIN_PANE_WIDTH, available * share));
  return { left, right: available - left };
}
