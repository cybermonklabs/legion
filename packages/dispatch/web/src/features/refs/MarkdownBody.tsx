import type { DispatchReadingSurface } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { type ReactNode, useCallback, useContext, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { DisplayTree } from "../../api/types";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { INBOX_OPEN_PAINTED_HOLDERS } from "../../lib/inbox-open-end";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { ItemChip } from "./ItemChip";
import { type MarkdownEngine, markdownClassName, type SoftBreaks } from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import type { ReferenceAnchor } from "./RefLink";
import {
  leadsWithWholeHolder,
  nodeCount,
  opensForAttach,
  type PaintOutlets,
  type SliceYield,
} from "./reconcile-markdown";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useHoldReadsTogether, useReadsTogether } from "./reference-reads-together";
import { RecordIssue } from "./role-holders";
import { buildDispatchReference, buildReferencePath } from "./routes";
import { drawTaskCheckboxes } from "./task-checkboxes";
import { drawnTree, type TaskCommentScope } from "./task-comments";
import type { TextSource } from "./text-references";
import { TIME_LINK_ATTRIBUTE, timeLinkIssue } from "./time-link";
import { UnfurlRead } from "./Unfurl";
import {
  ATTACH_BATCH,
  type PaintMarkdown,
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

/** Draw task checkboxes and unwrap tight list paragraphs, on either paint path; the snippet
 *  pass's test draws its lists through it too (`github-snippets.test.ts`). */
export function finishBlock(element: HTMLElement): void {
  drawTaskCheckboxes(element);
  for (const item of element.querySelectorAll("li[data-spread='false']")) {
    const paragraph = item.firstElementChild;
    if (item.childElementCount === 1 && paragraph?.tagName === "P") {
      paragraph.replaceWith(...paragraph.childNodes);
    }
  }
}

// Chromium reports text paint for a layout container, not every ancestor of the text.
// Use the first rendered Markdown block as well as the root (plain-text fallback).
export function markFirstTextBlock(root: HTMLElement, marker: string | null): void {
  if (marker !== null) {
    root.querySelector("p, li, pre, h1, h2, h3, h4, h5, h6")?.setAttribute("elementtiming", marker);
  }
}

/** Tags `built`, a piece of a paint not yet on the page, and every text holder in it with the
 *  body's identifier (`INBOX_OPEN_PAINTED_HOLDERS`), so each holder's first paint is timed. */
export function tagHolders(built: Node, identifier: string | undefined): void {
  if (identifier === undefined || !(built instanceof Element)) return;
  if (built.matches(INBOX_OPEN_PAINTED_HOLDERS)) built.setAttribute("elementtiming", identifier);
  for (const holder of built.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)) {
    holder.setAttribute("elementtiming", identifier);
  }
}

/** Control: the first tagged holder of `root` whose own text can be cut goes into the page with
 *  the first half of its words, and the rest lands in the same microtask checkpoint, after the
 *  completion record's observer read the half (observers run in the order they were made, and
 *  the record's is made by the page's first script) and before any paint of the holder, so before
 *  its open can end. */
function holdBackHalf(root: Element): void {
  for (const holder of root.querySelectorAll("[elementtiming]")) {
    const words = [...holder.childNodes].find(
      (node): node is Text => node instanceof Text && node.length > 1
    );
    if (words === undefined) continue;
    const rest = words.splitText(Math.floor(words.length / 2));
    rest.remove();
    const land = (): void => {
      holder.appendChild(rest);
    };
    if (holder.isConnected) {
      queueMicrotask(land);
      return;
    }
    const connected = new MutationObserver(() => {
      if (!holder.isConnected) return;
      connected.disconnect();
      land();
    });
    connected.observe(document, { childList: true, subtree: true });
    return;
  }
}

/** The body whole. A task form's comment draws as nothing: the tree serialized is the one
 *  `drawnTree` answers, which is `parsed` itself where nothing of it is hidden. */
const paintBlock: PaintMarkdown = (
  element,
  parsed,
  { serializer },
  taskComments,
  beforeAttach,
  identifier
) => {
  const fragment = serializer.serializeFragment(drawnTree(parsed, taskComments).content);
  beforeAttach?.(fragment);
  element.replaceChildren(fragment);
  finishBlock(element);
  for (const block of element.children) tagHolders(block, identifier);
  holdBackHalf(element);
};

