/**
 * The draft matrix's coverage list, ask card (INFRA-1503): each composer census item that
 * `draft-matrix.ask.test.tsx` answers for, held to one of its tests or to one of the numbered
 * reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The hosts as the matrix file's titles name them. */
const ANSWER = "Ask answer";
const REPLY = "Ask reply";
const COLLAPSED = "Ask reply, collapsed";

/** Each cell writes its draft typed (the file's header). */
const TYPED = ["typed"];

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. Which side of the ask's thread the answer field sits on, and which end of the thread the reply composer sits at (`answerFirst`, `composerFirst`), is the reader's thread order (`useThreadOrder`), which the card never sets: a pick in the Inbox's display menu changes it for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). The card hands its body the thread with the order's side (`AskBodyProps.thread`, `AskBodyProps.answerFirst`), and the body draws, under the question, the form that holds its answer field and the thread as one list of two blocks, each keyed by a literal of its own (`answer`, `thread`), so a pick moves the answer field past the thread on screen with both still mounted. Inside a thread a pick moves the reply composer to the thread's other end, which ends its mount at one end and starts it at the other, for the same ask, and the composer drawn there holds the ask's one draft (`useReplyDraft(ask.id)`), as the composer of a card ended and drawn again does; the shell draws no card before it knows who is signed in, and another person's sign-in forgets every ask draft (`DraftStore.signedIn`).",
  2: '2. Each host draws its cards with one thread, a literal of its own (`thread="collapsed"` in the Conversation and a decision block, `thread="inline"` or the default elsewhere), so no card moves its reply composer between its inline thread and its collapsed one (the card draws `AskThreadDisclosure` or `AskThread` by its `thread` alone); both composers hold the ask\'s one draft (`useReplyDraft(ask.id)`).',
  3: "3. Each host chooses its frame. `AskCard` supplies its own frame (`framed`), including where a decision block supplies its head placement (`inBlock`); an unframed dashboard body draws its own bullet. These placements do not change the ask's answer or reply draft keys (`useAnswerDraft(ask.id)`, `useReplyDraft(ask.id)`). The upload belongs to the answer form, not its wrapper.",
  4: "4. The card draws the ask's record in place of its form once the ask is settled (`completed`). An answer the server records for the reader ends the draft with the form, since it is no longer unsent (`answer-drafts.ts`); a question settled otherwise draws the reader's text under the record, read-only (`unsentAnswer`; `AskCard.test.tsx`, \"a question closed under the reader keeps their unsent answer, out of the form\"), and the draft stays the ask's, so a form drawn for the ask again holds it. A change of the reader's recorded answer (`changing`) draws the form over that answer's own text, which is the form's and no draft (`changeAnswer` in `useAskAnswerForm.ts`); while the change is open the form says only that a change is under way (`answer-changes.ts`), and the Inbox keeps the row it is drawn in until the change is sent or cancelled or the reader's own Dismiss takes the row (`changeUnderWay` in `pane-selection.ts`, `Inbox.reply-kept.test.tsx`, `Inbox.done.test.tsx`).",
  5: '5. An open ask takes no reply composer (`takesReply`): its card\'s one composer answers it. A reply the reader had not sent under a settled ask that opens again is drawn read-only in the composer\'s place, in either thread (`useUnsentReply`; `AskCard.test.tsx`, "a reply typed under a retracted ask that opens again stays on screen in the inline thread" and "… in the collapsed thread"), and the draft stays the ask\'s, so the composer drawn once the ask is settled again holds it. The collapsed thread draws nothing only for an open ask with no replies and no such reply (`replyCount === 0 && !takesReply(ask) && unsentReply === ""`), where there is no composer and no draft to show.',
  6: "6. The thread is its host's own read of its ask's thread (`useAskThreadRead`: the card's `threadQuery`, the approval request's `thread` in `ApprovalExchange`), of the same ask as the host. It decides which replies the thread shows and folds (`threadLayout`), and, in the collapsed thread, whether the disclosure draws a retry control in place of the replies and the composer while the read fails (`thread.isError`): that takes the composer off the screen as closing Write a reply does, and the composer drawn when the read lands again holds the ask's draft, as the composer Write a reply opens again does.",
  7: "7. A card draws its thread under its record while the ask is settled, and hands it to its body while the ask is open or the reader is changing their recorded answer (`completed`). An open ask's thread holds no reply composer (5). The reader's Change answer and its end can move a thread with a composer between those placements. The composer remounts for the same ask and reads that ask's draft, as it does when the card ends and is drawn again.",
  8: "8. Which replies the reader has not read (`unread`) decides only which replies the thread folds away (`threadLayout`): it never draws, ends, moves or keys a composer, whose place is the order's alone (`composerFirst(order)`, (1)).",
  9: "9. `AskThread` draws no composer where it is passed `showComposer={false}`, which only the collapsed thread passes, drawing `AskThread` for its replies alone: the collapsed thread's composer is the disclosure's own, the `Ask reply, collapsed` rows', and every other `AskThread` takes the default, `true`. So nothing that draws, ends or moves the collapsed thread's `AskThread` (its replies being there, its read, its order, its ask) draws, ends or moves a composer.",
  10: "10. The Inbox reading pane's approval request draws its ask's inline thread alone (`AskThread`), with no card (`ApprovalExchange` in `ReadingPane.tsx`): its reply composer standing under the open ask too (`repliesWhileOpen`, a literal of its own, which no card passes), from its own read of the ask's thread (6), in the reader's order (1). Its column keys it by its request's ask (`<ApprovalExchange key={ask.id}>` in `ApprovalBody`), so it is never drawn for another ask, and the ask the thread stands under (`current`) is that ask, as the read reads it once settled: its composer holds the ask's one draft (`useReplyDraft(ask.id)`), as every other composer of the ask does, and the census follows it no further up (`APPROVAL_EXCHANGE` in `__tests__/composer-census/trees.ts`), as it follows a card no further.",
  11: "11. A card showing a loading document draws no answer or thread. When the document hosts the decision, the outer card draws the document instead of either composer (`documentReading`); the decision block draws them using the same ask's draft keys. When the document cannot host the decision, the thread pane shows the thread alone.",
  12: "12. The card's `replyIds` selects replies to display for the same ask, including when the collapsed disclosure passes it to the inline thread. It does not change the composer key or its draft.",
  13: "13. A Threads record supplies its own reply order and depth. Its existing reply composer stays at the foot for the same ask and holds the same draft.",
} as const;

