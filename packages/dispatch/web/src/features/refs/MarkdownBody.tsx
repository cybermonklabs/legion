import type { DispatchReadingSurface } from "@legion/contracts";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { type ReactNode, useCallback, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { DisplayTree } from "../../api/types";
import { ItemChip } from "./ItemChip";
import { type MarkdownEngine, markdownClassName, type SoftBreaks } from "./markdown-engine";
import type { ReferenceAnchor } from "./RefLink";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "./reference-host";
import { RecordIssue } from "./role-holders";
import { buildDispatchReference, buildReferencePath } from "./routes";
import { drawTaskCheckboxes } from "./task-checkboxes";
import type { TextSource } from "./text-references";
import { TIME_LINK_ATTRIBUTE, timeLinkIssue } from "./time-link";
import { UnfurlRead } from "./Unfurl";
import {
  ATTACH_BATCH,
  type PaintMarkdown,
  type SliceYield,
  type TransformReferenceAnchors,
  useRenderedMarkdown,
} from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

/** An issue's chip in a body drawn with chips: the anchor it is drawn into, the issue, and what
 *  it shows on hover where that is not the issue's title - the time of the time link it is the
 *  words of (`takeIssueLinks`). */
interface IssueChip {
  readonly anchor: HTMLElement;
  readonly hover: string | undefined;
  readonly issue: string;
  readonly key: string;
}

/** The chips of a body that draws none: one shared value, so such a body keeps one state. */
const NO_CHIPS: readonly IssueChip[] = [];

/** The first textblock's own inline content (marks intact), plus the flattened plain text of
 * every textblock after it, joined with a single space - see `flattenInline`. */
interface InlineContent {
  head: ProseMirrorNode;
  extra: string;
}

/** A textblock's own text, skipping any code span or code block content — used only for the
 * "extra" (non-first) textblocks `flattenInline` yields, which flatten to plain text and so
 * would otherwise re-expose a code span's `dispatch://` ref as linkifiable bare text once its
 * `code` mark is gone. The first textblock keeps its marks (serialized, not flattened), so its
 * own code spans stay real `<code>` elements and need no such filtering. */
function plainTextExcludingCode(node: ProseMirrorNode): string {
  const parts: string[] = [];
  node.descendants((child) => {
    if (child.type.name === "code_block") {
      return false;
    }
    if (child.isText) {
      const hasCode = child.marks.some((mark) => mark.type.name === "inlineCode");
      if (!hasCode) {
        parts.push(child.text ?? "");
      }
    }
    return true;
  });
  return parts.join("");
}

/** A parsed document collapsed onto one line: the first textblock's inline content verbatim
 * (marks intact) and every later textblock's plain text after it, space-joined, so a list or a
 * multi-paragraph body renders as one run of inline content instead of nesting a `<ul>` or a
 * second `<p>` inside a span. `undefined` for a document with no text at all. */
function flattenInline(root: ProseMirrorNode): InlineContent | undefined {
  let head: ProseMirrorNode | undefined;
  const extra: string[] = [];
  root.descendants((node) => {
    if (!node.isTextblock) {
      return true;
    }
    if (head === undefined) {
      head = node;
    } else {
      const text = plainTextExcludingCode(node).trim();
      if (text !== "") {
        extra.push(text);
      }
    }
    return false;
  });
  return head === undefined ? undefined : { extra: extra.join(" "), head };
}

const paintInline: PaintMarkdown = (element, parsed, serializer) => {
  const flattened = flattenInline(parsed);
  element.replaceChildren();
  if (flattened !== undefined) {
    element.appendChild(serializer.serializeFragment(flattened.head.content));
    if (flattened.extra !== "") {
      element.appendChild(document.createTextNode(` ${flattened.extra}`));
    }
  }
};

/**
 * The two passes over a whole painted body, after its nodes are in it and before anything reads
 * it: a task item's checkbox drawn, and a tight list item's paragraph unwrapped so the item
 * reads as one line rather than a paragraph of its own. One function, so the sliced painter and
 * the whole-body one cannot drift apart - a pass added to either reaches both.
 */
function finishBlock(element: HTMLElement): void {
  drawTaskCheckboxes(element);
  for (const item of element.querySelectorAll("li[data-spread='false']")) {
    const paragraph = item.firstElementChild;
    if (item.childElementCount === 1 && paragraph?.tagName === "P") {
      paragraph.replaceWith(...paragraph.childNodes);
    }
  }
}

const paintBlock: PaintMarkdown = (element, parsed, serializer) => {
  element.replaceChildren(serializer.serializeFragment(parsed.content));
  finishBlock(element);
};

/**
 * One node into `parent`, yielding where the work can be cut: a node holding several block
 * children - a list, a quote, the document itself - is opened with its own `toDOM`, as the
 * serializer would, and its children go in one at a time; everything else goes in whole. A
 * textblock and its marks do, since splitting inline content would split a mark across
 * elements, and so does a node holding one child or none, which has no second child to cut
 * between - a quote around an 8,000-item list is one such node, and serialises in the one piece
 * its own child is.
 *
 * An opened node is opened exactly as `DOMSerializer.serializeNode` opens it: its attributes go
 * to `renderSpec` as the guard wants them, and its own marks wrap what comes back, outermost
 * last, with the children still going into the node's own content hole. Both the serializer and
 * that `renderSpec` come off the engine, so this module names none of prosemirror-model's
 * classes and the first route parses none of them (`markdown-serializer.ts`).
 */
function* appendNode(
  parent: Node,
  node: ProseMirrorNode,
  engine: MarkdownEngine
): Generator<SliceYield> {
  const { renderSpec, serializer } = engine;
  const toDOM = serializer.nodes[node.type.name];
  if (node.isTextblock || node.childCount <= 1 || toDOM === undefined) {
    parent.appendChild(serializer.serializeNode(node));
    yield;
    return;
  }
  const { contentDOM, dom } = renderSpec(document, toDOM(node), null, node.attrs);
  let outermost: HTMLElement = dom;
  for (let at = node.marks.length - 1; at >= 0; at -= 1) {
    const mark = node.marks[at];
    const markToDOM = serializer.marks[mark.type.name];
    if (markToDOM === undefined) {
      continue;
    }
    const wrap = renderSpec(document, markToDOM(mark, node.isInline), null, mark.attrs);
    (wrap.contentDOM ?? wrap.dom).appendChild(outermost);
    outermost = wrap.dom;
  }
  parent.appendChild(outermost);
  if (contentDOM === undefined) {
    yield;
    return;
  }
  for (let child = 0; child < node.childCount; child += 1) {
    yield* appendNode(contentDOM, node.child(child), engine);
  }
}

/** How many nodes `node` holds, itself included, counted no further than `limit`: a subtree
 *  bigger than a batch answers `limit` or a little more, which is all a batch needs to know. */
function nodeCount(node: Node, limit: number): number {
  let count = 1;
  for (let child = node.firstChild; child !== null && count < limit; child = child.nextSibling) {
    count += nodeCount(child, limit - count);
  }
  return count;
}

/**
 * One built node into the page, batch by batch: a node no bigger than a batch goes in whole,
 * and a bigger one - the `<ul>` of an 8,000-item list - goes in as its own empty shell, its
 * children following it. The batch is shared across the whole attach, so a body of many blocks
 * fills as few tasks as a body of one, and a batch that is full ends its task (`"page"`).
 */
function* attachNode(parent: Node, node: Node, batch: { left: number }): Generator<SliceYield> {
  const size = nodeCount(node, ATTACH_BATCH + 1);
  if (size <= ATTACH_BATCH) {
    parent.appendChild(node);
    batch.left -= size;
    if (batch.left <= 0) {
      batch.left = ATTACH_BATCH;
      yield "page";
    }
    return;
  }
  // `appendChild` would carry the children in with it, so they wait off the page in a fragment
  // and follow one at a time; each one leaves the fragment as it is put in, which is what walks
  // the loop below.
  const waiting = document.createDocumentFragment();
  while (node.firstChild !== null) {
    waiting.appendChild(node.firstChild);
  }
  parent.appendChild(node);
  batch.left -= 1;
  if (batch.left <= 0) {
    batch.left = ATTACH_BATCH;
    yield "page";
  }
  while (waiting.firstChild !== null) {
    yield* attachNode(node, waiting.firstChild, batch);
  }
}

/**
 * `paintBlock`, a piece at a time (`PaintMarkdownInSlices`), for a body of more nodes than one
 * task puts into the page (`paintsAcrossTasks`): the 16,000 elements of an 8,000-item list are
 * built across several tasks rather than in one, and then put into the page a batch at a time
 * (`ATTACH_BATCH`), so no single task holds the reader's thread while the body lands.
 *
 * The build is off the page, exactly as `paintBlock` serializes a body off the page: a tree
 * built in the page would be styled and laid out again for every piece, and everything watching
 * the document - a `MutationObserver`, the DOM recorder a browser test runs under - would pay
 * for each of the 16,000 changes. What reaches the page is the finished tree, and the body's
 * finishing pass (`finishBlock`, the same one `paintBlock` runs) runs on it before it does, so
 * it costs one off-page walk rather than thousands of live mutations. Only the attach itself is
 * split, and by node count rather than by time: putting a node in is a pointer's work, and what
 * it costs is paid by the engine afterwards, where no clock of this module's can see it.
 */
function* paintBlockInSlices(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine
): Generator<SliceYield> {
  const built = document.createElement("div");
  for (let block = 0; block < parsed.childCount; block += 1) {
    yield* appendNode(built, parsed.child(block), engine);
  }
  finishBlock(built);
  yield;
  // The reader's own text goes as the first batch of the body arrives, so the element holds one
  // or the other at every moment the engine draws, and the batches fill it from there. What it
  // held waits off the page meanwhile and goes back if this paint is stopped before its last
  // batch, so a paint the next answer takes over from leaves the whole body the reader was
  // reading, never the prefix of one that was still arriving (sjawhar/legion#2519).
  const held = document.createDocumentFragment();
  while (element.firstChild !== null) {
    held.appendChild(element.firstChild);
  }
  let landed = false;
  try {
    const batch = { left: ATTACH_BATCH };
    while (built.firstChild !== null) {
      yield* attachNode(element, built.firstChild, batch);
    }
    landed = true;
  } finally {
    if (!landed) {
      element.replaceChildren(held);
    }
  }
}

/** Punctuation that ends the words before it: a full stop, a comma and their kin, a closing
 *  bracket or quote. */
const CLOSING_PUNCTUATION = /^[.,;:!?…)\]}"'”’]+/u;

