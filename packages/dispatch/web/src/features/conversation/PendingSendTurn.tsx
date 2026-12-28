import type { ReactNode } from "react";
import { apiErrorMessage } from "../../api/client";
import { RefusableButton } from "../../components/RefusableButton";
import { ROW_MARKER } from "../../components/row-marker";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { SendStoppedError } from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import {
  KEYED_SEND_LATE_TEXT,
  STOPPED_SEND_WORDS,
  sentAgainNote,
  withEarlierNote,
} from "../writes/write-words";
import type { HeldSend } from "./held-sends";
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
        className={`max-w-[80%] rounded-xl px-3 py-2 text-sm opacity-80 ${surfaceMutedBg} ${textPrimaryOnCanvas}`}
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
  return (
    <div className="flex max-w-[80%] flex-wrap items-center justify-end gap-x-3 gap-y-1">
      {held.status === "refused" ? (
        <>
          <p className={`text-sm ${dangerText}`} data-testid="agent-send-error">
            {held.sentAgain === true
              ? `${STOPPED_SEND_WORDS.unconfirmed} ${sentAgainNote(STOPPED_SEND_WORDS.made)}`
              : held.refusal instanceof SendStoppedError
                ? held.refusal.message
                : withEarlierNote(
                    `Could not send: ${apiErrorMessage(held.refusal, "could not reach the session")}`,
                    held.earlier
                  )}
          </p>
          {held.sentAgain === true ? null : (
            <RefusableButton
              look="secondary-compact"
              onPress={() => sends.retry(held)}
              refusal={null}
            >
              Retry
            </RefusableButton>
          )}
          <RefusableButton
            look="secondary-compact"
            onPress={() => sends.discard(held)}
            refusal={null}
          >
            Discard
          </RefusableButton>
        </>
      ) : held.signingOutElsewhere ? (
        <>
          <p className={`text-xs ${textMutedOnCanvas}`} role="status">
            Waiting for a sign-out in another tab
          </p>
          {held.status === "waiting" ? (
            <RefusableButton
              look="secondary-compact"
              onPress={() => sends.discard(held)}
              refusal={null}
            >
              Discard
            </RefusableButton>
          ) : null}
        </>
      ) : held.status === "waiting" ? (
        <>
          <p className={`text-xs ${textMutedOnCanvas}`} role="status">
            Waiting to send
          </p>
          <RefusableButton
            look="secondary-compact"
            onPress={() => sends.discard(held)}
            refusal={null}
          >
            Discard
          </RefusableButton>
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
