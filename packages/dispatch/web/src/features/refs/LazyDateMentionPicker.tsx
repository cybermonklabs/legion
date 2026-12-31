import {
  type ComponentProps,
  type ReactNode,
  useEffectEvent,
  useLayoutEffect,
  useState,
} from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import type { DateMentionPicker } from "./DateMentionPicker";
import { importDateMentionPicker } from "./date-mention-picker-loader";

export type { OpenDateMention } from "./DateMentionPicker";

let loadedPicker: typeof DateMentionPicker | undefined;

export function LazyDateMentionPicker({
  request,
  onClose,
}: ComponentProps<typeof DateMentionPicker>): ReactNode {
  const [Picker, setPicker] = useState(() => loadedPicker);
  const closePending = useEffectEvent((restore: boolean) => {
    onClose();
    if (!restore || request.keepFocus) return;
    if (request.restoreFocus !== undefined) request.restoreFocus();
    else if (request.focus?.isConnected) request.focus.focus({ preventScroll: true });
  });

  useLayoutEffect(() => {
    if (Picker !== undefined) return;
    const { focus, keepFocus } = request;
    const ownerDocument = focus?.ownerDocument ?? document;
    const ownsFocus = () => focus !== null && ownerDocument.activeElement === focus;
    const abort = new AbortController();
    const dismiss = (restore: boolean) => {
      abort.abort();
      closePending(restore);
    };
    focus?.addEventListener("blur", () => dismiss(false), { signal: abort.signal });
    ownerDocument.addEventListener(
      "keydown",
      (event) => {
        if (event.target !== focus || !ownsFocus() || inputMethodKey(event)) return;
        const cancelKey = event.key === "Escape";
        if (!cancelKey && event.key !== "Enter") return;
        if (!keepFocus) {
          event.preventDefault();
          event.stopPropagation();
        }
        if (cancelKey) dismiss(true);
      },
      { capture: true, signal: abort.signal }
    );
    void importDateMentionPicker().then(
      ({ DateMentionPicker }) => {
        loadedPicker = DateMentionPicker;
        if (abort.signal.aborted) return;
        if (keepFocus || ownsFocus()) setPicker(() => DateMentionPicker);
        else dismiss(false);
      },
      () => {
        if (!abort.signal.aborted) dismiss(ownsFocus());
      }
    );
    return () => abort.abort();
  }, [Picker, request]);
  return Picker === undefined ? null : <Picker request={request} onClose={onClose} />;
}
