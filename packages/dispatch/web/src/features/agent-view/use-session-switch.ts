import { useCallback, useEffect, useRef, useState } from "react";

import type {
  AgentCommentRow,
  CommentWithTrees,
  DirectPostInput,
  DisplayTree,
} from "../../api/types";
import { answeredId, rowPosts } from "../agents/exchange-delivery";
import { rowAnsweredWithError } from "../conversation/delivery";

const SWITCH_ANSWER_DEADLINE_MS = 30_000;

export interface SwitchRequest {
  readonly kind: "model" | "thinking";
  readonly value: string;
}

export function switchMessageInput(request: SwitchRequest): DirectPostInput {
  return {
    body: request.kind === "model" ? `/model ${request.value}` : `/effort ${request.value}`,
    connected_only: true,
    delivery: "steer",
  };
}

type SwitchPhase = "posting" | "waiting" | "unanswered" | "ended";

export interface SwitchStatus {
  readonly words: string;
  readonly reply?: {
    readonly body: string;
    readonly id: string;
    readonly questionDocument: string | null | undefined;
    readonly tree: DisplayTree | undefined;
  };
}

interface SwitchState {
  readonly id: number;
  readonly sessionId: string;
  readonly messageId?: string;
  readonly phase: SwitchPhase;
  readonly status: SwitchStatus;
}

export interface SessionSwitch {
  readonly pending: boolean;
  readonly status: SwitchStatus | undefined;
  readonly run: (
    request: SwitchRequest,
    post: () => Promise<CommentWithTrees | null>
  ) => Promise<CommentWithTrees | null>;
}

const NO_ANSWER = `No answer came from the session within ${SWITCH_ANSWER_DEADLINE_MS / 1000} seconds. The header shows the model and thinking level the session last reported.`;

const ANSWER_LOST =
  "The switch was sent, but Dispatch lost its answer; the session's reply shows in the thread. The header shows the model and thinking level the session last reported.";

function storedAnswer(
  stored: readonly AgentCommentRow[],
  sessionId: string,
  messageId: string
): SwitchStatus | undefined {
  const messages = stored.flatMap(rowPosts);
  const reply = messages.find(
    (message) =>
      answeredId(message) === messageId &&
      message.author.kind === "session" &&
      message.author.id === sessionId
  );
  if (reply !== undefined) {
    return {
      reply: {
        body: reply.body,
        id: reply.id,
        questionDocument: reply.question_document,
        tree: reply.body_tree,
      },
      words: "The session answered: ",
    };
  }
  const switched = messages.find((message) => message.id === messageId);
  if (switched === undefined) return undefined;
  const deliveries = switched.deliveries ?? [];
  if (deliveries.some((attempt) => attempt.accepted_as === "user_turn")) return undefined;
  const attempt = deliveries.at(-1);
  if (attempt?.state !== "failed") return undefined;
  const reason = attempt.error ?? "the attempt failed";
  return {
    words: rowAnsweredWithError(attempt)
      ? `The session answered: ${reason}`
      : `No answer came from the session: ${reason}`,
  };
}

export function useSessionSwitch(
  sessionId: string,
  stored: readonly AgentCommentRow[] | undefined
): SessionSwitch {
  const [current, setCurrent] = useState<SwitchState | null>(null);
  const latest = useRef(0);
  const deadline = useRef<number | undefined>(undefined);
  const active = current?.sessionId === sessionId ? current : null;

  useEffect(() => () => window.clearTimeout(deadline.current), []);

  useEffect(() => {
    if (active?.messageId === undefined) return;
    if (active.phase !== "waiting" && active.phase !== "unanswered") return;
    const answer = storedAnswer(stored ?? [], sessionId, active.messageId);
    if (answer === undefined) return;
    window.clearTimeout(deadline.current);
    setCurrent((previous) =>
      previous?.id === active.id ? { ...previous, phase: "ended", status: answer } : previous
    );
  }, [active, sessionId, stored]);

  const run = useCallback(
    async (
      request: SwitchRequest,
      post: () => Promise<CommentWithTrees | null>
    ): Promise<CommentWithTrees | null> => {
      latest.current += 1;
      const id = latest.current;
      window.clearTimeout(deadline.current);
      setCurrent({
        id,
        phase: "posting",
        sessionId,
        status: {
          words:
            request.kind === "model"
              ? `Switching model to ${request.value}…`
              : `Switching thinking level to ${request.value}…`,
        },
      });
      let answer: CommentWithTrees | null;
      try {
        answer = await post();
      } catch (error) {
        setCurrent((previous) => (previous?.id === id ? null : previous));
        throw error;
      }
      if (answer === null) {
        setCurrent((previous) =>
          previous?.id === id
            ? { ...previous, phase: "ended", status: { words: ANSWER_LOST } }
            : previous
        );
        return answer;
      }
      const attempt = (answer.deliveries ?? []).at(-1);
      if (attempt?.state === "failed") {
        const reason = attempt.error ?? "the attempt failed";
        setCurrent((previous) =>
          previous?.id === id
            ? {
                ...previous,
                messageId: answer.id,
                phase: "ended",
                status: { words: `No answer came from the session: ${reason}` },
              }
            : previous
        );
        return answer;
      }
      setCurrent((previous) =>
        previous?.id === id ? { ...previous, messageId: answer.id, phase: "waiting" } : previous
      );
      deadline.current = window.setTimeout(() => {
        setCurrent((previous) =>
          previous?.id === id && previous.phase === "waiting"
            ? { ...previous, phase: "unanswered", status: { words: NO_ANSWER } }
            : previous
        );
      }, SWITCH_ANSWER_DEADLINE_MS);
      return answer;
    },
    [sessionId]
  );

  return {
    pending: active?.phase === "posting" || active?.phase === "waiting",
    run,
    status: active?.status,
  };
}
