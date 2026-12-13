/** The attribute every Inbox ask row carries, valued with its ask id: the list's keyboard, viewport
 *  and jump target. Group headers and band labels never carry it. */
export const ROW_ATTRIBUTE = "data-inbox-row";

/** Every Inbox ask row. */
export const ROW_SELECTOR = `[${ROW_ATTRIBUTE}]`;

export const LIST_ATTRIBUTE = "data-inbox-list";
export const INBOX_PANE_SELECTOR = '[data-testid="inbox-pane"]';

export const INBOX_THREAD_SEND = "inbox-thread-reply";

export function inboxThreadSentBy(key: readonly unknown[]): string | undefined {
  return key[0] === INBOX_THREAD_SEND && typeof key[1] === "string" ? key[1] : undefined;
}

/** The attribute the Inbox's empty message carries: what a press of the selection bar that leaves
 *  no row hands the focus to (`usePaneSelection`). */
export const EMPTY_ATTRIBUTE = "data-inbox-empty";
