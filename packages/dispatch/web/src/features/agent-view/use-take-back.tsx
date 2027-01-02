import type { AgentRewindResponse } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { type ReactNode, useCallback, useRef, useState } from "react";

import { ApiError, agentRewindRequest, apiErrorMessage } from "../../api/client";
import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../shell/AppDialog";
import { endedWithoutVerdict, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/useWrites";
import type { AgentConversation } from "./conversation";

const NO_ANSWER = "The session did not answer. The message may still be taken back.";

/** What the take back dialog shows: the answer after a take back, or the question before it. */
export type TakeBackDialogState =
  | { readonly kind: "taken"; readonly note: string; readonly close: () => void }
  | {
      readonly kind: "ask";
      readonly also: string;
      readonly pending: boolean;
      readonly problem: string | undefined;
      readonly cancel: () => void;
      readonly confirm: () => void;
    };

function refusalWords(error: Error): string {
  if (error instanceof ApiError && error.code === "AGENT_NO_ANSWER") {
    return error.stopNoAnswerCause === "no_responder"
      ? "The request reached no session. Nothing was taken back."
      : NO_ANSWER;
  }
  return endedWithoutVerdict(error)
    ? stoppedWriteNote("the request to take this message back", "made", {
        anew: "Pressing Take back again asks the session again.",
        stopped: error,
      })
    : apiErrorMessage(error, "Could not take the message back.");
}

const newest = (applied: AgentConversation["applied"]) => Math.max(...Object.values(applied));

export function useTakeBack(
  sessionId: string,
  { applied, messages }: Pick<AgentConversation, "applied" | "messages">,
  rowsSince: number | undefined,
  say: (text: string) => void
): { readonly ask: (cursor: string) => void; readonly dialog: TakeBackDialogState | null } {
  const [question, setQuestion] = useState<{ cursor: string; seq?: number } | null>(null);
  const shown = useRef(applied);
  shown.current = applied;
  const [unmarked, setUnmarked] = useState<string | null>(null);
  const writes = useWrites();
  const target = `take-back:${sessionId}`;
  const { data, error, isPending, mutate, reset } = useKeyedWrite<
    AgentRewindResponse,
    { cursor: string; seq: number }
  >({
    inline: true,
    label: () => "Take a message back",
    made: "made",
    request: (input) => agentRewindRequest(sessionId, input),
    target: () => target,
  });
  const ask = useCallback(
    (cursor: string) => {
      reset();
      setQuestion({ cursor, seq: newest(shown.current) });
    },
    [reset]
  );
  if (unmarked !== null) {
    return { ask, dialog: { close: () => setUnmarked(null), kind: "taken", note: unmarked } };
  }
  if (question === null) return { ask, dialog: null };
  const { cursor, seq } = question;
  const place = messages.findIndex(({ takeBackCursor }) => takeBackCursor === cursor);
  const message = messages[place];
  if (message === undefined) return { ask, dialog: null };
  const later = messages.slice(place + 1).filter(({ author }) => author?.kind === "user").length;
  const complete = rowsSince !== undefined && rowsSince <= message.at;
  const also = !complete
    ? ", also later messages that this page may not have loaded"
    : later === 0
      ? ""
      : later === 1
        ? ", also 1 later message from a person"
        : `, also ${later} later messages from people`;
  const problem =
    error !== null ? refusalWords(error) : data === null ? NO_ANSWER : (data?.reason ?? undefined);
  return {
    ask,
    dialog: {
      also,
      cancel: () => {
        for (const { id } of writes.picked({ target })) writes.withdraw(id);
        setQuestion(null);
      },
      confirm: () => {
        const input = { cursor, seq: seq ?? newest(applied) };
        mutate(input, {
          onSuccess: (answer) => {
            if (answer?.outcome === "refused") setQuestion((open) => open && { cursor });
            if (answer?.outcome !== "taken_back") return;
            setQuestion(null);
            setUnmarked(answer.reason ?? null);
            if (answer.reason === undefined) say("The message was taken back.");
          },
        });
      },
      kind: "ask",
      pending: isPending,
      problem: isPending ? undefined : problem,
    },
  };
}

/** The take back dialog that the page draws from the state of useTakeBack. */
export function TakeBackDialog({ dialog }: { dialog: TakeBackDialogState }): ReactNode {
  const firstRef = useRef<HTMLButtonElement>(null);
  if (dialog.kind === "taken") {
    return (
      <AppDialog
        backdrop={50}
        className="space-y-3"
        label="The message was taken back"
        onClose={dialog.close}
        placement="top"
        width="lg"
      >
        <p className={`text-sm ${textPrimaryOnSurface}`}>
          The message was taken back. {dialog.note}
        </p>
        <div className="flex justify-end">
          <Button onClick={dialog.close}>Close</Button>
        </div>
      </AppDialog>
    );
  }
  const title = "Take this message back?";
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={firstRef}
      label={title}
      onClose={dialog.cancel}
      placement="top"
      width="lg"
    >
      <AppDialogTitle>{title}</AppDialogTitle>
      <p className={`text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}>
        {`This message and everything after it leave the conversation${dialog.also}. The turn stops. What the agent has changed or sent stays.`}
      </p>
      {dialog.problem === undefined ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {dialog.problem}
        </p>
      )}
      <AppDialogActions>
        <Button onClick={dialog.cancel}>Cancel</Button>
        <Button
          onClick={(event) => {
            armHeldClick(event);
            dialog.confirm();
          }}
          pending={dialog.pending}
          ref={firstRef}
          variant="primary"
        >
          {dialog.pending ? "Taking back…" : "Take back"}
        </Button>
      </AppDialogActions>
    </AppDialog>
  );
}
