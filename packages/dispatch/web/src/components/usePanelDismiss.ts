import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { dialogOpenWithin } from "../features/shell/useDialog";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { closeUnderDialogs, type HoldPanel } from "./panel-nesting";

export interface PanelDismissOptions {
  /** Closing the panel, which is the host's state: the hook never holds `open` of its own. */
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  /** The panel itself; a pointer press inside it is not an outside press. */
  readonly panelRef: RefObject<HTMLElement | null>;
  /** The control that opens the panel: a press on it is not an outside press either, and
   *  Escape puts the focus back on it. */
  readonly triggerRef: RefObject<HTMLElement | null>;
}

/**
 * How a small popover panel - the context ring's and a phone reading view's More - is dismissed:
 * Escape closes it wherever the focus is and puts the focus back on its trigger, and a pointer
 * press outside both the panel and its trigger closes it too.
 * While the panel stands open Escape is the panel's, not the view's behind it, so the handler
 * stops the event there.
 *
 * A panel opened from a control inside it - the shared list of a Snooze among More's controls -
 * is portalled to the body (`AnchoredPanel`), outside this panel's element, and a press there is
 * no press outside this panel: the reader picking a value is still in the panel they picked it
 * from. The hook answers what counts such a panel (`HoldPanel`), which the host hands the
 * controls that open one (`EnclosingPanel`). Escape in that panel is that panel's own, which stops
 * it before it reaches this one.
 *
 * A dialog follows the rule of every shared panel (`closeUnderDialogs`). One that opens from
 * outside the panel - the search bar `$mod+k` opens - closes the panel first, and the focus the
 * panel or a panel it holds had goes to its trigger, which is where the dialog gives it back: left
 * open, the panel would take the dialog's Escape. One drawn inside the panel - Request changes
 * among More's controls - keeps it open, and while it stands open Escape is the dialog's
 * (`dialogOpenWithin`): it closes the dialog, and the panel stays open behind it.
 *
 * The listeners are only attached while `open`, so a closed panel costs nothing.
 */
export function usePanelDismiss({
  onOpenChange,
  open,
  panelRef,
  triggerRef,
}: PanelDismissOptions): HoldPanel {
  // The panels opened from inside this one that stand open now, each counted by `hold`.
  const [inner] = useState(() => new Set<HTMLElement>());
  const hold = useCallback<HoldPanel>(
    (panel) => {
      inner.add(panel);
      return () => {
        inner.delete(panel);
      };
    },
    [inner]
  );
  // Read the host's newest close when a dialog opens without registering the panel again
  // whenever the host supplies a new callback.
  const close = useRef(onOpenChange);
  close.current = onOpenChange;
  // A dialog that opens while the panel is open closes it unless it is the panel's own, heard in
  // the layout phase of the commit that opens it, before it reads where the focus is.
  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (!open || panel === null) return;
    return closeUnderDialogs(panel, triggerRef, inner, () => close.current(false));
  }, [inner, open, panelRef, triggerRef]);
  useEffect(() => {
    if (!open) return;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      if (event.key !== "Escape") return;
      // A dialog drawn inside the panel, or inside a panel it holds, stands in front of it: the
      // key is the dialog's, wherever the focus is.
      if (dialogOpenWithin([panelRef.current, ...inner])) return;
      // The panel is what Escape acts on while it stands open, not the view behind it.
      event.stopPropagation();
      onOpenChange(false);
      triggerRef.current?.focus();
    };
    const closeOnOutsidePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (triggerRef.current?.contains(target) || panelRef.current?.contains(target)) return;
      for (const held of inner) if (held.contains(target)) return;
      onOpenChange(false);
    };
    document.addEventListener("keydown", closeOnEscape);
    document.addEventListener("pointerdown", closeOnOutsidePointerDown);
    return () => {
      document.removeEventListener("keydown", closeOnEscape);
      document.removeEventListener("pointerdown", closeOnOutsidePointerDown);
    };
  }, [inner, onOpenChange, open, panelRef, triggerRef]);
  return hold;
}

/** An open inline choice list takes Escape before its containing panel. */
export function useInlinePanelEscape(
  panel: RefObject<HTMLElement | null>,
  open: boolean,
  close: () => void
): void {
  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      if (!(event.target instanceof Node) || !panel.current?.contains(event.target)) return;
      event.preventDefault();
      event.stopPropagation();
      close();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [close, open, panel]);
}

/** Move focus from a panel that opened before its lazy controls arrived, unless the reader moved it. */
export function useLazyPanelFocus(root: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    if (root.current?.closest('[role="dialog"]') === document.activeElement) {
      root.current?.querySelector("button")?.focus();
    }
  }, [root]);
}