/**
 * Keeps the punctuation the text writes right after a chip's link on the chip's line: the link and
 * that punctuation go into one span that does not break. A chip is a box of its own
 * (`ItemChip`), and a line may end after a box where it may not end after a word, so without this
 * the full stop after a chip at the end of a line went on alone to the next one. The punctuation
 * stands against the chip, one pixel nearer than its glyph does: a full stop's own side bearing
 * reads as nothing after a letter, and as a gap after the chip's rule. Answers what
 * stands for the chip in its line from now on: that span, or `anchor` itself where no
 * punctuation follows it.
 */
function holdPunctuation(anchor: HTMLElement): HTMLElement {
  const after = anchor.nextSibling;
  const closing = after instanceof Text ? CLOSING_PUNCTUATION.exec(after.data)?.[0] : undefined;
  if (!(after instanceof Text) || closing === undefined) {
    return anchor;
  }
  // What follows the punctuation stays where it was; `after` keeps the punctuation alone.
  after.splitText(closing.length);
  const line = document.createElement("span");
  line.className = "whitespace-nowrap";
  line.setAttribute("data-chip-line", "");
  anchor.before(line);
  const mark = document.createElement("span");
  mark.className = "-ml-px";
  mark.setAttribute("data-chip-mark", "");
  mark.append(after);
  line.append(anchor, mark);
  return line;
}

