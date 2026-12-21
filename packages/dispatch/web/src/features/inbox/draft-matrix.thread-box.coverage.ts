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
  10: "10. A thread in a document is drawn inside the document's page where its block is found and beside it where the document fails or the block is gone (`ThreadPane`, `DocumentPane`, `ProofDocument`, keyed by the document); moving between the two draws the box afresh at the same thread, as the move to another row and back does, and a version or an admission that hides the document's page keeps the box mounted at its thread. Whether the document's editor shares the reader's presence (`ProofDocument`'s `awareness`: never in a pane, and not in the compact layout) is read as the editor is made, and it changes only the presence and cursors the editor shares and draws, so it moves no box.",
  11: "11. A box answers its thread's root; a read that no longer holds the root draws no box, since there is no message left to answer, and a read that holds it again draws the box at the same thread, as the move to another row and back does.",
  12: "12. The Inbox page draws one thread's reply box in `ReadingPane`, in the column or in the reading view that replaces the list. An Inbox drawer at any width draws the box only in its one open card (`OpenCardRow`). Closing that card or opening another row unmounts the box; reopening the thread restores its draft under the same `threadSendKey`. Resizing across the column's width, returning to the short rows, closing the drawer, leaving the Inbox route, or losing the selected row to an empty list, loading line or error can also unmount the box. The list stays mounted but hidden under the page's reading view; the drawer never uses that view.",
  13: "13. Short rows contain no reply box. Below the split width, an open row draws the same `ReadingPane` under `PhoneReadingView`'s strip. Crossing the split width draws it afresh at the same thread, and `useSearchFocusAcrossLayouts` hands search focus to the new layout without touching a reply draft. The Inbox's header, filter chips, band headings and selection bar hold no reply box. Picking, focusing or scrolling a row, updating its address, and drawing the list beside the column change no thread's draft. If a row leaves while its box holds unsent words or focus, the reading column, reading view or open drawer card keeps its box, draft and focus and says the item left (`Inbox.reply-kept.test.tsx`). Otherwise the reading view closes and shows that notice. The app shell's forms are the sign-in file's.",
  14: "14. A root its author deleted takes no reply (`409 POST_DELETED`), so no box is drawn under it, as the margin's card draws no reply composer there, and the box leaves the page as a read without the root takes it (11): a reply the reader kept for the thread - typed in the box, or a send refused or stopped - is drawn itself in its place, saying the comment was deleted, with Discard my draft and no Send (`KeptReplyToDeleted`); `ThreadBody.test.tsx`'s \"a comment thread whose root is deleted draws no box, and keeps the reply typed there\" holds it.",
  15: "15. In the reading column or reading view, the row keys select the next or previous row when there is one (`move`). When a step leaves a thread, its box goes off screen and its draft stays at that thread, as in the move to another row and back. With no column or reading view, the keys move focus only, except in Done: there a step to a row the window has not drawn scrolls the window to that row first, and then moves the focus to it, a scroll of the window as (16) says.",
  16: "16. Done's DismissedWindow draws a window over the loaded rows. A row keeps its own key; scrolling a card out unmounts its box, and scrolling back draws it at the same thread's send name, as moving to another row and back does. The count rules out an index past the loaded rows. Switching to or from Done is the row leaving the list, as in (13). The scroller and list offset change the window's placement, not a box's thread. While a reading view hides the page's short rows, the window keeps their measured sizes and offset instead of recording the hidden layout's zeros; these short rows contain no reply box.",
  17: "17. Done draws an answered ask whose thread the reader dismissed with that thread's body, through AnsweredPane or AnsweredCard. It is always an ask's thread, which draws AskThreadBody, never a comment, message or Agent reply box. Changing the answer draws the ask's own form rather than a thread box.",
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
    'CommentThreadBody | CommentThreadBody <MentionComposer mutationKey={threadSendKey(thread.thread_id)}> | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "comment", questionDocument: root.question_document, }}',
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
  ...answers(
    "ProofDocument | - | form | (!page || (globalThis.document.documentElement.clientWidth > 0 && window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)) ? …",
    { reason: REASONS[10] }
  ),
  ...answers("PaneDocument | ThreadBody | key | <ProofDocument key={artifact.id}>", {
    reason: REASONS[10],
  }),
  ...answers(
    "DocumentPane | ThreadBody | conditional | !(!document.ready || artifact === undefined || user === undefined) ? …",
    { reason: REASONS[10] }
  ),
  ...answers(
    "DocumentPane | ThreadBody | early return | if (failed || (blockFound === false && (anchoredThread !== undefined || hostedBlockId !== undefined))) return …",
    { reason: REASONS[10] }
  ),
  ...answers("DocumentPane | ThreadBody | conditional | (around === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers("DocumentPane | ThreadBody | conditional | !(around === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers(
    'ThreadPane | ThreadBody | early return | if (row.kind === "agent") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadPane | ThreadBody | early return | if (row.kind === "ask") return …',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ThreadPane | ThreadBody | conditional | if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined)",
    { reason: REASONS[10] }
  ),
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
  ...answers(
    "DocumentPane | ThreadBodyContent | conditional | if (failed || (blockFound === false && (anchoredThread !== undefined || hostedBlockId !== undefined)))",
    { reason: REASONS[10] }
  ),
  ...answers("ThreadDocumentBody | ThreadBodyContent | address prop | thread={thread}", {
    reason: REASONS[10],
  }),
  ...answers("ThreadBodyPane | ThreadBodyContent | conditional | (pane.carded === true) ? …", {
    reason: REASONS[10],
  }),
  ...answers("ThreadBodyPane | ThreadBodyContent | conditional | !(pane.carded === true) ? …", {
    reason: REASONS[10],
  }),
  ...answers('ThreadDocumentBody | ThreadBodyContent | conditional | (body === "ask") ? …', {
    reason: REASONS[10],
  }),
  ...answers('ThreadDocumentBody | ThreadBodyContent | conditional | !(body === "ask") ? …', {
    reason: REASONS[10],
  }),
  ...answers(
    'ReadingPane | ThreadPane | conditional | if (row.kind === "thread")',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    "ReadingPane | ThreadPane | address prop | thread={row.thread}",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers("AskThreadPane | ThreadBodyPane | early return | if (decision) return …", {
    reason: REASONS[10],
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
    "ThreadPane | ThreadBodyPane | early return | if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined) return …",
    { reason: REASONS[10] }
  ),
  ...answers("AskThreadPane | ThreadDocumentBody | conditional | if (decision)", {
    reason: REASONS[10],
  }),
  ...answers("AskThreadPane | ThreadDocumentBody | address prop | thread={thread}", {
    reason: REASONS[10],
  }),
  ...answers('AskThreadPane | ThreadDocumentBody | address prop | body="ask"', {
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
  ...answers("ThreadPane | ThreadDocumentBody | address prop | thread={row}", {
    reason: REASONS[10],
  }),
  ...answers('ThreadPane | ThreadDocumentBody | address prop | body="document"', {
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
  ...answers('ReadingPane | AnsweredPane | early return | if (row.kind === "thread") return …', {
    reason: REASONS[17],
  }),
  ...answers('ReadingPane | AnsweredPane | conditional | if (row.kind === "answered")', {
    reason: REASONS[17],
  }),
  ...answers("ReadingPane | AnsweredPane | address prop | answered={row.answered}", {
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
  // Both drawer bodies occupy the same keyed OpenCardRow slot. The census names the
  // component in the slot, so the layout and window edges appear once for each body.
  ...(["ThreadRowCard", "AnsweredCard"] as const).flatMap((body) => {
    const answered = body === "AnsweredCard";
    const layout = { reason: REASONS[answered ? 17 : 12] };
    const window = { reason: REASONS[answered ? 17 : 16] };
    return [
      ...answers(`InboxBody | ${body} | key | <OpenCardRow key={id}>`, layout),
      ...answers(
        `InboxBody | ${body} | conditional | if (mode === "cards" && openInDrawer === id)`,
        layout
      ),
      ...answers(
        `InboxBody | ${body} | form | if (mode === "cards" && openInDrawer === id)`,
        layout
      ),
      ...answers(`InboxBody | ${body} | conditional | !(row.kind === "ask") ? …`, layout),
      ...answers(
        `InboxBody | ${body} | conditional | ${answered ? '(row.kind === "answered")' : '!(row.kind === "answered")'} ? …`,
        layout
      ),
      ...answers(`InboxBody | ${body} | conditional | drawn by drawn.flatMap(…)`, layout),
      ...answers(`InboxBody | ${body} | conditional | (mode === "columns") ? …`, layout),
      ...answers(`InboxBody | ${body} | conditional | !(mode === "columns") ? …`, layout),
      ...answers(`InboxBody | ${body} | conditional | <div hidden={readingView}>`, layout),
      ...answers(
        `InboxBody | ${body} | early return | if (inbox.isPending || whoAmI.isPending) return …`,
        layout
      ),
      ...answers(
        `InboxBody | ${body} | early return | if (inbox.isError || viewer === undefined || place === undefined) return …`,
        layout
      ),
      ...answers(
        `InboxBody | ${body} | conditional | if (shown.length === 0 && held.length === 0)`,
        layout
      ),
      ...answers(
        `InboxBody | ${body} | early return | if (shown.length === 0 && held.length === 0) return …`,
        layout
      ),
      ...answers(`InboxBody | ${body} | conditional | (done) ? …`, window),
      ...answers(`InboxBody | ${body} | conditional | !(done) ? …`, window),
      ...answers(`DismissedWindow | ${body} | conditional | (props.box === undefined) ? …`, window),
      ...answers(
        `DismissedWindow | ${body} | conditional | !(props.box === undefined) ? …`,
        window
      ),
      ...answers(`DismissedRows | ${body} | conditional | drawn by items.map(…)`, window),
      ...answers(
        `DismissedRows | ${body} | early return | if (row === undefined) return …`,
        window
      ),
      ...answers(`DismissedRows | ${body} | key | <WindowSlotContext key={rowId(row)}>`, window),
      ...answers(`DismissedWindow | ${body} | form | (props.box === undefined) ? …`, window),
      ...answers(`InboxRowShell | ${body} | form | <li className>`, layout),
      ...answers(`InboxBody | ${body} | form | (mode === "columns") ? …`, layout),
      ...answers(`InboxBody | ${body} | form | <div className>`, layout),
      ...answers(`InboxBody | ${body} | form | <div hidden={readingView}>`, layout),
      ...answers(`InboxBody | ${body} | form | <ul className>`, layout),
    ];
  }),
  ...answers("InboxRowShell | - | form | (selected) ? …", { reason: REASONS[13] }),
  ...answers("InboxBody | ThreadRowCard | address prop | thread={row.thread}", {
    reason: REASONS[13],
  }),
  ...answers("InboxBody | AnsweredCard | address prop | answered={row.answered}", {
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
    "ThreadBody | CommentThreadBody | early return | if (document === undefined || artifactId === undefined) return …",
    cells(`${HOST} · the column moves to another row, then back`)
  ),
  ...answers(
    'ThreadBody | CommentThreadBody | address prop | owner={{ artifactId, kind: "artifact", project: document.project }}',
    cells(`${HOST} · the column moves to another row, then back`)
  ),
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
  ...answers("InboxBody | ReadingPane | form | <div className>", { reason: REASONS[13] }),
  // The list's frame (`ListFrame`) draws the section this picks the class of, and the anchor's
  // scroller and the section's style turn on the same test: the list beside the reading column.
  ...answers('InboxBody | - | form | (mode === "columns") ? …', { reason: REASONS[13] }),
  ...answers('InboxBody | - | form | (mode === "cards") ? …', { reason: REASONS[12] }),
  ...answers('InboxBody | - | form | mode === "cards" && …', { reason: REASONS[12] }),
  ...answers("InboxBody | - | form | (id === openInDrawer) ? …", { reason: REASONS[12] }),
  ...answers("InboxBody | - | form | if (control === null)", { reason: REASONS[12] }),
  ...answers('InboxBody | - | form | if (mode === "list")', { reason: REASONS[13] }),
  ...answers(
    'InboxBody | - | form | if (mode === "cards" && inHand(COPY_REF_SELECTOR) === null) return …',
    { reason: REASONS[12] }
  ),
  ...answers('InboxBody | - | form | if (mode === "cards" && drawerRowClosed()) return …', {
    reason: REASONS[12],
  }),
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
  // The search box moves between the head and the phone bar as the window crosses the split
  // width, and the focus it held moves with it (`useSearchFocusAcrossLayouts`): no box is drawn
  // or moved.
  ...answers("useSearchFocusAcrossLayouts | - | form | if (layoutWas.current !== phonePage)", {
    reason: REASONS[13],
  }),
  ...answers(
    "useSearchFocusAcrossLayouts | - | form | if (phonePage && !phoneSearching) return …",
    { reason: REASONS[13] }
  ),
  ...answers("InboxBody | - | form | (phonePage && bulkBarShown) ? …", { reason: REASONS[13] }),
  // The mode the layout picks (`InboxMode`): the drawer's cards or the phone layout's list or
  // reading view, which (12) and this reason draw the box in.
  ...answers("InboxBody | - | form | (!phonePage) ? …", { reason: REASONS[13] }),
  ...answers("AppShell | InboxDrawer | form | open={inboxDrawerOpen}", { reason: REASONS[13] }),
  ...answers("InboxBody | - | form | (columns) ? …", { reason: REASONS[13] }),
  ...answers(
    'InboxBody | - | form | if (stop === null && lost && mode === "columns" && presented.current.length > 0) return …',
    { reason: REASONS[13] }
  ),
  ...answers(
    "InboxBody | - | form | if (ownLeave || (paneSelection.id !== question && (taken || stepped) && pressMadeIn(noted.pane)))",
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
  // The end of a step's record (`readerStep`) once the column shows a question the step did not
  // select draws, hides and re-keys no box: it decides only whether the column's hand-off takes a
  // later selection for the reader's own step (`move`).
  ...answers("InboxBody | - | form | if (readerStep.current?.to !== paneSelection.id)", {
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
