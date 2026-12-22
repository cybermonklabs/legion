/**
 * The draft matrix's coverage list, Inbox thread box (INFRA-1503): each composer census item that
 * `draft-matrix.thread-box.test.tsx` answers for, held to one of its tests or to one of the
 * numbered reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The host as the matrix file's titles name it. */
const HOST = "Inbox thread box";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. The box draws no Back of its own; Escape from the reading column takes focus back to its row (`Inbox`'s `back`), and below the column's width there is no column to leave (13).",
  2: "2. Elsewhere needs a held refusal; the typed version is the unmount row.",
  3: "3. The column draws no collapse of the thread; leaving it is the move to another row.",
  4: "4. A standing box's reply is its own address, so it draws no Cancel reply (asserted absent).",
  5: "5. The box has no anchor, so it draws no Close (asserted absent below).",
  6: "6. An Agent row's box always answers a message of its thread (`agentReplyTo`), and its `AgentMessageComposer` draws the issue picker only while it answers none, so it draws no issue picker (asserted absent below).",
  7: "7. `CommentThreadBody` and `AgentThreadBody` draw a loading line or an error in place of the thread while its read is out or failed, which unmounts the box as the move to another row does, and the box drawn when the read lands again is the one that row draws. An Agent row's thread whose root the session's list answer leaves out is read by that root (`agentConversationQuery`) and drawn meanwhile from the last list answer that held it, which keeps the box (the row \"an Agent row's conversation leaves the session's list, then is read by its root\"). Where no list answer held it, the loading line stands while that read is out; and a refusal of that read, whether or not a list answer held the conversation, draws in place of the thread the error, or, where the server's build does not read a conversation by its root yet (`isNotOfferedYet`), the line that a release is rolling out.",
  8: "8. Which end of the thread the box sits at (`composerFirst`, from `useThreadOrder`) is the reader's thread order, which a pick in the Inbox's display menu changes for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). A pick moves the box to the other end of the thread on screen, at the same thread and under the same send name (`threadSendKey`), so the box there holds what the box held, as the box drawn on the move to another row and back does; the shell draws no thread before it knows who is signed in, and another person is the sign-in file's row.",
  9: "9. An Agent row's box is drawn only while its session is in the live list; a session that leaves it and comes back unmounts and draws the box again at the same thread, as the move to another row and back does.",
  10: "10. A comment thread anchored in a document is drawn once, through a portal into an element its pane owns (`DocumentPaneBody`), where the pane has a thread (`thread !== undefined`), which `ThreadDocumentBody` gives it only with an anchor: the element stands alone above the document while the document is read and built, moves into the slot under the thread's block once the editor draws it, and stays alone where the document cannot be read or holds no such block. Moving the element moves no React instance, so the box is the very box at the same thread through each of those moves (the rows \"the thread drawn alone before its document, then placed under its block\" and \"the thread drawn alone before its document, then the document cannot be read\"). In the Inbox the pane is drawn by the column's one owner of its document (`DocumentOwner`, which `ReadingPane` draws around every row's flow), never by `DocumentPane` itself (`hand === undefined` holds only outside that owner), so a move between rows of one document keeps the pane mounted and gives its portal the next row's thread, whose box is keyed by that thread: the box is drawn afresh at that thread's send name, as on the move to another row and back. A decision block's Reply row (`AskThreadPane`'s `if (ask !== undefined && isDecisionAsk(ask) && ask.id === thread.thread_id)`) gives the pane no anchor and so no thread, and what its pane falls back to (`ThreadBodyContent`: under a retired document's note where the question's facts could not be read, `if (unreadable)`, and where the document fails and is not retired) is the ask's own thread, whose `ThreadBody` draws the ask's card (`AskThreadBody`) and no box.",
  11: "11. A box answers its thread's root. A successful single-comment read supplies the root and replies together; a missing root is a failed read, which leaves no box (7). The box drawn when the root can be read again holds the same thread's draft.",
  12: "12. The Inbox page draws a thread's box in one place for the row the reader is on: in the reading column beside the list from the column's width (`columns`), and below it in the reading view that stands in the list's place (`readingView`), both the same `ReadingPane`; the drawer draws it in each thread row's card (`renderRow`'s `if (mode !== \"cards\")`), in a drawer that closing takes away (`InboxDrawer`); and the page is drawn on its own route (`app.tsx`'s `/` and `/credentials/*`). A resize across that width, opening a row or going back to the list, closing the drawer, leaving the page, a column with no row selected or an empty list, and the Inbox's loading line or error unmount the box as the move to another row does, and the box drawn on return is the one that row draws, at the same thread's send name. The list stays mounted, hidden, under the reading view (`<div hidden={readingView}>`), and a card of the drawer is never under it.",
  13: "13. Below the reading column's width the Inbox page lists short rows, which draw no box, and the one row the reader opens is read in place of the list in the column's own `ReadingPane` (`readingView`), so its box is the column's and what ends it is (12)'s. On a phone that view is `PhoneReadingView` in place of `ReadingView` (`InboxBody`'s `phonePage`), which draws the same `ReadingPane` under its strip, and the page draws the Inbox's own bar in place of its heading (`PhoneInboxBar`); a resize across the phone's width draws the pane afresh at the same row, as the move to another row and back does. There the Inbox's header is that one bar (`InboxBody`'s `phonePage`), with the chips of a narrowed list in Filter inside the bar's options, and the list's first band draws no heading over its first row: the header, the chips and a band's heading hold no box, and the words the bar's search box holds are the address's (`filter.q`), so a resize across that width keeps them and moves no box. The selection bar's leading and overflow actions change neither the open row nor its box as they are drawn. The drawer (`pane={false}`) draws every thread row as a card that draws its thread's own box at every width (`ThreadRowCard`), so no move takes a box from one row to another there, and each box stays at its thread while its row is listed; what ends a card's box is (12)'s: closing the drawer the compact header's Peek opens (`inboxDrawerOpen`), the row leaving the list. The box's own moves are the same `ThreadBody`'s as the rows above. The layout's other branches in `Inbox` (its `mode`), `usePaneSelection` and `useReadingViewLanding` pick, focus and scroll the row, open and close the reading view through the address and its history entry (`inboxOverList`, `inboxDefaultPick`), draw the list beside the column, and end the line that says the open row left (`rowLeft`), and move no box. A row that leaves the view by no act of the reader's while its reading view is open closes the view and shows the plain-text line \"This item left your Inbox.\", or \"This item left Done.\" in Done (`onOpenRowLeft`, `ROW_LEFT_WORDS`), which holds no box - unless its thread's reply is under way there, its box holding words not sent or the focus in the view's text: then the view, and the column beside the list, keep the thread with its box, its draft and the focus, under that line, until the reader sends, moves to another row, or below the column's width goes Back to the list (`paneRow`, `Inbox.reply-kept.test.tsx`). A drawer card the reader's hand holds after its row left keeps its box under the same line. The app shell's forms are the sign-in file's.",
  14: "14. A root its author deleted takes no reply (`409 POST_DELETED`), so no box is drawn under it, as the margin's card draws no reply composer there, and the box leaves the page as the move to another row takes it: a reply the reader kept for the thread - typed in the box, or a send refused or stopped - is drawn itself in its place, saying the comment was deleted, with Discard my draft and no Send (`KeptReplyToDeleted`); `ThreadBody.test.tsx`'s \"a comment thread whose root is deleted draws no box, and keeps the reply typed there\" holds it.",
  15: "15. In the reading column or reading view, the row keys select the next or previous row when there is one (`move`). When a step leaves a thread, its box goes off screen and its draft stays at that thread, as in the move to another row and back. With no column or reading view, the keys move focus only, except in Done: there a step to a row the window has not drawn scrolls the window to that row first, and then moves the focus to it, a scroll of the window as (16) says.",
  16: "16. Done's DismissedWindow draws a window over the loaded rows. A row keeps its own key; scrolling a card out unmounts its box, and scrolling back draws it at the same thread's send name, as moving to another row and back does. The count rules out an index past the loaded rows. Switching to or from Done is the row leaving the list, as in (13). The scroller and list offset change the window's placement, not a box's thread. While a reading view hides the page's short rows, the window keeps their measured sizes and offset instead of recording the hidden layout's zeros; these short rows contain no reply box.",
  17: "17. Done draws an answered ask whose thread the reader dismissed with that thread's body, through AnsweredPane or AnsweredCard. It is always an ask's thread, which draws AskThreadBody, never a comment, message or Agent reply box. Changing the answer draws the ask's own form rather than a thread box.",
  18: "18. A thread of a project document anchored to no text addresses its box to that document (`owner`), whose id the first of two reads to answer names: the thread's own read, whose root carries the document's id (`CommentThreadBody`'s `documentProject`), or the document's own read (`useProjectArtifact`, `ThreadBody`). The thread itself is drawn only once its own read answers (7), so its box is drawn with its turns, and it is the one the move to another row and back draws, at the same thread's send name; a document read that fails before any answer draws no thread at all, as the move to another row does. An answer once read stays through a later refetch, so a drawn box is never taken away by one.",
  19: "19. Each change of the row the pane draws (`paneId`), at every width, mints a new selection generation (`usePaneSelection`), and the thread's timed parts are drawn again under it, Send's words among them; the composer's box itself keeps its key, so its draft, focus and caret stay (`ThreadBody.test.tsx`, a thread selected again under a new generation). A key that moves only the selection mints none. The branch that keeps the generation to the row it was minted for draws no box of its own.",
  20: "20. In the columns a step selects the row before its pane is drawn. `usePaneSelection` keeps the old pane and its box mounted until the current step's posted task draws the new pane and replaces the address. A newer pick or a different history entry discards that task. Leaving the pane unmounts the old box without moving its draft; opening the thread again restores it, as in the move to another row and back.",
  21: "21. The wide Inbox listens for pane shortcuts before the key registry. It brings the selected pane up to date so the shortcut acts on that pane; it does not add a composer or move a draft between threads. A reader activating a control in the drawn pane still acts on that pane.",
  22: "22. `useInboxOpenTiming` keeps the timed press of the selected row until that row's pane draws, ends it when the selection moves on, a newer press replaces it or the pane leaves, and starts none for the row already selected or drawn. None of these opens a pane, mounts its box or changes its draft's name.",
} as const;

