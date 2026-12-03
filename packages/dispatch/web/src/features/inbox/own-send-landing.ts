import { createContext, useCallback, useContext, useRef } from "react";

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
  readonly onReplied: (id: string, readBack: PromiseLike<unknown>) => void;
  readonly landInColumn?: () => void;
} | null>(null);

export function isInboxSendForm(form: Element): boolean {
  return form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null;
}

/** A successful Send's form calls this before React removes it. Remember the list's controls
 * while it still has that row. For a column, leave the landing to the Inbox, which knows when
 * its selection has settled. A focus already placed elsewhere is never taken back. */
export function landAfterOwnSend(form: HTMLElement, landInColumn?: () => void): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost) || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  const list = row?.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (row === null || list == null) {
    if (form.closest(INBOX_PANE_SELECTOR) !== null) landInColumn?.();
    return;
  }
  const controls = focusableIn(list).filter((control) => !row.contains(control));
  const after = controls.find(
    (control) =>
      control.closest(ROW_SELECTOR) !== null &&
      !takesText(control) &&
      (row.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
  );
  const before = controls
    .filter((control) => row.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_PRECEDING)
    .reverse();
  const own = form.parentElement?.closest<HTMLElement>("[tabindex]");
  queueMicrotask(() => {
    if (!focusLost()) return;
    if (row.isConnected) {
      own?.focus({ preventScroll: true });
      return;
    }
    const candidates = (after === undefined ? before : [after, ...before]).filter(
      (control) => control.isConnected && !takesText(control)
    );
    if (!landFirstInSight(candidates) && list.isConnected) focusOwnStop(list);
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
  const landInColumn = useContext(InboxOwnSendContext)?.landInColumn;
  const formRef = useRef<HTMLFormElement>(null);
  const latest = useRef({ landed, landInColumn, onAttach, onOtherRemoval });
  latest.current = { landed, landInColumn, onAttach, onOtherRemoval };
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return;
    latest.current.onAttach?.(form);
    return () => {
      const { landed, landInColumn, onOtherRemoval } = latest.current;
      if (landed()) landAfterOwnSend(form, landInColumn);
      else onOtherRemoval?.(form);
      formRef.current = null;
    };
  }, []);
  return [formRef, track] as const;
}
