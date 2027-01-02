import { useEffect, useMemo, useRef } from "react";

import { type ClosedIssuePage, closedIssueTurns } from "./closed-issue-turns";
import { refusedByClosing } from "./refused-by-closing";
import { holdsNoWords, type Line, unsaved } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";
import type { ConversationTreeRead } from "./useConversationTree";
import type { TreeLines } from "./useTreeLines";

function isWaiting(line: Line, sending: ReadonlySet<string>): boolean {
  return unsaved(line) && !holdsNoWords(line) && !sending.has(line.key);
}

export function asShown(line: Line, { live, sending }: Pick<TreeLines, "live" | "sending">): Line {
  if (!isWaiting(line, sending)) return line;
  const isHeldBack = line.stored === undefined && line.failed === undefined && line.key !== live;
  return refusedByClosing(line) || isHeldBack
    ? { ...line, failed: TREE_WORDS.notes.waitsForReopening }
    : line;
}

export function useClosedIssueLines(
  issueKey: string,
  kept: TreeLines,
  isClosed: boolean,
  { first, loading }: Pick<ConversationTreeRead, "first" | "loading">
): TreeLines {
  const { leave, live, store } = kept;
  const isRead = !loading && first !== undefined;
  const opened = useRef({ at: 0, key: live });
  if (opened.current.key !== live) opened.current = { at: Date.now(), key: live };
  const now: ClosedIssuePage = { isClosed, isRead, leave, opened: opened.current };
  const page = useRef(now);
  page.current = now;
  const turns = useRef<ReturnType<typeof closedIssueTurns>>(undefined);
  useEffect(() => {
    const made = closedIssueTurns(issueKey, store, page);
    turns.current = made;
    return made.end;
  }, [issueKey, store]);
  useEffect(() => turns.current?.look());

  return useMemo(
    () => (isClosed ? { ...kept, lines: kept.lines.map((line) => asShown(line, kept)) } : kept),
    [isClosed, kept]
  );
}
