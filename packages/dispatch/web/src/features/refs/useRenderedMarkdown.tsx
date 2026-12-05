import { type WordsPiece, wordsFormatting } from "@legion/contracts/dispatch-mentions";
import type { DOMSerializer, Node as ProseMirrorNode } from "prosemirror-model";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { DisplayTree } from "../../api/types";
import { keepTheReadersPlace } from "../doc/readers-place";
import { compiledBlockSchema } from "../doc/schema";
import { type AskBlockHost, applyAskBlockShell, askShellSlots } from "../doc/typed-block-drawing";
import { type CodeRange, codeRanges, isInCode } from "./code-ranges";
import { registerBodyReferences } from "./copy-references";
import { collectPictureAnchors, DispatchPicture, type PictureAnchor } from "./DispatchPicture";
import { TextAskCard } from "./markdown-cards";
import {
  type MarkdownEngine,
  type RawHtml,
  renderWithEngine,
  type SoftBreaks,
} from "./markdown-engine";
import { drawMermaidDiagrams } from "./mermaid-diagrams";
import { type InlineLink, inlineLinks } from "./party-references";
import {
  collectReferenceAnchors,
  HeldReferenceNames,
  keepsLink,
  type LinkReading,
  linkifyDispatchRefs,
  linkReading,
  linksReference,
  type ReferenceAnchor,
  type ReferenceLinking,
  RefLink,
  useLinkReads,
} from "./RefLink";
import { hostLinksReferences, type ReferenceHost, useReferenceHost } from "./reference-host";
import { needsSpecSlug } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  nodeRouteFromHref,
  referenceRouteFromHref,
} from "./routes";
import { SEARCH_HIGHLIGHT_MARK } from "./search-highlight";
import { readTextReferences, type TextReference } from "./text-references";
import {
  bodyTextOf,
  CODE_BLOCKS,
  CODE_MARK,
  childrenOf,
  treeMarks,
  treePiece,
} from "./tree-fragment";
import type { TextReferences } from "./useTextReferences";

/** The anchor list of a body with no references: one shared value, so re-rendering such a body
 *  leaves the state untouched instead of committing a fresh empty array each time. */
const NO_ANCHORS: readonly ReferenceAnchor[] = [];
/** The same, for a body with no Dispatch pictures. */
const NO_PICTURES: readonly PictureAnchor[] = [];
/** The same, for a body with no decision card to mount. */
const NO_ASK_HOSTS: readonly AskBlockHost[] = [];
/** The same, for a body that reads no name before the engine draws its links. */
const NO_EARLY_READS: readonly ReactNode[] = [];

/**
 * A host for each `ask` shell `paint` drew under `element` (`renderAskBlockShell`), paired in
 * document order with the parsed document's `ask` nodes. A surface that drew no shell for them
 * (`MarkdownPreview` paints one line of inline content) gets none: the shells must match the
 * nodes one for one, every one with its three slots (`askShellSlots`), or no card is mounted and
 * nothing is written. Once every shell has paired, it writes each through `applyAskBlockShell`,
 * and only there, because a card is mounted into it.
 */
function collectAskHosts(element: HTMLElement, parsed: ProseMirrorNode): readonly AskBlockHost[] {
  const shells = element.querySelectorAll<HTMLElement>('section[data-proof-block-type="ask"]');
  if (shells.length === 0) {
    return NO_ASK_HOSTS;
  }
  const nodes: ProseMirrorNode[] = [];
  parsed.descendants((node) => {
    if (node.type.name === "ask") {
      nodes.push(node);
    }
    return !node.isTextblock;
  });
  if (nodes.length !== shells.length) {
    return NO_ASK_HOSTS;
  }
  const paired: {
    readonly content: HTMLElement;
    readonly host: AskBlockHost;
    readonly shell: HTMLElement;
  }[] = [];
  for (const [index, node] of nodes.entries()) {
    const slots = askShellSlots(shells[index]);
    if (slots === undefined) {
      return NO_ASK_HOSTS;
    }
    const { content, footer, header } = slots;
    paired.push({ content, host: { footer, header, key: index, node }, shell: shells[index] });
  }
  for (const { content, host, shell } of paired) {
    applyAskBlockShell(shell, content, host.node);
  }
  return paired.map(({ host }) => host);
}

/** How a surface fills its element from the parsed document: `MarkdownBody` serializes the whole
 *  tree, `MarkdownPreview` one line of inline content. The serializer is the engine's: the
 *  schema's own, except that it writes a Dispatch picture as the placeholder a `DispatchPicture`
 *  portals into (`markdown-engine.ts`). */
export type PaintMarkdown = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  serializer: DOMSerializer
) => void;

export interface RenderedMarkdown {
  /** The engine could not load or parse the source, and the element holds it as literal text.
   *  It is the one final failure a body has: a parse still owed is `isPending`. */
  isFallback: boolean;
  /** The parse worker still owes this body's formatting (`markdown-engine.ts`). The element
   *  holds the body's own text, or the paint it had before the source changed: readable and
   *  selectable, under nothing, either way. */
  isPending: boolean;
  /** A `RefLink` portal into every reference anchor of the element, a `DispatchPicture` portal
   *  into every Dispatch picture's placeholder, and the provided decision card (`TextAskCard`)
   *  for every `ask` shell, which portals into the shell's slots itself; rendered inside it. */
  portals: ReactNode;
}

/** A surface's last pass over its rendered element, after the link pass has found each
 *  reference anchor and readied it for its portal (`collectReferenceAnchors`): it may style the
 *  element or add to it, and it leaves every anchor where the link pass put it. */
export type DecorateMarkdown = (element: HTMLElement) => void;

/**
 * What one piece of a sliced paint yields: `"page"` where the work it has just done reached the
 * page - a batch of the body put into the element - so the task ends there whatever is left of
 * `SLICE_MS`, and the engine styles and lays out that batch before the next one adds to it;
 * nothing where the work was off the page, where `SLICE_MS` alone decides when the thread goes
 * back. A painter yields `"page"` because the cost of attaching is not its own: it is paid by
 * the engine in the rendering update after the task, which no clock in the painter can measure.
 */
export type SliceYield = "page" | undefined;

/**
 * A `paint` run a piece at a time: it fills the element as `paint` does, yielding wherever the
 * work can be cut, and the element holds the whole body once it is done.
 * `useRenderedMarkdown` drives it across tasks for a body of more nodes than a batch, so a list
 * of thousands of items is built, and then put into the page, without holding the reader's thread
 * for one long task; everything a surface reads from a painted element - the ask hosts, the
 * anchors, the pictures, the diagrams, `onRendered` - waits for the last piece, so no portal and
 * no pass ever meets half a body.
 */
export type PaintMarkdownInSlices = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine
) => Generator<SliceYield>;

/** How long one slice of off-page work may hold the page's thread before it hands it back. */
const SLICE_MS = 50;

/**
 * How many nodes of the built body one task puts into the page. What an engine spends on a batch
 * is the style and layout of what has just arrived, in the rendering update after that task, so
 * the batch is what one such pass costs. Measured on this pod against the dashboard's own
 * stylesheet, an 8,000-item list: put in with one `replaceChildren` the
 * thread runs no task for 918-971 ms in WebKit, 211 ms in Chromium and 173 ms in Firefox; put in
 * 500 nodes at a time, 72 ms, 124 ms and 39 ms, because each engine then lays out only the items
 * of the batch. WebKit is why the batch exists at all: it spends ~700 ms on a pass over 16,000
 * freshly attached nodes whether their boxes are laid out or skipped, so nothing but splitting
 * the attach brings it under the second a reader may wait.
 *
 * `MarkdownBody`'s sliced painter attaches a batch of this many nodes, and the decision to paint
 * in slices at all is read against the same number (`paintsAcrossTasks`), so what a task puts
 * into the page and what is worth splitting into tasks cannot drift apart.
 */
