import { heldPress } from "@legion/design/components/held-press";
import { dangerText, textMutedOnSurfaceMuted } from "@legion/design/theme/shell-classes";
import type { MouseEvent, ReactNode } from "react";
import type { Actor } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { DraftUploadStatus } from "../artifacts/ArtifactUpload";
import { INBOX_NOT_REFRESHED } from "../inbox/inbox-read-back";
import { awayKey } from "./ComposerKeptDrafts";
import type { ReplyTarget } from "./composer-model";
import { DraftOffer } from "./KeptDraftOffers";
import { KeptReply, type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { SentDraft } from "./send-request";
import type { AwayDraft } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

export type ComposerRefusalMessage =
  | {
      readonly message: string;
      readonly retry?: {
        readonly label?: string;
        readonly onRetry: () => void;
        readonly retrying: boolean;
      };
    }
  | null;

export type ParkedReplyNotice =
  | { readonly kind: "kept"; readonly actor: Actor }
  | {
      readonly kind: "gone";
      readonly actor: Actor;
      readonly parentKind: ReplyTarget["parentKind"];
      readonly deleted: boolean;
      readonly draft: Pick<SentDraft, "body" | "replacement">;
      readonly onDiscard: () => void;
    };

export type ComposerUploadStatusData =
  | null
  | {
      readonly kind: "draft";
      readonly upload: DraftHomes["upload"];
      readonly showRefusal: boolean;
    }
  | {
      readonly kind: "outline";
      readonly pending: boolean;
      readonly madeUnanswered: boolean;
      readonly uploading: string;
      readonly uploadedUnanswered: string;
      readonly refusal: ComposerRefusalMessage;
    };

interface SendStateProps {
  /** A failed read's Retry reads the comment again, never saves it. */
  readonly conflictReadRefusal: ComposerRefusalMessage;
  readonly discardLabel: string | undefined;
  readonly footId: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  /** Check again replaces a kept edit's send refusal and its Discard. */
  readonly keptCheckRefusal: ComposerRefusalMessage;
  readonly keptReplyWords: KeptReplyWords | undefined;
  readonly keptWithLine: readonly AwayDraft[];
  readonly landedElsewhere: DraftHomes["landedElsewhere"];
  readonly notice: ParkedReplyNotice | undefined;
  readonly onDiscard: () => void;
  readonly outline?: {
    readonly kept?: { readonly issue: string; readonly statement: string };
  };
  readonly outlineReason: string | undefined;
  readonly pastedElsewhereRefusal: ComposerRefusalMessage;
  readonly quietTone: string;
  /** The sent notice and the refresh failure are independent facts, in that order. */
  readonly readBack: {
    readonly sent: boolean;
    readonly refreshFailure: string | undefined;
  };
  readonly sendRefusal: ComposerRefusalMessage;
  readonly uploadStatus: ComposerUploadStatusData;
}

/** An outline refusal keeps the field's focus and the held Retry's Tab stop. */
function OutlineRefusal({
  keepFocusOnPress,
  message,
  retry,
}: {
  readonly keepFocusOnPress: SendStateProps["keepFocusOnPress"];
  readonly message: string;
  readonly retry: NonNullable<ComposerRefusalMessage>["retry"];
}): ReactNode {
  return (
    <div
      className={`flex flex-wrap items-center gap-3 text-sm ${pageFailedText}`}
      onMouseDown={keepFocusOnPress}
      role="alert"
    >
      <p>{message}</p>
      {retry === undefined ? null : (
        <button
          className={`font-medium underline refused:cursor-not-allowed refused:opacity-50 ${pageComposerControl}`}
          {...heldPress(retry.retrying, retry.onRetry)}
          type="button"
        >
          {retry.label}
        </button>
      )}
    </div>
  );
}

function ComposerRefusal({
  keepFocusOnPress,
  outlined,
  refusal,
}: {
  readonly keepFocusOnPress: SendStateProps["keepFocusOnPress"];
  readonly outlined: boolean;
  readonly refusal: ComposerRefusalMessage;
}): ReactNode {
  if (refusal === null) return null;
  return outlined ? (
    <OutlineRefusal
      keepFocusOnPress={keepFocusOnPress}
      message={refusal.message}
      retry={refusal.retry}
    />
  ) : (
    <QueryError
      message={refusal.message}
      onRetry={refusal.retry?.onRetry}
      retryLabel={refusal.retry?.label}
      retrying={refusal.retry?.retrying}
    />
  );
}

/** The issue page supplies the words for an upload into the draft. */
export function ComposerOutlineUploadStatus({
  keepFocusOnPress,
  madeUnanswered,
  pending,
  quietTone,
  refusal,
  uploadedUnanswered,
  uploading,
}: {
  readonly keepFocusOnPress: SendStateProps["keepFocusOnPress"];
  readonly madeUnanswered: boolean;
  readonly pending: boolean;
  readonly quietTone: string;
  readonly refusal: ComposerRefusalMessage;
  readonly uploadedUnanswered: string;
  readonly uploading: string;
}): ReactNode {
  return (
    <>
      {pending ? (
        <p className={`text-sm ${quietTone}`} role="status">
          {uploading}
        </p>
      ) : null}
      <ComposerRefusal keepFocusOnPress={keepFocusOnPress} outlined refusal={refusal} />
      {madeUnanswered ? (
        <p className={`text-sm ${quietTone}`} data-testid="landed-without-answer" role="status">
          {uploadedUnanswered}
        </p>
      ) : null}
    </>
  );
}

function ComposerRefusalRow({
  discardLabel,
  keepFocusOnPress,
  onDiscard,
  outline,
  sendRefusal,
}: Pick<
  SendStateProps,
  "discardLabel" | "keepFocusOnPress" | "onDiscard" | "outline" | "sendRefusal"
>): ReactNode {
  if (sendRefusal === null) return null;
  return (
    <div className="flex flex-wrap items-center gap-3">
      <ComposerRefusal
        keepFocusOnPress={keepFocusOnPress}
        outlined={outline !== undefined}
        refusal={sendRefusal}
      />
      {discardLabel === undefined ? null : (
        <button
          className={`text-sm font-medium underline ${
            outline === undefined ? dangerText : `${pageFailedText} ${pageComposerControl}`
          }`}
          onClick={onDiscard}
          onMouseDown={outline === undefined ? undefined : keepFocusOnPress}
          type="button"
        >
          {discardLabel}
        </button>
      )}
    </div>
  );
}

function ParkedNotice({ notice }: { readonly notice: ParkedReplyNotice | undefined }): ReactNode {
  if (notice === undefined) return null;
  return notice.kind === "kept" ? (
    <p className={`text-sm ${textMutedOnSurfaceMuted}`} role="status">
      <KeptReply actor={notice.actor} />
    </p>
  ) : (
    <DraftOffer
      body={notice.draft.body}
      drop={{ label: "Discard my draft", press: notice.onDiscard }}
      lead={{
        kind: "gone-reply",
        actor: notice.actor,
        deleted: notice.deleted,
        parentKind: notice.parentKind,
      }}
      replacement={notice.draft.replacement}
    />
  );
}

export function ComposerSendState({
  conflictReadRefusal,
  discardLabel,
  footId,
  keepFocusOnPress,
  keptCheckRefusal,
  keptReplyWords,
  keptWithLine,
  landedElsewhere,
  notice,
  onDiscard,
  outline,
  outlineReason,
  pastedElsewhereRefusal,
  quietTone,
  readBack,
  sendRefusal,
  uploadStatus,
}: SendStateProps): ReactNode {
  const kept = outline?.kept;
  return (
    <>
      {uploadStatus === null ? null : uploadStatus.kind === "draft" ? (
        <DraftUploadStatus showRefusal={uploadStatus.showRefusal} upload={uploadStatus.upload} />
      ) : (
        <ComposerOutlineUploadStatus
          {...uploadStatus}
          keepFocusOnPress={keepFocusOnPress}
          quietTone={quietTone}
        />
      )}
      <ComposerRefusal
        keepFocusOnPress={keepFocusOnPress}
        outlined={outline !== undefined}
        refusal={pastedElsewhereRefusal}
      />
      {landedElsewhere.map(({ key, text }) => (
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      <ParkedNotice notice={notice} />
      {readBack.sent ? (
        <p className={`text-sm ${quietTone}`} role="status">
          Your message is sent.
        </p>
      ) : null}
      {readBack.refreshFailure === undefined ? null : (
        <QueryError message={`${INBOX_NOT_REFRESHED} ${readBack.refreshFailure}.`} />
      )}
      {/* A draft kept for another target names the way back to it. The issue page supplies its
          own words for drafts kept for the issue or a statement, but not another reply. */}
      {keptWithLine.map((away) => (
        <p className={`text-sm ${quietTone}`} key={awayKey(away)} role="status">
          {kept === undefined || away.replyTo !== null
            ? keptAwayLine(away, keptReplyWords)
            : away.statement === undefined
              ? kept.issue
              : kept.statement}
        </p>
      ))}
      {/* The issue page has no hint under Send, so Send names this line when it refuses a
          deleted reply or a draft written for a different target. */}
      {outlineReason === undefined ? null : (
        <p className={`text-sm ${quietTone}`} id={footId} role="status">
          {outlineReason}
        </p>
      )}
      <ComposerRefusal
        keepFocusOnPress={keepFocusOnPress}
        outlined={outline !== undefined}
        refusal={conflictReadRefusal}
      />
      <ComposerRefusal
        keepFocusOnPress={keepFocusOnPress}
        outlined={outline !== undefined}
        refusal={keptCheckRefusal}
      />
      <ComposerRefusalRow
        discardLabel={discardLabel}
        keepFocusOnPress={keepFocusOnPress}
        onDiscard={onDiscard}
        outline={outline}
        sendRefusal={sendRefusal}
      />
    </>
  );
}
