import {
  type DialogPopupProps,
  type DialogProps,
  holdPageModal,
  innermostModal,
  moveAcrossModal,
} from "@legion/design/ui";
import {
  type RefObject,
  useContext,
  useEffect,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NavigationType, useLocation, useNavigationType } from "react-router-dom";

import { afterComponents } from "../../components/after-components";
import {
  armHeldControl,
  firstFocusableIn,
  focusableIn,
  focusEndsWithPress,
  focusLossOwnerOf,
  focusLost,
  focusOnPressLandingFrom,
  forgetDialogOpener,
  registerDialogOpener,
  returnFromPlaceOf,
} from "../../components/focus-place";
import { PanelShown } from "../../components/KeptPanel";
import {
  dialogOwnsFocus,
  EnclosingPanel,
  tellPanelsDialogOpens,
} from "../../components/panel-nesting";
import { landOnPageMain } from "../../lib/page-main";
import {
  DIALOG_SCOPE,
  type KeyBinding,
  LIST_TRIGGER,
  takesText,
  useKeymap,
  useKeymapScope,
} from "./keymap";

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

function takesLetters(element: HTMLElement): boolean {
  return isTextField(element) || element.matches(LIST_TRIGGER);
}

export function dialogOpen(): boolean {
  return innermostModal() !== null;
}

export const DIALOG_RETURN_ATTRIBUTE = "data-dialog-return";

interface ReturnTarget {
  readonly element: HTMLElement;
  readonly fromPlace: (within: Element | null) => boolean;
  readonly readLoss: (() => boolean) | null;
  readonly row: HTMLElement | null;
}

