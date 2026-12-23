export const ROW_ATTRIBUTE = "data-inbox-row";

export const ROW_SELECTOR = `[${ROW_ATTRIBUTE}]`;

export const LIST_ATTRIBUTE = "data-inbox-list";
export const INBOX_PANE_SELECTOR = '[data-testid="inbox-pane"]';

export const INBOX_THREAD_SEND = "inbox-thread-reply";

export function inboxThreadSentBy(key: readonly unknown[]): string | undefined {
  return key[0] === INBOX_THREAD_SEND && typeof key[1] === "string" ? key[1] : undefined;
}

export const EMPTY_ATTRIBUTE = "data-inbox-empty";
