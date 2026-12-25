import type { ReferenceReading } from "@legion/contracts";

import { HELD_IMAGE_SOURCE } from "./held-markdown";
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
  const pictures = new Map<Element, HTMLElement>();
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
    for (const placeholder of root.querySelectorAll<HTMLElement>("[data-dispatch-picture]")) {
      const image = placeholder.querySelector("img[data-picture-image][src]");
      if (image === null && !placeholder.hasAttribute("data-picture-held")) continue;
      const selected = document.createRange();
      const caption = placeholder.firstChild;
      if (image === null) {
        selected.selectNodeContents(
          placeholder.childNodes.length === 1 && caption instanceof Text ? caption : placeholder
        );
      } else {
        selected.selectNode(image);
      }
      if (
        range.compareBoundaryPoints(Range.START_TO_START, selected) > 0 ||
        range.compareBoundaryPoints(Range.END_TO_END, selected) < 0
      ) {
        continue;
      }
      const link = wholePictureLink(placeholder);
      const element = link ?? placeholder;
      pictures.set(element, copiedPicture(placeholder, link));
    }
    for (const image of root.querySelectorAll<HTMLImageElement>(`img[${HELD_IMAGE_SOURCE}]`)) {
      const selected = document.createRange();
      selected.selectNode(image);
      if (
        range.compareBoundaryPoints(Range.START_TO_START, selected) > 0 ||
        range.compareBoundaryPoints(Range.END_TO_END, selected) < 0
      ) {
        continue;
      }
      const picture = image.cloneNode(true) as HTMLImageElement;
      picture.setAttribute("src", picture.getAttribute(HELD_IMAGE_SOURCE) ?? "");
      picture.removeAttribute(HELD_IMAGE_SOURCE);
      pictures.set(image, picture);
    }
  }
  if (copied.size === 0 && pictures.size === 0) {
    return;
  }
  data.setData(
    "text/plain",
    renderedText(cloneSelected(whole, (element) => plainReference(copied.get(element))))
  );
  const rich = whole.cloneRange();
  for (const element of pictures.keys()) {
    if (element.contains(rich.startContainer)) rich.setStartBefore(element);
    if (element.contains(rich.endContainer)) rich.setEndAfter(element);
  }
  const markup = document.createElement("div");
  markup.append(cloneSelected(rich, (element) => pictures.get(element)));
  data.setData("text/html", absoluteAddresses(markup).innerHTML);
  event.preventDefault();
}

function wholePictureLink(picture: HTMLElement): HTMLAnchorElement | undefined {
  const outer = picture.parentElement;
  return outer instanceof HTMLAnchorElement &&
    (outer.getAttribute("href") ?? "").trim() !== "" &&
    outer.childNodes.length === 1 &&
    outer.firstChild === picture
    ? outer
    : undefined;
}

function copiedPicture(placeholder: HTMLElement, link: HTMLAnchorElement | undefined): HTMLElement {
  const picture = document.createElement("img");
  picture.setAttribute("src", placeholder.getAttribute("data-dispatch-picture") ?? "");
  picture.setAttribute(
    "alt",
    placeholder.getAttribute("data-picture-alt") ??
      placeholder.getAttribute("data-picture-caption") ??
      ""
  );
  picture.setAttribute("title", placeholder.getAttribute("data-picture-title") ?? "");
  const href =
    link?.getAttribute("data-dispatch-href") ??
    link?.getAttribute("data-dispatch-ref") ??
    link?.getAttribute("href");
  if (!href) return picture;
  const title = link?.getAttribute("title") ?? "";
  picture.setAttribute("data-link", href);
  picture.setAttribute("data-link-title", title);
  const anchor = document.createElement("a");
  anchor.setAttribute("href", href);
  anchor.setAttribute("title", title);
  anchor.append(picture);
  return anchor;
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
