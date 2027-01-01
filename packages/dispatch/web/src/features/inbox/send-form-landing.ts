import { createContext, useCallback, useContext, useLayoutEffect, useRef } from "react";

import {
  causedByReader,
  focusableIn,
  focusLost,
  focusOwnStop,
  landFirstInSight,
  type WritePress,
} from "../../components/focus-place";
import { takesText } from "../shell/keymap";
import { answerFormOf } from "./answer-form-element";
import { sendsFromFocus } from "./ask-card";
import type { AskPress } from "./ask-writes";
import { LIST_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";

export interface RowLanding {
  readonly list: HTMLElement;
  readonly ordinal: number;
  readonly row: Element;
  readonly stop: HTMLElement | null;
}

export interface InboxOwnSend {
  readonly canLand: (form: HTMLFormElement) => boolean;
  readonly settling: (press: AskPress) => boolean;
  readonly onAskSendStart: (press: AskPress, takesRow: boolean) => void;
  readonly onAskSendRefused: (press: AskPress) => void;
  readonly onAskSendLanded: (press: AskPress, readBack: Promise<void>) => void;
  readonly onAskSendHandedOn: (press: AskPress) => void;
  readonly composerHold: (thread: string) => WritePress | undefined;
  readonly viewStop: () => HTMLElement | null;
  readonly landOnceRowLeaves: (landing: RowLanding) => void;
}

export const InboxOwnSendContext = createContext<InboxOwnSend | null>(null);

export function useInboxComposerHold(thread: string | undefined): WritePress | undefined {
  const host = useContext(InboxOwnSendContext);
  return thread === undefined ? undefined : host?.composerHold(thread);
}

export function placeAmongRows(list: Element | null, row: Element | null): number {
  return list === null || row === null ? -1 : [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
}

export function landAmongRows(
  remaining: readonly HTMLElement[],
  ordinal: number,
  stops: "controls" | "rows"
): HTMLElement | null {
  const next = remaining[ordinal];
  const earlier = remaining.slice(0, ordinal).reverse();
  const walk = next === undefined ? earlier : [next, ...earlier];
  const candidates =
    stops === "rows"
      ? walk
      : walk.flatMap((candidate) => {
          const controls = focusableIn(candidate).filter(
            (control) =>
              !takesText(control) && !sendsFromFocus(control.closest("[data-ask-card]"), control)
          );
          return candidate === next ? controls : controls.reverse();
        });
  return landFirstInSight(candidates);
}

export function landWhereRowStood(
  list: HTMLElement,
  ordinal: number,
  stops: "controls" | "rows"
): void {
  if (ordinal < 0) {
    focusOwnStop(list);
    return;
  }
  const remaining = [...list.querySelectorAll<HTMLElement>(ROW_SELECTOR)];
  if (landAmongRows(remaining, ordinal, stops) === null) focusOwnStop(list);
}

export function focusEmptyList(list: HTMLElement | null, readerLoss: boolean): void {
  if (list !== null && focusLost() && readerLoss && list.querySelector(ROW_SELECTOR) === null) {
    focusOwnStop(list);
  }
}

function landAfterOwnSend(
  form: HTMLElement,
  oldOrdinal: number | undefined,
  { landOnceRowLeaves, viewStop }: InboxOwnSend
): void {
  const lost = document.activeElement;
  if (lost === null || answerFormOf(lost) !== form || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  if (row === null) {
    queueMicrotask(() => {
      if (!focusLost()) return;
      const stop = viewStop();
      if (stop?.matches(`[${LIST_ATTRIBUTE}]`)) focusEmptyList(stop, true);
      else stop?.focus({ preventScroll: true });
    });
    return;
  }
  const list = row.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (list === null) return;
  const ordinal = oldOrdinal ?? placeAmongRows(list, row);
  const stop = form.parentElement?.closest<HTMLElement>("[tabindex]") ?? null;
  queueMicrotask(() => {
    if (!focusLost()) return;
    if (row.isConnected) {
      stop?.focus({ preventScroll: true });
      landOnceRowLeaves({ list, ordinal, row, stop });
      return;
    }
    if (list.isConnected) landWhereRowStood(list, ordinal, "controls");
  });
}

export function useSendFormRef({
  onAttach,
  onOtherRemoval,
}: {
  onAttach?: (form: HTMLFormElement) => void;
  onOtherRemoval?: (form: HTMLFormElement) => void;
} = {}) {
  const host = useContext(InboxOwnSendContext);
  const formRef = useRef<HTMLFormElement>(null);
  const ordinal = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    const form = formRef.current;
    if (form === null || answerFormOf(document.activeElement) !== form) return;
    const row = form.closest(ROW_SELECTOR);
    if (row === null) return;
    const list = row.closest(`[${LIST_ATTRIBUTE}]`);
    if (list !== null) ordinal.current = placeAmongRows(list, row);
  });
  const latest = useRef({ host, onAttach, onOtherRemoval });
  latest.current = { host, onAttach, onOtherRemoval };
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return;
    latest.current.onAttach?.(form);
    return () => {
      const { host, onOtherRemoval } = latest.current;
      if (host?.canLand(form)) {
        landAfterOwnSend(form, ordinal.current, host);
      } else {
        onOtherRemoval?.(form);
      }
      formRef.current = null;
      ordinal.current = undefined;
    };
  }, []);
  return [formRef, track] as const;
}
