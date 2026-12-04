import type { DOMSerializer, Node as ProseMirrorNode } from "prosemirror-model";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { DisplayTree } from "../../api/types";
import { keepTheReadersPlace } from "../doc/readers-place";
import { type AskBlockHost, applyAskBlockShell, askShellSlots } from "../doc/typed-block-drawing";
import { registerBodyReferences } from "./copy-references";
import { collectPictureAnchors, DispatchPicture, type PictureAnchor } from "./DispatchPicture";
import { TextAskCard } from "./markdown-cards";
import {
  type MarkdownEngine,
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
import { type PaintOutlet, type PaintOutlets, reconcileMarkdown } from "./reconcile-markdown";
import { hostLinksReferences, type ReferenceHost, useReferenceHost } from "./reference-host";
import { buildDispatchReference } from "./routes";

/** The anchor list of a body with no references: one shared value, so re-rendering such a body
 *  leaves the state untouched instead of committing a fresh empty array each time. */
const NO_ANCHORS: readonly ReferenceAnchor[] = [];
/** The same, for a body with no Dispatch pictures. */
const NO_PICTURES: readonly PictureAnchor[] = [];
/** The same, for a body with no decision card to mount. */
const NO_ASK_HOSTS: readonly AskBlockHost[] = [];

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
 * Builds the detached block paint in pieces, yielding between serialized nodes. The hook then
 * reconciles it with the live body in batches, before mounting any new portals or diagrams.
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

/**
 * Runs `slices` across tasks: each task does at most `SLICE_MS` of off-page work and ends at
 * once on a piece that reached the page (`SliceYield`), so neither the building of the 16,000
 * elements of an 8,000-item list nor the engine's styling and layout of them ever falls into one
 * task.
 *
 * Returns the cancel: it drops the queued task and closes the generator, which undoes its
 * page writes. Calling it once the last piece has landed does nothing.
 */
function paintAcrossTasks(slices: Generator<SliceYield>, afterPageBatch: () => void): () => void {
  let timer: number | undefined;
  const nextSlice = (): void => {
    const until = performance.now() + SLICE_MS;
    do {
      const piece = slices.next();
      if (piece.done) return;
      // Layout happens outside the work budget, so don't put another batch behind this one.
      if (piece.value === "page") {
        afterPageBatch();
        break;
      }
    } while (performance.now() < until);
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
   *  own reading of its source cites and what is known about it (`useTextReferences`). */
  references: ReferenceLinking;
}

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

interface PreparedPaint extends PortalAnchors {
  readonly asks: readonly AskBlockHost[];
}

/** Keep the authored shell of a reference separate from what RefLink writes on the page. */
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
        shell: anchor.cloneNode(false) as Element,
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

/** A retained outlet keeps its React component even if a new sibling changes its ordinal. */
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
  kept: ReadonlyMap<Node, Node>
): BoundPaint {
  if (kept.size === 0) return { paint, outlets };
  const bound = (built: HTMLElement): HTMLElement => {
    const existing = kept.get(built);
    return existing instanceof HTMLElement ? existing : built;
  };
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

/** Told of an element the parse worker has just formatted. */
type LatePaintListener = (element: HTMLElement) => void;

const latePaintListeners = new Set<LatePaintListener>();

/**
 * Calls `listener` with each element a body the reader was shown as pending has just been painted
 * formatted into, in the task that painted it, before the browser paints. `use-follow-latest.ts`
 * listens: the newest turn, formatting after Jump to latest placed the reader at it, is placed
 * again. Answers the unsubscribe.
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
 * resolved title.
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
 * that mounted it. Until a parse lands, `isPending` is set and the element holds the body's own
 * literal text - selectable, under nothing - unless it already holds a paint of an earlier
 * source, which it keeps instead, so a streaming turn never flips back to its source between
 * frames. Every paint, the pending one included, recomputes the ask hosts, the reference anchors
 * and the picture anchors in the same callback, so no portal is left pointing into a page that
 * has been replaced; a kept paint replaces nothing and keeps the portals it has. `onRendered`
 * fires on the paint that formats the body, never on the pending one.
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
 * second time: `ViewportAnchor` measures once per commit and `use-follow-latest.ts` places the
 * reader once. So the late paint keeps the reader's place itself, for as long as it is landing
 * - the page's own keeper and no copy of it (`features/doc/readers-place.ts`'s
 * `keepTheReadersPlace`), so a body formatting in the Inbox's reading column holds the reader
 * by scrolling that column rather than the page it does not move. It answers every batch where
 * the batch is seen and holds to wherever the reader has scrolled to meanwhile, and tells
 * `use-follow-latest.ts` about itself (`onMarkdownLatePaint`), which places the reader again
 * where Jump to latest had placed them at the turn that just formatted.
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
 * and is marked all the same. The new portals, diagrams and `onRendered` wait for the complete
 * paint. Block paints prepare their links and portal slots off the page, then patch the live
 * DOM without detaching unchanged nodes or clearing the children of retained portals. An owed
 * frame leaves that paint running; a newer answer or unmount cancels it. Cancellation undoes
 * just the mutations of that paint, restoring the last complete body in place.
 * Only the paint that first puts a given source here is built across tasks:
 * a repaint of the source the element already shows (for example, a new decision card) lands
 * in the commit that asked for it. A source that differs from the one painted is sliced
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
  const blockPaint = useRef<
    | {
        readonly element: HTMLElement;
        readonly fromMarkdown: boolean;
        readonly large: boolean;
        readonly outlets: PaintOutlets;
      }
    | undefined
  >(undefined);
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
    const cancelRender = renderWithEngine(
      markdown,
      tree,
      softBreaks,
      rawHtml,
      ({ engine, openMermaidFence, parsed, pending }) => {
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
        // Prepare only fresh DOM. In particular, the link pass empties text in portal hosts.
        const prepare = (target: HTMLElement): PreparedPaint => {
          const asks =
            engine !== undefined && parsed !== undefined && Card !== undefined
              ? collectAskHosts(target, parsed)
              : NO_ASK_HOSTS;
          return { asks, ...portalAnchors(target, decorate, references, host) };
        };
        const finish = (
          { asks, pictures: placeholders, references: anchors }: PreparedPaint,
          openFence = openMermaidFence
        ): void => {
          letTheirPlaceGo();
          setIsPending(owed());
          setAskHosts(asks);
          setReferenceAnchors(anchors);
          setPictureAnchors(placeholders);
          if (engine !== undefined && parsed !== undefined) {
            drawing.current = drawMermaidDiagrams(
              element,
              parsed,
              markdown,
              (source) => engine.parse(source, softBreaks, rawHtml),
              openFence
            );
          }
          if (replacesPending) {
            for (const listener of [...latePaintListeners]) {
              listener(element);
            }
          }
          onRenderedRef.current?.();
        };
        if (engine === undefined || parsed === undefined) {
          painted.current = undefined;
          blockPaint.current = undefined;
          setIsFallback(true);
          element.replaceChildren(document.createTextNode(markdown));
          finish(prepare(element));
          return;
        }
        // A paint of an older frame can land after a refused one, and what the element holds
        // then is formatted, whatever the frame before it was.
        setIsFallback(false);
        const previous = blockPaint.current?.element === element ? blockPaint.current : undefined;
        const large = paintInSlices !== undefined && paintsAcrossTasks(parsed);
        const inSlices =
          paintInSlices !== undefined && first && (large || previous?.large === true);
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
        if (replacesPending || inSlices) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        if (paintInSlices === undefined) {
          paint(element, parsed, engine.serializer);
          painted.current = markdown;
          finish(prepare(element));
          return;
        }

        const openFence =
          openMermaidFence ??
          endsInOpenMermaidFence(parsed, markdown, (source) =>
            engine.parse(source, softBreaks, rawHtml)
          );
        const draft = document.createElement("div");
        const build = inSlices ? paintInSlices(draft, parsed, engine) : undefined;
        if (build === undefined) paint(draft, parsed, engine.serializer);
        const fromMarkdown = tree === undefined;
        let running = true;
        function* reconcile(element: HTMLElement): Generator<SliceYield> {
          if (build !== undefined) yield* build;
          const prepared = prepare(draft);
          const outlets = paintOutlets(prepared);
          yield;
          const kept = yield* reconcileMarkdown(
            element,
            draft,
            previous?.outlets,
            outlets,
            openFence ? lastMermaidCodeBlock(draft) : undefined,
            inSlices ? ATTACH_BATCH : Infinity,
            fromMarkdown && previous?.fromMarkdown === true
          );
          const { outlets: liveOutlets, paint: bound } = bindPaint(prepared, outlets, kept);
          running = false;
          painting.current = undefined;
          blockPaint.current = { element, fromMarkdown, large, outlets: liveOutlets };
          painted.current = markdown;
          finish(bound, openFence);
        }
        const slices = reconcile(element);
        if (!inSlices) {
          while (!slices.next().done) {
            // The shared reconciler has no page batch limit for a synchronous paint.
          }
          return;
        }
        // The element holds part of a body between the tasks of a sliced paint, so it carries
        // the pending marker until the last of them whether or not the reader was ever shown
        // pending text: a body the engine already had the answer for is painted in slices on a
        // fresh mount without the worker having been waited for at all.
        setIsPending(true);
        // The first slice runs now and may finish before its cancel function is in hand.
        const stop = paintAcrossTasks(slices, () => {
          // Force layout for this batch; otherwise the first geometry read can pay for all of
          // them together. The reader's place keeper uses the layout already measured here.
          element.getBoundingClientRect();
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
      ...referenceAnchors.map(
        ({ address, anchor, host, key, marked, reads, route, text, wordsKept }) =>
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
            paintInSlices === undefined ? key : `ref-${portalKey(host)}`
          )
      ),
      ...pictureAnchors.map(({ anchor, caption, key, route }) =>
        createPortal(
          <DispatchPicture caption={caption} route={route} variant={pictures} />,
          anchor,
          paintInSlices === undefined ? key : `picture-${portalKey(anchor)}`
        )
      ),
      ...(Card === undefined
        ? []
        : askHosts.map((host) => (
            <Card
              host={host}
              key={`ask-${paintInSlices === undefined ? host.key : portalKey(host.header)}`}
            />
          ))),
    ],
  };
}
