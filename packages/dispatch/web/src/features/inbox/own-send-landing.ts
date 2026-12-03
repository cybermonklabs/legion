import { createContext, useCallback, useContext, useLayoutEffect, useRef } from "react";

import {
  causedByReader,
  focusableIn,
  focusLost,
  focusOwnStop,
  landFirstInSight,
} from "../../components/focus-place";
import { takesText } from "../shell/keymap";
import { INBOX_PANE_SELECTOR, LIST_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";

export const InboxOwnSendContext = createContext<{
  readonly canLand?: (form: HTMLFormElement) => boolean;
  readonly onAskSendStart?: (id: string, press: object) => void;
  readonly onAskSendRefused?: (id: string, press: object) => void;
  readonly onAskSendLanded: (id: string, press: object, readBack: Promise<void>) => void;
  readonly landInColumn?: () => void;
} | null>(null);

export function isInboxSendForm(form: Element): boolean {
  return form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null;
}

/** Use the list's old ordinal to find the row after the commit. For a column, let Inbox wait
 * for the replacement pane. A focus already placed elsewhere is never taken back. */
function landAfterOwnSend(
  form: HTMLElement,
  landInColumn: (() => void) | undefined,
  oldOrdinal: number | undefined
): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost) || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  const list = row?.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (row === null || list == null) {
    if (form.closest(INBOX_PANE_SELECTOR) !== null) landInColumn?.();
    return;
  }
  const ordinal = oldOrdinal ?? [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
  const own = form.parentElement?.closest<HTMLElement>("[tabindex]");
  queueMicrotask(() => {
    if (!focusLost()) return;
    if (row.isConnected) {
      own?.focus({ preventScroll: true });
      return;
    }
    if (!list.isConnected) return;
    const remaining = [...list.querySelectorAll(ROW_SELECTOR)];
    const next = remaining[ordinal];
    const earlier = remaining.slice(0, ordinal).reverse();
    const candidates = [...(next === undefined ? earlier : [next, ...earlier])].flatMap(
      (candidate) => {
        const controls = focusableIn(candidate).filter((control) => !takesText(control));
        return candidate === next ? controls : controls.reverse();
      }
    );
    if (!landFirstInSight(candidates)) focusOwnStop(list);
  });
}

/** The ref detaches before the form disappears. Changing callbacks must not detach it. */
export function useSendFormRef({
  landed,
  onAttach,
  onOtherRemoval,
}: {
  landed: () => boolean;
  onAttach?: (form: HTMLFormElement) => void;
  onOtherRemoval?: (form: HTMLFormElement) => void;
}) {
  const host = useContext(InboxOwnSendContext);
  const formRef = useRef<HTMLFormElement>(null);
  const ordinal = useRef<number | undefined>(undefined);
  // Ref cleanup can run after React has already removed an earlier sibling from the list.
  useLayoutEffect(() => {
    const form = formRef.current;
    if (!form?.contains(document.activeElement)) return;
    const row = form.closest(ROW_SELECTOR);
    if (row === null) return;
    const list = row.closest(`[${LIST_ATTRIBUTE}]`);
    if (list !== null) ordinal.current = [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
  });
  const latest = useRef({ landed, host, onAttach, onOtherRemoval });
  latest.current = { landed, host, onAttach, onOtherRemoval };
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return;
    latest.current.onAttach?.(form);
    return () => {
      const { landed, host, onOtherRemoval } = latest.current;
      if (landed() && (host?.canLand?.(form) ?? true)) {
        landAfterOwnSend(form, host?.landInColumn, ordinal.current);
      } else {
        onOtherRemoval?.(form);
      }
      formRef.current = null;
      ordinal.current = undefined;
    };
  }, []);
  return [formRef, track] as const;
}
