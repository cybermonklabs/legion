import { awaitsDecision, INBOX_DISMISSED_PAGE } from "@legion/contracts/dispatch-api-constants";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { useQuery } from "@tanstack/react-query";
import {
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { Link, useLocation, useNavigate } from "react-router-dom";

import { inboxQuery, whoAmIQuery } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { LabelPill, pillClassName } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { capSearchQuery } from "../../lib/query-param";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  inputClasses,
  linkHoverText,
  linkText,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { searchWords } from "../agents/agent-search";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import { CredentialRequestsSection } from "../credentials/CredentialRequestsSection";
import { type CredentialRequests, useCredentialRequests } from "../credentials/pending";
import { AgentName, useAgentText } from "../refs/AgentName";
import { COPY_REF_SELECTOR, CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import {
  ANSWERS_PATH,
  buildInboxPath,
  INBOX_FILTER_FIELDS,
  type InboxRoute,
} from "../refs/page-routes";
import { type InboxShow, parseInboxSearch } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import {
  type KeymapScope,
  type ShortcutEffect,
  takesTypedText,
  useKeymap,
  useKeymapScope,
} from "../shell/keymap";
import { closestMatching, focusedMatching, roveFocus } from "../shell/roving";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_TIGHT_HEAD_QUERY,
  useMediaQuery,
} from "../shell/useDialog";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { useThreadOrder } from "../threads/thread-order";
import { AskCard } from "./AskCard";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { formatAskAge } from "./ask-age";
import { inAskCardHead, outsideAskCard } from "./ask-card";
import { askOrdinals } from "./ask-name";
import { waitingOnHuman } from "./BlockedOnYou";
import { BlockedOnYou } from "./BlockedOnYouLink";
import { BulkBar } from "./BulkBar";
import { DismissControl, RowDismissContext } from "./DismissControl";
import { inboxEntryState } from "./entry-state";
import { ALL_GROUP_KEY, group, inFieldFilter, LATER_GROUP_KEY, sortRows } from "./grouping";
import { AskHandOnLiveContext } from "./hand-on-live";
import { InboxBar, type InboxFilters, InboxFilterTokens, type InboxPopover } from "./InboxBar";
import { GROUP_PAGE, groupItems } from "./InboxGroups";
import { type InboxRowProps, InboxRowShell, type ShortRowProps } from "./InboxRowShell";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";
import { matchesInboxSearch } from "./inbox-search";
import {
  type InboxListRow,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowType,
  rowUrgency,
  threadReferenceRoute,
} from "./list-row";
import { AskMarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { useMarkAllRead } from "./mark-all";
import { useMotionHold } from "./motion-hold";
import { columnTemplate, PaneDivider, useListWidth } from "./PaneDivider";
import { PhoneInboxBar } from "./PhoneInboxBar";
import { type PhoneMore, PhoneReadingView } from "./PhoneReadingView";
import { PhoneAskRow, PhoneThreadRow } from "./PhoneRows";
import { type PlacedRow, usePaneSelection } from "./pane-selection";
import { useFoldedGroups } from "./preferences";
import { ReadingPane } from "./ReadingPane";
import { openPagePath } from "./ReadingPaneHead";
import { InboxGroupedByContext, RowKindIcon, RowPriorityTag, RowUrgencyMark } from "./RowMarks";
import {
  PANE_SCROLLER_SELECTOR,
  type ReadingViewTarget,
  SNOOZE_SELECTOR,
  useReadingViewLanding,
} from "./reading-view-landing";
import {
  type InboxSection,
  inAssigneeFilter,
  isOwnList,
  sectionOf,
  sectionTitles,
} from "./sections";
import { isSnoozed } from "./snooze";
import { ThreadRowCard } from "./ThreadRowCard";
import { ThreadTitle } from "./ThreadTitle";
import { useControlName } from "./useControlName";
import { useInboxCount } from "./useInboxCount";
import { dismissRow, type InboxDismissRow } from "./useInboxDismiss";
import { useInboxSelection } from "./useInboxSelection";
import { useInboxThreadRows } from "./useInboxThreadRows";

/** When an agent replied last on a row that still needs the viewer, that reply is surfaced so
 *  the viewer knows to look before answering. Whose turn it is ("Waiting on you" / "Waiting on
 *  <agent>") is the card's own status line. The chip is a label pill's colours in a shape that
 *  may be narrower than its words: it takes at most two fifths of the card head's first line,
 *  so the issue's key and title keep the rest, and a long agent name ends in an ellipsis
 *  inside it, the whole of it in the title. */
function InboxRowChip({ ask }: { ask: InboxRow }): ReactNode {
  const agentText = useAgentText();
  if (ask.waiting_on === "human" && ask.last_reply?.author.kind === "session") {
    return (
      <span className={`${pillClassName("label")} min-w-0 max-w-[40%]`} data-inbox-reply-chip="">
        <TruncatedText title={`${agentText.label(ask.last_reply.author)} replied`}>
          <AgentName
            actor={ask.last_reply.author}
            inline
            unnamedAs={ASK_CARD_WORDS.unnamed_agent}
          />{" "}
          replied
        </TruncatedText>
      </span>
    );
  }
  return null;
}

/** The bulk bar's snooze picker: `h` hands it focus and Escape takes it back to the list. */
const BULK_PICKER_SELECTOR = "[data-inbox-bulk-snooze]";

/** The row that holds keyboard focus itself — not one merely containing a focused control. */
function focusedRow(): HTMLElement | null {
  return focusedMatching(ROW_SELECTOR);
}

function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

/**
 * The frame both short rows draw in beside the reading column: R6's "title line, then a line of
 * marks", in three named groups in this order:
 *
 * - Line one, **Title**: the mark checkbox, the kind's icon, what the row is about, and the time
 *   it was last written in. It is one group that never wraps: at any width the title is the one
 *   element that shortens, ending in an ellipsis with its whole text as the title.
 * - Line two, **Marks**: the priority tag, an ask's urgency, and the row's owner, which
 *   truncates; then **Actions**, the row's own controls (a thread's Copy reference and
 *   Dismiss), at the right edge.
 *
 * Every mark and every control is `shrink-0`, so the title and the owner are what shorten and
 * neither the marks, the key nor a control is ever cut. A second line too narrow for Marks at
 * their smallest and the Actions beside them gives way a whole group at a time: the Actions move
 * to a line of their own.
 */
function ShortRowFrame({
  actions,
  age,
  check,
  group: groupKey,
  onRelease,
  onSelect,
  owner,
  row,
  section,
  selected,
  title,
}: ShortRowProps & {
  /** The row's own controls, drawn at the right of line two; undefined for a row with none. */
  actions?: ReactNode;
  /** When the row was last written in, as its own kind reads a time. */
  age: ReactNode;
  /** The mark checkbox, or the space a row that takes no mark leaves where it would be. */
  check: ReactNode;
  group: string;
  onRelease: (() => void) | undefined;
  /** The row's owner, the end of line two's Marks group. */
  owner: ReactNode;
  row: InboxListRow;
  section: InboxSection;
  /** What line one names: the row's subject. */
  title: ReactNode;
}): ReactNode {
  const groupedBy = useContext(InboxGroupedByContext);
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <div className="flex flex-col gap-0.5 py-1">
        <div className="flex items-center gap-2">
          {check}
          <RowKindIcon type={rowType(row)} />
          {title}
          <time
            className={`shrink-0 text-xs ${textMutedOnSurfaceMuted}`}
            dateTime={rowLastActivityAt(row)}
          >
            {age}
          </time>
        </div>
        {/* The priority, the urgency and the issue stand on the same columns in every row (the
            design's Part 2, 10.1 row 2; step 9's review, fix 16): each mark keeps its column's
            width whether or not the row wears it, so the owner starts at one x down the list.
            The priority's column is as wide as "P0", its widest entry - an inherited priority
            says where it comes from in its name alone - and the urgency's as wide as
            "Blocking". A list grouped by priority draws no priority tag at all
            (`RowPriorityTag`), and the column goes with it. */}
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 pl-6">
          <div
            className="flex min-w-0 flex-1 basis-40 items-baseline gap-2"
            data-inbox-row-context=""
          >
            {groupedBy === "priority" ? null : (
              <span className="flex w-6 shrink-0 items-baseline">
                <RowPriorityTag priority={rowPriority(row)} />
              </span>
            )}
            <span className="flex w-20 shrink-0 items-baseline">
              <RowUrgencyMark urgency={rowUrgency(row)} />
            </span>
            {owner}
          </div>
          {actions === undefined ? null : (
            <div className="ml-auto flex shrink-0 items-center gap-2" data-inbox-row-actions="">
              {actions}
            </div>
          )}
        </div>
      </div>
    </InboxRowShell>
  );
}

/** An open question on the Inbox page beside the reading column: its first line, how long it
 *  has waited, and the issue or document it belongs to. The phone layout's row is
 *  `PhoneAskRow`. */
function AskShortRow({
  ask,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  row,
  section,
  selected,
}: InboxRowProps & ShortRowProps & { ask: InboxRow }): ReactNode {
  return (
    <ShortRowFrame
      age={formatAskAge(rowLastActivityAt(row))}
      check={<AskMarkCheckbox ask={ask} marked={marked} onMark={onMark} ordinal={ordinal} />}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      owner={<InboxOwnerLink ask={ask} rowOwner />}
      row={row}
      section={section}
      selected={selected}
      title={
        // The title's span: the row's one element that shortens, in one line it cuts. The
        // question is the span's inline text (`inline`), so the span's own cut (`truncate`) puts
        // the ellipsis at the line's end and the words take the span's type, since
        // `.dispatch-markdown` takes its size and its line from the element around it
        // (styles.css). `fullTitle` gives the line it cuts its whole text as a title.
        <span className="min-w-0 grow truncate text-sm">
          <MarkdownPreview
            className="inline"
            fullTitle
            lines={1}
            markdown={ask.question}
            source={textSourceOf("ask", ask.id, ask.issue_key)}
            surface="inbox-ask-row"
            tree={ask.question_tree}
          />
        </span>
      }
    />
  );
}

/** A Reply or an Agent row on the Inbox page beside the reading column: the thread's subject as
 *  a link to the thread itself, when it was last written in, whose it is, and - in the Actions
 *  group - its Copy reference and the **Dismiss** that takes it out of the list, drawn while the
 *  reader's hand is on the row, always on the selected one, and always where no pointer hovers.
 *  The phone layout's row is `PhoneThreadRow`. */
function ThreadShortRow({
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  thread,
}: InboxRowProps &
  ShortRowProps & {
    thread: MyReplyRow;
  }): ReactNode {
  const reference = threadReferenceRoute(thread);
  return (
    <ShortRowFrame
      actions={
        <>
          {reference === undefined ? null : <CopyRefButton route={reference} />}
          <DismissControl shown={selected} thread={thread} />
        </>
      }
      age={<Timestamp at={rowLastActivityAt(row)} />}
      check={
        <ThreadMarkCheckbox marked={marked} onMark={onMark} pressSquare row={row} thread={thread} />
      }
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      owner={
        <ThreadOwnerLine className={`truncate text-sm ${textMutedOnCanvas}`} thread={thread} />
      }
      row={row}
      section={section}
      selected={selected}
      title={
        <ThreadTitle className="min-w-0 grow truncate text-sm" href={thread.ref} thread={thread} />
      }
    />
  );
}

/**
 * The drawer's open row: the question's whole card, whose frame's head is the row's two lines
 * made one (dispatch://INFRA-6758; the design's Part 2, 9.1): the kind, the urgency and the
 * priority control beside it, the issue or document the question belongs to, the reply chip,
 * and at the right "Assign to me", Snooze and the "⋯" menu. Each control shows once, and too
 * narrow a head wraps them as whole controls. An open card draws no mark checkbox: its head
 * starts on the card's content edge with the kind (the design's Part 5, 21.2 rule 1), and the
 * checkbox comes back as `onSelect` closes the row back to its short row.
 */
function InboxCardRow({
  ask,
  assignLive,
  group: groupKey,
  onAnswered,
  onAssignLive,
  onRelease,
  onSelect,
  onSnoozeLive,
  ordinal,
  row,
  section,
  threadUpdatedAt,
  viewer,
}: InboxRowProps & {
  ask: InboxRow;
  /** True while this row's "Assign to me" write is in flight or failed, whatever band the
   *  optimistic update put the row in. */
  assignLive: boolean;
  onAnswered: (id: string) => void;
  onAssignLive: (askId: string, live: boolean) => void;
  /** Closes the drawer's open row back to its short row, which draws the mark checkbox again
   *  (the design's Part 2, 9.1): a press on the row, away from its own controls. */
  onSelect: (id: string) => void;
  /** The same registration for this row's snooze write; the Inbox keeps a live row rendered
   *  even when its band is folded, so `Snoozing…` and a refusal survive the fold. */
  onSnoozeLive: (askId: string, live: boolean) => void;
  /** Timestamp of the Inbox snapshot that supplied this row's initial thread. */
  threadUpdatedAt: number;
  /** The signed-in person's lowercase email; "Assign to me" writes it. */
  viewer: string;
}): ReactNode {
  const { reads } = useControlName(ask, ordinal);
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={false}
    >
      <AskCard
        ask={ask}
        head={{
          assignLive,
          issueLine: true,
          lead: reads,
          onAssignWrite: onAssignLive,
          onSnoozeLive,
          openPage: openPagePath(ask, undefined),
          trail: <InboxRowChip ask={ask} />,
          viewer,
        }}
        initialThread={{ ask, ...ask.thread }}
        initialThreadUpdatedAt={threadUpdatedAt}
        onAnswered={onAnswered}
      />
    </InboxRowShell>
  );
}

