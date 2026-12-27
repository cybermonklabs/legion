import {
  mentionDrawn,
  type ReferenceReading,
  referenceReading,
  type WordsFormatting,
  type WordsPiece,
  wordsAreAddress,
  wordsFormatting,
} from "@legion/contracts/dispatch-mentions";
import { createContext, type ReactNode, useContext, useLayoutEffect, useState } from "react";

import { dispatchOrigins, hereHref } from "../../api/origins";
import { StatusGlyph } from "../../components/list/status";
import { borderDefault } from "../../theme/shell-classes";
import { isDocumentBlock } from "./block-reference";
import type { TextExtent } from "./code-ranges";
import { issueReferenceName } from "./issue-reference-name";
import { isPartyRoute } from "./party-references";
import { authoredPaintAttribute, suppressPaintedAttributes } from "./reconcile-markdown";
import { showReferenceEllipsis } from "./reference-punctuation";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useReferenceHref, useReferenceLabel, useReferenceTarget } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  nodeRouteFromHref,
  referenceHref,
  referenceRouteFromHref,
  shortForm,
} from "./routes";
import {
  SEARCH_HIGHLIGHT_ATTRIBUTE,
  SEARCH_HIGHLIGHT_SELECTOR,
  SearchHighlightClassName,
} from "./search-highlight";
import { readTextReferences, type TextReference, type TextReferenceFacts } from "./text-references";

export interface WordStretch {
  readonly start: number;
  readonly end: number;
}

const NO_STRETCHES: readonly WordStretch[] = [];

export const WordedLinksMarked = createContext(true);

export interface ReferenceAnchor {
  readonly anchor: HTMLElement;
  readonly host: HTMLElement;
  readonly key: string;
  readonly route: DispatchReferenceRoute;
  readonly text: string;
  readonly reads: ReferenceReading;
  readonly address: boolean;
  readonly marked: readonly WordStretch[];
  readonly holdsPicture: boolean;
  readonly wordsKept: boolean;
}

export const pictureThumbnailClassName = `not-prose inline-block h-10 w-10 shrink-0 rounded border object-cover align-middle ${borderDefault}`;

export interface ReferenceLinking {
  readonly facts: TextReferenceFacts;
  readonly cited: ReadonlySet<string>;
}

