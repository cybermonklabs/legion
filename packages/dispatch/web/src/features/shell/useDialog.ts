import type { DialogProps } from "@legion/design/ui";
import {
  type RefObject,
  useEffect,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NavigationType, useLocation, useNavigationType } from "react-router-dom";

import {
  armHeldControl,
  firstFocusableIn,
  focusableIn,
  focusLossOwnerOf,
  focusLost,
  focusOnPressLandingFrom,
  returnFromPlaceOf,
} from "../../components/focus-place";
import { dialogOwnsFocus, tellPanelsDialogOpens } from "../../components/panel-nesting";
import { selectionBarKeys } from "../threads/quote-reply";
import { containsInPage, noteDialogOrigin } from "./dialog-origin";
import { DIALOG_SCOPE, type KeyBinding, takesText, useKeymap, useKeymapScope } from "./keymap";
import { focusOnDocument } from "./roving";

export const COMPACT_VIEWPORT_QUERY = "(width < 80rem)";
export const PHONE_VIEWPORT_QUERY = "(max-width: 767px)";
export const NARROW_OR_SHORT_VIEWPORT_QUERY = `${PHONE_VIEWPORT_QUERY}, (max-height: 500px)`;
export const MD_VIEWPORT_QUERY = "(min-width: 48rem)";
export const READING_PANE_QUERY = "(min-width: 80rem)";
export const INBOX_SPLIT_WIDTH = 1024;
export const INBOX_PHONE_VIEWPORT_QUERY = "(width < 1024px)";
export const INBOX_TIGHT_HEAD_QUERY = "(width >= 1024px) and (width < 80rem)";

function isTextField(element: HTMLElement): boolean {
  return takesText(element) || element.matches("[role=searchbox],[role=textbox]");
}

const scrollLock = {
  depth: 0,
  saved: { overflow: "", paddingRight: "" },
  acquire(): void {
    if (this.depth === 0) {
      this.saved = {
        overflow: document.body.style.overflow,
        paddingRight: document.body.style.paddingRight,
      };
      const scrollbarWidth = window.innerWidth - document.documentElement.clientWidth;
      document.body.style.overflow = "hidden";
      if (scrollbarWidth > 0) {
        document.body.style.paddingRight = `${scrollbarWidth}px`;
      }
    }
    this.depth += 1;
  },
  release(): void {
    this.depth = Math.max(0, this.depth - 1);
    if (this.depth === 0) {
      document.body.style.overflow = this.saved.overflow;
      document.body.style.paddingRight = this.saved.paddingRight;
    }
  },
};

const openDialogs = new Set<HTMLElement | null>();

function innermostOpenDialog(): HTMLElement | null | undefined {
  let innermost: HTMLElement | null | undefined;
  for (const container of openDialogs) {
    const containerIsAncestorOfInnermost =
      container !== null &&
      innermost !== null &&
      innermost !== undefined &&
      containsInPage(container, innermost);
    if (innermost === undefined || !containerIsAncestorOfInnermost) {
      innermost = container;
    }
  }
  return innermost;
}

export function dialogOpen(): boolean {
  return openDialogs.size > 0;
}

export const DIALOG_RETURN_ATTRIBUTE = "data-dialog-return";

const markedAncestors = new WeakMap<HTMLElement, HTMLElement>();

interface ReturnTarget {
  readonly element: HTMLElement;
  readonly fromPlace: () => void;
  readonly readLoss: (() => boolean) | null;
}

function returnTarget(element: HTMLElement): ReturnTarget {
  return { element, fromPlace: returnFromPlaceOf(element), readLoss: focusLossOwnerOf(element) };
}

interface FocusRecord {
  firstFramePending: boolean;
  giveBackTo: ReturnTarget | null;
  madeFocusable: boolean;
  namedFieldTookFocus: boolean;
}

const focusRecords = new Map<HTMLElement, FocusRecord>();

export function dialogOpenWithin(layers: Iterable<Element | null>): boolean {
  for (const layer of layers) {
    if (layer === null) continue;
    for (const container of focusRecords.keys()) if (containsInPage(layer, container)) return true;
  }
  return false;
}

function takeOverTargetOfInner(
  container: HTMLElement,
  active: Element | null,
  record: FocusRecord
): boolean {
  for (const [inner, innerRecord] of focusRecords) {
    const target = innerRecord.giveBackTo;
    const targetOutside = target === null || !containsInPage(container, target.element);
    if (containsInPage(container, inner) && dialogOwnsFocus(inner, active) && targetOutside) {
      record.giveBackTo = target;
      innerRecord.giveBackTo = returnTarget(container);
      return true;
    }
  }
  return false;
}

