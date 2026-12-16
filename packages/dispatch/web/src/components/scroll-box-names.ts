import { type RefObject, useLayoutEffect } from "react";

import { SCROLLER_LABELS } from "./scroller-labels";

/** The class `mermaid-diagrams.ts`'s `drawBlock` gives a drawn diagram's preview, which scrolls
 *  sideways when the diagram is wider than the words (`styles.css`). */
const DIAGRAM_PREVIEW = "dispatch-mermaid-preview";

/** Every element in drawn words that can scroll its own content: the ones `styles.css` gives an
 *  `overflow-x: auto` - a code block's `pre` and a table (in a node's words, a document's reading,
 *  an ask block's footer), and a drawn diagram's preview (`DIAGRAM_PREVIEW`) - and one whose own
 *  `style` sets its overflow. A row's words hold hundreds of elements, and a style read for each
 *  of them cost seconds of a large issue's load, so a pass reads the style only of these. */
const SCROLLABLE = `pre, table, .${DIAGRAM_PREVIEW}, [style*="overflow"]`;

/** The mark of a scroller that keeps a Tab stop of its own, so that a tree's keys can tell it from
 *  a row's other controls. A key the browser scrolls it by (the arrows, Home and End), pressed on
 *  a box that carries it or inside one, is the browser's: it scrolls the box, and no row of the
 *  tree moves or folds for it. Whoever keeps a box's stop sets the mark, and takes it off where
 *  the stop goes. */
export const KEPT_SCROLLER = "data-kept-scroller";

/** The mark of a scroller `useOutOfTabOrder` holds out of the tab order for a row that does not
 *  hold the focus, and keeps as a Tab stop (`KEPT_SCROLLER`) once the row does: the row's keys
 *  give it back its stop, so its content has a keyboard path while the tab order lacks it. A
 *  text drawn with no row focus wired to it has no keys that bring a scroller back, and marks
 *  none. The mark goes where the scroller is kept, is given back, or its watcher ends. */
export const PARKED_SCROLLER = "data-parked-scroller";

/** The mark of a scroller whose `aria-label` and `role` a watcher wrote, holding the scroller's
 *  own (`ownOf`). The highlighter's coloured copy of a code block (`cloneNode(true)`) carries the
 *  watcher's name, role and mark: a watcher takes such a copy's own name and role from the mark,
 *  so it gives back what the scroller had before it was named, as it does for the scroller. */
const NAMED_SCROLLER = "data-named-scroller";

interface OwnName {
  readonly label: string | null;
  readonly role: string | null;
}

/** The name and role `scroller` had before a watcher named it: what its mark holds, or, for a
 *  scroller no watcher named, its attributes as they stand. */
function ownOf(scroller: HTMLElement): OwnName {
  const mark = scroller.getAttribute(NAMED_SCROLLER);
  if (mark === null) {
    return { label: scroller.getAttribute("aria-label"), role: scroller.getAttribute("role") };
  }
  const [label, role] = JSON.parse(mark) as [string | null, string | null];
  return { label, role };
}

/** Whether `element`'s overflow lets it scroll its own content, on either axis. Firefox makes
 *  such an element a Tab stop of its own once its content runs past its box (and Chromium/WebKit
 *  do so while no control inside it is in the tab order). */
function scrolls(element: Element): boolean {
  const { overflowX, overflowY } = getComputedStyle(element);
  return [overflowX, overflowY].some((overflow) => overflow === "auto" || overflow === "scroll");
}

/** Whether `element`'s content runs past its box on either axis, so it has somewhere to scroll. */
export function overflows(element: Element): boolean {
  return element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight;
}

/** Whether `record` is text changed in place inside an editable region: a keystroke in an editor
 *  that a watched box holds, such as a Spec statement's document stage (`SpecFilterBody.tsx`).
 *  It changes no scroller a watcher owns: a scroller inside the editor is never owned from
 *  outside it (`ownerOf`), the editor names its own (`@legion/proof-editor`'s
 *  `scrollerNamesPlugin`), and the box an editor scrolls in takes no Tab stop while the document
 *  takes typing (`EditorBox`'s `takesTyping`). So a watcher skips it, and a keystroke costs no
 *  pass. */
function typedInEditor(record: MutationRecord): boolean {
  return record.type === "characterData" && record.target.parentElement?.isContentEditable === true;
}

/** The name a scroller carries while its content runs past its box, by what it scrolls: a code
 *  block; a table, itself or the one its wrapper holds; a drawn diagram; and anything else by the
 *  word for content. */