function returnTarget(element: HTMLElement): ReturnTarget {
  return {
    element,
    fromPlace: returnFromPlaceOf(element),
    readLoss: focusLossOwnerOf(element),
    row: element.parentElement?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`) ?? null,
  };
}

interface FocusRecord {
  firstFramePending: boolean;
  giveBackTo: ReturnTarget | null;
  madeFocusable: boolean;
  readonly namedField: RefObject<HTMLElement | null> | undefined;
  namedFieldTookFocus: boolean;
}

const focusRecords = new Map<HTMLElement, FocusRecord>();

const dialogsWithoutPopup = new Set<(giveBackTo: ReturnTarget | null) => void>();

export function dialogOpenWithin(layers: Iterable<Element | null>): boolean {
  for (const layer of layers) {
    if (layer === null) continue;
    for (const container of focusRecords.keys()) if (layer.contains(container)) return true;
  }
  return false;
}

function openDialog(): HTMLElement | null {
  const modal = innermostModal();
  return modal !== null && focusRecords.has(modal) ? modal : null;
}

function giveLostFocusToPage(): void {
  const main = document.getElementById("main-content");
  if (main === null) return;
  afterComponents(() => {
    if (!main.isConnected || dialogOpen() || !focusLost() || focusEndsWithPress()) return;
    landOnPageMain(main);
  });
}

function focusReturnTarget(target: ReturnTarget | null): void {
  const modal = openDialog();
  const kept = [target?.element, target?.row].find(
    (element) =>
      element?.isConnected === true && (modal === null || dialogOwnsFocus(modal, element))
  );
  if (kept != null) kept.focus({ preventScroll: true });
  else if (target?.fromPlace(modal) === true) return;
  else if (modal === null) {
    if (target === null) giveLostFocusToPage();
  } else if (!dialogOwnsFocus(modal, document.activeElement)) {
    firstFieldOf(modal)?.focus({ preventScroll: true });
  }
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

function firstFieldOf(container: HTMLElement): HTMLElement | undefined {
  const named = focusRecords.get(container)?.namedField?.current;
  return named != null && !named.matches(":disabled") ? named : ownField(container);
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

function closeKey(
  containerRef: RefObject<HTMLElement | null>,
  onCloseRef: RefObject<() => void>
): KeyBinding {
  return {
    effect: "moves the reader",
    id: "dialog.close",
    fallback: true,
    inEditable: true,
    keys: "Escape",
    label: "Close dialog",
    run: () => onCloseRef.current(),
    when: () => innermostModal() === containerRef.current,
  };
}

function recordOpening(
  container: HTMLElement | null,
  opener: HTMLElement | null,
  initialFocusRef: RefObject<HTMLElement | null> | undefined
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
    namedField: initialFocusRef,
    namedFieldTookFocus: false,
  };
  if (container === null) {
    return record;
  }
  registerDialogOpener(container, () => record.giveBackTo?.element ?? null);
  if (!dialogOwnsFocus(container, active)) {
    const named = initialFocusRef?.current;
    if (named != null && takesLetters(named)) {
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
  return record;
}

function forgetOpening(container: HTMLElement): void {
  focusRecords.delete(container);
  forgetDialogOpener(container);
}

function stopBeingFocusable(container: HTMLElement, record: FocusRecord): void {
  if (!record.madeFocusable) return;
  container.removeAttribute("tabindex");
  record.madeFocusable = false;
}

function laterDialogOwnsFocus(container: HTMLElement, active: Element | null): boolean {
  const opened = [...focusRecords.keys()];
  const later = opened.slice(opened.indexOf(container) + 1);
  return later.some((dialog) => dialogOwnsFocus(dialog, active));
}

function focusFieldNextFrame(container: HTMLElement, record: FocusRecord): () => void {
  const frame = window.requestAnimationFrame(() => {
    record.firstFramePending = false;
    const field = firstFieldOf(container);
    if (field === undefined) return;
    const active = document.activeElement;
    if (
      active === container ||
      (!record.namedFieldTookFocus &&
        !dialogOwnsFocus(container, active) &&
        !laterDialogOwnsFocus(container, active))
    ) {
      field.focus();
    } else {
      giveBackToField(container, field);
    }
    if (document.activeElement !== container) stopBeingFocusable(container, record);
  });
  return () => window.cancelAnimationFrame(frame);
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
  if (dialogsWithoutPopup.size > 0) {
    for (const take of dialogsWithoutPopup) take(giveBackTo);
    return;
  }
  if (override !== undefined) {
    focusReturnTarget(giveBackTo);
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
  focusReturnTarget(giveBackTo);
  if (container !== null && opener !== undefined && document.activeElement === opener) {
    armHeldControl(opener, container);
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

interface DialogFocusOptions extends Pick<UseDialogOptions, "initialFocusRef" | "restoreFocusTo"> {
  readonly away: boolean;
  readonly containerRef: RefObject<HTMLElement | null>;
  readonly open: boolean;
  readonly shown: HTMLElement | true | null;
}

function useDialogFocus({
  away,
  containerRef,
  initialFocusRef,
  open,
  restoreFocusTo,
  shown,
}: DialogFocusOptions): void {
  const awayRef = useRef(away);
  awayRef.current = away;
  const restoreFocusToRef = useRef(restoreFocusTo);
  restoreFocusToRef.current = restoreFocusTo;
  const namedFieldRef = useRef(initialFocusRef);
  namedFieldRef.current = initialFocusRef;
  const openerRef = useOpener(open);
  const focusRecord = useRef<FocusRecord | null>(null);
  const takenOver = useRef<ReturnTarget | null>(null);

  useLayoutEffect(() => {
    if (!open) focusRecord.current = null;
  }, [open]);

  const waitsForPopup = open && !away && shown === null;
  useLayoutEffect(() => {
    if (!waitsForPopup) return;
    const take = (giveBackTo: ReturnTarget | null) => {
      takenOver.current = giveBackTo;
    };
    dialogsWithoutPopup.add(take);
    return () => {
      dialogsWithoutPopup.delete(take);
    };
  }, [waitsForPopup]);

  useLayoutEffect(() => {
    if (!shown) return;
    const container = containerRef.current;
    const before = focusRecord.current;
    const record = recordOpening(container, openerRef.current, namedFieldRef.current);
    const giveBackTo = before === null ? takenOver.current : before.giveBackTo;
    if (before !== null || giveBackTo !== null) record.giveBackTo = giveBackTo;
    takenOver.current = null;
    focusRecord.current = record;
    if (container === null) return;
    return () => {
      forgetOpening(container);
    };
  }, [containerRef, openerRef, shown]);

  useEffect(() => {
    if (!shown) return;
    const container = containerRef.current;
    const record = focusRecord.current;
    const dropFrame =
      container === null || record === null ? undefined : focusFieldNextFrame(container, record);
    return () => {
      dropFrame?.();
      if (container !== null && record !== null) stopBeingFocusable(container, record);
      if (!awayRef.current) giveFocusBack(container, record, restoreFocusToRef.current?.());
      else if (openDialog() !== null) focusReturnTarget(record?.giveBackTo ?? null);
      else if (container?.contains(document.activeElement) === true) {
        (document.activeElement as HTMLElement | null)?.blur();
      }
    };
  }, [containerRef, shown]);
}

function holdTabIn(container: HTMLElement): () => void {
  const handleTab = (event: KeyboardEvent) => {
    if (event.key !== "Tab" || event.defaultPrevented) return;
    const active = document.activeElement;
    if (active instanceof HTMLElement && moveAcrossModal(container, active, event.shiftKey)) {
      event.preventDefault();
      return;
    }
    const elements = focusableIn(container);
    const first = elements[0];
    const last = elements[elements.length - 1];
    if (first === undefined || last === undefined) {
      event.preventDefault();
      return;
    }
    const [end, further] = event.shiftKey
      ? [first, Node.DOCUMENT_POSITION_PRECEDING]
      : [last, Node.DOCUMENT_POSITION_FOLLOWING];
    if (active === container || ((active?.compareDocumentPosition(end) ?? 0) & further) === 0) {
      event.preventDefault();
      (event.shiftKey ? last : first).focus();
    }
  };
  container.addEventListener("keydown", handleTab);
  return () => container.removeEventListener("keydown", handleTab);
}

export function useDialog<T extends HTMLElement>({
  initialFocusRef,
  onClose,
  open,
  restoreFocusTo,
}: UseDialogOptions): DialogHandle<T> {
  const away = !useContext(PanelShown);
  const shown = open && !away;
  const containerRef = useRef<T>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  useKeymapScope(shown ? DIALOG_SCOPE : null);
  useKeymap(DIALOG_SCOPE, shown ? [closeKey(containerRef, onCloseRef)] : []);

  useEffect(() => {
    const container = containerRef.current;
    if (!shown || container === null) return;
    const releasePage = holdPageModal(container);
    const releaseTab = holdTabIn(container);
    return () => {
      releasePage();
      releaseTab();
    };
  }, [shown]);

  useDialogFocus({
    away,
    containerRef,
    initialFocusRef,
    open,
    restoreFocusTo,
    shown: shown || null,
  });

  return { containerRef };
}

export interface PackageDialogOptions {
  initialFocusRef?: RefObject<HTMLElement | null>;
  keepMounted?: boolean;
  onClose: () => void;
  open?: boolean;
  restoreFocusTo?: () => HTMLElement | null | undefined;
}

export interface PackageDialogHandle {
  popup: {
    hidden: boolean;
    initialFocus: false;
    keepMounted: boolean;
    onKeyDown: NonNullable<DialogPopupProps["onKeyDown"]>;
    ref: (element: HTMLElement | null) => void;
  };
  root: Required<Pick<DialogProps, "onOpenChange" | "open" | "restoreFocusTo">>;
}

const keepFocusWhereThePageLeftIt = (): false => false;

const leaveKeysToTheApp: PackageDialogHandle["popup"]["onKeyDown"] = (event) =>
  event.preventBaseUIHandler();

export function usePackageDialog({
  initialFocusRef,
  keepMounted = false,
  onClose,
  open = true,
  restoreFocusTo,
}: PackageDialogOptions): PackageDialogHandle {
  const away = !useContext(PanelShown);
  const shown = open && !away;
  const enclosing = useContext(EnclosingPanel);
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  const container = shown ? popup : null;
  const containerRef = useRef(container);
  containerRef.current = container;
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  useKeymap(DIALOG_SCOPE, shown ? [closeKey(containerRef, onCloseRef)] : []);
  useLayoutEffect(
    () => (container === null ? undefined : enclosing?.(container)),
    [container, enclosing]
  );
  useDialogFocus({ away, containerRef, initialFocusRef, open, restoreFocusTo, shown: container });

  return {
    popup: {
      hidden: !shown,
      initialFocus: false,
      keepMounted: keepMounted || (open && popup !== null),
      onKeyDown: leaveKeysToTheApp,
      ref: setPopup,
    },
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
      open: shown,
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
