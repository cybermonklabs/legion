import type { MyReplyRow } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  memo,
  type ReactNode,
  type RefCallback,
  use,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { Link, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { api } from "../../api/client";
import { useCachedReads } from "../../api/page-error";
import { issueQuery, userStateQuery, whoAmIQuery } from "../../api/queries";
import { useWithdrawnItems } from "../../api/withdrawn-items";
import { JumpToLatest } from "../../components/JumpToLatest";
import { PanelShown } from "../../components/KeptPanel";
import { LoadingLine } from "../../components/LoadingLine";
import {
  compactInboxRowAge,
  HostedRowContext,
  InboxRowShell,
} from "../../components/list/InboxRowFrame";
import { PaintMark } from "../../components/list/paint-mark";
import {
  type ListAddress,
  ListPane,
  type ListPaneState,
  type RowFacts,
} from "../../components/list-pane/ListPane";
import type { ReadingItem } from "../../components/list-pane/PhoneReadingView";
import { openInLayout, pickEntry } from "../../components/list-pane/pane-selection";
import { useErrorControl } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { ShowMoreLabel } from "../../components/ShowMore";
import { SHOW_MORE_WORDS } from "../../components/show-more-words";
import { isEditableTarget, type KeyBinding } from "../../hooks/keymap";
import { type ButtonRead, useReadButton } from "../../hooks/read-button";
import { useFloatEdges } from "../../hooks/useColumnEdges";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { footPassNow, useFootInset } from "../../hooks/useFootInset";
import { FIRST_CARDS, type NearCards, useCardNear, useNearCards } from "../../lib/near-cards";
import { readsThePage } from "../../lib/page-main";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import { AskShortRow } from "../inbox/AskShortRow";
import { outsideAskCard } from "../inbox/ask-card";
import { InAskRowContext } from "../inbox/ask-writes";
import { useBackToTheRow } from "../inbox/back-to-the-row";
import { type InboxEntryState, inboxEntryState } from "../inbox/entry-state";
import { ALL_GROUP_KEY } from "../inbox/grouping";
import { HeadActsContext } from "../inbox/head-acts";
import {
  InboxAskWrites,
  useAskWritesOut,
  useListSendHold,
  useOpenAskClosed,
} from "../inbox/InboxAskWrites";
import { inboxRowFacts } from "../inbox/inbox-list-pane";
import { type InboxListRow, rowDocumentAddress, rowId, rowLastActivityAt } from "../inbox/list-row";
import { ROW_SNOOZE_SELECTOR } from "../inbox/SnoozeControl";
import { type InboxSection, sectionOf } from "../inbox/sections";
import { isSnoozed } from "../inbox/snooze";
import { ThreadPane } from "../inbox/ThreadPane";
import { ThreadShortRow } from "../inbox/ThreadShortRow";
import { conversationItemId, stateForIssue } from "../issue/pins";
import { buildIssuePath, THREADS_TAB } from "../refs/page-routes";
import type { DwellRef } from "../shell/useDwell";
import { useIssueReadMark } from "../threads/use-issue-read-mark";
import { ListedAskContext } from "../writes/read-hold";
import { SAME_SPOT_PX, SAME_TOUCH_PX, SECOND_PRESS_MS } from "../writes/second-press";
import { HandoffPane } from "./HandoffPane";
import { HandoffShortRow } from "./HandoffShortRow";
import { handoffRowId, handoffTitle, type ThreadsRow, threadsRowId } from "./handoff-rows";
import { useHeldThread } from "./held-thread";
import type { IssueOfThreads, IssuePriorities } from "./issue-thread-rows";
import { NewThreadPane, usePin, useThreadActions } from "./ThreadActions";
import { ThreadsControls } from "./ThreadsControls";
import { threadsItemQuery } from "./threads-item-query";
import { shownThreads, type ThreadsView, threadsSearch, threadsViewOf } from "./threads-view";
import {
  entryRecord,
  type IssueThreadOpening,
  isHandoffEntry,
  issueThreadLists,
  openingHashes,
  rowOfRefusedList,
  useIssueThread,
  useIssueThreads,
} from "./useIssueThreads";

const LIST_SCROLLER = "[data-issue-threads-scroller]";

const LIST = "[data-issue-threads-list]";

const AWAY_PX = 48;

function listOf(box: HTMLElement): HTMLElement | null {
  return box.querySelector<HTMLElement>(`${LIST} > ul`) ?? box.querySelector<HTMLElement>(LIST);
}

function drawnRows(box: HTMLElement | null): HTMLElement[] {
  return [...(box?.querySelectorAll<HTMLElement>(`${LIST} [data-inbox-row]`) ?? [])];
}

function focusFell(): boolean {
  const active = document.activeElement;
  return active === null || active === document.body || !active.isConnected;
}

function useAwayFromTop(box: HTMLElement | null): readonly [boolean, (away: boolean) => void] {
  const [away, setAway] = useState(false);
  useEffect(() => {
    if (box === null) return;
    const scrolled = (event: Event) => {
      if (!(event.target instanceof HTMLElement) || !event.target.matches(LIST_SCROLLER)) return;
      setAway(event.target.scrollTop > AWAY_PX);
    };
    box.addEventListener("scroll", scrolled, { capture: true, passive: true });
    return () => box.removeEventListener("scroll", scrolled, { capture: true });
  }, [box]);
  return [away, setAway];
}

function useUnreadFrom(issueKey: string): string | undefined {
  const lastReadSeq = stateForIssue(useQuery(userStateQuery()).data, issueKey).last_read_seq;
  return useQuery({
    queryFn: () => api.getIssueEvents(issueKey, { after: lastReadSeq, limit: 1 }),
    queryKey: ["events", issueKey, "unread-boundary", lastReadSeq],
  }).data?.[0]?.created_at;
}

function useRowInFocus(box: HTMLElement | null): string | undefined {
  const [inFocus, setInFocus] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (box === null) return;
    const note = (event: FocusEvent) => {
      const target =
        event.target instanceof Element && box.contains(event.target) ? event.target : null;
      setInFocus(target?.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow);
    };
    document.addEventListener("focusin", note);
    return () => document.removeEventListener("focusin", note);
  }, [box]);
  return inFocus;
}

