import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import {
  putTheBoxAt,
  scrollportHeight,
  scrollportTop,
  whatScrolls,
  whereTheReaderIs,
} from "../../lib/readers-place";
import { PAGE_FOOT_ATTRIBUTE } from "../refs/page-foot";
import { onMarkdownLatePaint } from "../refs/useRenderedMarkdown";

const FOLLOW_POSITION_TOLERANCE_PX = 1;
export const NEWEST_TURN_SELECTOR = "[data-turn]";
const COMPOSER_SELECTOR = '[aria-label="Comment composer"]';
const CONVERSATION_SELECTOR = '[aria-label="Conversation"]';

function whatTheyAreIn(): HTMLElement | null {
  return (
    document.querySelector<HTMLElement>(NEWEST_TURN_SELECTOR) ??
    document.querySelector<HTMLElement>(COMPOSER_SELECTOR)
  );
}

function theBoxThatCarriesThem(): HTMLElement | null {
  const inIt = whatTheyAreIn();
  return inIt === null ? null : whatScrolls(inIt);
}

function composerBand(): string {
  const composer = document.querySelector<HTMLElement>(COMPOSER_SELECTOR);
  if (composer === null) return "0px";
  const style = window.getComputedStyle(composer);
  if (style.position === "sticky") {
    const top = Number.parseFloat(style.top) || 0;
    return `${-Math.round(top + composer.offsetHeight)}px 0px 0px 0px`;
  }
  if (style.position === "fixed") {
    const covered = window.innerHeight - composer.getBoundingClientRect().top;
    return `0px 0px ${-Math.max(0, Math.round(covered))}px 0px`;
  }
  return "0px";
}

function endAboveTheFoot(scroller: HTMLElement | null, newest: HTMLElement): number {
  const foot = document.querySelector(`[${PAGE_FOOT_ATTRIBUTE}]`)?.getBoundingClientRect().bottom;
  const list = newest.closest(CONVERSATION_SELECTOR)?.getBoundingClientRect().bottom;
  if (foot === undefined || list === undefined || foot <= list) return Number.POSITIVE_INFINITY;
  const page = scroller ?? document.documentElement;
  return page.scrollHeight - scrollportHeight(scroller) - (foot - list);
}

export function useFollowLatest({
  enabled,
  latestItemSeq,
  turnList,
  onFirstPlacement,
  ownSendCount,
}: {
  enabled: boolean;
  latestItemSeq: number | undefined;
  turnList: HTMLElement | null;
  onFirstPlacement?: () => void;
  ownSendCount: number;
}): {
  atTop: boolean;
  jumpToLatest: () => HTMLElement | null;
  newestCardOnScreen: boolean;
  pinnedToTop: () => boolean;
} {
  const [atTop, setAtTop] = useState(true);
  const [newestCardOnScreen, setNewestCardOnScreen] = useState(false);
  const atTopRef = useRef(true);
  const previousItemSeq = useRef<number | undefined>(undefined);
  const previousSends = useRef(ownSendCount);
  const followedAt = useRef<number | undefined>(undefined);
  const onFirstPlacementRef = useRef(onFirstPlacement);
  useLayoutEffect(() => {
    onFirstPlacementRef.current = onFirstPlacement;
  });
  const followsLatest = useCallback(() => {
    const at = whereTheReaderIs(theBoxThatCarriesThem());
    return (
      at <= 0 ||
      (followedAt.current !== undefined &&
        Math.abs(at - followedAt.current) <= FOLLOW_POSITION_TOLERANCE_PX)
    );
  }, []);

  const jumpToLatest = useCallback(() => {
    const newest = document.querySelector<HTMLElement>(NEWEST_TURN_SELECTOR);
    const scroller = theBoxThatCarriesThem();
    if (newest === null) {
      putTheBoxAt(scroller, 0);
    } else {
      const composer = document.querySelector<HTMLElement>(COMPOSER_SELECTOR);
      const composerAbove =
        composer !== null && window.getComputedStyle(composer).position !== "fixed";
      const composerHeight = composerAbove ? composer.getBoundingClientRect().height : 0;
      const target =
        whereTheReaderIs(scroller) +
        newest.getBoundingClientRect().top -
        scrollportTop(scroller) -
        composerHeight;
      putTheBoxAt(scroller, Math.max(Math.min(target, endAboveTheFoot(scroller, newest)), 0));
    }
    followedAt.current = whereTheReaderIs(scroller);
    return newest;
  }, []);
  useEffect(() => {
    const onScroll = (event?: Event) => {
      if (event?.target instanceof Element) {
        const inIt = whatTheyAreIn();
        if (inIt === null || !event.target.contains(inIt)) return;
      }
      const nextAtTop = followsLatest();
      atTopRef.current = nextAtTop;
      setAtTop(nextAtTop);
    };
    window.addEventListener("scroll", onScroll, { capture: true, passive: true });
    onScroll();
    return () => window.removeEventListener("scroll", onScroll, true);
  }, [followsLatest]);

  useEffect(() => {
    if (turnList === null || !enabled) {
      setNewestCardOnScreen(false);
      return;
    }
    let observer: IntersectionObserver | null = null;
    let band = composerBand();
    let card: Element | null = null;
    const watch = (nextBand: string) => {
      const nextCard = turnList.querySelector(NEWEST_TURN_SELECTOR);
      if (observer !== null && nextBand === band && nextCard === card) return;
      band = nextBand;
      card = nextCard;
      observer?.disconnect();
      observer = null;
      if (card === null) {
        setNewestCardOnScreen(false);
        return;
      }
      observer = new IntersectionObserver(
        (entries) => {
          const last = entries.at(-1);
          if (last !== undefined) setNewestCardOnScreen(last.isIntersecting);
        },
        { rootMargin: band }
      );
      observer.observe(card);
    };
    const resized = () => watch(composerBand());
    watch(band);
    const cards = new MutationObserver(() => watch(band));
    cards.observe(turnList, { childList: true });
    const composer = document.querySelector<HTMLElement>(COMPOSER_SELECTOR);
    const sizes = composer === null ? null : new ResizeObserver(resized);
    if (composer !== null) sizes?.observe(composer);
    window.addEventListener("resize", resized);
    return () => {
      window.removeEventListener("resize", resized);
      sizes?.disconnect();
      cards.disconnect();
      observer?.disconnect();
    };
  }, [enabled, turnList]);

  useLayoutEffect(() => {
    if (!enabled) {
      return;
    }
    const ownSend = ownSendCount !== previousSends.current;
    previousSends.current = ownSendCount;
    if (latestItemSeq === undefined) {
      return;
    }
    const first = previousItemSeq.current === undefined;
    const changed = previousItemSeq.current !== latestItemSeq;
    previousItemSeq.current = latestItemSeq;
    if (!changed && !ownSend) {
      return;
    }
    const followsLatestNow = first || ownSend || followsLatest();
    atTopRef.current = followsLatestNow;
    setAtTop(followsLatestNow);
    if (followsLatestNow) {
      jumpToLatest();
    }
    if (first) {
      onFirstPlacementRef.current?.();
    }
  }, [enabled, followsLatest, jumpToLatest, latestItemSeq, ownSendCount]);

  useEffect(
    () =>
      onMarkdownLatePaint((element) => {
        if (!enabled || !followsLatest()) {
          return;
        }
        if (document.querySelector(NEWEST_TURN_SELECTOR)?.contains(element) === true) {
          jumpToLatest();
        }
      }),
    [enabled, followsLatest, jumpToLatest]
  );

  return {
    atTop,
    jumpToLatest,
    newestCardOnScreen,
    pinnedToTop: followsLatest,
  };
}
