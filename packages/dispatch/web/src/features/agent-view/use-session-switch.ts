import { useCallback, useEffect, useRef, useState } from "react";

import type { CreateAgentMessageInput, DisplayTree, Message, MessageRead } from "../../api/types";
import { latestAttemptTo } from "../agents/attempts";
import {
  attemptOutcome,
  deliveryOutcome,
  nativeWriteNotice,
  nativeWrittenText,
  notYetKnownText,
  takenText,
} from "../conversation/attempt-outcome";
import { storedMessages } from "./stored-messages";

const SWITCH_ANSWER_DEADLINE_MS = 30_000;

export interface SwitchRequest {
  readonly kind: "model" | "thinking";
  readonly value: string;
}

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
    post: () => Promise<Message | null>
  ) => Promise<Message | null>;
}

const NO_ANSWER = `No answer came from the session within ${SWITCH_ANSWER_DEADLINE_MS / 1000} seconds. The header shows the model and thinking level the session last reported.`;

const ANSWER_LOST =
  "The switch was sent, but Dispatch lost its answer; the session's reply shows in the thread. The header shows the model and thinking level the session last reported.";

function storedAnswer(
  stored: readonly MessageRead[],
  sessionId: string,
  messageId: string
): SwitchStatus | undefined {
  const messages = storedMessages(stored);
  const reply = messages.find(
    (message) =>
      message.in_reply_to === messageId &&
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
  const latest = latestAttemptTo(switched, sessionId);
  const attempt = latest === undefined ? undefined : deliveryOutcome(latest);
  const outcome = attemptOutcome(attempt);
  switch (outcome) {
    case "written":
      return { words: nativeWrittenText };
    case "unconfirmed":
      return { words: `No answer came from the session. ${nativeWriteNotice(outcome)}` };
    case "withdrawn":
      return { words: "A stop withdrew this message before it ran." };
    case "not-yet-known":
      return { words: notYetKnownText };
    case "taken":
      return { words: takenText(attempt?.taken) };
    case "refused": {
      const reason = attempt?.error ?? "the attempt failed";
      return {
        words: attempt?.answeredWithError
          ? `The session answered: ${reason}`
          : `No answer came from the session: ${reason}`,
      };
    }
    default:
      return undefined;
  }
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
    if (active.phase === "posting") return;
    const answer = storedAnswer(stored ?? [], sessionId, active.messageId);
    if (
      answer === undefined ||
      (answer.words === active.status.words &&
        answer.reply?.id === active.status.reply?.id &&
        answer.reply?.body === active.status.reply?.body &&
        answer.reply?.questionDocument === active.status.reply?.questionDocument &&
        answer.reply?.tree === active.status.reply?.tree)
    )
      return;
    window.clearTimeout(deadline.current);
    setCurrent((previous) =>
      previous?.id === active.id ? { ...previous, phase: "ended", status: answer } : previous
    );
  }, [active, sessionId, stored]);

  const run = useCallback(
    async (
      request: SwitchRequest,
      post: () => Promise<Message | null>
    ): Promise<Message | null> => {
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
      let answer: Message | null;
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
      const immediate = storedAnswer([{ message: answer, replies: [] }], sessionId, answer.id);
      if (immediate !== undefined) {
        setCurrent((previous) =>
          previous?.id === id
            ? {
                ...previous,
                messageId: answer.id,
                phase: "ended",
                status: immediate,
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
