/**
 * Scrolling for the agent live view's transcript (`features/agent-view/AgentThread.tsx`): whether
 * the viewport follows what the session is writing, how many turns have arrived since the reader
 * stopped following, and the jump back to the live end. The view owns this rather than leaving it
 * to assistant-ui's viewport, whose auto-scroll yanks the reader to the bottom every time the
 * session starts a turn, so reading back through history while the session works is impossible.
 *
 * It owns the anchoring too: the viewport carries `overflow-anchor: none`, so every adjustment
 * the transcript makes is this hook's own and arrives nowhere as a scroll event it would have to
 * tell from the reader's.
 *
 * Deliberately not `features/conversation/use-follow-latest.ts`, the issue page's hook: that one
 * scrolls the window with the newest turn pinned at the top under the composer, this one scrolls
 * an element with the newest turn at the bottom, and only the live view merges session replays
 * and transcript pages. One shared hook would be a flag per difference.
 *
 * The reader's place belongs to the view's entry in `live-views.ts`, not to this hook: a view
 * that sleeps is unmounted, so the hook takes the place it is given (`initialPlace`) and reports
 * every place it holds (`onPlace`), and coming back to a session puts the reader where they were
 * rather than at the live end.
 */
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { moveTheBox, putTheBoxAt } from "../doc/readers-place";
import type { LivePlace } from "./live-views";

/** assistant-ui's own tolerance: a sub-pixel remainder is still the end of the transcript. */
const END_TOLERANCE_PX = 1;
const TURN_ID_ATTRIBUTE = "data-message-id";
const TURN_SELECTOR = `[${TURN_ID_ATTRIBUTE}]`;
/** How far below the viewport's top edge the probe below walks, and in what steps, while it
 *  lands on nothing a turn owns. */
const PROBE_STEPS = 5;
const PROBE_STEP_PX = 8;

interface ScrollLanding {
  readonly kind: "settled" | "anchored" | "pending";
  readonly padded: HTMLElement | null;
}

const NO_LANDING: ScrollLanding = { kind: "settled", padded: null };

type Landing =
  | ScrollLanding
  | { readonly kind: "captured"; readonly place: LivePlace; readonly current: ScrollLanding };

/** Supply the scroll range a short transcript needs to keep its old turn at the same pixel. */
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
  if (needed !== existing) content.style.paddingBottom = needed === 0 ? "" : `${needed}px`;
  return needed === 0 ? null : content;
}

function scrollLanding(landing: Landing): ScrollLanding {
  return landing.kind === "captured" ? landing.current : landing;
}

function replaceScrollLanding(landing: Landing, current: ScrollLanding): Landing {
  return landing.kind === "captured" ? { ...landing, current } : current;
}

/** What the view renders its own scrolling from. */
export interface LiveFollowControl {
  /** Whether the viewport is following the session's newest output. */
  atEnd: boolean;
  jumpToEnd: () => void;
  keepPlaceForPrepend: () => void;
  /** Turns that have arrived since the reader stopped following. */
  newCount: number;
}

/** A transcript shorter than the viewport is always at its live end. */
export function atLiveEnd(element: HTMLElement): boolean {
  return (
    element.scrollHeight - element.scrollTop - element.clientHeight <= END_TOLERANCE_PX ||
    element.scrollHeight <= element.clientHeight
  );
}

/**
 * The topmost turn the viewport shows any part of, with its offset from the viewport's top edge.
 * A hit test just inside that edge rather than a `getBoundingClientRect` scan over every turn,
 * the choice `features/shell/ViewportAnchor.tsx`'s `rowAtCenter` documents for the issue list and
 * for the same reason: this runs on every scroll event a scrolled-back reader makes, and a scan
 * forces a layout read per turn above them. A point that lands between two turns walks downward
 * in small steps, so the answer there is the turn below - the one being read into.
 */