const PRESSES = ["pointerdown", "pointerup", "pointercancel", "mousedown", "click"] as const;

function useOneBackPress(box: HTMLElement | null, reading: boolean): void {
  const stop = useRef(() => {});
  useEffect(() => () => stop.current(), []);
  useEffect(() => {
    if (reading) stop.current();
    if (box === null) return;
    const pressed = (first: MouseEvent) => {
      if (first.detail === 0 || !(first.target instanceof Element)) return;
      if (first.target.closest("[data-inbox-back]") === null) return;
      const atTheSpot = (event: PointerEvent) =>
        Math.hypot(event.clientX - first.clientX, event.clientY - first.clientY) <=
        (event.pointerType === "touch" ? SAME_TOUCH_PX : SAME_SPOT_PX);
      let held: PointerEvent | undefined;
      const drop = (event: MouseEvent) => {
        if (event instanceof PointerEvent && event.type === "pointerdown") {
          const soon = event.timeStamp - first.timeStamp < SECOND_PRESS_MS;
          held = soon && event.button === 0 && atTheSpot(event) ? event : undefined;
        }
        if (
          held === undefined ||
          event.type === "pointercancel" ||
          event.timeStamp - held.timeStamp >= SECOND_PRESS_MS
        ) {
          return stop.current();
        }
        if (event instanceof PointerEvent && event.type === "pointerup") {
          if (event.pointerId === held.pointerId && !atTheSpot(event)) held = undefined;
          return;
        }
        if (event.type === "click" && event.detail === 0) return;
        event.preventDefault();
        event.stopPropagation();
        if (event.type === "click") stop.current();
      };
      stop.current();
      stop.current = () => {
        for (const kind of PRESSES) window.removeEventListener(kind, drop, true);
      };
      for (const kind of PRESSES) window.addEventListener(kind, drop, true);
    };
    box.addEventListener("click", pressed);
    return () => box.removeEventListener("click", pressed);
  }, [box, reading]);
}

function PaneNote({
  hashes,
  looped,
  opened,
}: {
  readonly hashes: readonly string[];
  readonly looped: boolean;
  readonly opened: IssueThreadOpening | undefined;
}): ReactNode {
  const lost = useErrorControl(useCachedReads(hashes));
  const unread = opened?.kind === "failed" || opened?.kind === "missing";
  const note = (body: ReactNode, failed = false) => (
    <p
      className={`text-sm ${failed ? dangerText : textMutedOnCanvas}`}
      data-issue-threads-pane-note=""
      ref={unread ? lost : undefined}
    >
      {body}
    </p>
  );
  if (looped || opened?.kind === "failed") return note("Could not load this thread.", true);
  if (opened?.kind === "missing") return note("That thread is not on this issue.");
  if (opened?.kind === "elsewhere") {
    return note(
      <>
        That thread is not on this issue. It is on{" "}
        <Link
          className={`${linkText} ${linkHoverText}`}
          to={`${buildIssuePath({ key: opened.issueKey, kind: "threads", record: opened.thread })}?${THREADS_TAB.name}=${THREADS_TAB.value}`}
        >
          {opened.issueKey}
        </Link>
        .
      </>
    );
  }
  return note("Opening the thread…");
}

const ROW_RELEASE = "400% 0px";

const REVEAL_ABOVE = 2;

const ROW_GUESS = 56;

const HELD = "data-inbox-row-held";

function onScreen(list: HTMLElement | null, box: DOMRect): boolean {
  const scroller = list?.closest(LIST_SCROLLER)?.getBoundingClientRect();
  return scroller !== undefined && box.bottom > scroller.top && box.top < scroller.bottom;
}

const HeldHeightOf = createContext<(id: string) => number>(() => ROW_GUESS);

function heldHeight(heights: ReadonlyMap<string, number>, id: string): number {
  const known = heights.get(id);
  if (known !== undefined) return known;
  if (heights.size === 0) return ROW_GUESS;
  let sum = 0;
  for (const height of heights.values()) sum += height;
  return sum / heights.size;
}

