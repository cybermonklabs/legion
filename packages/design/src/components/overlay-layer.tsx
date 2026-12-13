import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
} from "react";
import { DIALOG_RETURN_ATTRIBUTE } from "./dialog-stack";
import { firstFocusableIn } from "./focus-place";
import { dialogOwnsFocus } from "./panel-nesting";

const OverlayModalContext = createContext(false);

export interface OverlayModalProviderProps {
  children: ReactNode;
  modal?: boolean;
}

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
type ReturnTarget = HTMLElement | false | undefined;
interface OverlayReturn {
  open: boolean;
  invoker: HTMLElement | null;
  successor: HTMLElement | null;
  element: HTMLElement | null;
  inherited?: OverlayReturn;
  handoff?: boolean;
  resolve: () => ReturnTarget;
}

const popupReturns = new WeakMap<HTMLElement, OverlayReturn>();
const focusReturns = new WeakMap<OverlayFinalFocus, OverlayReturn>();
const liveReturns = new Set<OverlayReturn>();

/** The library owns focus; this registry only links a disappearing opener to its return place. */
export function registerOverlayReturn(
  element: HTMLElement,
  finalFocus: OverlayFinalFocus
): () => void {
  const place = focusReturns.get(finalFocus);
  if (!place) return () => {};
  place.element = element;
  popupReturns.set(element, place);
  return () => {
    if (!element.isConnected && popupReturns.get(element) === place) popupReturns.delete(element);
  };
}

/** A modal opened over a panel returns to the trigger chosen by the panel-closing bridge. */
export function setOverlayReturnTarget(finalFocus: OverlayFinalFocus, target: HTMLElement): void {
  const place = focusReturns.get(finalFocus);
  if (!place) return;
  place.invoker = target;
  place.successor = target.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`);
  place.inherited = undefined;
  place.handoff = true;
}

function usable(target: HTMLElement | null | undefined): target is HTMLElement {
  return (
    target !== null && target !== undefined && target.isConnected && !target.closest("[hidden]")
  );
}

export function useOverlayFinalFocus(
  open: boolean,
  restoreFocusTo?: () => HTMLElement | false | null | undefined,
  parent?: RefObject<HTMLElement | null> | null
): OverlayFinalFocus {
  const wasOpen = useRef(false);
  const place = useRef<OverlayReturn>({
    open,
    invoker: null,
    successor: null,
    element: null,
    resolve: () => undefined,
  });
  const resolved = useRef<{ target: ReturnTarget } | null>(null);
  const own = place.current;
  own.open = open;
  if (open && !wasOpen.current) {
    resolved.current = null;
    own.invoker = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    own.successor = own.invoker?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`) ?? null;
    own.inherited = undefined;
    own.handoff = false;
    for (let element = own.invoker; element; element = element.parentElement) {
      const inherited = popupReturns.get(element);
      if (inherited && inherited !== own) {
        own.inherited = inherited;
        break;
      }
    }
  }
  wasOpen.current = open;
  own.resolve = () => {
    if (resolved.current) return resolved.current.target;
    const explicit = restoreFocusTo?.();
    let target: ReturnTarget;
    const parentPlace = parent?.current ? popupReturns.get(parent.current) : undefined;
    if (explicit === false) target = false;
    else if (explicit instanceof HTMLElement && usable(explicit)) {
      own.handoff = true;
      target = explicit;
    } else if (parentPlace?.open && usable(parent?.current)) {
      target =
        usable(own.invoker) && dialogOwnsFocus(parent.current, own.invoker)
          ? own.invoker
          : (firstFocusableIn(parent.current, () => true) ?? parent.current);
    } else if (own.inherited && !own.inherited.open) target = own.inherited.resolve();
    else if (parentPlace && !parentPlace.open) target = parentPlace.resolve();
    else if (usable(parent?.current)) {
      target =
        usable(own.invoker) && dialogOwnsFocus(parent.current, own.invoker)
          ? own.invoker
          : (firstFocusableIn(parent.current, () => true) ?? parent.current);
    } else if (usable(own.invoker) && own.invoker !== document.body) target = own.invoker;
    else if (usable(own.successor)) target = own.successor;
    resolved.current = { target };
    return target;
  };
  useLayoutEffect(() => {
    own.open = open;
    if (open) liveReturns.add(own);
    else liveReturns.delete(own);
    return () => {
      own.open = false;
      liveReturns.delete(own);
    };
  }, [open, own]);
  const finalFocus = useCallback<OverlayFinalFocus>(() => {
    const target = own.resolve();
    for (const other of liveReturns) {
      if (
        other !== own &&
        other.open &&
        other.element !== null &&
        other.element !== parent?.current &&
        dialogOwnsFocus(other.element, document.activeElement) &&
        (own.element === null || !dialogOwnsFocus(own.element, other.element))
      )
        return false;
    }
    if (target === false) return false;
    // A nested list can autofocus before Base UI captures the dialog's opener.
    if (target && (parent?.current || target !== own.invoker || own.handoff)) return target;
    return true;
  }, [own, parent]);
  focusReturns.set(finalFocus, own);
  return finalFocus;
}