/** The answer field's mount, which the ask body draws, with the ask body's own items about it;
 *  and the reply composer's in each thread. */
const ANSWER_MOUNT = "AskBody <MentionField askAnswer={true}>";
const ANSWER_FIELD = `AskBody | ${ANSWER_MOUNT}`;
const INLINE_COMPOSER = "AskThread | AskThread <AskReplyComposer>";
const COLLAPSED_COMPOSER = "AskThreadDisclosure | AskThreadDisclosure <AskReplyComposer>";

export const coverage: readonly CoverageEntry[] = [
  // The answer field, in its body, whose form the card holds.
  ...answers(
    `AskCard | ${ANSWER_MOUNT} | address prop | useAskAnswerForm({ ask })`,
    cells(`${ANSWER} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(
    `${ANSWER_FIELD} | address prop | {...props}`,
    cells(`${ANSWER} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(`${ANSWER_FIELD} | conditional | (inBlock || framed) ? …`, { reason: REASONS[3] }),
  ...answers(`${ANSWER_FIELD} | conditional | !(inBlock || framed) ? …`, { reason: REASONS[3] }),
  ...answers(`${ANSWER_FIELD} | early return | if (documentReading !== undefined) return …`, {
    reason: REASONS[11],
  }),
  ...answers(`${ANSWER_FIELD} | conditional | (answerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(`${ANSWER_FIELD} | conditional | !(answerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(`${ANSWER_FIELD} | key | <form key="answer">`, { reason: REASONS[1] }),
  ...answers(`${ANSWER_FIELD} | key | <Fragment key="answer">`, { reason: REASONS[1] }),
  ...answers(`${ANSWER_FIELD} | early return | if (completed !== null) return …`, {
    reason: REASONS[4],
  }),
  ...answers(
    `${ANSWER_FIELD} | lifetime | <MentionField askAnswer={true}>`,
    cells(`${ANSWER} · the page reloaded, then back`, TYPED)
  ),

  // The reply composer, in the card's inline thread.
  ...answers(
    `${INLINE_COMPOSER} | address prop | ask={ask}`,
    cells(`${REPLY} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(
    `${INLINE_COMPOSER} | conditional | (repliesWhileOpen || takesReply(ask)) ? …`,
    { reason: REASONS[5] },
    { reason: REASONS[10] }
  ),
  ...answers(`${INLINE_COMPOSER} | conditional | !(!showComposer) ? …`, { reason: REASONS[9] }),
  ...answers(`${INLINE_COMPOSER} | conditional | (composerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(`${INLINE_COMPOSER} | conditional | !(composerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(
    `${INLINE_COMPOSER} | lifetime | <AskReplyComposer>`,
    cells(`${REPLY} · the page reloaded, then back`, TYPED)
  ),

  // The reply composer, behind the collapsed thread's Write a reply.
  ...answers(
    `${COLLAPSED_COMPOSER} | address prop | ask={ask}`,
    cells(`${COLLAPSED} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(
    `${COLLAPSED_COMPOSER} | conditional | (composerOpen) ? …`,
    cells(`${COLLAPSED} · Write a reply closed, then opened`, TYPED)
  ),
  ...answers(`${COLLAPSED_COMPOSER} | conditional | !(!takesReply(ask)) ? …`, {
    reason: REASONS[5],
  }),
  ...answers(`${COLLAPSED_COMPOSER} | conditional | (composerFirst(order)) ? …`, {
    reason: REASONS[1],
  }),
  ...answers(`${COLLAPSED_COMPOSER} | conditional | !(composerFirst(order)) ? …`, {
    reason: REASONS[1],
  }),
  ...answers(
    `${COLLAPSED_COMPOSER} | early return | if (thread.isError) return …`,
    { reason: REASONS[6] },
    cells(`${COLLAPSED} · Write a reply closed, then opened`, TYPED)
  ),
  ...answers(
    `${COLLAPSED_COMPOSER} | early return | if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return …`,
    { reason: REASONS[5] }
  ),
  ...answers(
    `${COLLAPSED_COMPOSER} | lifetime | <AskReplyComposer>`,
    cells(`${COLLAPSED} · the page reloaded, then back`, TYPED)
  ),

  // Where the card draws its inline thread: under its record, and in its body while the ask takes
  // an answer.
  ...answers('AskCard | AskThread | conditional | !(thread === "collapsed") ? …', {
    reason: REASONS[2],
  }),
  ...answers(
    "AskCard | AskThread | conditional | (readThread && completed !== null) ? …",
    { reason: REASONS[7] },
    cells(`${REPLY} · the card ended, then drawn again`, TYPED)
  ),
  ...answers(
    "AskCard | AskThread | conditional | (readThread && completed === null) ? …",
    { reason: REASONS[7] },
    cells(`${REPLY} · the card ended, then drawn again`, TYPED)
  ),
  ...answers(
    "AskCard | AskThread | address prop | ask={currentAsk}",
    cells(`${REPLY} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers("AskCard | AskThread | address prop | order={threadOrder}", { reason: REASONS[1] }),
  ...answers("AskCard | AskThread | address prop | thread={threadQuery}", {
    reason: REASONS[6],
  }),
  ...answers("AskCard | AskThread | address prop | unread={unreadReplies}", {
    reason: REASONS[8],
  }),

  // Where the card draws its collapsed thread: under its record, and in its body while the ask
  // takes an answer.
  ...answers('AskCard | AskThreadDisclosure | conditional | (thread === "collapsed") ? …', {
    reason: REASONS[2],
  }),
  ...answers(
    "AskCard | AskThreadDisclosure | conditional | (readThread && completed !== null) ? …",
    { reason: REASONS[7] },
    cells(`${COLLAPSED} · the card ended, then drawn again`, TYPED)
  ),
  ...answers(
    "AskCard | AskThreadDisclosure | conditional | (readThread && completed === null) ? …",
    { reason: REASONS[7] },
    cells(`${COLLAPSED} · the card ended, then drawn again`, TYPED)
  ),
  ...answers(
    "AskCard | AskThreadDisclosure | address prop | ask={currentAsk}",
    cells(`${COLLAPSED} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers("AskCard | AskThreadDisclosure | address prop | order={threadOrder}", {
    reason: REASONS[1],
  }),
  ...answers("AskCard | AskThreadDisclosure | address prop | thread={threadQuery}", {
    reason: REASONS[6],
  }),
  ...answers("AskCard | AskThreadDisclosure | address prop | unread={unreadReplies}", {
    reason: REASONS[8],
  }),

  // Where the body draws the thread the card hands it: under the question, beside its form.
  ...answers("AskBody | AskThread | conditional | (inBlock || framed) ? …", { reason: REASONS[3] }),
  ...answers("AskBody | AskThread | conditional | !(inBlock || framed) ? …", {
    reason: REASONS[3],
  }),
  ...answers("AskBody | AskThread | conditional | !(thread === undefined) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskBody | AskThread | conditional | (answerFirst) ? …", { reason: REASONS[1] }),
  ...answers("AskBody | AskThread | conditional | !(answerFirst) ? …", { reason: REASONS[1] }),
  ...answers('AskBody | AskThread | key | <div key="thread">', { reason: REASONS[1] }),
  ...answers(
    "AskBody | AskThread | early return | if (completed !== null) return …",
    { reason: REASONS[7] },
    cells(`${REPLY} · the card ended, then drawn again`, TYPED)
  ),
  ...answers("AskBody | AskThreadDisclosure | conditional | (inBlock || framed) ? …", {
    reason: REASONS[3],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(inBlock || framed) ? …", {
    reason: REASONS[3],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(thread === undefined) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | (answerFirst) ? …", {
    reason: REASONS[1],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(answerFirst) ? …", {
    reason: REASONS[1],
  }),
  ...answers('AskBody | AskThreadDisclosure | key | <div key="thread">', { reason: REASONS[1] }),
  ...answers(
    "AskBody | AskThreadDisclosure | early return | if (completed !== null) return …",
    { reason: REASONS[7] },
    cells(`${COLLAPSED} · the card ended, then drawn again`, TYPED)
  ),
  // The card uses the same layout and document gates for either thread placement.
  ...["AskThread", "AskThreadDisclosure"].flatMap((thread) => [
    ...answers(`AskBody | ${thread} | early return | if (documentReading !== undefined) return …`, {
      reason: REASONS[11],
    }),
    ...answers(`AskCard | ${thread} | conditional | (documentReading !== undefined) ? …`, {
      reason: REASONS[11],
    }),
    ...answers(`AskCard | ${thread} | conditional | !(documentReading !== undefined) ? …`, {
      reason: REASONS[11],
    }),
    ...answers(`AskCard | ${thread} | conditional | !(documentLoading) ? …`, {
      reason: REASONS[11],
    }),
    ...answers(`AskCard | ${thread} | conditional | (inBlock) ? …`, { reason: REASONS[3] }),
    ...answers(`AskCard | ${thread} | conditional | !(inBlock) ? …`, { reason: REASONS[3] }),
    ...answers(`AskCard | ${thread} | address prop | replyIds={replyIds}`, { reason: REASONS[12] }),
  ]),
  ...answers("AskCard | AskThread | address prop | placedReplies={placedReplies}", {
    reason: REASONS[13],
  }),

  // Where the reading pane's approval request draws the inline thread, with no card.
  ...answers("ApprovalExchange | AskThread | address prop | ask={current}", {
    reason: REASONS[10],
  }),
  ...answers(
    "ApprovalExchange | AskThread | address prop | order={order}",
    { reason: REASONS[1] },
    { reason: REASONS[10] }
  ),
  ...answers("ApprovalExchange | AskThread | address prop | repliesWhileOpen", {
    reason: REASONS[10],
  }),
  ...answers(
    "ApprovalExchange | AskThread | address prop | thread={thread}",
    { reason: REASONS[6] },
    { reason: REASONS[10] }
  ),

  // Where the collapsed thread draws `AskThread` for its replies alone.
  ...answers("AskThreadDisclosure | AskThread | conditional | !(replyCount === 0) ? …", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | conditional | (composerFirst(order)) ? …", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | conditional | !(composerFirst(order)) ? …", {
    reason: REASONS[9],
  }),
  ...answers('AskThreadDisclosure | AskThread | key | <AskThread key="thread">', {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | early return | if (thread.isError) return …", {
    reason: REASONS[9],
  }),
  ...answers(
    'AskThreadDisclosure | AskThread | early return | if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return …',
    { reason: REASONS[9] }
  ),
  ...answers("AskThreadDisclosure | AskThread | address prop | ask={ask}", { reason: REASONS[9] }),
  ...answers("AskThreadDisclosure | AskThread | address prop | order={order}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | replyIds={replyIds}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | showComposer={false}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | thread={thread}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | unread={unread}", {
    reason: REASONS[9],
  }),
];
