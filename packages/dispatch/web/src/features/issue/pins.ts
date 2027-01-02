import type { DispatchEvent, UserIssueState, UserState } from "@legion/contracts";

const pinnedItemPrefix = "pinned_items:";
const messageItemPrefix = "message:";

export function eventItemId(event: Pick<DispatchEvent, "id">): string {
  return `event:${event.id}`;
}

export function pinnedItemMarker(id: string): string {
  return `${pinnedItemPrefix}${id}`;
}

/**
 * The item a marker of `dismissed` pins, undefined for one that pins none. The release before this
 * one pins a message by its own kind, and every message is the comment of the same id.
 */
export function pinnedItemId(marker: string): string | undefined {
  if (!marker.startsWith(pinnedItemPrefix)) return undefined;
  const id = marker.slice(pinnedItemPrefix.length);
  return id.startsWith(messageItemPrefix)
    ? conversationItemId("comment", id.slice(messageItemPrefix.length))
    : id;
}

export function pinsItem(marker: string, id: string): boolean {
  return pinnedItemId(marker) === pinnedItemId(pinnedItemMarker(id));
}

export function isPinnedEvent(dismissed: string[], eventId: number): boolean {
  return dismissed.includes(pinnedItemMarker(eventItemId({ id: eventId })));
}

export function pinnedEventIds(dismissed: string[]): string[] {
  const prefix = `${pinnedItemPrefix}event:`;
  return dismissed
    .filter((item) => item.startsWith(prefix))
    .map((item) => item.slice(prefix.length));
}

export const CONVERSATION_PIN_KINDS = ["ask", "comment", "handoff"] as const;
export type ConversationPinKind = (typeof CONVERSATION_PIN_KINDS)[number];

export interface PinnedConversation {
  readonly kind: ConversationPinKind;
  readonly id: string;
}

export function conversationItemId(kind: ConversationPinKind, id: string): string {
  return `${kind}:${id}`;
}

export function isPinnedConversation(dismissed: string[], conversationId: string): boolean {
  return dismissed.some((marker) => pinsItem(marker, conversationId));
}

export function pinnedConversations(dismissed: string[]): PinnedConversation[] {
  const pinned: PinnedConversation[] = [];
  for (const item of new Set(dismissed.map(pinnedItemId))) {
    if (item === undefined) continue;
    const separator = item.indexOf(":");
    const kind = CONVERSATION_PIN_KINDS.find((candidate) => candidate === item.slice(0, separator));
    if (kind !== undefined) pinned.push({ id: item.slice(separator + 1), kind });
  }
  return pinned;
}

export function stateForIssue(state: UserState | undefined, issueKey: string): UserIssueState {
  return state?.[issueKey] ?? { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
}
