import {
  type RefObject,
  useEffect,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NavigationType, useLocation, useNavigationType } from "react-router-dom";

import { firstFocusableIn, focusableIn } from "../../components/focus-place";
import { dialogOwnsFocus, tellPanelsDialogOpens } from "../../components/panel-nesting";
import { selectionBarKeys } from "../threads/quote-reply";
import { DIALOG_SCOPE, type KeyBinding, takesText, useKeymap, useKeymapScope } from "./keymap";

/** Below Tailwind's `xl`: the margin is a sheet and the sidebar a drawer. The exact inverse of the
 *  `xl:` classes, which is how Tailwind writes `max-xl:`, and in `rem` for `MD_VIEWPORT_QUERY`'s
 *  reason: this query chooses whether the shell renders the compact bar with its Menu or the
 *  sidebar, and the `xl:` classes whether either is shown, so a pixel query here would leave a
 *  reader whose default font is not 16 px a band of widths in which neither is drawn - from
 *  1280 px to 1599 px at a 20 px default, and from 960 px to 1279 px at a 12 px one. */
export const COMPACT_VIEWPORT_QUERY = "(width < 80rem)";
/** Below Tailwind's `md`: a phone, where a margin thread opens full-screen. */
export const PHONE_VIEWPORT_QUERY = "(max-width: 767px)";
/** styles.css's `narrow-or-short` variant, as a query: a phone, or any screen shorter than 500 px
 *  (a phone in landscape). The two say the same pixels, and must keep doing so. */
export const NARROW_OR_SHORT_VIEWPORT_QUERY = `${PHONE_VIEWPORT_QUERY}, (max-height: 500px)`;
/** Tailwind's `xl`: from 1280 px the issue page draws its sidebar beside its body; from 761 to
 *  1279 px the sidebar folds under the header, and at 760 px and below it stands after the body.
 *  In `rem` for `READING_PANE_QUERY`'s reason. */
export const SIDEBAR_BESIDE_BODY_QUERY = "(min-width: 80rem)";
/** Tailwind's `md` itself: true exactly when the `md:` classes apply. A caller that pairs this
 *  query with `md:` classes on the same element must keep the two in step, since a predicate a
 *  pixel out leaves a fractional viewport width - zoom, a fractional device-pixel ratio - with
 *  one answer from the query and the other from the classes. The unit matters as much as the
 *  number: Tailwind declares `md` as `48rem` (`--breakpoint-md` in its `theme.css`), and a media
 *  query's `rem` is the browser's default font size, so `768px` agrees with it only at a 16 px
 *  default; at a 20 px one the `md:` classes switch at 960 px while a pixel query still would at
 *  768. */
export const MD_VIEWPORT_QUERY = "(min-width: 48rem)";
/** Tailwind's `xl` itself, in `rem` for `MD_VIEWPORT_QUERY`'s reason: it is paired with `xl:`
 *  classes, which Tailwind declares at `80rem`, so only a `rem` query switches with them at any
 *  default font size. The Inbox splits at its own width (`INBOX_PHONE_VIEWPORT_QUERY`). */
export const READING_PANE_QUERY = "(min-width: 80rem)";
/** The Inbox page's split width, in pixels of window width: from it the list and the reading pane
 *  stand side by side, and below it the page draws its phone layout. In pixels, not `rem`, so the
 *  split stays a window width of at most 1100 px at any default font size; no Tailwind class is
 *  paired with it, and `styles.css`'s rule for the phone layout's rows names the same pixels. */
export const INBOX_SPLIT_WIDTH = 1024;
/** Below the Inbox page's split width (`INBOX_SPLIT_WIDTH`): the page's phone layout. One query
 *  decides both layouts, and range syntax makes the two the exact complement of each other at a
 *  fractional window width, so they never both hold and no width falls between them. Each query
 *  is a string literal, which the composer census reads as a width query; `useDialog.test.tsx`
 *  holds both to `INBOX_SPLIT_WIDTH`. */
export const INBOX_PHONE_VIEWPORT_QUERY = "(width < 1024px)";
/** The Inbox page's middle widths: from its split width to where the shell docks its sidebar
 *  (`COMPACT_VIEWPORT_QUERY`, in `rem` for that query's reason), where the shell draws its compact
 *  top bar and the window is too short for a tall head. There the page's inset above its head is
 *  8 px and the head stands 8 px over the columns, so that the list's first row starts near the
 *  window's top (spec R2, c-fixes row 27). It begins where `INBOX_PHONE_VIEWPORT_QUERY` ends. */
