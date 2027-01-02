import { type RefObject, useEffect } from "react";

import { quoteWaiting } from "../threads/quote-reply";
import type { ReplyTarget } from "./composer-model";
import type { MentionFieldHandle } from "./MentionField";

interface ReplyPrefillInput {
  readonly composerName: string | undefined;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly focusOnReply: boolean;
  readonly holdsSend: boolean;
  readonly mountedHeldRef: RefObject<boolean>;
  readonly keepsReplySeeds: boolean;
  readonly prefilledRef: RefObject<string | undefined>;
  readonly prefillReply: (reply: ReplyTarget, keepsSeeds: boolean) => string;
  readonly previousBody: RefObject<string>;
  readonly previousReplyRef: RefObject<string | undefined>;
  readonly replyKept: boolean;
  readonly replyTo: ReplyTarget | null;
  readonly standing: boolean;
}

export function useReplyPrefill({
  composerName,
  field,
  focusOnReply,
  holdsSend,
  mountedHeldRef,
  keepsReplySeeds,
  prefilledRef,
  prefillReply,
  previousBody,
  previousReplyRef,
  replyKept,
  replyTo,
  standing,
}: ReplyPrefillInput): void {
  useEffect(() => {
    const tookHeldDraft = mountedHeldRef.current;
    mountedHeldRef.current = false;
    if (replyTo === null) {
      previousReplyRef.current = undefined;
      return;
    }
    if (previousReplyRef.current === replyTo.id) return;
    const movedFrom = previousReplyRef.current;
    previousReplyRef.current = replyTo.id;
    const takeFocus = () => {
      const textarea = field.current?.textarea();
      if (focusOnReply && !standing && !replyKept && textarea?.closest("[hidden]") === null) {
        textarea.focus();
      }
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
    prefilledRef.current = prefillReply(replyTo, keepsReplySeeds);
    takeFocus();
  }, [
    composerName,
    field,
    focusOnReply,
    holdsSend,
    mountedHeldRef,
    keepsReplySeeds,
    prefilledRef,
    prefillReply,
    previousBody,
    previousReplyRef,
    replyKept,
    replyTo,
    standing,
  ]);
}
