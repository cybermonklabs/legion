import { Button, PaletteScope } from "@legion/design/ui";
import type { ComponentProps, ReactNode } from "react";

import {
  apiErrorMessage,
  canReadAgain,
  isAnchorMissing,
  isCapExceeded,
  isDecisionBlockInBody,
} from "../../api/client";
import { OutlineRefusal } from "../../components/OutlineRefusal";
import { QueryError } from "../../components/QueryError";
import { DraftUploadStatus } from "../artifacts/ArtifactUpload";
import { INBOX_NOT_REFRESHED } from "../inbox/inbox-read-back";
import { useInHeldFoot } from "../threads/held-foot-context";
import type { TONES } from "./composer-look";
import type { AnchorRefusal, ComposerAnchor } from "./composer-model";
import { offersDiscard } from "./composer-send-reason";
import { COMPOSER_WORDS, DISCARD_DRAFT_LABEL, KEPT_EDIT_WORDS } from "./composer-words";
import { keptAwayLine } from "./KeptReply";
import {
  doubtedSendNote,
  KeptEditUncheckedError,
  SendMovedError,
  type SentRequest,
} from "./send-request";
import { type AwayDraft, awayKey } from "./unsent-drafts";
import type { ComposerSend } from "./useComposerSend";
import type { DraftHomes } from "./useDraftHomes";

function ComposerRefusalRow({
  children,
  discards,
  onDiscard,
  palette,
}: {
  readonly children: ReactNode;
  readonly discards: boolean;
  readonly onDiscard: () => void;
  readonly palette: keyof typeof TONES;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-3">
      {children}
      {discards ? (
        <PaletteScope name={palette === "page" ? "page" : null}>
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button onClick={onDiscard} variant="link-danger" wrap>
              {DISCARD_DRAFT_LABEL}
            </Button>
          </div>
        </PaletteScope>
      ) : null}
    </div>
  );
}

export function InboxReadBack({
  outgoing: { inboxThreadId, readHeld, sending, unsettled },
  quietTone,
}: {
  readonly outgoing: Pick<ComposerSend, "inboxThreadId" | "readHeld" | "sending" | "unsettled">;
  readonly quietTone: string;
}): ReactNode {
  const inHeldFoot = useInHeldFoot();
  if (inboxThreadId === undefined) return null;
  return (
    <>
      {readHeld && !sending && !inHeldFoot ? (
        <p className={`text-sm ${quietTone}`} role="status">
          Your message is sent.
        </p>
      ) : null}
      {unsettled === undefined ? null : (
        <QueryError message={`${INBOX_NOT_REFRESHED} ${unsettled}.`} />
      )}
    </>
  );
}

