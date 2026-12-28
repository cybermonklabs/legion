import { createContext, useContext, useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import {
  causedByReader,
  focusableIn,
  focusLost,
  landFirstInSight,
  pressMadeIn,
  pressOfWrite,
  returnFromPlaceOf,
} from "../../components/focus-place";
import { ROW_SELECTOR } from "../../components/row-marker";
import { takesText } from "../shell/keymap";
import { pressStillReaders } from "../writes/write-store";
import { answerFormOf } from "./answer-form-element";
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

function landBeside(form: HTMLElement, lost: Element): (() => void) | undefined {
  if (!(lost instanceof HTMLElement)) return undefined;
  const row = form.closest(ROW_SELECTOR);
  const rows = [row?.nextElementSibling, row?.previousElementSibling];
  const toNearest = returnFromPlaceOf(lost);
  return () => {
    if (row?.isConnected === true) return;
    const controls = rows.flatMap((each) =>
      each?.isConnected === true ? focusableIn(each).filter((control) => !takesText(control)) : []
    );
    if (landFirstInSight(controls) === null) toNearest();
  };
}

export function handOffFocus(form: HTMLElement, byReader = false): void {
  const lost = document.activeElement;
  if (lost !== null && answerFormOf(lost) === form) handOffFrom(form, lost, byReader);
}

export function handOffFrom(form: HTMLElement, lost: Element, byReader: boolean): void {
  const own =
    byReader ||
    (handOffPlace(form) === null && causedByReader(lost) && pressStillReaders(pressOfWrite()));
  const place = own ? focusableAroundCard(form) : handOffPlace(form);
  if (place === null) return;
  const id = CSS.escape(form.getAttribute("data-ask-answer-form") ?? "");
  const shown = `[data-ask-card="${id}"], [data-ask-record="${id}"]`;
  if (own || !place.matches(PANE_SCROLLER_SELECTOR)) {
    const beside = place.matches("main") ? landBeside(form, lost) : undefined;
    place.focus({ preventScroll: true });
    if (beside === undefined) return;
    queueMicrotask(() => {
      const stays = form.isConnected || place.querySelector(shown) !== null;
      if (!stays && document.activeElement === place) beside();
    });
    return;
  }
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

export function useAnswerFormFocus({
  closedByReader,
  formRefusal,
  onFormAttached,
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
