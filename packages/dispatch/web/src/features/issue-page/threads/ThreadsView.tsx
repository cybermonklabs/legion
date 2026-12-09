import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";

import { myRepliesOwnerQuery } from "../../../api/queries";
import type { Message } from "../../../api/types";
import { BackIcon, ChevronDownIcon, ChevronUpIcon } from "../../../components/design-controls";
import { useIsHuman } from "../../../hooks/useIsHuman";
import { useAddressNavigate } from "../../../lib/page-address";
import { pagePaperBg } from "../../../theme/classes";
import { borderTransparent, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import {
  moveTheBox,
  nearestScroll,
  placingPort,
  putTheBoxAt,
  whereTheReaderIs,
} from "../../doc/readers-place";
import {
  clampListWidth,
  columnTemplate,
  PaneDivider,
  type PaneSplit,
} from "../../inbox/PaneDivider";
import { pageChrome } from "../../issue/text-marks";
import { buildIssuePath, type ThreadChoice, type ThreadsRoute } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { PANEL_ATTRIBUTE, takesText, useKeymap } from "../../shell/keymap";
import { useUserPreference } from "../../shell/userPreference";
import { ANSWER_LINES, PRESET_NAMES, THREADS_WORDS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { FailedReadLine } from "../slots/failed-read-line";
import { NewThread } from "./NewThread";
import { EmptyRecordHead } from "./RecordHead";
import { FIRST_CHOICE, type ListChange } from "./ThreadChoices";
import { PAGE_PINNED_TOP, ThreadList, useThreadLists } from "./ThreadList";
import { OpenedRecord, RECORD_BODY, RECORD_FRAME } from "./ThreadRecord";
import { focusedEntry, listViewOf, recordChoice } from "./thread-address";
import { POINTER_SQUARE, THREADS_CONTROL } from "./thread-controls";
import { useThreadLookup } from "./thread-lookup";
import { type ThreadRecord, threadRecords } from "./thread-records";

/** The narrowest column the list and an opened record stand side by side in (content LS-4): the
 *  list's 632 px floor, the 33 px of gutters and divider, and today's 636 px record. */
const SPLIT_FROM = 1304;

/** The list's width beside a record by default (content LS-4): a third of the column, never under
 *  `LIST_DEFAULT`, the bar's wide line with a three-digit count, "Filter · 1", its × and "+1 more"
 *  whole, plus the list's paddings; where the column cannot hold that beside the record's floor,
 *  the list's floor, which holds the bar's narrow line. */
const LIST_DEFAULT = 904;
const LIST_FLOOR = 632;
const RECORD_FLOOR = 636;
/** The narrowest column that holds `LIST_DEFAULT` of list, the divider's room and the record's
 *  floor: 1,573 px. */
const DEFAULT_FITS = LIST_DEFAULT + 33 + RECORD_FLOOR;

/** Threads' split as the divider takes it (`PaneSplit`), its start the default for the column. */
const THREADS_SPLIT: Omit<PaneSplit, "start"> = {
  key: "issue.threads-list-width",
  label: THREADS_WORDS.divider,
  listFloor: LIST_FLOOR,
  pane: "threads-record",
  paneFloor: RECORD_FLOOR,
};

/** The least height a split stands at where the window leaves less under the view's top. */
const SPLIT_LEAST = 480;

/** A record the record column draws, with every record the view holds of its thread. */
interface DrawnRecord {
  readonly record: ThreadRecord;
  readonly thread: readonly ThreadRecord[];
}

/** The strip over a record or New thread in one column, which stays at the top of the page's
 *  scroll under what stays of the page (`PAGE_PINNED_TOP`), with its rule under it, above the
 *  card's head (content PH-4). Its 12 px over and under the controls take the page's 10 px inset,
 *  16 px on a phone, as the layouts' strip does. */
const PINNED_STRIP = `${PAGE_PINNED_TOP} z-[5] -mt-2.5 border-b py-3 max-md:py-4 ${pageLineBorder} ${pagePaperBg}`;

/** Each existing card head pins to the split's own scrollport, not to the page header. */
const SPLIT_PINNED_HEADS =
  "[&>[data-thread-record]>[data-thread-record-head]]:sticky [&>[data-thread-record]>[data-thread-record-head]]:top-0 [&>[data-thread-record]>[data-thread-record-head]]:z-[4] [&>[data-thread-record]>[data-ask-card]>[data-ask-card-head]]:sticky [&>[data-thread-record]>[data-ask-card]>[data-ask-card-head]]:top-0 [&>[data-thread-record]>[data-ask-card]>[data-ask-card-head]]:z-[4]";

/** The strip's line: its controls on the card's content edges, inside a 1 px side border and the
 *  card's 16 px (12 px on a phone), so "Back to the list" lines up with the record's words. */
const STRIP_LINE = `flex min-w-0 items-center gap-1 border-x ${borderTransparent} px-4 max-md:gap-2 max-md:px-3`;

/** A control of the strip: a ghost control, never an outlined button standing alone over the
 *  record (the design's Part 5, 21.2 rules 1 and 3), held at the list's ends, at Threads' control
 *  height (`THREADS_CONTROL`). */
const STRIP_CONTROL = `${THREADS_CONTROL} ${pageMutedText} aria-disabled:opacity-40`;

/** A step of the strip, Previous or Next thread: its mark and words from 768 px, its mark alone in
 *  a square on a phone, its words its name (the layouts' fault 18). */
const STRIP_STEP = `${STRIP_CONTROL} ${POINTER_SQUARE} max-md:justify-center max-md:px-0`;

/**
 * Whether an Escape pressed while `active` holds the focus stays with that control, rather than
 * leaving the record or New thread: a box that takes typed text keeps its words, a `<select>` its
 * own keys, and an open panel or an open list closes itself. A closed list's trigger and every
 * other control leave the press to the view.
 */
function keepsEscape(active: Element | null): boolean {
  if (active === null) return false;
  return (
    takesText(active) ||
    active.tagName === "SELECT" ||
    active.getAttribute("aria-expanded") === "true" ||
    active.closest(`[${PANEL_ATTRIBUTE}]`) !== null
  );
}

/**
 * The width of `ref`'s box, read again whenever it or the window resizes; 0 while the box is laid
 * out nowhere, as in a test DOM.
 */
function useBoxWidth(ref: RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const box = ref.current;
    if (box === null) return;
    const read = () => setWidth(box.clientWidth);
    read();
    window.addEventListener("resize", read);
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(read);
    sizes?.observe(box);
    return () => {
      window.removeEventListener("resize", read);
      sizes?.disconnect();
    };
  }, [ref]);
  return width;
}

