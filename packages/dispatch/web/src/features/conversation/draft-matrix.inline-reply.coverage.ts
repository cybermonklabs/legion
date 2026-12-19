/**
 * The draft matrix's coverage list, inline reply (INFRA-1503): each composer census item that
 * `draft-matrix.inline-reply.test.tsx` answers for, held to one of its tests or to one of the
 * numbered reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The host as the matrix file's titles name it. */
const HOST = "inline reply";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. The card's reply always answers its own thread's root on its own issue, so no move of the host's changes its address, and it is never elsewhere.",
  2: "2. An inline reply is compact, so it draws no Close (asserted absent below).",
  3: "3. The issue picker is an Agents row's (`AgentMessageComposer`), and a thread card draws no Agents row's composer.",
  4: "4. A card is drawn per item of the Conversation's list, keyed by it (`<HeldUntilNear key={item.id}>`, in `DrawnTurns`): the list's All, Open and Closed filter, and a thread the list no longer holds, unmount the card and its reply as Collapse thread does, and the card drawn when it is listed again opens on the same thread's send name.",
  5: "5. The Conversation draws a loading line in place of the list until each of its reads has answered its first time (`loading`), which unmounts the reply as Collapse thread does; a read that fails takes no card down.",
  6: "6. Another issue's address draws the issue page afresh (`IssueDetail` keyed by `route.key`), unmounting the card and its reply as Collapse thread does, and another tab hides the Conversation's panel with the reply mounted (`draft-matrix.issue-page.test.tsx` makes both moves for the docked and phone thread composers).",
  7: "7. Which end of the thread the reply sits at (`composerFirst`, from `useThreadOrder`) is the reader's thread order, which a pick in the Inbox's display menu changes for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). A pick moves the reply to the other end of an open card: the card draws the two ends in two places, so the reply's mount ends at one and starts at the other, at the same thread under the same send name, and the reply drawn there holds what the reply held, as the reply drawn when the card opens again after Collapse thread does.",
  8: "8. On a phone the comment's Expand thread opens the full-screen thread view in place of opening the card in the list (`toggleThread`'s `isPhone`), and its Reply answers in the view's own composer (`onReply`, and Reply's `!isPhone`), as a Quote reply on its words does (`quoteReply`'s `isPhone`), so the first row and the phone Reply row are the phone's forms of the Collapse thread and Reply rows. A comment link opens the view as Expand thread does (`ConversationTab`'s focus effect), and a decision landing on the comment closes it as Back does (`phone.hide`).",
  9: "9. The view's card is drawn only while a thread is open (`phoneThread`) and keyed by its thread (`key={phoneThread.id}`): another thread is opened after Back, and widening the page past the phone layout closes the view as Back does unless a send from it is out (`usePhoneThread`'s `outlived`), the first row's move either way.",
  10: "10. The read mark's ref on the newest card (`register`) moves to the view's copy of it while a thread is open; it marks the issue read and moves no reply. The margin's thread reply is the margin file's, and the app shell's forms are the sign-in file's.",
  11: "11. A thread whose root its author deleted takes no reply: Dispatch refuses one (409 POST_DELETED), so the card draws its reply only while the root stands (`rootDeleted`). A delete that lands while the reply is open unmounts it as Collapse thread does, and what it held stays under the thread's reply send name, as the closed card says (`keptReply`). The delete is its author's, not a move of the host's or the reader's, and Dispatch takes no reply to a deleted root, so no row makes it.",
  12: "12. The list draws its cards in steps (`useDrawnCount`), and a card a step has drawn stays mounted with its reply while the list holds it and its filter stands: a later step adds cards below it and hands React the very element it drew the card with (`kept`), a render of the tab hands it an element of the same key, which React updates in place, cards listed above it carry the count on past it, and a far card's hold on its references' reads (`HeldUntilNear`, from `cards`) changes what those references read and how its body draws them, never its reply. A change of the list's filter (`resetKey`) draws the list from its first ten cards again, which unmounts each card further down, and its reply, as Collapse thread does, and the step that draws it again opens it on the same thread's send name, as a card listed again does.",
  13: "13. A thread whose suggestion was accepted or rejected takes no new reply, so the card draws its reply composer only while no decided suggestion stands with no send of the reply held (`ThreadCard`'s `decidedWithNoSend`). A decision that lands while a reply is typed and never sent unmounts the composer, and the card draws that reply's words with Discard my draft, open or closed (`KeptReplyToDecided`), which `ThreadCard.test.tsx`'s 'unsent work' rows prove; a reply whose send is out or refused keeps its composer.",
  14: "14. The list's steps past its first cards (`FIRST_CARDS`) wait until the names its cards draw have had their first answer, and while the tab is hidden (`namesAnswered`, the steps' `drawable` in `useDrawnCount`). That only holds back when a card further down is first drawn: a card a step has drawn stays drawn whatever `drawable` says, with its reply, so no answer and no hidden tab unmounts a reply or moves its address, and the step that draws a card later opens it on its own thread's send name, as reason 12 says of every card a step draws.",
} as const;