export const INBOX_TIGHT_HEAD_QUERY = "(width >= 1024px) and (width < 80rem)";

/** Whether `element` is a field the reader types text into: one that takes typed text
 *  (`takesText`) - a `<textarea>`, an `<input>` of a text-entry type, an editable element - or one
 *  whose role says it is a text box. A dialog that names such a field (`initialFocusRef`) gives it
 *  the focus in the commit that opens it, so the keys typed straight after opening are its text. A
 *  button is none: it takes no text, and a Space or an Enter typed before the reader has seen the
 *  dialog would press it - a Confirm would confirm what the dialog asks, a Close would close the
 *  dialog unread - so the dialog's own element takes those keys, and the button the focus a frame
 *  later. Nor is a `<select>`, where a key picks an option. The element is read as it is drawn
 *  when the dialog opens, not by the type its ref was declared with. */
function isTextField(element: HTMLElement): boolean {
  return takesText(element) || element.matches("[role=searchbox],[role=textbox]");
}

// Depth-counted so a picker opening inside an already-locked sheet does not unlock scroll
// when the picker (not the sheet) closes first; only the outermost acquire/release touches
// the DOM, and it restores the exact inline values a page may already have set.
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

// Every open dialog's container. Escape is a `dialog`-scope keymap binding so it works wherever
// the focus is - on its field, on the dialog itself in the first frame of one that names no text
// field or whose field took no focus as it opened, or on the page after a press on its text took
// it there; only the innermost open dialog closes.
// Two dialogs nested by DOM containment (a picker opened inside an already-open sheet) resolve by
// containment, the nested one winning regardless of which mounted its effect first. Two dialogs
// that are siblings - neither containing the other, such as the phone navigation sheet and a
// second dialog a control inside it opens without closing the sheet first - have no containment
// relationship to resolve by, so the most recently opened of the two wins instead.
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

/** Whether a dialog is open. Its Escape is then its own wherever the focus is: on its field, on
 *  the dialog itself in the frame before its control takes the focus, or on the page after a
 *  press on its text took the focus there. A layer under it that answers Escape itself leaves the
 *  key to it. */
export function dialogOpen(): boolean {
  return openDialogs.size > 0;
}

/** The mark of an element a dialog gives the focus back to as it closes where the control it was
 *  to give the focus back to has gone since. A row of the new issue page carries it, whose acts
 *  are drawn only while the row holds the focus, so a dialog opened from an act takes the act away
 *  as it takes the focus (decision 396; `NodeRow.tsx`). So does the live view's row under its
 *  message box, which holds its context ring: a ring with no reading is drawn only while its panel
 *  is open.
 *  The marked element takes the focus itself, so it carries a `tabindex` (`-1` where it is no Tab
 *  stop). */
export const DIALOG_RETURN_ATTRIBUTE = "data-dialog-return";

/** The element nearest around a control that carries `DIALOG_RETURN_ATTRIBUTE`, by the control,
 *  written as a dialog opens with the focus on that control. It is kept by the control, not on
 *  the dialog's record, because a dialog hands its target to another dialog (`handOverFocus`,
 *  `takeOverTargetOfInner`): the marked element goes with the target it stands for. */
const markedAncestors = new WeakMap<HTMLElement, HTMLElement>();

/** Where an open dialog gives the focus back when it closes; whether the hook made its element
 *  focusable, as it took the focus or for a dialog inside it to give the focus back to it, so that
 *  its frame or its cleanup takes the `tabindex` off again; whether its first frame, which
 *  points every record that gives the focus back to its element at its field (`giveBackToField`),
 *  is still to run; and whether the text field the dialog names took the focus in the commit that
 *  opened it, after which its first frame moves only a focus on its element. */
interface FocusRecord {
  firstFramePending: boolean;
  giveBackTo: HTMLElement | null;
  madeFocusable: boolean;
  namedFieldTookFocus: boolean;
}

