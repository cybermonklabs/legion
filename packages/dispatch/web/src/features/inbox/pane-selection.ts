import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { focusLost, scrollToNearest } from "../../components/focus-place";
import type { LandingTarget } from "../../components/SelectionBar";
import { useAddressNavigate, useHistoryEntry } from "../../lib/page-address";
import { placeInView } from "../doc/readers-place";
import { takesText } from "../shell/keymap";
import { focusOnDocument } from "../shell/roving";
import { answerDraft } from "./answer-drafts";
import { type InboxEntryState, inboxEntryState } from "./entry-state";
import { buildInboxPath, type InboxRoute } from "./inbox-route";
import { EMPTY_ATTRIBUTE, ROW_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";
import { type KeepBegun, useKeepStart } from "./keep-start";
import { type InboxListRow, rowId } from "./list-row";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { type PlacedRow, useSelectionPlace } from "./selection-place";

type SelectMode = "column-default" | "push" | "replace";

type AddressReading = "answered" | "listed" | "unlisted";

const EMPTY_SELECTOR = `[${EMPTY_ATTRIBUTE}]`;

const READING_VIEW_SELECTOR = "[data-inbox-reading-row]";

type HandOffTarget = string | null;

interface HandOff {
  readonly acted: ReadonlySet<string>;
  readonly target: HandOffTarget;
  readonly focused: Element | null;
  readonly selected: string | undefined;
}

function itemAfter(drawn: readonly PlacedRow[], acted: ReadonlySet<string>): string | undefined {
  let after: string | undefined;
  let foundActed = false;
  for (let index = drawn.length - 1; index >= 0; index -= 1) {
    const placed = drawn[index];
    if (placed === undefined) continue;
    const id = rowId(placed.row);
    if (acted.has(id)) {
      if (after !== undefined) return after;
      foundActed = true;
    } else {
      if (foundActed) return id;
      after = id;
    }
  }
  return undefined;
}

function dropStrandedCaret(): void {
  if (!focusLost()) return;
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0 || !selection.isCollapsed) return;
  const node = selection.getRangeAt(0).startContainer;
  const element = node instanceof Element ? node : node.parentElement;
  if (element !== null && takesText(element)) return;
  selection.removeAllRanges();
}

export interface PaneSelectionOptions {
  /** Whether the reader's answer has been recorded, even before the Inbox read removes it. */
  answerRecorded: (id: string) => boolean;
  bulkSnoozing: ReadonlySet<string>;
  candidates: readonly InboxListRow[];
  changeUnderWay: (row: InboxListRow) => boolean;
  columns: boolean;
  drawUndrawnRow: (id: string, land: (row: HTMLElement) => void) => () => void;
  filter: InboxRoute;
  focusUndrawnRow: (id: string) => boolean;
  leftByReader: (id: string) => boolean;
  /** Whether the reader's act took the row with this id (`readerTook` in `Inbox.tsx`): the
   *  Inbox's one answer, which the reading view reads beside `leftByReader` to hand the view on
   *  rather than say the row left. */
  readerTook: (id: string) => boolean;
  listRef: RefObject<HTMLElement | null>;
  onOpenRowLeft: (id: string) => void;
  ownSendLanded: (id: string) => boolean;
  ownSendHeld: (row: InboxListRow) => boolean;
  openFoldedBand: (key: string) => void;
  pane: boolean;
  presented: RefObject<readonly PlacedRow[]>;
  region: RefObject<HTMLElement | null>;
  replyUnderWay: (row: InboxListRow) => boolean;
  rowsReady: boolean;
  snoozeRefused: (id: string) => boolean;
  snoozing: ReadonlySet<string>;
}

