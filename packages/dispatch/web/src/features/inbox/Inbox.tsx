import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import { hashKey, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FocusEvent,
  memo,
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
import { askThreadQuery, inboxQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import type { AskRead, InboxRow, MyReplyRow } from "../../api/types";
import type { BarActionProps } from "../../components/BarAction";
import { textGlyph } from "../../components/bar-look";
import { ControlRow } from "../../components/ControlRow";
import { type ControlSize, controlPadding } from "../../components/control-names";
import type { DisplayMenuProps, DisplayMenuSection } from "../../components/DisplayMenu";
import { EmptyState } from "../../components/EmptyState";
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
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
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
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { searchWords } from "../agents/agent-search";
import { AskHandOn } from "../ask-body/AskHandOn";
import type { AskAnswered } from "../ask-body/ask-writes";
import { declineRefusal } from "../ask-body/DeclineControl";
import { useDeclineOut, useHeldDecline } from "../ask-body/decline-write";
import { CredentialRequestsSection } from "../credentials/CredentialRequestsSection";
import { type CredentialRequests, useCredentialRequests } from "../credentials/pending";
import { issueFieldWrite } from "../issue/issue-field-writes";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl } from "../issue/PriorityControl";
import { pickPressesOf } from "../issue/useIssueFieldWrite";
import { AgentName, useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { COPY_REF_SELECTOR, CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  buildReferencePath,
  INBOX_ANSWERED_BY,
  INBOX_FILTER_VOCABULARY,
  INBOX_GROUP_BYS,
  INBOX_SORTS,
  type InboxAnsweredBy,
  type InboxGroupBy,
  type InboxShow,
  type InboxSort,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import {
  DIALOG_SCOPE,
  isEditableTarget,
  type KeyBinding,
  type KeymapScope,
  type ShortcutEffect,
  takesText,
  useKeymap,
  useKeymapScope,
} from "../shell/keymap";
import {
  closestMatching,
  focusedMatching,
  focusIsLoose,
  roveFocus,
  roveIndex,
} from "../shell/roving";
import { PHONE_VIEWPORT_QUERY, READING_PANE_QUERY, useMediaQuery } from "../shell/useDialog";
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
import {
  isLive,
  ofKind,
  pressStillReaders,
  useWriteSelection,
  useWrites,
  type Write,
} from "../writes/write-store";
import { AskCard } from "./AskCard";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { replyRefusal } from "./AskThread";
import {
  AskAssignWritesContext,
  AskAssignWritesProvider,
  AssignToMe,
  useAskAssign,
} from "./AssignToMe";
import { answerChangeUnderWay, askMovedTo, changedAskOf, useAnswerChanges } from "./answer-changes";
import { answerFailure, clarificationFailure } from "./answer-failure";
import { formatAskAge } from "./ask-age";
import { outsideAskCard } from "./ask-card";
import { askCardActions, useAskCardKeys } from "./ask-card-keys";
import { type AskOrdinal, askOrdinals } from "./ask-name";
import { askUrgency } from "./ask-urgency";
import { InAskRowContext, useHeldRefusalOf, useInboxWrites } from "./ask-writes";
import { blockedOnYouText, needsYou, waitingOnHuman } from "./BlockedOnYou";
import { ComposeDialog } from "./ComposeDialog";
import { DismissControl, type RowDismiss, RowDismissContext } from "./DismissControl";
import {
  DONE_AGREE_SELECTOR,
  DONE_CHANGE_SELECTOR,
  DoneActLine,
  DoneActWords,
  DoneControl,
  type DoneView,
  DoneViewContext,
} from "./DoneControls";
import { AnsweredCard } from "./DonePane";
import {
  DISMISSED_CARD_ROW_PX,
  DISMISSED_SHORT_ROW_PX,
  DismissedWindow,
  type DismissedWindowHandle,
  WindowSlotContext,
} from "./dismissed-window";
import { answeredBy as answeredByOf, inAnsweredByFilter } from "./done";
import { DONE_WORDS } from "./done-words";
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
import { useInboxOpenTiming } from "./inbox-open-timing";
import { buildInboxPath, type InboxRoute, useInboxRoute } from "./inbox-route";
import { EMPTY_ATTRIBUTE, LIST_ATTRIBUTE, ROW_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";
import { matchesInboxSearch } from "./inbox-search";
import { changeEndAfterKeep } from "./keep-start";
import {
  type AnsweredAsk,
  answeredReferenceRoute,
  type InboxListRow,
  rowApprovalGate,
  rowId,
  rowIssueKey,
  rowLastActivityAt,
  rowPriority,
  rowType,
  rowUrgency,
  threadReferenceRoute,
} from "./list-row";
import { MarkCheckbox, ThreadMarkCheckbox } from "./MarkCheckbox";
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
import { PaneDivider, usePaneWidth } from "./PaneDivider";
import { PhoneInboxBar } from "./PhoneInboxBar";
import { type PhoneMore, PhoneReadingView } from "./PhoneReadingView";
import { usePaneSelection } from "./pane-selection";
import { PhoneBackButton, PhoneShape, phoneControl } from "./phone-controls";
import { useFoldedGroups } from "./preferences";
import { ReadingPane } from "./ReadingPane";
import { type HeadReviews, HeadReviewsContext } from "./ReadingPaneHead";
import {
  PANE_SCROLLER_SELECTOR,
  ReadingView,
  type ReadingViewTarget,
  useReadingViewLanding,
} from "./ReadingView";
import { RowApprovalMark, RowKindIcon, RowPriorityTag, RowUrgencyMark } from "./RowMarks";
import { RowsLeftContext } from "./rows-left";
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
  isUnassigned,
  sectionOf,
  sectionTitles,
  UNASSIGNED_FILTER_VALUE,
} from "./sections";
import type { PlacedRow } from "./selection-place";
import { isSnoozed } from "./snooze";
import { askReplyWritten, threadReplyWritten, threadSendRefused } from "./ThreadBody";
import { ThreadRowCard } from "./ThreadRowCard";
import { ThreadTitle } from "./ThreadTitle";
import { InboxItemFocusContext } from "./useAnswerFormFocus";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";
import { AskSnoozeContext, AskSnoozeWritesProvider, useAskSnooze } from "./useAskSnooze";
import { useControlName } from "./useControlName";
import { dismissRow, type InboxDismissRow } from "./useInboxDismiss";
import { useInboxHandOff } from "./useInboxHandOff";
import { useInboxSelection } from "./useInboxSelection";
import { useInboxThreadRows } from "./useInboxThreadRows";
import { canListThreadRows } from "./write-scope";

type InboxFilterPanel = InboxFilterField | "assignee" | "answered-by";

const ROW_LEFT_WORDS: Record<InboxShow, string> = {
  done: DONE_WORDS.left,
  inbox: "This item left your Inbox.",
};

const MARK_ALL_GLYPH = textGlyph("✓");

const NEW_MESSAGE_GLYPH = textGlyph("✎");

const BAR_SIZE: ControlSize = "comfortable";

const BAR_CONTROL_CLASS = `shrink-0 rounded-lg text-sm font-medium ${controlPadding[BAR_SIZE]} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

const INBOX_SELECTION_BAR_TOP_PROPERTY = "--inbox-selection-bar-top";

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
  return [...listed, ...chosen.filter((value) => !listed.includes(value))];
}

function assigneeTriggerText(selected: readonly string[], viewer: string): string {
  if (selected.length === 0) return "Assignee · everyone";
  if (isOwnList(selected, viewer)) return "Assignee · you";
  if (selected.length > 1) return `Assignee · ${selected.length}`;
  const only = selected[0];
  return `Assignee · ${only === UNASSIGNED_FILTER_VALUE ? "Unassigned" : only}`;
}

const SORT_LABELS: Record<InboxSort, string> = { ...DIMENSION_LABELS, newest: "Newest first" };

const GROUP_LABELS: Record<InboxGroupBy, string> = {
  ...DIMENSION_LABELS,
  none: "None",
  "waiting-on": "Waiting on",
};

function menuOptions<T extends string>(
  values: readonly T[],
  labels: Record<T, string>
): DisplayMenuSection["options"] {
  return values.map((value) => ({ label: labels[value], value }));
}

function pick<T extends string>(values: readonly T[], next: string): T | undefined {
  return values.find((value) => value === next);
}

function InboxRowChip({ ask }: { ask: InboxRow }): ReactNode {
  const agentText = useAgentText(ask.last_reply?.author, ask.waiting_on);
  if (ask.waiting_on === "human" && ask.last_reply?.author.kind === "session") {
    return (
      <span className={`${pillClassName("label")} min-w-0 max-w-[40%]`} data-inbox-reply-chip="">
        <TruncatedText title={`${agentText.label(ask.last_reply.author)} replied`}>
          <AgentName actor={ask.last_reply.author} inline /> replied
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
const BULK_PICKER_SELECTOR = `[${BULK_PICKER_ATTRIBUTE}]`;

function focusedRow(): HTMLElement | null {
  return focusedMatching(ROW_SELECTOR);
}

function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

const ROW_CONTROL_SELECTOR = "a, button, input, label, select, textarea";
const NO_ROWS_LEFT: ReadonlySet<string> = new Set();

interface InboxRowProps {
  group: string;
  marked: boolean;
  onMark: (id: string, range: boolean) => void;
  onRelease?: () => void;
  ordinal: AskOrdinal | undefined;
  row: InboxListRow;
  section: InboxSection;
}

const MARK_SELECTOR = 'input[type="checkbox"]';

function InboxRowShell({
  children,
  group: groupKey,
  onRelease,
  onSelect,
  row,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  onRelease: (() => void) | undefined;
  onSelect: ((id: string, event?: Event) => void) | undefined;
  row: InboxListRow;
  section: InboxSection;
  selected: boolean;
}): ReactNode {
  const id = rowId(row);
  const slot = useContext(WindowSlotContext);
  const releaseOnFocusOut =
    onRelease === undefined
      ? undefined
      : (event: FocusEvent<HTMLLIElement>) => {
          if (!event.currentTarget.contains(event.relatedTarget)) onRelease();
        };
  return (
    /* The keyboard selects a row through the Inbox's own registry (`j`, `k` and the arrows),
       which needs no handler on the row itself; the click is the pointer's way to that same
       selection.
       biome-ignore lint/a11y/useKeyWithClickEvents: explained just above. */
    <li
      aria-current={selected ? "true" : undefined}
      aria-posinset={slot === undefined ? undefined : slot.index + 1}
      aria-setsize={slot?.count}
      className={`group rounded-xl outline-none focus-visible:ring-2 ${focusVisibleRing} ${
        selected ? surfaceMutedBg : ""
      }`}
      data-dd-action-name={onSelect === undefined ? undefined : "Inbox open"}
      data-inbox-group={groupKey}
      data-inbox-row={id}
      data-inbox-section={section}
      data-inbox-selected={selected ? "true" : undefined}
      data-index={slot?.index}
      onBlur={releaseOnFocusOut}
      onClick={
        onSelect === undefined
          ? undefined
          : (event) => {
              if (
                event.target instanceof Element &&
                closestMatching(event.target, ROW_CONTROL_SELECTOR) !== null
              ) {
                return;
              }
              onSelect(id, event.nativeEvent);
            }
      }
      onPointerLeave={onRelease}
      ref={slot?.measure}
      tabIndex={-1}
    >
      {children}
    </li>
  );
}

interface ShortRowProps {
  onSelect: (id: string, event?: Event) => void;
  phone: boolean;
  selected: boolean;
}

function ShortRowFrame({
  age,
  check,
  children,
  group: groupKey,
  onRelease,
  onSelect,
  owner,
  row,
  section,
  selected,
  text,
  title,
}: Omit<ShortRowProps, "phone"> & {
  age: ReactNode;
  check: ReactNode;
  children?: ReactNode;
  group: string;
  onRelease: (() => void) | undefined;
  owner: ReactNode;
  row: InboxListRow;
  section: InboxSection;
  text?: ReactNode;
  title: ReactNode;
}): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      row={row}
      section={section}
      selected={selected}
    >
      <div className={`flex flex-col py-1.5 ${text === undefined ? "gap-0.5" : "gap-1"}`}>
        <div className="flex items-center gap-2" data-inbox-row-head="">
          {check}
          <RowKindIcon type={rowType(row)} />
          {title}
          <time
            className={`shrink-0 text-xs ${textMutedOnSurfaceMuted}`}
            dateTime={rowLastActivityAt(row)}
            {...{ elementtiming: "inbox-content" }}
          >
            {age}
          </time>
        </div>
        <div
          className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 pl-6"
          data-inbox-row-context=""
        >
          <RowApprovalMark gate={rowApprovalGate(row)} />
          <RowPriorityTag priority={rowPriority(row)} />
          <RowUrgencyMark urgency={rowUrgency(row)} />
          <div className="flex min-w-0 grow items-baseline gap-2">{owner}</div>
        </div>
        {text === undefined ? null : (
          <div className="min-w-0 pl-6 text-sm" data-inbox-row-text="">
            {text}
          </div>
        )}
        {children}
      </div>
    </InboxRowShell>
  );
}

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

function AskShortRow({
  age,
  ask,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  ordinal,
  phone,
  row,
  section,
  selected,
  viewer,
}: InboxRowProps &
  ShortRowProps & {
    age: string | undefined;
    ask: InboxRow;
    viewer: string;
  }): ReactNode {
  const { name, reads } = useControlName(ask, ordinal);
  const snoozes = useInboxWrites(AskSnoozeContext);
  const snooze = useAskSnooze(ask.id);
  const assign = useAskAssign(ask.id);
  const handOns = useInboxWrites(AskHandOnWritesContext);
  const handOn = handOns.of(ask);
  const answers = useInboxWrites(AskAnswerWritesContext);
  const answer = answers.of(ask.id);
  const decline = useInboxWrites(AskDeclineWritesContext).of(ask.id);
  const declineHeld = useHeldDecline(ask.id);
  const declineOut = useDeclineOut(ask.id);
  const clarifications = useInboxWrites(AskClarificationWritesContext);
  const clarification = clarifications.of(ask.id);
  const snoozeRefused = useHeldRefusalOf(snoozes.retries, ask.id);
  const handOnRefused = useHeldRefusalOf(handOns.retries, ask.id);
  const answerRefused = useHeldRefusalOf(answers.retries, ask.id);
  const clarificationRefused = useHeldRefusalOf(clarifications.retries, ask.id);
  const question = (
    <MarkdownPreview
      taskComments={WHOLE_TEXT}
      className={phone ? "" : "inline"}
      fullTitle
      lines={phone ? 2 : 1}
      markdown={ask.question}
      source={textSourceOf("ask", ask.id, ask.issue_key)}
      surface="inbox-ask-row"
      tree={ask.question_tree}
      wholeText
    />
  );
  return (
    <ShortRowFrame
      age={age}
      check={
        <>
          {reads}
          <MarkCheckbox id={ask.id} marked={marked} name={name} onMark={onMark} pressSquare />
        </>
      }
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      owner={<InboxOwnerLink ask={ask} rowOwner sizedByKey />}
      row={row}
      section={section}
      selected={selected}
      text={phone ? question : undefined}
      title={
        phone ? (
          <AgentName
            actor={ask.author}
            className="min-w-0 grow truncate text-sm font-semibold"
            kind="static"
          />
        ) : (
          <span className="min-w-0 grow truncate text-sm">{question}</span>
        )
      }
    >
      {}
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
      {}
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
                : answerFailure({ error: answer.error, method: answer.method }).message
            }
          />
          <RowWriteNote
            out={decline.isPending || declineOut !== undefined ? "Declining…" : undefined}
            refusal={declineHeld === undefined ? undefined : declineRefusal(declineHeld.refusal)}
          />
          <RowWriteNote
            held={clarificationRefused}
            out={clarification.isPending ? "Asking back…" : undefined}
            refusal={clarification.error === null ? undefined : clarificationFailure(clarification)}
          />
        </>
      )}
    </ShortRowFrame>
  );
}

function ThreadShortRow({
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  phone,
  row,
  section,
  selected,
  thread,
  titleOpensRow,
}: InboxRowProps &
  ShortRowProps & {
    thread: MyReplyRow;
    titleOpensRow: boolean;
  }): ReactNode {
  const reference = threadReferenceRoute(thread);
  const replies = useInboxWrites(AskReplyWritesContext);
  const reply = replies.of(thread.thread_id);
  const replyRefused = useHeldRefusalOf(replies.retries, thread.thread_id);
  return (
    <ShortRowFrame
      age={<Timestamp at={rowLastActivityAt(row)} />}
      check={
        <ThreadMarkCheckbox marked={marked} onMark={onMark} pressSquare row={row} thread={thread} />
      }
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      owner={
        <>
          <ThreadOwnerLine
            className={`truncate text-sm ${textMutedOnCanvas}`}
            sizedByKey
            thread={thread}
          />
          <div className="ml-auto flex shrink-0 items-center gap-2" data-inbox-row-actions="">
            {reference === undefined ? null : <CopyRefButton route={reference} />}
            <DismissControl shown={selected} thread={thread} />
          </div>
        </>
      }
      row={row}
      section={section}
      selected={selected}
      text={
        phone && thread.kind !== "agent" ? (
          <p className="truncate">
            <AgentName actor={thread.reply.author} className="font-semibold" kind="static" />{" "}
            replied
          </p>
        ) : undefined
      }
      title={
        <ThreadTitle
          className="min-w-0 grow truncate text-sm"
          href={thread.ref}
          onOpen={titleOpensRow ? (event) => onSelect(rowId(row), event) : undefined}
          thread={thread}
        />
      }
    >
      {selected || thread.kind !== "ask" ? null : (
        <RowWriteNote
          held={replyRefused}
          out={reply.isPending ? "Replying…" : undefined}
          refusal={reply.error === null ? undefined : replyRefusal(reply)}
        />
      )}
    </ShortRowFrame>
  );
}

function AnsweredShortRow({
  answered,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  onSelect,
  phone,
  row,
  section,
  selected,
}: InboxRowProps & ShortRowProps & { answered: AnsweredAsk }): ReactNode {
  const [newest] = answered.entries;
  const reference = answeredReferenceRoute(answered);
  const question = (
    <MarkdownPreview
      taskComments={WHOLE_TEXT}
      className={phone ? "" : "inline"}
      fullTitle
      lines={phone ? 2 : 1}
      markdown={newest.question}
      source={textSourceOf("ask", answered.id, newest.owner.issue?.key)}
      surface="answers-subject"
      tree={newest.question_tree}
      wholeText
    />
  );
  return (
    <ShortRowFrame
      age={<Timestamp at={answered.handledAt} />}
      check={
        answered.thread === undefined ? (
          <span aria-hidden="true" className="size-4 shrink-0" />
        ) : (
          <ThreadMarkCheckbox
            marked={marked}
            onMark={onMark}
            pressSquare
            row={row}
            thread={answered.thread}
          />
        )
      }
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      owner={
        <>
          {phone ? null : <DoneActWords answered={answered} />}
          <AskOwnerLink className="grow" owner={newest.owner} />
          <div className="ml-auto flex shrink-0 items-center gap-2" data-inbox-row-actions="">
            {reference === undefined ? null : <CopyRefButton route={reference} />}
            {answered.thread === undefined ? null : (
              <DismissControl shown={selected} thread={answered.thread} />
            )}
          </div>
        </>
      }
      row={row}
      section={section}
      selected={selected}
      text={phone ? question : undefined}
      title={
        phone ? (
          <span className="flex min-w-0 grow font-semibold">
            <DoneActWords answered={answered} />
          </span>
        ) : (
          <span className="min-w-0 grow truncate text-sm">{question}</span>
        )
      }
    >
      <DoneActLine answered={answered} />
    </ShortRowFrame>
  );
}

const InboxShortRow = memo(function InboxShortRow({
  age,
  ordinalIndex,
  ordinalTotal,
  row,
  titleOpensRow,
  viewer,
  ...props
}: Omit<InboxRowProps, "ordinal"> &
  ShortRowProps & {
    age: string | undefined;
    ordinalIndex: number | undefined;
    ordinalTotal: number | undefined;
    titleOpensRow: boolean;
    viewer: string;
  }): ReactNode {
  if (row.kind === "ask") {
    const ordinal =
      ordinalIndex === undefined || ordinalTotal === undefined
        ? undefined
        : { index: ordinalIndex, total: ordinalTotal };
    return (
      <InAskRowContext value>
        <AskShortRow
          {...props}
          age={age}
          ask={row.ask}
          ordinal={ordinal}
          row={row}
          viewer={viewer}
        />
      </InAskRowContext>
    );
  }
  if (row.kind === "answered") {
    return <AnsweredShortRow {...props} answered={row.answered} ordinal={undefined} row={row} />;
  }
  return (
    <ThreadShortRow
      {...props}
      ordinal={undefined}
      row={row}
      thread={row.thread}
      titleOpensRow={titleOpensRow}
    />
  );
});

function InboxCardRow({
  ask,
  group: groupKey,
  marked,
  onAnswered,
  onMark,
  onRelease,
  ordinal,
  row,
  section,
  threadUpdatedAt,
  viewer,
}: InboxRowProps & {
  ask: InboxRow;
  onAnswered: AskAnswered;
  threadUpdatedAt: number;
  viewer: string;
}): ReactNode {
  const { name, reads } = useControlName(ask, ordinal);
  const assign = useAskAssign(ask.id);
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={undefined}
      row={row}
      section={section}
      selected={false}
    >
      <div className="mb-1.5 flex flex-col gap-1">
        <div className="flex min-w-0 items-center gap-2" data-inbox-card-identity="">
          {reads}
          <MarkCheckbox id={ask.id} marked={marked} name={name} onMark={onMark} />
          <RowKindIcon type={rowType(row)} />
          <div className="flex min-w-0 grow flex-wrap items-baseline gap-x-2 gap-y-1">
            <RowApprovalMark gate={rowApprovalGate(row)} />
            <InboxOwnerLink ask={ask} rowOwner sizedByKey />
            <InboxRowChip ask={ask} />
          </div>
        </div>
        <div
          className="flex min-w-0 max-w-full flex-wrap items-center gap-1 pl-6"
          data-inbox-card-actions=""
        >
          <RowUrgencyMark urgency={askUrgency(ask.urgency)} />
          {ask.issue_key === null ? null : (
            <PriorityControl issueKey={ask.issue_key} priority={issuePriority(ask)} />
          )}
          {ask.issue_key !== null && (isUnassigned(row) || assign.pending || assign.failed) ? (
            <AssignToMe askId={ask.id} issueKey={ask.issue_key} viewer={viewer} />
          ) : null}
          <SnoozeControl
            askId={ask.id}
            label={name}
            snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
          />
        </div>
      </div>
      <AskCard
        ask={ask}
        initialThread={{ ask, ...ask.thread }}
        initialThreadUpdatedAt={threadUpdatedAt}
        onAnswered={onAnswered}
      />
    </InboxRowShell>
  );
}

function ThreadCardRow({
  group: groupKey,
  marked,
  onMark,
  onRelease,
  row,
  section,
  thread,
}: InboxRowProps & { thread: MyReplyRow }): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={undefined}
      row={row}
      section={section}
      selected={false}
    >
      {}
      <div className="mb-1.5 flex items-center gap-2">
        <ThreadMarkCheckbox marked={marked} onMark={onMark} row={row} thread={thread} />
      </div>
      <ThreadRowCard thread={thread} />
    </InboxRowShell>
  );
}

function AnsweredCardRow({
  answered,
  group: groupKey,
  marked,
  onMark,
  onRelease,
  row,
  section,
}: InboxRowProps & { answered: AnsweredAsk }): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      onRelease={onRelease}
      onSelect={undefined}
      row={row}
      section={section}
      selected={false}
    >
      <div className="mb-1.5 flex min-w-0 items-center gap-2" data-inbox-card-identity="">
        {answered.thread === undefined ? null : (
          <ThreadMarkCheckbox marked={marked} onMark={onMark} row={row} thread={answered.thread} />
        )}
        <RowKindIcon type={rowType(row)} />
        <DoneActWords answered={answered} />
        <AskOwnerLink className="grow" owner={answered.entries[0].owner} />
      </div>
      <AnsweredCard answered={answered} />
    </InboxRowShell>
  );
}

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

interface SnoozeName {
  readonly back: boolean;
  readonly from: "bar" | "row";
  readonly reads: number;
}

function priorityPickHere(write: Write): string | undefined {
  const pick = ofKind(write, issueFieldWrite);
  return pick?.detail.field === "priority" && !pick.resumed ? pick.detail.issueKey : undefined;
}

function priorityPicksOut(writes: readonly Write[]): string[] {
  const issues = new Set<string>();
  for (const write of writes) {
    const issue = isLive(write) ? priorityPickHere(write) : undefined;
    if (issue !== undefined) issues.add(issue);
  }
  return [...issues].sort();
}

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

function emptyStateMessage({
  agent,
  agentTitle,
  answeredBy,
  credentials,
  more,
  selection,
  show,
  viewer,
  words,
}: {
  agent: string | undefined;
  agentTitle: string | undefined;
  answeredBy: readonly InboxAnsweredBy[];
  credentials: CredentialRequests;
  more: boolean;
  selection: readonly string[];
  show: InboxShow;
  viewer: string;
  words: readonly string[];
}): string | undefined {
  if (show === "done" && more) return DONE_WORDS.emptyLoaded;
  if (words.length > 0) return "Nothing matches this text";
  if (show === "done") {
    return answeredBy.length > 0 || (selection.length > 0 && !selection.includes(viewer))
      ? "Nothing matches this filter"
      : DONE_WORDS.empty;
  }
  if (agent !== undefined) return `No open asks from ${agentTitle}`;
  if (credentials.status !== "listed" || credentials.requests.some(awaitsDecision)) {
    return undefined;
  }
  if (isOwnList(selection, viewer)) return "Nothing needs you";
  return selection.length === 0 ? "Nothing needs anyone" : "Nothing matches this filter";
}

const THREADS_REFUSED_TEXT = "Could not load your replies.";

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

export type InboxHeader =
  | { readonly kind: "page" }
  | {
      readonly closeRef: RefObject<HTMLButtonElement | null>;
      readonly kind: "drawer";
      readonly onClose: () => void;
    };

const PAGE_HEADER: InboxHeader = { kind: "page" };

function InboxWithoutFirstScreenContent(): ReactNode {
  useLayoutEffect(() => holdFirstScreenWithoutContent("inbox"), []);
  return null;
}

export interface InboxProps {
  filter?: InboxRoute;
  header?: InboxHeader;
  keymapScope?: KeymapScope;
  onFilterChange?: (next: InboxRoute) => void;
  pane?: boolean;
  scroller?: RefObject<HTMLElement | null>;
}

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
  readonly composing: boolean;
  readonly onCompose: () => void;
}): ReactNode {
  const [addressRoute, goToRoute] = useInboxRoute();
  const entryState = useNavigationState();
  const navigate = useAddressNavigate();
  const queryClient = useQueryClient();
  const filter = filterOverride ?? addressRoute;
  const wideEnoughForPane = useMediaQuery(READING_PANE_QUERY);
  const columns = pane && wideEnoughForPane;
  const phonePage = useMediaQuery(PHONE_VIEWPORT_QUERY) && pane;
  const [phoneItemControlsHost, setPhoneItemControlsHost] = useState<HTMLSpanElement | null>(null);
  const phoneOverflow = useRef<SelectionOverflow | null>(null);
  const phoneBarFocus = useRef<{
    element: HTMLElement;
    selected: boolean;
    place: Element;
    row: string | undefined;
    matchingControl: string | undefined;
  } | null>(null);
  const [phoneSearching, setPhoneSearching] = useState((filter.q ?? "") !== "");
  const [addressSearch, setAddressSearch] = useState(filter.q);
  if (filter.q !== addressSearch) {
    setAddressSearch(filter.q);
    if ((filter.q ?? "") !== "") setPhoneSearching(true);
  }
  const phoneMore = useRef<PhoneMore | null>(null);
  const inbox = useQuery(inboxQuery());
  const whoAmI = useQuery(whoAmIQuery());
  const show: InboxShow = filter.show ?? "inbox";
  const done = show === "done";
  const answeredByChosen: readonly InboxAnsweredBy[] = done ? (filter.answeredBy ?? []) : [];
  const [keptAt, setKeptAt] = useState<ReadonlyMap<string, string>>(() => new Map());
  if (!done && keptAt.size > 0) setKeptAt(new Map());
  const [changing, setChanging] = useState<DoneView["changing"]>(undefined);
  if (!done && changing !== undefined) setChanging(undefined);
  const changeSpent = useRef(0);
  const changeOpened = useCallback((press: number) => {
    changeSpent.current = Math.max(changeSpent.current, press);
    setChanging((current) =>
      current?.press === press && !current.open ? { ...current, open: true } : current
    );
  }, []);
  const changeEnded = useCallback((press: number) => {
    setChanging((current) =>
      current?.press === press && current.open ? { ...current, open: false } : current
    );
  }, []);
  const listRef = useRef<HTMLElement>(null);
  const listScroller = useRef<HTMLElement>(null);
  const dismissedWindow = useRef<DismissedWindowHandle | null>(null);
  const regionRef = useRef<HTMLElement>(null);
  const paneRef = useRef<HTMLDivElement | null>(null);
  const paneScroller = () =>
    paneRef.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR) ?? null;
  const columnsRef = useRef<HTMLDivElement>(null);
  const [paneWidth, setPaneWidth] = usePaneWidth();
  const adoptedInbox = useMotionHold(inbox.data, listRef);
  const credentials = useCredentialRequests();
  const viewer = whoAmI.data?.login;
  const selection = filter.assignees ?? (viewer === undefined ? [] : [viewer]);
  const sort = filter.sort ?? "newest";
  const groupBy = filter.group ?? "priority";
  const filters: InboxFilters = filter.filters ?? {};
  const [threadOrder, setThreadOrder] = useThreadOrder();
  const { folded, openFoldedBand, toggleFold } = useFoldedGroups(groupBy);
  const [pages, setPages] = useState<ReadonlyMap<string, number>>(() => new Map());
  const showMore = useCallback((key: string) => {
    setPages((current) => new Map(current).set(key, (current.get(key) ?? 1) + 1));
  }, []);
  const [filterOpen, setFilterOpen] = useState(false);
  const filterPanel = useNestedPanels<InboxFilterPanel>(filterOpen);
  const [viewOpen, setViewOpen] = useState(false);
  const barOpen = filterOpen || viewOpen;
  const [peopleWanted, setPeopleWanted] = useState(false);
  const people = useQuery({ ...usersQuery(), enabled: peopleWanted });
  const changeFilter = (next: InboxRoute) => {
    if (onFilterChange) {
      onFilterChange(next);
    } else {
      goToRoute(next, next.item === filter.item ? entryState : undefined);
    }
  };
  const toggleDone = () =>
    changeFilter(
      done
        ? { ...filter, answeredBy: undefined, item: undefined, show: undefined }
        : { ...filter, item: undefined, section: undefined, show: "done" }
    );
  const searchRef = useRef<HTMLInputElement>(null);
  const words = searchWords(capSearchQuery(filter.q ?? ""));
  const typeQuery = (typed: string) => {
    const next = capSearchQuery(typed);
    if (next === (filter.q ?? "")) return;
    changeFilter({ ...filter, q: next === "" ? undefined : next });
  };
  const headerLineOf = (reading: boolean): ReactNode =>
    phonePage ? null : (
      <div className="mb-2 flex flex-nowrap justify-between gap-3" data-inbox-header-line="">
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
          hint="f"
          inBar
          label="Search asks"
          onChange={typeQuery}
          placeholder="Search"
          ref={searchRef}
          value={filter.q ?? ""}
        />
        {header.kind === "page" ? (
          <DoneControl done={done} onPress={toggleDone} />
        ) : (
          <span className="flex shrink-0 items-center gap-2">
            <DoneControl done={done} onPress={toggleDone} />
            <button
              className={`min-h-11 shrink-0 rounded-lg px-3 text-sm font-medium ${textMutedOnSurface}`}
              onClick={header.onClose}
              ref={header.closeRef}
              type="button"
            >
              Close
            </button>
          </span>
        )}
      </div>
    );
  const openPhoneSearch = () => {
    flushSync(() => setPhoneSearching(true));
    searchRef.current?.focus();
  };
  const reach = (element: HTMLElement, act: (element: HTMLElement) => void) => {
    const more = phoneMore.current;
    if (more === null) act(element);
    else more.reach(element, act);
  };
  const agentText = useAgentText(filter.agent);
  const snoozeWrites = useInboxWrites(AskSnoozeContext);
  const snoozing = snoozeWrites.out;
  const writtenHere = useRef<Map<string, number | null>>(new Map());
  const renders = useRef(0);
  renders.current += 1;
  const thisRender = renders.current;
  const [, setWritesEnded] = useState(0);
  const [rowLeft, setRowLeft] = useState(false);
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
  const presented = useRef<readonly PlacedRow[]>([]);
  const presentedBands = useRef<{
    readonly headings: readonly Omit<InboxGroup, "rows">[];
    readonly layout: string | undefined;
    readonly query: string | undefined;
  }>({ headings: [], layout: undefined, query: undefined });
  const heldUnder = useRef<{ readonly id: string; readonly words: string } | undefined>(undefined);
  const {
    live: assignsLive,
    out: assignsOut,
    pressOf: assignPress,
  } = useInboxWrites(AskAssignWritesContext);
  const {
    live: handOnsLive,
    out: handOnsOut,
    pressOf: handOnPress,
  } = useInboxWrites(AskHandOnWritesContext);
  const answers = useInboxWrites(AskAnswerWritesContext);
  const answersOut = answers.out;
  const declines = useInboxWrites(AskDeclineWritesContext);
  const declinesOut = declines.out;
  const questionsBack = useInboxWrites(AskClarificationWritesContext);
  const clarificationsOut = questionsBack.out;
  const repliesOut = useInboxWrites(AskReplyWritesContext).out;
  const assignsOutBefore = useRef<ReadonlySet<string>>(assignsOut);
  const handOnsOutBefore = useRef<ReadonlySet<string>>(handOnsOut);
  const clarificationsOutBefore = useRef<ReadonlySet<string>>(clarificationsOut);
  const takenHere = useRef<Set<string>>(new Set());
  const writes = useWrites();
  const prioritiesOut = useWriteSelection(
    "inbox-priority-picks-out",
    [{ kind: issueFieldWrite.name }],
    priorityPicksOut
  );
  const prioritizedHere = useRef<Set<string>>(new Set());
  const reviewedHere = useRef<Map<string, "landed" | "out">>(new Map());
  const askWriteOut = (id: string) =>
    assignsOut.has(id) ||
    handOnsOut.has(id) ||
    (answersOut.has(id) && !ownSend.leaving(id)) ||
    declinesOut.has(id) ||
    clarificationsOut.has(id) ||
    reviewedHere.current.get(id) === "out";
  const takeLanded = (id: string): boolean =>
    takenHere.current.has(id) ||
    (assignsOutBefore.current.has(id) && !assignsLive.has(id)) ||
    (handOnsOutBefore.current.has(id) && !handOnsLive.has(id));
  const askBackLanded = (id: string): boolean =>
    clarificationsOutBefore.current.has(id) &&
    !clarificationsOut.has(id) &&
    !questionsBack.of(id).isError;
  const issueOfRow = (id: string): string | undefined => {
    const row =
      presented.current.find((placed) => rowId(placed.row) === id)?.row ??
      candidates.find((candidate) => rowId(candidate) === id);
    return row === undefined ? undefined : rowIssueKey(row);
  };
  const priorityTakes = (id: string): boolean => {
    if (prioritiesOut.length === 0 && prioritizedHere.current.size === 0) return false;
    const issueKey = issueOfRow(id);
    return (
      issueKey !== undefined &&
      (prioritiesOut.includes(issueKey) || prioritizedHere.current.has(issueKey))
    );
  };
  const viewport = useRef<ViewportAnchor>(null);
  const anchor = viewport.current?.interacted() ?? null;
  const [, setReleased] = useState(0);
  const release = useCallback(() => setReleased((count) => count + 1), []);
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
  const folding = useRef<ReadonlySet<string> | null>(null);
  const unfolding = useRef<ReadonlySet<string> | null>(null);
  useLayoutEffect(() => {
    folding.current = null;
    unfolding.current = null;
  });
  const agent = filter.agent;
  useAgentRegistry({ sessions: [agent] });
  const asksOnly = agent !== undefined || filter.section === "needs-you";
  const fromAgent = useMemo(
    () =>
      agent === undefined
        ? (adoptedInbox ?? [])
        : (adoptedInbox ?? []).filter(
            (ask) => ask.author.kind === "session" && ask.author.id === agent
          ),
    [adoptedInbox, agent]
  );
  const askRows = useMemo(
    (): InboxListRow[] =>
      done
        ? []
        : (filter.section === "needs-you" ? waitingOnHuman(fromAgent) : fromAgent).map((ask) => ({
            ask,
            kind: "ask",
          })),
    [done, filter.section, fromAgent]
  );
  const threads = useInboxThreadRows({ asksOnly, keptAt, listRef, show });
  const threadRowsPending = !threads.ready && canListThreadRows(filters, selection, viewer ?? "");
  const candidates = [...askRows, ...threads.rows];
  const inInbox = (id: string): boolean =>
    (adoptedInbox ?? []).some((ask) => ask.id === id) ||
    threads.rows.some((row) => rowId(row) === id);
  const narrowed = candidates.filter(
    (row) =>
      inAssigneeFilter(row, selection, viewer ?? "") &&
      matchesInboxSearch(row, words) &&
      INBOX_FILTER_FIELDS.every((field) =>
        inFieldFilter(row, field, filters[field], viewer ?? "")
      ) &&
      inAnsweredByFilter(row, answeredByChosen)
  );
  const shown = done ? narrowed : sortRows(narrowed, sort, viewer ?? "");
  const byId = new Map(shown.map((row) => [rowId(row), row]));
  const narrowingMark =
    words.length === 0 && answeredByChosen.length === 0 ? threads.asOf : undefined;
  const restoreMark =
    selection.length === 0 || isOwnList(selection, viewer ?? "") ? narrowingMark : undefined;
  const markAll = useMarkAllRead({
    asOf: done ? undefined : narrowingMark,
    filters,
    rows: shown,
  });
  const place = viewer === undefined ? undefined : Date.now();
  const titles = sectionTitles(selection, viewer ?? "");
  const bands =
    place === undefined
      ? []
      : done
        ? [{ key: ALL_GROUP_KEY, label: undefined, rows: shown }]
        : group(shown, groupBy, { now: place, titles, viewer: viewer ?? "" });
  const drawnIn = (bandKey: string, rows: readonly InboxListRow[]): readonly InboxListRow[] => {
    if (done) return rows;
    if (folded.has(bandKey)) {
      return rows.filter((row) => row.kind === "ask" && snoozing.has(row.ask.id));
    }
    return rows.slice(0, (pages.get(bandKey) ?? 1) * GROUP_PAGE);
  };
  const drawnIds = new Set(
    bands.flatMap(({ key, rows }) => drawnIn(key, rows).map((row) => rowId(row)))
  );
  const {
    allRows,
    barByReader: bulkBarByReader,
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
    snoozePress: bulkSnoozePress,
    snoozeRefusal,
    snoozeRefused,
    snoozing: bulkSnoozing,
  } = useInboxSelection({
    asOf: restoreMark,
    candidates,
    drawnIds,
    filters,
    order: () => {
      const order: string[] = [];
      for (const { row } of presented.current) {
        const id = rowId(row);
        if (byId.has(id)) order.push(id);
      }
      return order;
    },
    rows: byId,
    showDismissed: done,
  });
  const markRow = useCallback(
    (id: string, range: boolean) => {
      if (range) markRange(id, true);
      else onMark(id);
    },
    [markRange, onMark]
  );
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
  const answerRecorded = (id: string): boolean =>
    ownSend.landed(id) || reviewedHere.current.get(id) === "landed";
  const leftByReader = (id: string): boolean =>
    writtenHere.current.has(id) ||
    bulkSnoozing.has(id) ||
    dismissedHere(id) ||
    dismissWrite.pending.has(id) ||
    (ownSend.landed(id) && ownSend.tookRow(id)) ||
    reviewedHere.current.get(id) === "landed";
  const takenByReader = (id: string): boolean =>
    ownSend.tookRow(id) ||
    dismissWrite.pending.has(id) ||
    dismissedHere(id) ||
    snoozeTakes(id) ||
    assignsOut.has(id) ||
    handOnsOut.has(id) ||
    clarificationsOut.has(id) ||
    takeLanded(id) ||
    askBackLanded(id) ||
    priorityTakes(id) ||
    reviewedHere.current.has(id);
  const writeStillTakes = (id: string): boolean => {
    const issueKey = issueOfRow(id);
    const presses = [
      assignPress(id),
      handOnPress(id),
      answers.pressOf(id),
      declines.pressOf(id),
      questionsBack.pressOf(id),
      snoozeWrites.pressOf(id),
      bulkSnoozePress(id),
      ...(issueKey === undefined ? [] : pickPressesOf(writes, { field: "priority", issueKey })),
    ];
    return presses.some(pressStillReaders);
  };
  const readerTook = (id: string): boolean => {
    if (takenByReader(id)) return true;
    if (writeStillTakes(id)) return true;
    if (paneSelection.retainedRow(id) !== undefined) return false;
    const begun = paneSelection.keepBegun(id);
    if (begun?.askId === undefined) return false;
    return changeEndAfterKeep(begun, begun.askId) !== null;
  };
  const snoozeNameRefused = (id: string, name: SnoozeName): boolean =>
    name.from === "row" ? snoozeWrites.of(id).error !== undefined : snoozeRefused(id);
  const snoozeTakes = (id: string): boolean => {
    if (bulkSnoozing.has(id)) return true;
    if (snoozing.has(id)) return snoozeWrites.of(id).pendingUntil !== null;
    const name = snoozedHere.current.get(id);
    return name !== undefined && !name.back && !snoozeNameRefused(id, name);
  };
  useAnswerChanges();
  const changeUnderWay = (row: InboxListRow): boolean => {
    const askId = changedAskOf(row);
    return askId !== undefined && answerChangeUnderWay(askId);
  };
  const paneSelection = usePaneSelection({
    answerRecorded,
    bulkSnoozing,
    candidates,
    changeUnderWay,
    columns,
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
    readerTook,
    listRef,
    onOpenRowLeft: (id) => {
      if (!inInbox(id)) setRowLeft(true);
    },
    openFoldedBand,
    ownSendLanded: (id) => ownSend.landed(id),
    ownSendHeld: (row) => ownSend.held(row),
    pane,
    presented,
    region: regionRef,
    replyUnderWay: (row) =>
      (row.kind === "thread" || row.kind === "answered") &&
      ((!changeUnderWay(row) &&
        focusInPane() &&
        document.activeElement !== null &&
        takesText(document.activeElement)) ||
        (row.kind === "thread" && threadSendRefused(queryClient, row.thread)) ||
        ((ownSend.askSendRefused(rowId(row)) ||
          paneRef.current === null ||
          !pressMadeIn(paneRef.current)) &&
          (row.kind === "thread"
            ? threadReplyWritten(queryClient, row.thread)
            : askReplyWritten(row.answered.id)))),
    rowsReady: !threadRowsPending,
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
    shownId: pane ? paneSelection.paneId : undefined,
    threads: threads.rows,
    viewStop: () => {
      const stop = paneScroller();
      return stop === null ? listScroller.current : columns ? null : stop;
    },
  });
  useEffect(() => {
    for (const [askId, ended] of writtenHere.current) {
      if (ended !== null && ended < thisRender) writtenHere.current.delete(askId);
    }
    ownSend.afterSelection();
  });
  const mode: "cards" | "columns" | "list" | "reading" = !pane
    ? "cards"
    : columns
      ? "columns"
      : paneSelection.id === undefined
        ? "list"
        : "reading";
  const phoneReading = phonePage && mode === "reading" && paneSelection.id !== undefined;
  const keysOnShownRow = mode === "columns" || mode === "reading";
  const landOnRow = useReadingViewLanding({
    columns,
    open: (id) => {
      setRowLeft(false);
      paneSelection.open(id);
    },
    openId: paneSelection.paneId,
    reach,
    viewRef: paneRef,
  });
  const { slot: openTiming, start: startOpenTiming } = useInboxOpenTiming(
    paneSelection.paneId,
    paneRef
  );
  const openRow = (id: string, event?: Event, target?: ReadingViewTarget) => {
    startOpenTiming(id, event);
    landOnRow(id, target);
  };
  const rowActions = useRef({ mark: markRow, open: openRow });
  useLayoutEffect(() => {
    rowActions.current = { mark: markRow, open: openRow };
  });
  const markShortRow = useCallback((id: string, range: boolean) => {
    rowActions.current.mark(id, range);
  }, []);
  const openShortRow = useCallback((id: string, event?: Event) => {
    rowActions.current.open(id, event);
  }, []);
  const openFocused = (target?: ReadingViewTarget, event?: Event) => {
    const id = focusedRow()?.dataset.inboxRow;
    if (id !== undefined) openRow(id, event, target);
  };
  const keepPlace = (answered: AnsweredAsk) =>
    setKeptAt((current) =>
      current.has(answered.id) ? current : new Map(current).set(answered.id, answered.handledAt)
    );
  const changeWatch = useLeavingWatch();
  const changeAnswer = (answered: AnsweredAsk, pressed: HTMLElement) => {
    const fromRow = rowAround(pressed);
    changeWatch.start(
      true,
      (into) => fromRow?.contains(into) === true || paneRef.current?.contains(into) === true
    );
    keepPlace(answered);
    setChanging((current) => ({
      askId: answered.id,
      open: true,
      press: Math.max(current?.press ?? 0, changeSpent.current) + 1,
      takeFocus: () =>
        changeWatch.take() !== undefined &&
        (document.activeElement === pressed ||
          focusIsLoose(fromRow) ||
          focusIsLoose(
            regionRef.current?.querySelector(`[data-answer-card="${CSS.escape(answered.id)}"]`) ??
              paneRef.current
          )),
    }));
    if (pane) openRow(rowId({ answered, kind: "answered" }));
  };
  const doneView: DoneView | undefined = done
    ? {
        changeAnswer,
        changeEnded,
        changeOpened,
        changeOwed: (press) => press > changeSpent.current,
        changing,
        keepPlace,
        marks: threads.marks,
      }
    : undefined;
  const doneControlInHand = (selector: string): HTMLElement | null => {
    const row = keysOnShownRow ? paneSelection.selectedRow() : focusedRow();
    return row?.querySelector<HTMLElement>(selector) ?? null;
  };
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
  const recordAnswered: AskAnswered = (id) => {
    ownSend.markOtherAnswer(id);
    if (reviewedHere.current.get(id) === "out") reviewedHere.current.set(id, "landed");
    if (keysOnShownRow && paneSelection.selectedNow.current === id) {
      paneSelection.select(paneSelection.nextAfterSelected());
    }
  };
  useLayoutEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (outcome.kind !== "landed") return;
        const issueKey = priorityPickHere(outcome.write);
        if (issueKey === undefined) return;
        prioritizedHere.current.add(issueKey);
        setReleased((count) => count + 1);
      }),
    [writes]
  );
  const answerDrawn = useRef(recordAnswered);
  useLayoutEffect(() => {
    answerDrawn.current = recordAnswered;
  });
  const answerDrawnRow: AskAnswered = useCallback((id) => answerDrawn.current(id), []);
  const rows = () => [...(listRef.current?.querySelectorAll<HTMLElement>(ROW_SELECTOR) ?? [])];
  const { noteFocus, dismissThread, pressHandlers } = useInboxHandOff({
    byId,
    dismissRows,
    inboxRef: regionRef,
    answerRecorded,
    listScroller,
    mode,
    ownSendLeaving: (id) => ownSend.leaving(id),
    paneRef,
    paneScroller,
    paneSelection,
    reach,
    rowFocusPending: () => dismissedWindow.current?.focusTarget() !== undefined,
    rows,
    readerTook,
  });
  const dismissDrawn = useRef(dismissThread);
  useLayoutEffect(() => {
    dismissDrawn.current = dismissThread;
  });
  const rowDismiss = useMemo<RowDismiss>(
    () => ({ dismiss: (row) => dismissDrawn.current(row), pending: dismissWrite.pending, show }),
    [dismissWrite.pending, show]
  );
  const step = (delta: 1 | -1, onFocus?: (id: string) => void) => {
    const current = rowAround(document.activeElement);
    if (!done) {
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
  const paneReturn = useRef<string | null>(null);
  const shownQuestion = useRef<string | undefined>(undefined);
  const paneFocus = useRef<{
    element: Element;
    pane: Element;
    question: string | undefined;
    leave?: { readonly own: boolean; readonly taken: boolean };
  } | null>(null);
  const readerStep = useRef<{ readonly from: string | undefined; readonly to: string } | null>(
    null
  );
  const rowFocus = useRef<HTMLElement | null>(null);
  const rowFocusPlace = useRef(-1);
  const modeNow = useRef(mode);
  useLayoutEffect(() => {
    if (shownQuestion.current === paneSelection.paneId) return;
    shownQuestion.current = paneSelection.paneId;
    paneReturn.current = null;
    if (readerStep.current?.to !== paneSelection.paneId) readerStep.current = null;
  });
  const holdPane = useCallback((node: HTMLDivElement | null) => {
    paneRef.current = node;
    if (node === null) paneReturn.current = null;
  }, []);
  useEffect(() => {
    const followFocus = () => {
      const focused = document.activeElement;
      rowFocus.current = rowAround(focused);
      rowFocusPlace.current =
        modeNow.current === "list" ? placeAmongRows(listScroller.current, rowFocus.current) : -1;
      phoneBarFocus.current = null;
      if (focused instanceof HTMLElement && regionRef.current?.contains(focused)) {
        const matchingControl = PHONE_ITEM_CONTROLS.find((selector) => focused.matches(selector));
        const bar = bulkBarRef.current;
        const selected = bar?.contains(focused) === true;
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
  const forgetPaneReturn = (event: FocusEvent<HTMLDivElement>) => {
    if (!event.currentTarget.contains(event.relatedTarget ?? document.activeElement)) {
      paneReturn.current = null;
      paneFocus.current = null;
    }
  };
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
  const shownQuestionClosed = (): boolean => {
    const id = paneSelection.paneId;
    if (id === undefined || byId.get(id)?.kind !== "ask") return false;
    const state = queryClient.getQueryData<AskRead>(askThreadQuery(id).queryKey)?.ask.state;
    return state !== undefined && state !== "open";
  };
  const armPaneKey = () => {
    const focused = document.activeElement;
    const pane = paneRef.current;
    if (focused !== null && pane?.contains(focused) === true) armHandOff(focused, pane);
  };
  const armPhoneBarKey = () => {
    const held = phoneBarFocus.current;
    const region = regionRef.current;
    if (held !== null && region !== null && held.element === document.activeElement) {
      armHandOff(held.element, region);
    }
  };
  const finishMove = (
    next: string,
    event: Event,
    onFocus?: (id: string) => void,
    deferPane = false
  ) => {
    const inPane = focusInPane();
    const inColumn = mode === "columns" && inPane;
    if (inPane) armPaneKey();
    else paneFocus.current = null;
    const from = mode === "columns" ? paneSelection.selectedRow() : null;
    const handle = dismissedWindow.current;
    const index = handle === null ? -1 : dismissedRowIndex(next);
    if (inColumn && handle?.focusTarget() !== undefined) {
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
    readerStep.current = { from: paneSelection.paneId, to: next };
    if (deferPane) paneSelection.selectByKey(next);
    else paneSelection.select(next);
    onFocus?.(next);
  };
  const move = (delta: 1 | -1, event: Event, onFocus?: (id: string) => void, deferPane = false) => {
    if (!keysOnShownRow) {
      step(delta, onFocus);
      return;
    }
    const next = paneSelection.neighbour(delta, paneSelection.selectedNow.current);
    if (next !== undefined) finishMove(next, event, onFocus, deferPane);
  };

  const moveInRange = (delta: 1 | -1, event: Event) => {
    const at = keysOnShownRow
      ? paneSelection.selectedNow.current
      : (dismissedWindow.current?.focusTarget() ?? focusedRow()?.dataset.inboxRow);
    move(delta, event, (id) => {
      if (id !== at && byId.has(id)) markRange(id, false);
    });
  };
  const acted = keysOnShownRow ? "selected" : "focused";
  const arrowsMove = keysOnShownRow ? focusInList : () => focusedRow() !== null;
  const arrowsWhen = keysOnShownRow ? "the focus is in the list" : "a row is focused";
  const handRow = (): InboxListRow | undefined => {
    const id = keysOnShownRow ? paneSelection.selectedNow.current : focusedRow()?.dataset.inboxRow;
    return id === undefined ? undefined : byId.get(id);
  };
  const markableRow = (): string | undefined => {
    const row = handRow();
    if (row === undefined) return undefined;
    return row.kind === "answered" && row.answered.thread === undefined ? undefined : rowId(row);
  };
  const dismissableRow = (): InboxDismissRow | undefined => {
    const row = handRow();
    return row === undefined ? undefined : dismissRow(row);
  };
  const paneIsBehind = () => paneSelection.paneId !== paneSelection.selectedNow.current;
  const preparePaneKey = useRef<(event: KeyboardEvent) => void>(() => {});
  useLayoutEffect(() => {
    preparePaneKey.current = (event) => {
      if (!paneIsBehind() || composing || event.defaultPrevented || event.isComposing) return;
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const target = event.target;
      if (!(target instanceof HTMLElement) || isEditableTarget(target)) return;
      if (event.key === "Enter") {
        if (
          target !== document.body &&
          target !== paneScroller() &&
          !target.matches(ROW_SELECTOR)
        ) {
          return;
        }
      } else if (
        !/^[1-9abdhlnoqrwy]$/.test(event.key) ||
        (target !== document.body &&
          target !== paneScroller() &&
          !listRef.current?.contains(target))
      ) {
        return;
      }
      if (target.closest('[aria-modal="true"]') !== null) return;
      const id = paneSelection.selectedNow.current;
      if (id !== undefined) flushSync(() => paneSelection.select(id));
    };
  });
  useEffect(() => {
    if (mode !== "columns") return;
    const prepare = (event: KeyboardEvent) => preparePaneKey.current(event);
    window.addEventListener("keydown", prepare, true);
    return () => window.removeEventListener("keydown", prepare, true);
  }, [mode]);
  const hand = () => (keysOnShownRow ? (paneIsBehind() ? null : paneRef.current) : focusedRow());
  const inHand = (selector: string) => hand()?.querySelector<HTMLElement>(selector) ?? null;
  const lostFocusStop = (): HTMLElement | null | undefined => {
    const stop = paneScroller();
    const lost = focusLost();
    if (stop === null && lost && mode === "columns" && presented.current.length > 0) {
      return undefined;
    }
    return lost ? stop : null;
  };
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
    noted.leave ??= {
      own: question !== undefined && ownSend.tookRow(question),
      taken: question !== undefined && readerTook(question),
    };
    const stop = lostFocusStop();
    if (stop === undefined) return;
    paneFocus.current = null;
    const ownLeave = noted.leave.own;
    const taken = noted.leave.taken || (question !== undefined && readerTook(question));
    if (stop === null) {
      focusEmptyList(listScroller.current, ownLeave || taken);
      return;
    }
    const step = readerStep.current;
    const stepped = step !== null && step.from === question && step.to === paneSelection.paneId;
    if (
      ownLeave ||
      (paneSelection.paneId !== question && (taken || stepped) && pressMadeIn(noted.pane))
    ) {
      stop.focus({ preventScroll: true });
    }
  });
  const rowGone = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    modeNow.current = mode;
    const noted = rowFocus.current;
    const id = noted?.dataset.inboxRow;
    const leaves =
      noted?.isConnected === false &&
      id !== undefined &&
      (rowGone.current === noted || ownSend.tookRow(id));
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
      focusEmptyList(list, leaves || (id !== undefined && readerTook(id)));
    }
    rowFocus.current = rowAround(document.activeElement);
    rowFocusPlace.current = mode === "list" ? placeAmongRows(list, rowFocus.current) : -1;
  });
  useLayoutEffect(() => {
    for (const id of assignsOutBefore.current) {
      if (takeLanded(id)) takenHere.current.add(id);
    }
    for (const id of handOnsOutBefore.current) {
      if (takeLanded(id)) takenHere.current.add(id);
    }
    const drawsRow = (id: string) => presented.current.some(({ row }) => rowId(row) === id);
    const listsRow = (id: string) => adoptedInbox === inbox.data && byId.has(id);
    for (const id of takenHere.current) {
      if (!drawsRow(id) || listsRow(id)) takenHere.current.delete(id);
    }
    const shownIssue =
      paneSelection.paneId === undefined ? undefined : issueOfRow(paneSelection.paneId);
    for (const issueKey of prioritizedHere.current) {
      const drawn =
        shownIssue === issueKey ||
        presented.current.some(({ row }) => rowIssueKey(row) === issueKey);
      const listed =
        adoptedInbox === inbox.data && shown.some((row) => rowIssueKey(row) === issueKey);
      if (!drawn || listed) prioritizedHere.current.delete(issueKey);
    }
    assignsOutBefore.current = assignsOut;
    handOnsOutBefore.current = handOnsOut;
    clarificationsOutBefore.current = clarificationsOut;
  });
  useEffect(
    () =>
      armAtRowMarks(
        (mark) => phoneBarFocus.current !== null && regionRef.current?.contains(mark) === true
      ),
    []
  );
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
    if (
      !bulkBarByReader() ||
      (!pressMadeIn(held.place) && (region === null || !pressMadeIn(region)))
    ) {
      phoneBarFocus.current = null;
      return;
    }
    const bar = bulkBarRef.current;
    const destination = bulkBarShown ? bar : paneRef.current?.querySelector(PHONE_READING_STRIP);
    const match =
      held.matchingControl === undefined
        ? null
        : destination?.querySelector<HTMLElement>(held.matchingControl);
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
  const answerHand = () => {
    if (!keysOnShownRow) return focusedRow();
    const id = paneSelection.selectedNow.current;
    if (id === undefined || paneIsBehind()) return null;
    return (
      paneRef.current?.querySelector<HTMLElement>(`[data-ask-card="${CSS.escape(id)}"]`) ?? null
    );
  };
  const inAnswerHand = (selector: string) =>
    answerHand()?.querySelector<HTMLElement>(selector) ?? null;
  const bulkPicker = () => bulkBarRef.current?.querySelector<HTMLElement>(BULK_PICKER_SELECTOR);
  const pickerOrigin = useRef<string | null>(null);
  useKeymapScope(keymapScope);
  const cardScope: KeymapScope = keymapScope === DIALOG_SCOPE ? keymapScope : "ask";
  useKeymapScope(cardScope === "ask" ? "ask" : null);
  const inHeldDialog = () => {
    const modal = closestMatching(document.activeElement, '[aria-modal="true"]');
    return modal !== null && rowAround(modal) !== null;
  };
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
  const backApplies = () =>
    mode !== "reading" &&
    (rowAround(document.activeElement) !== null ||
      (mode === "columns" && focusInPane() && paneWayBack() !== null));
  const listKeys = (bindings: readonly KeyBinding[]): KeyBinding[] =>
    composing
      ? []
      : keymapScope === DIALOG_SCOPE
        ? bindings.map((binding) => ({
            ...binding,
            when: () => !inHeldDialog() && binding.when?.() !== false,
          }))
        : [...bindings];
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
      run: () => inAnswerHand("[data-ask-answer]")?.focus(),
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
  useAskCardKeys(cardHand, cardLead, cardScope);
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
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next row",
      palette: false,
      run: (event) => move(1, event, undefined, mode === "columns" && !done),
      when: () => listRef.current?.querySelector(ROW_SELECTOR) != null,
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous row",
      palette: false,
      run: (event) => move(-1, event, undefined, mode === "columns" && !done),
      when: () => listRef.current?.querySelector(ROW_SELECTOR) != null,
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
      effect: "moves the reader",
      id: "open-row",
      keys: "Enter",
      label: "Open the focused row",
      run: (event) => openFocused(undefined, event),
      when: () => mode === "list" && focusedRow() !== null,
    },
    {
      effect: "moves the reader",
      id: "open-option",
      keys: ["1", "2", "3", "4", "5", "6", "7", "8", "9"],
      label: `Select option 1–9 of the ${acted} ask`,
      run: (event) => {
        if (focusedAskWithOptions() !== undefined) {
          openFocused({ index: Number(event.key) - 1, kind: "option" }, event);
        }
      },
      when: () => mode === "list" && focusedAskWithOptions() !== undefined,
    },
    {
      effect: "moves the reader",
      id: "open",
      keys: "o",
      label: "Open the row's issue, document or thread",
      run: () => {
        const owner = inHand("[data-inbox-owner]");
        const row = handRow();
        if (owner === null && row?.kind === "answered") {
          loadWholePage(row.answered.entries[0].ref);
          return;
        }
        if (mode === "list" && handRow()?.kind !== "ask" && owner instanceof HTMLAnchorElement) {
          loadWholePage(owner.href);
          return;
        }
        owner?.click();
      },
      when: () => inHand("[data-inbox-owner]") !== null || handRow()?.kind === "answered",
    },
    {
      get effect(): ShortcutEffect {
        return mode === "list" && inHand(COPY_REF_SELECTOR) === null
          ? "moves the reader"
          : "moves nothing";
      },
      id: "copy-ref",
      keys: "y",
      label: `Copy the ${acted} row's reference`,
      run: (event) => {
        if (mode === "list" && inHand(COPY_REF_SELECTOR) === null) {
          openFocused({ kind: "copy-ref" }, event);
          return;
        }
        const copy = inHand(COPY_REF_SELECTOR);
        if (copy !== null) reach(copy, (control) => control.click());
      },
      when: () =>
        inHand(COPY_REF_SELECTOR) !== null || (mode === "list" && handRow()?.kind === "ask"),
    },
    {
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
          row?.blur();
          rowFocus.current = null;
          rowFocusPlace.current = -1;
        } else {
          row?.focus();
        }
      },
      when: backApplies,
    },
    {
      effect: "moves the reader",
      id: "leave-reading",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list",
      palette: false,
      run: () => {
        if (outsideAskCard()) {
          paneSelection.close();
          return;
        }
        paneScroller()?.focus();
      },
      when: () =>
        mode === "reading" &&
        !(document.activeElement !== null && takesText(document.activeElement)) &&
        document.activeElement?.matches(BULK_PICKER_SELECTOR) !== true &&
        (outsideAskCard() || paneScroller() !== null),
    },
    {
      effect: "moves the reader",
      id: "read-pane",
      keys: "l",
      label: "Move the focus into the reading pane",
      run: () => {
        if (paneReturn.current === null) {
          paneReturn.current =
            focusedRow()?.dataset.inboxRow ?? paneSelection.selectedRow()?.dataset.inboxRow ?? null;
        }
        paneScroller()?.focus();
      },
      when: () => keysOnShownRow && paneScroller() !== null,
    },
    {
      effect: "moves nothing",
      id: "select",
      keys: "x",
      label: `Select or deselect the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow();
        if (id === undefined) return;
        armPhoneBarKey();
        onMark(id);
      },
      when: () => markableRow() !== undefined,
    },
    {
      effect: "moves nothing",
      id: "select-range",
      keys: "Shift+X",
      label: `Select or deselect the rows from the last one marked or unmarked without Shift to the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow();
        if (id === undefined) return;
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
      effect: "moves the reader",
      id: "dismiss",
      keys: "e",
      label: done ? `Move the ${acted} thread back to the Inbox` : `Dismiss the ${acted} thread`,
      run: (event) => {
        const named = dismissableRow();
        if (named === undefined) return;
        armPaneKey();
        dismissThread(named, event.target);
      },
      when: () => dismissableRow() !== undefined && (!keysOnShownRow || outsideAskCard()),
    },
    {
      effect: "moves nothing",
      id: "agree",
      keys: "a",
      label: `Agree with the ${acted} row's answer, or take the mark off`,
      run: () => doneControlInHand(DONE_AGREE_SELECTOR)?.click(),
      when: () => doneControlInHand(DONE_AGREE_SELECTOR) !== null && outsideAskCard(),
    },
    {
      effect: "moves the reader",
      id: "change-answer",
      keys: "r",
      label: `Change the ${acted} row's answer`,
      run: () => doneControlInHand(DONE_CHANGE_SELECTOR)?.click(),
      when: () => doneControlInHand(DONE_CHANGE_SELECTOR) !== null && outsideAskCard(),
    },
    {
      effect: "moves the reader",
      id: "snooze",
      keys: "h",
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
        const snooze = inHand(ROW_SNOOZE_SELECTOR);
        if (snooze !== null) reach(snooze, (control) => control.focus());
      },
      when: () =>
        (selectedAsks.length > 0 && outsideAskCard()) ||
        (mode === "list" && focusedAskToSnooze()) ||
        (inHand(ROW_SNOOZE_SELECTOR) !== null && (!keysOnShownRow || outsideAskCard())),
    },
    {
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
      effect: "moves the reader",
      id: "clear-selection",
      keys: "Escape",
      label: "Clear the selection",
      palette: false,
      run: clearSelection,
      when: () => !backApplies() && focusedRow() === null && bulkBarShown && !barOpen,
    },
    {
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

  const snoozedHere = useRef<Map<string, SnoozeName>>(new Map());
  const readsAnswered = useInboxReads();
  const readsDrawn = useRef(0);
  const leavingNow = (id: string): boolean =>
    dismissedHere(id) || snoozing.has(id) || bulkSnoozing.has(id) || snoozedHere.current.has(id);
  const barOpenRow = mode === "reading" ? paneSelection.id : undefined;
  const openRowTaken = useRef<string | undefined>(undefined);
  const listedRowIds = (): string[] =>
    done
      ? presented.current.map(({ row }) => rowId(row))
      : rows().map((row) => row.dataset.inboxRow ?? "");
  useLayoutEffect(() => {
    const open = barOpenRow;
    const named = open !== undefined && leavingNow(open);
    const drawn = new Set(rows().map((row) => row.dataset.inboxRow ?? ""));
    const listed = new Set(listedRowIds());
    forgetDismissed((id) => listed.has(id));
    for (const [id, review] of reviewedHere.current) {
      if (review === "landed" && !drawn.has(id)) reviewedHere.current.delete(id);
    }
    if (adoptedInbox === inbox.data) readsDrawn.current = readsAnswered;
    const reads = readsDrawn.current;
    const names = snoozedHere.current;
    for (const id of bulkSnoozing) names.set(id, { back: false, from: "bar", reads });
    for (const id of snoozing) {
      names.set(id, { back: snoozeWrites.of(id).pendingUntil === null, from: "row", reads });
    }
    for (const [id, name] of names) {
      if (snoozing.has(id) || bulkSnoozing.has(id)) continue;
      if (snoozeNameRefused(id, name) || reads > name.reads) names.delete(id);
    }
    const taken =
      open !== undefined &&
      !drawn.has(open) &&
      (openRowTaken.current === open || (named && !leavingNow(open)));
    openRowTaken.current = taken ? open : undefined;
  });
  const barReadingView = (id: string): HTMLElement | null => {
    const view = paneRef.current;
    return id === barOpenRow && view?.dataset.inboxReadingRow === id ? view : null;
  };
  const barStop = (): HTMLElement | null =>
    barOpenRow === undefined ? listScroller.current : paneScroller();
  const drawDismissedRow = (id: string, onLand?: (mark: HTMLElement) => void): (() => void) =>
    drawUndrawnRow(id, (row) => {
      const mark = row.querySelector<HTMLElement>(MARK_SELECTOR);
      if (mark !== null && landMarkedControl(mark, bulkBarRef.current)) onLand?.(mark);
    });
  useLayoutEffect(paneSelection.settleBarSnooze);
  const barAction = useRef<"dismiss" | "snooze" | null>(null);
  const landAtPlace = useLastMarkedPlace({
    bar: () => bulkBarRef.current,
    control: (id) =>
      barOpenRow === undefined
        ? (listedRow(id)?.querySelector<HTMLElement>(MARK_SELECTOR) ?? null)
        : null,
    drawRow: barOpenRow === undefined && done ? drawDismissedRow : undefined,
    lastMarked,
    leaving: (id) => leavingNow(id) || id === openRowTaken.current,
    list: barStop,
    order: () => (barOpenRow === undefined ? listedRowIds() : [barOpenRow]),
    pressRefused: barAction.current === "dismiss" && dismissWrite.refusal !== undefined,
    row: barOpenRow === undefined ? undefined : barReadingView,
    shown: bulkBarShown,
    takeHandOff: paneSelection.takeHandOff,
  });

  const bulkSnoozeHeld = useHeldThroughAnswer(bulkSnoozing.size !== 0);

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

  const handId = anchor === null || anchor.row.closest("[hidden]") !== null ? undefined : anchor.id;
  const typed = words.join(" ");
  const heldBefore = heldUnder.current;
  const heldUnderWords =
    heldBefore !== undefined && heldBefore.id === handId && heldBefore.words === typed;
  const ownRemoval =
    handId !== undefined &&
    !byId.has(handId) &&
    typeof writtenHere.current.get(handId) === "number";
  const listQuery = buildInboxPath({
    agent: filter.agent,
    answeredBy: filter.answeredBy,
    assignees: filter.assignees,
    filters: filter.filters,
    section: filter.section,
    show: filter.show,
  });
  const sameQuery = presentedBands.current.query === listQuery;
  const seen =
    handId === undefined ||
    ownSend.leaving(handId) ||
    leavingNow(handId) ||
    reviewedHere.current.get(handId) === "landed" ||
    ownRemoval ||
    !(sameQuery || byId.has(handId))
      ? undefined
      : presented.current.find(
          (placed) =>
            rowId(placed.row) === handId &&
            (heldUnderWords || matchesInboxSearch(placed.row, words))
        );
  const layout = done ? "done" : groupBy;
  const sameLayout = presentedBands.current.layout === layout;
  const held: PlacedRow[] = [];
  const keptBands = new Set<string>();
  const replying = new Set<string>();
  let handHeld: PlacedRow | undefined;
  let cardsLeft: Set<string> | undefined;
  for (const placed of presented.current) {
    const id = rowId(placed.row);
    const listed = byId.get(id);
    const inHand =
      (seen !== undefined &&
        rowId(seen.row) === id &&
        (listed !== undefined ||
          (!takeLanded(id) &&
            askMovedTo(byId.values(), changedAskOf(placed.row), id) === undefined))) ||
      (paneSelection.paneId === id && focusInPane() && ownSend.hasNewerPress(id));
    const out = sameLayout && (snoozing.has(id) || bulkSnoozing.has(id));
    const written =
      placed.row.kind === "ask"
        ? askWriteOut(id)
        : placed.row.kind === "thread" &&
          placed.row.thread.kind === "ask" &&
          repliesOut.has(placed.row.thread.thread_id) &&
          !ownSend.leaving(id);
    if (written && placed.row.kind !== "ask") replying.add(id);
    if (!inHand && !out && !written) continue;
    const kept = heldRow(
      placed,
      listed,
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
    if (sameLayout) {
      keptBands.add(kept.group);
    }
    if (inHand) handHeld = kept;
    if (mode === "cards" && inHand && !written && listed === undefined && !inInbox(id)) {
      cardsLeft ??= new Set();
      cardsLeft.add(id);
    }
  }
  heldUnder.current =
    handHeld === undefined ? undefined : { id: rowId(handHeld.row), words: typed };

  const agentAuthor = agent === undefined ? undefined : fromAgent[0]?.author;
  const agentSubject =
    agent === undefined
      ? undefined
      : agentAuthor === undefined
        ? { sessionId: agent, storedTitle: undefined }
        : { actor: agentAuthor };
  const agentTitle = agentSubject === undefined ? undefined : agentText.part(agentSubject);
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
  const chooseAnsweredBy = (next: readonly string[]) => {
    const chosen = INBOX_ANSWERED_BY.filter((word) => next.includes(word));
    changeFilter({ ...filter, answeredBy: chosen.length === 0 ? undefined : chosen });
  };

  const renderFilterControls = (): ReactNode => {
    const matchesOtherFields = (row: InboxListRow, field: InboxFilterPanel): boolean =>
      INBOX_FILTER_FIELDS.every(
        (other) => other === field || inFieldFilter(row, other, filters[other], viewer)
      ) &&
      (field === "assignee" || inAssigneeFilter(row, selection, viewer)) &&
      (field === "answered-by" || inAnsweredByFilter(row, answeredByChosen));
    const answeredByCounts = new Map<string, number>();
    for (const row of done ? candidates : []) {
      if (row.kind !== "answered" || !matchesOtherFields(row, "answered-by")) continue;
      const by = answeredByOf(row.answered);
      if (by !== undefined) answeredByCounts.set(by, (answeredByCounts.get(by) ?? 0) + 1);
    }
    const reservedLogins: readonly string[] = [UNASSIGNED_FILTER_VALUE, EVERYONE_FILTER_VALUE];
    const listedPeople = [
      UNASSIGNED_FILTER_VALUE,
      ...(people.data ?? [])
        .map((person) => person.login)
        .filter((login) => !reservedLogins.includes(login)),
    ];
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
    const threadsCounted = threads.answered && threads.dismissedError === undefined;
    const answersCounted = threads.answered && threads.answersError === undefined;
    const allCounted = threadsCounted && answersCounted;
    return (
      <>
        {INBOX_FILTER_FIELDS.map((field) => {
          const chosen = filters[field] ?? [];
          const counts = filterCounts(
            candidates,
            field,
            (row) => matchesOtherFields(row, field),
            viewer
          );
          return (
            <MultiSelect
              {...filterPanel(field)}
              emptyMessage={`No matching ${DIMENSION_LABELS[field].toLowerCase()}.`}
              key={field}
              label={DIMENSION_LABELS[field]}
              onChange={(next) => chooseField(field, next)}
              optionDetail={(value) => (allCounted ? `${counts.get(value) ?? 0}` : undefined)}
              optionDetailLabel={(value) =>
                allCounted ? `${counts.get(value) ?? 0} rows` : undefined
              }
              optionLabel={(value) => dimensionValueLabel(field, value)}
              options={fieldOptions(field, candidates, viewer, chosen)}
              searchLabel={`Search ${DIMENSION_LABELS[field].toLowerCase()}`}
              selected={chosen}
              triggerAriaLabel={`Filter by ${DIMENSION_LABELS[field].toLowerCase()}`}
            />
          );
        })}
        {}
        <MultiSelect
          emptyMessage={people.isPending ? "Loading people…" : "No matching person."}
          error={people.isError ? "Could not load the people list." : null}
          label="Assignee"
          onChange={chooseAssignees}
          onOpenChange={(open) => {
            if (open) setPeopleWanted(true);
            filterPanel("assignee").onOpenChange(open);
          }}
          open={filterPanel("assignee").open}
          optionDetail={(value) => {
            const you = value === viewer;
            if (!allCounted) return you ? "you" : undefined;
            return `${you ? "you · " : ""}${assigneeCounts.get(value) ?? 0}`;
          }}
          optionDetailLabel={(value) => {
            if (!allCounted) return undefined;
            return `${value === viewer ? "you, " : ""}${assigneeCounts.get(value) ?? 0} rows`;
          }}
          optionLabel={(value) => (value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value)}
          options={assigneeOptions}
          searchLabel="Search people"
          selected={selection}
          triggerAriaLabel="Filter by assignee"
        >
          {assigneeTriggerText(selection, viewer)}
        </MultiSelect>
        {}
        {done ? (
          <MultiSelect
            {...filterPanel("answered-by")}
            emptyMessage="No matching choice."
            label={DONE_WORDS.answeredBy.label}
            onChange={(next) => chooseAnsweredBy(next)}
            optionDetail={(value) =>
              answersCounted ? `${answeredByCounts.get(value) ?? 0}` : undefined
            }
            optionDetailLabel={(value) =>
              answersCounted ? `${answeredByCounts.get(value) ?? 0} rows` : undefined
            }
            optionLabel={(value) =>
              value === "agent" ? DONE_WORDS.answeredBy.agent : DONE_WORDS.answeredBy.you
            }
            options={[...INBOX_ANSWERED_BY]}
            searchLabel="Search choices"
            selected={answeredByChosen}
            triggerAriaLabel={`Filter by ${DONE_WORDS.answeredBy.label.toLowerCase()}`}
          />
        ) : null}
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
  for (const value of answeredByChosen) {
    tokens.push({
      key: `answered-by:${value}`,
      label: `${DONE_WORDS.answeredBy.label}: ${DONE_WORDS.answeredBy.chip[value]}`,
      remove: () => chooseAnsweredBy(answeredByChosen.filter((current) => current !== value)),
    });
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
  const chips: readonly FilterChip[] = agentChip === undefined ? tokens : [agentChip, ...tokens];
  const clearFilters =
    chips.length === 0
      ? undefined
      : () =>
          changeFilter({
            ...filter,
            agent: undefined,
            answeredBy: undefined,
            assignees: undefined,
            filters: undefined,
          });

  const waiting = needsYou(adoptedInbox ?? [], credentials.requests, viewer);
  const waitingCounted = credentials.status === "listed" && waiting.count > 0;
  const blockedOnYou = filter.section === "needs-you";
  const inboxSwitch: SegmentedControlProps | undefined =
    agent !== undefined || done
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

  const actions: readonly BarActionProps[] = markAll.offered
    ? [{ icon: MARK_ALL_GLYPH, label: "Mark all read", more: true, onPress: markAll.markAll }]
    : [];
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

  const displayMenu: DisplayMenuProps = {
    label: "View",
    onOpenChange: setViewOpen,
    open: viewOpen,
    sections: [
      {
        id: "sort",
        label: "Sort by",
        onChange: (next) => {
          const picked = pick(INBOX_SORTS, next);
          if (picked !== undefined) changeFilter({ ...filter, sort: picked });
        },
        options: menuOptions(INBOX_SORTS, SORT_LABELS),
        value: sort,
      },
      {
        id: "group",
        label: "Group by",
        onChange: (next) => {
          const picked = pick(INBOX_GROUP_BYS, next);
          if (picked !== undefined) changeFilter({ ...filter, group: picked });
        },
        options: menuOptions(INBOX_GROUP_BYS, GROUP_LABELS),
        value: groupBy,
      },
      {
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

  const dismissLabel = done ? "Move to Inbox" : "Dismiss";
  const selectedCount = selectedAsks.length + selectedThreads.length;
  let barState: string | undefined;
  if (!bulkBarShown) barState = undefined;
  else if (bulkSnoozing.size !== 0) barState = `Snoozing ${bulkSnoozing.size}…`;
  else if (allRows) barState = "Every row selected";
  else barState = `${selectedCount} selected`;
  const spokenCount = bulkBarShown ? selectedCount : 0;
  const selectionStatus = (
    <p className="sr-only" data-inbox-selection-count="" role="status">
      {spokenCount === 0 ? null : `${spokenCount} ${spokenCount === 1 ? "row" : "rows"} selected`}
    </p>
  );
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
      returnFocus={() =>
        landAtPlace.land(paneSelection.takeHandOff()) ? null : focusListStop(barStop())
      }
      roomProperty={INBOX_SELECTION_BAR_TOP_PROPERTY}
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

  const listControls = (
    <ControlRow
      actions={actions}
      chips={chips}
      clear={phonePage ? undefined : clearFilters}
      display={displayMenu}
      main={{ icon: NEW_MESSAGE_GLYPH, label: "New message", onPress: onCompose }}
      narrowDisplayInMore
      phone={
        phonePage
          ? {
              bar: ({ main, options, search }) => (
                <PhoneInboxBar
                  done={done}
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
                />
              ),
              label: "Inbox options",
              lead: <DoneControl done={done} onPress={toggleDone} />,
            }
          : undefined
      }
      search={
        phonePage
          ? {
              className: "w-full",
              label: "Search asks",
              onChange: typeQuery,
              placeholder: "Search",
              ref: searchRef,
              value: filter.q ?? "",
            }
          : undefined
      }
      switch={inboxSwitch}
      trigger={{
        actionName: "Inbox filter",
        children: renderFilterControls,
        count: chips.length,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
  const aboveList = (credentialElementTiming: string | undefined) => (
    <div className={phonePage ? undefined : "space-y-4"}>
      <div hidden={phonePage && bulkBarShown}>{listControls}</div>
      {markAllFailure}
      <CredentialRequestsSection
        credentials={credentials}
        elementTiming={credentialElementTiming}
      />
    </div>
  );
  const notices = (rowsLeft: boolean) => (
    <>
      {dismissWrite.refusal === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-inbox-dismiss-refused="" role="alert">
          {dismissWrite.refusal}
        </p>
      )}
      {threads.answersError === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-done-answers-failed="" role="alert">
          {DONE_WORDS.answersFailed} {threads.answersError.message}
        </p>
      )}
      {threads.dismissedError === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-done-dismissed-failed="" role="alert">
          {DONE_WORDS.dismissedFailed} {threads.dismissedError.message}
        </p>
      )}
      {}
      {threads.marks.error === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-done-marks-failed="" role="alert">
          {DONE_WORDS.marksFailed} {threads.marks.error.message}
        </p>
      )}
      {dismissWrite.kept === undefined ? null : (
        <KeptNoteNotice data-inbox-dismiss-kept="" kept={dismissWrite.kept} />
      )}
      {}
      <p
        className={`text-sm empty:sr-only ${textMutedOnCanvas}`}
        data-inbox-row-left=""
        role="status"
      >
        {rowLeft || rowsLeft ? ROW_LEFT_WORDS[show] : null}
      </p>
    </>
  );

  const page = (
    listColumn: ReactNode,
    subject: InboxListRow | undefined,
    credentialElementTiming?: string
  ): ReactNode => {
    const readingView = mode === "reading" && subject !== undefined;
    const showPaneDivider = subject !== undefined || presented.current.length !== 0;
    const subjectLeft =
      subject !== undefined &&
      !inInbox(rowId(subject)) &&
      ((paneSelection.keptForWriting() && !(subject.kind === "ask" && ownSend.held(subject))) ||
        ownSend.replyOut(rowId(subject)));
    const left: ReadonlySet<string> = subjectLeft
      ? new Set([...(cardsLeft ?? NO_ROWS_LEFT), rowId(subject)])
      : (cardsLeft ?? NO_ROWS_LEFT);
    const askStillListed =
      subject?.kind === "answered" &&
      threads.rows.some(
        (row) => row.kind === "answered" && row.answered.id === subject.answered.id
      );
    const someLeft = cardsLeft !== undefined || (subjectLeft && !askStillListed);
    const readingPane =
      subject === undefined ? null : (
        <HeadReviewsContext value={headReviews}>
          <ReadingPane
            onAnswered={answerDrawnRow}
            openTiming={
              openTiming.current?.id === rowId(subject) ? openTiming.current.timing : undefined
            }
            row={subject}
            viewer={viewer}
          />
        </HeadReviewsContext>
      );
    const content = (
      <RowDismissContext value={rowDismiss}>
        <RowsLeftContext value={left}>
          {}
          <DoneViewContext value={doneView}>
            <BulkSnoozingContext value={bulkSnoozing}>
              {selectionStatus}
              <section
                {...pressHandlers}
                aria-label="Inbox"
                className={`focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${
                  mode === "columns" || readingView
                    ? `flex min-h-0 flex-1 flex-col ${phonePage && bulkBarShown ? "" : "gap-4"}`
                    : phonePage
                      ? ""
                      : "space-y-4"
                }`}
                onFocus={noteFocus}
                ref={regionRef}
              >
                {}
                <div className="contents">{selectionBar}</div>
                <div hidden={readingView}>{aboveList(credentialElementTiming)}</div>
                {}
                {notices(someLeft)}
                {mode === "columns" ? (
                  <div
                    className="grid min-h-0 flex-1"
                    ref={columnsRef}
                    style={{
                      gridTemplateColumns: showPaneDivider
                        ? `minmax(0, ${1 - paneWidth}fr) auto minmax(0, ${paneWidth}fr)`
                        : "minmax(0, 1fr)",
                      gridTemplateRows: "minmax(0, 1fr)",
                    }}
                  >
                    {listColumn}
                    {showPaneDivider ? (
                      <PaneDivider
                        columns={columnsRef}
                        onWidthChange={setPaneWidth}
                        width={paneWidth}
                      />
                    ) : null}
                    {subject === undefined ? null : (
                      // biome-ignore lint/a11y/noStaticElementInteractions: only reads where the focus has gone.
                      <div className="min-h-0 min-w-0" onBlur={forgetPaneReturn} ref={holdPane}>
                        {readingPane}
                      </div>
                    )}
                  </div>
                ) : (
                  <>
                    <div hidden={readingView}>{listColumn}</div>
                    {readingView ? (
                      phonePage ? (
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
                      ) : (
                        <ReadingView onBack={paneSelection.close} row={subject} viewRef={holdPane}>
                          {readingPane}
                        </ReadingView>
                      )
                    ) : null}
                  </>
                )}
              </section>
            </BulkSnoozingContext>
          </DoneViewContext>
        </RowsLeftContext>
      </RowDismissContext>
    );
    return (
      <InboxOwnSendContext value={ownSend.contextFor(subject)}>
        <InboxItemFocusContext value={true}>{content}</InboxItemFocusContext>
      </InboxOwnSendContext>
    );
  };

  const doneShowMore =
    threads.showMore === undefined ? null : (
      <button
        className={`min-h-11 rounded-lg border px-3 py-1.5 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${borderDefault} ${linkText} ${linkHoverText}`}
        data-inbox-show-more="done"
        {...heldPress(threads.showingMore, threads.showMore)}
        type="button"
      >
        {threads.showingMore ? "Loading…" : "Show more"}
      </button>
    );

  if (shown.length === 0 && held.length === 0) {
    const emptyMessage = emptyStateMessage({
      agent,
      agentTitle,
      answeredBy: answeredByChosen,
      credentials,
      more: threads.showMore !== undefined,
      selection,
      show,
      viewer,
      words,
    });
    presented.current = [];
    presentedBands.current = { headings: [], layout, query: listQuery };
    const empty = (
      <section
        aria-label="Inbox list"
        className={`focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing}`}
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
        {doneShowMore}
      </section>
    );
    const emptySubject = paneSelection.showing([]);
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
  const sectionDrawn = (row: InboxListRow): InboxSection =>
    heldById.get(rowId(row))?.section ?? sectionOf(row, place) ?? "human";
  presented.current = drawn.flatMap(({ band, rows: visible }) =>
    visible.map((row) => ({ group: band.key, row, section: sectionDrawn(row) }))
  );
  presentedBands.current = {
    headings: drawn.map(({ band }) => ({ key: band.key, label: band.label })),
    layout,
    query: listQuery,
  };
  const listedRows: PlacedRow[] = drawn.flatMap(({ band }) =>
    band.rows.map((row) => ({ group: band.key, row, section: sectionDrawn(row) }))
  );
  const ordinals = askOrdinals(
    presented.current.flatMap(({ row }) => (row.kind === "ask" ? [row.ask] : []))
  );
  const selectedRow = paneSelection.showing(listedRows);

  const renderRow = (bandKey: string, row: InboxListRow): ReactNode => {
    const id = rowId(row);
    const section = sectionDrawn(row);
    const onRelease = handHeld !== undefined && rowId(handHeld.row) === id ? release : undefined;
    const shared = {
      group: bandKey,
      marked: marked.has(id),
      onMark: markRow,
      onRelease,
      ordinal: row.kind === "ask" ? ordinals.get(row.ask.id) : undefined,
      row,
      section,
    };
    if (mode !== "cards") {
      const { ordinal, ...short } = shared;
      return (
        <InboxShortRow
          {...short}
          age={row.kind === "ask" ? formatAskAge(rowLastActivityAt(row), place) : undefined}
          key={id}
          onMark={markShortRow}
          onSelect={openShortRow}
          ordinalIndex={ordinal?.index}
          ordinalTotal={ordinal?.total}
          phone={phonePage}
          selected={id === paneSelection.id}
          titleOpensRow={mode !== "columns"}
          viewer={viewer}
        />
      );
    }
    if (row.kind === "ask") {
      return (
        <InboxCardRow
          {...shared}
          ask={row.ask}
          key={id}
          onAnswered={recordAnswered}
          threadUpdatedAt={inbox.dataUpdatedAt}
          viewer={viewer}
        />
      );
    }
    if (row.kind === "answered") {
      return <AnsweredCardRow {...shared} answered={row.answered} key={id} />;
    }
    return <ThreadCardRow {...shared} key={id} thread={row.thread} />;
  };

  const unfolded = unfolding.current;
  const list = (
    <section
      aria-label="Inbox list"
      className={`focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${
        mode === "columns"
          ? "-ml-5 min-w-0 flex-1 overflow-y-auto pr-1 pb-[var(--inbox-selection-bar-top,0px)] pl-5"
          : phonePage
            ? ""
            : "pb-[var(--inbox-selection-bar-top,0px)]"
      }`}
      {...{ [LIST_ATTRIBUTE]: "" }}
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
        {}
        {threads.refused ? <ThreadsRefused /> : null}
        {done ? (
          <DismissedWindow
            box={mode === "columns" ? listScroller : scroller}
            handle={dismissedWindow}
            hidden={mode === "reading" && selectedRow !== undefined}
            nextCursor={threads.nextCursor}
            onNearEnd={threads.showMore}
            renderRow={(row) => renderRow(ALL_GROUP_KEY, row)}
            rowHeight={mode === "cards" ? DISMISSED_CARD_ROW_PX : DISMISSED_SHORT_ROW_PX}
            rows={drawn[0]?.rows ?? []}
          />
        ) : (
          <ul className="space-y-3">
            {drawn.flatMap(({ band, rows: visible }, index) =>
              groupItems({
                folded: folded.has(band.key),
                group:
                  phonePage && index === 0 && !folded.has(band.key)
                    ? { ...band, label: undefined }
                    : band,
                held: folded.has(band.key) ? 0 : band.rows.length - visible.length,
                onShowMore: showMore,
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
                renderRow: (row) => renderRow(band.key, row),
                rows: visible,
              })
            )}
          </ul>
        )}
        {doneShowMore}
      </ViewportAnchor>
    </section>
  );

  return (
    <>
      {headerLineOf(mode === "reading" && selectedRow !== undefined)}
      {page(list, selectedRow)}
    </>
  );
}