function scrollerName(scroller: HTMLElement): string {
  if (scroller.localName === "pre") return SCROLLER_LABELS.code;
  if (scroller.localName === "table" || scroller.querySelector(":scope > table") !== null) {
    return SCROLLER_LABELS.table;
  }
  if (scroller.classList.contains(DIAGRAM_PREVIEW)) return SCROLLER_LABELS.diagram;
  return SCROLLER_LABELS.content;
}

/**
 * - `"name-only"`: names each owned overflowing scroller (`aria-label`, plus `role="region"`
 *   unless it is a `<table>`), writing neither `tabindex` nor a mark (`KEPT_SCROLLER`,
 *   `PARKED_SCROLLER`).
 * - `"out-of-tab-order"`: takes every owned scroller out of the tab order (`tabIndex = -1`),
 *   except when `rowFocus` is `"held"` and the scroller overflows, in which case it keeps
 *   `tabIndex = 0`, `data-kept-scroller=""`, `aria-label` and (for non-`table`) `role="region"`.
 *   Where `rowFocus` is `"elsewhere"`, it also marks each scroller it takes out
 *   `data-parked-scroller=""`.
 */
type ScrollerMode = "name-only" | "out-of-tab-order";

/** How the focus of the row that draws a text stands, for a row whose keys bring the focus to
 *  that text's words. `"held"`: the row holds the focus. `"elsewhere"`: the row's keys bring
 *  the focus to the words, but the row does not hold it now. A text drawn with no such row has
 *  no row focus to name, and says neither. */
export type RowFocus = "held" | "elsewhere";

interface ObserveScrollersOptions {
  readonly mode: ScrollerMode;
  /** Applies only to `"out-of-tab-order"`, and says how the focus of the row that draws the
   *  scrollers stands. `"held"`: the row holds the focus, and overflowing scrollers stay in the
   *  tab order. `"elsewhere"`: the row passes its focus on but does not hold it, so the
   *  scrollers are taken out and marked `PARKED_SCROLLER`. Left out: no row's focus is wired to
   *  the scrollers, so they are taken out and marked with nothing. */
  readonly rowFocus?: RowFocus;
  /** For a `selfOnly` box, the name it carries while it overflows, in place of the one
   *  `scrollerName` gives by what it scrolls. */
  readonly name?: string;
  /** When true, watches `element` itself as the single scroller (such as `TableShell`'s scroll
   *  box) rather than querying `SCROLLABLE` descendants. */
  readonly selfOnly?: boolean;
  /** Called during each pass with the scrollers this pass kept in the tab order, so
   *  `useOutOfTabOrder` can untab non-kept controls in the same layout pass. */
  readonly onControls?: (kept: ReadonlySet<HTMLElement>) => void;
}

interface RegisteredWatcher {
  readonly holdsFocus: boolean;
  readonly mode: ScrollerMode;
  readonly root: HTMLElement;
  readonly selfOnly: boolean;
  readonly sync: () => void;
}

/** Active watchers indexed by their root element, so ownership resolves in O(DOM depth). */
const watchersByRoot = new WeakMap<HTMLElement, RegisteredWatcher[]>();

/** Active watchers whose subtree held at least one element that may scroll (`SCROLLABLE`, or the
 *  box itself for `selfOnly`) at their last pass, so mount/unmount of an overlapping watcher only
 *  notifies watchers that may have a scroller to yield or reclaim. */
const activeWithScrollers = new Set<RegisteredWatcher>();

/**
 * The single watcher that owns `scroller` right now, or `undefined` where none does:
 * - Never crosses out of a `.ProseMirror` editor to a watcher outside it (ProseMirror manages its
 *   own DOM; a host portal inside a non-editable slot such as an ask footer has its own root
 *   inside `.ProseMirror`).
 * - An `"out-of-tab-order"` watcher outranks `"name-only"` (so a body inside an outline row never
 *   fights `useOutOfTabOrder`), and among `"out-of-tab-order"` watchers one whose row holds the
 *   focus outranks one whose row does not; ties go to the innermost watcher.
 */
function ownerOf(scroller: HTMLElement): RegisteredWatcher | undefined {
  const editor = scroller.closest(".ProseMirror");
  let best: RegisteredWatcher | undefined;
  let cursor: HTMLElement | null = scroller;
  while (cursor !== null) {
    if (editor !== null && !editor.contains(cursor)) break;
    const list = watchersByRoot.get(cursor);
    if (list !== undefined) {
      for (let index = list.length - 1; index >= 0; index -= 1) {
        const candidate = list[index];
        if (candidate === undefined) continue;
        if (candidate.selfOnly && candidate.root !== scroller) continue;
        if (best === undefined) {
          best = candidate;
        } else if (
          candidate.mode === "out-of-tab-order" &&
          (best.mode !== "out-of-tab-order" || (candidate.holdsFocus && !best.holdsFocus))
        ) {
          best = candidate;
        }
      }
    }
    cursor = cursor.parentElement;
  }
  return best;
}

