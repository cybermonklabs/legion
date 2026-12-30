import {
  carryCellLineWidths,
  drawCellLineWidths,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal, flushSync } from "react-dom";

import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { keepTheReadersPlace } from "../doc/readers-place";
import {
  type AskBlockHost,
  applyAskBlockShell,
  askShellSlots,
  TYPED_BLOCK_TYPE_ATTRIBUTE,
} from "../doc/typed-block-drawing";
import { drawCodeHighlights } from "./code-highlighting";
import type { TextExtent } from "./code-ranges";
import { registerBodyReferences } from "./copy-references";
import { collectPictureAnchors, DispatchPicture, type PictureAnchor } from "./DispatchPicture";
import { drawGitHubSnippets } from "./github-snippets";
import { releaseHeldImages, useHeldMarkdown } from "./held-markdown";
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
  holdMermaidDrawings,
  lastMermaidCodeBlock,
} from "./mermaid-diagrams";
import {
  collectReferenceAnchors,
  linkifyDispatchRefs,
  type ReferenceAnchor,
  type ReferenceLinking,
  RefLink,
} from "./RefLink";
import {
  leadsWithWholeHolder,
  nodeCount,
  opensForAttach,
  type PaintOutlet,
  type PaintOutlets,
  reconcileMarkdown,
  rememberAs,
  rememberSubtree,
  type SliceYield,
} from "./reconcile-markdown";
import { hostLinksReferences, type ReferenceHost, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { buildDispatchReference } from "./routes";
import type { TaskCommentScope } from "./task-comments";
import { sameDisplayTree } from "./tree-fragment";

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
  beforeAttach?: BeforeMarkdownAttach,
  identifier?: string
) => void;

export interface RenderedMarkdown {
  drawnReferences: ReferenceLinking | undefined;
  isFallback: boolean;
  isPending: boolean;
  isSource: boolean;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  portals: ReactNode;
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
  identifier: string | undefined,
  prepare: (built: HTMLElement) => PaintOutlets
) => Generator<SliceYield>;

type BuildMarkdownInSlices = (
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  identifier: string | undefined
) => Generator<undefined, HTMLElement>;

type PaintYield = SliceYield | Promise<unknown>;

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

function holdsTable(parsed: ProseMirrorNode): boolean {
  let found = false;
  parsed.descendants((node) => {
    if (node.type.name === "table") found = true;
    return !found && !node.isTextblock;
  });
  return found;
}

function paintSlice(
  slices: Generator<PaintYield>,
  afterPageBatch: () => void,
  cancelled?: () => boolean
): boolean | Promise<unknown> {
  const until = performance.now() + SLICE_MS;
  do {
    const piece = slices.next();
    if (piece.done || cancelled?.()) return true;
    if (piece.value === "page") {
      afterPageBatch();
      break;
    }
    if (piece.value !== undefined) return piece.value;
  } while (performance.now() < until);
  return false;
}

function paintAcrossTasks(
  slices: Generator<PaintYield>,
  afterPageBatch: () => void,
  onComplete: () => void
): () => void {
  let timer: number | undefined;
  let stopped = false;
  let stepping = false;
  const nextSlice = (): void => {
    let done: boolean | Promise<unknown>;
    stepping = true;
    try {
      done = paintSlice(slices, afterPageBatch, () => stopped);
    } finally {
      stepping = false;
    }
    if (stopped) {
      slices.return(undefined);
      return;
    }
    if (done === true) {
      onComplete();
      return;
    }
    if (done === false) {
      timer = window.setTimeout(nextSlice, 0);
      return;
    }
    const resume = (): void => {
      if (!stopped) timer = window.setTimeout(nextSlice, 0);
    };
    void done.then(resume, resume);
  };
  nextSlice();
  return () => {
    stopped = true;
    window.clearTimeout(timer);
    if (!stepping) slices.return(undefined);
  };
}