function rememberTurn(element: HTMLElement): LivePlace | null {
  const rect = element.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  const hit = (offset: number): HTMLElement | null => {
    const at = document.elementFromPoint(x, rect.top + offset);
    const turn = at?.closest<HTMLElement>(TURN_SELECTOR) ?? null;
    return turn !== null && element.contains(turn) ? turn : null;
  };
  let found = hit(END_TOLERANCE_PX);
  for (let step = 1; found === null && step <= PROBE_STEPS; step += 1) {
    found = hit(END_TOLERANCE_PX + step * PROBE_STEP_PX);
  }
  // Every probe missing is a viewport nothing can hit-test - one scrolled off the screen, or a
  // DOM with no layout at all - where the first turn is still a place to remember: losing the
  // place outright would send the reader to the live end at the next rebuild.
  const turn = found ?? element.querySelector<HTMLElement>(TURN_SELECTOR);
  const id = turn?.getAttribute(TURN_ID_ATTRIBUTE) ?? null;
  return turn === null || id === null
    ? null
    : { id, top: turn.getBoundingClientRect().top - rect.top };
}

function renderedIds(element: HTMLElement): readonly string[] {
  return [...element.querySelectorAll<HTMLElement>(TURN_SELECTOR)].map(
    (turn) => turn.getAttribute(TURN_ID_ATTRIBUTE) ?? ""
  );
}

/** Whether the turns on screen are exactly these ids, in this order. */
function showsIds(element: HTMLElement, ids: readonly string[]): boolean {
  const shown = renderedIds(element);
  return shown.length === ids.length && shown.every((id, index) => id === ids[index]);
}

/**
 * Whether the view still waits for the transcript it is to put a reader back into: it holds a
 * place and draws no turn at all.
 *
 * The shell mounts a view that wakes before its session has answered its subscription, and a
 * rebuild reaches the DOM a commit after the ids that carried it, so an empty scroller is a
 * state every waking view passes through. It is trivially at its live end (`atLiveEnd`) and
 * holds no turn to measure, which makes it evidence neither that the reader is following nor
 * that the turn they were on is gone - and reading it as either forgets where they were, the
 * place R2 keeps across a sleep. So nothing is decided there: the commit that draws the turns
 * decides, with the turns in hand.
 */
function awaitingTurns(element: HTMLElement, place: LivePlace | null): boolean {
  return place !== null && element.querySelector(TURN_SELECTOR) === null;
}