// Every open dialog's focus record, by its element. A dialog's layout effect adds its own entry
// in the commit that opens it, and its layout cleanup deletes it in the commit that closes it;
// a commit's layout cleanups run before its passive cleanups, so a closing dialog never finds
// itself here. A record is written as its dialog opens, and by other dialogs only through four
// functions below, each in one phase: `takeOverTargetOfInner` (layout) and `giveBackToField`
// (frame) point another dialog's `giveBackTo` at the caller's element or field,
// `giveBackToEnclosing` (layout) sets the `madeFocusable` of the dialog around the caller as it
// makes that dialog's element focusable (`makeFocusableFor`), and `handOverFocus` (passive
// cleanup) gives the closing dialog's target to the dialogs that hold the focus, or, where that
// target is none, clears every target inside the closing dialog's element. A dialog's own
// frame clears its `firstFramePending`. `ownField` and `dialogOpenWithin` read the map.
const focusRecords = new Map<HTMLElement, FocusRecord>();

/** Whether an open dialog's element stands inside one of `layers`: a dialog opened from a panel
 *  and drawn inside it, which stands in front of that panel while it is open. Escape is then the
 *  dialog's wherever the focus is, and the panel passes over it and stays open behind it
 *  (`AnchoredPanel`, `usePanelDismiss`). Read from the dialogs' records, which a dialog's layout
 *  effect writes in the commit that opens it. */
export function dialogOpenWithin(layers: Iterable<Element | null>): boolean {
  for (const layer of layers) {
    if (layer === null) continue;
    for (const container of focusRecords.keys()) if (layer.contains(container)) return true;
  }
  return false;
}

/** Layout phase, by a dialog (`container`, its `record`) opening with the focus already its own
 *  (`dialogOwnsFocus`): inside its element, or in a panel of its own portalled outside it. It
 *  runs before the dialog adds its own record to the map, so every record found here is another
 *  dialog's. When an open dialog inside `container` owns the focus (`dialogOwnsFocus`), inside its
 *  element or in a panel of its own portalled outside it, and its target is outside `container` -
 *  a dialog in a child component that opened in the same commit, whose layout effect ran first -
 *  `record` takes that target over, and that dialog gives the focus back to `container` instead.
 *  Returns whether it did. The first such dialog is enough: in a chain of dialogs opened in one
 *  commit, each has already taken over the target of the one inside it, so only the outermost of
 *  them still has a target outside `container`. A focus in a panel of `container`'s own that no
 *  dialog inside `container` owns takes nothing over, and it returns false; the layout effect then
 *  tries the dialog around `container` (`giveBackToEnclosing`). It runs before that: a dialog
 *  inside `container` that opened first may already give the focus back to a dialog around
 *  `container`, and only taking its target over puts `container` between the two. */
function takeOverTargetOfInner(
  container: HTMLElement,
  active: Element | null,
  record: FocusRecord
): boolean {
  for (const [inner, innerRecord] of focusRecords) {
    const target = innerRecord.giveBackTo;
    const targetOutside = target === null || !container.contains(target);
    if (container.contains(inner) && dialogOwnsFocus(inner, active) && targetOutside) {
      record.giveBackTo = target;
      innerRecord.giveBackTo = container;
      return true;
    }
  }
  return false;
}

/** Makes `element` focusable (`tabindex="-1"`, out of the Tab order) for the dialog of `record`,
 *  and marks `record` (`madeFocusable`), unless the element already has a `tabindex`: the dialog's
 *  frame and cleanup read that mark to take off only an attribute the hook added, so an existing
 *  one, whether the page set it or the hook did earlier, and its record are left as they are. */
function makeFocusableFor(element: HTMLElement, record: FocusRecord): void {
  if (element.hasAttribute("tabindex")) return;
  element.tabIndex = -1;
  record.madeFocusable = true;
}

/** Layout phase, by a dialog (`container`, its `record`) opening with the focus in a panel of its
 *  own portalled outside its element, when no dialog inside it held that focus
 *  (`takeOverTargetOfInner`): a dialog whose layout effect runs after that of an open dialog
 *  around it, as two dialogs of one component do, the outer's hook first (`MarginSheet`). That
 *  outer dialog found the focus its own too, with no record inside it to take over, so it keeps
 *  the focused control as its target, and the control goes with this dialog's panel. So `record`
 *  gives the focus back to the nearest open dialog around `container` instead, whose element is
 *  made focusable for it unless it already is, on that dialog's own record (`makeFocusableFor`),
 *  so that its frame or its cleanup takes the `tabindex` off again. Only while that dialog's first
 *  frame is still to run: that frame points `record` at the dialog's field (`giveBackToField`)
 *  and stops its element being focusable. After that frame nothing would point `record` at the
 *  field, and the element would take the focus only through a `tabindex` that nothing takes off
 *  again, so nothing changes then, and no dialog farther out is tried. A dialog around
 *  `container` that opened in an earlier commit and whose first frame is still to run is chained
 *  to in the same way: `container` then gives the focus back to that dialog, and after its frame
 *  to its field, rather than to the focused control, which goes with the panel. */
