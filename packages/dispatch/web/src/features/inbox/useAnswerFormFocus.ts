import { createContext, useContext, useEffect, useLayoutEffect, useRef } from "react";

import type { ApiError } from "../../api/client";
import {
  afterSavesOfPage,
  causedByReader,
  focusableIn,
  focusLost,
  focusNoScroll,
  landFirstInSight,
  pressMadeIn,
  pressOfWrite,
  returnFromPlaceOf,
} from "../../components/focus-place";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { ROW_SELECTOR } from "../../components/row-marker";
import { takesText } from "../../hooks/keymap";
import { pressStillReaders } from "../writes/write-store";
import { answerFormOf } from "./answer-form-element";
import { useSendFormRef } from "./send-form-landing";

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

function controlsIn(place: Element | null | undefined): HTMLElement[] {
  if (place?.isConnected !== true) return [];
  return focusableIn(place).filter((control) => !takesText(control));
}

function landWithQuestion(form: HTMLElement, lost: HTMLElement, main: HTMLElement, shown: string) {
  const row = form.closest(ROW_SELECTOR);
  const beside = [row?.nextElementSibling, row?.previousElementSibling];
  const toNearest = returnFromPlaceOf(lost);
  const card = () => (form.isConnected ? form : main.querySelector(shown));
  const acts = new AbortController();
  const land = () => {
    const acted = acts.signal.aborted;
    acts.abort();
    if (acted || document.activeElement !== main) return;
    const own = controlsIn(card());
    if (landFirstInSight(own) !== null || own.some(focusNoScroll)) return;
    if (landFirstInSight(beside.flatMap(controlsIn)) === null) toNearest();
  };
  queueMicrotask(() => {
    if (card() === null) {
      land();
      return;
    }
    for (const act of ["keydown", "pointerdown"]) {
      window.addEventListener(act, () => acts.abort(), { capture: true, signal: acts.signal });
    }
    afterSavesOfPage(land);
  });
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
    if (place.matches("main") && lost instanceof HTMLElement) {
      landWithQuestion(form, lost, place, shown);
    }
    place.focus({ preventScroll: true });
    return;
  }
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
  pending: boolean;
  sendDrawn: boolean;
  takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
}

export function useAnswerFormFocus({
  closedByReader,
  formRefusal,
  onFormAttached,
  pending,
  sendDrawn,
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
    if (formRefusal === null || !sendDrawn) return;
    if (!takeFormRefusalFocus(formRef.current, pressed !== null)) return;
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
  }, [formRef, formRefusal, pending, sendDrawn, takeFormRefusalFocus]);
  return [formRef, trackForm];
}
