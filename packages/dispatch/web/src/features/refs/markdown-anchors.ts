import { dispatchOrigins } from "../../api/origins";
import { focusLost } from "../../components/focus-place";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import type { TextExtent } from "./code-ranges";
import {
  collectPictureAnchors,
  PICTURE_CAPTION,
  PICTURE_SOURCE,
  type PictureAnchor,
  pictureFrameClassName,
} from "./DispatchPicture";
import { focusCopy } from "./focus-copies";
import { HELD_IMAGE_SOURCE } from "./held-markdown";
import {
  collectReferenceAnchors,
  linkifyDispatchRefs,
  type ReferenceAnchor,
  type ReferenceLinking,
} from "./RefLink";
import { hostLinksReferences, type ReferenceHost } from "./reference-host";
import type { HoldsTreeRow } from "./tree-row-words";

export const NO_ANCHORS: readonly ReferenceAnchor[] = [];

export const NO_PICTURES: readonly PictureAnchor[] = [];

export type DecorateMarkdown = (element: HTMLElement) => void;

export type TransformReferenceAnchors = (
  element: HTMLElement,
  anchors: readonly ReferenceAnchor[]
) => readonly ReferenceAnchor[];

export interface PortalAnchors {
  readonly pictures: readonly PictureAnchor[];
  readonly references: readonly ReferenceAnchor[];
}

function inertLinks(
  root: HTMLElement,
  found: readonly ReferenceAnchor[]
): readonly ReferenceAnchor[] {
  const replaced = new Map<HTMLElement, HTMLElement>();
  for (const link of root.querySelectorAll("a")) {
    const span = document.createElement("span");
    for (const { name, value } of link.attributes) {
      if (name !== "href" && name !== "rel" && name !== "target") {
        span.setAttribute(name, value);
      }
    }
    span.setAttribute("data-markdown-link", "");
    span.append(...link.childNodes);
    link.replaceWith(span);
    replaced.set(link, span);
  }
  return found.map((reference) => {
    if (!(reference.anchor instanceof HTMLAnchorElement)) {
      return reference;
    }
    const span = replaced.get(reference.anchor);
    if (span === undefined) {
      throw new Error("A reference anchor is not a link of the body it was found in.");
    }
    return {
      ...reference,
      anchor: span,
      host: reference.host === reference.anchor ? span : reference.host,
    };
  });
}

export function prepareDraftMarkdown(body: ParentNode): void {
  const origins = dispatchOrigins();
  for (const link of body.querySelectorAll<HTMLAnchorElement>("a:not([data-dispatch-picture])")) {
    if (
      link.hasAttribute("data-dispatch-href") ||
      link.protocol === "dispatch:" ||
      (link.getAttribute("href")?.startsWith("#") !== true && origins.includes(link.origin))
    ) {
      link.replaceWith(...link.childNodes);
    }
  }
}

function framePictures(body: HTMLElement): void {
  for (const anchor of body.querySelectorAll<HTMLElement>("[data-dispatch-picture]")) {
    anchor.className = pictureFrameClassName;
  }
  for (const picture of body.querySelectorAll("img")) {
    const src = picture.getAttribute("src") ?? picture.getAttribute(HELD_IMAGE_SOURCE);
    if (src === null) continue;
    const frame = picture.ownerDocument.createElement("span");
    frame.className = pictureFrameClassName;
    frame.setAttribute(PICTURE_SOURCE, src);
    frame.setAttribute(PICTURE_CAPTION, picture.getAttribute("alt") ?? "");
    picture.replaceWith(frame);
  }
}

const referenceWords = new WeakMap<Element, string>();

function wordsBeside(link: Element, picture: Element | null): string | null {
  if (picture === null) return link.textContent;
  let words = "";
  const texts = link.ownerDocument.createTreeWalker(link, NodeFilter.SHOW_TEXT);
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (!picture.contains(text)) words += text.nodeValue ?? "";
  }
  return words;
}

function focusKeys(node: Element): readonly string[] {
  const picture = node.getAttribute("data-dispatch-picture");
  const reference = node.getAttribute("data-dispatch-ref");
  const kind = [node.tagName, node.getAttribute("data-dispatch-bare"), picture, reference];
  const held = picture === null ? node.querySelector("[data-dispatch-picture], img") : null;
  const shows =
    held === null
      ? []
      : held.hasAttribute("data-dispatch-picture")
        ? [held.getAttribute("data-dispatch-picture"), held.getAttribute("data-picture-caption")]
        : [
            held.getAttribute(HELD_IMAGE_SOURCE) ?? held.getAttribute("src"),
            held.getAttribute("alt"),
          ];
  const plain = picture === null && reference === null;
  const named = plain
    ? [...kind, node.getAttribute("href"), node.getAttribute("type"), wordsBeside(node, held)]
    : [
        ...kind,
        picture === null
          ? (referenceWords.get(node) ?? node.textContent)
          : node.getAttribute("data-picture-caption"),
      ];
  return [
    JSON.stringify([...named, node.getAttribute("title"), ...shows]),
    JSON.stringify([...named, ...shows]),
    JSON.stringify(plain ? named : kind),
  ];
}

function focusMatches(
  element: HTMLElement,
  tagName: string,
  rank: number,
  key: string
): HTMLElement[] {
  return Array.from(element.getElementsByTagName(tagName)).filter(
    (node): node is HTMLElement => node instanceof HTMLElement && focusKeys(node)[rank] === key
  );
}

