/**
 * The draft matrix's coverage list, margin thread (INFRA-1503): each composer census item that
 * `draft-matrix.margin.test.tsx` answers for, held to one of its tests or to one of the numbered
 * reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The host as the matrix file's titles name it. */
const HOST = "margin thread";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. A thread's reply always answers its own thread's root, so no move of the host's changes its address, and it is never elsewhere.",
  2: "2. The margin's card draws no collapse of its own: the desktop list closes it only by opening another thread (the second row), and the phone only by Back (the first row).",
  3: "3. The issue picker is an Agents row's (`AgentMessageComposer`), and the margin draws no Agents row's composer.",
  4: "4. The Pinned tab, and above the compact layout the rail the margin collapses to, hide the compose (`MarginComposerSlot`'s `hidden`, `MarginSheet`'s `covered`, and the classes of `Margin`'s wrapper, which hide it from `xl` while the margin is collapsed, `columnShown`; `Margin`'s `railShown` draws the rail, and opens it for each compose the margin shows) and keep it mounted at its address, so nothing it holds moves; a phone thread hides it the same way, the third phone row.",
  5: "5. On a page with no margin above the compact layout `Margin` draws nothing, which unmounts the compose and every card as leaving the document does; below it `Margin` stays drawn there with no document, and so with no compose, which is the shown document's (`useMarginSheet`), and its wrapper's classes hide that empty margin from `xl` (`columnShown`). The compose is the provider's (`MarginProvider`) and a reply's draft is held under its name, as the document-left rows' and the another-thread row's returns show.",
  6: "6. The Comments tab's list is not drawn on the Pinned tab, under a phone margin thread, or while the comments read failed (`MarginSheet`, `CommentsTab`), which unmounts a thread's reply and its editor as opening another thread does (the second row, and the edit file's margin card).",
  7: "7. A thread's card is drawn per thread of the open document, keyed by it (`ThreadList`): a thread that leaves the list, by its resolution or another document's list, unmounts its card as opening another thread does, and a resolved thread folded away under Show resolved is the same; its reply is held by its thread's name.",
  8: "8. Which end of a margin thread its reply sits at (`composerFirst`, from `useThreadOrder` in `ThreadCard`) is the reader's thread order, which a pick in the Inbox's display menu changes for every reader on the page at once, and another tab's pick for this tab's readers (`useUserPreference`). A pick moves the reply to the other end of an open card: the card draws the two ends in two places, so the reply's mount ends at one and starts at the other, at the same thread under the same send name (`replyMutationKey`), and the reply drawn there holds what the reply held, as the reply the second row draws on return does.",
  9: "9. The phone panel's being open or closed is the reader's own (its toggle, its backdrop and Escape, `toggleSheet`) and moves no address. `ReviewPanel` moves one retained body between ordinary flow and the popup, so the compose and cards in that body stay mounted while the panel closes and opens. Closing it closes a phone thread as Back does (`closeThread`), the first row, unless its reply is still sending: that Thread stays open in its standalone dialog, under the same draft and send name, and returns inside Review when the panel reopens. Moving that phone dialog between hosts may remount its reply; the held-send and draft stores keep it. The margin opens the panel for each compose it shows (`openCompactSheet`), which the first two phone rows assert.",
  10: "10. On a phone a card's tap and a mark's click open the thread full-screen in place of opening it in the list (`onToggleThread`, `selectMarginItem`), so the first row's Back is the way off a thread there, and another thread is opened after it; a comment or ask link only selects its card (`openPhoneThread` false), which moves no composer.",
  11: "11. Where the margin sits moves no composer: the desktop column's width, class and resize handle, the compact layout's `contents` class (`Margin`), and the panel's dialog role, its place at the foot of the screen and its backdrop (`MarginSheet`), and the band the hook holds for the collapsed panel for the floats above it (`useFootInset`). Each branch of the hook only measures a box, publishes a CSS property and gives each scroller under a float its end room (an attribute, a custom property or an inline bottom padding), so it moves no composer. That end room reaches the margin's column and Details' drawer. The expanded panel's own height, published for the editor's selection bar (`--margin-sheet-height`), is the same: a box measured into a property.",
  12: "12. The rest is focus and scrolling: the compose takes focus once it is on screen (`onScreen`, `autoFocus`), the margin scrolls the compose or a linked card into view only in an open panel (`useMarginListeners`, `useCardHold`), and the foundation Dialog keeps focus inside an open panel or Thread and locks the page beneath it. Its root keeps the retained body mounted outside the popup; the Portal and Popup own only the modal content. `useMarginDialogReturn` records the viewport while a margin dialog is open and captures that opening's actual return target and marked successor once; its close guards return the connected target or successor, or false to veto a return, through Dialog's public restoreFocusTo. Base UI performs the return without changing a composer mount, draft address or send name. Details' public initialFocus callback focuses its existing Close only while that control is connected, its retained aside is visible and the viewport is phone-sized; this changes only opening focus, not a composer lifetime or address. `useMarginContent` moves its existing container to the current host and preserves eligible focus, without changing its React ancestry or any draft address. The app shell's forms, above every host, are the sign-in file's.",
  13: "13. The compose's kind (`composer.kind`) changes only by the compose's own Comment, Suggest and Ask switch (`onKindChange`), the reader's own control, which retypes the same mark (`retypeCompose`) and leaves the draft in the field (`useKeptDrafts`), so it re-addresses the same compose and moves nothing it holds.",
  14: "14. A render inside the margin that throws draws the shell's error section in its place (`ErrorBoundary`, \"the margin\", in `app.tsx`), which unmounts the compose and every card as leaving the document does. Each composer keeps what it holds as it goes (`useKeptDrafts`): the compose and an editor by their address (`keepAway`), a thread's reply under its thread's name, written at each keystroke (`unsent.write`), and what was typed over a refusal in its held send (`keepDraft`). Those stores live with the query client, above the boundary (`unsentDraftsOf`, `heldSends`), and so does the compose (`MarginProvider`). The boundary draws the margin again when the page's path changes (`resetKey`, `componentDidUpdate`), with no thread open and no editor (`useMarginSheet` starts again), and its Reload Dispatch reloads the page as the reload rows do. A composer drawn again at its address opens on its draft (`mountDraft`): the compose on its document, a thread's reply when its thread is opened, an editor when its comment's Edit is pressed (beside a newer body where the comment changed, `changedUnder`), as the document-left rows, the another-thread row and the edit file's margin card show.",
  15: "15. On the new issue page the margin is Details (`Margin`'s `drawer`, `DetailsDrawer`): the same `MarginSheet` model under the same `MarginProvider`, in a drawer over the page. Its width, resize handle, class and phone modal state move no draft address, as (11) says of the column. Closing ordinary Details hides its retained body (`hidden={!open}`), keeping its compose, cards and editors mounted. The phone Thread is separate (`MarginPhoneThread`): a closed Details draws none, intentionally unmounting its reply, which keeps its draft under its send name and returns when Details opens, as the phone Details row shows. Its popup is inside the host's Dialog tree while Details is open. Details opens and closes by its reader controls or the existing landing rules; a plain native link followed inside phone Details closes it. Its native-link and row-request effects attach to the active popup or retained aside, and change no draft address. Its focus and phone modal behavior are (12)'s.",
  16: "16. In Details the margin draws no body until the page registers its typed data (`SheetBody`, `useMarginRegistration`); a reader who turns the new page on or off, or leaves the issue page, also moves the margin between Details and its column (`Margin`'s `drawer`). Losing the registration or replacing that host unmounts the compose and every card as leaving the document does. Each keeps what it holds as (5) and (14) say: its stores and the compose live above the margin, so it comes back as it was when the margin draws it again, as the document-left rows' returns show.",
  17: "17. In Details the neutral margin composition draws its own tabs, compose and cards only while the page's registered documentUp is true (`SheetBody`'s `registration.documentUp`). The page derives it from the authoritative margin documentBridge, which ProofDocument registers as its editor binds and takes back as it unbinds. Before binding, after leaving the document, and after a refused editor connection (onOutsideSchema), that conversation is absent while the page-owned panel stage stays attached. Each disappearance unmounts the compose and every card, reply and editor as leaving the document does; their stores keep what they hold under their existing draft/send names, and they recover when an editor binds again, as the document-left rows' returns show.",
  18: "18. A thread whose root its author deleted takes no reply: Dispatch refuses one (409 POST_DELETED), so the card draws its reply only while the root stands (`ThreadCard`'s `rootDeleted`). A delete that lands while the reply is open unmounts it as opening another thread does, and what it held stays under the thread's reply send name, as the closed card says (`keptReply`). The delete is its author's, not a move of the margin's or the reader's, and Dispatch takes no reply to a deleted root, so no row makes it.",
  19: "19. A thread whose suggestion was accepted or rejected takes no new reply, so the card draws its reply composer only while no decided suggestion stands with no send of the reply held (`ThreadCard`'s `decidedWithNoSend`). A decision that lands while a reply is typed and never sent unmounts the composer, and the card draws that reply's words with Discard my draft, open or closed (`KeptReplyToDecided`), which `ThreadCard.test.tsx`'s 'unsent work' rows prove; a reply whose send is out or refused keeps its composer.",
  20: "20. `MarginColumn` starts the address's reader-act watch before the margin loads and passes it as `addressActs`: from the reader's first act it ends what of the address's landing and of the margin's arrival would take the focus - the linked thread's expansion, a held compose's reveal, a held reply's thread, and the opening of Details or of the phone's review panel - and leaves the landing's scroll of its card and its quote, a composer's address and its draft as they were. No mount ends, as (12) and (15) say.",
  21: "21. `DialogPopup` resolves `initialFocus` by calling a function target, returning a boolean/default, or reading a ref. `MarginSheet` supplies the phone thread's opening-focus target through this prop. The function and boolean/default early returns select focus only; they neither render nor remove the retained margin body, change a composer address, or replace a draft/send name. The popup's separate open and keepMounted lifetime branches remain covered.",
} as const;

