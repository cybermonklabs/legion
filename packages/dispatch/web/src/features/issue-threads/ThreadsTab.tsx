import type { MyReplyRow } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  memo,
  type ReactNode,
  type RefCallback,
  type RefObject,
  use,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { api } from "../../api/client";
import { useCachedReads } from "../../api/page-error";
import { issueQuery, userStateQuery, whoAmIQuery } from "../../api/queries";
import { JumpToLatest } from "../../components/JumpToLatest";
import { PanelShown } from "../../components/KeptPanel";
import { LoadingLine } from "../../components/LoadingLine";
import {
  compactInboxRowAge,
  HostedRowContext,
  InboxRowShell,
} from "../../components/list/InboxRowFrame";
import { PaintMark } from "../../components/list/paint-mark";
import { byNearness } from "../../components/list-pane/kept-rows";
import { PaneDivider } from "../../components/list-pane/PaneDivider";
import { PhoneReadingView, type ReadingItem } from "../../components/list-pane/PhoneReadingView";
import { openInLayout, pickEntry } from "../../components/list-pane/pane-selection";
import {
  INBOX_REPLY_BOX,
  landingIn,
  PANE_SCROLLER_SELECTOR,
  READING_VIEW_SCROLLER,
  type ReadingViewTarget,
} from "../../components/list-pane/ReadingView";
import { rowPaneKeys } from "../../components/list-pane/row-pane-keys";
import {
  columnTemplate,
  LIST_MIN_WIDTH,
  PANE_MIN_WIDTH,
  useListWidth,
} from "../../components/list-pane/useInboxLayout";
import { useErrorControl } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { ShowMoreLabel } from "../../components/ShowMore";
import { SHOW_MORE_WORDS } from "../../components/show-more-words";
import { type ButtonRead, useReadButton } from "../../hooks/read-button";
import { useFloatEdges } from "../../hooks/useColumnEdges";
import { useFocusHandOff, useLeavingWatch } from "../../hooks/useFocusHandOff";
import { footPassNow, useFootInset } from "../../hooks/useFootInset";
import { FIRST_CARDS, type NearCards, useCardNear, useNearCards } from "../../lib/near-cards";
import { readsThePage } from "../../lib/page-main";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import { moveTheBox, putTheBoxAt, whereTheReaderIs } from "../doc/readers-place";
import { AskShortRow } from "../inbox/AskShortRow";
import { focusAnswerField } from "../inbox/answer-place";
import { outsideAskCard } from "../inbox/ask-card";
import { useAskCardKeys } from "../inbox/ask-card-keys";
import { InAskRowContext } from "../inbox/ask-writes";
import { useBackToTheRow } from "../inbox/back-to-the-row";
import { inboxEntryState } from "../inbox/entry-state";
import { HeadActsContext } from "../inbox/head-acts";
import { InboxAskWrites } from "../inbox/Inbox";
import { ROW_SELECTOR } from "../inbox/inbox-row";
import { type InboxListRow, rowDocumentAddress, rowId, rowLastActivityAt } from "../inbox/list-row";
import {
  ASK_OPTION_KEYS,
  type AskOptionDigit,
  askOptionForKey,
  inOwnCard,
} from "../inbox/option-digits";
import { PANE_READER_MOVE } from "../inbox/pane-placement";
import { ROW_SNOOZE_SELECTOR } from "../inbox/SnoozeControl";
import { type InboxSection, sectionOf } from "../inbox/sections";
import { isSnoozed } from "../inbox/snooze";
import { ThreadPane } from "../inbox/ThreadPane";
import { ThreadShortRow } from "../inbox/ThreadShortRow";
import { stateForIssue } from "../issue/pins";
import { useIssueReadMark } from "../issue-page/use-issue-read-mark";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { buildIssuePath, THREADS_TAB } from "../refs/page-routes";
import { isEditableTarget, type KeyBinding, takesText, useKeymap } from "../shell/keymap";
import { closestMatching, focusedMatching, focusIsLoose, roveIndex } from "../shell/roving";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import type { DwellRef } from "../shell/useDwell";
import { ListedAskContext } from "../writes/read-hold";
import { SAME_SPOT_PX, SAME_TOUCH_PX, SECOND_PRESS_MS } from "../writes/second-press";
import { HandoffPane } from "./HandoffPane";
import { HandoffShortRow } from "./HandoffShortRow";
import { handoffRowId, handoffTitle, type ThreadsRow, threadsRowId } from "./handoff-rows";
import { useHeldThread } from "./held-thread";
import type { IssueOfThreads, IssuePriorities } from "./issue-thread-rows";
import { ConversationPin, NewThreadPane, useThreadActions } from "./ThreadActions";
import { ThreadsControls } from "./ThreadsControls";
import { shownThreads, type ThreadsView, threadsSearch, threadsViewOf } from "./threads-view";
import {
  entryRecord,
  type IssueThreadOpening,
  isHandoffEntry,
  openingHashes,
  useIssueThread,
  useIssueThreads,
} from "./useIssueThreads";