/** The first child of `parent` that is not white space: what a reader reads first in it. */
function firstContent(parent: Node): ChildNode | undefined {
  for (const child of parent.childNodes) {
    if (!(child instanceof Text) || child.data.trim() !== "") {
      return child;
    }
  }
  return undefined;
}

/**
 * Marks the line of a list that a chip begins: its `li` takes `data-chip-leads` where the first
 * thing in the line that is not white space is `chip`, which is what stands for the chip there -
 * its link, the time link it is the whole of, or the span that holds either with the punctuation
 * written after it (`holdPunctuation`). A loose list's line holds its words in paragraphs, so
 * there the chip begins the line's first paragraph. A line whose words come before its chip is
 * not marked, whatever follows them. The command bar's answer draws a marked line with no list
 * mark, since the chip marks the line as a bullet would (design v3, state 4).
 */
function markChipLine(chip: HTMLElement): void {
  const holder = chip.parentElement;
  const line = holder?.tagName === "P" ? holder.parentElement : holder;
  if (line?.tagName !== "LI") {
    return;
  }
  const first = firstContent(line);
  if ((first?.nodeName === "P" ? firstContent(first) : first) === chip) {
    line.setAttribute("data-chip-leads", "");
  }
}

/**
 * The time links of a body drawn with chips whose words are an issue's key (`timeLinkIssue`),
 * each made a link to that issue for its chip: the command bar's agent wrote when DEMO-17 last
 * moved as `[DEMO-17](dispatch-time:2026-10-10T09:00:00Z)`, and the words name the item, so the
 * item is drawn (`takeIssueLinks`), not lost to a time. The words become an empty `<a>` to the
 * issue inside the time, which its portal draws into, as the link pass empties a link whose words
 * are plain for its portal (`portalHost`). A time link whose key the link pass already made a link
 * holds no words of its own by now, and is that link's.
 */
