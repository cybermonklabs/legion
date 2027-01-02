import { Button } from "@legion/design/ui";
import { type ReactNode, useState } from "react";
import { apiErrorMessage } from "../../api/client";
import { armHeldClick } from "../../components/held-press";
import { ROW_MARKER } from "../../components/row-marker";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  pressClearance,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { retryCanHelp } from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import { EARLIER_TRY_KEPT_TEXT, KEYED_SEND_LATE_TEXT } from "../writes/write-words";
import type { HeldSend } from "./held-sends";
import { doubtedSendNote, SendMovedError } from "./send-request";
import type { SessionSends } from "./useSessionSends";

export function PendingSendTurn({
  held,
  sends,
}: {
  held: HeldSend;
  sends: Pick<SessionSends, "discard" | "retry" | "stop">;
}): ReactNode {
  return (
    <div
      className="mt-4 flex flex-col items-end gap-1"
      data-message-id={`pending:${held.id}`}
      data-testid="agent-send-held"
      {...ROW_MARKER}
    >
      <div
        className={`max-w-[80%] rounded-lg px-3 py-2 text-sm opacity-80 ${surfaceMutedBg} ${textPrimaryOnCanvas}`}
      >
        <PendingSendLabel />
        <MarkdownBody
          markdown={held.draft.draft.body}
          surface="agent-held-send"
          taskComments={WHOLE_TEXT}
          wholeText
        />
      </div>
      <PendingSendStatus held={held} sends={sends} />
    </div>
  );
}

export function PendingSendLabel(): ReactNode {
  return <p className={`text-xs font-medium ${textMutedOnSurfaceMuted}`}>Your message</p>;
}

export function PendingSendStatus({
  held,
  sends,
}: {
  held: HeldSend;
  sends: Pick<SessionSends, "discard" | "retry" | "stop">;
}): ReactNode {
  const [kept, setKept] = useState<{ readonly id: number; readonly refusal: unknown }>();
  return (
    <div
      className={`flex max-w-[80%] flex-wrap items-center justify-end gap-x-3 gap-y-1 ${pressClearance}`}
    >
      {held.status === "refused" ? (
        <>
          <p className={`text-sm ${dangerText}`} data-testid="agent-send-error">
            {kept?.id === held.id && kept.refusal === held.refusal
              ? EARLIER_TRY_KEPT_TEXT
              : held.refusal instanceof SendMovedError
                ? held.refusal.message
                : (doubtedSendNote(held.refusal, held.request) ??
                  `Could not send: ${apiErrorMessage(held.refusal, "could not reach the session")}`)}
          </p>
          {retryCanHelp(held.refusal) ? (
            <Button
              onClick={(event) => {
                armHeldClick(event);
                setKept(sends.retry(held) ? undefined : { id: held.id, refusal: held.refusal });
              }}
              variant="secondary-compact"
            >
              Retry
            </Button>
          ) : null}
          <Button
            onClick={(event) => {
              armHeldClick(event);
              sends.discard(held);
            }}
            variant="secondary-compact"
          >
            Discard
          </Button>
        </>
      ) : held.signingOutElsewhere ? (
        <>
          <p className={`text-xs ${textMutedOnCanvas}`} role="status">
            Waiting for a sign-out in another tab
          </p>
          {held.status === "waiting" ? (
            <Button
              onClick={(event) => {
                armHeldClick(event);
                sends.discard(held);
              }}
              variant="secondary-compact"
            >
              Discard
            </Button>
          ) : null}
        </>
      ) : held.status === "waiting" ? (
        <>
          <p className={`text-xs ${textMutedOnCanvas}`} role="status">
            Waiting to send
          </p>
          <Button
            onClick={(event) => {
              armHeldClick(event);
              sends.discard(held);
            }}
            variant="secondary-compact"
          >
            Discard
          </Button>
        </>
      ) : (
        <>
          <p className={`text-xs ${textMutedOnCanvas}`} role="status">
            {held.status === "late" ? KEYED_SEND_LATE_TEXT : "Sending…"}
          </p>
          {held.status === "late" ? (
            <StopTrying onStop={() => sends.stop(held)} stopping={held.stopping} />
          ) : null}
        </>
      )}
    </div>
  );
}
