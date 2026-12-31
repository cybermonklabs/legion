import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { api, isAgentHistoryNoAnswer } from "../../api/client";
import { useReadState } from "../../api/page-error";
import { beginReadAttempt } from "../../api/query-client";
import {
  type AgentConversation,
  applyFrames,
  EMPTY_CONVERSATION,
  mergeHistory,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";
import {
  agentHistoryKey,
  agentHistoryRefused,
  type EarlierTurns,
  type HistoryPageFrames,
  readHistoryPage,
} from "./useAgentStream";

export type SubagentRead = "failed" | "loading" | "no-answer" | "read";

const PAGES_BACK = 5;

export interface SubagentTranscriptView {
  readonly conversation: AgentConversation;
  readonly earlierTurns: EarlierTurns | undefined;
  readonly pages: number;
  readonly read: SubagentRead;
  readonly refused: boolean;
  readonly replaced: number;
  readonly retry: () => void;
  readonly retrying: boolean;
}

interface HeldRows {
  readonly earlier: HistoryPageFrames["earlier"];
  readonly newest: readonly unknown[] | undefined;
  readonly older: readonly unknown[];
  readonly prepended: number;
  readonly replaced: number;
}

const NOTHING_HELD: HeldRows = {
  earlier: undefined,
  newest: undefined,
  older: [],
  prepended: 0,
  replaced: 0,
};

function rowKey(value: unknown): string | undefined {
  const frame = readRenderableFrame(value);
  if (frame === undefined) return undefined;
  if (frame.kind === "message") return `m:${frame.message.id}`;
  return frame.kind === "tool-result" ? `r:${frame.result.toolCallId}` : undefined;
}

function rowKeys(frames: readonly unknown[]): ReadonlySet<string> {
  const keys = new Set<string>();
  for (const frame of frames) {
    const key = rowKey(frame);
    if (key !== undefined) keys.add(key);
  }
  return keys;
}

function rowsBeside(frames: readonly unknown[], held: ReadonlySet<string>): unknown[] {
  return frames.filter((frame) => {
    const key = rowKey(frame);
    return key !== undefined && !held.has(key);
  });
}

function heldInOrder(held: HeldRows): readonly unknown[] {
  return held.newest === undefined ? held.older : [...held.older, ...held.newest];
}

function placeIn(rows: readonly unknown[], keys: ReadonlySet<string>): number {
  return rows.findIndex((frame) => {
    const key = rowKey(frame);
    return key !== undefined && keys.has(key);
  });
}

function withNewest(held: HeldRows, newest: HistoryPageFrames): HeldRows {
  const ordered = heldInOrder(held);
  const at = placeIn(ordered, rowKeys(newest.frames));
  if (at < 0 && rowKeys(ordered).size > 0) {
    return {
      ...NOTHING_HELD,
      earlier: newest.earlier,
      newest: newest.frames,
      replaced: held.replaced + 1,
    };
  }
  const older = at < 0 || newest.earlier === undefined ? [] : ordered.slice(0, at);
  return {
    ...held,
    earlier: older.length === 0 ? newest.earlier : held.earlier,
    newest: newest.frames,
    older,
  };
}

async function readBackToHeld(
  held: HeldRows,
  newest: HistoryPageFrames,
  readPage: (before: string) => Promise<HistoryPageFrames>
): Promise<HistoryPageFrames> {
  const ordered = heldInOrder(held);
  if (rowKeys(ordered).size === 0) return newest;
  let { earlier, frames } = newest;
  const asked = new Set<string>();
  for (let page = 0; page < PAGES_BACK; page += 1) {
    if (placeIn(ordered, rowKeys(frames)) >= 0) return { earlier, frames };
    if (typeof earlier !== "string" || asked.has(earlier)) break;
    asked.add(earlier);
    const older = await readPage(earlier);
    frames = [...rowsBeside(older.frames, rowKeys(frames)), ...frames];
    earlier = older.earlier;
  }
  return placeIn(ordered, rowKeys(frames)) >= 0 ? { earlier, frames } : newest;
}

function withEarlier(held: HeldRows, page: HistoryPageFrames): HeldRows {
  const have = rowKeys([...(held.newest ?? []), ...held.older]);
  return {
    ...held,
    earlier: page.earlier,
    older: [...rowsBeside(page.frames, have), ...held.older],
    prepended: held.prepended + 1,
  };
}

function conversationOf(held: HeldRows): AgentConversation {
  const newest = applyFrames(EMPTY_CONVERSATION, held.newest ?? []);
  return held.older.length === 0 ? newest : mergeHistory(newest, held.older);
}

export function useSubagentTranscript(
  sessionId: string,
  cursor: string,
  entry: string,
  front: boolean
): SubagentTranscriptView {
  const client = useQueryClient();
  const historyKey = useMemo(() => agentHistoryKey(sessionId), [sessionId]);
  const refused = useReadState(historyKey).kind === "refused";
  const [held, setHeld] = useState<HeldRows>(NOTHING_HELD);
  const [read, setRead] = useState<SubagentRead>("loading");
  const [attempt, setAttempt] = useState(0);
  const [readFor, setReadFor] = useState<string | null>(null);
  const [earlierLoad, setEarlierLoad] = useState<"error" | "idle" | "loading">("idle");
  const reading = useRef<AbortController | null>(null);
  const earlierRequest = useRef<AbortController | null>(null);
  const heldNow = useRef(held);
  const hold = useCallback((change: (previous: HeldRows) => HeldRows) => {
    const next = change(heldNow.current);
    heldNow.current = next;
    setHeld(next);
  }, []);

  const wanted = `${attempt}\n${entry}`;
  useEffect(() => {
    if (!front || reading.current !== null || readFor === wanted) return;
    const request = new AbortController();
    const readAttempt = beginReadAttempt(client, historyKey);
    reading.current = request;
    void api
      .getAgentStreamHistory(sessionId, cursor, request.signal)
      .then((answer) => readHistoryPage(answer, sessionId))
      .then((newest) =>
        readBackToHeld(heldNow.current, newest, async (before) =>
          readHistoryPage(
            await api.getAgentStreamHistory(sessionId, before, request.signal),
            sessionId
          )
        )
      )
      .then(
        (newest) => {
          if (request.signal.aborted) return;
          if (!readAttempt.accept()) {
            setRead("failed");
            return;
          }
          hold((previous) => withNewest(previous, newest));
          setRead("read");
        },
        (error: unknown) => {
          if (request.signal.aborted) return;
          if (agentHistoryRefused(error)) readAttempt.refuse(error);
          setRead(isAgentHistoryNoAnswer(error) ? "no-answer" : "failed");
        }
      )
      .finally(() => {
        if (request.signal.aborted) return;
        reading.current = null;
        setReadFor(wanted);
      });
  }, [client, cursor, front, historyKey, hold, readFor, sessionId, wanted]);

  useEffect(
    () => () => {
      reading.current?.abort();
      reading.current = null;
      earlierRequest.current?.abort();
    },
    []
  );

  const loadEarlier = useCallback(
    async (beforePrepend: () => void) => {
      const { earlier, replaced } = heldNow.current;
      if (typeof earlier !== "string" || earlierRequest.current !== null) return;
      const request = new AbortController();
      earlierRequest.current = request;
      const readAttempt = beginReadAttempt(client, historyKey);
      setEarlierLoad("loading");
      try {
        const page = readHistoryPage(
          await api.getAgentStreamHistory(sessionId, earlier, request.signal),
          sessionId
        );
        if (request.signal.aborted) return;
        if (!readAttempt.accept()) {
          setEarlierLoad("error");
          return;
        }
        if (heldNow.current.replaced === replaced && heldNow.current.earlier === earlier) {
          beforePrepend();
          hold((previous) => withEarlier(previous, page));
        }
        setEarlierLoad("idle");
      } catch (error) {
        if (!request.signal.aborted) {
          if (agentHistoryRefused(error)) readAttempt.refuse(error);
          setEarlierLoad("error");
        }
      } finally {
        if (earlierRequest.current === request) earlierRequest.current = null;
      }
    },
    [client, historyKey, hold, sessionId]
  );

  const conversation = useMemo(() => conversationOf(held), [held]);
  const earlier = refused ? undefined : held.earlier;
  const earlierTurns = useMemo<EarlierTurns | undefined>(
    () =>
      typeof earlier === "string"
        ? {
            disabled: earlierLoad === "loading",
            error: earlierLoad === "error",
            held: earlierLoad === "loading",
            kind: "page",
            load: loadEarlier,
            loading: earlierLoad === "loading",
          }
        : undefined,
    [earlier, earlierLoad, loadEarlier]
  );
  const retry = useCallback(() => {
    setRead("loading");
    setAttempt((count) => count + 1);
  }, []);
  return {
    conversation: refused ? EMPTY_CONVERSATION : conversation,
    earlierTurns,
    pages: refused ? 0 : held.prepended,
    read: refused ? "failed" : read,
    refused,
    replaced: held.replaced,
    retry,
    retrying: read === "loading" && attempt > 0,
  };
}
