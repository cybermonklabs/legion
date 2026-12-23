import { createContext, useContext, useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import { causedByReader, focusLost, pressMadeIn, pressOfWrite } from "../../components/focus-place";
import { ROW_SELECTOR } from "../../components/row-marker";
import { pressStillReaders } from "../writes/write-store";
import { useSendFormRef } from "./own-send-landing";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";

export const InboxItemFocusContext = createContext(false);

function focusableAroundCard(form: HTMLElement): HTMLElement | null {
  const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
  return card.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
}

export function handOffPlace(form: HTMLElement): HTMLElement | null {
  const place = focusableAroundCard(form);
  return place?.matches(`${ROW_SELECTOR}, ${PANE_SCROLLER_SELECTOR}`) === true ? place : null;
}

/** A reader-owned close (`byReader`) immediately moves keyboard focus to the nearest focusable
 *  ancestor outside the card. So does, where the ask's own item takes no focus (`handOffPlace`), a
 *  loss that a press of the reader's still owns: its write is out, or ended made or maybe made
 *  (`pressStillReaders`), and the focus was on what that press put it on (`causedByReader`).
 *  Other losses use the same ask's row or column stop only while the focus remains lost,
 *  rechecking the column's ask after commit and keeping body focus without a suitable place (see
 *  `components/focus-place.ts`). */
export function handOffFocus(form: HTMLElement, byReader = false): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost)) return;
  const own =
    byReader ||
    (handOffPlace(form) === null && causedByReader(lost) && pressStillReaders(pressOfWrite()));
  const place = own ? focusableAroundCard(form) : handOffPlace(form);
  if (place === null) return;
  if (own || !place.matches(PANE_SCROLLER_SELECTOR)) {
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

export type AnswerForm = [
  formRef: { current: HTMLFormElement | null },
  trackForm: (form: HTMLFormElement | null) => (() => void) | undefined,
];

interface AnswerFormFocusOptions {
  closedByReader: { readonly current: boolean };
  formRefusal: ApiError | null;
  onFormAttached: (form: HTMLFormElement) => void;
  pending: boolean;
  takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
}

/**
 * Where the focus goes as the answer form of the ask body changes under it: the form, and the
 * form's callback ref, which the body puts on its `<form>`. A form that the reader's own Inbox
 * Send took away hands off through `useSendFormRef` (`own-send-landing.ts`). The focus leaves
 * any other vanishing form for the ask's own row or the reading column's stop (`handOffPlace`),
 * leaves a control that disables itself under it the same way, and comes back to the pressed
 * control after a refusal of the form. Where neither holds the form, it stays on the body, save
 * where the reader's own act closed the form (`closedByReader`), or a press of theirs still owns
 * the loss (`handOffFocus`), which lands on the nearest focusable ancestor outside the ask's card.
 */
export function useAnswerFormFocus({
  closedByReader,
  formRefusal,
  onFormAttached,
  pending,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
  // The form's callback ref (`useSendFormRef`). When the form leaves while a control inside it
  // has focus - the body swapping to its record once the ask is answered, or resolved elsewhere -
  // its cleanup runs without any event: a form that the reader's own Inbox Send took away hands
  // off through `useSendFormRef` (`own-send-landing.ts`). Inside the Inbox, another removal that
  // a press inside the form made is the Inbox's to place, from the item (`InboxItemFocusContext`,
  // `useInboxHandOff`). Any other removal moves the focus to the ask's own row, or to the reading
  // column's focus stop while it still shows the ask, with no scroll, and leaves it on the body
  // anywhere else. A close of the reader's own (`closedByReader`), and a loss a press of theirs
  // still owns, keep the landing on the nearest focusable ancestor outside the ask's card
  // (`handOffFocus`), read as the form goes from the ref its host wrote in the render that takes
  // it away.
  // React detaches a ref before removing its node, so the form is still in the document when this
  // cleanup runs. The form is also kept in `formRef` for the disabled-control hand-off below. The
  // callback is stable across renders: React re-runs a changed callback ref's cleanup on every
  // commit, and that cleanup can move focus.
  // A control that disables itself under the reader's focus - Ask back instead while a picture
  // pasted or dropped into the box is still uploading, the one control the form disables
  // natively - uses the same hand-off, before the browser drops its focus. A control held with
  // `aria-disabled` keeps focus. Remember which control lost focus so a form refusal can restore
  // it below.
  const inboxOwnsItemFocus = useContext(InboxItemFocusContext);
  const [formRef, trackForm] = useSendFormRef({
    onAttach: onFormAttached,
    onOtherRemoval: (form) => {
      if (!inboxOwnsItemFocus || !pressMadeIn(form)) {
        handOffFocus(form, closedByReader.current);
      }
    },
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
  useEffect(() => {
    if (pending) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current, pressed !== null)) return;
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
