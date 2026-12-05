import type { DispatchReadingSurface } from "@legion/contracts";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-dom";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { type ReactNode, useId, useRef } from "react";

import type { DisplayTree } from "../../api/types";
import {
  frameTableElement,
  serializerMarkingTables,
} from "../../components/markdown-table-dom-host";
import { type MarkdownEngine, markdownClassName, type SoftBreaks } from "./markdown-engine";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "./reference-host";
import { RecordIssue } from "./role-holders";
import { drawTaskCheckboxes } from "./task-checkboxes";
import type { TextSource } from "./text-references";
import { UnfurlRead } from "./Unfurl";
import {
  ATTACH_BATCH,
  type PaintMarkdown,
  type SliceYield,
  useRenderedMarkdown,
} from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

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
 * Each table the Markdown table node painted - the engine's `table > tbody > tr` - rebuilt into
 * the frame its controls are drawn into once the paint is complete (`frameTableElement`,
 * `useRenderedMarkdown`). Only a table that carries the mark of its node, which the paint wrote
 * on it (`serializerMarkingTables`), is framed: any other is reported and left as it was painted,
 * so no frame stands without a node to draw its controls from. A table a frame holds already is
 * left as it is, and so is anything that is no such table.
 */
function frameTables(element: HTMLElement): void {
  for (const table of element.querySelectorAll("table")) {
    if (
      table.querySelector(":scope > tbody > tr") === null ||
      table.closest(`[${TABLE_FRAME_MARKS.frame}]`) !== null
    ) {
      continue;
    }
    if (table.hasAttribute(TABLE_FRAME_MARKS.node)) {
      frameTableElement(table);
    } else {
      console.error("Framing a painted table, it is no table node of the document painted", table);
    }
  }
}

/**
 * The passes over a whole painted body, after its nodes are in it and before anything reads it:
 * a task item's checkbox drawn, a tight list item's paragraph unwrapped so the item reads as one
 * line rather than a paragraph of its own, and each table put in its frame (`frameTables`). One
 * function, so the sliced painter and the whole-body one cannot drift apart - a pass added to
 * either reaches both.
 */
function finishBlock(element: HTMLElement): void {
  drawTaskCheckboxes(element);
  for (const item of element.querySelectorAll("li[data-spread='false']")) {
    const paragraph = item.firstElementChild;
    if (item.childElementCount === 1 && paragraph?.tagName === "P") {
      paragraph.replaceWith(...paragraph.childNodes);
    }
  }
  frameTables(element);
}

const paintBlock: PaintMarkdown = (element, parsed, serializer) => {
  element.replaceChildren(
    serializerMarkingTables(serializer, parsed).serializeFragment(parsed.content)
  );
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
  const marking = { ...engine, serializer: serializerMarkingTables(engine.serializer, parsed) };
  for (let block = 0; block < parsed.childCount; block += 1) {
    yield* appendNode(built, parsed.child(block), marking);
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

/** What every body draws from: the text, the reading of it the server sent, and what the
 *  surface drawing it says about it. One shape for the public body and for the painted one it
 *  hands its props to (`PaintedBody`). */
interface MarkdownBodyProps {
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
  /** The key of this body's tables in the page's store of their views
   *  (`components/markdown-table-state.ts`): the n-th table of the body is `${tableKey}:${n}`,
   *  so its widths, its sort, its search and its filters stay while the body paints again. By
   *  default `${source.kind}:${source.id}`, the record this text is, and for a text of no record
   *  a key of this mounted body alone, whose views then live while it is mounted. A surface that
   *  paints a text of no record again - a handoff, an agent's turn - names its own; one that
   *  draws one field of a record as several bodies - a document's rows, a decision's blocks -
   *  adds the row or the block, so two bodies drawn at once never share a view. */
  tableKey?: string;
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
 *
 * In `block`, each Markdown table is drawn in its frame (`components/MarkdownTableFrame.tsx`):
 * the line above it with the count of its rows, the Columns menu and **Search and filter**, a
 * sort control and an edge to drag in each header, and the box that scrolls it sideways. The
 * paint puts each table in its frame (`finishBlock`, on the whole paint and the sliced one
 * alike, whatever route the parsed document came by), and the controls are drawn once the paint
 * is complete, under the view the store keeps for each table (`tableKey`), so a sort or a width
 * stays while the body paints again. A copy of a selection that covers a framed table writes the
 * rows that show, in the order they show (`components/markdown-table-copy.ts`). `inline` draws
 * a table's cells on one line, with no frame.
 */
export function MarkdownBody(props: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  return hostDrawsMarkup(host) ? <PaintedBody {...props} /> : props.markdown;
}

/** The key of a record's tables in the page's store of their views (`MarkdownBody`'s
 *  `tableKey`): `${source.kind}:${source.id}`, which a surface that draws one field of a record
 *  as several bodies follows with the row, the block or the place of each. */
export function sourceTableKey(source: TextSource): string {
  return `${source.kind}:${source.id}`;
}

/** The body as a host that draws markup draws it: painted, with its references linked where the
 *  host links them, and the card under a body that is one reference and nothing else. */
function PaintedBody({
  markdown,
  onRendered,
  referenceText = markdown,
  softBreaks = "space",
  source,
  tableKey,
  tree,
  variant = "block",
}: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  // One ref per tag, since a `<div>` and a `<span>` type their refs differently.
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  const references = useTextReferences(referenceText, source);
  const mounted = useId();
  const tables = tableKey ?? (source === undefined ? `body${mounted}` : sourceTableKey(source));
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
      tableKey: inline ? undefined : tables,
    }
  );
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
