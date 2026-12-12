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
  7: "7. `CommentThreadBody` and `AgentThreadBody` draw a loading line or an error in place of the thread while its read is out or failed, which unmounts the box as the move to another row does, and the box drawn when the read lands again is the one that row draws.",
  8: "8. Which end of the thread the box sits at (`composerFirst`, from `useThreadOrder`) is the reader's thread order, which a pick in the Inbox's display menu changes for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). A pick moves the box to the other end of the thread on screen, at the same thread and under the same send name (`threadSendKey`), so the box there holds what the box held, as the box drawn on the move to another row and back does; the shell draws no thread before it knows who is signed in, and another person is the sign-in file's row.",
  9: "9. An Agent row's box is drawn only while its session is in the live list; a session that leaves it and comes back unmounts and draws the box again at the same thread, as the move to another row and back does.",
  10: "10. A thread in a document is drawn inside the document's page where its block is found, and in the document body's fall-back, in the page's place, where the document fails to read or to open, where its block is gone, and where the row's anchor names no block - orphaned, or a selection across blocks - which reads no document at all (`ThreadPane`, `DocumentPane`, `ProofDocument`, keyed by the document). Moving from the document to the fall-back, or from the fall-back back to the document, draws the box afresh at the same thread, as the move to another row and back does. Moving from one fall-back to another - a block that has gone, then the row read again saying its anchor is orphaned; a read that failed, then a row naming no block - keeps the box mounted at its thread, with the card and the column around it: every fall-back is the one element `ThreadDocumentBody` hands `DocumentPane` (`fallback`), drawn at one place of the pane's frame, and only the line saying the text changed comes or goes above the thread. A version or an admission that hides the document's page keeps the box mounted at its thread. Whether the document's editor shares the reader's presence (`ProofDocument`'s `awareness`: never in a pane, and not in the compact layout) is read as the editor is made, and it changes only the presence and cursors the editor shares and draws, so it moves no box.",
  11: "11. A box answers its thread's root; a read that no longer holds the root draws no box, since there is no message left to answer, and a read that holds it again draws the box at the same thread, as the move to another row and back does.",
  12: "12. The Inbox page draws a thread box once for its selected row: in ReadingPane beside the list from the split width (columns), or below it in the reading view in the list's place. The drawer draws the box only in its one open card (mode === cards && id === openInDrawer). Closing that card or drawer, leaving the route, an empty or loading or failed list, or a column with no selection ends the box as moving to another row does; returning uses the same thread send name. ROUTES in route-data.ts names the InboxPage paths / and /credentials/*; route-table.tsx supplies their one component and AppShell maps those paths, so the route census keys name those literal paths without requiring handwritten routes. The list stays mounted hidden under the reading view, never over the drawer's card.",
  13: "13. Below the split width the Inbox page lists PhoneAskRow and PhoneThreadRow, which draw no box. The row opened from that list is read through the same ReadingPane under PhoneReadingView; crossing the split width remounts that row's box as moving away and back does. PhoneInboxBar, its narrowing fields, the absent first band heading and the address-owned search text (filter.q) are chrome and move no box. While rows are marked, the selection bar replaces the phone bar and hosts the item's controls without changing its open row or draft. The drawer (pane=false) keeps one row open, whose ThreadRowCard holds its own thread box at every width; opening another card, collapsing it, closing Peek (inboxDrawerOpen) or losing its row unmounts the box, and the same ThreadBody restores its own draft on return. InboxRowShell's selected sets only its one <li>'s aria-current, data-inbox-selected and muted ground: it mounts, keys and moves none of the row's children, and the drawer's open row (OpenCardRow), whose ThreadRowCard holds the box, passes selected={false} at every width. The other mode, usePaneSelection and useReadingViewLanding branches pick, focus or scroll, write the address and history state (inboxOverList and inboxDefaultPick), show the list beside the pane, or end rowLeft; none changes the send address. AppShell's other forms belong to the sign-in matrix.",
  21: "21. A row removed without the reader's act closes its reading view and shows the plain-text line This item left your Inbox. The line holds no box; returning to the thread restores its own draft as in (12).",
  14: "14. A root its author deleted takes no reply (`409 POST_DELETED`), so no box is drawn under it, as the margin's card draws no reply composer there, and the box leaves the page as a read without the root takes it (11): a reply the reader kept for the thread - typed in the box, or a send refused or stopped - is drawn itself in its place, saying the comment was deleted, with Discard my draft and no Send (`KeptReplyToDeleted`); `ThreadBody.test.tsx`'s \"a comment thread whose root is deleted draws no box, and keeps the reply typed there\" holds it.",
  15: "15. A decision block's thread opens its document inside the ask's own card, which draws the question and answers it (`ThreadPane`'s `AskThreadPane`, `DocumentPane`'s `around`, `inbox/AskCard.tsx` and `ask-body/AskBody.tsx`; the design's Part 2, 9.6 row 3). Each host hands the pane the card it draws around the document, or none, by the kind of row it draws, so no row moves its document between the card and the bare pane; and the card draws the document it is handed in every state it has - under its record once its ask is settled (`completed`), in its frame and out of it (`framed`, `inBlock`) - so none of those takes the document's threads off the screen. The card is keyed by its ask, so another ask draws it afresh, which is the move to another row (12), and the box drawn with it is that row's.",
  16: "16. From the split width to 1279 px the Inbox page draws the list and the reading column it draws above 1280 px, under a head of one row: the page draws no header line there (`InboxBody`'s `headerLineOf`, which draws none at `tightPage`), the Inbox's head is the bar's one row with the search box, the Blocked on you part of its switch and the Done control beside it (`InboxBody`'s `tightPage`), and the list's first band draws no heading over its first row, as the phone layout's does not (13). Every one of those is chrome above the list: none of them draws, ends or moves a box, and the box of the row the reader opened is the column's wherever the head above it stands (12). A resize across 1024 px or across 1280 px changes that head alone, as a resize across the split width does (13).",
  17: "17. An ask's thread stands in the ask's own card, which carries the frame and its head already, so the column draws no second head over it; every other body, and an ask whose read has not landed or failed, stands in the thread's own card under the thread's frame head (`ThreadPane`'s `ThreadPaneCard`, which `ThreadBodyPane` draws unless its body is `carded`, and `ThreadDocumentBody`'s fall-back unless its `body` is a decision block's ask, whose read has landed before that body is drawn; the design's Part 2, 10.3 row 1). The change of frame moves no box: while that read is out the body is a skeleton and where it failed it is one line, so no box is drawn in either (`ThreadBody.tsx`'s `AskThreadBody`), and the box comes with the card the read brings. The read is kept for its thread, so a landed read does not go out again under the reader; another thread is a read of its own, which is the move to another row (12). Which frame a document body's fall-back draws is fixed by the `body` its host names, one for each kind of row it draws (`AskThreadPane`'s \"ask\", `ThreadPane`'s \"document\"), so it moves no box either.",
  18: "18. In Done an ask the reader answered or replied to opens as its card with their record of it (`ReadingPane`'s `DoneAskPane`, and in the drawer its card row, `AnsweredCardRow`; the panels design, 6.5): the ask's card draws the ask's own thread under the record, so the column draws no `ThreadPane` for it, as it draws none for an ask row (`row.kind === \"ask\"`). Which of the two a row opens is fixed by its row, so the move between them is the move to another row (12); and Done's loading line, drawn while either of its reads is out (`showDone && doneLoading`), unmounts the box as the Inbox's own loading line does (12).",
  19: "19. Row keys select the next or previous row in the reading column or view. Leaving a thread unmounts its box at its own draft address. In Dismissed, an undrawn loaded target is drawn before focus moves to it, as the window's lifetime rule (20) covers.",
  20: "20. DismissedWindow draws a window of loaded rows keyed by rowId. Passing out of the window unmounts a box; returning mounts it at the same thread's send name. The loaded count bounds every index. Changing view leaves the row, while the scroller and scroll margin change its position, not its draft address.",
  22: "22. `ProofDocument` reads the width when the editor syncs. The `awareness` option controls whether the editor draws collaborators' cursors. It does not change a draft address or decide where the thread's composer mounts. Resizing does not restart the editor or its transport.",
} as const;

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
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | conditional | !(root === undefined) ? …",
    { reason: REASONS[11] }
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
    "AgentThreadBody | AgentMessageComposer | key | <AgentMessageComposer key={`composer:${thread.thread_id}`}>",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "AgentThreadBody | AgentMessageComposer | conditional | !(agent === undefined || read === undefined || newest === undefined) ? …",
    { reason: REASONS[9] }
  ),
  ...answers("ThreadTurns | AgentMessageComposer | conditional | (composerFirst) ? …", {
    reason: REASONS[8],
  }),
  ...answers("ThreadTurns | AgentMessageComposer | conditional | !(composerFirst) ? …", {
    reason: REASONS[8],
  }),
  ...answers(
    "AgentThreadBody | AgentMessageComposer | early return | if (messages.isPending) return …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "AgentThreadBody | AgentMessageComposer | early return | if (messages.isError) return …",
    { reason: REASONS[7] }
  ),
  ...answers("AgentThreadBody | AgentMessageComposer | address prop | agent={agent}", {
    reason: REASONS[9],
  }),
  ...answers(
    "AgentThreadBody | AgentMessageComposer | address prop | replyTo={agentReplyTo(agent, read, newest)}",
    cells(`${HOST} · host moves it over a refusal (elsewhere)`, ["refused", "stopped"]),
    {
      row: `${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`,
    },
    { row: `${HOST} · Agents pick · cannot make: an Agent row's box draws no issue picker` },
    { reason: REASONS[2] },
    { reason: REASONS[6] }
  ),
  ...answers(
    "AgentThreadBody | AgentMessageComposer | address prop | sendKey={sendKey}",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers("AgentThreadBody | AgentMessageComposer | address prop | standing", {
    reason: REASONS[4],
  }),
  ...answers(
    'ThreadBody | AgentThreadBody | conditional | if (row.kind === "agent")',
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "ThreadBody | AgentThreadBody | address prop | thread={row}",
    cells(`${HOST} · the column moves to another row, then back · an Agent row's box`)
  ),
  ...answers(
    "ThreadBodyContent | ThreadBody | address prop | thread={thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ProofDocument | ThreadBody | conditional | !(anchoredThread === undefined || anchoredHost === undefined) ? …",
    { reason: REASONS[10] }
  ),
  ...answers(
    "ProofDocument | ThreadBody | conditional | <article hidden={version !== undefined || admissionHidesEditor}>",
    { reason: REASONS[10] }
  ),
  ...answers("PaneDocument | ThreadBody | key | <ProofDocument key={artifact.id}>", {
    reason: REASONS[10],
  }),
  ...answers(
    "DocumentPane | ThreadBody | conditional | !(!document.ready || artifact === undefined || user === undefined) ? …",
    { reason: REASONS[10] }
  ),
  ...answers("DocumentPane | ThreadBody | conditional | (paneBody === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers(
    "DocumentPane | ThreadBody | early return | if (blockId === undefined || failed || (anchoredThread !== undefined && blockFound === false)) return …",
    { reason: REASONS[10] }
  ),
  ...answers("DocumentPane | ThreadBody | conditional | !(paneBody === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers(
    "ProofDocument | - | form | (!page || (globalThis.document.documentElement.clientWidth > 0 && window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)) ? …",
    { reason: REASONS[22] }
  ),
  // The ask's card, which a decision block's thread opens its document inside.
  ...answers("DocumentPane | ThreadBody | conditional | (around === undefined) ? …", {
    reason: REASONS[15],
  }),
  ...answers("DocumentPane | ThreadBody | conditional | !(around === undefined) ? …", {
    reason: REASONS[15],
  }),
  ...answers("AskCard | ThreadBody | conditional | if (completed !== null && inBlock)", {
    reason: REASONS[15],
  }),
  ...answers("AskCard | ThreadBody | early return | if (completed !== null && inBlock) return …", {
    reason: REASONS[15],
  }),
  ...answers("AskCard | ThreadBody | conditional | (completed !== null) ? …", {
    reason: REASONS[15],
  }),
  ...answers("AskCard | ThreadBody | conditional | !(completed !== null) ? …", {
    reason: REASONS[15],
  }),
  ...answers("AskCard | ThreadBody | conditional | if (inBlock)", { reason: REASONS[15] }),
  ...answers("AskCard | ThreadBody | early return | if (inBlock) return …", {
    reason: REASONS[15],
  }),
  ...answers("AskBody | ThreadBody | conditional | if (completed !== null)", {
    reason: REASONS[15],
  }),
  ...answers("AskBody | ThreadBody | early return | if (completed !== null) return …", {
    reason: REASONS[15],
  }),
  ...answers("AskBody | ThreadBody | conditional | !(documentPanel === undefined) ? …", {
    reason: REASONS[15],
  }),
  ...answers("AskBody | ThreadBody | conditional | (inBlock) ? …", { reason: REASONS[15] }),
  ...answers("AskBody | ThreadBody | conditional | !(inBlock) ? …", { reason: REASONS[15] }),
  ...answers("AskBody | ThreadBody | conditional | (framed) ? …", { reason: REASONS[15] }),
  ...answers("AskBody | ThreadBody | conditional | !(framed) ? …", { reason: REASONS[15] }),
  ...answers("AskThreadPane | ThreadBody | key | <AskCard key={ask.id}>", {
    reason: REASONS[15],
  }),
  ...answers("ThreadDocumentBody | ThreadBody | conditional | (around === undefined) ? …", {
    reason: REASONS[15],
  }),
  ...answers("ThreadDocumentBody | ThreadBody | conditional | !(around === undefined) ? …", {
    reason: REASONS[15],
  }),
  ...answers("DecisionBody | ThreadBody | key | <AskCard key={ask.id}>", {
    reason: REASONS[15],
  }),
  ...answers(
    'InboxBody | - | form | if (mode === "list" && owner instanceof HTMLAnchorElement) return …',
    { reason: REASONS[13] }
  ),
  ...answers(
    'ThreadPane | ThreadBody | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | ThreadBody | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | ThreadBody | conditional | if (row.kind === "comment" && anchor !== undefined)',
    { reason: REASONS[10] }
  ),
  // The thread drawn under its block inside the document, only where the anchor names a block.
  ...answers("ThreadPane | ThreadBody | conditional | !(placed === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers(
    "ThreadPane | ThreadBody | address prop | thread={thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("ThreadRowCard | ThreadBody | address prop | thread={thread}", {
    reason: REASONS[13],
  }),
  ...answers(
    "ThreadBodyPane | ThreadBodyContent | address prop | <ThreadBodyContent {...pane}>",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("ThreadBodyPane | ThreadBodyContent | conditional | (pane.carded === true) ? …", {
    reason: REASONS[17],
  }),
  ...answers("ThreadBodyPane | ThreadBodyContent | conditional | !(pane.carded === true) ? …", {
    reason: REASONS[17],
  }),
  ...answers(
    "DocumentPane | ThreadBodyContent | conditional | if (blockId === undefined || failed || (anchoredThread !== undefined && blockFound === false))",
    { reason: REASONS[10] }
  ),
  ...answers("ThreadDocumentBody | ThreadBodyContent | address prop | thread={thread}", {
    reason: REASONS[10],
  }),
  // The frame a document body's fall-back draws: the ask's own card, or the thread's card.
  ...answers('ThreadDocumentBody | ThreadBodyContent | conditional | (body === "ask") ? …', {
    reason: REASONS[17],
  }),
  ...answers('ThreadDocumentBody | ThreadBodyContent | conditional | !(body === "ask") ? …', {
    reason: REASONS[17],
  }),
  ...answers(
    'ReadingPane | ThreadPane | conditional | if (row.kind === "thread")',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ReadingPane | ThreadPane | address prop | thread={row.thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers('ReadingPane | ThreadPane | early return | if (row.kind === "answered") return …', {
    reason: REASONS[18],
  }),
  ...answers("ReadingPane | ThreadPane | early return | if (record !== undefined) return …", {
    reason: REASONS[18],
  }),
  ...answers("ThreadCardRow | ThreadRowCard | address prop | thread={thread}", {
    reason: REASONS[13],
  }),
  ...answers("AskThreadPane | ThreadBodyPane | early return | if (decision) return …", {
    reason: REASONS[10],
  }),
  ...answers("AskThreadPane | ThreadBodyPane | address prop | carded={ask !== undefined}", {
    reason: REASONS[17],
  }),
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
    'ThreadPane | ThreadBodyPane | early return | if (row.kind === "comment" && anchor !== undefined) return …',
    { reason: REASONS[10] }
  ),
  ...answers("AskThreadPane | ThreadDocumentBody | conditional | if (decision)", {
    reason: REASONS[10],
  }),
  ...answers("AskThreadPane | ThreadDocumentBody | address prop | thread={thread}", {
    reason: REASONS[10],
  }),
  ...answers('AskThreadPane | ThreadDocumentBody | address prop | body="ask"', {
    reason: REASONS[17],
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
    'ThreadPane | ThreadDocumentBody | conditional | if (row.kind === "comment" && anchor !== undefined)',
    { reason: REASONS[10] }
  ),
  ...answers("ThreadPane | ThreadDocumentBody | address prop | thread={row}", {
    reason: REASONS[10],
  }),
  ...answers('ThreadPane | ThreadDocumentBody | address prop | body="document"', {
    reason: REASONS[17],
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
  ...answers("InboxBody | ReadingPane | early return | if (showDone && doneLoading) return …", {
    reason: REASONS[18],
  }),
  ...answers(
    "InboxBody | ReadingPane | address prop | row={subject}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("InboxBody | ThreadCardRow | key | <ThreadCardRow key={id}>", { reason: REASONS[13] }),
  ...answers("InboxBody | ThreadCardRow | address prop | thread={row.thread}", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | ThreadCardRow | address prop | <ThreadCardRow {...cardRowProps}>", {
    reason: REASONS[13],
  }),
  ...answers(
    'InboxBody | ThreadCardRow | conditional | if (mode === "cards" && id === openInDrawer)',
    {
      reason: REASONS[12],
    }
  ),
  ...answers('InboxBody | ThreadCardRow | early return | if (row.kind === "ask") return …', {
    reason: REASONS[12],
  }),
  ...answers('InboxBody | ThreadCardRow | early return | if (row.kind === "answered") return …', {
    reason: REASONS[18],
  }),
  ...answers("InboxBody | ThreadCardRow | early return | if (showDone && doneLoading) return …", {
    reason: REASONS[18],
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
  ...answers("InboxBody | ThreadCardRow | conditional | (showDismissed) ? …", {
    reason: REASONS[20],
  }),
  ...answers("InboxBody | ThreadCardRow | conditional | !(showDismissed) ? …", {
    reason: REASONS[20],
  }),
  ...answers("DismissedWindow | ThreadCardRow | conditional | (props.box === undefined) ? …", {
    reason: REASONS[20],
  }),
  ...answers("DismissedWindow | ThreadCardRow | conditional | !(props.box === undefined) ? …", {
    reason: REASONS[20],
  }),
  ...answers("DismissedRows | ThreadCardRow | conditional | drawn by items.map(…)", {
    reason: REASONS[20],
  }),
  ...answers("DismissedRows | ThreadCardRow | early return | if (row === undefined) return …", {
    reason: REASONS[20],
  }),
  ...answers("DismissedRows | ThreadCardRow | key | <WindowSlotContext key={rowId(row)}>", {
    reason: REASONS[20],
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
    "ThreadBody | CommentThreadBody | early return | if (document === undefined || artifactId === undefined) return …",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | address prop | owner={{ artifactId, kind: "artifact", project: document.project }}',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("InboxDrawer | Inbox | early return | if (!open) return …", { reason: REASONS[12] }),
  ...answers("InboxDrawer | Inbox | address prop | filter={filter}", { reason: REASONS[12] }),
  ...answers("InboxDrawer | Inbox | address prop | onFilterChange={setFilter}", {
    reason: REASONS[12],
  }),
  ...answers("InboxDrawer | Inbox | address prop | pane={false}", { reason: REASONS[12] }),
  ...answers("Inbox | InboxBody | address prop | filter={filter}", { reason: REASONS[12] }),
  ...answers("Inbox | InboxBody | address prop | onFilterChange={onFilterChange}", {
    reason: REASONS[12],
  }),
  ...answers("Inbox | InboxBody | address prop | pane={pane}", { reason: REASONS[12] }),
  ...answers('AppShell | InboxPage | route | <Route path="/">', { reason: REASONS[12] }),
  ...answers('AppShell | InboxPage | route | <Route path="/credentials/*">', {
    reason: REASONS[12],
  }),
  ...answers("AppShell | InboxDrawer | address prop | open={inboxDrawerOpen}", {
    reason: REASONS[12],
  }),
  ...answers('InboxBody | ReadingPane | form | (mode === "columns") ? …', { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | form | (readingView) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ReadingPane | form | <div className>", { reason: REASONS[13] }),
  ...answers('InboxBody | ThreadCardRow | form | (mode === "columns") ? …', {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | ThreadCardRow | form | if (mode === "cards" && id === openInDrawer)', {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | ThreadCardRow | form | <div hidden={readingView}>", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | ThreadCardRow | form | <div className>", { reason: REASONS[13] }),
  ...answers("InboxBody | ThreadCardRow | form | <section className>", { reason: REASONS[13] }),
  ...answers("InboxPage | Inbox | form | <section className>", { reason: REASONS[13] }),
  // A row's selected look (`InboxRowShell`'s `selected`: `aria-current` and the muted fill) is
  // the reading column's or reading view's open row, never a drawer row's: it draws, ends or
  // moves no box.
  ...answers("InboxRowShell | ThreadRowCard | form | <li className>", { reason: REASONS[13] }),
  ...answers("InboxRowShell | - | form | (selected) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (phonePage) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (phonePage || tightPage) ? …", { reason: REASONS[16] }),
  ...answers("InboxBody | - | form | (tightPage) ? …", { reason: REASONS[16] }),
  ...answers("InboxBody | - | form | (phonePage || allRows) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | phonePage && …", { reason: REASONS[13] }),
  // The gap the region keeps between the bar and the list: none while the phone's bar stands over
  // it (`bulkBarShown`), since the bar takes the slot itself.
  ...answers("InboxBody | - | form | (phonePage && bulkBarShown) ? …", { reason: REASONS[13] }),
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
  ...answers(
    "InboxBody | - | form | ((phonePage || tightPage) && index === 0 && !folded.has(band.key)) ? …",
    { reason: REASONS[16] }
  ),
  ...answers("AppShell | InboxDrawer | form | open={inboxDrawerOpen}", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (columns) ? …", { reason: REASONS[13] }),
  ...answers(
    'InboxBody | - | form | if (stop === null && lost && mode === "columns" && presented.current.length > 0) return …',
    { reason: REASONS[13] }
  ),
  ...answers(
    "InboxBody | - | form | if ((paneSelection.id !== question && pressMadeIn(noted.pane)) || ownLeave)",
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
  ...answers("InboxBody | - | form | if (shownQuestion.current === paneSelection.id) return …", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | (keysOnShownRow) ? …", { reason: REASONS[13] }),
  // move's layout and pending-focus branches choose a focus destination, not a thread box's owner.
  ...answers("InboxBody | - | form | if (!keysOnShownRow) return …", { reason: REASONS[19] }),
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
  ...answers('InboxBody | - | form | if (mode === "cards") return …', { reason: REASONS[13] }),
  // On a closed phone row, which draws no copy control, the copy key opens the row's reading view
  // at its own Copy reference (`openFocused`), and a row's press opens the drawer's card or the
  // page's reading column (`selectRow`): each is the move to a row, as (13) says.
  ...answers(
    'InboxBody | - | form | if (mode === "list" && inHand(COPY_REF_SELECTOR) === null) return …',
    { reason: REASONS[13] }
  ),
  ...answers('InboxBody | - | form | (mode === "cards") ? …', { reason: REASONS[13] }),
  // The selection bar's hand-off reads the row open in the reading view below the column's width
  // (`barOpenRow`) to choose where its landing goes, as the reading mode's branch above does: it
  // draws nothing, so no box moves with it. Where no row is open, the Dismissed view's window
  // draws the row marked last for the landing (`drawDismissedRow`), as window rule (20) covers.
  ...answers("InboxBody | - | form | (barOpenRow === undefined) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (barOpenRow === undefined && showDismissed) ? …", {
    reason: REASONS[20],
  }),
  ...answers(
    "InboxBody | - | form | (id === barOpenRow && view?.dataset.inboxReadingRow === id) ? …",
    { reason: REASONS[13] }
  ),
  // The names' effect keeps the open row named past its press's own name until the selection is
  // handed on from it (`openRowTaken`), for that hand-off alone: it draws nothing either.
  ...answers("InboxBody | - | form | (taken) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (phonePage) return …", { reason: REASONS[13] }),
  ...answers('InboxBody | - | form | if (mode === "list" && row?.kind === "thread") return …', {
    reason: REASONS[13],
  }),
  ...answers('InboxBody | - | form | if (mode !== "list" && mode !== "cards") return …', {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | (id === undefined) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | if (id !== at && byId.has(id))", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | - | form | (paneSelection.id === undefined) ? …", {
    reason: REASONS[13],
  }),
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
  ...answers(
    "InboxBody | - | form | if (sameLayout && ((inHand && listed !== undefined) || out || written))",
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | if (inHand)", { reason: REASONS[13] }),
  ...answers("usePaneSelection | - | form | (columns || entry.inboxDefaultPick !== true) ? …", {
    reason: REASONS[13],
  }),
  ...answers(
    "usePaneSelection | - | form | if (columns || (pane && handOff.selected !== undefined)) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (!columns || selectedId === undefined || selectedId === handed) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (!columns && openId !== undefined && drawsAny(acted)) return …",
    { reason: REASONS[13] }
  ),
  ...answers("usePaneSelection | - | form | if (!acted.has(openId)) return …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (!pane || openId === undefined) return …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | (columns) ? …", { reason: REASONS[13] }),
  ...answers("usePaneSelection | - | form | (id === undefined && !columns) ? …", {
    reason: REASONS[13],
  }),
  ...answers("usePaneSelection | - | form | if (columns)", { reason: REASONS[13] }),
  ...answers(
    "usePaneSelection | - | form | if (!pane || columns || left === undefined || selectedId !== undefined) return …",
    { reason: REASONS[13] }
  ),
  ...answers(
    "usePaneSelection | - | form | if (subject === undefined || rowId(subject.row) !== openId) return …",
    { reason: REASONS[13] }
  ),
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
    reason: REASONS[20],
  }),
  ...answers(
    "DismissedRows | - | form | if (Math.abs(start - virtualizer.options.scrollMargin) >= 1)",
    { reason: REASONS[20] }
  ),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | lifetime | <MentionComposer mutationKey={sendKey}>",
    cells(`${HOST} · the page reloaded, then back · an Agent row's box`)
  ),
  ...answers(
    "CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | lifetime | <MentionComposer mutationKey={threadSendKey(thread.thread_id)}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
];