export const ATTACH_BATCH = 500;

/** How many nodes `node` holds, itself included, counted no further than `limit`: a document
 *  bigger than a batch answers `limit` or a little more, which is all the decision below needs
 *  to know. Shaped as `MarkdownBody`'s own count over a built node, since the two answer the
 *  same question about a tree neither may walk whole. */
function nodesInDocument(node: ProseMirrorNode, limit: number): number {
  let count = 1;
  for (let child = 0; child < node.childCount && count < limit; child += 1) {
    count += nodesInDocument(node.child(child), limit - count);
  }
  return count;
}

/**
 * Whether the paint of `parsed` is worth building and attaching across tasks rather than in one.
 *
 * This is not the parse worker's rule (`parsesInTheWorker` in `markdown-engine.ts`), and it is
 * read of the document rather than of the source for the reason that rule cannot answer it: a
 * stored text is drawn from the tree the server read it into and is parsed nowhere, in the
 * worker or on the page, whatever its length, so a body of 32,000 characters reaches this
 * callback with nothing having gone to the worker at all. Source length no longer tracks what a
 * paint weighs in either direction: 30,000 characters of one paragraph are two nodes in the
 * page, and 2,100 characters of a list are more than a thousand.
 *
 * What a paint costs is the nodes it attaches, and the style and layout the engine pays for them
 * afterwards, a batch at a time (`ATTACH_BATCH`). So the decision counts the document's own
 * nodes, which is the only measure of that this callback holds, and counts no further than one
 * batch: a document that fits in a batch reaches the page in a single task whether it is sliced
 * or not, and slicing it would only mark it pending and keep a reader's place across a paint
 * that never grows the page under them. Each node of the document draws at least one node in
 * the page, so the count is a floor under what the attach will put there.
 */
function paintsAcrossTasks(parsed: ProseMirrorNode): boolean {
  return nodesInDocument(parsed, ATTACH_BATCH + 1) > ATTACH_BATCH;
}

/** What a sliced paint tells its caller as it runs: `afterPageBatch` ends a task that stopped
 *  on a piece which reached the page; `done` runs once the last piece is in. */
interface SlicedPaintSteps {
  afterPageBatch(): void;
  done(): void;
}

/**
 * Runs `slices` across tasks: each task does at most `SLICE_MS` of off-page work and ends at
 * once on a piece that reached the page (`SliceYield`), so neither the building of the 16,000
 * elements of an 8,000-item list nor the engine's styling and layout of them ever falls into one
 * task.
 *
 * Returns the cancel: it drops the task that was queued and stops the generator where it stands,
 * which runs the painter's own clean-up (`Generator.return`). A painter that empties the element
 * before its first batch puts back what it held there (`MarkdownBody`'s `paintBlockInSlices`),
 * so a stopped paint leaves no part of a body on screen. Calling it once the last piece has
 * landed does nothing.
 */
function paintAcrossTasks(
  slices: Generator<SliceYield>,
  { afterPageBatch, done }: SlicedPaintSteps
): () => void {
  let timer: number | undefined;
  const nextSlice = (): void => {
    const until = performance.now() + SLICE_MS;
    let last = false;
    let reachedThePage = false;
    // A piece whose work reached the page ends the task where it stands: what it costs is the
    // engine's own styling and layout of it, which this thread's clock cannot see, so the budget
    // must not pack another batch in behind it.
    do {
      const piece = slices.next();
      last = piece.done === true;
      reachedThePage = piece.value === "page";
    } while (!last && !reachedThePage && performance.now() < until);
    if (reachedThePage) {
      afterPageBatch();
    }
    if (last) {
      done();
      return;
    }
    timer = window.setTimeout(nextSlice, 0);
  };
  nextSlice();
  return () => {
    window.clearTimeout(timer);
    slices.return(undefined);
  };
}

/** What a surface tells `useRenderedMarkdown` beyond its element, source and paint; each has a
 *  default, so a surface names only what it changes. */
export interface RenderedMarkdownOptions {
  /** The shape each Dispatch picture's `DispatchPicture` takes: `block` (the default) at the
   *  column's width, `inline` as a thumbnail beside its caption. */
  pictures?: "block" | "inline";
  /** The surface's last pass over its rendered element (`DecorateMarkdown`); none by default. */
  decorate?: DecorateMarkdown;
  /** Called after each render lands; none by default. */
  onRendered?: () => void;
  /** The soft-break parse policy (`SoftBreaks`): `space`, the default, or `line`. */
  softBreaks?: SoftBreaks;
  /** The raw-HTML parse policy (`RawHtml`): `refuse`, the default, which keeps an HTML comment
   *  as the characters its author wrote, or `text`, which every body renderer passes - an HTML
   *  comment draws as nothing. Any other raw HTML reads as its literal characters either way,
   *  and neither policy sends a body to the literal-text fallback. */
  rawHtml?: RawHtml;
  /** `paint`, a piece at a time (`PaintMarkdownInSlices`), for a body of more nodes than one task
   *  puts into the page (`paintsAcrossTasks`); without one such a body is painted in one go, as
   *  every other body is. */
  paintInSlices?: PaintMarkdownInSlices;
  /** What the link pass may link in the painted text (`ReferenceLinking`): what the surface's
   *  own reading of its source cites and what is known about it, and the readings it was found
   *  in (`useTextReferences`). The names a body's links read are read before the engine draws
   *  them by the same facts (`earlyNameReads`). */
  references: TextReferences;
  /** Which links the paint draws, and so which names are read before the engine draws them
   *  (`EarlyNames`); `every`, by default. */
  earlyNames?: EarlyNames;
}

/**
 * Which of a body's links its paint draws, and so which of their names are read before the
 * engine draws them (`earlyNameReads`):
 * - `every`: the links of every block, as a whole body and a preview draw them;
 * - `first`: those of the first text block alone, as `MarkdownBody`'s inline variant draws it
 *   (`paintInline`), which draws every later block as its plain words, a link's words among them
 *   and its address left out;
 * - `none`: no link, for a body with no tree whose references were read from a text other than
 *   `markdown` (`MarkdownBody`'s `referenceText`), a whole field's, whose places say nothing of
 *   what this element draws.
 */
export type EarlyNames = "every" | "first" | "none";

/** Every anchor a paint leaves for a portal: the reference anchors the link pass found, and each
 *  Dispatch picture's placeholder after `decorate` has run. */
interface PortalAnchors {
  readonly pictures: readonly PictureAnchor[];
  readonly references: readonly ReferenceAnchor[];
}

/**
 * Every link of a painted body as inert, link-styled text, for a host that is already one
 * control - a link (a reply quote, an unfurl card, a hover card, a Broadcasts row), a search
 * option or a margin card's toggle. A link inside one is a link in a link: a click on it would
 * follow the inner link and the outer control at once, and it would be a second tab stop inside
 * a tooltip. The words, their formatting and a reference's `data-dispatch-ref` (its hover card)
 * stay; the host is the one thing a click or a key press follows. The anchors follow their words
 * into the spans that replaced them, so each reference's portal still mounts where its words are.
 * A person's reference is a span already (`collectReferenceAnchors`), no link to make inert.
 */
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

/** Runs the link pass, the host's own pass over what it linked, `decorate` and the picture pass
 *  over a freshly painted element, in that order, and answers what the portals mount into. */
