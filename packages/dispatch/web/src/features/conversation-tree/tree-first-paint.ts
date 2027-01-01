import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { issueAsksQuery } from "../../api/queries";
import type { ConversationNode } from "./conversation-wire";
import { type ConversationTreeRead, useConversationTree } from "./useConversationTree";

/** How long the first paint waits for what it draws beside the tree's words, from the moment the
 *  tree's own read answered: the questions' read and the reads of "In short". They leave with the
 *  tree's read and answer within a few hundred ms of it; a wait past a second would hold the tree's
 *  words back, so after it the words are drawn, the options come when their read does, and "In short"
 *  waits for the tab's next opening. */
export const FIRST_PAINT_WAIT_MS = 1_000;

const NO_NODES: readonly ConversationNode[] = [];

/** A question draws its options, and an open one its body, from the questions' read: every question
 *  but one closed without an answer (TreeRow). */
function drawsFromAsks(node: ConversationNode): boolean {
  return node.kind === "ask" && (node.answer !== undefined || node.resolution === undefined);
}

export interface TreeFirstPaint {
  /** Draw "In short": it had settled at the first paint, or it settled while the tab was out of
   *  sight after it. So it never comes in above rows, or over Contents, that are already drawn. */
  readonly inShort: boolean;
  /** The tree's read as the tab draws it: not yet answered until the first paint. */
  readonly read: ConversationTreeRead;
}

type Drawn = "not yet" | "with In short" | "without In short";

/**
 * The tree's read as the Conversation tab draws it. It reads as not yet answered until the first
 * paint holds what it draws from other reads, so no row grows or moves under the reader's eyes:
 * "In short", until its reads have settled (`inShortSettled`); and, in a tree that holds a question,
 * each question's options and each open question's body, until the questions' read is in the cache,
 * has answered, has failed once or waits for the network. After FIRST_PAINT_WAIT_MS the tree is
 * drawn with what has come. Only the first paint waits: once the tree is drawn, no later read hides
 * it.
 */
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
