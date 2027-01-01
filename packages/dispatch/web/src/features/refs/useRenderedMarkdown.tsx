import { drawCellLineWidths, type ProseMirrorNode } from "@legion/proof-editor/display";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import {
  type ComponentType,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { focusLost } from "../../components/focus-place";
import { pageMoveAhead } from "../../components/press-focus";
import { keepTheReadersPlace } from "../doc/readers-place";
import {
  type AskBlockHost,
  applyAskBlockShell,
  askShellSlots,
  TYPED_BLOCK_TYPE_ATTRIBUTE,
} from "../doc/typed-block-drawing";
import { drawAgentTimestamps } from "./agent-timestamps";
import { drawCodeHighlights } from "./code-highlighting";
import type { TextExtent } from "./code-ranges";
import { registerBodyReferences } from "./copy-references";
import {
  collectPictureAnchors,
  DispatchPicture,
  FramedPicture,
  PICTURE_CAPTION,
  PICTURE_SOURCE,
  type PictureAnchor,
  pictureFrameClassName,
} from "./DispatchPicture";
import { focusCopy } from "./focus-copies";
import { drawGitHubSnippets } from "./github-snippets";
import { HELD_IMAGE_SOURCE, releaseHeldImages, useHeldMarkdown } from "./held-markdown";
import { TextAskCard } from "./markdown-cards";
import {
  type AnswerSlot,
  type MarkdownEngine,
  type MarkdownRendering,
  type RawHtml,
  renderWithEngine,
  type SoftBreaks,
} from "./markdown-engine";
import {
  drawMermaidDiagrams,
  endsInOpenMermaidFence,
  lastMermaidCodeBlock,
} from "./mermaid-diagrams";
import {
  collectReferenceAnchors,
  linkifyDispatchRefs,
  type ReferenceAnchor,
  type ReferenceLinking,
  RefLink,
} from "./RefLink";
import type { PaintOutlet, PaintOutlets, SliceYield } from "./reconcile-markdown";
import { hostLinksReferences, type ReferenceHost, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { buildDispatchReference } from "./routes";
import {
  type ClassifyStandaloneParagraph,
  collectParagraphHosts,
  NO_PARAGRAPH_HOSTS,
  ParagraphReadTiming,
  portalKey,
  type StandaloneParagraphHost,
  type TimedParagraphHost,
} from "./standalone-paragraphs";
import type { TaskCommentScope } from "./task-comments";
import { drawDateMentions } from "./time-link";
import { sameDisplayTree } from "./tree-fragment";
import { type HoldsTreeRow, useHoldsTreeRow } from "./tree-row-words";

const NO_ANCHORS: readonly ReferenceAnchor[] = [];
const NO_PICTURES: readonly PictureAnchor[] = [];
const NO_ASK_HOSTS: readonly AskBlockHost[] = [];

interface CellLineWatch {
  readonly element: HTMLElement;
  readonly stop: () => void;
}

function collectAskHosts(element: HTMLElement, parsed: ProseMirrorNode): readonly AskBlockHost[] {
  const shells = element.querySelectorAll<HTMLElement>(
    `section[${TYPED_BLOCK_TYPE_ATTRIBUTE}="ask"]`
  );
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

export type BeforeMarkdownAttach = (body: ParentNode) => void;

export type PaintMarkdown = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: Pick<MarkdownEngine, "renderSpec" | "serializer">,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach
) => void;

interface PortalledParts {
  readonly asks: readonly AskBlockHost[];
  readonly Card: ComponentType<{ host: AskBlockHost }> | undefined;
  readonly paragraphs: readonly TimedParagraphHost[];
  readonly pictures: readonly PictureAnchor[];
  readonly pictureVariant: "block" | "framed" | "inline";
  readonly preserving: boolean;
  readonly references: readonly ReferenceAnchor[];
}

export interface RenderedMarkdown {
  drawnReferences: ReferenceLinking | undefined;
  isFallback: boolean;
  isPending: boolean;
  isSource: boolean;
  portals: PortalledParts;
}

export type DecorateMarkdown = (element: HTMLElement) => void;

export type TransformReferenceAnchors = (
  element: HTMLElement,
  anchors: readonly ReferenceAnchor[]
) => readonly ReferenceAnchor[];

export type PaintMarkdownInSlices = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach
) => Generator<SliceYield>;

type BuildMarkdownInSlices = (
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope
) => Generator<undefined, HTMLElement>;

const SLICE_MS = 50;

export const ATTACH_BATCH = 500;

function nodesInDocument(node: ProseMirrorNode, limit: number): number {
  let count = 1;
  for (let child = 0; child < node.childCount && count < limit; child += 1) {
    count += nodesInDocument(node.child(child), limit - count);
  }
  return count;
}

function paintsAcrossTasks(parsed: ProseMirrorNode): boolean {
  return nodesInDocument(parsed, ATTACH_BATCH + 1) > ATTACH_BATCH;
}

function paintSlice(
  slices: Generator<SliceYield>,
  afterPageBatch: () => void,
  cancelled?: () => boolean
): boolean {
  const until = performance.now() + SLICE_MS;
  do {
    const piece = slices.next();
    if (piece.done || cancelled?.()) return true;
    if (piece.value === "page") {
      afterPageBatch();
      break;
    }
  } while (performance.now() < until);
  return false;
}

function paintAcrossTasks(
  slices: Generator<SliceYield>,
  afterPageBatch: () => void,
  onComplete: () => void,
  beforeSlice: () => void,
  onFail: () => void
): () => void {
  let timer: number | undefined;
  const fail = (): void => {
    try {
      slices.return(undefined);
    } finally {
      onFail();
    }
  };
  const nextSlice = (): void => {
    try {
      beforeSlice();
      if (paintSlice(slices, afterPageBatch)) {
        onComplete();
        return;
      }
    } catch (error) {
      try {
        fail();
      } catch {}
      throw error;
    }
    timer = window.setTimeout(nextSlice, 0);
  };
  nextSlice();
  return () => {
    window.clearTimeout(timer);
    slices.return(undefined);
  };
}

export type RenderedMarkdownOptions = {
  pictures?: "block" | "framed" | "inline";
  classifyParagraph?: ClassifyStandaloneParagraph;
  decorate?: DecorateMarkdown;
  keepsPlace?: boolean;
  localizeAgentTimestamps?: boolean;
  transformReferences?: TransformReferenceAnchors;
  onRendered?: (current: boolean) => void;
  onPaintFailed?: () => void;
  tracksDrawnReferences?: boolean;
  softBreaks?: SoftBreaks;
  rawHtml?: RawHtml;
  references?: ReferenceLinking;
  wholeText?: boolean;
  taskComments: TaskCommentScope;
} & (
  | { readonly paintInSlices?: PaintMarkdownInSlices; readonly buildInSlices?: never }
  | { readonly paintInSlices?: never; readonly buildInSlices: BuildMarkdownInSlices }
);

interface PortalAnchors {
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

function prepareDraftMarkdown(body: ParentNode): void {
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

interface FocusedNode {
  readonly keys: readonly string[];
  readonly node: HTMLElement;
  readonly matches: readonly (readonly HTMLElement[])[];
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

interface FocusHold {
  readonly focused: () => FocusedNode | undefined;
  readonly release: () => void;
  readonly restore: () => boolean;
  readonly sample: () => void;
}

interface HeldFocus {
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
  };
}

function holdFocus(
  element: HTMLElement,
  carried: FocusedNode | undefined,
  acrossTasks: boolean
): FocusHold {
  const page = element.ownerDocument;
  let held: FocusedNode | undefined;
  let released = false;
  let endMove: (() => void) | undefined;
  const keep = (next: FocusedNode | undefined): void => {
    held = next;
    if (next === undefined) {
      endMove?.();
      endMove = undefined;
    } else if (acrossTasks) {
      endMove ??= pageMoveAhead({});
    }
  };
  const drop = (): void => keep(undefined);
  const left = ({ target }: FocusEvent): void => {
    if (target instanceof Node && (target === element || !element.contains(target))) drop();
  };
  const sample = (): void => {
    if (released) return;
    const now = page.activeElement;
    if (now instanceof HTMLElement && now !== element && element.contains(now)) {
      if (now !== held?.node) keep(focusedNode(element, now));
    } else if (held?.node.isConnected === true || !focusLost()) {
      drop();
    }
  };
  keep(carried);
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
      if (page.activeElement === held.node || !focusLost()) return false;
      const match = element.contains(held.node) ? held.node : focusTwin(element, held);
      if (match === undefined) return true;
      focusCopy(match, held.node);
      return false;
    },
    sample,
  };
}

function portalAnchors(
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

interface PreparedPaint extends PortalAnchors {
  readonly asks: readonly AskBlockHost[];
  readonly paragraphs: readonly StandaloneParagraphHost[];
}

function paintOutlets({
  references,
  pictures,
  asks,
  paragraphs,
}: PreparedPaint): Map<HTMLElement, PaintOutlet> {
  const outlets = new Map<HTMLElement, PaintOutlet>();
  for (const { anchor, host, route, text, marked, reads, address, holdsPicture } of references) {
    outlets.set(anchor, {
      opaque: !holdsPicture && anchor === host,
      reference: {
        address: buildDispatchReference(route),
        words: JSON.stringify([text, marked, reads, address, holdsPicture]),
      },
    });
    if (anchor !== host) outlets.set(host, { opaque: true });
  }
  for (const { anchor } of pictures) outlets.set(anchor, { opaque: true });
  for (const { header, footer } of asks) {
    outlets.set(header, { opaque: true });
    outlets.set(footer, { opaque: true });
  }
  for (const { blockId, element, paragraph, source } of paragraphs) {
    const identity = JSON.stringify([paragraph.kind, blockId, source]);
    outlets.set(element, { opaque: true, paragraph: identity });
  }
  return outlets;
}

interface BoundPaint {
  readonly paint: PreparedPaint;
  readonly outlets: PaintOutlets;
}

function bindPaint(
  paint: PreparedPaint,
  outlets: Map<HTMLElement, PaintOutlet>,
  kept: ReadonlyMap<HTMLElement, HTMLElement>
): BoundPaint {
  if (kept.size === 0) return { paint, outlets };
  const bound = (built: HTMLElement): HTMLElement => kept.get(built) ?? built;
  const liveOutlets = new Map<HTMLElement, PaintOutlet>();
  for (const [built, outlet] of outlets) liveOutlets.set(bound(built), outlet);
  return {
    outlets: liveOutlets,
    paint: {
      references:
        paint.references.length === 0
          ? NO_ANCHORS
          : paint.references.map((entry) => ({
              ...entry,
              anchor: bound(entry.anchor),
              host: bound(entry.host),
            })),
      pictures:
        paint.pictures.length === 0
          ? NO_PICTURES
          : paint.pictures.map((entry) => ({ ...entry, anchor: bound(entry.anchor) })),
      asks:
        paint.asks.length === 0
          ? NO_ASK_HOSTS
          : paint.asks.map((entry) => ({
              ...entry,
              header: bound(entry.header),
              footer: bound(entry.footer),
            })),
      paragraphs: paint.paragraphs.map((entry) => ({ ...entry, element: bound(entry.element) })),
    },
  };
}

type LatePaintListener = (element: HTMLElement) => void;

const latePaintListeners = new Set<LatePaintListener>();

export function onMarkdownLatePaint(listener: LatePaintListener): () => void {
  latePaintListeners.add(listener);
  return () => {
    latePaintListeners.delete(listener);
  };
}

interface PreservingPaintJob {
  readonly slices: Generator<SliceYield>;
  readonly inSlices: boolean;
  readonly afterPageBatch: () => void;
  readonly abandon: (failed: boolean, queued: boolean) => void;
}

class PreservingPaintRunner {
  private job: PreservingPaintJob | undefined;
  private timer: number | undefined;
  private latest: (() => void) | undefined;
  private stepping = false;

  constructor(readonly element: HTMLElement) {}

  get busy(): boolean {
    return this.job !== undefined || this.latest !== undefined;
  }

  accept(ready: () => void): void {
    if (this.busy) this.latest = ready;
    else ready();
  }

  start(job: PreservingPaintJob): void {
    this.job = job;
    this.advance();
  }

  cancel(): void {
    window.clearTimeout(this.timer);
    this.timer = undefined;
    this.latest = undefined;
    const job = this.job;
    this.job = undefined;
    if (job !== undefined && !this.stepping) this.close(job, false);
  }

  private close(job: PreservingPaintJob, failed: boolean): void {
    try {
      job.slices.return(undefined);
    } finally {
      job.abandon(failed, this.latest !== undefined);
    }
  }

  private readonly cancelled = (): boolean => this.job === undefined;

  private readonly advance = (): void => {
    this.timer = undefined;
    const job = this.job;
    if (job === undefined) {
      const ready = this.latest;
      this.latest = undefined;
      ready?.();
      return;
    }

    let done: boolean;
    this.stepping = true;
    try {
      if (job.inSlices) {
        done = paintSlice(job.slices, job.afterPageBatch, this.cancelled);
      } else {
        while (!job.slices.next().done && !this.cancelled()) {}
        done = true;
      }
    } catch (error) {
      this.job = undefined;
      try {
        this.close(job, true);
      } catch {}
      if (this.latest !== undefined) this.timer = window.setTimeout(this.advance, 0);
      throw error;
    } finally {
      this.stepping = false;
    }
    if (this.job === undefined) {
      this.close(job, false);
      return;
    }
    if (done) this.job = undefined;
    if (this.busy) this.timer = window.setTimeout(this.advance, 0);
  };
}

export function useRenderedMarkdown(
  root: RefObject<HTMLElement | null>,
  markdown: string,
  incomingTree: DisplayTree | undefined,
  paint: PaintMarkdown,
  {
    pictures = "block",
    classifyParagraph,
    decorate,
    keepsPlace = true,
    localizeAgentTimestamps = false,
    onRendered,
    onPaintFailed,
    paintInSlices,
    buildInSlices,
    rawHtml = "refuse",
    references,
    softBreaks = "space",
    wholeText = false,
    tracksDrawnReferences = false,
    taskComments,
    transformReferences,
  }: RenderedMarkdownOptions
): RenderedMarkdown {
  const framed = pictures === "framed";
  const previousTree = useRef(incomingTree);
  const tree = useMemo(
    () =>
      sameDisplayTree(previousTree.current, incomingTree) ? previousTree.current : incomingTree,
    [incomingTree]
  );
  useLayoutEffect(() => {
    previousTree.current = tree;
  }, [tree]);
  const preserving = buildInSlices !== undefined;
  const onRenderedRef = useRef(onRendered);
  const onPaintFailedRef = useRef(onPaintFailed);
  useLayoutEffect(() => {
    onRenderedRef.current = onRendered;
    onPaintFailedRef.current = onPaintFailed;
  }, [onPaintFailed, onRendered]);
  const keepsTheirPlace = useRef(keepsPlace);
  keepsTheirPlace.current = keepsPlace;
  const tracksDrawn = useRef(tracksDrawnReferences);
  tracksDrawn.current = tracksDrawnReferences;
  const Card = useContext(TextAskCard);
  const host = useReferenceHost();
  const holdsTreeRow = useHoldsTreeRow();
  const held = useContext(ReferenceReadsHeld);
  const heldForPaint = useRef(held);
  const startDecorations = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => {
    heldForPaint.current = held;
  }, [held]);
  const [referenceAnchors, setReferenceAnchors] = useState<readonly ReferenceAnchor[]>(NO_ANCHORS);
  const [drawnReferences, setDrawnReferences] = useState<ReferenceLinking | undefined>(undefined);
  const anchoredReferences = useRef<ReferenceLinking | undefined>(undefined);
  const [pictureAnchors, setPictureAnchors] = useState<readonly PictureAnchor[]>(NO_PICTURES);
  const [askHosts, setAskHosts] = useState<readonly AskBlockHost[]>(NO_ASK_HOSTS);
  const [paragraphHosts, setParagraphHosts] =
    useState<readonly TimedParagraphHost[]>(NO_PARAGRAPH_HOSTS);
  const [paragraphReads] = useState(() => new ParagraphReadTiming());
  const [isFallback, setIsFallback] = useState(false);
  const [isPending, setIsPending] = useState(false);
  const [isSource, setIsSource] = useState(false);
  const showsSource = useRef(false);
  const painted = useRef<string | undefined>(undefined);
  const paintedTree = useRef<DisplayTree | undefined>(undefined);
  const blockPaint = useRef<
    | {
        readonly element: HTMLElement;
        readonly fromMarkdown: boolean;
        readonly large: boolean;
        readonly outlets: PaintOutlets;
      }
    | undefined
  >(undefined);
  const wasPending = useRef(false);

  const renders = useRef(0);
  const readyRender = useRef(0);
  const replacingPaint = useRef<(() => FocusedNode | undefined) | undefined>(undefined);
  const answerSlot = useRef<AnswerSlot>({});
  const preservingPaint = useRef<PreservingPaintRunner | undefined>(undefined);
  const drawing = useRef<(() => void) | undefined>(undefined);
  const cellLines = useRef<CellLineWatch | undefined>(undefined);
  const focusHold = useRef<HeldFocus | undefined>(undefined);

  useLayoutEffect(
    () => () => {
      focusHold.current?.hold.release();
      focusHold.current = undefined;
      replacingPaint.current?.();
      const active = preservingPaint.current;
      preservingPaint.current = undefined;
      active?.cancel();
      drawing.current?.();
      cellLines.current?.stop();
      cellLines.current = undefined;
    },
    []
  );

  useLayoutEffect(() => {
    const runner = preservingPaint.current;
    if (runner !== undefined && (runner.element !== root.current || buildInSlices === undefined)) {
      preservingPaint.current = undefined;
      runner.cancel();
    }
    if (cellLines.current !== undefined && cellLines.current.element !== root.current) {
      cellLines.current.stop();
      cellLines.current = undefined;
    }
  });

  useLayoutEffect(() => {
    const mounted = root.current;
    if (mounted === null) {
      throw new Error("The Markdown element is unavailable.");
    }
    const element = mounted;
    const retained =
      buildInSlices === undefined
        ? undefined
        : {
            build: buildInSlices,
            runner: preservingPaint.current ?? new PreservingPaintRunner(element),
          };
    const runner = retained?.runner;
    preservingPaint.current = runner;
    setIsFallback(false);
    renders.current += 1;
    const render = renders.current;
    const owed = (): boolean => render !== renders.current;

    function setAnchors(anchors: PortalAnchors): void {
      setReferenceAnchors(anchors.references);
      setPictureAnchors(anchors.pictures);
      anchoredReferences.current = references;
      if (tracksDrawn.current) setDrawnReferences(references);
    }

    function markSource(shows: boolean): void {
      showsSource.current = shows;
      setIsSource(shows);
    }

    function holdTheFocus(carried: FocusedNode | undefined, acrossTasks: boolean): FocusHold {
      focusHold.current?.hold.release();
      const hold = holdFocus(element, carried, acrossTasks);
      focusHold.current = { hold };
      return hold;
    }

    function settleFocus(
      hold: FocusHold,
      anchors: PortalAnchors,
      asks: readonly AskBlockHost[]
    ): void {
      if (focusHold.current?.hold !== hold) return;
      const portals = anchors.references.length + anchors.pictures.length + asks.length > 0;
      if (hold.restore() && portals) {
        focusHold.current = { anchors, asks, hold };
        return;
      }
      hold.release();
      focusHold.current = undefined;
    }

    function showSource(carried?: FocusedNode): void {
      const hold = holdTheFocus(carried, false);
      element.replaceChildren(document.createTextNode(markdown));
      markSource(true);
      setAskHosts(NO_ASK_HOSTS);
      paragraphReads.clear();
      setParagraphHosts(NO_PARAGRAPH_HOSTS);
      const anchors = portalAnchors(
        element,
        decorate,
        framed,
        transformReferences,
        references,
        host,
        holdsTreeRow,
        { wholeText }
      );
      setAnchors(anchors);
      settleFocus(hold, anchors, NO_ASK_HOSTS);
    }

    function applyPaint(
      { engine, openMermaidFence, parsed }: MarkdownRendering,
      carried?: FocusedNode
    ): void {
      drawing.current?.();
      drawing.current = undefined;
      const replacesPending = wasPending.current;
      if (runner === undefined) wasPending.current = owed();
      const first = painted.current !== markdown || !sameDisplayTree(paintedTree.current, tree);
      let focus: FocusHold | undefined;
      let releaseTheirPlace: (() => void) | undefined;
      const releasePlace = (): void => {
        const release = releaseTheirPlace;
        releaseTheirPlace = undefined;
        release?.();
      };
      const settlePending = (): boolean => {
        if (releaseTheirPlace !== undefined) {
          queueMicrotask(releasePlace);
        }
        const pending = owed();
        if (runner !== undefined) wasPending.current = pending;
        setIsPending(pending);
        return pending;
      };
      const notifyRendered = (): void => {
        if (replacesPending) {
          for (const listener of [...latePaintListeners]) {
            if (runner !== undefined && preservingPaint.current !== runner) return;
            listener(element);
          }
        }
        if (runner === undefined || preservingPaint.current === runner) {
          onRenderedRef.current?.(!owed());
        }
      };
      if (engine === undefined || parsed === undefined) {
        painted.current = undefined;
        paintedTree.current = undefined;
        blockPaint.current = undefined;
        setIsFallback(true);
        settlePending();
        showSource(carried);
        notifyRendered();
        return;
      }
      setIsFallback(false);
      const beforeAttach = (body: ParentNode): void => {
        if (localizeAgentTimestamps) drawAgentTimestamps(body);
        drawDateMentions(body);
        if (references === undefined) prepareDraftMarkdown(body);
      };
      const askDocument = references === undefined || Card === undefined ? undefined : parsed;
      const paintHeld = heldForPaint.current;
      const paintEngine = paintHeld ? { ...engine, serializer: engine.heldSerializer } : engine;
      const paragraphsOf = (root: HTMLElement): readonly StandaloneParagraphHost[] =>
        classifyParagraph === undefined
          ? NO_PARAGRAPH_HOSTS
          : collectParagraphHosts(root, parsed, classifyParagraph, tree !== undefined);
      const finish = (prepared?: PreparedPaint, openFence = openMermaidFence): void => {
        markSource(false);
        settlePending();
        const asks =
          prepared?.asks ??
          (askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(element, askDocument));
        const paragraphs = prepared?.paragraphs ?? paragraphsOf(element);
        for (const { element, ordinal, paragraph } of paragraphs) {
          const label = `${paragraph.kind}-${ordinal}`;
          if (element.dataset.standaloneParagraph !== label) {
            element.dataset.standaloneParagraph = label;
          }
        }
        if (classifyParagraph === undefined) {
          paragraphReads.clear();
          setParagraphHosts(NO_PARAGRAPH_HOSTS);
        } else {
          setParagraphHosts(paragraphReads.draw(element, paragraphs));
        }
        const anchors =
          prepared ??
          portalAnchors(
            element,
            decorate,
            framed,
            transformReferences,
            references,
            host,
            holdsTreeRow
          );
        setAskHosts(asks);
        setAnchors(anchors);
        let stopDecorations: (() => void) | undefined;
        startDecorations.current = () => {
          if (stopDecorations !== undefined) return;
          if (paintHeld) releaseHeldImages(element);
          const stopHighlighting = drawCodeHighlights(element);
          const stopSnippets = drawGitHubSnippets(element);
          const stopDiagrams = drawMermaidDiagrams(
            element,
            parsed,
            markdown,
            (source) => engine.parse(source, softBreaks, rawHtml),
            openFence
          );
          stopDecorations = () => {
            stopHighlighting();
            stopSnippets();
            stopDiagrams();
          };
        };
        if (!heldForPaint.current) startDecorations.current();
        if (cellLines.current === undefined && element.querySelector("table") !== null) {
          cellLines.current = { element, stop: drawCellLineWidths(element) };
        }
        drawing.current = () => {
          startDecorations.current = undefined;
          stopDecorations?.();
        };
        if (focus !== undefined) settleFocus(focus, anchors, asks);
        notifyRendered();
      };
      const layoutBatch = (): void => {
        if (element.closest(`[${OUTLINE_HIDDEN_ATTR}]`) === null) element.getBoundingClientRect();
      };
      if (retained === undefined) {
        blockPaint.current = undefined;
        const replaceInSlices =
          first && paintInSlices !== undefined && paintsAcrossTasks(parsed)
            ? paintInSlices
            : undefined;
        const hold = holdTheFocus(carried, replaceInSlices !== undefined);
        focus = hold;
        if ((replacesPending || replaceInSlices !== undefined) && keepsTheirPlace.current) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        if (replaceInSlices === undefined) {
          paint(element, parsed, paintEngine, taskComments, beforeAttach);
          painted.current = markdown;
          paintedTree.current = tree;
          finish();
          return;
        }
        setIsPending(true);
        const restoresSource = showsSource.current;
        let running = true;
        const letGo = (): void => {
          hold.release();
          if (focusHold.current?.hold === hold) focusHold.current = undefined;
        };
        const fail = (): void => {
          replacingPaint.current = undefined;
          try {
            hold.restore();
            if (running) markSource(restoresSource);
            if (!settlePending()) onPaintFailedRef.current?.();
          } finally {
            letGo();
          }
        };
        const stop = paintAcrossTasks(
          replaceInSlices(element, parsed, paintEngine, taskComments, beforeAttach),
          () => {
            markSource(false);
            layoutBatch();
          },
          () => {
            running = false;
            replacingPaint.current = undefined;
            painted.current = markdown;
            paintedTree.current = tree;
            finish();
          },
          hold.sample,
          fail
        );
        if (running) {
          replacingPaint.current = () => {
            try {
              hold.sample();
              stop();
              const unmatched = hold.restore() ? hold.focused() : undefined;
              releasePlace();
              markSource(restoresSource);
              return unmatched;
            } finally {
              letGo();
            }
          };
        }
        return;
      }

      const previous = blockPaint.current?.element === element ? blockPaint.current : undefined;
      const large = paintsAcrossTasks(parsed);
      const inSlices = (previous === undefined || first) && (large || previous?.large === true);
      let reconciling = false;
      const fromMarkdown = tree === undefined;
      const slices = (function* (): Generator<SliceYield> {
        if ((replacesPending || inSlices) && keepsTheirPlace.current) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        const openFence =
          openMermaidFence ??
          endsInOpenMermaidFence(parsed, markdown, (source) =>
            engine.parse(source, softBreaks, rawHtml)
          );
        const draft = inSlices
          ? yield* retained.build(parsed, paintEngine, taskComments)
          : document.createElement("div");
        if (!inSlices) paint(draft, parsed, paintEngine, taskComments);
        beforeAttach?.(draft);
        const prepared = {
          asks: askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(draft, askDocument),
          paragraphs: paragraphsOf(draft),
          ...portalAnchors(
            draft,
            decorate,
            framed,
            transformReferences,
            references,
            host,
            holdsTreeRow
          ),
        };
        const outlets = paintOutlets(prepared);
        yield;
        reconciling = true;
        markSource(false);
        const kept = yield* engine.reconcile(
          element,
          draft,
          previous?.outlets,
          outlets,
          openFence ? lastMermaidCodeBlock(draft) : undefined,
          inSlices ? ATTACH_BATCH : Infinity,
          fromMarkdown && previous?.fromMarkdown === true
        );
        const { outlets: liveOutlets, paint: bound } = bindPaint(prepared, outlets, kept);
        blockPaint.current = { element, fromMarkdown, large, outlets: liveOutlets };
        painted.current = markdown;
        paintedTree.current = tree;
        reconciling = false;
        finish(bound, openFence);
      })();
      const abandon = (failed: boolean, queued: boolean): void => {
        try {
          releasePlace();
        } finally {
          if (failed && preservingPaint.current === runner) {
            try {
              const pending = settlePending();
              if (reconciling) {
                blockPaint.current = undefined;
                painted.current = undefined;
                paintedTree.current = undefined;
                setIsFallback(!pending);
                showSource();
              }
            } finally {
              if (!queued) onPaintFailedRef.current?.();
            }
          }
        }
      };
      if (inSlices) setIsPending(true);
      retained.runner.start({ slices, inSlices, afterPageBatch: layoutBatch, abandon });
    }

    const cancelRender = renderWithEngine(
      markdown,
      tree,
      softBreaks,
      rawHtml,
      (answer) => {
        if (
          root.current !== element ||
          (runner !== undefined && preservingPaint.current !== runner) ||
          render < readyRender.current
        ) {
          return;
        }
        if (answer.pending) {
          setIsPending(true);
          wasPending.current = true;
          const hasPaint =
            painted.current !== undefined &&
            (runner === undefined || blockPaint.current?.element === element);
          if (hasPaint || replacingPaint.current !== undefined || runner?.busy === true) {
            return;
          }
          showSource();
          return;
        }
        readyRender.current = render;
        const carried = replacingPaint.current?.();
        replacingPaint.current = undefined;
        if (runner === undefined) applyPaint(answer, carried);
        else runner.accept(() => applyPaint(answer));
      },
      { keepAPostedParse: true, slot: answerSlot.current }
    );
    return cancelRender;
  }, [
    Card,
    buildInSlices,
    classifyParagraph,
    decorate,
    framed,
    holdsTreeRow,
    host,
    localizeAgentTimestamps,
    markdown,
    paint,
    paintInSlices,
    paragraphReads,
    rawHtml,
    references,
    root,
    softBreaks,
    taskComments,
    transformReferences,
    tree,
    wholeText,
  ]);

  useLayoutEffect(() => {
    if (!held) startDecorations.current?.();
  }, [held]);

  useLayoutEffect(() => {
    if (tracksDrawnReferences) setDrawnReferences(anchoredReferences.current);
  }, [tracksDrawnReferences]);

  useLayoutEffect(() => {
    const element = root.current;
    if (element === null) return;
    return registerBodyReferences(element, referenceAnchors);
  }, [referenceAnchors, root]);

  useLayoutEffect(() => {
    const owed = focusHold.current;
    if (
      owed?.anchors?.references !== referenceAnchors ||
      owed.anchors.pictures !== pictureAnchors ||
      owed.asks !== askHosts
    ) {
      return;
    }
    focusHold.current = undefined;
    owed.hold.restore();
    owed.hold.release();
  }, [askHosts, pictureAnchors, referenceAnchors]);

  return {
    drawnReferences,
    isFallback,
    isPending,
    isSource,
    portals: {
      ...useHeldMarkdown(referenceAnchors, pictureAnchors),
      asks: askHosts,
      Card,
      paragraphs: paragraphHosts,
      pictureVariant: pictures,
      preserving,
    },
  };
}

export function MarkdownPortals({
  asks,
  Card,
  paragraphs,
  pictures,
  pictureVariant,
  preserving,
  references,
}: PortalledParts): ReactNode {
  return (
    <>
      {references.map(
        ({ address, anchor, host, holdsPicture, key, marked, reads, route, text, wordsKept }) =>
          createPortal(
            <RefLink
              address={address}
              anchor={anchor}
              holdsPicture={holdsPicture}
              marked={marked}
              reads={reads}
              route={route}
              text={text}
              wordsKept={wordsKept}
            />,
            host,
            preserving ? `ref-${portalKey(host)}` : key
          )
      )}
      {pictures.map((picture) =>
        createPortal(
          picture.route === undefined ? (
            <FramedPicture
              caption={picture.caption}
              linked={picture.linked}
              linkRoute={picture.linkRoute}
              src={picture.src}
            />
          ) : (
            <DispatchPicture
              caption={picture.caption}
              linked={picture.linked}
              linkRoute={picture.linkRoute}
              route={picture.route}
              variant={pictureVariant}
            />
          ),
          picture.anchor,
          preserving ? `picture-${portalKey(picture.anchor)}` : picture.key
        )
      )}
      {Card === undefined
        ? null
        : asks.map((host) => (
            <Card host={host} key={preserving ? portalKey(host.header) : host.key} />
          ))}
      {paragraphs.map(({ element, ordinal, paragraph, readAfter }) =>
        createPortal(
          paragraph.children(ordinal, readAfter),
          element,
          `paragraph-${portalKey(element)}`
        )
      )}
    </>
  );
}