function portalAnchors(
  element: HTMLElement,
  decorate: DecorateMarkdown | undefined,
  references: ReferenceLinking,
  host: ReferenceHost
): PortalAnchors {
  linkifyDispatchRefs(element, references);
  const found = collectReferenceAnchors(element);
  const live = hostLinksReferences(host) ? found : inertLinks(element, found);
  decorate?.(element);
  const placeholders = collectPictureAnchors(element);
  return {
    pictures: placeholders.length === 0 ? NO_PICTURES : placeholders,
    references: live.length === 0 ? NO_ANCHORS : live,
  };
}

/** What the link to one target reads (`useLinkReads`): the target's route, as the link pass reads
 *  its address, and whether the link names it by its label, which a link whose words its author
 *  wrote does not. */
interface EarlyRead {
  readonly labelled: boolean;
  readonly route: DispatchReferenceRoute;
}

/** What every link of a body reads, once for each target, keyed by the target's reference: two
 *  links to one target read it once, named by its label where either link is. */
type EarlyReads = Map<string, EarlyRead>;

function addRead(found: EarlyReads, read: EarlyRead | undefined): void {
  if (read === undefined) {
    return;
  }
  const key = buildDispatchReference(read.route);
  if (found.get(key)?.labelled !== true) {
    found.set(key, read);
  }
}

/** What a link the link pass reads as `read` reads, where it keeps the link (`keepsLink`); none
 *  where it draws its words instead. */
function keptRead(read: LinkReading | undefined): EarlyRead | undefined {
  return read === undefined || !keepsLink(read.route, read.reads)
    ? undefined
    : { labelled: read.reads !== "words", route: read.route };
}

/** What the link the link pass wraps `reference` in reads, where the reference stands on its own
 *  and the link pass links it (`linksReference`), read as `collectReferenceAnchors` reads that
 *  link. Three are left to the links the engine draws: a bare key and a `#id`, which link only
 *  once the reads the reading waits on have answered, and an address with a short id still
 *  unresolved, whose item is read under the whole id once the reading names it. */
function standingRead(reference: TextReference, cited: ReadonlySet<string>): EarlyRead | undefined {
  if (
    reference.form !== "address" ||
    reference.unresolved ||
    reference.reference === undefined ||
    !linksReference(reference, cited)
  ) {
    return undefined;
  }
  return keptRead(
    linkReading(reference.reference, reference.text, { bare: true, formatting: "plain" })
  );
}

/** One anchor the paint draws for a link of a text block of a tree (`collectReferenceAnchors`):
 *  the run of the block's text nodes one link mark covers, which Proof's schema draws as one
 *  anchor whatever formatting it holds; its address as the anchor carries it; and whether it
 *  stands against another anchor of that address, or a hard break from one, which makes it a part
 *  of one link a hard break cuts, its words formatted in part (`adjoinsItsLink`). */
interface TreeAnchor {
  readonly address: string;
  readonly title: unknown;
  readonly pieces: WordsPiece[];
  text: string;
  end: number;
  adjoins: boolean;
}

/**
 * What the links of one text block of a tree (`children`) read, as the paint draws the block:
 * each anchor (`TreeAnchor`) read from its own words and their formatting, as
 * `collectReferenceAnchors` reads it (`linkReading`), and each text or raw-HTML node
 * (`bodyTextOf`) no link or code holds read by the link pass's own rule, one node at a time, as
 * it reads them (`linkifyDispatchRefs`). An address a leaf of the block carries a link of - a
 * picture or raw-HTML node inside a link - is read by no link here, since its anchor holds the
 * leaf, and nor is a reference standing in a block a search hit highlights, whose highlighted
 * runs the link pass reads across their nodes.
 */
function readTreeBlock(
  children: readonly DisplayTree[],
  { cited, facts }: ReferenceLinking,
  found: EarlyReads
): void {
  const anchors: TreeAnchor[] = [];
  const leafLinked = new Set<string>();
  const standing: string[] = [];
  let highlighted = false;
  for (const [index, child] of children.entries()) {
    const { link, names } = treeMarks(child);
    // The address the anchor carries: Proof's serializer trims it (`dispatchHrefAttribute`).
    const address = typeof link?.href === "string" ? link.href.trim() : undefined;
    const text = bodyTextOf(child);
    if (text === undefined || (child.type !== "text" && link !== undefined)) {
      if (address !== undefined) {
        leafLinked.add(address);
      }
      continue;
    }
    highlighted ||= names.includes(SEARCH_HIGHLIGHT_MARK);
    if (link === undefined) {
      if (!names.includes(CODE_MARK)) {
        standing.push(text);
      }
      continue;
    }
    if (address === undefined) {
      continue;
    }
    const last = anchors.at(-1);
    if (last?.end === index && last.address === address && last.title === link.title) {
      last.text += text;
      last.pieces.push(treePiece(names));
      last.end += 1;
      continue;
    }
    const adjoins =
      last?.address === address &&
      (last.end === index || (last.end === index - 1 && children[index - 1]?.type === "hardbreak"));
    if (adjoins) {
      last.adjoins = true;
    }
    anchors.push({
      address,
      adjoins,
      end: index + 1,
      pieces: [treePiece(names)],
      text,
      title: link.title,
    });
  }
  for (const { address, adjoins, pieces, text } of anchors) {
    if (!leafLinked.has(address)) {
      const formatting = adjoins ? "mixed" : wordsFormatting(pieces);
      addRead(found, keptRead(linkReading(address, text, { bare: false, formatting })));
    }
  }
  if (!highlighted) {
    for (const text of standing) {
      for (const reference of readTextReferences(text, facts).references) {
        addRead(found, standingRead(reference, cited));
      }
    }
  }
}

/** The nodes of Proof's schema that are text blocks, whose children are inline content: each is
 *  one of a body's blocks to `paintInline` (`flattenInline`). */
const TEXT_BLOCKS: ReadonlySet<string> = new Set(["paragraph", "heading", ...CODE_BLOCKS]);

/**
 * What the links of a body drawn from `tree` read, as the paint draws them (`readTreeBlock`): in
 * every text block where `drawn` is `every`, and where it is `first`, in the first one, as
 * `paintInline` draws it, and in the plain words it draws every later one as - a block's text
 * outside its code spans, joined (`plainTextExcludingCode`) - read whole by the link pass's own
 * rule, as the one text node they are. A code block is left to the links the engine draws: the
 * block paint links nothing in one, but the inline paint draws a first one's text with no
 * `<code>` around it, and a later one's text among the plain words, where the link pass links
 * each address the body cites.
 */
function treeReads(
  tree: DisplayTree,
  linking: ReferenceLinking,
  drawn: Exclude<EarlyNames, "none">,
  found: EarlyReads
): void {
  let head = true;
  const later: string[] = [];
  const walk = (node: DisplayTree): void => {
    const children = childrenOf(node) ?? [];
    if (!TEXT_BLOCKS.has(node.type) && !children.some((child) => child.type === "text")) {
      for (const child of children) {
        walk(child);
      }
      return;
    }
    const first = head;
    head = false;
    if (CODE_BLOCKS.has(node.type)) {
      return;
    }
    if (drawn === "every" || first) {
      readTreeBlock(children, linking, found);
      return;
    }
    const words = children
      .filter(
        (child) => typeof child.text === "string" && !treeMarks(child).names.includes(CODE_MARK)
      )
      .map((child) => child.text)
      .join("")
      .trim();
    if (words !== "") {
      later.push(words);
    }
  };
  walk(tree);
  if (later.length > 0) {
    for (const reference of readTextReferences(` ${later.join(" ")}`, linking.facts).references) {
      addRead(found, standingRead(reference, linking.cited));
    }
  }
}

/** A stretch of a text, `[start, end)`. */
interface Stretch {
  readonly start: number;
  readonly end: number;
}

