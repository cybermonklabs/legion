import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { api, isAgentHistoryNoAnswer } from "../../api/client";
import {
  type AgentConversation,
  applyFrames,
  EMPTY_CONVERSATION,
  mergeHistory,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";
import { type EarlierTurns, type HistoryPageFrames, readHistoryPage } from "./useAgentStream";

export type SubagentRead = "failed" | "loading" | "no-answer" | "read";

export interface SubagentTranscriptView {
  readonly conversation: AgentConversation;
  readonly earlierTurns: EarlierTurns | undefined;
  readonly pages: number;
  readonly read: SubagentRead;
  readonly replaced: number;
  readonly retry: () => void;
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

function withNewest(held: HeldRows, newest: HistoryPageFrames): HeldRows {
  const shown = rowKeys(newest.frames);
  const before = [...rowKeys(held.newest ?? [])].filter((key) => key.startsWith("m:"));
  if (before.length > 0 && !before.some((key) => shown.has(key))) {
    return {
      ...NOTHING_HELD,
      earlier: newest.earlier,
      newest: newest.frames,
      replaced: held.replaced + 1,
    };
  }
  const older = [...rowsBeside(held.newest ?? [], shown), ...rowsBeside(held.older, shown)];
  return {
    ...held,
    earlier: older.length === 0 ? newest.earlier : held.earlier,
    newest: newest.frames,
    older,
  };
}

function withEarlier(held: HeldRows, page: HistoryPageFrames): HeldRows {
  const have = rowKeys([...(held.newest ?? []), ...held.older]);
  return {
    ...held,
    earlier: page.earlier,
    older: [...held.older, ...rowsBeside(page.frames, have)],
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
  const [held, setHeld] = useState<HeldRows>(NOTHING_HELD);
  const [read, setRead] = useState<SubagentRead>("loading");
  const [attempt, setAttempt] = useState(0);
  const [readFor, setReadFor] = useState<string | null>(null);
  const [earlierLoad, setEarlierLoad] = useState<"error" | "idle" | "loading">("idle");
  const reading = useRef<AbortController | null>(null);
  const earlierRequest = useRef<AbortController | null>(null);
  const heldNow = useRef(held);
  useLayoutEffect(() => {
    heldNow.current = held;
  }, [held]);

  const wanted = `${attempt}\n${entry}`;
  useEffect(() => {
    if (!front || reading.current !== null || readFor === wanted) return;
    const request = new AbortController();
    reading.current = request;
    void api
      .getAgentStreamHistory(sessionId, cursor, request.signal)
      .then((answer) => readHistoryPage(answer, sessionId))
      .then(
        (newest) => {
          if (request.signal.aborted) return;
          setHeld((previous) => withNewest(previous, newest));
          setRead("read");
        },
        (error: unknown) => {
          if (request.signal.aborted) return;
          setRead(isAgentHistoryNoAnswer(error) ? "no-answer" : "failed");
        }
      )
      .finally(() => {
        if (request.signal.aborted) return;
        reading.current = null;
        setReadFor(wanted);
      });
  }, [cursor, front, readFor, sessionId, wanted]);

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
      setEarlierLoad("loading");
      try {
        const page = readHistoryPage(
          await api.getAgentStreamHistory(sessionId, earlier, request.signal),
          sessionId
        );
        if (request.signal.aborted) return;
        if (heldNow.current.replaced === replaced) {
          beforePrepend();
          setHeld((previous) => withEarlier(previous, page));
        }
        setEarlierLoad("idle");
      } catch {
        if (!request.signal.aborted) setEarlierLoad("error");
      } finally {
        if (earlierRequest.current === request) earlierRequest.current = null;
      }
    },
    [sessionId]
  );

  const conversation = useMemo(() => conversationOf(held), [held]);
  const { earlier } = held;
  const earlierTurns = useMemo<EarlierTurns | undefined>(
    () =>
      typeof earlier === "string"
        ? {
            disabled: earlierLoad === "loading",
            error: earlierLoad === "error",
            kind: "page",
            load: loadEarlier,
          }
        : undefined,
    [earlier, earlierLoad, loadEarlier]
  );
  const retry = useCallback(() => {
    setRead("loading");
    setAttempt((count) => count + 1);
  }, []);
  return {
    conversation,
    earlierTurns,
    pages: held.prepended,
    read,
    replaced: held.replaced,
    retry,
  };
}
