import type { AgentRewindResponse } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { type ReactNode, useCallback, useRef, useState } from "react";

import { ApiError, agentRewindRequest, api, apiErrorMessage } from "../../api/client";
import { textPrimaryOnSurface } from "../../theme/classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { AppDialog } from "../shell/AppDialog";
import { endedWithoutVerdict, stoppedWriteNote, WriteDiscardedError } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import type { AgentConversation } from "./conversation";

const NO_ANSWER = "The session did not answer. The message may still be taken back.";

function refusalWords(error: Error): string {
  if (error instanceof ApiError && error.code === "AGENT_NO_ANSWER") {
    return error.stopNoAnswerCause === "no_responder"
      ? "The request reached no session. Nothing was taken back."
      : NO_ANSWER;
  }
  return endedWithoutVerdict(error)
    ? stoppedWriteNote("the request to take this message back", "made", {
        anew: "Pressing Take back again asks the session again.",
      })
    : apiErrorMessage(error, "Could not take the message back.");
}

const newest = (applied: AgentConversation["applied"]) => Math.max(...Object.values(applied));

export function useTakeBack(
  sessionId: string,
  { applied, messages }: Pick<AgentConversation, "applied" | "messages">,
  say: (text: string) => void
): { readonly ask: (cursor: string) => void; readonly dialog: ReactNode } {
  const [question, setQuestion] = useState<{ cursor: string; seq?: number } | null>(null);
  const shown = useRef(applied);
  shown.current = applied;
  const [unmarked, setUnmarked] = useState<string | null>(null);
  const wanted = useRef<object | null>(null);
  const { data, error, isPending, mutate, reset } = useKeyedWrite<
    AgentRewindResponse,
    { cursor: string; seq: number }
  >({
    inline: true,
    label: () => "Take a message back",
    made: "made",
    request: (input) => agentRewindRequest(sessionId, input),
    target: () => `take-back:${sessionId}`,
    write: (input, bounds) =>
      wanted.current === input
        ? api.send(agentRewindRequest(sessionId, input), bounds)
        : Promise.reject(new WriteDiscardedError()),
  });
  const ask = useCallback(
    (cursor: string) => {
      reset();
      setQuestion({ cursor, seq: newest(shown.current) });
    },
    [reset]
  );
  if (unmarked !== null) {
    const close = () => setUnmarked(null);
    return {
      ask,
      dialog: (
        <AppDialog
          backdrop={50}
          className="space-y-3"
          label="The message was taken back"
          onClose={close}
          placement="top"
          width="lg"
        >
          <p className={`text-sm ${textPrimaryOnSurface}`}>
            The message was taken back. {unmarked}
          </p>
          <div className="flex justify-end">
            <Button onClick={close}>Close</Button>
          </div>
        </AppDialog>
      ),
    };
  }
  if (question === null) return { ask, dialog: null };
  const { cursor, seq } = question;
  const place = messages.findIndex(({ takeBackCursor }) => takeBackCursor === cursor);
  if (place === -1) return { ask, dialog: null };
  const later = messages.slice(place + 1).filter(({ author }) => author?.kind === "user").length;
  const also =
    later === 0
      ? ""
      : later === 1
        ? ", also 1 later message from a person"
        : `, also ${later} later messages from people`;
  const problem =
    error !== null ? refusalWords(error) : data === null ? NO_ANSWER : (data?.reason ?? undefined);
  return {
    ask,
    dialog: (
      <ConfirmDialog
        body={`This message and everything after it leave the conversation${also}. The turn stops. What the agent has changed or sent stays.`}
        busyLabel={isPending ? "Taking back…" : undefined}
        confirmLabel="Take back"
        onCancel={() => {
          wanted.current = null;
          setQuestion(null);
        }}
        onConfirm={() => {
          const input = { cursor, seq: seq ?? newest(applied) };
          wanted.current = input;
          mutate(input, {
            onSuccess: (answer) => {
              if (answer?.outcome === "refused") setQuestion((open) => open && { cursor });
              if (answer?.outcome !== "taken_back") return;
              setQuestion(null);
              setUnmarked(answer.reason ?? null);
              if (answer.reason === undefined) say("The message was taken back.");
            },
          });
        }}
        problem={isPending ? undefined : problem}
        title="Take this message back?"
      />
    ),
  };
}