/** Whether one of `stretches` holds the character at an offset: they are merged once, in order,
 *  and each offset is found by `isInCode`'s binary search. */
function holding(stretches: readonly Stretch[]): (at: number) => boolean {
  const merged: Stretch[] = [];
  for (const stretch of [...stretches].sort((one, other) => one.start - other.start)) {
    const last = merged.at(-1);
    if (last !== undefined && stretch.start <= last.end) {
      merged[merged.length - 1] = { end: Math.max(last.end, stretch.end), start: last.start };
    } else {
      merged.push(stretch);
    }
  }
  return (at) => isInCode(merged, at);
}

/** A blank line, from the line break that ends the line before it. */
const PARAGRAPH_END = /\n[ \t]*(?:\r?\n|$)/g;

/** Where the paragraph `at` stands in ends: at the blank line after it, or at the text's end. */
function paragraphEnd(markdown: string, at: number): number {
  PARAGRAPH_END.lastIndex = at;
  return PARAGRAPH_END.exec(markdown)?.index ?? markdown.length;
}

/** The front matter a text opens with, from its `---` or `+++` line to the line that closes it,
 *  or to the text's end where none does. */
const FRONT_MATTER =
  /^(?:---|\+\+\+)[ \t]*\r?\n(?:[\s\S]*?\n(?:---|\+\+\+|\.\.\.)[ \t]*(?=\r?\n|$)|[\s\S]*)/;

/**
 * The stretches of `markdown` the paint draws nothing of as the body's own text, and so no link
 * or reference in them reads: the front matter it opens with, drawn as code; each HTML comment
 * outside code where raw HTML is drawn as text (`rawHtml: "text"`), which draws as nothing, from
 * its `<!--` to its `-->`; and from each `]:` to the end of its paragraph, where a link reference
 * definition stands, which draws as nothing. An HTML comment with no end runs to the text's end.
 */
function unreadStretches(
  markdown: string,
  rawHtml: RawHtml,
  inCode: (at: number) => boolean
): Stretch[] {
  const found: Stretch[] = [];
  const frontMatter = FRONT_MATTER.exec(markdown);
  if (frontMatter !== null) {
    found.push({ end: frontMatter[0].length, start: 0 });
  }
  if (rawHtml === "text") {
    for (let at = markdown.indexOf("<!--"); at >= 0; ) {
      if (inCode(at)) {
        at = markdown.indexOf("<!--", at + 4);
        continue;
      }
      const close = markdown.indexOf("-->", at + 4);
      const end = close < 0 ? markdown.length : close + 3;
      found.push({ end, start: at });
      at = markdown.indexOf("<!--", end);
    }
  }
  for (let at = markdown.indexOf("]:"); at >= 0; ) {
    const end = paragraphEnd(markdown, at);
    found.push({ end, start: at });
    at = markdown.indexOf("]:", end);
  }
  return found;
}

/** A line that holds nothing but spaces and tabs, from the start of the line. */
const BLANK_LINE = /[ \t]*(?:\r?\n|$)/y;

/**
 * The stretch of each bracket of `markdown`, from a `[` to the `]` outside code that closes it,
 * or to the end of its paragraph where none does: where a text defines a reference-style link,
 * the words in any bracket may be that link's (`[dispatch://…][n]`, `[dispatch://…][]`, or the
 * label alone), which the link pass reads no reference in. An escaped bracket opens and closes
 * nothing.
 */
function bracketStretches(markdown: string, inCode: (at: number) => boolean): Stretch[] {
  const found: Stretch[] = [];
  let depth = 0;
  let open = 0;
  for (let at = 0; at < markdown.length; at += 1) {
    const character = markdown.charAt(at);
    if (character === "\\") {
      at += 1;
    } else if (character === "\n") {
      BLANK_LINE.lastIndex = at + 1;
      if (depth > 0 && BLANK_LINE.test(markdown)) {
        found.push({ end: at, start: open });
        depth = 0;
      }
    } else if (character === "[") {
      if (depth === 0) {
        open = at;
      }
      depth += 1;
    } else if (character === "]" && depth > 0 && !inCode(at)) {
      depth -= 1;
      if (depth === 0) {
        found.push({ end: at + 1, start: open });
      }
    }
  }
  if (depth > 0) {
    found.push({ end: markdown.length, start: open });
  }
  return found;
}

/** The names of the typed blocks this build's block schema declares (`compiledBlockSchema`): a
 *  container directive of any other name is drawn as the text of its fence lines. */
const DECLARED_BLOCKS: ReadonlySet<string> = new Set(
  compiledBlockSchema.types.map((type) => type.name)
);

/** A container directive's opening fence, from the start of a line past the quote markers and
 *  list item markers it may stand in: three colons or more, a name, and the rest of the line. */
