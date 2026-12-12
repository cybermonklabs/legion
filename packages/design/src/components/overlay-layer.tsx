import { createContext, type ReactNode, useCallback, useContext, useRef } from "react";
import { DIALOG_RETURN_ATTRIBUTE } from "../shell/useDialog";

const OverlayModalContext = createContext(false);

export interface OverlayModalProviderProps {
  children: ReactNode;
  modal?: boolean;
}

/** React context follows portals, so a dialog's popups stay above its modal layer. */
export function OverlayModalProvider({ children, modal = true }: OverlayModalProviderProps) {
  const inheritedModal = useContext(OverlayModalContext);
  return (
    <OverlayModalContext.Provider value={inheritedModal || modal}>
      {children}
    </OverlayModalContext.Provider>
  );
}

export function usePopupLayerClass(): "z-popup" | "z-popup-modal" {
  return useContext(OverlayModalContext) ? "z-popup-modal" : "z-popup";
}

export type OverlayFinalFocus = (closeType: string) => HTMLElement | boolean;

/** Keeps the opener's marked successor even if opening the overlay removes that opener. */
export function useOverlayFinalFocus(
  open: boolean,
  restoreFocusTo?: () => HTMLElement | false | null | undefined
): OverlayFinalFocus {
  const wasOpen = useRef(false);
  const invoker = useRef<HTMLElement | null>(null);
  const successor = useRef<HTMLElement | null>(null);

  // Capture before the opening commit can remove the invoker or move focus into the popup.
  if (open && !wasOpen.current) {
    invoker.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    successor.current =
      invoker.current?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`) ?? null;
  }
  wasOpen.current = open;

  return useCallback(
    (_closeType: string) => {
      const target = restoreFocusTo?.();
      if (target === false) return false;
      if (target instanceof HTMLElement && target.isConnected) return target;
      // Base UI interprets undefined as "do not restore", not its default behavior.
      if (invoker.current?.isConnected) return true;
      if (successor.current?.isConnected) return successor.current;
      return true;
    },
    [restoreFocusTo]
  );
}
