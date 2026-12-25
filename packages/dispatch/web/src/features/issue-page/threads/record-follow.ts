import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import {
  putTheBoxAt,
  scrollportHeight,
  scrollportTop,
  whatScrolls,
  whereTheReaderIs,
} from "../../doc/readers-place";

const FOLLOW_TOLERANCE_PX = 1;

export interface RecordFollow {
  readonly atEnd: boolean;
  readonly follows: () => boolean;
  readonly jumpToLatest: () => void;
  readonly newestOnScreen: boolean;
}

function entryOf(list: HTMLElement | null, id: string): HTMLElement | null {
  return list?.querySelector<HTMLElement>(`[data-thread-entry="${CSS.escape(id)}"]`) ?? null;
}

export function useRecordFollow(list: HTMLElement | null, newest: string): RecordFollow {
  const [atEnd, setAtEnd] = useState(true);
  const [newestOnScreen, setNewestOnScreen] = useState(false);
  const followedAt = useRef<number | undefined>(undefined);
  const followedBefore = useRef(true);
  const previousNewest = useRef(newest);

  const follows = useCallback(() => {
    const scroller = list === null ? null : whatScrolls(list);
    const at = whereTheReaderIs(scroller);
    const end = (scroller ?? document.documentElement).scrollHeight - scrollportHeight(scroller);
    return (
      at >= end - FOLLOW_TOLERANCE_PX ||
      (followedAt.current !== undefined && Math.abs(at - followedAt.current) <= FOLLOW_TOLERANCE_PX)
    );
  }, [list]);

  const jumpToLatest = useCallback(() => {
    const entry = entryOf(list, newest);
    if (list === null || entry === null) return;
    const scroller = whatScrolls(list);
    const style = window.getComputedStyle(scroller ?? document.documentElement);
    const padding = Number.parseFloat(style.scrollPaddingTop) || 0;
    const top =
      whereTheReaderIs(scroller) +
      entry.getBoundingClientRect().top -
      scrollportTop(scroller) -
      padding;
    putTheBoxAt(scroller, Math.max(0, top));
    followedAt.current = whereTheReaderIs(scroller);
    followedBefore.current = true;
    setAtEnd(true);
  }, [list, newest]);

  useEffect(() => {
    if (list === null) return undefined;
    const scrolled = () => {
      const now = follows();
      followedBefore.current = now;
      setAtEnd(now);
    };
    window.addEventListener("scroll", scrolled, { capture: true, passive: true });
    window.addEventListener("resize", scrolled);
    scrolled();
    return () => {
      window.removeEventListener("scroll", scrolled, true);
      window.removeEventListener("resize", scrolled);
    };
  }, [follows, list]);

  useEffect(() => {
    const entry = entryOf(list, newest);
    if (entry === null) {
      setNewestOnScreen(false);
      return undefined;
    }
    const observer = new IntersectionObserver((seen) => {
      const last = seen.at(-1);
      if (last !== undefined) setNewestOnScreen(last.isIntersecting);
    });
    observer.observe(entry);
    return () => observer.disconnect();
  }, [list, newest]);

  useLayoutEffect(() => {
    if (previousNewest.current === newest) return;
    previousNewest.current = newest;
    if (followedBefore.current) jumpToLatest();
  }, [jumpToLatest, newest]);

  return { atEnd, follows, jumpToLatest, newestOnScreen };
}
