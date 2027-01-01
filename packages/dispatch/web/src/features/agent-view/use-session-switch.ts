import type { AgentSettingResponse } from "@legion/contracts/dispatch-api-v2";
import { useCallback, useEffect, useRef, useState } from "react";
import type { CreateAgentMessageInput, DisplayTree, Message, MessageRead } from "../../api/types";
import {
  acceptedAttemptFailure,
  rowAnsweredWithError,
  withdrawnText,
} from "../conversation/delivery";
import { storedMessages } from "./stored-messages";

const SWITCH_ANSWER_DEADLINE_MS = 30_000;

export interface SwitchRequest {
  readonly kind: "model" | "thinking";
  readonly value: string;
  readonly settable?: true;
}

export type SwitchAnswer = Message | AgentSettingResponse;

export function switchMessageInput(request: SwitchRequest): CreateAgentMessageInput {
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
    readonly author: Message["author"];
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
  readonly run: (request: SwitchRequest, post: () => Promise<SwitchAnswer | null>) => Promise<void>;
}

const NO_ANSWER = `No answer came from the session within ${SWITCH_ANSWER_DEADLINE_MS / 1000} seconds. The header shows the model and thinking level the session last reported.`;

const ANSWER_LOST =
  "The switch was sent, but Dispatch lost its answer; the session's reply shows in the thread. The header shows the model and thinking level the session last reported.";

const SETTING_ANSWER_LOST =
  "Dispatch lost the answer to the change. The header shows the model and thinking level the session last reported.";

interface StoredAnswer {
  readonly phase: "ended" | "unanswered";
  readonly status: SwitchStatus;
}

function storedAnswer(
  stored: readonly MessageRead[],
  sessionId: string,
  messageId: string
): StoredAnswer | undefined {
  const messages = storedMessages(stored);
  const reply = messages.find(
    (message) =>
      message.in_reply_to === messageId &&
      message.author.kind === "session" &&
      message.author.id === sessionId
  );
  if (reply !== undefined) {
    return {
      phase: "ended",
      status: {
        reply: {
          author: reply.author,
          body: reply.body,
          id: reply.id,
          questionDocument: reply.question_document,
          tree: reply.body_tree,
        },
        words: "The session answered: ",
      },
    };
  }
  const switched = messages.find((message) => message.id === messageId);
  if (switched === undefined) return undefined;
  const deliveries = switched.deliveries ?? [];
  const attempt = deliveries.at(-1);
  if (attempt?.withdrawn_at != null) return { phase: "ended", status: { words: withdrawnText } };
  if (attempt !== undefined) {
    const failure = acceptedAttemptFailure(attempt);
    if (failure !== undefined)
      return {
        phase: rowAnsweredWithError(attempt) ? "ended" : "unanswered",
        status: { words: failure },
      };
  }
  if (deliveries.some((tried) => tried.accepted_as === "user_turn")) return undefined;
  if (attempt?.state !== "failed") return undefined;
  return {
    phase: "ended",
    status: { words: `No answer came from the session: ${attempt.error ?? "the attempt failed"}` },
  };
}

export function useSessionSwitch(
  sessionId: string,
  stored: readonly MessageRead[] | undefined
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
    if (
      answer.phase === active.phase &&
      answer.status.words === active.status.words &&
      answer.status.reply?.id === active.status.reply?.id
    )
      return;
    window.clearTimeout(deadline.current);
    setCurrent((previous) =>
      previous?.id === active.id
        ? { ...previous, phase: answer.phase, status: answer.status }
        : previous
    );
  }, [active, sessionId, stored]);

  const run = useCallback(
    async (request: SwitchRequest, post: () => Promise<SwitchAnswer | null>): Promise<void> => {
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
      let answer: SwitchAnswer | null;
      try {
        answer = await post();
      } catch (error) {
        setCurrent((previous) => (previous?.id === id ? null : previous));
        throw error;
      }
      if (answer === null) {
        setCurrent((previous) =>
          previous?.id === id
            ? {
                ...previous,
                phase: "ended",
                status: { words: request.settable ? SETTING_ANSWER_LOST : ANSWER_LOST },
              }
            : previous
        );
        return;
      }
      if ("outcome" in answer) {
        const refusal =
          answer.outcome === "refused"
            ? { words: `The agent did not change it: ${answer.reason}` }
            : undefined;
        setCurrent((previous) => {
          if (previous?.id !== id) return previous;
          return refusal === undefined ? null : { ...previous, phase: "ended", status: refusal };
        });
        return;
      }
      const attempt = (answer.deliveries ?? []).at(-1);
      if (attempt?.withdrawn_at != null) {
        setCurrent((previous) =>
          previous?.id === id
            ? {
                ...previous,
                messageId: answer.id,
                phase: "ended",
                status: { words: withdrawnText },
              }
            : previous
        );
        return;
      }
      const failure =
        attempt?.accepted_as === "user_turn" ? acceptedAttemptFailure(attempt) : undefined;
      if (attempt?.state === "failed") {
        const words =
          failure ?? `No answer came from the session: ${attempt.error ?? "the attempt failed"}`;
        const phase =
          failure !== undefined && !rowAnsweredWithError(attempt) ? "unanswered" : "ended";
        setCurrent((previous) =>
          previous?.id === id
            ? { ...previous, messageId: answer.id, phase, status: { words } }
            : previous
        );
        return;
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
    },
    [sessionId]
  );

  return {
    pending: active?.phase === "posting" || active?.phase === "waiting",
    run,
    status: active?.status,
  };
}
