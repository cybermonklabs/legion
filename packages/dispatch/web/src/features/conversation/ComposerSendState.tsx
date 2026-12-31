import { Button } from "@legion/design/ui";
import type { MouseEvent, ReactNode } from "react";

import { pageComposerControl, pageFailedText } from "../../theme/classes";
import { awayKey } from "./ComposerKeptDrafts";
import { type KeptReplyWords, keptAwayLine } from "./KeptReply";
import type { AwayDraft } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

interface SendStateProps {
  readonly children: ReactNode;
  readonly footId: string;
  readonly keptReplyWords: KeptReplyWords | undefined;
  readonly keptWithLine: readonly AwayDraft[];
  readonly landedElsewhere: DraftHomes["landedElsewhere"];
  readonly outline?: {
    readonly kept?: { readonly issue: string; readonly statement: string };
  };
  readonly outlineReason: string | undefined;
  readonly quietTone: string;
}

export function ComposerOutlineUploadStatus({
  children,
  madeUnanswered,
  pending,
  quietTone,
  uploadedUnanswered,
  uploading,
}: {
  readonly children: ReactNode;
  readonly madeUnanswered: boolean;
  readonly pending: boolean;
  readonly quietTone: string;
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
      {children}
      {madeUnanswered ? (
        <p className={`text-sm ${quietTone}`} data-testid="landed-without-answer" role="status">
          {uploadedUnanswered}
        </p>
      ) : null}
    </>
  );
}

export function ComposerRefusalRow({
  children,
  discardLabel,
  keepFocusOnPress,
  onDiscard,
  outline,
}: Pick<SendStateProps, "children" | "outline"> & {
  readonly discardLabel: string | undefined;
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  readonly onDiscard: () => void;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-3">
      {children}
      {discardLabel === undefined ? null : outline === undefined ? (
        <div className="flex items-center any-pointer-coarse:min-h-11">
          <Button data-acts-at-once="" onClick={onDiscard} variant="link-danger" wrap>
            {discardLabel}
          </Button>
        </div>
      ) : (
        <button
          data-acts-at-once=""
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
  children,
  footId,
  keptReplyWords,
  keptWithLine,
  landedElsewhere,
  outline,
  outlineReason,
  quietTone,
}: SendStateProps): ReactNode {
  const kept = outline?.kept;
  return (
    <>
      {landedElsewhere.map(({ key, text }) => (
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {children}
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
    </>
  );
}
