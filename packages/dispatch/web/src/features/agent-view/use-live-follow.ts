import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { changeTheBoxRange, moveTheBox, putTheBoxAt, thePageLeftIt } from "../doc/readers-place";
import {
  aLinkMadeTheScroll,
  theReaderIsScrolling,
  watchTheReadersScroll,
} from "../doc/readers-scroll";
import type { LivePlace } from "./live-views";
import {
  awaitingTurns,
  HELD_BY_ATTRIBUTE,
  type HeldLine,
  holdTheLine,
  JumpTargets,
  keptBy,
  LineHolds,
  lineThrough,
  measuredLine,
  onThePage,
  placedTurn,
  ROW_CHANGES,
  readingLineAt,
  relinedTurn,
  rememberedAgain,
  rememberTurn,
  renderedIds,
  showsIds,
  THE_TOP,
} from "./readers-line";

const END_TOLERANCE_PX = 1;
export const LIVE_SCROLL_FLOOR = "--live-scroll-floor";

interface ScrollLanding {
  readonly kind: "settled" | "anchored" | "pending";
  readonly padded: HTMLElement | null;
}

const NO_LANDING: ScrollLanding = { kind: "settled", padded: null };

type Landing =
  | ScrollLanding
  | { readonly kind: "captured"; readonly place: LivePlace; readonly current: ScrollLanding };

function setLandingPadding(element: HTMLElement, content: HTMLElement, padding: string): void {
  if (content.style.paddingBottom === padding) return;
  changeTheBoxRange(element, () => {
    content.style.paddingBottom = padding;
  });
}

function padForLanding(
  element: HTMLElement,
  viewportTop: number,
  delta: number
): HTMLElement | null {
  const content = element.firstElementChild;
  if (!(content instanceof HTMLElement)) return null;
  const existing = Number.parseFloat(content.style.paddingBottom) || 0;
  const contentBottom = content.getBoundingClientRect().bottom - viewportTop;
  const needed = Math.ceil(Math.max(0, delta + element.clientHeight - contentBottom + existing));
  if (needed !== existing) setLandingPadding(element, content, needed === 0 ? "" : `${needed}px`);
  return needed === 0 ? null : content;
}

function scrollLanding(landing: Landing): ScrollLanding {
  return landing.kind === "captured" ? landing.current : landing;
}

function replaceScrollLanding(landing: Landing, current: ScrollLanding): Landing {
  return landing.kind === "captured" ? { ...landing, current } : current;
}

export interface LiveFollowControl {
  atEnd: boolean;
  holdLine: (kind?: "swap") => () => void;
  jumpToEnd: () => void;
  keepPlaceForPrepend: () => void;
  newCount: number;
  placed: boolean;
}

export function atLiveEnd(element: HTMLElement, top = element.scrollTop): boolean {
  const content = element.firstElementChild;
  if (content === null) return true;
  const end = content.getBoundingClientRect().height - element.getBoundingClientRect().height;
  return end <= 0 || end - top <= END_TOLERANCE_PX;
}

const pendingKeyboardEnds = new WeakMap<HTMLElement, number>();

export function restoreKeyboardLiveEnd(element: HTMLElement): void {
  const height = element.scrollHeight;
  const before = element.scrollTop;
  putTheBoxAt(element, height);
  const top = element.scrollTop;
  if (top !== before) pendingKeyboardEnds.set(element, top);
}

