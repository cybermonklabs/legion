import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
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

export interface ReaderFirst {
  /** The reader holds the focus in a control of the page or in an open menu or dialog. */
  readonly chose: () => boolean;
  /** The reader scrolled while the tree waited. */
  readonly scrolled: () => boolean;
  /** Gives the first focus in the next frame, unless the reader chose a control by then; it scrolls
   *  only when the reader did not. */
  readonly focusSoon: (focus: (scroll: boolean) => void) => void;
}

/**
 * What the reader did while the tree waited for its first paint. The first focus and the landing on
 * an address take no focus from a control the reader chose after the tab opened, and pull back no
 * reader who scrolled. The focus stands nowhere on the body, where it stood when the tab opened, or
 * on a place the page focused out of the tab order. From the second frame after the first paint on,
 * both read nothing, so each later move of the focus acts as before.
 */
export function useReaderFirst(drawn: boolean): ReaderFirst {
  const [first] = useState(() => {
    const open = document.activeElement;
    const seen = { over: false, scrolled: false };
    const chose = (): boolean => {
      const now = document.activeElement;
      return (
        !seen.over &&
        now !== null &&
        now !== open &&
        (now.matches(READERS_CONTROL) || now.closest(OPEN_LAYER) !== null)
      );
    };
    const scrolled = (): boolean => !seen.over && seen.scrolled;
    const focusSoon = (focus: (scroll: boolean) => void): void => {
      requestAnimationFrame(() => {
        if (!chose()) focus(!scrolled());
      });
    };
    return { chose, focusSoon, scrolled, seen };
  });
  useLayoutEffect(() => {
    if (drawn) return;
    const saw = () => {
      first.seen.scrolled = true;
    };
    document.addEventListener("scroll", saw, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", saw, { capture: true });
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