export interface PaneSelection {
  close: () => void;
  id: string | undefined;
  paneId: string | undefined;
  selectByKey: (id: string) => void;
  open: (id: string) => void;
  select: (id: string | undefined) => void;
  selectedNow: RefObject<string | undefined>;
  neighbour: (delta: 1 | -1, from?: string) => string | undefined;
  selectedRow: () => HTMLElement | null;
  showing: (listed: readonly PlacedRow[]) => InboxListRow | undefined;
  retained: () => InboxListRow | undefined;
  /** The row the column shows, as the Inbox last held it, if it has this id: a row the column
   *  keeps past the list included; undefined otherwise. */
  retainedRow: (id: string) => InboxListRow | undefined;
  /** Where the column began keeping the row with this id past the list (`useKeepStart`), while
   *  it keeps the row and in the commit that ends that keep; undefined otherwise. */
  keepBegun: (id: string) => KeepBegun | undefined;
  keptForWriting: () => boolean;
  /** Where the selection goes when the row it is on leaves the bands: the row below where that
   *  one stood, else the row above it, read off the list as it stood while it still held it, else,
   *  where it stood alone, the first other row the list draws now, which stands at its place. */
  nextAfterSelected: () => string | undefined;
  dismissFromBar: (ids: readonly string[], dismiss: () => void) => void;
  snoozeFromBar: (ids: readonly string[], snooze: () => void) => void;
  settleBarSnooze: () => void;
  takeHandOff: () => LandingTarget | undefined;
}

