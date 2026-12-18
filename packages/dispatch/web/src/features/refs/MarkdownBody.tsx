import type { DispatchReadingSurface } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-dom";
import { type ReactNode, useCallback, useId, useRef } from "react";

import type { DisplayTree } from "../../api/types";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { markdownClassName } from "./markdown-class-name";
import { loadedTablePart, type MarkdownEngine, type SoftBreaks } from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import { nodeCount, type SliceYield } from "./reconcile-markdown";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "./reference-host";
import { useHoldReadsTogether, useReadsTogether } from "./reference-reads-together";
import { RecordIssue } from "./role-holders";
import { drawTaskCheckboxes } from "./task-checkboxes";
import { drawnTree, type TaskCommentScope } from "./task-comments";
import type { TextSource } from "./text-references";
import { UnfurlRead } from "./Unfurl";
import {
  ATTACH_BATCH,
  type BeforeMarkdownAttach,
  type PaintMarkdown,
  useRenderedMarkdown,
} from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

/**
 * Only a table marked by the serializer has a node to supply its frame's controls.
 * Tables already held by a frame must not acquire a second frame.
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
      loadedTablePart().frameTableElement(table);
    } else {
      console.error("Framing a painted table, it is no table node of the document painted", table);
    }
  }
}

/** Draw task checkboxes, unwrap tight list paragraphs and frame tables, on either paint path; the
 *  snippet pass's test draws its lists through it too (`github-snippets.test.ts`). */
export function finishBlock(element: HTMLElement): void {
  drawTaskCheckboxes(element);
  for (const item of element.querySelectorAll("li[data-spread='false']")) {
    const paragraph = item.firstElementChild;
    if (item.childElementCount === 1 && paragraph?.tagName === "P") {
      paragraph.replaceWith(...paragraph.childNodes);
    }
  }
  frameTables(element);
}

// Chromium reports text paint for a layout container, not every ancestor of the text.
// Use the first rendered Markdown block as well as the root (plain-text fallback).
function markFirstTextBlock(root: HTMLElement, marker: string | null): void {
  if (marker !== null) {
    root.querySelector("p, li, pre, h1, h2, h3, h4, h5, h6")?.setAttribute("elementtiming", marker);
  }
}

/** The body whole. A task form's comment draws as nothing: the tree serialized is the one
 *  `drawnTree` answers, which is `parsed` itself where nothing of it is hidden. Each of its tables
 *  is marked with its node's place (`serializerMarkingTables`); hiding a comment drops no table, so
 *  the places are `parsed`'s. */
