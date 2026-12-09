import { useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import { focusIsFreeFor } from "../doc/form-refusals";
import { formOwnsControl, useSendFormRef } from "./own-send-landing";

/** Moves focus from a form control to the nearest focusable ancestor outside the ask's card,
 *  with no scroll. Controls outside the form that name it belong to it too. The card itself
 *  takes focus for Quote reply and can leave with the form, so the search starts past it. */
export function handOffFocus(form: HTMLElement): void {
  const active = document.activeElement;
  if (!formOwnsControl(form, active)) return;
  const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
  card.parentElement?.closest<HTMLElement>("[tabindex]")?.focus({ preventScroll: true });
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
  /** Whether the form now asks for a reason, which the refusal filled: its next step is to read
   *  that reason and add to it, so the focus a refused press owes goes to the box rather than to
   *  the press that sends it (the design's Part 2, 9.2 row 10d). */
  reasonRequired: boolean;
  /** Whether this card takes the focus that the kept refusal owes (`useAskAnswerForm`). */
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
  reasonRequired,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
  // The form's callback ref (`useSendFormRef`). When the form leaves while a control inside it
  // has focus - the body swapping to its record once the ask is answered, or resolved elsewhere -
  // its cleanup runs without any event: a form that the reader's own Inbox Send took away hands
  // off through `useSendFormRef` (`own-send-landing.ts`); any other removal runs the hand-off,
  // which moves the focus to the nearest focusable ancestor outside the ask's card, the list
  // layout's row or the reading column's focus stop, with no scroll (`handOffFocus`).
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
    if (
      form !== null &&
      active instanceof HTMLElement &&
      active.matches(":disabled") &&
      formOwnsControl(form, active)
    ) {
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
  // next step names, unless the reader has put the focus elsewhere; a pressed control no longer
  // in the page stands for the same kind of control in the form: Answer, or the answer field.
  // Another card of the same ask on the page shows the refusal and takes no focus. An answer that
  // lands leaves the focus where the hand-off put it, as every answered form does.
  useEffect(() => {
    if (pending) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current)) return;
    if (
      pressed === null &&
      formRef.current !== null &&
      formOwnsControl(formRef.current, document.activeElement)
    )
      return;
    if (pressed === null && !focusIsFreeFor(formRef.current)) return;
    // The card stands the controls that send the box under its whole thread, outside the form
    // they name (`ask-body/AskBody.tsx`, c-fixes row 12), so a control is looked for by the form
    // it sends as well as inside it.
    const form = formRef.current;
    const named = (selector: string): HTMLElement | null =>
      form?.querySelector<HTMLElement>(selector) ??
      (form !== null && form.id !== ""
        ? document.querySelector<HTMLElement>(`${selector}[form="${form.id}"]`)
        : null);
    // A form that asks for a reason was refused into that state, so its box is where the reader
    // reads what Dispatch wrote and adds to it; a question's form stands for its Answer.
    const wantsBox = reasonRequired || (pressed !== null && !pressed.matches('[type="submit"]'));
    const control =
      pressed?.isConnected === true
        ? pressed
        : named(wantsBox ? "[data-ask-answer]" : '[type="submit"]');
    if (control?.matches(":disabled") === false) control.focus();
  }, [formRef, formRefusal, pending, reasonRequired, takeFormRefusalFocus]);
  return [formRef, trackForm];
}
