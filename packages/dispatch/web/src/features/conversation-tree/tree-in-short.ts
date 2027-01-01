import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useState } from "react";

import type { TreeCheck } from "../issue-summary/in-short-counts";
import { type InShort, useInShort } from "../issue-summary/useInShort";
import { assembleTree } from "./assemble";
import { type ConversationPages, conversationTreeQuery } from "./useConversationTree";
import { verificationEntries } from "./views/tree-views";

/** The longest the rows wait for "In short" where it stands above them, from the moment the tree's
 *  read is in. */
export const IN_SHORT_WAIT_MS = 400;

/** From this width of the tab, "In short" stands in the pane beside the rows (`@min-[600px]/tab`). */
const PANE_WIDTH_PX = 600;

/** The checks the Verification tab draws from the same read: each standing check under a
 *  requirement it serves, once. Undefined while a page of the tree is unread. */
export function treeChecks(read: ConversationPages): readonly TreeCheck[] | undefined {
  if (read.pages.at(-1)?.cursor != null) return undefined;
  const tree = assembleTree(read.pages.flatMap((page) => page.nodes));
  const ids = new Set(verificationEntries(tree).flatMap((entry) => entry.checks));
  return [...ids].map((id) => ({ block: tree.rows.get(id)?.node.block_id }));
}

export interface TreeInShort {
  /** Draw "In short" above the rows: it had settled when they were first drawn, or the tab has
   *  been left and the section settled since. */
  readonly above: boolean;
  readonly inShort: InShort;
  /** Draw the pane beside the rows, "In short" over Contents: its reads have settled once. */
  readonly pane: boolean;
  /** The rows wait: the tree's read is not in, the tab's width is not yet measured, or "In short"
   *  stands above them, has not settled, and the wait is not over. */
  readonly rowsHeld: boolean;
  /** The element whose width is the tab's. */
  readonly setBox: (box: HTMLElement | null) => void;
}

export function useTreeInShort(issueKey: string, visible: boolean): TreeInShort {
  const tree = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: false,
    select: treeChecks,
  });
  const inShort = useInShort(issueKey, tree.data);
  const treeIn = tree.status !== "pending";
  const [box, setBox] = useState<HTMLElement | null>(null);
  const [wide, setWide] = useState<boolean | undefined>(undefined);
  useLayoutEffect(() => {
    if (box !== null) setWide(box.getBoundingClientRect().width >= PANE_WIDTH_PX);
  }, [box]);
  const [waited, setWaited] = useState(false);
  useEffect(() => {
    if (!treeIn || inShort.settled) return;
    const wait = setTimeout(() => setWaited(true), IN_SHORT_WAIT_MS);
    return () => clearTimeout(wait);
  }, [inShort.settled, treeIn]);
  const [settledOnce, setSettledOnce] = useState(false);
  if (inShort.settled && !settledOnce) setSettledOnce(true);
  const [rows, setRows] = useState<"held" | "above" | "alone">("held");
  const mayDraw = treeIn && wide !== undefined && (wide || settledOnce || waited);
  if (rows === "held" && mayDraw) setRows(settledOnce ? "above" : "alone");
  if (rows === "alone" && !visible && settledOnce) setRows("above");
  return { above: rows === "above", inShort, pane: settledOnce, rowsHeld: rows === "held", setBox };
}
