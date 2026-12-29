const dialogOrigins = new Map<HTMLElement, HTMLElement>();

export function noteDialogOrigin(container: HTMLElement, origin: HTMLElement): () => void {
  dialogOrigins.set(container, origin);
  return () => {
    dialogOrigins.delete(container);
  };
}

function originOf(node: Node): HTMLElement | null {
  let innermost: HTMLElement | null = null;
  for (const container of dialogOrigins.keys()) {
    if (!container.contains(node)) continue;
    if (innermost === null || innermost.contains(container)) innermost = container;
  }
  const origin = innermost === null ? undefined : dialogOrigins.get(innermost);
  return origin === undefined || !origin.isConnected ? null : origin;
}

export function pageNodeOf<T extends Node>(node: T): T | HTMLElement {
  let at: T | HTMLElement = node;
  for (let origin = originOf(at); origin !== null; origin = originOf(at)) at = origin;
  return at;
}

export function containsInPage(region: Node | null | undefined, node: Node | null): boolean {
  if (region == null || node === null) return false;
  for (let at: Node | null = node; at !== null; at = originOf(at)) {
    if (region.contains(at)) return true;
  }
  return false;
}
