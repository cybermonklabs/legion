import type { DispatchReadingSurface, DisplayTree } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  type ComponentType,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { useNamedScrollers } from "../../components/scroll-box-names";
import { ItemChip } from "./ItemChip";
import type { TransformReferenceAnchors } from "./markdown-anchors";
import {
  loadedTablePart,
  type MarkdownEngine,
  markdownClassName,
  type SoftBreaks,
} from "./markdown-engine";
import { ATTACH_BATCH } from "./markdown-paint";
import { nodeCount } from "./node-count";
import { paintAgentInlineMarkdown, paintInlineMarkdown } from "./paint-inline-markdown";
import type { ReferenceAnchor } from "./RefLink";
import type { SliceYield } from "./reconcile-markdown";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useHoldReadsTogether, useReadsTogether } from "./reference-reads-together";
import { RecordIssue } from "./role-holders";
import { buildDispatchReference, buildReferencePath } from "./routes";
import { StandaloneParagraphClassifier } from "./standalone-paragraphs";
import { drawTaskCheckboxes } from "./task-checkboxes";
import { drawnTree, type TaskCommentScope } from "./task-comments";
import { isSessionMessage, type TextSource } from "./text-references";
import { TIME_LINK_ATTRIBUTE, timeLinkIssue } from "./time-link";
import { UnfurlRead } from "./Unfurl";
import {
  type BeforeMarkdownAttach,
  MarkdownPortals,
  type PaintMarkdown,
  useRenderedMarkdown,
} from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

interface IssueChip {
  readonly anchor: HTMLElement;
  readonly hover: string | undefined;
  readonly issue: string;
  readonly key: string;
}

const NO_CHIPS: readonly IssueChip[] = [];

export function finishBlock(element: HTMLElement, variant: "block" | "editor" = "block"): void {
  if (variant === "block") {
    drawTaskCheckboxes(element);
    for (const item of element.querySelectorAll("li[data-spread='false']")) {
      const paragraph = item.firstElementChild;
      if (item.childElementCount === 1 && paragraph?.tagName === "P") {
        paragraph.replaceWith(...paragraph.childNodes);
      }
    }
  }
  if (element.querySelector("table") !== null) loadedTablePart()?.frameTables(element);
}

export function markFirstTextBlock(root: HTMLElement, marker: string | null): void {
  if (marker !== null) {
    root.querySelector("p, li, pre, h1, h2, h3, h4, h5, h6")?.setAttribute("elementtiming", marker);
  }
}

const paintBlock: PaintMarkdown = (
  element,
  parsed,
  { serializer },
  taskComments,
  beforeAttach,
  tableKey
) => {
  if (typeof __DISPATCH_TEST_HOOKS__ !== "undefined" && __DISPATCH_TEST_HOOKS__) {
    window.__taskDrawingProbe?.("paintBlock", parsed, taskComments);
  }
  const drawn = drawnTree(parsed, taskComments);
  const marking = blockSerializer(serializer, drawn, tableKey);
  const fragment = marking.serializeFragment(drawn.content);
  beforeAttach?.(fragment);
  element.replaceChildren(fragment);
  finishBlock(element);
  markFirstTextBlock(element, element.getAttribute("elementtiming"));
};

function blockSerializer(
  serializer: MarkdownEngine["serializer"],
  drawn: ProseMirrorNode,
  tableKey: string | undefined
): MarkdownEngine["serializer"] {
  return tableKey === undefined
    ? serializer
    : (loadedTablePart()?.serializerMarkingTables(serializer, drawn) ?? serializer);
}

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

function* buildBlockInSlices(
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  tableKey?: string
): Generator<undefined, HTMLElement> {
  if (typeof __DISPATCH_TEST_HOOKS__ !== "undefined" && __DISPATCH_TEST_HOOKS__) {
    window.__taskDrawingProbe?.("buildBlockInSlices", parsed, taskComments);
  }
  const element = document.createElement("div");
  const drawn = drawnTree(parsed, taskComments);
  const marking = { ...engine, serializer: blockSerializer(engine.serializer, drawn, tableKey) };
  for (let block = 0; block < drawn.childCount; block += 1) {
    yield* appendNode(element, drawn.child(block), marking);
  }
  finishBlock(element);
  return element;
}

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