function firstBelow(rows: HTMLCollection, top: number): number {
  let low = 0;
  let high = rows.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if ((rows[middle]?.getBoundingClientRect().bottom ?? 0) <= top) low = middle + 1;
    else high = middle;
  }
  return low;
}

function heldNear(list: HTMLElement, screen: DOMRect): string[] {
  const rows = list.children;
  const shown: string[] = [];
  for (
    let index = firstBelow(rows, screen.top - REVEAL_ABOVE * screen.height);
    index < rows.length;
    index += 1
  ) {
    const row = rows[index];
    if (row === undefined || row.getBoundingClientRect().top >= screen.bottom) break;
    const id = row.getAttribute("data-inbox-row");
    if (id !== null && row.hasAttribute(HELD)) shown.push(id);
  }
  return shown;
}

function heldText(row: ThreadsRow): string {
  if (row.kind === "handoff") return handoffTitle(row.handoff);
  if (row.kind === "ask") return row.ask.question;
  return row.kind === "thread" ? row.thread.subject : "";
}

function drawnRow(list: HTMLElement | null, id: string): Element | null | undefined {
  return list?.querySelector(`[data-inbox-row="${CSS.escape(id)}"]`);
}

const ThreadsListRow = memo(function ThreadsListRow({
  age,
  always,
  cards,
  first,
  heights,
  issueKey,
  list,
  onSelect,
  phone,
  row,
  section,
  selected,
  unread,
  viewer,
  watch,
}: {
  readonly age: string | undefined;
  readonly always: boolean;
  readonly cards: NearCards;
  readonly first: boolean;
  readonly heights: Map<string, number>;
  readonly issueKey: string;
  readonly list: HTMLElement | null;
  readonly onSelect: (selectId: string) => void;
  readonly phone: boolean;
  readonly row: ThreadsRow;
  readonly section: InboxSection;
  readonly selected: boolean;
  readonly unread: boolean;
  readonly viewer: string;
  readonly watch: DwellRef | undefined;
}): ReactNode {
  const id = threadsRowId(row);
  const near = useCardNear(cards, id, first, undefined, () => {
    const drawn = drawnRow(list, id);
    if (drawn instanceof HTMLElement && drawn.getClientRects().length > 0) {
      heights.set(id, drawn.getBoundingClientRect().height);
    }
  });
  const held = !near && !always;
  const heightOf = held ? use(HeldHeightOf) : undefined;
  useLayoutEffect(() => {
    const drawn = drawnRow(list, id);
    if (drawn == null || drawn.getClientRects().length === 0) return;
    const box = drawn.getBoundingClientRect();
    if (!held) heights.set(id, box.height);
    else if (onScreen(list, box)) cards.show(id);
  }, [cards, heights, held, id, list]);
  useLayoutEffect(() => {
    const drawn = drawnRow(list, id);
    return watch === undefined || drawn == null ? undefined : watch(drawn);
  }, [id, list, watch]);
  const content = held ? (
    <p className={`truncate text-sm ${textMutedOnCanvas}`}>{heldText(row)}</p>
  ) : row.kind === "handoff" ? (
    <HandoffShortRow handoff={row.handoff} onSelect={onSelect} phone={phone} selected={selected} />
  ) : row.kind === "ask" ? (
    <InAskRowContext value>
      <AskShortRow
        age={age}
        ask={row.ask}
        group="threads"
        onSelect={onSelect}
        ordinal={undefined}
        phone={phone}
        row={row}
        section={section}
        selected={selected}
        unread={unread}
        viewer={viewer}
        withinIssue={issueKey}
      />
    </InAskRowContext>
  ) : row.kind !== "thread" ? null : (
    <ThreadShortRow
      group="threads"
      onSelect={onSelect}
      ordinal={undefined}
      phone={phone}
      row={row}
      section="human"
      selected={selected}
      thread={row.thread}
      titleOpensRow
      withinIssue={issueKey}
    />
  );
  return (
    <InboxRowShell
      group="threads"
      hold={heightOf?.(id)}
      id={id}
      onRelease={undefined}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      <HostedRowContext value>{content}</HostedRowContext>
    </InboxRowShell>
  );
});

function threadRow(thread: MyReplyRow): InboxListRow {
  return { kind: "thread", thread };
}

const SECTION_EMPTY: Record<ThreadsView["section"], string> = {
  agents: "No thread between agents on this issue.",
  all: "No threads on this issue yet.",
  mine: "You have not written in a thread of this issue.",
  waiting: "Nothing on this issue waits on you.",
};

function emptyWords(view: ThreadsView, more: boolean): string {
  const narrowed = view.q.trim() !== "" || Object.keys(view.filters).length > 0;
  if (more) return narrowed ? "Nothing matches in what is loaded" : "No threads in what is loaded";
  if (view.q.trim() !== "") return "Nothing matches this text";
  if (narrowed) return "Nothing matches this filter";
  return SECTION_EMPTY[view.section];
}