const paintBlock: PaintMarkdown = (element, parsed, serializer, taskComments, beforeAttach) => {
  const drawn = drawnTree(parsed, taskComments);
  const fragment = loadedTablePart()
    .serializerMarkingTables(serializer, drawn)
    .serializeFragment(drawn.content);
  beforeAttach?.(fragment);
  element.replaceChildren(fragment);
  finishBlock(element);
  markFirstTextBlock(element, element.getAttribute("elementtiming"));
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
): Generator<undefined> {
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

/** Builds the same body as `paintBlock` off-page, yielding between serialized pieces, from the
 *  same tree it serializes (`drawnTree`), so a piece serialized apart from its item draws the
 *  task form's paragraph as the whole body does: each table marked with its node's place
 *  (`serializerMarkingTables`) and framed (`finishBlock`) as there. */
function* buildBlockInSlices(
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope
): Generator<undefined, HTMLElement> {
  const element = document.createElement("div");
  const drawn = drawnTree(parsed, taskComments);
  const marking = {
    ...engine,
    serializer: loadedTablePart().serializerMarkingTables(engine.serializer, drawn),
  };
  for (let block = 0; block < drawn.childCount; block += 1) {
    yield* appendNode(element, drawn.child(block), marking);
  }
  finishBlock(element);
  return element;
}

/** Attach a small subtree whole. Attach a larger subtree's shell first, then its children. */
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

/** Replace the body in batches. If a newer paint interrupts the attach, restore the whole
 *  body that was there before it, not the partially attached replacement. */
function* replaceBlockInSlices(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach
): Generator<SliceYield> {
  const built = yield* buildBlockInSlices(parsed, engine, taskComments);
  beforeAttach?.(built);
  markFirstTextBlock(built, element.getAttribute("elementtiming"));
  yield;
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
  /** The key of this body's tables in the page's store of their views
   *  (`components/markdown-table-state.ts`): the n-th table of the body is `${tableKey}:${n}`,
   *  so its widths, its sort, its search and its filters stay while the body paints again. By
   *  default `${source.kind}:${source.id}`, the record this text is, and for a text of no record
   *  a key of this mounted body alone, whose views then live while it is mounted. A surface that
   *  paints a text of no record again - a handoff, an agent's turn - names its own; one that
   *  draws one field of a record as several bodies - a document's rows, a decision's blocks -
   *  adds the row or the block, so two bodies drawn at once never share a view. */
  tableKey?: string;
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
  variant?: "block" | "inline";
  /** Whether the text this body's references are read from (`referenceText`) is a whole stored
   *  text read from its start (`TextExtent.wholeText`) - a record's own body or field, a draft, a
   *  live turn - read past the one byte order mark it may start with, as the server reads it and
   *  as the parse that draws it drops it. Left out for a piece of a text - an excerpt, a quoted
   *  block, a heading cut from a decision - in which a leading U+FEFF is its first character. */
  wholeText?: boolean;
}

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
 * stays while the body paints again. A paint that keeps its nodes (`preservePaintedNodes`) keeps
 * each frame it keeps with the controls drawn into it, and patches the frame's rows as any other
 * node. A copy of a selection that covers a framed table writes the rows that show, in the order
 * they show (`components/markdown-table-copy.ts`). `inline` draws a table's cells on one line,
 * with no frame.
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
  elementTiming,
  markdown,
  namesScrollers = true,
  onRendered,
  preservePaintedNodes = false,
  referenceText = markdown,
  resolveReferences = true,
  softBreaks = "space",
  source,
  tableKey,
  taskComments,
  tree,
  variant = "block",
  wholeText = false,
}: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  // One ref per tag, since a `<div>` and a `<span>` type their refs differently.
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  // Preserving paints build off-page, without the live root's timing attribute. Mark the built
  // text block before reconciliation attaches it, on both the small and sliced build paths.
  const markPreservedBlock = useCallback(
    (element: HTMLElement) => markFirstTextBlock(element, elementTiming ?? null),
    [elementTiming]
  );
  const sliceOptions = inline
    ? {}
    : preservePaintedNodes
      ? { buildInSlices: buildBlockInSlices }
      : { paintInSlices: replaceBlockInSlices };
  const reading = useTextReferences(
    resolveReferences ? referenceText : "",
    resolveReferences ? source : undefined,
    { wholeText }
  );
  const references = resolveReferences ? reading : undefined;
  const mounted = useId();
  const tables = tableKey ?? (source === undefined ? `body${mounted}` : sourceTableKey(source));
  // A link's title is read by the `RefLink` its portal mounts, so on a page that gathers its
  // reads the page's reads wait until this body has drawn the links of its current references -
  // however long its engine, its worker or its slices take - and the titles those links read
  // join the page's last request, which this held back (`useHoldReadsTogether`). Only such a page
  // tracks what each paint drew; elsewhere the hold does nothing and a paint sets no state for it.
  const gathered = useReadsTogether() !== undefined;
  const { drawnReferences, isFallback, isPending, portals } = useRenderedMarkdown(
    inline ? inlineRoot : blockRoot,
    markdown,
    tree,
    inline ? paintInlineMarkdown : paintBlock,
    {
      decorate: !inline && preservePaintedNodes ? markPreservedBlock : undefined,
      pictures: variant,
      onRendered,
      ...sliceOptions,
      rawHtml: "text",
      references,
      softBreaks,
      tableKey: inline ? undefined : tables,
      tracksDrawnReferences: gathered,
      taskComments,
      // wholeText describes referenceText, while the literal paint draws markdown.
      wholeText: wholeText && referenceText === markdown,
    }
  );
  useHoldReadsTogether(drawnReferences !== references);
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
      </span>
    );
  }
  return (
    <>
      <div
        className={`${markdownClassName} max-w-none`}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        {...{ elementtiming: elementTiming }}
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
