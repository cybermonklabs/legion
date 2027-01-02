import type { DisplayTree } from "@legion/contracts";
import { drawCellLineWidths, type ProseMirrorNode } from "@legion/proof-editor/display";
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
import {
  type MarkdownTableViews,
  useMarkdownTableViews,
} from "../../components/markdown-table-state";
import { keepTheReadersPlace } from "../../lib/readers-place";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { drawAgentTimestamps } from "./agent-timestamps";
import { drawCodeHighlights } from "./code-highlighting";
import { registerBodyReferences } from "./copy-references";
import type { PictureAnchor } from "./DispatchPicture";
import { drawGitHubSnippets } from "./github-snippets";
import { releaseHeldImages, useHeldMarkdown } from "./held-markdown";
import {
  type DecorateMarkdown,
  type FocusedNode,
  type FocusHold,
  type HeldFocus,
  holdFocus,
  NO_ANCHORS,
  NO_PICTURES,
  type PortalAnchors,
  portalAnchors,
  prepareDraftMarkdown,
  type TransformReferenceAnchors,
} from "./markdown-anchors";
import { TextAskCard } from "./markdown-cards";
import {
  type AnswerSlot,
  loadedTablePart,
  type MarkdownEngine,
  type MarkdownRendering,
  type RawHtml,
  renderWithEngine,
  type SoftBreaks,
} from "./markdown-engine";
import {
  ATTACH_BATCH,
  bindPaint,
  collectAskHosts,
  NO_ASK_HOSTS,
  type PreparedPaint,
  PreservingPaintRunner,
  paintAcrossTasks,
  paintOutlets,
  paintsAcrossTasks,
} from "./markdown-paint";
import { MarkdownPortals as BodyPortals, type PortalledParts } from "./markdown-portals";
import { registerTableCopies, type TableClipboardEngine } from "./markdown-table-copy";
import type { PostTableEntry } from "./markdown-table-post-host";
import {
  drawMermaidDiagrams,
  endsInOpenMermaidFence,
  lastMermaidCodeBlock,
} from "./mermaid-diagrams";
import { PostTableFrames } from "./post-table-frames";
import type { ReferenceAnchor, ReferenceLinking } from "./RefLink";
import type { PaintOutlets, SliceYield } from "./reconcile-markdown";
import { hostLinksReferences, useReferenceHost } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  type ClassifyStandaloneParagraph,
  collectParagraphHosts,
  NO_PARAGRAPH_HOSTS,
  ParagraphReadTiming,
  type StandaloneParagraphHost,
  type TimedParagraphHost,
} from "./standalone-paragraphs";
import type { TaskCommentScope } from "./task-comments";
import { drawDateMentions } from "./time-link";
import { sameDisplayTree } from "./tree-fragment";
import { useHoldsTreeRow } from "./tree-row-words";

function drawAgentPostTimes(body: ParentNode): void {
  drawAgentTimestamps(body);
  drawDateMentions(body);
}

interface CellLineWatch {
  readonly element: HTMLElement;
  readonly stop: () => void;
}

export type BeforeMarkdownAttach = (body: ParentNode) => void;

export type PaintMarkdown = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: Pick<MarkdownEngine, "renderSpec" | "serializer">,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach,
  tableKey?: string
) => void;

interface TablePortals {
  readonly decorateRows?: DecorateMarkdown;
  readonly engine: TableClipboardEngine;
  readonly frames: readonly PostTableEntry[];
  readonly views: MarkdownTableViews;
}

interface RenderedPortals extends PortalledParts {
  readonly tables?: TablePortals;
}

export interface RenderedMarkdown {
  drawnReferences: ReferenceLinking | undefined;
  isFallback: boolean;
  isPending: boolean;
  isSource: boolean;
  portals: RenderedPortals;
}

export type PaintMarkdownInSlices = (
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  beforeAttach?: BeforeMarkdownAttach,
  tableKey?: string
) => Generator<SliceYield>;

type BuildMarkdownInSlices = (
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  taskComments: TaskCommentScope,
  tableKey?: string
) => Generator<undefined, HTMLElement>;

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
  tableKey?: string;
  wholeText?: boolean;
  taskComments: TaskCommentScope;
} & (
  | { readonly paintInSlices?: PaintMarkdownInSlices; readonly buildInSlices?: never }
  | { readonly paintInSlices?: never; readonly buildInSlices: BuildMarkdownInSlices }
);

type LatePaintListener = (element: HTMLElement) => void;

const latePaintListeners = new Set<LatePaintListener>();

