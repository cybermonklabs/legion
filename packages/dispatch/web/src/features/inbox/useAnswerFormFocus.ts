import { useCallback, useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";

/** Where the focus goes from a form whose control leaves or disables under it: the nearest
 *  focusable ancestor (in the Inbox, the row, so j/k/Escape still start from the same place). */
export function handOffPlace(form: HTMLElement): HTMLElement | null {
  return form.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
}

/** Moves focus from inside the form to its hand-off place (`handOffPlace`) instead of letting it
 *  fall to the document body. */
export function handOffFocus(form: HTMLElement): void {
  if (!form.contains(document.activeElement)) return;
  handOffPlace(form)?.focus({ preventScroll: true });
}

/** The answer form as the ask body (`ask-body/AskBody.tsx`) holds it: the form while it is in the
 *  page, and the callback ref that the body puts on its `<form>`. */
export type AnswerForm = [
  formRef: { current: HTMLFormElement | null },
  trackForm: (form: HTMLFormElement | null) => (() => void) | undefined,
];

/** The form's callback ref. When the form leaves while a control inside it has focus - the ask
 *  was answered or resolved elsewhere and the body swaps to its record - focus is handed off
 *  without any event; React detaches a ref before removing its node, so the form is still in the
 *  document when this cleanup runs. The form is also kept in `formRef` for the disabled-control
 *  hand-off below. The callback must be stable across renders: React re-runs a changed callback
 *  ref's cleanup on every commit, and that cleanup moves focus. */
function useFormRef(): AnswerForm {
  const formRef = useRef<HTMLFormElement | null>(null);
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return undefined;
    return () => {
      formRef.current = null;
      handOffFocus(form);
    };
  }, []);
  return [formRef, track];
}

interface AnswerFormFocusOptions {
  /** Dispatch's refusal of this card's Approve for the form of The Spec, kept for the ask. */
  formRefusal: ApiError | null;
  /** Whether the card's answer is out. */
  pending: boolean;
  /** Whether this card gives the focus that the kept refusal owes (`useAskAnswerForm`): true
   *  once, and only while the focus is free for the form given. */
  takeFormRefusalFocus: (root: Element | null) => boolean;
}

/**
 * Where the focus goes as the answer form of the ask body changes under it: the form, and the
 * form's callback ref, which the body puts on its `<form>`. The focus leaves a vanishing form for
 * the nearest focusable ancestor (`useFormRef`), leaves a control that disables itself under it
 * the same way, and comes back to the pressed control after a refusal of the form.
 */
export function useAnswerFormFocus({
  formRefusal,
  pending,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
  // A control that disables itself under the reader's focus - Ask back while sending and once
  // its text is sent - would have the browser drop focus to the document body (in the Inbox, out
  // of the row, which then lets the row go) with nothing the body could act on afterwards; the
  // same hand-off as a vanishing form, in the commit that disables it, before the browser looks.
  // While the form refuses a press inside `NoTooltips` (`refusing`, `useAskAnswerForm`), its
  // controls are `aria-disabled`, not `disabled`, so this moves no focus then. The control it
  // took the focus from is kept for a refusal of the form, below.
  const [formRef, trackForm] = useFormRef();
  const handedOffFrom = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const form = formRef.current;
    const active = document.activeElement;
    if (form !== null && active instanceof HTMLElement && active.matches(":disabled")) {
      handedOffFrom.current = active;
      handOffFocus(form);
    }
  });
  // A refusal of the form is an answer the reader acts on in this form, so the control they
  // pressed gets the focus back once it is enabled again. A body drawn again after the press - the
  // host took the card that wrote out of the page - holds no pressed control, and takes the focus
  // the press owes onto Answer, the press the refusal's next step names; a pressed control no
  // longer in the page stands for the same kind of control in the form: Answer, or the answer
  // field. Either way the focus moves only while it is free for the form: inside it, or, while the
  // reader has not moved it out of the form since the press, on the body, on an element that holds
  // the form, or where the hand-off above put it (`takeFormRefusalFocus`). A reader who moved it
  // elsewhere keeps it there, and so does a focus on the body once they had moved, which a live
  // update that took away the control they moved to left there. Another card of the same ask on
  // the page shows the refusal and takes no focus. An answer that lands leaves the focus where the
  // hand-off put it, as every answered form does.
  useEffect(() => {
    if (pending) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current)) return;
    const control =
      pressed?.isConnected === true
        ? pressed
        : formRef.current?.querySelector<HTMLElement>(
            pressed === null || pressed.matches('[type="submit"]')
              ? '[type="submit"]'
              : "[data-ask-answer]"
          );
    if (control?.matches(":disabled") === false) control.focus();
  }, [formRef, formRefusal, pending, takeFormRefusalFocus]);
  return [formRef, trackForm];
}
