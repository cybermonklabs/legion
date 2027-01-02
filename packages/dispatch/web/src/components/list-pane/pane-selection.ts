import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { placeInView } from "../../features/doc/readers-place";
import { answerDraft } from "../../features/inbox/answer-drafts";
import { type InboxEntryState, inboxEntryState } from "../../features/inbox/entry-state";
import { EMPTY_ATTRIBUTE, ROW_ATTRIBUTE, ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { takesText } from "../../features/shell/keymap";
import { focusOnDocument } from "../../features/shell/roving";
import { holdThroughOwnBack } from "../../features/shell/typing-hold";
import { useHistoryEntry } from "../../lib/page-address";
import { focusLost, focusOwnStop, scrollToNearest } from "../focus-place";
import type { LandingTarget } from "../SelectionBar";
import { useKeepStart } from "./keep-start";
import { keptRowAmong } from "./kept-rows";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import {
  type KeepBegun,
  type ListRow,
  type Neighbours,
  type PlacedRow,
  useSelectionPlace,
} from "./selection-place";

export type SelectMode = "column-default" | "push" | "replace";

export interface ListAddress {
  readonly automatic: boolean;
  readonly item: string | undefined;
  readonly overList: boolean;
  readonly write: (id: string | undefined, how: SelectMode) => void;
}

type AddressReading = "answered" | "listed" | "unlisted";

const EMPTY_SELECTOR = `[${EMPTY_ATTRIBUTE}]`;

const READING_VIEW_SELECTOR = '[data-testid="inbox-reading-view"][data-inbox-reading-row]';

type HandOffTarget = string | null;

interface HandOff {
  readonly acted: ReadonlySet<string>;
  readonly target: HandOffTarget;
  readonly focused: Element | null;
  readonly selected: string | undefined;
}

function itemAfter<Row extends ListRow>(
  drawn: readonly PlacedRow<Row>[],
  acted: ReadonlySet<string>,
  idOf: (row: Row) => string
): string | undefined {
  let after: string | undefined;
  let foundActed = false;
  for (let index = drawn.length - 1; index >= 0; index -= 1) {
    const placed = drawn[index];
    if (placed === undefined) continue;
    const id = idOf(placed.row);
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

export interface PaneSelectionOptions<Row extends ListRow> {
  address: ListAddress;
  answerRecorded: (id: string) => boolean;
  bulkSnoozing: ReadonlySet<string>;
  candidates: readonly Row[];
  changeUnderWay: (row: Row) => boolean;
  columns: boolean;
  drawUndrawnRow: (id: string, land: (row: HTMLElement) => void) => () => void;
  focusUndrawnRow: (id: string) => boolean;
  idOf: (row: Row) => string;
  leftByReader: (id: string) => boolean;
  readerTook: (id: string) => boolean;
  listRef: RefObject<HTMLElement | null>;
  listScroller: RefObject<HTMLElement | null>;
  onOpenRowLeft: (id: string) => void;
  ownSendLanded: (id: string) => boolean;
  ownSendHeld: (row: Row) => boolean;
  openFoldedBand: (key: string) => void;
  opensUnlisted: boolean;
  pane: boolean;
  placeKeptAtBack?: () => boolean;
  presented: RefObject<readonly PlacedRow<Row>[]>;
  region: RefObject<HTMLElement | null>;
  replyUnderWay: (row: Row) => boolean;
  rowsReady: boolean;
  snoozeRefused: (id: string) => boolean;
  snoozing: ReadonlySet<string>;
  stillListed?: (id: string) => boolean;
}

export interface PaneSelection<Row extends ListRow> {
  close: () => void;
  id: string | undefined;
  paneId: string | undefined;
  selectByKey: (id: string) => void;
  open: (id: string) => void;
  openUnlisted: (id: string) => void;
  select: (id: string | undefined) => void;
  selectedNow: RefObject<string | undefined>;
  neighbour: (delta: 1 | -1, from?: string) => string | undefined;
  selectedRow: () => HTMLElement | null;
  showing: (listed: readonly PlacedRow<Row>[]) => Row | undefined;
  retained: () => Row | undefined;
  retainedRow: (id: string) => Row | undefined;
  keepBegun: (id: string) => KeepBegun | undefined;
  keptForWriting: () => boolean;
  nextAfterSelected: () => string | undefined;
  dismissFromBar: (ids: readonly string[], dismiss: () => void) => void;
  snoozeFromBar: (ids: readonly string[], snooze: () => void) => void;
  settleBarSnooze: () => void;
  takeHandOff: () => LandingTarget | undefined;
}

export function usePaneSelection<Row extends ListRow>({
  address,
  answerRecorded,
  bulkSnoozing,
  candidates,
  changeUnderWay,
  columns,
  drawUndrawnRow,
  focusUndrawnRow,
  idOf,
  leftByReader,
  readerTook,
  listRef,
  listScroller,
  onOpenRowLeft,
  openFoldedBand,
  opensUnlisted,
  ownSendLanded,
  ownSendHeld,
  pane,
  placeKeptAtBack = () => false,
  presented,
  region,
  replyUnderWay,
  rowsReady,
  snoozeRefused,
  snoozing,
  stillListed = () => false,
}: PaneSelectionOptions<Row>): PaneSelection<Row> {
  const historyEntry = useHistoryEntry();
  const [picked, setPicked] = useState<{ id: string | undefined; entry?: string }>({
    id: undefined,
  });
  const stepOnEntry = picked.entry === historyEntry.key;
  const abandonedStep = picked.entry !== undefined && !stepOnEntry;
  const selectedId = abandonedStep ? address.item : picked.id;
  const setSelectedId = (id: string | undefined) =>
    setPicked((current) => (current.entry === undefined && current.id === id ? current : { id }));
  const selectedNow = useRef<string | undefined>(undefined);
  selectedNow.current = selectedId;
  const shownItem = useRef<string | undefined>(undefined);
  const unlisted = useRef<string | undefined>(undefined);

  const listedRows = useRef<readonly PlacedRow<Row>[]>([]);
  const paneSubject = useRef<
    { row: Row; kept: boolean; keptForWriting: boolean; writing: boolean } | undefined
  >(undefined);
  const keepBegun = useKeepStart(
    () => (paneSubject.current?.kept === true ? paneSubject.current.row : undefined),
    idOf
  );
  const {
    movedSelected,
    neighbourOfSelected,
    nextAfterSelected,
    notePlace,
    placeOfSelected,
    stoodAt,
  } = useSelectionPlace(presented, selectedId, keepBegun, idOf);
  const revealNext = useRef(true);

  const leaving = useRef<string | undefined>(undefined);
  const pageLeft = useRef(false);
  const listAnswered = useRef(false);

  const onPage = useRef(true);
  useLayoutEffect(() => {
    onPage.current = true;
    return () => {
      onPage.current = false;
    };
  }, []);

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
    if (!onPage.current) return;
    shownItem.current = id;
    address.write(id, mode);
  };

  const leaveView = (by: "page" | "reader" = "reader"): void => {
    if (!onPage.current) return;
    pageLeft.current = by === "page";
    if (!address.overList) {
      select(undefined);
      return;
    }
    if (leaving.current !== historyEntry.key) {
      leaving.current = historyEntry.key;
      if (by === "page") holdThroughOwnBack();
      historyEntry.back();
    }
  };

  const neighbour = (delta: 1 | -1, from = selectedId): string | undefined => {
    const visible = presented.current;
    const at = visible.findIndex((placed) => idOf(placed.row) === from);
    if (at !== -1) {
      const next = visible[at + delta];
      return next === undefined ? undefined : idOf(next.row);
    }
    const stood = stoodAt(visible);
    const next =
      stood === -1
        ? visible[delta === 1 ? 0 : visible.length - 1]
        : visible[delta === 1 ? stood : stood - 1];
    return next === undefined ? undefined : idOf(next.row);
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

  const openId = openInLayout(
    selectedId,
    columns,
    address.automatic ? { inboxDefaultPick: true } : {}
  );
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
    presented.current.some((placed) => acted.has(idOf(placed.row)));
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
    if (drawsAny(acted)) return itemAfter(visible, acted, idOf) ?? null;
    if (!onShownRow() || selectedNow.current === undefined || !acted.has(selectedNow.current)) {
      return visible.length === 0 ? null : undefined;
    }
    const next = nextAfterSelected();
    if (next !== undefined && visible.some((placed) => idOf(placed.row) === next)) return next;
    const first = visible[0];
    return first === undefined ? null : idOf(first.row);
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
        target: itemAfter(presented.current, acted, idOf) ?? null,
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
        presented.current.some((placed) => idOf(placed.row) === began.target))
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

  const paneRow = (listed: Row | undefined): Row | undefined => {
    const subject = paneSubject.current;
    if (!pane || paneId === undefined) {
      paneSubject.current = undefined;
      return undefined;
    }
    if (listed !== undefined) {
      paneSubject.current = { kept: false, keptForWriting: false, row: listed, writing: false };
      return listed;
    }
    if (subject === undefined || idOf(subject.row) !== paneId) {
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
    const row = candidates.find((candidate) => idOf(candidate) === paneId) ?? subject.row;
    paneSubject.current = kept ? { kept: true, keptForWriting, row, writing } : undefined;
    return kept ? row : undefined;
  };

  const showing = (listed: readonly PlacedRow<Row>[]): Row | undefined => {
    listedRows.current = listed;
    listAnswered.current = true;
    const visible = presented.current;
    notePlace(selectedId !== undefined && (snoozing.has(selectedId) || bulkSnoozing.size !== 0));
    return paneRow(visible.find(({ row }) => idOf(row) === paneId)?.row);
  };

  const handedTo = (): string | undefined =>
    selectedId === undefined
      ? undefined
      : (begun.current.find((handOff) => handOff.acted.has(selectedId))?.target ?? undefined);

  const readAddress = (visible: readonly PlacedRow<Row>[]): AddressReading => {
    if (address.item === shownItem.current) return "answered";
    shownItem.current = address.item;
    const wanted = listedRows.current.find((placed) => idOf(placed.row) === address.item);
    if (wanted === undefined) return "unlisted";
    const id = idOf(wanted.row);
    revealNext.current = true;
    setSelectedId(id);
    if (!shown(visible, id, idOf)) openFoldedBand(wanted.group);
    return "listed";
  };

  const keepsUnlisted = (visible: readonly PlacedRow<Row>[]): boolean => {
    const id = unlisted.current;
    if (id === undefined) return false;
    if (id !== selectedId || id !== address.item || shown(visible, id, idOf)) {
      unlisted.current = undefined;
      return false;
    }
    shownItem.current = id;
    return true;
  };

  const takeUnlisted = (visible: readonly PlacedRow<Row>[]): boolean => {
    if (keepsUnlisted(visible)) return true;
    const id = address.item;
    if (!opensUnlisted || id === undefined || (address.automatic && stillListed(id))) return false;
    if (id === shownItem.current && id !== selectedId) return false;
    if (listedRows.current.some((placed) => idOf(placed.row) === id)) return false;
    shownItem.current = id;
    unlisted.current = id;
    revealNext.current = true;
    setSelectedId(id);
    return true;
  };

  const settleBesideList = (): void => {
    if (takeUnlisted(presented.current)) return;
    if (listedRows.current.length === 0) {
      if (
        selectedId !== undefined &&
        (ownSendLanded(selectedId) ||
          (paneSubject.current?.kept !== true &&
            !candidates.some((row) => idOf(row) === selectedId) &&
            !(opensUnlisted && stillListed(selectedId))))
      ) {
        select(undefined);
      }
      return;
    }
    const visible = presented.current;
    const reading = readAddress(visible);
    if (reading === "listed") return;
    const top = visible[0];
    if (
      reading === "unlisted" &&
      address.item === undefined &&
      historyEntry.navigationType === "POP" &&
      top !== undefined
    ) {
      select(idOf(top.row), "column-default");
      revealNext.current = false;
      return;
    }
    if (shown(visible, selectedId, idOf)) {
      if (selectedId !== address.item && (!stepOnEntry || paneId === selectedId)) {
        writeAddress(selectedId);
      }
      return;
    }
    if (paneSubject.current?.kept === true) return;
    const pressed = handedTo();
    const carried = pressed ?? movedSelected();
    const next = carried ?? neighbourOfSelected();
    if (shown(visible, next, idOf)) {
      const automatic = carried === undefined || address.automatic;
      select(next, automatic ? "column-default" : "replace");
      revealNext.current = false;
      if (pressed !== undefined && next === pressed) selectedByHandOff.current = pressed;
      return;
    }
    const kept =
      historyEntry.navigationType === "POP"
        ? keptRowAmong(historyEntry.key, (id) => shown(visible, id, idOf))
        : undefined;
    select(kept ?? (top === undefined ? undefined : idOf(top.row)), "column-default");
    revealNext.current = false;
  };

  const settleReadingView = (): void => {
    if (address.item === undefined) {
      shownItem.current = undefined;
      if (selectedId !== undefined) setSelectedId(undefined);
      return;
    }
    if (address.automatic) {
      leaveView("page");
      return;
    }
    if (takeUnlisted(presented.current)) return;
    if (listedRows.current.length === 0) {
      if (listAnswered.current && paneSubject.current?.kept !== true) {
        if (selectedId !== undefined && !leftByReader(selectedId) && !readerTook(selectedId)) {
          dropStrandedCaret();
          onOpenRowLeft(selectedId);
        }
        leaveView("page");
      }
      return;
    }
    const visible = presented.current;
    if (readAddress(visible) === "listed") return;
    if (shown(visible, selectedId, idOf)) {
      if (selectedId !== address.item) select(selectedId);
      return;
    }
    if (paneSubject.current?.kept === true) return;
    const handOff = readingHandOff.current;
    if (selectedId !== undefined && handOff?.acted.has(selectedId) === true) {
      readingHandOff.current = undefined;
      if (handOff.target !== null && shown(visible, handOff.target, idOf)) {
        select(handOff.target);
        return;
      }
    }
    const moved = movedSelected();
    if (moved !== undefined && shown(visible, moved, idOf)) {
      select(moved);
      return;
    }
    if (selectedId !== undefined && !leftByReader(selectedId) && !readerTook(selectedId)) {
      dropStrandedCaret();
      onOpenRowLeft(selectedId);
      leaveView("page");
      return;
    }
    const next = handedTo() ?? nextAfterSelected();
    if (shown(visible, next, idOf)) {
      select(next);
      return;
    }
    leaveView("page");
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

  const focusListed = (id: string): boolean => {
    const row = rowElement(id);
    if (row === null) return focusUndrawnRow(id);
    row.focus({ preventScroll: true });
    placeInView(row, { block: "center" });
    return true;
  };
  const lastSelected = useRef<
    { readonly id: string; readonly place: Neighbours | undefined } | undefined
  >(undefined);
  useLayoutEffect(() => {
    const last = lastSelected.current;
    lastSelected.current =
      columns || openId === undefined ? undefined : { id: openId, place: placeOfSelected() };
    if (!pane || columns || last === undefined || selectedId !== undefined) {
      return;
    }
    const byPage = pageLeft.current;
    pageLeft.current = false;
    if (placeKeptAtBack()) return;
    if (focusTo.current?.acted.has(last.id) === true) return;
    if (answerRecorded(last.id)) return;
    if (focusListed(last.id) || byPage || last.place === undefined || !focusLost()) return;
    const visible = presented.current;
    const at = stoodAt(visible, last.place);
    const standing = visible[at] ?? visible[at - 1];
    if (standing !== undefined && focusListed(idOf(standing.row))) return;
    if (listScroller.current !== null) focusOwnStop(listScroller.current);
  });

  useEffect(() => () => landedWatch.current?.abort(), []);

  return {
    close: () => leaveView(),
    dismissFromBar,
    id: openId,
    paneId,
    neighbour,
    nextAfterSelected,
    open: (id) => select(id, columns ? "replace" : "push"),
    openUnlisted: (id) => {
      unlisted.current = id;
      select(id, columns ? "replace" : "push");
    },
    retained: () => paneSubject.current?.row,
    retainedRow: (id) => {
      const row = paneSubject.current?.row;
      return row !== undefined && idOf(row) === id ? row : undefined;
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

function shown<Row extends ListRow>(
  visible: readonly PlacedRow<Row>[],
  id: string | undefined,
  idOf: (row: Row) => string
): boolean {
  return visible.some((placed) => idOf(placed.row) === id);
}

export function pickEntry(
  automatic: boolean,
  viewer: string | undefined,
  overList?: true
): InboxEntryState {
  return inboxEntryState({
    inboxDefaultPick: automatic,
    inboxDefaultPickFor: viewer,
    inboxOverList: overList,
  });
}

export function openInLayout<T>(
  id: T | undefined,
  columns: boolean,
  entry: InboxEntryState
): T | undefined {
  return columns || entry.inboxDefaultPick !== true ? id : undefined;
}
