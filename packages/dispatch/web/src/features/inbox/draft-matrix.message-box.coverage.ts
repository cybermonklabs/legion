/**
 * The draft matrix's coverage list, Inbox message box (INFRA-1503): each composer census item that
 * `draft-matrix.message-box.test.tsx` answers for, held to one of its tests or to one of the
 * numbered reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The host as the matrix file's titles name it. */
const HOST = "Inbox message box";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. The box draws no Back of its own; Escape from the reading column takes focus back to its row (`Inbox`'s `back`), and below the column's width there is no column to leave (11).",
  2: "2. The box always answers its thread's root message (`replyTo` names `thread.thread_id`'s message), so a newer message in the thread does not move it, and it is never elsewhere.",
  3: "3. The column draws no collapse of the thread; leaving it is the move to another row.",
  4: "4. A standing box's reply is its own address, so it draws no Cancel reply (asserted absent).",
  5: "5. The box has no anchor, so it draws no Close (asserted absent below).",
  6: "6. The issue picker is an Agents row's (`AgentMessageComposer`), and an issue message thread's box is a `MentionComposer` of its own, no Agents row's composer.",
  7: "7. `MessageThreadBody` draws a loading line or an error in place of the thread while the issue's messages are read or their read fails, which unmounts the box as the move to another row does, and the box drawn when the read lands again is the one that row draws.",
  8: "8. Which end of the thread the box sits at (`composerFirst`, from `useThreadOrder`) is the reader's thread order, which a pick in the Inbox's display menu changes for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). A pick moves the box to the other end of its thread on screen, at the same thread and under the same send name (`threadSendKey`), so the box there holds what the box held, as the box drawn on the move to another row and back does; the shell draws no thread before it knows who is signed in, and another person is the sign-in file's row.",
  9: "9. The Inbox page draws one reply box for the row the reader opens: in the reading column beside the list, or under the strip in the reading view that replaces it, both in `ReadingPane`. The drawer instead draws the box in its one open card. Closing that card or opening another row unmounts the box; reopening the thread restores its draft under the same `threadSendKey`. Resizing across the column's width, going back to the list, closing the drawer, leaving the Inbox route, or losing the selected row to an empty list, loading line or error also unmounts the box.",
  10: "10. The box answers its thread's root message and is drawn only while the read holds it (`root === undefined` draws none), so a read without the root leaves no message to answer, and a read that holds it again draws the box at the same thread, as the move to another row and back does.",
  11: "11. On the page and in the drawer (`pane={false}`), short rows contain no reply box. In the drawer, a press opens one `ThreadRowCard` in place; its box is the same `MessageThreadBody` as in the column. Collapsing the card, switching rows, leaving the list or closing the drawer unmounts the box as described in (9). Focus, scroll and address changes that leave the same card open do not move the box. The app shell's forms are the sign-in file's.",
  12: "12. A root message its author deleted takes no reply (`409 POST_DELETED`), so no box is drawn under it, as the margin's card draws no reply composer under a deleted root, and the box leaves the page as a read without the root takes it (10): a reply the reader kept for the thread - typed in the box, or a send refused or stopped - is drawn itself in its place, saying the message was deleted, with Discard my draft and no Send (`KeptReplyToDeleted`), as `ThreadBody.test.tsx`'s \"a comment thread whose root is deleted draws no box, and keeps the reply typed there\" holds it for a comment thread's box.",
} as const;

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "ThreadTurns | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | (composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    "ThreadTurns | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | key | key={`composer:${thread.thread_id}`}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | mutationKey={threadSendKey(thread.thread_id)}",
    cells(`${HOST} · the column moves to another row, then back`),
    { row: `${HOST} · Close, then Discard draft? · cannot make: the box draws no Close` },
    { reason: REASONS[1] },
    { reason: REASONS[3] },
    { reason: REASONS[5] },
    { reason: REASONS[6] }
  ),
  ...answers(
    'MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | owner={{ issueKey, kind: "issue" }}',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "message", questionDocument: root.question_document, ...(target === null || target === undefined ? {} : { thread: { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target }, }), }}',
    cells(`${HOST} · Escape in the field`),
    { row: `${HOST} · Cancel reply · cannot make: a standing box draws no Cancel reply` },
    { reason: REASONS[2] },
    { reason: REASONS[4] }
  ),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(root === undefined) ? …",
    { reason: REASONS[10] }
  ),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(postDeletion(root) !== null) ? …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | early return | if (messages.isPending) return …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | early return | if (messages.isError) return …",
    { reason: REASONS[7] }
  ),
  ...answers('InboxBody | ReadingPane | conditional | (mode === "columns") ? …', {
    reason: REASONS[9],
  }),
  ...answers('InboxBody | ReadingPane | conditional | !(mode === "columns") ? …', {
    reason: REASONS[9],
  }),
  ...answers("InboxBody | ReadingPane | conditional | (readingView) ? …", { reason: REASONS[9] }),
  ...answers("InboxDrawer | Inbox | early return | if (!open) return …", { reason: REASONS[9] }),
  ...answers('AppShell | InboxPage | route | <Route path="/">', { reason: REASONS[9] }),
  ...answers('AppShell | InboxPage | route | <Route path="/credentials/*">', {
    reason: REASONS[9],
  }),
  ...answers('ShellRoutes | InboxPage | route | <Route path="/">', { reason: REASONS[9] }),
  ...answers('ShellRoutes | InboxPage | route | <Route path="/credentials/*">', {
    reason: REASONS[9],
  }),
  ...answers(
    "ThreadBody | MessageThreadBody | conditional | !(issueKey === undefined) ? …",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | MessageThreadBody | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | MessageThreadBody | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | MessageThreadBody | conditional | if (row.kind === "message")',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | MessageThreadBody | address prop | issueKey={issueKey}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | MessageThreadBody | address prop | thread={row}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("AppShell | InboxDrawer | form | open={inboxDrawerOpen}", { reason: REASONS[11] }),
  ...answers(
    "MessageThreadBody | MessageThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | lifetime | <MentionComposer mutationKey={threadSendKey(thread.thread_id)}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
];
