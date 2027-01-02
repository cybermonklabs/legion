export const OPEN_SHARE = 0.35;

export const OPEN_CAP_SHARE = 0.5;

export interface FootHeights {
  readonly pane: number;
  readonly item: number;
  readonly foot: number;
}

export function conversationOpens({ foot, item, pane }: FootHeights): boolean {
  if (pane <= 0) return false;
  return pane - item - foot >= OPEN_SHARE * pane;
}

export function openRepliesCap(pane: number): number {
  return Math.max(0, Math.floor(pane * OPEN_CAP_SHARE));
}

/** The closed conversation's words where its newest reply already stands whole above it. */
export const CONVERSATION_WORD = "Conversation";

export function repliesWords(count: number): string {
  return `${count} ${count === 1 ? "reply" : "replies"}`;
}