export function RefLink({
  address,
  anchor,
  holdsPicture = false,
  marked = NO_STRETCHES,
  reads,
  route,
  text,
  wordsKept = false,
}: {
  address: boolean;
  anchor?: HTMLElement;
  holdsPicture?: boolean;
  marked?: readonly WordStretch[];
  reads: ReferenceReading;
  route: DispatchReferenceRoute;
  text: string;
  wordsKept?: boolean;
}): ReactNode {
  const held = useContext(ReferenceReadsHeld);
  const target = useReferenceTarget(route, { text: false });
  const { known, missing, picture, status, title } = target;
  const documentBlock = isDocumentBlock(route);
  const label = useReferenceLabel(
    holdsPicture || (reads === "words" && !documentBlock) ? undefined : route,
    target,
    address
  );
  const href = useReferenceHref(route);
  useLayoutEffect(() => {
    if (anchor instanceof HTMLAnchorElement && href !== undefined && !missing) {
      anchor.setAttribute("href", href);
    }
  }, [anchor, href, missing]);
  const linkedPicture = anchor !== undefined && holdsPicture ? wholeLinkPicture(anchor) : undefined;
  useLayoutEffect(() => {
    if (anchor === undefined || !missing) {
      return;
    }
    return unlinkMissingReference(anchor, holdsPicture);
  }, [anchor, holdsPicture, missing]);
  useLayoutEffect(() => {
    if (linkedPicture === undefined || !missing) {
      return;
    }
    return suppressPaintedAttributes(linkedPicture, PICTURE_LINK_ATTRIBUTES);
  }, [linkedPicture, missing]);
  useLayoutEffect(() => {
    if (anchor === undefined || !holdsPicture || !missing) return;
    const authored = authoredPaintAttribute(anchor, "data-dispatch-href");
    if (authored !== undefined) anchor.setAttribute("data-dispatch-missing", authored);
  });
  const wordedMarked = useContext(WordedLinksMarked);
  const issueKey = issueOfRoute(route);
  const issue: IssueMark | undefined =
    holdsPicture ||
    issueKey === undefined ||
    missing ||
    title === undefined ||
    status === undefined ||
    (reads === "words" && !wordedMarked)
      ? undefined
      : {
          key: issueKey,
          label: reads === "words" ? undefined : issueReferenceName(issueKey, status, title),
          status,
        };
  const drawnText =
    reads === "words" || missing
      ? text
      : reads === "mention"
        ? mentionDrawn({ known, title: label.text }, shortForm(route))
        : issueKey !== undefined
          ? (issue?.key ?? text)
          : (label.text ?? text);
  const endsInEllipsis = !holdsPicture && (drawnText ?? text).endsWith("…");
  useLayoutEffect(() => {
    if (anchor === undefined || !endsInEllipsis) return;
    return () => showReferenceEllipsis(anchor, false);
  }, [anchor, endsInEllipsis]);
  useLayoutEffect(() => {
    if (anchor !== undefined && endsInEllipsis) showReferenceEllipsis(anchor, true);
  });
  const [failedPicture, setFailedPicture] = useState<string>();
  const named =
    reads === "words" || missing
      ? undefined
      : reads === "mention"
        ? drawnText
        : issueKey !== undefined
          ? issue?.key
          : label.text === undefined
            ? undefined
            : drawnName(label.text, label.deleted);
  const issueLabel = issue?.label;
  useLayoutEffect(() => {
    if (anchor === undefined || issueLabel === undefined) {
      return;
    }
    anchor.setAttribute("aria-label", issueLabel);
    return () => anchor.removeAttribute("aria-label");
  }, [anchor, issueLabel]);
  if (holdsPicture) return null;
  return (
    <>
      {held || picture === undefined || picture === failedPicture ? null : (
        <>
          <img
            alt=""
            className={pictureThumbnailClassName}
            loading="lazy"
            onError={() => setFailedPicture(picture)}
            src={picture}
          />{" "}
        </>
      )}
      {reads === "words" &&
      documentBlock &&
      !missing &&
      label.deleted &&
      label.text !== undefined ? (
        <>
          {drawnName(label.text, true)}
          {" · "}
        </>
      ) : null}
      <IssueMarked issue={issue}>
        {wordsKept ? null : named === undefined ? (
          markedWords(text, marked)
        ) : marked.length > 0 ? (
          <SearchMark>{named}</SearchMark>
        ) : (
          named
        )}
      </IssueMarked>
    </>
  );
}

interface IssueMark {
  readonly key: string;
  readonly label: string | undefined;
  readonly status: string;
}

function IssueMarked({
  children,
  issue,
}: {
  children: ReactNode;
  issue: IssueMark | undefined;
}): ReactNode {
  if (issue === undefined) {
    return children;
  }
  const mark = <StatusGlyph status={issue.status} />;
  return issue.label === undefined ? (
    <>
      {mark} {children}
    </>
  ) : (
    <span className="whitespace-nowrap">
      {mark} {children}
    </span>
  );
}

function drawnName(label: string, deleted: boolean): ReactNode {
  return deleted ? (
    <span className="italic" data-post-deleted="">
      {label}
    </span>
  ) : (
    label
  );
}

function SearchMark({ children }: { children: ReactNode }): ReactNode {
  const className = useContext(SearchHighlightClassName);
  return (
    <mark
      {...{ [SEARCH_HIGHLIGHT_ATTRIBUTE]: "" }}
      className={className === "" ? undefined : className}
    >
      {children}
    </mark>
  );
}

function markedWords(text: string, marked: readonly WordStretch[]): ReactNode {
  if (marked.length === 0) {
    return text;
  }
  const drawn: ReactNode[] = [];
  let from = 0;
  for (const { end, start } of marked) {
    if (from < start) {
      drawn.push(text.slice(from, start));
    }
    drawn.push(<SearchMark key={start}>{text.slice(start, end)}</SearchMark>);
    from = end;
  }
  if (from < text.length) {
    drawn.push(text.slice(from));
  }
  return drawn;
}

