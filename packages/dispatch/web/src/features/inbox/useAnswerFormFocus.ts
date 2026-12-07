import { useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import { useSendFormRef } from "./own-send-landing";

/** Where the focus goes from a form whose control leaves or disables under it: the form's
 *  nearest focusable ancestor. In the Inbox's list layout that is the ask's own row, the reader's
 *  own place, so the focus goes to no other row; in the reading column it is the column's own
 *  focus stop. */
export function handOffPlace(form: HTMLElement): HTMLElement | null {
  return form.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
}

/** Moves focus from inside the form to its hand-off place (`handOffPlace`) instead of letting it
 *  fall to the document body, so j/k/Enter/Escape still start from the same place: whoever
 *  caused the loss, and with no scroll. A row whose ask was answered or withdrawn elsewhere stays
 *  in the list, with the card's closed state, while it holds the focus. The Inbox's j, k and
 *  Enter answer from either place. */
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

interface AnswerFormFocusOptions {
  /** Dispatch's refusal of this card's Approve for the form of The Spec, kept for the ask. */
  formRefusal: ApiError | null;
  /** Called with the form as it enters the page (`useInboxAskForm`'s `onAttach`). */
  onFormAttached: (form: HTMLFormElement) => void;
  /** Whether the card's answer is out. */
  pending: boolean;
  /** Whether this card gives the focus that the kept refusal owes (`useAskAnswerForm`): true
   *  once, and only while the focus is free for the form given. */
  takeFormRefusalFocus: (root: Element | null) => boolean;
}

/**
 * Where the focus goes as the answer form of the ask body changes under it: the form, and the
 * form's callback ref, which the body puts on its `<form>`. A form that the reader's own Inbox
 * Send took away hands off through `useSendFormRef` (`own-send-landing.ts`). The focus leaves
 * any other vanishing form for the nearest focusable ancestor, leaves a control that disables
 * itself under it the same way, and comes back to the pressed control after a refusal of the
 * form.
 */
export function useAnswerFormFocus({
  formRefusal,
  onFormAttached,
  pending,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
  // The form's callback ref (`useSendFormRef`). When the form leaves while a control inside it
  // has focus - the body swapping to its record once the ask is answered, or resolved elsewhere -
  // its cleanup runs without any event: a form that the reader's own Inbox Send took away hands
  // off through `useSendFormRef` (`own-send-landing.ts`); any other removal runs the hand-off,
  // which moves the focus to the form's nearest focusable ancestor, the list layout's row or the
  // reading column's focus stop, with no scroll (`handOffFocus`).
  // React detaches a ref before removing its node, so the form is still in the document when this
  // cleanup runs. The form is also kept in `formRef` for the disabled-control hand-off below. The
  // callback is stable across renders: React re-runs a changed callback ref's cleanup on every
  // commit, and that cleanup can move focus.
  // A control that disables itself under the reader's focus - Ask back once its text is sent and
  // the form no longer refuses - would have the browser drop focus to the document body (in the
  // Inbox, out of the row, which then lets the row go) with nothing the body could act on
  // afterwards; the same hand-off as a vanishing form, in the commit that disables it, before the
  // browser looks. While the form refuses a press (`refusing`, `useAskAnswerForm`), its controls
  // are `aria-disabled`, not `disabled`, so this moves no focus then. The control it took the
  // focus from is kept for a refusal of the form, below.
  const [formRef, trackForm] = useSendFormRef({
    onAttach: onFormAttached,
    onOtherRemoval: handOffFocus,
  });
  const handedOffFrom = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const form = formRef.current;
    const active = document.activeElement;
    if (form !== null && active instanceof HTMLElement && active.matches(":disabled")) {
      handedOffFrom.current = active;
      handOffFocus(form);
    }
  });
  // A refusal of the form is an answer the reader acts on in this form, so the focus is on the
  // control they pressed once the refusal shows. The form holds its controls while the answer is
  // out (`refusing`), and a held control keeps the focus, so a focus still inside the form stays
  // where it is: on the pressed control, or where the reader moved it in the form. A control that
  // disabled itself under the focus meanwhile gets the focus back once it is enabled again. A
  // body drawn again after the press - the host took the card that wrote out of the page - holds
  // no pressed control, and takes the focus the press owes onto Answer, the press the refusal's
  // next step names; a pressed control no longer in the page stands for the same kind of control
  // in the form: Answer, or the answer field. Either way the focus moves only while it is free
  // for the form: inside it, or, while the reader has not moved it out of the form since the
  // press, on the body, on an element that holds the form, or where the hand-off above put it
  // (`takeFormRefusalFocus`). A reader who moved it elsewhere keeps it there, and so does a focus
  // on the body once they had moved, which a live update that took away the control they moved
  // to left there. Another card of the same ask on the page shows the refusal and takes no
  // focus. An answer that lands leaves the focus where the hand-off put it, as every answered
  // form does.
  useEffect(() => {
    if (pending) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current)) return;
    if (pressed === null && formRef.current?.contains(document.activeElement) === true) return;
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
