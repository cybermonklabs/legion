import type { MouseEventHandler, ReactNode } from "react";

import { QueryError } from "../../components/QueryError";
import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { type DraftUpload, DraftUploadStatus } from "../artifacts/ArtifactUpload";
import { awayKey } from "./ComposerKeptDrafts";
import { type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { AwayDraft } from "./unsent-drafts";

interface SendStateProps {
  readonly discardLabel: string | undefined;
  readonly footId: string;
  readonly keptReplyWords: KeptReplyWords | undefined;
  readonly keptWithLine: readonly AwayDraft[];
  readonly landedElsewhere: readonly { readonly key: string; readonly text: string }[];
  readonly notice: ReactNode;
  readonly onDiscard: () => void;
  readonly onDiscardMouseDown?: MouseEventHandler<HTMLButtonElement>;
  readonly outline?: {
    readonly kept?: { readonly issue: string; readonly statement: string };
    readonly pastedElsewhereRefusal: ReactNode;
    readonly sendRefusal: ReactNode;
    readonly uploadRefusal: ReactNode;
    readonly uploadedUnanswered: string;
    readonly uploading: string;
  };
  readonly outlineReason: string | undefined;
  readonly pastedElsewhere: string | undefined;
  readonly quietTone: string;
  readonly refusalText: string | undefined;
  readonly retry: (() => void) | undefined;
  readonly sending: boolean;
  readonly upload: DraftUpload<number> | undefined;
}

/** An upload refused for another owner shows that owner's refusal without a Retry. */
function ComposerUploadStatus({
  outline,
  pastedElsewhere,
  quietTone,
  upload,
}: Pick<SendStateProps, "outline" | "pastedElsewhere" | "quietTone" | "upload">): ReactNode {
  return (
    <>
      {upload === undefined ? null : outline === undefined ? (
        <DraftUploadStatus showRefusal={pastedElsewhere === undefined} upload={upload} />
      ) : (
        <>
          {upload.pending > 0 ? (
            <p className={`text-sm ${quietTone}`} role="status">
              {outline.uploading}
            </p>
          ) : null}
          {outline.uploadRefusal}
          {upload.madeUnanswered === null ? null : (
            <p className={`text-sm ${quietTone}`} data-testid="landed-without-answer" role="status">
              {outline.uploadedUnanswered}
            </p>
          )}
        </>
      )}
      {outline === undefined ? (
        pastedElsewhere === undefined ? null : (
          <QueryError message={pastedElsewhere} />
        )
      ) : (
        outline.pastedElsewhereRefusal
      )}
    </>
  );
}

function ComposerRefusalRow({
  discardLabel,
  onDiscard,
  onDiscardMouseDown,
  outline,
  refusalText,
  retry,
  sending,
}: Pick<
  SendStateProps,
  | "discardLabel"
  | "onDiscard"
  | "onDiscardMouseDown"
  | "outline"
  | "refusalText"
  | "retry"
  | "sending"
>): ReactNode {
  if (refusalText === undefined) return null;
  return (
    <div className="flex flex-wrap items-center gap-3">
      {outline === undefined ? (
        <QueryError message={refusalText} onRetry={retry} retrying={sending} />
      ) : (
        outline.sendRefusal
      )}
      {discardLabel === undefined ? null : (
        <button
          className={`text-sm font-medium underline ${
            outline === undefined ? dangerText : `${pageFailedText} ${pageComposerControl}`
          }`}
          onClick={onDiscard}
          onMouseDown={onDiscardMouseDown}
          type="button"
        >
          {discardLabel}
        </button>
      )}
    </div>
  );
}

export function ComposerSendState({
  discardLabel,
  footId,
  keptReplyWords,
  keptWithLine,
  landedElsewhere,
  notice,
  onDiscard,
  onDiscardMouseDown,
  outline,
  outlineReason,
  pastedElsewhere,
  quietTone,
  refusalText,
  retry,
  sending,
  upload,
}: SendStateProps): ReactNode {
  const kept = outline?.kept;
  return (
    <>
      <ComposerUploadStatus
        outline={outline}
        pastedElsewhere={pastedElsewhere}
        quietTone={quietTone}
        upload={upload}
      />
      {landedElsewhere.map(({ key, text }) => (
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {notice}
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
        discardLabel={discardLabel}
        onDiscard={onDiscard}
        onDiscardMouseDown={onDiscardMouseDown}
        outline={outline}
        refusalText={refusalText}
        retry={retry}
        sending={sending}
      />
    </>
  );
}
