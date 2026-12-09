import type { MouseEvent, ReactElement, ReactNode } from "react";

import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { awayKey } from "./ComposerKeptDrafts";
import { type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { AwayDraft } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

interface SendStateProps {
  /** The box of Discard draft beside a refused send, added to its own look: none, as every host
   *  draws it, unless the host draws its controls at another height, as Threads' boxes draw them
   *  by the pointer (`CardReplyLook.controlClassName`). */
  readonly controlClassName?: string;
  readonly discardLabel: string | undefined;
  readonly footId: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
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
        <p className={`text-sm ${quietTone}`} role="status">
          {uploading}
        </p>
      ) : null}
      {refusal}
      {madeUnanswered ? (
        <p className={`text-sm ${quietTone}`} data-testid="landed-without-answer" role="status">
          {uploadedUnanswered}
        </p>
      ) : null}
    </>
  );
}

function ComposerRefusalRow({
  controlClassName,
  discardLabel,
  keepFocusOnPress,
  onDiscard,
  outline,
  sendRefusal,
}: Pick<
  SendStateProps,
  "controlClassName" | "discardLabel" | "keepFocusOnPress" | "onDiscard" | "outline" | "sendRefusal"
>): ReactNode {
  if (sendRefusal === null) return null;
  return (
    <div className="flex flex-wrap items-center gap-3">
      {sendRefusal}
      {discardLabel === undefined ? null : (
        <button
          className={`text-sm font-medium underline ${
            outline === undefined ? dangerText : `${pageFailedText} ${pageComposerControl}`
          }${controlClassName === undefined ? "" : ` ${controlClassName}`}`}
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
  controlClassName,
  discardLabel,
  footId,
  keepFocusOnPress,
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
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {notice}
      {readBack}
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
      <ComposerRefusalRow
        controlClassName={controlClassName}
        discardLabel={discardLabel}
        keepFocusOnPress={keepFocusOnPress}
        onDiscard={onDiscard}
        outline={outline}
        sendRefusal={sendRefusal}
      />
    </>
  );
}
