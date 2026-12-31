import type { AgentRewindResponse } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { type ReactNode, useCallback, useState } from "react";

import { ApiError, agentRewindRequest, apiErrorMessage } from "../../api/client";
import { textPrimaryOnSurface } from "../../theme/classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { AppDialog } from "../shell/AppDialog";
import { endedWithoutVerdict, stoppedWriteNote } from "../writes/keyed-write";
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

export function useTakeBack(
  sessionId: string,
  { applied, messages }: Pick<AgentConversation, "applied" | "messages">
): { readonly ask: (cursor: string) => void; readonly dialog: ReactNode } {
  const [cursor, setCursor] = useState<string | null>(null);
  const [unmarked, setUnmarked] = useState<string | null>(null);
  const { data, error, isPending, mutate, reset } = useKeyedWrite<
    AgentRewindResponse,
    { cursor: string; seq: number }
  >({
    inline: true,
    label: () => "Take a message back",
    made: "made",
    request: (input) => agentRewindRequest(sessionId, input),
    target: () => `take-back:${sessionId}`,
  });
  const ask = useCallback(
    (picked: string) => {
      reset();
      setCursor(picked);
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
  const place = messages.findIndex(({ takeBackCursor }) => takeBackCursor === cursor);
  if (cursor === null || place === -1) return { ask, dialog: null };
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
        onCancel={() => setCursor(null)}
        onConfirm={() =>
          mutate(
            { cursor, seq: Math.max(...Object.values(applied)) },
            {
              onSuccess: (answer) => {
                if (answer?.outcome !== "taken_back") return;
                setCursor(null);
                setUnmarked(answer.reason ?? null);
              },
            }
          )
        }
        problem={isPending ? undefined : problem}
        title="Take this message back?"
      />
    ),
  };
}
