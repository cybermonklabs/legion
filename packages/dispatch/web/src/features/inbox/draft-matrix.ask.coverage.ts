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
  1: "1. Which end of its thread the answer box and the reply composer sit at (`composerFirst`) is the reader's thread order (`useThreadOrder`), which the card never sets: a pick in the Inbox's View menu (`DisplayMenu`) changes it for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). The card draws its thread in one place in both orders and hands it the box (`threadWithBox`, (10)), so a pick moves no thread and draws none again, and the fold stays as the reader left it (`AskCard.test.tsx`, \"an open ask's thread keeps its fold and its element when the thread order changes\"). Inside a thread a pick moves the box, and a settled ask's own reply composer, to the thread's other end, which ends its mount at one end and starts it at the other, for the same ask, and the one drawn there holds the ask's one draft (`useAnswerDraft(ask.id)`, `useReplyDraft(ask.id)`), as the composer of a card ended and drawn again does; the shell draws no card before it knows who is signed in, and another person's sign-in forgets every ask draft (`DraftStore.signedIn`).",
  2: '2. Each host draws its cards with one thread, a literal of its own (`thread="collapsed"` in the Conversation and a decision block, `thread="inline"` or the default elsewhere), so no card moves its reply composer between its inline thread and its collapsed one (the card draws `AskThreadDisclosure` or `AskThread` by its `thread` alone); both composers hold the ask\'s one draft (`useReplyDraft(ask.id)`).',
  3: "3. Each host draws its card in one frame, a literal of its own (`frame=\"block\"` in a decision block, the default `card` everywhere else), so no card moves its answer field between the decision block, which draws the question, and the row its bullet starts (`inBlock`); the field holds the ask's one draft (`useAnswerDraft(ask.id)`) in either, as the upload behind it is the form's rather than the field's (`useAskAnswerForm`, `AskAnswerArea`).",
  4: "4. The card draws the ask's record in place of its form once the ask is settled (`completed`). An answer the server records for the reader ends the draft with the form, since it is no longer unsent (`answer-drafts.ts`); a question settled otherwise draws the reader's text under the record, read-only (`unsentAnswer`; `AskCard.test.tsx`, \"a question closed under the reader keeps their unsent answer, out of the form\"), and the draft stays the ask's, so a form drawn for the ask again holds it. A change of the reader's recorded answer (`changing`) draws the form over that answer's own text, which is the form's and no draft (`changeAnswer` in `useAskAnswerForm.ts`).",
  5: '5. An open ask takes no reply composer (`takesReply`): its card\'s one composer answers it, and an open approval request\'s is the note its Approve and Request changes carry (the accepted root R37, "one box"; `AskCard.test.tsx`, "an open approval draws its note box alone, with no reply box beside it"). A reply the reader had not sent under a settled ask that opens again is drawn read-only in the composer\'s place, in either thread (`useUnsentReply`; `AskCard.test.tsx`, "a reply typed under a retracted ask that opens again stays on screen in the inline thread" and "… in the collapsed thread"), and the draft stays the ask\'s, so the composer drawn once the ask is settled again holds it (`AskCard.test.tsx`, "an open approval\'s thread takes a reply once the request settles"). The collapsed thread draws nothing only for an open ask with no replies and no such reply (`replyCount === 0 && !takesReply(ask) && unsentReply === ""`), where there is no composer and no draft to show.',
  6: "6. The thread is the card's own read of its ask's thread (`threadQuery`), of the same ask as the card, and, where Threads pages it (`repliesPage`), the earlier pages of that read the reader asked for (`earlier`). It decides which replies the thread shows and folds (`threadLayout`), and, in the collapsed thread, whether the disclosure draws a retry control in place of the replies and the composer while the read fails (`thread.isError`): that takes the composer off the screen as closing Write a reply does, and the composer drawn when the read lands again holds the ask's draft, as the composer Write a reply opens again does. The box the card hands that thread goes with them (10), and the box drawn when the read lands again holds the ask's answer draft the same way.",
  7: "7. A card draws its thread under its record while the ask is settled, and under its form while the ask is open or the reader is changing their recorded answer (`completed`). An open ask's thread holds no composer (5), so a thread holding one moves between the two only at the reader's own Change answer and its end, which draws the thread afresh, its composer with it, for the same ask: the composer holds the ask's draft, as the composer of a card ended and drawn again does.",
  8: "8. Which replies the reader has not read (`unread`) decides only which replies the thread folds away (`threadLayout`): it never draws, ends, moves or keys a composer, whose place is the order's alone (`composerFirst(order)`, (1)).",
  9: "9. `AskThread` draws no composer where it is passed `showComposer={false}`, which only the collapsed thread passes, drawing `AskThread` for its replies alone: the collapsed thread's composer is the disclosure's own, the `Ask reply, collapsed` rows', and every other `AskThread` takes the default, `true`. So nothing that draws, ends or moves the collapsed thread's `AskThread` (its replies being there, its read, its order, its ask) draws, ends or moves a composer.",
  10: "10. The card hands its thread the box the reader answers in and the controls that send it (`threadWithBox`, `answerBox`, `answerControls`), and the thread places them: which end of the card they stand at is the reader's thread order (1), the controls stand under the whole thread, and the box is the one mount, with the ask's one draft (`useAnswerDraft(ask.id)`), wherever it stands - in the slot the order gives the newest message, and where the thread itself would stand where there are no replies to show or fold. A thread handed no box draws its own reply composer in its place (5), which is what the card hands a settled ask's thread (`completed === null`): the record stands where the box would, and the draft stays the ask's (4).",
  11: "11. The card draws the body's words in its own frame (`framed`), which decides where the bullet hangs and where the options and the thread stand, never which field is mounted: the answer field is the one mount, with the ask's one draft, inside the frame and outside it. Each host draws its card in one frame, a literal of its own (3).",
  12: "12. What the card hands its thread beside the box - the controls that send it, the write that sends a reply, the reply a deep link named, the card's own flow, the thread's read mark and the order control - names no draft and keys no field: the box and the reply composer are each one mount, with the ask's one draft (`useAnswerDraft(ask.id)`, `useReplyDraft(ask.id)`), and each of these only says what stands around them. The one that moves a field is the order (1), and the one that moves it between the thread and the card's pinned foot is (13).",
  13: "13. The card that holds a document pins what answers it at the foot of its column (`pinAnswer`, the design's Part 4, 9.6 row 4): with no reply the box and the controls stand in that pinned block rather than in the thread, and with replies the jump to them stands there while the discussion is off screen. Which card pins is a literal of its host (the Inbox's reading column hands a document; no other host does, and a card with no document pins nothing), and having replies moves the box between the thread's slot and the pinned block as the order moves it between the thread's ends (1): it is the one mount with the ask's one draft wherever it stands (10), and the jump itself draws no field.",
} as const;