export type RenderedMarkdownOptions = {
  pictures?: "block" | "inline";
  decorate?: DecorateMarkdown;
  keepsPlace?: boolean;
  transformReferences?: TransformReferenceAnchors;
  onRendered?: (current: boolean) => void;
  inboxOpenTiming?: string | undefined;
  inInboxScope?: boolean;
  onPaintFailed?: () => void;
  tracksDrawnReferences?: boolean;
  softBreaks?: SoftBreaks;
  rawHtml?: RawHtml;
  references?: ReferenceLinking;
  wholeText?: boolean;
  taskComments: TaskCommentScope;
} & (
  | {
      readonly buildInSlices?: BuildMarkdownInSlices;
      readonly paintInSlices?: PaintMarkdownInSlices;
      readonly preservePaintedNodes?: false;
    }
  | {
      readonly buildInSlices: BuildMarkdownInSlices;
      readonly paintInSlices?: never;
      readonly preservePaintedNodes: true;
    }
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

function portalAnchors(
  element: HTMLElement,
  decorate: DecorateMarkdown | undefined,
  transformReferences: TransformReferenceAnchors | undefined,
  references: ReferenceLinking | undefined,
  host: ReferenceHost,
  extent?: TextExtent
): PortalAnchors {
  let found: readonly ReferenceAnchor[] = NO_ANCHORS;
  if (references !== undefined) {
    linkifyDispatchRefs(element, references, extent);
    found = collectReferenceAnchors(element);
  }
  const live = hostLinksReferences(host) ? found : inertLinks(element, found);
  const drawn = transformReferences?.(element, live) ?? live;
  decorate?.(element);
  const placeholders = collectPictureAnchors(element);
  return {
    pictures: placeholders.length === 0 ? NO_PICTURES : placeholders,
    references: drawn.length === 0 ? NO_ANCHORS : drawn,
  };
}

interface PreparedPaint extends PortalAnchors {
  readonly asks: readonly AskBlockHost[];
}

interface PortalSet extends PreparedPaint {
  readonly inScope: boolean;
  readonly timing: string | undefined;
}

function sameEntries<T>(a: readonly T[], b: readonly T[]): boolean {
  return a.length === b.length && a.every((entry, at) => entry === b[at]);
}

const DECODE_WAIT_MS = 1_000;

function decodeLoadedPictures(
  shown: readonly PictureAnchor[],
  next: readonly PictureAnchor[]
): Promise<unknown> | undefined {
  const decodes: Promise<void>[] = [];
  for (const [at, { anchor }] of next.entries()) {
    const loaded = shown[at]?.anchor.querySelector("img");
    const image = anchor.querySelector("img");
    if (loaded?.complete === true && loaded.naturalWidth > 0 && image !== null) {
      decodes.push(image.decode());
    }
  }
  if (decodes.length === 0) return undefined;
  const bound = Promise.withResolvers<void>();
  const timer = window.setTimeout(bound.resolve, DECODE_WAIT_MS);
  return Promise.race([Promise.allSettled(decodes), bound.promise]).finally(() =>
    window.clearTimeout(timer)
  );
}

const PAINTED_SCROLLERS = "pre, table, .dispatch-mermaid-preview";

function paintedScrollers(block: Node): Element[] {
  if (!(block instanceof Element)) return [];
  return [
    ...(block.matches(PAINTED_SCROLLERS) ? [block] : []),
    ...block.querySelectorAll(PAINTED_SCROLLERS),
  ];
}

function keepSidewaysOffsets(prior: Node, next: Node): void {
  const offsets = paintedScrollers(prior).map((scroller) => scroller.scrollLeft);
  for (const [at, scroller] of paintedScrollers(next).entries()) {
    const offset = offsets[at] ?? 0;
    if (offset !== 0) scroller.scrollLeft = offset;
  }
}

function holdSidewaysOffsets(block: Node): () => void {
  const held = paintedScrollers(block).flatMap((scroller) => {
    const offset = scroller.scrollLeft;
    return offset === 0 ? [] : [{ offset, scroller }];
  });
  return () => {
    for (const { offset, scroller } of held) scroller.scrollLeft = offset;
  };
}

function takeAttributes(shell: Element, built: Element): () => void {
  const attributesOf = (block: Element) =>
    Array.from(block.attributes, ({ name, value }) => ({ name, value })).filter(
      ({ name }) => name !== "elementtiming"
    );
  const own = attributesOf(shell);
  const set = (attributes: readonly { name: string; value: string }[]): void => {
    for (const name of shell.getAttributeNames()) {
      if (name !== "elementtiming" && !attributes.some((attribute) => attribute.name === name)) {
        shell.removeAttribute(name);
      }
    }
    for (const { name, value } of attributes) {
      if (shell.getAttribute(name) !== value) shell.setAttribute(name, value);
    }
  };
  set(attributesOf(built));
  return () => set(own);
}

function* swapInBlocks(
  element: HTMLElement,
  built: HTMLElement,
  outlets: ReadonlyMap<HTMLElement, PaintOutlet>
): Generator<SliceYield> {
  const undo: (() => void)[] = [];
  const batch = { left: ATTACH_BATCH };
  const opensInSwap = (node: Node): node is HTMLElement =>
    node instanceof HTMLElement && !outlets.has(node) && opensForAttach(node);
  function* swap(
    parent: Node,
    old: readonly ChildNode[],
    fresh: readonly ChildNode[],
    beforePage: () => void,
    intoEmptyShell = false
  ): Generator<SliceYield> {
    for (let at = 0; at < Math.max(old.length, fresh.length); at += 1) {
      const prior = old[at];
      const next = fresh[at];
      const leading = intoEmptyShell && at === 0;
      let filled = false;
      if (next !== undefined) {
        const before = prior?.parentNode === parent ? prior : null;
        const size = nodeCount(next, ATTACH_BATCH + 1);
        const opens = size > ATTACH_BATCH && opensInSwap(next);
        const inPlace =
          opens &&
          prior instanceof Element &&
          prior.parentNode === parent &&
          prior.nodeName === next.nodeName &&
          !next.matches(PAINTED_SCROLLERS);
        if (inPlace) {
          undo.push(takeAttributes(prior, next));
          undo.push(rememberAs(prior, next));
          yield* swap(prior, [...prior.childNodes], [...next.childNodes], beforePage);
          filled = true;
        } else if (opens) {
          if (
            !leading &&
            batch.left < ATTACH_BATCH &&
            leadsWithWholeHolder(next, ATTACH_BATCH, opensInSwap)
          ) {
            batch.left = ATTACH_BATCH;
            beforePage();
            yield "page";
          }
          const scroller =
            prior instanceof Element && prior.matches(PAINTED_SCROLLERS) ? prior : undefined;
          const offset = scroller?.scrollLeft ?? 0;
          const children = [...next.childNodes];
          next.replaceChildren();
          parent.insertBefore(next, before);
          undo.push(() => next.remove());
          if (scroller !== undefined && offset !== 0) {
            undo.push(() => {
              scroller.scrollLeft = offset;
            });
          }
          batch.left -= 1;
          yield* swap(
            next,
            prior?.nodeName === next.nodeName ? [...prior.childNodes] : [],
            children,
            offset === 0
              ? beforePage
              : () => {
                  beforePage();
                  next.scrollLeft = offset;
                },
            true
          );
          if (offset !== 0) next.scrollLeft = offset;
        } else {
          if (!leading && size > ATTACH_BATCH && batch.left < ATTACH_BATCH) {
            batch.left = ATTACH_BATCH;
            beforePage();
            yield "page";
          }
          if (prior !== undefined) carryCellLineWidths(prior, next);
          parent.insertBefore(next, before);
          undo.push(() => next.remove());
          batch.left -= size;
          if (prior !== undefined) keepSidewaysOffsets(prior, next);
        }
      }
      if (prior !== undefined && !filled && prior.parentNode !== null) {
        let gone: ChildNode = prior;
        while (
          gone.parentNode instanceof Element &&
          gone.parentNode !== element &&
          gone.parentNode.isConnected &&
          gone.parentNode.childNodes.length === 1
        ) {
          gone = gone.parentNode;
        }
        const from = gone.parentNode;
        const after = gone.nextSibling;
        const giveBack = holdSidewaysOffsets(gone);
        gone.remove();
        undo.push(() => {
          from?.insertBefore(gone, after);
          giveBack();
        });
      }
      if (batch.left <= 0) {
        batch.left = ATTACH_BATCH;
        beforePage();
        yield "page";
      }
    }
  }
  let landed = false;
  try {
    yield* swap(element, [...element.childNodes], [...built.childNodes], () => {});
    landed = true;
  } finally {
    if (!landed) for (let at = undo.length - 1; at >= 0; at -= 1) undo[at]();
  }
}

function paintOutlets({
  references,
  pictures,
  asks,
}: PreparedPaint): Map<HTMLElement, PaintOutlet> {
  const outlets = new Map<HTMLElement, PaintOutlet>();
  for (const { anchor, host, route, text, marked, reads, address } of references) {
    outlets.set(anchor, {
      opaque: anchor === host,
      reference: {
        address: buildDispatchReference(route),
        words: JSON.stringify([text, marked, reads, address]),
      },
    });
    if (anchor !== host) outlets.set(host, { opaque: true });
  }
  for (const { anchor } of pictures) outlets.set(anchor, { opaque: true });
  for (const { header, footer } of asks) {
    outlets.set(header, { opaque: true });
    outlets.set(footer, { opaque: true });
  }
  return outlets;
}

const portalKeys = new WeakMap<HTMLElement, number>();
let nextPortalKey = 0;

function portalKey(element: HTMLElement): number {
  let key = portalKeys.get(element);
  if (key === undefined) {
    key = nextPortalKey++;
    portalKeys.set(element, key);
  }
  return key;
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
  readonly slices: Generator<PaintYield>;
  readonly inSlices: boolean;
  readonly afterPageBatch: () => void;
  readonly taskEnded?: () => void;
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

    let done: boolean | Promise<unknown>;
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
    if (done !== true) {
      job.taskEnded?.();
      if (this.job !== job) return;
    }
    if (done instanceof Promise) {
      const resume = (): void => {
        if (this.job === job) this.timer = window.setTimeout(this.advance, 0);
      };
      void done.then(resume, resume);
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
    decorate,
    keepsPlace = true,
    onRendered,
    inboxOpenTiming,
    inInboxScope = false,
    onPaintFailed,
    paintInSlices,
    buildInSlices,
    preservePaintedNodes = false,
    rawHtml = "refuse",
    references,
    softBreaks = "space",
    wholeText = false,
    tracksDrawnReferences = false,
    taskComments,
    transformReferences,
  }: RenderedMarkdownOptions
): RenderedMarkdown {
  const previousTree = useRef(incomingTree);
  const tree = useMemo(
    () =>
      sameDisplayTree(previousTree.current, incomingTree) ? previousTree.current : incomingTree,
    [incomingTree]
  );
  useLayoutEffect(() => {
    previousTree.current = tree;
  }, [tree]);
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
  const [portalTiming, setPortalTiming] = useState<string | undefined>(undefined);
  const [portalInScope, setPortalInScope] = useState(false);
  const [staged, setStaged] = useState<PortalSet | undefined>(undefined);
  const [isFallback, setIsFallback] = useState(false);
  const [isPending, setIsPending] = useState(false);
  const [isSource, setIsSource] = useState(false);
  const showsSource = useRef(false);
  const painted = useRef<string | undefined>(undefined);
  const paintedTree = useRef<DisplayTree | undefined>(undefined);
  const shownTiming = useRef<string | undefined>(undefined);
  const shownPictures = useRef<readonly PictureAnchor[]>(NO_PICTURES);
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
  const inCommit = useRef(false);

  const renders = useRef(0);
  const readyRender = useRef(0);
  const replacingPaint = useRef<(() => void) | undefined>(undefined);
  const answerSlot = useRef<AnswerSlot>({});
  const preservingPaint = useRef<PreservingPaintRunner | undefined>(undefined);
  const drawing = useRef<(() => void) | undefined>(undefined);
  const heldDiagrams = useRef<(() => void) | undefined>(undefined);
  const cellLines = useRef<CellLineWatch | undefined>(undefined);

  useLayoutEffect(
    () => () => {
      replacingPaint.current?.();
      const active = preservingPaint.current;
      preservingPaint.current = undefined;
      active?.cancel();
      drawing.current?.();
      heldDiagrams.current?.();
      cellLines.current?.stop();
      cellLines.current = undefined;
    },
    []
  );

  useLayoutEffect(() => {
    const runner = preservingPaint.current;
    if (runner !== undefined && (runner.element !== root.current || !preservePaintedNodes)) {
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
      preservePaintedNodes && buildInSlices !== undefined
        ? {
            build: buildInSlices,
            runner: preservingPaint.current ?? new PreservingPaintRunner(element),
          }
        : undefined;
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

    function setStagedNow(portals: PortalSet | undefined): void {
      if (inCommit.current) setStaged(portals);
      else flushSync(() => setStaged(portals));
    }

    function stage(prepared: PreparedPaint): void {
      const { asks, pictures, references } = prepared;
      if (asks.length === 0 && pictures.length === 0 && references.length === 0) return;
      setStagedNow({ ...prepared, inScope: inInboxScope, timing: inboxOpenTiming });
    }

    function land(drawn: PreparedPaint): void {
      setAskHosts(drawn.asks);
      setAnchors(drawn);
      setPortalTiming(inboxOpenTiming);
      setPortalInScope(inInboxScope);
      setStaged(undefined);
      shownTiming.current = inboxOpenTiming;
      shownPictures.current = drawn.pictures;
    }

    function markSource(shows: boolean): void {
      showsSource.current = shows;
      setIsSource(shows);
    }

    function showSource(): void {
      const draft = document.createElement("div");
      if (!inInboxScope) {
        draft.textContent = markdown;
      } else {
        const source = document.createElement(element.localName);
        source.setAttribute("data-markdown-source", "");
        if (inboxOpenTiming !== undefined) source.setAttribute("elementtiming", inboxOpenTiming);
        source.textContent = markdown;
        draft.append(source);
      }
      const shown = {
        asks: NO_ASK_HOSTS,
        ...portalAnchors(draft, decorate, transformReferences, references, host, { wholeText }),
      };
      stage(shown);
      element.replaceChildren(...draft.childNodes);
      land(shown);
      markSource(true);
    }

    function applyPaint({ engine, openMermaidFence, parsed }: MarkdownRendering): void {
      if (
        inboxOpenTiming !== undefined &&
        painted.current !== undefined &&
        shownTiming.current !== inboxOpenTiming
      ) {
        heldDiagrams.current ??= holdMermaidDrawings(element);
      }
      drawing.current?.();
      drawing.current = undefined;
      const releaseDiagrams = (): void => {
        const release = heldDiagrams.current;
        heldDiagrams.current = undefined;
        release?.();
      };
      const replacesPending = wasPending.current;
      if (runner === undefined) wasPending.current = owed();
      const first = painted.current !== markdown || !sameDisplayTree(paintedTree.current, tree);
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
        if (inCommit.current) setIsPending(pending);
        else flushSync(() => setIsPending(pending));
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
        releaseDiagrams();
        painted.current = undefined;
        paintedTree.current = undefined;
        blockPaint.current = undefined;
        setIsFallback(true);
        settlePending();
        showSource();
        notifyRendered();
        return;
      }
      setIsFallback(false);
      const drawCellLines = (): void => {
        if (cellLines.current === undefined) {
          cellLines.current = { element, stop: drawCellLineWidths(element) };
        }
      };
      if (inboxOpenTiming !== undefined && holdsTable(parsed)) drawCellLines();
      const beforeAttach = references === undefined ? prepareDraftMarkdown : undefined;
      const askDocument = references === undefined || Card === undefined ? undefined : parsed;
      const reparse = (source: string) => engine.parse(source, softBreaks, rawHtml);
      const paintHeld = heldForPaint.current;
      const paintEngine = paintHeld ? { ...engine, serializer: engine.heldSerializer } : engine;
      const readyPortals = (draft: HTMLElement): PreparedPaint => {
        return {
          asks: askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(draft, askDocument),
          ...portalAnchors(draft, decorate, transformReferences, references, host),
        };
      };
      const prepare = (draft: HTMLElement): PreparedPaint => {
        const prepared = readyPortals(draft);
        stage(prepared);
        return prepared;
      };
      const drawAddOns = (target: HTMLElement, openFence: boolean | undefined): (() => void) => {
        const stopHighlighting = drawCodeHighlights(target);
        const stopSnippets = drawGitHubSnippets(target);
        const stopDiagrams = drawMermaidDiagrams(target, parsed, markdown, reparse, openFence);
        return () => {
          stopHighlighting();
          stopSnippets();
          stopDiagrams();
        };
      };
      const finish = (prepared: PreparedPaint, openFence = openMermaidFence): void => {
        markSource(false);
        settlePending();
        land(prepared);
        let stopDecorations: (() => void) | undefined;
        startDecorations.current = () => {
          if (stopDecorations !== undefined) return;
          if (paintHeld) releaseHeldImages(element);
          stopDecorations = drawAddOns(element, openFence);
        };
        if (!heldForPaint.current) startDecorations.current();
        drawing.current = () => {
          startDecorations.current = undefined;
          stopDecorations?.();
        };
        releaseDiagrams();
        if (element.querySelector("table") !== null) drawCellLines();
        notifyRendered();
      };
      const layoutBatch = (): void => {
        if (element.closest(`[${OUTLINE_HIDDEN_ATTR}]`) === null) element.getBoundingClientRect();
      };

      if (
        inboxOpenTiming !== undefined &&
        buildInSlices !== undefined &&
        painted.current !== undefined &&
        shownTiming.current !== inboxOpenTiming
      ) {
        releaseTheirPlace = keepTheReadersPlace(element);
        setIsPending(true);
        const openFence = openMermaidFence ?? endsInOpenMermaidFence(parsed, markdown, reparse);
        let rebuilt: PreparedPaint | undefined;
        const landRebuilt = (drawn: PreparedPaint): void => {
          painted.current = markdown;
          paintedTree.current = tree;
          finish(drawn, openFence);
        };
        const rebuild = (function* (): Generator<PaintYield> {
          let outlets: PaintOutlets;
          try {
            const built = yield* buildInSlices(parsed, paintEngine, taskComments, inboxOpenTiming);
            beforeAttach?.(built);
            rebuilt = readyPortals(built);
            if (retained !== undefined) rememberSubtree(built);
            stage(rebuilt);
            yield "page";
            if (!paintHeld) drawAddOns(built, openFence)();
            const decoding = decodeLoadedPictures(shownPictures.current, rebuilt.pictures);
            if (decoding !== undefined) yield decoding;
            outlets = paintOutlets(rebuilt);
            yield* swapInBlocks(element, built, outlets);
          } catch (error) {
            releaseDiagrams();
            setStaged(undefined);
            settlePending();
            throw error;
          }
          if (retained !== undefined) {
            blockPaint.current = {
              element,
              fromMarkdown: tree === undefined,
              large: paintsAcrossTasks(parsed),
              outlets,
            };
            landRebuilt(rebuilt);
          }
        })();
        if (retained !== undefined) {
          retained.runner.start({
            slices: rebuild,
            inSlices: true,
            afterPageBatch: layoutBatch,
            abandon: () => {
              releasePlace();
              setStaged(undefined);
            },
          });
          return;
        }
        let running = true;
        const stop = paintAcrossTasks(rebuild, layoutBatch, () => {
          running = false;
          replacingPaint.current = undefined;
          if (rebuilt === undefined) throw new Error("A swap landed a body it never prepared.");
          blockPaint.current = undefined;
          landRebuilt(rebuilt);
        });
        if (running) {
          replacingPaint.current = () => {
            stop();
            releasePlace();
            setStaged(undefined);
          };
        }
        return;
      }

      if (retained === undefined) {
        blockPaint.current = undefined;
        const replaceInSlices =
          first && paintInSlices !== undefined && paintsAcrossTasks(parsed)
            ? paintInSlices
            : undefined;
        if ((replacesPending || replaceInSlices !== undefined) && keepsTheirPlace.current) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        if (replaceInSlices === undefined) {
          const draft = document.createElement("div");
          paint(draft, parsed, paintEngine, taskComments, beforeAttach, inboxOpenTiming);
          const prepared = prepare(draft);
          element.replaceChildren(...draft.childNodes);
          painted.current = markdown;
          paintedTree.current = tree;
          finish(prepared);
          return;
        }
        setIsPending(true);
        let prepared: PreparedPaint | undefined;
        const restoresSource = showsSource.current;
        let running = true;
        const stop = paintAcrossTasks(
          replaceInSlices(element, parsed, paintEngine, taskComments, inboxOpenTiming, (built) => {
            beforeAttach?.(built);
            prepared = prepare(built);
            return paintOutlets(prepared);
          }),
          () => {
            markSource(false);
            layoutBatch();
          },
          () => {
            running = false;
            replacingPaint.current = undefined;
            if (prepared === undefined) throw new Error("A sliced paint never prepared its body.");
            painted.current = markdown;
            paintedTree.current = tree;
            finish(prepared);
          }
        );
        if (running) {
          replacingPaint.current = () => {
            stop();
            releasePlace();
            setStaged(undefined);
            markSource(restoresSource);
          };
        }
        return;
      }

      const previous = blockPaint.current?.element === element ? blockPaint.current : undefined;
      const large = paintsAcrossTasks(parsed);
      const inSlices = (previous === undefined || first) && (large || previous?.large === true);
      let reconciling = false;
      const fromMarkdown = tree === undefined;
      let drafted: PreparedPaint | undefined;
      let onPage: PreparedPaint = {
        asks: NO_ASK_HOSTS,
        pictures: NO_PICTURES,
        references: NO_ANCHORS,
      };
      const stageAttached = (): void => {
        if (drafted === undefined) return;
        const attached: PreparedPaint = {
          asks: drafted.asks.filter(
            ({ footer, header }) => element.contains(header) && element.contains(footer)
          ),
          pictures: drafted.pictures.filter(({ anchor }) => element.contains(anchor)),
          references: drafted.references.filter(({ host }) => element.contains(host)),
        };
        if (
          sameEntries(attached.asks, onPage.asks) &&
          sameEntries(attached.pictures, onPage.pictures) &&
          sameEntries(attached.references, onPage.references)
        ) {
          return;
        }
        onPage = attached;
        if (attached.asks.length + attached.pictures.length + attached.references.length === 0) {
          setStagedNow(undefined);
        } else {
          stage(attached);
        }
      };
      const slices = (function* (): Generator<SliceYield> {
        if ((replacesPending || inSlices) && keepsTheirPlace.current) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        const openFence = openMermaidFence ?? endsInOpenMermaidFence(parsed, markdown, reparse);
        const draft = inSlices
          ? yield* retained.build(parsed, paintEngine, taskComments, inboxOpenTiming)
          : document.createElement("div");
        if (!inSlices) paint(draft, parsed, paintEngine, taskComments, undefined, inboxOpenTiming);
        beforeAttach?.(draft);
        const prepared = readyPortals(draft);
        drafted = prepared;
        const outlets = paintOutlets(prepared);
        yield;
        reconciling = true;
        markSource(false);
        const kept = yield* reconcileMarkdown(
          element,
          draft,
          previous?.outlets,
          outlets,
          openFence ? lastMermaidCodeBlock(draft) : undefined,
          inSlices ? ATTACH_BATCH : Infinity,
          fromMarkdown && previous?.fromMarkdown === true
        );
        stageAttached();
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
          setStaged(undefined);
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
      retained.runner.start({
        slices,
        inSlices,
        afterPageBatch: layoutBatch,
        taskEnded: stageAttached,
        abandon,
      });
    }

    inCommit.current = true;
    try {
      let answered = false;
      const cancel = renderWithEngine(
        markdown,
        tree,
        softBreaks,
        rawHtml,
        (answer) => {
          answered = true;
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
          replacingPaint.current?.();
          replacingPaint.current = undefined;
          if (runner === undefined) applyPaint(answer);
          else runner.accept(() => applyPaint(answer));
        },
        { keepAPostedParse: true, slot: answerSlot.current }
      );
      if (!answered && inInboxScope) setIsPending(true);
      return cancel;
    } finally {
      inCommit.current = false;
    }
  }, [
    Card,
    buildInSlices,
    decorate,
    host,
    inboxOpenTiming,
    inInboxScope,
    markdown,
    paint,
    paintInSlices,
    preservePaintedNodes,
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
    if (element === null || referenceAnchors.length === 0) {
      return;
    }
    return registerBodyReferences(element, referenceAnchors);
  }, [referenceAnchors, root]);

  const shown = useHeldMarkdown(referenceAnchors, pictureAnchors);
  const coming = useHeldMarkdown(staged?.references ?? NO_ANCHORS, staged?.pictures ?? NO_PICTURES);
  const portalsOf = (
    held: PortalAnchors,
    asks: readonly AskBlockHost[],
    timing: string | undefined,
    inScope: boolean
  ): ReactNode[] => [
    ...held.references.map(({ address, anchor, host, marked, reads, route, text, wordsKept }) =>
      createPortal(
        <RefLink
          address={address}
          anchor={anchor}
          marked={marked}
          reads={reads}
          route={route}
          text={text}
          wordsKept={wordsKept}
        />,
        host,
        `${timing ?? ""}:ref-${portalKey(host)}`
      )
    ),
    ...held.pictures.map(({ anchor, caption, route }) =>
      createPortal(
        <DispatchPicture
          caption={caption}
          inInboxScope={inScope}
          inboxOpenTiming={timing}
          route={route}
          variant={pictures}
        />,
        anchor,
        `${timing ?? ""}:picture-${portalKey(anchor)}`
      )
    ),
    ...(Card === undefined
      ? []
      : asks.map((ask) => (
          <Card host={ask} key={`${timing ?? ""}:ask-${portalKey(ask.header)}`} />
        ))),
  ];

  return {
    drawnReferences,
    isFallback,
    isPending,
    isSource,
    portals: [
      ...portalsOf(shown, askHosts, portalTiming, portalInScope),
      ...(staged === undefined
        ? []
        : portalsOf(coming, staged.asks, staged.timing, staged.inScope)),
    ],
  };
}
