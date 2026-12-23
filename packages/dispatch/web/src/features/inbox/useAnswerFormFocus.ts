import { useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import { focusLost, movePageFocus } from "../../components/focus-place";
import { ROW_SELECTOR } from "../../components/row-marker";
import { useSendFormRef } from "./own-send-landing";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";

function focusableAroundCard(form: HTMLElement): HTMLElement | null {
  const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
  return card.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
}

export function handOffPlace(form: HTMLElement): HTMLElement | null {
  const place = focusableAroundCard(form);
  return place?.matches(`${ROW_SELECTOR}, ${PANE_SCROLLER_SELECTOR}`) === true ? place : null;
}

export function handOffFocus(form: HTMLElement, byReader = false): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost)) return;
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

export type AnswerForm = [
  formRef: { current: HTMLFormElement | null },
  trackForm: (form: HTMLFormElement | null) => (() => void) | undefined,
];

interface AnswerFormFocusOptions {
  closedByReader: { readonly current: boolean };
  formRefusal: ApiError | null;
  onFormAttached: (form: HTMLFormElement) => void;
  pending: boolean;
  takeFormRefusalFocus: (root: Element | null) => boolean;
}

export function useAnswerFormFocus({
  closedByReader,
  formRefusal,
  onFormAttached,
  pending,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
  const [formRef, trackForm] = useSendFormRef({
    onAttach: onFormAttached,
    onOtherRemoval: (form) => handOffFocus(form, closedByReader.current),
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
    if (control?.matches(":disabled") === false) movePageFocus(control);
  }, [formRef, formRefusal, pending, takeFormRefusalFocus]);
  return [formRef, trackForm];
}
