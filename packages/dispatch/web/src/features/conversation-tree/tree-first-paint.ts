import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import { landingHolds } from "../../components/focus-place";
import { READER_ACTS } from "../../components/reader-acts";
import { movesTheReader, thePageMovedIt } from "../../lib/readers-scroll";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import type { ConversationNode } from "./conversation-wire";
import { useReplacesList } from "./tree-replaces-list";
import { type ConversationTreeRead, useConversationTree } from "./useConversationTree";

export const FIRST_PAINT_WAIT_MS = 1_000;

const NO_NODES: readonly ConversationNode[] = [];

type Drawn = "not yet" | "with In short" | "without In short";

export interface TreeFirstPaint {
  readonly inShort: boolean;
  readonly read: ConversationTreeRead;
}

function drawsFromAsks(node: ConversationNode): boolean {
  return node.kind === "ask" && (node.answer !== undefined || node.resolution === undefined);
}

export function useTreeFirstPaint(
  issueKey: string,
  visible: boolean,
  inShortSettled: boolean
): TreeFirstPaint {
  const read = useConversationTree(issueKey, visible);
  const asks = useQuery(issueAsksQuery(issueKey));
  const [drawn, setDrawn] = useState<Drawn>("not yet");
  const [late, setLate] = useState(false);
  const asksIn = asks.data !== undefined || asks.failureCount > 0 || asks.isError || asks.isPaused;
  const waitsForAsks = !asksIn && read.nodes.some(drawsFromAsks);
  const held =
    drawn === "not yet" && !late && read.first !== undefined && (waitsForAsks || !inShortSettled);
  if (drawn === "not yet" && !held && read.first !== undefined) {
    setDrawn(inShortSettled ? "with In short" : "without In short");
  }
  if (drawn === "without In short" && !visible && inShortSettled) setDrawn("with In short");
  useEffect(() => {
    if (!held) return;
    const wait = window.setTimeout(() => setLate(true), FIRST_PAINT_WAIT_MS);
    return () => window.clearTimeout(wait);
  }, [held]);
  const inShort = drawn === "with In short";
  if (!held) return { inShort, read };
  return {
    inShort,
    read: { ...read, error: null, first: undefined, loading: true, nodes: NO_NODES, readAt: 0 },
  };
}

const READERS_CONTROL =
  'a[href], button, input, select, textarea, summary, [contenteditable="true"], [tabindex]:not([tabindex="-1"])';

const OPEN_LAYER = '[role="menu"], [role="dialog"], [role="alertdialog"], dialog';

const HOLDS_THE_FOCUS = `${OPEN_LAYER}, aside[${DETAILS_ATTRIBUTE}]`;

const TOUCH_FIRST = "(pointer: coarse)";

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
  readonly opensLine: () => boolean;
  readonly scrolled: (row: HTMLElement | null) => boolean;
  readonly focusFirst: (rowId: string, focus: (scroll: boolean) => void) => void;
}

interface Seen {
  readonly actedIn: Set<Element>;
  readonly scrolled: Set<Element>;
  pressedIn?: Element | null;
  over: boolean;
}

export function useReaderFirst(
  drawn: boolean,
  boxOf: (element: HTMLElement) => Element | null
): ReaderFirst {
  const replaces = useReplacesList();
  const [first] = useState(() => {
    const open = document.activeElement;
    const seen: Seen = { actedIn: new Set(), over: false, scrolled: new Set() };
    const chose = (): boolean => {
      const now = document.activeElement;
      return (
        !seen.over &&
        (replaces ||
          (now !== null &&
            (now.closest(HOLDS_THE_FOCUS) !== null ||
              landingHolds(now) ||
              (now !== open && now.matches(READERS_CONTROL)))))
      );
    };
    const scrolled = (row: HTMLElement | null): boolean => {
      const box = row === null ? null : boxOf(row);
      return !seen.over && box !== null && seen.scrolled.has(box);
    };
    const focusFirst = (rowId: string, focus: (scroll: boolean) => void): void => {
      if (!chose()) focus(!scrolled(document.getElementById(rowId)));
    };
    const opensLine = () => !window.matchMedia(TOUCH_FIRST).matches && !chose();
    return { chose, focusFirst, opensLine, scrolled, seen };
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
