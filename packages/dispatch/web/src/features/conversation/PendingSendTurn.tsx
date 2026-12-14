import type { ReactNode } from "react";

import { useBrowserOnline } from "../../api/browser-online";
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
import { SendStoppedError } from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import { KEYED_SEND_LATE_TEXT } from "../writes/write-words";
import { COMPOSER_OFFLINE, PENDING_SEND_WORDS } from "./composer-words";
import type { HeldSend } from "./held-sends";
import type { SessionSends } from "./useSessionSends";

function pendingSendText(held: Exclude<HeldSend, { status: "refused" }>, online: boolean): string {
  if (!online) return COMPOSER_OFFLINE.message;
  if (held.signingOutElsewhere) return PENDING_SEND_WORDS.signOut;
  return held.status === "late" ? KEYED_SEND_LATE_TEXT : PENDING_SEND_WORDS[held.status];
}

/**
 * A held send in the session's Agents row. The live transcript shares the heading and controls
 * but keeps its own message text mounted when the send settles. Both act on one write.
 * The row marker gives the controls their focus hand-offs without introducing a nested list.
 */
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
        <MarkdownBody markdown={held.draft.draft.body} surface="agent-held-send" wholeText />
      </div>
      <PendingSendStatus held={held} sends={sends} />
    </div>
  );
}

/** The heading above the held Send's text, shared by the Agents row and the live transcript. */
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
  const { online } = useBrowserOnline();
  return (
    <div className="flex max-w-[80%] flex-wrap items-center justify-end gap-x-3 gap-y-1">
      {held.status === "refused" ? (
        <>
          <p className={`text-sm ${dangerText}`} data-testid="agent-send-error">
            {held.refusal instanceof SendStoppedError
              ? held.refusal.message
              : `Could not send: ${apiErrorMessage(held.refusal, "could not reach the session")}`}
          </p>
          <RefusableButton
            look="secondary-compact"
            onPress={() => sends.retry(held)}
            refusal={null}
          >
            Retry
          </RefusableButton>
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
          <p
            className={`text-xs ${textMutedOnCanvas}`}
            data-sr="sr-inbox-pending-send"
            role="status"
          >
            {pendingSendText(held, online)}
          </p>
          {held.status === "waiting" ? (
            <RefusableButton
              look="secondary-compact"
              onPress={() => sends.discard(held)}
              refusal={null}
            >
              Discard
            </RefusableButton>
          ) : held.status === "late" && !held.signingOutElsewhere ? (
            <StopTrying onStop={() => sends.stop(held)} stopping={held.stopping} />
          ) : null}
        </>
      )}
    </div>
  );
}