const DIRECTIVE_OPENER = /^(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])[ \t]))*[ \t]*:{3,}([^\s[{]+)(.*)$/s;

/**
 * Whether each offset of `markdown` stands on the opening line of a container directive of a
 * block the block schema declares (`DECLARED_BLOCKS`) - `:::ask{…}`, `:::callout{kind="warning"
 * title="…"}` - which the engine reads as a typed block's name and attributes rather than as the
 * body's text: it draws some of them in a header of its own and drops the rest, a forged server
 * attribute among them. Such a line ends after the name, its `[label]` and its `{attributes}`;
 * one with anything after them opens no block, and its text is drawn and linked as any other.
 * The answer for a line is read once, for the first offset on it asked about.
 */
function directiveOpeners(markdown: string): (at: number) => boolean {
  let start = 0;
  let end = -1;
  let opens = false;
  return (at) => {
    if (at < start || at > end) {
      start = markdown.lastIndexOf("\n", at - 1) + 1;
      const next = markdown.indexOf("\n", at);
      end = next < 0 ? markdown.length : next;
      const opener = DIRECTIVE_OPENER.exec(markdown.slice(start, end));
      const rest = opener?.[2]?.trim() ?? "";
      opens =
        opener !== null &&
        DECLARED_BLOCKS.has(opener[1] ?? "") &&
        (rest === "" || (/^[[{]/.test(rest) && /[\]}]$/.test(rest)));
    }
    return opens;
  };
}

/** Blank lines before a text's first block. */
const LEADING_BLANK_LINES = /^(?:[ \t]*\r?\n)*/;

/** A line that may open a block other than a paragraph, or interrupt one: a heading, a quote, a
 *  list item, a fence, raw HTML, a typed block, a table, a definition, a thematic break or a
 *  heading's underline, or an indented line of code. */
const BLOCK_LINE =
  /^(?: {4}|\t| {0,3}(?:[#>|<]|[-+*](?:[ \t\r]|$)|\d{1,9}[.)](?:[ \t\r]|$)|`{3}|~{3}|:{3}|\[[^\]]*\]:|[-*_=+][-*_=+ \t\r]*$))/;

/** Where the first block of `markdown` ends, where that block is certainly a paragraph: one
 *  whose lines none may open another block (`BLOCK_LINE`) and that holds no `|`, which may make
 *  it a table. Undefined for any other first block. */
function firstParagraphEnd(markdown: string): number | undefined {
  const start = LEADING_BLANK_LINES.exec(markdown)?.[0].length ?? 0;
  const end = paragraphEnd(markdown, start);
  const paragraph = markdown.slice(start, end);
  return paragraph.includes("|") || paragraph.split("\n").some((line) => BLOCK_LINE.test(line))
    ? undefined
    : end;
}

/** The route `href` names whichever way a link's words have it read - as text cites it
 *  (`referenceRouteFromHref`) or as a request names it (`nodeRouteFromHref`) - where the two
 *  agree, as they do for every reference inside the bounds the index keys; undefined where they
 *  do not, or where neither names one. */
function agreedRoute(href: string): DispatchReferenceRoute | undefined {
  const cited = referenceRouteFromHref(href);
  const named = nodeRouteFromHref(href);
  return cited === undefined ||
    named === undefined ||
    buildDispatchReference(cited) !== buildDispatchReference(named)
    ? undefined
    : named;
}

/** An address the link pass links where it stands as text (`linkifyDispatchRefs`), which the
 *  text reader reads only where it starts so (`@legion/contracts`'s `referenceSpans`): a
 *  `dispatch://` address or an `http(s)://` URL. A path is no such address. */
const STANDING_ADDRESS = /^(?:dispatch|https?):\/\//;

/** Characters of a link's address the parser reads as other characters - an escape, an entity -
 *  or that may end the table cell the link stands in. */
const RETYPED_ADDRESS = /[\\&|]/;

/** Characters of a link's words that may format them, escape or encode one of them, open a
 *  bracket or raw HTML inside them, end the table cell they stand in, or break their line. */
const TYPED_WORDS = /[*_~`\\&<[|\r\n]/;

/** An HTML comment, from its `<!--` to its `-->`, or to the text's end where none closes it. */
const HTML_COMMENT = /<!--[\s\S]*?(?:-->|$)/g;

/**
 * What the link the engine draws for the inline link `link` of `markdown` reads, as
 * `collectReferenceAnchors` reads it (`linkReading`), or undefined where it makes no read. The
 * parser draws some links as no link - inside raw HTML, or in a table cell a `|` ends - and
 * leaves their characters standing as text, where the link pass links only an address the text
 * reader reads (`STANDING_ADDRESS`), as text cites it: so a link to any other address, a path
 * among them, reads nothing here, and is left to the link the engine draws. Nor does an address
 * the parser reads otherwise than it is typed (`RETYPED_ADDRESS`), nor words that are blank once
 * their HTML comments are gone, which draw no link - the paint draws a comment as nothing - or
 * one of a space. Words that hold a character the parser may read as formatting, an escape or
 * markup (`TYPED_WORDS`) read as their author's words, which read no label, so never more than
 * the link reads whatever the parser makes of them; any other words read as they are typed,
 * which is how the parser draws them. Either way the route is the one both readings of the href
 * agree on (`agreedRoute`), so a link drawn as no link reads what the link pass reads of the
 * address it leaves standing.
 */
function inlineLinkRead(markdown: string, link: InlineLink): EarlyRead | undefined {
  const href = markdown.slice(link.addressStart, link.addressEnd);
  const words = markdown.slice(link.open + 1, link.wordsEnd);
  const route =
    RETYPED_ADDRESS.test(href) ||
    !STANDING_ADDRESS.test(href) ||
    words.replace(HTML_COMMENT, "").trim() === ""
      ? undefined
      : agreedRoute(href);
  if (route === undefined) {
    return undefined;
  }
  return TYPED_WORDS.test(words)
    ? keptRead({ reads: "words", route })
    : keptRead(linkReading(href, words, { bare: false, formatting: "plain" }));
}

/**
 * What the links of a body with no tree read, from `markdown` and the body's own reading of it
 * (`references.reading`): each inline link but a picture and a link a picture's caption holds
 * (`inlineLinkRead`), and each address standing on its own outside code and outside every link's
 * words, address and title (`standingRead`). Nothing is read on a container directive's opening
 * line (`directiveOpeners`), in a stretch the paint draws nothing of (`unreadStretches`), and,
 * where the text defines a reference-style link, in any bracket's words (`bracketStretches`).
 * Where `drawn` is `first`, only the first block is read, and only where it is certainly a
 * paragraph (`firstParagraphEnd`): the plain words the inline paint draws every later block as
 * join the block's nodes as the markdown does not show.
 */
function markdownReads(
  markdown: string,
  { cited, reading }: TextReferences,
  drawn: Exclude<EarlyNames, "none">,
  rawHtml: RawHtml,
  found: EarlyReads
): void {
  const end = drawn === "every" ? markdown.length : firstParagraphEnd(markdown);
  if (end === undefined) {
    return;
  }
  let code: readonly CodeRange[] | undefined;
  const inCode = (at: number): boolean => {
    code ??= codeRanges(markdown);
    return isInCode(code, at);
  };
  const unread = holding(unreadStretches(markdown, rawHtml, inCode));
  const onOpener = directiveOpeners(markdown);
  const links = markdown.includes("](") ? inlineLinks(markdown) : [];
  const spanOf = ({ close, open }: InlineLink): Stretch => ({ end: close, start: open });
  const inPicture = holding(links.filter((link) => link.picture).map(spanOf));
  for (const link of links) {
    if (
      !link.picture &&
      link.close <= end &&
      !inPicture(link.open) &&
      !unread(link.open) &&
      !onOpener(link.open)
    ) {
      addRead(found, inlineLinkRead(markdown, link));
    }
  }
  const inLink = holding([
    ...links.map(spanOf),
    ...(markdown.includes("]:") ? bracketStretches(markdown, inCode) : []),
  ]);
  for (const reference of reading.references) {
    if (
      reference.start < end &&
      !reference.inCode &&
      !inLink(reference.start) &&
      !unread(reference.start) &&
      !onOpener(reference.start)
    ) {
      addRead(found, standingRead(reference, cited));
    }
  }
}

/**
 * What every link of a body reads once the engine draws it, once for each target, found before
 * the engine is there by the link pass's own rules (`RefLink.tsx`): what `collectReferenceAnchors`
 * reads a link as (`linkReading`), whether it keeps it a link (`keepsLink`), and whether the link
 * pass links a reference standing on its own (`linksReference`), by the facts it links by
 * (`ReferenceLinking`). A read made here that no link makes would be one read too many, so
 * wherever the text cannot say what the paint draws nothing is read, and the link makes its own
 * reads once the engine draws it, as it did before.
 *
 * A body with a `tree` - a stored comment, message, ask question or excerpt - is painted from
 * that tree, which is here before the engine is, so its links are read from it (`treeReads`), as
 * the paint draws them: the parser has already read each link's words and formatting, resolved
 * each reference-style link, dropped each HTML comment where it read the body mode (one any other
 * mode keeps is a raw-HTML node, drawn and read as its characters) and set code and pictures
 * apart. A body with none is read from `markdown` (`markdownReads`).
 *
 * Left to the links the engine draws, and so to the reads they make then: a bare key and a `#id`,
 * and an address with a short id still unresolved (`standingRead`); what a typed block's header
 * draws from the block's attributes; a code block, whose text the inline paint draws with no
 * `<code>` around it (`treeReads`); and a picture's own link. In a body with a tree, also a link
 * a leaf stands in (a picture or raw-HTML node), and a reference standing in a block a search hit
 * highlights (`readTreeBlock`). In one with none, also a link to a path, or to any other address
 * that is no standing one, the label of a link whose words hold formatting or markup, a link
 * whose href the two readings of a reference name differently, past the bounds the index keys
 * (`inlineLinkRead`), every block of an inline body after its first, and whatever else stands
 * where the markdown alone cannot say what the paint draws (`markdownReads`).
 */
function earlyNameReads(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  drawn: Exclude<EarlyNames, "none">,
  rawHtml: RawHtml
): ReadonlyMap<string, EarlyRead> {
  const found: EarlyReads = new Map();
  if (tree === undefined) {
    markdownReads(markdown, references, drawn, rawHtml, found);
  } else {
    treeReads(tree, references, drawn, found);
  }
  return found;
}

/** The reads the link to one target makes once the engine draws it, made through the link's own
 *  hook (`useLinkReads`) in the commit that mounts the body, so the link finds each answered or
 *  still out and sends none of its own: under a host that names the link (`held`), its href
 *  alone, which it is mounted for only where that href reads anything (`needsSpecSlug`). Every
 *  link it stands in for writes an address of its target - one standing on its own, or a link
 *  the paint drew (`ReferenceAnchor.address`). It draws nothing. */
function EarlyNameRead({
  held,
  labelled,
  route,
}: EarlyRead & { readonly held: boolean }): ReactNode {
  useLinkReads(route, { address: true, held, labelled });
  return null;
}

/** Told of an element a body has just been painted into late (`onMarkdownLatePaint`). */
type LatePaintListener = (element: HTMLElement) => void;

const latePaintListeners = new Set<LatePaintListener>();

/**
 * Calls `listener` with each element a body has just been painted into after the commit that drew
 * it, in the task that painted it, before the browser paints: a body the reader was shown as
 * pending, and one that carries its tree and so waited for the engine's chunk with nothing of it
 * shown and no pending mark (`renderWithEngine` marks only a body with no tree pending
 * meanwhile). Two listen, and each places the reader again where it last placed them, if they
 * still stand there: `use-follow-latest.ts`, where the newest turn formats after Jump to latest
 * placed the reader at it - an empty body as much as a pending one, which is what its own rule
 * asks of any body that formats after that placement - and which also places again a reader who
 * stands at the top of the box, whom it reads as following the newest turn; and the Inbox's
 * thread (`features/inbox/ThreadBody.tsx`'s `ThreadTurns`), where a body of a thread opened at
 * its first unread message formats after that placement, which a thread drawn before the engine
 * had arrived made against bodies still pending or empty and so short, and which places nothing
 * while the reader has Newest first picked. Answers the unsubscribe.
 */
export function onMarkdownLatePaint(listener: LatePaintListener): () => void {
  latePaintListeners.add(listener);
  return () => {
    latePaintListeners.delete(listener);
  };
}

/**
 * What every Markdown-bearing element does once mounted, in the layout phase of the commit
 * (`renderWithEngine`, which says why that phase): `tree`, the reading Go made of a stored
 * text, is drawn and handed to `paint`; a text Dispatch does not store, which carries no tree,
 * has `markdown` parsed here instead and handed to `paint` the same way; and without an engine,
 * a tree the schema refuses or a parse the engine refuses, `markdown` is written into the
 * element as literal text with `isFallback` set. A dispatch:// reference stays literal text to
 * Markdown (it isn't a scheme GFM autolinks), so bare refs then get wrapped into real links; a
 * Dispatch dashboard URL, at any of its origins, is already a real link by then (GFM autolinked
 * it, or the author wrote it as Markdown link syntax). Either way, every reference anchor gets its
 * href rewritten to the SPA route and its text handed to a portal-mounted `RefLink` for the
 * resolved title, or, under a host that names every reference its words cite
 * (`HeldReferenceNames`), for the name that host holds.
 * The engine's chunk can arrive after the reads sent beside this body have answered, and a link
 * that waited for it to draw would only then send its target's read, a wave of reads of its own.
 * So what each such link reads is read before that, in the commit that mounts the element, from
 * the text the page already holds - the body's tree where it has one, else `markdown` - and
 * through the link's own hook (`earlyNameReads`, `EarlyNameRead`): a late engine delays the names
 * and adds no wave of reads. Under a host that names every reference that is each link's href
 * alone, read only for a link whose href reads anything (`needsSpecSlug`), `earlyNames` says
 * which links the paint draws, and the reads are dropped once the paint whose links they stand
 * in for has landed.
 * `decorate` runs last, on the fallback text as on a painted element, so a plain lead it
 * prepends is never read as a reference; it leaves every anchor where the link pass put it. Each
 * Dispatch picture's placeholder is found after it, wherever the paint left one, and gets a
 * portal-mounted `DispatchPicture` in the shape `pictures` names. Where the app provides a
 * decision card (`TextAskCard`), each `ask` shell a parsed `paint` drew gets one, mounted in the
 * same commit (`collectAskHosts`); the card is a dependency, so a new provider value renders
 * again. On a painted body, each fenced `mermaid` block then draws as its diagram
 * (`drawMermaidDiagrams`, which draws a source it has not drawn before late, once its worker
 * answers; the paint that replaces it, and the unmount, cancel that). It runs after every other
 * pass, so a `dispatch://` in a diagram's label is never wrapped as a link or collected as a
 * reference.
 * `onRendered` fires after each render lands; the newest callback is the one called, and a new
 * callback alone re-renders nothing. `paint` and `decorate` are dependencies: a caller passes a
 * module-level function or memoises one on what it reads. The options object itself is not one,
 * so a caller builds it inline on every render.
 *
 * A body with no tree of its own and longer than `markdownWorkerThreshold` is parsed off the
 * page's own thread (`markdown-engine.ts`), so it lands a frame or more after the commit that
 * rendered it. A stored text never does, however long it is: its tree is drawn in the commit
 * that mounted it where the engine's chunk has arrived, and until it has, the element is shown
 * nothing of the body and is not marked pending (`renderWithEngine`). Until a parse lands,
 * `isPending` is set and the element holds the body's own literal text - selectable, under
 * nothing - unless it already holds a paint of an earlier source, which it keeps instead, so a
 * streaming turn never flips back to its source between frames. Every paint, the pending one
 * included, recomputes the ask hosts, the reference anchors and the picture anchors in the same
 * callback, so no portal is left pointing into a page that has been replaced; a kept paint
 * replaces nothing and keeps the portals it has. `onRendered` fires on the paint that formats
 * the body, never on the pending one.
 *
 * The wait for an answer belongs to this element, not to the render of one frame. A turn
 * streaming into the live view renders up to ten frames a second (`AgentThread.tsx`), and every
 * frame cancels the frame before it, so an element that took only the answer to the frame it is
 * on would be shown nothing at all for as long as the stream ran: each parse ends after the next
 * frame has replaced it. The frame the worker is holding is painted here when it lands instead
 * (`markdown-engine.ts`, `keepAPostedParse`), and the element is left marked pending, since the
 * newest frame is still owed. So a reader watches a long turn grow, one parse behind the stream.
 * What is dropped is an answer to an element that has gone - the ref the cancel leaves empty -
 * and one a newer frame has already painted over.
 *
 * A body that formats after its commit must not move the reader, and nothing else measures a
 * second time: `ViewportAnchor` measures once per commit, and `use-follow-latest.ts` and the
 * Inbox's thread (`ThreadBody.tsx`'s `ThreadTurns`) each place the reader once. So a paint that
 * replaces a pending element, and one built in slices, keeps the reader's place itself, for as
 * long as it is landing - the page's own keeper and no copy of it
 * (`features/doc/readers-place.ts`'s `keepTheReadersPlace`), so a body formatting in the Inbox's
 * reading column holds the reader by scrolling that column rather than the page it does not move.
 * It answers every batch where the batch is seen and holds to wherever the reader has scrolled to
 * meanwhile.
 *
 * A paint that replaces a pending element, and every paint that began after the commit that drew
 * its body, tells those two about itself (`onMarkdownLatePaint`) - among them the worker's answer,
 * and the paint of a body that carries its tree once the engine's chunk arrives, which waited for
 * it empty rather than pending: a placement made in the commit that drew either was made against
 * a body still short. Each places the reader again where it had placed them, at the newest turn
 * or at a thread's first unread message, if they still stand there: `use-follow-latest.ts` for an
 * empty body as for a pending one, which is what its own rule asks of a body that formats after
 * its placement. Jump to latest also places again a reader who stands at the top of the box,
 * whom `use-follow-latest.ts` reads as following the newest turn. A paint that began inside that
 * commit - the engine loaded, the parse already cached - and replaces no pending element is not
 * late and tells nobody, even where its slices finish tasks later.
 *
 * A body of more nodes than one task puts into the page (`paintsAcrossTasks`), where the surface
 * gave a `paintInSlices`, is built a piece at a time and put into the page a batch at a time:
 * each task does at most `SLICE_MS` of off-page work, and ends at once on a piece that reached
 * the page (`SliceYield`), so neither the building of the 16,000 elements of an 8,000-item list
 * nor the engine's styling and layout of them ever falls into one task. The reader sees the body
 * fill over those tasks - where their own text was for a body the worker parsed, and from
 * nothing for a stored one, which is drawn from its tree and was never shown as text. The
 * element is marked pending until the last piece - a body served from the engine's answer cache
 * on a fresh mount is sliced without ever having waited for the worker, as every stored body is,
 * and is marked all the same, since between the tasks it holds part of a body and nothing says
 * so otherwise - and the ask hosts, the anchors, the pictures, the diagrams and `onRendered`
 * all wait for it, so no portal is mounted into a body still being built. A frame arriving mid
 * paint stops nothing and writes nothing: the paint goes on to put its whole body in, which is
 * the newest the reader can be shown until that frame's own answer lands, and the element is
 * left to it rather than taking that frame's own text, which would stand in front of the
 * batches still arriving. What does stop a paint is the paint that
 * replaces it, and the unmount; a paint stopped part-built puts back the body the element held
 * before it, so the reader is never left with the prefix of one (`MarkdownBody`'s
 * `paintBlockInSlices`). Only the paint that first puts a given source here is built that way:
 * a repaint of the source the element already shows - a new decision card, a new `decorate`
 * pass - lands in the commit that asked for it, so everything mounted into the paint the reader
 * is reading moves to the new one with it. A source that differs from the one painted is sliced
 * however much the element already holds, so an edit of a long comment, and a streamed turn that
 * grew past a batch after a short paint, never land in one task.
 */
export function useRenderedMarkdown(
  root: RefObject<HTMLElement | null>,
  markdown: string,
  tree: DisplayTree | undefined,
  paint: PaintMarkdown,
  {
    pictures = "block",
    decorate,
    earlyNames = "every",
    onRendered,
    paintInSlices,
    rawHtml = "refuse",
    references,
    softBreaks = "space",
  }: RenderedMarkdownOptions
): RenderedMarkdown {
  const onRenderedRef = useRef(onRendered);
  onRenderedRef.current = onRendered;
  const Card = useContext(TextAskCard);
  const host = useReferenceHost();
  const held = useContext(HeldReferenceNames);
  const namesHeld = held !== undefined;
  /** The source whose paint has landed, with the links it draws mounted (`finish`): the reads made
   *  for those links before they were drawn are done with once they are, since each link makes
   *  its own under the same keys. */
  const [landed, setLanded] = useState<string>();
  const earlyReads = useMemo(() => {
    if (earlyNames === "none" || landed === markdown) {
      return NO_EARLY_READS;
    }
    const reads: ReactNode[] = [];
    const found = earlyNameReads(markdown, tree, references, earlyNames, rawHtml);
    for (const [reference, { labelled, route }] of found) {
      // Under a host that names every reference, a link reads its href alone (`useLinkReads`),
      // and only a pinned block of a spec's href reads anything (`needsSpecSlug`).
      if (!namesHeld || needsSpecSlug(route)) {
        reads.push(
          <EarlyNameRead
            held={namesHeld}
            key={`name:${reference}`}
            labelled={labelled}
            route={route}
          />
        );
      }
    }
    return reads.length === 0 ? NO_EARLY_READS : reads;
  }, [earlyNames, landed, markdown, namesHeld, rawHtml, references, tree]);
  // Whether this render mounts any early read, read by `finish`: a body that mounts none has none to
  // take down, and a state update there would draw it once more for nothing.
  const earlyReadsMounted = useRef(false);
  earlyReadsMounted.current = earlyReads.length > 0;
  const [referenceAnchors, setReferenceAnchors] = useState<readonly ReferenceAnchor[]>(NO_ANCHORS);
  const [pictureAnchors, setPictureAnchors] = useState<readonly PictureAnchor[]>(NO_PICTURES);
  const [askHosts, setAskHosts] = useState<readonly AskBlockHost[]>(NO_ASK_HOSTS);
  const [isFallback, setIsFallback] = useState(false);
  const [isPending, setIsPending] = useState(false);
  /** The source the element holds painted, which a pending source keeps rather than replacing
   *  with its text, and which says whether a paint is this source's first here. `undefined`
   *  where the element holds no paint: nothing yet, a body's literal text, or a paint of this
   *  source still landing, which `painting` is what says. */
  const painted = useRef<string | undefined>(undefined);
  /** Whether the reader has been shown a pending element, so the paint that formats it replaces
   *  something they are already reading. */
  const wasPending = useRef(false);

  /** How many renders this element has begun, and the newest of them a paint has landed from. An
   *  answer outlives the render that asked for it, so a streaming turn is shown the frame the
   *  worker was holding; what it must never do is paint over a newer frame's paint. */
  const renders = useRef(0);
  const paintedRender = useRef(0);
  /** Stops the paint filling the element across tasks, and the diagrams the paint before it
   *  asked for. Both outlive the render that started them - a paint goes on while the next frame
   *  is pending, and a diagram draws into the paint the reader is reading - so each is stopped
   *  by the paint that replaces it and by the unmount, never by a frame. `painting` is set only
   *  while that paint is filling the element: it is cleared where the paint lands, so a source
   *  still being painted here is as much a paint as a source painted whole. */
  const painting = useRef<(() => void) | undefined>(undefined);
  const drawing = useRef<(() => void) | undefined>(undefined);

  useLayoutEffect(
    () => () => {
      painting.current?.();
      drawing.current?.();
    },
    []
  );

  useLayoutEffect(() => {
    const element = root.current;
    if (element === null) {
      throw new Error("The Markdown element is unavailable.");
    }
    setIsFallback(false);
    renders.current += 1;
    const render = renders.current;
    /** Whether a frame newer than this render's source is still owed, which is what leaves the
     *  element marked pending through a paint of an older one. */
    const owed = (): boolean => render !== renders.current;
    /** Whether this effect is still inside its call to `renderWithEngine`: a paint whose callback
     *  runs then began in the commit that drew the body, and one that runs once the call has
     *  returned began after it - the worker's answer, or the engine's chunk a body waited for. */
    let inTheCommit = true;
    const cancelRender = renderWithEngine(
      markdown,
      tree,
      softBreaks,
      rawHtml,
      ({ engine, openMermaidFence, parsed, pending }) => {
        // Read as the paint begins and kept for its `finish`, so a paint begun in the commit is
        // never taken for a late one because its slices finish tasks after it.
        const late = !inTheCommit;
        // Nothing of an answer reaches an element that has gone, or one a newer frame has
        // already painted: those are the two ways a kept answer stops being worth having.
        if (root.current !== element || render < paintedRender.current) {
          return;
        }
        if (pending) {
          setIsPending(true);
          wasPending.current = true;
          if (painted.current !== undefined || painting.current !== undefined) {
            // The paint the reader is reading stays until the answer to this source lands, and
            // with it every portal mounted into it. A paint still filling the element across
            // tasks is one of those: nothing but the paint that replaces it, or the unmount,
            // stops it, so this source's text written here would stand in front of the batches
            // that paint goes on attaching.
            return;
          }
          element.replaceChildren(document.createTextNode(markdown));
          setAskHosts(NO_ASK_HOSTS);
          const { pictures: placeholders, references: anchors } = portalAnchors(
            element,
            decorate,
            references,
            host
          );
          setReferenceAnchors(anchors);
          setPictureAnchors(placeholders);
          return;
        }
        paintedRender.current = render;
        // The paint this element was being filled by, and the diagrams of the paint before it,
        // belong to what is about to be replaced.
        painting.current?.();
        painting.current = undefined;
        drawing.current?.();
        drawing.current = undefined;
        const replacesPending = wasPending.current;
        // A frame newer than this source may already be owed, and the element stays marked
        // pending until its answer lands, so that paint replaces a pending element too.
        wasPending.current = owed();
        // Whether this is the paint that first puts this source into the element, which is the
        // one that may be built across tasks. A repaint of the source the element already shows
        // - a new decision card, a new `decorate` pass - lands in this commit instead, so the
        // cards, the links and the pictures mounted into the paint the reader is reading move to
        // the new one with it rather than a few tasks later. It is the source that decides, not
        // merely whether anything is painted: an edit of a long comment, and a streamed turn
        // that grew past a batch after a short paint, are each a different source and each
        // 16,000 elements, which one `replaceChildren` of holds WebKit's thread for about a
        // second (`ATTACH_BATCH`).
        const first = painted.current !== markdown;
        /** The reader's place, kept for as long as this paint is landing. */
        let releaseTheirPlace: (() => void) | undefined;
        // Let go once the correction for the batch that has just landed has been made: the
        // keeper answers a mutation in the microtask that mutation queued, which is ahead of
        // this one, and a `disconnect()` in the same task would drop the last batch's own
        // correction on the floor (`features/doc/readers-place.ts`).
        const letTheirPlaceGo = (): void => {
          const release = releaseTheirPlace;
          if (release === undefined) {
            return;
          }
          releaseTheirPlace = undefined;
          queueMicrotask(release);
        };
        // Everything a surface reads from the element, once the whole body is in it.
        const finish = (): void => {
          letTheirPlaceGo();
          setIsPending(owed());
          let hosts = NO_ASK_HOSTS;
          if (engine !== undefined && parsed !== undefined && Card !== undefined) {
            hosts = collectAskHosts(element, parsed);
          }
          setAskHosts(hosts);
          const { pictures: placeholders, references: anchors } = portalAnchors(
            element,
            decorate,
            references,
            host
          );
          setReferenceAnchors(anchors);
          setPictureAnchors(placeholders);
          if (earlyReadsMounted.current) setLanded(markdown);
          if (engine !== undefined && parsed !== undefined) {
            drawing.current = drawMermaidDiagrams(
              element,
              parsed,
              markdown,
              (source) => engine.parse(source, softBreaks, rawHtml),
              openMermaidFence
            );
          }
          if (replacesPending || late) {
            for (const listener of [...latePaintListeners]) {
              listener(element);
            }
          }
          onRenderedRef.current?.();
        };
        if (engine === undefined || parsed === undefined) {
          painted.current = undefined;
          setIsFallback(true);
          element.replaceChildren(document.createTextNode(markdown));
          finish();
          return;
        }
        // A paint of an older frame can land after a refused one, and what the element holds
        // then is formatted, whatever the frame before it was.
        setIsFallback(false);
        // Whether this paint is built and attached across tasks, which the document it will put
        // into the page decides (`paintsAcrossTasks`), not the source the parse worker's own
        // rule reads.
        const inSlices =
          paintInSlices !== undefined && first && paintsAcrossTasks(parsed)
            ? paintInSlices
            : undefined;
        // Where the reader is, watched for the whole paint, slices and all, and only for the
        // paint that lands after its own commit and grows the element under them: one that
        // replaces a pending element, and one built in slices, which a body served from the
        // engine's cache on a fresh mount is without ever having been pending. A paint that is
        // neither - every body that reaches the page in one task - measures nothing, so a short
        // body never lays the page out in this effect.
        //
        // The keeper is the page's own (`features/doc/readers-place.ts`): it holds the reader
        // against whatever scrolls this body - the Inbox's reading column, or the page - it
        // answers each batch where the batch is seen rather than a frame later, and a scroll
        // it did not make is the reader's place now, which is what holds a paint to wherever
        // they scrolled to while it was still landing.
        if (replacesPending || inSlices !== undefined) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        if (inSlices === undefined) {
          paint(element, parsed, engine.serializer);
          painted.current = markdown;
          finish();
          return;
        }
        // The element holds part of a body between the tasks of a sliced paint, so it carries
        // the pending marker until the last of them whether or not the reader was ever shown
        // pending text: a body the engine already had the answer for is painted in slices on a
        // fresh mount without the worker having been waited for at all.
        setIsPending(true);
        // `paintAcrossTasks` runs its first slice in this task, so a body that fits in one -
        // a long paragraph, whose whole tree is fewer nodes than a batch - is done before the
        // cancel it returns is in hand: `running` is what keeps `painting.current` from being
        // left holding a paint that is already over.
        let running = true;
        const stop = paintAcrossTasks(inSlices(element, parsed, engine), {
          afterPageBatch() {
            // The batch that has just arrived is laid out here, while it is all of the page that
            // is dirty. Left to the engine, the layout of every batch would fall into whichever
            // task first reads the page's geometry, and in WebKit a list of 8,000 items laid out
            // in one go is ~700 ms of that task. Laid out a batch at a
            // time it is a few milliseconds each. The keeper reads that same layout from the
            // mutation this batch made, so the reader is put back for it without a second one.
            element.getBoundingClientRect();
          },
          done() {
            running = false;
            painting.current = undefined;
            painted.current = markdown;
            finish();
          },
        });
        if (running) {
          painting.current = () => {
            stop();
            // A paint thrown away part-built keeps nobody's place: the element is about to be
            // written over by the paint that replaced it, or has left the page.
            releaseTheirPlace?.();
            releaseTheirPlace = undefined;
          };
        }
      },
      // The frame the worker is holding is the newest parse a streaming turn can be shown
      // before it pauses, so this element is still given that answer after it has asked for a
      // newer frame (`markdown-engine.ts`).
      { keepAPostedParse: true }
    );
    inTheCommit = false;
    return cancelRender;
  }, [
    Card,
    decorate,
    host,
    markdown,
    paint,
    paintInSlices,
    rawHtml,
    references,
    root,
    softBreaks,
    tree,
  ]);

  // Every reference the element draws, each with the element that is it, goes to the page's one
  // copy handler while the element is on the page, which reads them with those of every other
  // element a selection crosses (`copy-references.ts`): so a copy keeps each reference's address
  // on every surface of the renderer, a body and a preview alike. An element that drew none has
  // nothing for a copy to write.
  useLayoutEffect(() => {
    const element = root.current;
    if (element === null || referenceAnchors.length === 0) {
      return;
    }
    return registerBodyReferences(element, referenceAnchors);
  }, [referenceAnchors, root]);

  return {
    isFallback,
    isPending,
    portals: [
      ...earlyReads,
      ...referenceAnchors.map(
        ({ address, anchor, host, key, marked, reads, route, text, wordsKept }) =>
          createPortal(
            <RefLink
              address={address}
              anchor={anchor}
              held={held}
              marked={marked}
              reads={reads}
              route={route}
              text={text}
              wordsKept={wordsKept}
            />,
            host,
            key
          )
      ),
      ...pictureAnchors.map(({ anchor, caption, key, route }) =>
        createPortal(
          <DispatchPicture caption={caption} route={route} variant={pictures} />,
          anchor,
          key
        )
      ),
      ...(Card === undefined
        ? []
        : askHosts.map((host) => <Card host={host} key={`ask-${host.key}`} />)),
    ],
  };
}
