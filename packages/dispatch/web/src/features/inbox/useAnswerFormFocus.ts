import { useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import { focusLost } from "../../components/focus-place";
import { ROW_SELECTOR } from "../../components/row-marker";
import { formOwnsControl, useSendFormRef } from "./own-send-landing";
import { PANE_SCROLLER_SELECTOR } from "./reading-view-landing";

/** The form's nearest focusable ancestor outside the ask's card, else null. The card itself - its
 *  article, or the ask body where no card stands around it - takes the focus of a press on its
 *  own text (`tabIndex` -1, the card in hand), and the form's leaving can take it off the page
 *  too, as an answer that lands swaps the card for its record: so the search starts past the
 *  card. */
function focusableAroundCard(form: HTMLElement): HTMLElement | null {
  const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
  return card.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
}

/** Where the focus goes from a form whose control leaves or disables under it: the nearest
 *  focusable ancestor outside the ask's card (`focusableAroundCard`), where that is part of the
 *  ask's own item - in the Inbox's list layout the ask's own row (`ROW_SELECTOR`), so the focus
 *  goes to no other row, and in the reading column the column's own focus stop
 *  (`PANE_SCROLLER_SELECTOR`) - else null. Any other ancestor holds more than the ask, as the
 *  Dashboard's main content does, and takes no focus; the module doc of
 *  `components/focus-place.ts` states the rule. */
export function handOffPlace(form: HTMLElement): HTMLElement | null {
  const place = focusableAroundCard(form);
  return place?.matches(`${ROW_SELECTOR}, ${PANE_SCROLLER_SELECTOR}`) === true ? place : null;
}

/** A reader-owned close (`byReader`) immediately moves keyboard focus to the nearest focusable
 *  ancestor outside the card. Other losses use the same ask's row or column stop only while the
 *  focus remains lost, rechecking the column's ask after commit and keeping body focus without a
 *  suitable place (see `components/focus-place.ts`). */
export function handOffFocus(form: HTMLElement, byReader = false): void {
  const lost = document.activeElement;
  if (lost === null || !formOwnsControl(form, lost)) return;
  const place = byReader ? focusableAroundCard(form) : handOffPlace(form);
  if (place === null) return;
  if (byReader || !place.matches(PANE_SCROLLER_SELECTOR)) {
    place.focus({ preventScroll: true });
    return;
  }
  const id = CSS.escape(form.getAttribute("data-ask-answer-form") ?? "");
  const shown = `[data-ask-card="${id}"], [data-ask-record="${id}"]`;
  queueMicrotask(() => {
    const stillLost = document.activeElement === lost || focusLost();
    if (stillLost && place.isConnected && place.querySelector(shown) !== null) {
      place.focus({ preventScroll: true });
    }
  });
}

/** The answer form as the ask body (`ask-body/AskBody.tsx`) holds it: the form while it is in the
 *  page, and the callback ref that the body puts on its `<form>`. */
export type AnswerForm = [
  formRef: { current: HTMLFormElement | null },
  trackForm: (form: HTMLFormElement | null) => (() => void) | undefined,
];

interface AnswerFormFocusOptions {
  /** Whether the reader's own act closes the form in the render last drawn (`useAskAnswerForm`'s
   *  `closedByReader`): the form's going then keeps the reader's landing (`handOffFocus`). */
  closedByReader: { readonly current: boolean };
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
  /** Whether this card gives the focus that the kept refusal owes (`useAskAnswerForm`): true
   *  once, and only while the focus is free for the form given. */
  takeFormRefusalFocus: (root: Element | null) => boolean;
}

/**
 * Where the focus goes as the answer form of the ask body changes under it: the form, and the
 * form's callback ref, which the body puts on its `<form>`. A form that the reader's own Inbox
 * Send took away hands off through `useSendFormRef` (`own-send-landing.ts`). The focus leaves
 * any other vanishing form for the ask's own row or the reading column's stop (`handOffPlace`),
 * leaves a control that disables itself under it the same way, and comes back to the pressed
 * control after a refusal of the form. Where neither holds the form, it stays on the body, save
 * where the reader's own act closed the form (`closedByReader`), which lands on the nearest
 * focusable ancestor outside the ask's card.
 */
export function useAnswerFormFocus({
  closedByReader,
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
  // which moves the focus to the ask's own row, or to the reading column's focus stop while the
  // column still shows the ask, with no scroll, and leaves it on the body anywhere else; a close
  // of the reader's own (`closedByReader`) keeps the landing on the nearest focusable ancestor
  // outside the ask's card (`handOffFocus`), read as the form goes from the ref its host wrote in
  // the render that takes it away.
  // React detaches a ref before removing its node, so the form is still in the document when this
  // cleanup runs. The form is also kept in `formRef` for the disabled-control hand-off below. The
  // callback is stable across renders: React re-runs a changed callback ref's cleanup on every
  // commit, and that cleanup can move focus.
  // A control that disables itself under the reader's focus - Ask back instead while a picture
  // pasted or dropped into the box is still uploading, the one control the form disables
  // natively - would have the browser drop focus to the document body (in the
  // Inbox, out of the row, which then lets the row go) with nothing the body could act on
  // afterwards; the same hand-off as a vanishing form, from the commit that disables it, before
  // the browser looks, and none where the form stands in no row and no reading column. While the
  // form refuses a press (`refusing`, `useAskAnswerForm`), its controls are `aria-disabled`, not
  // `disabled`, so this moves no focus then. The control it took the focus from is kept for a
  // refusal of the form, below.
  const [formRef, trackForm] = useSendFormRef({
    onAttach: onFormAttached,
    onOtherRemoval: (form) => handOffFocus(form, closedByReader.current),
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
  // Dispatch's refusal of the card's Approve for the form of The Spec (`formRefusal`) is an
  // answer the reader acts on in this form, so the focus is on the control they pressed once the
  // refusal shows. The form holds its controls while the answer is out (`refusing`), and a held
  // control keeps the focus, so a focus still inside the form stays where it is: on the pressed
  // control, or where the reader moved it in the form. A control that disabled itself under the
  // focus meanwhile gets the focus back once it is enabled again. The refusal picks Request
  // changes and fills the reason that pick requires (`reasonRequired`), so a body drawn again
  // after the press - the host took the card that wrote out of the page - holds no pressed
  // control and takes the focus the press owes onto that reason's box; so does a pressed control
  // no longer in the page. Only the card the reader pressed gives that focus, once - or, where
  // its host took that card out of the page, a card drawn in its place after the press - and
  // only while the focus is free for the form: inside it, or, while the reader has not moved it
  // out of the form since the press, on the body, on an element that holds the form, or where
  // the hand-off above put it (`takeFormRefusalFocus`). A reader who moved it elsewhere keeps it
  // there, and so does a focus on the body once they had moved, which a live update that took
  // away the control they moved to left there. Another card of the same ask on the page shows
  // the refusal and takes no focus. An answer that lands leaves the focus where the hand-off put
  // it, as every answered form does.
  useEffect(() => {
    // The refusal's shared pick lands in a layout effect. Keep its one focus grant until the
    // next commit draws the required reason field, rather than spending it on the old controls.
    if (pending || (formRefusal !== null && !reasonRequired)) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current)) return;
    if (
      pressed === null &&
      formRef.current !== null &&
      formOwnsControl(formRef.current, document.activeElement)
    )
      return;
    // The card stands the controls that send the box under its whole thread, outside the form
    // they name (`ask-body/AskBody.tsx`, c-fixes row 12), so a control is looked for by the form
    // it sends as well as inside it.
    const form = formRef.current;
    const named = (selector: string): HTMLElement | null =>
      form?.querySelector<HTMLElement>(selector) ??
      (form !== null && form.id !== ""
        ? document.querySelector<HTMLElement>(`${selector}[form="${form.id}"]`)
        : null);
    // The guard above leaves only a form refused into asking for a reason: its box is where the
    // reader reads what Dispatch wrote and adds to it.
    const control = pressed?.isConnected === true ? pressed : named("[data-ask-answer]");
    if (control?.matches(":disabled") === false) control.focus();
  }, [formRef, formRefusal, pending, reasonRequired, takeFormRefusalFocus]);
  return [formRef, trackForm];
}