const DIVIDER_ROOM = 32;

export const SPLIT_WIDTH = LIST_MIN_WIDTH + PANE_MIN_WIDTH + DIVIDER_ROOM;

function useBox(): [
  HTMLDivElement | null,
  (box: HTMLDivElement | null) => void,
  number | undefined,
] {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [width, setWidth] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const measure = () => {
      if (box.clientWidth > 0) setWidth(box.clientWidth);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [box]);
  return [box, setBox, width];
}

const LIST_SCROLLER = "[data-issue-threads-scroller]";

const LIST = "[data-issue-threads-list]";

const PANE = "[data-issue-threads-pane]";

const AWAY_PX = 48;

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

function useFocusKeptInList(box: HTMLElement | null, ids: readonly string[]): string | undefined {
  const [inFocus, setInFocus] = useState<string | undefined>(undefined);
  const focused = useRef<string | undefined>(undefined);
  const drawn = useRef(ids);
  useEffect(() => {
    if (box === null) return;
    const note = (event: FocusEvent) => {
      const target =
        event.target instanceof Element && box.contains(event.target) ? event.target : null;
      const id = target?.closest<HTMLElement>("[data-inbox-row]")?.dataset.inboxRow;
      if (target !== null) focused.current = id;
      setInFocus(id);
    };
    document.addEventListener("focusin", note);
    return () => document.removeEventListener("focusin", note);
  }, [box]);
  useLayoutEffect(() => {
    const was = drawn.current;
    drawn.current = ids;
    const id = focused.current;
    if (box === null || id === undefined || ids.includes(id) || !focusFell()) return;
    focused.current = undefined;
    const next = byNearness(was, was.indexOf(id)).find((each) => ids.includes(each));
    const row =
      next === undefined
        ? null
        : box.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(next)}"]`);
    (row ?? listOf(box))?.focus({ preventScroll: true });
  });
  return inFocus;
}

function controlName(element: Element): string {
  return element.getAttribute("aria-label") ?? element.textContent?.trim() ?? "";
}

function drawnControl(
  box: HTMLElement,
  { control, name }: { readonly control: string | null; readonly name: string }
): HTMLElement | undefined {
  const drawn = box.querySelectorAll<HTMLElement>(
    control === null ? "button" : `[data-control="${CSS.escape(control)}"]`
  );
  return [...drawn].find((each) => controlName(each) === name);
}

function offsetIn(scroller: HTMLElement, row: HTMLElement): number {
  return row.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
}

function rowMove(row: HTMLElement, top: number, bottom: number): number {
  const at = row.getBoundingClientRect();
  if (at.top < top) return at.top - top;
  return at.bottom > bottom ? Math.min(at.bottom - bottom, at.top - top) : 0;
}

