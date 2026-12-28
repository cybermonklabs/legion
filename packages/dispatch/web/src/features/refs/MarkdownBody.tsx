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

interface IssueChip {
  readonly anchor: HTMLElement;
  readonly hover: string | undefined;
  readonly issue: string;
  readonly key: string;
}

const NO_CHIPS: readonly IssueChip[] = [];

export function finishBlock(element: HTMLElement): void {
  drawTaskCheckboxes(element);
  for (const item of element.querySelectorAll("li[data-spread='false']")) {
    const paragraph = item.firstElementChild;
    if (item.childElementCount === 1 && paragraph?.tagName === "P") {
      paragraph.replaceWith(...paragraph.childNodes);
    }
  }
}

export function markFirstTextBlock(root: HTMLElement, marker: string | null): void {
  if (marker !== null) {
    root.querySelector("p, li, pre, h1, h2, h3, h4, h5, h6")?.setAttribute("elementtiming", marker);
  }
}

export function tagHolders(built: Node, identifier: string | undefined): void {
  if (identifier === undefined || !(built instanceof Element)) return;
  if (built.matches(INBOX_OPEN_PAINTED_HOLDERS)) built.setAttribute("elementtiming", identifier);
  for (const holder of built.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)) {
    holder.setAttribute("elementtiming", identifier);
  }
}

/** Control: the first tagged holder of `root` whose own text can be cut gets the first half of
 *  its words now and the rest only after it has stood on the page for a frame, so its first
 *  paint is partial. */
function holdBackHalf(root: Element): void {
  for (const holder of root.querySelectorAll("[elementtiming]")) {
    const words = [...holder.childNodes].find(
      (node): node is Text => node instanceof Text && node.length > 1
    );
    if (words === undefined) continue;
    const rest = words.splitText(Math.floor(words.length / 2));
    rest.remove();
    let framesOnPage = 0;
    const later = (): void => {
      requestAnimationFrame(() =>
        setTimeout(() => {
          if (holder.isConnected) framesOnPage += 1;
          if (framesOnPage < 2) later();
          else holder.appendChild(rest);
        }, 0)
      );
    };
    later();
    return;
  }
}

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
  keepsPlace?: boolean;
  markdown: string;
  namesScrollers?: boolean;
  onRendered?: () => void;
  onPaintFailed?: () => void;
  preservePaintedNodes?: boolean;
  referenceText?: string;
  resolveReferences?: boolean;
  softBreaks?: SoftBreaks;
  source?: TextSource;
  surface?: DispatchReadingSurface;
  taskComments: TaskCommentScope;
  tree?: DisplayTree;
  wholeText?: boolean;
} & (
  | {
      variant: "editor";
      editor: {
        className: string;
        paint: PaintMarkdown;
        // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
        wrap: (body: ReactNode) => ReactNode;
      };
    }
  | { variant?: "block" | "inline"; editor?: never }
);

export function MarkdownBody(props: MarkdownBodyProps): ReactNode {
  const host = useReferenceHost();
  return hostDrawsMarkup(host) ? <PaintedBody {...props} /> : props.markdown;
}

function PaintedBody({
  chips = false,
  editor,
  knownIssueKeys,
  elementTiming,
  keepsPlace,
  markdown,
  namesScrollers = true,
  onRendered,
  onPaintFailed,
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
  const blockRoot = useRef<HTMLDivElement>(null);
  const inlineRoot = useRef<HTMLSpanElement>(null);
  const inline = variant === "inline";
  const asEditor = variant === "editor";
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
  const retainBlocks =
    preservePaintedNodes || (startedHeld && (keys.length > 0 || prefixes.length > 0 || questions));
  const markFirstBlock = useCallback(
    (element: HTMLElement) => {
      if (elementTiming !== undefined) markFirstTextBlock(element, elementTiming);
    },
    [elementTiming]
  );
  const sliceOptions =
    inline || asEditor
      ? {}
      : retainBlocks
        ? { buildInSlices: buildBlockInSlices, preservePaintedNodes: true as const }
        : { buildInSlices: buildBlockInSlices, paintInSlices: replaceBlockInSlices };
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
      if (reference.route.kind !== "issue") {
        others.push(reference);
      } else if (chipped.has(reference.route.key)) {
        if (reference.wordsKept) {
          reference.host.remove();
        } else {
          reference.host.textContent = reference.text;
        }
      } else {
        chipped.add(reference.route.key);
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
  const { drawnReferences, isFallback, isPending, isSource, portals } = useRenderedMarkdown(
    inline ? inlineRoot : blockRoot,
    markdown,
    tree,
    inline ? paintInlineMarkdown : (editor?.paint ?? paintBlock),
    {
      decorate:
        inline || inboxOpenTiming !== undefined || elementTiming === undefined
          ? undefined
          : markFirstBlock,
      keepsPlace,
      pictures: inline ? "inline" : "block",
      onRendered: onRendered === undefined ? undefined : () => onRendered(),
      inboxOpenTiming,
      inInboxScope: scopedTiming !== undefined,
      onPaintFailed,
      ...sliceOptions,
      rawHtml: "text",
      references,
      softBreaks,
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
  const links = <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>;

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
      className={editor?.className ?? `${markdownClassName} max-w-none`}
      data-markdown-fallback={isFallback || undefined}
      data-markdown-pending={isPending || undefined}
      data-markdown-source={isSource || undefined}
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
