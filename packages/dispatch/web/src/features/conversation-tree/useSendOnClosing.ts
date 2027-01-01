import { useEffect, useRef } from "react";

import { holdsNoWords, type Line, refusedByClosing, unsaved } from "./tree-lines";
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

function isBeingTyped({ typedAt }: Line): boolean {
  return typedAt !== undefined && Date.now() - typedAt < NEW_POST_PAUSE_MS;
}

export function waitsForReopening(line: Line, { live, sending }: TreeLines): boolean {
  if (!isWaiting(line, sending)) return false;
  return refusedByClosing(line) || (line.failed === undefined && line.key !== live);
}

export function useSendOnClosing(
  issueKey: string,
  { leave, lines, sending }: TreeLines,
  isClosed: boolean,
  isRead: boolean
): void {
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
}