function giveBackToEnclosing(container: HTMLElement, record: FocusRecord): void {
  let nearest: HTMLElement | undefined;
  for (const outer of focusRecords.keys()) {
    if (outer === container || !outer.contains(container)) continue;
    if (nearest === undefined || nearest.contains(outer)) nearest = outer;
  }
  if (nearest === undefined) return;
  const outerRecord = focusRecords.get(nearest);
  if (outerRecord?.firstFramePending !== true) return;
  record.giveBackTo = nearest;
  makeFocusableFor(nearest, outerRecord);
}

/** The first control of an open dialog's element that no other open dialog inside it holds: the
 *  dialog's own field, which a dialog inside it gives the focus back to. */
function ownField(container: HTMLElement): HTMLElement | undefined {
  const inner = [...focusRecords.keys()].filter(
    (other) => other !== container && container.contains(other)
  );
  return firstFocusableIn(container, (control) => !inner.some((other) => other.contains(control)));
}

/** Frame phase, by a dialog whose frame found the focus its own (`dialogOwnsFocus`) and not on
 *  its element - inside it, where a dialog opened inside it holds the focus, or in a panel of its
 *  own - or found it anywhere but its element after the dialog's named text field took the focus
 *  as it opened: every record that gives the focus back to `container` gives it back to `field`
 *  instead. */
function giveBackToField(container: HTMLElement, field: HTMLElement): void {
  for (const record of focusRecords.values()) {
    if (record.giveBackTo === container) {
      record.giveBackTo = field;
    }
  }
}

/** Passive cleanup phase, by a closing dialog: whether an open dialog holds a focus that the
 *  closing one's element `container` does not own (`dialogOwnsFocus`). That is a dialog that
 *  opened in the commit that closes this one, the focus inside its element or in a panel of its
 *  own portalled outside it, or any older open dialog whose control the reader pressed to close
 *  this one; it keeps the focus. Every open dialog that owns the focus (each of a nested chain)
 *  takes `giveBackTo`, this dialog's target, when its own is none or is inside `container`: the
 *  commit removed the control that held the focus as it opened, or it was a control of the
 *  closing dialog. A focus the closing dialog still owns has no holder: a dialog that stays
 *  mounted when it closes (the margin sheet's `aside`, the conversation's thread section) still
 *  holds the focus at its cleanup, inside its element or in a panel of its own, and an open dialog
 *  around it is no holder of that focus, though that panel's anchor is inside it too. A null
 *  return target first invalidates every target inside `container`, even when the focus has
 *  already fallen to the body and no open dialog holds it. */