function showTheRow(
  scroller: HTMLElement | null,
  row: HTMLElement,
  jump: HTMLElement | null
): boolean {
  for (let pass = 0; pass < 3; pass += 1) {
    const client = document.documentElement.clientHeight;
    if (scroller !== null) {
      const list = scroller.getBoundingClientRect();
      const foot = Math.min(jump?.getBoundingClientRect().top ?? client, list.bottom);
      scroller.scrollTop += rowMove(row, Math.max(0, list.top), foot);
      if (jump === null && scroller.scrollTop > AWAY_PX) return false;
    }
    const away = jump !== null && scroller !== null && scroller.scrollTop > AWAY_PX;
    const moved = rowMove(row, 0, away ? jump.getBoundingClientRect().top : client);
    moveTheBox(null, moved);
    if (moved === 0 || !footPassNow()) return true;
  }
  return true;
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

function useSingleView(
  box: HTMLDivElement | null,
  phone: boolean,
  single: boolean,
  record: string | undefined,
  shown: boolean,
  rowOf: (threadId: string) => string | undefined,
  jump: RefObject<HTMLDivElement | null>,
  jumpShown: boolean,
  setAway: (away: boolean) => void
): {
  readonly land: (threadId: string, target?: ReadingViewTarget) => void;
  readonly openedBy: (opener: HTMLElement | undefined) => void;
  readonly remember: (threadId?: string) => void;
} {
  const rowOfNow = useRef(rowOf);
  const opener = useRef<{ readonly control: string | null; readonly name: string } | undefined>(
    undefined
  );
  useLayoutEffect(() => {
    rowOfNow.current = rowOf;
  });
  const listPlace = useRef<
    | {
        readonly offset: number;
        readonly page: number;
        readonly row: string | undefined;
        readonly top: number;
      }
    | undefined
  >(undefined);
  const placed = useRef<string | undefined>(undefined);
  const left = useRef<string | undefined>(undefined);
  const landing = useLeavingWatch<{
    readonly record: string;
    readonly target: ReadingViewTarget;
    readonly waitsAt: (at: Node | null) => boolean;
  }>();
  const showing = useRef<HTMLElement | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const was = left.current;
    left.current = record;
    if (was !== record && landing.held()?.record !== record) landing.take();
    if (record === undefined) {
      const covered = single && placed.current !== undefined && box.getClientRects().length > 0;
      placed.current = undefined;
      const back = listPlace.current;
      listPlace.current = undefined;
      if (covered) putTheBoxAt(null, back?.page ?? 0);
      const from = was === NEW_THREAD ? opener.current : undefined;
      opener.current = undefined;
      const scroller = single ? box.querySelector<HTMLElement>(LIST_SCROLLER) : null;
      if (scroller !== null && back !== undefined) {
        footPassNow();
        scroller.scrollTop = back.top;
        const row =
          back.row === undefined
            ? null
            : scroller.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(back.row)}"]`);
        const moved = row === null ? 0 : offsetIn(scroller, row) - back.offset;
        if (Math.abs(moved) >= 1) scroller.scrollTop += moved;
      }
      if (was === undefined || !focusFell()) return;
      const control = from === undefined ? undefined : drawnControl(box, from);
      if (control !== undefined) {
        control.focus({ preventScroll: true });
        return;
      }
      if (!single) return;
      const id = rowOfNow.current(was);
      const row =
        id === undefined
          ? null
          : box.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`);
      (row ?? listOf(box))?.focus({ preventScroll: true });
      const stepped = back !== undefined && back.row !== id;
      if (row === null || !(covered || stepped)) return;
      const look = () => {
        if (showTheRow(scroller, row, jump.current)) return;
        showing.current = row;
        setAway(true);
      };
      look();
      const frame = requestAnimationFrame(look);
      return () => cancelAnimationFrame(frame);
    }
    if (phone && placed.current !== record) {
      placed.current = record;
      box.scrollIntoView({ block: "start" });
    }
  }, [box, jump, landing, phone, record, setAway, single]);
  useLayoutEffect(() => {
    const row = showing.current;
    showing.current = undefined;
    if (box === null || row === undefined || !jumpShown) return;
    footPassNow();
    showTheRow(box.querySelector<HTMLElement>(LIST_SCROLLER), row, jump.current);
  }, [box, jump, jumpShown]);
  useLayoutEffect(() => {
    const want = landing.held();
    if (box === null || want === undefined) return;
    if (want.record !== record || !shown) return;
    const land = (): boolean => {
      if (landing.held() !== want) return true;
      const view = single ? box : box.querySelector<HTMLElement>(PANE);
      const scroller = view?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
      if (view === null || scroller == null) return false;
      if (single && focusIsLoose(box)) scroller.focus({ preventScroll: true });
      if (!focusFell() && !want.waitsAt(document.activeElement)) {
        landing.take();
        return true;
      }
      const place = landingIn(view, want.record, want.target);
      if (place === null) return false;
      landing.take();
      if ("press" in place) place.press.click();
      else place.focus.focus({ preventScroll: true });
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(box, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [box, landing, record, shown, single]);
  return {
    land: (threadId, target = READING_VIEW_SCROLLER) => {
      const waitsAt = (at: Node | null) => {
        if (!(at instanceof Element)) return false;
        if (single && (at.matches(PANE_SCROLLER_SELECTOR) || (box !== null && at.contains(box)))) {
          return true;
        }
        const row = closestMatching(at, ROW_SELECTOR);
        return row !== null && row.getAttribute("data-inbox-row") === rowOfNow.current(threadId);
      };
      landing.start({ record: threadId, target, waitsAt }, waitsAt);
    },
    openedBy: (element) => {
      opener.current =
        element === undefined
          ? undefined
          : { control: element.getAttribute("data-control"), name: controlName(element) };
    },
    remember: (threadId) => {
      if (!single || box === null) return;
      const scroller = box.querySelector<HTMLElement>(LIST_SCROLLER);
      const id = threadId === undefined ? undefined : rowOfNow.current(threadId);
      const row =
        scroller === null || id === undefined
          ? null
          : scroller.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`);
      listPlace.current = {
        offset: scroller === null || row === null ? 0 : offsetIn(scroller, row),
        page: whereTheReaderIs(null),
        row: row === null ? undefined : id,
        top: scroller?.scrollTop ?? 0,
      };
    },
  };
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
    if (drawn instanceof HTMLElement) heights.set(id, drawn.getBoundingClientRect().height);
  });
  const held = !near && !always;
  const heightOf = held ? use(HeldHeightOf) : undefined;
  useLayoutEffect(() => {
    const drawn = drawnRow(list, id);
    if (drawn == null) return;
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

export default function ThreadsTab({
  issueKey,
  priorities: { priority, priority_from, resolved_priority },
  record: named,
  title,
}: {
  issueKey: string;
  priorities: IssuePriorities;
  record: string | undefined;
  title: string;
}): ReactNode {
  const issue = useMemo<IssueOfThreads>(
    () => ({ key: issueKey, priority, priority_from, resolved_priority, title }),
    [issueKey, priority, priority_from, resolved_priority, title]
  );
  const location = useLocation();
  const [box, boxRef, width] = useBox();
  const columns = width !== undefined && width >= SPLIT_WIDTH;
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
  const headActs = useCallback(
    (threadId: string, onMenuPress?: () => void) =>
      threadId === openedAsk ? (
        <ConversationPin id={threadId} issueKey={issueKey} kind="ask" onMenuPress={onMenuPress} />
      ) : null,
    [issueKey, openedAsk]
  );
  const openedHandoff = opened?.kind === "handoff" ? opened.handoff : undefined;
  const openedShown = openedRow !== undefined || openedHandoff !== undefined;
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
      if (listElement.clientWidth === width) return;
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
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const entryOf = new Map(list.rows.map((entry) => [threadsRowId(entry.row), entry]));
  const recordOf = (id: string) => {
    const entry = entryOf.get(id);
    return entry === undefined ? undefined : entryRecord(entry);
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
  const inFocus = useFocusKeptInList(box, shown.map(threadsRowId));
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
  const single = useSingleView(
    box,
    phone,
    !columns,
    composing ? NEW_THREAD : record,
    openedShown,
    (id) => {
      const entry = list.rows.find((each) => entryRecord(each) === id);
      return entry === undefined ? undefined : threadsRowId(entry.row);
    },
    jumpRef,
    jumpShown,
    setAway
  );
  const paneLeft = useFocusHandOff(() => {
    if (box === null || !focusFell()) return null;
    const newThread = { control: "bar-action", name: "New thread" };
    return drawnRows(box)[0] ?? drawnControl(box, newThread) ?? listOf(box);
  });
  useOneBackPress(box, composing || record !== undefined);
  const [listWidth, setListWidth] = useListWidth();
  const navigate = useNavigate();
  const fromList = useRef(false);
  useLayoutEffect(() => {
    if (record === undefined) fromList.current = false;
  }, [record]);
  const open = (threadId: string | undefined, replace = columns, target?: ReadingViewTarget) => {
    if (threadId !== undefined && record === undefined && !replace) {
      single.remember(threadId);
      single.land(threadId, target);
      fromList.current = true;
    } else if (threadId !== undefined && target !== undefined) {
      single.land(threadId, target);
    }
    navigate(
      `${buildIssuePath({ key: issueKey, kind: "threads", record: threadId })}${location.search}`,
      { replace }
    );
  };
  const changeView = (next: ThreadsView) => {
    navigate(`${location.pathname}${threadsSearch(location.search, next)}`, {
      replace: true,
      state: location.state,
    });
  };
  const back = () => {
    if (fromList.current) {
      fromList.current = false;
      navigate(-1);
    } else {
      open(undefined, true);
    }
  };
  const openAt = record === undefined ? -1 : shownRecords.indexOf(record);
  const stoodAt = useRef(-1);
  useLayoutEffect(() => {
    if (record === undefined || openAt >= 0) stoodAt.current = openAt;
  }, [openAt, record]);
  const tabShown = use(PanelShown);
  useBackToTheRow(() => (box === null ? null : listOf(box)), tabShown);
  const automatic = named !== undefined && mark.inboxDefaultPick === true;
  const rowsRead =
    !list.pending &&
    !list.handoffsWaiting &&
    (list.settled || list.partFailed || list.refreshFailed);
  const steady = rowsRead && list.settled && !list.partFailed && !list.refreshFailed;
  const beside = useRef<{ readonly above?: string; readonly below?: string }>({});
  const pickedFrom = useRef<{ readonly named: string | undefined } | undefined>(undefined);
  useLayoutEffect(() => {
    const place = named === undefined ? -1 : shownRecords.indexOf(named);
    if (named === undefined) beside.current = {};
    else if (place !== -1) {
      beside.current = { above: shownRecords[place - 1], below: shownRecords[place + 1] };
    }
    if (pickedFrom.current !== undefined) {
      if (pickedFrom.current.named === named) return;
      pickedFrom.current = undefined;
    }
    if (!tabShown || composing || width === undefined) return;
    const pick = (threadId: string | undefined) => {
      pickedFrom.current = { named };
      navigate(
        `${buildIssuePath({ key: issueKey, kind: "threads", record: threadId })}${location.search}`,
        { replace: true, state: threadId === undefined ? undefined : pickEntry(true, viewer) }
      );
    };
    if (!columns) {
      if (automatic) pick(undefined);
      return;
    }
    if (!rowsRead || (named !== undefined && (!automatic || place !== -1 || !steady))) return;
    const near = beside.current.below ?? beside.current.above;
    const next =
      named !== undefined && near !== undefined && shownRecords.includes(near)
        ? near
        : shownRecords[0];
    if (next !== undefined) pick(next);
    else if (named !== undefined && !list.rows.some((each) => entryRecord(each) === named)) {
      pick(undefined);
    }
  });
  const reading = record !== undefined && !composing;
  const at = useRef(record);
  useLayoutEffect(() => {
    at.current = record;
  }, [record]);
  const inBox = (selector: string) => box?.querySelector<HTMLElement>(selector) ?? null;
  const listRow = (id: string | undefined) =>
    id === undefined
      ? null
      : (listElement?.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`) ?? null);
  const rowIdOf = (threadId: string | undefined) => {
    const entry = list.rows.find((each) => entryRecord(each) === threadId);
    return entry === undefined ? undefined : threadsRowId(entry.row);
  };
  const focusInList = () => inBox(LIST)?.contains(document.activeElement) === true;
  const rowAround = () =>
    focusInList() ? closestMatching(document.activeElement, ROW_SELECTOR) : null;
  const focusedRow = () => (focusInList() ? focusedMatching(ROW_SELECTOR) : null);
  const paneScroller = () => (reading ? inBox(PANE_SCROLLER_SELECTOR) : null);
  const onPaneScroller = () => {
    const scroller = paneScroller();
    return scroller !== null && scroller === document.activeElement;
  };
  const openPane = () => {
    if (!reading) return null;
    return columns ? inBox(PANE) : box;
  };
  const inOpenPane = () => openPane()?.contains(document.activeElement) === true;
  const focusRow = (id: string) => {
    flushSync(() => cards.show(id));
    const row = listRow(id);
    row?.focus({ preventScroll: true });
    row?.scrollIntoView({ block: "nearest" });
  };
  const searchField = () => {
    const field = inBox("[data-issue-threads-head] input[type='search']");
    return field?.checkVisibility?.() === false ? null : field;
  };
  const rowInFocus = () => entryOf.get(focusedRow()?.dataset.inboxRow ?? "")?.row;
  const openCard = () =>
    reading && openedAsk !== undefined
      ? (openPane()?.querySelector(`[data-ask-card="${CSS.escape(openedAsk)}"]`) ?? null)
      : null;
  const answerBox = () => inOwnCard(openCard(), "[data-ask-answer]");
  const keys = rowPaneKeys({
    acts: {
      back: {
        run: () => {
          const row = rowAround();
          if (row === null) {
            (listRow(rowIdOf(record)) ?? (box === null ? null : listOf(box)))?.focus({
              preventScroll: true,
            });
          } else if (row === document.activeElement) row.blur();
          else row.focus({ preventScroll: true });
        },
        when: () => rowAround() !== null || (columns && inOpenPane()),
      },
      leaveReading: {
        run: () => {
          if (outsideAskCard()) back();
          else paneScroller()?.focus({ preventScroll: true });
        },
        when: () =>
          !columns &&
          !(document.activeElement !== null && takesText(document.activeElement)) &&
          (inOpenPane() || (reading && readsThePage())),
      },
      leaveSearch: {
        run: () => {
          const ids = shown.map(threadsRowId);
          const opened = rowIdOf(record);
          const id = opened !== undefined && ids.includes(opened) ? opened : ids[0];
          if (id !== undefined) focusRow(id);
        },
        when: () => {
          const field = searchField();
          return field !== null && field === document.activeElement && shown.length > 0;
        },
      },
      readPane: {
        run: () => paneScroller()?.focus({ preventScroll: true }),
        when: () => paneScroller() !== null && (focusInList() || inOpenPane()),
      },
      search: {
        run: () => searchField()?.focus(),
        when: () => searchField() !== null,
      },
    },
    backFromText: true,
    copyControl: COPY_REF_SELECTOR,
    copyOpensRow: () => !reading && rowInFocus()?.kind === "ask",
    documentAddress: () => {
      const focused = focusedRow()?.dataset.inboxRow;
      if (focused !== undefined) {
        const entry = entryOf.get(focused);
        return entry === undefined || isHandoffEntry(entry)
          ? undefined
          : rowDocumentAddress(entry.facts ?? entry.row, artifacts);
      }
      return reading && opened?.kind === "row"
        ? rowDocumentAddress(opened.facts, artifacts)
        : undefined;
    },
    focusInList,
    focusedRow,
    hand: () => (reading ? openPane() : focusedRow()),
    hasRows: () => shown.length > 0,
    navigate: (address, state) => navigate(address, { state }),
    noteScroll: (scroller) => scroller.dispatchEvent(new Event(PANE_READER_MOVE)),
    openRow: (_event, target) => {
      const threadId = recordOf(focusedRow()?.dataset.inboxRow ?? "");
      if (threadId === undefined) return;
      const row = rowInFocus();
      const asks = row?.kind === "ask" && row.ask.state === "open" && row.ask.kind !== "approval";
      const kind = target ?? (asks && !columns ? "answer" : undefined);
      open(threadId, columns, kind === undefined ? undefined : { kind });
    },
    opensRow: () => {
      const id = focusedRow()?.dataset.inboxRow;
      return id !== undefined && (!reading || id !== rowIdOf(record));
    },
    reply: {
      box: INBOX_REPLY_BOX,
      opensRow: !reading,
      takes: () =>
        reading
          ? openedThread !== undefined && openedThread.kind !== "ask"
          : rowInFocus()?.kind === "thread",
    },
    scroller: paneScroller,
    searchLabel: "Search threads",
    showsRow: reading,
    step: (delta) => {
      const ids = shown.map(threadsRowId);
      const opened = reading ? at.current : undefined;
      const openRow = ids.indexOf(rowIdOf(opened) ?? "");
      const around = rowAround()?.dataset.inboxRow;
      const inHand = around === undefined ? -1 : ids.indexOf(around);
      const left = opened !== undefined && openRow < 0;
      const stood = left && inHand < 0 ? stoodAt.current : inHand;
      const from =
        opened !== undefined && !left ? openRow : left && delta === 1 ? stood - 1 : stood;
      const next = ids[roveIndex(ids.length, from, delta)];
      if (next === undefined) return;
      if (opened === undefined && !columns) {
        focusRow(next);
        return;
      }
      const threadId = recordOf(next);
      if (threadId === undefined || threadId === opened) return;
      at.current = threadId;
      if (columns) focusRow(next);
      else single.land(threadId);
      open(threadId, true);
    },
  });
  const answer: KeyBinding = {
    effect: "moves the reader",
    id: "answer",
    keys: "Enter",
    label: "Put the cursor in the answer box",
    suppressRepeat: true,
    run: () => focusAnswerField(answerBox()),
    when: () =>
      answerBox() !== null &&
      (readsThePage() ||
        onPaneScroller() ||
        (focusedRow() !== null && focusedRow() === listRow(rowIdOf(record)))),
  };
  const snoozable = () => {
    const row = rowInFocus();
    return row?.kind === "ask" && row.ask.state === "open" && !isSnoozed(row.ask);
  };
  const snooze: KeyBinding = {
    effect: "moves the reader",
    id: "snooze",
    keys: "h",
    label: `Snooze the ${reading ? "open" : "focused"} question`,
    run: () => {
      if (reading) {
        openPane()?.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR)?.focus();
        return;
      }
      const threadId = recordOf(focusedRow()?.dataset.inboxRow ?? "");
      if (threadId !== undefined) open(threadId, columns, { kind: "snooze" });
    },
    when: () =>
      reading
        ? openPane()?.querySelector(ROW_SNOOZE_SELECTOR) != null && outsideAskCard()
        : snoozable(),
  };
  const optionsToOpen = () => {
    const row = keys.openRow.when?.() === true ? rowInFocus() : undefined;
    return row?.kind === "ask" && row.ask.state === "open" && row.ask.kind !== "approval"
      ? (row.ask.options?.length ?? 0)
      : 0;
  };
  const onAnotherRow = () => {
    const row = rowAround();
    return reading && row !== null && row !== listRow(rowIdOf(record));
  };
  const option: KeyBinding = {
    effect: "moves the reader",
    id: "option",
    keys: ASK_OPTION_KEYS,
    label: `Pick an option of the ${reading ? "open" : "focused"} question`,
    suppressRepeat: true,
    run: (event) => {
      const offered = optionsToOpen();
      if (offered === 0) {
        askOptionForKey(openCard(), event.key)?.click();
        return;
      }
      const threadId = recordOf(focusedRow()?.dataset.inboxRow ?? "");
      if (
        threadId === undefined ||
        ASK_OPTION_KEYS.indexOf(event.key as AskOptionDigit) > offered
      ) {
        return;
      }
      open(threadId, columns, { key: event.key, kind: "option" });
    },
    when: () =>
      optionsToOpen() > 0 ||
      (((focusInList() && !onAnotherRow()) || onPaneScroller()) &&
        inOwnCard(openCard(), "[data-ask-option]") !== null),
  };
  useAskCardKeys(
    () => (tabShown && (focusInList() || readsThePage() || onPaneScroller()) ? openCard() : null),
    [],
    "threads"
  );
  useKeymap(
    "threads",
    tabShown && !composing
      ? [
          keys.next,
          keys.previous,
          keys.arrows,
          ...keys.scroll,
          keys.openRow,
          option,
          answer,
          keys.reply,
          keys.open,
          keys.copyRef,
          snooze,
          keys.back,
          keys.leaveReading,
          keys.readPane,
          keys.search,
          keys.leaveSearch,
        ]
      : []
  );
  const place = record === undefined || !openedShown ? -1 : shownRecords.indexOf(record);
  const step = (delta: 1 | -1) => {
    const next = place < 0 ? undefined : shownRecords[place + delta];
    return next === undefined ? undefined : () => open(next, true);
  };
  const clock = Date.now();
  const selecting = useRef<(selectId: string) => void>(() => undefined);
  useLayoutEffect(() => {
    selecting.current = (selectId) => open(recordOf(selectId));
  });
  const select = useCallback((selectId: string) => selecting.current(selectId), []);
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
  const rows = (
    <ul aria-label="Threads" className="flex flex-col gap-3" ref={setListElement} tabIndex={-1}>
      <HeldHeightOf value={heightOf}>
        {shown.map((row, index) => {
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
  const listRows = (
    <div data-issue-threads-list="" tabIndex={-1}>
      {shown.length === 0 && list.handoffsWaiting ? (
        loadingLine
      ) : shown.length === 0 ? (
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
        rows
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
  const listBody = list.pending ? (
    loadingLine
  ) : (
    <>
      {failure === undefined ? null : (
        <div className="mb-3">
          <QueryError {...list.retry} errorControl={lost} message={failure} />
        </div>
      )}
      {list.error ? null : listRows}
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
      onNewThread={(element) => {
        single.openedBy(element);
        if (record === undefined) single.remember();
        else open(undefined, true);
        setComposing(true);
      }}
      onView={changeView}
      rows={list.rows.map((entry) => entry.facts ?? entry.row)}
      tight={phone}
      view={view}
      viewer={viewer ?? ""}
      waiting={list.waiting}
    />
  );
  const pane = composing ? (
    <NewThreadPane
      issueKey={issueKey}
      onClose={() => setComposing(false)}
      onSent={(threadId) => {
        if (threadId === undefined) return;
        if (!columns) single.land(threadId);
        open(threadId, true);
      }}
    />
  ) : record === undefined ||
    (automatic && steady && shownRecords.length === 0) ? null : openedHandoff !== undefined ? (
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
      : openedRow === undefined
        ? undefined
        : threadRow(openedRow);
  return (
    <InboxAskWrites>
      <PaintMark value="issue-panel-content">
        <div
          className={`flex min-w-0 flex-col ${phone ? "h-dvh" : "min-h-0 flex-1"} ${phone && (record !== undefined || composing) ? "" : "pt-3"}`}
          data-issue-threads={columns ? "columns" : "single"}
          ref={boxRef}
        >
          {columns ? (
            <div
              className="grid min-h-0 flex-1 grid-rows-[auto_auto_minmax(0,1fr)]"
              style={{ gridTemplateColumns: columnTemplate(listWidth, pane !== null) }}
            >
              <div className="col-span-full row-start-1 mb-4 min-w-0" data-issue-threads-head="">
                {controls}
              </div>
              <div
                className="col-start-1 row-start-3 min-h-0 min-w-0 overflow-y-auto"
                data-issue-threads-scroller=""
                ref={setScroller}
              >
                {listBody}
              </div>
              {pane === null ? null : (
                <>
                  <PaneDivider onWidthChange={setListWidth} width={listWidth} />
                  <div
                    className="col-start-3 row-start-3 min-h-0 min-w-0"
                    data-issue-threads-pane=""
                    ref={paneLeft}
                    onFocusCapture={(event) => {
                      if (
                        automatic &&
                        event.target instanceof HTMLTextAreaElement &&
                        event.target.matches(`[data-ask-answer], ${INBOX_REPLY_BOX}`)
                      ) {
                        open(named, true);
                      }
                    }}
                  >
                    {pane}
                  </div>
                </>
              )}
            </div>
          ) : pane === null || readingRow === undefined ? (
            <>
              {pane === null ? (
                <div className="mb-4 min-w-0" data-issue-threads-head="">
                  {controls}
                </div>
              ) : null}
              <div
                className="min-h-0 flex-1 overflow-y-auto"
                data-issue-threads-scroller=""
                ref={setScroller}
              >
                {pane ?? listBody}
              </div>
            </>
          ) : (
            <PhoneReadingView
              backLabel="Back to the issue's threads"
              itemControlsHost={null}
              onBack={composing ? () => setComposing(false) : back}
              row={readingRow}
              selectionShown={false}
              steps={{ next: step(1), previous: step(-1) }}
            >
              {pane}
            </PhoneReadingView>
          )}
        </div>
      </PaintMark>
    </InboxAskWrites>
  );
}