function timeLinkAnchors(element: HTMLElement): ReferenceAnchor[] {
  const anchors: ReferenceAnchor[] = [];
  for (const link of element.querySelectorAll<HTMLElement>(`[${TIME_LINK_ATTRIBUTE}]`)) {
    const words = link.textContent?.trim() ?? "";
    const route = timeLinkIssue(words);
    if (route === undefined) {
      continue;
    }
    const reference = buildDispatchReference(route);
    const anchor = document.createElement("a");
    anchor.setAttribute("href", buildReferencePath(route));
    anchor.setAttribute("data-dispatch-ref", reference);
    link.replaceChildren(anchor);
    anchors.push({
      address: false,
      anchor,
      host: anchor,
      key: `${reference}:time:${anchors.length}`,
      marked: [],
      reads: "name",
      route,
      text: words,
      wordsKept: false,
    });
  }
  return anchors;
}

/** Orders two anchors as the body holds them. */
function inBodyOrder(first: ReferenceAnchor, second: ReferenceAnchor): number {
  return first.anchor.compareDocumentPosition(second.anchor) & Node.DOCUMENT_POSITION_FOLLOWING
    ? -1
    : 1;
}

/** What every body draws from: the text, the reading of it the server sent, and what the
 *  surface drawing it says about it. One shape for the public body and for the painted one it
 *  hands its props to (`PaintedBody`). */