/**
 * The height that makes `ref`'s box end at the window's foot, read while `on` holds and whenever
 * the window resizes: the window's height less the box's top in the page, which is its top on the
 * screen and how far down the page the reader is (`whereTheReaderIs`).
 */
function useFootHeight(ref: RefObject<HTMLElement | null>, on: boolean): number | undefined {
  const [height, setHeight] = useState<number>();
  useLayoutEffect(() => {
    const box = ref.current;
    if (!on || box === null) return;
    const read = () =>
      setHeight(
        Math.max(
          SPLIT_LEAST,
          Math.floor(
            window.innerHeight - (box.getBoundingClientRect().top + whereTheReaderIs(null))
          )
        )
      );
    read();
    window.addEventListener("resize", read);
    return () => window.removeEventListener("resize", read);
  }, [on, ref]);
  return height;
}

/**
 * The line the record column draws while it has no record to draw - the record loading, missing
 * or failed - in the opened record's frame, under its head band drawn empty (`EmptyRecordHead`),
 * on the card's content edge its words take (the layouts' `record-loading`, `record-missing`,
 * `record-failed` and critic fault 8), so the record, once it comes, stands in the same frame.
 * The frame is marked `data-thread-record-state`, never as a record: no reader of a record
 * finds it.
 */
function RecordStateFrame({
  children,
  state,
}: {
  readonly children: ReactNode;
  readonly state: "failed" | "loading" | "missing";
}): ReactNode {
  return (
    <div className={RECORD_FRAME} data-thread-record-state={state}>
      <EmptyRecordHead />
      <div className={RECORD_BODY}>{children}</div>
    </div>
  );
}