function ShowMoreThreads({
  buttonRef,
  failed,
  left,
  reads,
  start,
}: {
  buttonRef: RefCallback<HTMLElement>;
  failed: boolean;
  left: number | undefined;
  reads: readonly ButtonRead[];
  start: () => void;
}): ReactNode {
  const more = useReadButton({
    reads,
    ref: buttonRef,
    start,
    words: { busy: "Loading more threads…", idle: SHOW_MORE_WORDS.show_more },
  });
  return (
    <div className="flex flex-col gap-2">
      <div className="w-full">
        <Button
          {...more.props}
          data-issue-threads-more=""
          pending={more.out}
          presentation="show-more"
          variant="inline"
        >
          {more.out ? more.label : <ShowMoreLabel words={SHOW_MORE_WORDS}>{left}</ShowMoreLabel>}
        </Button>
      </div>
      {failed ? (
        <span className={`text-sm ${dangerText}`} role="alert">
          Could not load more threads.
        </span>
      ) : null}
    </div>
  );
}

const NEW_THREAD = "new-thread";

const NO_FACTS: RowFacts = { answers: false, copyOpens: false, options: 0, replies: false };

function threadsRowFacts(row: ThreadsRow): RowFacts {
  if (row.kind === "handoff") return NO_FACTS;
  const facts = inboxRowFacts(row);
  return row.kind === "ask" && row.ask.state !== "open"
    ? { ...facts, answers: false, options: 0 }
    : facts;
}

function tabKeys(listPane: ListPaneState<ThreadsRow>): readonly KeyBinding[] {
  const { keys } = listPane;
  const onList = () => readsThePage() || listPane.focusInList() || listPane.focusInPane();
  const opensBeside = () => {
    const id = listPane.focusedRow()?.dataset.inboxRow;
    return listPane.mode === "columns" && id !== undefined && id !== listPane.selectedNow.current;
  };
  return keys.all.map((binding) => {
    if (binding === keys.openRow) {
      return { ...binding, when: () => binding.when?.() === true || opensBeside() };
    }
    if (binding === keys.readPane) {
      return { ...binding, when: () => onList() && binding.when?.() !== false };
    }
    return binding;
  });
}

function threadsAddress({
  composing,
  entry,
  here,
  issueKey,
  named,
  navigate,
  recordOf,
  rowIdOf,
  search,
  setComposing,
  viewer,
}: {
  readonly composing: boolean;
  readonly entry: InboxEntryState;
  readonly here: string;
  readonly issueKey: string;
  readonly named: string | undefined;
  readonly navigate: NavigateFunction;
  readonly recordOf: (id: string) => string | undefined;
  readonly rowIdOf: (record: string | undefined) => string | undefined;
  readonly search: string;
  readonly setComposing: (composing: boolean) => void;
  readonly viewer: string | undefined;
}): ListAddress {
  const pathOf = (record: string | undefined) =>
    `${buildIssuePath({ key: issueKey, kind: "threads", record })}${search}`;
  return {
    automatic: entry.inboxDefaultPick === true,
    item: composing ? NEW_THREAD : named === undefined ? undefined : (rowIdOf(named) ?? named),
    overList: entry.inboxOverList === true,
    write: (id, how) => {
      if (composing !== (id === NEW_THREAD)) setComposing(id === NEW_THREAD);
      if (id === NEW_THREAD) {
        if (here !== pathOf(undefined)) navigate(pathOf(undefined), { replace: true });
        return;
      }
      const record = id === undefined ? undefined : (recordOf(id) ?? id);
      const written: InboxEntryState =
        how === "push"
          ? { inboxOverList: true }
          : record === undefined
            ? {}
            : pickEntry(how === "column-default", viewer, entry.inboxOverList);
      if (
        pathOf(record) === here &&
        written.inboxDefaultPick === entry.inboxDefaultPick &&
        written.inboxDefaultPickFor === entry.inboxDefaultPickFor &&
        written.inboxOverList === entry.inboxOverList
      ) {
        return;
      }
      navigate(pathOf(record), {
        replace: how !== "push",
        state: Object.keys(written).length === 0 ? undefined : written,
      });
    },
  };
}

interface ThreadsTabProps {
  issueKey: string;
  priorities: IssuePriorities;
  record: string | undefined;
  title: string;
}

export default function ThreadsTab(props: ThreadsTabProps): ReactNode {
  return (
    <InboxAskWrites>
      <ThreadsOfIssue {...props} />
    </InboxAskWrites>
  );
}