/**
 * One node into `parent`, yielding where the work can be cut: a node holding several block
 * children - a list, a quote, the document itself - is opened with its own `toDOM`, as the
 * serializer would, and its children go in one at a time; everything else goes in whole. A
 * textblock and its marks do, since splitting inline content would split a mark across
 * elements, and so does a node holding one child or none, which has no second child to cut
 * between - a quote around an 8,000-item list is one such node, and serialises in the one piece
 * its own child is. Each piece is tagged with `identifier` as it is built (`tagHolders`).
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
  engine: MarkdownEngine,
  identifier: string | undefined
): Generator<undefined> {
  const { renderSpec, serializer } = engine;
  const toDOM = serializer.nodes[node.type.name];
  if (node.isTextblock || node.childCount <= 1 || toDOM === undefined) {
    const piece = serializer.serializeNode(node);
    tagHolders(piece, identifier);
    parent.appendChild(piece);
    yield;
    return;
  }
  const { contentDOM, dom } = renderSpec(document, toDOM(node), null, node.attrs);
  tagHolders(dom, identifier);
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
    yield* appendNode(contentDOM, node.child(child), engine, identifier);
  }
}

/** Builds the same body as `paintBlock` off-page, yielding between serialized pieces, from the
 *  same tree it serializes (`drawnTree`), so a piece serialized apart from its item draws the
 *  task form's paragraph as the whole body does. */
function* buildBlockInSlices(
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  identifier: string | undefined
): Generator<undefined, HTMLElement> {
  const element = document.createElement("div");
  const drawn = drawnTree(parsed, taskComments);
  for (let block = 0; block < drawn.childCount; block += 1) {
    yield* appendNode(element, drawn.child(block), engine, identifier);
  }
  finishBlock(element);
  holdBackHalf(element);
  return element;
}

/** Attach a small subtree whole, and a text holder or a portal's outlet whole however large, in a
 *  task of its own with the shells it leads (`leadsWithWholeHolder`): React mounted an outlet's
 *  children and removes them from it itself. Attach a larger block container's shell first, then
 *  its children (`opens`). */
function* attachNode(
  parent: Node,
  node: Node,
  batch: { left: number },
  opens: (node: Node) => boolean,
  intoEmptyShell = false
): Generator<SliceYield> {
  if (
    !intoEmptyShell &&
    batch.left < ATTACH_BATCH &&
    leadsWithWholeHolder(node, ATTACH_BATCH, opens)
  ) {
    batch.left = ATTACH_BATCH;
    yield "page";
  }
  const size = nodeCount(node, ATTACH_BATCH + 1);
  if (size <= ATTACH_BATCH || !opens(node)) {
    parent.appendChild(node);
    batch.left -= size;
    if (batch.left <= 0) {
      batch.left = ATTACH_BATCH;
      yield "page";
    }
    return;
  }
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
  let first = true;
  while (waiting.firstChild !== null) {
    yield* attachNode(node, waiting.firstChild, batch, opens, first);
    first = false;
  }
}

/** Replace the body in batches, after `prepare` has readied the built body's portals off the
 *  page and answered the outlets they mount into. If a newer paint interrupts the attach, restore
 *  the whole body that was there before it, not the partially attached replacement. */