/**
 * The Threads view (dispatch://INFRA-5704/spec#b-r-view; dispatch://INFRA-6935, content sections
 * 14 and 15), which the stage draws in the outline's place (`slots/view-threads.tsx`). It is one
 * region named by its control, so a reader finds it as a landmark, and it takes the whole column
 * the page leaves it, with no width of its own at any width. It holds the list
 * (`data-thread-list`, `ThreadList.tsx`), and while a record or New thread is open the record
 * column (`data-thread-main`).
 *
 * With nothing open the list stands alone across the whole column (content ST-6). Where the column
 * is at least 1,304 px, an opened record or New thread stands beside the list, each column
 * scrolling on its own and ending at the window's foot, split by the shared divider under Threads'
 * own preference (`PaneDivider`, content LS-4, LS-9). Below it one column stands at a time: the
 * record or New thread in the list's place, under a pinned strip with "Back to the list" and, for
 * a record, "Previous thread" and "Next thread" (content PH-1, PH-4). The column's width decides
 * which is drawn, so a record opened in one column stands beside the list once the column widens
 * past 1,304 px, with its row marked. The list's state is the view's (`useThreadLists`), so the
 * list drawn again holds the same page, at the scroll it had.
 *
 * The list's view - the choice, the search, the filters and the sort - is the address's
 * (`ThreadsRoute`, content CH-5): each control writes it by one navigate that rebuilds the whole
 * query from the route, and a row, Previous and Next thread, "Back to the list" and Escape keep
 * it. Without an addressed record or choice, Waiting on me is chosen once its count is known
 * and nonzero; an empty unread answer chooses All (content CH-2).
 *
 * `/threads/<id>` opens the record `<id>` (dispatch://INFRA-5704/spec#b-r-addresses, R12). A row
 * opens it at that address, which goes on the browser's history, so Back returns to the list; with
 * no caret in a box, Escape does too, and it leaves New thread. Where no page the view holds has
 * the record, once All's first pages have answered, R12's lookups read it (`useThreadLookup`), and
 * an id that names no record of the issue draws the page's line for an address it cannot find. A
 * record the address opens, with no choice in the address and no row of the choice that is on,
 * opens under its own choice (`recordChoice`): Agents for a thread between agents, All otherwise.
 *
 * A write that lands while a record is open is drawn in it with no reload, from the pages read
 * again (R14). A record whose write moves it out of its choice stays open, and its row is drawn
 * where its choice now holds it.
 *
 * It draws no outline, no children's section, none of the issue's three sentences and no version
 * control (R1).
 */
