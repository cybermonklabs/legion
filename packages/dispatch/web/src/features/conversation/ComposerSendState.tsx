import { Button } from "@legion/design/ui";
import type { MouseEvent, ReactElement, ReactNode } from "react";

import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { awayKey } from "./ComposerKeptDrafts";
import { type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { AwayDraft } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

interface SendStateProps {
  readonly conflictReadRefusal: ReactElement | null;
  readonly discardLabel: string | undefined;
  readonly footId: string;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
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
  readonly readBack: ReactNode;
  readonly sendRefusal: ReactElement | null;
  readonly uploadStatus: ReactNode;
}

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
      {discardLabel === undefined ? null : outline === undefined ? (
        <div className="flex items-center xl:any-pointer-coarse:min-h-11">
          <Button onClick={onDiscard} variant="link-danger" wrap>
            {discardLabel}
          </Button>
        </div>
      ) : (
        <button
          className={`text-sm font-medium underline ${pageFailedText} ${pageComposerControl}`}
          onClick={onDiscard}
          onMouseDown={keepFocusOnPress}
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
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {notice}
      {readBack}
      {}
      {keptWithLine.map((away) => (
        <p className={`text-sm ${quietTone}`} key={awayKey(away)} role="status">
          {kept === undefined || away.replyTo !== null
            ? keptAwayLine(away, keptReplyWords)
            : away.statement === undefined
              ? kept.issue
              : kept.statement}
        </p>
      ))}
      {}
      {outlineReason === undefined ? null : (
        <p className={`text-sm ${quietTone}`} id={footId} role="status">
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