function* replaceBlockInSlices(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach,
  tableKey?: string
): Generator<SliceYield> {
  if (typeof __DISPATCH_TEST_HOOKS__ !== "undefined" && __DISPATCH_TEST_HOOKS__) {
    window.__taskDrawingProbe?.("replaceBlockInSlices", parsed, taskComments);
  }
  const built = yield* buildBlockInSlices(parsed, engine, taskComments, tableKey);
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

const CLOSING_PUNCTUATION = /^[.,;:!?…)\]}"'”’]+/u;

function holdPunctuation(anchor: HTMLElement): HTMLElement {
  const after = anchor.nextSibling;
  const closing = after instanceof Text ? CLOSING_PUNCTUATION.exec(after.data)?.[0] : undefined;
  if (!(after instanceof Text) || closing === undefined) {
    return anchor;
  }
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

function firstContent(parent: Node): ChildNode | undefined {
  for (const child of parent.childNodes) {
    if (!(child instanceof Text) || child.data.trim() !== "") {
      return child;
    }
  }
  return undefined;
}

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
      holdsPicture: false,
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

function inBodyOrder(first: ReferenceAnchor, second: ReferenceAnchor): number {
  return first.anchor.compareDocumentPosition(second.anchor) & Node.DOCUMENT_POSITION_FOLLOWING
    ? -1
    : 1;
}

type MarkdownBodyProps = {
  chips?: boolean;
  knownIssueKeys?: readonly string[];
  elementTiming?: string | undefined;
  inheritBlockProse?: boolean;
  keepsPlace?: boolean;
  localizeAgentTimestamps?: boolean;
  markdown: string;
  namesScrollers?: boolean;
  onCurrentRendered?: () => void;
  pictures?: "framed";
  onRendered?: () => void;
  onPaintFailed?: () => void;
  preservePaintedNodes?: boolean;
  referenceText?: string;
  resolveReferences?: boolean;
  softBreaks?: SoftBreaks;
  source?: TextSource;
  standaloneParagraphs?: boolean;
  surface?: DispatchReadingSurface;
  tableKey?: string | undefined;
  taskComments: TaskCommentScope;
  tree?: DisplayTree;
  wholeText?: boolean;
} & (
  | {
      variant: "editor";
      editor: {
        Boxes: ComponentType<{ children: ReactNode }>;
        className: string;
        paint: PaintMarkdown;
      };
    }
  | { variant?: "block" | "inline"; editor?: never }
);

export function MarkdownBody(props: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  return hostDrawsMarkup(host) ? <PaintedBody {...props} /> : props.markdown;
}

export function sourceTableKey(source: Pick<TextSource, "kind" | "id">): string {
  return `${source.kind}:${source.id}`;
}

function PaintedBody({
  chips = false,
  editor,
  knownIssueKeys,
  elementTiming,
  inheritBlockProse = false,
  keepsPlace,
  localizeAgentTimestamps = false,
  markdown,
  namesScrollers = true,
  onCurrentRendered,
  pictures,
  onRendered,
  onPaintFailed,
  preservePaintedNodes = false,
  referenceText = markdown,
  resolveReferences = true,
  softBreaks = "space",
  source,
  standaloneParagraphs = false,
  tableKey,
  taskComments,
  tree,
  variant = "block",
  wholeText = false,
}: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  const asEditor = variant === "editor";
  const bodyId = useId();
  const tables = tableKey ?? (source === undefined ? `body${bodyId}` : sourceTableKey(source));
  const classifier = useContext(StandaloneParagraphClassifier);
  const classifyParagraph =
    standaloneParagraphs && !inline && !asEditor && hostLinksReferences(host)
      ? classifier
      : undefined;
  const reading = useTextReferences(
    resolveReferences ? referenceText : "",
    resolveReferences ? source : undefined,
    { wholeText },
    knownIssueKeys
  );
  const held = useContext(ReferenceReadsHeld);
  const startedHeld = useRef(held).current;
  const { keys, prefixes, questions } = reading.written.needs;
  const retainBlocks =
    preservePaintedNodes ||
    classifyParagraph !== undefined ||
    (startedHeld && (keys.length > 0 || prefixes.length > 0 || questions));
  const markPreservedBlock = useCallback(
    (element: HTMLElement) => markFirstTextBlock(element, elementTiming ?? null),
    [elementTiming]
  );
  const sliceOptions =
    inline || asEditor
      ? {}
      : retainBlocks
        ? { buildInSlices: buildBlockInSlices }
        : { paintInSlices: replaceBlockInSlices };
  const references = resolveReferences ? reading : undefined;
  const gathered = useReadsTogether() !== undefined;
  const drawChips = chips && hostLinksReferences(host);
  const [chipAnchors, setChipAnchors] = useState<readonly IssueChip[]>(NO_CHIPS);
  const takeIssueLinks = useCallback<TransformReferenceAnchors>((element, anchors) => {
    const timed = timeLinkAnchors(element);
    const links = timed.length === 0 ? anchors : [...anchors, ...timed].sort(inBodyOrder);
    const chipped = new Set<string>();
    const chips: IssueChip[] = [];
    const others: ReferenceAnchor[] = [];
    for (const reference of links) {
      if (reference.holdsPicture || reference.route.kind !== "issue") {
        others.push(reference);
      } else if (chipped.has(reference.route.key)) {
        if (reference.wordsKept) {
          reference.host.remove();
        } else {
          reference.host.textContent = reference.text;
        }
      } else {
        chipped.add(reference.route.key);
        reference.anchor.removeAttribute("data-dispatch-authored-link");
        reference.anchor.replaceChildren();
        const time = reference.anchor.closest<HTMLElement>(`[${TIME_LINK_ATTRIBUTE}]`);
        chips.push({
          anchor: reference.anchor,
          hover: time?.getAttribute("title") ?? undefined,
          issue: reference.route.key,
          key: reference.key,
        });
        markChipLine(holdPunctuation(time?.textContent === "" ? time : reference.anchor));
      }
    }
    setChipAnchors(chips.length === 0 ? NO_CHIPS : chips);
    return chips.length === 0 ? anchors : others;
  }, []);
  const localizeTimestamps = !asEditor && (localizeAgentTimestamps || isSessionMessage(source));
  const inlinePaint = localizeTimestamps ? paintAgentInlineMarkdown : paintInlineMarkdown;
  const { drawnReferences, isFallback, isPending, isSource, portals } = useRenderedMarkdown(
    inline ? inlineRoot : blockRoot,
    markdown,
    tree,
    inline ? inlinePaint : (editor?.paint ?? paintBlock),
    {
      classifyParagraph,
      decorate: !inline && retainBlocks ? markPreservedBlock : undefined,
      keepsPlace,
      localizeAgentTimestamps: !inline && localizeTimestamps,
      pictures: inline ? "inline" : (pictures ?? "block"),
      onRendered:
        onRendered === undefined && onCurrentRendered === undefined
          ? undefined
          : (current) => {
              onRendered?.();
              if (current) onCurrentRendered?.();
            },
      onPaintFailed,
      ...sliceOptions,
      rawHtml: "text",
      references,
      softBreaks,
      tableKey: inline ? undefined : tables,
      tracksDrawnReferences: gathered,
      taskComments,
      transformReferences: drawChips ? takeIssueLinks : undefined,
      wholeText: wholeText && referenceText === markdown,
    }
  );
  useHoldReadsTogether(drawnReferences !== references);
  const chipPortals = drawChips
    ? chipAnchors.map(({ anchor, hover, issue, key }) =>
        createPortal(<ItemChip hover={hover} issue={issue} />, anchor, key)
      )
    : null;
  useNamedScrollers(blockRoot, { enabled: namesScrollers && !inline });
  const links = (
    <RecordIssue.Provider value={source?.issue}>
      <MarkdownPortals {...portals} />
    </RecordIssue.Provider>
  );

  if (inline) {
    return (
      <span
        className={markdownClassName}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        data-markdown-source={isSource || undefined}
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
      className={
        editor?.className ?? (inheritBlockProse ? undefined : `${markdownClassName} max-w-none`)
      }
      data-ask-saved-body={inheritBlockProse ? "" : undefined}
      data-markdown-fallback={isFallback || undefined}
      data-markdown-pending={isPending || undefined}
      data-markdown-source={isSource || undefined}
      data-markdown-body={editor === undefined ? undefined : ""}
      {...{ elementtiming: elementTiming }}
      ref={blockRoot}
    >
      {links}
      {chipPortals}
    </div>
  );
  if (editor !== undefined) {
    return <editor.Boxes>{block}</editor.Boxes>;
  }
  return (
    <>
      {block}
      {}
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
