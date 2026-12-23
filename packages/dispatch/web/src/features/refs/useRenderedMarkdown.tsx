import {
  carryCellLineWidths,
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
  useRef,
  useState,
} from "react";
import { createPortal, flushSync } from "react-dom";

import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { diagTrace } from "../../lib/diag-trace";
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

/** A pass over the serialized nodes before either painter puts them in its element. */
export type BeforeMarkdownAttach = (body: ParentNode) => void;

/** How a surface fills an element that is not yet on the page from the parsed document:
 *  `MarkdownBody` serializes the whole tree, `MarkdownPreview` one line of inline content. The
 *  engine is the one that parsed it, whose serializer is the schema's own, except that it writes a
 *  Dispatch picture as the placeholder a `DispatchPicture` portals into (`markdown-engine.ts`), and
 *  whose `renderSpec` opens a node as that serializer does. `taskComments` says which of the
 *  tree's `<!-- -->` nodes are the task form's comment, which every paint draws as nothing
 *  (`./task-comments.ts`). `identifier` is the `elementtiming` value the paint tags each text
 *  holder it builds with, in an Inbox open's scope (`useInboxOpenElementTiming`); undefined
 *  elsewhere. */
export type PaintMarkdown = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: Pick<MarkdownEngine, "renderSpec" | "serializer">,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach,
  identifier?: string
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
  /** The parse worker still owes this body's formatting (`markdown-engine.ts`), or, in an Inbox
   *  open's scope, the engine still loading owes it anything at all. The element holds the body's
   *  own text, or the paint it had before the source changed: readable and selectable, under
   *  nothing, either way. While the engine loads it holds nothing. */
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

/** Takes anchors a surface will draw itself, and returns those still drawn by RefLink. */
export type TransformReferenceAnchors = (
  element: HTMLElement,
  anchors: readonly ReferenceAnchor[]
) => readonly ReferenceAnchor[];

/** Replaces a live body in slices, once `prepare` has readied the built body's portals off the
 *  page and answered the outlets they mount into, restoring the previous body if interrupted
 *  during attachment. */
export type PaintMarkdownInSlices = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  identifier: string | undefined,
  prepare: (built: HTMLElement) => PaintOutlets
) => Generator<SliceYield>;

/** Builds a detached body in slices without touching the live element, tagging each text holder
 *  with `identifier` as it builds it. */
type BuildMarkdownInSlices = (
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  identifier: string | undefined
) => Generator<undefined, HTMLElement>;

/** What a paint hands the task runner that drives it: a `SliceYield`, or a wait that holds its
 *  next task until it settles (a reselection's picture decodes, `decodeLoadedPictures`). */
type PaintYield = SliceYield | Promise<unknown>;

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
 * `replaceBlockInSlices`, the reconciler's `attach` and a reselection's swap (`swapInBlocks`) use
 * this threshold for new nodes, and put a text holder in whole however many nodes it holds, in a
 * task of its own with the shells it leads, so its first paint shows all its words
 * (`opensForAttach`, `leadsWithWholeHolder`). The reconciler moves a kept subtree whole, even if
 * it exceeds the threshold. `paintsAcrossTasks` uses the same threshold to decide which bodies
 * need slices.
 */
export const ATTACH_BATCH = 500;

/** How many nodes `node` holds, itself included, counted no further than `limit`: a document
 *  bigger than a batch answers `limit` or a little more. Like `nodeCount` in the reconciler, this
 *  stops as soon as it knows the tree needs more than one batch. */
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

/** Whether `parsed` holds a table. */
function holdsTable(parsed: ProseMirrorNode): boolean {
  let found = false;
  parsed.descendants((node) => {
    if (node.type.name === "table") found = true;
    return !found && !node.isTextblock;
  });
  return found;
}

/** Spend one task's work budget, stopping sooner after a batch the browser must lay out. Answers
 *  whether the paint is done, or the wait it hands over (`PaintYield`). */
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