function ComposerSendState({
  children,
  keptAway,
  landedElsewhere,
  quietTone,
}: {
  readonly children: ReactNode;
  readonly keptAway: readonly AwayDraft[];
  readonly landedElsewhere: DraftHomes["landedElsewhere"];
  readonly quietTone: string;
}): ReactNode {
  return (
    <>
      {landedElsewhere.map(({ key, text }) => (
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {children}
      {keptAway.map((away) => (
        <p className={`text-sm ${quietTone}`} key={awayKey(away)} role="status">
          {keptAwayLine(away)}
        </p>
      ))}
    </>
  );
}

function keptCheckLine(refusal: Error): string {
  return refusal instanceof KeptEditUncheckedError
    ? `${KEPT_EDIT_WORDS.readFailed} ${apiErrorMessage(refusal.cause, COMPOSER_WORDS.refused.unanswered)}`
    : KEPT_EDIT_WORDS.stopped;
}

function refusalMessage(
  refusal: Error,
  request: SentRequest | undefined,
  anchor: ComposerAnchor | undefined,
  anchorRefusal: AnchorRefusal | undefined
): string {
  const anchorMissing = isAnchorMissing(refusal);
  if (anchorMissing && anchorRefusal !== undefined && anchorRefusal.markId === anchor?.mark_id) {
    return anchorRefusal.text;
  }
  if (request !== undefined && !(refusal instanceof SendMovedError)) {
    const doubted = doubtedSendNote(refusal, request);
    if (doubted !== undefined) return doubted;
  }
  return anchorMissing ||
    refusal instanceof SendMovedError ||
    isCapExceeded(refusal) ||
    isDecisionBlockInBody(refusal)
    ? refusal.message
    : `${COMPOSER_WORDS.refused.before}${apiErrorMessage(refusal, COMPOSER_WORDS.refused.unanswered)}`;
}

function ComposerRefusal({
  message,
  onRetry,
  palette,
  retryLabel,
  retrying = false,
}: {
  readonly message: string;
  readonly onRetry?: () => void;
  readonly palette: keyof typeof TONES;
  readonly retryLabel?: string;
  readonly retrying?: boolean;
}): ReactNode {
  if (palette === "main") {
    return (
      <QueryError message={message} onRetry={onRetry} retryLabel={retryLabel} retrying={retrying} />
    );
  }
  return (
    <OutlineRefusal
      message={message}
      onRetry={onRetry}
      retryLabel={retryLabel}
      retrying={retrying}
    />
  );
}

export function ComposerSendStateSection({
  anchor,
  anchorRefusal,
  canSubmit,
  changedSave,
  children,
  readFailure,
  deletedReply,
  discard,
  elsewhere,
  held,
  homes,
  inline,
  keptEdit,
  keptAway,
  onCheckAgain,
  palette,
  quietTone,
  refusal,
  refusedKind,
  rereadComment,
  send,
  sending,
}: Pick<ComponentProps<typeof ComposerSendState>, "children" | "keptAway" | "quietTone"> & {
  readonly anchor: ComposerAnchor | undefined;
  readonly anchorRefusal: AnchorRefusal | undefined;
  readonly canSubmit: boolean;
  readonly changedSave: number | undefined;
  readonly readFailure: { readonly error: unknown; readonly words: string } | undefined;
  readonly deletedReply: string | undefined;
  readonly discard: () => void;
  readonly elsewhere: string | undefined;
  readonly held: SentRequest | undefined;
  readonly homes: DraftHomes;
  readonly inline: boolean;
  readonly keptEdit: "notHeld" | "unchecked" | undefined;
  readonly onCheckAgain: () => void;
  readonly palette: keyof typeof TONES;
  readonly refusal: Error | undefined;
  readonly refusedKind: boolean;
  readonly rereadComment: () => void;
  readonly sending: boolean;
  readonly send: () => void;
}): ReactNode {
  const retry = canSubmit ? send : undefined;
  const refusalText =
    refusal === undefined || changedSave !== undefined || keptEdit === "unchecked"
      ? undefined
      : refusalMessage(refusal, held, anchor, anchorRefusal);
  const readFailureText =
    readFailure === undefined
      ? undefined
      : `${readFailure.words} ${apiErrorMessage(readFailure.error, COMPOSER_WORDS.refused.unanswered)}`;
  const conflictReadRefusal =
    readFailureText === undefined ? null : (
      <ComposerRefusal
        message={readFailureText}
        onRetry={canReadAgain(readFailure?.error) ? rereadComment : undefined}
        palette={palette}
      />
    );
  const keptCheckRefusal =
    keptEdit === "unchecked" && refusal !== undefined ? (
      <ComposerRefusal
        message={keptCheckLine(refusal)}
        onRetry={onCheckAgain}
        palette={palette}
        retryLabel={KEPT_EDIT_WORDS.checkAgain}
        retrying={sending}
      />
    ) : null;
  return (
    <>
      {homes.uploadOwner === undefined ? null : (
        <DraftUploadStatus
          showRefusal={homes.pastedElsewhere === undefined}
          upload={homes.upload}
        />
      )}
      {homes.pastedElsewhere === undefined ? null : (
        <ComposerRefusal message={homes.pastedElsewhere} palette={palette} />
      )}
      <ComposerSendState
        keptAway={keptAway}
        landedElsewhere={homes.landedElsewhere}
        quietTone={quietTone}
      >
        {children}
      </ComposerSendState>
      {conflictReadRefusal}
      {keptCheckRefusal}
      {refusalText === undefined ? null : (
        <ComposerRefusalRow
          discards={offersDiscard(refusedKind, elsewhere, deletedReply, refusal, inline)}
          onDiscard={discard}
          palette={palette}
        >
          <ComposerRefusal
            message={refusalText}
            onRetry={retry}
            palette={palette}
            retrying={sending}
          />
        </ComposerRefusalRow>
      )}
    </>
  );
}
