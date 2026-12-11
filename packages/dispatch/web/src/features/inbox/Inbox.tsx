import {
  awaitsDecision,
  INBOX_DISMISSED_PAGE,
  INBOX_THREAD_KINDS,
} from "@legion/contracts/dispatch-api-constants";
import { hashKey, useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FocusEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { flushSync } from "react-dom";
import { Link } from "react-router-dom";

import {
  askThreadQuery,
  inboxQuery,
  inboxThreadsQuery,
  MY_ANSWERS_PAGE,
  myAnswersQuery,
  usersQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { AskRead, InboxRow, MyReplyRow } from "../../api/types";
import { ANSWERS_PATH } from "../../app-route-paths";
import type { BarActionProps } from "../../components/BarAction";
import { textGlyph } from "../../components/bar-look";
import { ControlRow } from "../../components/ControlRow";
import { type ControlSize, controlPadding } from "../../components/control-names";
import type { DisplayMenuProps, DisplayMenuSection } from "../../components/DisplayMenu";
import { EmptyState } from "../../components/EmptyState";
import {
  FIELD_CHOICE,
  FIELD_NOTE,
  FIELD_STILL_ROW,
  FieldFoot,
  FieldRowFace,
  FieldValue,
  fieldRowClass,
} from "../../components/field-list";
import type { FilterChip } from "../../components/filter-chips";
import {
  armAtRowMarks,
  armHandOff,
  firstFocusableIn,
  focusLost,
  focusOwnStop,
  pressMadeIn,
} from "../../components/focus-place";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
import { pillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { SearchBox } from "../../components/SearchBox";
import type { SegmentedControlProps } from "../../components/SegmentedControl";
import {
  focusListStop,
  landMarkedControl,
  SelectionBar,
  type SelectionOverflow,
  useLastMarkedPlace,
} from "../../components/SelectionBar";
import { TruncatedText } from "../../components/TruncatedText";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useIsHuman } from "../../hooks/useIsHuman";
import { holdFirstScreenWithoutContent } from "../../lib/browser-timings";
import {
  capSearchQuery,
  loadWholePage,
  useAddressNavigate,
  useNavigationState,
} from "../../lib/page-address";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { searchWords } from "../agents/agent-search";
import { AskHandOn } from "../ask-body/AskHandOn";
import { ASK_CARD_WORDS } from "../ask-body/ask-body-words";
import type { AskAnswered } from "../ask-body/ask-writes";
import { declineRefusal } from "../ask-body/DeclineControl";
import { CredentialRequestsSection } from "../credentials/CredentialRequestsSection";
import { type CredentialRequests, useCredentialRequests } from "../credentials/pending";
import { AgentName, useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import { isPlainClick } from "../refs/picture-lightbox";
import {
  buildReferencePath,
  INBOX_FILTER_VOCABULARY,
  INBOX_GROUP_BYS,
  INBOX_SORTS,
  type InboxGroupBy,
  type InboxShow,
  type InboxSort,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import {
  DIALOG_SCOPE,
  type KeyBinding,
  type KeymapScope,
  type ShortcutEffect,
  takesText,
  useKeymap,
  useKeymapScope,
} from "../shell/keymap";
import { closestMatching, focusedMatching, roveFocus, roveIndex } from "../shell/roving";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_TIGHT_HEAD_QUERY,
  useMediaQuery,
} from "../shell/useDialog";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import {
  defineSelectionKey,
  quotableSelection,
  quoteReplyKey,
  quoteSelection,
} from "../threads/quote-reply";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, useThreadOrder } from "../threads/thread-order";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { type HeldRetryRefusal, refusedRetryNote } from "../writes/useKeyedWrite";
import { AskCard } from "./AskCard";
import { askOwnerPath, inboxAskOwner } from "./AskOwnerLink";
import { replyRefusal } from "./AskThread";
import {
  AskAssignWritesContext,
  AskAssignWritesProvider,
  AssignToMe,
  useAskAssign,
} from "./AssignToMe";
import { formatAskAge } from "./ask-age";
import { ASK_CARD, inAskCardHead, outsideAskCard } from "./ask-card";
import { ASKING_BACK_SELECTOR, askCardActions, useAskCardKeys } from "./ask-card-keys";
import { askOrdinals } from "./ask-name";
import { InAskRowContext, useHeldRefusalOf, useInboxWrites } from "./ask-writes";
import { blockedOnYouText, needsYou, waitingOnHuman } from "./BlockedOnYou";
import { ComposeDialog } from "./ComposeDialog";
import { DismissControl, RowDismissContext } from "./DismissControl";
import { DismissedControl, DoneControl } from "./DoneControl";
import { DoneAskCard, DoneContext } from "./DonePane";
import {
  DISMISSED_SHORT_ROW_PX,
  DismissedWindow,
  type DismissedWindowHandle,
} from "./dismissed-window";
import { type DoneList, doneList, type Handled } from "./done";
import { DONE_WORDS } from "./done-words";
import { useDrawerRowLanding } from "./drawer-row-landing";
import { inboxEntryState } from "./entry-state";
import {
  ALL_GROUP_KEY,
  DIMENSION_LABELS,
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  group,
  type InboxFilters,
  type InboxGroup,
  inFieldFilter,
  LATER_GROUP_KEY,
  sortRows,
} from "./grouping";
import { GROUP_PAGE, groupItems } from "./InboxGroups";
import { type InboxRowProps, InboxRowShell, type ShortRowProps } from "./InboxRowShell";
import { useInboxOpenTiming } from "./inbox-open-timing";
import { buildInboxPath, type InboxRoute, useInboxRoute } from "./inbox-route";
import { EMPTY_ATTRIBUTE, LIST_ATTRIBUTE, ROW_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";
import { matchesInboxSearch } from "./inbox-search";
import {
  type AnsweredAsk,
  answeredReferenceRoute,
  type InboxListRow,
  rowApprovalGate,
  rowAuthor,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowType,
  rowUrgency,
  threadOwner,
  threadReferenceRoute,
} from "./list-row";
import { AnsweredMarkCheckbox, AskMarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
import { MARK_ALL_REFUSED_TEXT, MARK_ALL_STOPPED_TEXT, useMarkAllRead } from "./mark-all";
import { useMotionHold } from "./motion-hold";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";
import {
  focusEmptyList,
  InboxOwnSendContext,
  landWhereRowStood,
  placeAmongRows,
  useInboxOwnSend,
} from "./own-send-landing";
import { columnTemplate, PaneDivider, useListWidth } from "./PaneDivider";
import { PhoneInboxBar } from "./PhoneInboxBar";
import { type PhoneMore, PhoneReadingView } from "./PhoneReadingView";
import { PhoneAnsweredRow, PhoneAskRow, PhoneThreadRow } from "./PhoneRows";
import { type PlacedRow, usePaneSelection } from "./pane-selection";
import { PhoneBackButton, PhoneShape, phoneControl } from "./phone-controls";
import { useFoldedGroups } from "./preferences";
import { ReadingPane } from "./ReadingPane";
import { type HeadReviews, HeadReviewsContext, openPagePath } from "./ReadingPaneHead";
import {
  RowApprovalMark,
  RowAvatar,
  RowPriorityTag,
  RowStatusMark,
  RowUrgencyColumn,
} from "./RowMarks";
import {
  AnsweredQuestion,
  INBOX_CONTENT_TIMING,
  ownerPlace,
  RowKey,
  ShortensAway,
  ThreadWriterLine,
} from "./RowParts";
import {
  PANE_SCROLLER_SELECTOR,
  type ReadingViewTarget,
  useReadingViewLanding,
} from "./reading-view-landing";
import {
  BulkSnoozingContext,
  ROW_SNOOZE_SELECTOR,
  SnoozeControl,
  SnoozePick,
} from "./SnoozeControl";
import {
  EVERYONE_FILTER_VALUE,
  type InboxSection,
  inAssigneeFilter,
  isOwnList,
  sectionOf,
  sectionTitles,
  UNASSIGNED_FILTER_VALUE,
} from "./sections";
import { isSnoozed } from "./snooze";
import { ThreadRowCard } from "./ThreadRowCard";
import { ThreadTitle, UnreadMark } from "./ThreadTitle";
import { answerFailure, clarificationFailure } from "./useAskAnswerForm";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";
import { AskSnoozeContext, AskSnoozeWritesProvider, useAskSnooze } from "./useAskSnooze";
import { seedAskThreads } from "./useAskThreadRead";
import { useControlName } from "./useControlName";
import { dismissRow, type InboxDismissRow } from "./useInboxDismiss";
import { useInboxSelection } from "./useInboxSelection";
import { useInboxThreadRows } from "./useInboxThreadRows";
import { canListThreadRows } from "./write-scope";

/** One of the **Filter** panel's five controls that opens a popover of its own: one of the four
 *  filter fields, or the assignee control beside them. */
type InboxFilterPanel = InboxFilterField | "assignee";

/** **Mark all read**'s glyph, drawn before its words where **More** lists it. */
const MARK_ALL_GLYPH = textGlyph("✓");

/** **New message**'s glyph, drawn before its words and alone below 640 px of the bar's width,
 *  where its words stay its name. */
const NEW_MESSAGE_GLYPH = textGlyph("✎");

/** The size the Inbox draws its selection bar at, the comfortable one: the one value the bar
 *  takes (`SelectionBar`'s `size`) and its actions' chrome reads, so the two cannot drift apart. */
const BAR_SIZE: ControlSize = "comfortable";

/** The chrome of the selection bar's actions - **Select all**, **Clear selection** and the
 *  thread's **Dismiss** - in the recipe of the size the bar is drawn at (`BAR_SIZE`). */
const BAR_CONTROL_CLASS = `shrink-0 rounded-lg text-sm font-medium ${controlPadding[BAR_SIZE]} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

/** The property the Inbox's selection bar publishes its band under (`SelectionBar`'s
 *  `roomProperty`), on the page and in the drawer alike, and the one the list reads for the room
 *  after its last row (the list section's `pb-[var(--inbox-selection-bar-top,0px)]`). It is the
 *  Inbox's own rather than the bar's default, which the project List reads
 *  (`SELECTION_BAR_TOP_PROPERTY`): the drawer opened over the List covers the List's bar, so its
 *  list keeps no room for that bar, and the List keeps none for the drawer's. */
const INBOX_SELECTION_BAR_TOP_PROPERTY = "--inbox-selection-bar-top";

/** The values a field offers, in the order its control lists them: its vocabulary, the one the
 *  address keeps the field's values by (`INBOX_FILTER_VOCABULARY`). Project is the one field
 *  whose vocabulary is the workspace's, so it is read off the rows themselves. */
function fieldOptions(
  field: InboxFilterField,
  rows: readonly InboxListRow[],
  viewer: string,
  chosen: readonly string[]
): string[] {
  const vocabulary = INBOX_FILTER_VOCABULARY[field];
  let listed: readonly string[];
  if (vocabulary !== undefined) listed = vocabulary;
  else {
    const keys = new Set<string>();
    for (const row of rows) {
      const value = dimensionValue(row, field, viewer);
      if (value !== NO_FILTER_VALUE) keys.add(value);
    }
    listed = [...keys].sort((left, right) => left.localeCompare(right)).concat(NO_FILTER_VALUE);
  }
  // A value the address carries that this list has no row for is still a row of the control,
  // so the reader can always see what they are filtering by and switch it off.
  return [...listed, ...chosen.filter((value) => !listed.includes(value))];
}

/** What the Assignee row's value says (the panels design, 4.3): "You" for the reader's own list,
 *  the default, "Everyone" for the cleared filter, and each person picked, the reader as "You" and
 *  `unassigned` as "Unassigned", which the row cuts to "You +1" or "3 people" where they do not
 *  fit (`FieldValue`). */
function assigneeValue(selected: readonly string[], viewer: string): ReactNode {
  const words = selected.map((value) =>
    value === viewer ? "You" : value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value
  );
  return <FieldValue empty="Everyone" noun={["person", "people"]} values={words} />;
}

/** How the Inbox's **View** lays out its choices: each group behind its rows, the design's
 *  recommendation of question 5 of its section 14 (the panels design, 5). `list` draws every
 *  choice under its heading at once, the alternative. */
const VIEW_LAYOUT: "fields" | "list" = "fields";

/** How the list may be ordered, as the display menu names each choice. */
const SORT_LABELS: Record<InboxSort, string> = { ...DIMENSION_LABELS, newest: "Newest first" };

/** How the list may be banded, as the display menu names each choice. */
const GROUP_LABELS: Record<InboxGroupBy, string> = {
  ...DIMENSION_LABELS,
  none: "None",
  "waiting-on": "Waiting on",
};

/** A band as the list draws it, which each of its rows reads (`renderRow`): its key, and the
 *  words of its heading, undefined where the list draws no heading over it. */
type DrawnBand = Pick<InboxGroup, "key" | "label">;

/** The one band of a list with none, the Dismissed view's: no heading stands over its rows, so
 *  each of them wears every mark of its own. */
const UNBANDED: DrawnBand = { key: ALL_GROUP_KEY, label: undefined };

/** The choices of one display-menu section, in the order the menu lists them. */
function menuOptions<T extends string>(
  values: readonly T[],
  labels: Record<T, string>
): DisplayMenuSection["options"] {
  return values.map((value) => ({ label: labels[value], value }));
}

/** The value a display-menu section hands back, as one of the words that section lists, or
 *  undefined for anything else. A menu holds sections of unrelated unions at once, so its own
 *  value type is a plain `string`; this is where the page reads its own word back out of one. */
function pick<T extends string>(values: readonly T[], next: string): T | undefined {
  return values.find((value) => value === next);
}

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

const BULK_PICKER_ATTRIBUTE = "data-inbox-bulk-snooze";
const BULK_PICKER_MARKS: ListMarks = { trigger: { [BULK_PICKER_ATTRIBUTE]: "" } };
const PHONE_READING_STRIP = "[data-inbox-reading-bar]";
const PHONE_ITEM_CONTROLS = [
  "[data-inbox-back]",
  "[data-inbox-previous]",
  "[data-inbox-next]",
  "[data-inbox-more]",
];
/** The bulk bar's snooze picker, its list's trigger: `h` hands it focus and Escape takes it back
 *  to the list. */
const BULK_PICKER_SELECTOR = `[${BULK_PICKER_ATTRIBUTE}]`;

/** The row that holds keyboard focus itself — not one merely containing a focused control. */
function focusedRow(): HTMLElement | null {
  return focusedMatching(ROW_SELECTOR);
}

function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

/** The checkbox a row draws for its mark (`MarkCheckbox`), the one checkbox every row has. */
const MARK_SELECTOR = 'input[type="checkbox"]';

/** A short row's props as the compact row beside the reading column takes them (spec R15). */
interface CompactRowProps extends ShortRowProps {
  /** Whether a finger's plain tap on a link in the row's two lines - the key, a thread's subject,
   *  a reference or a picture in its text - opens the row rather than following the link, as the
   *  phone row's key opens its row below the split width (`PhoneRowKey`, spec R9): the 56 px row
   *  is then the link's 44 px target (WCAG 2.2's 2.5.8, an equivalent target), which is why those
   *  links keep their words' height under a coarse pointer (`[data-inbox-compact-row]
   *  [data-inbox-row-line] a[href]` in styles.css). The page's rows take it; the drawer's closed
   *  rows, which draw these same rows, leave their links to themselves. */
  tapOpensRow?: boolean;
}

/**
 * The compact row every short row draws beside the reading column (spec R15; the panels design,
 * 18.2): 56 px whichever pointer it is under, with no gap to the row above, in two lines.
 *
 * - **Lead**: the writer's 36 px avatar with the row's kind as a badge on its corner. Under a
 *   fine pointer the mark checkbox takes the avatar's place while the pointer is on the row,
 *   while the focus is in it, and while any row of the list is marked (`data-inbox-marking` on
 *   the list); under a coarse one, which has no hover, it stands before the avatar on every row
 *   (`[data-inbox-row-check]` in styles.css).
 * - **Line one**, 14 px: a thread's unread dot, the issue's status mark, the key (or the project
 *   document's name in its place), the title, and at the line's end the priority in a 36 px
 *   column and the urgency in a 64 px column, kept empty where the item has none, so both stand
 *   at one x on every row.
 * - **Line two**, 12 px: the approval mark, the item's text, and the age at the line's end; in
 *   Done the handled word stands in the mark's place (the panels design, 6.4), with "In Inbox"
 *   after the text while the Inbox lists the row too, and a thread's Move to Inbox at the end.
 *
 * Only the title and line two's text shorten, under the 40 px rule (`ShortensAway`), and a
 * project document's name in the key's place, to no less than 64 px (`RowParts.tsx`'s
 * `placeWords`): every other part is `shrink-0` and stays whole and inside the row at every list
 * width R7 allows. Copy reference and Dismiss are the open item's (its head's "⋯" menu, and a
 * thread's head), and `e` and the selection bar's Dismiss take a thread row that is not open out
 * of the list.
 *
 * On the page (`tapOpensRow`) a finger's plain tap on a link in either line opens the row, as a
 * press anywhere else in it does. The pointer that pressed decides, by the `pointerType` of the
 * press's own `pointerdown`, not by whether the device has a touch screen: a mouse's click on a
 * device that also has one, a click with a key held or of another button, and a key's click
 * (`detail` 0, Enter on the link) still follow the link, as `o` does.
 *
 * `children` is drawn under the row: a write of the column's for the row that is out or failed
 * while the column shows another row.
 */
function ShortRowFrame({
  actions,
  age,
  check,
  children,
  group: groupKey,
  groupedBy,
  handled,
  keyPart,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  status,
  tapOpensRow,
  text,
  title,
  unread = false,
}: CompactRowProps & {
  /** A thread's Move to Inbox in Done, at line two's end; undefined for a row with none. */
  actions?: ReactNode;
  /** When the row was last written in, as its own kind reads a time. */
  age: ReactNode;
  /** The mark checkbox. */
  check: ReactNode;
  children?: ReactNode;
  group: string;
  /** What the heading over the row's band says of it (`InboxRowProps`). */
  groupedBy: InboxGroupBy | undefined;
  /** How the row got to Done, where it stands in Done. */
  handled?: Handled;
  /** The key, or the project document's name in its place; null for an item on neither. */
  keyPart: ReactNode;
  onRelease: (() => void) | undefined;
  row: InboxListRow;
  section: InboxSection;
  /** The status of the row's issue, as the list's own read carries it. */
  status: string | undefined;
  /** Line two's text: one element that shortens (`ShortensAway`). */
  text: ReactNode;
  /** Line one's title: one element that shortens, or null for an item with none. */
  title: ReactNode;
  /** Whether the row is a thread that holds what the reader has not read. */
  unread?: boolean;
}): ReactNode {
  /** The `pointerType` of the press under way in the two lines, from its `pointerdown` until the
   *  click that ends it reads it; null once read. A click lands on what its press went down and
   *  came up in, so a click on a link here follows its own press's `pointerdown` in that link. */
  const pressedBy = useRef<string | null>(null);
  const notePress = (event: PointerEvent<HTMLDivElement>) => {
    pressedBy.current = event.pointerType;
  };
  /** Heard before the link's own handler and stopped there, so neither the router, the browser
   *  nor a handler of the link's own follows a link a finger tapped: the row opens instead, as the
   *  row's own press opens it (`InboxRowShell`). Only a link inside the two lines' own DOM is
   *  theirs: a click in a portal bubbles through the row's React tree without standing in it. */
  const openOnTap = (event: MouseEvent<HTMLDivElement>) => {
    const pointer = pressedBy.current;
    pressedBy.current = null;
    if (pointer !== "touch" || event.detail === 0 || !isPlainClick(event.nativeEvent)) return;
    const link = event.target instanceof Element ? closestMatching(event.target, "a[href]") : null;
    if (link === null || !event.currentTarget.contains(link)) return;
    event.preventDefault();
    event.stopPropagation();
    onSelect(rowId(row), event.nativeEvent);
  };
  return (
    <InboxRowShell
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <div className="flex h-14 items-center gap-3 px-3" data-inbox-compact-row="">
        <span className="relative flex shrink-0 items-center gap-3" data-inbox-row-lead="">
          <span className="flex shrink-0 items-center justify-center" data-inbox-row-check="">
            {check}
          </span>
          <span className="flex shrink-0" data-inbox-row-face="">
            <RowAvatar actor={rowAuthor(row)} type={rowType(row)} />
          </span>
        </span>
        <div
          className="flex min-w-0 flex-1 flex-col gap-1"
          onClickCapture={tapOpensRow ? openOnTap : undefined}
          onPointerDownCapture={tapOpensRow ? notePress : undefined}
        >
          <div className="flex h-5 min-w-0 items-center gap-2 text-sm" data-inbox-row-line="one">
            {/* The unread dot keeps its 8 px slot on every row, empty on an ask's and on a read
                thread's, so every row's status and key start on one column (the Inbox list's
                item 2; `e2e/header-ask-card.e2e.ts` row 80). */}
            <span className="flex w-2 shrink-0" data-inbox-row-unread="">
              {unread ? <UnreadMark /> : null}
            </span>
            <RowStatusMark status={status} />
            {keyPart}
            {title === null ? (
              <span className="min-w-0 flex-1" />
            ) : (
              <ShortensAway line="one">{title}</ShortensAway>
            )}
            <RowPriorityTag compact priority={rowPriority(row)} />
            <RowUrgencyColumn urgency={rowUrgency(row)} />
          </div>
          <div
            className={`flex min-h-4 min-w-0 items-center gap-2 text-xs ${textMutedOnSurfaceMuted}`}
            data-inbox-row-line="two"
          >
            {handled === undefined ? (
              <RowApprovalMark gate={rowApprovalGate(row)} />
            ) : (
              <span
                className="w-28 shrink-0 truncate"
                data-inbox-row-handled=""
                title={handled.word}
              >
                {handled.word}
              </span>
            )}
            <ShortensAway line="two">{text}</ShortensAway>
            {handled?.inInbox === true ? (
              <span className="shrink-0" data-inbox-row-in-inbox="">
                {DONE_WORDS.inInbox}
              </span>
            ) : null}
            <time
              className="shrink-0 text-xs whitespace-nowrap"
              data-inbox-row-age=""
              dateTime={handled?.at ?? rowLastActivityAt(row)}
              {...INBOX_CONTENT_TIMING}
            >
              {age}
            </time>
            {actions}
          </div>
        </div>
      </div>
      {children}
    </InboxRowShell>
  );
}

/** What a short row says of a write the column made for its row - an answer, a decline, a
 *  question back, a reply: why it was refused, or that the reader stopped it (`refusal`), as an
 *  `alert`; else Dispatch's refusal of the column's own Retry of a kept write of the row, which
 *  the Inbox holds with the ask (`held`), in Dispatch's words (`refusedRetryNote`), as the row's
 *  one `alert` where the hold announces it there (`HeldRetryRefusal.alert`) and as plain text
 *  otherwise; else that it is out (`out`); else nothing. */
function RowWriteNote({
  held,
  out,
  refusal,
}: {
  held?: HeldRetryRefusal;
  out: string | undefined;
  refusal: string | undefined;
}): ReactNode {
  const message = refusal ?? (held === undefined ? undefined : refusedRetryNote(held.refused));
  if (message !== undefined) {
    return (
      <div className="pl-6">
        <QueryError alert={refusal !== undefined || held?.alert === "row"} message={message} />
      </div>
    );
  }
  return out === undefined ? null : <p className={`pl-6 text-xs ${textMutedOnCanvas}`}>{out}</p>;
}

/** What an ask's row says of the reader's writes of the ask while its card is not selected,
 *  under the row beside the reading column (`AskShortRow`) and under a phone's row
 *  (`PhoneAskRow`). */
function AskRowWriteNotes({
  ask,
  ordinal,
  selected,
  viewer,
}: Pick<InboxRowProps, "ordinal"> & {
  ask: InboxRow;
  selected: boolean;
  viewer: string;
}): ReactNode {
  const { name } = useControlName(ask, ordinal);
  const snoozes = useInboxWrites(AskSnoozeContext);
  const snooze = useAskSnooze(ask.id);
  const assign = useAskAssign(ask.id);
  const handOns = useInboxWrites(AskHandOnWritesContext);
  const handOn = handOns.of(ask);
  const answers = useInboxWrites(AskAnswerWritesContext);
  const answer = answers.of(ask.id);
  const decline = useInboxWrites(AskDeclineWritesContext).of(ask.id);
  const clarifications = useInboxWrites(AskClarificationWritesContext);
  const clarification = clarifications.of(ask.id);
  // Dispatch's refusal of a head's or a card's own Retry of a kept write of this ask, which the
  // Inbox holds with the ask (`AskRetryRefusals`): the row says it as it says a refused press of
  // the same kind, while the column shows another question, or a phone its list. The answer's
  // line says the card's Approve's too, which answers an approval request as the answer write
  // does (`useAskAnswerForm`).
  const snoozeRefused = useHeldRefusalOf(snoozes.retries, ask.id);
  const handOnRefused = useHeldRefusalOf(handOns.retries, ask.id);
  const answerRefused = useHeldRefusalOf(answers.retries, ask.id);
  const clarificationRefused = useHeldRefusalOf(clarifications.retries, ask.id);
  return (
    <>
      {/* The opened item's head draws the Snooze and the Assign to me of the question it
          shows, and a short row draws neither of its own. A snooze or an Assign to me of this
          ask can be out or failed while the column shows another question, or a phone its list:
          the reader moved the selection, or went back to the list, after pressing it in the head.
          The row draws the control then, so its `Snoozing…` or `Assigning…`, its refusal and its
          Retry stay on the row they are about. The row draws the Snooze too while the Inbox holds
          Dispatch's refusal of the head's own Retry of a kept snooze of this ask. The row is the
          one alert only when the hold chooses no surface for the subject (`HeldRetryRefusal.alert`).
          A remounted head may announce instead. Later row and head displays are plain text. */}
      {selected || !(snooze.pending || snooze.failed || snoozeRefused !== undefined) ? null : (
        <div className="flex max-w-full flex-wrap items-center gap-1 pl-6">
          <SnoozeControl
            askId={ask.id}
            label={name}
            snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
          />
        </div>
      )}
      {selected || ask.issue_key === null || !(assign.pending || assign.failed) ? null : (
        <div className="flex max-w-full flex-wrap items-center gap-1 pl-6">
          <AssignToMe askId={ask.id} issueKey={ask.issue_key} viewer={viewer} />
        </div>
      )}
      {/* The same for the opened item's card, which draws the hand-on, the answer, the decline and
          the question back of the question it shows: each can be out or failed while
          the column shows another question, or a phone its list. The row draws the hand-on control
          then, with its `Handing on…`, its refusal and its Retry, and a line for an answer, a decline
          or a question back, which says it is out or why it failed. That Retry is the card's, once
          the column, or a phone, shows the question again. So does a refusal the Inbox holds of the
          card's own Retry of a kept hand-on, answer (including Approve) or question back:
          the row says it as it says a refused press of the same kind. It is the one alert only when
          the hold chooses no surface for the subject (`HeldRetryRefusal.alert`).
          A remounted card or head may announce instead. Later row, card and head displays are plain
          text. */}
      {selected || !(handOn.pending || handOn.failed || handOnRefused !== undefined) ? null : (
        <div className="pl-6">
          <AskHandOn ask={ask} assignee={ask.issue?.assignee ?? null} />
        </div>
      )}
      {selected ? null : (
        <>
          <RowWriteNote
            held={answerRefused}
            out={answer.isPending ? "Answering…" : undefined}
            refusal={
              answer.error === null
                ? undefined
                : answerFailure({
                    approval: ask.kind === "approval",
                    error: answer.error,
                    method: answer.method,
                  }).message
            }
          />
          <RowWriteNote
            out={decline.isPending ? "Declining…" : undefined}
            refusal={decline.error === null ? undefined : declineRefusal(decline.error)}
          />
          <RowWriteNote
            held={clarificationRefused}
            out={clarification.isPending ? "Asking back…" : undefined}
            refusal={clarification.error === null ? undefined : clarificationFailure(clarification)}
          />
        </>
      )}
    </>
  );
}

/** An open question on the Inbox page beside the reading column: its first line, how long it
 *  has waited, and the issue or document it belongs to. The phone layout's row is
 *  `PhoneAskRow`. */
function AskShortRow({
  ask,
  group: groupKey,
  groupedBy,
  marked,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  row,
  section,
  selected,
  tapOpensRow,
  viewer,
}: InboxRowProps &
  CompactRowProps & {
    ask: InboxRow;
    /** The signed-in person's lowercase email; "Assign to me" writes it. */
    viewer: string;
  }): ReactNode {
  const owner = inboxAskOwner(ask);
  return (
    <ShortRowFrame
      age={formatAskAge(rowLastActivityAt(row))}
      check={<AskMarkCheckbox ask={ask} marked={marked} onMark={onMark} ordinal={ordinal} />}
      group={groupKey}
      groupedBy={groupedBy}
      keyPart={
        <RowKey
          owner
          place={ownerPlace(owner, owner === null ? undefined : askOwnerPath(owner, ask.id))}
        />
      }
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
      status={ask.issue?.status}
      tapOpensRow={tapOpensRow}
      text={
        // The question's span: the line's text, in one line it cuts. The question is the span's
        // inline text (`inline`), so the span's own cut (`truncate`) puts the ellipsis at the
        // line's end and the words take the span's type, since `.dispatch-markdown` takes its
        // size and its line from the element around it (styles.css). `fullTitle` gives the line
        // it cuts its whole text as a title.
        <span className="min-w-0 grow basis-10 truncate" data-inbox-row-text="">
          <MarkdownPreview
            className="inline"
            fullTitle
            lines={1}
            pictures="line"
            markdown={ask.question}
            source={textSourceOf("ask", ask.id, ask.issue_key)}
            surface="inbox-ask-row"
            tree={ask.question_tree}
          />
        </span>
      }
      title={
        // The issue's title, where the row's read carries its issue: a project document's ask
        // names its document in the key's place and has no title.
        ask.issue?.title === undefined || ask.issue.title === "" ? null : (
          <span
            className={`min-w-0 grow basis-10 truncate font-medium ${textPrimaryOnSurface}`}
            data-inbox-row-title=""
            title={ask.issue.title}
          >
            {ask.issue.title}
          </span>
        )
      }
    >
      <AskRowWriteNotes ask={ask} ordinal={ordinal} selected={selected} viewer={viewer} />
    </ShortRowFrame>
  );
}

/** What an ask thread's row says of the reader's reply while its card is not selected, under
 *  the row beside the reading column (`ThreadShortRow`) and under a phone's row
 *  (`PhoneThreadRow`). */
function ThreadRowWriteNote({
  selected,
  thread,
}: {
  selected: boolean;
  thread: MyReplyRow;
}): ReactNode {
  // The opened item draws an ask's thread with the ask's card, whose reply the Inbox holds by ask
  // (`AskReplyWritesContext`): it can be out or failed while the column shows another row, or a
  // phone its list. The row then says it is out, or why it failed; the Retry is the card's, once
  // the column, or a phone, shows the thread again. It says too Dispatch's refusal of the
  // composer's own Retry of a kept reply, which the Inbox holds with the ask (`AskRetryRefusals`).
  // The row is the one alert only when the hold chooses no surface for the subject
  // (`HeldRetryRefusal.alert`).
  // A remounted composer may announce instead. Later row and composer displays are plain text.
  const replies = useInboxWrites(AskReplyWritesContext);
  const reply = replies.of(thread.thread_id);
  const replyRefused = useHeldRefusalOf(replies.retries, thread.thread_id);
  return selected || thread.kind !== "ask" ? null : (
    <RowWriteNote
      held={replyRefused}
      out={reply.isPending ? "Replying…" : undefined}
      refusal={reply.error === null ? undefined : replyRefusal(reply)}
    />
  );
}

/** A Reply or an Agent row on the Inbox page beside the reading column: the thread's subject as
 *  a link to the thread itself after its issue's key, "writer: first line" of its newest reply,
 *  and when that was written. Its Copy reference and its **Dismiss** are the open thread's head's
 *  (`ThreadFrameHead`), and `e` and the selection bar's Dismiss take the row out while it is not
 *  open. In Done its line two says how it got there (`handled`) and ends with its Move to Inbox,
 *  drawn while the reader's hand is on the row and always on the selected one, as that view
 *  gives it. The phone layout's row is `PhoneThreadRow`. */
function ThreadShortRow({
  group: groupKey,
  groupedBy,
  handled,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  tapOpensRow,
  thread,
}: InboxRowProps &
  CompactRowProps & {
    /** How the thread got to Done, where it stands in Done. */
    handled?: Handled;
    thread: MyReplyRow;
  }): ReactNode {
  // The view of handled items gives its rows their Move to Inbox (spec R9, R15); the waiting
  // list's rows hold no Dismiss, the open thread's head does.
  const restoring = (useContext(RowDismissContext)?.show ?? "inbox") !== "inbox";
  return (
    <ShortRowFrame
      actions={
        restoring ? <DismissControl look="design" shown={selected} thread={thread} /> : undefined
      }
      age={<Timestamp at={handled?.at ?? rowLastActivityAt(row)} />}
      check={
        <ThreadMarkCheckbox marked={marked} onMark={onMark} pressSquare row={row} thread={thread} />
      }
      group={groupKey}
      groupedBy={groupedBy}
      handled={handled}
      keyPart={<RowKey owner={false} place={ownerPlace(threadOwner(thread), thread.ref)} />}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
      status={thread.issue?.status}
      tapOpensRow={tapOpensRow}
      text={<ThreadWriterLine thread={thread} />}
      title={
        <span className="flex min-w-0 grow basis-10 items-center gap-2" data-inbox-row-title="">
          <ThreadTitle
            className={`min-w-0 truncate text-sm font-medium ${textPrimaryOnSurface}`}
            href={thread.ref}
            thread={thread}
            unreadMark={false}
          />
        </span>
      }
      unread={thread.unread}
    >
      <ThreadRowWriteNote selected={selected} thread={thread} />
    </ShortRowFrame>
  );
}

/** An ask the reader answered or replied to, in Done beside the reading column (the panels
 *  design, 6.4): the issue's key and title, then how it got there (`handled`), its question cut
 *  with the whole of it as its title, "In Inbox" while the Inbox lists it, and the time the
 *  reader last handled it. Its record, Change answer and Copy reference are in the reading column
 *  (`DoneAskPane`). The phone layout's row is `PhoneAnsweredRow`. */
function AnsweredShortRow({
  answered,
  group: groupKey,
  groupedBy,
  handled,
  marked,
  onMark,
  onRelease,
  onSelect,
  row,
  section,
  selected,
  tapOpensRow,
}: InboxRowProps &
  CompactRowProps & {
    answered: AnsweredAsk;
    handled: Handled | undefined;
  }): ReactNode {
  const [newest] = answered.entries;
  const issueTitle = newest.owner.issue?.title;
  return (
    <ShortRowFrame
      age={<Timestamp at={handled?.at ?? newest.at} />}
      check={<AnsweredMarkCheckbox answered={answered} marked={marked} onMark={onMark} />}
      group={groupKey}
      groupedBy={groupedBy}
      handled={handled}
      keyPart={
        <RowKey owner place={ownerPlace(newest.owner, askOwnerPath(newest.owner, answered.id))} />
      }
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
      status={newest.owner.issue?.status}
      tapOpensRow={tapOpensRow}
      text={
        <span className="min-w-0 grow basis-10 truncate" data-inbox-row-text="">
          <AnsweredQuestion answered={answered} />
        </span>
      }
      title={
        issueTitle === undefined || issueTitle === "" ? null : (
          <span
            className={`min-w-0 grow basis-10 truncate font-medium ${textPrimaryOnSurface}`}
            data-inbox-row-title=""
            title={issueTitle}
          >
            {issueTitle}
          </span>
        )
      }
    />
  );
}

/** The drawer's open row, whichever item it holds: `children`, the item's card, in the row's
 *  shell, 12 px from the compact rows above and below it, which stand with no gap between them
 *  (spec R15). It draws no mark checkbox, as no open card does (the design's Part 2, 9.1): a
 *  press on the row, away from the card's controls, closes it back to its short row
 *  (`onSelect`), which draws the checkbox again. */
function OpenCardRow({
  children,
  group: groupKey,
  groupedBy,
  onRelease,
  onSelect,
  row,
  section,
}: Pick<InboxRowProps, "group" | "groupedBy" | "onRelease" | "row" | "section"> & {
  children: ReactNode;
  onSelect: (id: string) => void;
}): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={false}
    >
      <div className="py-3">{children}</div>
    </InboxRowShell>
  );
}

/** The drawer's open answered ask in Done: the ask's card with the reader's record of it, as the
 *  reading column draws it (`DoneAskCard`). A press on the row, away from its controls, closes it
 *  back to its short row. */
function AnsweredCardRow({
  answered,
  group: groupKey,
  groupedBy,
  onRelease,
  onSelect,
  row,
  section,
}: InboxRowProps & {
  answered: AnsweredAsk;
  onSelect: (id: string) => void;
}): ReactNode {
  return (
    <OpenCardRow
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
    >
      <DoneAskCard
        askId={answered.id}
        inInbox={answered.listed !== undefined}
        record={answered.entries}
        thread={undefined}
      />
    </OpenCardRow>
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
  group: groupKey,
  groupedBy,
  onAnswered,
  onRelease,
  onSelect,
  ordinal,
  row,
  section,
  threadUpdatedAt,
  viewer,
}: InboxRowProps & {
  ask: InboxRow;
  onAnswered: AskAnswered;
  /** A press outside the open card's controls closes it back to its compact row. */
  onSelect: (id: string) => void;
  /** Timestamp of the Inbox snapshot that supplied this row's initial thread. */
  threadUpdatedAt: number;
  /** The signed-in person's lowercase email; "Assign to me" writes it. */
  viewer: string;
}): ReactNode {
  const { reads } = useControlName(ask, ordinal);
  return (
    <OpenCardRow
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
    >
      <AskCard
        ask={ask}
        approvalState={<RowApprovalMark gate={rowApprovalGate(row)} />}
        head={{
          assigns: true,
          issueLine: true,
          lead: reads,
          openPage: openPagePath(ask, undefined),
          snoozes: true,
          trail: <InboxRowChip ask={ask} />,
          viewer,
        }}
        initialThread={{ ask, ...ask.thread }}
        initialThreadUpdatedAt={threadUpdatedAt}
        onAnswered={onAnswered}
      />
    </OpenCardRow>
  );
}

/** The drawer's open Reply or Agent row: the thread's own card, as the question's open row is
 *  the question's card. It draws no mark checkbox, as no open card does (the design's Part 2,
 *  9.1): a press on the row, away from its controls, closes it back to the short row, which
 *  draws the checkbox again. */
function ThreadCardRow({
  group: groupKey,
  groupedBy,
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
    <OpenCardRow
      group={groupKey}
      groupedBy={groupedBy}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
    >
      <ThreadRowCard thread={thread} />
    </OpenCardRow>
  );
}

/** The rows of one band, with each held row - one the server no longer lists here, or lists in
 *  another band, while the reader is still on it or a write of theirs on it is still out - kept
 *  after the nearest row above it that is still drawn here, so it does not move while they
 *  finish. `held` is in the order the reader last saw the rows, so of two held rows the lower is
 *  kept after the upper. */
function withHeld(
  rows: readonly InboxListRow[],
  held: readonly InboxListRow[],
  previous: readonly PlacedRow[]
): readonly InboxListRow[] {
  let banded = rows;
  for (const row of held) {
    const heldId = rowId(row);
    const ids = banded.map((each) => rowId(each));
    let at = -1;
    for (
      let index = previous.findIndex((placed) => rowId(placed.row) === heldId) - 1;
      index >= 0 && at === -1;
      index -= 1
    ) {
      const above = previous[index];
      at = above === undefined ? -1 : ids.indexOf(rowId(above.row));
    }
    banded = [...banded.slice(0, at + 1), row, ...banded.slice(at + 1)];
  }
  return banded;
}

/** `bands` with an empty band for each key of `kept` that none of them has, headed as the reader
 *  last saw it (`previous`, the bands as last drawn) and drawn after the nearest band before it
 *  there that is still drawn: the band a write out keeps its row in, or the reader's hand keeps
 *  a moved row in, once every other row the list holds has left it. */
function withHeldBands(
  bands: readonly InboxGroup[],
  kept: ReadonlySet<string>,
  previous: readonly Omit<InboxGroup, "rows">[]
): readonly InboxGroup[] {
  let drawn = bands;
  for (const [at, heading] of previous.entries()) {
    if (!kept.has(heading.key) || drawn.some(({ key }) => key === heading.key)) continue;
    let after = -1;
    for (let index = at - 1; index >= 0 && after === -1; index -= 1) {
      const before = previous[index];
      after = before === undefined ? -1 : drawn.findIndex(({ key }) => key === before.key);
    }
    drawn = [...drawn.slice(0, after + 1), { ...heading, rows: [] }, ...drawn.slice(after + 1)];
  }
  return drawn;
}

/** What the Inbox keeps of a row a Snooze of the reader's is taking (`snoozedHere`): how many
 *  reads of the Inbox Dispatch had answered in the list it drew while the write was out
 *  (`useInboxReads`), and the write that named the row, the row's own or the bar's, whose refusal
 *  alone ends the name. */
interface SnoozeName {
  readonly from: "bar" | "row";
  readonly reads: number;
}

/**
 * How many reads of the Inbox (`inboxQuery`) Dispatch has answered since the list mounted: each
 * fetch of it that succeeded, and none of the changes a write makes to its data itself - an
 * optimistic update, a rollback - which no answer of Dispatch's is. A read answered with what the
 * data already held counts as well, though it leaves that data as it was, the same array: the
 * read the Snooze names wait for (`snoozedHere`) is often that one, Dispatch confirming the
 * moment the optimistic update already drew.
 */
function useInboxReads(): number {
  const queryClient = useQueryClient();
  const answered = useRef(0);
  const subscribe = useCallback(
    (onChange: () => void) => {
      const hash = hashKey(inboxQuery().queryKey);
      return queryClient.getQueryCache().subscribe((event) => {
        if (event.type !== "updated" || event.query.queryHash !== hash) return;
        if (event.action.type !== "success" || event.action.manual === true) return;
        answered.current += 1;
        onChange();
      });
    },
    [queryClient]
  );
  return useSyncExternalStore(subscribe, () => answered.current);
}

/** The row to keep where the reader last saw it (`seen`), if any: one kept for the reader
 *  (`kept`) - the row under their hand, or one whose Assign to me, hand-on, answer, decline,
 *  question back, reply or review from the reading column's head is out, which the Inbox holds
 *  (`AskAssignWritesProvider`, `useAskHandOnWrites`, `useOutstandingAnswerWrites`,
 *  `reviewedHere`) - or one whose snooze write is out (`snoozeOut`) - its own write, which the
 *  Inbox holds too (`useAskSnoozeWrites`), or the bar's over the rows the reader marked. Dropped
 *  from the list: a kept row is kept where last seen, drawn as `current`, or as last seen while
 *  `current` is undefined - an answer or a decline takes its row out of the Inbox's read, an
 *  Assign to me or a hand-on can take it out of the reader's list, and a read of the Inbox can
 *  take it out while a question back, a reply or a review is out. Moved to another band: what the
 *  list says about it changed under the reader's hand, their write or their snooze, so the listed
 *  row is kept in the band they saw it in. A move into or out of Later is a snooze, the reader's
 *  own press, and it is made once its write lands: the row is kept in its band while that write
 *  is out, and moves in the commit in which the Inbox lets go of it (`snoozing`). Its control's
 *  hold lasts through that commit (`useHeldThroughAnswer`), so a press on its own control takes
 *  its own row away while the control is held. A refused or stopped write is not out, so the next
 *  read places its row. With no snooze of it out, a move into or out of Later is shown at once,
 *  for a kept row too. */
function heldRow(
  seen: PlacedRow,
  listed: InboxListRow | undefined,
  current: InboxListRow | undefined,
  now: string | undefined,
  { kept, snoozeOut }: { readonly kept: boolean; readonly snoozeOut: boolean }
): PlacedRow | undefined {
  if (listed === undefined) {
    if (!kept) return undefined;
    return current === undefined ? seen : { ...seen, row: current };
  }
  const movedBand =
    now !== undefined &&
    now !== seen.group &&
    (snoozeOut || (now !== LATER_GROUP_KEY && seen.group !== LATER_GROUP_KEY));
  return movedBand ? { ...seen, row: listed } : undefined;
}

/** What the Inbox says when no band has a row. Typed text comes first: a reader who has narrowed
 *  the list is told why it is empty before anything else is, whatever view, filter or agent the
 *  address also carries. It answers on the words the box searches by rather than on a non-empty
 *  `q`, so an address carrying only spaces narrows nothing and says nothing about it. Done says
 *  what it holds and how a thing gets there, or, narrowed by a filter, that nothing matches it
 *  (the panels design, 8). An agent filter's
 *  line is about that agent's asks alone, naming it in plain text (`useAgentText`): the empty
 *  state is a message, not a byline. Otherwise the credential requests above the bands wait on
 *  the viewer as much as an ask whose turn is theirs, so it says nothing until their list has
 *  come back with none waiting: while the list loads, or after it fails, the Inbox cannot say that
 *  nothing needs them. An expired request waits on nobody (`awaitsDecision`), so a list holding
 *  only expired ones still lets it say so, above which the section lists them for dismissal. The
 *  three filtered lines differ because only the reader's own list is about them: a cleared filter
 *  is about everyone, and any other selection is about whoever it names. Nothing is drawn under
 *  the line: the Inbox view lists every thread the reader has not dismissed, read or not, so no
 *  thread waits anywhere else for a line to point at. */
function emptyStateMessage({
  agent,
  agentTitle,
  credentials,
  filtered,
  selection,
  show,
  viewer,
  words,
}: {
  agent: string | undefined;
  agentTitle: string | undefined;
  credentials: CredentialRequests;
  /** Whether a narrowing of the Filter panel's is on: a field, the agent, or a selection of
   *  people the address names. */
  filtered: boolean;
  /** Who the list is filtered to, as `?assignee=` reads: empty is the cleared filter. */
  selection: readonly string[];
  show: InboxShow;
  viewer: string;
  /** What the search box narrows by, as the list reads it: `searchWords` of the capped `?q=`. */
  words: readonly string[];
}): string | undefined {
  if (words.length > 0) return "Nothing matches this text";
  if (show === "dismissed") return "Nothing dismissed";
  if (show === "done") return filtered ? "Nothing matches this filter" : DONE_WORDS.empty;
  if (agent !== undefined) return `No open asks from ${agentTitle}`;
  if (credentials.status !== "listed" || credentials.requests.some(awaitsDecision)) {
    return undefined;
  }
  if (isOwnList(selection, viewer)) return "Nothing needs you";
  return selection.length === 0 ? "Nothing needs anyone" : "Nothing matches this filter";
}

/** What the list says where the reader's thread read was refused (`InboxThreadRows.refused`). */
const THREADS_REFUSED_TEXT = "Could not load your replies.";

/**
 * The list's line for a refused thread read (`InboxThreadRows.refused`): wherever the list asks
 * that read, which it does not for a list narrowed to asks (an agent filter, `?section=needs-you`).
 * It is the thread read's own line, not the asks read's. A refused asks read says "Could not load
 * your inbox." in place of the whole Inbox, since no row of it can be drawn; a refused thread read
 * leaves every ask row the asks read gave, so this line stands in the list beside them. `focus`
 * is for where it is the list's only message, in the empty state's place: it then takes the
 * keyboard focus a bar's press that leaves no row hands on (`EMPTY_ATTRIBUTE`, read by
 * `pane-selection.ts`), with the empty state's ring, so the Inbox's keys still work from there.
 */
function ThreadsRefused({ focus = false }: { focus?: boolean }): ReactNode {
  const focusRing = focus ? ` outline-none focus-visible:ring-2 ${focusVisibleRing}` : "";
  return (
    <p
      {...(focus ? { [EMPTY_ATTRIBUTE]: "" } : {})}
      className={`text-sm ${dangerText}${focusRing}`}
      role="alert"
      tabIndex={focus ? -1 : undefined}
    >
      {THREADS_REFUSED_TEXT}
    </p>
  );
}

/**
 * What the Inbox's header line holds around its search box, by where the Inbox stands. On the
 * page, the title is the page's `h1` and the line ends in **Done** (`DoneControl`), which stands
 * where "Answered by you" stood. In the drawer, the title heads the dialog and the line ends in
 * **Done** and its close button, which the drawer hands `useDialog` as the dialog's first focus
 * (`initialFocusRef`), so the ref is the drawer's and the button is drawn here.
 */
export type InboxHeader =
  | { readonly kind: "page" }
  | {
      readonly closeRef: RefObject<HTMLButtonElement | null>;
      readonly kind: "drawer";
      readonly onClose: () => void;
    };

/** Done's own **Show more**, under its rows (the panels design, 6.7). */
const SHOW_MORE_BUTTON = `min-h-11 rounded-lg border px-3 py-1.5 text-sm font-medium ${borderDefault} ${linkText} ${linkHoverText}`;

/** A read of Done that failed, which says which, with its Retry, over the other read's rows
 *  (the panels design, 8). */
function DoneReadFailed({
  onRetry,
  which,
}: {
  onRetry: () => void;
  which: "answers" | "dismissed";
}): ReactNode {
  return (
    <p className={`text-sm ${dangerText}`} data-inbox-done-failed={which} role="alert">
      {`${DONE_WORDS.failed[which]} `}
      <button className={`font-medium ${linkText}`} onClick={onRetry} type="button">
        {DONE_WORDS.retry}
      </button>
    </p>
  );
}

/** The Inbox page's header line, which an Inbox given none draws. */
const PAGE_HEADER: InboxHeader = { kind: "page" };

/** Inbox owns the settled state. A failure beside a pending read must not end that read's watch. */
function InboxWithoutFirstScreenContent(): ReactNode {
  useLayoutEffect(() => holdFirstScreenWithoutContent("inbox"), []);
  return null;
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
  /** The header line's title and what ends it (`InboxHeader`); the page's where absent. The
   *  Inbox draws the line itself because the search box in it is the Inbox's own state. */
  header?: InboxHeader;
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
 * view takes the list's place (`PhoneReadingView`). It draws under its own ask writes
 * (`InboxAskWrites`): every control it draws for an ask shows that ask's one write of its kind,
 * which the Inbox holds, whichever control pressed it. The compose dialog that **New message**
 * and `n` open stands here, over the list rather than in it, so neither the list's loading line
 * nor its error takes the message the person is writing.
 * On a phone, while rows are marked over an opened item, the selection bar takes the strip's
 * place. It holds Back and the item's Previous item, Next item and More before the count.
 */
export function Inbox({
  filter,
  header,
  keymapScope,
  onFilterChange,
  pane,
  scroller,
}: InboxProps = {}): ReactNode {
  const [composing, setComposing] = useState(false);
  return (
    <InboxAskWrites>
      <InboxBody
        composing={composing}
        filter={filter}
        header={header}
        keymapScope={keymapScope}
        onCompose={() => setComposing(true)}
        onFilterChange={onFilterChange}
        pane={pane}
        scroller={scroller}
      />
      {composing ? <ComposeDialog onClose={() => setComposing(false)} /> : null}
    </InboxAskWrites>
  );
}

/**
 * Every write one Inbox holds by ask (`ask-writes.ts`, `AskAssignWritesProvider`): each row's
 * snooze and Assign to me, and the hand-on, the answer, the decline, the question back and the
 * reply of every card the Inbox draws, the document page's own cards in its reading column
 * included. A control can go while its write is out - the reading column's head and card go
 * whenever the reader moves the selection - and the write, its row's hold and its refusal stay.
 * The page's Inbox and the drawer's hold their own. The writes' own steps re-render this
 * component alone: what it draws re-renders only when the writes it provides change.
 */
function InboxAskWrites({ children }: { children: ReactNode }): ReactNode {
  const handOns = useAskHandOnWrites();
  const answers = useOutstandingAnswerWrites();
  const declines = useOutstandingAnswerWrites();
  const clarifications = useOutstandingAnswerWrites();
  const replies = useOutstandingAnswerWrites();
  return (
    <AskSnoozeWritesProvider>
      <AskAssignWritesProvider>
        <AskHandOnWritesContext value={handOns}>
          <AskAnswerWritesContext value={answers}>
            <AskDeclineWritesContext value={declines}>
              <AskClarificationWritesContext value={clarifications}>
                <AskReplyWritesContext value={replies}>{children}</AskReplyWritesContext>
              </AskClarificationWritesContext>
            </AskDeclineWritesContext>
          </AskAnswerWritesContext>
        </AskHandOnWritesContext>
      </AskAssignWritesProvider>
    </AskSnoozeWritesProvider>
  );
}

function InboxBody({
  composing,
  filter: filterOverride,
  header = PAGE_HEADER,
  keymapScope = "inbox",
  onCompose,
  onFilterChange,
  pane = true,
  scroller,
}: InboxProps & {
  /** Whether the compose dialog stands open (`ComposeDialog`). */
  readonly composing: boolean;
  /** Opens the compose dialog: **New message** and `n`. */
  readonly onCompose: () => void;
}): ReactNode {
  const [addressRoute, goToRoute] = useInboxRoute();
  const entryState = useNavigationState();
  const navigate = useAddressNavigate();
  const queryClient = useQueryClient();
  const filter = filterOverride ?? addressRoute;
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
  const [phoneItemControlsHost, setPhoneItemControlsHost] = useState<HTMLSpanElement | null>(null);
  const phoneOverflow = useRef<SelectionOverflow | null>(null);
  /** The control of the phone's bars that holds the focus, noted by the document's `focusin`
   *  (`followFocus`): one of the reading strip's (`PHONE_READING_STRIP`), one of the list's own
   *  bar's (`PhoneInboxBar`), or an item control the selection bar holds in the strip's place
   *  (`PHONE_ITEM_CONTROLS`). It keeps whether that control stood in the selection bar, the bar or
   *  strip it stood in (`place`), the row the reading view showed, and which item control it is:
   *  what the phone's hand-off between its bars (after the column's own, below `paneScroller`)
   *  reads once the selection bar's coming or going has taken that control away, or hidden it,
   *  with no focus event. That hand-off moves the focus only where the coming or going is the
   *  reader's own act - a press or a key of theirs made in this Inbox is still armed
   *  (`pressMadeIn`) - and leaves the focus on the body after any other, since a refetch or
   *  another session's change can empty the selection under a reader who pressed nothing. */
  const phoneBarFocus = useRef<{
    element: HTMLElement;
    selected: boolean;
    place: Element;
    row: string | undefined;
    matchingControl: string | undefined;
  } | null>(null);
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
  // One inbox query, shared with the nav badge, the sidebar, the agents page and the margin; the
  // list below is a client-side partition of it, so an answered row leaves every surface at once.
  const inbox = useQuery(inboxQuery());
  const whoAmI = useQuery(whoAmIQuery());
  // In the drawer the list's one response seeds every ask's thread: there a card the reader
  // opens draws from that seed and asks for nothing the list already answered
  // (`seedAskThreads`). Only there, because only there did every row draw a card of its own
  // before this part drew one at a time, and a page that seeded a thread no card of its is
  // about to draw would take away a read another surface makes - the reading column's own
  // thread body for a reply row (`e2e/ask-body-today.e2e.ts`'s ThreadBody). Beside the column
  // the card seeds its own thread as it always did (`ReadingPane`'s `initialThread`). On the
  // layout lane, so the seed is in the cache before the commit that draws a card can read it.
  useLayoutEffect(() => {
    if (pane) return;
    seedAskThreads(queryClient, inbox.data, inbox.dataUpdatedAt);
  }, [inbox.data, inbox.dataUpdatedAt, pane, queryClient]);
  // Dismissed keeps main's windowed thread list; local Done also includes answered asks.
  const show: InboxShow = filter.show ?? "inbox";
  const showDone = show === "done";
  const showDismissed = show === "dismissed";
  const showHandled = show !== "inbox";
  const listRef = useRef<HTMLElement>(null);
  /** The list column, which scrolls in itself beside the reading column. It is drawn with no row
   *  as well, and it is the list's own stop for the selection bar's hand-off while the list is
   *  shown (`barStop`, `useLastMarkedPlace`). */
  const listScroller = useRef<HTMLElement>(null);
  const dismissedWindow = useRef<DismissedWindowHandle | null>(null);
  /** This list's own part of the page, with its rows and the reading view: the bar's hand-off
   *  looks for its target here (`usePaneSelection`'s `region`), so the drawer's list never
   *  reaches into the page under it. */
  const regionRef = useRef<HTMLDivElement>(null);
  /** The reading column, where `h`, `o`, `y`, Enter and `1`-`9` act while it is on. Written by
   *  `holdPane` below rather than handed to the wrapper, so the column's unmount is seen. */
  const paneRef = useRef<HTMLDivElement | null>(null);
  const [listWidth, setListWidth] = useListWidth();
  const paneScroller = () =>
    paneRef.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR) ?? null;
  // A refetch can land while a pointer travels between rows; adopt it once that pointer settles.
  const adoptedInbox = useMotionHold(inbox.data, listRef);
  // The credential requests the Inbox lists above its asks: the section, the Blocked on you
  // control and the empty state all read this one answer.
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
  const { folded, openFoldedBand, toggleFold } = useFoldedGroups(groupBy);
  // How many pages of rows each band is drawing; a band starts on its first.
  const [pages, setPages] = useState<ReadonlyMap<string, number>>(() => new Map());
  const showMore = useCallback((key: string) => {
    setPages((current) => new Map(current).set(key, (current.get(key) ?? 1) + 1));
  }, []);
  /** Whether the one **Filter** panel stands open. */
  const [filterOpen, setFilterOpen] = useState(false);
  /** Which of its five controls has its popover open: one at a time, and none once it shuts. */
  const filterPanel = useNestedPanels<InboxFilterPanel>(filterOpen);
  /** Whether the display menu stands open. */
  const [viewOpen, setViewOpen] = useState(false);
  // Escape is a panel's while one stands open, never the selection's. A field's popover stands
  // open only inside the open Filter panel.
  const barOpen = filterOpen || viewOpen;
  // Every Inbox reader draws the assignee control and few open it, so the people are fetched on
  // its first open and kept from then on: a reader who never filters costs no `/api/v1/users`.
  const [peopleWanted, setPeopleWanted] = useState(false);
  const people = useQuery({ ...usersQuery(), enabled: peopleWanted });
  const changeFilter = (next: InboxRoute) => {
    if (onFilterChange) {
      onFilterChange(next);
    } else {
      // To the address, which `useInboxRoute` writes with `replace` rather than pushing: a
      // reader trying filters out would otherwise have to walk Back through every pick, the
      // rule every address-backed filter here holds to (`lib/page-address.ts`). A rewrite that
      // keeps the row the address names keeps what its history entry says of it too: who picked
      // the row, and whether opening it pushed over the list (`pane-selection.ts`).
      goToRoute(next, next.item === filter.item ? entryState : undefined);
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
    // One cut, here as well as by the box's own `maxLength`: what the box writes and what the
    // list filters by are then the one rule, and the cut stays provable from a browser.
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
  /** **Done**'s press: Done from the Inbox, the Inbox from Done, with every narrowing kept. Done
   *  takes `section=needs-you` off, since no switch stands there (the panels design, 6.2). */
  const toggleDone = () =>
    changeFilter(
      showDone ? { ...filter, show: undefined } : { ...filter, section: undefined, show: "done" }
    );
  /** **Dismissed**'s press: main's windowed Dismissed list from the Inbox, or back to the Inbox,
   *  keeping every narrowing and clearing Inbox-only `section`. */
  const toggleDismissed = () =>
    changeFilter(
      showDismissed
        ? { ...filter, show: undefined }
        : { ...filter, section: undefined, show: "dismissed" }
    );
  // **Done**, where "Answered by you" stood (the panels design, 6.2): from 1280 px the header
  // line ends in it; at the middle widths the page draws no header line at all, so the head draws
  // it beside the bar, on the head's one row (`tightPage`, spec R2 v12, c-fixes row 27); on a
  // phone it is the first row of the options sheet (`ControlRow`'s `phone.lead`); and in the
  // drawer it stands between the search box and Close (`headerLineOf`).
  // **Dismissed** stands before it on the page alone, beside the link to the answers page. The
  // drawer's line has no such link, and at a phone's width no room for a second control beside
  // its search box, so the drawer's **Dismissed** is an item of its bar's **More** (`actions`).
  const controlSize = header.kind === "drawer" ? "compact" : "comfortable";
  const doneControl = (
    <>
      {header.kind === "page" ? (
        <>
          <Link
            className={`ds-control bar-control inline-flex shrink-0 items-center self-center whitespace-nowrap rounded-lg px-2 text-sm font-medium ${linkText} ${linkHoverText}`}
            to={ANSWERS_PATH}
          >
            Answered by you
          </Link>
          <DismissedControl
            dismissed={showDismissed}
            onPress={toggleDismissed}
            size={controlSize}
          />
        </>
      ) : null}
      <DoneControl done={showDone} onPress={toggleDone} size={controlSize} />
    </>
  );
  // The header line: the title, the search box and what ends the line - the page's **Done**, or
  // the drawer's **Done** and its close button - in one line that never wraps, the box filling
  // the room between and the others keeping their width. The search box is centred on the line.
  // It stands 8 px over the control bar, and every return below draws it first in one fragment,
  // while the list loads and where it failed too.
  // The page draws it from 1280 px alone. At the middle widths, from the split width to
  // 1279 px, the shell's compact top bar already says Inbox and the window is too short for a
  // second line above the list, so the page draws no line at all and the bar below is the whole
  // head, with the search box and **Done** in it (`tightPage`, spec R2 v12, row 27);
  // the phone layout draws its own list bar or reading strip instead. The drawer keeps its line
  // at every width: it is a dialog of its own, not the page.
  // A reading view keeps the title and what ends the line above it, and hides the search box
  // there (`reading`), mounted so the reader comes back to the box as they left it.
  const headerLineOf = (reading: boolean): ReactNode =>
    phonePage || tightPage ? null : (
      <div
        className={`mb-2 flex flex-nowrap justify-between ${header.kind === "drawer" ? "gap-2" : "gap-3"}`}
        data-inbox-header-line=""
      >
        {header.kind === "page" ? (
          <h1 className="flex shrink-0 items-center text-[22px] font-semibold tracking-tight">
            Inbox
          </h1>
        ) : (
          <h2
            className={`flex shrink-0 items-center text-base font-semibold ${textPrimaryOnSurface}`}
          >
            Inbox
          </h2>
        )}
        <SearchBox
          className="flex-1"
          hidden={reading}
          // `f`, the key that puts the reader in the box (`inboxKeys` below).
          hint="f"
          inBar
          label="Search asks"
          // `capSearchQuery` again here, over the box's own `maxLength`: a paste the box takes
          // whole is still cut to what the address and the list agree on (`typeQuery`).
          onChange={typeQuery}
          placeholder="Search"
          ref={placeSearchBox}
          value={filter.q ?? ""}
        />
        {doneControl}
        {header.kind === "page" ? null : (
          <button
            className={`min-h-11 shrink-0 rounded-lg px-2 text-sm font-medium ${textMutedOnSurface}`}
            onClick={header.onClose}
            ref={header.closeRef}
            type="button"
          >
            Close
          </button>
        )}
      </div>
    );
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
  // Every row's snooze write, held by ask around this list (`Inbox`) rather than by the control
  // that pressed, which can go while the write is out: the column's head goes when the reader
  // moves the selection. A row whose write is out (`snoozing`) stays in the band the reader saw
  // it in, though the optimistic moment puts it into Later or out of it, and is drawn even when
  // that band is folded (`heldRow`). Its move is made in the commit this lets go of it, once the
  // write lands (see `SnoozeControl`). A refused or stopped write holds no row, and its reason
  // stays with the ask for every control drawn for it. Under the Blocked on you narrowing
  // (`?section=needs-you`), which lists no snoozed ask, the optimistic moment drops the row at
  // once: the hand's own hold keeps no row a press of the reader's is taking away (`leavingNow`).
  const snoozeWrites = useInboxWrites(AskSnoozeContext);
  const snoozing = snoozeWrites.out;
  /** The asks the reader wrote to from this list - a snooze, Assign to me, a hand-on, a bulk
   *  snooze - by the render their write ended after, `null` while it is live: a snooze, an
   *  Assign to me or a hand-on while it is out or failed (`AskWrites.live`), so one Dispatch
   *  refused or the reader stopped is still theirs, and the bar's snooze until it settles,
   *  whatever Dispatch answers. A row such a write takes out of the list is the reader's own
   *  move, and it leaves no later than the render after the write ends: each write moves the
   *  Inbox read itself as it is made, and a row its write held in the list is let go as it ends.
   *  Once the selection has settled on that render the mark is dropped (the effect after
   *  `usePaneSelection`), so a row the write left in the list that later leaves on its own -
   *  withdrawn, resolved - is said to have left. The writes are this Inbox's own
   *  (`InboxAskWrites`), so the marks are read off them after each commit (below), not told by
   *  each control that pressed. */
  const writtenHere = useRef<Map<string, number | null>>(new Map());
  /** Which render this is: an ended mark is dropped after the first render made after it ended. */
  const renders = useRef(0);
  renders.current += 1;
  const thisRender = renders.current;
  // An ended write re-renders the list even where nothing else it holds changes, so the mark
  // never waits on a later read, which might be the one that takes the row away on its own.
  const [, setWritesEnded] = useState(0);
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
  /** The rows the reader can see, in the order they see them, as this list last rendered them:
   *  what the motion hold is read against, what the selection steps through, and the rows a
   *  write out may keep. Written on every render below, and read before that as the record of
   *  the render before. */
  const presented = useRef<readonly PlacedRow[]>([]);
  /** The bands this list drew at its last render, in order, with their headings, and the layout
   *  it drew them under - the grouping, or the Dismissed view: the band a write out keeps its row
   *  in is drawn from this once no other row the list holds is in it, and only under that same
   *  layout. Written on every render below. */
  const presentedBands = useRef<{
    readonly headings: readonly Omit<InboxGroup, "rows">[];
    readonly layout: string | undefined;
    readonly filters: string | undefined;
  }>({ headings: [], layout: undefined, filters: undefined });
  /** The row under the reader's hand the list held at its last render, by id, and the typed
   *  words it was held under: server changes keep it held while those words stay the same. */
  const heldUnder = useRef<{ readonly id: string; readonly words: string } | undefined>(undefined);
  // Every row's Assign to me, and every card's hand-on, answer, decline, question back and reply,
  // held by ask around this list (`Inbox`) as each snooze is, since the control that pressed can
  // go while the write is out: the column's head and card go when the reader moves the
  // selection. An answer or a decline takes its row out of the Inbox's read the moment it goes,
  // an Assign to me's optimistic assignee takes it out of the Unassigned filter, a hand-on's
  // optimistic `waiting_on_person` can take it out of the reader's own list, and a read of the
  // Inbox can take it out or move it while a question back or a reply is out. Ordinarily a row
  // whose write is out stays where the reader saw it until the write lands (`heldRow`).
  // An Inbox Answer or Reply follows the live server read while the reading pane or view keeps
  // that row's form (`ownSend`). A form in the row itself keeps the row until the write answers.
  // Other answers, questions back and replies keep their row while out. After a refusal or stop,
  // the write holds nothing, but the reader's focus or pointer still keeps the row and its refusal.
  //
  // Only a row this list drew is kept. The cards reach these writes through the context this
  // list provides (`useAskHandOn.ts`, `outstanding-answers.ts`), since one of them is the
  // document page's own and takes no prop of this list's, and that context reaches every card
  // under the Inbox: the card of a Reply row's thread (`ThreadBody`), whose ask is often one the
  // reader's filters hide, and every ask block of a document open in the column, not only the
  // selected one. Keeping one of those would pull a question the filters hide into the list. So
  // a write keeps its ask's row only among `presented`, the rows this list last drew.
  const { live: assignsLive, out: assignsOut } = useInboxWrites(AskAssignWritesContext);
  const { live: handOnsLive, out: handOnsOut } = useInboxWrites(AskHandOnWritesContext);
  const answersOut = useInboxWrites(AskAnswerWritesContext).out;
  const declinesOut = useInboxWrites(AskDeclineWritesContext).out;
  const clarificationsOut = useInboxWrites(AskClarificationWritesContext).out;
  const repliesOut = useInboxWrites(AskReplyWritesContext).out;
  /** Tracks Request changes from the reading column's approval chip (`HeadReviewsContext`).
   *  Approve is the request's own answer and uses `AskAnswerWritesContext` instead.
   *
   *  For each ask, `out` keeps the row in place while the review is pending (`askWriteOut`).
   *  When Dispatch records the review, it answers the request. The row stays marked `landed`
   *  until the next Inbox read removes it. The anchor treats the row as leaving from submit
   *  through removal so the following rows move up without a scroll adjustment. A refusal or
   *  stop clears the mark and leaves the row in place. Presses, write callbacks and the effect
   *  below update the map, never the render. */
  const reviewedHere = useRef<Map<string, "landed" | "out">>(new Map());
  /** Whether an ask write keeps its row where the reader saw it (`heldRow`) and names that row
   *  to the list's anchor as leaving. An Inbox Send follows the live read during its write only
   *  while the reading pane or view keeps that row's form (`ownSend`). */
  const askWriteOut = (id: string) =>
    assignsOut.has(id) ||
    handOnsOut.has(id) ||
    (answersOut.has(id) && !ownSend.leaving(id)) ||
    declinesOut.has(id) ||
    clarificationsOut.has(id) ||
    reviewedHere.current.get(id) === "out";
  // The row the reader's hand is on (focus or pointer), read from the DOM as last committed. When
  // the server has dropped it (answered or resolved elsewhere) or handed its turn the other way
  // (their own ask-back, an agent's note or reply), it is kept - `held` - where the reader last
  // saw it, until their focus or pointer leaves it; `release` re-renders so the row is chosen
  // afresh without it and takes its new place then.
  const viewport = useRef<ViewportAnchor>(null);
  const anchor = viewport.current?.interacted() ?? null;
  const [, setReleased] = useState(0);
  const release = () => setReleased((count) => count + 1);
  /** What the reading column's head tells this list of the reader's review (`reviewedHere`): the
   *  same object on every render, since the review's write calls it after the head has gone. A
   *  failure renders the list again, so a row the review alone kept is let go. */
  const headReviews = useMemo<HeadReviews>(
    () => ({
      failed: (id) => {
        if (reviewedHere.current.get(id) !== "out") return;
        reviewedHere.current.delete(id);
        setReleased((count) => count + 1);
      },
      sent: (id) => {
        reviewedHere.current.set(id, "out");
      },
    }),
    []
  );
  /** The rows a press of the reader's on a band's fold toggle is folding shut, for the commit that
   *  folds the band: the press takes them off the list, so the list's anchor frees their space
   *  (`leaving` below) rather than hold the row at the list's centre against their going. Only
   *  that press writes it - an address's `?item=` that draws a row (`drawAddressedRow`)
   *  takes no row away - and it is let go once the commit is in. */
  const folding = useRef<ReadonlySet<string> | null>(null);
  /** The rows a press of the reader's on a folded band's toggle is bringing into the list, for the
   *  commit that opens the band: the rows its fold held back, not the rows it drew while folded.
   *  The press draws them above every row after the band, so the list's anchor does not hold the
   *  row at the list's centre against their coming (`arriving` below): the toggle stays where the
   *  reader pressed it, and the rows after the band move down. Only that press writes it - an
   *  address's `?item=` that draws a row (`drawAddressedRow`) is no press on its toggle, and
   *  the rows it draws are made up for as any other - and it is let go once the commit that draws
   *  them is in. */
  const unfolding = useRef<ReadonlySet<string> | null>(null);
  useLayoutEffect(() => {
    folding.current = null;
    unfolding.current = null;
  });
  // What this list holds, and computed here rather than after the early returns so the bindings
  // below speak for exactly the rows on the page.
  const agent = filter.agent;
  // The agent chip names the agent live, even when none of that agent's asks are in the
  // list while the narrowing is on.
  useAgentRegistry(agent !== undefined);
  // An agent filter and `?section=needs-you` both narrow the list to asks, so neither lists a
  // thread: one is about what an agent asked, the other about what waits on the reader now.
  const asksOnly = agent !== undefined || filter.section === "needs-you";
  const fromAgent =
    agent === undefined
      ? (adoptedInbox ?? [])
      : (adoptedInbox ?? []).filter(
          (ask) => ask.author.kind === "session" && ask.author.id === agent
        );
  const askRows: InboxListRow[] = showHandled
    ? []
    : (filter.section === "needs-you" ? waitingOnHuman(fromAgent) : fromAgent).map((ask) => ({
        ask,
        kind: "ask",
      }));
  // The thread side of this list, in one hook: the reader's Inbox or what they dismissed out of
  // it, the read mark a write over that list carries, and the page behind **Show more**.
  const threads = useInboxThreadRows({ asksOnly, listRef, show });
  // Done's second set: every ask the reader answered or replied to, from the answers read, and,
  // for its "In Inbox", the Inbox's own thread rows, which the Inbox read above does not hold
  // (the panels design, 6.3). Neither is read outside Done.
  const human = useIsHuman();
  const answersRead = useInfiniteQuery({ ...myAnswersQuery(), enabled: human && showDone });
  const inboxThreads = useQuery({ ...inboxThreadsQuery(), enabled: human && showDone });
  const answerPages = answersRead.data?.pages;
  const answerRows = useMemo(
    () => answerPages?.flatMap((page) => page.rows ?? []) ?? [],
    [answerPages]
  );
  // What "In Inbox" looks up, by ask: the Inbox read's own row, else the first ask thread of the
  // Inbox's thread rows - each built once per read rather than searched for every row of Done.
  const listedAsks = useMemo(() => {
    const byId = new Map<string, InboxRow>();
    for (const ask of adoptedInbox ?? []) if (!byId.has(ask.id)) byId.set(ask.id, ask);
    return byId;
  }, [adoptedInbox]);
  const listedAskThreads = useMemo(() => {
    const byId = new Map<string, MyReplyRow>();
    for (const thread of inboxThreads.data?.rows ?? []) {
      if (thread.kind === "ask" && !byId.has(thread.thread_id)) byId.set(thread.thread_id, thread);
    }
    return byId;
  }, [inboxThreads.data]);
  const moreAnswers = answersRead.hasNextPage;
  const moreDismissed = threads.showMore !== undefined;
  // Done's rows (`done.ts`): every dismissed thread and every answered ask, each thread once,
  // newest handled first, with each row's handled word and each ask's record. Worked out again
  // only when what it is worked out from changes.
  const done: DoneList | undefined = useMemo(
    () =>
      showDone
        ? doneList({
            answers: answerRows,
            dismissed: threads.rows.flatMap((row) => (row.kind === "thread" ? [row.thread] : [])),
            listedOf: (askId) => {
              const ask = listedAsks.get(askId);
              if (ask !== undefined) return { ask, kind: "ask" };
              const thread = listedAskThreads.get(askId);
              return thread === undefined ? undefined : { kind: "thread", thread };
            },
            more: { answers: moreAnswers, dismissed: moreDismissed },
          })
        : undefined,
    [answerRows, listedAskThreads, listedAsks, moreAnswers, moreDismissed, showDone, threads.rows]
  );
  // A filter that can list threads waits for their read and pointer adoption before selecting.
  const threadRowsPending = !threads.ready && canListThreadRows(filters, selection, viewer ?? "");
  /** Every row this list could hold before its five fields narrow it: what the bar counts. */
  const candidates = done?.rows ?? [...askRows, ...threads.rows];
  /** Whether the row with this id is still in the reader's Inbox, whatever this list's filters,
   *  section or agent narrow it to: the Inbox read itself, and the thread side of it. */
  const inInbox = (id: string): boolean =>
    (adoptedInbox ?? []).some((ask) => ask.id === id) ||
    threads.rows.some((row) => rowId(row) === id);
  // The filters and the typed text both decide what is listed. A row a write of the reader's
  // takes out of them while it is out - Assign to me under the Unassigned filter, whose
  // optimistic assignee stops the row matching at the press, or a hand-on the filters drop - is
  // kept where the reader saw it instead (`heldRow`), as an answer and a decline are.
  const narrowed = candidates.filter(
    (row) =>
      inAssigneeFilter(row, selection, viewer ?? "") &&
      matchesInboxSearch(row, words) &&
      INBOX_FILTER_FIELDS.every((field) => inFieldFilter(row, field, filters[field], viewer ?? ""))
  );
  // Done keeps its own order, newest handled first (`doneList`), and bands nothing: it is one
  // list of what the reader has already dealt with.
  const shown = showHandled ? narrowed : sortRows(narrowed, sort, viewer ?? "");
  const byId = new Map(shown.map((row) => [rowId(row), row]));
  // What a press that names the list's own narrowing rather than ids carries: the read mark of
  // the list read the reader is looking at, and undefined where no such press may be made at
  // all - the server knows the list's five fields and nothing of the text typed in the search
  // box, so a press that sent the narrowing under typed text would act on rows the text hid.
  // **Mark all read** and a **Select all** dismiss read this one name.
  const narrowingMark = words.length === 0 ? threads.asOf : undefined;
  // The bar's **Mark all read**, over exactly this list: its filters, the read mark of the list
  // read it is showing, and the rows it is showing. Done offers none, so it passes no read mark
  // either: nothing there is left to mark.
  const markAll = useMarkAllRead({
    asOf: showHandled ? undefined : narrowingMark,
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
      : showHandled
        ? [{ key: ALL_GROUP_KEY, label: undefined, rows: shown }]
        : group(shown, groupBy, { now: place, titles, viewer: viewer ?? "" });
  // A row in a band the reader has not opened is not on the page: the band renders its heading
  // and count and none of its rows, so there is no checkbox to untick, and the reader may well
  // have set that row's own moment since marking it - a pick that wrote it would overwrite what
  // they chose. A row whose own snooze write is still in flight stays rendered inside the fold,
  // so it still counts. One rule, read by the selection here and by the render below.
  const drawnIn = (bandKey: string, rows: readonly InboxListRow[]): readonly InboxListRow[] => {
    // Selection includes every loaded Dismissed row, even those outside the drawn window.
    if (showDismissed) return rows;
    if (folded.has(bandKey)) {
      return rows.filter((row) => row.kind === "ask" && snoozing.has(row.ask.id));
    }
    // Done pages at the server: every row a page answered is drawn, and **Show more** reads the
    // next page rather than revealing rows already here.
    if (showDone) return rows;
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
    forgetDismissed,
    dismissPick,
    dismissRows,
    dismissWrite,
    lastMarked,
    markRange,
    marked,
    onMark,
    selectAll,
    selectedAsks,
    selectedThreads,
    snoozePick,
    snoozeRefusal,
    snoozeRefused,
    snoozing: bulkSnoozing,
  } = useInboxSelection({
    asOf: narrowingMark,
    candidates,
    drawnIds,
    filters,
    // Read the drawn order when the reader extends the range. A row still listed but held in
    // its old band counts where it is drawn; a row held after the server dropped it does not.
    // The Dismissed order includes every loaded row, not only its drawn window.
    order: () => {
      const order: string[] = [];
      for (const { row } of presented.current) {
        const id = rowId(row);
        if (byId.has(id)) order.push(id);
      }
      return order;
    },
    rows: byId,
    // Done's dismissed threads are what a bar's press moves back to the Inbox.
    showDismissed: showHandled,
  });
  // What a row's checkbox does: a click marks or unmarks its row, a shift-click takes the range.
  const markRow = useCallback(
    (id: string, range: boolean) => {
      if (range) markRange(id, true);
      else onMark(id);
    },
    [markRange, onMark]
  );
  // The marks of the reader's own writes (`writtenHere`), read off this Inbox's writes after each
  // commit: an ask with a snooze, an Assign to me or a hand-on out or failed, or under the bar's
  // snooze while it is pending, is marked while that lasts, and a mark whose write no longer
  // marks it ends at this render. A layout effect declared before the selection's own, so a
  // commit that takes a row away has its marks before the selection reads them
  // (`usePaneSelection`).
  useLayoutEffect(() => {
    const live = new Set([...snoozeWrites.live, ...bulkSnoozing, ...assignsLive, ...handOnsLive]);
    for (const id of live) writtenHere.current.set(id, null);
    let ended = false;
    for (const [id, at] of writtenHere.current) {
      if (at !== null || live.has(id)) continue;
      writtenHere.current.set(id, thisRender);
      ended = true;
    }
    if (ended) setWritesEnded((count) => count + 1);
  });
  const dismissedRowIndex = useCallback(
    (id: string) => presented.current.findIndex(({ row }) => rowId(row) === id),
    []
  );
  const drawUndrawnRow = useCallback(
    (id: string, land: (row: HTMLElement) => void): (() => void) => {
      const index = dismissedRowIndex(id);
      return index === -1
        ? () => undefined
        : (dismissedWindow.current?.drawRow(id, index, land) ?? (() => undefined));
    },
    [dismissedRowIndex]
  );
  /** Whether the reader's own write took the row with this id out of the list - their answer,
   *  snooze, dismiss, Assign to me or hand-on - rather than the server on its own: what the
   *  selection reads (`usePaneSelection`), and what tells the hand-offs below that a last row's
   *  going is the reader's (`focusEmptyList`). */
  const leftByReader = (id: string): boolean =>
    writtenHere.current.has(id) ||
    bulkSnoozing.has(id) ||
    dismissedHere(id) ||
    dismissWrite.pending.has(id) ||
    ownSend.landed(id);
  const paneSelection = usePaneSelection({
    bulkSnoozing,
    candidates,
    columns,
    drawAddressedRow: (key, index) => {
      openFoldedBand(key);
      const needed = Math.floor(index / GROUP_PAGE) + 1;
      setPages((current) =>
        (current.get(key) ?? 1) >= needed ? current : new Map(current).set(key, needed)
      );
    },
    drawUndrawnRow,
    filter,
    focusUndrawnRow: (id) => {
      const handle = dismissedWindow.current;
      if (handle === null) return false;
      const index = dismissedRowIndex(id);
      if (index === -1) return false;
      handle.focusRow(id, index, "center");
      return true;
    },
    leftByReader,
    listRef,
    onHostFilter: onFilterChange,
    // The status line is for a row gone from the reader's Inbox, not one that only left this
    // list's filter or section - a priority changed elsewhere, say - which is still there.
    onOpenRowLeft: (id) => {
      if (!inInbox(id)) setRowLeft(true);
    },
    // The selection calls these from its effect or from `showing` below, after both hooks run.
    ownSendLanded: (id) => ownSend.landed(id),
    ownSendHeld: (row) => ownSend.held(row),
    pane,
    presented,
    region: regionRef,
    rowsReady: !threadRowsPending && (!showDone || !human || answersRead.isFetched),
    snoozeRefused,
    snoozing,
  });
  const ownSend = useInboxOwnSend({
    inInbox,
    presented,
    readsAdopted: adoptedInbox === inbox.data && !threads.adopting,
    release,
    renders,
    retained: paneSelection.retained,
    shownId: pane ? paneSelection.id : undefined,
    threads: threads.rows,
    // The page's own stop as it draws it when a form asks for it (`InboxOwnSend.viewStop`).
    viewStop: () => {
      const stop = paneScroller();
      return stop === null ? listScroller.current : columns ? null : stop;
    },
  });
  // After the selection has settled on this render (`usePaneSelection`'s effect runs first), a
  // write that had ended before this render was made has had its one render to take its row
  // out of the list as the reader's own move: its mark goes.
  useEffect(() => {
    for (const [askId, ended] of writtenHere.current) {
      if (ended !== null && ended < thisRender) writtenHere.current.delete(askId);
    }
    ownSend.afterSelection();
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
  const phoneReading = phonePage && mode === "reading" && paneSelection.id !== undefined;
  /** The drawer's one open row, by its row id, or undefined while every row is closed. In the
   *  drawer a closed row is the short row with its mark checkbox, as the list's rows are, and
   *  the open one is the card: "The open row draws no mark checkbox … The checkbox comes back
   *  when the row closes, one press away" (the design's Part 2, 9.1, the drawer's line; the
   *  INFRA-6758 architect, dispatch://INFRA-6758/comment/42920208-8f79-4f6f-8a54-49c835ad93ab).
   *  Every row drawn as a card left the reader no way to mark one, so the bulk bar counted
   *  nothing the drawer showed. A press on a closed row opens it and a press on the open row,
   *  away from its controls (`InboxRowShell`), closes it again. */
  const [openInDrawer, setOpenInDrawer] = useState<string | undefined>(undefined);
  /** The drawer's own landing: the key that acts inside a card opens its row first
   *  (`inDrawerCard`). */
  const openDrawerRow = useDrawerRowLanding({
    listRef,
    open: setOpenInDrawer,
    openId: openInDrawer,
  });
  /** Whether the keys act on the row the reading column or view shows rather than on the focused
   *  row. */
  const keysOnShownRow = mode === "columns" || mode === "reading";
  const landOnRow = useReadingViewLanding({
    columns,
    open: (id) => {
      setRowLeft(false);
      paneSelection.open(id);
    },
    openId: paneSelection.id,
    reach,
    viewRef: paneRef,
  });
  const { slot: openTiming, start: startOpenTiming } = useInboxOpenTiming(
    paneSelection.id,
    paneRef
  );
  const openRow = (id: string, event?: Event, target?: ReadingViewTarget) => {
    startOpenTiming(id, event);
    landOnRow(id, target);
  };
  /** Opens the focused row below the split width before acting in its reading view. */
  const openFocused = (target?: ReadingViewTarget, event?: Event) => {
    const id = focusedRow()?.dataset.inboxRow;
    if (id !== undefined) openRow(id, event, target);
  };
  /** In the drawer, the key's act inside the card of the row in hand: at once where that row is
   *  open and draws its card, else on the card the row opened for it draws
   *  (`useDrawerRowLanding`). `found` names the control in a row and `act` does with it what the
   *  key does. */
  const inDrawerCard = (
    found: (row: HTMLElement) => HTMLElement | null,
    act: (control: HTMLElement) => void
  ): void => {
    const row = focusedRow();
    if (row === null) return;
    const drawn = found(row);
    if (drawn !== null) {
      act(drawn);
      return;
    }
    const id = row.dataset.inboxRow;
    if (id === undefined) return;
    openDrawerRow(id, (opened) => {
      const control = found(opened);
      if (control === null) return false;
      act(control);
      return true;
    });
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
  // The reader's own Send waits for the server's read, and the selection's own settling hands it
  // on when the row goes (`ownSend`). A decline, and a review from the column's head, hand it on
  // here at the write's answer, and only while it is still the selected question: the list keeps
  // the row where the reader saw it until the server decides their answer (`heldRow`), but a
  // selection that moved on meanwhile - an approval reviewed from the head, a row they walked
  // off - must not be pulled back off the row it moved to.
  const recordAnswered: AskAnswered = (id) => {
    ownSend.markOtherAnswer(id);
    // A review from the column's head lands here too, and its row stays named until the read
    // after it drops the row (`reviewedHere`).
    if (reviewedHere.current.get(id) === "out") reviewedHere.current.set(id, "landed");
    if (keysOnShownRow && paneSelection.selectedNow.current === id) {
      paneSelection.select(paneSelection.nextAfterSelected());
    }
  };
  const rows = () => [...(listRef.current?.querySelectorAll<HTMLElement>(ROW_SELECTOR) ?? [])];
  const step = (delta: 1 | -1, onFocus?: (id: string) => void) => {
    const current = rowAround(document.activeElement);
    if (!showDismissed) {
      roveFocus(rows(), current, delta);
      const id = rowAround(document.activeElement)?.dataset.inboxRow;
      if (id !== undefined) onFocus?.(id);
      return;
    }
    const handle = dismissedWindow.current;
    if (handle === null) return;
    const placed = presented.current;
    const currentId = handle.focusTarget() ?? current?.dataset.inboxRow ?? handle.windowedOrigin();
    const at = currentId === undefined ? -1 : dismissedRowIndex(currentId);
    const next = roveIndex(placed.length, at, delta);
    const target = placed[next];
    if (target !== undefined) {
      const id = rowId(target.row);
      handle.focusRow(id, next, "auto", () => onFocus?.(id));
    }
  };
  const focusInPane = () => paneRef.current?.contains(document.activeElement) === true;
  const focusInList = () => listRef.current?.contains(document.activeElement) === true;
  const listedRow = (id: string | null): HTMLElement | null =>
    id === null
      ? null
      : (listRef.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ??
        null);
  /** The row `l` was pressed on, which may differ from the selected row when the reader focuses
   *  another row without selecting it. Escape returns there from the column. Other ways in
   *  leave this unset or record the row the column shows.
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
   *  not that case: Chromium blurs it as it is disabled, before React removes it, so the
   *  wrapper's `onBlur` reads the focus leaving for the body and drops the record, and Escape
   *  then goes to the row of the question the column shows. A control held under the reader's
   *  press while its write is out - the head's Assign to me and Snooze, a thread's Reply and its
   *  box - is never disabled: it is held by `aria-disabled` (`held-press.ts`), the box read-only
   *  as well, so it keeps the focus, and the record stands. */
  const paneReturn = useRef<string | null>(null);
  /** The question the column was showing when this component last looked, which is how the
   *  layout effect below tells a commit that changed it from one that did not, and what the
   *  column's noted focus is told to be in (`paneFocus`). Nothing else writes it, so the record
   *  itself still names a row and nothing more. */
  const shownQuestion = useRef<string | undefined>(undefined);
  /** The element in the column that holds the focus, the column's wrapper it is in (`pressMadeIn`
   *  reads it, since it can go with the element) and the question the column shows, as the
   *  document's `focusin` below notes them, forgotten where the focus leaves the column
   *  (`followFocus`, `forgetPaneReturn`, `move`). The column's own hand-off (below `paneScroller`)
   *  is the one writer of `ownLeave`, its decision at the commit that takes the element away, and
   *  makes the note anew without it once the column shows another question with the element still
   *  in the page (`components/focus-place.ts`'s doc has the rule). */
  const paneFocus = useRef<{
    element: Element;
    pane: Element;
    question: string | undefined;
    ownLeave?: boolean;
  } | null>(null);
  /** The list row that held the reader's focus when the Inbox last looked, or null where none
   *  did: what the row hand-off below reads once a commit has taken that row away (below
   *  `paneScroller`). Three places write it: the document's `focusin` below, at every focus move,
   *  since a focus moved into the row the column already shows - a pick of that row, Escape from
   *  the column - commits nothing; the row hand-off, after each commit but one at which it waits
   *  for the column to be drawn, where it keeps the row it found gone; and the Escape that blurs
   *  the focused row (`back`), whose focus falls to the body and raises no `focusin`. A focus that
   *  leaves a row for no element, such as a click on nothing outside the list, raises no
   *  `focusin` either, so the ref still names that row until the row hand-off notes the focus
   *  again. */
  const rowFocus = useRef<HTMLElement | null>(null);
  /** Where `rowFocus`'s row stands among the list's rows in the list layout (`placeAmongRows`),
   *  as noted by the document's `focusin` and after each commit the row hand-off does not wait
   *  for the column. Each writes -1 outside that layout or with no row; `back` also clears it.
   *  The list-layout hand-off lands by this place after the row goes. */
  const rowFocusPlace = useRef(-1);
  /** The last committed layout, read by the document's `focusin` listener. */
  const modeNow = useRef(mode);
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
  // takes nothing it still needs. The same listener notes the element the focus lands on inside
  // the column for the column's own hand-off (`paneFocus`), and forgets it wherever the focus
  // lands outside a column still drawn. While the column is being let go, `paneRef` is already
  // null: React detaches the wrapper's ref before the cleanups of the refs inside it. The card's
  // form hands the focus to the column's stop only once that commit is done and only while the
  // column still shows its ask (`useAnswerFormFocus`'s `handOffFocus`), so a column that goes
  // takes no such focus, and the focus falls to the body, which raises no `focusin`: the note
  // stands for the column drawn next to hand the focus to its own stop. A form that the reader's
  // own Send took away hands off through `useSendFormRef` (`own-send-landing.ts`): the focus
  // falls to the body the same way, so the note stands then too. It also notes a control of the
  // phone's bars the focus lands on, for their own hand-off (`phoneBarFocus`), and forgets it
  // wherever else the focus lands.
  //
  // One listener for this component's life, not one put up and taken down around each record:
  // the record is a ref precisely so that `l` commits nothing, so there is no render to hang a
  // record-shaped subscription on, and making one would mean rendering the Inbox twice per `l`.
  // The handler reads refs alone and nothing of this render, so it never goes stale and the
  // effect has nothing to depend on: it binds once on mount, unbinds on unmount, and no render
  // in between churns it.
  useEffect(() => {
    const followFocus = () => {
      // `focusin` fires once the focus has landed, so the document already names where.
      const focused = document.activeElement;
      rowFocus.current = rowAround(focused);
      rowFocusPlace.current =
        modeNow.current === "list" ? placeAmongRows(listScroller.current, rowFocus.current) : -1;
      phoneBarFocus.current = null;
      if (focused instanceof HTMLElement && regionRef.current?.contains(focused)) {
        const matchingControl = PHONE_ITEM_CONTROLS.find((selector) => focused.matches(selector));
        const bar = bulkBarRef.current;
        const selected = bar?.contains(focused) === true;
        // The selection bar is noted for an item control alone; the strip and the list's own bar
        // for any control of theirs.
        const place =
          selected && matchingControl !== undefined
            ? bar
            : (focused.closest(PHONE_READING_STRIP) ?? focused.closest("[data-inbox-phone-bar]"));
        if (place !== null) {
          phoneBarFocus.current = {
            element: focused,
            matchingControl,
            place,
            row: paneRef.current?.dataset.inboxReadingRow,
            selected,
          };
        }
      }
      const pane = paneRef.current;
      if (focused !== null && pane?.contains(focused) === true) {
        paneFocus.current = { element: focused, pane, question: shownQuestion.current };
        return;
      }
      paneReturn.current = null;
      if (paneRef.current !== null) paneFocus.current = null;
    };
    document.addEventListener("focusin", followFocus);
    return () => document.removeEventListener("focusin", followFocus);
  }, [bulkBarRef]);
  /** The drop a focus that lands nowhere makes, which is the half of fact (b) no `focusin`
   *  reports: React's `onBlur` bubbles from the column's descendants, so a reader whose control
   *  blurs itself, or who clicks the page outside its focusable `main`, has left the column with
   *  `document.body` holding the focus, and nothing is focused for the listener above to read.
   *
   *  Where the focus went is `relatedTarget`, and `document.activeElement` where the event names
   *  none, because those two nulls mean opposite things: a window or tab blur moves no focus and
   *  keeps the record, while a focus that left for the body drops it. The routes out that land
   *  on a node are this handler's too, an event before the listener above reads them, so what
   *  needs it is only the focus that lands nowhere. The column's noted focus (`paneFocus`) is
   *  dropped with the record, here as in the listener above. */
  const forgetPaneReturn = (event: FocusEvent<HTMLDivElement>) => {
    if (!event.currentTarget.contains(event.relatedTarget ?? document.activeElement)) {
      paneReturn.current = null;
      paneFocus.current = null;
    }
  };
  /** One way back for both halves of Escape: the recorded origin, else the pane's selected row.
   * In Dismissed, either row can still be loaded without being drawn. */
  const paneWayBack = (): (() => void) | null => {
    const handle = dismissedWindow.current;
    if (handle === null) {
      const row = listedRow(paneReturn.current) ?? paneSelection.selectedRow();
      return row === null ? null : () => row.focus();
    }
    const returnTo = (id: string | null | undefined) => {
      if (id == null) return null;
      const index = dismissedRowIndex(id);
      return index === -1 ? null : () => handle.focusRow(id, index);
    };
    return returnTo(paneReturn.current) ?? returnTo(paneSelection.id);
  };
  /** Whether the column shows an ask that its own read (`askThreadQuery`, which its card and an
   *  approval's exchange draw from) says the server has closed - answered or resolved elsewhere -
   *  while the Inbox's read, not yet asked again, still lists its row. */
  const shownQuestionClosed = (): boolean => {
    const id = paneSelection.id;
    if (id === undefined || byId.get(id)?.kind !== "ask") return false;
    const state = queryClient.getQueryData<AskRead>(askThreadQuery(id).queryKey)?.ask.state;
    return state !== undefined && state !== "open";
  };
  /** Arms the column's own hand-off (below `paneScroller`) for a key of the reader's that acts
   *  with the focus in the column - `j`, `k` and `e` - as a press in the column arms it
   *  (`PaneFrame`'s `armOnPress`): the commit that key's step or dismissal makes, which takes the
   *  question away, is then a loss the reader caused (`armHandOff`, `pressMadeIn`). A key from
   *  anywhere else arms nothing here. */
  const armPaneKey = () => {
    const focused = document.activeElement;
    const pane = paneRef.current;
    if (focused !== null && pane?.contains(focused) === true) armHandOff(focused, pane);
  };
  /** Arms the phone's hand-off between its bars (after the column's own, below `paneScroller`) for
   *  a key of the reader's that marks or unmarks rows - `x` and Shift+X - with the focus on the
   *  control that hand-off has noted (`phoneBarFocus`), as `armPaneKey` arms the column's for a key
   *  in the column: the selection bar's coming or going that key makes is then the reader's own act
   *  (`armHandOff`, `pressMadeIn`). Armed at the Inbox's region, which stays in the page when the
   *  bar goes and takes the item control it held with it. A key from anywhere else arms nothing
   *  here. */
  const armPhoneBarKey = () => {
    const held = phoneBarFocus.current;
    const region = regionRef.current;
    if (held !== null && region !== null && held.element === document.activeElement) {
      armHandOff(held.element, region);
    }
  };
  /** One step of the reader's, in whichever mode the Inbox is in. Beside the list, focus on the
   *  selected row or in its column moves to the destination before selection swaps the pane.
   *  An undrawn destination uses the window's existing request, owned by a row or the list's
   *  own stop rather than a column that selection may disconnect.
   *
   *  A closed question leaves focus in the column, as it does after the Inbox read removes its
   *  row. The narrow reading view has no visible list to focus.
   *
   *  A step taken with the focus in the column is the reader's own act there, so it arms the
   *  column's hand-off as a press in the column does (`armPaneKey`). */
  const move = (delta: 1 | -1, event: Event, onFocus?: (id: string) => void) => {
    const inPane = focusInPane();
    const inColumn = mode === "columns" && inPane;
    if (inPane) armPaneKey();
    else paneFocus.current = null;
    if (!keysOnShownRow) {
      step(delta, onFocus);
      return;
    }
    const next = paneSelection.neighbour(delta);
    if (next === undefined) return;
    const from = mode === "columns" ? paneSelection.selectedRow() : null;
    const handle = dismissedWindow.current;
    const index = handle === null ? -1 : dismissedRowIndex(next);
    if (inColumn && handle?.focusTarget() !== undefined) {
      // Escape has a still-owned column origin. Leave it before selection can replace it.
      if (from !== null) from.focus({ preventScroll: true });
      else if (listScroller.current !== null) focusOwnStop(listScroller.current);
      const destination = listedRow(next);
      if (destination !== null) destination.focus({ preventScroll: true });
      else handle.focusRow(next, index, "auto");
    } else if (
      from !== null &&
      (inColumn ? !shownQuestionClosed() : from.contains(document.activeElement))
    ) {
      const destination = listedRow(next);
      if (destination !== null) destination.focus({ preventScroll: true });
      else if (handle !== null && index !== -1) {
        if (inColumn) from.focus({ preventScroll: true });
        handle.focusRow(next, index, "auto");
      }
    } else if (mode === "columns" && from === null && index !== -1) {
      handle?.carryFocus(next, index);
    }
    startOpenTiming(next, event);
    paneSelection.select(next);
    onFocus?.(next);
  };
  /** Shift changes a column's range immediately after selection; list mode waits for focus. */
  const moveInRange = (delta: 1 | -1, event: Event) => {
    const at = keysOnShownRow
      ? paneSelection.selectedNow.current
      : (dismissedWindow.current?.focusTarget() ?? focusedRow()?.dataset.inboxRow);
    move(delta, event, (id) => {
      if (id !== at && byId.has(id)) markRange(id, false);
    });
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
  /** Where a hand-off puts a focus that went with what held it. `undefined` when all four hold:
   *  the commit draws no column focus stop (`paneScroller` answers null), the focus is lost
   *  (`focusLost`), the layout is `columns`, and the list holds a row (`presented`); the caller
   *  then waits for the commit the selection's settling makes, which draws the column. Otherwise,
   *  while the focus is lost, the column's own focus stop, which is null where no column is
   *  drawn; and null while the focus is not lost. */
  const lostFocusStop = (): HTMLElement | null | undefined => {
    const stop = paneScroller();
    const lost = focusLost();
    if (stop === null && lost && mode === "columns" && presented.current.length > 0) {
      return undefined;
    }
    return lost ? stop : null;
  };
  // The column's own hand-off (`paneFocus`): at the commit that takes the noted element away it
  // decides whether the question's own Send took it (`ownSend.leaving`), and there, or at the
  // commit that draws the next question's column where that one draws none, it moves the lost
  // focus to the column's stop for that Send, or for a press or a key of the reader's armed in the
  // column once it shows another question (`pressMadeIn`), and with no column stop drawn to the
  // list's own stop as `focusEmptyList` says. A note still in the page once the column shows
  // another question is made anew for that question (`components/focus-place.ts`'s doc has the
  // rule).
  useLayoutEffect(() => {
    const noted = paneFocus.current;
    if (noted === null) return;
    const question = noted.question;
    if (noted.element.isConnected) {
      const shown = shownQuestion.current;
      if (question !== shown) {
        paneFocus.current = { element: noted.element, pane: noted.pane, question: shown };
      }
      return;
    }
    noted.ownLeave ??= question !== undefined && ownSend.leaving(question);
    const stop = lostFocusStop();
    if (stop === undefined) return;
    paneFocus.current = null;
    const ownLeave = noted.ownLeave;
    if (stop === null) {
      const readerWrite = ownLeave || (question !== undefined && leftByReader(question));
      focusEmptyList(listScroller.current, noted.element, readerWrite);
    } else if ((paneSelection.id !== question && pressMadeIn(noted.pane)) || ownLeave) {
      stop.focus({ preventScroll: true });
    }
  });
  // The hand-off of a list row that held the reader's focus (`rowFocus`) once a commit has taken
  // it away: where the row's own Send let it follow the read (`ownSend.leaving` at that commit, or
  // `rowGone` kept from a commit that drew no column to the next), it moves the focus with no
  // scroll to the column's stop, from which the column's own hand-off above decides again as the
  // column goes, or below 1280 px to where the row stood among the rows (`landWhereRowStood`).
  // Where the commit draws no column or view stop, it moves a loss of the reader's to the list's
  // own stop where the list holds no row (`focusEmptyList`; `components/focus-place.ts`'s doc has
  // the rule).
  /** The row the hand-off below found gone at a commit that drew no column yet, its own Send
   *  letting it leave: the decision that hand-off keeps for the commit that draws the column's
   *  focus stop. Null at every other commit. */
  const rowGone = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    modeNow.current = mode;
    const noted = rowFocus.current;
    const id = noted?.dataset.inboxRow;
    const leaves =
      noted?.isConnected === false &&
      id !== undefined &&
      (rowGone.current === noted || ownSend.leaving(id));
    rowGone.current = null;
    const list = listScroller.current;
    if (leaves && mode === "columns") {
      const stop = lostFocusStop();
      if (stop === undefined) {
        rowGone.current = noted;
        return;
      }
      stop?.focus({ preventScroll: true });
    } else if (leaves && mode === "list" && list !== null && focusLost()) {
      landWhereRowStood(list, rowFocusPlace.current, "rows");
    }
    if (noted?.isConnected === false && paneScroller() === null) {
      const readerWrite = leaves || (id !== undefined && leftByReader(id));
      focusEmptyList(list, noted, readerWrite);
    }
    rowFocus.current = rowAround(document.activeElement);
    rowFocusPlace.current = mode === "list" ? placeAmongRows(list, rowFocus.current) : -1;
  });
  // A press on a row's mark arms the phone's hand-off between its bars (below) while that hand-off
  // has a control of those bars noted (`phoneBarFocus`), as the selection bar arms one while it is
  // drawn (`SelectionBar`): with no bar drawn yet, nothing else arms for the mark whose tick brings
  // the bar, and a click that moves no focus, as a script's does, leaves the focus on the list's
  // own bar, which the bar's coming hides. A press that focuses the mark first has dropped the
  // note (`followFocus`), so it arms nothing here. Heard on the document (`armAtRowMarks`), before
  // the row's own handler marks the row. What it accepts reads refs alone, so it binds once on
  // mount.
  useEffect(
    () =>
      armAtRowMarks(
        (mark) => phoneBarFocus.current !== null && regionRef.current?.contains(mark) === true
      ),
    []
  );
  // The phone's hand-off between its bars (`phoneBarFocus`). On a phone the selection bar stands
  // in the reading strip's place, and in the list's own bar's, while rows are marked: its coming
  // takes away the strip's control that held the focus, or hides the list bar's, and its going
  // takes away the item control it held, each with no focus event, so the note made before the
  // commit is read after it. Where that coming or going is the reader's own act - a press or a key
  // of theirs made in this Inbox is still armed (`pressMadeIn`, read of the bar or strip the
  // control stood in, which may have gone with it, and of the Inbox's region) - the focus goes,
  // with no scroll, to the same item control in the bar or the strip that came, else to the
  // reading view's own stop (`paneScroller`), else to the bar's first control, and only where no
  // other control has taken the focus in the meantime. The reader's acts that bring the bar or
  // take it away arm so: their `x` or Shift+X on the noted control (`armPhoneBarKey`), a press on
  // a row's mark (above), and Clear selection or a bar action whose write empties the selection,
  // which arm at the bar's root (`SelectionBar`). Escape from a control of the bar over the
  // reading view leaves the view (`leave-reading`) and keeps the marks, so it drops the note rather
  // than taking the bar away. A coming or going the reader did not cause - a refetch, or another
  // session's change, that takes the marked rows out of the list, with nothing of theirs armed -
  // leaves the focus where the loss left it, on the body, and nothing scrolls, as
  // `components/focus-place.ts` answers every such loss. The note is dropped once the page is no
  // longer the phone's, or the reading view shows another row.
  useLayoutEffect(() => {
    const held = phoneBarFocus.current;
    if (held === null) return;
    const stillFocused = document.activeElement === held.element;
    if (!phonePage || held.row !== paneRef.current?.dataset.inboxReadingRow) {
      phoneBarFocus.current = null;
      return;
    }
    if (held.selected === bulkBarShown) {
      if (!stillFocused) phoneBarFocus.current = null;
      return;
    }
    if (!stillFocused && !focusLost()) {
      phoneBarFocus.current = null;
      return;
    }
    const region = regionRef.current;
    if (!pressMadeIn(held.place) && (region === null || !pressMadeIn(region))) {
      phoneBarFocus.current = null;
      return;
    }
    const bar = bulkBarRef.current;
    const destination = bulkBarShown ? bar : paneRef.current?.querySelector(PHONE_READING_STRIP);
    const match =
      held.matchingControl === undefined
        ? null
        : destination?.querySelector<HTMLElement>(held.matchingControl);
    // The item buttons appear in the commit after the bar supplies their portal host.
    if (
      bulkBarShown &&
      phoneReading &&
      match == null &&
      held.matchingControl !== undefined &&
      phoneItemControlsHost === null
    ) {
      return;
    }
    phoneBarFocus.current = null;
    const target =
      match ??
      (phoneReading ? paneScroller() : bar === null ? null : firstFocusableIn(bar, () => true));
    target?.focus({ preventScroll: true });
  });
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
  /** The hand's own question's card: the hand itself in the column, else the first card in the
   *  row. */
  const cardOf = (hand: HTMLElement): HTMLElement | null =>
    hand.matches(ASK_CARD) ? hand : hand.querySelector<HTMLElement>(ASK_CARD);
  /** Every control `selector` names in the hand's own question, in the order it draws them, and
   *  none of another question's: the card of a question written as a decision block holds the
   *  whole live document under its own options (`AskBody`'s document panel), and every other
   *  open block of that document hosts a card of its own in there, whose options and answer box
   *  are that block's. In the list the hand is the row, whose own card is the first one in it. */
  const cardControls = (hand: HTMLElement, selector: string): HTMLElement[] => {
    const card = cardOf(hand);
    return [...hand.querySelectorAll<HTMLElement>(selector)].filter(
      (found) => card === null || found.closest(ASK_CARD) === card
    );
  };
  /** The first control `selector` names in the hand's own question (`cardControls`), found
   *  without gathering the rest: the shortcuts' `when`s ask it on every key press. */
  const inAnswerHand = (selector: string): HTMLElement | null => {
    const hand = answerHand();
    if (hand === null) return null;
    const card = cardOf(hand);
    for (const found of hand.querySelectorAll<HTMLElement>(selector)) {
      if (card === null || found.closest(ASK_CARD) === card) return found;
    }
    return null;
  };
  // The bar is reached through its own ref, which holds wherever the header draws it.
  const bulkPicker = () => bulkBarRef.current?.querySelector<HTMLElement>(BULK_PICKER_SELECTOR);
  // Which row `h` was pressed on, so Escape from the bulk picker - which sits above the bands and
  // has no row to fall back through - is one level out rather than a dead end.
  const pickerOrigin = useRef<string | null>(null);
  useKeymapScope(keymapScope);
  // The selected question's card takes its keys first: the `ask` scope stands above the list's
  // own. The drawer is a dialog, which consults its own scope alone, so there the card's keys
  // go on the dialog's scope instead.
  const cardScope: KeymapScope = keymapScope === DIALOG_SCOPE ? keymapScope : "ask";
  useKeymapScope(cardScope === "ask" ? "ask" : null);
  /** Whether the focus is in a dialog the list itself holds - a card's Decline to answer, drawn
   *  in its row - which, as the innermost dialog, owns the keyboard: Escape closes it before
   *  anything of the list under it. On the page a dialog's scope masks the list's keys already;
   *  in the drawer both are the `dialog` scope's, so there the list's keys stand down for it. */
  const inHeldDialog = () => {
    const modal = closestMatching(document.activeElement, '[aria-modal="true"]');
    return modal !== null && rowAround(modal) !== null;
  };
  /** The card the Inbox's card keys act on: the selected question's (`answerHand`), but none
   *  while the focus is inside an ask card on a page that consults the `ask` scope, where that
   *  card's own keys act on it (`AskBody`) - so one key never has two bindings acting at once.
   *  In the drawer a card's own keys are never consulted, so the Inbox's act there, on the card
   *  holding the focus, else on the focused row's. None while the compose dialog is open, whose
   *  keys every key is (`listKeys`). */
  const cardHand = () =>
    composing
      ? null
      : cardScope === "ask"
        ? outsideAskCard()
          ? answerHand()
          : null
        : inHeldDialog()
          ? null
          : (closestMatching(document.activeElement, "[data-ask-card]") ?? answerHand());
  /** Whether the card in hand is asking back, where Escape returns its box to answering
   *  (`ask-card-keys.ts`) and the list's own Escape waits. */
  const askingBackInHand = () => cardHand()?.querySelector(ASKING_BACK_SELECTOR) != null;
  /** Where `back` takes the reader one level out: from inside a row to the row, from a row off
   *  it, and from the reading column to the row it shows. Escape's order is inner first: a card
   *  asking back, then this, then the selection the rows were marked with (`clear-selection`).
   *  Below 1280 px a row's reading view hides the list, so there is no row to come back to:
   *  `leave-reading` is that width's Escape, and this one stands down there. */
  const backApplies = () =>
    mode !== "reading" &&
    !askingBackInHand() &&
    (rowAround(document.activeElement) !== null ||
      (mode === "columns" && focusInPane() && paneWayBack() !== null));
  /** The list's own keys. While the compose dialog is open every key is the dialog's: in the
   *  drawer this list's keys stand in the dialog scope beside the dialog's, where `j` or Escape
   *  would act on the list under it, so the list lets its keys go until the dialog closes. In the
   *  drawer they also stand down while a dialog the list holds is open. */
  const listKeys = (bindings: readonly KeyBinding[]): KeyBinding[] =>
    composing
      ? []
      : keymapScope === DIALOG_SCOPE
        ? bindings.map((binding) => ({
            ...binding,
            when: () => !inHeldDialog() && binding.when?.() !== false,
          }))
        : [...bindings];
  // The card's own `1`–`9` and Enter, which act on the card the reading column or the focused
  // row shows. Below 1280 px with no row open the list's own `1`–`9` and Enter open the focused
  // row instead (`open-option`, `open-row`), so these stand down there.
  const cardLead: KeyBinding[] = [
    {
      effect: "moves nothing",
      id: "option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: "Pick an option",
      run: (event) => {
        const options = cardHand()?.querySelectorAll<HTMLElement>("[data-ask-option]");
        options?.[Number(event.key) - 1]?.click();
      },
      when: () => mode !== "list" && cardHand()?.querySelector("[data-ask-option]") != null,
    },
    {
      effect: "moves the reader",
      id: "answer",
      keys: "Enter",
      label: "Put the cursor in the answer box",
      // The answer box stands in place in every ask body (`ask-body/AskBody.tsx`), the compact
      // one a decision block hosts among them, so Enter puts the caret in it.
      run: () => inAnswerHand("[data-ask-answer]")?.focus(),
      // Enter is the list's key: it carries the reader from the row they are on into the
      // column's answer box. Everywhere else the key belongs to the control that holds the
      // focus - the card's own `Ask back instead` or an option inside the column, a row's owner
      // link, a band's fold, the bulk-snooze bar, a filter control - and the registry's handler
      // calls `preventDefault` for every binding that fires, so a binding that claimed the key
      // there would press nothing. It fires from a row itself, with the focus on nothing
      // (`document.body`), where a reader who has pressed no key yet stands, and from the
      // column's own focus stop, where the column's hand-off puts a focus its question took with
      // it, so the key opens the question shown next as it would from the body. `h` stands down
      // inside an ask card for the same reason (`outsideAskCard`). Below 1280 px the row is
      // hidden with the list once its view is open, and the view's scroller, where the pick
      // left the focus, stands in for it: the Inbox control beside it keeps its own Enter.
      when: () =>
        mode !== "list" &&
        (keysOnShownRow
          ? (focusedRow() !== null ||
              document.activeElement === document.body ||
              document.activeElement === paneScroller()) &&
            inAnswerHand("[data-ask-answer]") !== null
          : inAnswerHand("[data-ask-answer]") !== null),
    },
  ];
  // The lead goes in with the card's other keys, in the help's order.
  useAskCardKeys(cardHand, cardLead, cardScope);
  // Quote reply and Define on words of a thread the list or the column shows
  // (`threads/quote-reply.ts`), the selection bar's two keys. The card in hand quotes and defines
  // its own question's words with its own `q` and `d`, and these stand down while the card's apply
  // (in the drawer all of them are the dialog's scope). An ask's card drawn in a thread row's body
  // is the card in hand while the reading column is hidden (the drawer, a page too narrow for it)
  // and the row itself holds the focus, where a press on the card's words leaves it. It is none
  // with the column shown, which finds its card by the selected row's id, the thread's and never
  // the ask's, and none with the focus off the row (the drawer's Close): there the bar's Define
  // over its question needs its `d` here.
  useKeymap(
    keymapScope,
    listKeys([
      quoteReplyKey(
        "Quote selected words in a reply",
        quoteSelection,
        () => askCardActions(cardHand())?.hasSelection() !== true && quotableSelection() !== null
      ),
      defineSelectionKey(
        () =>
          askCardActions(cardHand())?.canDefine() !== true &&
          quotableSelection()?.define !== undefined
      ),
    ])
  );
  const inboxKeys: KeyBinding[] = [
    // Movement is what the arrow keys are for; a palette row that moves the cursor helps nobody.
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next row",
      palette: false,
      run: (event) => move(1, event),
      when: () => rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous row",
      palette: false,
      run: (event) => move(-1, event),
      when: () => rows().length > 0,
    },
    {
      effect: "moves the reader",
      id: "arrows",
      keys: ["ArrowDown", "ArrowUp"],
      label: `Next / previous row while ${arrowsWhen}`,
      run: (event) => move(event.key === "ArrowDown" ? 1 : -1, event),
      when: arrowsMove,
    },
    {
      // A compact row has no answer box until opened. An already open card owns its Enter.
      effect: "moves the reader",
      id: "open-row",
      keys: "Enter",
      label: "Open the focused row",
      run: (event) => {
        if (mode === "list") {
          openFocused(undefined, event);
          return;
        }
        inDrawerCard(
          (row) => cardControls(row, "[data-ask-answer]")[0] ?? null,
          (box) => box.focus()
        );
      },
      when: () =>
        focusedRow() !== null &&
        (mode === "list" ||
          (mode === "cards" &&
            handRow()?.kind === "ask" &&
            askCardActions(cardHand()) === undefined)),
    },
    {
      effect: "moves the reader",
      id: "open-option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: `Select option 1–9 of the ${acted} ask`,
      run: (event) => {
        const index = Number(event.key) - 1;
        if (mode === "list") {
          openFocused({ index, kind: "option" }, event);
          return;
        }
        inDrawerCard(
          (row) => cardControls(row, "[data-ask-option]")[index] ?? null,
          (option) => option.click()
        );
      },
      when: () =>
        focusedAskWithOptions() !== undefined &&
        (mode === "list" || (mode === "cards" && askCardActions(cardHand()) === undefined)),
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
          loadWholePage(row.thread.ref);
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
      run: (event) => {
        // Closed compact rows have no Copy reference; their open head does.
        if (mode === "list" && inHand(COPY_REF_SELECTOR) === null) {
          openFocused({ kind: "copy-ref" }, event);
          return;
        }
        if (mode === "cards") {
          inDrawerCard(
            (row) => row.querySelector<HTMLElement>(COPY_REF_SELECTOR),
            (control) => reach(control, (copy) => copy.click())
          );
          return;
        }
        const copy = inHand(COPY_REF_SELECTOR);
        if (copy !== null) reach(copy, (control) => control.click());
      },
      when: () => {
        if (mode !== "list" && mode !== "cards") return inHand(COPY_REF_SELECTOR) !== null;
        const row = handRow();
        if (row === undefined) return false;
        if (row.kind === "ask") return true;
        return row.kind === "answered"
          ? answeredReferenceRoute(row.answered) !== undefined
          : threadReferenceRoute(row.thread) !== undefined;
      },
    },
    {
      // A message to one or more agents, from the page and from the drawer alike. In a text field
      // the key types the letter, as every single-key binding does. The card in hand keeps its
      // own `n`, Decline to answer: on the page its keys stand in the `ask` scope above this one,
      // and in the drawer, where both stand in the dialog's scope, this one stands down for it.
      effect: "moves the reader",
      id: "compose",
      keys: "n",
      label: "Write a message to one or more agents",
      run: onCompose,
      when: () => cardScope === "ask" || askCardActions(cardHand())?.decline === undefined,
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back to the row, then clear the focused row",
      run: () => {
        if (mode === "columns" && focusInPane()) {
          paneWayBack()?.();
          return;
        }
        const row = rowAround(document.activeElement);
        if (row === focusedRow()) {
          // The focus falls to the body, which takes no `focusin`, so `rowFocus` is cleared here.
          row?.blur();
          rowFocus.current = null;
          rowFocusPlace.current = -1;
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
      // A card asking back takes Escape first, returning to answering without leaving it.
      when: backApplies,
    },
    {
      // Below the split width the reading view stands in the list's place, so one level out of
      // it is the list, at the row the reader left (`pane-selection.ts`). In the answer box, a text
      // input or the document's editor Escape is that field's own, and leaving the whole view
      // from there would be a bigger move than the reader pressed for; the card's frame head -
      // Snooze, Priority, Dismiss, the "⋯" - carries the Inbox's own controls for the row and
      // holds no text of the reader's, so Escape there is the way back to the row, as it was
      // from the loose head line the frame head took over (the design's Part 2, 9.2; step 9's
      // review, fix 5). Inside the question's card - an option, a button - one level out is the
      // view itself, its scroller, where the next Escape is the list: the options the reader
      // picked are the card's own state, and closing the view would drop them. Registered ahead
      // of `clear-selection`, so the marks the bar holds outlast it. Not a palette row, for the
      // reason `clear-selection` gives.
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
        !(document.activeElement !== null && takesText(document.activeElement)) &&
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
        if (id === undefined) return;
        // From a control of the phone's bars, the bar's coming or going is the reader's own act
        // there (`armPhoneBarKey`).
        armPhoneBarKey();
        onMark(id);
      },
      when: () => markableRow() !== undefined,
    },
    {
      // The range from the anchor to the row in hand, as a shift-click on its checkbox takes it.
      // It walks the list with the row in hand as `x` does, so it is no palette row either.
      effect: "moves nothing",
      id: "select-range",
      keys: "Shift+X",
      label: `Select or deselect the rows from the last one marked or unmarked without Shift to the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow();
        if (id === undefined) return;
        // As `x` arms from a control of the phone's bars (`armPhoneBarKey`).
        armPhoneBarKey();
        markRange(id, true);
      },
      when: () => markableRow() !== undefined,
    },
    {
      effect: "moves the reader",
      id: "next-in-range",
      keys: "Shift+J",
      label: "Next row, taking the range to it",
      palette: false,
      run: (event) => moveInRange(1, event),
      when: () => markableRow() !== undefined,
    },
    {
      effect: "moves the reader",
      id: "previous-in-range",
      keys: "Shift+K",
      label: "Previous row, taking the range to it",
      palette: false,
      run: (event) => moveInRange(-1, event),
      when: () => markableRow() !== undefined,
    },
    {
      // The row goes, and the selection and the column with it to the next row.
      effect: "moves the reader",
      id: "dismiss",
      keys: "e",
      // The row goes out of the Inbox, and in Done back into it; the selection then moves to the
      // next row, as it does after a snooze. An Ask or an Approval row has no Dismiss, and nor
      // has an answered ask in Done whose thread is in the Inbox, so the key does nothing on one.
      label: showHandled
        ? `Move the ${acted} thread back to the Inbox`
        : `Dismiss the ${acted} thread`,
      run: () => {
        const named = dismissableRow();
        if (named === undefined) return;
        // From the column, the thread's going is the reader's own loss there (`armPaneKey`).
        armPaneKey();
        dismissRows([named]);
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
      run: (event) => {
        if (selectedAsks.length > 0) {
          if (phoneReading) {
            phoneOverflow.current?.focus(BULK_PICKER_SELECTOR);
          } else {
            bulkPicker()?.focus();
          }
          return;
        }
        if (mode === "list") {
          openFocused({ kind: "snooze" }, event);
          return;
        }
        if (mode === "cards") {
          inDrawerCard(
            (row) => row.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR),
            (control) => reach(control, (snooze) => snooze.focus())
          );
          return;
        }
        // The selected short row carries no Snooze of its own: the reading column's head does,
        // for the row it is showing.
        const snooze = inHand(ROW_SNOOZE_SELECTOR);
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
        ((mode === "list" || mode === "cards") && focusedAskToSnooze() && outsideAskCard()) ||
        (inHand(ROW_SNOOZE_SELECTOR) !== null && (!keysOnShownRow || outsideAskCard())),
    },
    {
      // Plain keys otherwise belong to the open panel, not the Inbox behind it.
      effect: "moves the reader",
      id: "snooze-in-selection-actions",
      inEditable: true,
      keys: "h",
      label: "Snooze every selected ask",
      palette: false,
      run: () => phoneOverflow.current?.focus(BULK_PICKER_SELECTOR),
      when: () => {
        const focus = document.activeElement;
        return (
          phoneReading &&
          selectedAsks.length > 0 &&
          focus !== null &&
          !takesText(focus) &&
          phoneOverflow.current?.contains(focus) === true
        );
      },
    },
    {
      effect: "moves the reader",
      id: "back-from-bulk",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the bulk snooze picker",
      run: () => {
        // In the reading view the view's scroller, where the bar's actions came from. Else the
        // row `h` was pressed on, else the first row, passing over every row the bar's own
        // Snooze write is over while that write is pending (`bulkSnoozing`, which the bar empties
        // once the write settles, a refusal or a stop included). The list keeps such a row in its
        // band only until the write lands, and its move into a folded Later then is no press's
        // doing (`causedByReader`), so a focus put on it would fall to the body. With no drawn
        // row left that the bar's write is not taking away, the bar itself is the level out: it
        // holds the count and the way to clear it.
        (mode === "reading"
          ? (paneScroller() ?? bulkBarRef.current)
          : ([listedRow(pickerOrigin.current), ...rows()].find(
              (row) => row !== null && !bulkSnoozing.has(row.dataset.inboxRow ?? "")
            ) ?? bulkBarRef.current)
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
      // reader marked at the same time would be two undos for one key. So does every step
      // nearer the reader - a card asking back, `back` from anywhere in a row or the column - so
      // one press never both leaves where the reader is and drops what they marked.
      when: () =>
        !askingBackInHand() && !backApplies() && focusedRow() === null && bulkBarShown && !barOpen,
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
        (!phonePage || !bulkBarShown) &&
        (searchRef.current !== null || (phonePage && inbox.isSuccess && viewer !== undefined)) &&
        mode !== "reading",
    },
    {
      // Escape is one level out, and out of the box is the list: the row the column is showing
      // on the page, and the first row in the drawer, where nothing is selected. It is offered
      // only while the focus is in the box, so the three Escapes above are untouched - `back`
      // and `back-from-bulk` both answer false there, and `clear-selection` is not `inEditable`
      // at all - and the drawer's own Close waits its turn, the scope's `fallback`
      // (`useDialog`).
      effect: "moves the reader",
      id: "leave-search",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the search box",
      run: () => (paneSelection.selectedRow() ?? rows()[0])?.focus(),
      when: () => searchRef.current !== null && document.activeElement === searchRef.current,
    },
  ];
  useKeymap(keymapScope, listKeys(inboxKeys));

  /** The rows a Snooze of this view is taking, by id, each with the reads the list drew while its
   *  write was out and the write that named it, the row's own or the bar's: from the pick until the
   *  list draws the first read Dispatch answered after that write, which places the row, or until
   *  Dispatch refuses that write. Kept after every commit (below). */
  const snoozedHere = useRef<Map<string, SnoozeName>>(new Map());
  const readsAnswered = useInboxReads();
  /** How many reads of the Inbox the list draws (`useInboxReads`): every one answered so far in a
   *  commit that draws the Inbox's own data, and, in one that draws the older answer the motion
   *  hold keeps while the pointer travels (`adoptedInbox`), as many as when the list last drew its
   *  own. Written by the names' effect (below), before the names read it. */
  const readsDrawn = useRef(0);
  // The bar's hand-off (`useLastMarkedPlace`): after a press of the bar that hands the reader on
  // (a Dismiss, a Move to Inbox, a Snooze once it lands), the target it hands them on to - the
  // row of the item after the marked ones, which takes the focus itself, or the list's empty
  // message (`paneSelection.takeHandOff` below), with the list's own stop (`barStop`) holding the
  // focus until the list draws it. Else the mark of the row the reader marked last while the list
  // holds it, out of sight or not. Dismissed draws an undrawn target before that cancellable
  // hand-off lands. After a press that took the row away: a row the reader can see at its place,
  // else before it, else after it. With no row marked: the first row the reader can
  // see below whatever the page draws over the list. Each is shown whole at its nearest edge. Else
  // the list's own stop, with no scroll (`barStop`). While a press is taking a listed row off this
  // view (`leavingNow`), the landing is owed and made by the commit that takes those rows away: a
  // Dismiss's or a Move to Inbox's rows (`dismissedHere`), and a Snooze's, the bar's and a row's
  // own (`snoozedHere`). The list keeps a snoozed row in its band only until the write lands, and
  // its move into a folded Later then is no press's doing, so a focus put on it falls to the page's
  // body in WebKit. So the name stands until the read that places the row.
  /** Whether a press of the reader's is taking this row off the view: a Dismiss's or a Move to
   *  Inbox's (`dismissedHere`), and a Snooze's, the bar's or a row's own, from the pick until the
   *  list draws the first read answered after its write (`snoozedHere`). The answer the bar's
   *  hand-off is given, which names the reading view's open row past it too (`openRowTaken`), the
   *  one the hand's own hold reads (`seen`, below), and the one the list's anchor reads beside its
   *  own other reasons (`ViewportAnchor`'s `leaving`, below): the rows the hand-off waits for are
   *  the rows the anchor lets go, so once the landing is made, their going moves nothing. The
   *  anchor names the rows of a commit before that commit's layout effects run
   *  (`getSnapshotBeforeUpdate`), where the Snooze names below are still the last commit's,
   *  so a Snooze's write out (`snoozing`, `bulkSnoozing`) names its rows too: the pick's own
   *  commit is named for it. A row named here is never kept on the page for the hand in it: the
   *  hold that keeps a row under the reader's hand would keep this one for the focus the hand-off
   *  parked on it, and the write that takes it away would never land. */
  const leavingNow = (id: string): boolean =>
    dismissedHere(id) || snoozing.has(id) || bulkSnoozing.has(id) || snoozedHere.current.has(id);
  // Below the split width with a row open, the page draws that row's reading view in the list's
  // place and hides the list (`page`'s `readingView`), and a focus put in the hidden list falls to
  // the page's body. So there the hand-off reads the open row alone, as the pane selection names
  // it rather than as the page draws it: the commit that takes the open row off the list draws the
  // list for that one commit, before the selection is handed on to the next row, whose view hides
  // the list again in the commit after it. The open row is the one row; the view draws no mark of
  // its own (`PhoneReadingView`: `x` marks the row there), so that row has no mark to land on; the
  // view itself is that row for where the focus stands (`MarkedList`'s `row`), since it carries no
  // row marker; and the view's scroller is the list's own stop. The open row
  // is named as leaving only where a press of the reader's names it, as every row is
  // (`leavingNow`), and that name stands until the selection is handed on from it
  // (`openRowTaken`), so a landing the bar's press owes waits for the next row's view and lands on
  // its scroller.
  /** The row open in the reading view, by id, while the view stands in the list's place (`mode`
   *  is `reading`), else undefined. */
  const barOpenRow = mode === "reading" ? paneSelection.id : undefined;
  /** The open row whose name a press of the reader's made (`leavingNow`) and the names' effect
   *  below ended as the list let its row go, while the selection is still on it and the list does
   *  not draw it; else undefined. The hand-off's one row is the open row, so its name lasts until
   *  the selection is handed on from it (`MarkedList`'s `leaving`), and the list lets the row go
   *  a commit before that hand-on (`usePaneSelection`'s `settleReadingView`): a Dismiss Dispatch
   *  took names its row only until the page no longer draws it (`forgetDismissed`), and a Snooze
   *  only until the read that moves the row out of its band. Were the name to end there, the
   *  hand-off would find its one row named by nothing and drawn nowhere, make the owed landing on
   *  no mark and no stop, and leave the focus on the page's body in Chromium, Firefox and WebKit.
   *  A row no press named is never here. A press refused or undone while the list draws its row
   *  ends its name there (`leavingNow`), and a row the list draws again ends it here. Written by
   *  the names' effect only. */
  const openRowTaken = useRef<string | undefined>(undefined);
  /** The listed row IDs: in Dismissed every loaded presented row, including rows its window has
   *  not drawn, as its selection covers them; otherwise the DOM's drawn rows. Both the dismissal
   *  names and the bar's order read this list. */
  const listedRowIds = (): string[] =>
    showDismissed
      ? presented.current.map(({ row }) => rowId(row))
      : rows().map((row) => row.dataset.inboxRow ?? "");
  // The names the hand-off reads, kept after every commit and before it reads them in that commit
  // (`useLastMarkedPlace`, below).
  //
  // A Dismiss's name ends once the page no longer draws its row after Dispatch took it
  // (`forgetDismissed`), and not before: a read that has not dropped the row yet still draws it.
  // The Dismissed view draws a window of the rows it holds, and its hand-off reads every one of
  // them (`order`, below), so there the name ends once the list no longer holds the row, drawn or
  // not.
  //
  // A Snooze's name is made while its write is out, with the reads the list draws then, and ends
  // in the first commit that draws a read Dispatch answered after that write (`useInboxReads`). It
  // outlives `snoozing` and `bulkSnoozing`, which empty when the write settles, because a commit
  // after that settle can still draw the row in its band. In WebKit the bar's hand-off can read
  // the row marked last still listed there with no name if the name ends at the settle. The row
  // does not have to wait for that read to leave. In Chromium, with `?group=none`, it can leave in
  // the commit that removes the bar while the read is still held. The hand-off lands once the row
  // leaves (`useLastMarkedPlace` waits only while a named row is listed). The first read answered
  // after the write is the one that places the row out of its band wherever Dispatch took the
  // snooze. No read begun before Dispatch took it can be that read: each snooze
  // write cancels the Inbox's reads in flight at the pick and holds back every read asked while it
  // is out until Dispatch has taken it (`useAskSnooze.tsx`: the row's write through `holds` and
  // `cancelQueries` in `onMutate`, the bar's through `holdBackReads` and `cancelQueries` in
  // `submit`). So a row that read leaves in its band is staying, as a list with no Later band
  // leaves it. A change to the Inbox's data that no read made ends no name: another press's
  // optimistic update, or a refused write's rollback, can change the data after the write's
  // answer and before that read, while the row is still listed where the reader saw it, and a
  // name ended there would leave the row listed with nothing naming it. While the motion hold
  // keeps an older answer drawn, the list draws as many reads as it drew with it (`readsDrawn`).
  // The name ends at once where Dispatch refused the write that made it - the row's own, whose
  // refusal stays with the ask until its next press, or the bar's newest pick - since the
  // rollback has put the row's moment back and the row is staying.
  useLayoutEffect(() => {
    const open = barOpenRow;
    // Whether a press of the reader's names the open row as this commit begins, before the names
    // below can end.
    const named = open !== undefined && leavingNow(open);
    const drawn = new Set(rows().map((row) => row.dataset.inboxRow ?? ""));
    const listed = new Set(listedRowIds());
    forgetDismissed((id) => listed.has(id));
    // A landed review from the column's head names its row until the page no longer draws it, as
    // a Dismiss Dispatch took does (`reviewedHere`): a read that has not dropped the row yet still
    // draws it. The list's anchor reads this name, the hand-off does not.
    for (const [id, review] of reviewedHere.current) {
      if (review === "landed" && !drawn.has(id)) reviewedHere.current.delete(id);
    }
    if (adoptedInbox === inbox.data) readsDrawn.current = readsAnswered;
    const reads = readsDrawn.current;
    const names = snoozedHere.current;
    for (const id of bulkSnoozing) names.set(id, { from: "bar", reads });
    for (const id of snoozing) names.set(id, { from: "row", reads });
    for (const [id, name] of names) {
      if (snoozing.has(id) || bulkSnoozing.has(id)) continue;
      const refused =
        name.from === "row" ? snoozeWrites.of(id).error !== undefined : snoozeRefused(id);
      if (refused || reads > name.reads) names.delete(id);
    }
    // The open row stays named past its press's own name while the list does not draw it: from
    // the commit whose names ended here as the list let it go, until the selection is handed on
    // from it (`openRowTaken`).
    const taken =
      open !== undefined &&
      !drawn.has(open) &&
      (openRowTaken.current === open || (named && !leavingNow(open)));
    openRowTaken.current = taken ? open : undefined;
  });
  /** The reading view while it is drawn for the open row `id`, else null. */
  const barReadingView = (id: string): HTMLElement | null => {
    const view = paneRef.current;
    return id === barOpenRow && view?.dataset.inboxReadingRow === id ? view : null;
  };
  /** The list's own stop for the bar's hand-off: the reading view's scroller while a row is open
   *  in it, else the list column. */
  const barStop = (): HTMLElement | null =>
    barOpenRow === undefined ? listScroller.current : paneScroller();
  /** In the Dismissed view, which draws a window of its loaded rows, has the window draw the loaded
   *  row `id` and lands on its mark once drawn (`MarkedList`'s `drawRow`): shown whole at its
   *  nearest edge, with no scroll of the engine's own, as the hand-off lands a drawn mark. */
  const drawDismissedRow = (id: string, onLand?: (mark: HTMLElement) => void): (() => void) =>
    drawUndrawnRow(id, (row) => {
      const mark = row.querySelector<HTMLElement>(MARK_SELECTOR);
      if (mark !== null && landMarkedControl(mark, bulkBarRef.current)) onLand?.(mark);
    });
  // The bar's Snooze settles after the reading view and column have answered the commit.
  useLayoutEffect(paneSelection.settleBarSnooze);
  // An earlier Dismiss refusal does not decide the landing of a later Snooze.
  const barAction = useRef<"dismiss" | "snooze" | null>(null);
  const landAtPlace = useLastMarkedPlace({
    // The Inbox's own bar, the one that covers its list for a landing: never the project List's,
    // which the document draws under the drawer while List rows are marked.
    bar: () => bulkBarRef.current,
    // A listed row's mark is its own checkbox. The reading view draws none, so the open row there
    // has no mark, and the landing is the view's scroller (`barStop`): the first checkbox in the
    // view would be one of the question's own options.
    control: (id) =>
      barOpenRow === undefined
        ? (listedRow(id)?.querySelector<HTMLElement>(MARK_SELECTOR) ?? null)
        : null,
    // Below the column's width with a row open, the window is not the list the reader sees: the
    // reading view stands in its place, and its one row has no mark to land on.
    drawRow: barOpenRow === undefined && showDismissed ? drawDismissedRow : undefined,
    lastMarked,
    leaving: (id) => leavingNow(id) || id === openRowTaken.current,
    list: barStop,
    order: () => (barOpenRow === undefined ? listedRowIds() : [barOpenRow]),
    pressRefused: barAction.current === "dismiss" && dismissWrite.refusal !== undefined,
    row: barOpenRow === undefined ? undefined : barReadingView,
    shown: bulkBarShown,
    takeHandOff: paneSelection.takeHandOff,
  });

  // The bar's Snooze is held from its pick through the commit after its write's answer
  // (`useHeldThroughAnswer`), as a row's own Snooze is, and the hold keeps the armed hand-off of
  // the pick that made the write live (`holdHandOff`). So the bar's going when the write lands,
  // with the rows it snoozed, is the reader's doing, and its hand-off lands the focus: at the
  // reading column's width the short rows draw no Snooze of their own to hold the pick.
  const bulkSnoozeHeld = useHeldThroughAnswer(bulkSnoozing.size !== 0);

  // The list waits for the asks and the sign-in reads, and says it could not load where a read
  // failed, rather than drawing a list without the rows that read answers for. The header line
  // stands over it in every state, first in one fragment, so the line is the same element from
  // the first draw on: the drawer's close button keeps the focus the dialog gave it as the list
  // lands, and a reader who pressed `f` while the list loaded keeps typing in the same box.
  if (inbox.isPending || whoAmI.isPending) {
    return (
      <>
        {headerLineOf(false)}
        <LoadingSkeleton label="Loading your inbox" />
      </>
    );
  }
  if (inbox.isError || viewer === undefined || place === undefined) {
    return (
      <>
        {headerLineOf(false)}
        <p className={dangerText}>Could not load your inbox.</p>
        {header.kind === "page" ? <InboxWithoutFirstScreenContent /> : null}
      </>
    );
  }
  // Done waits for both of its reads, and names the answers read for a screen reader while it
  // does (the panels design, 8). A read that failed draws the other read's rows, under the line
  // that says which failed (`notices`).
  const doneLoading =
    human &&
    ((answersRead.isPending && !answersRead.isError) || (!threads.ready && !threads.failed));
  if (showDone && doneLoading) {
    return (
      <>
        {headerLineOf(false)}
        <LoadingSkeleton label={DONE_WORDS.loading} />
      </>
    );
  }

  // Which row the list holds in place while the server moves the list under it: the row the
  // reader's hand is on (focus or pointer), with or without the reading column, and a row whose
  // Assign to me, hand-on, answer, decline, question back, reply or review from the column's head
  // is out, whatever the selection does. A row the column is merely showing is not held - the
  // Inbox selects the first row for the reader the moment it opens, and a question the server
  // withdraws, resolves or answers elsewhere must not stay in the list on the strength of a
  // selection nobody made. What the column does with a selected question the server takes away is
  // `paneRow` (`pane-selection.ts`). A row the reader dismissed under their own hand is not held
  // either: they asked for it to go, so it goes at once and the next row takes its place; and a
  // row they answered goes once the server has recorded the answer. A row a Snooze of theirs is
  // over goes the same way, press by press the same rows the bar's hand-off is told of
  // (`leavingNow`): the hand-off parks the focus on the mark of the row they marked last while its
  // write is out, and a hold that read the hand alone would keep that row for that focus and never
  // let the write land.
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
  const heldFilters = hashKey([agent, filter.section, filters, selection, show]);
  const heldBefore = heldUnder.current;
  const heldUnderWords =
    heldBefore !== undefined && heldBefore.id === handId && heldBefore.words === typed;
  // A row a landed review from the column's head still names is no row to hold for the hand
  // either, as a row the reader answered is not (`reviewedHere`).
  const seen =
    handId === undefined ||
    presentedBands.current.filters !== heldFilters ||
    ownSend.leaving(handId) ||
    leavingNow(handId) ||
    reviewedHere.current.get(handId) === "landed"
      ? undefined
      : presented.current.find(
          (placed) =>
            rowId(placed.row) === handId &&
            (heldUnderWords || matchesInboxSearch(placed.row, words))
        );
  // A row a snooze of the reader's is out on - its own write, or the bar's over the rows they
  // marked - is held in the band they saw it in until the Inbox lets go of it once the write
  // lands (`heldRow`), while the list still lists it. A refused or stopped write holds nothing.
  // Under the Blocked on you narrowing, which lists no snoozed ask, the row is dropped at once,
  // and the reader's hand does not hold it (`leavingNow`). A row whose Assign to me, hand-on,
  // answer, decline, question back, reply or review from the column's head is out is held as the
  // row under the hand is. An own Send follows the live read only while its pane or view keeps
  // that row's form, and only until this hold has kept its row past a read that left it out
  // (`ownSend.holdPastRead`): from then on the row's own Send no longer lets it follow a read
  // until the write answers. An ask's Answer or Reply keeps the row whichever row the reader
  // picks (`written`); a thread's composer Send keeps it only while it is the row under the
  // reader's hand. A form in the row itself keeps this hold until the write answers.
  // That band is a band of the layout the row was drawn under, so a snooze holds its row only
  // while the list is still drawn under it - the same grouping, and the same view. Under that
  // layout the band a write holds its row in is drawn again though no other row is left in it
  // (`keptBands`): a snooze takes its row out of the band whoever else is there, and an answer,
  // a decline, an Assign to me or a hand-on the filters drop takes it out of the list. So is the
  // band the reader's hand holds a listed row in that has moved to another band, as a pick of the
  // row's own priority moves it: drawn in no band, the row would leave the page with the
  // reader's focus in it.
  const layout = showHandled ? show : groupBy;
  const sameLayout = presentedBands.current.layout === layout;
  const held: PlacedRow[] = [];
  const keptBands = new Set<string>();
  // The Reply rows this list last drew whose reply is out, by id. The anchor is told they are
  // leaving, as it is told of the rows an ask write keeps.
  const replying = new Set<string>();
  let handHeld: PlacedRow | undefined;
  for (const placed of presented.current) {
    const id = rowId(placed.row);
    const inHand =
      (seen !== undefined && rowId(seen.row) === id) ||
      (paneSelection.id === id && focusInPane() && ownSend.hasNewerPress(id));
    const out = sameLayout && (snoozing.has(id) || bulkSnoozing.has(id));
    const written =
      placed.row.kind === "ask"
        ? askWriteOut(id)
        : !ownSend.leaving(id) &&
          (placed.row.kind === "answered"
            ? repliesOut.has(placed.row.answered.id)
            : placed.row.thread.kind === "ask" && repliesOut.has(placed.row.thread.thread_id));
    if (written && placed.row.kind !== "ask") replying.add(id);
    if (!inHand && !out && !written) continue;
    const listed = byId.get(id);
    const kept = heldRow(
      placed,
      listed,
      // A held row dropped from the list is drawn as its candidate, the row as the Inbox holds
      // it now, so a pick in it shows there.
      (inHand || written) && listed === undefined
        ? candidates.find((row) => rowId(row) === id)
        : undefined,
      listed === undefined
        ? undefined
        : bands.find(({ rows: banded }) => banded.includes(listed))?.key,
      { kept: inHand || written, snoozeOut: out }
    );
    if (kept === undefined) continue;
    held.push(kept);
    if (listed === undefined) ownSend.holdPastRead(id);
    if (sameLayout && ((inHand && listed !== undefined) || out || written)) {
      keptBands.add(kept.group);
    }
    if (inHand) handHeld = kept;
  }
  heldUnder.current =
    handHeld === undefined ? undefined : { id: rowId(handHeld.row), words: typed };

  // The filtered agent as its asks wrote it (the title it stamped, its attribution), or only its
  // id when none of its asks is listed; either way its registry title names it when listed.
  // Without the filter, `fromAgent` is every row, so it names no agent.
  const agentAuthor = agent === undefined ? undefined : fromAgent[0]?.author;
  // A session with no title of its own is named by the page's word for an agent nothing names,
  // never by its short id, which names nobody: the word the ask card's byline draws for it
  // (the design's Part 2, 9.2 row 4; root R22; step 9's review, fix 25). An agent named only by
  // its id, with no ask of its own listed, keeps that id: nothing else names it.
  const agentTitle =
    agent === undefined
      ? undefined
      : agentAuthor === undefined
        ? agentText.part({ sessionId: agent, storedTitle: undefined })
        : agentText.label(agentAuthor, ASK_CARD_WORDS.unnamed_agent);
  // Taking the agent narrowing off leaves for the Inbox of the same assignees, selection and
  // search text, with every other narrowing, the order, the banding and the view at their
  // defaults. On the page the move pushes a history entry, as following a link does, so Back
  // gives the agent's asks back. The entry it pushes keeps whether the column picked the row by
  // itself, but it is no row's opening (`inboxOverList`): a row opened below the split width, the
  // window widened and the filter cleared, the strip's Back still leaves in one step. A host
  // that owns the filter (the drawer) is told of the move instead, as it is of every other
  // chip's removal.
  const clearAgent = () => {
    const next: InboxRoute = { assignees: filter.assignees, item: filter.item, q: filter.q };
    if (onFilterChange) onFilterChange(next);
    else {
      navigate(buildInboxPath(next), {
        replace: false,
        state:
          inboxEntryState(entryState).inboxDefaultPick === true
            ? { inboxDefaultPick: true }
            : undefined,
      });
    }
  };
  // The agent narrowing's chip, the first of the bar's chips: the bar's shared removable chip,
  // named for what its press does as every chip is, with the agent's live link beside it and
  // outside it (`FilterChip.link`). A session nothing names is named by the page's word for one
  // (`agentTitle` above), never by its short address, which names nobody.
  const agentChip: FilterChip | undefined =
    agent === undefined || agentTitle === undefined
      ? undefined
      : {
          key: "agent",
          label: `Asks from ${agentTitle}`,
          link: {
            label: `Open live conversation with ${agentTitle}`,
            to: buildReferencePath({ kind: "agent-session", session: agent }),
          },
          remove: clearAgent,
        };

  const chooseField = (field: InboxFilterField, chosen: readonly string[]) => {
    const next: InboxFilters = { ...filters };
    if (chosen.length === 0) delete next[field];
    else next[field] = chosen;
    changeFilter({ ...filter, filters: Object.keys(next).length === 0 ? undefined : next });
  };
  const chooseAssignees = (next: readonly string[] | undefined) =>
    changeFilter({ ...filter, assignees: next });

  /**
   * The **Filter** panel's field list (the panels design, 4): the agent narrowing's row and its
   * live link while the address carries one, then one row per field - Priority, Urgency, Type,
   * Project, and who the list is for - each naming its value, which opens its choices under it in
   * place, one field at a time, and **Clear filters** at the foot while a narrowing is on. Each
   * choice carries how many rows that value holds. Priority, Urgency and Type show their five
   * values whole, with no search (F9); Project and Assignee keep their search line. The rows'
   * values stand for the chips the panel drew at its top (F14): a value is ticked in its field,
   * and unticked there.
   *
   * Built here rather than above, and handed to `PanelTrigger` as the render prop it takes, so
   * that a shut panel costs nothing: every count below walks the candidate rows once per field,
   * and the reader scrolling a list with the panel shut must pay for none of it. The phone's
   * options sheet draws the same list in itself (`ControlRow`'s `phone.fields`).
   */
  const renderFilterControls = (): ReactNode => {
    // What each filter control counts: the rows that every filter that is on keeps, but for that
    // control's own, so a reader opening Priority is told what each priority holds under the
    // filters they have already set. The typed text is no filter here, as on `main`: the counts
    // leave it out, as Clear filters leaves it standing, so a value whose rows the text hides
    // still counts them.
    const matchesOtherFields = (row: InboxListRow, field: InboxFilterField | "assignee"): boolean =>
      INBOX_FILTER_FIELDS.every(
        (other) => other === field || inFieldFilter(row, other, filters[other], viewer)
      ) &&
      (field === "assignee" || inAssigneeFilter(row, selection, viewer));
    // A login equal to either reserved word would be a row that means the filter rather than
    // the person, so neither is offered among the people.
    const reservedLogins: readonly string[] = [UNASSIGNED_FILTER_VALUE, EVERYONE_FILTER_VALUE];
    const listedPeople = [
      UNASSIGNED_FILTER_VALUE,
      ...(people.data ?? [])
        .map((person) => person.login)
        .filter((login) => !reservedLogins.includes(login)),
    ];
    // A selected value the list does not hold - a person who has not signed in, or anyone at all
    // while the request is out or refused - is still a row, so a filter read from the address
    // always shows what it is filtering by and the reader can switch it off.
    const assigneeOptions = [
      ...listedPeople,
      ...selection.filter((value) => !listedPeople.includes(value)),
    ];
    const assigneeCounts = filterCounts(
      candidates,
      "assignee",
      (row) => matchesOtherFields(row, "assignee"),
      viewer
    );
    // Whether every read the counts count has answered: the thread read, and in Done the answers
    // read beside it.
    const countsAnswered = threads.answered && (!showDone || answersRead.isFetched);
    return (
      <>
        {agent === undefined || agentTitle === undefined ? null : (
          // The agent narrowing's row: its name in the text colour, cut after whole words with
          // the whole name its tooltip, and the × that takes it off; then its live link as a row
          // of its own, the one way a phone reaches it (F7; the panels design, 4.3). The name
          // row takes no press of its own: only the link row leaves the page.
          <>
            <div className={FIELD_STILL_ROW} data-inbox-agent-row="">
              <span className={`truncate text-xs ${textMutedOnSurfaceMuted}`}>Agent</span>
              <FieldValue values={[agentTitle]} />
              <button
                aria-label="Remove agent filter"
                className={`relative flex size-4 items-center justify-center rounded outline-none after:absolute after:-inset-1 focus-visible:ring-2 ${focusVisibleRing}`}
                data-field-row=""
                onClick={clearAgent}
                title="Remove agent filter"
                type="button"
              >
                <span aria-hidden="true">×</span>
              </button>
            </div>
            <Link
              aria-label={`Open live conversation with ${agentTitle}`}
              className={fieldRowClass(false)}
              data-field-row=""
              title={`Open live conversation with ${agentTitle}`}
              to={buildReferencePath({ kind: "agent-session", session: agent })}
            >
              <FieldRowFace
                label=""
                mark={<span className={linkText}>↗</span>}
                value={<span className={`truncate text-sm ${linkText}`}>Live conversation</span>}
              />
            </Link>
          </>
        )}
        {INBOX_FILTER_FIELDS.map((field) => {
          const chosen = filters[field] ?? [];
          const counts = filterCounts(
            candidates,
            field,
            (row) => matchesOtherFields(row, field),
            viewer
          );
          // A count is drawn only once the read of the rows it counts has answered. In Done those
          // rows are the pages read so far, the rows the list holds and a filter narrows, so a
          // count there counts those pages while **Show more** has more to read. A Type value
          // names the one read its rows come from: an ask kind's, the Inbox's own read, which
          // answered before this panel was drawn; a thread kind's, the thread read. Every other
          // field counts asks and threads together. So while the thread read is out or refused
          // (`threads.answered`), the ask kinds keep their count and every other value is offered
          // with no count, never a 0 or an asks-only count.
          const counted = (value: string) =>
            countsAnswered ||
            (!showDone &&
              field === "type" &&
              !(INBOX_THREAD_KINDS as readonly string[]).includes(value));
          return (
            <MultiSelect
              {...filterPanel(field)}
              emptyMessage={`No matching ${DIMENSION_LABELS[field].toLowerCase()}.`}
              key={field}
              label={DIMENSION_LABELS[field]}
              look="field"
              onChange={(next) => chooseField(field, next)}
              optionDetail={(value) => (counted(value) ? `${counts.get(value) ?? 0}` : undefined)}
              optionDetailLabel={(value) =>
                counted(value) ? `${counts.get(value) ?? 0} rows` : undefined
              }
              optionLabel={(value) => dimensionValueLabel(field, value)}
              options={fieldOptions(field, candidates, viewer, chosen)}
              placement="inline"
              // The fixed vocabularies show their five values whole, so a search would narrow
              // nothing a glance does not (F9); Project's keys are the workspace's.
              searchable={field === "project"}
              searchLabel={`Search ${DIMENSION_LABELS[field].toLowerCase()}`}
              selected={chosen}
              triggerAriaLabel={`Filter by ${DIMENSION_LABELS[field].toLowerCase()}`}
            >
              <FieldValue values={chosen.map((value) => dimensionValueLabel(field, value))} />
            </MultiSelect>
          );
        })}
        {/* Who the list is listed for (`?assignee=`): the row says the selection in the reader's
            own words, and its choices pick any number of people, with Unassigned first.
            Unassigned lists what the server resolved no person for, and every project naming a
            default assignee leaves nothing: it reads 0 and lists nothing, which is what the
            filter saying so is for. A person's count counts asks and threads, so it is drawn only
            once the thread read has answered, as every field's above is. A failed read of the
            people says so with Retry, and the people the address names stay ticked. */}
        <MultiSelect
          emptyMessage={people.isPending ? "Loading people…" : "No matching person."}
          error={people.isError ? "Could not load the people list." : null}
          label="Assignee"
          look="field"
          onChange={chooseAssignees}
          onOpenChange={(open) => {
            if (open) setPeopleWanted(true);
            filterPanel("assignee").onOpenChange(open);
          }}
          onRetry={() => void people.refetch()}
          open={filterPanel("assignee").open}
          optionDetail={(value) => {
            const you = value === viewer;
            if (!countsAnswered) return you ? "you" : undefined;
            return `${you ? "you · " : ""}${assigneeCounts.get(value) ?? 0}`;
          }}
          optionDetailLabel={(value) => {
            // While the thread read is out, the detail as drawn names the row: "you" or none.
            if (!countsAnswered) return undefined;
            return `${value === viewer ? "you, " : ""}${assigneeCounts.get(value) ?? 0} rows`;
          }}
          optionLabel={(value) => (value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value)}
          options={assigneeOptions}
          placement="inline"
          searchLabel="Search people"
          selected={selection}
          triggerAriaLabel="Filter by assignee"
        >
          {assigneeValue(selection, viewer)}
        </MultiSelect>
        {countsAnswered ? null : (
          <p className={`${FIELD_NOTE} ${textMutedOnCanvas}`} data-inbox-counts-note="">
            <span />
            Reply and Agent message counts appear once threads load.
          </p>
        )}
        {clearFilters === undefined ? null : (
          <FieldFoot onPress={clearFilters}>Clear filters</FieldFoot>
        )}
      </>
    );
  };

  const tokens: FilterChip[] = [];
  for (const field of INBOX_FILTER_FIELDS) {
    for (const value of filters[field] ?? []) {
      tokens.push({
        key: `${field}:${value}`,
        label: `${DIMENSION_LABELS[field]}: ${dimensionValueLabel(field, value)}`,
        remove: () =>
          chooseField(
            field,
            (filters[field] ?? []).filter((current) => current !== value)
          ),
      });
    }
  }
  if (filter.assignees !== undefined) {
    if (filter.assignees.length === 0) {
      tokens.push({
        key: `assignee:${EVERYONE_FILTER_VALUE}`,
        label: "Assignee: everyone",
        remove: () => chooseAssignees(undefined),
      });
    }
    for (const value of filter.assignees) {
      tokens.push({
        key: `assignee:${value}`,
        label: `Assignee: ${value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value}`,
        remove: () => {
          const kept = (filter.assignees ?? []).filter((current) => current !== value);
          chooseAssignees(kept.length === 0 ? undefined : kept);
        },
      });
    }
  }
  // The bar's chips: the agent's first, then each field's values and who the list is for. The
  // switch's choice is no narrowing of the panel's, so it draws no chip and is not counted.
  const chips: readonly FilterChip[] = agentChip === undefined ? tokens : [agentChip, ...tokens];
  // **Clear filters**, given while a chip is on: every narrowing of the Filter panel off at once
  // - the four fields, who the list is for and the agent. What the reader typed, the order, the
  // banding, which of the two lists is showing and the switch's choice are not narrowings of
  // the panel and stay exactly as they are, so `section=needs-you` stays in the address.
  const clearFilters =
    chips.length === 0
      ? undefined
      : () =>
          changeFilter({ ...filter, agent: undefined, assignees: undefined, filters: undefined });

  // The switch's Blocked on you: the asks waiting on the reader plus the credential requests they
  // may decide, with the oldest one's age in its accessible name and its tooltip. Choosing it
  // narrows the list to exactly those asks and leaves the credential requests above it: it takes
  // off the four fields, the assignee and the search text with the section it writes, so the
  // list holds every ask the number counts, and keeps the sort, the grouping and the view;
  // choosing All takes the section off alone. Its number is drawn only once the credential
  // requests and the sign-in have answered, and never at zero: until then, or while the
  // requests' first read has failed, the part is drawn without it, since a number that counted
  // an unread list as empty would be no number of the reader's. No switch is drawn beside an
  // agent narrowing or in Done, where a count over the whole inbox would
  // contradict the list under it.
  const waiting = needsYou(adoptedInbox ?? [], credentials.requests, viewer);
  const waitingCounted = credentials.status === "listed" && waiting.count > 0;
  const blockedOnYou = filter.section === "needs-you";
  const inboxSwitch: SegmentedControlProps | undefined =
    agent !== undefined || showHandled
      ? undefined
      : {
          label: "Inbox section",
          onChange: (value) => {
            const chosen = value === "needs-you";
            if (chosen === blockedOnYou) return;
            changeFilter(
              chosen
                ? {
                    ...filter,
                    assignees: undefined,
                    filters: undefined,
                    q: undefined,
                    section: "needs-you",
                  }
                : { ...filter, section: undefined }
            );
          },
          parts: [
            { label: "All", value: "all" },
            {
              count: waitingCounted ? waiting.count : undefined,
              label: "Blocked on you",
              short: "You",
              title: blockedOnYouText(waitingCounted ? waiting : undefined),
              value: "needs-you",
            },
          ],
          value: blockedOnYou ? "needs-you" : "all",
        };

  // The action kept in **More** at every width on the desktop page and in the drawer:
  // only while the list holds an unread Reply or Agent row. It asks nothing first: the rows go,
  // and a refusal brings them back; a press the reader stopped may have marked them, so the list
  // is read again rather than brought back. What a refused or stopped press says stands under
  // the bar.
  const actions: BarActionProps[] = markAll.offered
    ? [{ icon: MARK_ALL_GLYPH, label: "Mark all read", more: true, onPress: markAll.markAll }]
    : [];
  // The drawer's Dismissed toggle belongs in More, outside View, rather than its header line.
  // A checked action stays in More at every width and shows which view is open.
  if (header.kind === "drawer") {
    actions.unshift({
      checked: showDismissed,
      icon: null,
      label: "Dismissed",
      onPress: toggleDismissed,
    });
  }
  const markAllFailure =
    markAll.failure === "refused" ? (
      <p className={`text-sm ${dangerText}`} data-inbox-mark-all-refused="" role="alert">
        {MARK_ALL_REFUSED_TEXT}
      </p>
    ) : markAll.failure === "stopped" ? (
      <p className={`text-sm ${dangerText}`} data-inbox-mark-all-stopped="" role="alert">
        {MARK_ALL_STOPPED_TEXT}
      </p>
    ) : null;

  // View holds the sort, the grouping and the thread order alone: main's Dismissed list and local
  // Done each keep a control of their own (`doneControl`, `actions`).
  // Sort and grouping travel in the address; thread order stays in this browser.
  const heldAt = (value: string) =>
    showDone ? { reason: DONE_WORDS.held.reason, value } : undefined;
  const displayMenu: DisplayMenuProps = {
    label: "View",
    layout: VIEW_LAYOUT,
    onOpenChange: setViewOpen,
    open: viewOpen,
    openOnArrow: true,
    sections: [
      {
        group: "List",
        held: heldAt(DONE_WORDS.held.sort),
        id: "sort",
        label: "Sort",
        onChange: (next) => {
          const picked = pick(INBOX_SORTS, next);
          if (picked !== undefined) changeFilter({ ...filter, sort: picked });
        },
        options: menuOptions(INBOX_SORTS, SORT_LABELS),
        value: sort,
      },
      {
        group: "List",
        held: heldAt(DONE_WORDS.held.group),
        id: "group",
        label: "Group",
        onChange: (next) => {
          const picked = pick(INBOX_GROUP_BYS, next);
          if (picked !== undefined) changeFilter({ ...filter, group: picked });
        },
        options: menuOptions(INBOX_GROUP_BYS, GROUP_LABELS),
        value: groupBy,
      },
      {
        group: "Threads",
        id: "order",
        label: "Thread order",
        onChange: (next) => {
          const picked = pick(THREAD_ORDERS, next);
          if (picked !== undefined) setThreadOrder(picked);
        },
        options: menuOptions(THREAD_ORDERS, THREAD_ORDER_LABELS),
        value: threadOrder,
      },
    ],
  };

  // The bar outlives an empty list: a pick that empties this view leaves its write in the air,
  // and the refusal that comes back has to land somewhere the reader can see. The phone uses
  // the existing 44 px slot; elsewhere the bar is drawn over the list. It stays mounted, with no
  // count and no state while not shown, so its focus hand-off runs even when the bar goes.
  const dismissLabel = showHandled ? "Move to Inbox" : "Dismiss";
  const selectedCount = selectedAsks.length + selectedThreads.length;
  // In flight the count is the press's. While Later is folded the optimistic moment has taken
  // its rows out of the rows the selection counts as drawn (`drawnIds`), though the list keeps
  // each where the reader saw it until the write lands. Under the Blocked on you narrowing it
  // has taken them out of the list. Settled, the count is what a second press would act on: the
  // rows still marked. Said here rather than left to the bar's own count so the bar still stands
  // over an emptied selection, which is where a refusal of that press lands.
  let barState: string | undefined;
  if (!bulkBarShown) barState = undefined;
  else if (bulkSnoozing.size !== 0) barState = `Snoozing ${bulkSnoozing.size}…`;
  else if (allRows) barState = "Every row selected";
  else barState = `${selectedCount} selected`;
  // What a screen reader hears of the selection, a range's included: the count, in words of its
  // own rather than the bar's "N selected", from a region the page draws before the first mark,
  // so the first change is heard. `sr-only`, so it moves no pixel.
  const spokenCount = bulkBarShown ? selectedCount : 0;
  const selectionStatus = (
    <p className="sr-only" data-inbox-selection-count="" role="status">
      {spokenCount === 0 ? null : `${spokenCount} ${spokenCount === 1 ? "row" : "rows"} selected`}
    </p>
  );
  // The bar's Snooze and Dismiss, drawn in the bar's line, or, on a phone over an opened item,
  // in its More selection actions (`draw` then takes the panel's `close`).
  //
  // The picker stays while its own write is out. While Later is folded, the optimistic moment
  // takes every marked ask out of the asks the selection counts (`selectedAsks`), and under the
  // Blocked on you narrowing out of the list. A picker unmounted under the reader's hand drops
  // their focus. One pick at a time: a second while the first is in the air re-sends every id,
  // and its answer can settle after the live one's and overwrite what the reader was told. It is
  // held by `aria-disabled` rather than `disabled` because the browser takes focus off a control
  // that disables itself under it - dropping the reader on the document mid-write, with no Escape
  // to leave and no way back to the bar. The focus arriving on it records the row it came from,
  // for Escape to go back to; the list handing the focus back to it records nothing, so the row
  // outlives a pick (`onTriggerFocus`).
  const snoozeAction =
    selectedAsks.length === 0 && bulkSnoozing.size === 0
      ? undefined
      : {
          id: "snooze",
          draw: (close?: () => void) => (
            <SnoozePick
              badge="Snooze"
              held={bulkSnoozeHeld}
              label="Snooze selected asks"
              marks={BULK_PICKER_MARKS}
              onPick={(until) => {
                close?.();
                // The reader is handed on to the item after the last of the asks once Dispatch
                // has taken them: the write's settling lands the hand-off (`settleBarSnooze`).
                barAction.current = "snooze";
                paneSelection.snoozeFromBar(selectedAsks, () => void snoozePick(until));
              }}
              onTriggerFocus={(from) => {
                pickerOrigin.current = rowAround(from)?.dataset.inboxRow ?? null;
              }}
            />
          ),
        };
  const dismissAction =
    selectedThreads.length === 0
      ? undefined
      : {
          id: "dismiss",
          draw: (close?: () => void) => (
            <button
              aria-label={`${dismissLabel} selected threads`}
              className={BAR_CONTROL_CLASS}
              data-inbox-bulk-dismiss=""
              // The reader is handed on to the item after the threads at once, and the bar's own
              // landing gives that item's row the focus once they have gone (`returnFocus`).
              onClick={() => {
                close?.();
                barAction.current = "dismiss";
                paneSelection.dismissFromBar(
                  selectedThreads.map(({ id }) => id),
                  dismissPick
                );
              }}
              type="button"
            >
              {dismissLabel}
            </button>
          ),
        };
  const selectionBar = (
    <SelectionBar
      barRef={bulkBarRef}
      count={spokenCount}
      label="Selected rows"
      // The rows the reader's selection holds, as the page draws them: each marked row of the
      // list, and the reading view while the row it shows is marked (`row` above), which draws no
      // mark of its own. A control the bar's running action holds in one of them is its press's.
      marked={() =>
        [...marked].flatMap((id) =>
          [listedRow(id), barReadingView(id)].filter(
            (element): element is HTMLElement => element !== null
          )
        )
      }
      notice={snoozeRefusal}
      phone={
        phonePage
          ? {
              leading: phoneReading ? (
                // Square corners make the whole 44×44 px box a touch target.
                <div className="flex shrink-0 items-center [&_button]:rounded-none">
                  <PhoneBackButton onBack={paneSelection.close} />
                  <span className="flex shrink-0 items-center" ref={setPhoneItemControlsHost} />
                </div>
              ) : undefined,
              overflowAction: allRows ? undefined : { label: "Select all", run: selectAll },
              overflowActions: phoneReading
                ? [snoozeAction, dismissAction].filter((action) => action !== undefined)
                : undefined,
              overflowRef: phoneReading ? phoneOverflow : undefined,
            }
          : undefined
      }
      // The bar gone with the focus, or the control in it that held the focus: the target a press
      // of the bar hands the reader on to, which the pane's hand-off gives up to the bar's own
      // (`paneSelection.takeHandOff`), so one landing runs per press. That landing waits, with no
      // scroll, while the rows the press takes away still stand above the row (`landAtPlace`): a
      // scroll to the row where it stands below them would carry the view past the place the
      // reader saw once they go. Then the row takes the focus, and is shown whole by the least
      // scroll once the foot's pass has given the list the room the bar took. A target not drawn
      // yet - the empty message of a press that empties the view, drawn once its rows have gone -
      // takes it once the list draws it, and the list's own stop (`barStop`) holds it until then.
      // Else the hand-off above lands by its own rule, and the list's own stop (`barStop`) is the
      // last place the focus can go.
      returnFocus={() =>
        landAtPlace.land(paneSelection.takeHandOff()) ? null : focusListStop(barStop())
      }
      // The Inbox's own property, which its list reads for its end room: never the List's.
      roomProperty={INBOX_SELECTION_BAR_TOP_PROPERTY}
      // The reading view for the open row, which no row marker names (`row` above): a control the
      // bar's Snooze holds in its head counts as the bar's press, as a marked row's does.
      rows={landAtPlace.rows}
      size={BAR_SIZE}
      state={barState}
    >
      {phoneReading ? null : snoozeAction?.draw()}
      {phoneReading ? null : dismissAction?.draw()}
      {phonePage || allRows ? null : (
        <button
          className={BAR_CONTROL_CLASS}
          data-inbox-select-all=""
          onClick={selectAll}
          type="button"
        >
          Select all
        </button>
      )}
      {phonePage ? (
        <button
          aria-label="Clear selection"
          className={phoneControl}
          onClick={clearSelection}
          type="button"
        >
          <PhoneShape shape="close" />
        </button>
      ) : (
        <button className={BAR_CONTROL_CLASS} onClick={clearSelection} type="button">
          Clear selection
        </button>
      )}
    </SelectionBar>
  );

  // Everything above the list under the header line, the same whether or not any band has a row,
  // and a sibling of the scrolling list rather than an item in it: the controls stay put while
  // the rows move.
  //
  // The header line holds the search box and one bar holds the switch, the sorting and the
  // filtering, **Mark all read** in its **More** and **New message** as its main action; nothing
  // else between the title and the first row draws a search box, a panel trigger or a chip. The
  // credential requests stand under the bar, above the list they wait beside, and so does what a
  // refused or stopped **Mark all read** says. Nothing the reader can press here makes the
  // header taller: the bar is one line that
  // never wraps, its chips in that line, and the filter panel, the display menu and **More** are
  // portalled over the page (`AnchoredPanel`), and the selection bar is drawn over the list. The
  // drawer is at most 28rem wide from 768 px, so in a window 768 px wide or wider its bar takes
  // the narrow layout by its own width.
  //
  // At the middle widths, from the split width to 1279 px, the page draws no header line, so
  // this bar is the whole head: it takes the search box into its own first slot and **Done**
  // stands beside it, on the head's one row, so that the opened item's card and the list's
  // first row each start within 128 px of the window's top (`tightPage`, row 27).
  //
  // On a phone the head is one bar of 44 px (`PhoneInboxBar`): the shell's navigation, the
  // page's name with its count - "Done" in Done - Inbox search, which opens the row's search box
  // in the bar, Inbox options, and **New message** last as its filled icon. Inbox options opens
  // one sheet over the list (the panels design, 9): **Done**, the switch, the Filter fields, the
  // View groups and Mark all read, as one field list (`phone.fields`). Opening it moves no row.
  // A narrowed list shows its narrowings in its fields' values, and the Options badge counts
  // them even with the sheet closed.
  const listControls = (
    <ControlRow
      actions={actions}
      chips={chips}
      // The field list shows each narrowing in its field's value, so the panel draws no chips
      // at its top (the panels design, F14); the bar's line keeps them.
      chipsInPanel={false}
      className={tightPage ? "min-w-0 flex-1" : undefined}
      clear={phonePage ? undefined : clearFilters}
      display={displayMenu}
      main={{ icon: NEW_MESSAGE_GLYPH, label: "New message", onPress: onCompose }}
      narrowDisplayInMore
      phone={
        phonePage
          ? {
              bar: ({ main, options, search }) => (
                <PhoneInboxBar
                  main={main}
                  narrowingCount={chips.length}
                  onCloseSearch={() => {
                    typeQuery("");
                    setPhoneSearching(false);
                  }}
                  onOpenSearch={openPhoneSearch}
                  options={options}
                  searchBox={search}
                  searching={phoneSearching}
                  title={showDone ? DONE_WORDS.name : showDismissed ? "Dismissed" : undefined}
                />
              ),
              fields: true,
              label: "Inbox options",
              // **Done** is the sheet's first row (question 4 of the design's section 14), and
              // its press closes the sheet onto the list it chose.
              lead: (close) => (
                <>
                  <DismissedControl
                    dismissed={showDismissed}
                    onPress={() => {
                      close();
                      toggleDismissed();
                    }}
                    variant="sheet"
                  />
                  <DoneControl
                    done={showDone}
                    onPress={() => {
                      close();
                      toggleDone();
                    }}
                    variant="sheet"
                  />
                  <Link
                    className={`${FIELD_CHOICE} ${linkText}`}
                    data-field-row=""
                    onClick={close}
                    to={ANSWERS_PATH}
                  >
                    <span aria-hidden="true" />
                    <span className="truncate font-medium">Answered by you</span>
                    <span aria-hidden="true">›</span>
                  </Link>
                </>
              ),
            }
          : undefined
      }
      search={
        phonePage || tightPage
          ? {
              // `f`, the key that puts the reader in the box (`inboxKeys` below), as the header
              // line's own box draws it where the page draws that line.
              hint: tightPage ? "f" : undefined,
              label: "Search asks",
              onChange: typeQuery,
              placeholder: "Search",
              ref: placeSearchBox,
              value: filter.q ?? "",
            }
          : undefined
      }
      switch={inboxSwitch}
      trigger={{
        actionName: "Inbox filter",
        children: renderFilterControls,
        count: chips.length,
        fields: true,
        label: "Filter",
        onOpenChange: setFilterOpen,
        open: filterOpen,
        openOnArrow: true,
      }}
    />
  );
  const aboveList = (credentialElementTiming: string | undefined) => (
    <div className={phonePage ? undefined : "space-y-4"}>
      {/* The head carries this part's own mark, which row 27 reads the Inbox's one row by
          (`data-inbox-bar`: from the split width to 1279 px the head is one row holding the
          search box, the Inbox's controls, the Blocked on you part of its switch and the link).
          `InboxBar` carried it before #3729 put the Inbox's bar on the shared `ControlRow`. */}
      <div data-inbox-bar="" hidden={phonePage && bulkBarShown}>
        {tightPage ? (
          <div className="flex min-w-0 items-center gap-3">
            {listControls}
            {doneControl}
          </div>
        ) : (
          listControls
        )}
      </div>
      {markAllFailure}
      <CredentialRequestsSection
        credentials={credentials}
        elementTiming={credentialElementTiming}
      />
    </div>
  );
  // What the reader's own writes left to say: a dismiss the server refused - the rows are back
  // where they were, and the page says so here, because the control that sent it was on a row
  // this write had already taken off the page - a dismiss of this view a reload ended without
  // Dispatch's verdict, said here for the same reason, with Retry and Discard, and that the row
  // they were reading left their Inbox. A sibling of the header rather than part of it, so the
  // reading view below the split width, which hides the header with the list, still shows both
  // where the reader is: a Dismiss pressed in the view's head is refused there. The selection bar
  // stands over the list on its own (`selectionBar`), so `h` with rows marked reaches its Snooze
  // from the view as well.
  const notices = (
    <>
      {dismissWrite.refusal === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-inbox-dismiss-refused="" role="alert">
          {dismissWrite.refusal}
        </p>
      )}
      {dismissWrite.kept === undefined ? null : (
        <KeptNoteNotice data-inbox-dismiss-kept="" kept={dismissWrite.kept} />
      )}
      {/* In Done, a read that failed says which, with Retry, over the other read's rows (the
          panels design, 8). */}
      {showDone && threads.failed ? (
        <DoneReadFailed onRetry={threads.retry} which="dismissed" />
      ) : null}
      {showDone && answersRead.isError ? (
        <DoneReadFailed onRetry={() => void answersRead.refetch()} which="answers" />
      ) : null}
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
  const page = (
    listColumn: ReactNode,
    subject: InboxListRow | undefined,
    credentialElementTiming?: string
  ): ReactNode => {
    const readingView = mode === "reading" && subject !== undefined;
    // The row's reading pane: the same one beside the list and in the reading view. Its head's
    // approval chip tells this list of a review from its press (`reviewedHere`).
    const readingPane =
      subject === undefined ? null : (
        <HeadReviewsContext value={headReviews}>
          <ReadingPane
            onAnswered={recordAnswered}
            openTiming={
              openTiming.current?.id === rowId(subject) ? openTiming.current.timing : undefined
            }
            row={subject}
            viewer={viewer}
          />
        </HeadReviewsContext>
      );
    const content = (
      // Every thread this list draws - in the column or the reading view, and in a card of the
      // drawer - draws its own Dismiss from here (`DismissControl`).
      <RowDismissContext
        value={{
          dismiss: (named) => dismissRows([named]),
          pending: dismissWrite.pending,
          show,
        }}
      >
        {/* Every Snooze this list draws - a row's, and the column head's - is held while the
            bar's own Snooze write is out over its ask (`SnoozeControl`). In Done the reading
            column reads each row's record and handled word from Done's own list. */}
        <DoneContext value={done}>
          <BulkSnoozingContext value={bulkSnoozing}>
            {selectionStatus}
            <div
              className={
                mode === "columns" || readingView
                  ? `flex min-h-0 flex-1 flex-col ${phonePage && bulkBarShown ? "" : tightPage ? "gap-2" : "gap-4"}`
                  : phonePage
                    ? undefined
                    : "space-y-4"
              }
              ref={regionRef}
            >
              {/* The selection bar stays mounted in one place for its focus hand-off. On a phone
                it takes the usual 44 px slot, in flow above any notices. The wrapper keeps the
                region's spacing off the fixed bar without adding a layout box. */}
              <div className="contents">{selectionBar}</div>
              <div hidden={readingView}>{aboveList(credentialElementTiming)}</div>
              {/* Leave the phone header mounted: its navigation button tells the shell
                not to draw a second header. */}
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
                      itemControlsHost={phoneItemControlsHost}
                      more={phoneMore}
                      onBack={paneSelection.close}
                      row={subject}
                      selectionShown={bulkBarShown}
                      steps={{
                        next:
                          paneSelection.neighbour(1) === undefined
                            ? undefined
                            : (event) => move(1, event),
                        previous:
                          paneSelection.neighbour(-1) === undefined
                            ? undefined
                            : (event) => move(-1, event),
                      }}
                      viewRef={holdPane}
                    >
                      {readingPane}
                    </PhoneReadingView>
                  ) : null}
                </>
              )}
            </div>
          </BulkSnoozingContext>
        </DoneContext>
      </RowDismissContext>
    );
    return <InboxOwnSendContext value={ownSend.contextFor(subject)}>{content}</InboxOwnSendContext>;
  };

  if (shown.length === 0 && held.length === 0) {
    const emptyMessage = emptyStateMessage({
      agent,
      agentTitle,
      credentials,
      filtered: chips.length > 0,
      selection,
      show,
      viewer,
      words,
    });
    // Nothing to read, so nothing to select and no column beside the list. The one question that
    // outlives every row is the one the column is keeping for an unsent answer, and it keeps
    // its column here too: the reader's text is in it. The message takes the keyboard focus a
    // bar's press that leaves no row hands on to it, so the Inbox's keys still work from
    // there.
    //
    // While a list that can hold a thread row waits for the thread read (`threadRowsPending`), it
    // holds the loading skeleton and no message, as its column takes no row until then: that read
    // starts only once the sign-in read has answered, so it can answer after the asks read, and
    // saying that nothing needs the reader before it does is a statement the next commit takes
    // back. A list that can hold none says it is empty at once, rather than waiting for a read
    // that a refusing server can keep out through two retries.
    //
    // Where the thread read was refused after its retries (`threads.refused`), the list says so
    // in place of the skeleton and the empty state, whatever that would have said: "Nothing needs
    // you" would tell a reader whose threads could not be read that nothing waits on them.
    presented.current = [];
    presentedBands.current = { headings: [], layout, filters: heldFilters };
    const empty = (
      // The list column is the list's own stop, so it is named: a labelled `<section>` is a region.
      <section
        aria-label="Inbox list"
        {...{ [LIST_ATTRIBUTE]: "" }}
        data-testid="inbox-list"
        ref={listScroller}
      >
        {threads.refused ? (
          <ThreadsRefused focus />
        ) : threadRowsPending ? (
          <LoadingSkeleton label="Loading your inbox" />
        ) : emptyMessage === undefined ? null : (
          <EmptyState
            elementTiming="inbox-content"
            label="Inbox empty state"
            marks={{ [EMPTY_ATTRIBUTE]: "" }}
            message={emptyMessage}
            tabIndex={-1}
          />
        )}
      </section>
    );
    const emptySubject = paneSelection.showing([]);
    // Only the supplementary section remains once every read has answered and no list content
    // or pane is drawn. A refusal replaces the empty state, but never a pending skeleton.
    const onlyCredentialSection =
      !threadRowsPending &&
      (threads.refused || emptyMessage === undefined) &&
      emptySubject === undefined &&
      credentials.status !== "loading";
    const credentialElementTiming =
      onlyCredentialSection && credentials.requests.length > 0 ? "inbox-content" : undefined;
    const failureOnly = onlyCredentialSection && credentials.requests.length === 0;
    return (
      <>
        {headerLineOf(mode === "reading" && emptySubject !== undefined)}
        {page(empty, emptySubject, credentialElementTiming)}
        {failureOnly && header.kind === "page" ? <InboxWithoutFirstScreenContent /> : null}
      </>
    );
  }

  // Each held row is drawn in the band the reader saw it in, after the row it then followed; a
  // band a write keeps its row in, or the reader's hand keeps a moved row in, is drawn where it
  // stood though no other row is left in it (`keptBands`). A band every row has left is empty,
  // and an empty band has nothing to head.
  const heldById = new Map(held.map((placed) => [rowId(placed.row), placed]));
  const drawn = withHeldBands(bands, keptBands, presentedBands.current.headings)
    .map((band) => {
      const banded = withHeld(
        band.rows.filter((row) => !heldById.has(rowId(row))),
        held.flatMap((placed) => (placed.group === band.key ? [placed.row] : [])),
        presented.current
      );
      return { band: { ...band, rows: banded }, rows: drawnIn(band.key, banded) };
    })
    .filter(({ band }) => band.rows.length > 0);
  /** Which turn band a row is drawn in: a held row's is the one the reader saw it in. */
  const sectionDrawn = (row: InboxListRow): InboxSection =>
    heldById.get(rowId(row))?.section ?? sectionOf(row, place) ?? "human";
  presented.current = drawn.flatMap(({ band, rows: visible }) =>
    visible.map((row) => ({ group: band.key, row, section: sectionDrawn(row) }))
  );
  presentedBands.current = {
    headings: drawn.map(({ band }) => ({ key: band.key, label: band.label })),
    layout,
    filters: heldFilters,
  };
  // Every row the bands hold, before a fold or a page cuts a band (`drawnIn`): `?item=` naming a
  // row the reader deferred, or one past its band's first page, draws that row rather than being
  // read as an address this list cannot answer.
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

  const closeDrawerRow = () => setOpenInDrawer(undefined);
  /** One row of the list, drawn in `band`. A heading that names the band's value of the list's
   *  grouping says that value for every row under it. Where the band's heading names none -
   *  **Later**, which holds every snoozed ask whatever its value - or the list draws no heading
   *  over the band - the first band on a phone and at the middle widths, and a list with no
   *  bands - the row wears every mark of its own (`InboxRowShell`'s `groupedBy`). */
  const renderRow = (band: DrawnBand, row: InboxListRow): ReactNode => {
    const id = rowId(row);
    const groupedBy = band.label === undefined || band.key === LATER_GROUP_KEY ? "none" : groupBy;
    const section = sectionDrawn(row);
    const onRelease = handHeld !== undefined && rowId(handHeld.row) === id ? release : undefined;
    const rowMarked = marked.has(id);
    const ordinal = row.kind === "ask" ? ordinals.get(row.ask.id) : undefined;
    const handled = done?.handled.get(id);
    const selectRow = mode === "cards" ? setOpenInDrawer : openRow;
    const selected = mode !== "cards" && id === paneSelection.id;
    // Only the drawer's open row draws a card; every closed row keeps its mark checkbox.
    if (mode === "cards" && id === openInDrawer) {
      if (row.kind === "answered") {
        return (
          <AnsweredCardRow
            answered={row.answered}
            group={band.key}
            groupedBy={groupedBy}
            key={id}
            marked={rowMarked}
            onMark={markRow}
            onRelease={onRelease}
            onSelect={closeDrawerRow}
            ordinal={ordinal}
            row={row}
            section={section}
          />
        );
      }
      if (row.kind === "ask") {
        return (
          <InboxCardRow
            ask={row.ask}
            group={band.key}
            groupedBy={groupedBy}
            key={id}
            marked={rowMarked}
            onAnswered={recordAnswered}
            onMark={markRow}
            onRelease={onRelease}
            onSelect={closeDrawerRow}
            ordinal={ordinal}
            row={row}
            section={section}
            threadUpdatedAt={inbox.dataUpdatedAt}
            viewer={viewer}
          />
        );
      }
      return (
        <ThreadCardRow
          group={band.key}
          groupedBy={groupedBy}
          key={id}
          marked={rowMarked}
          onMark={markRow}
          onRelease={onRelease}
          onSelect={closeDrawerRow}
          ordinal={ordinal}
          row={row}
          section={section}
          thread={row.thread}
        />
      );
    }
    // The props every short row takes, at either width and of every kind; each row adds its own
    // item and what else it draws, and React's `key` stays on the element the list keys.
    const shortRowProps: InboxRowProps & ShortRowProps = {
      group: band.key,
      groupedBy,
      marked: rowMarked,
      onMark: markRow,
      onRelease,
      onSelect: selectRow,
      ordinal,
      row,
      section,
      selected,
    };
    if (phonePage) {
      if (row.kind === "ask") {
        return (
          <InAskRowContext key={id} value>
            <PhoneAskRow
              ask={row.ask}
              writeNotes={
                <AskRowWriteNotes
                  ask={row.ask}
                  ordinal={ordinal}
                  selected={selected}
                  viewer={viewer}
                />
              }
              {...shortRowProps}
            />
          </InAskRowContext>
        );
      }
      if (row.kind === "answered") {
        return (
          <PhoneAnsweredRow
            answered={row.answered}
            handled={handled?.word}
            key={id}
            {...shortRowProps}
          />
        );
      }
      return (
        <PhoneThreadRow
          handled={handled?.word}
          key={id}
          thread={row.thread}
          writeNotes={<ThreadRowWriteNote selected={selected} thread={row.thread} />}
          {...shortRowProps}
        />
      );
    }
    if (row.kind === "ask") {
      // Every control a question's short row draws for its ask is drawn in the row
      // (`InAskRowContext`): a refusal the Inbox holds of a Retry the column pressed is the row's
      // to announce where, when the refusal came, the column drew for its subject neither the
      // surface that pressed it nor a head or card drawn for the ask again.
      return (
        <InAskRowContext key={id} value>
          <AskShortRow
            ask={row.ask}
            tapOpensRow={mode !== "cards"}
            viewer={viewer}
            {...shortRowProps}
          />
        </InAskRowContext>
      );
    }
    if (row.kind === "answered") {
      return (
        <AnsweredShortRow
          answered={row.answered}
          handled={handled}
          key={id}
          tapOpensRow={mode !== "cards"}
          {...shortRowProps}
        />
      );
    }
    return (
      <ThreadShortRow
        handled={handled}
        key={id}
        tapOpensRow={mode !== "cards"}
        thread={row.thread}
        {...shortRowProps}
      />
    );
  };

  // The **Show more** of the dismissed threads' next page, held while that page loads
  // (`heldPress`): the dismissed view's own, and Done's while the dismissed read is the one behind.
  const dismissedShowMore = (showMore: () => void): ReactNode => (
    <button
      className={SHOW_MORE_BUTTON}
      data-inbox-show-more="dismissed"
      {...heldPress(threads.showingMore, showMore)}
      type="button"
    >
      {threads.showingMore ? "Loading…" : `Show ${INBOX_DISMISSED_PAGE} more`}
    </button>
  );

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
  // single-key bindings instead of the box.
  //
  // The anchor does not hold the reader's row in place against the rows a press of theirs takes
  // away (`leaving`): the rows after them move up into their place, as the reader asked. Those
  // are the rows the bar's hand-off waits for (`leavingNow`), a Dismiss's, a Move to Inbox's and a
  // Snooze's, a row's own or the bar's, for as long as the hand-off waits for them: a snoozed row
  // the motion hold keeps drawn after its write lands is named until it goes, and its going after
  // the landing moves no row. If its name ended with the write, the anchor could scroll the list
  // back when the row leaves. Beside them, the rows an Assign to me, a hand-on, an answer, a
  // decline, a question back or a reply lets go of, which then leave the list where the read no
  // longer lists them there; the row of the reader's own Send, which can leave with a live read
  // before the POST responds only while its pane or view keeps the form (`ownSend.leaving`);
  // the row of an approval request reviewed from the column's head, until the page no longer
  // draws it (`reviewedHere`), since the read that
  // drops it comes after the review lands; and the rows of a band the reader's press on its toggle
  // folds shut (`folding`), in the commit that folds it. Nor does it hold the reader's row against
  // the rows that press brings back when it opens the band (`arriving`, `unfolding`), in the
  // commit that draws them: the toggle stays where the reader pressed it, and the rows after the
  // band move down. The anchor is given the function only for that commit, so it reads no row for
  // it in any other. A band's **Show more**, drawn right after the last row the band draws, goes
  // with the rows its fold takes away and comes with the rows its unfold draws, and the anchor
  // counts it with them (`ViewportAnchor`'s `trail`): its going or coming moves the toggle no more
  // than theirs does.
  const unfolded = unfolding.current;
  const list = (
    // With the reading column beside it the list scrolls in itself rather than in the window,
    // so the two columns move independently; the anchor is given that same box, so a refetch
    // keeps the reader's row where it was in it. Without the column the rows scroll in whatever
    // the host gives (the drawer's own `aside`), and in the window when it gives nothing. The
    // scroller reaches 20 px left of the rows, into the page's own inset, so it does not clip
    // the press square of a row's checkbox (`MarkCheckbox`). The column is the list's own stop
    // for the selection bar's hand-off, so it is named.
    //
    // The box the column scrolls in has the browser's own scroll anchoring off, as the project
    // List's box has (`components/DataTable.tsx`): the anchor keeps the reader's row in it, and
    // the anchor gives the box this value back when its hold after a press ends
    // (`AnchoringHold.release`). With it on, WebKit at 1440 px scrolled the
    // box 134 px after the bar's Snooze of two rows above the view, once the hold had ended and
    // the rows left in a commit the anchor did not hold, with no scroll of the page's own. The
    // other layouts keep the browser's anchoring: there the section scrolls nothing, and `none`
    // on it would take its rows out of the anchoring of the window or the drawer's `aside` that
    // scrolls them, a change no measurement asked for.
    //
    // Wherever the selection bar stands at the foot, from `sm` up except on the phone page,
    // the list keeps room at its end for the bar's
    // band while the bar is drawn: its whole height and the 1rem under it
    // (`INBOX_SELECTION_BAR_TOP_PROPERTY`, which the bar's foot inset writes), as the project List
    // keeps room for its own bar from `sm` up (`IssuesTable`). The property is the Inbox bar's
    // alone: the List's bar writes another, so the drawer opened over the List, which covers that
    // bar, keeps no room for it. It is the end of the column's own scroll where the list scrolls
    // in itself, and the end of the page's where the window scrolls it, so with either scrolled to
    // its end the last row stands wholly above the bar. The room is at the end alone, so nothing
    // above the list moves when the bar comes, and it goes with the bar.
    <section
      aria-label="Inbox list"
      className={
        mode === "columns"
          ? "-ml-5 min-w-0 flex-1 overflow-y-auto pr-1 pb-[var(--inbox-selection-bar-top,0px)] pl-5"
          : phonePage
            ? undefined
            : "pb-[var(--inbox-selection-bar-top,0px)]"
      }
      {...{ [LIST_ATTRIBUTE]: "" }}
      data-inbox-marking={marked.size > 0 ? "" : undefined}
      data-testid="inbox-list"
      ref={listScroller}
      style={mode === "columns" ? { overflowAnchor: "none" } : undefined}
    >
      <ViewportAnchor
        arriving={unfolded === null ? undefined : (id) => unfolded.has(id)}
        className="space-y-4"
        group="data-inbox-section"
        item={ROW_ATTRIBUTE}
        leaving={(id) =>
          leavingNow(id) ||
          askWriteOut(id) ||
          ownSend.leaving(id) ||
          reviewedHere.current.has(id) ||
          replying.has(id) ||
          folding.current?.has(id) === true
        }
        ref={viewport}
        rootRef={listRef}
        scroller={mode === "columns" ? listScroller : scroller}
      >
        {threads.refused ? <ThreadsRefused /> : null}
        {showDismissed ? (
          <DismissedWindow
            box={mode === "columns" ? listScroller : scroller}
            handle={dismissedWindow}
            nextCursor={threads.nextCursor}
            onNearEnd={threads.showMore}
            renderRow={(row) => renderRow(UNBANDED, row)}
            rowHeight={DISMISSED_SHORT_ROW_PX}
            rows={drawn[0]?.rows ?? []}
          />
        ) : (
          <ul>
            {drawn.flatMap(({ band, rows: visible }, index) => {
              // On a phone the first band draws no heading over the first row, which shows its
              // own band's marks; a folded first band keeps its heading, the way to open it.
              // At the middle widths the same holds, and for the head's own reason: that
              // heading is one 44 px control under a finger, and with it the list's first row
              // started 161 px below the window's top, past the 128 px spec R2 v12 holds it to
              // (c-fixes row 27). The bands below it keep their headings at every width. Each row
              // reads its band as the list draws it (`renderRow`), so the rows of a band drawn
              // without its heading wear the marks that heading would have said.
              const shownBand =
                (phonePage || tightPage) && index === 0 && !folded.has(band.key)
                  ? { ...band, label: undefined }
                  : band;
              return groupItems({
                folded: folded.has(band.key),
                group: shownBand,
                held: folded.has(band.key) ? 0 : band.rows.length - visible.length,
                onShowMore: showMore,
                // Folding a band shut takes the rows it draws off the list, and opening it brings
                // back the rows its fold held, as the reader asked: they are named to the anchor as
                // leaving, or as arriving, for the commit that folds or opens it, and its **Show
                // more** goes or comes with them.
                onToggleFold: (key) => {
                  if (folded.has(key)) {
                    const drawnNow = new Set(visible.map((row) => rowId(row)));
                    unfolding.current = new Set(
                      band.rows.map((row) => rowId(row)).filter((id) => !drawnNow.has(id))
                    );
                  } else {
                    folding.current = new Set(visible.map((row) => rowId(row)));
                  }
                  toggleFold(key);
                },
                renderRow: (row) => renderRow(shownBand, row),
                rows: visible,
              });
            })}
          </ul>
        )}
        {showDismissed && threads.showMore !== undefined
          ? dismissedShowMore(threads.showMore)
          : null}
        {/* Done's own **Show more** (the panels design, 6.7): the next page of whichever read
          is behind - the dismissed threads, read from the cursor the last page named, or the
          answers - rather than rows this page is holding back, held while that page loads
          (`heldPress`). It names the read's own page. */}
        {done?.behind === "dismissed" && threads.showMore !== undefined ? (
          dismissedShowMore(threads.showMore)
        ) : done?.behind === "answers" ? (
          <button
            className={SHOW_MORE_BUTTON}
            data-inbox-show-more="answers"
            {...heldPress(answersRead.isFetchingNextPage, () => void answersRead.fetchNextPage())}
            type="button"
          >
            {answersRead.isFetchingNextPage ? "Loading…" : `Show ${MY_ANSWERS_PAGE} more`}
          </button>
        ) : null}
      </ViewportAnchor>
    </section>
  );

  // Nothing to read is nothing to select, so an empty list is the whole Inbox above, as it is
  // in the drawer. The one question that outlives every row is the one the column or the
  // reading view is keeping for an unsent answer, and `showing` hands that one back from an
  // empty list too, so it keeps its column there: the reader's text is in it.
  return (
    <>
      {headerLineOf(mode === "reading" && selectedRow !== undefined)}
      {page(list, selectedRow)}
    </>
  );
}
