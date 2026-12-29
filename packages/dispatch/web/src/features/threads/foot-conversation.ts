/** The share of the pane's height an item must leave free, beside the foot's line and box, for
 *  its conversation to stand open when the item opens. */
export const OPEN_SHARE = 0.35;

/** The share of the pane's height the open replies may take at most. Replies that fit take
 *  their own height and scroll nowhere; only past this height does their area scroll. */
export const OPEN_CAP_SHARE = 0.5;

export interface FootHeights {
  /** The pane's column: the scroller and the foot under it. */
  readonly pane: number;
  /** The item the scroller holds: its head, its request or question, its documents. */
  readonly item: number;
  /** The foot without the open replies: the conversation's line and the box. */
  readonly foot: number;
}

/** Whether the conversation stands open: the item and the foot leave at least `OPEN_SHARE` of
 *  the pane free. A pane with no height has no room. */
export function conversationOpens({ foot, item, pane }: FootHeights): boolean {
  if (pane <= 0) return false;
  return pane - item - foot >= OPEN_SHARE * pane;
}

/** The most height the open replies may take in a pane of `pane` pixels. */
export function openRepliesCap(pane: number): number {
  return Math.max(0, Math.floor(pane * OPEN_CAP_SHARE));
}

export function repliesWords(count: number): string {
  return `${count} ${count === 1 ? "reply" : "replies"}`;
}