function makeFocusableFor(element: HTMLElement, record: FocusRecord): void {
  if (element.hasAttribute("tabindex")) return;
  element.tabIndex = -1;
  record.madeFocusable = true;
}

function giveBackToEnclosing(container: HTMLElement, record: FocusRecord): void {
  let nearest: HTMLElement | undefined;
  for (const outer of focusRecords.keys()) {
    if (outer === container || !containsInPage(outer, container)) continue;
    if (nearest === undefined || containsInPage(nearest, outer)) nearest = outer;
  }
  if (nearest === undefined) return;
  const outerRecord = focusRecords.get(nearest);
  if (outerRecord?.firstFramePending !== true) return;
  record.giveBackTo = returnTarget(nearest);
  makeFocusableFor(nearest, outerRecord);
}

function ownField(container: HTMLElement): HTMLElement | undefined {
  const inner = [...focusRecords.keys()].filter(
    (other) => other !== container && container.contains(other)
  );
  return firstFocusableIn(container, (control) => !inner.some((other) => other.contains(control)));
}

function giveBackToField(container: HTMLElement, field: HTMLElement): void {
  for (const record of focusRecords.values()) {
    if (record.giveBackTo?.element === container) {
      record.giveBackTo = returnTarget(field);
    }
  }
}

function handOverFocus(container: HTMLElement | null, giveBackTo: ReturnTarget | null): boolean {
  if (giveBackTo === null && container !== null) {
    for (const record of focusRecords.values()) {
      if (record.giveBackTo !== null && containsInPage(container, record.giveBackTo.element)) {
        record.giveBackTo = null;
      }
    }
  }
  const active = document.activeElement;
  if (container !== null && dialogOwnsFocus(container, active)) {
    return false;
  }
  let held = false;
  for (const [other, record] of focusRecords) {
    if (!dialogOwnsFocus(other, active)) {
      continue;
    }
    held = true;
    if (record.giveBackTo === null || containsInPage(container, record.giveBackTo.element)) {
      record.giveBackTo = giveBackTo;
    }
  }
  return held;
}