interface MarkdownBodyProps {
  /** Draw the first link to each issue as its chip in a host that permits links, and mark each
   *  line of a list that a chip begins (`markChipLine`). */
  chips?: boolean;
  /** Issues the server already identified in this text, such as a short answer's item frames. */
  knownIssueKeys?: readonly string[];
  /** The text this body holds: parsed and drawn where it has no `tree`, and written into the
   *  element as its literal characters where neither the tree nor the markdown could be drawn -
   *  no engine, a tree the schema refuses, a parse the parser refuses (`useRenderedMarkdown`).
   *  So it is this element's own text and no more of its field than that: a caller drawing one
   *  block of a longer text passes that block's text here, or the fallback writes the whole
   *  field once for every block of it. */
  markdown: string;
  onRendered?: () => void;
  /** The text whose references this body links, where that is not the text it draws: the whole
   *  field a caller is drawing one block of. The references belong to the field - a link's
   *  target and the backticks that end a key are in its markdown, and a block of it holds
   *  neither - while what this element draws is the block alone, so the two are different texts
   *  and each is read for its own thing. Defaults to `markdown`, which is every caller drawing
   *  a whole field. */
  referenceText?: string;
  /** What a single newline inside a paragraph becomes: `"space"` for a document (hard-wrapped
   *  Markdown is one paragraph), `"line"` for text whose author meant its lines as lines, such
   *  as a model's streamed turn (`SoftBreaks`). Read only for a text with no `tree`: a stored
   *  text was read by the server under the document's own policy. */
  softBreaks?: SoftBreaks;
  /** The record this text is - the ask, comment, message or document version whose text it is
   *  (`TextSource`); none for text of no record, which links no `#id`. */
  source?: TextSource;
  /** The row of the reading list this body is drawn on (`DISPATCH_READING_SURFACES`). The body
   *  draws nothing from it: it names the surface a mount draws, which is how the list's unit
   *  test ties each mount to its row (`surface-lists.test.ts`). */
  surface?: DispatchReadingSurface;
  /** The reading Go made of this stored text, which the body draws rather than parsing the
   *  markdown again. Absent for the three texts Dispatch does not store - a live agent turn, a
   *  GitHub body in a link preview, and a write the server has not stored yet - and for a stored
   *  text whose answer came from a pod of the build before this one during a rolling deploy,
   *  which is why `reference-target.ts` and `markdown-engine.ts` still reach the browser parser
   *  for a stored text: that fallback is the two-builds case, not a defect. */
  tree?: DisplayTree;
  variant?: "block" | "inline";
}

