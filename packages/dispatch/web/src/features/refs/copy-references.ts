import type { ReferenceReading } from "@legion/contracts";

import { AGENT_TIMESTAMP_ATTRIBUTE, AGENT_TIMESTAMP_SELECTOR } from "./agent-timestamps";
import { markdownClassName } from "./markdown-class-name";
import type { ReferenceAnchor } from "./RefLink";
import { buildDispatchReference } from "./routes";
import { TIME_LINK_ATTRIBUTE, TIME_LINK_SELECTOR } from "./time-link";

export interface CopiedReference {
  readonly address: string;
  readonly element: Element;
  readonly reads: ReferenceReading;
}

interface CopiedTimestamp {
  readonly element: Element;
  readonly literal: string;
}

type CopiedWord = CopiedReference | CopiedTimestamp;

type TableCopy = (event: ClipboardEvent, range: Range) => void;

const registered = new WeakMap<Document, Map<HTMLElement, () => readonly CopiedWord[]>>();
const tableCopies = new WeakMap<Document, TableCopy>();
const AVATAR_SELECTOR = "[data-person-avatar]";
const TIMESTAMP_SELECTOR = `${AGENT_TIMESTAMP_SELECTOR}, ${TIME_LINK_SELECTOR}`;

function writtenTimestamp(element: Element): string | undefined {
  return (
    element.getAttribute(AGENT_TIMESTAMP_ATTRIBUTE) ||
    element.getAttribute(TIME_LINK_ATTRIBUTE) ||
    undefined
  );
}

function stopListeningForCopy(document: Document): void {
  if (!registered.has(document) && !tableCopies.has(document)) {
    document.removeEventListener("copy", copyReferences, true);
  }
}

export function registerTableCopy(document: Document, copy: TableCopy): () => void {
  tableCopies.set(document, copy);
  document.addEventListener("copy", copyReferences, true);
  return () => {
    tableCopies.delete(document);
    stopListeningForCopy(document);
  };
}

export function registerCopiedReferences(
  root: HTMLElement,
  read: () => readonly CopiedWord[]
): () => void {
  const document = root.ownerDocument;
  let readers = registered.get(document);
  if (readers === undefined) {
    readers = new Map();
    registered.set(document, readers);
    document.addEventListener("copy", copyReferences, true);
  }
  readers.set(root, read);
  return () => {
    readers.delete(root);
    if (readers.size === 0) {
      registered.delete(document);
      stopListeningForCopy(document);
    }
  };
}

export function registerBodyReferences(
  root: HTMLElement,
  references: readonly ReferenceAnchor[]
): () => void {
  return registerCopiedReferences(root, () => {
    const copied: CopiedWord[] = references.map(({ anchor, reads, route }) => ({
      address: buildDispatchReference(route),
      element: anchor,
      reads,
    }));
    for (const element of root.querySelectorAll(TIMESTAMP_SELECTOR)) {
      const literal = writtenTimestamp(element);
      if (literal !== undefined) copied.push({ element, literal });
    }
    return copied;
  });
}

function copyReferences(event: ClipboardEvent): void {
  const { clipboardData: data, currentTarget: document, target } = event;
  if (
    !(document instanceof Document) ||
    event.defaultPrevented ||
    data === null ||
    (target instanceof Element && target.closest("input, textarea") !== null)
  ) {
    return;
  }
  const selection = document.getSelection();
  if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) {
    return;
  }
  const range = selection.getRangeAt(0);
  tableCopies.get(document)?.(event, range);
  if (!(target instanceof HTMLElement && target.isContentEditable)) {
    writeSelectedReferences(event, range);
  }
}

export function selectedReferenceCopy(range: Range): {
  readonly count: number;
  readonly range: Range;
  swap(element: Element): Node | undefined;
} {
  const copied = new Map<Element, CopiedWord>();
  const whole = range.cloneRange();
  const document = range.startContainer.ownerDocument;
  const readers = document === null ? undefined : registered.get(document);
  for (const [root, read] of readers ?? []) {
    if (!range.intersectsNode(root)) {
      continue;
    }
    for (const word of read()) {
      const { element } = word;
      if (
        !element.isConnected ||
        element.hasAttribute("data-dispatch-missing") ||
        !range.intersectsNode(element)
      ) {
        continue;
      }
      if (!holdsSelectedWords(range, element)) {
        continue;
      }
      copied.set(element, word);
      if (element.contains(range.startContainer)) {
        whole.setStartBefore(element);
      }
      if (element.contains(range.endContainer)) {
        whole.setEndAfter(element);
      }
    }
  }
  return { count: copied.size, range: whole, swap: (element) => plainWord(copied.get(element)) };
}

export function writeSelectedReferences(
  event: ClipboardEvent,
  range: Range,
  clone?: (range: Range, swap?: (element: Element) => Node | undefined) => DocumentFragment
): void {
  const data = event.clipboardData;
  if (event.defaultPrevented || data === null) return;
  const copy = selectedReferenceCopy(range);
  if (copy.count === 0 && clone === undefined) return;
  const words = clone?.(copy.range, copy.swap) ?? cloneSelected(copy.range, copy.swap);
  data.setData("text/plain", renderedText(withoutAvatars(words)));
  const markup = document.createElement("div");
  markup.append(withoutAvatars(clone?.(copy.range) ?? copy.range.cloneContents()));
  for (const time of markup.querySelectorAll(TIMESTAMP_SELECTOR)) {
    const literal = writtenTimestamp(time);
    if (literal === undefined) continue;
    if (time.textContent !== "") time.textContent = literal;
    time.removeAttribute(AGENT_TIMESTAMP_ATTRIBUTE);
    if (time.hasAttribute(TIME_LINK_ATTRIBUTE)) time.setAttribute(TIME_LINK_ATTRIBUTE, "");
  }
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

function plainWord(word: CopiedWord | undefined): Node | undefined {
  if (word === undefined) {
    return undefined;
  }
  if ("literal" in word) return document.createTextNode(word.literal);
  const { address, element, reads } = word;
  if (reads === "name") {
    return document.createTextNode(address);
  }
  const words = document.createElement("span");
  words.append(...Array.from(element.childNodes, (node) => node.cloneNode(true)), ` (${address})`);
  return words;
}

function withoutAvatars(copy: DocumentFragment): DocumentFragment {
  for (const avatar of copy.querySelectorAll(AVATAR_SELECTOR)) avatar.remove();
  return copy;
}

export function cloneSelected(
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

export function renderedText(copy: DocumentFragment): string {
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

export function absoluteAddresses(markup: HTMLElement): HTMLElement {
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
