import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import { waitsForOwnPress } from "../../components/focus-place";
import { READER_ACTS } from "../../components/reader-acts";
import { movesTheReader, thePageMovedIt } from "../../lib/readers-scroll";
import type { ConversationNode } from "./conversation-wire";
import { type ConversationTreeRead, useConversationTree } from "./useConversationTree";

export const ASKS_WAIT_MS = 1_000;

const NO_NODES: readonly ConversationNode[] = [];

function drawsFromAsks(node: ConversationNode): boolean {
  return node.kind === "ask" && (node.answer !== undefined || node.resolution === undefined);
}

export function useTreeAfterAsks(issueKey: string, visible: boolean): ConversationTreeRead {
  const read = useConversationTree(issueKey, visible);
  const asks = useQuery(issueAsksQuery(issueKey));
  const [drawn, setDrawn] = useState(false);
  const [late, setLate] = useState(false);
  const answered =
    asks.data !== undefined || asks.failureCount > 0 || asks.isError || asks.isPaused;
  const held =
    !drawn &&
    !answered &&
    !late &&
    !read.page.replaced &&
    read.first !== undefined &&
    read.nodes.some(drawsFromAsks);
  if (!drawn && !held && (read.first !== undefined || read.page.replaced)) setDrawn(true);
  useEffect(() => {
    if (!held) return;
    const wait = window.setTimeout(() => setLate(true), ASKS_WAIT_MS);
    return () => window.clearTimeout(wait);
  }, [held]);
  if (!held) return read;
  return {
    first: undefined,
    nodes: NO_NODES,
    page: { ...read.page, error: undefined, kind: "loading", replaced: false },
    readAt: 0,
  };
}

const READERS_CONTROL =
  'a[href], button, input, select, textarea, summary, [contenteditable="true"], [tabindex]:not([tabindex="-1"])';

const OPEN_LAYER = '[role="menu"], [role="dialog"], [role="alertdialog"], dialog';

const SCROLLING_KEYS: Record<string, true> = {
  " ": true,
  ArrowDown: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
};

export interface ReaderFirst {
  readonly chose: () => boolean;
  readonly scrolled: (row: HTMLElement | null) => boolean;
  readonly focusSoon: (rowId: string, focus: (scroll: boolean) => void) => void;
}

interface Seen {
  readonly actedIn: Set<Element>;
  readonly scrolled: Set<Element>;
  pressedIn?: Element | null;
  over: boolean;
}

export function useReaderFirst(
  drawn: boolean,
  boxOf: (element: HTMLElement) => Element | null,
  openedOn?: Element | null
): ReaderFirst {
  const [first] = useState(() => {
    const open = openedOn === undefined ? document.activeElement : openedOn;
    const pressed = open !== null && waitsForOwnPress(open);
    const seen: Seen = { actedIn: new Set(), over: false, scrolled: new Set() };
    const chose = (): boolean => {
      const now = document.activeElement;
      if (now === null) return false;
      if (!now.matches(READERS_CONTROL) && now.closest(OPEN_LAYER) === null) return false;
      return waitsForOwnPress(now) || (!seen.over && (now !== open || pressed));
    };
    const scrolled = (row: HTMLElement | null): boolean => {
      const box = row === null ? null : boxOf(row);
      return !seen.over && box !== null && seen.scrolled.has(box);
    };
    const focusSoon = (rowId: string, focus: (scroll: boolean) => void): void => {
      requestAnimationFrame(() => {
        if (!chose()) focus(!scrolled(document.getElementById(rowId)));
      });
    };
    return { chose, focusSoon, scrolled, seen };
  });
  useLayoutEffect(() => {
    if (drawn) return;
    const { seen } = first;
    const listening = new AbortController();
    const options = { capture: true, passive: true, signal: listening.signal };
    const boxAt = (target: EventTarget | null) =>
      target instanceof HTMLElement ? boxOf(target) : null;
    const acted = (event: Event) => {
      let box = boxAt(event.target);
      if (event instanceof KeyboardEvent) {
        if (SCROLLING_KEYS[event.key] !== true || !movesTheReader(event)) return;
        if (event.target === document.body && seen.pressedIn != null) box = seen.pressedIn;
      } else if (event.type === "pointerdown") {
        seen.pressedIn = box;
      }
      if (box !== null) seen.actedIn.add(box);
    };
    for (const type of READER_ACTS) window.addEventListener(type, acted, options);
    const moved = (event: Event) => {
      const box = event.target === document ? document.scrollingElement : event.target;
      if (!(box instanceof HTMLElement) || !seen.actedIn.has(box)) return;
      if (!thePageMovedIt(box === document.scrollingElement ? null : box)) seen.scrolled.add(box);
    };
    document.addEventListener("scroll", moved, options);
    return () => listening.abort();
  }, [drawn, first, boxOf]);
  useEffect(() => {
    if (!drawn) return;
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => {
        first.seen.over = true;
      });
    });
    return () => cancelAnimationFrame(frame);
  }, [drawn, first]);
  return first;
}