export function usePaneSelection({
  answerRecorded,
  bulkSnoozing,
  candidates,
  changeUnderWay,
  columns,
  drawUndrawnRow,
  filter,
  focusUndrawnRow,
  leftByReader,
  readerTook,
  listRef,
  onOpenRowLeft,
  openFoldedBand,
  ownSendLanded,
  ownSendHeld,
  pane,
  presented,
  region,
  replyUnderWay,
  rowsReady,
  snoozeRefused,
  snoozing,
}: PaneSelectionOptions): PaneSelection {
  const go = useAddressNavigate();
  const historyEntry = useHistoryEntry();
  const entry = inboxEntryState(historyEntry.state);
  const [picked, setPicked] = useState<{ id: string | undefined; entry?: string }>({
    id: undefined,
  });
  const stepOnEntry = picked.entry === historyEntry.key;
  const abandonedStep = picked.entry !== undefined && !stepOnEntry;
  const selectedId = abandonedStep ? filter.item : picked.id;
  const setSelectedId = (id: string | undefined) =>
    setPicked((current) => (current.entry === undefined && current.id === id ? current : { id }));
  const selectedNow = useRef<string | undefined>(undefined);
  selectedNow.current = selectedId;
  const shownItem = useRef<string | undefined>(undefined);

  const listedRows = useRef<readonly PlacedRow[]>([]);
  const paneSubject = useRef<
    { row: InboxListRow; kept: boolean; keptForWriting: boolean; writing: boolean } | undefined
  >(undefined);
  // Declared before the settling effect below, which can let the kept row go and reads the start
  // of its keep for it (`readerTook` in `Inbox.tsx`).
  const keepBegun = useKeepStart(() =>
    paneSubject.current?.kept === true ? paneSubject.current.row : undefined
  );
  const { movedSelected, neighbourOfSelected, nextAfterSelected, notePlace, stoodAt } =
    useSelectionPlace(presented, selectedId, keepBegun);
  const revealNext = useRef(true);

  const leaving = useRef<string | undefined>(undefined);
  const listAnswered = useRef(false);

  const select = (id: string | undefined, mode: SelectMode = "replace"): void => {
    revealNext.current = true;
    setSelectedId(id);
    selectedNow.current = id;
    writeAddress(id, mode);
  };
  const selectByKey = (id: string) => {
    revealNext.current = true;
    selectedNow.current = id;
    setPicked({ entry: historyEntry.key, id });
  };
  const writeAddress = (id: string | undefined, mode: SelectMode = "replace") => {
    shownItem.current = id;
    const written: InboxEntryState =
      mode === "push"
        ? { inboxOverList: true }
        : id === undefined
          ? {}
          : inboxEntryState({
              inboxDefaultPick: mode === "column-default",
              inboxOverList: entry.inboxOverList,
            });
    if (
      id === filter.item &&
      written.inboxDefaultPick === entry.inboxDefaultPick &&
      written.inboxOverList === entry.inboxOverList
    ) {
      return;
    }
    go(buildInboxPath({ ...filter, item: id }), {
      replace: mode !== "push",
      state: Object.keys(written).length === 0 ? undefined : written,
    });
  };

  const leaveView = (): void => {
    if (entry.inboxOverList !== true) {
      select(undefined);
      return;
    }
    if (leaving.current !== historyEntry.key) {
      leaving.current = historyEntry.key;
      historyEntry.back();
    }
  };

  const neighbour = (delta: 1 | -1, from = selectedId): string | undefined => {
    const visible = presented.current;
    const at = visible.findIndex((placed) => rowId(placed.row) === from);
    if (at !== -1) {
      const next = visible[at + delta];
      return next === undefined ? undefined : rowId(next.row);
    }
    // The column is holding a row past the list (their unsent answer, or a reply under way), so
    // there is no row to step from: the step runs from the place that row held rather than from
    // the top of the list.
    const stood = stoodAt(visible);
    const next =
      stood === -1
        ? visible[delta === 1 ? 0 : visible.length - 1]
        : visible[delta === 1 ? stood : stood - 1];
    return next === undefined ? undefined : rowId(next.row);
  };

  const rowElement = useCallback(
    (id: string): HTMLElement | null =>
      listRef.current?.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`) ?? null,
    [listRef]
  );
  const selectedRow = useCallback(
    () => (selectedId === undefined ? null : rowElement(selectedId)),
    [rowElement, selectedId]
  );

  const openId = columns || entry.inboxDefaultPick !== true ? selectedId : undefined;
  const shownPane = useRef<string | undefined>(undefined);
  const paneId = columns && stepOnEntry ? shownPane.current : openId;
  useLayoutEffect(() => {
    shownPane.current = paneId;
  }, [paneId]);
  useLayoutEffect(() => {
    if (!columns || !stepOnEntry || selectedId === paneId) return;
    const promote = () => {
      flushSync(() => {
        setPicked((current) => (current === picked ? { id: current.id } : current));
      });
    };
    const scheduler = (
      window as Window & {
        scheduler?: {
          postTask(
            task: () => void,
            options: { priority: "user-blocking"; signal: AbortSignal }
          ): Promise<void>;
        };
      }
    ).scheduler;
    if (scheduler === undefined) {
      const timer = window.setTimeout(promote, 0);
      return () => window.clearTimeout(timer);
    }
    const cancellation = new AbortController();
    void scheduler
      .postTask(promote, { priority: "user-blocking", signal: cancellation.signal })
      .catch((error: unknown) => {
        if (!cancellation.signal.aborted) reportError(error);
      });
    return () => cancellation.abort();
  }, [columns, paneId, picked, selectedId, stepOnEntry]);
  const onShownRow = (): boolean => pane && (columns || openId !== undefined);

  const begun = useRef<readonly HandOff[]>([]);
  const focusTo = useRef<HandOff | undefined>(undefined);
  const readingHandOff = useRef<HandOff | undefined>(undefined);
  const landedWatch = useRef<AbortController | undefined>(undefined);
  const barSnooze = useRef<readonly string[] | null>(null);
  const selectedByHandOff = useRef<string | undefined>(undefined);
  const drawsAny = (acted: ReadonlySet<string>): boolean =>
    presented.current.some((placed) => acted.has(rowId(placed.row)));
  const readingView = (): HTMLElement | null =>
    region.current?.querySelector<HTMLElement>(READING_VIEW_SELECTOR) ?? null;
  const targetElement = (target: HandOffTarget): HTMLElement | null => {
    const view = readingView();
    if (view !== null) {
      return target !== null && view.dataset.inboxReadingRow === target
        ? view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR)
        : null;
    }
    const selector =
      target === null ? EMPTY_SELECTOR : `[${ROW_ATTRIBUTE}="${CSS.escape(target)}"]`;
    return region.current?.querySelector<HTMLElement>(selector) ?? null;
  };
  const takeBegun = (ids: readonly string[]): HandOff | undefined => {
    const handOff =
      ids.length === 0
        ? undefined
        : begun.current.find((each) => ids.every((id) => each.acted.has(id)));
    if (handOff !== undefined) begun.current = begun.current.filter((each) => each !== handOff);
    return handOff;
  };
  const targetNow = (acted: ReadonlySet<string>): HandOffTarget | undefined => {
    const visible = presented.current;
    if (drawsAny(acted)) return itemAfter(visible, acted) ?? null;
    if (!onShownRow() || selectedNow.current === undefined || !acted.has(selectedNow.current)) {
      return visible.length === 0 ? null : undefined;
    }
    const next = nextAfterSelected();
    if (next !== undefined && visible.some((placed) => rowId(placed.row) === next)) return next;
    const first = visible[0];
    return first === undefined ? null : rowId(first.row);
  };
  const stillThere = (handOff: HandOff): boolean => {
    const { acted, target } = handOff;
    if (columns || (pane && handOff.selected !== undefined)) {
      const now = selectedNow.current;
      if (now === undefined) return target === null;
      return acted.has(now) || now === target || now === handOff.selected;
    }
    if (focusOnDocument()) return true;
    const active = document.activeElement;
    const row = active?.closest<HTMLElement>(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE);
    return (
      (row !== null && row !== undefined && (acted.has(row) || row === target)) ||
      (handOff.focused !== null && active === handOff.focused)
    );
  };

  const beginHandOff = (ids: readonly string[]): void => {
    const acted = new Set(ids);
    begun.current = [
      ...begun.current.filter((handOff) => !ids.some((id) => handOff.acted.has(id))),
      {
        acted,
        focused: document.activeElement,
        selected: onShownRow() ? selectedNow.current : undefined,
        target: itemAfter(presented.current, acted) ?? null,
      },
    ];
  };

  const landHandOff = (ids: readonly string[]): void => {
    const began = takeBegun(ids);
    const acted = new Set(ids);
    const target =
      began !== undefined &&
      began.acted.size === acted.size &&
      (began.target === null ||
        presented.current.some((placed) => rowId(placed.row) === began.target))
        ? began.target
        : targetNow(acted);
    if (target === undefined) return;
    const handOff: HandOff = {
      acted,
      focused: began?.focused ?? null,
      selected: began?.selected,
      target,
    };
    if (!stillThere(handOff)) return;
    const shownRow = onShownRow();
    if (!columns && openId !== undefined && drawsAny(acted)) {
      if (!acted.has(openId)) return;
      readingHandOff.current = handOff;
    } else if (shownRow && target !== null) {
      if (target !== selectedNow.current) {
        selectedByHandOff.current = target;
        select(target);
      }
    } else if (shownRow && !drawsAny(acted) && acted.has(selectedNow.current ?? "")) {
      if (columns) select(undefined);
      else leaveView();
    }
    focusTo.current = handOff;
    landedWatch.current?.abort();
    const watch = new AbortController();
    landedWatch.current = watch;
    const movedOn = () => {
      if (focusTo.current === handOff) focusTo.current = undefined;
      watch.abort();
    };
    document.addEventListener("keydown", movedOn, { capture: true, signal: watch.signal });
    document.addEventListener("pointerdown", movedOn, { capture: true, signal: watch.signal });
  };

  const dismissFromBar = (ids: readonly string[], dismiss: () => void): void => {
    if (ids.length === 0) return;
    beginHandOff(ids);
    dismiss();
    landHandOff(ids);
  };

  const snoozeFromBar = (ids: readonly string[], snooze: () => void): void => {
    if (ids.length === 0) return;
    beginHandOff(ids);
    barSnooze.current = ids;
    snooze();
  };

  const settleBarSnooze = (): void => {
    const ids = barSnooze.current;
    if (ids === null || ids.some((id) => bulkSnoozing.has(id))) return;
    barSnooze.current = null;
    const taken = ids.filter((id) => !snoozeRefused(id));
    if (taken.length === 0) {
      takeBegun(ids);
    } else {
      landHandOff(taken);
    }
  };

  const takeHandOff = (): LandingTarget | undefined => {
    const handOff = focusTo.current;
    if (handOff === undefined) return undefined;
    focusTo.current = undefined;
    landedWatch.current?.abort();
    const target: LandingTarget = () => targetElement(handOff.target);
    const id = handOff.target;
    if (id !== null && readingView() === null) {
      target.draw = (land) => drawUndrawnRow(id, land);
    }
    return target;
  };

  const paneRow = (listed: InboxListRow | undefined): InboxListRow | undefined => {
    const subject = paneSubject.current;
    if (!pane || paneId === undefined) {
      paneSubject.current = undefined;
      return undefined;
    }
    if (listed !== undefined) {
      paneSubject.current = { kept: false, keptForWriting: false, row: listed, writing: false };
      return listed;
    }
    if (subject === undefined || rowId(subject.row) !== paneId) {
      paneSubject.current = undefined;
      return undefined;
    }
    const writing =
      !ownSendLanded(paneId) &&
      (subject.writing ||
        (subject.row.kind === "ask" && answerDraft(paneId) !== "") ||
        ((subject.row.kind === "thread" || subject.row.kind === "answered") &&
          !leftByReader(paneId) &&
          replyUnderWay(subject.row)));
    const keptForWriting = writing || (!leftByReader(paneId) && changeUnderWay(subject.row));
    const kept = ownSendHeld(subject.row) || keptForWriting;
    const row = candidates.find((candidate) => rowId(candidate) === paneId) ?? subject.row;
    paneSubject.current = kept ? { kept: true, keptForWriting, row, writing } : undefined;
    return kept ? row : undefined;
  };

  const showing = (listed: readonly PlacedRow[]): InboxListRow | undefined => {
    listedRows.current = listed;
    listAnswered.current = true;
    const visible = presented.current;
    notePlace(selectedId !== undefined && (snoozing.has(selectedId) || bulkSnoozing.size !== 0));
    return paneRow(visible.find(({ row }) => rowId(row) === paneId)?.row);
  };

  const handedTo = (): string | undefined =>
    selectedId === undefined
      ? undefined
      : (begun.current.find((handOff) => handOff.acted.has(selectedId))?.target ?? undefined);

  const readAddress = (visible: readonly PlacedRow[]): AddressReading => {
    if (filter.item === shownItem.current) return "answered";
    shownItem.current = filter.item;
    const wanted = listedRows.current.find((placed) => rowId(placed.row) === filter.item);
    if (wanted === undefined) return "unlisted";
    const id = rowId(wanted.row);
    revealNext.current = true;
    setSelectedId(id);
    if (!shown(visible, id)) openFoldedBand(wanted.group);
    return "listed";
  };

  const settleBesideList = (): void => {
    if (listedRows.current.length === 0) {
      if (
        selectedId !== undefined &&
        (ownSendLanded(selectedId) ||
          (paneSubject.current?.kept !== true &&
            !candidates.some((row) => rowId(row) === selectedId)))
      ) {
        select(undefined);
      }
      return;
    }
    const visible = presented.current;
    const address = readAddress(visible);
    if (address === "listed") return;
    const top = visible[0];
    if (
      address === "unlisted" &&
      filter.item === undefined &&
      historyEntry.navigationType === "POP" &&
      top !== undefined
    ) {
      select(rowId(top.row), "column-default");
      revealNext.current = false;
      return;
    }
    if (shown(visible, selectedId)) {
      if (selectedId !== filter.item && (!stepOnEntry || paneId === selectedId)) {
        writeAddress(selectedId);
      }
      return;
    }
    if (paneSubject.current?.kept === true) return;
    const pressed = handedTo();
    // Where the row stood alone the column takes the first row as its own pick, below.
    const next = pressed ?? movedSelected() ?? neighbourOfSelected();
    if (shown(visible, next)) {
      select(next, entry.inboxDefaultPick === true ? "column-default" : "replace");
      revealNext.current = false;
      if (pressed !== undefined && next === pressed) selectedByHandOff.current = pressed;
      return;
    }
    select(top === undefined ? undefined : rowId(top.row), "column-default");
    revealNext.current = false;
  };

  /** Below the column's width the address is the selection: no `?item=` is the list, and a row
   *  the column picked by itself is not open either. An open row the reader took out of the list
   *  - by their own write, even one Dispatch refused (`leftByReader`), or by any act the Inbox
   *  counts as theirs (`readerTook`) - hands the view to where it was heading; one that leaves on
   *  its own brings the list back at its place, saying so; with nowhere to go the view gives way
   *  to the list. */
  const settleReadingView = (): void => {
    if (filter.item === undefined) {
      shownItem.current = undefined;
      if (selectedId !== undefined) setSelectedId(undefined);
      return;
    }
    if (entry.inboxDefaultPick === true) {
      leaveView();
      return;
    }
    if (listedRows.current.length === 0) {
      if (listAnswered.current && paneSubject.current?.kept !== true) {
        if (selectedId !== undefined && !leftByReader(selectedId) && !readerTook(selectedId)) {
          dropStrandedCaret();
          onOpenRowLeft(selectedId);
        }
        leaveView();
      }
      return;
    }
    const visible = presented.current;
    if (readAddress(visible) === "listed") return;
    if (shown(visible, selectedId)) {
      if (selectedId !== filter.item) select(selectedId);
      return;
    }
    if (paneSubject.current?.kept === true) return;
    const handOff = readingHandOff.current;
    if (selectedId !== undefined && handOff?.acted.has(selectedId) === true) {
      readingHandOff.current = undefined;
      if (handOff.target !== null && shown(visible, handOff.target)) {
        select(handOff.target);
        return;
      }
    }
    // A row whose ask the list draws under another id has moved, not left: the view follows it.
    const moved = movedSelected();
    if (moved !== undefined && shown(visible, moved)) {
      select(moved);
      return;
    }
    if (selectedId !== undefined && !leftByReader(selectedId) && !readerTook(selectedId)) {
      dropStrandedCaret();
      onOpenRowLeft(selectedId);
      leaveView();
      return;
    }
    const next = handedTo() ?? nextAfterSelected();
    if (shown(visible, next)) {
      select(next);
      return;
    }
    leaveView();
  };

  useLayoutEffect(() => {
    if (abandonedStep) setSelectedId(selectedId);
    if (!pane || !rowsReady) {
      return;
    }
    if (leaving.current !== undefined) {
      if (leaving.current === historyEntry.key) return;
      leaving.current = undefined;
    }
    if (columns) settleBesideList();
    else settleReadingView();
  });

  useEffect(() => {
    const reveal = revealNext.current;
    revealNext.current = true;
    const handed = selectedByHandOff.current;
    selectedByHandOff.current = undefined;
    if (!columns || paneId === undefined || paneId === handed) {
      return;
    }
    if (reveal) {
      const row = rowElement(paneId);
      if (row !== null) {
        scrollToNearest(row);
      } else {
        let cancelled = false;
        const abandon = drawUndrawnRow(paneId, (drawn) => {
          queueMicrotask(() => {
            if (!cancelled && drawn.isConnected) scrollToNearest(drawn);
          });
        });
        return () => {
          cancelled = true;
          abandon();
        };
      }
    }
  }, [columns, drawUndrawnRow, paneId, rowElement]);

  const lastSelected = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const left = lastSelected.current;
    lastSelected.current = columns ? undefined : openId;
    if (!pane || columns || left === undefined || selectedId !== undefined) {
      return;
    }
    if (focusTo.current?.acted.has(left) === true) return;
    // A recorded answer can close the reading view before its row leaves the list. Only
    // the Inbox's write hand-off places focus then; this return would focus the stale row.
    if (answerRecorded(left)) return;
    const row = rowElement(left);
    if (row === null) {
      focusUndrawnRow(left);
      return;
    }
    row.focus({ preventScroll: true });
    placeInView(row, { block: "center" });
  });

  useEffect(() => () => landedWatch.current?.abort(), []);

  return {
    close: leaveView,
    dismissFromBar,
    id: openId,
    paneId,
    neighbour,
    nextAfterSelected,
    open: (id) => select(id, columns ? "replace" : "push"),
    retained: () => paneSubject.current?.row,
    retainedRow: (id) => {
      const row = paneSubject.current?.row;
      return row !== undefined && rowId(row) === id ? row : undefined;
    },
    keepBegun,
    keptForWriting: () => paneSubject.current?.keptForWriting === true,
    select: (id) => (id === undefined && !columns ? leaveView() : select(id)),
    selectByKey,
    selectedNow,
    selectedRow,
    settleBarSnooze,
    showing,
    snoozeFromBar,
    takeHandOff,
  };
}

function shown(visible: readonly PlacedRow[], id: string | undefined): boolean {
  return visible.some((placed) => rowId(placed.row) === id);
}
