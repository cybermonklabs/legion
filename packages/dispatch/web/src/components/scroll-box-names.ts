import { type RefObject, useLayoutEffect } from "react";

import { SCROLLER_LABELS } from "./scroller-labels";

const DIAGRAM_PREVIEW = "dispatch-mermaid-preview";

const TABLE_SCROLL_BOX = "[data-markdown-table-scroll]";
const FRAMED_TABLE = `${TABLE_SCROLL_BOX} > table`;

const SCROLLABLE = `pre, table, ${TABLE_SCROLL_BOX}, .${DIAGRAM_PREVIEW}, [style*="overflow"]`;

export const KEPT_SCROLLER = "data-kept-scroller";

export const PARKED_SCROLLER = "data-parked-scroller";

function scrolls(element: Element): boolean {
  const { overflowX, overflowY } = getComputedStyle(element);
  return [overflowX, overflowY].some((overflow) => overflow === "auto" || overflow === "scroll");
}

export function overflows(element: Element): boolean {
  return element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight;
}

function typedInEditor(record: MutationRecord): boolean {
  return record.type === "characterData" && record.target.parentElement?.isContentEditable === true;
}

function scrollerName(scroller: HTMLElement): string {
  if (scroller.localName === "pre") return SCROLLER_LABELS.code;
  if (
    scroller.localName === "table" ||
    scroller.matches(TABLE_SCROLL_BOX) ||
    scroller.querySelector(":scope > table") !== null
  ) {
    return SCROLLER_LABELS.table;
  }
  if (scroller.classList.contains(DIAGRAM_PREVIEW)) return SCROLLER_LABELS.diagram;
  return SCROLLER_LABELS.content;
}

type ScrollerMode = "name-only" | "out-of-tab-order";

export type RowFocus = "held" | "elsewhere";

interface ObserveScrollersOptions {
  readonly mode: ScrollerMode;
  readonly rowFocus?: RowFocus;
  readonly name?: string;
  readonly selfOnly?: boolean;
  readonly onControls?: (kept: ReadonlySet<HTMLElement>) => void;
}

interface RegisteredWatcher {
  readonly holdsFocus: boolean;
  readonly mode: ScrollerMode;
  readonly root: HTMLElement;
  readonly selfOnly: boolean;
  readonly sync: () => void;
}

const watchersByRoot = new WeakMap<HTMLElement, RegisteredWatcher[]>();

const activeWithScrollers = new Set<RegisteredWatcher>();
const tableOverflow = new WeakMap<HTMLElement, boolean>();

export function updateRowTableOverflow(scroller: HTMLElement, overflowing: boolean): boolean {
  tableOverflow.set(scroller, overflowing);
  const watcher = ownerOf(scroller);
  if (watcher?.mode !== "out-of-tab-order") return false;
  watcher.sync();
  return true;
}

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
  for (const other of [...activeWithScrollers]) {
    if (other === watcher) continue;
    if (watcher.root.contains(other.root) || other.root.contains(watcher.root)) {
      other.sync();
    }
  }
}

export function observeScrollers(
  element: HTMLElement,
  { mode, name, onControls, rowFocus, selfOnly = false }: ObserveScrollersOptions
): () => void {
  const manageTabOrder = mode === "out-of-tab-order";
  const keeps = rowFocus === "held";
  const parks = manageTabOrder && rowFocus === "elsewhere";
  const namesOverflowing = !manageTabOrder || keeps;
  const skip = manageTabOrder ? FRAMED_TABLE : `${FRAMED_TABLE}, ${TABLE_SCROLL_BOX}`;
  let disposed = false;

  const named = new Map<HTMLElement, { label: string | null; role: string | null }>();

  const parked = new Set<HTMLElement>();
  const unpark = (scroller: HTMLElement): void => {
    parked.delete(scroller);
    scroller.removeAttribute(PARKED_SCROLLER);
  };

  const giveBack = (scroller: HTMLElement): void => {
    if (manageTabOrder) scroller.removeAttribute(KEPT_SCROLLER);
    const before = named.get(scroller);
    if (before === undefined) return;
    named.delete(scroller);
    for (const [attribute, value] of [
      ["aria-label", before.label],
      ["role", before.role],
    ] as const) {
      if (value === null) scroller.removeAttribute(attribute);
      else scroller.setAttribute(attribute, value);
    }
  };

  const sized = new Set<Element>();
  let sizes: ResizeObserver | undefined;
  const ensureSizes = (): ResizeObserver | undefined => {
    if (typeof ResizeObserver === "undefined") return undefined;
    if (sizes === undefined) sizes = new ResizeObserver(() => sync());
    return sizes;
  };

  const sync = (): void => {
    if (disposed) return;

    const found = selfOnly ? [element] : [...element.querySelectorAll<HTMLElement>(SCROLLABLE)];

    if (found.length > 0) activeWithScrollers.add(watcher);
    else activeWithScrollers.delete(watcher);

    const owned = found.filter(
      (scroller) =>
        !scroller.matches(skip) &&
        ownerOf(scroller) === watcher &&
        (scroller.matches(TABLE_SCROLL_BOX) || scrolls(scroller))
    );
    const kept = new Map<HTMLElement, string>(
      namesOverflowing
        ? owned
            .filter((scroller) =>
              scroller.matches(TABLE_SCROLL_BOX)
                ? tableOverflow.get(scroller) === true
                : overflows(scroller)
            )
            .map((scroller) => [scroller, name ?? scrollerName(scroller)] as const)
        : []
    );

    if (onControls !== undefined) onControls(kept.size === 0 ? EMPTY_KEPT : new Set(kept.keys()));

    for (const scroller of [...named.keys()]) {
      if (!kept.has(scroller)) giveBack(scroller);
    }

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
        named.set(scroller, {
          label: scroller.getAttribute("aria-label"),
          role: scroller.getAttribute("role"),
        });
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

    if (!namesOverflowing) return;
    if (owned.length === 0) {
      for (const target of sized) sizes?.unobserve(target);
      sized.clear();
      return;
    }
    const observer = ensureSizes();
    if (observer === undefined) return;
    const wanted = new Set<Element>(
      [element, ...owned].filter((scroller) => !scroller.matches(TABLE_SCROLL_BOX))
    );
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
