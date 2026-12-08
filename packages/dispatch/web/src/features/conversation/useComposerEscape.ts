import { inputMethodKey } from "@legion/design/hooks/inputMethodKey";
import { type RefObject, useEffect } from "react";
import type { ReplyTarget } from "./composer-model";

interface ComposerEscapeInput {
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly dormant: boolean;
  readonly outlined: boolean;
  readonly replyTo: ReplyTarget | null;
  readonly endTargetNow: RefObject<() => void>;
  readonly cancelReplyNow: RefObject<() => void>;
  readonly closeOrAskNow: RefObject<() => void>;
}

export function useComposerEscape({
  formRef,
  dormant,
  outlined,
  replyTo,
  endTargetNow,
  cancelReplyNow,
  closeOrAskNow,
}: ComposerEscapeInput): void {
  // A dormant composer renders no form; the one it renders when it wakes takes the listener.
  useEffect(() => {
    const form = formRef.current;
    if (form === null || dormant) return;
    const handleEscape = (event: KeyboardEvent) => {
      // Escape during input method composition belongs to the input method. An open picker
      // stops a plain Escape on the field before it reaches the composer.
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      // The issue page's line stays mounted with its draft, so Escape ends its target without
      // asking about discarding the draft.
      if (outlined) {
        event.preventDefault();
        event.stopPropagation();
        endTargetNow.current();
        return;
      }
      if (replyTo !== null) {
        event.preventDefault();
        cancelReplyNow.current();
        return;
      }
      event.stopPropagation();
      closeOrAskNow.current();
    };
    form.addEventListener("keydown", handleEscape);
    return () => form.removeEventListener("keydown", handleEscape);
  }, [cancelReplyNow, closeOrAskNow, dormant, endTargetNow, formRef, outlined, replyTo]);
}
