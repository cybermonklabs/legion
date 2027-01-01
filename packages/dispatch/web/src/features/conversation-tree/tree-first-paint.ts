import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import { READER_ACTS } from "../../components/reader-acts";
import type { ConversationNode } from "./conversation-wire";
import { type ConversationTreeRead, useConversationTree } from "./useConversationTree";

/** How long the first paint of a tree that holds a question waits for the questions' read, from the
 *  moment the tree's own read answered. The two reads leave together and answer within a few hundred
 *  ms of each other; a wait past a second would hold the tree's words back, so after it the words are
 *  drawn and the options come when their read does. */
export const ASKS_WAIT_MS = 1_000;

const NO_NODES: readonly ConversationNode[] = [];

/** A question draws its options, and an open one its body, from the questions' read: every question
 *  but one closed without an answer (TreeRow). */
function drawsFromAsks(node: ConversationNode): boolean {
  return node.kind === "ask" && (node.answer !== undefined || node.resolution === undefined);
}

/**
 * The tree's read as the Conversation tab draws it. A tree that holds a question reads as not yet
 * answered until the questions' read has, so the first paint holds each question's options and each
 * open question's body, and no row grows under the reader's eyes. The tree is drawn at once when the
 * questions are in the cache, when their read has failed once or waits for the network, and after
 * ASKS_WAIT_MS. Only the first paint waits: once the tree is drawn, no later read of either hides it.
 */
export function useTreeAfterAsks(issueKey: string, visible: boolean): ConversationTreeRead {
  const read = useConversationTree(issueKey, visible);
  const asks = useQuery(issueAsksQuery(issueKey));
  const [drawn, setDrawn] = useState(false);
  const [late, setLate] = useState(false);
  const answered =
    asks.data !== undefined || asks.failureCount > 0 || asks.isError || asks.isPaused;
  const held =
    !drawn && !answered && !late && read.first !== undefined && read.nodes.some(drawsFromAsks);
  if (!drawn && !held && read.first !== undefined) setDrawn(true);
  useEffect(() => {
    if (!held) return;
    const wait = window.setTimeout(() => setLate(true), ASKS_WAIT_MS);
    return () => window.clearTimeout(wait);
  }, [held]);
  if (!held) return read;
  return { ...read, error: null, first: undefined, loading: true, nodes: NO_NODES, readAt: 0 };
}

const READERS_CONTROL =
  'a[href], button, input, select, textarea, summary, [contenteditable="true"], [tabindex]:not([tabindex="-1"])';

const OPEN_LAYER = '[role="menu"], [role="dialog"], [role="alertdialog"], dialog';

/** The keys that scroll the box they act in. */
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
  /** The reader holds the focus in a control of the page or in an open menu or dialog. */
  readonly chose: () => boolean;
  /** The reader scrolled the box that holds `row` while the tree waited. */
  readonly scrolled: (row: HTMLElement | null) => boolean;
  /** Gives the first focus in the next frame, unless the reader chose a control by then; it scrolls
   *  the row `rowId` names only when the reader did not scroll its box. */
  readonly focusSoon: (rowId: string, focus: (scroll: boolean) => void) => void;
}

interface ReaderScroll {
  readonly act: Event;
  readonly box: Element;
}

/**
 * What the reader did while the tree waited for its first paint. The first focus and the landing on
 * an address take no focus from a control the reader chose after the tab opened, and pull back no
 * reader who scrolled. The focus stands nowhere on the body, where it stood when the tab opened, or
 * on a place the page focused out of the tab order. A scroll is the reader's when it moves the box
 * that holds the tree (`boxOf` a row) after a wheel, a touch, a scrolling key, or a pointer pressed
 * in that box; a scroll the page makes itself counts for nothing. From the second frame after the
 * first paint on, both read nothing, so each later move of the focus acts as before.
 */
export function useReaderFirst(
  drawn: boolean,
  boxOf: (row: HTMLElement) => Element | null
): ReaderFirst {
  const [first] = useState(() => {
    const open = document.activeElement;
    const seen: { act?: Event; over: boolean; scrolls: ReaderScroll[] } = {
      over: false,
      scrolls: [],
    };
    const chose = (): boolean => {
      const now = document.activeElement;
      return (
        !seen.over &&
        now !== null &&
        now !== open &&
        (now.matches(READERS_CONTROL) || now.closest(OPEN_LAYER) !== null)
      );
    };
    const scrolled = (row: HTMLElement | null): boolean => {
      const box = row === null ? null : boxOf(row);
      return (
        !seen.over &&
        box !== null &&
        seen.scrolls.some(
          ({ act, box: moved }) =>
            moved === box &&
            (act.type !== "pointerdown" || (act.target instanceof Node && box.contains(act.target)))
        )
      );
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
    const acted = (event: Event) => {
      if (!(event instanceof KeyboardEvent) || SCROLLING_KEYS[event.key] === true) seen.act = event;
    };
    for (const type of READER_ACTS) window.addEventListener(type, acted, options);
    const moved = (event: Event) => {
      const box = event.target === document ? document.scrollingElement : event.target;
      if (seen.act !== undefined && box instanceof Element)
        seen.scrolls.push({ act: seen.act, box });
    };
    document.addEventListener("scroll", moved, options);
    return () => listening.abort();
  }, [drawn, first]);
  // The tab's first focus asks for its frame in an effect after this one, so it comes before the
  // second frame that ends the reading.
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