/** The drawer's open Reply or Agent row: the thread's own card, as the question's open row is
 *  the question's card. It draws no mark checkbox, as no open card does (the design's Part 2,
 *  9.1): a press on the row, away from its controls, closes it back to the short row, which
 *  draws the checkbox again. */
function ThreadCardRow({
  group: groupKey,
  onRelease,
  onSelect,
  row,
  section,
  thread,
}: InboxRowProps & {
  /** Closes the drawer's open row back to its short row (`InboxCardRow`'s `onSelect`). */
  onSelect: (id: string) => void;
  thread: MyReplyRow;
}): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={false}
    >
      <ThreadRowCard thread={thread} />
    </InboxRowShell>
  );
}

/** The rows of one band, with the held row - one the server no longer lists here but the
 *  reader is still on - kept after the nearest row above it that is still listed, so it does not
 *  move while they finish. */
function withHeld(
  rows: readonly InboxListRow[],
  held: InboxListRow | undefined,
  previous: readonly PlacedRow[]
): readonly InboxListRow[] {
  if (held === undefined) return rows;
  const heldId = rowId(held);
  const ids = rows.map((row) => rowId(row));
  for (
    let index = previous.findIndex((placed) => rowId(placed.row) === heldId) - 1;
    index >= 0;
    index -= 1
  ) {
    const above = previous[index];
    const at = above === undefined ? -1 : ids.indexOf(rowId(above.row));
    if (at !== -1) return [...rows.slice(0, at + 1), held, ...rows.slice(at + 1)];
  }
  return [held, ...rows];
}

/** The row to keep where the reader last saw it, if any. Dropped from the list: kept where last
 *  seen, drawn as `current`, or as last seen while `current` is undefined. Moved to another band:
 *  what the list says about it changed under the reader's hand, so the listed row is kept in the
 *  band they saw it in. A move into or out of Later is a snooze - the reader's own click, shown
 *  at once. */
function heldRow(
  seen: PlacedRow | undefined,
  listed: InboxListRow | undefined,
  current: InboxListRow | undefined,
  now: string | undefined
): PlacedRow | undefined {
  if (seen === undefined) return undefined;
  if (listed === undefined) return current === undefined ? seen : { ...seen, row: current };
  const movedBand =
    now !== undefined &&
    now !== seen.group &&
    now !== LATER_GROUP_KEY &&
    seen.group !== LATER_GROUP_KEY;
  return movedBand ? { ...seen, row: listed } : undefined;
}

/** What the Inbox says when no band has a row. Typed text comes first: a reader who has narrowed
 *  the list is told why it is empty before anything else is, whatever view, filter or agent the
 *  address also carries. It answers on the words the box searches by rather than on a non-empty
 *  `q`, so an address carrying only spaces narrows nothing and says nothing about it. The
 *  Dismissed view is about one thing only, so it says that and nothing else. An agent filter's
 *  line is about that agent's asks alone, naming it in plain text (`useAgentText`): the empty
 *  state is a message, not a byline. Otherwise the credential requests above the bands wait on
 *  the viewer as much as an ask whose turn is theirs, so it says nothing until their list has
 *  come back with none waiting: while the list loads, or after it fails, the Inbox cannot say that
 *  nothing needs them. An expired request waits on nobody (`awaitsDecision`), so a list holding
 *  only expired ones still lets it say so, above which the section lists them for dismissal. The
 *  three filtered lines differ because only the reader's own list is about them: a cleared filter
 *  is about everyone, and any other selection is about whoever it names. */
function emptyStateMessage({
  agent,
  agentTitle,
  credentials,
  selection,
  show,
  viewer,
  words,
}: {
  agent: string | undefined;
  agentTitle: string | undefined;
  credentials: CredentialRequests;
  /** Who the list is filtered to, as `?assignee=` reads: empty is the cleared filter. */
  selection: readonly string[];
  show: InboxShow;
  viewer: string;
  /** What the search box narrows by, as the list reads it: `searchWords` of the capped `?q=`. */
  words: readonly string[];
}): string | undefined {
  if (words.length > 0) return "Nothing matches this text";
  if (show === "dismissed") return "Nothing dismissed";
  if (agent !== undefined) return `No open asks from ${agentTitle}`;
  if (credentials.status !== "listed" || credentials.requests.some(awaitsDecision)) {
    return undefined;
  }
  if (isOwnList(selection, viewer)) return "Nothing needs you";
  return selection.length === 0 ? "Nothing needs anyone" : "Nothing matches this filter";
}

/**
 * `filter`/`onFilterChange`/`keymapScope` exist for `InboxDrawer` (LEGION-547): a peek
 * embedded on another route must not read or write the real URL for its filters or the text
 * typed in its search box (either would navigate the page it sits over), and its
 * Escape/j/k/etc. must resolve under the drawer's own `dialog` scope - the modal scope a dialog
 * anywhere on the stack exclusively consults - rather than the standalone page's `inbox` scope,
 * which a dialog's keydown handling never reaches. `pane` is the third: the drawer is a peek at
 * any width, a list of cards that selects nothing. `InboxPage`'s unmodified `<Inbox/>` call keeps
 * today's URL-backed behaviour untouched.
 */
export interface InboxProps {
  filter?: InboxRoute;
  keymapScope?: KeymapScope;
  /** A host that owns the filter itself: every change this list makes - a filter, the sort, the
   *  grouping, the view, the text typed in the search box - is reported here instead of being
   *  written to the address. */
  onFilterChange?: (next: InboxRoute) => void;
  /** Whether this Inbox reads one row at a time, which the page does at every width: its rows
   *  are short rows, and the row the reader picks is read in the reading column beside the list
   *  from the split width (`INBOX_PHONE_VIEWPORT_QUERY`), and below it in the phone layout's
   *  reading view, which takes the list's place until the reader goes back. False keeps the card
   *  in the row, no selection and nothing written to `?item=`, at every width, which is what the
   *  drawer is. */
  pane?: boolean;
  /** The box the host scrolls these rows in, where that is neither the window nor the list's
   *  own column: the drawer scrolls them in its `aside`, so the viewport anchor must read and
   *  move that element's `scrollTop` - `window.scrollBy` moves nothing there, and the row the
   *  reader's hand is on jumps by the height of a row removed above it. Ignored while the
   *  reading column shows, where the list column is the box that scrolls. */
  scroller?: RefObject<HTMLElement | null>;
}

/**
 * The Inbox: the bar, the bands of rows, and the row the reader is reading - in the reading
 * column beside the list from the split width, and below it in the phone layout, whose reading
 * view takes the list's place (`PhoneReadingView`).
 */