function* replaceBlockInSlices(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  identifier: string | undefined,
  prepare: (built: HTMLElement) => PaintOutlets
): Generator<SliceYield> {
  const built = yield* buildBlockInSlices(parsed, engine, taskComments, identifier);
  const outlets = prepare(built);
  yield;
  const held = document.createDocumentFragment();
  while (element.firstChild !== null) {
    held.appendChild(element.firstChild);
  }
  /** Whether the attach fills `node` a block at a time; a portal's outlet goes in whole. */
  const opens = (node: Node): boolean =>
    node instanceof HTMLElement && !outlets.has(node) && opensForAttach(node);
  let landed = false;
  try {
    const batch = { left: ATTACH_BATCH };
    while (built.firstChild !== null) {
      yield* attachNode(element, built.firstChild, batch, opens);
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
 *  hands its props to (`PaintedBody`). The editor variant uses the editor's boxes and the host's
 *  paint, with no card below the text. The host loads the editor stylesheet before drawing. */
type MarkdownBodyProps = {
  /** Draw the first link to each issue as its chip in a host that permits links, and mark each
   *  line of a list that a chip begins (`markChipLine`). */
  chips?: boolean;
  /** Issues the server already identified in this text, such as a short answer's item frames. */
  knownIssueKeys?: readonly string[];
  elementTiming?: string | undefined;
  /** The text this body holds: parsed and drawn where it has no `tree`, and written into the
   *  element as its literal characters where formatting fails (`useRenderedMarkdown`).
   *  So it is this element's own text and no more of its field than that: a caller drawing one
   *  block of a longer text passes that block's text here, or the fallback writes the whole
   *  field once for every block of it. */
  markdown: string;
  /** Whether the body names its own overflowing code blocks, tables and Mermaid previews
   *  (`useNamedScrollers`), as it does by default. False where the box around it already watches
   *  the same scrollers, as a row's words do (`RowText.tsx`'s `useOutOfTabOrder`): a second
   *  watcher there would only churn. */
  namesScrollers?: boolean;
  onRendered?: () => void;
  /** Retains painted block nodes on repaint for the agent live view. Other bodies replace them. */
  preservePaintedNodes?: boolean;
  /** The text whose references this body links, where that is not the text it draws: the whole
   *  field a caller is drawing one block of. The references belong to the field - a link's
   *  target and the backticks that end a key are in its markdown, and a block of it holds
   *  neither - while what this element draws is the block alone, so the two are different texts
   *  and each is read for its own thing. Defaults to `markdown`, which is every caller drawing
   *  a whole field. */
  referenceText?: string;
  /** False for a mutable stream frame: format it without linking or reading Dispatch targets. */
  resolveReferences?: boolean;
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
  /** Which `<!-- -->` nodes of `tree` are the task form's comment, which the body draws as
   *  nothing (`TaskCommentScope`): `WHOLE_TEXT` for a complete stored text and the producer's
   *  cut scope for a tree or text cut out of one. */
  taskComments: TaskCommentScope;
  /** The reading Go made of this stored text, which the body draws rather than parsing the
   *  markdown again. Absent for the three texts Dispatch does not store - a live agent turn, a
   *  GitHub body in a link preview, and a write the server has not stored yet - and for a stored
   *  text whose answer came from a pod of the build before this one during a rolling deploy,
   *  which is why `reference-target.ts` and `markdown-engine.ts` still reach the browser parser
   *  for a stored text: that fallback is the two-builds case, not a defect. */
  tree?: DisplayTree;
  /** Whether the text this body's references are read from (`referenceText`) is a whole stored
   *  text read from its start (`TextExtent.wholeText`) - a record's own body or field, a draft, a
   *  live turn - read past the one byte order mark it may start with, as the server reads it and
   *  as the parse that draws it drops it. Left out for a piece of a text - an excerpt, a quoted
   *  block, a heading cut from a decision - in which a leading U+FEFF is its first character. */
  wholeText?: boolean;
} & (
  | {
      variant: "editor";
      editor: {
        className: string;
        paint: PaintMarkdown;
        wrap: (body: ReactNode) => ReactNode;
      };
    }
  | { variant?: "block" | "inline"; editor?: never }
);

/**
 * Renders Markdown text through Proof's own parser and schema, so every question, answer,
 * comment, reply, and message formats identically to the document editor. `block` (the
 * default) renders the full parsed document, including lists and headings, inside a `<div>`;
 * there a task item (`- [x] done`) draws a disabled checkbox, ticked as its source is.
 * `inline` uses `paintInlineMarkdown` to keep inline marks in every textblock inside a `<span>`.
 * It joins blocks and hard breaks with spaces, without wrapping paragraphs or lists.
 * This keeps multi-paragraph bodies on one line in option labels and metadata.
 * Both variants inherit the surrounding text's size and color (`.dispatch-markdown` in styles.css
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
 * them), a body of at most `markdownWorkerThreshold` characters parses synchronously in the
 * layout phase of the commit that mounts it (`useRenderedMarkdown`). A longer body is parsed off
 * the page's own thread, so it holds its own text, marked `data-markdown-pending`, until the
 * worker answers (`markdown-engine.ts`). A stored text starts painting its `tree` without a parse.
 * The block variant builds and attaches large bodies in slices so the 16,000 elements of an
 * 8,000-item list never reach the page in one task. Repaints replace the previous body unless
 * `preservePaintedNodes` is set. Raw HTML in a body is read as the text it shows (`rawHtml: "text"`):
 * an HTML comment - the `<!-- legion: … -->`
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
 * `referenceText`; a caller whose text is a whole stored text says so (`wholeText`).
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
  editor,
  knownIssueKeys,
  elementTiming,
  markdown,
  namesScrollers = true,
  onRendered,
  preservePaintedNodes = false,
  referenceText = markdown,
  resolveReferences = true,
  softBreaks = "space",
  source,
  taskComments,
  tree,
  variant = "block",
  wholeText = false,
}: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  const scopedTiming = useInboxOpenElementTiming();
  // One ref per tag, since a `<div>` and a `<span>` type their refs differently.
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  const asEditor = variant === "editor";
  // An inline body's words are timed by the part around it, which builds its own text box.
  const inboxOpenTiming = inline ? undefined : scopedTiming;
  const reading = useTextReferences(
    resolveReferences ? referenceText : "",
    resolveReferences ? source : undefined,
    { wholeText },
    knownIssueKeys
  );
  const held = useContext(ReferenceReadsHeld);
  const startedHeld = useRef(held).current;
  const { keys, prefixes, questions } = reading.written.needs;
  // Answers to these reads can change which anchors a previously held body draws.
  const retainBlocks =
    preservePaintedNodes || (startedHeld && (keys.length > 0 || prefixes.length > 0 || questions));
  const markFirstBlock = useCallback(
    (element: HTMLElement) => {
      if (elementTiming !== undefined) markFirstTextBlock(element, elementTiming);
    },
    [elementTiming]
  );
  // The editor's own DOM is built in one piece, so its stand-in is too.
  const sliceOptions =
    inline || asEditor
      ? {}
      : retainBlocks
        ? { buildInSlices: buildBlockInSlices, preservePaintedNodes: true as const }
        : { buildInSlices: buildBlockInSlices, paintInSlices: replaceBlockInSlices };
  const references = resolveReferences ? reading : undefined;
  // A link's title is read by the `RefLink` its portal mounts, so on a page that gathers its
  // reads the page's reads wait until this body has drawn the links of its current references -
  // however long its engine, its worker or its slices take - and the titles those links read
  // join the page's last request, which this held back (`useHoldReadsTogether`). Only such a page
  // tracks what each paint drew; elsewhere the hold does nothing and a paint sets no state for it.
  const gathered = useReadsTogether() !== undefined;
  const drawChips = chips && hostLinksReferences(host);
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
  const { drawnReferences, isFallback, isPending, portals } = useRenderedMarkdown(
    inline ? inlineRoot : blockRoot,
    markdown,
    tree,
    inline ? paintInlineMarkdown : (editor?.paint ?? paintBlock),
    {
      // A body outside an Inbox scope marks the first text block it builds with its root's
      // `elementTiming`; a body inside one tags every text holder with its identifier instead.
      decorate:
        inline || inboxOpenTiming !== undefined || elementTiming === undefined
          ? undefined
          : markFirstBlock,
      pictures: inline ? "inline" : "block",
      onRendered: onRendered === undefined ? undefined : () => onRendered(),
      inboxOpenTiming,
      inInboxScope: scopedTiming !== undefined,
      ...sliceOptions,
      rawHtml: "text",
      references,
      softBreaks,
      tracksDrawnReferences: gathered,
      taskComments,
      transformReferences: drawChips ? takeIssueLinks : undefined,
      // wholeText describes referenceText, while the literal paint draws markdown.
      wholeText: wholeText && referenceText === markdown,
    }
  );
  useHoldReadsTogether(drawnReferences !== references);
  const chipPortals = drawChips
    ? chipAnchors.map(({ anchor, hover, issue, key }) =>
        createPortal(<ItemChip hover={hover} issue={issue} />, anchor, key)
      )
    : null;
  // Name every overflowing code block, table and Mermaid preview drawn in a block body, without
  // writing any tabindex; yields to an enclosing `useOutOfTabOrder` where one manages the subtree.
  useNamedScrollers(blockRoot, { enabled: namesScrollers && !inline });
  // Each reference drawn in the body reads its role by the issue the record is on, and by no
  // issue for a text that is no record's (`RecordIssue`).
  const links = <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>;

  if (inline) {
    return (
      <span
        className={markdownClassName}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        {...{ elementtiming: elementTiming }}
        ref={inlineRoot}
      >
        {links}
        {chipPortals}
      </span>
    );
  }
  const block = (
    <div
      className={editor?.className ?? `${markdownClassName} max-w-none`}
      data-markdown-fallback={isFallback || undefined}
      data-markdown-pending={isPending || undefined}
      {...{
        [INBOX_OPEN_BODY_ATTRIBUTE]: inboxOpenTiming === undefined ? undefined : "",
        elementtiming: elementTiming,
      }}
      ref={blockRoot}
    >
      {links}
      {chipPortals}
    </div>
  );
  if (editor !== undefined) {
    return editor.wrap(block);
  }
  return (
    <>
      {block}
      {/* A card is a link, so a body inside a link or a button draws none: there is nothing for
          the card to be. One line of a card has no room for one either, which is why the
          `inline` variant above ends there. The cards are read from the readings this body was
          linked by, so the text is read once however many readers of it the page holds - and
          those readings are of `referenceText`, so a caller drawing one block of a longer field
          draws no cards: the references are the field's, and the body that holds it whole is
          where its cards belong. */}
      {references !== undefined && hostLinksReferences(host) && referenceText === markdown ? (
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