function useOpener(open: boolean): RefObject<HTMLElement | null> {
  const openerRef = useRef<HTMLElement | null>(null);
  useInsertionEffect(() => {
    if (open) {
      openerRef.current =
        document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
  }, [open]);
  return openerRef;
}

function useDialogKeys(
  open: boolean,
  containerRef: RefObject<HTMLElement | null>,
  onCloseRef: RefObject<() => void>
): void {
  useKeymapScope(open ? DIALOG_SCOPE : null);
  useKeymap(
    DIALOG_SCOPE,
    open
      ? [
          {
            effect: "moves the reader",
            id: "dialog.close",
            fallback: true,
            inEditable: true,
            keys: "Escape",
            label: "Close dialog",
            run: () => onCloseRef.current(),
            when: () => innermostOpenDialog() === containerRef.current,
          },
          ...selectionBarKeys().map(
            (binding): KeyBinding => ({
              ...binding,
              fallback: true,
              when: () => {
                const container = containerRef.current;
                const selection = window.getSelection();
                return (
                  container !== null &&
                  innermostOpenDialog() === container &&
                  selection !== null &&
                  selection.rangeCount > 0 &&
                  container.contains(selection.getRangeAt(0).commonAncestorContainer) &&
                  binding.when?.() !== false
                );
              },
            })
          ),
        ]
      : []
  );
}

function recordOpening(
  container: HTMLElement | null,
  opener: HTMLElement | null,
  initialFocusRef: RefObject<HTMLElement | null> | undefined,
  focusesItself: boolean
): FocusRecord {
  if (container !== null) {
    tellPanelsDialogOpens(container);
  }
  const active = document.activeElement;
  const before = container?.contains(active) === true ? opener : active;
  const record: FocusRecord = {
    firstFramePending: true,
    giveBackTo:
      before instanceof HTMLElement && before !== document.body ? returnTarget(before) : null,
    madeFocusable: false,
    namedFieldTookFocus: false,
  };
  if (before instanceof HTMLElement) {
    const marked = before.parentElement?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`);
    if (marked) {
      markedAncestors.set(before, marked);
    } else {
      markedAncestors.delete(before);
    }
  }
  if (container === null) {
    return record;
  }
  if (!dialogOwnsFocus(container, active)) {
    const named = initialFocusRef?.current;
    if (named != null && isTextField(named)) {
      named.focus();
      record.namedFieldTookFocus = document.activeElement === named;
    }
    if (focusesItself && !container.contains(document.activeElement)) {
      makeFocusableFor(container, record);
      container.focus({ preventScroll: true });
    }
  } else if (takeOverTargetOfInner(container, active, record)) {
    makeFocusableFor(container, record);
  } else if (!container.contains(active)) {
    giveBackToEnclosing(container, record);
  }
  focusRecords.set(container, record);
  return record;
}

function giveFocusBack(
  container: HTMLElement | null,
  record: FocusRecord | null,
  override: HTMLElement | null | undefined
): void {
  const giveBackTo =
    override === undefined
      ? (record?.giveBackTo ?? null)
      : override === null
        ? null
        : returnTarget(override);
  if (handOverFocus(container, giveBackTo) || override === null) return;
  if (override !== undefined) {
    override.focus({ preventScroll: true });
    return;
  }
  const opener = giveBackTo?.element;
  if (opener !== undefined && giveBackTo?.readLoss != null) {
    if (!opener.isConnected) {
      if (
        !focusLost() &&
        !(container !== null && dialogOwnsFocus(container, document.activeElement))
      ) {
        return;
      }
      if (giveBackTo.readLoss()) return;
    } else if (container !== null && focusOnPressLandingFrom(container)) {
      return;
    }
  }
  const returnTo = opener === undefined ? undefined : markedAncestors.get(opener);
  if (
    opener !== undefined &&
    !document.contains(opener) &&
    returnTo !== undefined &&
    document.contains(returnTo)
  ) {
    returnTo.focus({ preventScroll: true });
    return;
  }
  if (opener !== undefined && document.contains(opener)) {
    opener.focus({ preventScroll: true });
    if (container !== null && document.activeElement === opener) {
      armHeldControl(opener, container);
    }
  } else if (giveBackTo !== null) {
    giveBackTo.fromPlace();
  } else {
    document.body.focus({ preventScroll: true });
  }
}

export interface UseDialogOptions {
  initialFocusRef?: RefObject<HTMLElement | null>;
  onClose: () => void;
  open: boolean;
  restoreFocusTo?: () => HTMLElement | null | undefined;
}

export interface DialogHandle<T extends HTMLElement> {
  containerRef: RefObject<T | null>;
}

export function useDialog<T extends HTMLElement>({
  initialFocusRef,
  onClose,
  open,
  restoreFocusTo,
}: UseDialogOptions): DialogHandle<T> {
  const containerRef = useRef<T>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const restoreFocusToRef = useRef(restoreFocusTo);
  restoreFocusToRef.current = restoreFocusTo;
  const openerRef = useOpener(open);
  useDialogKeys(open, containerRef, onCloseRef);

  const focusRecord = useRef<FocusRecord | null>(null);

  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    const container = containerRef.current;
    const record = recordOpening(container, openerRef.current, initialFocusRef, true);
    focusRecord.current = record;
    if (container === null) {
      return;
    }
    return () => {
      focusRecords.delete(container);
    };
  }, [open, initialFocusRef]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const container = containerRef.current;
    const record = focusRecord.current;
    scrollLock.acquire();
    const stopBeingFocusable = () => {
      if (container !== null && record?.madeFocusable === true) {
        container.removeAttribute("tabindex");
        record.madeFocusable = false;
      }
    };

    const initialFocusFrame = window.requestAnimationFrame(() => {
      if (record !== null) {
        record.firstFramePending = false;
      }
      if (container === null) {
        return;
      }
      const active = document.activeElement;
      const field = initialFocusRef?.current ?? ownField(container);
      if (field === undefined) {
        return;
      }
      if (
        active === container ||
        (record?.namedFieldTookFocus !== true && !dialogOwnsFocus(container, active))
      ) {
        field.focus();
      } else {
        giveBackToField(container, field);
      }
      if (document.activeElement !== container) {
        stopBeingFocusable();
      }
    });

    openDialogs.add(container);

    const handleTab = (event: KeyboardEvent) => {
      if (event.key !== "Tab" || container === null) {
        return;
      }
      const elements = focusableIn(container);
      const first = elements[0];
      const last = elements[elements.length - 1];
      if (first === undefined || last === undefined) {
        event.preventDefault();
        return;
      }
      if (document.activeElement === container) {
        event.preventDefault();
        (event.shiftKey ? last : first).focus();
      } else if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    };
    container?.addEventListener("keydown", handleTab);

    return () => {
      window.cancelAnimationFrame(initialFocusFrame);
      openDialogs.delete(container);
      container?.removeEventListener("keydown", handleTab);
      stopBeingFocusable();
      scrollLock.release();
      giveFocusBack(container, record, restoreFocusToRef.current?.());
    };
  }, [open, initialFocusRef]);

  return { containerRef };
}

export interface PackageDialogOptions {
  initialFocusRef?: RefObject<HTMLElement | null>;
  onClose: () => void;
  open?: boolean;
  restoreFocusTo?: () => HTMLElement | null | undefined;
}

export interface PackageDialogHandle {
  element: HTMLElement | null;
  origin: { hidden: true; ref: (element: HTMLElement | null) => void };
  popup: {
    initialFocus?: RefObject<HTMLElement | null>;
    pageKeymap: true;
    ref: (element: HTMLElement | null) => void;
  };
  root: Required<Pick<DialogProps, "onOpenChange" | "open" | "restoreFocusTo">>;
}

const keepFocusWhereThePageLeftIt = (): false => false;

const PORTAL = "[data-base-ui-portal]";

function useFocusBackFromOutsidePress(container: HTMLElement | null): void {
  useEffect(() => {
    if (container === null) {
      return;
    }
    const active = document.activeElement;
    let inside = active instanceof HTMLElement && container.contains(active) ? active : null;
    let timer: number | undefined;
    const focused = (event: FocusEvent) => {
      if (event.target instanceof HTMLElement) inside = event.target;
    };
    const clicked = (event: MouseEvent) => {
      const pressed = event.target;
      if (!(pressed instanceof Node) || container.contains(pressed)) return;
      window.clearTimeout(timer);
      timer = window.setTimeout(() => {
        if (pressed.isConnected || !focusOnDocument() || innermostOpenDialog() !== container) {
          return;
        }
        const target = inside?.isConnected ? inside : container;
        target.focus({ preventScroll: true });
        if (document.activeElement !== target) container.focus({ preventScroll: true });
      });
    };
    container.addEventListener("focusin", focused);
    document.addEventListener("click", clicked, true);
    return () => {
      window.clearTimeout(timer);
      container.removeEventListener("focusin", focused);
      document.removeEventListener("click", clicked, true);
    };
  }, [container]);
}

export function usePackageDialog({
  initialFocusRef,
  onClose,
  open = true,
  restoreFocusTo,
}: PackageDialogOptions): PackageDialogHandle {
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  const container = open ? popup : null;
  const containerRef = useRef(container);
  containerRef.current = container;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const restoreFocusToRef = useRef(restoreFocusTo);
  restoreFocusToRef.current = restoreFocusTo;
  const openerRef = useOpener(open);
  useDialogKeys(open, containerRef, onCloseRef);
  useFocusBackFromOutsidePress(container);

  const focusRecord = useRef<FocusRecord | null>(null);

  const [origin, setOrigin] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (container === null || origin === null) {
      return;
    }
    return noteDialogOrigin(container.closest<HTMLElement>(PORTAL) ?? container, origin);
  }, [container, origin]);

  useLayoutEffect(() => {
    if (container === null) {
      return;
    }
    focusRecord.current = recordOpening(container, openerRef.current, initialFocusRef, false);
    return () => {
      focusRecords.delete(container);
    };
  }, [container, initialFocusRef]);

  useEffect(() => {
    if (container === null) {
      return;
    }
    const record = focusRecord.current;
    const firstFrame = window.requestAnimationFrame(() => {
      if (record !== null) {
        record.firstFramePending = false;
      }
    });
    openDialogs.add(container);
    return () => {
      window.cancelAnimationFrame(firstFrame);
      openDialogs.delete(container);
      giveFocusBack(container, record, restoreFocusToRef.current?.());
    };
  }, [container]);

  return {
    element: container,
    origin: { hidden: true, ref: setOrigin },
    popup: { initialFocus: initialFocusRef, pageKeymap: true, ref: setPopup },
    root: {
      onOpenChange: (next, details) => {
        if (next) return;
        if (details.reason === "escape-key") {
          details.cancel();
          details.allowPropagation();
          return;
        }
        onCloseRef.current();
      },
      open,
      restoreFocusTo: keepFocusWhereThePageLeftIt,
    },
  };
}

export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() => window.matchMedia(query).matches);

  useEffect(() => {
    const list = window.matchMedia(query);
    const update = () => setMatches(list.matches);
    update();
    list.addEventListener("change", update);
    return () => list.removeEventListener("change", update);
  }, [query]);

  return matches;
}

export function useCloseOnNavigation(open: boolean, onClose: () => void): void {
  const lastLocationKey = useRef<string | undefined>(undefined);
  const lastAddress = useRef<string | undefined>(undefined);
  const location = useLocation();
  const navigationType = useNavigationType();
  useEffect(() => {
    const address = `${location.pathname}${location.search}${location.hash}`;
    const changed =
      lastLocationKey.current !== undefined && lastLocationKey.current !== location.key;
    const moved = lastAddress.current !== address;
    lastLocationKey.current = location.key;
    lastAddress.current = address;
    if (open && changed && !(navigationType === NavigationType.Replace && moved)) {
      onClose();
    }
  }, [
    location.hash,
    location.key,
    location.pathname,
    location.search,
    navigationType,
    onClose,
    open,
  ]);
}
