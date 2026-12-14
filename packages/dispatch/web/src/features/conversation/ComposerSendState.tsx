import type { MouseEvent, ReactElement, ReactNode } from "react";

import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { awayKey } from "./ComposerKeptDrafts";
import { type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { AwayDraft } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

interface SendStateProps {
  /** An editor's failed read of the comment after Dispatch refused a save because the comment
   *  changed, with its Retry, which reads the comment again. */
  readonly conflictReadRefusal: ReactElement | null;
  readonly discardLabel: string | undefined;
  readonly footId: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  /** An edit an older build kept whose read failed or the reader stopped, with Check again, drawn
   *  in place of the send's refusal (`sendRefusal`) and its Discard. */
  readonly keptCheckRefusal: ReactElement | null;
  readonly keptReplyWords: KeptReplyWords | undefined;
  readonly keptWithLine: readonly AwayDraft[];
  readonly landedElsewhere: DraftHomes["landedElsewhere"];
  readonly notice: ReactNode;
  readonly onDiscard: () => void;
  readonly outline?: {
    readonly kept?: { readonly issue: string; readonly statement: string };
  };
  readonly outlineReason: string | undefined;
  readonly pastedElsewhereRefusal: ReactElement | null;
  readonly quietTone: string;
  /** An Inbox reply's read after its send: that the message is sent while the read holds Send,
   *  or that the Inbox was not refreshed. Drawn right after the host's notice. */
  readonly readBack: ReactNode;
  readonly sendRefusal: ReactElement | null;
  readonly uploadStatus: ReactNode;
}

/** The issue page supplies the words for an upload into the draft. */
export function ComposerOutlineUploadStatus({
  madeUnanswered,
  pending,
  quietTone,
  refusal,
  uploadedUnanswered,
  uploading,
}: {
  readonly madeUnanswered: boolean;
  readonly pending: boolean;
  readonly quietTone: string;
  readonly refusal: ReactNode;
  readonly uploadedUnanswered: string;
  readonly uploading: string;
}): ReactNode {
  return (
    <>
      {pending ? (
        <p
          className={`text-sm ${quietTone}`}
          data-sr="sr-spec-composer-outline-uploading"
          role="status"
        >
          {uploading}
        </p>
      ) : null}
      {refusal}
      {madeUnanswered ? (
        <p
          className={`text-sm ${quietTone}`}
          data-sr="sr-spec-composer-outline-upload-landed"
          data-testid="landed-without-answer"
          role="status"
        >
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
      {sendRefusal}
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
      {uploadStatus}
      {pastedElsewhereRefusal}
      {landedElsewhere.map(({ key, text }) => (
        <p
          className={`text-sm ${quietTone}`}
          data-sr="sr-spec-composer-upload-landed-elsewhere"
          key={key}
          role="status"
        >
          {text}
        </p>
      ))}
      {notice}
      {readBack}
      {/* A draft kept for another target names the way back to it. The issue page supplies its
          own words for drafts kept for the issue or a statement, but not another reply. */}
      {keptWithLine.map((away) => (
        <p
          className={`text-sm ${quietTone}`}
          data-sr="sr-spec-composer-kept-draft"
          key={awayKey(away)}
          role="status"
        >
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
        <p
          className={`text-sm ${quietTone}`}
          data-sr="sr-spec-composer-outline-send-unavailable"
          id={footId}
          role="status"
        >
          {outlineReason}
        </p>
      )}
      {conflictReadRefusal}
      {keptCheckRefusal}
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
