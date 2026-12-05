/**
 * Which way a thread's replies read: oldest first, as a conversation is written, or newest
 * first, as a list of what has just happened.
 *
 * One choice for every thread in Dispatch - the Inbox's reading column and its cards, an ask's
 * thread, a document block's thread, a document page's margin thread and the Conversation tab's
 * threads, all of which lay their replies out by it (`thread-layout.ts`). Every control that
 * sets that one choice writes the reader's one preference: the Inbox's View menu; the order
 * control on a thread's head, `ThreadHead`, which the ask card's thread (`inbox/AskThread.tsx`)
 * and the Inbox's reply thread (`inbox/ThreadBody.tsx`) draw; and Threads' own two
 * (dispatch://INFRA-6935, content O9 and U3), the same `ThreadHead` on an opened record (REC-7)
 * and the Thread order of its View menu (SF-9). INFRA-1196's architect approved the one
 * preference as shared (dispatch://INFRA-6935/comment/1a10a40a-b07a-4abb-94bd-38ad9cd85e01). It
 * is kept for the reader's browser, and the stored key is still `inbox.thread-order`: it is the
 * reader's own choice, not worth dropping to a rename.
 */

import { ASK_THREAD_WORDS } from "../ask-body/ask-body-words";
import { useUserPreference } from "../shell/userPreference";

export const THREAD_ORDERS = ["oldest", "newest"] as const;
export type ThreadOrder = (typeof THREAD_ORDERS)[number];

/** What each order is called in the View menu and on a thread's head. The words are the ask
 *  card's (`ask-body/ask-body-words.ts`'s `ASK_THREAD_WORDS`), so the page's own word list
 *  holds every word a thread draws (`issue-page/page-words.ts`'s `DECLARED_WORDS`). */
export const THREAD_ORDER_LABELS: Record<ThreadOrder, string> = {
  newest: ASK_THREAD_WORDS.newest_first,
  oldest: ASK_THREAD_WORDS.oldest_first,
};

/** The reader's thread order, kept for their browser. */
export function useThreadOrder(): [ThreadOrder, (next: ThreadOrder) => void] {
  return useUserPreference<ThreadOrder>(
    "inbox.thread-order",
    (stored) => (stored === "newest" ? "newest" : "oldest"),
    (value) => value
  );
}
