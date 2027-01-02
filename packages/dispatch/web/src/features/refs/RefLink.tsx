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
import { fileAtVersion } from "./file-address";
import { issueReferenceName } from "./issue-reference-name";
import { isPartyRoute } from "./party-references";
import { showReferenceEllipsis } from "./reference-punctuation";
import { useOpensVersion } from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useReferenceHref, useReferenceLabel, useReferenceTarget } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  isTreeNodeRoute,
  namedWithoutPage,
  nodeRouteFromHref,
  parseNodeReference,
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
import type { HoldsTreeRow } from "./tree-row-words";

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
  readonly nativeHref?: string;
  readonly holdsPicture: boolean;
  readonly wordsKept: boolean;
}

export const pictureThumbnailClassName = `not-prose inline-block h-10 w-10 shrink-0 rounded-md border object-cover align-middle ${borderDefault}`;

export interface ReferenceLinking {
  readonly facts: TextReferenceFacts;
  readonly cited: ReadonlySet<string>;
}

type ReadAuthoredAttributes = (anchor: Element) => ReadonlyMap<string, string> | undefined;

export function RefLink({
  address,
  anchor,
  holdsPicture = false,
  marked = NO_STRETCHES,
  nativeHref,
  readAuthoredAttributes,
  reads,
  route,
  text,
  wordsKept = false,
}: {
  address: boolean;
  anchor?: HTMLElement;
  holdsPicture?: boolean;
  marked?: readonly WordStretch[];
  nativeHref?: string;
  readAuthoredAttributes?: ReadAuthoredAttributes;
  reads: ReferenceReading;
  route: DispatchReferenceRoute;
  text: string;
  wordsKept?: boolean;
}): ReactNode {
  const held = useContext(ReferenceReadsHeld);
  const target = useReferenceTarget(route, { text: false });
  const { known, picture, status, title } = target;
  const opensVersion = useOpensVersion(
    target.missing && reads === "words" && !holdsPicture ? route : undefined
  );
  const missing = target.missing && !opensVersion;
  const documentBlock = isDocumentBlock(route);
  const label = useReferenceLabel(
    holdsPicture || (reads === "words" && !documentBlock) ? undefined : route,
    target,
    address
  );
  const canonicalHref = useReferenceHref(route);
  const href = nativeHref ?? canonicalHref;
  const paintedAttributes =
    missing && anchor !== undefined ? readAuthoredAttributes?.(anchor) : undefined;
  useLayoutEffect(() => {
    if (anchor === undefined) return;
    if (missing) {
      return unlinkMissingReference(
        anchor,
        readAuthoredAttributes,
        paintedAttributes !== undefined
      );
    }
    if (anchor instanceof HTMLAnchorElement && href !== undefined) {
      anchor.setAttribute("href", href);
    }
  }, [anchor, href, missing, paintedAttributes, readAuthoredAttributes]);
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

const LINK_ATTRIBUTES = [
  "href",
  "data-dispatch-ref",
  "data-dispatch-href",
  "data-dispatch-authored-link",
  "data-markdown-link",
];

function unlinkMissingReference(
  anchor: HTMLElement,
  readAuthoredAttributes: ReadAuthoredAttributes | undefined,
  wasPainted: boolean
): () => void {
  const saved = LINK_ATTRIBUTES.flatMap((name) => {
    const value = anchor.getAttribute(name);
    return value === null ? [] : [[name, value] as const];
  });
  const reference =
    anchor.getAttribute("data-dispatch-ref") ?? anchor.getAttribute("data-dispatch-href") ?? "";
  for (const name of LINK_ATTRIBUTES) {
    anchor.removeAttribute(name);
  }
  anchor.setAttribute("data-dispatch-missing", reference);
  return () => {
    anchor.removeAttribute("data-dispatch-missing");
    const current = readAuthoredAttributes?.(anchor);
    if (current === undefined && !wasPainted) {
      for (const [name, value] of saved) {
        if (!anchor.hasAttribute(name)) anchor.setAttribute(name, value);
      }
      return;
    }
    for (const name of LINK_ATTRIBUTES) {
      const value = current?.get(name);
      if (value === undefined) anchor.removeAttribute(name);
      else anchor.setAttribute(name, value);
    }
  };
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

export function collectReferenceAnchors(
  root: HTMLElement,
  holdsTreeRow?: HoldsTreeRow
): ReferenceAnchor[] {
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
    const holdsPicture =
      anchor.querySelector("img, [data-dispatch-picture], [data-dispatch-doc-picture]") !== null;
    const textUrl = wordsAreAddress(text, href);
    // DISPATCH_TEXT_REFERENCES: a path or a fragment alone in a word link names no page. A query
    // alone selects something on the page that shows the link, so it names that page.
    const base = holdsPicture || href.startsWith("?") ? anchor.baseURI : appOrigins[0];
    const route =
      textUrl && !holdsPicture
        ? referenceRouteFromHref(href, appOrigins)
        : nodeRouteFromHref(href, appOrigins, base);
    if (route === undefined) {
      if (href.startsWith("dispatch://")) {
        anchor.replaceWith(...anchor.childNodes);
        continue;
      }
      const file = fileAtVersion(href);
      if (file !== undefined) {
        anchor.setAttribute("data-dispatch-href", href);
        anchor.setAttribute("href", file.link);
        continue;
      }
      const shown = anchor.getAttribute("href") ?? "";
      const here = hereHref(shown);
      if (here !== shown) {
        anchor.setAttribute("href", here);
      }
      continue;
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
    const treeNode = isTreeNodeRoute(route);
    const inTree = treeNode && holdsTreeRow?.(reference) === true;
    if (path === undefined && !treeNode && (reads === "words" || !namedWithoutPage(route))) {
      anchor.replaceWith(...anchor.childNodes);
      continue;
    }
    let authoredDestination: URL | undefined;
    if (path !== undefined && reads === "words" && !href.startsWith("dispatch://")) {
      const authored = new URL(href, base);
      const rendered = new URL(path, anchor.baseURI);
      if (authored.search !== rendered.search || authored.hash !== rendered.hash) {
        authoredDestination = authored;
      }
    }
    const nativeHref =
      authoredDestination === undefined
        ? undefined
        : `${authoredDestination.pathname}${authoredDestination.search}${authoredDestination.hash}`;
    let link: HTMLElement = anchor;
    if (path === undefined && inTree) {
      anchor.removeAttribute("href");
      anchor.setAttribute("data-dispatch-ref", reference);
      anchor.setAttribute("role", "link");
      anchor.setAttribute("tabindex", "0");
      anchor.classList.add("cursor-pointer");
      anchor.addEventListener("keydown", (event: KeyboardEvent) => {
        if (event.key !== "Enter" && event.key !== " ") return;
        event.preventDefault();
        event.stopPropagation();
        anchor.click();
      });
    } else if (path === undefined && treeNode) {
      anchor.removeAttribute("href");
      anchor.setAttribute("data-dispatch-ref", reference);
    } else if (path === undefined) {
      link = document.createElement("span");
      link.append(...anchor.childNodes);
      anchor.replaceWith(link);
    } else {
      anchor.setAttribute("href", nativeHref ?? path);
      anchor.setAttribute("data-dispatch-ref", reference);
      if (reads === "words") {
        const canonicalRoute = parseNodeReference(reference);
        const quoteHref =
          authoredDestination?.href ??
          (canonicalRoute !== undefined && referenceHref(canonicalRoute) === path
            ? reference
            : new URL(href, base).href);
        anchor.setAttribute("data-dispatch-authored-link", quoteHref);
      } else {
        anchor.removeAttribute("data-dispatch-authored-link");
      }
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
      nativeHref,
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