/** The rows and reasons that answer for an Agent row's `read`, and for the reply address made from it. */
const REFUSAL_HELD_ELSEWHERE = [
  ...cells(`${HOST} · host moves it over a refusal (elsewhere)`, ["refused", "stopped"]),
  {
    row: `${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`,
  },
  { row: `${HOST} · Agents pick · cannot make: an Agent row's box draws no issue picker` },
  { reason: REASONS[2] },
  { reason: REASONS[6] },
];

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | standing={standing}",
    { reason: REASONS[4] }
  ),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | key | key={`composer:${thread.thread_id}`}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | mutationKey={threadSendKey(thread.thread_id)}",
    cells(`${HOST} · the column moves to another row, then back`),
    { row: `${HOST} · Close, then Discard draft? · cannot make: the box draws no Close` },
    { reason: REASONS[1] },
    { reason: REASONS[3] },
    { reason: REASONS[5] }
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | owner={owner}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "comment" }}',
    cells(`${HOST} · Escape in the field`),
    { row: `${HOST} · Cancel reply · cannot make: a standing box draws no Cancel reply` },
    { reason: REASONS[4] },
    { reason: REASONS[11] }
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(owner === undefined) ? …",
    { reason: REASONS[18] }
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(postDeletion(root) !== null) ? …",
    { reason: REASONS[14] }
  ),
  ...answers(
    "ThreadTurns | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | (composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    "ThreadTurns | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | early return | if (comments.isPending) return …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | early return | if (comments.isError) return …",
    { reason: REASONS[7] }
  ),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    "AgentThreadView | AgentMessageComposer | key | <AgentMessageComposer key={`composer:${thread.thread_id}`}>",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "AgentThreadView | AgentMessageComposer | conditional | !(agent === undefined || read === undefined || newest === undefined) ? …",
    { reason: REASONS[9] }
  ),
  ...answers("ThreadTurns | AgentMessageComposer | conditional | (composerFirst) ? …", {
    reason: REASONS[8],
  }),
  ...answers("ThreadTurns | AgentMessageComposer | conditional | !(composerFirst) ? …", {
    reason: REASONS[8],
  }),
  ...answers(
    "AgentThreadBody | AgentThreadView | early return | if (messages.isPending || (byRoot && !answered && !refused && read === undefined)) return …",
    cells(
      `${HOST} · an Agent row's conversation leaves the session's list, then is read by its root`
    ),
    { reason: REASONS[7] }
  ),
  ...answers(
    "AgentThreadBody | AgentThreadView | early return | if (refused && isNotOfferedYet(focused.error)) return …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "AgentThreadBody | AgentThreadView | early return | if (messages.isError || refused) return …",
    { reason: REASONS[7] }
  ),
  ...answers("AgentThreadView | AgentMessageComposer | address prop | agent={agent}", {
    reason: REASONS[9],
  }),
  ...answers(
    "AgentThreadView | AgentMessageComposer | address prop | replyTo={agentReplyTo(agent, read, newest)}",
    REFUSAL_HELD_ELSEWHERE
  ),
  ...answers(
    "AgentThreadView | AgentMessageComposer | address prop | sendKey={sendKey}",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers("AgentThreadView | AgentMessageComposer | address prop | standing", {
    reason: REASONS[4],
  }),
  ...answers("AgentThreadBody | AgentThreadView | address prop | live={live}", {
    reason: REASONS[9],
  }),
  ...answers(
    "AgentThreadBody | AgentThreadView | address prop | read={read}",
    REFUSAL_HELD_ELSEWHERE
  ),
  ...answers(
    "AgentThreadBody | AgentThreadView | address prop | thread={thread}",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    'ThreadBody | AgentThreadBody | conditional | if (row.kind === "agent")',
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "ThreadBody | AgentThreadBody | address prop | thread={row}",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "ThreadBodyContent | ThreadBody | address prop | thread={pane.thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadDocumentBody | ThreadBody | conditional | !(anchorBlockId === undefined || anchorMarkId === undefined) ? …",
    cells(`${HOST} · the thread drawn alone before its document, then placed under its block`),
    { reason: REASONS[10] }
  ),
  ...answers(
    "ThreadDocumentBody | ThreadBody | address prop | thread={thread}",
    cells(`${HOST} · the thread drawn alone before its document, then placed under its block`),
    { reason: REASONS[10] }
  ),
  ...answers(
    "DocumentPaneBody | ThreadBody | conditional | (thread !== undefined) ? …",
    cells(`${HOST} · the thread drawn alone before its document, then placed under its block`),
    cells(`${HOST} · the thread drawn alone before its document, then the document cannot be read`),
    { reason: REASONS[10] }
  ),
  ...answers("DocumentPane | ThreadBody | conditional | (hand === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers("ThreadRowCard | ThreadBody | address prop | thread={thread}", {
    reason: REASONS[13],
  }),
  ...answers(
    "ThreadBodyPane | ThreadBodyContent | address prop | <ThreadBodyContent {...pane}>",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "DocumentPaneBody | ThreadBodyContent | early return | if (thread !== undefined) return …",
    { reason: REASONS[10] }
  ),
  ...answers("DocumentPaneBody | ThreadBodyContent | early return | if (unreadable) return …", {
    reason: REASONS[10],
  }),
  ...answers("DocumentPaneBody | ThreadBodyContent | conditional | if (unreadable)", {
    reason: REASONS[10],
  }),
  ...answers("DocumentPaneBody | ThreadBodyContent | conditional | if (fallsBack)", {
    reason: REASONS[10],
  }),
  ...answers("DocumentPane | ThreadBodyContent | conditional | (hand === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers(
    'ReadingFlow | ThreadPane | conditional | if (row.kind === "thread")',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ReadingFlow | ThreadPane | address prop | thread={row.thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ReadingPane | ReadingFlow | address prop | row={row}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("ThreadCardRow | ThreadRowCard | address prop | thread={thread}", {
    reason: REASONS[13],
  }),
  ...answers(
    "AskThreadPane | ThreadBodyPane | early return | if (ask !== undefined && isDecisionAsk(ask) && ask.id === thread.thread_id) return …",
    { reason: REASONS[10] }
  ),
  ...answers(
    'ThreadPane | ThreadBodyPane | conditional | if (row.kind === "agent")',
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    'ThreadPane | ThreadBodyPane | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | ThreadBodyPane | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadPane | ThreadBodyPane | early return | if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined) return …",
    { reason: REASONS[10] }
  ),
  ...answers(
    "AskThreadPane | ThreadDocumentBody | conditional | if (ask !== undefined && isDecisionAsk(ask) && ask.id === thread.thread_id)",
    { reason: REASONS[10] }
  ),
  ...answers("AskThreadPane | ThreadDocumentBody | address prop | anchor={undefined}", {
    reason: REASONS[10],
  }),
  ...answers("AskThreadPane | ThreadDocumentBody | address prop | thread={thread}", {
    reason: REASONS[10],
  }),
  ...answers(
    'ThreadPane | ThreadDocumentBody | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | ThreadDocumentBody | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadPane | ThreadDocumentBody | conditional | if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined)",
    { reason: REASONS[10] }
  ),
  ...answers(
    "ThreadPane | ThreadDocumentBody | address prop | anchor={{ blockId, markId: anchor.mark_id }}",
    cells(`${HOST} · the thread drawn alone before its document, then placed under its block`),
    { reason: REASONS[10] }
  ),
  ...answers("ThreadPane | ThreadDocumentBody | address prop | thread={row}", {
    reason: REASONS[10],
  }),
  ...answers("InboxBody | ReadingPane | conditional | !(subject === undefined) ? …", {
    reason: REASONS[12],
  }),
  ...answers('InboxBody | ReadingPane | conditional | (mode === "columns") ? …', {
    reason: REASONS[12],
  }),
  ...answers('InboxBody | ReadingPane | conditional | !(mode === "columns") ? …', {
    reason: REASONS[12],
  }),
  ...answers("InboxBody | ReadingPane | conditional | (readingView) ? …", { reason: REASONS[12] }),
  ...answers(
    "InboxBody | ReadingPane | early return | if (inbox.isPending || whoAmI.isPending) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "InboxBody | ReadingPane | early return | if (inbox.isError || viewer === undefined || place === undefined) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "InboxBody | ReadingPane | conditional | if (shown.length === 0 && held.length === 0)",
    {
      reason: REASONS[12],
    }
  ),
  ...answers(
    "InboxBody | ReadingPane | early return | if (shown.length === 0 && held.length === 0) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "InboxBody | ReadingPane | address prop | row={subject}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("InboxBody | ThreadCardRow | key | <ThreadCardRow key={id}>", { reason: REASONS[13] }),
  ...answers("InboxBody | ThreadCardRow | address prop | <ThreadCardRow {...shared}>", {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | early return | if (row.kind === "ask") return …', {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | early return | if (row.kind === "answered") return …', {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | early return | if (mode !== "cards") return …', {
    reason: REASONS[12],
  }),
  ...answers("InboxBody | ThreadCardRow | conditional | drawn by drawn.flatMap(…)", {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | conditional | (mode === "columns") ? …', {
    reason: REASONS[12],
  }),
  ...answers("InboxBody | ThreadCardRow | conditional | <div hidden={readingView}>", {
    reason: REASONS[12],
  }),
  ...answers(
    "InboxBody | ThreadCardRow | early return | if (inbox.isPending || whoAmI.isPending) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "InboxBody | ThreadCardRow | early return | if (inbox.isError || viewer === undefined || place === undefined) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    "InboxBody | ThreadCardRow | conditional | if (shown.length === 0 && held.length === 0)",
    {
      reason: REASONS[12],
    }
  ),
  ...answers("InboxBody | ThreadCardRow | conditional | (done) ? …", {
    reason: REASONS[16],
  }),
  ...answers("InboxBody | ThreadCardRow | conditional | !(done) ? …", {
    reason: REASONS[16],
  }),
  ...answers("DismissedWindow | ThreadCardRow | conditional | (props.box === undefined) ? …", {
    reason: REASONS[16],
  }),
  ...answers("DismissedWindow | ThreadCardRow | conditional | !(props.box === undefined) ? …", {
    reason: REASONS[16],
  }),
  ...answers("DismissedRows | ThreadCardRow | conditional | drawn by items.map(…)", {
    reason: REASONS[16],
  }),
  ...answers("DismissedRows | ThreadCardRow | early return | if (row === undefined) return …", {
    reason: REASONS[16],
  }),
  ...answers("DismissedRows | ThreadCardRow | key | <WindowSlotContext key={rowId(row)}>", {
    reason: REASONS[16],
  }),
  ...answers(
    "InboxBody | ThreadCardRow | early return | if (shown.length === 0 && held.length === 0) return …",
    { reason: REASONS[12] }
  ),
  ...answers('InboxBody | ThreadCardRow | conditional | !(mode === "columns") ? …', {
    reason: REASONS[12],
  }),
  ...answers("InboxBody | ThreadCardRow | address prop | thread={row.thread}", {
    reason: REASONS[13],
  }),
  ...answers('ReadingFlow | AnsweredPane | early return | if (row.kind === "thread") return …', {
    reason: REASONS[17],
  }),
  ...answers('ReadingFlow | AnsweredPane | conditional | if (row.kind === "answered")', {
    reason: REASONS[17],
  }),
  ...answers("ReadingFlow | AnsweredPane | address prop | answered={row.answered}", {
    reason: REASONS[17],
  }),
  ...answers(
    'AnsweredPane | AskThreadPane | conditional | if (thread?.kind === "ask" && !changeOn)',
    { reason: REASONS[17] }
  ),
  ...answers("AnsweredPane | AskThreadPane | address prop | thread={thread}", {
    reason: REASONS[17],
  }),
  ...answers("AnsweredCard | ThreadBody | conditional | !(thread === undefined || changeOn) ? …", {
    reason: REASONS[17],
  }),
  ...answers("AnsweredCard | ThreadBody | address prop | thread={thread}", {
    reason: REASONS[17],
  }),
  ...answers("AnsweredCardRow | AnsweredCard | address prop | answered={answered}", {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | key | <AnsweredCardRow key={id}>", {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | address prop | <AnsweredCardRow {...shared}>", {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | address prop | answered={row.answered}", {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | early return | if (mode !== "cards") return …', {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | early return | if (row.kind === "ask") return …', {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | conditional | if (row.kind === "answered")', {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | conditional | drawn by drawn.flatMap(…)", {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | conditional | (mode === "columns") ? …', {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | conditional | !(mode === "columns") ? …', {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | conditional | <div hidden={readingView}>", {
    reason: REASONS[17],
  }),
  ...answers(
    "InboxBody | AnsweredCardRow | early return | if (inbox.isPending || whoAmI.isPending) return …",
    { reason: REASONS[17] }
  ),
  ...answers(
    "InboxBody | AnsweredCardRow | early return | if (inbox.isError || viewer === undefined || place === undefined) return …",
    { reason: REASONS[17] }
  ),
  ...answers(
    "InboxBody | AnsweredCardRow | conditional | if (shown.length === 0 && held.length === 0)",
    { reason: REASONS[17] }
  ),
  ...answers(
    "InboxBody | AnsweredCardRow | early return | if (shown.length === 0 && held.length === 0) return …",
    { reason: REASONS[17] }
  ),
  ...answers('InboxBody | AnsweredCardRow | form | if (mode !== "cards") return …', {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | form | <section className>", {
    reason: REASONS[17],
  }),
  ...answers('InboxBody | AnsweredCardRow | form | (mode === "columns") ? …', {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | form | <div className>", { reason: REASONS[17] }),
  ...answers("InboxBody | AnsweredCardRow | form | <div hidden={readingView}>", {
    reason: REASONS[17],
  }),
  ...answers("DismissedRows | AnsweredCardRow | key | <WindowSlotContext key={rowId(row)}>", {
    reason: REASONS[17],
  }),
  ...answers("DismissedRows | AnsweredCardRow | early return | if (row === undefined) return …", {
    reason: REASONS[17],
  }),
  ...answers("DismissedRows | AnsweredCardRow | conditional | drawn by items.map(…)", {
    reason: REASONS[17],
  }),
  ...answers("DismissedWindow | AnsweredCardRow | conditional | (props.box === undefined) ? …", {
    reason: REASONS[17],
  }),
  ...answers("DismissedWindow | AnsweredCardRow | conditional | !(props.box === undefined) ? …", {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | conditional | (done) ? …", {
    reason: REASONS[17],
  }),
  ...answers("InboxBody | AnsweredCardRow | conditional | !(done) ? …", {
    reason: REASONS[17],
  }),
  ...answers("DismissedWindow | AnsweredCardRow | form | (props.box === undefined) ? …", {
    reason: REASONS[17],
  }),
  ...answers(
    'ThreadPane | AskThreadPane | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | AskThreadPane | conditional | if (row.kind === "ask")',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadPane | AskThreadPane | address prop | thread={row}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | early return | if (row.kind === "message") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | CommentThreadBody | conditional | if (issueKey !== undefined)",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | address prop | owner={{ issueKey, kind: "issue" }}',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | CommentThreadBody | address prop | thread={row}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | CommentThreadBody | early return | if (issueKey !== undefined) return …",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadBody | CommentThreadBody | early return | if (document === undefined || (artifactId === undefined && artifact.isError)) return …",
    cells(`${HOST} · the column moves to another row, then back`),
    { reason: REASONS[18] }
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | address prop | owner={ artifactId === undefined ? undefined : { artifactId, kind: "artifact", project: document.project } }',
    cells(`${HOST} · the column moves to another row, then back`),
    { reason: REASONS[18] }
  ),
  ...answers("ThreadBody | CommentThreadBody | address prop | documentProject={document.project}", {
    reason: REASONS[18],
  }),
  ...answers("InboxDrawer | Inbox | early return | if (!open) return …", { reason: REASONS[12] }),
  ...answers("InboxDrawer | Inbox | address prop | filter={filter}", { reason: REASONS[12] }),
  ...answers("InboxDrawer | Inbox | address prop | pane={false}", { reason: REASONS[12] }),
  ...answers("Inbox | InboxBody | address prop | filter={filter}", { reason: REASONS[12] }),
  ...answers("Inbox | InboxBody | address prop | pane={pane}", { reason: REASONS[12] }),
  ...answers('AppShell | InboxPage | route | <Route path="/">', { reason: REASONS[12] }),
  ...answers('AppShell | InboxPage | route | <Route path="/credentials/*">', {
    reason: REASONS[12],
  }),
  ...answers('ShellRoutes | InboxPage | route | <Route path="/">', { reason: REASONS[12] }),
  ...answers('ShellRoutes | InboxPage | route | <Route path="/credentials/*">', {
    reason: REASONS[12],
  }),
  ...answers("AppShell | InboxDrawer | address prop | open={inboxDrawerOpen}", {
    reason: REASONS[12],
  }),
  ...answers('InboxBody | ReadingPane | form | (mode === "columns") ? …', { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | form | (readingView) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | form | (phonePage) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | conditional | (phonePage) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | conditional | !(phonePage) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | form | <div className>", { reason: REASONS[13] }),
  ...answers('InboxBody | ThreadCardRow | form | (mode === "columns") ? …', {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | form | if (mode !== "cards") return …', {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | ThreadCardRow | form | <div hidden={readingView}>", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | ThreadCardRow | form | <div className>", { reason: REASONS[13] }),
  ...answers("InboxBody | ThreadCardRow | form | <section className>", { reason: REASONS[13] }),
  ...answers("InboxPage | Inbox | form | <section className>", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (phonePage) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (phonePage || allRows) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | phonePage && …", { reason: REASONS[13] }),
  // On a phone over an opened item the selection bar holds the item's controls and the
  // selection's Snooze and Dismiss in its own More (`phoneReading`), and a focus the strip or the
  // list bar held moves to the bar's match as it appears: each draws or moves a control of a bar,
  // and the reading view's `ReadingPane`, which holds the box, stays where it was.
  ...answers("InboxBody | - | form | (phoneReading) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (phoneReading)", { reason: REASONS[13] }),
  ...answers(
    "InboxBody | - | form | if (!phonePage || held.row !== paneRef.current?.dataset.inboxReadingRow) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "InboxBody | - | form | if (bulkBarShown && phoneReading && match == null && held.matchingControl !== undefined && phoneItemControlsHost === null) return …",
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | (phonePage && index === 0 && !folded.has(band.key)) ? …", {
    reason: REASONS[13],
  }),
  ...answers("AppShell | InboxDrawer | form | open={inboxDrawerOpen}", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (columns) ? …", { reason: REASONS[13] }),
  ...answers(
    'InboxBody | - | form | if (stop === null && lost && mode === "columns" && presented.current.length > 0) return …',
    { reason: REASONS[13] }
  ),
  ...answers(
    "InboxBody | - | form | if (ownLeave || (paneSelection.paneId !== question && (taken || stepped) && pressMadeIn(noted.pane)))",
    { reason: REASONS[13] }
  ),
  // The row hand-off reads the layout to choose where a focused row its own Send took away hands
  // the focus: the column's stop beside the list, the row's place in the list below it. It draws
  // nothing, so no box moves with it.
  ...answers('InboxBody | - | form | if (leaves && mode === "columns") return …', {
    reason: REASONS[13],
  }),
  ...answers(
    'InboxBody | - | form | if (leaves && mode === "list" && list !== null && focusLost())',
    { reason: REASONS[13] }
  ),
  ...answers(
    "InboxBody | - | form | if (keysOnShownRow && paneSelection.selectedNow.current === id)",
    {
      reason: REASONS[13],
    }
  ),
  ...answers(
    "InboxBody | - | form | if (shownQuestion.current === paneSelection.paneId) return …",
    {
      reason: REASONS[13],
    }
  ),
  // A press sends the opened row's own read before the selection draws (`startOpen`); a press on
  // the row already selected or drawn sends none. It draws nothing, so no box moves with it.
  ...answers("InboxBody | - | form | if (shown) return …", {
    reason: REASONS[13],
  }),
  // A press on another row first drops that row's own read when an event left it stale and
  // nothing draws it (`dropStaleRowRead`), and cancels one the page's reads hold
  // (`cancelGatheredRowRead`); it draws nothing either.
  ...answers("InboxBody | - | form | if (!shown)", {
    reason: REASONS[13],
  }),
  // The end of a step's record (`readerStep`) once the column shows a question the step did not
  // select draws, hides and re-keys no box: it decides only whether the column's hand-off takes a
  // later selection for the reader's own step (`move`).
  ...answers("InboxBody | - | form | if (readerStep.current?.to !== paneSelection.paneId)", {
    reason: REASONS[15],
  }),
  ...answers("InboxBody | - | form | (keysOnShownRow) ? …", { reason: REASONS[13] }),
  // move's layout and pending-focus branches choose a focus destination, not a thread box's owner.
  ...answers("InboxBody | - | form | if (!keysOnShownRow) return …", { reason: REASONS[15] }),
  ...answers('InboxBody | - | form | (mode === "columns") ? …', { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (inColumn && handle?.focusTarget() !== undefined)", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | if (from !== null)", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (inColumn)", { reason: REASONS[13] }),
  ...answers(
    "InboxBody | - | form | if (from !== null && (inColumn ? !shownQuestionClosed() : from.contains(document.activeElement)))",
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | (inColumn) ? …", { reason: REASONS[13] }),
  ...answers('InboxBody | - | form | if (mode === "columns" && from === null && index !== -1)', {
    reason: REASONS[13],
  }),
  // shownQuestionClosed's ask guard limits the closed-question focus exception to asks.
  ...answers(
    'InboxBody | - | form | if (id === undefined || byId.get(id)?.kind !== "ask") return …',
    { reason: REASONS[13] }
  ),
  ...answers("useReadingViewLanding | - | form | if (!columns)", { reason: REASONS[13] }),
  // The row hand-off keeps the focused row's place among the list's rows (`rowFocusPlace`); it
  // draws nothing, so no box moves with it.
  ...answers('InboxBody | - | form | (mode === "list") ? …', { reason: REASONS[13] }),
  ...answers('InboxBody | - | form | if (mode === "list") return …', { reason: REASONS[13] }),
  ...answers('InboxBody | - | form | (mode === "reading") ? …', { reason: REASONS[13] }),
  // The selection bar's hand-off reads the row open in the reading view below the column's width
  // (`barOpenRow`) to choose where its landing goes, as the reading mode's branch above does: it
  // draws nothing, so no box moves with it. Where no row is open, the Dismissed view's window
  // draws the row marked last for the landing (`drawDismissedRow`), a scroll of the window as (16)
  // says of any.
  ...answers("InboxBody | - | form | (barOpenRow === undefined) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (barOpenRow === undefined && done) ? …", {
    reason: REASONS[16],
  }),
  ...answers(
    "InboxBody | - | form | (id === barOpenRow && view?.dataset.inboxReadingRow === id) ? …",
    { reason: REASONS[13] }
  ),
  // The names' effect keeps the open row named past its press's own name until the selection is
  // handed on from it (`openRowTaken`), for that hand-off alone: it draws nothing either.
  ...answers("InboxBody | - | form | (taken) ? …", { reason: REASONS[13] }),
  ...answers(
    'InboxBody | - | form | if (mode === "list" && inHand(COPY_REF_SELECTOR) === null) return …',
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | (id === undefined) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (id !== at && byId.has(id))", {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | - | form | if (mode !== "columns") return …', { reason: REASONS[21] }),
  ...answers('InboxBody | - | form | if (mode === "columns" && focusInPane()) return …', {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | if (!rowLeft) return …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (columns) return …", { reason: REASONS[13] }),
  // The hand and write holds keep a row at its own thread, with its box in the drawer or in the
  // selected pane. Choosing its current data or keeping its band changes no box's address; a
  // row that leaves once no hold keeps it unmounts its card's box as (13) says.
  ...answers("InboxBody | - | form | if (!inHand && !out && !written)", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | ((inHand || written) && listed === undefined) ? …", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | if (kept === undefined)", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (inHand)", { reason: REASONS[13] }),
  // A drawer card the hand holds after its row left this view is still drawn where it was, its
  // box at its own thread; the set of such cards (`cardsLeft`) only decides which controls it
  // draws and whether the page shows its left line, which holds no box.
  ...answers(
    'InboxBody | - | form | if (mode === "cards" && inHand && !written && listed === undefined && !inInbox(id))',
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | (rowLeft || rowsLeft) ? …", { reason: REASONS[13] }),
  ...answers("usePaneSelection | - | form | (columns || entry.inboxDefaultPick !== true) ? …", {
    reason: REASONS[13],
  }),
  ...answers(
    "usePaneSelection | - | form | if (columns || (pane && handOff.selected !== undefined)) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (!columns || paneId === undefined || paneId === handed) return …",
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | if (row !== null)", { reason: REASONS[13] }),
  ...answers(
    "usePaneSelection | - | form | if (!columns && openId !== undefined && drawsAny(acted)) return …",
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | if (!acted.has(openId)) return …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (!pane || paneId === undefined) return …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | (columns) ? …", { reason: REASONS[13] }),
  ...answers("usePaneSelection | - | form | if (generation.id !== paneId)", {
    reason: REASONS[19],
  }),
  ...answers(
    'InboxBody | - | form | if (mode === "list" && handRow()?.kind !== "ask" && owner instanceof HTMLAnchorElement) return …',
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | (id === undefined && !columns) ? …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (columns)", { reason: REASONS[13] }),
  ...answers(
    "usePaneSelection | - | form | if (!pane || columns || left === undefined || selectedId !== undefined) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (subject === undefined || rowId(subject.row) !== paneId) return …",
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | (abandonedStep) ? …", { reason: REASONS[20] }),
  ...answers("usePaneSelection | - | form | (columns && stepOnEntry) ? …", { reason: REASONS[20] }),
  ...answers(
    "usePaneSelection | - | form | if (!columns || !stepOnEntry || selectedId === paneId) return …",
    { reason: REASONS[20] }
  ),
  ...answers("usePaneSelection | - | form | (current === picked) ? …", { reason: REASONS[20] }),
  ...answers(
    "usePaneSelection | - | form | if (selectedId !== filter.item && (!stepOnEntry || paneId === selectedId))",
    { reason: REASONS[20] }
  ),
  ...answers("useReadingViewLanding | - | form | if (want.id !== openId) return …", {
    reason: REASONS[13],
  }),
  ...answers(
    "useInboxOpenTiming | - | form | if (slot.current?.id !== selectedId || paneRef.current === null)",
    {
      reason: REASONS[22],
    }
  ),
  ...answers("useInboxOpenTiming | - | form | if (id === selectedId || id === drawnId) return …", {
    reason: REASONS[22],
  }),
  ...answers("usePaneSelection | - | form | (kept) ? …", { reason: REASONS[13] }),
  ...answers("usePaneSelection | - | form | (selectedId === undefined) ? …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (selectedId === undefined)", {
    reason: REASONS[13],
  }),
  ...answers(
    "usePaneSelection | - | form | if (!snoozing.has(selectedId) && bulkSnoozing.size === 0)",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (selectedId !== undefined && (ownSendLanded(selectedId) || (paneSubject.current?.kept !== true && !candidates.some((row) => rowId(row) === selectedId))))",
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | if (shown(visible, selectedId)) return …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (selectedId !== filter.item)", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (selectedId !== undefined)", {
    reason: REASONS[13],
  }),
  ...answers(
    "usePaneSelection | - | form | if (selectedId !== undefined && !leftByReader(selectedId))",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (selectedId !== undefined && handOff?.acted.has(selectedId) === true) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (selectedId !== undefined && !leftByReader(selectedId)) return …",
    { reason: REASONS[13] }
  ),
  ...answers("DismissedWindow | ThreadCardRow | form | (props.box === undefined) ? …", {
    reason: REASONS[16],
  }),
  ...answers(
    "DismissedRows | - | form | if (Math.abs(start - virtualizer.options.scrollMargin) >= 1)",
    { reason: REASONS[16] }
  ),
  ...answers('InboxBody | - | form | mode === "reading" && …', { reason: REASONS[16] }),
  ...answers("DismissedRows | - | form | if (hidden) return …", { reason: REASONS[16] }),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | lifetime | <MentionComposer mutationKey={sendKey}>",
    cells(`${HOST} · the page reloaded, then back · an Agent row's box`)
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | lifetime | <MentionComposer mutationKey={threadSendKey(thread.thread_id)}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
];