export function ThreadsView({ issue, route }: SlotProps): ReactNode {
  const { state } = useLocation();
  const go = useAddressNavigate();
  const threads: ThreadsRoute =
    route.kind === "threads" ? route : { key: issue.key, kind: "threads" };
  const { record } = threads;
  const view = listViewOf(threads);
  const list: ThreadsRoute = { ...threads, record: undefined };
  const listPath = buildIssuePath(list);
  const recordPath = (id: string) => buildIssuePath({ ...threads, record: id });
  // The choice the view picked while the address names none (content CH-2, R12).
  const [picked, setPicked] = useState<ThreadChoice>(FIRST_CHOICE);
  const choice = threads.choice ?? picked;
  const lists = useThreadLists(issue, choice, view);
  const [initialChosen, setInitialChosen] = useState(
    threads.choice !== undefined || record !== undefined
  );
  if (!initialChosen) {
    if (threads.choice !== undefined || record !== undefined) setInitialChosen(true);
    else if (lists.waitingCount !== undefined) {
      setInitialChosen(true);
      setPicked(lists.waitingCount > 0 ? "waiting" : "all");
    }
  }
  const [newThread, setNewThread] = useState(false);
  // A record the reader opens takes the record column from New thread. Its choice is decided once
  // the view holds it (`placing`, below).
  const [drawnRecord, setDrawnRecord] = useState(record);
  const [placing, setPlacing] = useState(record);
  // The record whose row is marked: the one open, else the one last opened (content ROW-13).
  const [lastOpened, setLastOpened] = useState(record);
  if (drawnRecord !== record) {
    setDrawnRecord(record);
    setPlacing(record);
    if (record !== undefined) {
      setNewThread(false);
      setLastOpened(record);
    }
  }
  // The thread New thread just sent, drawn from Dispatch's answer at its address until a page
  // of the list holds it, so it opens with no lookup (R10, R12).
  const [sent, setSent] = useState<Message>();
  const held =
    record === undefined
      ? undefined
      : (lists.records.get(record) ??
        (sent?.id === record ? threadRecords({ message: sent, replies: null })[0] : undefined));
  // While a route's pages are out, one of them may hold the record, so the lookups wait for it:
  // a write that moves the thread to another route leaves it on no page the view holds until
  // that route's read answers (R14).
  const lookup = useThreadLookup(
    issue.key,
    record,
    held !== undefined ? true : lists.settled && !lists.reading ? false : undefined
  );
  const found = held ?? (lookup.kind === "found" ? lookup.record : undefined);
  // The record as the record column drew it last. Through the moment such a move leaves it on no
  // page, the open record stays drawn as it was, with its boxes and the reader's caret, rather
  // than going and mounting anew once the route it joins answers.
  const lastDrawn = useRef<DrawnRecord | undefined>(undefined);
  const kept =
    found === undefined && lookup.kind === "reading" && lastDrawn.current?.record.id === record
      ? lastDrawn.current
      : undefined;
  const opened = found ?? kept?.record;
  const thread: readonly ThreadRecord[] =
    kept?.thread ??
    (opened === undefined
      ? []
      : held === undefined && lookup.kind === "found"
        ? lookup.thread
        : [...lists.records.values()].filter((one) => one.thread === opened.thread));
  useLayoutEffect(() => {
    lastDrawn.current = opened === undefined ? undefined : { record: opened, thread };
  });
  // A quoted record inherits its conversation's choice, not its quoting reply's target.
  const choiceRecord =
    opened?.kind === "message"
      ? (thread.find((one) => one.id === opened.thread) ?? opened)
      : opened;
  if (placing !== undefined && opened !== undefined && choiceRecord !== undefined) {
    setPlacing(undefined);
    // A row the reader pressed opens its record under the choice that drew it, and a choice the
    // address names stays.
    const drawn = lists.view.rows?.some((one) => one.id === opened.id) === true;
    const under = recordChoice(choiceRecord, issue.project);
    if (threads.choice === undefined && !drawn && under !== picked) setPicked(under);
  }
  // A person's reply takes an open thread between agents out of Agents and into All, and the
  // record stays open under All (plan v21's state table: "Agents, a thread open | a person
  // replies"): once the record drawn under Agents stops being a thread between agents, the address
  // names All. A record an address opens under Agents that was never one stays under the choice
  // the address names (content CH-2).
  const between =
    choiceRecord === undefined ? undefined : recordChoice(choiceRecord, issue.project) === "agents";
  const wasBetween = useRef<{ readonly between: boolean; readonly id: string } | undefined>(
    undefined
  );
  useEffect(() => {
    const was = wasBetween.current;
    wasBetween.current =
      opened === undefined || between === undefined ? undefined : { between, id: opened.id };
    if (choice === "agents" && was?.id === opened?.id && was?.between === true && !between) {
      go(buildIssuePath({ ...threads, choice: "all" }));
    }
  });
  const open = record !== undefined || newThread;

  // The column's width decides between the split and one column (content LS-4).
  const root = useRef<HTMLElement>(null);
  const width = useBoxWidth(root);
  const oneColumn = width > 0 && width < SPLIT_FROM;
  const split = open && !oneColumn;
  const splitBox = useRef<HTMLDivElement>(null);
  const splitHeight = useFootHeight(splitBox, split);
  // An entry the address focuses (R12) stands in the record's column in the split. That column
  // scrolls only once it has its height, so the record's focus takes no scroll there
  // (`OpenedRecord`), and the column brings the entry in by its own nearest move once it has that
  // height, once for each opening of the record at that entry. A resize, or a crossing of
  // 1,304 px, keeps the opening. It ends once another record or no record is open, or once the
  // address focuses another entry or none, so Back and then Forward to the same entry make a new
  // opening. The page around the split stays where it is.
  const focus = focusedEntry(state);
  const openedId = opened?.id;
  const recordColumn = useRef<HTMLDivElement>(null);
  const [focusNotice, setFocusNotice] = useState(0);
  const placedFocus = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const placing =
      focus === undefined || openedId === undefined ? undefined : `${openedId} ${focus}`;
    if (placedFocus.current === placing) return;
    // The opening that the last placement was made in has ended.
    placedFocus.current = undefined;
    if (!split || splitHeight === undefined || focus === undefined || openedId === undefined) {
      return;
    }
    const column = recordColumn.current;
    const entry = column?.querySelector<HTMLElement>(`[data-thread-entry="${focus}"]`);
    if (column === null || entry === null || entry === undefined) return;
    placedFocus.current = placing;
    moveTheBox(column, nearestScroll(entry.getBoundingClientRect(), placingPort(column)));
  }, [focus, focusNotice, openedId, split, splitHeight]);
  // The list's width beside a record: the reader's, else the default for the column. The reader's
  // is kept under Threads' own preference, as `useListWidth` keeps the Inbox's under its own; it is
  // read here, because the default follows the column's width while nothing is kept.
  // So a double-click on the divider keeps no width but takes the reader's away, and the default
  // follows the column again: a reset kept as the default's pixels held a list reset at 2560 px
  // to 904 px at 3840 px, where the default is a third of the column (content LS-4).
  const listDefault =
    width === 0 || width >= DEFAULT_FITS
      ? Math.max(LIST_DEFAULT, Math.round(width / 3))
      : LIST_FLOOR;
  const splitOf: PaneSplit = { ...THREADS_SPLIT, start: listDefault };
  const [keptWidth, setKeptWidth] = useUserPreference<number | undefined>(
    THREADS_SPLIT.key,
    (stored) => {
      const value = stored === null ? Number.NaN : Number.parseFloat(stored);
      return Number.isFinite(value)
        ? clampListWidth(value, Number.POSITIVE_INFINITY, splitOf)
        : undefined;
    },
    (value) => (value === undefined ? "" : String(value))
  );
  const listWidth = keptWidth ?? listDefault;

  // In one column, the list comes back at the scroll it had (content PH-4, the state table): the
  // list notes the page's scroll while it stands alone and gives it back once its rows are drawn
  // at their measured width (`ThreadList`'s `scroll`), and a record or New thread opened over it
  // starts at its top, under the view row. The note outlives the list, which a record unmounts.
  const listScroll = useRef(0);
  useLayoutEffect(() => {
    if (open && oneColumn && (root.current?.getBoundingClientRect().top ?? 0) < 0) {
      putTheBoxAt(null, 0);
    }
  }, [open, oneColumn]);

  // Previous and Next thread (content PH-4): the rows before and after the record in the list's
  // page. At a page's edge the step shows the next page, or the one before, and opens its first
  // row, or its last, once that page is drawn.
  const rows = lists.view.rows;
  const at = opened === undefined ? -1 : (rows?.findIndex((one) => one.id === opened.id) ?? -1);
  const [stepping, setStepping] = useState<"first" | "last">();
  const pageCount = lists.view.pages;
  const previous = at > 0 ? rows?.[at - 1] : at === 0 && lists.view.page > 1 ? "page" : undefined;
  const next =
    rows !== undefined && at !== -1 && at < rows.length - 1
      ? rows[at + 1]
      : at !== -1 && lists.view.page < pageCount
        ? "page"
        : undefined;
  const stepTo = (to: ThreadRecord | "page" | undefined, edge: "first" | "last") => {
    if (to === undefined || lists.view.busy) return;
    if (to !== "page") {
      go(recordPath(to.id), { replace: false });
      return;
    }
    setStepping(edge);
    if (edge === "first") lists.next();
    else lists.previous();
  };
  useEffect(() => {
    if (stepping === undefined || lists.view.busy || rows === undefined) return;
    const target = stepping === "first" ? rows[0] : rows.at(-1);
    setStepping(undefined);
    if (target !== undefined) go(recordPath(target.id), { replace: false });
  });

  // The read mark of an opened record reads the reader's unread threads of the issue once
  // (`useMarkThreadRead`, R9, R15). From the first record opened the view watches that read
  // itself, as long as Threads stays open, so each mark that lands, and each event that moves
  // it, reads it again at once, while a record is open or not, and the next record opened
  // finds it fresh and sends no read of its own.
  const human = useIsHuman(EVENT_FRESH);
  const [marking, setMarking] = useState(false);
  if (opened !== undefined && !marking) setMarking(true);
  useQuery({
    ...myRepliesOwnerQuery({ issue: issue.key }),
    ...EVENT_FRESH,
    enabled: marking && human,
  });
  const backToList = () => {
    if (newThread) setNewThread(false);
    if (record !== undefined) go(listPath, { replace: false });
  };
  useKeymap("issue", [
    {
      // R12: Escape with no caret in a box closes the record, or New thread, and returns to the
      // list. With the caret in a box the record takes the caret out first (`OpenedRecord`), and
      // a menu, a dialog or Details takes the press before the page does. The registry reads a
      // list's trigger as a field (`isEditableTarget`), so the binding takes the press there too,
      // and its `when` says where: on a closed trigger it leaves, as New thread's chooser asks
      // (content NEW-20).
      effect: "moves the reader",
      id: "threads-close-record",
      inEditable: true,
      keys: "Escape",
      label: THREADS_WORDS.close_record,
      palette: false,
      run: backToList,
      when: () => (record !== undefined || newThread) && !keepsEscape(document.activeElement),
    },
  ]);
  // What a control of the list changes, written into the address, and nothing where the address
  // already says it: a press of the choice that is on names it where the address named none
  // (content CH-5) and writes nothing where it names it.
  const change = (next: ListChange) => {
    const to = buildIssuePath({ ...threads, ...next });
    if (to !== buildIssuePath(threads)) go(to);
  };
  const openNewThread = () => {
    setNewThread(true);
    if (record !== undefined) go(listPath, { replace: false });
  };

  const main =
    record !== undefined ? (
      opened !== undefined ? (
        // One record at a time: another record opened starts with no box of the last one open.
        <OpenedRecord
          focus={focus}
          issue={issue}
          key={opened.id}
          marks={lists.marks}
          record={opened}
          thread={thread}
        />
      ) : lookup.kind === "missing" ? (
        <RecordStateFrame state="missing">
          <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
            {ANSWER_LINES.threads_not_found}
          </p>
        </RecordStateFrame>
      ) : lookup.kind === "failed" ? (
        <RecordStateFrame state="failed">
          {/* A read Retry sends makes the lookup reading again, so the line is never drawn busy. */}
          <FailedReadLine
            controlClassName={THREADS_CONTROL}
            inlineAction
            message={ANSWER_LINES.threads_record_unreadable}
            onRetry={lookup.retry}
            retrying={false}
          />
        </RecordStateFrame>
      ) : (
        <RecordStateFrame state="loading">
          <p className={`text-sm ${pageMutedText}`} role="status" {...pageChrome}>
            {THREADS_WORDS.loading_record}
          </p>
        </RecordStateFrame>
      )
    ) : newThread ? (
      <NewThread
        issue={issue}
        onSent={(sent) => {
          // A message is drawn from Dispatch's answer until a page holds it; a post's thread is
          // in the comment pages its box reads again.
          if (sent.kind === "message") setSent(sent.message);
          go(recordPath(sent.kind === "message" ? sent.message.id : sent.id), { replace: false });
        }}
      />
    ) : null;
  const listColumn = (
    <ThreadList
      current={record ?? lastOpened}
      issue={issue}
      lists={lists}
      onChange={change}
      onNewThread={openNewThread}
      route={list}
      scroll={oneColumn ? listScroll : undefined}
      split={split}
      view={view}
    />
  );
  // Each column keeps its place in the tree whichever layout stands, so a record, its boxes and
  // the list's own state stay mounted as the column crosses 1,304 px.
  const strip = (
    <div className={PINNED_STRIP} data-thread-strip="">
      <div className={STRIP_LINE}>
        {/* The back mark stands centred in the kind mark's 20 px slot, as the card's head draws
            its kind glyph, and the slot's 8 px gap puts the words on the card's 28 px named
            indent, where its kind word stands. */}
        <button
          className={`${STRIP_CONTROL} -ml-2 gap-2`}
          onClick={backToList}
          type="button"
          {...pageChrome}
        >
          <span className="grid w-5 shrink-0 place-items-center">
            <BackIcon />
          </span>
          {THREADS_WORDS.back_to_list}
        </button>
        <span className="flex-1" />
        {record === undefined ? null : (
          <>
            <button
              aria-disabled={previous === undefined}
              className={STRIP_STEP}
              onClick={() => stepTo(previous, "last")}
              type="button"
              {...pageChrome}
            >
              <ChevronUpIcon />
              <span className="max-md:sr-only">{THREADS_WORDS.previous_thread}</span>
            </button>
            <button
              aria-disabled={next === undefined}
              className={`${STRIP_STEP} -mr-2 max-md:mr-0`}
              onClick={() => stepTo(next, "first")}
              type="button"
              {...pageChrome}
            >
              <ChevronDownIcon />
              <span className="max-md:sr-only">{THREADS_WORDS.next_thread}</span>
            </button>
          </>
        )}
      </div>
    </div>
  );
  return (
    <section aria-label={PRESET_NAMES.threads} className="w-full min-w-0" ref={root}>
      <div
        className={split ? "grid w-full min-w-0" : "w-full min-w-0"}
        ref={splitBox}
        style={
          split
            ? { gridTemplateColumns: columnTemplate(listWidth, splitOf), height: splitHeight }
            : undefined
        }
      >
        {split || !open ? listColumn : null}
        {split ? (
          <PaneDivider
            onReset={() => setKeptWidth(undefined)}
            onWidthChange={setKeptWidth}
            split={splitOf}
            width={listWidth}
          />
        ) : null}
        {open ? (
          <div
            className={
              split
                ? `flex min-h-0 min-w-0 flex-col gap-3 overflow-x-hidden overflow-y-auto overscroll-contain pb-6 pl-2 ${SPLIT_PINNED_HEADS}`
                : "flex min-w-0 flex-col gap-3 pb-6"
            }
            data-thread-main=""
            id={split ? THREADS_SPLIT.pane : undefined}
            onFocusCapture={(event) => {
              if (split && event.target.getAttribute("data-thread-entry") === focus) {
                setFocusNotice((notice) => notice + 1);
              }
            }}
            ref={recordColumn}
          >
            {split ? null : strip}
            {main}
          </div>
        ) : null}
      </div>
    </section>
  );
}
