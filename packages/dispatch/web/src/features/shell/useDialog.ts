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
import { DIALOG_SCOPE, type KeyBinding, takesText, useKeymap, useKeymapScope } from "./keymap";

export const COMPACT_VIEWPORT_QUERY = "(width < 80rem)";
export const PHONE_VIEWPORT_QUERY = "(max-width: 767px)";
export const NARROW_OR_SHORT_VIEWPORT_QUERY = `${PHONE_VIEWPORT_QUERY}, (max-height: 500px)`;
export const MD_VIEWPORT_QUERY = "(min-width: 48rem)";
export const READING_PANE_QUERY = "(min-width: 80rem)";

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
      container.contains(innermost);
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
    for (const container of focusRecords.keys()) if (layer.contains(container)) return true;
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
    const targetOutside = target === null || !container.contains(target.element);
    if (container.contains(inner) && dialogOwnsFocus(inner, active) && targetOutside) {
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
    if (outer === container || !outer.contains(container)) continue;
    if (nearest === undefined || nearest.contains(outer)) nearest = outer;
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
      if (record.giveBackTo !== null && container.contains(record.giveBackTo.element)) {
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
    if (record.giveBackTo === null || container?.contains(record.giveBackTo.element) === true) {
      record.giveBackTo = giveBackTo;
    }
  }
  return held;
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

/**
 * Focus trap, Escape-to-close, focus restoration, and a body scroll lock for an overlay
 * (the search palette, the phone navigation drawer, the phone margin sheet, and the reference
 * picker all use this). On open the focus moves at once, in the commit that opens the dialog: to
 * the text field the dialog names (`initialFocusRef`), or, for a dialog that names no text field,
 * to the dialog itself, and a frame later to the control it names or else to its first control. A
 * focus the dialog already owns stays. So no key typed straight after opening reaches a control
 * outside the dialog, nor presses a button inside it. While open it pushes the `dialog` keymap
 * scope, which masks every page and global binding, and registers Escape there for the innermost
 * open dialog, whatever element holds focus; a descendant that owns its Escape (the margin
 * Composer dismissing its picker) stops propagation before the dispatcher sees it, and one whose
 * Escape is a binding of the `dialog` scope (the Inbox drawer's way back to a row) takes the key
 * first, the close being that scope's `fallback`. Tab trapping listens on the container.
 *
 * The selected words' bar (`threads/SelectedWordsBar.tsx`) is drawn over words selected in a
 * dialog as it is over the page's, with Quote reply `q` and Define `d` beside its buttons, and
 * the page's bindings of those keys are masked here: so the innermost open dialog registers them
 * in its own scope for the words selected inside it, as fallbacks under any binding of the scope
 * that takes the key first (the Inbox drawer's own, an ask card's).
 *
 * At close, the caller's override is read once: null leaves focus alone and invalidates a target
 * inside this dialog that another dialog would inherit; undefined keeps the standard return.
 * An open dialog holding focus keeps it and can take over the permitted target. Otherwise focus
 * goes to that target, or to its nearest marked `DIALOG_RETURN_ATTRIBUTE` ancestor while it is
 * on the page. The opener's registered owner can answer its loss first. Otherwise walk back
 * from its recorded place. A live press inside the closing dialog moves to an opener that
 * stays, so a read after close can still hand focus on if it removes the opener.
 * Before a dialog with an element reads where the focus is as it opens, it tells every open
 * panel (`tellPanelsDialogOpens`): a shared panel or a popover the dialog would open under closes
 * then, and hands the focus it holds to its anchor (`closeUnderDialogs`). The dialog owns a focus
 * inside its element, and one in a panel of its own, portalled to the body outside that element
 * (`dialogOwnsFocus`): neither its opening nor its frame takes such a focus away, but for a focus
 * on its element itself, which its frame hands to its field.
 */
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
  const openerRef = useRef<HTMLElement | null>(null);
  useInsertionEffect(() => {
    if (open) {
      openerRef.current =
        document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
  }, [open]);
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

  const focusRecord = useRef<FocusRecord | null>(null);

  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    const container = containerRef.current;
    if (container !== null) {
      tellPanelsDialogOpens(container);
    }
    const active = document.activeElement;
    const before = container?.contains(active) === true ? openerRef.current : active;
    const record: FocusRecord = {
      firstFramePending: true,
      giveBackTo:
        before instanceof HTMLElement && before !== document.body ? returnTarget(before) : null,
      madeFocusable: false,
      namedFieldTookFocus: false,
    };
    focusRecord.current = record;
    if (before instanceof HTMLElement) {
      const marked = before.parentElement?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`);
      if (marked) {
        markedAncestors.set(before, marked);
      } else {
        markedAncestors.delete(before);
      }
    }
    if (container === null) {
      return;
    }
    if (!dialogOwnsFocus(container, active)) {
      const named = initialFocusRef?.current;
      if (named != null && isTextField(named)) {
        named.focus();
        record.namedFieldTookFocus = document.activeElement === named;
      }
      if (!container.contains(document.activeElement)) {
        makeFocusableFor(container, record);
        container.focus({ preventScroll: true });
      }
    } else if (takeOverTargetOfInner(container, active, record)) {
      makeFocusableFor(container, record);
    } else if (!container.contains(active)) {
      giveBackToEnclosing(container, record);
    }
    focusRecords.set(container, record);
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
      const override = restoreFocusToRef.current?.();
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
          // Keep the loss owner's landing from a press inside the dialog: in the Inbox at 1024 px,
          // Request changes on the last approval can move focus a commit before the opener leaves.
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
    };
  }, [open, initialFocusRef]);

  return { containerRef };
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
