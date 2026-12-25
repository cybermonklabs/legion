import type { ReferenceReading } from "@legion/contracts";

import { markdownClassName } from "./markdown-engine";
import type { ReferenceAnchor } from "./RefLink";
import { buildDispatchReference } from "./routes";

export interface CopiedReference {
  readonly address: string;
  readonly element: Element;
  readonly reads: ReferenceReading;
}

const registered = new Map<HTMLElement, () => readonly CopiedReference[]>();

export function registerCopiedReferences(
  root: HTMLElement,
  read: () => readonly CopiedReference[]
): () => void {
  if (registered.size === 0) {
    document.addEventListener("copy", copyReferences);
  }
  registered.set(root, read);
  return () => {
    registered.delete(root);
    if (registered.size === 0) {
      document.removeEventListener("copy", copyReferences);
    }
  };
}

export function registerBodyReferences(
  root: HTMLElement,
  references: readonly ReferenceAnchor[]
): () => void {
  return registerCopiedReferences(root, () =>
    references.flatMap(({ anchor, holdsPicture, reads, route }) =>
      holdsPicture
        ? []
        : [
            {
              address: buildDispatchReference(route),
              element: anchor,
              reads,
            },
          ]
    )
  );
}

function copyReferences(event: ClipboardEvent): void {
  const { clipboardData: data, target } = event;
  const inField =
    target instanceof HTMLInputElement ||
    target instanceof HTMLTextAreaElement ||
    (target instanceof HTMLElement && target.isContentEditable);
  if (event.defaultPrevented || data === null || inField) {
    return;
  }
  const selection = document.getSelection();
  if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) {
    return;
  }
  const range = selection.getRangeAt(0);
  const copied = new Map<Element, CopiedReference>();
  const whole = range.cloneRange();
  for (const [root, read] of registered) {
    if (!range.intersectsNode(root)) {
      continue;
    }
    for (const reference of read()) {
      const { element } = reference;
      if (!element.isConnected || element.hasAttribute("data-dispatch-missing")) {
        continue;
      }
      if (!holdsSelectedWords(range, element)) {
        continue;
      }
      copied.set(element, reference);
      if (element.contains(range.startContainer)) {
        whole.setStartBefore(element);
      }
      if (element.contains(range.endContainer)) {
        whole.setEndAfter(element);
      }
    }
  }
  if (copied.size === 0) {
    return;
  }
  data.setData(
    "text/plain",
    renderedText(cloneSelected(whole, (element) => plainReference(copied.get(element))))
  );
  const markup = document.createElement("div");
  markup.append(whole.cloneContents());
  data.setData("text/html", absoluteAddresses(markup).innerHTML);
  event.preventDefault();
}

function holdsSelectedWords(range: Range, element: Element): boolean {
  const words = document.createRange();
  words.selectNodeContents(element);
  if (range.compareBoundaryPoints(Range.START_TO_START, words) > 0) {
    words.setStart(range.startContainer, range.startOffset);
  }
  if (range.compareBoundaryPoints(Range.END_TO_END, words) < 0) {
    words.setEnd(range.endContainer, range.endOffset);
  }
  return !words.collapsed && words.toString() !== "";
}

function plainReference(reference: CopiedReference | undefined): Node | undefined {
  if (reference === undefined) {
    return undefined;
  }
  const { address, element, reads } = reference;
  if (reads === "name") {
    return document.createTextNode(address);
  }
  const words = document.createElement("span");
  words.append(...Array.from(element.childNodes, (node) => node.cloneNode(true)), ` (${address})`);
  return words;
}

function cloneSelected(
  range: Range,
  swap: (element: Element) => Node | undefined
): DocumentFragment {
  const fragment = document.createDocumentFragment();
  const top = cloneWithin(range.commonAncestorContainer, range, swap);
  if (top instanceof Text) {
    fragment.append(top);
  } else if (top !== undefined) {
    fragment.append(...top.childNodes);
  }
  return fragment;
}

function cloneWithin(
  node: Node,
  range: Range,
  swap: (element: Element) => Node | undefined
): Node | undefined {
  if (node instanceof Text) {
    const start = node === range.startContainer ? range.startOffset : 0;
    const end = node === range.endContainer ? range.endOffset : node.data.length;
    return document.createTextNode(node.data.slice(start, end));
  }
  if (!(node instanceof Element)) {
    return undefined;
  }
  const swapped = swap(node);
  if (swapped !== undefined) {
    return swapped;
  }
  const copy = node.cloneNode(false);
  for (const child of node.childNodes) {
    const inner = range.intersectsNode(child) ? cloneWithin(child, range, swap) : undefined;
    if (inner !== undefined) {
      copy.appendChild(inner);
    }
  }
  return copy;
}

function renderedText(copy: DocumentFragment): string {
  const scratch = document.createElement("div");
  scratch.className = markdownClassName;
  scratch.setAttribute("aria-hidden", "true");
  scratch.style.position = "fixed";
  scratch.style.top = "0";
  scratch.style.left = "-100000px";
  scratch.append(copy);
  document.body.append(scratch);
  try {
    return scratch.innerText.replaceAll("\u00a0", " ");
  } finally {
    scratch.remove();
  }
}

function absoluteAddresses(markup: HTMLElement): HTMLElement {
  for (const link of markup.querySelectorAll<HTMLAnchorElement>("a[href]")) {
    if (link.getAttribute("href") !== "") {
      link.setAttribute("href", link.href);
    }
  }
  for (const picture of markup.querySelectorAll<HTMLImageElement>("img[src]")) {
    if (picture.getAttribute("src") !== "") {
      picture.setAttribute("src", picture.src);
    }
  }
  return markup;
}