const LINK_ATTRIBUTES = ["href", "data-dispatch-ref", "data-dispatch-href", "data-markdown-link"];
const PICTURE_LINK_ATTRIBUTES = ["data-link", "data-link-title"];

function wholeLinkPicture(anchor: HTMLElement): HTMLImageElement | undefined {
  const picture = anchor.firstChild;
  return anchor.childNodes.length === 1 && picture instanceof HTMLImageElement
    ? picture
    : undefined;
}

function unlinkMissingReference(anchor: HTMLElement, holdsPicture: boolean): () => void {
  const reference =
    (holdsPicture ? anchor.getAttribute("data-dispatch-href") : null) ??
    anchor.getAttribute("data-dispatch-ref") ??
    anchor.getAttribute("data-dispatch-href") ??
    "";
  const restoreLink = suppressPaintedAttributes(anchor, LINK_ATTRIBUTES);
  anchor.setAttribute("data-dispatch-missing", reference);
  return () => {
    anchor.removeAttribute("data-dispatch-missing");
    restoreLink();
  };
}

/** Unwraps a link that the body does not keep, clearing any link metadata on its picture. */
export function rejectReferenceLink(anchor: HTMLAnchorElement): void {
  const picture = wholeLinkPicture(anchor);
  if (picture !== undefined) {
    for (const name of PICTURE_LINK_ATTRIBUTES) picture.removeAttribute(name);
  }
  anchor.replaceWith(...anchor.childNodes);
}

const excludedRefAncestorTags: Record<string, true> = { A: true, CODE: true, PRE: true };

function linkPassReads(node: Node, root: Node): boolean {
  for (let current: Node | null = node; current !== null && current !== root; ) {
    if (current instanceof HTMLElement && excludedRefAncestorTags[current.tagName] === true) {
      return false;
    }
    current = current.parentNode;
  }
  return true;
}

function namedWithoutPage(route: DispatchReferenceRoute): boolean {
  return route.kind === "person";
}

function linksReference(reference: TextReference, cited: ReadonlySet<string>): boolean {
  return (
    reference.reference !== undefined &&
    cited.has(reference.reference) &&
    (reference.route === undefined ||
      referenceHref(reference.route) !== undefined ||
      namedWithoutPage(reference.route))
  );
}

interface RunPiece {
  readonly node: ChildNode;
  readonly text: string;
  readonly marked: boolean;
}

function runPiece(node: ChildNode): RunPiece | undefined {
  if (node instanceof Text) {
    return { marked: false, node, text: node.data };
  }
  if (
    node instanceof HTMLElement &&
    node.matches(SEARCH_HIGHLIGHT_SELECTOR) &&
    Array.from(node.childNodes).every((child) => child instanceof Text)
  ) {
    return { marked: true, node, text: node.textContent ?? "" };
  }
  return undefined;
}

function referenceLink(reference: TextReference, ...words: Node[]): HTMLAnchorElement {
  const anchor = document.createElement("a");
  anchor.setAttribute("href", reference.reference ?? "");
  anchor.setAttribute("data-dispatch-bare", reference.form);
  anchor.append(...words);
  return anchor;
}

function linkMarkedReferences(root: HTMLElement, linking: ReferenceLinking): void {
  if (root.querySelector(SEARCH_HIGHLIGHT_SELECTOR) === null) {
    return;
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT);
  const containers: HTMLElement[] = [root];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof HTMLElement && linkPassReads(node, root)) {
      containers.push(node);
    }
  }
  for (const container of containers) {
    let run: RunPiece[] = [];
    for (const child of Array.from(container.childNodes)) {
      const piece = runPiece(child);
      if (piece === undefined) {
        linkRunReferences(container, run, child, linking);
        run = [];
      } else {
        run.push(piece);
      }
    }
    linkRunReferences(container, run, null, linking);
  }
}