/** Run a replacing paint, starting in this task. Call `onComplete` when the generator finishes.
 *  A wait the paint hands over holds its next task until it settles. Cancellation drops the timer
 *  and closes the generator, which rolls back unfinished attachment. A render one of its steps
 *  sets off (`stage`'s `flushSync`) can cancel it from inside that step, so the generator is
 *  closed once the step has returned. */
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

/** What a surface tells `useRenderedMarkdown` beyond its element, source and paint. Without a
 *  slice callback, painting takes one task. */
export type RenderedMarkdownOptions = {
  /** The shape each Dispatch picture's `DispatchPicture` takes: `block` (the default) at the
   *  column's width, `inline` as a thumbnail beside its caption. */
  pictures?: "block" | "inline";
  /** The surface's last pass over its rendered element (`DecorateMarkdown`); none by default. */
  decorate?: DecorateMarkdown;
  /** The surface's own reference drawing, after the host has decided whether links are live. */
  transformReferences?: TransformReferenceAnchors;
  /** Called after each paint lands, with whether it was for the latest committed render. */
  onRendered?: (current: boolean) => void;
  /** The `elementtiming` value each text holder a paint builds carries, and each picture: the
   *  body's identifier in the selected Inbox result's scope (`useInboxOpenElementTiming`), none
   *  elsewhere. A new one builds the body again (`useRenderedMarkdown`). */
  inboxOpenTiming?: string | undefined;
  /** Whether the body is drawn in the selected Inbox result's scope, timed by its own identifier
   *  (`inboxOpenTiming`) or, inline, by the text box its part builds around it, which waits for
   *  the literal source to go (`data-markdown-source`); off elsewhere. Its pictures draw by it
   *  (`DispatchPicture`). */
  inInboxScope?: boolean;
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
   *  own reading of its source cites and what is known about it (`useTextReferences`).
   *  Omit it to keep draft Dispatch text references inert and skip their cards. Complete
   *  Dispatch pictures still render from the serializer's placeholders. */
  references?: ReferenceLinking;
  /** Whether a literal source paint is a whole text, read past its byte order mark. Parsed
   *  text nodes remain pieces of their document. */
  wholeText?: boolean;
  /** Which `<!-- -->` nodes of the tree are the task form's comment (`TaskCommentScope`):
   *  `WHOLE_TEXT` for a complete stored text and the producer's cut scope for a tree or text
   *  cut out of one. A caller hands the same value while the cut is the same, since a new one
   *  paints the body again. */
  taskComments: TaskCommentScope;
} & (
  | {
      /** Builds the body off the page in slices for a new `inboxOpenTiming`. */
      readonly buildInSlices?: BuildMarkdownInSlices;
      readonly paintInSlices?: PaintMarkdownInSlices;
      readonly preservePaintedNodes?: false;
    }
  | {
      /** Builds every paint off the page, which the reconciler puts in keeping unchanged nodes,
       *  but for a new `inboxOpenTiming`, whose build replaces them. */
      readonly buildInSlices: BuildMarkdownInSlices;
      readonly paintInSlices?: never;
      readonly preservePaintedNodes: true;
    }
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

/** Runs the link pass, the host's own pass over what it linked, the surface's anchor transform,
 *  `decorate` and the picture pass over a freshly painted element, in that order, and answers
 *  what the portals mount into. */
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

/** A paint's portals, the identifier it was built with, which their keys carry, and whether it
 *  was drawn in an Inbox result's scope, which its pictures draw by. */
interface PortalSet extends PreparedPaint {
  readonly inScope: boolean;
  readonly timing: string | undefined;
}

/** Whether `a` and `b` hold the same entries in the same order. */
function sameEntries<T>(a: readonly T[], b: readonly T[]): boolean {
  return a.length === b.length && a.every((entry, at) => entry === b[at]);
}

/** The longest a reselection holds its swap for its pictures' decodes (`decodeLoadedPictures`):
 *  the second a reader may wait for a paint, which the attach batch keeps a task's layout under
 *  (`ATTACH_BATCH`). A decode waits on its picture's load as well, which a slow network or a large
 *  picture can draw out past it; the picture then goes in as it is, as one whose decode fails. */
const DECODE_WAIT_MS = 1_000;

/** Decodes each picture of `next`, a paint not yet on the page, whose counterpart in `shown`,
 *  the paint of the same body the element shows, had loaded, so the new picture goes on the page
 *  drawn. Answers the wait for all of them, at most `DECODE_WAIT_MS`, or undefined where none had
 *  loaded. A decode that fails holds nothing: that picture goes in as it is. */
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

/** The elements a paint draws that scroll sideways (`styles.css`): a code block, a table, and a
 *  drawn diagram's preview. */
const PAINTED_SCROLLERS = "pre, table, .dispatch-mermaid-preview";

/** The painted scrollers of `block`, itself included, in the order they are drawn. */
function paintedScrollers(block: Node): Element[] {
  if (!(block instanceof Element)) return [];
  return [
    ...(block.matches(PAINTED_SCROLLERS) ? [block] : []),
    ...block.querySelectorAll(PAINTED_SCROLLERS),
  ];
}

/** Gives each painted scroller of `next` the sideways offset of its counterpart in `prior`, the
 *  same words drawn before it, matched by their order. */
function keepSidewaysOffsets(prior: Node, next: Node): void {
  const offsets = paintedScrollers(prior).map((scroller) => scroller.scrollLeft);
  for (const [at, scroller] of paintedScrollers(next).entries()) {
    const offset = offsets[at] ?? 0;
    if (offset !== 0) scroller.scrollLeft = offset;
  }
}

/** Reads the sideways offsets of `block`'s painted scrollers and answers what gives them back:
 *  a block that leaves the page loses them, and a swap that is undone puts it back. */
function holdSidewaysOffsets(block: Node): () => void {
  const held = paintedScrollers(block).flatMap((scroller) => {
    const offset = scroller.scrollLeft;
    return offset === 0 ? [] : [{ offset, scroller }];
  });
  return () => {
    for (const { offset, scroller } of held) scroller.scrollLeft = offset;
  };
}

/** Gives `shell`, a block on the page, the attributes of `built`, the block of a new paint that
 *  fills it, but its own `elementtiming`, and answers what gives it back its own. A shell the swap
 *  fills holds only blocks (`opensForAttach`), so Chromium paints no words of its own for it and
 *  times no paint of it, and no tag is written onto an element on the page. */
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

/**
 * Puts `built`'s blocks into `element` in place of the blocks it shows, in order from the top, a
 * batch a task: each new block goes in where its counterpart stands, which comes out in the same
 * task, so no frame shows fewer blocks than before or a block twice. A block container larger
 * than a batch is filled the same way (`opensForAttach`), in its counterpart's shell, as
 * `element` itself is, which takes its attributes but its own tag (`takeAttributes`), and what the
 * reconciler remembers of them (`rememberAs`): so a list shows as one list at every task end, each
 * item at its own number, a list item holding a nested list stays the one item it was, and a
 * preserving body's next paint reads the shell as the paint that built it. A table goes in as a
 * shell of its own beside its counterpart, whose sideways offset it takes at the end of each task
 * that fills it, and so does a container of another kind than its counterpart; such a shell goes
 * in with its first block, so no frame shows it empty. A text holder goes in whole, with the new
 * paint's tag, in a task of its own where it holds more than a batch, with the shells it leads
 * (`leadsWithWholeHolder`), and so does a portal's outlet (`outlets`), whose children React
 * mounted and removes from it itself. Each new block takes the sideways offsets of the one it
 * replaces. A swap a newer paint interrupts undoes every step, so the element shows what it showed
 * before.
 */
function* swapInBlocks(
  element: HTMLElement,
  built: HTMLElement,
  outlets: ReadonlyMap<HTMLElement, PaintOutlet>
): Generator<SliceYield> {
  const undo: (() => void)[] = [];
  const batch = { left: ATTACH_BATCH };
  /** Whether the swap fills `node` a block at a time; a portal's outlet goes in whole. */
  const opensInSwap = (node: Node): node is HTMLElement =>
    node instanceof HTMLElement && !outlets.has(node) && opensForAttach(node);
  /** Fills `parent` from `old` with `fresh`, calling `beforePage` before it ends each task.
   *  `parent` is a shell put in empty where `intoEmptyShell` says, whose first block goes in
   *  with it. */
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
          // A shell whose first block goes in whole, in a task of its own, goes in with it.
          if (
            !leading &&
            batch.left < ATTACH_BATCH &&
            leadsWithWholeHolder(next, ATTACH_BATCH, opensInSwap)
          ) {
            batch.left = ATTACH_BATCH;
            beforePage();
            yield "page";
          }
          // The old container's own offset, read before its children leave it, which clamps it
          // to what the children left allow. The new one takes it at the end of every task that
          // fills it, so its rows never show at another offset than the old ones beside them, and
          // the old one takes it back with its children if the swap is undone.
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
      // An old container whose last block this takes out goes with it, so no frame shows it empty
      // beside the new one.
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

/** A portal keeps its React component while it mounts into the same element, even if a new
 *  sibling changes its ordinal, and a portal of another paint, into another element, never shares
 *  its key. */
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

interface PreservingPaintJob {
  readonly slices: Generator<PaintYield>;
  readonly inSlices: boolean;
  readonly afterPageBatch: () => void;
  /** Called at the end of each task that leaves the paint unfinished, before the browser can
   *  paint what that task put on the page. */
  readonly taskEnded?: () => void;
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

    let done: boolean | Promise<unknown>;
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
    if (done !== true) {
      job.taskEnded?.();
      // Its portals' render may unmount the body, which cancels the paint.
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

/**
 * What every Markdown-bearing element does once mounted, in the layout phase of the commit
 * (`renderWithEngine`, which says why that phase): `tree`, the reading Go made of a stored
 * text, is drawn and handed to `paint`; a text Dispatch does not store, which carries no tree,
 * has `markdown` parsed here instead and handed to `paint` the same way; and without an engine,
 * a tree the schema refuses or a parse the engine refuses, `markdown` is written as literal text
 * into the element, or, in an Inbox open's scope, into an element of its own
 * (`data-markdown-source`) tagged as a text holder is, with `isFallback` set. A dispatch://
 * reference stays literal text to Markdown (it isn't a scheme GFM autolinks), so bare refs then
 * get wrapped into real links; a
 * Dispatch dashboard URL, at any of its origins, is already a real link by then (GFM autolinked
 * it, or the author wrote it as Markdown link syntax). Either way, every reference anchor gets its
 * href rewritten to the SPA route and its text handed to a portal-mounted `RefLink` for the
 * resolved title. Every paint is built off the page and these passes run on it there; its
 * portals mount into it before any block of it goes on the page - in the commit's own render, or
 * with `flushSync` from a later task - so a block that holds a reference shows what its `RefLink`
 * draws first when it lands, never an emptied link. A preserving paint, whose reconciler keeps a
 * live anchor of the paint before in place of a built one, mounts each built anchor's portal at
 * the end of the task that put that anchor on the page, still before the browser paints it, and
 * none into an anchor the reconciler leaves off the page.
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
 * rendered it. A stored text does not wait for a parse: its tree is drawn in that commit or in
 * slices if it is large. Until a parse lands, `isPending` is set and the element holds the body's
 * own literal text - selectable, under nothing - unless it already holds a paint of an earlier
 * source, which it keeps instead, so a streaming turn never flips back to its source between
 * frames. Every paint, the pending one included, recomputes the ask hosts, the reference anchors
 * and the picture anchors in the same callback, so no portal is left pointing into a page that
 * has been replaced; a kept paint replaces nothing and keeps the portals it has. `onRendered`
 * fires on the paint that formats the body, never on the pending one. The very first bodies a page
 * draws wait for the engine to load, a stored or short text with nothing in its element: in an
 * Inbox open's scope such a body is pending from the commit that mounts it until the engine
 * answers, and outside one it is not.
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
 * second time: `ViewportAnchor` measures once per commit and `use-follow-latest.ts` places the
 * reader once. So the late paint keeps the reader's place itself, for as long as it is landing
 * - the page's own keeper and no copy of it (`features/doc/readers-place.ts`'s
 * `keepTheReadersPlace`), so a body formatting in the Inbox's reading column holds the reader
 * by scrolling that column rather than the page it does not move. It answers every batch where
 * the batch is seen and holds to wherever the reader has scrolled to meanwhile, and tells
 * `use-follow-latest.ts` about itself (`onMarkdownLatePaint`), which places the reader again
 * where Jump to latest had placed them at the turn that just formatted.
 *
 * A body of more nodes than one task puts into the page (`paintsAcrossTasks`) is sliced if the
 * surface gave a `paintInSlices` or `buildInSlices` callback. It is built a piece at a time and
 * put into the page a batch at a time. Each task does at most `SLICE_MS` of off-page work and
 * ends on a batch that reached the page (`SliceYield`). This splits both the work of building the
 * 16,000 elements of an 8,000-item list and the browser's layout work. The body fills over
 * those tasks, replacing the literal source after a worker parse or starting from nothing for
 * a stored body. It stays pending until the last piece, even for a stored body or a cached
 * parse on mount that did not wait for the worker. The new portals mount into the built body
 * before its first batch goes in; diagrams and `onRendered` wait for the complete paint. A newer
 * ready answer cancels an unfinished replacement, restoring
 * the prior body before starting the next paint. A preserving paint keeps unchanged nodes and portal
 * children in place, and finishes before the newest ready answer is allowed to paint.
 * If reconciliation fails, the body shows the failed frame's source as text with its references
 * linked. It stays pending if a newer frame is owed; otherwise the source is the final fallback.
 * A frame whose answer is still owed leaves either paint running. Repainting the same source and tree
 * normally takes one task, but still waits its turn if a preserving paint is running.
 *
 * In the selected Inbox result's scope every text holder a paint builds carries the body's
 * identifier (`inboxOpenTiming`) from the moment it is built, and so does every picture, an
 * inline body's its own (`DispatchPicture`), so Chromium times each one's first paint; an add-on
 * that replaces a tagged element gives its drawing the same tag. The paint is the same whether or
 * not an open is timed. A new identifier (the result selected again) builds the body again off
 * the page in slices, mounts its portals into the new blocks beside the old blocks' own, draws
 * what the add-ons hold cached on them and decodes each picture whose old image had loaded, for
 * at most a second (`DECODE_WAIT_MS`), all before the first new block goes in; then
 * the new blocks replace the old from the top, a batch a task, the reader kept in place
 * (`swapInBlocks`). The body stays pending until the last batch, and the old portals go with it.
 * Any other change draws again only as above.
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
    inboxOpenTiming,
    inInboxScope = false,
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
  const onRenderedRef = useRef(onRendered);
  useLayoutEffect(() => {
    onRenderedRef.current = onRendered;
  }, [onRendered]);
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
  /** The references the last paint drew its portals from, kept whether or not the caller asks
   *  for them, so a caller that starts asking is told what is already drawn. */
  const anchoredReferences = useRef<ReferenceLinking | undefined>(undefined);
  const [pictureAnchors, setPictureAnchors] = useState<readonly PictureAnchor[]>(NO_PICTURES);
  const [askHosts, setAskHosts] = useState<readonly AskBlockHost[]>(NO_ASK_HOSTS);
  /** The identifier the element's paint was built with, which its portals' keys carry. */
  const [portalTiming, setPortalTiming] = useState<string | undefined>(undefined);
  /** Whether the element's paint was drawn in an Inbox result's scope (`inInboxScope`). */
  const [portalInScope, setPortalInScope] = useState(false);
  /** The portals of a paint not yet wholly on the page, mounted beside the element's own until it
   *  lands (`stage`). */
  const [staged, setStaged] = useState<PortalSet | undefined>(undefined);
  const [isFallback, setIsFallback] = useState(false);
  const [isPending, setIsPending] = useState(false);
  /** The last complete formatted source in the element. */
  const painted = useRef<string | undefined>(undefined);
  /** The last complete display tree painted in the element. */
  const paintedTree = useRef<DisplayTree | undefined>(undefined);
  /** The identifier the element's text holders carry, and its pictures, which a paint for a new
   *  one builds again. */
  const shownTiming = useRef<string | undefined>(undefined);
  /** The pictures the element's paint holds, which a new build pairs with its own. */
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
  /** Whether the reader has been shown a pending element, so the paint that formats it replaces
   *  something they are already reading. */
  const wasPending = useRef(false);
  /** Whether React is running the paint effect now, so a portal state set in it renders before the
   *  browser paints; a paint in a later task commits its portals itself (`stage`). */
  const inCommit = useRef(false);

  /** An older worker answer may reach the page while a newer one is owed, but never after an
   *  answer for a later render was accepted. */
  const renders = useRef(0);
  const readyRender = useRef(0);
  const replacingPaint = useRef<(() => void) | undefined>(undefined);
  /** A running preserving paint and the latest ready answer, if one arrived while it ran. */
  const preservingPaint = useRef<PreservingPaintRunner | undefined>(undefined);
  const drawing = useRef<(() => void) | undefined>(undefined);
  /** The release of a reselection's hold on the diagrams the element's blocks were waiting for,
   *  from the cancel of their draws until the paint asks for its own (`holdMermaidDrawings`). */
  const heldDiagrams = useRef<(() => void) | undefined>(undefined);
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
      heldDiagrams.current?.();
      cellLines.current?.stop();
      cellLines.current = undefined;
    },
    []
  );

  // A ref can point to a different element even when none of the paint dependencies changed.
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
    /** Whether a frame newer than this render's source is still owed, which is what leaves the
     *  element marked pending through a paint of an older one. */
    const owed = (): boolean => render !== renders.current;

    function setAnchors(anchors: PortalAnchors): void {
      setReferenceAnchors(anchors.references);
      setPictureAnchors(anchors.pictures);
      anchoredReferences.current = references;
      if (tracksDrawn.current) setDrawnReferences(references);
    }

    /** Sets the portals mounted beside the element's own: in the paint effect React renders them
     *  before the browser paints, and from any later task `flushSync` renders them in that task. */
    function setStagedNow(portals: PortalSet | undefined): void {
      if (inCommit.current) setStaged(portals);
      else flushSync(() => setStaged(portals));
    }

    /** Mounts `prepared`'s portals into its anchors beside the element's own, before the browser
     *  paints a block holding one (`setStagedNow`). A paint that holds no portal sets no state. */
    function stage(prepared: PreparedPaint): void {
      const { asks, pictures, references } = prepared;
      if (asks.length === 0 && pictures.length === 0 && references.length === 0) return;
      setStagedNow({ ...prepared, inScope: inInboxScope, timing: inboxOpenTiming });
    }

    /** Makes `drawn`, now on the page, the element's paint: its portals keep the components
     *  `stage` mounted for them, and those of the paint it replaced go. */
    function land(drawn: PreparedPaint): void {
      setAskHosts(drawn.asks);
      setAnchors(drawn);
      setPortalTiming(inboxOpenTiming);
      setPortalInScope(inInboxScope);
      setStaged(undefined);
      shownTiming.current = inboxOpenTiming;
      shownPictures.current = drawn.pictures;
    }

    /** The literal source: in an Inbox open's scope in an element of its own, tagged as a text
     *  holder is where the body has an identifier, so a paint for a new identifier builds it
     *  again and a part's text box sees the formatting replace it; elsewhere straight in the
     *  element, whose own `elementtiming`, the caller's, then times the text's paint. */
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
    }

    function applyPaint({ engine, openMermaidFence, parsed }: MarkdownRendering): void {
      // A paint for a new identifier draws the same diagrams again, a reselection's once its
      // blocks are on the page: each source the blocks shown wait on is held until then.
      if (
        inboxOpenTiming !== undefined &&
        painted.current !== undefined &&
        shownTiming.current !== inboxOpenTiming
      ) {
        heldDiagrams.current ??= holdMermaidDrawings(element);
      }
      drawing.current?.();
      drawing.current = undefined;
      /** Gives up the hold, once the paint has asked for what it draws or draws none. */
      const releaseDiagrams = (): void => {
        const release = heldDiagrams.current;
        heldDiagrams.current = undefined;
        release?.();
      };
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
        // From a later task (a parse answer, a slice) the flag is committed in that task, with
        // the paint it settles: a frame between the two would show the paint's moves under a
        // mutation that came after them, which the Inbox open's watch reads as unsettled.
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
      /** Keeps each table cell's one-line width, which the table rules make its column's
       *  narrowest, from now on (`drawCellLineWidths`). */
      const drawCellLines = (): void => {
        if (cellLines.current === undefined) {
          cellLines.current = { element, stop: drawCellLineWidths(element) };
        }
      };
      // In an Inbox open's scope, before any cell of this paint reaches the page: the drawer reads
      // each cell it sees come in the animation callbacks of the next frame, before that frame
      // paints it, so no width written later moves a cell the open has seen painted.
      if (inboxOpenTiming !== undefined && holdsTable(parsed)) drawCellLines();
      const beforeAttach = references === undefined ? prepareDraftMarkdown : undefined;
      const askDocument = references === undefined || Card === undefined ? undefined : parsed;
      const reparse = (source: string) => engine.parse(source, softBreaks, rawHtml);
      const paintHeld = heldForPaint.current;
      const paintEngine = paintHeld ? { ...engine, serializer: engine.heldSerializer } : engine;
      /** Runs the link pass, the host's pass over what it linked, `decorate` and the picture pass
       *  over `draft`, a paint not yet on the page that `beforeAttach` has seen, and finds its
       *  decision cards' shells. */
      const readyPortals = (draft: HTMLElement): PreparedPaint => {
        return {
          asks: askDocument === undefined ? NO_ASK_HOSTS : collectAskHosts(draft, askDocument),
          ...portalAnchors(draft, decorate, transformReferences, references, host),
        };
      };
      /** Readies `draft`, whose every anchor goes on the page, and mounts every portal into it
       *  (`stage`). */
      const prepare = (draft: HTMLElement): PreparedPaint => {
        const prepared = readyPortals(draft);
        stage(prepared);
        return prepared;
      };
      /** Draws `target`'s code colours, snippets and diagrams, each at once where its add-on holds
       *  it cached, and answers the cancel of those still owed. */
      const drawAddOns = (target: HTMLElement, openFence: boolean | undefined): (() => void) => {
        const stopHighlighting = drawCodeHighlights(target);
        // After the highlighter's pass, so a snippet that draws from a kept answer here colours
        // its own lines once (`drawGitHubSnippets`).
        const stopSnippets = drawGitHubSnippets(target);
        const stopDiagrams = drawMermaidDiagrams(target, parsed, markdown, reparse, openFence);
        return () => {
          stopHighlighting();
          stopSnippets();
          stopDiagrams();
        };
      };
      const finish = (prepared: PreparedPaint, openFence = openMermaidFence): void => {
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
        // Pay layout for a visible batch, not for all batches on the next geometry read.
        // A folded body owes no layout until it is shown.
        if (element.closest(`[${OUTLINE_HIDDEN_ATTR}]`) === null) element.getBoundingClientRect();
      };

      // A paint for a new identifier (the result selected again) builds every text holder again,
      // tagged anew, and swaps it in. A preserving body does too, since its reconciler would keep
      // the holders tagged with the identifier before.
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
            // A preserving body's next paint reconciles with these nodes, so their authored
            // attributes are remembered as an attach remembers them, before portals and add-ons
            // write into them.
            if (retained !== undefined) rememberSubtree(built);
            stage(rebuilt);
            // Its portals are on the new blocks by the next task: React renders them at the end
            // of the commit that set them, or `stage` rendered them already.
            yield "page";
            // Only what the add-ons hold cached draws here; an answer still owed draws once the
            // blocks are on the page, as on any paint (`finish`), and a held body draws none.
            if (!paintHeld) drawAddOns(built, openFence)();
            const decoding = decodeLoadedPictures(shownPictures.current, rebuilt.pictures);
            if (decoding !== undefined) yield decoding;
            outlets = paintOutlets(rebuilt);
            yield* swapInBlocks(element, built, outlets);
          } catch (error) {
            // A rebuild that fails never reaches `finish`, which gives up the diagrams' hold, the
            // reader's place and the staged portals and settles the pending mark.
            releaseDiagrams();
            setStaged(undefined);
            settlePending();
            throw error;
          }
          // A preserving body's runner lands its paint in the paint's own last step, and its next
          // paint reconciles with the blocks swapped in.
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
        if (replacesPending || replaceInSlices !== undefined) {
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
        let running = true;
        const stop = paintAcrossTasks(
          replaceInSlices(element, parsed, paintEngine, taskComments, inboxOpenTiming, (built) => {
            beforeAttach?.(built);
            prepared = prepare(built);
            return paintOutlets(prepared);
          }),
          layoutBatch,
          () => {
            running = false;
            replacingPaint.current = undefined;
            if (prepared === undefined) throw new Error("A sliced paint never prepared its body.");
            painted.current = markdown;
            paintedTree.current = tree;
            finish(prepared);
          }
        );
        // The first slice runs immediately and can be the last one.
        if (running) {
          replacingPaint.current = () => {
            stop();
            releasePlace();
            setStaged(undefined);
          };
        }
        return;
      }

      const previous = blockPaint.current?.element === element ? blockPaint.current : undefined;
      const large = paintsAcrossTasks(parsed);
      const inSlices = (previous === undefined || first) && (large || previous?.large === true);
      let reconciling = false;
      const fromMarkdown = tree === undefined;
      /** The draft's portals, which mount only for the anchors the reconciler has put on the page:
       *  where it keeps a live anchor of the paint before, the draft's own never goes there. */
      let drafted: PreparedPaint | undefined;
      /** The draft's portals staged at the end of the last task: one for each anchor then on the
       *  page. */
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
        // A sliced paint, including one from the parse cache, can land after its own commit.
        if (replacesPending || inSlices) {
          releaseTheirPlace = keepTheReadersPlace(element);
        }
        const openFence = openMermaidFence ?? endsInOpenMermaidFence(parsed, markdown, reparse);
        const draft = inSlices
          ? yield* retained.build(parsed, paintEngine, taskComments, inboxOpenTiming)
          : document.createElement("div");
        if (!inSlices) paint(draft, parsed, paintEngine, taskComments, undefined, inboxOpenTiming);
        beforeAttach?.(draft);
        // Run the link pass on fresh nodes so it cannot empty a retained portal's host.
        const prepared = readyPortals(draft);
        drafted = prepared;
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
        // The last task's anchors, whose portals mount before the browser paints them.
        stageAttached();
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
          setStaged(undefined);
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
      // The engine still loading answers a stored or short text nothing yet, and the element
      // shows nothing of it: in an Inbox open's scope it is pending until the engine answers, so
      // the open's watch holds for it as for a body still formatting.
      if (!answered && inInboxScope) setIsPending(true);
      if (inInboxScope) {
        diagTrace("mdRender", {
          answered,
          children: element.childElementCount,
          len: markdown.length,
          retained: retained !== undefined,
          text: (element.textContent ?? "").length,
          timing: inboxOpenTiming?.slice(-14) ?? null,
          tree: tree !== undefined,
        });
      }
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

  // Viewport entry activates previews on the existing paint, not the Markdown source.
  useLayoutEffect(() => {
    if (!held) startDecorations.current?.();
  }, [held]);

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

  const shown = useHeldMarkdown(referenceAnchors, pictureAnchors);
  const coming = useHeldMarkdown(staged?.references ?? NO_ANCHORS, staged?.pictures ?? NO_PICTURES);
  /** One paint's portals, keyed by the identifier it was built with and by the element each
   *  mounts into, so the portals of two paints mounted at once never share a key. */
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
    portals: [
      ...portalsOf(shown, askHosts, portalTiming, portalInScope),
      ...(staged === undefined
        ? []
        : portalsOf(coming, staged.asks, staged.timing, staged.inScope)),
    ],
  };
}
