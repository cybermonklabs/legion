import { nodeRouteFromHref, referenceRouteFromHref } from "../refs/routes";

const MARKS: Readonly<Record<string, true>> = {
  B: true,
  CODE: true,
  DEL: true,
  EM: true,
  I: true,
  MARK: true,
  S: true,
  STRONG: true,
  SUB: true,
  SUP: true,
  U: true,
};

function marksOnly(node: Node | null, child: Node): node is HTMLElement {
  return (
    node instanceof HTMLElement &&
    MARKS[node.tagName] === true &&
    node.childNodes.length === 1 &&
    node.firstChild === child
  );
}

const OWNED = "[data-dispatch-ref], [data-dispatch-picture], [data-row-reference]";

function joinable(anchor: HTMLAnchorElement): boolean {
  const href = anchor.getAttribute("href");
  if (href === null || anchor.matches(OWNED)) return false;
  const only = anchor.firstChild;
  if (
    anchor.childNodes.length === 1 &&
    only instanceof Element &&
    only.matches("img[data-link], [data-dispatch-picture]")
  ) {
    return false;
  }
  const address = anchor.getAttribute("data-dispatch-href") ?? href;
  return (
    !address.startsWith("dispatch://") &&
    referenceRouteFromHref(address) === undefined &&
    nodeRouteFromHref(address) === undefined
  );
}

const TAB_INDEX = "tabindex";

function sameAttributes(a: Element, b: Element): boolean {
  if (
    a.attributes.length - Number(a.hasAttribute(TAB_INDEX)) !==
    b.attributes.length - Number(b.hasAttribute(TAB_INDEX))
  ) {
    return false;
  }
  for (const { name, value } of a.attributes) {
    if (name !== TAB_INDEX && b.getAttribute(name) !== value) return false;
  }
  return true;
}

function linkOf(node: Node | null): HTMLAnchorElement | null {
  if (node instanceof HTMLAnchorElement) return joinable(node) ? node : null;
  const inner = node?.firstChild ?? null;
  return inner !== null && marksOnly(node, inner) ? linkOf(inner) : null;
}

export function joinSplitLinks(element: Element): void {
  while (joinPass(element)) {}
}

function joinPass(element: Element): boolean {
  let joined = false;
  for (const anchor of [...element.querySelectorAll<HTMLAnchorElement>("a")]) {
    if (!element.contains(anchor) || !joinable(anchor)) continue;
    let piece: ChildNode = anchor;
    while (piece.parentElement !== element && marksOnly(piece.parentElement, piece)) {
      piece = piece.parentElement;
    }
    const run: ChildNode[] = [piece];
    for (let next = piece.nextSibling; next !== null; next = next.nextSibling) {
      const link = linkOf(next);
      if (link === null || !sameAttributes(link, anchor)) break;
      run.push(next);
    }
    if (run.length > 1) {
      join(anchor, run);
      joined = true;
    }
  }
  return joined;
}

function join(joined: HTMLAnchorElement, run: readonly ChildNode[]): void {
  for (const [at, piece] of run.entries()) {
    const link = linkOf(piece);
    if (link === null) continue;
    if (piece === link) {
      if (at > 0) {
        joined.append(...link.childNodes);
        link.remove();
      }
      continue;
    }
    link.replaceWith(...link.childNodes);
    if (at === 0) piece.before(joined);
    joined.append(piece);
  }
}
