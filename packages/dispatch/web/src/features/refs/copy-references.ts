import type { ReferenceReading } from "@legion/contracts";

import { markdownClassName } from "./markdown-class-name";
import type { ReferenceAnchor } from "./RefLink";
import { buildDispatchReference } from "./routes";

/** One reference a copy writes the address of (`copyReferences`). */
export interface CopiedReference {
  /** The `dispatch://` address it names. */
  readonly address: string;
  /** The element drawn for it, whose words a selection holds. */
  readonly element: Element;
  /** What its words read as (`ReferenceAnchor.reads`): its target's name, which the address
   *  takes the place of, or words of their own, which the address follows. */
  readonly reads: ReferenceReading;
}

/**
 * Each element on the page that draws a reference a copy writes the address of, with the read of
 * those references (`copyReferences`): every element the renderer drew, a body's and a preview's
 * alike (`useRenderedMarkdown`), and a row's words, whose own pass draws references the renderer
 * did not (`RowText`). The read is made at the copy, so a reference a later pass drew, named or
 * put back as its words since is read as it stands then.
 */
const registered = new Map<HTMLElement, () => readonly CopiedReference[]>();

/**
 * Hands the page's copy handler the references `read` answers, under `root`, and answers the call
 * that takes them off again. The handler is on the document while at least one element is
 * registered: the first registration adds it, and the last removal takes it off.
 */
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

/** `registerCopiedReferences` for an element the renderer drew under `root`: each reference it
 *  drew (`useRenderedMarkdown`'s `referenceAnchors`), by the address of the route it names. */
export function registerBodyReferences(
  root: HTMLElement,
  references: readonly ReferenceAnchor[]
): () => void {
  return registerCopiedReferences(root, () =>
    references.map(({ anchor, reads, route }) => ({
      address: buildDispatchReference(route),
      element: anchor,
      reads,
    }))
  );
}

/**
 * The copy of a selection that holds a reference the renderer or a row's own pass drew: the plain
 * text it writes holds each reference's address, so a person who pastes it into Dispatch gets a
 * reference that opens, and its rich text keeps each link.
 *
 * It is one handler on the document for every element registered (`registerCopiedReferences`),
 * and it reads the whole selection, not one body: a selection that starts outside every body, in
 * a turn's head, or that runs from one body into the next, keeps the address of each reference in
 * each body it crosses. A body's references are a link carrying its `dispatch://` address, and a
 * person's `<span>`, which carries nothing that says it is a reference and is told by its place
 * in the body's list alone; a row's are the elements its pass marks with the address
 * (`drawnRowReferences`). One whose words hold at least one character of the selection is in it,
 * whole: a selection that starts or ends inside its words takes all of them. Where none is, the
 * handler leaves the event alone, so the browser's own copy stands; so it does for a copy another
 * handler already wrote and for one out of a text field.
 *
 * Otherwise it writes both formats itself, for the whole selection. In `text/plain` a reference
 * that reads as its target's name - an address standing on its own, or a link whose words are its
 * own address, drawn as a name in their place - is its address, in place of the name; one whose
 * words are its author's, and a mention, are the words drawn, then its address in parentheses. The
 * rest is the text the browser renders for the selection (`renderedText`). `text/html` is the
 * selection's markup, every link and picture at its absolute address, a reference's link at the
 * page it opens on this Dispatch.
 */
function copyReferences(event: ClipboardEvent): void {
  const { clipboardData: data, target } = event;
  // A text field writes the copy of its own selection.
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
  const { references, whole } = selectedReferences(selection.getRangeAt(0));
  if (references.size === 0) {
    return;
  }
  data.setData(
    "text/plain",
    renderedText(cloneSelected(whole, (element) => plainReference(references.get(element))))
  );
  const markup = document.createElement("div");
  markup.append(whole.cloneContents());
  data.setData("text/html", absoluteAddresses(markup).innerHTML);
  event.preventDefault();
}

/** What a copy of a selection holds of the references the page registered
 *  (`registerCopiedReferences`). */
export interface SelectedReferences {
  /** Each reference whose words hold at least one character of the selection, by the element
   *  drawn for it. */
  readonly references: ReadonlyMap<Element, CopiedReference>;
  /** The selection, grown to take whole each of them it starts or ends inside. */
  readonly whole: Range;
}

/** The references a copy of `range` writes the address of (`copyReferences`), read from every
 *  element registered whose part of the page `range` crosses. */
export function selectedReferences(range: Range): SelectedReferences {
  const references = new Map<Element, CopiedReference>();
  const whole = range.cloneRange();
  for (const [root, read] of registered) {
    if (!range.intersectsNode(root)) {
      continue;
    }
    for (const reference of read()) {
      const { element } = reference;
      if (!element.isConnected || element.hasAttribute("data-dispatch-missing")) {
        // A target that does not exist is its words, with no link (`RefLink`): its address opens
        // nothing, so it is copied as the words it is drawn as.
        continue;
      }
      if (!holdsSelectedWords(range, element)) {
        continue;
      }
      references.set(element, reference);
      if (element.contains(range.startContainer)) {
        whole.setStartBefore(element);
      }
      if (element.contains(range.endContainer)) {
        whole.setEndAfter(element);
      }
    }
  }
  return { references, whole };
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
export function plainReference(reference: CopiedReference | undefined): Node | undefined {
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

/**
 * What `range` holds, as `Range.cloneContents` copies it, except that an element `swap` answers
 * a node for is that node in the copy: a reference, which the plain text writes as its address,
 * and a framed table, which a copy writes as the rows it shows (`copyFramedTables`).
 */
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

/** `markup` with every link and picture at its absolute address, as the browser's own copy
 *  writes them: a reference's link opens its page on this Dispatch wherever the copy is pasted. */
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
