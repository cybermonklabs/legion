import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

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