function handOverFocus(container: HTMLElement | null, giveBackTo: HTMLElement | null): boolean {
  // A dialog can stay mounted inside a parent that just became hidden. Its focus may already
  // be on the body, so no holder below would visit its now-invalid return target.
  if (giveBackTo === null && container !== null) {
    for (const record of focusRecords.values()) {
      if (record.giveBackTo !== null && container.contains(record.giveBackTo)) {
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
    if (record.giveBackTo === null || container?.contains(record.giveBackTo) === true) {
      record.giveBackTo = giveBackTo;
    }
  }
  return held;
}

export interface UseDialogOptions {
  /** Element to focus first instead of the container's first focusable descendant: at once if it
   *  is a text field (`isTextField`), else a frame after the dialog's own element took the focus. */
  initialFocusRef?: RefObject<HTMLElement | null>;
  onClose: () => void;
  open: boolean;
  /** Overrides the return target at cleanup, before handing it to another dialog. Null vetoes
   *  both restoration and target inheritance; undefined uses the saved opener and its marked
   *  ancestor. An element overrides that target without taking focus from an open dialog or a
   *  panel it owns (`dialogOwnsFocus`). */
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
 * on the page, else to the body.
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
  // What held the focus before the commit that opens the dialog: the element it was opened from.
  // It is read in an insertion effect, which React runs in the mutation phase of that commit,
  // before the layout phase in which React carries out a descendant's `autoFocus` and runs every
  // layout effect - the dialog's own initial focus below among them - so it is never a focus the
  // dialog's opening moved. The layout effect below gives the focus back to it when the focus is
  // already inside the dialog's element as that effect runs: a field of the dialog that focused
  // itself by `autoFocus` holds it then, and closing the dialog unmounts that field, so closing
  // gives the focus back to the opener, as WAI-ARIA's dialog pattern has it, not to the body.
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
            // The last step of the scope's Escape: what the dialog holds takes the key first.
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

  // This dialog's record, set by its layout effect in the commit that opens it. It is read through
  // this ref because the dialog may have no element (no entry in `focusRecords`), and because the
  // passive cleanup runs after the layout cleanup has deleted the entry.
  const focusRecord = useRef<FocusRecord | null>(null);

  // The focus moves in the commit that opens the dialog, before the browser handles another
  // event, so no key typed straight after the press that opened it reaches the control that
  // opened it: a Space on Approve, behind Request changes that Shift+R opens from it, would
  // approve the document. Where it moves turns on what the dialog names as the control it opens
  // on (`initialFocusRef`):
  // - A named text field (`isTextField`) takes the focus at once. It is the control the dialog is
  //   for the reader to type into first - the search bar's box, the list of keys' filter, Create
  //   issue's title, Request changes' reason - so the keys typed straight after opening are text
  //   for it, and land in it.
  // - A dialog that names another control - a Close, a Confirm - or names none takes the focus
  //   on its own element at once, and gives it to that control, or to its first control, a frame
  //   later (the passive effect below). Such a control is a button as often as not, which a Space
  //   or an Enter typed before the reader has seen the dialog would press: a Confirm would confirm
  //   what the dialog asks, a Close would close it unread. The element takes such a key and does
  //   nothing with it. So does a dialog whose named field takes no focus as it opens (not drawn
  //   yet, or disabled).
  // The element is made focusable (`tabindex="-1"`, out of the Tab order) when it takes the focus
  // here, or when a dialog inside it is to give the focus back to it (`takeOverTargetOfInner`,
  // `giveBackToEnclosing`), unless it already is (`makeFocusableFor`). A focus the dialog already
  // owns stays where it is (`dialogOwnsFocus`): inside its element, where React runs a component's
  // layout effects after those of the components it renders, so a descendant's `autoFocus` or its
  // own layout effect has landed by now, and is left alone; or in a panel of its own, portalled
  // outside that element, which opened in the same commit and whose control took the focus as it
  // mounted. Such a focus outside its element that no dialog inside it holds makes it give the
  // focus back to the nearest open dialog around it, while that dialog's first frame is still to
  // run (`giveBackToEnclosing`). One that focuses itself in a passive effect - the margin sheet's
  // composer (`MentionComposer`'s `autoFocus`) - runs after every layout effect of the commit, so
  // its focus comes last and stays. A layout effect, so this holds whatever update opened the
  // dialog.
  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    const container = containerRef.current;
    // A shared panel or a popover this dialog would open under closes first, and hands the focus
    // it holds to its anchor, which is then where this dialog gives it back (`closeUnderDialogs`).
    if (container !== null) {
      tellPanelsDialogOpens(container);
    }
    const active = document.activeElement;
    // The focus goes back where it was before this dialog's opening moved it: where it is now, or,
    // when that is inside the dialog's element, where it was before this commit (`openerRef`).
    // Not to the body: a commit that removed the control that held the focus as it opened this
    // dialog leaves it there.
    const before = container?.contains(active) === true ? openerRef.current : active;
    const record: FocusRecord = {
      firstFramePending: true,
      giveBackTo: before instanceof HTMLElement && before !== document.body ? before : null,
      madeFocusable: false,
      namedFieldTookFocus: false,
    };
    focusRecord.current = record;
    if (before instanceof HTMLElement) {
      // A control that opens a dialog from no marked element any more keeps no earlier entry.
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
      // The dialog inside now gives the focus back to this element until this dialog's frame
      // points it at this dialog's field, so the element must take the focus until then: a
      // dialog inside that closes before that frame gives the focus to this element.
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

    // Where the dialog's element took the focus as it opened, the control the dialog names, or
    // else its first control, takes it a frame later, so a focus a descendant takes in its own
    // effect lands first and is not taken back: the margin sheet's composer focuses its text box
    // in an effect once it is on screen (`MentionComposer`'s `autoFocus` prop). Only a focus still
    // on the dialog itself, or one the dialog does not own, is moved: on the page, on the body, or
    // in a panel the dialog is drawn inside. A dialog whose named text field took the focus in the
    // commit that opened it moves only a focus on its element: the field has held the focus since
    // that commit, so a move of the focus out of the dialog is the reader's, such as an Escape that
    // took the caret out of the field and left the focus on the body (`ThreadRecord.tsx`), and a
    // frame drawn late does not undo it. A focus on its element is the hook's own, where a dialog
    // inside it gave the focus back (`giveBackToEnclosing`), and goes to the field as for any other
    // dialog. A focus the dialog owns stays (`dialogOwnsFocus`): elsewhere inside its element, or
    // in a panel of its own, portalled to the body outside that element, such as the search bar's
    // Filter panel and the Status list opened from inside it, in which the reader may already be
    // when a loaded machine draws the frame late. Where the frame moves no focus, an owned one or
    // one the reader moved out of the dialog, every record that gives the focus back to the element
    // then gives it back to the field instead (`giveBackToField`). The field is the dialog's own: a
    // control inside an open dialog inside this one is not it (`ownField`). The element then stops
    // being focusable, unless the focus is on it, so a press on the dialog's text puts the focus on
    // the page's body, as before this hook took the focus at once.
    const initialFocusFrame = window.requestAnimationFrame(() => {
      // First, on every path: from now on no frame points a record at this dialog's field, so a
      // dialog that opens inside it later chains to it no more (`giveBackToEnclosing`).
      if (record !== null) {
        record.firstFramePending = false;
      }
      if (container === null) {
        return;
      }
      const active = document.activeElement;
      const field = initialFocusRef?.current ?? ownField(container);
      if (field === undefined) {
        // No field of its own: the element keeps the focus it has, stays focusable, and stays
        // the target a dialog inside it gives the focus back to.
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
      // The dialog itself holds the focus in the first frame of one that names no text field, or
      // whose field took no focus as it opened: Tab goes to its first control and Shift+Tab to its
      // last, not to the page behind it.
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

    // A passive effect's cleanup, so the focus goes back after the commit that closes the dialog
    // has drawn the page under it: a control that commit enables again takes the focus. The page
    // does not scroll to it: a reader who scrolled while the dialog was up stays where they
    // scrolled to.
    return () => {
      window.cancelAnimationFrame(initialFocusFrame);
      openDialogs.delete(container);
      container?.removeEventListener("keydown", handleTab);
      stopBeingFocusable();
      scrollLock.release();
      const override = restoreFocusToRef.current?.();
      const giveBackTo = override === undefined ? (record?.giveBackTo ?? null) : override;
      if (handOverFocus(container, giveBackTo) || override === null) return;
      if (override !== undefined) {
        override.focus({ preventScroll: true });
        return;
      }
      const returnTo = giveBackTo === null ? undefined : markedAncestors.get(giveBackTo);
      if (
        giveBackTo !== null &&
        !document.contains(giveBackTo) &&
        returnTo !== undefined &&
        document.contains(returnTo)
      ) {
        returnTo.focus({ preventScroll: true });
        return;
      }
      if (giveBackTo !== null && document.contains(giveBackTo)) {
        giveBackTo.focus({ preventScroll: true });
      } else {
        document.body.focus({ preventScroll: true });
      }
    };
  }, [open, initialFocusRef]);

  return { containerRef };
}

/** Tracks a media query so mobile-only dialog behaviour does not activate on desktop. */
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

/** Closes an open overlay when the route changes under the reader. A push or a pop is the reader
 *  moving and closes it; the mount render does not. A `replace` is two different things, which
 *  the navigation type alone cannot tell apart, so the rule turns on the address. A replace that
 *  moves the address is the page correcting itself under a reader who has not moved - a route
 *  settling in place, a filter or a selection writing itself into the address - and leaves the
 *  overlay open; closing on a key change alone shut the command bar a reader opened over a
 *  project page still redirecting its bare path (dispatch://INFRA-2452). A replace that leaves
 *  the address unchanged is the reader moving: React Router makes a `<Link>` click a replace
 *  whenever the link's target equals the address already shown, as the Inbox drawer's owner link
 *  to the issue being read is, and that click closes the overlay. Key and address are both
 *  recorded on every run, so the next navigation is compared against the location the reader is
 *  on. */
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
