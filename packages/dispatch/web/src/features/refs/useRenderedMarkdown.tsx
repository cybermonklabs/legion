import {
  type DOMSerializer,
  drawCellLineWidths,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { replaceEqualDeep } from "@tanstack/react-query";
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
import { type EarlyNames, earlyNameReadElements, NO_EARLY_READS } from "./early-name-reads";
import { drawGitHubSnippets } from "./github-snippets";
import { useHeldMarkdown } from "./held-markdown";
import { TextAskCard } from "./markdown-cards";
import {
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
import { ATTACH_BATCH, paintAcrossTasks, paintSlice, paintsAcrossTasks } from "./paint-slices";
import {
  collectReferenceAnchors,
  HeldReferenceNames,
  linkifyDispatchRefs,
  type ReferenceAnchor,
  type ReferenceLinking,
  RefLink,
} from "./RefLink";
import {
  type PaintOutlet,
  type PaintOutlets,
  reconcileMarkdown,
  type SliceYield,
} from "./reconcile-markdown";
import { hostLinksReferences, type ReferenceHost, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { buildDispatchReference } from "./routes";
import type { TaskCommentScope } from "./task-comments";
import type { TextReferences } from "./useTextReferences";

/** The anchor list of a body with no references: one shared value, so re-rendering such a body
 *  leaves the state untouched instead of committing a fresh empty array each time. */
const NO_ANCHORS: readonly ReferenceAnchor[] = [];
/** The same, for a body with no Dispatch pictures. */
const NO_PICTURES: readonly PictureAnchor[] = [];
/** The same, for a body with no decision card to mount. */
const NO_ASK_HOSTS: readonly AskBlockHost[] = [];

/** A running watch of an element's table cells' one-line widths (`drawCellLineWidths`). */
interface CellLineWatch {
  readonly element: HTMLElement;
  readonly stop: () => void;
}

/**
 * A host for each `ask` shell `paint` drew under `element` (`renderAskBlockShell`), paired in
 * document order with the parsed document's `ask` nodes. A surface that drew no shell for them
 * (`MarkdownPreview` paints one line of inline content) gets none: the shells must match the
 * nodes one for one, every one with its three slots (`askShellSlots`), or no card is mounted and
 * nothing is written. Once every shell has paired, it writes each through `applyAskBlockShell`,
 * and only there, because a card is mounted into it.
 */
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

/** A pass over the serialized nodes before either painter puts them on the page. */
export type BeforeMarkdownAttach = (body: ParentNode) => void;

/** How a surface fills its element from the parsed document: `MarkdownBody` serializes the whole
 *  tree, `MarkdownPreview` one line of inline content. The serializer is the engine's: the
 *  schema's own, except that it writes a Dispatch picture as the placeholder a `DispatchPicture`
 *  portals into (`markdown-engine.ts`). `taskComments` says which of the tree's `<!-- -->` nodes
 *  are the task form's comment, which every paint draws as nothing (`./task-comments.ts`). */
export type PaintMarkdown = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  serializer: DOMSerializer,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach
) => void;

export interface RenderedMarkdown {
  /** The references the element's portals were last drawn from, where the caller asked for them
   *  (`tracksDrawnReferences`): the `references` of the paint that last set them, the pending
   *  source's included, and undefined before the first. A caller whose references have changed
   *  since has portals still to mount (`MarkdownBody`). Always undefined for a caller that did not
   *  ask, so painting its body sets no state for it. */
  drawnReferences: ReferenceLinking | undefined;
  /** The element holds literal source because the engine was unavailable, the engine refused
   *  the source, or the final retained paint failed during reconciliation. */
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

/** Replaces a live body in slices, restoring the previous body if interrupted during attachment. */
export type PaintMarkdownInSlices = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach
) => Generator<SliceYield>;

/** Builds a detached body in slices without touching the live element. */
type BuildMarkdownInSlices = (
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope
) => Generator<undefined, HTMLElement>;

/** What a surface tells `useRenderedMarkdown` beyond its element, source and paint.
 *  A detached builder opts into preserving nodes. Without either callback, painting takes one task. */
export type RenderedMarkdownOptions = TextExtent & {
  /** The shape each Dispatch picture's `DispatchPicture` takes: `block` (the default) at the
   *  column's width, `inline` as a thumbnail beside its caption. */
  pictures?: "block" | "inline";
  /** The surface's last pass over its rendered element (`DecorateMarkdown`); none by default. */
  decorate?: DecorateMarkdown;
  /** Called after each render lands; none by default. */
  onRendered?: () => void;
  /** Whether to report the references each paint drew its portals from (`drawnReferences`), and,
   *  when turned on, those of the last paint at once; off by default. Only a body on a page that
   *  gathers its reads waits on it (`MarkdownBody`). */
  tracksDrawnReferences?: boolean;
  /** The soft-break parse policy (`SoftBreaks`): `space`, the default, or `line`. */
  softBreaks?: SoftBreaks;
  /** The raw-HTML parse policy (`RawHtml`): `refuse`, the default, which keeps an HTML comment
   *  as the characters its author wrote, or `text`, which every body renderer passes - an HTML
   *  comment draws as nothing. Any other raw HTML reads as its literal characters either way,
   *  and neither policy sends a body to the literal-text fallback. */
  rawHtml?: RawHtml;
  /** What the link pass may link in the painted text (`ReferenceLinking`): what the surface's
   *  own reading of its source cites and what is known about it, and the readings it was found
   *  in (`useTextReferences`). The names a body's links read are read before the engine draws
   *  them by the same facts (`earlyNameReads`). Omit it to keep draft Dispatch text references
   *  inert and skip their cards. Complete Dispatch pictures still render from the serializer's
   *  placeholders. */
  references?: TextReferences;
  /** Which links the paint draws, and so which names are read before the engine draws them
   *  (`EarlyNames`); `every`, by default. */
  earlyNames?: EarlyNames;
  /** Whether a literal source paint is a whole text, read past its byte order mark. Parsed
   *  text nodes remain pieces of their document. */
  wholeText?: boolean;
  /** Which `<!-- -->` nodes of the tree are the task form's comment (`TaskCommentScope`):
   *  `WHOLE_TEXT` for a complete stored text and the producer's cut scope for a tree or text
   *  cut out of one. A caller hands the same value while the cut is the same, since a new one
   *  paints the body again. */
  taskComments: TaskCommentScope;
} & (
    | { readonly paintInSlices?: PaintMarkdownInSlices; readonly buildInSlices?: never }
    | { readonly paintInSlices?: never; readonly buildInSlices: BuildMarkdownInSlices }
  );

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

/** An explicit Markdown link or GFM autolink can point to Dispatch before any reference pass.
 *  Strip those links before attachment, even in sliced paints. Keep serialized picture links. */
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

/** Runs the link pass, the host's own pass over what it linked, `decorate` and the picture pass
 *  over a freshly painted element, in that order, and answers what the portals mount into. */
function portalAnchors(
  element: HTMLElement,
  decorate: DecorateMarkdown | undefined,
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

/** Describe the Markdown portal outlets, whose mounted children are not part of the paint. */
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

/** Told of an element a body has just been painted into late (`onMarkdownLatePaint`). */
type LatePaintListener = (element: HTMLElement) => void;

const latePaintListeners = new Set<LatePaintListener>();

/**
 * Calls `listener` with each element a body has just been painted into after the commit that drew
 * it, in the task that painted it, before the browser paints: a body the reader was shown as
 * pending, and one that carries its tree and so waited for the engine's chunk with nothing of it
 * shown and no pending mark (`renderWithEngine` marks only a body with no tree pending
 * meanwhile). Two listeners place the reader again where they last placed them, if they
 * still stand there: `use-follow-latest.ts`, where the newest turn formats after Jump to latest
 * placed the reader at it - an empty body as much as a pending one, which is what its own rule
 * asks of any body that formats after that placement - and which also places again a reader who
 * stands at the top of the box, whom it reads as following the newest turn; and the Inbox's
 * thread (`features/inbox/ThreadBody.tsx`'s `ThreadTurns`), where a body of a thread opened at
 * its first unread message formats after that placement, which a thread drawn before the engine
 * had arrived made against bodies still pending or empty and so short, and which places nothing
 * while the reader has Newest first picked. The Inbox's answer keeper
 * (`features/inbox/answer-place.ts`) instead refreshes its baseline after the first paint of a
 * body still empty or pending when the card opened, so that initial layout is not held as a
 * later reply. Answers the unsubscribe.
 */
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
  readonly abandon: (failed: boolean) => void;
}

/** One runner per retained element. The same timer slot advances a paint and hands off to the
 *  latest ready frame, which can still be superseded before that task starts. */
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
    // A paint hook may synchronously unmount the body. Close the generator once next() returns.
    if (job !== undefined && !this.stepping) this.close(job, false);
  }

  private close(job: PreservingPaintJob, failed: boolean): void {
    try {
      job.slices.return(undefined);
    } finally {
      job.abandon(failed);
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
        while (!job.slices.next().done && !this.cancelled()) {
          // A same-source repaint or small document has no page batch limit.
        }
        done = true;
      }
    } catch (error) {
      this.job = undefined;
      try {
        this.close(job, true);
      } catch {
        // Cleanup must not replace the error that stopped the paint.
      }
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
 * in for has landed. A body that holds its links' reads (`ReferenceReadsHeld`: a card far from
 * the screen in a long list) reads none of them early, since a held read reads nothing, and once
 * its hold ends after its paint has landed its links make their own reads: a text it painted
 * while held is never read early, and a text it gets after that is read early as anywhere.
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
 * reference. Before it, each paragraph that holds a GitHub line link alone is replaced by the
 * lines it names once their answer arrives, and stays the link where it has none
 * (`drawGitHubSnippets`); a one-line paint (`paintInlineMarkdown`) draws no paragraph, so its
 * links stay links.
 * `onRendered` fires after each render lands; the newest callback is the one called, and a new
 * callback alone re-renders nothing. `paint` and `decorate` are dependencies: a caller passes a
 * module-level function or memoises one on what it reads. The options object itself is not one,
 * so a caller builds it inline on every render.
 *
 * A body with no tree of its own and longer than `markdownWorkerThreshold` is parsed off the
 * page's own thread (`markdown-engine.ts`), so it lands a frame or more after the commit that
 * rendered it. A stored text does not wait for a parse: its tree is drawn in that commit, or in
 * slices if it is large, where the engine's chunk has arrived, and until it has, the element is
 * shown nothing of the body and is not marked pending (`renderWithEngine`). Until a parse lands,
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
 * Answers for a root that has gone are dropped, as are answers for frames older than the newest
 * accepted answer. An accepted answer can still be waiting for a preserving paint to finish.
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
 * its body, tells its listeners about itself (`onMarkdownLatePaint`) - among them the worker's
 * answer and the paint of a body that carries its tree once the engine's chunk arrives, which waited for
 * it empty rather than pending: a placement made in the commit that drew either was made against
 * a body still short. The placement listeners place the reader again at the newest turn or at
 * a thread's first unread message, if they still stand there: `use-follow-latest.ts` for an
 * empty body as for a pending one, which is what its own rule asks of a body that formats after
 * its placement. Jump to latest also places again a reader who stands at the top of the box,
 * whom `use-follow-latest.ts` reads as following the newest turn. The Inbox's answer keeper
 * refreshes its baseline for the first paint of an initially empty or pending body, instead of
 * treating that initial layout as a later reply. A paint that began inside that commit - the
 * engine loaded, the parse already cached - and replaces no pending element is not late and
 * tells nobody, even where its slices finish tasks later.
 *
 * A body of more nodes than one task puts into the page (`paintsAcrossTasks`) is sliced if the
 * surface gave a `paintInSlices` or `buildInSlices` callback. It is built a piece at a time and
 * put into the page a batch at a time. Each task does at most `SLICE_MS` of off-page work and
 * ends on a batch that reached the page (`SliceYield`). This splits both the work of building the
 * 16,000 elements of an 8,000-item list and the browser's layout work. The body fills over
 * those tasks, replacing the literal source after a worker parse or starting from nothing for
 * a stored body. It stays pending until the last piece, even for a stored body or a cached
 * parse on mount that did not wait for the worker. The new portals, diagrams and `onRendered`
 * wait for the complete paint. A newer ready answer cancels an unfinished replacement, restoring
 * the prior body before starting the next paint. A preserving paint keeps unchanged nodes and portal
 * children in place, and finishes before the newest ready answer is allowed to paint.
 * If reconciliation fails, the body shows the failed frame's source as text with its references
 * linked. It stays pending if a newer frame is owed; otherwise the source is the final fallback.
 * A frame whose answer is still owed leaves either paint running. Repainting the same source and tree
 * normally takes one task, but still waits its turn if a preserving paint is running.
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
    buildInSlices,
    rawHtml = "refuse",
    references,
    softBreaks = "space",
    wholeText = false,
    tracksDrawnReferences = false,
    taskComments,
  }: RenderedMarkdownOptions
): RenderedMarkdown {
  const preserving = buildInSlices !== undefined;
  const onRenderedRef = useRef(onRendered);
  onRenderedRef.current = onRendered;
  const tracksDrawn = useRef(tracksDrawnReferences);
  tracksDrawn.current = tracksDrawnReferences;
  const Card = useContext(TextAskCard);
  const host = useReferenceHost();
  const held = useContext(HeldReferenceNames);
  const namesHeld = held !== undefined;
  const readsHeld = useContext(ReferenceReadsHeld);
  /** The source whose paint has landed, with the links it draws mounted (`notifyRendered`): the
   *  reads made for those links before they were drawn are done with once they are, since each
   *  link makes its own under the same keys. */
  const [landed, setLanded] = useState<string>();
  /** The source whose paint landed while the body held its links' reads, with no early read
   *  mounted for them: once the hold ends its links make their own reads, so an early read for
   *  that text would only stand beside them, with no paint left to take it down. A ref, so that
   *  paint draws a held body no second time. */
  const landedHeld = useRef<string | undefined>(undefined);
  // A body that resolves no references (`resolveReferences` false: a mutable stream frame) links
  // and reads no target, so it reads no name early either.
  const earlyReads = useMemo(
    () =>
      references === undefined ||
      earlyNames === "none" ||
      readsHeld ||
      landed === markdown ||
      landedHeld.current === markdown
        ? NO_EARLY_READS
        : earlyNameReadElements(markdown, tree, references, rawHtml, namesHeld, { wholeText }),
    [earlyNames, landed, markdown, namesHeld, rawHtml, readsHeld, references, tree, wholeText]
  );
  // Whether this render mounts any early read, read by `notifyRendered`: a body that mounts none
  // has none to take down, and a state update there would draw it once more for nothing.
  const earlyReadsMounted = useRef(false);
  earlyReadsMounted.current = earlyReads.length > 0;
  // Whether this render holds its links' reads, read by `notifyRendered` too.
  const readsHeldNow = useRef(readsHeld);
  readsHeldNow.current = readsHeld;
  const [referenceAnchors, setReferenceAnchors] = useState<readonly ReferenceAnchor[]>(NO_ANCHORS);
  const [drawnReferences, setDrawnReferences] = useState<ReferenceLinking | undefined>(undefined);
  /** The references the last paint drew its portals from, kept whether or not the caller asks
   *  for them, so a caller that starts asking is told what is already drawn. */
  const anchoredReferences = useRef<ReferenceLinking | undefined>(undefined);
  const [pictureAnchors, setPictureAnchors] = useState<readonly PictureAnchor[]>(NO_PICTURES);
  const [askHosts, setAskHosts] = useState<readonly AskBlockHost[]>(NO_ASK_HOSTS);
  const [isFallback, setIsFallback] = useState(false);
  const [isPending, setIsPending] = useState(false);
  /** The last complete formatted source in the element. */
  const painted = useRef<string | undefined>(undefined);
  /** The last complete display tree painted in the element. */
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
  /** Whether the reader has been shown a pending element, so the paint that formats it replaces
   *  something they are already reading. */
  const wasPending = useRef(false);

  /** An older worker answer may reach the page while a newer one is owed, but never after an
   *  answer for a later render was accepted. */
  const renders = useRef(0);
  const readyRender = useRef(0);
  const replacingPaint = useRef<(() => void) | undefined>(undefined);
  /** A running preserving paint and the latest ready answer, if one arrived while it ran. */
  const preservingPaint = useRef<PreservingPaintRunner | undefined>(undefined);
  const drawing = useRef<(() => void) | undefined>(undefined);
  /** The watch of the element's table cells' one-line widths. It outlives a paint, since its own
   *  observer reads the cells a repaint changes and the tables it adds: started by the first
   *  paint that leaves a table in the element, and stopped once the element is gone or another
   *  one takes its place. */
  const cellLines = useRef<CellLineWatch | undefined>(undefined);

  useLayoutEffect(
    () => () => {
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

  // A ref can point to a different element even when none of the paint dependencies changed.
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
    /** Whether a frame newer than this render's source is still owed, which is what leaves the
     *  element marked pending through a paint of an older one. */
    const owed = (): boolean => render !== renders.current;
    /** Whether this effect is still inside its call to `renderWithEngine`: a paint that begins
     *  then began in the commit that drew the body, and one that begins once the call has
     *  returned began after it - the worker's answer, the engine's chunk a body waited for, or a
     *  ready answer a preserving paint still running held back (`PreservingPaintRunner.accept`). */
    let inTheCommit = true;

    function setAnchors(anchors: PortalAnchors): void {
      setReferenceAnchors(anchors.references);
      setPictureAnchors(anchors.pictures);
      anchoredReferences.current = references;
      if (tracksDrawn.current) setDrawnReferences(references);
    }

    function showSource(): void {
      element.replaceChildren(document.createTextNode(markdown));
      setAskHosts(NO_ASK_HOSTS);
      setAnchors(portalAnchors(element, decorate, references, host, { wholeText }));
    }

    function applyPaint({ engine, openMermaidFence, parsed }: MarkdownRendering): void {
      // Read as the paint begins and kept for its `notifyRendered`, so a paint begun in the commit
      // is never taken for a late one because its slices finish tasks after it.
      const late = !inTheCommit;
      drawing.current?.();
      drawing.current = undefined;
      const replacesPending = wasPending.current;
      if (runner === undefined) wasPending.current = owed();
      const first =
        painted.current !== markdown ||
        replaceEqualDeep(paintedTree.current, tree) !== paintedTree.current;
      let releaseTheirPlace: (() => void) | undefined;
      const releasePlace = (): void => {
        const release = releaseTheirPlace;
        releaseTheirPlace = undefined;
        release?.();
      };
      const settlePending = (): boolean => {
        if (releaseTheirPlace !== undefined) {
          // The keeper's mutation callback must see the last batch before we disconnect it.
          queueMicrotask(releasePlace);
        }
        const pending = owed();
        if (runner !== undefined) wasPending.current = pending;
        setIsPending(pending);
        return pending;
      };
      const notifyRendered = (): void => {
        // The links this paint draws are mounted with the anchors just set, so the reads made for
        // them before the engine drew them are done with (`landed`); a body holding its links'
        // reads made none, and keeps the text it painted so it makes none once the hold ends
        // (`landedHeld`).
        if (earlyReadsMounted.current) setLanded(markdown);
        else if (readsHeldNow.current) landedHeld.current = markdown;
        if (replacesPending || late) {
          for (const listener of [...latePaintListeners]) {
            if (runner !== undefined && preservingPaint.current !== runner) return;
            listener(element);
          }
        }
        if (runner === undefined || preservingPaint.current === runner) onRenderedRef.current?.();
      };
      if (engine === undefined || parsed === undefined) {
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
      const beforeAttach = references === undefined ? prepareDraftMarkdown : undefined;
      const askDocument = references === undefined || Card === undefined ? undefined : parsed;
      const finish = (prepared?: PreparedPaint, openFence = openMermaidFence): void => {
        settlePending();
        setAskHosts(
          prepared?.asks ??
            (askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(element, askDocument))
        );
        setAnchors(prepared ?? portalAnchors(element, decorate, references, host));
        const stopHighlighting = drawCodeHighlights(element);
        // After the highlighter's pass, so a snippet that draws from a kept answer here colours
        // its own lines once (`drawGitHubSnippets`).
        const stopSnippets = drawGitHubSnippets(element);
        const stopDiagrams = drawMermaidDiagrams(
          element,
          parsed,
          markdown,
          (source) => engine.parse(source, softBreaks, rawHtml),
          openFence
        );
        if (cellLines.current === undefined && element.querySelector("table") !== null) {
          // Each table cell's one-line width, which the table rules make its column's narrowest.
          cellLines.current = { element, stop: drawCellLineWidths(element) };
        }
        drawing.current = () => {
          stopHighlighting();
          stopSnippets();
          stopDiagrams();
        };
        notifyRendered();
      };
      const layoutBatch = (): void => {
        // Pay layout for a visible batch, not for all batches on the next geometry read.
        // A folded body owes no layout until it is shown.
        if (element.closest(`[${OUTLINE_HIDDEN_ATTR}]`) === null) element.getBoundingClientRect();
      };
      if (retained === undefined) {
        blockPaint.current = undefined;
        const replaceInSlices =
          first && paintInSlices !== undefined && paintsAcrossTasks(parsed)
            ? paintInSlices
            : undefined;
        if (replacesPending || replaceInSlices !== undefined) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        if (replaceInSlices === undefined) {
          paint(element, parsed, engine.serializer, taskComments, beforeAttach);
          painted.current = markdown;
          paintedTree.current = tree;
          finish();
          return;
        }
        setIsPending(true);
        let running = true;
        const stop = paintAcrossTasks(
          replaceInSlices(element, parsed, engine, taskComments, beforeAttach),
          layoutBatch,
          () => {
            running = false;
            replacingPaint.current = undefined;
            painted.current = markdown;
            paintedTree.current = tree;
            finish();
          }
        );
        // The first slice runs immediately and can be the last one.
        if (running) {
          replacingPaint.current = () => {
            stop();
            releasePlace();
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
        // A sliced paint, including one from the parse cache, can land after its own commit.
        if (replacesPending || inSlices) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        const openFence =
          openMermaidFence ??
          endsInOpenMermaidFence(parsed, markdown, (source) =>
            engine.parse(source, softBreaks, rawHtml)
          );
        const draft = inSlices
          ? yield* retained.build(parsed, engine, taskComments)
          : document.createElement("div");
        if (!inSlices) paint(draft, parsed, engine.serializer, taskComments);
        beforeAttach?.(draft);
        // Run the link pass on fresh nodes so it cannot empty a retained portal's host.
        const prepared = {
          asks: askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(draft, askDocument),
          ...portalAnchors(draft, decorate, references, host),
        };
        const outlets = paintOutlets(prepared);
        yield;
        reconciling = true;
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
        blockPaint.current = { element, fromMarkdown, large, outlets: liveOutlets };
        painted.current = markdown;
        paintedTree.current = tree;
        reconciling = false;
        finish(bound, openFence);
      })();
      const abandon = (failed: boolean): void => {
        try {
          releasePlace();
        } finally {
          if (failed && preservingPaint.current === runner) {
            const pending = settlePending();
            if (reconciling) {
              // There is no rollback for a preserving paint. Detach the partial body whole so
              // React can unmount its portals, and do not borrow it for the next reconciliation.
              blockPaint.current = undefined;
              painted.current = undefined;
              paintedTree.current = undefined;
              setIsFallback(!pending);
              showSource();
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
            // Do not put literal text beside the formatted batches already reaching the page.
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
      // The frame the worker is holding is the newest parse a streaming turn can be shown
      // before it pauses, so this element is still given that answer after it has asked for a
      // newer frame (`markdown-engine.ts`).
      { keepAPostedParse: true }
    );
    inTheCommit = false;
    return cancelRender;
  }, [
    Card,
    buildInSlices,
    decorate,
    host,
    markdown,
    paint,
    paintInSlices,
    rawHtml,
    references,
    root,
    softBreaks,
    taskComments,
    tree,
    wholeText,
  ]);

  // A caller can start asking with no new paint: a margin card keeps its body when its ask moves
  // into Needs you (`MarginAskCard`), and that body's links are drawn already.
  useLayoutEffect(() => {
    if (tracksDrawnReferences) setDrawnReferences(anchoredReferences.current);
  }, [tracksDrawnReferences]);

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

  const portals = useHeldMarkdown(referenceAnchors, pictureAnchors);

  return {
    drawnReferences,
    isFallback,
    isPending,
    portals: [
      ...earlyReads,
      ...portals.references.map(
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
            preserving ? `ref-${portalKey(host)}` : key
          )
      ),
      ...portals.pictures.map(({ anchor, caption, key, route }) =>
        createPortal(
          <DispatchPicture caption={caption} route={route} variant={pictures} />,
          anchor,
          preserving ? `picture-${portalKey(anchor)}` : key
        )
      ),
      ...(Card === undefined
        ? []
        : askHosts.map((host) => (
            <Card host={host} key={`ask-${preserving ? portalKey(host.header) : host.key}`} />
          ))),
    ],
  };
}