function linkRunReferences(
  container: HTMLElement,
  run: readonly RunPiece[],
  next: ChildNode | null,
  { cited, facts }: ReferenceLinking
): void {
  if (!run.some((piece) => piece.marked)) {
    return;
  }
  let length = 0;
  const placed = run.map((piece) => {
    const start = length;
    length += piece.text.length;
    return { end: length, piece, start };
  });
  const text = run.map((piece) => piece.text).join("");
  const linked = readTextReferences(text, facts).references.filter(
    (reference) =>
      linksReference(reference, cited) &&
      placed.some(
        ({ end, piece, start }) => piece.marked && start < reference.end && reference.start < end
      )
  );
  if (linked.length === 0) {
    return;
  }
  const piecesOf = (from: number, to: number): Node[] =>
    placed.flatMap(({ end, piece, start }) => {
      const cutStart = Math.max(from, start);
      const cutEnd = Math.min(to, end);
      if (cutStart >= cutEnd) {
        return [];
      }
      if (cutStart === start && cutEnd === end) {
        return [piece.node];
      }
      const words = document.createTextNode(piece.text.slice(cutStart - start, cutEnd - start));
      if (!piece.marked) {
        return [words];
      }
      const mark = piece.node.cloneNode(false);
      mark.appendChild(words);
      return [mark];
    });
  const fragment = document.createDocumentFragment();
  let from = 0;
  for (const reference of linked) {
    fragment.append(
      ...piecesOf(from, reference.start),
      referenceLink(reference, ...piecesOf(reference.start, reference.end))
    );
    from = reference.end;
  }
  fragment.append(...piecesOf(from, text.length));
  for (const { node } of run) {
    if (node.parentNode === container) {
      node.remove();
    }
  }
  container.insertBefore(fragment, next);
}

export function linkifyDispatchRefs(
  root: HTMLElement,
  linking: ReferenceLinking,
  extent: TextExtent = {}
): void {
  const { cited, facts } = linking;
  if (cited.size === 0) {
    return;
  }
  linkMarkedReferences(root, linking);
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const candidates: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node instanceof Text && linkPassReads(node, root)) {
      candidates.push(node);
    }
  }
  for (const textNode of candidates) {
    const value = textNode.data;
    const found = readTextReferences(value, facts, extent).references.filter((reference) =>
      linksReference(reference, cited)
    );
    if (found.length === 0) {
      continue;
    }
    const fragment = document.createDocumentFragment();
    let lastIndex = 0;
    for (const reference of found) {
      fragment.appendChild(document.createTextNode(value.slice(lastIndex, reference.start)));
      fragment.appendChild(referenceLink(reference, document.createTextNode(reference.text)));
      lastIndex = reference.end;
    }
    fragment.appendChild(document.createTextNode(value.slice(lastIndex)));
    textNode.replaceWith(fragment);
  }
}

const WORD_FORMATTING = "em, strong, del";
const WORD_FORMATTING_OR_CODE = `${WORD_FORMATTING}, code`;

function addressOf(anchor: Element): string | null {
  return anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href");
}

function adjoinsItsLink(
  anchor: HTMLAnchorElement,
  side: "nextSibling" | "previousSibling"
): boolean {
  let node: Node = anchor;
  while (node[side] === null && node.parentElement?.matches(WORD_FORMATTING_OR_CODE) === true) {
    node = node.parentElement;
  }
  let beside = node[side];
  if (beside instanceof HTMLBRElement) {
    beside = beside[side];
  }
  while (beside instanceof HTMLElement && beside.matches(WORD_FORMATTING_OR_CODE)) {
    beside = side === "nextSibling" ? beside.firstChild : beside.lastChild;
  }
  return beside instanceof HTMLAnchorElement && addressOf(beside) === addressOf(anchor);
}

function anchorFormatting(anchor: HTMLAnchorElement, root: HTMLElement): WordsFormatting {
  if (adjoinsItsLink(anchor, "previousSibling") || adjoinsItsLink(anchor, "nextSibling")) {
    return "mixed";
  }
  const pieces: WordsPiece[] = [];
  const walker = document.createTreeWalker(anchor, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.textContent === "") {
      continue;
    }
    const formatting: string[] = [];
    let code = false;
    for (
      let holder = node.parentElement;
      holder !== null && holder !== root;
      holder = holder.parentElement
    ) {
      if (holder.tagName === "CODE") {
        code = true;
      } else if (holder.matches(WORD_FORMATTING)) {
        formatting.push(holder.tagName);
      }
    }
    pieces.push({ code, formatting: [...new Set(formatting)].sort().join(" ") });
  }
  return wordsFormatting(pieces);
}

