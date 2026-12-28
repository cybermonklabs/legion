export interface InboxEntryState {
  inboxDefaultPick?: true;
  inboxOverList?: true;
}

export function inboxEntryState(state: unknown): InboxEntryState {
  if (typeof state !== "object" || state === null) return {};
  const { inboxDefaultPick, inboxOverList } = state as Record<string, unknown>;
  return {
    ...(inboxDefaultPick === true ? { inboxDefaultPick: true } : {}),
    ...(inboxOverList === true ? { inboxOverList: true } : {}),
  };
}