/** The rows that end a newer compose offering the earlier compose's draft beside its field. */
const OFFER_CLOSED = `${HOST} · a compose offering an earlier draft, then Close (the margin's compose)`;
const OFFER_ESCAPED = `${HOST} · a compose offering an earlier draft, then Escape (the margin's compose)`;
const OFFER_ISSUE_CLOSED = `${HOST} · a suggestion compose offering an earlier draft, then its issue closed (the margin's compose)`;
const OFFER_LAPSED = `${HOST} · a compose offering an earlier draft, then signed in again after a lapse (the margin's compose)`;

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | address prop | anchor={composer.anchor}",
    cells(`${HOST} · Close, then Discard draft? (the margin's compose)`),
    cells(OFFER_CLOSED),
    cells(OFFER_ESCAPED),
    cells(`${HOST} · a compose opened on another document, then back (the margin's compose)`),
    cells(
      `${HOST} · phone · a compose opened on another document, then back (the margin's compose)`
    )
  ),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | address prop | kind={composer.kind}",
    { reason: REASONS[13] }
  ),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | address prop | mutationKey={sendKey}",
    cells(`${HOST} · a compose opened on another document, then back (the margin's compose)`),
    { reason: REASONS[3] }
  ),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | address prop | owner={composer.owner}",
    cells(`${HOST} · document left, then back (the margin's compose)`),
    cells(`${HOST} · phone · panel closed, document left, then back (the margin's compose)`)
  ),
  // The send the reader stopped, set aside for the newer compose, which the slot hands that
  // compose to offer (`stoppedAside`): the offer rows' stopped cells.
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | address prop | stoppedAside={stoppedAside}",
    cells(OFFER_CLOSED, ["stopped"]),
    cells(OFFER_ESCAPED, ["stopped"]),
    cells(OFFER_ISSUE_CLOSED, ["stopped"]),
    cells(OFFER_LAPSED, ["stopped"])
  ),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | conditional | <div hidden={hidden}>",
    { reason: REASONS[4] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | owner={composerOwner(owner)}",
    { reason: REASONS[1] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (expanded) ? …",
    cells(`${HOST} · another thread opened, then back`),
    { reason: REASONS[2] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (expanded && rootDeleted === null && !decidedWithNoSend) ? …",
    cells(`${HOST} · another thread opened, then back`),
    { reason: REASONS[2] },
    { reason: REASONS[18] },
    { reason: REASONS[19] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | mutationKey={replyMutationKey}",
    cells(`${HOST} · another thread opened, then back`),
    { reason: REASONS[3] }
  ),
  ...answers(
    'ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | address prop | replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "comment" }}',
    cells(`${HOST} · Cancel reply`),
    cells(`${HOST} · Escape in the field`),
    { reason: REASONS[1] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | (composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | conditional | !(composerFirst) ? …",
    { reason: REASONS[8] }
  ),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    'MarginSheet | MarginComposerSlot | key | <MarginComposerSlot key={`${composer.anchor.artifact}:${composer.seq ?? ""}`}>',
    cells(`${HOST} · a compose opened on another document, then back (the margin's compose)`),
    cells(
      `${HOST} · phone · a compose opened on another document, then back (the margin's compose)`
    )
  ),
  ...answers(
    "MarginSheet | MarginComposerSlot | conditional | !(composer === undefined) ? …",
    cells(`${HOST} · document left, then back (the margin's compose)`),
    cells(`${HOST} · phone · panel closed, document left, then back (the margin's compose)`),
    cells(OFFER_ISSUE_CLOSED),
    cells(OFFER_LAPSED),
    cells(
      `${HOST} · a suggestion compose with a typed draft, then its issue closed (the margin's compose)`,
      ["typed"]
    ),
    cells(
      `${HOST} · an ask compose with a typed draft, then its issue closed (the margin's compose)`,
      ["typed"]
    )
  ),
  ...answers(
    "MarginSheet | MarginComposerSlot | conditional | <SheetBody hidden={covered}>",
    cells(`${HOST} · phone · a thread opened over the compose, then Back (the margin's compose)`),
    { reason: REASONS[4] }
  ),
  ...answers(
    "MarginSheet | MarginComposerSlot | address prop | composer={composer}",
    cells(`${HOST} · document left, then back (the margin's compose)`),
    cells(`${HOST} · a compose opened on another document, then back (the margin's compose)`),
    cells(OFFER_LAPSED)
  ),
  ...answers(
    'MarginSheet | MarginComposerSlot | address prop | hidden={tab.value !== "comments"}',
    { reason: REASONS[4] }
  ),
  ...answers(
    "Margin | MarginSheet | early return | if (!isCompactViewport && !hasMargin) return …",
    { reason: REASONS[5] }
  ),
  ...answers("Margin | MarginSheet | address prop | collapsed={railShown}", { reason: REASONS[4] }),
  ...answers(
    "Margin | MarginSheet | address prop | model={model}",
    cells(`${HOST} · document left, then back (the margin's compose)`)
  ),
  ...answers("MarginColumn | Margin | address prop | <Margin {...props}>", { reason: REASONS[5] }),
  ...answers("MarginColumn | Margin | address prop | addressActs={addressActs}", {
    reason: REASONS[20],
  }),
  ...answers("ErrorBoundary | MarginColumn | conditional | if (message === undefined)", {
    reason: REASONS[14],
  }),
  ...answers(
    "MarginPhoneThread | ThreadCard | early return | if (!isPhoneViewport || phoneThread === undefined || owner === undefined || visibleArtifact === undefined) return …",
    cells(`${HOST} · Back, then back (phone thread view)`),
    { reason: REASONS[10] }
  ),
  ...answers(
    "MarginPhoneThread | ThreadCard | address prop | expanded",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers("MarginPhoneThread | ThreadCard | address prop | owner={owner}", {
    reason: REASONS[1],
  }),
  ...answers(
    "MarginPhoneThread | ThreadCard | address prop | thread={phoneThread}",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers(
    "MarginPhoneThread | ThreadCard | address prop | replyMutationKey={marginReplySendKey(phoneThread.key)}",
    cells(`${HOST} · Back, then back (phone thread view)`)
  ),
  ...answers("ThreadList | ThreadCard | key | <ThreadCard key={thread.key}>", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | key | <div key={thread.key}>", { reason: REASONS[7] }),
  ...answers("ThreadList | ThreadCard | conditional | drawn by anchored.map(…)", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | conditional | !(anchored.length === 0) ? …", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | conditional | drawn by discussion.map(…)", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | conditional | !(discussion.length === 0) ? …", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | conditional | drawn by resolvedThreads.map(…)", {
    reason: REASONS[7],
  }),
  ...answers("ThreadList | ThreadCard | conditional | (showResolved) ? …", { reason: REASONS[7] }),
  ...answers(
    "ThreadList | ThreadCard | conditional | !(resolvedThreads.length + foldedAskCount === 0) ? …",
    { reason: REASONS[7] }
  ),
  ...answers(
    "ThreadList | ThreadCard | address prop | expanded={expandedThreadKey === thread.key}",
    cells(`${HOST} · another thread opened, then back`)
  ),
  ...answers("ThreadList | ThreadCard | address prop | owner={owner}", { reason: REASONS[1] }),
  ...answers("ThreadList | ThreadCard | address prop | thread={thread}", { reason: REASONS[7] }),
  ...answers(
    "ThreadList | ThreadCard | address prop | replyMutationKey={marginReplySendKey(thread.key)}",
    cells(`${HOST} · another thread opened, then back`),
    { reason: REASONS[7] }
  ),
  ...answers("CommentsTab | ThreadList | conditional | !(commentsError) ? …", {
    reason: REASONS[6],
  }),
  ...answers(
    "CommentsTab | ThreadList | address prop | expandedThreadKey={expandedThreadKey}",
    cells(`${HOST} · another thread opened, then back`)
  ),
  ...answers("CommentsTab | ThreadList | address prop | foldedAskCount={foldedAskCount}", {
    reason: REASONS[7],
  }),
  ...answers("CommentsTab | ThreadList | address prop | owner={owner}", { reason: REASONS[1] }),
  ...answers("CommentsTab | ThreadList | address prop | resolvedThreads={resolvedThreads}", {
    reason: REASONS[7],
  }),
  ...answers("CommentsTab | ThreadList | address prop | showResolved={showResolved}", {
    reason: REASONS[7],
  }),
  ...answers("CommentsTab | ThreadList | address prop | threads={threads}", { reason: REASONS[7] }),
  ...answers(
    'MarginSheet | CommentsTab | conditional | (tab.value === "comments" && !covered && owner !== undefined && visibleArtifact !== undefined) ? …',
    { reason: REASONS[6] }
  ),
  ...answers("MarginSheet | CommentsTab | conditional | <SheetBody hidden={covered}>", {
    reason: REASONS[4],
  }),
  ...answers("MarginSheet | CommentsTab | address prop | commentsError={commentsError}", {
    reason: REASONS[6],
  }),
  ...answers(
    "MarginSheet | CommentsTab | address prop | expandedThreadKey={selection.expandedThreadKey}",
    cells(`${HOST} · another thread opened, then back`)
  ),
  ...answers("MarginSheet | CommentsTab | address prop | foldedAskCount={foldedAskCount}", {
    reason: REASONS[7],
  }),
  ...answers("MarginSheet | CommentsTab | address prop | owner={owner}", { reason: REASONS[1] }),
  ...answers("MarginSheet | CommentsTab | address prop | resolvedThreads={resolvedThreads}", {
    reason: REASONS[7],
  }),
  ...answers("MarginSheet | CommentsTab | address prop | showResolved={selection.showResolved}", {
    reason: REASONS[7],
  }),
  ...answers("MarginSheet | CommentsTab | address prop | threads={threads}", {
    reason: REASONS[7],
  }),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | form | autoFocus={onScreen}",
    { reason: REASONS[12] }
  ),
  ...answers("MarginSheet | MarginComposerSlot | form | <SheetBody className>", {
    reason: REASONS[9],
  }),
  ...answers("MarginSheet | CommentsTab | form | <SheetBody className>", { reason: REASONS[9] }),
  ...answers(
    "MarginSheet | MarginComposerSlot | form | <SheetBody hidden={covered}>",
    cells(`${HOST} · phone · a thread opened over the compose, then Back (the margin's compose)`),
    { reason: REASONS[4] }
  ),
  ...answers(
    "MarginSheet | CommentsTab | form | <SheetBody hidden={covered}>",
    cells(`${HOST} · phone · a thread opened over the compose, then Back (the margin's compose)`),
    { reason: REASONS[4] }
  ),
  ...answers("ReviewPanel | MarginComposerSlot | form | <Dialog open>", {
    reason: REASONS[11],
  }),
  ...answers("ReviewPanel | CommentsTab | form | <Dialog open>", {
    reason: REASONS[11],
  }),
  ...answers("MarginPhoneThread | ThreadCard | form | <Dialog open>", {
    reason: REASONS[11],
  }),
  ...answers(
    'MarginSheet | MarginComposerSlot | form | onScreen={ !covered && tab.value === "comments" && (drawer ? drawerOpen : sheet.expanded || !isCompactViewport) }',
    { reason: REASONS[12] }
  ),
  ...answers(
    "Margin | MarginSheet | form | <div className>",
    { reason: REASONS[11] },
    { reason: REASONS[4] },
    { reason: REASONS[5] }
  ),
  ...answers("Margin | MarginSheet | form | if (!isCompactViewport && !hasMargin) return …", {
    reason: REASONS[5],
  }),
  ...answers("Margin | MarginSheet | form | collapsed={railShown}", { reason: REASONS[4] }),
  ...answers("ReviewPanel | MarginPhoneThread | form | <Dialog open>", { reason: REASONS[12] }),
  ...answers(
    "MarginPhoneThread | ThreadCard | form | if (!isPhoneViewport || phoneThread === undefined || owner === undefined || visibleArtifact === undefined) return …",
    { reason: REASONS[10] }
  ),
  ...answers(
    'MarginSheet | CommentsTab | form | (tab.value === "comments" && !covered && owner !== undefined && visibleArtifact !== undefined) ? …',
    { reason: REASONS[6] }
  ),
  ...answers("ReviewPanel | MarginPhoneThread | form | (open) ? …", {
    reason: REASONS[11],
  }),
  ...answers("MarginSheet | - | form | (compactSheet) ? …", { reason: REASONS[11] }),
  ...answers("MarginSheet | - | form | if (!modalSheet || element === null) return …", {
    reason: REASONS[11],
  }),
  ...answers("useFootInset | - | form | if (!active || element === null) return …", {
    reason: REASONS[11],
  }),
  ...answers("MarginSheet | - | form | (covered) ? …", { reason: REASONS[4] }),
  ...answers('MarginSheet | - | form | !covered && tab.value === "comments" && …', {
    reason: REASONS[12],
  }),
  ...answers("Margin | - | form | if (shownCompose !== undefined && railShown)", {
    reason: REASONS[4],
  }),
  ...answers("Margin | - | form | (railShown) ? …", { reason: REASONS[4] }),
  ...answers("Dialog | - | form | (open && maskPageKeys) ? …", { reason: REASONS[12] }),
  ...answers("Dialog | - | form | if (!details.isCanceled && controlledOpen === undefined)", {
    reason: REASONS[12],
  }),
  ...answers("useMarginDialogReturn | - | form | if (open)", { reason: REASONS[12] }),
  ...answers("useMarginDialogReturn | - | form | if (open && !previousOpen.current)", {
    reason: REASONS[12],
  }),
  ...answers(
    "useMarginSheet | - | form | if (ownerId !== undefined && window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)",
    { reason: REASONS[9] }
  ),
  ...answers(
    "useMarginSheet | - | form | if (ownerId !== undefined && window.matchMedia(PHONE_VIEWPORT_QUERY).matches) return …",
    { reason: REASONS[10] }
  ),
  ...answers("useMarginSheet | - | form | (nextExpanded) ? …", { reason: REASONS[9] }),
  ...answers("useMarginSheet | - | form | if (!nextExpanded)", { reason: REASONS[9] }),
  ...answers(
    "useMarginSheet | - | form | if (nextExpanded && !sheetExpanded && visibleArtifactId !== undefined)",
    { reason: REASONS[12] }
  ),
  ...answers("useMarginSheet | - | form | (sheetThreadKey === undefined) ? …", {
    reason: REASONS[10],
  }),
  ...answers("useMarginListeners | - | form | if (isCompactViewport && !sheetExpanded) return …", {
    reason: REASONS[12],
  }),
  ...answers("useCardHold | - | form | if (isCompactViewport && !sheetExpanded) return …", {
    reason: REASONS[12],
  }),
  ...answers(
    "MarginComposerSlot | MarginComposerSlot <MentionComposer mutationKey={sendKey}> | lifetime | <MentionComposer mutationKey={sendKey}>",
    cells(`${HOST} · the page reloaded, then back (the margin's compose)`)
  ),
  ...answers(
    "ThreadCard | ThreadCard <MentionComposer mutationKey={replyMutationKey}> | lifetime | <MentionComposer mutationKey={replyMutationKey}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
  // Details waits for the page's typed registration before drawing its fixed composition.
  ...answers("SheetBody | MarginComposerSlot | conditional | <div hidden={hidden}>", {
    reason: REASONS[4],
  }),
  ...answers("SheetBody | MarginComposerSlot | conditional | if (!drawer)", {
    reason: REASONS[16],
  }),
  ...answers("SheetBody | MarginComposerSlot | conditional | !(registration === undefined) ? …", {
    reason: REASONS[16],
  }),
  ...answers("SheetBody | MarginComposerSlot | early return | if (!drawer) return …", {
    reason: REASONS[16],
  }),
  ...answers("SheetBody | MarginComposerSlot | form | <div hidden={hidden}>", {
    reason: REASONS[4],
  }),
  ...answers("SheetBody | CommentsTab | conditional | <div hidden={hidden}>", {
    reason: REASONS[4],
  }),
  ...answers("SheetBody | CommentsTab | conditional | if (!drawer)", { reason: REASONS[16] }),
  ...answers("SheetBody | CommentsTab | conditional | !(registration === undefined) ? …", {
    reason: REASONS[16],
  }),
  ...answers("SheetBody | CommentsTab | early return | if (!drawer) return …", {
    reason: REASONS[16],
  }),
  ...answers("SheetBody | CommentsTab | form | <div hidden={hidden}>", { reason: REASONS[4] }),
  ...answers("Margin | MarginSheet | early return | if (drawer !== undefined) return …", {
    reason: REASONS[16],
  }),
  ...answers("Margin | DetailsDrawer | conditional | if (drawer !== undefined)", {
    reason: REASONS[16],
  }),
  ...answers("Margin | DetailsDrawer | address prop | drawer={drawer}", { reason: REASONS[15] }),
  ...answers("Margin | DetailsDrawer | address prop | model={model}", { reason: REASONS[15] }),
  ...answers("DetailsDrawer | MarginSheet | conditional | <aside hidden={!open}>", {
    reason: REASONS[15],
  }),
  ...answers("DetailsDrawer | MarginSheet | address prop | model={model}", { reason: REASONS[15] }),
  // On a phone a closed Details draws no thread view (`MarginSheet`'s `phoneThread`).
  ...answers(
    "DetailsDrawer | MarginSheet | address prop | drawer",
    cells(`${HOST} · phone · Details closed, then reopened (phone thread view)`)
  ),
  ...answers("DetailsDrawer | MarginSheet | form | <aside className>", {
    reason: REASONS[15],
  }),
  ...answers("Margin | DetailsDrawer | form | model={model}", { reason: REASONS[15] }),
  ...answers("DetailsDrawer | - | form | (open && isPhoneViewport) ? …", {
    reason: REASONS[15],
  }),
  ...answers("DetailsDrawer | - | form | if (!open || isPhoneViewport) return …", {
    reason: REASONS[15],
  }),
  ...answers(
    "DetailsDrawer | - | form | if (popup === null || drawerBox === null || !open || !isPhoneViewport) return …",
    { reason: REASONS[15] }
  ),
  ...answers("DetailsDrawer | - | form | (isPhoneViewport) ? …", { reason: REASONS[15] }),
  ...answers(
    "DetailsDrawer | - | form | if (close?.isConnected && box.current?.hidden === false && window.matchMedia(PHONE_VIEWPORT_QUERY).matches)",
    { reason: REASONS[12] }
  ),
  // Authoritative page document visibility gates only the margin's own conversation.
  ...answers("SheetBody | MarginComposerSlot | conditional | (registration.documentUp) ? …", {
    reason: REASONS[17],
  }),
  ...answers("SheetBody | CommentsTab | conditional | (registration.documentUp) ? …", {
    reason: REASONS[17],
  }),
  ...answers("ReviewPanel | MarginComposerSlot | conditional | if (drawer)", {
    reason: REASONS[16],
  }),
  ...answers("ReviewPanel | MarginComposerSlot | early return | if (drawer) return …", {
    reason: REASONS[16],
  }),
  ...answers("ReviewPanel | CommentsTab | conditional | if (drawer)", {
    reason: REASONS[16],
  }),
  ...answers("ReviewPanel | CommentsTab | early return | if (drawer) return …", {
    reason: REASONS[16],
  }),
  ...answers("MarginSheet | ReviewPanel | address prop | drawer={drawer}", {
    reason: REASONS[16],
  }),
  ...answers("MarginSheet | ReviewPanel | address prop | open={reviewOpen}", {
    reason: REASONS[9],
  }),
  ...answers("MarginSheet | ReviewPanel | address prop | thread={drawer ? undefined : model}", {
    reason: REASONS[15],
  }),
  ...answers("DetailsDrawer | MarginPhoneThread | conditional | (phoneOpen) ? …", {
    reason: REASONS[15],
  }),
  ...answers(
    "DetailsDrawer | MarginPhoneThread | address prop | drawer",
    cells(`${HOST} · phone · Details closed, then reopened (phone thread view)`)
  ),
  ...answers("DetailsDrawer | MarginPhoneThread | address prop | model={model}", {
    reason: REASONS[15],
  }),
  ...answers("ReviewPanel | MarginPhoneThread | conditional | (open) ? …", {
    reason: REASONS[9],
  }),
  ...answers("ReviewPanel | MarginPhoneThread | conditional | !(thread === undefined) ? …", {
    reason: REASONS[9],
  }),
  ...answers("ReviewPanel | MarginPhoneThread | early return | if (drawer) return …", {
    reason: REASONS[15],
  }),
  ...answers(
    "ReviewPanel | MarginPhoneThread | conditional | (!open && thread !== undefined) ? …",
    {
      reason: REASONS[9],
    }
  ),
  ...answers("ReviewPanel | MarginPhoneThread | address prop | drawer={false}", {
    reason: REASONS[9],
  }),
  ...answers("ReviewPanel | MarginPhoneThread | address prop | model={thread}", {
    reason: REASONS[9],
  }),
  ...answers("DetailsDrawer | MarginPhoneThread | form | (phoneOpen) ? …", {
    reason: REASONS[15],
  }),
  ...answers("DetailsDrawer | MarginPhoneThread | form | <Dialog open modal>", {
    reason: REASONS[15],
  }),
  ...answers("DetailsDrawer | MarginSheet | form | <Dialog open modal>", {
    reason: REASONS[15],
  }),
  ...answers("ReviewPanel | MarginPhoneThread | form | (!open && thread !== undefined) ? …", {
    reason: REASONS[9],
  }),
  ...answers(
    'MarginSheet | ReviewPanel | form | label={compactSheet ? "Review panel" : "Review margin"}',
    { reason: REASONS[11] }
  ),
  ...answers("MarginSheet | ReviewPanel | form | open={reviewOpen}", {
    reason: REASONS[9],
  }),
  ...answers(
    "DetailsDrawer | - | form | if (surface === null || !open || !isPhoneViewport) return …",
    { reason: REASONS[15] }
  ),
  ...answers("DetailsDrawer | - | form | (phoneOpen) ? …", { reason: REASONS[15] }),
  ...answers("useMarginContent | - | form | if (previousOpen.current !== open)", {
    reason: REASONS[12],
  }),
  ...answers("useMarginContent | - | form | (open) ? …", { reason: REASONS[12] }),
  ...answers(
    "useMarginContent | - | form | if (host === null || container.parentElement === host) return …",
    { reason: REASONS[12] }
  ),
  ...answers(
    'useMarginContent | - | form | if (!open || host.closest("[inert], [hidden]") !== null) return …',
    { reason: REASONS[12] }
  ),
  ...answers('DialogPopup | - | form | if (typeof target === "function") return …', {
    reason: REASONS[21],
  }),
  ...answers(
    'DialogPopup | - | form | if (target === undefined || typeof target === "boolean") return …',
    { reason: REASONS[21] }
  ),
];
