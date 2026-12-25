import type { DispatchEvent, UserIssueState, UserState } from "../../api/types";

const pinnedItemPrefix = "pinned_items:";

export function eventItemId(event: Pick<DispatchEvent, "id">): string {
  return `event:${event.id}`;
}

export function pinnedItemMarker(id: string): string {
  return `${pinnedItemPrefix}${id}`;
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

export const CONVERSATION_PIN_KINDS = ["ask", "comment", "message", "handoff"] as const;
export type ConversationPinKind = (typeof CONVERSATION_PIN_KINDS)[number];

export interface PinnedConversation {
  readonly kind: ConversationPinKind;
  readonly id: string;
}

export function conversationItemId(kind: ConversationPinKind, id: string): string {
  return `${kind}:${id}`;
}

export function isPinnedConversation(dismissed: string[], conversationId: string): boolean {
  return dismissed.includes(pinnedItemMarker(conversationId));
}

export function pinnedConversations(dismissed: string[]): PinnedConversation[] {
  const pinned: PinnedConversation[] = [];
  for (const item of dismissed) {
    if (!item.startsWith(pinnedItemPrefix)) continue;
    const marker = item.slice(pinnedItemPrefix.length);
    const separator = marker.indexOf(":");
    const kind = CONVERSATION_PIN_KINDS.find(
      (candidate) => candidate === marker.slice(0, separator)
    );
    if (kind !== undefined) pinned.push({ id: marker.slice(separator + 1), kind });
  }
  return pinned;
}

const UNTOUCHED_ISSUE: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

export function stateForIssue(state: UserState | undefined, issueKey: string): UserIssueState {
  return state?.[issueKey] ?? UNTOUCHED_ISSUE;
}