/** The answer field's mount, which the ask body draws, with the ask body's own items about it;
 *  and the reply composer's in each thread. */
const ANSWER_MOUNT = "AskBody <MentionField askAnswer={true}>";
const ANSWER_FIELD = `AskBody | ${ANSWER_MOUNT}`;
const INLINE_COMPOSER = "AskThread | AskThread <AskReplyComposer>";
const COLLAPSED_COMPOSER = "AskThreadDisclosure | AskThreadDisclosure <AskReplyComposer>";
/** The same answer field, read where the card and its threads place it: the card hands the box
 *  to the thread, which draws it beside its newest reply (c-fixes row 12), so what the card and
 *  the thread do stands above that one mount. */
const BOX_IN_CARD = `AskCardContent | ${ANSWER_MOUNT}`;
const BOX_IN_THREAD = `AskThread | ${ANSWER_MOUNT}`;
const BOX_IN_COLLAPSED = `AskThreadDisclosure | ${ANSWER_MOUNT}`;

export const coverage: readonly CoverageEntry[] = [
  // The answer field, in its body, whose form the card holds.
  ...answers(
    `${BOX_IN_CARD} | address prop | useAskAnswerForm({ ask })`,
    cells(`${ANSWER} · the card drawn for another ask, then back`, TYPED)
  ),
  // The card hands its content every prop it is given, the ask among them, so the content's
  // answer field and its threads' composers are drawn for the ask the card names.
  ...answers(
    "AskCard | AskCardContent | address prop | <AskCardContent {...props}>",
    cells(`${ANSWER} · the card drawn for another ask, then back`, TYPED),
    cells(`${REPLY} · the card drawn for another ask, then back`, TYPED),
    cells(`${COLLAPSED} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(
    `${ANSWER_FIELD} | address prop | {...props}`,
    cells(`${ANSWER} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers(`${ANSWER_FIELD} | conditional | (inBlock) ? …`, { reason: REASONS[3] }),
  ...answers(`${ANSWER_FIELD} | conditional | !(inBlock) ? …`, { reason: REASONS[3] }),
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
    `${INLINE_COMPOSER} | conditional | (takesReply(ask)) ? …`,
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

  // Where the card draws its inline thread: under its record, and above or below its body.
  ...answers('AskCardContent | AskThread | conditional | !(thread === "collapsed") ? …', {
    reason: REASONS[2],
  }),
  ...answers(
    "AskCardContent | AskThread | address prop | ask={currentAsk}",
    cells(`${REPLY} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers("AskCardContent | AskThread | address prop | order={threadOrder}", {
    reason: REASONS[1],
  }),
  ...answers("AskCardContent | AskThread | address prop | answerControls={controls}", {
    reason: REASONS[12],
  }),
  ...answers(
    "AskCardContent | AskThread | address prop | pinAnswer={documentPanel !== undefined}",
    { reason: REASONS[13] }
  ),
  ...answers("AskCardContent | AskThread | address prop | thread={threadQuery}", {
    reason: REASONS[6],
  }),
  ...answers("AskCardContent | AskThread | address prop | earlier={earlier}", {
    reason: REASONS[6],
  }),
  ...answers("AskCardContent | AskThread | address prop | unread={unreadReplies}", {
    reason: REASONS[8],
  }),

  // Where the card draws its collapsed thread: under its record, and above or below its body.
  ...answers('AskCardContent | AskThreadDisclosure | conditional | (thread === "collapsed") ? …', {
    reason: REASONS[2],
  }),
  ...answers(
    "AskCardContent | AskThreadDisclosure | address prop | ask={currentAsk}",
    cells(`${COLLAPSED} · the card drawn for another ask, then back`, TYPED)
  ),
  ...answers("AskCardContent | AskThreadDisclosure | address prop | order={threadOrder}", {
    reason: REASONS[1],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | address prop | thread={threadQuery}", {
    reason: REASONS[6],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | address prop | unread={unreadReplies}", {
    reason: REASONS[8],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | address prop | answerControls={controls}", {
    reason: REASONS[12],
  }),

  // The answer the card pins at the foot of its column while its document scrolls.
  ...answers(`${INLINE_COMPOSER} | conditional | !(pinned && replies.length === 0) ? …`, {
    reason: REASONS[13],
  }),
  ...answers(`${INLINE_COMPOSER} | conditional | if (pinned && replies.length === 0)`, {
    reason: REASONS[13],
  }),
  ...answers(`${INLINE_COMPOSER} | early return | if (pinned && replies.length === 0) return …`, {
    reason: REASONS[13],
  }),
  ...answers(`${INLINE_COMPOSER} | conditional | (pinned && !threadOnScreen) ? …`, {
    reason: REASONS[13],
  }),
  ...answers(`${BOX_IN_THREAD} | conditional | !(pinned && replies.length === 0) ? …`, {
    reason: REASONS[13],
  }),
  ...answers(`${BOX_IN_THREAD} | conditional | if (pinned && replies.length === 0)`, {
    reason: REASONS[13],
  }),
  ...answers(`${BOX_IN_THREAD} | early return | if (pinned && replies.length === 0) return …`, {
    reason: REASONS[13],
  }),
  ...answers(`${BOX_IN_THREAD} | conditional | (pinned && !threadOnScreen) ? …`, {
    reason: REASONS[13],
  }),

  // Where the collapsed thread draws `AskThread` for its replies alone.
  ...answers("AskThreadDisclosure | AskThread | conditional | !(replyCount === 0) ? …", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | ask={ask}", { reason: REASONS[9] }),
  ...answers("AskThreadDisclosure | AskThread | address prop | order={order}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | showComposer={false}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | answerControls={answerControls}", {
    reason: REASONS[12],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | thread={thread}", {
    reason: REASONS[9],
  }),
  ...answers("AskThreadDisclosure | AskThread | address prop | unread={unread}", {
    reason: REASONS[9],
  }),
  ...answers(`${ANSWER_FIELD} | conditional | (threadWithBox === undefined) ? …`, {
    reason: REASONS[10],
  }),
  ...answers(`${ANSWER_FIELD} | conditional | !(threadWithBox === undefined) ? …`, {
    reason: REASONS[10],
  }),
  ...answers(`${ANSWER_FIELD} | conditional | (framed) ? …`, { reason: REASONS[11] }),
  ...answers(`${ANSWER_FIELD} | conditional | !(framed) ? …`, { reason: REASONS[11] }),
  ...answers(`${INLINE_COMPOSER} | conditional | !(answerBox === undefined) ? …`, {
    reason: REASONS[10],
  }),

  // The box the card hands its thread, read where the thread and the card place it: the card
  // picks which thread draws it, the thread which end of itself it stands at, and whether it
  // stands where the thread would (c-fixes row 12).
  ...answers(`${BOX_IN_CARD} | conditional | (thread === "collapsed") ? …`, {
    reason: REASONS[2],
  }),
  ...answers(`${BOX_IN_CARD} | conditional | !(thread === "collapsed") ? …`, {
    reason: REASONS[2],
  }),
  ...answers(`${BOX_IN_THREAD} | conditional | (composerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(`${BOX_IN_THREAD} | conditional | !(composerFirst) ? …`, { reason: REASONS[1] }),
  ...answers(`${BOX_IN_THREAD} | conditional | !(answerBox === undefined) ? …`, {
    reason: REASONS[10],
  }),
  ...answers(`${BOX_IN_COLLAPSED} | conditional | (composerFirst(order)) ? …`, {
    reason: REASONS[1],
  }),
  ...answers(`${BOX_IN_COLLAPSED} | conditional | !(composerFirst(order)) ? …`, {
    reason: REASONS[1],
  }),
  ...answers(`${BOX_IN_COLLAPSED} | conditional | (replyCount === 0) ? …`, {
    reason: REASONS[10],
  }),
  ...answers(`${BOX_IN_COLLAPSED} | conditional | !(replyCount === 0) ? …`, {
    reason: REASONS[10],
  }),
  ...answers(
    `${BOX_IN_COLLAPSED} | conditional | if (replyCount === 0 && !takesReply(ask) && unsentReply === "")`,
    { reason: REASONS[10] }
  ),
  ...answers(
    `${BOX_IN_COLLAPSED} | early return | if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return …`,
    { reason: REASONS[10] }
  ),
  ...answers(`${BOX_IN_COLLAPSED} | early return | if (thread.isError) return …`, {
    reason: REASONS[6],
  }),

  // Where the card and its body draw the thread that holds the reply composer: the card's
  // record, its frame and the box it hands over stand above it.
  ...answers("AskCardContent | AskThread | conditional | if (completed !== null && inBlock)", {
    reason: REASONS[7],
  }),
  ...answers(
    "AskCardContent | AskThread | early return | if (completed !== null && inBlock) return …",
    { reason: REASONS[7] }
  ),
  ...answers("AskCardContent | AskThread | conditional | (completed !== null) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskCardContent | AskThread | conditional | !(completed !== null) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskCardContent | AskThread | conditional | if (inBlock)", { reason: REASONS[3] }),
  ...answers("AskCardContent | AskThread | early return | if (inBlock) return …", {
    reason: REASONS[3],
  }),
  ...answers("AskCardContent | AskThread | conditional | (completed === null) ? …", {
    reason: REASONS[10],
  }),
  ...answers("AskCardContent | AskThread | address prop | answerBox={box}", {
    reason: REASONS[10],
  }),
  ...answers("AskBody | AskThread | conditional | !(threadWithBox === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers("AskBody | AskThread | early return | if (completed !== null) return …", {
    reason: REASONS[7],
  }),
  ...answers("AskBody | AskThread | conditional | (inBlock) ? …", { reason: REASONS[3] }),
  ...answers("AskBody | AskThread | conditional | !(inBlock) ? …", { reason: REASONS[3] }),
  ...answers("AskBody | AskThread | conditional | (framed) ? …", { reason: REASONS[11] }),
  ...answers("AskBody | AskThread | conditional | !(framed) ? …", { reason: REASONS[11] }),
  ...answers("AskThreadDisclosure | AskThread | conditional | (composerFirst(order)) ? …", {
    reason: REASONS[1],
  }),
  ...answers("AskThreadDisclosure | AskThread | conditional | !(composerFirst(order)) ? …", {
    reason: REASONS[1],
  }),
  ...answers("AskThreadDisclosure | AskThread | early return | if (thread.isError) return …", {
    reason: REASONS[6],
  }),
  ...answers(
    'AskThreadDisclosure | AskThread | early return | if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return …',
    { reason: REASONS[5] }
  ),
  ...answers("AskThreadDisclosure | AskThread | address prop | answerBox={answerBox}", {
    reason: REASONS[10],
  }),

  // The same places, above the collapsed thread the Conversation and a decision block draw.
  ...answers(
    "AskCardContent | AskThreadDisclosure | conditional | if (completed !== null && inBlock)",
    { reason: REASONS[7] }
  ),
  ...answers(
    "AskCardContent | AskThreadDisclosure | early return | if (completed !== null && inBlock) return …",
    { reason: REASONS[7] }
  ),
  ...answers("AskCardContent | AskThreadDisclosure | conditional | (completed !== null) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | conditional | !(completed !== null) ? …", {
    reason: REASONS[7],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | conditional | if (inBlock)", {
    reason: REASONS[3],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | early return | if (inBlock) return …", {
    reason: REASONS[3],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | conditional | (completed === null) ? …", {
    reason: REASONS[10],
  }),
  ...answers("AskCardContent | AskThreadDisclosure | address prop | answerBox={box}", {
    reason: REASONS[10],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(threadWithBox === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers("AskBody | AskThreadDisclosure | early return | if (completed !== null) return …", {
    reason: REASONS[7],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | (inBlock) ? …", {
    reason: REASONS[3],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(inBlock) ? …", {
    reason: REASONS[3],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | (framed) ? …", {
    reason: REASONS[11],
  }),
  ...answers("AskBody | AskThreadDisclosure | conditional | !(framed) ? …", {
    reason: REASONS[11],
  }),
];
