import { useEffect, useMemo, useRef } from "react";

import { refusedByClosing } from "./refused-by-closing";
import { holdsNoWords, type Line, unsaved } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";
import type { ConversationTreeRead } from "./useConversationTree";
import { NEW_POST_PAUSE_MS, type TreeLines } from "./useTreeLines";

const TURN_MS = 500;

async function inTurn(issueKey: string, send: () => void): Promise<void> {
  const { locks } = navigator;
  if (!locks) {
    send();
    return;
  }
  await locks.request(`dispatch.tree-lines:${issueKey}`, async () => {
    send();
    const turn = Promise.withResolvers<void>();
    setTimeout(turn.resolve, TURN_MS);
    await turn.promise;
  });
}

function isWaiting(line: Line, sending: ReadonlySet<string>): boolean {
  return unsaved(line) && !holdsNoWords(line) && !sending.has(line.key);
}

function isBeingTyped({ typed }: Line): boolean {
  if (typed === undefined || typed.left === true) return false;
  return Date.now() - typed.at < NEW_POST_PAUSE_MS;
}

function asShown(line: Line, { live, sending }: TreeLines): Line {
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
  const { leave, lines, sending } = kept;
  const isRead = !loading && first !== undefined;
  const sent = useRef<{ readonly isClosed: boolean; readonly keys: Set<string> }>(undefined);
  useEffect(() => {
    if (!isRead) return;
    if (sent.current?.isClosed !== isClosed) sent.current = { isClosed, keys: new Set() };
    const { keys } = sent.current;
    const due = lines.filter(
      (line) =>
        !keys.has(line.key) &&
        isWaiting(line, sending) &&
        !isBeingTyped(line) &&
        (isClosed ? line.failed === undefined : refusedByClosing(line))
    );
    if (due.length === 0) return;
    for (const { key } of due) keys.add(key);
    void inTurn(issueKey, () => {
      for (const { key } of due) leave(key);
    });
  }, [isClosed, isRead, issueKey, leave, lines, sending]);

  return useMemo(
    () => (isClosed ? { ...kept, lines: kept.lines.map((line) => asShown(line, kept)) } : kept),
    [isClosed, kept]
  );
}
