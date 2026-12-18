/**
 * A thread of the Inbox, drawn whole: a long one in the frames after its first
 * (`threads/staged-replies.tsx`).
 *
 * One element for the four shapes a Reply or an Agent row comes in — a comment thread, an issue
 * message conversation, an ask's thread, and a one-off message to an agent session — read when it
 * is shown, every message rendered whole with `MarkdownBody`, laid out by the one order-and-
 * collapse rule (`threads/thread-layout.ts`), each message the reader has not read marked
 * **New**, and ending in the composer of the thread's own page, so a reply sent from here goes
 * where one sent there goes. The reading pane draws it - beside the list from 1280 px, in place
 * of the list below - the drawer's card draws it, and inside a document it is drawn in the slot
 * under the block it is anchored to (`ThreadPane.tsx`).
 *
 * What is unread is the row's own answer, never a count this module works out: a Reply row
 * carries the thread's read mark (`read_through`) and an Agent row the ids of its unread replies.
 * Nothing here marks anything read.
 */

import {
  inboxThreadRow,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import {
  type QueryKey,
  type QueryObserverResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  use,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { api, isNotOfferedYet } from "../../api/client";
import { agentConversationQuery, agentMessageReadOrder, issueQuery } from "../../api/queries";
import type {
  Actor,
  CommentWithTrees,
  DisplayTree,
  MessageRead,
  MessageWithTrees,
  MyReplyAgentRow,
  MyReplyRow,
  MyReplyThreadRow,
  OpenAskOwner,
  UserAgentStateInput,
} from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { useSending } from "../../hooks/useSending";
import { useE2EDrawnValue } from "../../lib/e2e-delay";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import {
  INBOX_OPEN_HELD_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  PRESS_LIMIT_MS,
} from "../../lib/timing-contract";
import { compareTimestamps } from "../../lib/timestamps";
import {
  badgePrimary,
  quoteAccentBorder,
  quoteBodyText,
  textMutedOnCanvas,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { AgentMessageComposer } from "../agents/AgentMessageComposer";
import { withdrawnFromSession } from "../agents/attempts";
import { agentReplyTo, newestAttempt } from "../agents/exchange-delivery";
import { useMarkShownRepliesRead } from "../agents/unread";
import { type ComposerOwner, commentListKey } from "../conversation/composer-model";
import { rootOf } from "../conversation/conversation-model";
import { deliveryMode, noDeliveryLine } from "../conversation/delivery";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { thePageLeftItThere } from "../doc/readers-offset";
import {
  moveTheBox,
  placeInView,
  scrollportHeight,
  scrollportTop,
  whatScrolls,
} from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { AgentName } from "../refs/AgentName";
import {
  type AgentList,
  type AgentRow,
  registeredAgent,
  useAgentStates,
  useRegistrySettled,
} from "../refs/agent-registry";
import { MERMAID_PENDING_ATTRIBUTE } from "../refs/mermaid-diagrams";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildAgentLivePath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { EarlierReplies } from "../threads/EarlierReplies";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { LaterReplies, useStagedReplies } from "../threads/staged-replies";
import { threadLayout, unreadWrites } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { type RepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { useWrites } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { DocumentThreadPlacementContext } from "./document-thread-placement";
import {
  inboxAgentQuery,
  inboxCommentQuery,
  inboxMessageQuery,
  useInboxAskRead,
  useInboxOpenRead,
  useInboxOpenResult,
} from "./inbox-open-timing";
import { INBOX_THREAD_SEND } from "./inbox-row";
import { threadDocument, threadOwner } from "./list-row";
import { type InboxSelection, InboxSelectionContext } from "./pane-selection";
import { ThreadOn } from "./ThreadOn";

/** One message of a thread, whatever route it was read from. A flattened view model, so the two
 *  marks a corrected post carries are read into it rather than from the row. */
interface ThreadTurn {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  /** Which record the turn is, so its body is drawn as that record's own text: the comment or
   *  the issue message the route it was read from answered with. */
  readonly kind: "comment" | "message";
  /** The issue that record is on; null for a direct message. */
  readonly issue: string | null;
  /** The post's deletion, null for one nobody deleted. */
  readonly deleted: PostDeletion | null;
  /** When the post's author last replaced its body; null for one nobody edited. */
  readonly edited: string | null;
  /** The reading Go sent with `body`, which the turn draws rather than parsing the markdown
   *  again (`MarkdownBody`). */
  readonly tree?: DisplayTree;
  /** Drawn under the body: an Agent reply the session took as a turn of its live conversation
   *  says so there. */
  readonly note?: ReactNode;
}

/** The text a thread in a document is anchored to, which a card and the pane's fall-back show in
 *  place of the document itself. */
function ThreadQuote({ thread }: { thread: MyReplyRow }): ReactNode {
  if (thread.kind === "agent") return null;
  const quote = thread.anchor?.quote;
  if (quote === undefined || quote === "") return null;
  return (
    <blockquote
      className={`mt-2 border-l-2 pl-2 text-sm ${quoteAccentBorder} ${quoteBodyText}`}
      data-inbox-thread-quote=""
    >
      {/* The document's own words, as they are: the reading list's `anchor-quote`. */}
      {quote}
    </blockquote>
  );
}

function ThreadTurnView({
  first,
  threadOn,
  turn,
  unread,
}: {
  /** Whether this is the first unread message of the thread, which the pane opens scrolled to. */
  first?: boolean;
  /** What the thread is on, named in the head between the author and the time (`ThreadOn`). */
  threadOn: OpenAskOwner | null;
  turn: ThreadTurn;
  unread: boolean;
}): ReactNode {
  return (
    <div
      className={`rounded-lg p-2 text-sm ${surfaceMutedBg}`}
      data-inbox-thread-first-unread={first === true ? "" : undefined}
      data-inbox-thread-turn={turn.id}
      data-inbox-thread-unread={unread ? "" : undefined}
    >
      <p className={`mb-1 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurfaceMuted}`}>
        <span>
          <AgentName actor={turn.author} inline />
          <ThreadOn owner={threadOn} /> · <Timestamp at={turn.created_at} />
          <EditedMark at={turn.edited} deleted={turn.deleted} />
        </span>
        {unread ? (
          <span
            className={`rounded-full px-1.5 py-0.5 text-[10px] font-semibold uppercase ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            New
          </span>
        ) : null}
      </p>
      <div className={textPrimaryOnSurfaceMuted}>
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={turn.deleted}
          markdown={turn.body}
          source={textSourceOf(turn.kind, turn.id, turn.issue)}
          surface="inbox-thread-turn"
          tree={turn.tree}
          wholeText
        />
      </div>
      {turn.note}
    </div>
  );
}

/** What the reader does in the column that takes it over from the page (`holdTheOpeningTurn`). */
const READER_ACTS = ["pointerdown", "wheel", "touchstart", "keydown"] as const;

/**
 * Whether something before `turn` in `thread` still draws on its own, and so can move it: a body
 * still parsing or attaching its slices, or a picture still loading. What stands after the turn
 * cannot move it. A lazy picture out of the column's view is left out: the browser starts one only
 * near the view, so one it never reaches stays incomplete for good, and before the turn and out
 * of view it stands above the reader, where the browser's own scroll anchoring keeps the place.
 */
function drawsBefore(
  turn: HTMLElement,
  thread: HTMLElement,
  scroller: HTMLElement | null
): boolean {
  const before = (element: Element) =>
    (turn.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_PRECEDING) !== 0;
  for (const body of thread.querySelectorAll("[data-markdown-pending]")) {
    if (before(body)) return true;
  }
  const edge = scrollportTop(scroller);
  for (const picture of thread.querySelectorAll("img")) {
    if (picture.complete || !before(picture)) continue;
    if (picture.loading !== "lazy") return true;
    const { bottom, top } = picture.getBoundingClientRect();
    if (bottom > edge && top < edge + scrollportHeight(scroller)) return true;
  }
  return false;
}

/**
 * Holds `turn`, the turn a thread opened at, on the line of the column where its opening scroll
 * put it while what stands above it still draws: a long body attaching its slices, a picture
 * loading. The browser's own scroll anchoring cannot be left to it: where the column cannot
 * scroll the turn to its top, the words above the turn are in view, and the place it and the
 * body's own painter keep (`keepTheReadersPlace`) is those words, which the slices attached
 * after them do not move, so the turn would be pushed out of view. Each growth is answered
 * where it is seen - a `MutationObserver`'s microtask, a `ResizeObserver`'s callback, a picture's
 * load - before the browser paints it, through the recorded write (`moveTheBox`), so the other
 * keepers read it as the page's own. The hold ends once nothing before the turn still draws
 * (`drawsBefore`): a live edit after that keeps the reader's place as any growth above it does.
 * It ends sooner at the reader's first press, wheel, touch or key in the column, as the column's
 * placement ends (`pane-placement.ts`), and once they scroll: from then the column is theirs,
 * and an order they pick reorders the thread where it stands. Returns the dispose.
 */
function holdTheOpeningTurn(turn: HTMLElement): () => void {
  const around = turn.closest<HTMLElement>("[data-inbox-thread]") ?? turn;
  const scroller = whatScrolls(turn);
  const at = () => turn.getBoundingClientRect().top - scrollportTop(scroller);
  const top = at();
  let released = false;
  const check = () => {
    if (released || !turn.isConnected || theReaderIsScrolling()) return;
    moveTheBox(scroller, at() - top);
    if (!drawsBefore(turn, around, scroller)) release();
  };
  const mutations = new MutationObserver(check);
  mutations.observe(around, {
    attributeFilter: ["data-markdown-pending"],
    characterData: true,
    childList: true,
    subtree: true,
  });
  const sizes = new ResizeObserver(check);
  sizes.observe(around);
  const target: HTMLElement | Window = scroller ?? window;
  const release = () => {
    if (released) return;
    released = true;
    mutations.disconnect();
    sizes.disconnect();
    around.removeEventListener("load", check, true);
    around.removeEventListener("error", check, true);
    for (const type of READER_ACTS) target.removeEventListener(type, release, true);
    stopWatching();
  };
  around.addEventListener("load", check, true);
  around.addEventListener("error", check, true);
  for (const type of READER_ACTS) {
    target.addEventListener(type, release, { capture: true, passive: true });
  }
  const stopWatching = watchTheReadersScroll((scrolled) => {
    if (scrolled) release();
    else check();
  });
  // A body marks itself pending in a render after the commit that drew it, asked for in its own
  // layout effect, before this one: only once that render is in does the thread say whether it
  // still draws.
  queueMicrotask(check);
  return release;
}

/** A block of a thread whose height can still change: a body still formatting, and a diagram
 *  still to be drawn (`MERMAID_PENDING_ATTRIBUTE`). */
const UNSETTLED_BLOCKS = `[data-markdown-pending], [${MERMAID_PENDING_ATTRIBUTE}]`;

/** What a thread's opening waits on: a body still formatting, and a byline or a composer the agent
 *  registry has still to name (`INBOX_OPEN_NAMING_ATTRIBUTE`). A diagram is a live update, which
 *  it does not wait on. */
const OPENING_WAITS = `[data-markdown-pending], [${INBOX_OPEN_NAMING_ATTRIBUTE}]`;

/** A message of a thread, named by its id (`ThreadTurnView`). */
const TURN = "[data-inbox-thread-turn]";

/** The threads whose opening has begun under each Inbox selection. The opening holds back only
 *  what the reader has not seen, and what a thread showed is seen for its selection, not for the
 *  elements that drew it: a host that draws the selection's thread again opens nothing. */
const openings = new WeakMap<InboxSelection, Set<string>>();

/**
 * Holds back, while `thread` opens, what its opening draws after a block still to settle: laid
 * out, not painted (`visibility: hidden`) and marked (`INBOX_OPEN_HELD_ATTRIBUTE`), until that
 * block settles, fails or reaches its own bound. A block that settles shorter moves what follows
 * it up, and Chromium times only an element's first paint: one first painted below the view and
 * then moved into it is never timed in view. Held back, it is first painted where it stands once
 * the block has settled; the mark is for the open's end rule, which cannot see what is unpainted.
 *
 * The opening draws the messages its thread held as it began, `openingTurns`, its later batches
 * included; a message that lands after is a live update, whose turn holds nothing back and is
 * never held back. The opening lasts until nothing it waits on is left (`OPENING_WAITS`), until
 * the open's own bound (`PRESS_LIMIT_MS`) has passed since `selectedAt`, when the Inbox's selection
 * became the thread, since a worker that never loads starts no block's bound and a byline may never
 * be named, or until the reader scrolls what carries it, resizes the window, or presses or types in
 * its column: then what was held back is painted at once, so a reader never scrolls onto an empty
 * place, and nothing is held back after that. A diagram still to be drawn when the opening ends
 * holds nothing back.
 *
 * Only what was never painted is held back: what was drawn before a block came to stand unsettled
 * stays painted, and what is held back, or lies inside what is, stays so while any block before it
 * is unsettled. Nothing from `openedAt`, the turn the thread opened at, on is held back for a block
 * above that turn: the turn is held where its opening put it (`holdTheOpeningTurn`, or the
 * document's placement), so a block above it moves nothing from it on. `begun` is told at the
 * opening's first check, so a dispose before it, as React's second run of a new effect in
 * development makes, counts as no opening. Returns the dispose, which paints what was held back.
 */
function holdWhatFollowsTheUnsettled(
  thread: HTMLElement,
  openedAt: HTMLElement | null,
  openingTurns: ReadonlySet<string>,
  selectedAt: number,
  begun: () => void
): () => void {
  /** The check at which each element was put in, kept on the root of what went in whole. */
  const putIn = new WeakMap<Node, number>([[thread, 0]]);
  /** The check since which each unsettled block has stood unsettled. */
  let unsettledSince = new Map<Element, number>();
  /** What is held back now, none of it painted yet. */
  let held = new Set<HTMLElement>();
  let checks = 0;
  let released = false;
  const putInAt = (element: Element): number => {
    for (let at: Element | null = element; at !== null; at = at.parentElement) {
      const check = putIn.get(at);
      if (check !== undefined) return check;
    }
    return 0;
  };
  /** Whether `element` is held back, or lies inside what is. */
  const wasHeld = (element: Element): boolean => {
    for (let at: Element | null = element; at !== null && at !== thread; at = at.parentElement) {
      if (at instanceof HTMLElement && held.has(at)) return true;
    }
    return false;
  };
  /** Whether `element` lies in a message the opening did not draw: one that landed since it began,
   *  a live update. */
  const inLiveTurn = (element: Element): boolean => {
    const turn = element.closest(TURN);
    return turn !== null && !openingTurns.has(turn.getAttribute("data-inbox-thread-turn") ?? "");
  };
  /** Whether `element` stands from the turn the thread opened at on, and `block` above that turn. */
  const fromTheOpening = (block: Element, element: Element): boolean =>
    openedAt !== null &&
    (block.compareDocumentPosition(openedAt) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
    (element.contains(openedAt) ||
      (openedAt.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0);
  const show = (element: HTMLElement): void => {
    element.removeAttribute(INBOX_OPEN_HELD_ATTRIBUTE);
    element.style.removeProperty("visibility");
    if (element.getAttribute("style") === "") element.removeAttribute("style");
  };
  const check = (records: readonly MutationRecord[]): void => {
    if (released) return;
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (!putIn.has(node)) putIn.set(node, checks);
      }
    }
    if (!thread.matches(OPENING_WAITS) && thread.querySelector(OPENING_WAITS) === null) {
      release();
      return;
    }
    const since = new Map<Element, number>();
    const next = new Set<HTMLElement>();
    /** Holds back `element`, which follows `block`, unsettled since check `from`, where it may be:
     *  of a live message nothing, and of what holds one each part instead. */
    const holdBack = (element: Element, block: Element, from: number): void => {
      if (!(element instanceof HTMLElement) || inLiveTurn(element)) return;
      if (fromTheOpening(block, element)) return;
      if ([...element.querySelectorAll(TURN)].some(inLiveTurn)) {
        for (const part of element.children) holdBack(part, block, from);
        return;
      }
      if (wasHeld(element) || putInAt(element) >= from) next.add(element);
    };
    for (const block of thread.querySelectorAll(UNSETTLED_BLOCKS)) {
      if (inLiveTurn(block)) continue;
      const from = unsettledSince.get(block) ?? checks;
      since.set(block, from);
      for (let at: Element | null = block; at !== null && at !== thread; at = at.parentElement) {
        for (let after = at.nextElementSibling; after !== null; after = after.nextElementSibling) {
          holdBack(after, block, from);
        }
      }
    }
    for (const element of held) {
      if (!next.has(element)) show(element);
    }
    for (const element of next) {
      if (held.has(element)) continue;
      element.style.visibility = "hidden";
      element.setAttribute(INBOX_OPEN_HELD_ATTRIBUTE, "");
    }
    held = next;
    unsettledSince = since;
    checks += 1;
  };
  const mutations = new MutationObserver(check);
  const acts: HTMLElement | Window = whatScrolls(thread) ?? window;
  // A scroll's own event does not bubble, so it is heard on its way down; a box inside the thread
  // that scrolls sideways moves nothing of it.
  const scrolled = (event: Event): void => {
    const box = event.target instanceof HTMLElement ? event.target : null;
    if (box !== null && !box.contains(thread)) return;
    if (!thePageLeftItThere(box)) release();
  };
  const release = (): void => {
    if (released) return;
    released = true;
    mutations.disconnect();
    window.clearTimeout(limit);
    for (const type of READER_ACTS) acts.removeEventListener(type, release, true);
    window.removeEventListener("resize", release);
    window.removeEventListener("scroll", scrolled, true);
    for (const element of held) show(element);
    held = new Set();
  };
  const limit = window.setTimeout(
    release,
    Math.max(0, selectedAt + PRESS_LIMIT_MS - performance.now())
  );
  mutations.observe(thread, {
    attributeFilter: [
      "data-markdown-pending",
      MERMAID_PENDING_ATTRIBUTE,
      INBOX_OPEN_NAMING_ATTRIBUTE,
    ],
    childList: true,
    subtree: true,
  });
  for (const type of READER_ACTS) {
    acts.addEventListener(type, release, { capture: true, passive: true });
  }
  window.addEventListener("resize", release, { passive: true });
  window.addEventListener("scroll", scrolled, { capture: true, passive: true });
  // As in `holdTheOpeningTurn`: a body marks itself pending in the render after this commit.
  queueMicrotask(() => {
    if (!released) begun();
    check(mutations.takeRecords());
  });
  return release;
}

/**
 * The thread as it is drawn: the root, the replies in the reader's order with the oldest read
 * ones folded behind **Show N earlier replies**, and the composer at the end of that order, next
 * to the newest message. `threadLayout` is the only rule here; this draws what it answers.
 */
function ThreadTurns({
  composer,
  composerWaits = false,
  dataAt,
  markNewest,
  openAtFirstUnread,
  replies,
  root,
  threadId,
  threadOn,
  unread,
}: {
  composer: ReactNode;
  /** Whether the composer is still to come, once the agent registry settles for the thread's
   *  session: the thread, drawn anyway, then says so (`INBOX_OPEN_NAMING_ATTRIBUTE`), so a part
   *  of the result still to change is not taken as drawn. */
  composerWaits?: boolean;
  /** When the answer the turns come from was read, so a later answer is drawn whole at once
   *  (`useStagedReplies`). */
  dataAt: number;
  /** The read mark's watch, placed on the thread's newest message: once that message has been
   *  on screen long enough (`useDwell`), the thread is read. */
  markNewest: DwellRef;
  /** Whether the thread opens at its first unread message, which the reading pane's own thread
   *  body and its fall-backs do under **Oldest first**, and which a thread drawn inside a
   *  document the pane has placed and a card never do. A thread the column's document owner
   *  draws tells it where it opens (`DocumentThreadPlacementContext`), which scrolls it; any other
   *  scrolls it into view itself. */
  openAtFirstUnread: boolean;
  /** The thread's replies, oldest first. */
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  threadId: string;
  /** What the thread is on, which each message's head names: its issue or project document
   *  (`threadOwner`), or null for an Agent row's, which is on neither. */
  threadOn: OpenAskOwner | null;
  unread: ReadonlySet<string>;
}): ReactNode {
  const [order] = useThreadOrder();
  const [showEarlier, setShowEarlier] = useState(false);
  const firstUnread = useRef<HTMLDivElement>(null);
  const { composerFirst, folded, shown } = threadLayout({
    collapse: true,
    order,
    replies,
    unread,
  });
  // The thread opens where the reader left off: under Oldest first its first unread message is
  // at the top of the column, since everything above it has been read. Newest first already puts
  // the newest message first, so it opens where it stands. The order the thread opened in
  // decides this. An order picked while the thread is open reorders it where it stands and
  // scrolls nothing.
  const openedIn = useRef({ order, threadId });
  if (openedIn.current.threadId !== threadId) openedIn.current = { order, threadId };
  const openedOldestFirst = openedIn.current.order === "oldest";
  const openAt = openAtFirstUnread && openedOldestFirst ? threadId : undefined;
  const placement = use(DocumentThreadPlacementContext);
  // The document owner is told again each time the thread comes to stand alone, under either
  // order, since it opens a thread standing alone as the pane opens one, and lets the column go
  // after that. It is told the thread's own turn under its block too, where its block took it in
  // the commit that selects it, so it still opens there (`PaneDocument`). Told in the commit that
  // draws the turns, so the scroll that brings the first unread one into view comes before the
  // browser paints what it brings: what Chromium paints out of view, it times as painted out of
  // view, and times no more.
  useLayoutEffect(() => {
    if (placement !== undefined) {
      placement.opened(threadId, openedOldestFirst ? firstUnread.current : null);
      return;
    }
    if (openAt === undefined) return;
    const unreadFrom = firstUnread.current;
    if (unreadFrom === null) return;
    placeInView(unreadFrom, { block: "start" });
    return holdTheOpeningTurn(unreadFrom);
  }, [openAt, openAtFirstUnread, openedOldestFirst, placement, threadId]);
  const threadBox = useRef<HTMLDivElement>(null);
  const scoped = useInboxOpenElementTiming() !== undefined;
  const selection = use(InboxSelectionContext);
  /** How the thread stands where it is drawn: what its opening reads as it starts. */
  const opening = useRef({ atFirstUnread: false, replies, root, scoped, selection });
  opening.current = {
    atFirstUnread: placement === undefined ? openAt !== undefined : openedOldestFirst,
    replies,
    root,
    scoped,
    selection,
  };
  // Once each time a thread is first drawn, in that commit, so nothing it holds back is painted
  // first: a later render of the same thread opens nothing, and nor does a later draw of it under
  // the same selection.
  useLayoutEffect(() => {
    const drawn = threadBox.current;
    const stood = opening.current;
    if (drawn === null || !stood.scoped) return;
    const opened = stood.selection === undefined ? undefined : openings.get(stood.selection);
    if (opened?.has(threadId) === true) return;
    const turns = new Set(stood.replies.map((reply) => reply.id));
    if (stood.root !== undefined) turns.add(stood.root.id);
    return holdWhatFollowsTheUnsettled(
      drawn,
      stood.atFirstUnread ? firstUnread.current : null,
      turns,
      stood.selection?.at ?? performance.now(),
      () => {
        if (stood.selection === undefined) return;
        const threads = openings.get(stood.selection) ?? new Set<string>();
        openings.set(stood.selection, threads.add(threadId));
      }
    );
  }, [threadId]);
  /** The first message of the thread, in drawn order, that the reader has not read. */
  const firstUnreadId = [...(root === undefined ? [] : [root]), ...shown].find((turn) =>
    unread.has(turn.id)
  )?.id;
  // The thread's newest message, whatever order it is drawn in: the one the read mark watches.
  // Every message is drawn and an unread one is never folded away, so it is on the page once the
  // staging has drawn it.
  const newestId = (replies.at(-1) ?? root)?.id;
  const later = useRef<HTMLDivElement>(null);
  const { drawn, finish } = useStagedReplies(
    shown,
    openAt === undefined ? undefined : firstUnreadId,
    threadId,
    dataAt,
    later
  );
  const turnView = (turn: ThreadTurn): ReactNode => (
    <div key={turn.id} ref={turn.id === firstUnreadId ? firstUnread : undefined}>
      <div ref={turn.id === newestId ? markNewest : undefined}>
        <ThreadTurnView
          first={turn.id === firstUnreadId}
          threadOn={threadOn}
          turn={turn}
          unread={unread.has(turn.id)}
        />
      </div>
    </div>
  );
  // The fold and what it holds are one block, drawn furthest from the newest message: under the
  // root in Oldest first, at the foot of the thread in Newest first (`thread-layout.ts`).
  const fold = (
    <EarlierReplies
      count={folded.length}
      onToggle={() => {
        finish();
        setShowEarlier(!showEarlier);
      }}
      open={showEarlier}
      replies={(id) => (
        <div className="space-y-2" id={id}>
          {folded.map(turnView)}
        </div>
      )}
    />
  );
  return (
    <div
      className="mt-2 space-y-2"
      data-inbox-thread={threadId}
      ref={threadBox}
      {...{ [INBOX_OPEN_NAMING_ATTRIBUTE]: composerWaits ? "" : undefined }}
    >
      {root === undefined ? null : turnView(root)}
      {composerFirst ? composer : fold}
      {shown.length === 0 ? null : (
        <>
          <div className="space-y-2">{drawn.map(turnView)}</div>
          <LaterReplies count={shown.length - drawn.length} place={later} />
        </>
      )}
      {composerFirst ? fold : composer}
    </div>
  );
}

/** Where a thread's reads and its composer are addressed: the issue it sits on, or the project
 *  document it was written in. */
type ThreadOwner = Extract<ComposerOwner, { kind: "issue" } | { kind: "artifact" }>;

/** The name the thread's reply is sent under: one per thread, so a reply still out or refused is
 *  shown by whichever surface mounts the composer again (`held-sends.ts`), and by no box drawn for
 *  another thread - an Agent row's thread too, though its session has threads besides. The draft
 *  matrix's Inbox files seed a stopped reply under it. */
export function threadSendKey(threadId: string): readonly unknown[] {
  return [INBOX_THREAD_SEND, threadId];
}

/**
 * The read mark a Reply row's thread carries: the dwell rule the thread's own pages already use
 * (`useMarkThreadRead`, `features/shell/useDwell.ts`) over the row's own newest write. The
 * returned ref goes on the newest message. Reading a thread takes it out of no list - it stays in
 * the Inbox until it is dismissed - so the mark is all this does.
 */
function useThreadRead(thread: MyReplyThreadRow, owner: RepliesOwner | undefined): DwellRef {
  return useMarkThreadRead({
    // A row the reader has already read needs no mark, and reads no unread set to decide it.
    enabled: thread.unread,
    newestShownAt: thread.reply.created_at,
    owner,
    threadId: thread.thread_id,
  }).ref;
}

/** The replies an Agent thread marks when nothing has dwelled yet. */
const NO_REPLIES: readonly MessageWithTrees[] = [];

/** What an Agent thread reads of its session's list answer: the props that answer notifies it of.
 *  A query given `notifyOnChangeProps` tracks no reads of its own, so they are named here. */
const LIST_PROPS_READ: (keyof QueryObserverResult)[] = [
  "data",
  "dataUpdatedAt",
  "isError",
  "isPending",
  "isSuccess",
];

/**
 * An Agent row's read mark. Its replies are read by id (`useMarkShownRepliesRead`), never by
 * moving the session's own read mark, so a reply in the live conversation or in another thread
 * of the same session stays unread. The watch is the Reply rows' dwell rule, on the thread's
 * newest message, and it marks the unread replies the row names among the ones drawn - every
 * one of them at or before that newest message, since the body draws the thread whole.
 */
function useAgentThreadRead(
  thread: MyReplyAgentRow,
  replies: readonly MessageWithTrees[],
  onReadMark: () => void
): DwellRef {
  const writes = useWrites();
  const latest = useRef({ replies, onReadMark });
  latest.current = { replies, onReadMark };
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (
          outcome.kind !== "landed" ||
          outcome.write.target !== `read:agent:${thread.session.id}`
        ) {
          return;
        }
        const body = outcome.request?.body as UserAgentStateInput | undefined;
        const ids = body?.read_replies;
        if (
          Array.isArray(ids) &&
          ids.some((id) => latest.current.replies.some((reply) => reply.id === id))
        ) {
          latest.current.onReadMark();
        }
      }),
    [writes, thread.session.id]
  );
  const unreadIds = thread.unread_reply_ids;
  // Which set of unread replies has dwelled, as `useMarkThreadRead` keeps which reply has: a
  // reply that arrives while the thread is on screen is read only once it has dwelled too.
  const seen = `${thread.thread_id} ${unreadIds.join(" ")}`;
  const [read, setRead] = useState<string | undefined>(undefined);
  const ref = useDwell({
    enabled: thread.unread && unreadIds.length > 0,
    onDwell: () => setRead(seen),
    resetKey: seen,
  });
  useMarkShownRepliesRead(
    thread.session.id,
    read === seen ? replies.filter((reply) => unreadIds.includes(reply.id)) : NO_REPLIES
  );
  return ref;
}

/** A reply thread's quote target and read marks are the same for comments and issue messages.
 *  Each caller supplies its own composer because message replies can also target an agent. */
function QuotableReplyThread({
  composer,
  dataAt,
  markNewest,
  openAtFirstUnread,
  replies,
  root,
  sending,
  thread,
}: {
  composer: ReactNode;
  dataAt: number;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  sending: boolean;
  thread: MyReplyThreadRow;
}): ReactNode {
  return (
    <QuotableText
      onQuote={
        root === undefined || root.deleted !== null || sending
          ? undefined
          : (blocks) => quoteInto(threadSendKey(thread.thread_id), blocks)
      }
    >
      <ThreadTurns
        composer={composer}
        dataAt={dataAt}
        markNewest={markNewest}
        openAtFirstUnread={openAtFirstUnread}
        replies={replies}
        root={root}
        threadId={thread.thread_id}
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, [...(root === undefined ? [] : [root]), ...replies])}
      />
    </QuotableText>
  );
}

function CommentThreadBody({
  documentProject,
  openAtFirstUnread,
  owner: given,
  thread,
}: {
  /** The project of the document an unanchored root is in: its own read names the document's
   *  id, so its reply box and read mark need not wait for the document's read. */
  documentProject?: string;
  openAtFirstUnread: boolean;
  owner: ThreadOwner | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  // Quote reply on the thread's words goes into its box, while the thread takes a reply and none
  // is out (`threads/quote-reply.ts`).
  const { sending } = useSending(threadSendKey(thread.thread_id));
  // Control: the owner's whole comment list, read and filtered to this thread as `main` does.
  const listOwner = given;
  const focusedKey = inboxCommentQuery(thread.thread_id).queryKey;
  const controlKey =
    listOwner === undefined
      ? focusedKey
      : [...commentListKey(listOwner), "owner-wide-control", thread.thread_id];
  const timing = useInboxOpenRead(
    controlKey,
    listOwner === undefined
      ? DISPATCH_TIMING_GET_ROUTES.comment
      : listOwner.kind === "issue"
        ? DISPATCH_TIMING_GET_ROUTES.issueComments
        : DISPATCH_TIMING_GET_ROUTES.artifactComments
  );
  type Focused = Awaited<ReturnType<typeof api.getComment>>;
  const comments = useQuery({
    queryKey: controlKey,
    queryFn: (): Promise<Focused> =>
      listOwner === undefined
        ? timing.read((press) => api.getComment(thread.thread_id, press))
        : timing
            .read((press) =>
              listOwner.kind === "issue"
                ? api.listComments(listOwner.issueKey, undefined, press)
                : api.listArtifactComments(listOwner.artifactId, press)
            )
            .then((list) => {
              const byId = new Map(list.map((comment) => [comment.id, comment]));
              const root = byId.get(thread.thread_id);
              if (root === undefined) throw new Error("the thread's root is not in its owner list");
              const replies = list
                .filter((c) => c.id !== root.id && rootOf(byId, c).id === root.id)
                .sort(
                  (left, right) =>
                    compareTimestamps(left.created_at, right.created_at) ||
                    left.id.localeCompare(right.id)
                );
              return { comment: root, replies } as unknown as Focused;
            }),
  });
  const rootArtifact = comments.data?.comment.artifact_id ?? null;
  const owner: ThreadOwner | undefined =
    given ??
    (documentProject === undefined || rootArtifact === null
      ? undefined
      : { artifactId: rootArtifact, kind: "artifact", project: documentProject });
  const markNewest = useThreadRead(
    thread,
    owner === undefined
      ? undefined
      : owner.kind === "issue"
        ? { issue: owner.issueKey }
        : { artifact: owner.artifactId }
  );
  const issueKey = owner?.kind === "issue" ? owner.issueKey : undefined;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  useInboxOpenResult(timing.open, comments.data, thread.thread_id);
  // A document owner waits on this thread's content before it builds its document, but for a read
  // still out past the open's target, which has nothing drawn for the build to delay; a read given
  // up is content it will never have.
  const placement = use(DocumentThreadPlacementContext);
  const gaveUp = comments.isError;
  const out = comments.isPending;
  useEffect(() => {
    if (gaveUp) placement?.failed(thread.thread_id);
  }, [gaveUp, placement, thread.thread_id]);
  useEffect(
    () => (out ? placement?.reading(thread.thread_id) : undefined),
    [out, placement, thread.thread_id]
  );
  if (comments.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (comments.isError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  const root = comments.data.comment;
  const replies = (comments.data.replies ?? []).map(commentTurn);
  const rootTurn = commentTurn(root);
  return (
    <QuotableReplyThread
      composer={
        postDeletion(root) !== null ? (
          // A root its author deleted takes no reply (`409 POST_DELETED`), so the thread draws no
          // box under it, as the margin's card draws no reply composer there: a reply the reader
          // kept for it is drawn itself, with Discard my draft (`KeptReplyToDeleted`).
          <KeptReplyToDeleted
            actor={root.author}
            mutationKey={threadSendKey(thread.thread_id)}
            parentKind="comment"
          />
        ) : owner === undefined ? null : (
          // Keyed by the thread its send is named for (`threadSendKey`): the column draws this
          // body for one thread after another, and the composer holds the uploads made in it -
          // an upload's refusal and its Retry with them - so the next thread is drawn with a
          // composer of its own, never under this one's refusal. What the reader typed and did
          // not send waits under the same name (`standing`), for the box drawn when the column
          // comes back to this thread. The key names the composer too: the thread's root is
          // drawn beside it under the thread's id, and siblings are told apart by their keys.
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            kind="comment"
            key={`composer:${thread.thread_id}`}
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={owner}
            replyParent={root}
            replyTo={{ actor: root.author, excerpt: "", id: root.id, parentKind: "comment" }}
            standing
          />
        )
      }
      dataAt={comments.dataUpdatedAt}
      markNewest={markNewest}
      openAtFirstUnread={openAtFirstUnread}
      replies={replies}
      root={rootTurn}
      sending={sending}
      thread={thread}
    />
  );
}

function commentTurn(comment: CommentWithTrees): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: postDeletion(comment),
    edited: comment.edited_at,
    id: comment.id,
    issue: comment.issue_key,
    kind: "comment",
    tree: comment.body_tree,
  };
}

function messageTurn(message: MessageWithTrees, note?: ReactNode): ThreadTurn {
  return {
    author: message.author,
    body: message.body,
    created_at: message.created_at,
    deleted: postDeletion(message),
    edited: message.edited_at,
    id: message.id,
    issue: message.issue_key,
    kind: "message",
    tree: message.body_tree,
    ...(note === undefined ? {} : { note }),
  };
}

/** An issue message conversation: the root message the row names and every reply under it, as the
 *  issue's Conversation reads them. */
function MessageThreadBody({
  issueKey,
  openAtFirstUnread,
  thread,
}: {
  issueKey: string;
  openAtFirstUnread: boolean;
  thread: MyReplyThreadRow;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  const markNewest = useThreadRead(thread, { issue: issueKey });
  const issue = useQuery(issueQuery(issueKey));
  const options = inboxMessageQuery(issueKey, thread.thread_id);
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.issueMessage);
  const messages = useQuery(inboxMessageQuery(issueKey, thread.thread_id, timing.read));
  useInboxOpenResult(timing.open, messages.data, thread.thread_id);
  if (messages.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (messages.isError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  const read = messages.data;
  const root = read.message;
  const rootTurn = messageTurn(root);
  const replies = (read.replies ?? []).map((message) => messageTurn(message));
  // A reply into a targeted thread is delivered as the thread's newest attempt was, which is how
  // the issue's Conversation addresses one.
  const last = newestAttempt([read.message, ...(read.replies ?? [])]);
  const target = root.target;
  return (
    <QuotableReplyThread
      composer={
        postDeletion(root) !== null ? (
          // A deleted root takes no reply, as a comment thread's does (`CommentThreadBody`).
          <KeptReplyToDeleted
            actor={root.author}
            mutationKey={threadSendKey(thread.thread_id)}
            parentKind="message"
          />
        ) : (
          // Keyed by the thread, as a comment thread's composer is (`CommentThreadBody`).
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            key={`composer:${thread.thread_id}`}
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={{ issueKey, kind: "issue" }}
            replyParent={root}
            replyTo={{
              actor: root.author,
              excerpt: "",
              id: root.id,
              parentKind: "message",
              ...(target === null
                ? {}
                : {
                    thread: { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target },
                  }),
            }}
            standing
          />
        )
      }
      dataAt={messages.dataUpdatedAt}
      markNewest={markNewest}
      openAtFirstUnread={openAtFirstUnread}
      replies={replies}
      root={rootTurn}
      sending={sending}
      thread={thread}
    />
  );
}

/** The thread of an ask: the ask's own card, which draws the question, its answer and its
 *  exchange, and answers or replies in place. The card draws the thread whole, so the mark
 *  watches the card itself rather than one message inside it: the newest write is in it, and
 *  the dwell rule reads a card taller than the screen as the screen filling with it. The card
 *  marks nothing itself, so which of the replies are unread is this row's own answer, passed
 *  down: without it the card would fold by count alone and hide replies this mark then reads. */
function AskThreadBody({
  artifactId,
  thread,
}: {
  artifactId: string | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  const issueKey = thread.issue?.key;
  const markNewest = useThreadRead(
    thread,
    issueKey !== undefined
      ? { issue: issueKey }
      : artifactId === undefined
        ? undefined
        : { artifact: artifactId }
  );
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  useInboxOpenResult(
    open,
    read.isSuccess && read.data.ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id
  );
  if (read.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (read.isError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  return (
    <div className="mt-2" data-inbox-thread={thread.thread_id} ref={markNewest}>
      {/* Keyed by the ask: the column draws this body for one ask's thread after another, and
          the card holds the writes it made - an upload, an unfollow, an unsubscribe - each with
          its refusal and its Retry, so the next ask is drawn with a card of its own, never under
          this one's refusal. Its answer, question back, reply, decline and hand-on are the
          Inbox's, by ask, so the card drawn for an ask shows that ask's own. */}
      <AskCard
        ask={read.data.ask}
        initialThread={read.data}
        key={read.data.ask.id}
        owner={threadDocument(thread)}
        thread="inline"
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, read.data.replies ?? [])}
        variant="full"
      />
    </div>
  );
}

/** What the live view says of a session its list no longer holds. */
const ENDED_SESSION_LINE = "Not in the live session list — it may have ended.";

/** Links the live view for a message the session accepted or a stop withdrew. */
function LiveTurnNote({
  sessionId,
  withdrawn,
}: {
  sessionId: string;
  withdrawn: boolean;
}): ReactNode {
  return (
    <p className={`mt-1 flex flex-wrap items-center gap-x-1 text-xs ${textMutedOnSurfaceMuted}`}>
      {withdrawn ? (
        <span data-testid="agent-reply-withdrawn">A stop withdrew this message before it ran.</span>
      ) : (
        <span data-testid="agent-reply-accepted">Taken as a turn of the live conversation.</span>
      )}
      <WorkspaceLink
        className={`${linkText} ${linkHoverText}`}
        to={buildAgentLivePath({ left: sessionId, right: null })}
      >
        Live view
      </WorkspaceLink>
    </p>
  );
}

/**
 * What an Agent thread draws of the answer its body chose: the turns, the composer, and the line of
 * a session the live list no longer holds. Drawn again only when a prop changes: a list answer that
 * still leaves the root out changes none, and drawing the turns and the composer again for it would
 * put the render of the next answer, which does change them, behind that work.
 */
const AgentThreadView = memo(function AgentThreadView({
  dataAt,
  live,
  markNewest,
  openAtFirstUnread,
  read: answered,
  thread,
}: {
  dataAt: number;
  live: AgentList<AgentRow>;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  read: MessageRead | undefined;
  thread: MyReplyAgentRow;
}): ReactNode {
  const read = useE2EDrawnValue(answered);
  const sessionId = thread.session.id;
  const agent = registeredAgent(live.agents, sessionId);
  // The composer is drawn once the registry knows the session. Inside an Inbox result the thread
  // says the composer is still to come while the registry has not settled for it.
  const scoped = useInboxOpenElementTiming() !== undefined;
  const names = useMemo(() => ({ sessions: [sessionId] }), [sessionId]);
  const { settled } = useRegistrySettled(names, scoped);
  const composerWaits = scoped && !settled && agent === undefined;
  const sendKey = threadSendKey(thread.thread_id);
  const hold = useSending(sendKey);
  const newest = read === undefined ? undefined : ((read.replies ?? []).at(-1) ?? read.message);
  const turn = (message: MessageWithTrees): ThreadTurn => {
    const withdrawn = withdrawnFromSession(message.deliveries, sessionId);
    const accepted = message.deliveries?.some((attempt) => attempt.accepted_as === "user_turn");
    return messageTurn(
      message,
      withdrawn || accepted ? (
        <LiveTurnNote sessionId={sessionId} withdrawn={withdrawn} />
      ) : undefined
    );
  };
  const turns = read === undefined ? [] : [read.message, ...(read.replies ?? [])].map(turn);
  // The warning of a session whose capabilities hold no delivery mode; undefined for one that
  // takes a mode.
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  return (
    <>
      <QuotableText
        onQuote={
          agent === undefined ||
          read === undefined ||
          newest === undefined ||
          noDelivery !== undefined ||
          hold.sending
            ? undefined
            : (blocks) => {
                if (hold.sendingNow()) return;
                quoteInto(sendKey, blocks);
              }
        }
      >
        <ThreadTurns
          composer={
            agent === undefined || read === undefined || newest === undefined ? null : (
              <div data-inbox-agent-composer="">
                {noDelivery !== undefined ? (
                  <>
                    <p className={`mt-2 text-xs ${textMutedOnCanvas}`}>Takes no messages</p>
                    <p
                      className={`mt-1 text-sm ${dangerText}`}
                      data-testid="agent-takes-no-messages"
                    >
                      {noDelivery}
                    </p>
                  </>
                ) : null}
                {/* Keyed by the thread, as a comment thread's composer is (`CommentThreadBody`), and
                  its send named by it (`threadSendKey`): the draft, its uploads and its reply out
                  or refused are this thread's, and the session's other sends it shows are the
                  ones answering this thread. */}
                <AgentMessageComposer
                  agent={agent}
                  hold={hold}
                  key={`composer:${thread.thread_id}`}
                  onCancelReply={noReturn}
                  onClose={noReturn}
                  replyParent={newest}
                  replyTo={agentReplyTo(agent, read, newest)}
                  sendKey={sendKey}
                  standing
                  thread={new Set(turns.map((shown) => shown.id))}
                />
              </div>
            )
          }
          composerWaits={composerWaits}
          dataAt={dataAt}
          markNewest={markNewest}
          openAtFirstUnread={openAtFirstUnread}
          replies={turns.slice(1)}
          root={turns[0]}
          threadId={thread.thread_id}
          threadOn={null}
          unread={unreadWrites(thread, turns)}
        />
      </QuotableText>
      {/* A session the live list no longer holds takes no message at all, so the thread shows
          what the live view shows and offers no composer, as the Agents page's "Replied, no
          longer connected" rows do. A build from before the states read answers it as a route it
          does not serve, which says nothing of the session: the pane says the release is under
          way instead. */}
      {agent !== undefined || live.isPending ? null : live.error ===
        NO_ROUTE_ROLLING_RELEASE_MESSAGE ? (
        <p className={`mt-2 text-xs ${textMutedOnCanvas}`} role="status">
          {NO_ROUTE_ROLLING_RELEASE_MESSAGE}
        </p>
      ) : (
        <p className={`mt-2 text-xs ${textMutedOnCanvas}`} data-testid="agent-session-ended">
          {ENDED_SESSION_LINE}
        </p>
      )}
    </>
  );
});

/**
 * A one-off message the reader sent an agent session, with every message under it: the reader's
 * own follow-ups included, and a reply the session took as a turn of its live conversation saying
 * so. The composer replies under the thread's newest message, in the mode the Agents page uses for
 * a reply in that thread (`exchangeDelivery`), so a reply sent here behaves as one sent there.
 */
function AgentThreadBody({
  openAtFirstUnread,
  thread,
}: {
  openAtFirstUnread: boolean;
  thread: MyReplyAgentRow;
}): ReactNode {
  const sessionId = thread.session.id;
  const client = useQueryClient();
  const options = inboxAgentQuery(sessionId);
  const focusedOptions = agentConversationQuery(sessionId, thread.thread_id);
  const listOrder = agentMessageReadOrder(client, options.queryKey).answered;
  const focusedOrder = agentMessageReadOrder(client, focusedOptions.queryKey);
  // While the thread draws the conversation by its root, a list answer that still leaves the root
  // out, read before the read by root began, changes nothing drawn: the thread stays drawn by its
  // root (`byRoot`) from the same answer (`since`), and no read by root is owed. Such an answer
  // renders nothing, so the read by root's answer landing just after it is not drawn behind that
  // render and the reads its commit would start. After the loading line or an error line, the
  // list's answer changes what is drawn, so it renders.
  const rootId = thread.thread_id;
  const drewByRoot = useRef(false);
  const listDrawsNothing = useCallback(() => {
    const listKey = inboxAgentQuery(sessionId).queryKey;
    const list = client.getQueryState<readonly MessageRead[]>(listKey);
    return (
      drewByRoot.current &&
      list?.status === "success" &&
      list.data?.some((candidate) => candidate.message.id === rootId) === false &&
      agentMessageReadOrder(client, agentConversationQuery(sessionId, rootId).queryKey).started >
        agentMessageReadOrder(client, listKey).started
    );
  }, [client, rootId, sessionId]);
  const subscribe = useCallback(
    (onChange: () => void) =>
      client.getQueryCache().subscribe((event) => {
        if (event.type !== "updated") return;
        const key = event.query.queryKey;
        if (key[0] !== "agents" || key[1] !== sessionId || key[2] !== "messages") return;
        const action = event.action;
        if (action.type === "success" && key.length === 3 && listDrawsNothing()) return;
        if (action.type === "error" || (action.type === "success" && action.manual !== true)) {
          onChange();
        }
      }),
    [client, listDrawsNothing, sessionId]
  );
  useSyncExternalStore(subscribe, () =>
    Math.max(
      agentMessageReadOrder(client, options.queryKey).answered,
      agentMessageReadOrder(client, focusedOptions.queryKey).answered,
      agentMessageReadOrder(client, focusedOptions.queryKey).refused
    )
  );
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const messages = useQuery({
    ...inboxAgentQuery(sessionId, timing.read),
    notifyOnChangeProps: () => (listDrawsNothing() ? [] : LIST_PROPS_READ),
  });
  const live = useAgentStates({ sessions: [sessionId] });
  const listed = messages.data?.find((candidate) => candidate.message.id === thread.thread_id);
  // The list is a window of the newest fifty conversations and the unread ones, so marking this
  // conversation's replies read can leave its root out. That says nothing of the conversation,
  // which is then read by its root.
  const evicted = messages.isSuccess && listed === undefined;
  // The root can re-enter the window in an earlier-started request's late answer.
  const byRoot = evicted || Math.max(focusedOrder.answered, focusedOrder.refused) > listOrder;
  const [readMark, setReadMark] = useState({ root: thread.thread_id, landed: false });
  if (readMark.root !== thread.thread_id) {
    setReadMark({ root: thread.thread_id, landed: false });
  }
  const marked = readMark.root === thread.thread_id && readMark.landed;
  const focused = useQuery({
    ...focusedOptions,
    enabled: byRoot || marked,
    // The marked query joins the next refresh without a cold fetch shifting its throttle phase.
    // An earlier eviction's answer still needs a fresh read when the list drops the root again.
    staleTime: byRoot ? 0 : Number.POSITIVE_INFINITY,
  });
  useEffect(() => {
    if (marked && evicted && focusedOrder.started <= listOrder) {
      void focused.refetch({ cancelRefetch: false });
    }
  }, [marked, evicted, focusedOrder.started, listOrder, focused.refetch]);
  // The last list answer that held the conversation stays drawn while the read by root is out.
  // Keep its identity too: the open can still be waiting for that answer's native paint.
  const held = useRef<
    | {
        readonly order: number;
        readonly at: number;
        readonly data: readonly MessageRead[];
        readonly read: MessageRead;
      }
    | undefined
  >(undefined);
  useEffect(() => {
    if (!byRoot && listed !== undefined && messages.data !== undefined) {
      held.current = {
        order: listOrder,
        at: messages.dataUpdatedAt,
        data: messages.data,
        read: listed,
      };
    }
  }, [byRoot, listed, messages.data, messages.dataUpdatedAt, listOrder]);
  const last = held.current?.read.message.id === thread.thread_id ? held.current : undefined;
  const since = listed === undefined ? (last?.order ?? 0) : listOrder;
  const answered = byRoot && focused.isSuccess && focusedOrder.answered > since;
  const refused = byRoot && focused.isError && focusedOrder.refused > since;
  const drawn = byRoot
    ? answered
      ? focused.data
      : refused
        ? undefined
        : last?.data
    : messages.data;
  const drawnAt = byRoot
    ? answered
      ? focused.dataUpdatedAt
      : (last?.at ?? 0)
    : messages.dataUpdatedAt;
  // Read before the loading branches, because the mark below is a hook: the thread's own
  // conversation in the answer that draws it, which is undefined until that read lands.
  const read: MessageRead | undefined =
    byRoot && !answered
      ? last?.read
      : drawn?.find((candidate) => candidate.message.id === thread.thread_id);
  useInboxOpenResult(
    timing.open,
    messages.isSuccess && read !== undefined ? drawn : undefined,
    thread.thread_id
  );
  const markNewest = useAgentThreadRead(thread, read?.replies ?? NO_REPLIES, () => {
    if (!byRoot && listed !== undefined) {
      client.setQueryData(focusedOptions.queryKey, [listed]);
    }
    setReadMark({ root: thread.thread_id, landed: true });
  });
  const drawsByRoot =
    byRoot &&
    !messages.isPending &&
    !messages.isError &&
    !refused &&
    (answered || read !== undefined);
  useLayoutEffect(() => {
    drewByRoot.current = drawsByRoot;
  });
  if (messages.isPending || (byRoot && !answered && !refused && read === undefined)) {
    return <LoadingSkeleton label="Opening the conversation" />;
  }
  if (refused && isNotOfferedYet(focused.error)) {
    // A build from before `root` answered its window without this conversation: say the release
    // is under way, since a read again reaches the newer build once the roll ends.
    return (
      <p className={`mt-2 text-sm ${dangerText}`} role="status">
        {NO_ROUTE_ROLLING_RELEASE_MESSAGE}
      </p>
    );
  }
  if (messages.isError || refused) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this conversation.</p>;
  }
  return (
    <AgentThreadView
      dataAt={drawnAt}
      live={live}
      markNewest={markNewest}
      openAtFirstUnread={openAtFirstUnread}
      read={read}
      thread={thread}
    />
  );
}

/** The composer has nothing to close here: the thread's reply box is the thread's, not a reply
 *  the reader opened and can leave. */
function noReturn(): void {}

export interface ThreadBodyProps {
  /** Whether the thread scrolls its first unread message into view when it opens: the reading
   *  pane's own thread body and its fall-backs under **Oldest first**, never a thread drawn
   *  inside a document the pane has placed, and never a card. */
  openAtFirstUnread?: boolean;
  /** Whether the text the thread is anchored to is drawn above it, which a card and the pane's
   *  fall-back do in place of the document. */
  quote?: boolean;
  thread: MyReplyRow;
}

/** The reads a thread's own body draws from. It reports them on screen, so a refresh asks them
 *  before the issue's and the Inbox list's (`refreshQueries`): an Inbox list answer that lands
 *  first renders every row in one pass, which the thread's new words would wait behind. An ask's
 *  card reports its own read. */
function ownReads(row: MyReplyThreadRow | MyReplyAgentRow): readonly QueryKey[] {
  if (row.kind === "agent") {
    return [
      inboxAgentQuery(row.session.id).queryKey,
      agentConversationQuery(row.session.id, row.thread_id).queryKey,
    ];
  }
  if (row.kind === "ask") return [];
  if (row.kind === "message") {
    return row.issue === undefined
      ? []
      : [inboxMessageQuery(row.issue.key, row.thread_id).queryKey];
  }
  return [inboxCommentQuery(row.thread_id).queryKey];
}

/** A Reply or an Agent row's thread, whichever shape it is. */
export function ThreadBody({
  openAtFirstUnread = false,
  quote = false,
  thread,
}: ThreadBodyProps): ReactNode {
  // The route answers both kinds of row under one schema, so the row is read as the shape its
  // own kind names first. An Agent row is on no issue and in no document, so it has neither of
  // these; its own body needs neither.
  const row = inboxThreadRow(thread);
  const [, ownReadsRef] = useQueriesOnScreen(ownReads(row));
  const document = row.kind === "agent" ? undefined : row.document;
  const anchor = row.kind === "agent" ? undefined : row.anchor;
  // An anchored root carries the document id its composer needs; an unanchored one finds it
  // through the document's own project/slug read, shared with its page.
  const artifact = useProjectArtifact(
    document === undefined || anchor !== undefined
      ? undefined
      : { kind: "document", project: document.project, slug: document.slug }
  );
  const artifactId = anchor?.artifact_id ?? artifact.data?.id;
  const body = (): ReactNode => {
    if (row.kind === "agent") {
      return <AgentThreadBody openAtFirstUnread={openAtFirstUnread} thread={row} />;
    }
    if (row.kind === "ask") {
      return <AskThreadBody artifactId={artifactId} thread={row} />;
    }
    const issueKey = row.issue?.key;
    if (row.kind === "message") {
      return issueKey === undefined ? null : (
        <MessageThreadBody issueKey={issueKey} openAtFirstUnread={openAtFirstUnread} thread={row} />
      );
    }
    if (issueKey !== undefined) {
      return (
        <CommentThreadBody
          openAtFirstUnread={openAtFirstUnread}
          owner={{ issueKey, kind: "issue" }}
          thread={row}
        />
      );
    }
    if (document === undefined || (artifactId === undefined && artifact.isError)) return null;
    return (
      <CommentThreadBody
        documentProject={document.project}
        openAtFirstUnread={openAtFirstUnread}
        owner={
          artifactId === undefined
            ? undefined
            : { artifactId, kind: "artifact", project: document.project }
        }
        thread={row}
      />
    );
  };
  return (
    <div
      ref={ownReadsRef}
      className={`border-t pt-2 ${borderDefault}`}
      data-inbox-thread-body={thread.kind}
      data-testid={`inbox-thread-${thread.kind}`}
    >
      {quote ? <ThreadQuote thread={thread} /> : null}
      {body()}
    </div>
  );
}