function registerWatcher(watcher: RegisteredWatcher): void {
  const list = watchersByRoot.get(watcher.root);
  if (list === undefined) watchersByRoot.set(watcher.root, [watcher]);
  else list.push(watcher);
}

function unregisterWatcher(watcher: RegisteredWatcher): void {
  activeWithScrollers.delete(watcher);
  const list = watchersByRoot.get(watcher.root);
  if (list === undefined) return;
  const index = list.indexOf(watcher);
  if (index !== -1) list.splice(index, 1);
  if (list.length === 0) watchersByRoot.delete(watcher.root);
}

function notifyOverlapping(watcher: RegisteredWatcher): void {
  // Snapshot because each `other.sync()` may add/remove itself from `activeWithScrollers`.
  for (const other of [...activeWithScrollers]) {
    if (other === watcher) continue;
    if (watcher.root.contains(other.root) || other.root.contains(watcher.root)) {
      other.sync();
    }
  }
}

/**
 * Watches `element` for scroll boxes and names (or takes out of the tab order) each scroller it
 * owns, watching child-list changes, text changed in place and size changes, and restoring each
 * scroller's own `aria-label` and `role` when its content fits or on cleanup.
 */
export function observeScrollers(
  element: HTMLElement,
  { mode, name, onControls, rowFocus, selfOnly = false }: ObserveScrollersOptions
): () => void {
  const manageTabOrder = mode === "out-of-tab-order";
  const keeps = rowFocus === "held";
  const parks = manageTabOrder && rowFocus === "elsewhere";
  const namesOverflowing = !manageTabOrder || keeps;
  let disposed = false;

  // Each scroller this run named, with its own name and role as they stood before.
  const named = new Map<HTMLElement, OwnName>();

  // Each scroller this run marked `PARKED_SCROLLER`.
  const parked = new Set<HTMLElement>();
  const unpark = (scroller: HTMLElement): void => {
    parked.delete(scroller);
    scroller.removeAttribute(PARKED_SCROLLER);
  };

  const giveBack = (scroller: HTMLElement): void => {
    if (manageTabOrder) scroller.removeAttribute(KEPT_SCROLLER);
    const before =
      named.get(scroller) ?? (scroller.hasAttribute(NAMED_SCROLLER) ? ownOf(scroller) : undefined);
    if (before === undefined) return;
    named.delete(scroller);
    scroller.removeAttribute(NAMED_SCROLLER);
    for (const [attribute, value] of [
      ["aria-label", before.label],
      ["role", before.role],
    ] as const) {
      if (value === null) scroller.removeAttribute(attribute);
      else scroller.setAttribute(attribute, value);
    }
  };

  // Created the first time this watcher owns a scroller, and kept until cleanup, so plain text
  // bodies with no scrollers allocate no `ResizeObserver`.
  const sized = new Set<Element>();
  let sizes: ResizeObserver | undefined;
  const ensureSizes = (): ResizeObserver | undefined => {
    if (typeof ResizeObserver === "undefined") return undefined;
    if (sizes === undefined) sizes = new ResizeObserver(() => sync());
    return sizes;
  };

  const sync = (): void => {
    if (disposed) return;

    // Read every candidate's owner, then the computed style of each this watcher owns, then its
    // overflow, before writing any attribute: reads cost at most one style pass and one layout,
    // and read no style of a scroller another watcher owns.
    const found = selfOnly ? [element] : [...element.querySelectorAll<HTMLElement>(SCROLLABLE)];

    if (found.length > 0) activeWithScrollers.add(watcher);
    else activeWithScrollers.delete(watcher);

    const owned = found.filter((scroller) => ownerOf(scroller) === watcher && scrolls(scroller));
    const kept = new Map<HTMLElement, string>(
      namesOverflowing
        ? owned
            .filter(overflows)
            .map((scroller) => [scroller, name ?? scrollerName(scroller)] as const)
        : []
    );

    if (onControls !== undefined) onControls(kept.size === 0 ? EMPTY_KEPT : new Set(kept.keys()));

    // Give back any previously named scroller that is no longer overflowing, left the box, or
    // moved to another owner.
    for (const scroller of [...named.keys()]) {
      if (!kept.has(scroller)) giveBack(scroller);
    }

    // Take the mark off any parked scroller that left the box, no longer scrolls, or moved to
    // another owner.
    if (parked.size > 0) {
      const stillOwned = new Set(owned);
      for (const scroller of [...parked]) {
        if (!stillOwned.has(scroller)) unpark(scroller);
      }
    }

    for (const scroller of owned) {
      const label = kept.get(scroller);
      if (label === undefined) {
        if (manageTabOrder && scroller.getAttribute("tabindex") !== "-1") scroller.tabIndex = -1;
        if (parks) {
          parked.add(scroller);
          if (!scroller.hasAttribute(PARKED_SCROLLER)) scroller.setAttribute(PARKED_SCROLLER, "");
        }
        giveBack(scroller);
        continue;
      }
      if (!named.has(scroller)) {
        const own = ownOf(scroller);
        named.set(scroller, own);
        scroller.setAttribute(NAMED_SCROLLER, JSON.stringify([own.label, own.role]));
      }
      if (manageTabOrder) {
        if (scroller.getAttribute("tabindex") !== "0") scroller.tabIndex = 0;
        if (!scroller.hasAttribute(KEPT_SCROLLER)) scroller.setAttribute(KEPT_SCROLLER, "");
      }
      if (scroller.getAttribute("aria-label") !== label) scroller.setAttribute("aria-label", label);
      if (scroller.localName !== "table" && scroller.getAttribute("role") !== "region") {
        scroller.setAttribute("role", "region");
      }
    }

    // Watch the box and each owned scroller once (plus direct children for `selfOnly`, so a
    // `TableShell` reacts when its `<table>` widens without the wrapper's own width changing),
    // and let go of any element that left.
    if (!namesOverflowing) return;
    if (owned.length === 0) {
      for (const target of sized) sizes?.unobserve(target);
      sized.clear();
      return;
    }
    const observer = ensureSizes();
    if (observer === undefined) return;
    const wanted = new Set<Element>([element, ...owned]);
    if (selfOnly) {
      for (const child of element.children) wanted.add(child);
    }
    for (const target of sized) {
      if (wanted.has(target)) continue;
      observer.unobserve(target);
      sized.delete(target);
    }
    for (const target of wanted) {
      if (sized.has(target)) continue;
      observer.observe(target);
      sized.add(target);
    }
  };

  // A `"name-only"` watcher runs its first pass, and each pass an overlapping watcher's mount or
  // unmount asks of it (`watcher.sync`), in one microtask, as the editor's `scrollerNamesPlugin`
  // does: a body then reads no style and no layout inside the commit that paints it, and reads
  // its scrollers' owners once every watcher of that commit has registered. An
  // `"out-of-tab-order"` pass stays synchronous, so `onControls` takes a row's controls out of the
  // tab order in the layout pass that draws them.
  let scheduled = false;
  const pass = manageTabOrder
    ? sync
    : (): void => {
        if (scheduled) return;
        scheduled = true;
        queueMicrotask(() => {
          scheduled = false;
          sync();
        });
      };

  const watcher: RegisteredWatcher = {
    holdsFocus: keeps,
    mode,
    root: element,
    selfOnly,
    sync: pass,
  };

  registerWatcher(watcher);
  notifyOverlapping(watcher);
  pass();

  // Text changed in place counts as much as a node added or removed: React writes each longer
  // text into an element's one text node, so a tool call's arguments that stream in run past their
  // box with nothing added and the box's size held. The observer hands every change of one task
  // to one callback, so a streaming body runs one pass per frame, after the frame's commit and
  // not inside it.
  const watching = new MutationObserver((records) => {
    if (!records.every(typedInEditor)) sync();
  });
  watching.observe(element, { characterData: true, childList: true, subtree: true });

  return () => {
    disposed = true;
    watching.disconnect();
    sizes?.disconnect();
    sized.clear();
    unregisterWatcher(watcher);
    for (const scroller of [...named.keys()]) giveBack(scroller);
    for (const scroller of [...parked]) unpark(scroller);
    notifyOverlapping(watcher);
  };
}

const EMPTY_KEPT: ReadonlySet<HTMLElement> = new Set();

/**
 * Names every overflowing scroll box inside `box` (or `box` itself with `selfOnly`) by the shared
 * `scrollerName` rule, or a `selfOnly` box by `name` where one is given, without writing any
 * `tabindex` or mark (`KEPT_SCROLLER`, `PARKED_SCROLLER`). Yields to an enclosing
 * `useOutOfTabOrder` when one manages the same subtree.
 */
export function useNamedScrollers(
  box: RefObject<HTMLElement | null>,
  {
    enabled = true,
    name,
    selfOnly = false,
  }: { readonly enabled?: boolean; readonly name?: string; readonly selfOnly?: boolean } = {}
): void {
  useLayoutEffect(() => {
    const element = box.current;
    if (!enabled || element === null) return;
    return observeScrollers(element, { mode: "name-only", name, selfOnly });
  }, [box, enabled, name, selfOnly]);
}