/**
 * Renders Markdown text through Proof's own parser and schema, so every question, answer,
 * comment, reply, and message formats identically to the document editor. `block` (the
 * default) renders the full parsed document, including lists and headings, inside a `<div>`;
 * there a task item (`- [x] done`) draws a disabled checkbox, ticked as its source is.
 * `inline` renders only inline marks (bold, code, links) inside a `<span>` with no wrapping
 * `<p>` or block spacing, for single-line contexts like an option label or a resolution reason
 * inside a metadata line:
 * it takes the first textblock's inline content verbatim (marks intact) and appends every
 * later textblock's plain text after it, space-joined, so a list or a multi-paragraph body
 * collapses onto one line instead of nesting a `<ul>`/second `<p>` inside the span. Both
 * variants inherit the surrounding text's size and color (`.dispatch-markdown` in styles.css
 * overrides Tailwind Typography's fixed palette, heading scale, and font size) so a heading
 * inside, say, an ask question reads as bold text at the card's own size rather than a
 * page-size h1, and a resolution reason inline in a `text-xs` line stays that size.
 *
 * A picture whose address is a Dispatch artifact (`![shot.png](dispatch://…@v1)`, what a pasted
 * picture is written as, or the same without `@vN` for its latest version) shows through
 * `DispatchPicture`: at its own size scaled down to the column, opening at full size on a click,
 * in `block`; as a thumbnail beside its caption in `inline`. A picture on another website renders
 * as Proof renders it.
 *
 * Once the schema and Proof's headless engine are loaded (the first body on the page loads
 * them), a body of at most `markdownWorkerThreshold` characters renders synchronously in the
 * layout phase of the commit that mounts it (`useRenderedMarkdown`); only the very first render
 * on a page, or a schema that failed to load, takes the asynchronous path. A longer body is
 * parsed off the page's own thread, so it holds its own text, marked `data-markdown-pending`,
 * until the parse worker answers (`markdown-engine.ts`). A stored text waits for neither: its
 * `tree` is drawn in the commit that mounts it, however long it is. Either way, the `block`
 * variant fills the element a piece at a time (`paintBlockInSlices`) wherever the document holds
 * more nodes than one task puts into the page (`paintsAcrossTasks`), so the 16,000 elements of
 * an 8,000-item list never reach it in one task. A body is not a document, so raw HTML in one
 * is read as the text it shows (`rawHtml: "text"`): an HTML comment - the `<!-- legion: … -->`
 * footer an agent appends, say - draws as nothing, as GitHub draws it, and any other raw HTML
 * draws as its own literal characters, never as HTML, with the Markdown around it formatted as
 * ever. A preview that must clamp its rendered line is `MarkdownPreview`, which draws the same
 * trees with the same engine and the same policy.
 *
 * A bare issue key, and a `#` and the id of a question block of `source`'s document, read as
 * references too, and link where they name something (`useTextReferences`). A caller names the
 * record this text is in `source`, and the server says which document its `#id`s resolve
 * against; text that is no record's passes nothing and gets no `#id` links, which is right.
 * The text those references are read from is `markdown`, unless the caller names another in
 * `referenceText`.
 *
 * With `chips`, as the command bar draws an answer (design v3, state 4), each link to an issue
 * draws as the issue's chip (`ItemChip`): its key, a dot in its status's colour and its title. An
 * issue is its chip once, at the first link to it: a later link to the same issue keeps the words
 * it was written with, as a plain link, so the answer shows the issue's title once however often
 * its words name it. Every other reference keeps its `RefLink`. The punctuation written right
 * after a chip stays against it, on its line (`holdPunctuation`). A time link whose words are an
 * issue's key is a link to the issue too (`timeLinkAnchors`), and a chip inside a time link shows
 * the time on hover, in place of the issue's title. A line of a list whose first word is a chip -
 * the first word of its first paragraph, in a loose list - carries `data-chip-leads` on its `li`
 * (`markChipLine`), whatever is written after the chip, so the surface can draw the chip as the
 * line's mark: the command bar's answer draws such a line with no bullet, and a line of words
 * with its bullet.
 *
 * A body that is one reference and nothing else draws its card under itself (`Unfurl`); a body
 * of two or more references draws each inline and no card. One renderer draws the record and
 * everything that hangs off it, so no surface pairs a body with a card of its own. Whether a
 * reference in the body is a live link, and whether that card is drawn at all, is the host's
 * property (`ReferenceHostIs`): inside a
 * link or a button nothing is a link of its own, and an element that can hold no markup - or a
 * diff, whose point is the characters it swaps - holds this text as the characters it is.
 *
 * The body takes no class. Its size and its line come from the element around it
 * (`.dispatch-markdown`'s `font-size: inherit; line-height: inherit`, styles.css, a rule in no
 * layer that overrides any utility on the renderer's own element), so a caller sizes a wrapper,
 * as it does for `MarkdownPreview`.
 *
 * A copy of a selection that holds a reference the body drew puts each reference's address in the
 * plain text it writes, so a pasted copy still holds a reference that opens, and keeps each link
 * in its rich text (`copy-references.ts`). The renderer hands what each element drew to one copy
 * handler on the document (`useRenderedMarkdown`), which reads the whole selection, not one body:
 * a selection that starts outside every body, in a turn's head, or that runs from one body into
 * the next, keeps the address of each reference in each body it crosses.
 */
export function MarkdownBody(props: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  return hostDrawsMarkup(host) ? <PaintedBody {...props} /> : props.markdown;
}

/** The body as a host that draws markup draws it: painted, with its references linked where the
 *  host links them, and the card under a body that is one reference and nothing else. */
