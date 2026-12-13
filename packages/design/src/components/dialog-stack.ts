import { tellPanelsDialogOpens } from "./panel-nesting";

type DialogOwnership = {
  parent?: () => HTMLElement | null;
  panel?: () => HTMLElement | null;
  returnTo?: (target: HTMLElement) => void;
};

const openDialogs = new Map<HTMLElement, DialogOwnership>();

function isAncestor(outer: HTMLElement, inner: HTMLElement): boolean {
  for (
    let current: HTMLElement | null | undefined = inner;
    current;
    current = openDialogs.get(current)?.parent?.()
  ) {
    if (current === outer || outer.contains(current)) return true;
  }
  return false;
}

function innermostOpenDialog(): HTMLElement | undefined {
  let innermost: HTMLElement | undefined;
  for (const container of openDialogs.keys()) {
    if (innermost === undefined || !isAncestor(container, innermost)) innermost = container;
  }
  return innermost;
}

export function dialogOpen(): boolean {
  return openDialogs.size > 0;
}

/** React ownership survives the library's portals; DOM containment alone does not. */
export function registerOpenDialog(
  container: HTMLElement,
  ownership: DialogOwnership = {}
): () => void {
  openDialogs.set(container, ownership);
  const returnTo = tellPanelsDialogOpens(container, ownership.panel?.(), (node) => {
    if (node === null) return false;
    if (container.contains(node)) return true;
    for (const child of openDialogs.keys()) {
      if (child !== container && isAncestor(container, child) && child.contains(node)) return true;
    }
    return false;
  });
  if (returnTo) ownership.returnTo?.(returnTo);
  return () => {
    openDialogs.delete(container);
  };
}

export function isInnermostDialog(container: HTMLElement | null): boolean {
  return container !== null && innermostOpenDialog() === container;
}

export const DIALOG_RETURN_ATTRIBUTE = "data-dialog-return";

export function dialogOpenWithin(layers: Iterable<Element | null>): boolean {
  for (const layer of layers) {
    if (layer === null) continue;
    for (const [container, ownership] of openDialogs) {
      const origin = ownership.panel?.();
      if (layer.contains(container) || (origin && layer.contains(origin))) return true;
    }
  }
  return false;
}
