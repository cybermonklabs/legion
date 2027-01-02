import { type RefObject, useLayoutEffect } from "react";

import { SCROLLER_LABELS } from "./scroller-labels";

const DIAGRAM_PREVIEW = "dispatch-mermaid-preview";

const SCROLLABLE = `pre, table, .${DIAGRAM_PREVIEW}, [style*="overflow"]`;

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
  if (scroller.localName === "table" || scroller.querySelector(":scope > table") !== null) {
    return SCROLLER_LABELS.table;
  }
  if (scroller.classList.contains(DIAGRAM_PREVIEW)) return SCROLLER_LABELS.diagram;
  return SCROLLER_LABELS.content;
}

interface ObserveScrollersOptions {
  readonly name: string | undefined;
  readonly selfOnly: boolean;
}

interface RegisteredWatcher {
  readonly root: HTMLElement;
  readonly selfOnly: boolean;
  readonly sync: () => void;
}

const watchersByRoot = new WeakMap<HTMLElement, RegisteredWatcher[]>();

const activeWithScrollers = new Set<RegisteredWatcher>();

function ownerOf(scroller: HTMLElement): RegisteredWatcher | undefined {
  const editor = scroller.closest(".ProseMirror");
  let cursor: HTMLElement | null = scroller;
  while (cursor !== null) {
    if (editor !== null && !editor.contains(cursor)) return undefined;
    const owner = watchersByRoot
      .get(cursor)
      ?.filter((watcher) => !watcher.selfOnly || watcher.root === scroller)
      .at(-1);
    if (owner !== undefined) return owner;
    cursor = cursor.parentElement;
  }
  return undefined;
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

function observeScrollers(
  element: HTMLElement,
  { name, selfOnly }: ObserveScrollersOptions
): () => void {
  let disposed = false;

  const named = new Map<HTMLElement, { label: string | null; role: string | null }>();

  const giveBack = (scroller: HTMLElement): void => {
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

    const owned = found.filter((scroller) => ownerOf(scroller) === watcher && scrolls(scroller));
    const kept = new Map<HTMLElement, string>(
      owned.filter(overflows).map((scroller) => [scroller, name ?? scrollerName(scroller)] as const)
    );

    for (const scroller of [...named.keys()]) {
      if (!kept.has(scroller)) giveBack(scroller);
    }

    for (const [scroller, label] of kept) {
      if (!named.has(scroller)) {
        named.set(scroller, {
          label: scroller.getAttribute("aria-label"),
          role: scroller.getAttribute("role"),
        });
      }
      if (scroller.getAttribute("aria-label") !== label) scroller.setAttribute("aria-label", label);
      if (scroller.localName !== "table" && scroller.getAttribute("role") !== "region") {
        scroller.setAttribute("role", "region");
      }
    }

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

  let scheduled = false;
  const pass = (): void => {
    if (scheduled) return;
    scheduled = true;
    queueMicrotask(() => {
      scheduled = false;
      sync();
    });
  };

  const watcher: RegisteredWatcher = {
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
    notifyOverlapping(watcher);
  };
}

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
    return observeScrollers(element, { name, selfOnly });
  }, [box, enabled, name, selfOnly]);
}