function PaintedBody({
  chips = false,
  knownIssueKeys,
  markdown,
  onRendered,
  referenceText = markdown,
  softBreaks = "space",
  source,
  tree,
  variant = "block",
}: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  // One ref per tag, since a `<div>` and a `<span>` type their refs differently.
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  const drawChips = chips && hostLinksReferences(host);
  const references = useTextReferences(referenceText, source, knownIssueKeys);
  // A body drawn with `chips` takes the links to issues from the link pass's anchors, and from the
  // time links whose words are an issue's key (`timeLinkAnchors`), and draws the first one of each
  // issue as its chip itself, the time on its hover where it sits in a time link; a later link to
  // an issue that already has its chip keeps the words it was written with, and every other anchor
  // goes back to the pass, which draws its `RefLink`.
  const [chipAnchors, setChipAnchors] = useState<readonly IssueChip[]>(NO_CHIPS);
  const takeIssueLinks = useCallback<TransformReferenceAnchors>((element, anchors) => {
    const timed = timeLinkAnchors(element);
    const links = timed.length === 0 ? anchors : [...anchors, ...timed].sort(inBodyOrder);
    const chipped = new Set<string>();
    const chips: IssueChip[] = [];
    const others: ReferenceAnchor[] = [];
    for (const reference of links) {
      if (reference.route.kind !== "issue") {
        others.push(reference);
      } else if (chipped.has(reference.route.key)) {
        // It gets no portal, so it shows the words it was written with: words formatted in part
        // are still in the link, and only the empty span the link pass opened for the portal goes;
        // any other words go back into what the link pass emptied - the link itself, or the
        // formatting all of them are under, which they keep.
        if (reference.wordsKept) {
          reference.host.remove();
        } else {
          reference.host.textContent = reference.text;
        }
      } else {
        chipped.add(reference.route.key);
        // The chip is drawn in the link in place of its words: words formatted in part, which the
        // link pass kept, or a formatting it emptied, would otherwise stand beside it.
        reference.anchor.replaceChildren();
        const time = reference.anchor.closest<HTMLElement>(`[${TIME_LINK_ATTRIBUTE}]`);
        chips.push({
          anchor: reference.anchor,
          hover: time?.getAttribute("title") ?? undefined,
          issue: reference.route.key,
          key: reference.key,
        });
        // A time link that is the chip and nothing else keeps what follows it on its line whole,
        // and a line of a list it begins is marked as the chip's.
        markChipLine(holdPunctuation(time?.textContent === "" ? time : reference.anchor));
      }
    }
    setChipAnchors(chips.length === 0 ? NO_CHIPS : chips);
    return chips.length === 0 ? anchors : others;
  }, []);
  const { isFallback, isPending, portals } = useRenderedMarkdown(
    inline ? inlineRoot : blockRoot,
    markdown,
    tree,
    inline ? paintInline : paintBlock,
    {
      pictures: variant,
      onRendered,
      paintInSlices: inline ? undefined : paintBlockInSlices,
      rawHtml: "text",
      references,
      softBreaks,
      transformReferences: drawChips ? takeIssueLinks : undefined,
    }
  );
  const chipPortals = drawChips
    ? chipAnchors.map(({ anchor, hover, issue, key }) =>
        createPortal(<ItemChip hover={hover} issue={issue} />, anchor, key)
      )
    : null;
  // Each reference drawn in the body reads its role by the issue the record is on, and by no
  // issue for a text that is no record's (`RecordIssue`).
  const links = <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>;

  if (inline) {
    return (
      <span
        className={markdownClassName}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        ref={inlineRoot}
      >
        {links}
        {chipPortals}
      </span>
    );
  }
  return (
    <>
      <div
        className={`${markdownClassName} max-w-none`}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        ref={blockRoot}
      >
        {links}
        {chipPortals}
      </div>
      {/* A card is a link, so a body inside a link or a button draws none: there is nothing for
          the card to be. One line of a card has no room for one either, which is why the
          `inline` variant above ends there. The cards are read from the readings this body was
          linked by, so the text is read once however many readers of it the page holds - and
          those readings are of `referenceText`, so a caller drawing one block of a longer field
          draws no cards: the references are the field's, and the body that holds it whole is
          where its cards belong. */}
      {hostLinksReferences(host) && referenceText === markdown ? (
        <UnfurlRead
          body={referenceText}
          reading={references.reading}
          surface="body-reference-cards"
          written={references.written}
        />
      ) : null}
    </>
  );
}