function ThreadsOfIssue({
  issueKey,
  priorities: { priority, priority_from, resolved_priority },
  record: named,
  title,
}: ThreadsTabProps): ReactNode {
  const issue = useMemo<IssueOfThreads>(
    () => ({ key: issueKey, priority, priority_from, resolved_priority, title }),
    [issueKey, priority, priority_from, resolved_priority, title]
  );
  const location = useLocation();
  const [box, boxRef] = useState<HTMLDivElement | null>(null);
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const columns = !phone;
  const mark = inboxEntryState(location.state);
  const record = openInLayout(named, columns, mark);
  const view = threadsViewOf(location.search);
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const artifacts = useQuery({ ...issueQuery(issueKey), enabled: false }).data?.artifacts;
  const list = useIssueThreads(issue, view.section, viewer, record);
  const listed =
    record === undefined ? undefined : list.rows.find((entry) => entryRecord(entry) === record);
  const lost = useErrorControl(list.retry.reads);
  const opened = useIssueThread(issue, record, listed);
  const openedRow = opened?.kind === "row" ? opened.row : undefined;
  const openedThread = openedRow === undefined ? undefined : inboxThreadRow(openedRow);
  const openedAsk = openedThread?.kind === "ask" ? openedThread.thread_id : undefined;
  const [pinned, togglePin] = usePin(
    issueKey,
    openedAsk === undefined ? undefined : conversationItemId("ask", openedAsk)
  );
  const headActs = useCallback(
    (threadId: string) => (threadId === openedAsk ? { pinned, toggle: togglePin } : null),
    [openedAsk, pinned, togglePin]
  );
  const openedHandoff = opened?.kind === "handoff" ? opened.handoff : undefined;
  const [composing, setComposing] = useState(false);
  useLayoutEffect(() => {
    if (record !== undefined) setComposing(false);
  }, [record]);
  const turnActions = useThreadActions(issueKey, openedRow);
  const looped = useHeldThread(issueKey, record, opened);
  const [listElement, setListElement] = useState<HTMLUListElement | null>(null);
  const [scroller, setScroller] = useState<HTMLDivElement | null>(null);
  const [away, setAway] = useAwayFromTop(box);
  const cards = useNearCards(listElement, {
    attribute: "data-inbox-row",
    release: ROW_RELEASE,
    root: scroller,
  });
  useLayoutEffect(() => {
    if (listElement === null || scroller === null) return;
    const reveal = () => {
      const drawn = new Set<string>();
      for (;;) {
        const shown = heldNear(listElement, scroller.getBoundingClientRect()).filter(
          (id) => !drawn.has(id)
        );
        if (shown.length === 0) return;
        const atEnd = scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 1;
        flushSync(() => {
          for (const id of shown) {
            drawn.add(id);
            cards.show(id);
          }
        });
        if (atEnd) scroller.scrollTop = scroller.scrollHeight;
      }
    };
    const jump = (event: KeyboardEvent) => {
      if (event.key !== "Home" && event.key !== "End") return;
      if (event.altKey || event.metaKey || event.shiftKey || isEditableTarget(event.target)) return;
      event.preventDefault();
      if (event.key === "End" && scroller.scrollHeight - scroller.clientHeight > AWAY_PX) {
        flushSync(() => setAway(true));
        footPassNow();
      }
      scroller.scrollTop = event.key === "Home" ? 0 : scroller.scrollHeight;
    };
    scroller.addEventListener("scroll", reveal, { passive: true });
    scroller.addEventListener("keydown", jump);
    return () => {
      scroller.removeEventListener("scroll", reveal);
      scroller.removeEventListener("keydown", jump);
    };
  }, [cards, listElement, scroller, setAway]);
  const [heights] = useState(() => new Map<string, number>());
  const [heightOf, setHeightOf] = useState(() => (id: string) => heldHeight(heights, id));
  useLayoutEffect(() => {
    if (listElement === null || typeof ResizeObserver !== "function") return;
    let width = listElement.clientWidth;
    const resized = new ResizeObserver(() => {
      if (listElement.getClientRects().length === 0 || listElement.clientWidth === width) return;
      width = listElement.clientWidth;
      heights.clear();
      for (const row of listElement.children) {
        const id = row.getAttribute("data-inbox-row");
        if (id !== null && !row.hasAttribute(HELD)) {
          heights.set(id, row.getBoundingClientRect().height);
        }
      }
      setHeightOf(() => (id: string) => heldHeight(heights, id));
    });
    resized.observe(listElement);
    return () => resized.disconnect();
  }, [heights, listElement]);
  const entryOf = new Map(list.rows.map((entry) => [threadsRowId(entry.row), entry]));
  const rowsSeen = useRef(new Map<string, string>());
  const recordsSeen = useRef(new Map<string, string>());
  const recordOf = (id: string) => {
    const entry = entryOf.get(id);
    return entry === undefined ? recordsSeen.current.get(id) : entryRecord(entry);
  };
  const atOf = (row: InboxListRow) =>
    entryOf.get(rowId(row))?.thread?.reply.created_at ?? rowLastActivityAt(row);
  const factOf = new Map(
    list.rows.flatMap((entry) =>
      isHandoffEntry(entry) || entry.facts === undefined
        ? []
        : [[rowId(entry.row), entry.facts] as const]
    )
  );
  const factsOf = (row: InboxListRow) => factOf.get(rowId(row)) ?? row;
  const refusedOpen =
    opened?.kind === "missing" && record !== undefined ? rowsSeen.current.get(record) : undefined;
  const { hold: holdWithdrawn, withdrawn } = useWithdrawnItems({
    idOf: threadsRowId,
    itemQuery: threadsItemQuery(issueKey),
    lists: issueThreadLists(issueKey),
  });
  const closedOf = (row: ThreadsRow) =>
    row.kind === "handoff" ||
    (row.kind === "ask"
      ? row.ask.state !== "open"
      : list.closed.has(entryOf.get(rowId(row))?.thread?.thread_id ?? ""));
  const shown = shownThreads(
    list.rows.map((entry) => entry.row),
    view,
    viewer ?? "",
    closedOf,
    atOf,
    factsOf
  );
  const inFocus = useRowInFocus(box);
  const rowAt = (row: ThreadsRow) => (row.kind === "handoff" ? row.handoff.created_at : atOf(row));
  const newestOf = (rows: readonly ThreadsRow[]) =>
    rows.reduce<{ readonly at: string; readonly id: string } | undefined>((newest, row) => {
      const at = rowAt(row);
      return newest === undefined || compareTimestamps(at, newest.at) > 0
        ? { at, id: threadsRowId(row) }
        : newest;
    }, undefined)?.id;
  const newestId = newestOf(list.rows.map((entry) => entry.row));
  const newestShownId = newestOf(shown);
  const newestShown = shown.some((row) => threadsRowId(row) === newestId);
  const readsNewest =
    view.section === "all" && !list.pending && list.settled && !list.detailFailed && newestShown;
  const markRead = useIssueReadMark(issueKey, readsNewest);
  const unreadFrom = useUnreadFrom(issueKey);
  const fresh =
    unreadFrom === undefined
      ? 0
      : shown.filter((row) => compareTimestamps(rowAt(row), unreadFrom) >= 0).length;
  const jumpFits = (record === undefined || columns) && shown.length > 0;
  const jumpShown = away && jumpFits;
  const jumpRef = useRef<HTMLDivElement>(null);
  useFootInset(jumpRef, jumpShown && phone, "top");
  useFloatEdges(jumpRef, jumpShown && phone);
  const jumpLeft = useFocusHandOff(() =>
    box !== null && focusFell() ? (drawnRows(box)[0] ?? listOf(box)) : null
  );
  const lastBeforeMore = useRef<string | undefined>(undefined);
  const moreLeft = useFocusHandOff(() => {
    if (box === null || !focusFell()) return null;
    const moved = box.querySelector<HTMLElement>("[data-issue-threads-more]");
    if (list.loadingMore && moved !== null) return moved;
    const drawn = drawnRows(box);
    const last = drawn.findIndex((row) => row.dataset.inboxRow === lastBeforeMore.current);
    return drawn[last + 1] ?? drawn[last] ?? listOf(box);
  });
  useLayoutEffect(() => {
    if (list.loadingMore) return;
    const last = shown.at(-1);
    lastBeforeMore.current = last === undefined ? undefined : threadsRowId(last);
  });
  const shownRecords = shown.flatMap((row) => {
    const shownRecord = recordOf(threadsRowId(row));
    return shownRecord === undefined ? [] : [shownRecord];
  });
  useOneBackPress(box, composing || record !== undefined);
  const navigate = useNavigate();
  const changeView = (next: ThreadsView) => {
    navigate(`${location.pathname}${threadsSearch(location.search, next)}`, {
      replace: true,
      state: location.state,
    });
  };
  const tabShown = use(PanelShown);
  const automatic = named !== undefined && mark.inboxDefaultPick === true;
  const rowsRead =
    !list.pending &&
    !list.handoffsWaiting &&
    (list.settled || list.partFailed || list.refreshFailed);
  const steady = rowsRead && list.settled && !list.partFailed && !list.refreshFailed;
  const reading = record !== undefined && !composing;
  const inBox = (selector: string) => box?.querySelector<HTMLElement>(selector) ?? null;
  for (const entry of list.rows) {
    rowsSeen.current.set(entryRecord(entry), threadsRowId(entry.row));
    recordsSeen.current.set(threadsRowId(entry.row), entryRecord(entry));
  }
  const rowIdOf = (threadId: string | undefined) =>
    threadId === undefined ? undefined : rowsSeen.current.get(threadId);
  const searchField = () => {
    const field = inBox("[data-issue-threads-head] input[type='search']");
    return field?.checkVisibility?.() === false ? null : field;
  };
  const snoozeOf = (listPane: ListPaneState<ThreadsRow>): KeyBinding => {
    const openPane = () => (reading ? listPane.refs.pane.current : null);
    const snoozable = () => {
      const row = listPane.handRow();
      return row?.kind === "ask" && row.ask.state === "open" && !isSnoozed(row.ask);
    };
    return {
      effect: "moves the reader",
      id: "snooze",
      keys: "h",
      label: `Snooze the ${reading ? "open" : "focused"} question`,
      run: () => {
        if (reading) {
          openPane()?.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR)?.focus();
          return;
        }
        listPane.openFocused({ kind: "snooze" });
      },
      when: () =>
        reading
          ? openPane()?.querySelector(ROW_SNOOZE_SELECTOR) != null && outsideAskCard()
          : snoozable(),
    };
  };
  const clock = Date.now();
  const handle = useRef<ListPaneState<ThreadsRow>>(null);
  const askWrites = useAskWritesOut();
  const sendHold = useListSendHold(() => handle.current?.own);
  const openAskClosed = useOpenAskClosed();
  const heldUnder = useRef<{ readonly id: string; readonly words: string } | undefined>(undefined);
  const presentedBands = useRef<{
    readonly layout: string | undefined;
    readonly query: string | undefined;
  }>({ layout: undefined, query: undefined });
  const writtenHere = useRef<ReadonlyMap<string, number | null>>(new Map());
  const select = useCallback((selectId: string) => handle.current?.openRow(selectId), []);
  const paneList = useRef<HTMLElement>(null);
  useBackToTheRow(() => paneList.current, tabShown);
  const listScroller = useRef<HTMLElement>(null);
  const holdScroller = useCallback((element: HTMLDivElement | null) => {
    listScroller.current = element;
    setScroller(element);
  }, []);
  const showMore =
    list.more === undefined ? null : (
      <ShowMoreThreads
        buttonRef={moreLeft}
        failed={list.moreFailed}
        left={list.left}
        reads={list.moreReads}
        start={list.more}
      />
    );
  const rowsOf = (placedRows: readonly ThreadsRow[]) => (
    <ul aria-label="Threads" className="flex flex-col gap-3" ref={setListElement} tabIndex={-1}>
      <HeldHeightOf value={heightOf}>
        {placedRows.map((row, index) => {
          const id = threadsRowId(row);
          const rowRecord = recordOf(id);
          const selected = rowRecord !== undefined && rowRecord === record;
          return (
            <ThreadsListRow
              age={row.kind === "handoff" ? undefined : compactInboxRowAge(atOf(row), clock)}
              always={index === 0 || selected || id === inFocus}
              cards={cards}
              first={index < FIRST_CARDS}
              heights={heights}
              issueKey={issueKey}
              key={id}
              list={listElement}
              onSelect={select}
              phone={!columns}
              row={row}
              section={row.kind === "ask" ? (sectionOf(row, clock) ?? "human") : "human"}
              selected={selected}
              unread={entryOf.get(id)?.unread === true}
              viewer={viewer ?? ""}
              watch={readsNewest && id === newestId ? markRead : undefined}
            />
          );
        })}
      </HeldHeightOf>
      {showMore === null ? null : <li className="[overflow-anchor:none]">{showMore}</li>}
    </ul>
  );
  const loadingLine = <LoadingLine className="text-sm">Loading threads…</LoadingLine>;
  const listRowsOf = (placedRows: readonly ThreadsRow[]) => (
    <div data-issue-threads-list="" tabIndex={-1}>
      {placedRows.length === 0 && list.handoffsWaiting ? (
        loadingLine
      ) : placedRows.length === 0 ? (
        <div className="flex flex-col gap-3">
          <p
            className={`text-sm ${textMutedOnCanvas}`}
            data-issue-threads-empty=""
            {...{ elementtiming: "issue-panel-empty" }}
          >
            {emptyWords(view, list.more !== undefined)}
          </p>
          {showMore}
        </div>
      ) : (
        rowsOf(placedRows)
      )}
    </div>
  );
  const failure = list.error
    ? "Couldn't load this issue's threads."
    : list.partFailed
      ? "Couldn't load some of this issue's threads."
      : list.refreshFailed
        ? "Couldn't refresh this issue's threads."
        : list.detailFailed
          ? "Couldn't load the state of some threads."
          : undefined;
  const listBodyOf = (placedRows: readonly ThreadsRow[]) =>
    list.pending ? (
      loadingLine
    ) : (
      <>
        {failure === undefined ? null : (
          <div className="mb-3">
            <QueryError {...list.retry} errorControl={lost} message={failure} />
          </div>
        )}
        {list.error ? null : listRowsOf(placedRows)}
        {jumpShown || (jumpFits && !phone) ? (
          <div
            className={
              phone
                ? "pointer-events-none fixed right-[var(--column-end,1.5rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] z-(--layer-popup) flex justify-end [--foot-floor:5rem]"
                : "pointer-events-none sticky bottom-3 flex justify-end"
            }
            ref={jumpRef}
            style={jumpShown ? undefined : { visibility: "hidden" }}
          >
            <div key={jumpShown ? "shown" : "hidden"} ref={jumpLeft}>
              <JumpToLatest
                fresh={fresh}
                jump={() => {
                  const drawn = drawnRows(box);
                  const newest = drawn.find((row) => row.dataset.inboxRow === newestShownId);
                  if (newest === undefined || newest === drawn[0]) {
                    box?.querySelector<HTMLElement>(LIST_SCROLLER)?.scrollTo({ top: 0 });
                    return drawn[0] ?? null;
                  }
                  newest.focus();
                  return newest;
                }}
              />
            </div>
          </div>
        ) : null}
      </>
    );
  const controls = (
    <ThreadsControls
      closedOf={closedOf}
      onNewThread={(element) => handle.current?.openWithoutRow(NEW_THREAD, element)}
      onView={changeView}
      rows={list.rows.map((entry) => entry.facts ?? entry.row)}
      tight={phone}
      view={view}
      viewer={viewer ?? ""}
      waiting={list.waiting}
    />
  );
  const paneShown = record !== undefined && !(automatic && steady && shownRecords.length === 0);
  const pane = composing ? (
    <NewThreadPane
      issueKey={issueKey}
      onClose={() => handle.current?.closeWithoutRow()}
      onSent={(threadId) => {
        if (threadId !== undefined) handle.current?.openWithoutRow(rowIdOf(threadId) ?? threadId);
      }}
    />
  ) : !paneShown ? null : openedHandoff !== undefined ? (
    <HandoffPane handoff={openedHandoff} key={openedHandoff.id} />
  ) : openedRow === undefined ? (
    <PaneNote hashes={openingHashes(issueKey, record)} looped={looped} opened={opened} />
  ) : (
    <HeadActsContext value={headActs}>
      <ListedAskContext value={list.listed.get(openedRow.thread_id)}>
        <ThreadPane
          key={openedRow.thread_id}
          thread={openedRow}
          turnActions={turnActions}
          withinIssue={issueKey}
        />
      </ListedAskContext>
    </HeadActsContext>
  );
  const readingRow: InboxListRow | ReadingItem | undefined = composing
    ? { id: NEW_THREAD, kind: "item", owner: { issue: { key: issueKey, title } } }
    : openedHandoff !== undefined
      ? {
          id: handoffRowId(openedHandoff),
          kind: "item",
          owner: { issue: { key: issueKey, title } },
        }
      : openedRow !== undefined
        ? threadRow(openedRow)
        : !paneShown
          ? undefined
          : {
              id: rowIdOf(record) ?? record,
              kind: "item",
              owner: { issue: { key: issueKey, title } },
            };
  return (
    <PaintMark value="issue-panel-content">
      <div
        className={`flex min-w-0 flex-col ${phone ? "h-dvh" : "min-h-0 flex-1"} ${phone && (record !== undefined || composing) ? "" : "pt-3"}`}
        data-issue-threads={columns ? "columns" : "single"}
        ref={boxRef}
      >
        <ListPane<ThreadsRow>
          active={tabShown}
          afterSettle={(listPane) =>
            holdWithdrawn(
              list.openUnlisted && listed !== undefined
                ? [...listPane.unlisted, listed.row]
                : listPane.unlisted
            )
          }
          address={threadsAddress({
            composing,
            entry: mark,
            here: `${location.pathname}${location.search}`,
            issueKey,
            named,
            navigate,
            recordOf,
            rowIdOf,
            search: location.search,
            setComposing,
            viewer,
          })}
          answerKeysReach="list"
          backLabel="Back to the issue's threads"
          candidates={shown}
          composing={composing}
          documentAddress={(row) => {
            const focused = handle.current?.focusedRow()?.dataset.inboxRow;
            const entry = entryOf.get(focused ?? (row === undefined ? "" : threadsRowId(row)));
            if (entry !== undefined) {
              return isHandoffEntry(entry)
                ? undefined
                : rowDocumentAddress(entry.facts ?? entry.row, artifacts);
            }
            return focused === undefined && reading && opened?.kind === "row"
              ? rowDocumentAddress(opened.facts, artifacts)
              : undefined;
          }}
          facts={threadsRowFacts}
          foot={{ away: AWAY_PX, ref: jumpRef, shown: jumpShown }}
          handle={handle}
          hold={{
            askWriteOut: askWrites.askWriteOut,
            bands: [{ key: ALL_GROUP_KEY, rows: shown }],
            heldUnder,
            layoutKey: "threads",
            leavingNow: () => false,
            listKey: `${view.section}${JSON.stringify(view.filters)}`,
            presentedBands,
            repliesOut: askWrites.replies.out,
            takeLanded: () => false,
            words: view.q.trim() === "" ? [] : view.q.trim().split(/\s+/),
            writtenHere,
          }}
          head={(listPane) =>
            listPane.mode === "reading" && listPane.paneId !== undefined ? null : (
              <div
                className={
                  listPane.columns ? "col-span-full row-start-1 mb-4 min-w-0" : "mb-4 min-w-0"
                }
                data-issue-threads-head=""
              >
                {controls}
              </div>
            )
          }
          idOf={threadsRowId}
          keymapScope="threads"
          keys={(listPane) => [...tabKeys(listPane), snoozeOf(listPane)]}
          label="Issue threads"
          list={(listPane, placed) => (
            <div
              className="min-h-0 min-w-0 flex-1 overflow-y-auto"
              data-issue-threads-scroller=""
              ref={holdScroller}
            >
              {listPane.viewportAnchor(listBodyOf(placed.drawn.map(({ row }) => row)))}
            </div>
          )}
          openItemClosed={openAskClosed}
          opensUnlisted
          pane={() => pane}
          readableRow={(row) => (rowOfRefusedList(row, list.refusedKinds) ? undefined : row)}
          readingHead={(row) =>
            row.kind === "handoff"
              ? { id: threadsRowId(row), kind: "item", owner: { issue: { key: issueKey, title } } }
              : row
          }
          ready={!list.pending}
          refs={{ list: paneList, listScroller }}
          search={{ field: searchField, label: "Search threads" }}
          sendHold={sendHold}
          stillListed={(id) => entryOf.has(id)}
          subject={() => readingRow}
          withdrawn={(id) => withdrawn(id) || id === refusedOpen}
        />
      </div>
    </PaintMark>
  );
}