function portalHost(
  link: HTMLElement,
  keepWords: boolean
): { host: HTMLElement; wordsKept: boolean } {
  let reached = link;
  while (reached.childNodes.length === 1) {
    const only = reached.firstChild;
    if (!(only instanceof HTMLElement && only.matches(WORD_FORMATTING_OR_CODE))) {
      break;
    }
    reached = only;
  }
  const mixed = reached.querySelector(WORD_FORMATTING_OR_CODE) !== null;
  if (!keepWords && !mixed) {
    reached.replaceChildren();
    return { host: reached, wordsKept: false };
  }
  const opening = document.createElement("span");
  (mixed ? link : reached).prepend(opening);
  return { host: opening, wordsKept: true };
}

export function collectReferenceAnchors(root: HTMLElement): ReferenceAnchor[] {
  const appOrigins = dispatchOrigins();
  const targets: ReferenceAnchor[] = [];
  const anchors = Array.from(
    root.querySelectorAll<HTMLAnchorElement>("a:not([data-dispatch-picture])")
  );
  const formatting = anchors.map((anchor) => anchorFormatting(anchor, root));
  for (const [position, anchor] of anchors.entries()) {
    const href = addressOf(anchor);
    if (href === null) {
      continue;
    }
    const text = anchor.textContent ?? "";
    const bare = anchor.getAttribute("data-dispatch-bare");
    const textUrl = wordsAreAddress(text, href);
    const route = textUrl
      ? referenceRouteFromHref(href, appOrigins)
      : nodeRouteFromHref(href, appOrigins);
    if (route === undefined) {
      if (/^\s*dispatch:\/\//i.test(href)) {
        rejectReferenceLink(anchor);
        continue;
      }
      const shown = anchor.getAttribute("href") ?? "";
      const here = hereHref(shown);
      if (here !== shown) {
        anchor.setAttribute("href", here);
      }
      continue;
    }
    const holdsPicture = anchor.querySelector("img, [data-dispatch-picture]") !== null;
    const only = anchor.firstChild;
    if (
      anchor.childNodes.length === 1 &&
      only instanceof Element &&
      only.matches("img[data-link], [data-dispatch-picture]")
    ) {
      anchor.setAttribute("data-dispatch-href", href);
    }
    const reads = holdsPicture
      ? "words"
      : referenceReading({
          address: href,
          party: isPartyRoute(route),
          words: bare === null ? text : undefined,
          wordsFormatting: formatting[position],
        });
    const reference = buildDispatchReference(route);
    const marked = markedStretches(anchor);
    const path = referenceHref(route);
    if (path === undefined && (reads === "words" || !namedWithoutPage(route))) {
      rejectReferenceLink(anchor);
      continue;
    }
    let link: HTMLElement = anchor;
    if (path === undefined) {
      link = document.createElement("span");
      link.append(...anchor.childNodes);
      anchor.replaceWith(link);
    } else {
      anchor.setAttribute("href", path);
      anchor.setAttribute("data-dispatch-ref", reference);
    }
    const { host, wordsKept } = holdsPicture
      ? { host: link, wordsKept: true }
      : portalHost(link, reads === "words");
    targets.push({
      address: bare === null || bare === "address",
      anchor: link,
      host,
      holdsPicture,
      key: `${reference}:${targets.length}`,
      marked,
      reads,
      route,
      text,
      wordsKept,
    });
  }
  return targets;
}

function markedStretches(anchor: HTMLElement): readonly WordStretch[] {
  if (anchor.querySelector(SEARCH_HIGHLIGHT_SELECTOR) === null) {
    return NO_STRETCHES;
  }
  const stretches: { start: number; end: number }[] = [];
  const walker = document.createTreeWalker(anchor, NodeFilter.SHOW_TEXT);
  let offset = 0;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const start = offset;
    offset += node.textContent?.length ?? 0;
    const mark = node.parentElement?.closest(SEARCH_HIGHLIGHT_SELECTOR);
    if (offset === start || mark === null || mark === undefined) {
      continue;
    }
    const last = stretches.at(-1);
    if (last !== undefined && last.end === start) {
      last.end = offset;
    } else {
      stretches.push({ end: offset, start });
    }
  }
  return stretches;
}
