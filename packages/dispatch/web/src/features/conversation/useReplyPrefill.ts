import { type RefObject, useEffect, useRef } from "react";

import { useDrawing, useDrawingClaim } from "../issue-page/drawing";
import { quoteWaiting } from "../threads/quote-reply";
import { type Draft, prefillMentions, replyPrefill, type SeededMention } from "./composer-draft";
import type { ReplyTarget } from "./composer-model";
import type { MentionFieldHandle } from "./MentionField";

interface ReplyPrefillInput {
  readonly composerName: string | undefined;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly holdsSend: boolean;
  readonly mountedHeldRef: RefObject<boolean>;
  readonly outlined: boolean;
  readonly prefilledRef: RefObject<string | undefined>;
  readonly previousBody: RefObject<string>;
  readonly previousReplyRef: RefObject<string | undefined>;
  readonly replaceDraft: (draft: Draft) => void;
  readonly replyKept: boolean;
  readonly replySeedsRef: RefObject<readonly SeededMention[]>;
  readonly replyTo: ReplyTarget | null;
  readonly standing: boolean;
}

export function useReplyPrefill({
  composerName,
  field,
  holdsSend,
  mountedHeldRef,
  outlined,
  prefilledRef,
  previousBody,
  previousReplyRef,
  replaceDraft,
  replyKept,
  replySeedsRef,
  replyTo,
  standing,
}: ReplyPrefillInput): void {
  // A drawing prefills nothing: the words in the box are the reader's (`issue-page/drawing.tsx`).
  const drawing = useDrawing();
  const claimDrawing = useDrawingClaim();
  const drawnFor = useRef<number | undefined>(undefined);
  useEffect(() => {
    const tookHeldDraft = mountedHeldRef.current;
    mountedHeldRef.current = false;
    if (replyTo === null) {
      previousReplyRef.current = undefined;
      drawnFor.current = drawing;
      return;
    }
    const drawnAgain = drawnFor.current !== drawing && previousReplyRef.current === replyTo.id;
    drawnFor.current = drawing;
    if (drawnAgain) {
      if (!standing && !replyKept && claimDrawing("stage") !== null)
        field.current?.textarea()?.focus();
      return;
    }
    if (previousReplyRef.current === replyTo.id) return;
    const movedFrom = previousReplyRef.current;
    previousReplyRef.current = replyTo.id;
    const takeFocus = () => {
      if (!standing && !replyKept) field.current?.textarea()?.focus();
    };
    if (
      tookHeldDraft ||
      holdsSend ||
      (quoteWaiting(composerName) && previousBody.current.trim() !== "")
    ) {
      takeFocus();
      return;
    }
    const written = previousBody.current;
    if (
      standing &&
      movedFrom !== undefined &&
      written.trim() !== "" &&
      written !== prefilledRef.current
    ) {
      return;
    }
    const prefill = replyPrefill(replyTo);
    if (outlined) replySeedsRef.current = prefillMentions(replyTo);
    prefilledRef.current = prefill.body;
    replaceDraft(prefill);
    takeFocus();
  }, [
    composerName,
    claimDrawing,
    drawing,
    field,
    holdsSend,
    mountedHeldRef,
    outlined,
    prefilledRef,
    previousBody,
    previousReplyRef,
    replaceDraft,
    replyKept,
    replySeedsRef,
    replyTo,
    standing,
  ]);
}