export function Inbox({
  filter: filterOverride,
  keymapScope = "inbox",
  onFilterChange,
  pane = true,
  scroller,
}: InboxProps = {}): ReactNode {
  const { search, state: entryState } = useLocation();
  const navigate = useNavigate();
  const filter = filterOverride ?? parseInboxSearch(search);
  // The reading column stands beside the list from the split width, on the page alone
  // (`columns`). Below it the page draws its phone layout: its header is the one bar of
  // `PhoneInboxBar`, a row shows who wrote, where, when and what they wrote (`PhoneRowFrame`),
  // and a row the reader opens is read in place of the list (`PhoneReadingView`). The drawer is
  // the list of cards at every width.
  const phoneLayout = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const columns = pane && !phoneLayout;
  const phonePage = pane && phoneLayout;
  // The page's middle widths, from the split width to 1279 px: the two columns stand, and the
  // head above them is one row (`INBOX_TIGHT_HEAD_QUERY`, spec R2 v12). The drawer's list is
  // not the page, so it keeps the head it has at every width.
  const tightWidth = useMediaQuery(INBOX_TIGHT_HEAD_QUERY);
  const tightPage = pane && !phoneLayout && tightWidth;
  // On a phone the search box stands in the bar while it is open, and only Close search shuts
  // it: emptying the box keeps it, with the focus and the phone's keyboard in it. Inbox search
  // and `f` open it, and so does a search the address brings (a link, a reload, Back), read as
  // the address changes rather than on every render, so the empty search Close search writes
  // does not open it again.
  const [phoneSearching, setPhoneSearching] = useState((filter.q ?? "") !== "");
  const [addressSearch, setAddressSearch] = useState(filter.q);
  if (filter.q !== addressSearch) {
    setAddressSearch(filter.q);
    if ((filter.q ?? "") !== "") setPhoneSearching(true);
  }
  // The phone reading view's More, which a key that reaches one of the head's controls shows.
  const phoneMore = useRef<PhoneMore | null>(null);
  const inboxCount = useInboxCount();
  // One inbox query, shared with the nav badge, the sidebar, the agents page and the margin; the
  // list below is a client-side partition of it, so an answered row leaves every surface at once.
  const inbox = useQuery(inboxQuery());
  const whoAmI = useQuery(whoAmIQuery());
  /** Which of the reader's two lists is showing: their Inbox, or what they have dismissed out of
   *  it. A thread stays in the Inbox, read or not, until it is dismissed. */
  const show: InboxShow = filter.show ?? "inbox";
  const showDismissed = show === "dismissed";
  const listRef = useRef<HTMLElement>(null);
  /** The list column, which scrolls in itself beside the reading column. */
  const listScroller = useRef<HTMLDivElement>(null);
  /** The reading column, where `h`, `o`, `y`, Enter and `1`-`9` act while it is on. Written by
   *  `holdPane` below rather than handed to the wrapper, so the column's unmount is seen. */
  const paneRef = useRef<HTMLDivElement | null>(null);
  /** How wide the reader has made the list column beside the reading column, kept for their
   *  browser. */
  const [listWidth, setListWidth] = useListWidth();
  // A refetch can land while a pointer travels between rows; adopt it once that pointer settles.
  const adoptedInbox = useMotionHold(inbox.data, listRef);
  // The credential requests the Inbox lists above its asks: the section, the banner and the empty
  // state all read this one answer.
  const credentials = useCredentialRequests();
  const viewer = whoAmI.data?.login;
  // Who the list is for: what `?assignee=` carries, and the reader alone when it carries
  // nothing. The address is the whole memory - a filter the reader can link, and nothing kept
  // behind their back.
  const selection = filter.assignees ?? (viewer === undefined ? [] : [viewer]);
  const sort = filter.sort ?? "newest";
  const groupBy = filter.group ?? "priority";
  const filters: InboxFilters = filter.filters ?? {};
  const [threadOrder, setThreadOrder] = useThreadOrder();
  const [folded, toggleFold] = useFoldedGroups(groupBy);
  // How many pages of rows each band is drawing; a band starts on its first.
  const [pages, setPages] = useState<ReadonlyMap<string, number>>(() => new Map());
  const showMore = useCallback((key: string) => {
    setPages((current) => new Map(current).set(key, (current.get(key) ?? 1) + 1));
  }, []);
  // Which of the bar's popovers is open, so Escape is that popover's rather than the selection's.
  const [openPopover, setOpenPopover] = useState<InboxPopover | undefined>(undefined);
  const barOpen = openPopover !== undefined;
  const changeFilter = (next: InboxRoute) => {
    if (onFilterChange) {
      onFilterChange(next);
    } else {
      // Replace rather than push: a reader trying filters out would otherwise have to walk Back
      // through every pick, the rule every URL-backed filter here holds to
      // (`lib/page-address.ts`'s `useAddressUpdate`).
      // A rewrite that keeps the row the address names keeps what its history entry says of it
      // too: who picked the row, and whether opening it pushed over the list (`pane-selection.ts`).
      navigate(buildInboxPath(next), {
        replace: true,
        state: next.item === filter.item ? entryState : undefined,
      });
    }
  };
  /** The search box, so `f` can land the reader's focus in it from anywhere on the page. */
  const searchRef = useRef<HTMLInputElement | null>(null);
  /** Whether the search box held the focus as it left the page. The box moves from one layout's
   *  header to the other's as the window crosses the split width, and a reader typing in it goes
   *  on typing in the box the other layout draws. React hands the leaving box's ref `null` while
   *  that box is still in the page, and the arriving box's ref the box, in that order, within one
   *  commit; the layout effect below clears the flag after every commit's refs, so a box that
   *  arrives in a later commit takes no focus the reader has since put elsewhere. */
  const searchHeldFocus = useRef(false);
  const placeSearchBox = useCallback((box: HTMLInputElement | null) => {
    if (box === null) {
      searchHeldFocus.current =
        searchRef.current !== null && document.activeElement === searchRef.current;
    } else if (searchHeldFocus.current) {
      searchHeldFocus.current = false;
      box.focus();
    }
    searchRef.current = box;
  }, []);
  useLayoutEffect(() => {
    searchHeldFocus.current = false;
  });
  // What the box narrows by: the address's text, cut as the box itself cuts what it writes, and
  // split into words once per render rather than once per row. An address that arrived with a
  // longer `?q=` is left as it is: the list is filtered by the cut text, while the box shows
  // what the address holds.
  const words = searchWords(capSearchQuery(filter.q ?? ""));
  const typeQuery = (typed: string) => {
    // One cut, here rather than a `maxLength` on the box as well: what the box writes and what
    // the list filters by are then the one rule, and the cut stays provable from a browser.
    const next = capSearchQuery(typed);
    // A keypress on a box already at the cap produces the text the filter holds, and writing it
    // would replace the history entry and re-render every row for nothing. React restores a
    // controlled input's DOM value when the state does not move, so the cap still holds in the
    // box.
    if (next === (filter.q ?? "")) return;
    // The typed text is a field of the route like any other, so it goes back the one way every
    // other narrowing does: to the host that owns the filter, or to the address, replacing
    // rather than pushing - a reader typing a word would otherwise have to walk Back through
    // every letter of it.
    changeFilter({ ...filter, q: next === "" ? undefined : next });
  };
  /** Opens the phone bar's search box with the focus in it: the box is drawn in this commit, so
   *  the reader types at once. */
  const openPhoneSearch = () => {
    flushSync(() => setPhoneSearching(true));
    searchRef.current?.focus();
  };
  /** Acts on `element` once the reader can see it: on a phone the head's controls are under the
   *  reading view's More, which shows them first (`PhoneMore.reach`). */
  const reach = (element: HTMLElement, act: (element: HTMLElement) => void) => {
    const more = phoneMore.current;
    if (more === null) act(element);
    else more.reach(element, act);
  };
  const agentText = useAgentText();
  /** The asks the reader wrote to from this list - a snooze, Assign to me, a hand-on, a bulk
   *  snooze - by the render their write ended after, `null` while it is out. A row such a write
   *  takes out of the list is the reader's own move, and it leaves no later than the render after
   *  the write ends: each write moves the Inbox read itself as it is made, and a row its write
   *  held in the list is let go as it ends. Once the selection has settled on that render the
   *  mark is dropped (the effect after `usePaneSelection`), so a row the write left in the list
   *  that later leaves on its own - withdrawn, resolved - is said to have left. */
  const writtenHere = useRef<Map<string, number | null>>(new Map());
  /** Which render this is: an ended mark is dropped after the first render made after it ended. */
  const renders = useRef(0);
  renders.current += 1;
  const thisRender = renders.current;
  // An ended write re-renders the list even where nothing else it holds changes - the reading
  // view's own Assign to me keeps its control alive by itself (`ReadingPaneHead`) - so the mark
  // never waits on a later read, which might be the one that takes the row away on its own.
  const [, setWritesEnded] = useState(0);
  const markOwnWrite = useCallback((askId: string, live: boolean) => {
    if (live) {
      writtenHere.current.set(askId, null);
      return;
    }
    if (writtenHere.current.get(askId) !== null) return;
    writtenHere.current.set(askId, renders.current);
    setWritesEnded((count) => count + 1);
  }, []);
  // Rows (by ask id) whose "Assign to me" write is in flight or failed: their control stays
  // mounted through the optimistic assignment and the rollback out of it (see `AssignToMe`).
  // Only the drawer's card reports here; the page draws its own in the reading pane's head,
  // beside the list and in the reading view alike, which keeps that control itself and reports
  // to `markOwnWrite`.
  const [assigning, setAssigning] = useState<ReadonlySet<string>>(() => new Set());
  const onAssignLive = useCallback((askId: string, live: boolean) => {
    setAssigning((current) => {
      if (current.has(askId) === live) return current;
      const next = new Set(current);
      if (live) next.add(askId);
      else next.delete(askId);
      return next;
    });
  }, []);
  // The same registration for snooze writes: a row whose write is live stays rendered even
  // when Later is folded, so `Snoozing…` and a refusal are not unmounted by the fold the
  // optimistic update triggers (see `SnoozeControl`).
  const [snoozing, setSnoozing] = useState<ReadonlySet<string>>(() => new Set());
  /** Below the split width, whether the row the reader was reading left their Inbox on its own -
   *  withdrawn, resolved, answered elsewhere - so the list they are back at says so. */
  const [rowLeft, setRowLeft] = useState(false);
  // The line speaks for the moment the reader is brought back to the list: their next key or
  // press anywhere on the page ends it, and so does the window reaching the column's width,
  // where the list it spoke of is no longer the one they see.
  useEffect(() => {
    if (!rowLeft) return;
    if (columns) {
      setRowLeft(false);
      return;
    }
    const clear = () => setRowLeft(false);
    document.addEventListener("keydown", clear, true);
    document.addEventListener("pointerdown", clear, true);
    return () => {
      document.removeEventListener("keydown", clear, true);
      document.removeEventListener("pointerdown", clear, true);
    };
  }, [columns, rowLeft]);
  const onSnoozeLive = useCallback(
    (askId: string, live: boolean) => {
      markOwnWrite(askId, live);
      setSnoozing((current) => {
        if (current.has(askId) === live) return current;
        const next = new Set(current);
        if (live) next.add(askId);
        else next.delete(askId);
        return next;
      });
    },
    [markOwnWrite]
  );
  /** The rows the reader can see, in the order they see them, as this list last rendered them:
   *  what the motion hold is read against, what the selection steps through, and which asks a
   *  hand-on may hold. Written on every render below, and read here as the record of the
   *  render a registration arrives after. */
  const presented = useRef<readonly PlacedRow[]>([]);
  /** The row the list held at its last render, by id, and the typed words it was held under
   *  (`searchWords`, joined): it stays held while the reader's words are those, whatever the
   *  server does to the text they search. Written on every render below. */
  const heldUnder = useRef<{ readonly id: string; readonly words: string } | undefined>(undefined);
  // And the same for a hand-on, whose control sits in the card rather than beside it
  // (`AskHandOn`): the optimistic `waiting_on_person` takes the row out of this list as the
  // write starts, so without this the card holding the control would be unmounted before the
  // server answered and a refusal would come back to a fresh card that never failed. The cards
  // register through the context this list provides below (`hand-on-live.ts`), since one of
  // them is the document page's own and takes no prop of this list's.
  //
  // Only an ask this list was drawing when the write began is held. That context reaches every
  // card under the Inbox, and many of them are not a listed row's own: the card of a Reply
  // row's thread (`ThreadBody`), whose ask is often one the reader's filters hide, and every
  // ask block of a document open in the column, not only the selected one. Holding one of
  // those would pull a question the filters hide into the list, and a refusal would leave it
  // there, since the write stays failed until it is tried again and no card unmounts to
  // release it. So a registration is held to `presented`, the rows this list last drew: its
  // own cards are those rows, and the column shows one of them (`pane-selection.ts`,
  // `showing`) - all but a question whose row has already gone, which it keeps for an unsent
  // answer and which is no row to hold either. Letting go is never refused, so a hold always
  // ends with the write that took it.
  const [handingOn, setHandingOn] = useState<ReadonlySet<string>>(() => new Set());
  const onHandOnLive = useCallback(
    (askId: string, live: boolean) => {
      markOwnWrite(askId, live);
      if (
        live &&
        !presented.current.some(
          (placed) => placed.row.kind === "ask" && placed.row.ask.id === askId
        )
      ) {
        return;
      }
      setHandingOn((current) => {
        if (current.has(askId) === live) return current;
        const next = new Set(current);
        if (live) next.add(askId);
        else next.delete(askId);
        return next;
      });
    },
    [markOwnWrite]
  );
  // The row the reader's hand is on (focus or pointer), read from the DOM as last committed. When
  // the server has dropped it (answered or resolved elsewhere) or handed its turn the other way
  // (their own ask-back, an agent's note or reply), it is kept - `held` - where the reader last
  // saw it, until their focus or pointer leaves it; `release` re-renders so the row is chosen
  // afresh without it and takes its new place then.
  const viewport = useRef<ViewportAnchor>(null);
  const anchor = viewport.current?.interacted() ?? null;
  const answered = useRef<string | null>(null);
  const [, setReleased] = useState(0);
  const release = () => setReleased((count) => count + 1);
  const openFoldedBand = useCallback(
    (key: string) => {
      if (folded.has(key)) toggleFold(key);
    },
    [folded, toggleFold]
  );
  // What this list holds, and computed here rather than after the early returns so the bindings
  // below speak for exactly the rows on the page.
  const agent = filter.agent;
  // An agent filter and `?section=needs-you` both narrow the list to asks, so neither lists a
  // thread: one is about what an agent asked, the other about what waits on the reader now. The
  // Dismissed view is the other way round - an ask is never dismissed, so it holds threads alone.
  const asksOnly = agent !== undefined || filter.section === "needs-you";
  const fromAgent =
    agent === undefined
      ? (adoptedInbox ?? [])
      : (adoptedInbox ?? []).filter(
          (ask) => ask.author.kind === "session" && ask.author.id === agent
        );
  const askRows: InboxListRow[] = showDismissed
    ? []
    : (filter.section === "needs-you" ? waitingOnHuman(fromAgent) : fromAgent).map((ask) => ({
        ask,
        kind: "ask",
      }));
  // The thread side of this list, in one hook: the reader's Inbox or what they dismissed out of
  // it, the read mark a write over that list carries, and the page behind **Show more**.
  const threads = useInboxThreadRows({ asksOnly, listRef, show });
  /** Every row this list could hold before its five fields narrow it: what the bar counts. */
  const candidates = [...askRows, ...threads.rows];
  /** Whether the row with this id is still in the reader's Inbox, whatever this list's filters,
   *  section or agent narrow it to: the Inbox read itself, and the thread side of it. */
  const inInbox = (id: string): boolean =>
    (adoptedInbox ?? []).some((ask) => ask.id === id) ||
    threads.rows.some((row) => rowId(row) === id);
  // The filters and the typed text both decide what is listed, with two exceptions that
  // outrank them all: a row whose "Assign to me" write is live stays, and so does one whose
  // hand-on is. Taking a question under the Unassigned filter is exactly the first case - the
  // row stops matching the moment the optimistic assignment lands - and handing a question on
  // in the reader's own list is the second, since the optimistic `waiting_on_person` is read
  // by this very filter. Unmounting either control would take `Assigning…` or `Handing on…`, a
  // refusal and its Retry off the screen with it.
  const narrowed = candidates.filter(
    (row) =>
      (row.kind === "ask" && (assigning.has(row.ask.id) || handingOn.has(row.ask.id))) ||
      (inAssigneeFilter(row, selection, viewer ?? "") &&
        matchesInboxSearch(row, words) &&
        INBOX_FILTER_FIELDS.every((field) =>
          inFieldFilter(row, field, filters[field], viewer ?? "")
        ))
  );
  // The Dismissed view keeps the server's own order, newest dismissal first, and bands nothing:
  // it is one list of what the reader has already dealt with.
  const shown = showDismissed ? narrowed : sortRows(narrowed, sort, viewer ?? "");
  const byId = new Map(shown.map((row) => [rowId(row), row]));
  // What a press that names the list's own narrowing rather than ids carries: the read mark of
  // the list read the reader is looking at, and undefined where no such press may be made at
  // all - the server knows the list's five fields and nothing of the text typed in the search
  // box, so a press that sent the narrowing under typed text would act on rows the text hid.
  // **Mark all read** and a **Select all** dismiss read this one name.
  const narrowingMark = words.length === 0 ? threads.asOf : undefined;
  // The bar's **Mark all read**, over exactly this list: its filters, the read mark of the list
  // read it is showing, and the rows it is showing. The Dismissed view offers none, so it passes
  // no read mark either: nothing there is left to mark.
  const markAll = useMarkAllRead({
    asOf: showDismissed ? undefined : narrowingMark,
    filters,
    rows: shown,
  });
  // Where each row sits, judged against the clock at render: a snoozed row rejoins its band on
  // the first render after its moment passes. Computed here, with the selection, rather than
  // after the early returns, because the bar's count and the bindings both read it.
  const place = viewer === undefined ? undefined : Date.now();
  // The bands as this list heads them: another person's question is not "Waiting on you".
  const titles = sectionTitles(selection, viewer ?? "");
  const bands =
    place === undefined
      ? []
      : showDismissed
        ? [{ key: ALL_GROUP_KEY, label: undefined, rows: shown }]
        : group(shown, groupBy, { now: place, titles, viewer: viewer ?? "" });
  // A row in a band the reader has not opened is not on the page: the band renders its heading
  // and count and none of its rows, so there is no checkbox to untick, and the reader may well
  // have set that row's own moment since marking it - a pick that wrote it would overwrite what
  // they chose. A row whose own snooze write is still in flight stays rendered inside the fold,
  // so it still counts. One rule, read by the selection here and by the render below.
  const drawnIn = (bandKey: string, rows: readonly InboxListRow[]): readonly InboxListRow[] => {
    if (folded.has(bandKey)) {
      return rows.filter((row) => row.kind === "ask" && snoozing.has(row.ask.id));
    }
    // The Dismissed view pages at the server: every row a page answered is drawn, and **Show
    // more** reads the next 200 rather than revealing rows already here.
    if (showDismissed) return rows;
    return rows.slice(0, (pages.get(bandKey) ?? 1) * GROUP_PAGE);
  };
  const drawnIds = new Set(
    bands.flatMap(({ key, rows }) => drawnIn(key, rows).map((row) => rowId(row)))
  );
  // What the reader marked, and the two presses the bar makes on it: the state and both writes
  // live in one hook of their own (`useInboxSelection`).
  const {
    allRows,
    barRef: bulkBarRef,
    barShown: bulkBarShown,
    clearSelection,
    dismissedHere,
    dismissPick,
    dismissRows,
    dismissWrite,
    marked,
    onMark,
    selectAll,
    selectedAsks,
    selectedThreads,
    snoozePick,
    snoozeRefusal,
    snoozing: bulkSnoozing,
  } = useInboxSelection({
    asOf: narrowingMark,
    candidates,
    drawnIds,
    filters,
    rows: byId,
    showDismissed,
  });
  const paneSelection = usePaneSelection({
    bulkSnoozing,
    candidates,
    columns,
    filter,
    leftByReader: (id) =>
      writtenHere.current.has(id) ||
      bulkSnoozing > 0 ||
      dismissedHere(id) ||
      dismissWrite.pending.has(id) ||
      answered.current === id,
    listRef,
    // The status line is for a row gone from the reader's Inbox, not one that only left this
    // list's filter or section - a priority changed elsewhere, say - which is still there.
    onOpenRowLeft: (id) => {
      if (!inInbox(id)) setRowLeft(true);
    },
    openFoldedBand: useCallback(() => openFoldedBand(LATER_GROUP_KEY), [openFoldedBand]),
    pane,
    presented,
    rowsReady: threads.ready,
    snoozing,
  });
  // After the selection has settled on this render (`usePaneSelection`'s effect runs first), a
  // write that had ended before this render was made has had its one render to take its row
  // out of the list as the reader's own move: its mark goes.
  useEffect(() => {
    for (const [askId, ended] of writtenHere.current) {
      if (ended !== null && ended < thisRender) writtenHere.current.delete(askId);
    }
  });
  /**
   * How this Inbox reads its rows, chosen once here for every binding and the layout below:
   *
   * - `cards`: the drawer (`pane` false), each row its own card, nothing selected;
   * - `list`: the page's phone layout, below the split width, with no row open - the keys act on
   *   the focused row, and the four that act inside a row's reading view open it first
   *   (`openFocused`);
   * - `reading`: the page's phone layout, a row's reading view in the list's place;
   * - `columns`: the page from the split width, the reading column beside the list.
   */
  const mode: "cards" | "columns" | "list" | "reading" = !pane
    ? "cards"
    : columns
      ? "columns"
      : paneSelection.id === undefined
        ? "list"
        : "reading";
  /** The drawer's one open row, by its row id, or undefined while every row is closed. In the
   *  drawer a closed row is the short row with its mark checkbox, as the list's rows are, and
   *  the open one is the card: "The open row draws no mark checkbox … The checkbox comes back
   *  when the row closes, one press away" (the design's Part 2, 9.1, the drawer's line; the
   *  INFRA-6758 architect, dispatch://INFRA-6758/comment/42920208-8f79-4f6f-8a54-49c835ad93ab).
   *  Every row drawn as a card left the reader no way to mark one, so the bulk bar counted
   *  nothing the drawer showed. A press on a closed row opens it and a press on the open row,
   *  away from its controls (`InboxRowShell`), closes it again. */
  const [openInDrawer, setOpenInDrawer] = useState<string | undefined>(undefined);
  /** Whether the keys act on the row the reading column or view shows rather than on the focused
   *  row. */
  const keysOnShownRow = mode === "columns" || mode === "reading";
  /** The reader's pick of a row: beside the list it selects the row, and below the split width it
   *  opens the row's reading view and takes the reader to a target in it
   *  (`useReadingViewLanding`). */
  const openRow = useReadingViewLanding({
    columns,
    open: (id) => {
      setRowLeft(false);
      paneSelection.open(id);
    },
    openId: paneSelection.id,
    reach,
    viewRef: paneRef,
  });
  /** Below the split width with no row open, the pick of the focused row, landing on `target` in
   *  its reading view: what Enter, `1`-`9`, `y` and `h` do there. */
  const openFocused = (target?: ReadingViewTarget) => {
    const id = focusedRow()?.dataset.inboxRow;
    if (id !== undefined) openRow(id, target);
  };
  /** Below the split width with no row open, whether the focused short row is a question its
   *  view's head draws a Snooze for: one the reader has not snoozed already. */
  const focusedAskToSnooze = (): boolean => {
    const row = handRow();
    return row?.kind === "ask" && !isSnoozed(row.ask);
  };
  const focusedAskWithOptions = (): string | undefined => {
    const row = handRow();
    return row?.kind === "ask" && row.ask.kind !== "approval" && (row.ask.options?.length ?? 0) > 0
      ? row.ask.id
      : undefined;
  };
  // The refetch a recorded answer triggers returns the list the optimistic removal already
  // produced, so it re-renders nothing on its own; release explicitly. The reader's own answer
  // is one of the ways the selection is handed on, and only while it is still the selected
  // question: the column holds the question here until the server decides their answer, but a
  // selection that moved on meanwhile - an approval reviewed from the head, a row they walked
  // off - must not be pulled back off the row that took its place.
  const recordAnswered = (id: string) => {
    answered.current = id;
    if (keysOnShownRow && paneSelection.selectedNow.current === id) {
      paneSelection.select(paneSelection.nextAfterSelected());
    }
    release();
  };
  const rows = () => [...(listRef.current?.querySelectorAll<HTMLElement>(ROW_SELECTOR) ?? [])];
  const step = (delta: 1 | -1) => roveFocus(rows(), rowAround(document.activeElement), delta);
  const focusInPane = () => paneRef.current?.contains(document.activeElement) === true;
  const focusInList = () => listRef.current?.contains(document.activeElement) === true;
  /** The row a recorded origin names: null where nothing was recorded, and null where the row
   *  it names has since left the list. One lookup, for the two ways back into the list below. */
  const originRow = (origin: string | null): HTMLElement | null =>
    origin === null
      ? null
      : (listRef.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${origin}"]`) ?? null);
  /** The row `l` was pressed on: the row Escape returns the focus to from inside the column,
   *  which is another row than the selected one whenever `j` moved the selection while the
   *  focus stayed in the list. Every other way into the column leaves it null, or names the row
   *  of the question the column shows (below), and either way Escape returns to that row, as it
   *  always has.
   *
   *  It is written by one key - `read-pane`'s `run` - and only where no record stands: a second
   *  `l`, and the `l` a reader comes back in on after an unmount inside the column left the
   *  record standing, both leave it alone, where either would otherwise write the row the
   *  column is showing over the row the reader came from. So re-entry by key and re-entry by
   *  click, which writes nothing at all, leave a standing record alike. The test is the record
   *  alone, with no check of where the focus is, because none is needed: a press from inside
   *  the column with no record standing finds no focused row there (`focusedRow()` is null in
   *  the column), so it writes the row of the question the column shows, or null where that
   *  question has no listed row, and either sends Escape exactly where `paneWayBack`'s fallback
   *  already would - the stored value differs from a click's null, the row Escape reaches does
   *  not. It is read by one accessor, `paneWayBack`, which both halves of Escape ask, so the
   *  `when` and the `run` cannot disagree about where the key goes.
   *
   *  The record stands exactly while two facts hold of the reader, each with its own drops;
   *  between them no route can outlive the record.
   *
   *  (a) The column still shows the question the record was made on. The layout effect below
   *      drops it wherever `paneSelection.id` has changed under a standing column: a step of
   *      `j` or `k`, the reader's own answer. Where the commit has nothing shown at all the
   *      column itself goes and `holdPane` drops the record first - a snooze of theirs and a
   *      question the server withdraws both take the selected row off the list before the next
   *      one is handed the selection - and that is also the only drop for the Inbox falling
   *      below the column's width, where the selection stands and the column goes.
   *  (b) The reader's focus has not left the column. The document's `focusin` below drops the
   *      record wherever the focus lands outside the wrapper, which is every route out at once:
   *      `f` to the search box, Escape to the row, a Tab onto a row's checkbox, a click into
   *      the list, the row a step out of the column focuses on its way, the dialog a picture
   *      opens full size. `forgetPaneReturn`, the wrapper's `onBlur`, covers the one exit that
   *      lands nowhere and so fires no `focusin`: a focus leaving the column for no node at all
   *      - a `blur()` of the control holding it, a click on the page outside its focusable
   *      `main` - which leaves `document.body` holding the focus. A click on non-focusable
   *      content inside `main` focuses `main` itself, which is a `focusin` outside the wrapper.
   *
   *  Two cases look like a route out and keep the record, because neither breaks that pair. A
   *  window or tab blur moves no focus at all: nothing is focused anew, so no `focusin` fires,
   *  and the `onBlur` that does names no target while the scroller still holds the focus - the
   *  reader is still in the column, and back on the tab Escape owes them the row they came
   *  from. A focused node React removes from inside the column - one body component swapped
   *  for another - while the column still shows the question the record was made on leaves
   *  the reader on that question, so the record is still theirs: React fires no blur for a
   *  node it removes, and the `document.body` the focus falls to is focused by nothing, so
   *  neither drop of (b) reads it. Their next focus does. A control that disables itself is
   *  not that case: Chromium blurs it as it is disabled, before React removes it - the head's
   *  `Assign to me` while its write is in flight - so the wrapper's `onBlur` reads the focus
   *  leaving for the body and drops the record, and Escape then goes to the row of the
   *  question the column shows. */
  const paneReturn = useRef<string | null>(null);
  /** The question the column was showing when this component last looked, which is how the
   *  layout effect below tells a commit that changed it from one that did not. Nothing else
   *  writes it, so the record itself still names a row and nothing more. */
  const shownQuestion = useRef<string | undefined>(undefined);
  // The column shows another question, so the record is spent: the row it names belongs to a
  // question the reader has been carried off, whichever route carried them. Read after every
  // commit, as the selection's own settling is (`pane-selection.ts`), and dropped here rather
  // than tested against the question at Escape, because a record kept past its question would
  // come back the moment the reader selected that question again. On the layout lane, so that
  // the drop lands in the commit that changed the question: React flushes a passive effect
  // before the next key only for the changes it commits synchronously, and the question can
  // change on another lane - a transition, a `?item=` the router settles - which would leave the
  // reader one Escape with a record its question has already left.
  useLayoutEffect(() => {
    if (shownQuestion.current === paneSelection.id) return;
    shownQuestion.current = paneSelection.id;
    paneReturn.current = null;
  });
  /** The column wrapper: the node the keys above act in, and the drop its unmount makes. React
   *  calls a ref callback with null whenever the callback's identity changes, so this one is
   *  stable - an arrow written into the JSX would be a new callback every render, called with
   *  null each time, and would drop a record the reader is still owed. */
  const holdPane = useCallback((node: HTMLDivElement | null) => {
    paneRef.current = node;
    // The column has gone, taking the question the record was made on off the screen and the
    // focus the scroller held to `document.body` with it. Nothing else reports that: no blur
    // fires for a node React removes and `body` takes no `focusin`. So this is the drop that
    // covers the commit a snooze or a withdrawal of the selected question leaves with nothing
    // shown, before the next question is handed the selection - it is first there, ahead of the
    // layout effect above - and the only one that covers the Inbox falling below the column's
    // width, where the selection stands and the column goes.
    if (node === null) paneReturn.current = null;
  }, []);
  // Fact (b), stated as itself: wherever the focus lands, the record stands only while that
  // place is inside the column. A focus the column itself takes - the head's Snooze under `h`,
  // a link in the drawn document, the scroller `l` focuses as it writes the record - lands
  // inside the wrapper and changes nothing, so the key's own `focusin` cannot undo it, and
  // Escape's `run` reads the record before it focuses the row, so the drop that press makes
  // takes nothing it still needs.
  //
  // One listener for this component's life, not one put up and taken down around each record:
  // the record is a ref precisely so that `l` commits nothing, so there is no render to hang a
  // record-shaped subscription on, and making one would mean rendering the Inbox twice per `l`.
  // The handler reads refs alone and nothing of this render, so it never goes stale and the
  // effect has nothing to depend on: it binds once on mount, unbinds on unmount, and no render
  // in between churns it.
  useEffect(() => {
    const dropWhereFocusLands = () => {
      // `focusin` fires once the focus has landed, so the document already names where.
      if (paneRef.current?.contains(document.activeElement) !== true) paneReturn.current = null;
    };
    document.addEventListener("focusin", dropWhereFocusLands);
    return () => document.removeEventListener("focusin", dropWhereFocusLands);
  }, []);
  /** The drop a focus that lands nowhere makes, which is the half of fact (b) no `focusin`
   *  reports: React's `onBlur` bubbles from the column's descendants, so a reader whose control
   *  blurs itself, or who clicks the page outside its focusable `main`, has left the column with
   *  `document.body` holding the focus, and nothing is focused for the listener above to read.
   *
   *  Where the focus went is `relatedTarget`, and `document.activeElement` where the event names
   *  none, because those two nulls mean opposite things: a window or tab blur moves no focus and
   *  keeps the record, while a focus that left for the body drops it. The routes out that land
   *  on a node are this handler's too, an event before the listener above reads them, so what
   *  needs it is only the focus that lands nowhere. */
  const forgetPaneReturn = (event: FocusEvent<HTMLDivElement>) => {
    if (!event.currentTarget.contains(event.relatedTarget ?? document.activeElement)) {
      paneReturn.current = null;
    }
  };
  /** The row Escape returns the focus to from inside the column: the row `l` recorded, else the
   *  row the column is showing, and null where the list holds neither. The one reader of the
   *  record - the binding's `when` tests it against null, its `run` focuses it, and there is no
   *  second spelling of the way back for the two of them to disagree over. */
  const paneWayBack = (): HTMLElement | null =>
    originRow(paneReturn.current) ?? paneSelection.selectedRow();
  /** One step of the reader's, in whichever mode the Inbox is in: the selection the column or
   *  the reading view follows, or the focus roving the rows. Chosen once, so no binding below
   *  asks again. */
  const stepInMode = keysOnShownRow ? paneSelection.step : step;
  /** That step, taken from wherever the reader is standing. From inside the column the focus
   *  comes back to the selected row first: `j` fires in there, a `tabindex=0` section being no
   *  editable target, and a step from an approval to a question the column draws as a card
   *  swaps `ApprovalBody` for `CardBody`, which unmounts the focused scroller and drops the
   *  focus to `document.body` - where neither of Escape's branches holds and the key would do
   *  nothing. The reader then stands exactly where a click and then `j` leaves them today. A
   *  reading view below the split width has no row in sight to come back to, and its Escape goes
   *  to the list rather than to a row, so the step alone is taken. */
  const move = (delta: 1 | -1) => {
    if (mode === "columns" && focusInPane()) {
      paneSelection.selectedRow()?.focus();
    }
    stepInMode(delta);
  };
  /** What the keys act on, for the bindings' labels: the row the column is showing, or the row
   *  holding the focus. */
  const acted = keysOnShownRow ? "selected" : "focused";
  /** When the arrows move, and what their label says of it: in the reading column the arrows
   *  are the column's - a document scrolls, an option list moves - so they move the selection
   *  only while the focus is in the list beside it. */
  const arrowsMove = keysOnShownRow ? focusInList : () => focusedRow() !== null;
  const arrowsWhen = keysOnShownRow ? "the focus is in the list" : "a row is focused";
  /** The row the keys act on: the one the column is showing, or the one holding the focus. */
  const handRow = (): InboxListRow | undefined => {
    const id = keysOnShownRow ? paneSelection.id : focusedRow()?.dataset.inboxRow;
    return id === undefined ? undefined : byId.get(id);
  };
  /** The row `x` marks, by its own `rowId`: asks and threads alike, since the bulk bar now offers
   *  each kind its own press. */
  const markableRow = (): string | undefined => {
    const row = handRow();
    return row === undefined ? undefined : rowId(row);
  };
  /** The row `e` dismisses: the thread row in hand, as the route names it - its id and what the
   *  page drew in it. An Ask or an Approval row has no Dismiss at all (`dismissRow`). */
  const dismissableRow = (): InboxDismissRow | undefined => {
    const row = handRow();
    return row === undefined ? undefined : dismissRow(row);
  };
  /** Where the Inbox's keys act: the reading column while it is on - its head's Snooze, owner
   *  link and Copy ref, and the answer form of whatever it is showing - else the row holding
   *  the focus. Null where there is neither, which is an Inbox with nothing selected (a wide
   *  but empty list, or the commit a snooze of the selected row leaves behind) and a list
   *  nothing in is focused. */
  const hand = () => (keysOnShownRow ? paneRef.current : focusedRow());
  /** The control `selector` names in whichever of the two that is, or null for none: every
   *  `when` below tests this against `null`, so the accessor never answers `undefined`. */
  const inHand = (selector: string) => hand()?.querySelector<HTMLElement>(selector) ?? null;
  /** The column's scroller, the focus stop `l` moves the reader into, or null where no column
   *  is rendered. */
  const paneScroller = () =>
    paneRef.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR) ?? null;
  /** Where the answer keys - Enter and 1-9 - act: the selected question's own card, not the
   *  whole column. The column of a question written as a decision block draws the whole live
   *  document, and `ProofDocument` hosts an answerable card for every open block of it
   *  (`ProofDocument.tsx`), so the first `[data-ask-option]` under the column is the first open
   *  block's, which is another question than the one the reader selected. Null where the
   *  selected row has no card drawn for it: an approval, whose column is the document's
   *  version and whose answer is the head's own Approve, a document whose block has not
   *  mounted its card yet, and every thread row, which asks nothing. Outside the column the
   *  keys act on the focused row, as all of them do. */
  const answerHand = () =>
    keysOnShownRow
      ? paneSelection.id === undefined
        ? null
        : (paneRef.current?.querySelector<HTMLElement>(
            `[data-ask-card="${CSS.escape(paneSelection.id)}"]`
          ) ?? null)
      : focusedRow();
  /** Every control `selector` names in the hand's own question, in the order it draws them, and
   *  none of another question's: the card of a question written as a decision block holds the
   *  whole live document under its own options (`AskBody`'s document panel), and every other
   *  open block of that document hosts a card of its own in there, whose options and answer box
   *  are that block's. In the list the hand is the row, whose own card is the first one in it. */
  const answerHandControls = (selector: string): HTMLElement[] => {
    const hand = answerHand();
    if (hand === null) return [];
    const card = hand.matches("[data-ask-card]")
      ? hand
      : hand.querySelector<HTMLElement>("[data-ask-card]");
    return [...hand.querySelectorAll<HTMLElement>(selector)].filter(
      (found) => card === null || found.closest("[data-ask-card]") === card
    );
  };
  const inAnswerHand = (selector: string) => answerHandControls(selector)[0] ?? null;
  // The bar is reached through its own ref, which holds wherever the header draws it.
  const bulkPicker = () => bulkBarRef.current?.querySelector<HTMLElement>(BULK_PICKER_SELECTOR);
  // Which row `h` was pressed on, so Escape from the bulk picker - which sits above the bands and
  // has no row to fall back through - is one level out rather than a dead end.
  const pickerOrigin = useRef<string | null>(null);
  useKeymapScope(keymapScope);
  useKeymap(keymapScope, [
    // Movement is what the arrow keys are for; a palette row that moves the cursor helps nobody.
    // With the reading column on, movement is the selection's: the column follows it, and the
    // focus stays where the reader left it in the list. Either way the reader is somewhere else.
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next row",
      palette: false,
      run: () => move(1),
      when: () => rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous row",
      palette: false,
      run: () => move(-1),
      when: () => rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "arrows",
      keys: ["ArrowDown", "ArrowUp"],
      label: `Next / previous row while ${arrowsWhen}`,
      run: (event) => move(event.key === "ArrowDown" ? 1 : -1),
      when: arrowsMove,
    },
    {
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      // Below the split width with no row open, the focused row holds no answer box: Enter opens
      // its reading view, the keyboard's way to the pick a click makes, and the box is there.
      label: mode === "list" ? "Open the focused row" : `Answer the ${acted} ask`,
      run: () => {
        if (mode === "list") {
          openFocused();
          return;
        }
        // The answer box stands in place in every ask body (`ask-body/AskBody.tsx`), the compact
        // one a decision block hosts among them, so Enter puts the caret in it.
        inAnswerHand("[data-ask-answer]")?.focus();
      },
      // Enter is the list's key: it carries the reader from the row they are on into the
      // column's answer box. Everywhere else the key belongs to the control that holds the
      // focus - the card's own `Ask back instead` or an option inside the column, a row's owner
      // link, a band's fold, the bulk-snooze bar, a filter control - and the registry's handler
      // calls `preventDefault` for every binding that fires, so a binding that claimed the key
      // there would press nothing. It fires from a row itself, and with the focus on nothing
      // (`document.body`), where a reader who has pressed no key yet stands. `h` stands down
      // inside an ask card for the same reason (`outsideAskCard`). Below the split width the row
      // is hidden with the list once its view is open, and the view's scroller, where the pick
      // left the focus, stands in for it: the strip's Back beside it keeps its own Enter.
      when: () =>
        mode === "list"
          ? focusedRow() !== null
          : keysOnShownRow
            ? (focusedRow() !== null ||
                document.activeElement === document.body ||
                (mode === "reading" && document.activeElement === paneScroller())) &&
              inAnswerHand("[data-ask-answer]") !== null
            : inAnswerHand("[data-ask-answer]") !== null,
    },
    {
      // Ticks the option where it stands; the focus stays where it was. Below 1280 px with no
      // row open the focused row draws no options, so the key opens the row's reading view in
      // the list's place at that option (`openFocused`), which moves the reader.
      effect: mode === "list" ? "moves the reader" : "moves nothing",
      id: "option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: `Select option 1–9 of the ${acted} ask`,
      run: (event) => {
        const index = Number(event.key) - 1;
        if (mode === "list") {
          if (focusedAskWithOptions() !== undefined) openFocused({ index, kind: "option" });
          return;
        }
        answerHandControls("[data-ask-option]")[index]?.click();
      },
      when: () =>
        mode === "list"
          ? focusedAskWithOptions() !== undefined
          : inAnswerHand("[data-ask-option]") !== null,
    },
    {
      effect: "moves the reader",
      id: "open",
      keys: "o",
      label: "Open the row's issue, document or thread",
      run: () => {
        const owner = inHand("[data-inbox-owner]");
        const row = handRow();
        // On the phone layout with no row open, a row's key opens the row in place on a plain
        // click (`PhoneRowKey`), and a script's click is one. `o` is the way to the issue,
        // document or thread itself, as it is beside the column, so it follows the link rather
        // than clicking it: a question's in the app, as its link does, and a thread's as the
        // page its link names (`ref`), which an Agent row, drawing no key, has too: its
        // session's live view.
        if (mode === "list" && row?.kind === "thread") {
          window.location.assign(row.thread.ref);
          return;
        }
        if (mode === "list" && owner instanceof HTMLAnchorElement) {
          navigate(owner.getAttribute("href") ?? "");
          return;
        }
        owner?.click();
      },
      when: () =>
        inHand("[data-inbox-owner]") !== null || (mode === "list" && handRow()?.kind === "thread"),
    },
    {
      // Copies the reference where the row in hand draws a copy control, and moves nobody.
      // Below the split width with no row open the list draws the phone rows, which carry no
      // copy control of their own (`PhoneRows.tsx`): there the key opens the row's reading view
      // in the list's place at the view's own Copy reference (`openFocused`), on a thread row
      // that has a reference as on an ask's, which moves the reader. The effect is read at the
      // press, so each press declares what it does.
      get effect(): ShortcutEffect {
        return mode === "list" && inHand(COPY_REF_SELECTOR) === null
          ? "moves the reader"
          : "moves nothing";
      },
      id: "copy-ref",
      keys: "y",
      // An Agent row has no reference of its own - its thread is a message to a session - so
      // it draws no copy control and this stands down on it.
      label: `Copy the ${acted} row's reference`,
      run: () => {
        // A phone row draws no Copy reference: the row's reading view does, in its head.
        if (mode === "list") {
          openFocused({ kind: "copy-ref" });
          return;
        }
        const copy = inHand(COPY_REF_SELECTOR);
        if (copy !== null) reach(copy, (control) => control.click());
      },
      when: () => {
        if (mode !== "list") return inHand(COPY_REF_SELECTOR) !== null;
        const row = handRow();
        return (
          row !== undefined &&
          (row.kind === "ask" || threadReferenceRoute(row.thread) !== undefined)
        );
      },
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back to the row, then clear the focused row",
      run: () => {
        // From the reading column, Escape is the way back to the row the reader came from: `l`
        // recorded that row, which is not the selected one whenever `j` moved the selection
        // without moving the focus. Every other way in records nothing, or the row the column
        // is showing, and returns, as it always has, to that row. `paneWayBack` is both of
        // those, and the `when` below asks it the same question, so the key never fires on a way
        // back the run then cannot find.
        if (mode === "columns" && focusInPane()) {
          paneWayBack()?.focus();
          return;
        }
        const row = rowAround(document.activeElement);
        if (row === focusedRow()) {
          row?.blur();
        } else {
          row?.focus();
        }
      },
      // Both ways back are tested, because either can be the only one left. The column keeps a
      // question whose row the typed text hides while the reader has an unsent answer in it
      // (`pane-selection.ts`'s `paneAsk`), and there the row `l` was pressed on is the way out,
      // the selected row having none; every other way into the column records no row, and there
      // the selected row is the way out. With only the selected row tested, Escape in a column
      // held open over a hidden row would match no binding and do nothing.
      //
      // Below the split width a row's reading view hides the list, so there is no row to come
      // back to: `leave-reading` below is that width's Escape, and this one stands down there.
      when: () =>
        mode !== "reading" &&
        (rowAround(document.activeElement) !== null ||
          (mode === "columns" && focusInPane() && paneWayBack() !== null)),
    },
    {
      // Below the split width the reading view stands in the list's place, so one level out of
      // it is the list, at the row the reader left (`pane-selection.ts`). In the answer box, a text
      // input or the document's editor Escape is that field's own, and leaving the whole view
      // from there would be a bigger move than the reader pressed for; the card's frame head -
      // Snooze, Priority, Dismiss, the "⋯" - carries the Inbox's own controls for the row and
      // takes no typed text, so Escape there is the way back to the row, as it was from the
      // loose head line the frame head took over (the design's Part 2, 9.2; step 9's review,
      // fix 5). Inside the question's card - an option, a button - one level out is the view
      // itself, its scroller, where the next Escape is the list: the options the reader picked
      // are the card's own state, and closing the view would drop them. Registered ahead of
      // `clear-selection`, so the marks the bulk bar holds outlast it. Not a palette row, for
      // the reason `clear-selection` gives.
      effect: "moves the reader",
      id: "leave-reading",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list",
      palette: false,
      run: () => {
        if (outsideAskCard() || inAskCardHead()) {
          paneSelection.close();
          return;
        }
        paneScroller()?.focus();
      },
      when: () =>
        mode === "reading" &&
        !takesTypedText(document.activeElement) &&
        document.activeElement?.matches(BULK_PICKER_SELECTOR) !== true &&
        (outsideAskCard() || inAskCardHead() || paneScroller() !== null),
    },
    {
      // The column is the other half of the page, and `l` is the step into it: the scroller
      // takes the focus, and the browser scrolls it on the arrow keys, Page Up, Page Down,
      // Space, Home and End from there.
      effect: "moves the reader",
      id: "read-pane",
      keys: "l",
      label: "Move the focus into the reading pane",
      run: () => {
        // The record Escape reads, written only where no record stands. It names the row the
        // reader came from - the one holding the focus, or the selected one where the focus is
        // on nothing (`document.body`, where a reader who has pressed no key yet stands) or on
        // something that is not a row, which includes a press from inside the column itself.
        //
        // A press with a record standing writes nothing, whether the reader is in the column
        // already or on the body an unmount inside the column dropped their focus to: both
        // would write the row the column is showing, or null, over the row the reader actually
        // came from, which is the row Escape owes them. So the key leaves a standing record
        // exactly as a click back into the column does, and the two ways back in agree.
        if (paneReturn.current === null) {
          paneReturn.current =
            focusedRow()?.dataset.inboxRow ?? paneSelection.selectedRow()?.dataset.inboxRow ?? null;
        }
        paneScroller()?.focus();
      },
      // One test for all three cases the key does nothing in: in the drawer, and below the split
      // width with no row open, the keys act on no row shown (`mode` is `cards` or `list`), and
      // with no row selected no column is rendered at all, so `paneRef.current` is null and there
      // is no scroller under it.
      when: () => keysOnShownRow && paneScroller() !== null,
    },
    {
      // Marking walks the list with the row in hand, as `j`/`k` do, so it is no palette row. It
      // ticks the row where the focus already is.
      effect: "moves nothing",
      id: "select",
      keys: "x",
      label: `Select or deselect the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow();
        if (id !== undefined) onMark(id);
      },
      when: () => markableRow() !== undefined,
    },
    {
      // The row goes, and the selection and the column with it to the next row.
      effect: "moves the reader",
      id: "dismiss",
      keys: "e",
      // The row goes out of the Inbox, and in the Dismissed view back into it; the selection then
      // moves to the next row, as it does after a snooze. An Ask or an Approval row has no
      // Dismiss, so the key does nothing on one.
      label: showDismissed
        ? `Move the ${acted} thread back to the Inbox`
        : `Dismiss the ${acted} thread`,
      run: () => {
        const named = dismissableRow();
        if (named !== undefined) dismissRows([named]);
      },
      // Not from inside an ask the reader is answering, the rule `h` holds to: the card's own
      // controls are not the list's, and a typed `e` belongs to whatever holds the focus.
      when: () => dismissableRow() !== undefined && (!keysOnShownRow || outsideAskCard()),
    },
    {
      effect: "moves the reader",
      id: "snooze",
      keys: "h",
      // One key for both: with rows marked it is the whole selection, otherwise the row in hand.
      label: "Snooze the focused ask, or every selected ask",
      run: () => {
        if (selectedAsks.length > 0) {
          bulkPicker()?.focus();
          return;
        }
        if (mode === "list") {
          openFocused({ kind: "snooze" });
          return;
        }
        // The short row carries no Snooze of its own: the reading column's head does, for the
        // row it is showing.
        const snooze = inHand(SNOOZE_SELECTOR);
        if (snooze !== null) reach(snooze, (control) => control.focus());
      },
      // The selection's key works from wherever marking leaves the reader - a row, the checkbox
      // they just ticked, the bar - but not from inside an ask they are answering: an option
      // radio takes no typed text, so the registry passes the key through, and the card's own
      // controls are not the list's. The issue page withholds its writing keys the same way.
      // Inside the column that rule covers the lone Snooze too, the card there being the
      // column's own.
      when: () =>
        (selectedAsks.length > 0 && outsideAskCard()) ||
        (mode === "list" && focusedAskToSnooze()) ||
        (inHand(SNOOZE_SELECTOR) !== null && (!keysOnShownRow || outsideAskCard())),
    },
    {
      effect: "moves the reader",
      id: "back-from-bulk",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the bulk snooze picker",
      run: () => {
        // With every marked row gone there is no row to return to, so the bar itself is the
        // level out: it holds the count and the way to clear it.
        (mode === "reading"
          ? (paneScroller() ?? bulkBarRef.current)
          : (originRow(pickerOrigin.current) ?? rows()[0] ?? bulkBarRef.current)
        )?.focus();
      },
      when: () => document.activeElement?.matches(BULK_PICKER_SELECTOR) === true,
    },
    {
      // The bar goes with the selection, and the focus with it where the reader stood in it.
      effect: "moves the reader",
      id: "clear-selection",
      keys: "Escape",
      // Escape is one level out, and the selection is the outermost thing a row press made:
      // `back` takes the reader off the row first, and this clears what they marked. It is
      // offered exactly while the bar's Clear is, a pick in flight and a refusal the reader has
      // since unticked the rows of included - the keyboard that raised them dismisses them. Not a
      // palette row: in the palette Escape closes the palette, so the row would name a key that
      // does something else there.
      label: "Clear the selection",
      palette: false,
      run: clearSelection,
      // A popover of the bar's takes Escape first: one press closes it, and dropping what the
      // reader marked at the same time would be two undos for one key.
      when: () => focusedRow() === null && bulkBarShown && !barOpen,
    },
    {
      // The box is one key away from anywhere on the page, and `f` is not `inEditable`: inside
      // the box itself a `search` input takes typed text (`keymap.ts`'s `TEXT_INPUT_TYPES`), so
      // the registry passes the key through and the reader types an `f` rather than re-focusing
      // what they are already in. A reading view below the split width hides the box with the
      // list. On a phone the bar draws the box only while it is open, and `f` opens it once the
      // Inbox has loaded and drawn the bar.
      effect: "moves the reader",
      id: "search",
      keys: "f",
      label: "Search asks",
      run: () => {
        if (searchRef.current === null) openPhoneSearch();
        else searchRef.current.focus();
      },
      when: () =>
        (searchRef.current !== null || (phonePage && inbox.isSuccess && viewer !== undefined)) &&
        mode !== "reading",
    },
    {
      // Escape is one level out, and out of the box is the list: the row the column is showing
      // on the page, and the first row in the drawer, where nothing is selected. It is offered
      // only while the focus is in the box, so the three Escapes above are untouched - `back`
      // and `back-from-bulk` both answer false there, and `clear-selection` is not `inEditable`
      // at all - and the drawer's own Close waits its turn, the Inbox's registration being the
      // first of the scope to match (`keymap.ts`'s `resolve`).
      effect: "moves the reader",
      id: "leave-search",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the search box",
      run: () => (paneSelection.selectedRow() ?? rows()[0])?.focus(),
      when: () => searchRef.current !== null && document.activeElement === searchRef.current,
    },
  ]);

  if (inbox.isPending || whoAmI.isPending) {
    return <LoadingSkeleton label="Loading your inbox" />;
  }
  if (inbox.isError || viewer === undefined || place === undefined) {
    return <p className={dangerText}>Could not load your inbox.</p>;
  }

  // Which row the list holds in place while the server moves the list under it: the row the
  // reader's hand is on (focus or pointer), with or without the reading column. A row the
  // column is merely showing is not held - the Inbox selects the first row for the reader the
  // moment it opens, and a question the server withdraws, resolves or answers elsewhere must
  // not stay in the list on the strength of a selection nobody made. What the column does with
  // a selected question the server takes away is `paneRow` (`pane-selection.ts`). A row the
  // reader dismissed under their own hand is not held either: they asked for it to go, as they
  // do by answering one, so it goes at once and the next row takes its place.
  //
  // The hold is told which rows the typed text excludes rather than being handed the narrowed
  // list: a row the reader's own typing drops must go at once, even with the pointer resting on
  // it, so it is not "seen" here at all and there is nothing to hold. The words are tested only
  // where they can have dropped it: on a row the list did not hold at its last render, or once
  // the reader's words have changed since. A row held under the words the reader still has stays
  // held though the server changes the text they search, since only the reader's own typing
  // drops a row at once. A row the server stopped sending is held exactly as it is today.
  const handId = anchor?.id;
  const typed = words.join(" ");
  const heldBefore = heldUnder.current;
  const heldUnderWords =
    heldBefore !== undefined && heldBefore.id === handId && heldBefore.words === typed;
  const seen =
    handId === undefined || handId === answered.current || dismissedHere(handId)
      ? undefined
      : presented.current.find(
          (placed) =>
            rowId(placed.row) === handId &&
            (heldUnderWords || matchesInboxSearch(placed.row, words))
        );
  const listed = seen === undefined ? undefined : byId.get(rowId(seen.row));
  const nowBand =
    listed === undefined
      ? undefined
      : bands.find(({ rows: banded }) => banded.includes(listed))?.key;
  // A held row dropped from the list is drawn as its candidate, the row as the Inbox holds it
  // now, so a pick in it shows there.
  const held = heldRow(
    seen,
    listed,
    seen === undefined || listed !== undefined
      ? undefined
      : candidates.find((row) => rowId(row) === handId),
    nowBand
  );
  heldUnder.current = held === undefined ? undefined : { id: rowId(held.row), words: typed };

  // The filtered agent as its asks wrote it (the title it stamped, its attribution), or only its
  // id when none of its asks is listed; either way its registry title names it when listed.
  // Without the filter, `fromAgent` is every row, so it names no agent.
  const agentAuthor = agent === undefined ? undefined : fromAgent[0]?.author;
  const agentSubject =
    agent === undefined
      ? undefined
      : agentAuthor === undefined
        ? { sessionId: agent, storedTitle: undefined }
        : { actor: agentAuthor };
  const agentTitle = agentSubject === undefined ? undefined : agentText.part(agentSubject);
  // The clear-filter link keeps its own text and name; the agent's live link sits beside it.
  // `whitespace-pre` keeps the space before an attribution suffix, which a flex item would drop.
  const agentChip =
    agentSubject === undefined ? undefined : (
      <AgentName
        {...agentSubject}
        className="flex items-center whitespace-pre"
        control={(name) => (
          // A push, as following a link does, so the browser's Back puts the filter back. The
          // entry it pushes keeps whether the column picked the row by itself, but it is no
          // row's opening (`inboxOverList`): a row opened below the split width, the window
          // widened and the filter cleared, the view's Back still leaves in one step.
          <Link
            aria-label="Clear agent filter"
            className="inline-flex min-h-11 items-center rounded-full"
            state={
              inboxEntryState(entryState).inboxDefaultPick === true
                ? { inboxDefaultPick: true }
                : undefined
            }
            to={buildInboxPath({ assignees: filter.assignees, item: filter.item, q: filter.q })}
          >
            <LabelPill selected>
              Asks from {name}
              {filter.section === "needs-you" ? " waiting on you" : ""} · clear
            </LabelPill>
          </Link>
        )}
        kind="control"
        unnamedAs={ASK_CARD_WORDS.unnamed_agent}
      />
    );

  // The bar outlives an empty list: a pick that empties this view leaves its write in the air, and
  // the refusal that comes back has to land somewhere the reader can see.
  const bulkBar = bulkBarShown ? (
    <BulkBar
      all={allRows}
      askCount={selectedAsks.length}
      barRef={bulkBarRef}
      onClear={clearSelection}
      onDismiss={dismissPick}
      onPick={(until) => {
        const ids = [...selectedAsks];
        for (const id of ids) markOwnWrite(id, true);
        void snoozePick(until).finally(() => {
          for (const id of ids) markOwnWrite(id, false);
        });
      }}
      onPickerFocus={(from) => {
        pickerOrigin.current = rowAround(from)?.dataset.inboxRow ?? null;
      }}
      onSelectAll={selectAll}
      pending={bulkSnoozing}
      refusal={snoozeRefusal}
      show={show}
      threadCount={selectedThreads.length}
    />
  ) : null;
  // The box above the bar's own fields, on a line of its own so the fields it searches stay
  // readable in its placeholder at a phone's width. Its classes are the Agents page's own field,
  // the 44 px tap target included, plus the focus ring `inputClasses` does not carry: `f` lands
  // the focus here, and a reader who arrived by key must see where they are. The cap is said in
  // the title rather than enforced by a `maxLength`, so `capSearchQuery` in the change handler
  // is the one rule that cuts what is written and what is filtered by.
  const searchBox = (
    <input
      aria-label="Search asks"
      className={`min-h-11 min-w-0 flex-1 basis-64 rounded-lg border px-3 py-2 text-sm outline-none focus-visible:ring-2 ${inputClasses(true)} ${focusVisibleRing}`}
      onChange={(event) => typeQuery(event.target.value)}
      placeholder="Issue, title, question or author"
      ref={placeSearchBox}
      title={`At most ${SEARCH_QUERY_MAX} characters`}
      type="search"
      value={filter.q ?? ""}
    />
  );
  // The bar's fields and the tokens change the same two parts of the address.
  const changeAssignees = (next: readonly string[] | undefined) =>
    changeFilter({ ...filter, assignees: next });
  const changeFilters = (next: InboxFilters) =>
    changeFilter({ ...filter, filters: Object.keys(next).length === 0 ? undefined : next });
  const filterTokens = (
    <InboxFilterTokens
      agentToken={agentChip}
      assignees={filter.assignees}
      filters={filters}
      onAssigneesChange={changeAssignees}
      onClearAll={() =>
        changeFilter({
          ...filter,
          agent: undefined,
          assignees: undefined,
          filters: undefined,
          section: undefined,
        })
      }
      onFiltersChange={changeFilters}
    />
  );
  // The link to the answers page as the head's one row draws it, at the middle widths where
  // the page draws no heading of its own (`app.tsx`'s `InboxPage`): one control of that row,
  // at the height every control on it keeps under a finger. On the phone the bar's options
  // hold a link of their own, inside a panel that is no row of controls.
  const answersLink = (
    <Link
      className={`inline-flex min-h-11 shrink-0 items-center text-sm ${linkText} ${linkHoverText}`}
      to={ANSWERS_PATH}
    >
      Answered by you
    </Link>
  );
  const blockedLine =
    agent === undefined && !showDismissed ? (
      <BlockedOnYou
        asks={adoptedInbox ?? []}
        credentialRequests={credentials.requests}
        variant={tightPage ? "control" : "banner"}
        viewer={viewer}
      />
    ) : null;
  const inboxBar = (
    <InboxBar
      filters={filters}
      lead={tightPage ? searchBox : undefined}
      markAll={markAll}
      onAssigneesChange={changeAssignees}
      onFiltersChange={changeFilters}
      onPopoverOpenChange={setOpenPopover}
      rows={candidates}
      selection={selection}
      tokens={phonePage ? null : filterTokens}
      trail={
        tightPage ? (
          <>
            {blockedLine}
            {answersLink}
          </>
        ) : undefined
      }
      view={{
        group: groupBy,
        onGroupChange: (next) => changeFilter({ ...filter, group: next }),
        onShowChange: (next) =>
          changeFilter({ ...filter, show: next === "dismissed" ? "dismissed" : undefined }),
        onSortChange: (next) => changeFilter({ ...filter, sort: next }),
        onThreadOrderChange: setThreadOrder,
        show,
        sort,
        threadOrder,
      }}
      viewer={viewer}
    />
  );
  // Everything above the list, the same whether or not any band has a row, and a sibling of the
  // scrolling list rather than an item in it: the bar stays put while the rows move. On a phone
  // it is one bar of 44 px (`PhoneInboxBar`), whose options hold the link, the bar's fields and
  // its controls, so the first row starts under that one line. The filter tokens stand under it,
  // outside the options: a narrowed list says so whether or not the options are open.
  //
  // At the middle widths it is one row too (`tightPage`, spec R2 v12): the search box, the
  // bar's own controls, the Blocked line as a control and the link, all on the bar's row, with
  // no page title above it. That row and the 8 px under it are the whole head, so the card
  // beside the list and the list's first row each start within 128 px of the window's top.
  const header = phonePage ? (
    <div>
      <PhoneInboxBar
        count={inboxCount}
        onCloseSearch={() => {
          typeQuery("");
          setPhoneSearching(false);
        }}
        onOpenSearch={openPhoneSearch}
        options={
          <>
            <Link className={`inline-flex text-sm ${linkText} ${linkHoverText}`} to={ANSWERS_PATH}>
              Answered by you
            </Link>
            {inboxBar}
          </>
        }
        searchBox={searchBox}
        searching={phoneSearching}
      />
      <div className="pb-2 empty:hidden">{filterTokens}</div>
      <CredentialRequestsSection credentials={credentials} />
    </div>
  ) : tightPage ? (
    <div className="space-y-2">
      <CredentialRequestsSection credentials={credentials} />
      {inboxBar}
    </div>
  ) : (
    <div className="space-y-4">
      <CredentialRequestsSection credentials={credentials} />
      {/* The box narrows the same list the bar's fields narrow, so it stands with them, above
          the chrome that opens them. */}
      <div className="flex flex-wrap items-center gap-2">{searchBox}</div>
      {inboxBar}
      {blockedLine}
    </div>
  );
  // What the reader's own writes left to say, and the marks they hold: a dismiss the server
  // refused - the rows are back where they were, and the page says so here, because the control
  // that sent it was on a row this write had already taken off the page - and the bulk bar. A
  // sibling of the header rather than part of it, so the reading view below the split width,
  // which hides the header with the list, still shows both where the reader is: a Dismiss pressed
  // in the view's head is refused there, and `h` with rows marked reaches the bar's Snooze.
  const notices = (
    <>
      {dismissWrite.refusal === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-inbox-dismiss-refused="" role="alert">
          {dismissWrite.refusal}
        </p>
      )}
      {bulkBar}
      {/* Always mounted, and empty while there is nothing to say, so a screen reader hears the
          line as it appears; empty, it takes no room. */}
      <p
        className={`text-sm empty:sr-only ${textMutedOnCanvas}`}
        data-inbox-row-left=""
        role="status"
      >
        {rowLeft ? "This item left your Inbox." : null}
      </p>
    </>
  );

  // Two columns from the split width, the reading column to the right of the list, each
  // scrolling in itself inside the height the page gives them (`app.tsx` makes the Inbox page
  // fill the viewport here). Below it, on the phone layout, a row the reader opened is read in
  // place of the list and its header, under the view's own strip, in a box that scrolls in
  // itself for the same reason (`useInboxFillsViewport`); the list and the header stay mounted,
  // hidden, so the reader comes back to them as they left them.
  //
  // One root, selection or none: the column is what appears and disappears beside the list,
  // never the list itself. A selection empties for a commit whenever the selected row leaves
  // the rendered bands - the reader's own bulk snooze of that row does it, before the effect
  // above hands the selection on - and a root that changed shape there would have React
  // unmount the whole list, taking the keyboard's focus, the bulk bar and every row's state
  // with it and mounting a fresh one a commit later.
  const page = (listColumn: ReactNode, subject: InboxListRow | undefined): ReactNode => {
    const readingView = mode === "reading" && subject !== undefined;
    // The row's reading pane: the same one beside the list and in the reading view.
    const readingPane =
      subject === undefined ? null : (
        <ReadingPane
          onAnswered={recordAnswered}
          onAssignWrite={markOwnWrite}
          onSnoozeLive={onSnoozeLive}
          row={subject}
          viewer={viewer}
        />
      );
    return (
      // Every card this list draws - in the column or the reading view, and in a row of the
      // drawer - holds its own hand-on here while the server decides it (`hand-on-live.ts`), the
      // decision block the column draws through the document page included, which no prop of
      // this list reaches.
      <AskHandOnLiveContext value={onHandOnLive}>
        {/* Every thread this list draws - in the column or the reading view, and in a card of
            the drawer - draws its own Dismiss from here (`DismissControl`). */}
        <RowDismissContext
          value={{
            dismiss: (named) => dismissRows([named]),
            pending: dismissWrite.pending,
            show,
          }}
        >
          <div
            className={
              mode === "columns" || readingView
                ? `flex min-h-0 flex-1 flex-col ${tightPage ? "gap-2" : "gap-4"}`
                : phonePage
                  ? undefined
                  : "space-y-4"
            }
          >
            <div hidden={readingView}>{header}</div>
            {notices}
            {mode === "columns" ? (
              // The list column at the width the reader set and the pane taking all the width it
              // leaves, each held to its minimum (`columnTemplate`); the divider is the column
              // between them and takes its own.
              //
              // One row, `minmax(0, 1fr)`: an implicit `auto` row is as tall as the taller
              // column, so a long document in the pane would make the row - and with it both
              // columns' boxes - taller than the page, and neither column would scroll in
              // itself. The page would scroll instead, which is how the pane came to show a
              // document's top however far down it the reader's section sat.
              <div
                className="grid min-h-0 flex-1"
                style={{
                  gridTemplateColumns:
                    subject === undefined ? "minmax(0, 1fr)" : columnTemplate(listWidth),
                  gridTemplateRows: "minmax(0, 1fr)",
                }}
              >
                {listColumn}
                {subject === undefined ? null : (
                  <>
                    <PaneDivider onWidthChange={setListWidth} width={listWidth} />
                    {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only reads where the focus has already gone, so the column needs no role of its own. */}
                    <div className="min-h-0 min-w-0" onBlur={forgetPaneReturn} ref={holdPane}>
                      {readingPane}
                    </div>
                  </>
                )}
              </div>
            ) : (
              <>
                <div hidden={readingView}>{listColumn}</div>
                {readingView ? (
                  <PhoneReadingView
                    more={phoneMore}
                    onBack={paneSelection.close}
                    row={subject}
                    steps={{
                      // The rows the selection's own step goes to, so an arrow is enabled
                      // exactly where it moves (`PaneSelection.neighbour`).
                      next:
                        paneSelection.neighbour(1) === undefined
                          ? undefined
                          : () => paneSelection.step(1),
                      previous:
                        paneSelection.neighbour(-1) === undefined
                          ? undefined
                          : () => paneSelection.step(-1),
                    }}
                    viewRef={holdPane}
                  >
                    {readingPane}
                  </PhoneReadingView>
                ) : null}
              </>
            )}
          </div>
        </RowDismissContext>
      </AskHandOnLiveContext>
    );
  };

  if (shown.length === 0 && held === undefined) {
    const emptyMessage = emptyStateMessage({
      agent,
      agentTitle,
      credentials,
      selection,
      show,
      viewer,
      words,
    });
    // Nothing to read, so nothing to select and no column beside the list. The one question that
    // outlives every row is the one the column is keeping for an unsent answer, and it keeps
    // its column here too: the reader's text is in it.
    presented.current = [];
    const empty = (
      <div data-testid="inbox-list">
        {emptyMessage === undefined ? null : (
          <EmptyState label="Inbox empty state" message={emptyMessage} />
        )}
      </div>
    );
    return page(empty, paneSelection.showing([]));
  }

  // The held row is drawn in the band the reader saw it in, after the row it then followed.
  // A band the held row has left is empty, and an empty band has nothing to head.
  const drawn = bands
    .map((band) => {
      const banded = withHeld(
        band.rows.filter((row) => rowId(row) !== (held === undefined ? "" : rowId(held.row))),
        held?.group === band.key ? held.row : undefined,
        presented.current
      );
      return { band: { ...band, rows: banded }, rows: drawnIn(band.key, banded) };
    })
    .filter(({ band }) => band.rows.length > 0);
  /** Which turn band a row is drawn in: the held row's is the one the reader saw it in. */
  const sectionDrawn = (row: InboxListRow): InboxSection =>
    held !== undefined && rowId(held.row) === rowId(row)
      ? held.section
      : (sectionOf(row, place) ?? "human");
  presented.current = drawn.flatMap(({ band, rows: visible }) =>
    visible.map((row) => ({ group: band.key, row, section: sectionDrawn(row) }))
  );
  // Every row the bands hold, a folded one's included: `?item=` naming a row the reader deferred
  // opens that band rather than being read as an address this list cannot answer.
  const listedRows: PlacedRow[] = drawn.flatMap(({ band }) =>
    band.rows.map((row) => ({ group: band.key, row, section: sectionDrawn(row) }))
  );
  // Names are read off the rows as they render - band by band, top to bottom - so "ask 2 of 2"
  // never sits above "ask 1 of 2", and a twin folded away leaves the row on screen with the
  // short name rather than a count of something the reader cannot see.
  const ordinals = askOrdinals(
    presented.current.flatMap(({ row }) => (row.kind === "ask" ? [row.ask] : []))
  );
  const selectedRow = paneSelection.showing(listedRows);

  const renderRow = (bandKey: string, row: InboxListRow): ReactNode => {
    const id = rowId(row);
    const section = sectionDrawn(row);
    const onRelease = held !== undefined && rowId(held.row) === id ? release : undefined;
    const shared = {
      group: bandKey,
      marked: marked.has(id),
      onMark,
      onRelease,
      ordinal: row.kind === "ask" ? ordinals.get(row.ask.id) : undefined,
      row,
      section,
    };
    if (mode !== "cards") {
      const selectable = { ...shared, onSelect: openRow, selected: id === paneSelection.id };
      // The phone layout draws rows of its own (`PhoneRows.tsx`); beside the column, the short
      // rows of the list.
      if (phonePage) {
        return row.kind === "ask" ? (
          <PhoneAskRow {...selectable} ask={row.ask} key={id} />
        ) : (
          <PhoneThreadRow {...selectable} key={id} thread={row.thread} />
        );
      }
      return row.kind === "ask" ? (
        <AskShortRow {...selectable} ask={row.ask} key={id} />
      ) : (
        <ThreadShortRow {...selectable} key={id} thread={row.thread} />
      );
    }
    // In the drawer one row is open at a time, and that one alone is the card: every other row
    // is the short row the list draws, with its mark checkbox, so the reader can mark a row and
    // the bulk bar counts it (the design's Part 2, 9.1 and 10.1 row 1). A press opens a closed
    // row and closes the open one.
    if (id !== openInDrawer) {
      const openable = {
        ...shared,
        onSelect: (picked: string) => setOpenInDrawer(picked),
        selected: false,
      };
      return row.kind === "ask" ? (
        <AskShortRow {...openable} ask={row.ask} key={id} />
      ) : (
        <ThreadShortRow {...openable} key={id} thread={row.thread} />
      );
    }
    const closeIt = { ...shared, onSelect: () => setOpenInDrawer(undefined) };
    return row.kind === "ask" ? (
      <InboxCardRow
        {...closeIt}
        ask={row.ask}
        assignLive={assigning.has(row.ask.id)}
        key={id}
        onAnswered={recordAnswered}
        onAssignLive={onAssignLive}
        onSnoozeLive={onSnoozeLive}
        threadUpdatedAt={inbox.dataUpdatedAt}
        viewer={viewer}
      />
    ) : (
      <ThreadCardRow {...closeIt} key={id} thread={row.thread} />
    );
  };

  // One list, keyed by row id, with the band headings as items between the rows: a row that
  // changes band moves within the same parent, so React moves its node instead of remounting
  // it - its draft, selection, disclosures, and focus stay, and the viewport anchor can find it.
  //
  // One header, rows or none: what appears and disappears beside it is the list, never the
  // header itself, which `page` draws above the bands and above the empty state alike. That is
  // the rule the comment above `page` states for the columns root, and the header is under it
  // for the same reason - drawing the header inside each of those two trees would have React
  // unmount it on the letter that leaves nothing listed and mount a fresh one, taking the
  // search box out from under the reader's hand and their focus to `document.body` with it, so
  // the rest of the word, and the Backspace that would correct it, would reach the Inbox's own
  // single-key bindings instead of the box (INFRA-963).
  //
  // What the list is grouped by reaches every row through the context the row marks read, so a
  // row draws no mark the band over it already says (`RowMarks.tsx`'s `InboxGroupedByContext`).
  //
  // With the reading column beside it the list scrolls in itself rather than in the window,
  // so the two columns move independently; the anchor is given that same box, so a refetch
  // keeps the reader's row where it was in it. Without the column the rows scroll in whatever
  // the host gives (the drawer's own `aside`), and in the window when it gives nothing. The
  // scroller reaches 20 px left of the rows, into the page's own inset, so it does not clip
  // the press square of a row's checkbox (`MarkCheckbox`).
  const list = (
    <InboxGroupedByContext.Provider value={groupBy}>
      <div
        className={
          mode === "columns" ? "-ml-5 min-w-0 flex-1 overflow-y-auto pr-1 pl-5" : undefined
        }
        data-testid="inbox-list"
        ref={listScroller}
      >
        <ViewportAnchor
          className="space-y-4"
          group="data-inbox-section"
          item={ROW_ATTRIBUTE}
          ref={viewport}
          rootRef={listRef}
          scroller={mode === "columns" ? listScroller : scroller}
        >
          <ul className="space-y-3">
            {drawn.flatMap(({ band, rows: visible }, index) =>
              groupItems({
                folded: folded.has(band.key),
                // On a phone the first band draws no heading over the first row, which shows its
                // own band's marks; a folded first band keeps its heading, the way to open it.
                // At the middle widths the same holds, and for the head's own reason: that
                // heading is one 44 px control under a finger, and with it the list's first row
                // started 161 px below the window's top, past the 128 px spec R2 v12 holds it to
                // (c-fixes row 27). The bands below it keep their headings at every width.
                group:
                  (phonePage || tightPage) && index === 0 && !folded.has(band.key)
                    ? { ...band, label: undefined }
                    : band,
                held: folded.has(band.key) ? 0 : band.rows.length - visible.length,
                onShowMore: showMore,
                onToggleFold: toggleFold,
                renderRow: (row) => renderRow(band.key, row),
                rows: visible,
              })
            )}
          </ul>
          {/* The Dismissed view's own **Show more**: the next page of dismissals, read from the
            cursor the last page named, rather than rows this page is holding back. */}
          {threads.showMore === undefined ? null : (
            <button
              className={`min-h-11 rounded-lg border px-3 py-1.5 text-sm font-medium ${borderDefault} ${linkText} ${linkHoverText}`}
              data-inbox-show-more="dismissed"
              disabled={threads.showingMore}
              onClick={threads.showMore}
              type="button"
            >
              {threads.showingMore ? "Loading…" : `Show ${INBOX_DISMISSED_PAGE} more`}
            </button>
          )}
        </ViewportAnchor>
      </div>
    </InboxGroupedByContext.Provider>
  );

  // Nothing to read is nothing to select, so an empty list is the whole Inbox above, as it is
  // in the drawer. The one question that outlives every row is the one the column or the
  // reading view is keeping for an unsent answer, and `showing` hands that one back from an
  // empty list too, so it keeps its column there: the reader's text is in it.
  return page(list, selectedRow);
}
