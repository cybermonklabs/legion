import { createContext, useContext, useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import {
  causedByReader,
  focusLost,
  pressMadeIn,
  pressOfWrite,
  useFocusLossOwner,
} from "../../components/focus-place";
import { ROW_SELECTOR } from "../../components/row-marker";
import { pressStillReaders } from "../writes/write-store";
import { answerFormOf } from "./answer-form-element";
import { useSendFormRef } from "./own-send-landing";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";

export const InboxItemFocusContext = createContext(false);

function focusableAroundCard(form: HTMLElement): HTMLElement | null {
  const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
  return (
    card.querySelector<HTMLElement>(`:scope > ${PANE_SCROLLER_SELECTOR}`) ??
    card.parentElement?.closest<HTMLElement>("[tabindex]") ??
    null
  );
}

export function handOffPlace(form: HTMLElement): HTMLElement | null {
  const place = focusableAroundCard(form);
  return place?.matches(`${ROW_SELECTOR}, ${PANE_SCROLLER_SELECTOR}`) === true ? place : null;
}

export function handOffFocus(form: HTMLElement, byReader = false): void {
  const lost = document.activeElement;
  if (lost === null || answerFormOf(lost) !== form) return;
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
    if (
      stillLost &&
      place.isConnected &&
      (place.closest(shown) !== null || place.querySelector(shown) !== null)
    ) {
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
  ownRefusedPressLanding: () => boolean;
  pending: boolean;
  takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
}

export function useAnswerFormFocus({
  closedByReader,
  formRefusal,
  onFormAttached,
  ownRefusedPressLanding,
  pending,
  takeFormRefusalFocus,
}: AnswerFormFocusOptions): AnswerForm {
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
  useFocusLossOwner(formRef, () => {
    if (!ownRefusedPressLanding()) return false;
    const submit = formRef.current?.querySelector<HTMLElement>('[type="submit"]') ?? null;
    if (submit === null || submit.matches(":disabled")) return false;
    submit.focus();
    return document.activeElement === submit;
  });
  useEffect(() => {
    if (pending) return;
    const pressed = handedOffFrom.current;
    handedOffFrom.current = null;
    if (formRefusal === null || !takeFormRefusalFocus(formRef.current, pressed !== null)) return;
    if (pressed === null && answerFormOf(document.activeElement) === formRef.current) return;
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
