import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { api, isAgentHistoryNoAnswer } from "../../api/client";
import {
  type AgentConversation,
  applyFrames,
  EMPTY_CONVERSATION,
  mergeHistory,
} from "./conversation";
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

interface HeldPages {
  readonly pages: readonly HistoryPageFrames[];
  readonly prepended: number;
  readonly replaced: number;
}

const NO_PAGES: HeldPages = { pages: [], prepended: 0, replaced: 0 };

function messageIds(frames: readonly unknown[]): ReadonlySet<string> {
  return new Set(applyFrames(EMPTY_CONVERSATION, frames).messages.map(({ id }) => id));
}

function withNewest(held: HeldPages, newest: HistoryPageFrames): HeldPages {
  const [before, ...older] = held.pages;
  if (before === undefined) return { ...held, pages: [newest] };
  const shown = messageIds(newest.frames);
  const kept = [...messageIds(before.frames)];
  if (kept.every((id) => shown.has(id))) return { ...held, pages: [newest, ...older] };
  if (kept.some((id) => shown.has(id))) return { ...held, pages: [newest, before, ...older] };
  return { pages: [newest], prepended: held.prepended, replaced: held.replaced + 1 };
}

function conversationOf(pages: readonly HistoryPageFrames[]): AgentConversation {
  const [newest, ...older] = pages;
  let conversation = applyFrames(EMPTY_CONVERSATION, newest?.frames ?? []);
  for (const page of older) conversation = mergeHistory(conversation, page.frames);
  return conversation;
}

export function useSubagentTranscript(
  sessionId: string,
  cursor: string,
  entry: string
): SubagentTranscriptView {
  const [held, setHeld] = useState<HeldPages>(NO_PAGES);
  const [read, setRead] = useState<SubagentRead>("loading");
  const [attempt, setAttempt] = useState(0);
  const [earlierLoad, setEarlierLoad] = useState<"error" | "idle" | "loading">("idle");
  const earlierRequest = useRef<AbortController | null>(null);
  const heldNow = useRef(held);
  useLayoutEffect(() => {
    heldNow.current = held;
  }, [held]);

  useEffect(() => {
    const request = new AbortController();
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
      );
    return () => request.abort();
  }, [attempt, cursor, entry, sessionId]);

  useEffect(() => () => earlierRequest.current?.abort(), []);

  const before = held.pages.at(-1)?.earlier;
  const loadEarlier = useCallback(
    async (beforePrepend: () => void) => {
      const { pages, replaced } = heldNow.current;
      const oldest = pages.at(-1);
      if (typeof oldest?.earlier !== "string" || earlierRequest.current !== null) return;
      const request = new AbortController();
      earlierRequest.current = request;
      setEarlierLoad("loading");
      try {
        const page = readHistoryPage(
          await api.getAgentStreamHistory(sessionId, oldest.earlier, request.signal),
          sessionId
        );
        if (request.signal.aborted) return;
        if (heldNow.current.replaced === replaced && heldNow.current.pages.at(-1) === oldest) {
          beforePrepend();
          setHeld((previous) => ({
            ...previous,
            pages: [...previous.pages, page],
            prepended: previous.prepended + 1,
          }));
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

  const conversation = useMemo(() => conversationOf(held.pages), [held.pages]);
  const earlierTurns = useMemo<EarlierTurns | undefined>(
    () =>
      typeof before === "string"
        ? {
            disabled: earlierLoad === "loading",
            error: earlierLoad === "error",
            kind: "page",
            load: loadEarlier,
          }
        : undefined,
    [before, earlierLoad, loadEarlier]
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