export function onMarkdownLatePaint(listener: LatePaintListener): () => void {
  latePaintListeners.add(listener);
  return () => {
    latePaintListeners.delete(listener);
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
    tableKey,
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
  const tableScope = hostLinksReferences(host) ? tableKey : undefined;
  const views = useMarkdownTableViews();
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
  const [tables, setTables] = useState<TablePortals>();
  const drawnTables = useRef<TablePortals>(undefined);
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
        readonly tableScope: string | undefined;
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
      drawnTables.current = undefined;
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

    function releaseFocus(hold: FocusHold): void {
      hold.release();
      if (focusHold.current?.hold === hold) focusHold.current = undefined;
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
      releaseFocus(hold);
    }

    function showSource(carried?: FocusedNode): void {
      const hold = holdTheFocus(carried, false);
      element.replaceChildren(document.createTextNode(markdown));
      markSource(true);
      setAskHosts(NO_ASK_HOSTS);
      drawnTables.current = undefined;
      setTables(undefined);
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
      const localizeTimestamps = localizeAgentTimestamps ? drawAgentPostTimes : drawDateMentions;
      const beforeAttach = (body: ParentNode): void => {
        localizeTimestamps(body);
        if (references === undefined) prepareDraftMarkdown(body);
        const previousFrames = drawnTables.current?.frames;
        if (
          retained === undefined &&
          tableScope !== undefined &&
          previousFrames !== undefined &&
          body instanceof HTMLElement
        ) {
          loadedTablePart()?.stagePostTableHints(body, parsed, tableScope, previousFrames);
        }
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
        const previousFrames = drawnTables.current?.frames;
        const block = blockPaint.current;
        const swapped =
          block === undefined || previousFrames === undefined
            ? undefined
            : new Map<HTMLElement, HTMLElement>();
        const frames =
          tableScope === undefined
            ? undefined
            : loadedTablePart()?.postTableHosts(
                element,
                parsed,
                tableScope,
                views,
                previousFrames,
                swapped
              );
        if (block !== undefined && swapped !== undefined && swapped.size > 0) {
          const outlets = new Map(block.outlets);
          for (const [fresh, kept] of swapped) {
            const outlet = outlets.get(fresh);
            if (outlet === undefined) continue;
            outlets.delete(fresh);
            outlets.set(kept, outlet);
          }
          blockPaint.current = { ...block, outlets };
        }
        drawnTables.current =
          frames === undefined || frames.length === 0
            ? undefined
            : { decorateRows: localizeTimestamps, engine, frames, views };
        setTables(drawnTables.current);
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
          paint(element, parsed, paintEngine, taskComments, beforeAttach, tableScope);
          painted.current = markdown;
          paintedTree.current = tree;
          finish();
          return;
        }
        setIsPending(true);
        const restoresSource = showsSource.current;
        let running = true;
        const fail = (): void => {
          replacingPaint.current = undefined;
          try {
            hold.restore();
            if (running) markSource(restoresSource);
            if (!settlePending()) onPaintFailedRef.current?.();
          } finally {
            releaseFocus(hold);
          }
        };
        const stop = paintAcrossTasks(
          replaceInSlices(element, parsed, paintEngine, taskComments, beforeAttach, tableScope),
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
              releaseFocus(hold);
            }
          };
        }
        return;
      }

      const last = blockPaint.current;
      const previous =
        last?.element === element &&
        (last.tableScope === tableScope || drawnTables.current === undefined)
          ? last
          : undefined;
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
          ? yield* retained.build(parsed, paintEngine, taskComments, tableScope)
          : document.createElement("div");
        if (!inSlices) paint(draft, parsed, paintEngine, taskComments, undefined, tableScope);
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
        if (tableScope !== undefined) loadedTablePart()?.opaqueFrameControls(draft, outlets);
        yield;
        if (drawnTables.current !== undefined) {
          focus = holdTheFocus(undefined, inSlices);
        }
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
        blockPaint.current = { element, fromMarkdown, large, outlets: liveOutlets, tableScope };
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
                showSource(focus?.focused());
              }
            } finally {
              if (!queued) onPaintFailedRef.current?.();
            }
          }
          if (focus !== undefined && focusHold.current?.hold === focus) {
            try {
              focus.restore();
            } finally {
              releaseFocus(focus);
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
    tableScope,
    taskComments,
    transformReferences,
    tree,
    wholeText,
    views,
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
    if (tables === undefined || tableScope === undefined) return;
    return registerTableCopies(
      tables.frames.map(({ frame }) => frame),
      tables.engine
    );
  }, [tableScope, tables]);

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
      tables: tableScope === undefined ? undefined : tables,
    },
  };
}

export function MarkdownPortals({ tables, ...body }: RenderedPortals): ReactNode {
  return (
    <>
      <BodyPortals {...body} />
      {tables === undefined || tables.frames.length === 0 ? null : <PostTableFrames {...tables} />}
    </>
  );
}