export function useLiveFollow({
  contentIds,
  earlierIds,
  front,
  historyPages = 0,
  initialPlace,
  onPlace,
  ownSendCount,
  replayCount,
  viewport,
}: {
  /** Every turn in the transcript, in the order it is rendered, by the key the DOM carries in
   *  `data-message-id`. */
  contentIds: readonly string[];
  /** Ids first seen in fetched history, not new turns from the session. */
  earlierIds?: ReadonlySet<string> | undefined;
  /**
   * Whether this is the view the person is looking at.
   *
   * The shell keeps the view left last mounted for the watch window, laid out over the page
   * rather than in it (`MountedLiveViews`): its scroller is suddenly another size, which
   * reflows every turn and clamps a reader who had scrolled back. None of that is the reader,
   * who is looking at another page, so a view that is not in front answers to no geometry at
   * all - it neither follows nor forgets the place it holds - and the commit that brings it
   * back in front puts that place where the reader left it, in the box it has then.
   */
  front: boolean;
  historyPages?: number | undefined;
  /** Where this session's reader was when the view last reported, from the view's entry in
   *  `live-views.ts`, or `null` for a reader who was following the live end. Read at the first
   *  render: the shell mounts one view per session (`MountedLiveViews` keys each by its
   *  session), so a hook never changes the session it follows. */
  initialPlace: LivePlace | null;
  /** The place the hook holds now, reported as it changes: the turn the reader is on, or `null`
   *  while they follow the live end. The store keeps it for the view's next waking. */
  onPlace: (place: LivePlace | null) => void;
  /** Bumped once per message this viewer sent that the session accepted. */
  ownSendCount: number;
  /** Bumped once per replay merged into the transcript. */
  replayCount: number;
  /** The scroller itself, not a ref holding it: the view renders it inside an error boundary,
   *  which replaces the node when a reset clears the error it held, and every listener below
   *  binds to the node it is given rather than to the first one there was. */
  viewport: HTMLElement | null;
}): LiveFollowControl {
  // A fresh mount - an open, a reload - follows, unless the view wakes holding a place.
  const [atEnd, setAtEnd] = useState(initialPlace === null);
  const [newCount, setNewCount] = useState(0);
  const following = useRef(initialPlace === null);
  const lastScrollTop = useRef(0);
  const seen = useRef<ReadonlySet<string>>(new Set<string>());
  // The transcript `seen` was built from, so `follow()` rebuilds the set only when the transcript
  // itself is a new array: it is called from every scroll event at the live end and from the
  // resize observer as a turn streams, and copying the whole transcript into a new set several
  // times a frame buys nothing. `null` until the first build, which no transcript array equals.
  const seenIds = useRef<readonly string[] | null>(null);
  const remembered = useRef<LivePlace | null>(initialPlace);
  const previousSends = useRef(ownSendCount);
  const previousReplays = useRef(replayCount);
  const previousPages = useRef(historyPages);
  const landing = useRef<Landing>(NO_LANDING);
  // Whether the view is in front, as the listeners below read it: they outlive the render they
  // were made in, as `ids` does. `wasFront` is what the effect below tells a view coming back
  // in front by.
  const inFront = useRef(front);
  const wasFront = useRef(front);
  // A rebuild waiting for its turns to reach the DOM, with the ids that were on screen when it
  // arrived: the watcher below settles it as soon as they differ.
  const pendingRebuild = useRef<"history" | "replay" | null>(null);
  const armedIds = useRef<readonly string[]>([]);
  const rebuildWatcher = useRef<MutationObserver | null>(null);
  // The scroll listener, the resize observer and the `jumpToEnd` the caller holds all outlive the
  // render that made them, and `contentIds` is a fresh array on every render: they read the
  // transcript through this ref instead of a closure, so none of them is torn down and rebuilt
  // several times a second while a turn streams. Declared first, so it is current by the time the
  // effects below read it in the same commit.
  const ids = useRef(contentIds);
  const olderIds = useRef(earlierIds);
  // Where to report the place held: read from the commit that is current, never from the render
  // a listener was made in.
  const report = useRef(onPlace);
  useLayoutEffect(() => {
    ids.current = contentIds;
    olderIds.current = earlierIds;
    inFront.current = front;
    report.current = onPlace;
  });

  const record = useCallback((element: HTMLElement) => {
    lastScrollTop.current = element.scrollTop;
  }, []);

  /** The place the reader holds now, kept here and told to the store that holds it for this
   *  view's next waking: `null` whenever they are following the live end. */
  const remember = useCallback((place: LivePlace | null) => {
    remembered.current = place;
    report.current(place);
  }, []);

  /** Take the turns the transcript holds now as seen: everything in it is something the reader
   *  has been shown, so none of it is news. Rebuilt only when the transcript is a new array:
   *  this is called from every scroll event at the live end and from the resize observer as a
   *  turn streams. */
  const takeAsSeen = useCallback(() => {
    if (seenIds.current !== ids.current) {
      seen.current = new Set(ids.current);
      seenIds.current = ids.current;
    }
  }, []);

  /** Follow from here: every turn on screen is a turn the reader has seen. */
  const follow = useCallback(() => {
    following.current = true;
    remember(null);
    takeAsSeen();
    setAtEnd(true);
    setNewCount(0);
  }, [remember, takeAsSeen]);

  /** Turns that have arrived since the reader stopped following: those the transcript holds and
   *  the reader has not seen. `ids.current` is this render's `contentIds` by the time either
   *  caller runs, because the layout effect that assigns it is declared first. */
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

  const jumpToEnd = useCallback(() => {
    if (viewport === null) {
      return;
    }
    const { padded } = scrollLanding(landing.current);
    if (padded !== null) padded.style.paddingBottom = "";
    landing.current = NO_LANDING;
    putTheBoxAt(viewport, viewport.scrollHeight);
    record(viewport);
    follow();
  }, [follow, record, viewport]);

  /**
   * What the viewport's current geometry says about following, recording it for the next reading.
   * A fall in `scrollTop` is the one signal that the reader took over: growth never lowers it,
   * and with `overflow-anchor: none` on the viewport the browser adjusts nothing of its own, so
   * the only fall no reader made is a shrink's clamp (a fold collapsing, a shorter rebuild),
   * which by definition lands at the live end and is answered there. Deliberately not
   * assistant-ui's rule, which also demands `scrollHeight` be *unchanged* and so misses the
   * reader who scrolls back while a turn is streaming, this view's whole complaint.
   */
  const observe = useCallback(
    (element: HTMLElement): boolean => {
      const moved = element.scrollTop - lastScrollTop.current;
      let current = scrollLanding(landing.current);
      if (current.kind === "anchored" && Math.abs(moved) > END_TOLERANCE_PX) {
        current = { ...current, kind: "settled" };
        landing.current = replaceScrollLanding(landing.current, current);
      }
      record(element);
      if (awaitingTurns(element, remembered.current)) {
        // Nothing drawn and a place held: the view is still waking. Not following, and nothing
        // for a caller to put back either - the commit that draws the turns answers both.
        return false;
      }
      if (atLiveEnd(element) && current.kind !== "anchored") {
        if (current.padded === null) follow();
        else jumpToEnd();
        return true;
      }
      if (following.current && moved < -END_TOLERANCE_PX) {
        following.current = false;
        remember(rememberTurn(element));
        setAtEnd(false);
        return false;
      }
      // A following viewport off the end is left to the callers that can put it back: the layout
      // effect below jumps to the end on what it is told, and the resize observer does it as a
      // turn grows. A scroll event has nothing of its own to answer there.
      return following.current;
    },
    [follow, jumpToEnd, record, remember]
  );

  /**
   * Put the reader back after a rebuild: the turn they were reading where it was, or the live end
   * when it is gone (and the live end whatever the ids say while following, where there is no
   * remembered turn to hold). Runs in the commit the turns themselves changed in, which is not
   * always the one that carried the new ids.
   */
  const settleRebuild = useCallback(
    (element: HTMLElement) => {
      const place = remembered.current;
      if (awaitingTurns(element, place)) {
        // The view is still waking: keep the place and settle it in the commit the turns are
        // drawn in, which is the one below.
        return;
      }
      if (place !== null && seenIds.current === null) {
        // The turns of a woken view, drawn after it mounted: what it woke to is what the reader
        // was left with rather than news, as `restorePlace` takes it when the turns are already
        // there when the hook mounts.
        following.current = false;
        takeAsSeen();
        setAtEnd(false);
      }
      // Not a `[data-message-id="…"]` selector: the key is the session's to choose, and nothing
      // promises it is a valid CSS string.
      const turn = [...element.querySelectorAll<HTMLElement>(TURN_SELECTOR)].find(
        (candidate) => candidate.getAttribute(TURN_ID_ATTRIBUTE) === place?.id
      );
      if (place === null || turn === undefined) {
        jumpToEnd();
        return;
      }
      // The turn survived: put it back where the reader had it, the compensation
      // `features/shell/ViewportAnchor.tsx` performs for the issue list.
      const viewportTop = element.getBoundingClientRect().top;
      const delta = turn.getBoundingClientRect().top - viewportTop - place.top;
      const current = scrollLanding(landing.current);
      if (current.kind === "pending" || current.kind === "anchored") {
        const target = element.scrollTop + delta;
        const padded = padForLanding(element, viewportTop, delta);
        putTheBoxAt(element, target);
        const kind = atLiveEnd(element) ? "anchored" : "settled";
        if (kind !== current.kind || padded !== current.padded) {
          landing.current = replaceScrollLanding(landing.current, { kind, padded });
        }
      } else {
        moveTheBox(element, delta);
      }
      record(element);
      countUnseen();
    },
    [countUnseen, jumpToEnd, record, takeAsSeen]
  );

  /**
   * Start where this view was left: the reader comes back to the turn they were on, and the
   * turns already in the transcript are the ones they were left with rather than news, so
   * nothing is counted until the session writes more. A turn the session's replay dropped lands
   * at the live end, which is `settleRebuild`'s own answer to a place that is gone.
   */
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

  // The scroller is a node this hook can be handed more than once: the view renders it inside an
  // `ErrorBoundary`, whose reset replaces it with a fresh one, at `scrollTop` 0 and carrying none
  // of the old one's position. Re-baseline before the effect below reads that 0 as the reader
  // scrolling back: a viewport that was following takes the live end, and one the reader had
  // scrolled back in has their turn put back where they had it.
  useLayoutEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    record(element);
    const place = remembered.current;
    if (following.current) {
      jumpToEnd();
    } else if (seenIds.current === null && place !== null) {
      // The first commit of a view that woke holding a place, where nothing has been seen yet.
      // A view the shell mounts before its session has answered its subscription draws no turn
      // at all: there is nothing to put the reader back on yet, so the restore waits for the
      // turns (`settleRebuild`), which arrive with the session's replay.
      if (!awaitingTurns(element, place)) {
        restorePlace(element, place);
      }
    } else {
      settleRebuild(element);
    }
  }, [jumpToEnd, record, restorePlace, settleRebuild, viewport]);

  // The turns are not always this hook's to await: assistant-ui applies a rebuilt transcript in a
  // passive effect, one commit after the render that carried the new ids
  // (`useExternalStoreRuntime`), and that commit need not render this hook at all. A rebuild
  // whose turns have not landed yet waits here for them - measured in Chromium, compensating
  // against the DOM still on screen moves the reader by nothing and leaves their place to the
  // browser. The watcher runs only between a rebuild and its turns, never while one streams.
  useEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const watcher = new MutationObserver(() => {
      if (
        !pendingRebuild.current ||
        (pendingRebuild.current === "history"
          ? !showsIds(element, ids.current)
          : showsIds(element, armedIds.current))
      ) {
        return;
      }
      pendingRebuild.current = null;
      watcher.disconnect();
      if (inFront.current) settleRebuild(element);
    });
    rebuildWatcher.current = watcher;
    return () => {
      watcher.disconnect();
      rebuildWatcher.current = null;
    };
  }, [settleRebuild, viewport]);

  useEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const onScroll = () => {
      // Nothing the reader did: a view that is not in front is being laid out over the page,
      // and the clamp that follows arrives here as a scroll of its own (`front`).
      if (!inFront.current) {
        return;
      }
      const { kind } = scrollLanding(landing.current);
      if (kind === "pending") return;
      if (kind === "anchored") {
        if (element.scrollTop === lastScrollTop.current) return;
        // A resize can clamp the box before ResizeObserver runs. Unlike a reader scrolling
        // back, a clamp lowers scrollTop but still leaves the box at its limit.
        if (element.scrollTop < lastScrollTop.current && atLiveEnd(element)) {
          if (pendingRebuild.current === null) settleRebuild(element);
          return;
        }
      }
      // A scroll of a viewport with no turn in it says nothing about where a waking reader is,
      // and `rememberTurn` would answer it with the one place that loses theirs: none.
      if (awaitingTurns(element, remembered.current)) {
        return;
      }
      // The reader's place is re-read on every scroll they make away from the live end, not only
      // on the one that stopped following: `rememberTurn` is a hit test, so taking the place
      // again on an event `observe` has already read it on costs one layout read.
      if (!observe(element)) {
        remember(rememberTurn(element));
      }
    };
    element.addEventListener("scroll", onScroll, { passive: true });
    return () => element.removeEventListener("scroll", onScroll);
  }, [observe, remember, settleRebuild, viewport]);

  // Neither a turn's text growing as it streams nor the viewport's own height changing is a render
  // of this hook's: without the observer the newest line settles just below the fold and stays
  // there. The first element child is the content wrapper, whose height is the transcript's.
  useEffect(() => {
    const element = viewport;
    if (element === null) {
      return;
    }
    const sizes = new ResizeObserver(() => {
      // A view behind the one in front resizes because the shell laid it out over the page, not
      // because its reader is there: it holds what it holds until it is in front again.
      if (!inFront.current) return;
      if (following.current) {
        jumpToEnd();
      } else if (
        scrollLanding(landing.current).kind === "anchored" &&
        pendingRebuild.current === null
      ) {
        settleRebuild(element);
      }
    });
    sizes.observe(element);
    const content = element.firstElementChild;
    if (content !== null) {
      sizes.observe(content);
    }
    return () => sizes.disconnect();
  }, [jumpToEnd, settleRebuild, viewport]);

  // One effect for all four inputs, for the reason `use-follow-latest.ts:72-79` documents: a
  // send's own callback and the refreshed transcript land in either order across renders, so an
  // effect that reacted to one of them alone would miss the other's arrival. It measures the
  // viewport rather than trusting the last scroll event, because a server push can commit before
  // the browser has dispatched the reader's preceding scroll.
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
    const captured = prepended && landing.current.kind === "captured" ? landing.current : null;
    if (captured !== null) landing.current = captured.current;
    const cameToFront = front && !wasFront.current;
    wasFront.current = front;
    if (!front) {
      const current = scrollLanding(landing.current);
      if (current.kind === "pending") {
        landing.current = replaceScrollLanding(landing.current, { ...current, kind: "settled" });
      }
      // A view the reader is not looking at: whatever arrives for it is counted, and nothing
      // of its geometry is read, because the shell is laying it out over the page rather than
      // in it. It keeps its place until the reader comes back to it.
      countUnseen();
      return;
    }
    if (cameToFront) {
      // Back in front, in the box it has now: the reader is put on the turn this view holds
      // for them, or at the live end if they were following it.
      const place = remembered.current;
      if (place === null) {
        jumpToEnd();
      } else {
        restorePlace(element, place);
      }
      return;
    }
    if (ownSend) {
      // A send of the viewer's own takes them back to the live end, wherever they were reading.
      jumpToEnd();
      return;
    }
    if (captured !== null) {
      landing.current = { kind: "pending", padded: captured.current.padded };
      following.current = false;
      remember(captured.place);
      setAtEnd(false);
    }
    const { kind: landingKind } = scrollLanding(landing.current);
    const waitingForHistory =
      prepended || landingKind === "pending" || pendingRebuild.current === "history";
    // Gap pages have no top-prepend anchor. Restore the remembered turn or the live end.
    // Do not mistake a clamp from removing the gap for the reader moving.
    const follows =
      !waitingForHistory && !(rebuilt && landingKind === "anchored") && observe(element);
    if (rebuilt || waitingForHistory) {
      if (contentIds.length === 0) {
        // A rebuild carrying no turn at all: the transcript the reader's place was in is gone,
        // and no later commit will draw it, so the view follows the empty conversation rather
        // than waiting for turns that are not coming (`awaitingTurns`).
        jumpToEnd();
        return;
      }
      // assistant-ui can apply the new turn list after this commit.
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
    if (follows) {
      jumpToEnd();
      return;
    }
    // Every change of the list, not only a change of its last id: a turn updated under one id
    // counts once, and an id that left the list is simply absent.
    countUnseen();
  }, [
    contentIds,
    countUnseen,
    front,
    historyPages,
    jumpToEnd,
    observe,
    ownSendCount,
    remember,
    replayCount,
    restorePlace,
    settleRebuild,
    viewport,
  ]);

  return { atEnd, jumpToEnd, keepPlaceForPrepend, newCount };
}
