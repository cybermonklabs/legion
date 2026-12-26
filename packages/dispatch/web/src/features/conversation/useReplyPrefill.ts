import { type RefObject, useEffect } from "react";

import { quoteWaiting } from "../threads/quote-reply";
import { type Draft, prefillMentions, replyPrefill, type SeededMention } from "./composer-draft";
import type { ReplyTarget } from "./composer-model";
import type { MentionFieldHandle } from "./MentionField";
import { useReplyFocusKeeper } from "./reply-focus";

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
  const replyFocus = useReplyFocusKeeper();
  const replyId = replyTo?.id;
  useEffect(() => {
    if (replyId === undefined) return;
    replyFocus.onReply(replyId);
    return () => replyFocus.leaveReply(replyId);
  }, [replyFocus, replyId]);
  useEffect(() => {
    const tookHeldDraft = mountedHeldRef.current;
    mountedHeldRef.current = false;
    if (replyTo === null) {
      previousReplyRef.current = undefined;
      replyFocus.keepReply(undefined);
      return;
    }
    if (previousReplyRef.current === replyTo.id) return;
    const movedFrom = previousReplyRef.current;
    previousReplyRef.current = replyTo.id;
    const takeFocus = () => {
      if (standing || replyKept) return;
      if (movedFrom === undefined && replyFocus.onReply(replyTo.id)) return;
      replyFocus.keepReply(replyTo.id);
      field.current?.textarea()?.focus();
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
    field,
    holdsSend,
    mountedHeldRef,
    outlined,
    prefilledRef,
    previousBody,
    previousReplyRef,
    replaceDraft,
    replyFocus,
    replyKept,
    replySeedsRef,
    replyTo,
    standing,
  ]);
}