export function useLiveFollow({
  contentIds,
  earlierIds,
  front,
  historyPages = 0,
  historyRows = "",
  initialPlace,
  onPlace,
  ownSendCount,
  replayCount,
  spacer,
  storedPending = false,
  viewport,
}: {
  contentIds: readonly string[];
  earlierIds?: ReadonlySet<string> | undefined;
  front: boolean;
  historyPages?: number | undefined;
  historyRows?: string | undefined;
  initialPlace: LivePlace | null;
  onPlace: (place: LivePlace | null) => void;
  ownSendCount: number;
  replayCount: number;
  spacer: RefObject<HTMLElement | null>;
  storedPending?: boolean;
  viewport: HTMLElement | null;
}): LiveFollowControl {
  const [atEnd, setAtEnd] = useState(initialPlace === null);
  const [newCount, setNewCount] = useState(0);
  const [placed, setPlaced] = useState(false);
  const following = useRef(initialPlace === null);
  const lastScrollTop = useRef(0);
  const scrollFloor = useRef(0);
  const seen = useRef<ReadonlySet<string>>(new Set<string>());
  const seenIds = useRef<readonly string[] | null>(null);
  const remembered = useRef<LivePlace | null>(initialPlace);
  const restoringDispatch = useRef(initialPlace?.dispatchTurn !== undefined);
  const previousSends = useRef(ownSendCount);
  const previousReplays = useRef(replayCount);
  const previousPages = useRef(historyPages);
  const previousRows = useRef(historyRows);
  const heldAt = useRef<number | null>(null);
  const line = useRef<HeldLine | typeof THE_TOP | null>(null);
  const [holds] = useState(() => new LineHolds());
  const reading = useRef<HeldLine | null>(null);
  const readingWidth = useRef(0);
  const widthHeld = useRef(false);
  const [jumpTargets] = useState(() => new JumpTargets());
  const landing = useRef<Landing>(NO_LANDING);
  const landingTop = useRef(0);
  const inFront = useRef(front);
  const wasFront = useRef(front);
  const pendingRebuild = useRef<"history" | "replay" | null>(null);
  const armedIds = useRef<readonly string[]>([]);
  const rebuildWatcher = useRef<MutationObserver | null>(null);
  const resizeWatcher = useRef<ResizeObserver | null>(null);
  const ids = useRef(contentIds);
  const olderIds = useRef(earlierIds);
  const report = useRef(onPlace);
  useLayoutEffect(() => {
    ids.current = contentIds;
    olderIds.current = earlierIds;
    inFront.current = front;
    report.current = onPlace;
  });

  const setScrollFloor = useCallback(
    (extent: number) => {
      if (viewport === null || scrollFloor.current === extent) return;
      scrollFloor.current = extent;
      const floor = spacer.current?.style;
      changeTheBoxRange(viewport, () => {
        if (extent === 0) floor?.removeProperty(LIVE_SCROLL_FLOOR);
        else floor?.setProperty(LIVE_SCROLL_FLOOR, `${extent}px`);
      });
    },
    [spacer, viewport]
  );

  const remember = useCallback((place: LivePlace | null) => {
    remembered.current = place;
    report.current(place);
  }, []);

  const takeLine = useCallback(
    (element: HTMLElement) => {
      line.current = holds.lineIn(element, reading.current);
    },
    [holds]
  );

  const takeReading = useCallback((element: HTMLElement) => {
    reading.current = readingLineAt(element);
    readingWidth.current = element.clientWidth;
  }, []);

  const keepReading = useCallback(
    (element: HTMLElement) => {
      const kept = reading.current;
      const onPage = (point: HeldLine[number]) => onThePage(element, point);
      const relined = kept === null || kept.every(onPage) ? kept : relinedTurn(element, kept);
      // Relined to its turn alone, the line has lost the block the reader was reading.
      if (relined === null || (relined !== kept && relined.length < 2)) {
        takeReading(element);
        return;
      }
      reading.current = measuredLine(element, relined);
      readingWidth.current = element.clientWidth;
    },
    [takeReading]
  );

  const takeAsSeen = useCallback(() => {
    if (seenIds.current !== ids.current) {
      seen.current = new Set(ids.current);
      seenIds.current = ids.current;
    }
  }, []);

  const follow = useCallback(
    (element: HTMLElement, top: number, reconciled = false) => {
      restoringDispatch.current = false;
      following.current = true;
      lastScrollTop.current = top;
      const extent = inFront.current ? top : 0;
      const raised = extent > scrollFloor.current;
      setScrollFloor(extent);
      if (raised && !reconciled) {
        const sizes = resizeWatcher.current;
        sizes?.unobserve(element);
        sizes?.observe(element);
      }
      remember(null);
      heldAt.current = null;
      reading.current = null;
      widthHeld.current = false;
      holds.jump(null);
      takeAsSeen();
      setAtEnd(true);
      setNewCount(0);
      setPlaced(true);
    },
    [holds, remember, setScrollFloor, takeAsSeen]
  );

  const countUnseen = useCallback(() => {
    setNewCount(
      ids.current.filter((id) => !seen.current.has(id) && !olderIds.current?.has(id)).length
    );
  }, []);

  const keepPlaceForPrepend = useCallback(() => {
    const place = viewport !== null && inFront.current ? rememberTurn(viewport) : null;
    const current = scrollLanding(landing.current);
    landing.current = place === null ? current : { current, kind: "captured", place };
  }, [viewport]);

  const moveToLiveEnd = useCallback(
    (element: HTMLElement, reconcileShrink = false) => {
      const { padded } = scrollLanding(landing.current);
      if (padded !== null) setLandingPadding(element, padded, "");
      landing.current = NO_LANDING;
      pendingKeyboardEnds.delete(element);
      const floor = scrollFloor.current;
      let scrollHeight = element.scrollHeight;

      if (floor > 0 && scrollHeight - element.clientHeight <= Math.ceil(floor)) {
        if (reconcileShrink) {
          setScrollFloor(0);
          scrollHeight = element.scrollHeight;
        } else if (element.scrollTop === floor) {
          follow(element, floor);
          return;
        }
      }

      putTheBoxAt(element, scrollHeight);
      follow(element, element.scrollTop, reconcileShrink);
    },
    [follow, setScrollFloor]
  );

  const jumpToEnd = useCallback(() => {
    if (viewport !== null) moveToLiveEnd(viewport);
  }, [moveToLiveEnd, viewport]);

  const observe = useCallback(
    (element: HTMLElement, source: "layout" | "resize" | "scroll" = "layout"): boolean => {
      const keyboardTop = pendingKeyboardEnds.get(element);
      if (keyboardTop !== undefined) pendingKeyboardEnds.delete(element);
      if (
        !inFront.current ||
        restoringDispatch.current ||
        awaitingTurns(element, remembered.current)
      ) {
        return false;
      }
      let current = scrollLanding(landing.current);
      if (current.kind === "anchored") {
        if (Math.abs(element.scrollTop - landingTop.current) > END_TOLERANCE_PX) {
          current = { ...current, kind: "settled" };
          landing.current = replaceScrollLanding(landing.current, current);
        } else {
          landingTop.current = element.scrollTop;
        }
      }
      const wasFollowing = following.current;
      const observedTop = element.scrollTop;
      if (wasFollowing && observedTop === lastScrollTop.current) return true;
      if (wasFollowing && observedTop === keyboardTop) {
        if (source === "scroll") follow(element, observedTop);
        return true;
      }

      if (wasFollowing) setScrollFloor(0);
      const top = wasFollowing ? element.scrollTop : observedTop;
      if (current.kind !== "anchored" && atLiveEnd(element, top)) {
        if (current.padded === null) follow(element, top, source === "resize");
        else moveToLiveEnd(element);
        return false;
      }
      if (wasFollowing) {
        following.current = false;
        setAtEnd(false);
      }
      if (wasFollowing || (source === "scroll" && top !== heldAt.current)) {
        if (source === "scroll") {
          const jumped =
            aLinkMadeTheScroll() || !theReaderIsScrolling() ? jumpTargets.turnIn(element) : null;
          holds.jump(jumped === null ? null : rememberTurn(element, jumped));
        }
        remember(rememberTurn(element));
        heldAt.current = element.scrollTop;
        takeReading(element);
        takeLine(element);
        widthHeld.current = false;
      }
      return false;
    },
    [follow, holds, jumpTargets, moveToLiveEnd, remember, setScrollFloor, takeLine, takeReading]
  );

  const settleRebuild = useCallback(
    (element: HTMLElement) => {
      const place = remembered.current;
      if (!restoringDispatch.current && awaitingTurns(element, place)) {
        return;
      }
      restoringDispatch.current = false;
      if (place !== null && seenIds.current === null) {
        following.current = false;
        takeAsSeen();
        setAtEnd(false);
      }
      const turn = place === null ? undefined : placedTurn(element, place);
      if (place === null || turn === undefined) {
        moveToLiveEnd(element);
        return;
      }
      const retake = () => {
        if (element.clientWidth === readingWidth.current) keepReading(element);
        else if (reading.current === null) takeReading(element);
        takeLine(element);
      };
      const viewportTop = element.getBoundingClientRect().top;
      const delta = turn.getBoundingClientRect().top - viewportTop - place.top;
      const current = scrollLanding(landing.current);
      if (current.kind === "pending" || current.kind === "anchored") {
        const target = element.scrollTop + delta;
        const padded = padForLanding(element, viewportTop, delta);
        putTheBoxAt(element, target);
        landingTop.current = element.scrollTop;
        heldAt.current = element.scrollTop;
        retake();
        const kind = atLiveEnd(element) ? "anchored" : "settled";
        if (kind !== current.kind || padded !== current.padded) {
          landing.current = replaceScrollLanding(landing.current, { kind, padded });
        }
      } else {
        moveTheBox(element, delta);
        heldAt.current = element.scrollTop;
        retake();
        observe(element);
      }
      if (!following.current) countUnseen();
      setPlaced(true);
    },
    [countUnseen, keepReading, moveToLiveEnd, observe, takeAsSeen, takeLine, takeReading]
  );

  const holdPlace = useCallback(
    (element: HTMLElement) => {
      const place = remembered.current;
      if (place === null || !inFront.current || following.current || restoringDispatch.current) {
        return;
      }
      const newWidth = reading.current !== null && element.clientWidth !== readingWidth.current;
      if (newWidth) widthHeld.current = true;
      const clamped =
        widthHeld.current &&
        heldAt.current !== null &&
        element.scrollTop < heldAt.current &&
        atLiveEnd(element);
      if (
        pendingRebuild.current !== null ||
        scrollLanding(landing.current).kind !== "settled" ||
        (element.scrollTop !== heldAt.current && !clamped) ||
        theReaderIsScrolling()
      ) {
        return;
      }
      const held = line.current;
      if (held === THE_TOP) return;
      const onPage = (point: HeldLine[number]) => onThePage(element, point);
      const relined = held != null && !held.some(onPage) ? relinedTurn(element, held) : null;
      const lineKept = (relined ?? held)?.find(onPage);
      const block =
        holds.jumped === null && (widthHeld.current || held === null)
          ? reading.current?.find(onPage)
          : undefined;
      if (held != null && lineKept !== undefined && !(newWidth && block !== undefined)) {
        line.current = holdTheLine(element, relined ?? held, lineKept);
        element.setAttribute(HELD_BY_ATTRIBUTE, keptBy(lineKept));
        keepReading(element);
      } else if (reading.current !== null && block !== undefined) {
        reading.current = holdTheLine(element, reading.current, block);
        element.setAttribute(HELD_BY_ATTRIBUTE, keptBy(block));
        readingWidth.current = element.clientWidth;
        if (held != null) {
          line.current = measuredLine(element, held);
        }
      } else {
        const kept = holds.jumped ?? place;
        const turn = placedTurn(element, kept);
        if (turn === undefined) return;
        const wanted = element.getBoundingClientRect().top + kept.top;
        moveTheBox(element, turn.getBoundingClientRect().top - wanted);
        element.setAttribute(HELD_BY_ATTRIBUTE, holds.jumped === null ? "place" : "jump");
        heldAt.current = element.scrollTop;
        keepReading(element);
        return;
      }
      heldAt.current = element.scrollTop;
      const now = rememberedAgain(element, place) ?? rememberTurn(element);
      if (now?.id !== place.id || now.top !== place.top) remember(now);
    },
    [holds, keepReading, remember]
  );

  const holdLine = useCallback(
    (kind?: "swap"): (() => void) => {
      const swap = kind === "swap";
      const { first, only } = holds.take(swap);
      if (first && viewport !== null && inFront.current && !following.current) {
        if (only) holdPlace(viewport);
        line.current = holds.lineIn(viewport, reading.current);
      }
      let held = true;
      return () => {
        if (!held) return;
        held = false;
        if (holds.release(swap) && !theReaderIsScrolling()) line.current = null;
      };
    },
    [holdPlace, holds, viewport]
  );

  const restorePlace = useCallback(
    (element: HTMLElement, place: LivePlace) => {
      following.current = false;
      remember(place);
      takeAsSeen();
      setAtEnd(false);
      setNewCount(0);
      settleRebuild(element);
    },
    [remember, settleRebuild, takeAsSeen]
  );

  useLayoutEffect(() => {
    const element = viewport;
    if (element === null || !inFront.current) {
      return;
    }
    lastScrollTop.current = element.scrollTop;
    const place = remembered.current;
    if (following.current) {
      moveToLiveEnd(element);
    } else if (!restoringDispatch.current) {
      if (seenIds.current !== null || place === null) {
        settleRebuild(element);
      } else if (!awaitingTurns(element, place)) {
        restorePlace(element, place);
      }
    }
    return () => setScrollFloor(0);
  }, [moveToLiveEnd, restorePlace, setScrollFloor, settleRebuild, viewport]);

  useLayoutEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const watcher = new MutationObserver(() => {
      const pending = pendingRebuild.current;
      if (
        pending === null ||
        (pending === "history"
          ? !showsIds(element, ids.current)
          : showsIds(element, armedIds.current))
      ) {
        return;
      }
      if (restoringDispatch.current && !showsIds(element, ids.current)) return;
      pendingRebuild.current = null;
      watcher.disconnect();
      if (!inFront.current) return;
      if (following.current) observe(element);
      settleRebuild(element);
    });
    rebuildWatcher.current = watcher;
    return () => {
      watcher.disconnect();
      rebuildWatcher.current = null;
    };
  }, [observe, settleRebuild, viewport]);

  useEffect(() => {
    const element = viewport;
    if (element === null) return;
    const stopTargets = jumpTargets.watch();
    const onScroll = () => {
      try {
        if (inFront.current) {
          const { kind } = scrollLanding(landing.current);
          if (kind === "pending") return;
          if (kind === "anchored") {
            const top = element.scrollTop;
            if (top === landingTop.current) return;
            if (top < landingTop.current && atLiveEnd(element)) {
              if (pendingRebuild.current === null) settleRebuild(element);
              return;
            }
          }
        }
        observe(element, "scroll");
      } finally {
        jumpTargets.seen();
      }
    };
    element.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      element.removeEventListener("scroll", onScroll);
      stopTargets();
    };
  }, [jumpTargets, observe, settleRebuild, viewport]);

  useLayoutEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const sizes = new ResizeObserver(() => {
      const { kind } = scrollLanding(landing.current);
      if (inFront.current && kind !== "settled") {
        if (kind === "anchored" && pendingRebuild.current === null) settleRebuild(element);
        return;
      }
      if (reading.current !== null && element.clientWidth !== readingWidth.current) {
        holdPlace(element);
      }
      if (observe(element, "resize")) {
        moveToLiveEnd(element, true);
      } else {
        holdPlace(element);
      }
    });
    resizeWatcher.current = sizes;
    sizes.observe(element);
    const content = element.firstElementChild;
    if (content !== null) {
      sizes.observe(content);
    }
    const rows = new MutationObserver(() => holdPlace(element));
    rows.observe(element, ROW_CHANGES);
    const pressed = (event: Event) => {
      if (!holds.out || !(event.target instanceof Element)) return;
      const box = element.getBoundingClientRect();
      const target = event.target.getBoundingClientRect();
      if (target.bottom <= box.top || target.top >= box.bottom) return;
      line.current = lineThrough(element, event.target) ?? line.current;
    };
    element.addEventListener("pointerdown", pressed, { capture: true, passive: true });
    element.addEventListener("keydown", pressed, { capture: true, passive: true });
    const stopWatching = watchTheReadersScroll(() => {
      holdPlace(element);
      if (!holds.out) line.current = null;
    });
    return () => {
      sizes.disconnect();
      rows.disconnect();
      element.removeEventListener("pointerdown", pressed, true);
      element.removeEventListener("keydown", pressed, true);
      stopWatching();
      resizeWatcher.current = null;
    };
  }, [holdPlace, holds, moveToLiveEnd, observe, settleRebuild, viewport]);

  useLayoutEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const ownSend = ownSendCount !== previousSends.current;
    previousSends.current = ownSendCount;
    const rebuilt = replayCount !== previousReplays.current;
    previousReplays.current = replayCount;
    const prepended = historyPages !== previousPages.current;
    previousPages.current = historyPages;
    const rowsChanged = historyRows !== previousRows.current;
    previousRows.current = historyRows;
    const captured = prepended && landing.current.kind === "captured" ? landing.current : null;
    if (captured !== null) landing.current = captured.current;
    const cameToFront = front && !wasFront.current;
    wasFront.current = front;
    if (!front) {
      const current = scrollLanding(landing.current);
      if (current.kind === "pending") {
        landing.current = replaceScrollLanding(landing.current, { ...current, kind: "settled" });
      }
      setScrollFloor(0);
      countUnseen();
      return;
    }
    if (cameToFront && !restoringDispatch.current) {
      const place = remembered.current;
      if (place === null) {
        moveToLiveEnd(element);
      } else {
        restorePlace(element, place);
      }
      return;
    }
    if (ownSend) {
      moveToLiveEnd(element);
      return;
    }
    if (captured !== null) {
      landing.current = { kind: "pending", padded: captured.current.padded };
      following.current = false;
      setScrollFloor(0);
      remember(captured.place);
      setAtEnd(false);
    }
    const restoring = restoringDispatch.current;
    const place = remembered.current;
    if (
      restoring &&
      storedPending &&
      place?.dispatchTurn !== undefined &&
      !contentIds.includes(place.id) &&
      !contentIds.includes(place.dispatchTurn)
    ) {
      return;
    }
    const { kind: landingKind } = scrollLanding(landing.current);
    const waitingForHistory =
      prepended || landingKind === "pending" || pendingRebuild.current === "history";
    const needsMove =
      !restoring && !waitingForHistory && (!rebuilt || following.current) && observe(element);
    if (restoring || rebuilt || waitingForHistory) {
      if (contentIds.length === 0) {
        moveToLiveEnd(element);
        return;
      }
      if (showsIds(element, contentIds)) {
        pendingRebuild.current = null;
        rebuildWatcher.current?.disconnect();
        settleRebuild(element);
        return;
      }
      pendingRebuild.current = waitingForHistory ? "history" : "replay";
      if (!waitingForHistory) armedIds.current = renderedIds(element);
      rebuildWatcher.current?.observe(element, { childList: true, subtree: true });
      if (waitingForHistory) return;
    }
    if (restoring) return;
    if (needsMove) {
      moveToLiveEnd(element);
      return;
    }
    if (!following.current) {
      if (
        (!rebuilt || rowsChanged) &&
        landingKind === "settled" &&
        pendingRebuild.current === null
      ) {
        holdPlace(element);
      }
      countUnseen();
    }
  }, [
    contentIds,
    countUnseen,
    front,
    historyPages,
    historyRows,
    holdPlace,
    moveToLiveEnd,
    observe,
    ownSendCount,
    remember,
    replayCount,
    restorePlace,
    setScrollFloor,
    settleRebuild,
    storedPending,
    viewport,
  ]);

  return { atEnd, holdLine, jumpToEnd, keepPlaceForPrepend, newCount, placed };
}
