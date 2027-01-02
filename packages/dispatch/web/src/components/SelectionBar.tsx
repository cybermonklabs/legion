import { ToolbarButton } from "@legion/design/ui";
import {
  Fragment,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  type RefObject,
  type SyntheticEvent,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { useFloatEdges } from "../hooks/useColumnEdges";
import { useMediaQuery } from "../hooks/useDialog";
import { afterFootPass, footPassNow, useFootInset } from "../hooks/useFootInset";
import { MODIFIER_KEYS } from "../lib/modifier-keys";
import { focusOnDocument } from "../lib/roving";
import { card, dangerText, focusVisibleRing, textPrimaryOnCanvas } from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import {
  armAtRowMarks,
  armHandOff,
  armOnPress,
  causedByReader,
  focusedOutOfSight,
  focusNoScroll,
  focusOwnStop,
  landNearest,
  outOfSight,
  pressIsArmedOwn,
  pressMadeIn,
  pressOfWrite,
  pressOnRowMark,
  registerBarSelection,
  repeatTookFocusFrom,
  scrollToNearest,
  visibleMarkPoint,
  type WritePress,
  yieldMarkPressTo,
} from "./focus-place";
import { PanelTrigger } from "./PanelTrigger";
import { ROW_SELECTOR } from "./row-marker";
import { StepButton } from "./StepButton";

const MORE_SELECTION_ACTIONS = "More selection actions";

export interface SelectionOverflow {
  readonly contains: (element: Element) => boolean;
  readonly press: (selector: string, activate?: (button: HTMLElement) => void) => void;
}

export type SelectionBarPlace =
  | { readonly at: "lead" | "line" }
  | { readonly at: "overflow"; readonly close: () => void; readonly id: string };

interface SelectionBarPhone {
  readonly lead?: boolean;
  readonly overflowAction?: { readonly label: string; readonly run: () => void };
  readonly overflowActions?: readonly string[];
  readonly overflowRef?: RefObject<SelectionOverflow | null>;
}

type SelectionBarContent =
  | {
      readonly children: (place: SelectionBarPlace) => ReactNode;
      readonly phone?: SelectionBarPhone;
    }
  | {
      readonly children: ReactNode;
      readonly phone?: Pick<SelectionBarPhone, "overflowAction"> & {
        readonly [placed in Exclude<keyof SelectionBarPhone, "overflowAction">]?: undefined;
      };
    };

export type SelectionBarProps = SelectionBarContent & {
  readonly barRef?: RefObject<HTMLElement | null>;
  readonly count: number;
  readonly countAction?: {
    readonly label: string;
    readonly pending?: boolean;
    readonly run: () => void;
  };
  readonly label: string;
  readonly marked: () => readonly Element[];
  readonly notice?: string;
  readonly returnFocus?: () => HTMLElement | null;
  readonly roomProperty?: string;
  readonly rows?: () => readonly Element[];
  readonly size?: ControlSize;
  readonly state?: string;
};

export interface MarkedList {
  readonly order: () => readonly string[];
  readonly lastMarked: () => string | null;
  readonly shown: boolean;
  readonly control: (id: string) => HTMLElement | null;
  readonly row?: (id: string) => Element | null;
  readonly drawRow?: (id: string, onLand?: (mark: HTMLElement) => void) => () => void;
  readonly fit?: () => void;
  readonly leaving?: (id: string) => boolean;
  readonly head?: () => Element | null;
  readonly bar: () => Element | null;
  readonly list: () => HTMLElement | null;
  readonly pressRefused?: boolean;
  readonly takeHandOff?: () => LandingTarget | undefined;
}

export function useLastMarkedPlace(list: MarkedList): MarkedPlace {
  const before = useRef<readonly string[]>([]);
  const latest = useRef(list);
  latest.current = list;
  const owed = useRef<Owed | null>(null);
  const owedFocus = useRef<Element | null>(null);
  const answerAct = useRef<
    (
      last: string | null,
      from: Element | null,
      pressedOutsideRows: boolean,
      to: LandingTarget | undefined
    ) => void
  >(() => undefined);
  const drawn = useRef(false);
  const pending = useRef<(() => void) | null>(null);
  const leavingFocus = useRef<Element | null>(null);
  const leavingWatch = useRef<AbortController | null>(null);
  const left = useRef<{ readonly control: Element; readonly list: MarkedList } | null>(null);
  const forgetLeaving = useCallback(() => {
    leavingWatch.current?.abort();
    leavingWatch.current = null;
    leavingFocus.current = null;
    left.current = null;
  }, []);
  const forgetLeft = useCallback(() => {
    const gone = left.current;
    const live = latest.current;
    if (gone === null || gone.list === live || !live.shown) return;
    left.current = null;
    if (leavingFocus.current === gone.control) leavingFocus.current = null;
  }, []);
  const settle = useCallback(() => {
    const was = owed.current;
    owed.current = null;
    was?.unwatch();
    if (was?.kind === "drawing") was.abandon?.();
    pending.current?.();
    pending.current = null;
    forgetLeaving();
  }, [forgetLeaving]);
  useEffect(() => settle, [settle]);
  useLayoutEffect(() => {
    if (!list.shown) return;
    const last = list.lastMarked();
    if (last === null) return;
    const order = list.order();
    if (order.includes(last)) before.current = order;
  });
  const rememberLeaving = useCallback((live: MarkedList) => {
    if (leavingWatch.current === null) {
      const watch = new AbortController();
      leavingWatch.current = watch;
      const options = { capture: true, passive: true, signal: watch.signal };
      document.addEventListener(
        "focusin",
        (focus) => {
          const { target } = focus;
          leavingFocus.current =
            target instanceof Element && leavingRowOf(latest.current, target) !== null
              ? target
              : null;
        },
        options
      );
      let read: (() => void) | null = null;
      watch.signal.addEventListener("abort", () => read?.());
      const onAct = (event: Event) => {
        if (leavingFocus.current === null || !readerActed(event)) return;
        read?.();
        if (event.type === "pointerdown" && listRowOf(latest.current, event.target) === null) {
          leavingFocus.current = null;
          return;
        }
        read = afterAnswer(event, new AbortController(), (answered) => {
          read = null;
          if (answered && document.activeElement !== leavingFocus.current) {
            leavingFocus.current = null;
          }
        });
      };
      for (const kind of READER_ACTS) document.addEventListener(kind, onAct, options);
    }
    const focused = document.activeElement;
    if (leavingRowOf(live, focused) !== null) leavingFocus.current = focused;
    else if (!focusOnDocument()) leavingFocus.current = null;
    const remembered = leavingFocus.current;
    left.current = remembered?.isConnected === false ? { control: remembered, list: live } : null;
  }, []);
  const owe = useCallback(
    (next: OwedFor) => {
      settle();
      const acted = new AbortController();
      const entry: Owed = { ...next, unwatch: () => acted.abort() };
      const onAct = (event: Event) => {
        if (owed.current !== entry) return;
        if (!readerActed(event)) return;
        if (entry.kind === "own") entry.abandon();
        settle();
        const last = entry.kind === "own" ? entry.id : entry.kind === "place" ? entry.last : null;
        const to = entry.kind === "own" ? undefined : entry.to;
        const pressedOutsideRows =
          event.type === "pointerdown" && listRowOf(latest.current, event.target) === null;
        let from = document.activeElement;
        const moves = new AbortController();
        document.addEventListener(
          "focusin",
          (focus) => {
            if (focus.target instanceof Element) from = focus.target;
          },
          { capture: true, passive: true, signal: moves.signal }
        );
        pending.current = afterAnswer(event, moves, (answered) => {
          pending.current = null;
          if (answered) answerAct.current(last, from, pressedOutsideRows, to);
        });
      };
      for (const kind of READER_ACTS) {
        document.addEventListener(kind, onAct, {
          capture: true,
          passive: true,
          signal: acted.signal,
        });
      }
      owed.current = entry;
      owedFocus.current = document.activeElement;
    },
    [settle]
  );
  const waitDrawn = useCallback(
    (live: MarkedList, next: Exclude<OwedFor, { readonly kind: "place" }>): void => {
      owe(next);
      holdOnStop(live);
      owedFocus.current = document.activeElement;
    },
    [owe]
  );
  const drawTarget = useCallback(
    (live: MarkedList, to: LandingTarget): void => {
      let abandon: (() => void) | undefined;
      waitDrawn(live, { abandon: () => abandon?.(), kind: "drawing", to });
      const place = owed.current;
      abandon = to.draw?.((target) => {
        afterFootPass(() => {
          if (owed.current !== place) return;
          const current = latest.current;
          const moved = focusMovedOn(current, owedFocus.current);
          settle();
          if (moved) return;
          footPassNow();
          current.fit?.();
          if (landMarkedControl(target, current.bar(), current.head?.() ?? null)) {
            refitAfterLand(current, target);
          }
        });
      });
    },
    [settle, waitDrawn]
  );
  const drawLast = useCallback(
    (live: MarkedList, id: string): boolean => {
      if (live.drawRow === undefined) return false;
      let abandon: (() => void) | undefined;
      waitDrawn(live, { abandon: () => abandon?.(), id, kind: "own" });
      abandon = live.drawRow(id, (mark) => refitAfterLand(latest.current, mark));
      return true;
    },
    [waitDrawn]
  );
  const landNow = useCallback(
    (live: MarkedList, last: string | null, to: LandingTarget | undefined): void => {
      const head = live.head?.() ?? null;
      const bar = live.bar();
      const foot = barAtFoot(bar);
      const over = foot === null ? bar : null;
      if (to !== undefined) {
        const target = to();
        if (target !== null) {
          if (landNearest(target, head, undefined, over, foot)) {
            refitAfterLand(live, target);
          }
        } else {
          drawTarget(live, to);
        }
        return;
      }
      const order = live.order();
      const listed = last !== null && order.includes(last);
      let id = last;
      if (!listed) {
        const shownBelow = headForMarks(head, over);
        id =
          last === null
            ? firstMarkShown(order, live.control, shownBelow, foot)
            : markAtPlace(order, before.current, last, live.control, shownBelow, foot);
      }
      const mark = id === null ? null : live.control(id);
      if (mark !== null) {
        if (landNearest(mark, head, undefined, over, foot)) {
          refitAfterLand(live, mark);
        }
        return;
      }
      if (listed && drawLast(live, last)) return;
      focusListStop(live.list());
    },
    [drawLast, drawTarget]
  );
  const landAfterFootPass = useCallback(() => {
    const place = owed.current;
    if (place === null || place.kind === "own") return;
    const focused = document.activeElement;
    const actRow = place.kind === "place" ? place.actRow : null;
    if (
      (place.to === undefined || latest.current.pressRefused === true) &&
      actRow?.isConnected === true &&
      actRow.contains(focused) &&
      listRowOf(latest.current, focused) !== null
    ) {
      settle();
      return;
    }
    afterFootPass(() => {
      if (owed.current !== place) return;
      settle();
      const live = latest.current;
      if (focusMovedOn(live, owedFocus.current)) return;
      footPassNow();
      live.fit?.();
      const to = live.pressRefused === true ? undefined : place.to;
      landNow(live, place.kind === "place" ? place.last : null, to);
    });
  }, [landNow, settle]);
  const parkOrLand = useCallback(
    (live: MarkedList, last: string | null, to?: LandingTarget) => {
      if (anyLeaving(live)) {
        if (focusOnDocument()) {
          park(live, last, to);
          owedFocus.current = document.activeElement;
        }
        return;
      }
      landAfterFootPass();
    },
    [landAfterFootPass]
  );
  const landingOwed = useCallback(() => {
    if (owed.current !== null) return true;
    forgetLeft();
    return focusOnDocument() && leavingFocus.current?.isConnected === false;
  }, [forgetLeft]);
  useLayoutEffect(() => {
    yieldMarkPressTo(landingOwed);
    const live = latest.current;
    const went = drawn.current && !live.shown;
    drawn.current = live.shown;
    const place = owed.current;
    if (place === null) {
      forgetLeft();
      if (goingOwes(live, went, leavingFocus.current)) {
        const last = live.lastMarked();
        const to = live.takeHandOff?.();
        owe({ actRow: null, kind: "place", last, to });
        parkOrLand(live, last, to);
        return;
      }
      if (live.shown) rememberLeaving(live);
      else forgetLeaving();
      return;
    }
    if (place.kind === "drawing") {
      if (focusMovedOn(live, owedFocus.current)) settle();
      else if (place.to() !== null) landAfterFootPass();
      return;
    }
    if (place.kind === "own") {
      const stop = live.list();
      const focused = document.activeElement;
      if (stop?.contains(focused) === true && focused !== stop) {
        settle();
      } else if (focusMovedOn(live, owedFocus.current)) {
        place.abandon();
        settle();
      }
      return;
    }
    parkOrLand(live, place.last, place.to);
  });
  const owePlace = useCallback(
    (live: MarkedList, last: string | null, actRow: Element | null, to?: LandingTarget) => {
      if (!anyLeaving(live) && to !== undefined && to() === null) {
        drawTarget(live, to);
        return;
      }
      owe({ actRow, kind: "place", last, to });
      parkOrLand(live, last, to);
    },
    [drawTarget, owe, parkOrLand]
  );
  answerAct.current = (last, from, pressedOutsideRows, to) => {
    const live = latest.current;
    const actRow = leavingRowOf(live, document.activeElement);
    const owesAgain = focusOnDocument()
      ? !pressedOutsideRows && from?.isConnected === false
      : actRow !== null;
    if (owesAgain) {
      owePlace(live, last, actRow, to);
    }
  };
  return {
    land: (to) => {
      const pending = owed.current;
      if (
        to === undefined &&
        pending !== null &&
        pending.kind !== "own" &&
        pending.to !== undefined
      ) {
        return true;
      }
      const last = list.lastMarked();
      if (
        to === undefined &&
        list.drawRow === undefined &&
        last !== null &&
        list.control(last) === null &&
        list.order().includes(last) &&
        !anyLeaving(list)
      ) {
        return false;
      }
      owePlace(list, last, null, to);
      return true;
    },
    rows: () => {
      const { order, row } = latest.current;
      if (row === undefined) return [];
      return order().flatMap((id) => {
        const element = row(id);
        return element === null ? [] : [element];
      });
    },
  };
}

export type LandingTarget = (() => HTMLElement | null) & {
  draw?: (land: (target: HTMLElement) => void) => () => void;
};

type OwedFor =
  | {
      readonly actRow: Element | null;
      readonly kind: "place";
      readonly last: string | null;
      readonly to?: LandingTarget;
    }
  | { readonly abandon?: () => void; readonly kind: "drawing"; readonly to: LandingTarget }
  | { readonly abandon: () => void; readonly id: string; readonly kind: "own" };

type Owed = OwedFor & { readonly unwatch: () => void };

function anyLeaving(list: MarkedList): boolean {
  const { leaving } = list;
  return leaving !== undefined && list.order().some((row) => leaving(row));
}

function holdOnStop(list: MarkedList): void {
  const stop = list.list();
  const focused = document.activeElement;
  if (stop === null || focused === stop) return;
  if (focusOnDocument() || stop.contains(focused)) focusListStop(stop);
}

function goingOwes(list: MarkedList, went: boolean, remembered: Element | null): boolean {
  return (
    went && (focusInLeavingRow(list) || (focusOnDocument() && remembered?.isConnected === false))
  );
}

function focusInLeavingRow(list: MarkedList): boolean {
  return leavingRowOf(list, document.activeElement) !== null;
}

function focusMovedOn(list: MarkedList, noted: Element | null): boolean {
  const focused = document.activeElement;
  return (
    focused !== noted && !focusOnDocument() && focused !== list.list() && !focusInLeavingRow(list)
  );
}

function leavingRowOf(list: MarkedList, target: EventTarget | null): Element | null {
  const { leaving } = list;
  return leaving === undefined ? null : listRowOf(list, target, leaving);
}

function listRowOf(
  list: MarkedList,
  target: EventTarget | null,
  matches?: (row: string) => boolean
): Element | null {
  if (!(target instanceof Node)) return null;
  const at = target instanceof Element ? target : target.parentElement;
  if (list.row === undefined && (at === null || at.closest(ROW_SELECTOR) === null)) return null;
  for (const row of list.order()) {
    if (matches !== undefined && !matches(row)) continue;
    const element =
      list.row === undefined ? list.control(row)?.closest(ROW_SELECTOR) : list.row(row);
    if (element?.contains(target) === true) return element;
  }
  return null;
}

export interface MarkedPlace {
  readonly land: (to?: LandingTarget) => boolean;
  readonly rows: () => readonly Element[];
}

const READER_ACTS = ["pointerdown", "keydown", "wheel"] as const;

function readerActed(event: Event): boolean {
  if (event.type !== "wheel" && pressIsArmedOwn(event.target)) return false;
  return !(event instanceof globalThis.KeyboardEvent && MODIFIER_KEYS[event.key] === true);
}

function afterAnswer(
  event: Event,
  moves: AbortController,
  finish: (answered: boolean) => void
): () => void {
  let timer: number | undefined;
  const end = (answered: boolean) => {
    if (moves.signal.aborted) return;
    moves.abort();
    window.clearTimeout(timer);
    finish(answered);
  };
  const queueRead = () => {
    if (timer === undefined) timer = window.setTimeout(() => end(true), 0);
  };
  const options = { passive: true, signal: moves.signal };
  const heard = { ...options, capture: true };
  if (event instanceof globalThis.KeyboardEvent && !event.metaKey) {
    const { code } = event;
    document.addEventListener(
      "keyup",
      (up) => {
        if (up.code === code) queueRead();
      },
      heard
    );
    window.addEventListener("blur", () => end(false), options);
  } else if (event instanceof globalThis.PointerEvent) {
    const { pointerId } = event;
    const released = (up: PointerEvent) => {
      if (up.pointerId === pointerId) queueRead();
    };
    document.addEventListener("pointerup", released, heard);
    document.addEventListener("pointercancel", released, heard);
    window.addEventListener("blur", () => end(false), options);
  } else {
    queueRead();
  }
  return () => end(false);
}

function park(list: MarkedList, last: string | null, to?: LandingTarget): void {
  const mark = last === null || (to !== undefined && to() === null) ? null : list.control(last);
  const bar = list.bar();
  const foot = barAtFoot(bar);
  const head = headForMarks(list.head?.() ?? null, foot === null ? bar : null);
  if (mark === null || !markShown(mark, new Map(), head, foot)) {
    focusListStop(list.list());
    return;
  }
  focusNoScroll(mark);
}

export function landMarkedControl(
  mark: HTMLElement,
  bar: Element | null,
  head: Element | null = null
): boolean {
  const foot = barAtFoot(bar);
  return landNearest(mark, head, undefined, foot === null ? bar : null, foot);
}

function refitAfterLand(live: MarkedList, mark: HTMLElement): void {
  const roomChanged = footPassNow();
  if (!roomChanged && live.fit === undefined) return;
  live.fit?.();
  if (document.activeElement === mark) {
    const bar = live.bar();
    const foot = barAtFoot(bar);
    scrollToNearest(mark, live.head?.() ?? null, undefined, foot === null ? bar : null, foot);
  }
}

function barAtFoot(bar: Element | null): Element | null {
  if (bar === null) return null;
  const sm = window.matchMedia(SM_VIEWPORT_QUERY).matches;
  return standsAtFoot(bar.hasAttribute(BAR_AT_TOP), sm) ? bar : null;
}

function standsAtFoot(phone: boolean, sm: boolean): boolean {
  return sm && !phone;
}

function headForMarks(head: Element | null, over: Element | null): Element | null {
  return over?.hasAttribute(BAR_AT_TOP) === true &&
    (head === null || over.getBoundingClientRect().bottom > head.getBoundingClientRect().bottom)
    ? over
    : head;
}

const BAR_AT_TOP = "data-bar-at-top";

export function focusListStop(stop: HTMLElement | null): null {
  if (stop !== null) focusOwnStop(stop);
  return null;
}

function markAtPlace(
  kept: readonly string[],
  before: readonly string[],
  last: string,
  control: (id: string) => HTMLElement | null,
  head: Element | null,
  foot: Element | null
): string | null {
  const from = before.indexOf(last);
  if (from === -1) return null;
  const places = new Map(kept.map((id, index) => [id, index]));
  let place = kept.length;
  for (let index = from + 1; index < before.length; index += 1) {
    const now = places.get(before[index]);
    if (now !== undefined) {
      place = now;
      break;
    }
  }
  const clips = new Map<Element, boolean>();
  for (let index = Math.min(place, kept.length - 1); index >= 0; index -= 1) {
    const mark = control(kept[index]);
    if (mark !== null && markShown(mark, clips, head, foot)) return kept[index];
  }
  for (let index = place + 1; index < kept.length; index += 1) {
    const mark = control(kept[index]);
    if (mark !== null && markShown(mark, clips, head, foot)) return kept[index];
  }
  return null;
}

function firstMarkShown(
  kept: readonly string[],
  control: (id: string) => HTMLElement | null,
  head: Element | null,
  foot: Element | null
): string | null {
  const clips = new Map<Element, boolean>();
  for (const id of kept) {
    const mark = control(id);
    if (mark !== null && markShown(mark, clips, head, foot)) return id;
  }
  return null;
}

function markShown(
  mark: HTMLElement,
  clips: Map<Element, boolean>,
  head: Element | null,
  foot: Element | null
): boolean {
  const point = visibleMarkPoint(mark, clips, head, foot);
  if (point === null) return false;
  const drawn = document.elementFromPoint(point.x, point.y);
  return drawn === null || (mark.closest(ROW_SELECTOR) ?? mark).contains(drawn);
}

export function SelectionBar({ returnFocus, ...bar }: SelectionBarProps): ReactNode {
  const wentHolding = useRef<Element | null>(null);
  useEffect(() => {
    const held = wentHolding.current;
    if (held === null) return;
    wentHolding.current = null;
    if (focusOnDocument() && !outOfSight(held) && (causedByReader(held) || pressOnRowMark())) {
      const named = returnFocus?.() ?? null;
      if (named !== null) landNearest(named);
    }
  });
  if (bar.count === 0 && bar.state === undefined) return null;
  return <DrawnBar {...bar} wentHolding={wentHolding} />;
}

const BAR_LINE: Record<ControlSize, string> = {
  comfortable: "flex-nowrap overflow-x-auto",
  compact: "flex-wrap [&>*]:max-w-full",
  toolbar: "flex-nowrap overflow-x-auto",
};

export const SELECTION_BAR_TOP_PROPERTY = "--selection-bar-top";

const BAR_BOX: Record<ControlSize, string> = {
  comfortable: "px-4 py-2",
  compact: "px-2 py-1",
  toolbar: "px-2 py-1",
};

const SM_VIEWPORT_QUERY = "(min-width: 40rem)";

function armOnBarKey(
  event: KeyboardEvent<HTMLDivElement>,
  rows: (() => readonly Element[]) | undefined
): void {
  if (event.key === "Escape" && !inputMethodKey(event) && event.target instanceof Element) {
    armHandOff(event.target, event.currentTarget, rows);
  } else {
    armOnPress(event, rows);
  }
}

function DrawnBar({
  barRef,
  children,
  count,
  countAction,
  label,
  marked,
  notice,
  phone,
  roomProperty = SELECTION_BAR_TOP_PROPERTY,
  rows,
  size = "comfortable",
  state,
  wentHolding,
}: Omit<SelectionBarProps, "returnFocus"> & {
  readonly wentHolding: RefObject<Element | null>;
}): ReactNode {
  const ownRef = useRef<HTMLElement>(null);
  const ref = barRef ?? ownRef;
  const sm = useMediaQuery(SM_VIEWPORT_QUERY);
  const atFoot = standsAtFoot(phone !== undefined, sm);
  useFootInset(ref, atFoot, "page", roomProperty);
  useFloatEdges(ref, phone === undefined);
  const [more, setMore] = useState<"closed" | "notice" | "actions">("closed");
  const overflowContent = useRef<HTMLDivElement | null>(null);
  const pendingOverflowPress = useRef<{
    selector: string;
    activate?: (button: HTMLElement) => void;
  } | null>(null);
  const overflowButton = useCallback(
    (selector: string, activate?: (button: HTMLElement) => void) => {
      const button = overflowContent.current?.querySelector<HTMLElement>(selector);
      if (button == null) return;
      button.focus();
      if (activate === undefined) button.click();
      else activate(button);
    },
    []
  );
  useImperativeHandle(
    phone?.overflowRef,
    () => ({
      contains: (element) => overflowContent.current?.contains(element) === true,
      press: (selector, activate) => {
        if (more !== "closed") {
          overflowButton(selector, activate);
          return;
        }
        pendingOverflowPress.current = { selector, activate };
        setMore("actions");
      },
    }),
    [more, overflowButton]
  );
  const runPendingOverflowPress = useCallback(() => {
    const press = pendingOverflowPress.current;
    if (press === null || overflowContent.current === null) return;
    pendingOverflowPress.current = null;
    overflowButton(press.selector, press.activate);
  }, [overflowButton]);
  const holdOverflowContent = useCallback(
    (node: HTMLDivElement | null) => {
      overflowContent.current = node;
      runPendingOverflowPress();
    },
    [runPendingOverflowPress]
  );
  useLayoutEffect(() => {
    if (more === "closed") {
      pendingOverflowPress.current = null;
      return;
    }
    runPendingOverflowPress();
  }, [more, runPendingOverflowPress]);
  const overflowAction = phone?.overflowAction;
  const overflowActions = phone?.overflowActions;
  const overflowPress = useRef<{ id: string; press: WritePress; trigger: HTMLElement } | null>(
    null
  );
  const hasPhoneNotice = phone !== undefined && notice !== undefined;
  useEffect(() => {
    if (hasPhoneNotice) setMore((open) => (open === "closed" ? "notice" : open));
  }, [hasPhoneNotice]);
  const drawsMore =
    phone !== undefined &&
    (overflowAction !== undefined || (overflowActions?.length ?? 0) > 0 || hasPhoneNotice);
  useLayoutEffect(() => {
    if (!drawsMore) setMore("closed");
  }, [drawsMore]);
  const focused = useRef<Element | null>(null);
  useLayoutEffect(() => {
    const node = ref.current;
    return () => {
      const focus = document.activeElement;
      if (node === null) return;
      if (node.contains(focus)) {
        wentHolding.current = focus;
      } else if (pressMadeIn(node) && repeatTookFocusFrom(node) && !focusedOutOfSight()) {
        wentHolding.current = node;
      }
    };
  }, [ref, wentHolding]);
  const markedNow = useRef(marked);
  useLayoutEffect(() => {
    markedNow.current = marked;
  });
  useLayoutEffect(() => {
    const node = ref.current;
    if (node === null) return;
    return registerBarSelection(node, () => markedNow.current());
  }, [ref]);
  const armAtRoot = (event: SyntheticEvent) => armOnPress(event, rows);
  useEffect(() => armAtRowMarks(() => true), []);
  useLayoutEffect(() => {
    const held = focused.current;
    if (held === null || held === document.activeElement) return;
    focused.current = null;
    if (!held.isConnected && focusOnDocument()) wentHolding.current = held;
  });
  useLayoutEffect(() => {
    const pending = overflowPress.current;
    if (pending === null) return;
    const { id, press, trigger } = pending;
    if (trigger !== document.activeElement || press !== pressOfWrite()) {
      overflowPress.current = null;
    } else if (!overflowActions?.includes(id)) {
      overflowPress.current = null;
      trigger.blur();
      wentHolding.current = trigger;
    }
  });
  const closeOverflow = (close: () => void, id?: string) => {
    close();
    const trigger = document.activeElement;
    const bar = ref.current;
    if (trigger instanceof HTMLElement && bar?.contains(trigger)) {
      armHandOff(trigger, bar, rows);
      overflowPress.current = id === undefined ? null : { id, press: pressOfWrite(), trigger };
    }
  };
  const selectionText = state ?? `${count} selected`;
  const drawAt = (place: SelectionBarPlace) =>
    typeof children === "function" ? children(place) : place.at === "line" ? children : null;
  return (
    <div
      aria-label={label}
      className={
        phone === undefined
          ? // biome-ignore lint/plugin/literal-style: the bar lies over the head of a table, whose own layers are 20 and 30, over the design's layer for a bar of the page
            `fixed top-14 right-[var(--column-end,0.5rem)] left-[var(--column-start,0.5rem)] z-30 mx-auto flex w-fit max-w-[calc(100%_-_var(--column-start,0.5rem)_-_var(--column-end,0.5rem))] flex-col gap-2 rounded-lg border text-sm shadow-xl outline-none focus-visible:ring-2 sm:top-auto sm:bottom-4 ${BAR_BOX[size]} ${card} ${textPrimaryOnCanvas} ${focusVisibleRing}`
          : `sticky top-0 z-(--layer-page-bar) flex h-11 min-w-0 shrink-0 items-center text-sm outline-none focus-visible:ring-2 ${phone.lead === true ? "" : "gap-1"} ${card} ${textPrimaryOnCanvas} ${focusVisibleRing}`
      }
      data-control={CONTROL.selectionBar}
      {...(phone === undefined ? undefined : { [BAR_AT_TOP]: "" })}
      onChangeCapture={armAtRoot}
      onClickCapture={armAtRoot}
      onKeyDownCapture={(event) => armOnBarKey(event, rows)}
      onFocus={(event) => {
        focused.current = event.target;
      }}
      ref={ref as Ref<HTMLDivElement>}
      role="toolbar"
      tabIndex={-1}
    >
      {phone === undefined ? (
        <div
          className={`flex items-center gap-2 whitespace-nowrap [&>*]:shrink-0 ${BAR_LINE[size]}`}
          tabIndex={-1}
        >
          {countAction === undefined ? (
            <span className="mr-1 font-semibold">{selectionText}</span>
          ) : (
            <span className="flex flex-wrap items-center gap-2">
              <span className="mr-1 font-semibold">{selectionText}</span>
              <StepButton onClick={countAction.run} pending={countAction.pending}>
                {countAction.label}
              </StepButton>
            </span>
          )}
          {drawAt({ at: "line" })}
        </div>
      ) : (
        <>
          {}
          {phone.lead === true ? drawAt({ at: "lead" }) : null}
          <span className="min-w-0 flex-1 truncate font-semibold" title={state}>
            {selectionText}
          </span>
          {drawAt({ at: "line" })}
          {!drawsMore ? null : (
            <PanelTrigger
              align="right"
              appearance={{ kind: "bar", look: { icon: "dots" } }}
              focusOnOpen={more === "actions"}
              label={MORE_SELECTION_ACTIONS}
              onOpenChange={(open) => setMore(open ? "actions" : "closed")}
              open={more !== "closed"}
              size="toolbar"
              stacked
            >
              {(close) => (
                <div className="contents" ref={holdOverflowContent}>
                  {hasPhoneNotice ? (
                    <p className={dangerText} role="alert">
                      {notice}
                    </p>
                  ) : null}
                  {overflowActions?.map((id) => (
                    <Fragment key={id}>
                      {drawAt({ at: "overflow", close: () => closeOverflow(close, id), id })}
                    </Fragment>
                  ))}
                  {overflowAction === undefined ? null : (
                    <ToolbarButton
                      label={overflowAction.label}
                      onClick={() => {
                        closeOverflow(close);
                        overflowAction.run();
                      }}
                    />
                  )}
                </div>
              )}
            </PanelTrigger>
          )}
        </>
      )}
      {notice === undefined || hasPhoneNotice ? null : (
        <p className={dangerText} role="alert">
          {notice}
        </p>
      )}
    </div>
  );
}
