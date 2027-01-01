import type {
  DispatchEvent,
  MessageRead,
  PinnedItemV2,
  UserIssueState,
  UserState,
} from "../../api/types";

export function eventItemId(event: Pick<DispatchEvent, "id">): string {
  return `event:${event.id}`;
}

export type ConversationPinKind = Exclude<PinnedItemV2["kind"], "event"> | "message";

export interface PinnedConversation {
  readonly kind: ConversationPinKind;
  readonly id: string;
}

export function conversationItemId(kind: ConversationPinKind, id: string): string {
  return `${kind}:${id}`;
}

export function pinnedItemOf(itemId: string): PinnedItemV2 {
  const separator = itemId.indexOf(":");
  const kind = itemId.slice(0, separator);
  return {
    id: itemId.slice(separator + 1),
    kind: kind === "message" ? "comment" : (kind as PinnedItemV2["kind"]),
  };
}

export function isPinned(pinnedItems: readonly PinnedItemV2[], itemId: string): boolean {
  const { id, kind } = pinnedItemOf(itemId);
  return pinnedItems.some((item) => item.kind === kind && item.id === id);
}

export function pinnedEventIds(pinnedItems: readonly PinnedItemV2[]): string[] {
  return pinnedItems.filter(({ kind }) => kind === "event").map(({ id }) => id);
}

export function pinnedConversations(
  pinnedItems: readonly PinnedItemV2[],
  messages: readonly MessageRead[] | undefined
): PinnedConversation[] {
  const messageIds = new Set(
    (messages ?? []).flatMap(({ message, replies }) =>
      [message, ...(replies ?? [])].map(({ id }) => id)
    )
  );
  return pinnedItems.flatMap(({ id, kind }): PinnedConversation[] => {
    if (kind === "event") return [];
    return [{ id, kind: kind === "comment" && messageIds.has(id) ? "message" : kind }];
  });
}

export function stateForIssue(state: UserState | undefined, issueKey: string): UserIssueState {
  return state?.[issueKey] ?? { last_read_seq: 0, pinned: false, pinned_items: [], seq: 0 };
}

export function withIssueState(
  states: UserState | undefined,
  issueKey: string,
  written: Partial<UserIssueState>
): UserState {
  return { ...states, [issueKey]: { ...stateForIssue(states, issueKey), ...written } };
}