export interface FocusedNode {
  readonly keys: readonly string[];
  readonly node: HTMLElement;
  readonly matches: readonly (readonly HTMLElement[])[];
  readonly tableDialog?: HTMLElement;
}

function focusTwin(
  element: HTMLElement,
  { keys, node, matches }: FocusedNode
): HTMLElement | undefined {
  for (const [rank, key] of keys.entries()) {
    const found = focusMatches(element, node.tagName, rank, key);
    const was = matches[rank] ?? [];
    if (found.length !== was.length || (rank > 0 && was.length !== 1)) continue;
    const twin = found[was.indexOf(node)];
    if (twin !== undefined) return twin;
  }
  return undefined;
}

export interface FocusHold {
  readonly focused: () => FocusedNode | undefined;
  readonly release: () => void;
  readonly restore: () => boolean;
  readonly sample: () => void;
}

export interface HeldFocus {
  readonly hold: FocusHold;
  readonly anchors?: PortalAnchors;
  readonly asks?: readonly AskBlockHost[];
}

function focusedNode(element: HTMLElement, node: HTMLElement): FocusedNode {
  const keys = focusKeys(node);
  return {
    keys,
    matches: keys.map((key, rank) => focusMatches(element, node.tagName, rank, key)),
    node,
    tableDialog:
      node.closest("[data-markdown-table-frame]") === null
        ? undefined
        : (element.closest<HTMLElement>('[role="dialog"][aria-modal="true"]') ?? undefined),
  };
}

function restoreTableFocus(element: HTMLElement, control: HTMLElement, dialog: HTMLElement): void {
  const page = element.ownerDocument;
  const view = page.defaultView;
  if (view === null) return;
  const intent = new AbortController();
  const options = { capture: true, signal: intent.signal };
  const cancel = () => intent.abort();
  page.addEventListener("pointerdown", cancel, options);
  page.addEventListener("keydown", cancel, options);
  page.addEventListener(
    "focusin",
    ({ target }) => {
      if (target !== dialog) cancel();
    },
    options
  );
  view.requestAnimationFrame(() => {
    const shouldRestore =
      !intent.signal.aborted &&
      page.activeElement === dialog &&
      dialog.contains(element) &&
      element.contains(control);
    cancel();
    if (shouldRestore) focusCopy(control, control);
  });
}

export function holdFocus(
  element: HTMLElement,
  carried: FocusedNode | undefined,
  acrossTasks: boolean
): FocusHold {
  const page = element.ownerDocument;
  let held = carried;
  let dialogFallback: HTMLElement | undefined;
  let released = false;
  const drop = (): void => {
    held = undefined;
    dialogFallback = undefined;
  };
  const left = ({ target }: FocusEvent): void => {
    if (held?.node.isConnected === false && target === held.tableDialog) {
      dialogFallback = held.tableDialog;
      return;
    }
    if (target instanceof Node && (target === element || !element.contains(target))) drop();
  };
  const sample = (): void => {
    if (released) return;
    const now = page.activeElement;
    if (now instanceof HTMLElement && now !== element && element.contains(now)) {
      if (now !== held?.node) {
        held = focusedNode(element, now);
        dialogFallback = undefined;
      }
    } else if (now !== dialogFallback && (held?.node.isConnected === true || !focusLost())) {
      drop();
    }
  };
  sample();
  if (acrossTasks) {
    page.addEventListener("pointerdown", drop, true);
    page.addEventListener("focusin", left, true);
  }
  return {
    focused: () => held,
    release: () => {
      released = true;
      drop();
      page.removeEventListener("pointerdown", drop, true);
      page.removeEventListener("focusin", left, true);
    },
    restore: () => {
      if (held === undefined) return false;
      if (dialogFallback !== undefined && page.activeElement === dialogFallback) {
        if (element.contains(held.node)) restoreTableFocus(element, held.node, dialogFallback);
        return false;
      }
      if (page.activeElement === held.node || !focusLost()) return false;
      const match = element.contains(held.node) ? held.node : focusTwin(element, held);
      if (match === undefined) return true;
      focusCopy(match, held.node);
      return false;
    },
    sample,
  };
}

export function portalAnchors(
  element: HTMLElement,
  decorate: DecorateMarkdown | undefined,
  framed: boolean,
  transformReferences: TransformReferenceAnchors | undefined,
  references: ReferenceLinking | undefined,
  host: ReferenceHost,
  holdsTreeRow: HoldsTreeRow | undefined,
  extent?: TextExtent
): PortalAnchors {
  let found: readonly ReferenceAnchor[] = NO_ANCHORS;
  if (references !== undefined) {
    linkifyDispatchRefs(element, references, extent);
    found = collectReferenceAnchors(element, holdsTreeRow);
  }
  const live = hostLinksReferences(host) ? found : inertLinks(element, found);
  const drawn = transformReferences?.(element, live) ?? live;
  for (const { anchor, text } of drawn) referenceWords.set(anchor, text);
  decorate?.(element);
  if (framed) framePictures(element);
  const placeholders = collectPictureAnchors(element);
  return {
    pictures: placeholders.length === 0 ? NO_PICTURES : placeholders,
    references: drawn.length === 0 ? NO_ANCHORS : drawn,
  };
}
