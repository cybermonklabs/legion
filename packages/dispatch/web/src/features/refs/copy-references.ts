import { markdownClassName } from "./markdown-engine";
import type { ReferenceAnchor } from "./RefLink";
import { buildDispatchReference } from "./routes";

/**
 * The copy of a selection of a painted body that holds a reference (R3 of dispatch://INFRA-6289):
 * the plain text it writes holds each reference's address, so a person who pastes it into
 * Dispatch gets a reference that opens, and its rich text keeps each link.
 *
 * `references` are the references the renderer drew in the body (`useRenderedMarkdown`): a link
 * carrying its `dispatch://` address, and a person's `<span>`, which carries nothing that says
 * it is a reference and is told by its place in this list alone. One whose words hold at least
 * one character of the selection is in it, whole: a selection that starts or ends inside its
 * words takes all of them. Where none is, the handler leaves the event alone, so the browser's
 * own copy stands; so it does for a copy another body already wrote (a body inside a body) and
 * for one out of a text field.
 *
 * Otherwise it writes both formats itself. In `text/plain` a reference that reads as its
 * target's name - an address standing on its own, or a link whose words are its own address,
 * drawn as a name in their place - is its address, in place of the name; one whose words are its
 * author's, and a mention, are the words drawn, then its address in parentheses. The rest is the
 * text the browser renders for the selection (`renderedText`). `text/html` is the selection's
 * markup, every link and picture at its absolute address, a reference's link at the page it opens
 * on this Dispatch.
 */
export function copyReferences(
  event: ClipboardEvent,
  references: readonly ReferenceAnchor[]
): void {
  const { clipboardData: data, target } = event;
  // A text field writes the copy of its own selection.
  const inField =
    target instanceof HTMLInputElement ||
    target instanceof HTMLTextAreaElement ||
    (target instanceof HTMLElement && target.isContentEditable);
  if (event.defaultPrevented || data === null || references.length === 0 || inField) {
    return;
  }
  const selection = document.getSelection();
  if (selection === null || selection.rangeCount !== 1 || selection.isCollapsed) {
    return;
  }
  const range = selection.getRangeAt(0);
  const copied = new Map<Element, ReferenceAnchor>();
  const whole = range.cloneRange();
  for (const reference of references) {
    const { anchor } = reference;
    if (!anchor.isConnected || anchor.hasAttribute("data-dispatch-missing")) {
      // A target that does not exist is its words, with no link (`RefLink`): its address opens
      // nothing, so it is copied as the words it is drawn as.
      continue;
    }
    if (!holdsSelectedWords(range, anchor)) {
      continue;
    }
    copied.set(anchor, reference);
    if (anchor.contains(range.startContainer)) {
      whole.setStartBefore(anchor);
    }
    if (anchor.contains(range.endContainer)) {
      whole.setEndAfter(anchor);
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
  markup.append(cloneSelected(whole, () => undefined));
  data.setData("text/html", absoluteAddresses(markup).innerHTML);
  event.preventDefault();
}

/** Whether `range` holds at least one character of the words `element` draws: one that merely
 *  starts or ends at their edge holds none of them. */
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

/** What `reference` is in the plain text, or undefined where the element is no reference copied:
 *  its address in place of a name drawn over its words, else the words drawn and its address. */
function plainReference(reference: ReferenceAnchor | undefined): Node | undefined {
  if (reference === undefined) {
    return undefined;
  }
  const address = buildDispatchReference(reference.route);
  if (reference.reads === "name") {
    return document.createTextNode(address);
  }
  const words = document.createElement("span");
  words.append(
    ...Array.from(reference.anchor.childNodes, (node) => node.cloneNode(true)),
    ` (${address})`
  );
  return words;
}

/**
 * What `range` holds, as `Range.cloneContents` copies it, except that an element `swap` answers
 * a node for is that node in the copy: a reference, which the plain text writes as its address.
 */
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

/** `node` as far as `range` holds it (`cloneSelected`). */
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

/**
 * The text the browser renders for `copy`, as its own copy of a selection writes it: each
 * paragraph and line break kept, the white space a line collapses gone, and a no-break space a
 * plain one. `innerText` reads it only from an element on the page, so `copy` is put on the page
 * for the read, out of sight and under a body's class, which a body's rules are written under,
 * and taken off again before anything draws.
 */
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

/** `markup` with every link and picture at its absolute address, as the browser's own copy
 *  writes them: a reference's link opens its page on this Dispatch wherever the copy is pasted. */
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
