import { type RefObject, useEffect } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import type { ReplyTarget } from "./composer-model";

interface ComposerEscapeInput {
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly dormant: boolean;
  readonly outlined: boolean;
  readonly replyTo: ReplyTarget | null;
  readonly standing: boolean;
  readonly endTargetNow: RefObject<() => void>;
  readonly cancelReplyNow: RefObject<() => void>;
  readonly closeOrAskNow: RefObject<() => void>;
}

export function useComposerEscape({
  formRef,
  dormant,
  outlined,
  replyTo,
  standing,
  endTargetNow,
  cancelReplyNow,
  closeOrAskNow,
}: ComposerEscapeInput): void {
  useEffect(() => {
    const form = formRef.current;
    if (form === null || dormant) return;
    const handleEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      if (event.repeat) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }
      if (outlined) {
        event.preventDefault();
        event.stopPropagation();
        endTargetNow.current();
        return;
      }
      if (replyTo !== null) {
        if (standing) return;
        event.preventDefault();
        cancelReplyNow.current();
        return;
      }
      event.stopPropagation();
      closeOrAskNow.current();
    };
    form.addEventListener("keydown", handleEscape);
    return () => form.removeEventListener("keydown", handleEscape);
  }, [cancelReplyNow, closeOrAskNow, dormant, endTargetNow, formRef, outlined, replyTo, standing]);
}