/** What a card's props carry that the rows and reasons answer for (`turnProps`, spread into each
 *  card): whether its thread is open inline, whether the docked composer answers its comment, its
 *  item, and its issue and send name. */
const TURN_PROPS = [
  cells(`${HOST} · thread collapsed by the host, then opened`),
  cells(`${HOST} · Reply on its comment, then back`),
  { reason: REASONS[4] },
  { reason: REASONS[6] },
];

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | owner={composerOwner(owner)}",
    { reason: REASONS[1] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (expanded) ? …",
    cells(`${HOST} · thread collapsed by the host, then opened`)
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (expanded && rootDeleted === null && !decidedWithNoSend) ? …",
    cells(`${HOST} · thread collapsed by the host, then opened`),
    { reason: REASONS[11] },
    { reason: REASONS[13] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | mutationKey={replyMutationKey}",
    { row: `${HOST} · Close, then Discard draft? · cannot make: the card's reply draws no Close` },
    { reason: REASONS[2] },
    { reason: REASONS[3] }
  ),
  ...answers(
    'ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "comment" }}',
    cells(`${HOST} · Cancel reply`),
    cells(`${HOST} · Escape in the field`),
    { reason: REASONS[1] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | <div hidden={hideReplyComposer}>",
    cells(`${HOST} · Reply on its comment, then back`),
    cells(`${HOST} · phone · Reply on its comment, then back (phone thread view)`)
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (composerFirst) ? …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | !(composerFirst) ? …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "CommentTurn | ThreadCard | address prop | expanded={currentExpanded}",
    cells(`${HOST} · thread collapsed by the host, then opened`)
  ),
  ...answers('CommentTurn | ThreadCard | address prop | owner={{ key: issueKey, kind: "issue" }}', {
    reason: REASONS[6],
  }),
  ...answers("CommentTurn | ThreadCard | address prop | thread={thread}", { reason: REASONS[4] }),
  ...answers(
    "CommentTurn | ThreadCard | address prop | hideReplyComposer={hideReplyComposer}",
    cells(`${HOST} · Reply on its comment, then back`)
  ),
  ...answers(
    "CommentTurn | ThreadCard | address prop | replyMutationKey={replySendKey}",
    cells(`${HOST} · thread collapsed by the host, then opened`),
    { reason: REASONS[4] }
  ),
  ...answers("DrawnTurns | ConversationTurn | key | <HeldUntilNear key={item.id}>", {
    reason: REASONS[4],
  }),
  ...answers(
    'ConversationTurn | CommentTurn | early return | if (item.kind === "targeted-message") return …',
    { reason: REASONS[4] }
  ),
  ...answers(
    'ConversationTurn | CommentTurn | early return | if (item.kind === "message") return …',
    { reason: REASONS[4] }
  ),
  ...answers(
    'ConversationTurn | CommentTurn | early return | if (item.kind === "handoff") return …',
    { reason: REASONS[4] }
  ),
  ...answers('ConversationTurn | CommentTurn | conditional | if (item.kind === "comment")', {
    reason: REASONS[4],
  }),
  ...answers(
    "DrawnTurns | ConversationTurn | conditional | drawn by shown.slice(0, drawnCount).map(…)",
    { reason: REASONS[4] },
    { reason: REASONS[12] }
  ),
  ...answers("DrawnTurns | ConversationTurn | early return | if (kept !== undefined) return …", {
    reason: REASONS[12],
  }),
  ...answers("ConversationTab | CommentTurn | conditional | !(loading) ? …", {
    reason: REASONS[5],
  }),
  ...answers("ConversationTab | DrawnTurns | conditional | !(loading) ? …", {
    reason: REASONS[5],
  }),
  ...answers(
    "ConversationTurn | CommentTurn | address prop | expanded={expanded}",
    cells(`${HOST} · thread collapsed by the host, then opened`)
  ),
  ...answers(
    "DrawnTurns | ConversationTurn | address prop | <ConversationTurn {...turnProps(item)}>",
    ...TURN_PROPS
  ),
  ...answers("ConversationTab | DrawnTurns | address prop | turnProps={turnProps}", ...TURN_PROPS),
  ...answers("ConversationTab | DrawnTurns | address prop | shown={shown}", {
    reason: REASONS[4],
  }),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    "ConversationTab | DrawnTurns | address prop | resetKey={`${issueKey} ${filter}`}",
    { reason: REASONS[6] },
    { reason: REASONS[12] }
  ),
  ...answers("ConversationTab | DrawnTurns | address prop | cards={nearCards}", {
    reason: REASONS[12],
  }),
  ...answers("ConversationTab | DrawnTurns | address prop | namesAnswered={namesAnswered}", {
    reason: REASONS[14],
  }),
  ...answers("ConversationTurn | CommentTurn | address prop | issueKey={issueKey}", {
    reason: REASONS[6],
  }),
  ...answers("ConversationTurn | CommentTurn | address prop | item={item}", {
    reason: REASONS[4],
  }),
  ...answers(
    "ConversationTurn | CommentTurn | address prop | hideReplyComposer={hideReplyComposer}",
    cells(`${HOST} · Reply on its comment, then back`)
  ),
  ...answers("ConversationTurn | CommentTurn | address prop | sendKey={sendKey}", {
    reason: REASONS[6],
  }),
  ...answers("ConversationTab | CommentTurn | address prop | issueKey={issueKey}", {
    reason: REASONS[6],
  }),
  ...answers("ConversationTab | CommentTurn | address prop | sendKey={sendKey}", {
    reason: REASONS[6],
  }),
  ...answers("ConversationTab | CommentTurn | key | <CommentTurn key={phoneThread.id}>", {
    reason: REASONS[9],
  }),
  ...answers(
    "ConversationTab | CommentTurn | conditional | !(phoneThread === undefined) ? …",
    cells(`${HOST} · Back, then back (phone thread view)`),
    { reason: REASONS[9] }
  ),
  ...answers(
    "ConversationTab | CommentTurn | conditional | <section hidden={phoneThread === undefined}>",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers(
    "ConversationTab | CommentTurn | conditional | !(phoneThread === undefined && phone.replyTo === null) ? …",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers(
    "ConversationTab | CommentTurn | address prop | expanded={openThreads.has(phoneThread.root.id)}",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers("ConversationTab | CommentTurn | address prop | item={phoneThread}", {
    reason: REASONS[9],
  }),
  ...answers(
    "ConversationTab | CommentTurn | address prop | hideReplyComposer={phoneReplyTargetsThread}",
    cells(`${HOST} · phone · Reply on its comment, then back (phone thread view)`)
  ),
  ...answers(
    "ConversationTab | - | form | (item.id === newestId && phoneThread === undefined) ? …",
    { reason: REASONS[10] }
  ),
  ...answers("ConversationTab | CommentTurn | form | !(phoneThread === undefined) ? …", {
    reason: REASONS[9],
  }),
  ...answers("ConversationTab | CommentTurn | form | key={phoneThread.id}", { reason: REASONS[9] }),
  ...answers("ConversationTab | - | form | if (phone.id === id)", { reason: REASONS[8] }),
  ...answers("ConversationTab | - | form | if (isPhoneViewport)", { reason: REASONS[8] }),
  ...answers("usePhoneThread | - | form | if (isPhoneViewport || outlived) return …", {
    reason: REASONS[9],
  }),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | lifetime | <MentionComposer mutationKey={replyMutationKey}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
];
