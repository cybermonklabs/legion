import type { DispatchReadingSurface } from "@legion/contracts";
import {
  blockIdOf,
  type ChangeDecorations,
  type DocumentJSON,
  documentFromJSON,
  drawDisplayTree,
  findBlockHost,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { useNavigate } from "react-router-dom";
import type { ArtifactBlock, Ask, DisplayTree } from "../../api/types";
import { newestTimeFirst } from "../../lib/timestamps";
import { useMargin } from "../margin/margin-context";
import { finishBlock, replaceDrawnBlocksInSlices } from "../refs/MarkdownBody";
import {
  loadedEngine,
  type MarkdownEngine,
  markdownClassName,
  warmMarkdownRenderer,
} from "../refs/markdown-engine";
import { DECORATION_ATTRIBUTE } from "../refs/mermaid-diagrams";
import { isPlainClick } from "../refs/picture-lightbox";
import { WordedLinksMarked } from "../refs/RefLink";
import {
  ReadApart,
  ReadTogether,
  useFirstWaveMounted,
  useHoldReadsTogether,
} from "../refs/reference-reads-together";
import { RecordIssue } from "../refs/role-holders";
import type { DocumentOwner } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import {
  ATTACH_BATCH,
  type PaintMarkdownInSlices,
  useRenderedMarkdown,
} from "../refs/useRenderedMarkdown";
import { useTextReferences } from "../refs/useTextReferences";
import { AskBlockCard } from "./AskBlockCard";
import { BLOCK_ID_ATTRIBUTE } from "./block-id";
import { type ChangeBaseline, changeMarksAgainst } from "./change-marks";
import { editorStylesLoaded, loadEditorStyles } from "./editor-styles";
import { embedHighlight, type Highlight } from "./highlight";
import { BlockReferenceRail, type BlockReferenceRailItem } from "./panels/BlockReferenceRail";
import { placeInView } from "./readers-place";
import { refocusWhenSettled } from "./refocus-when-settled";
import { compiledBlockSchema } from "./schema";
import type { ThreadPlacement } from "./thread-place";
import {
  type AskBlockHost,
  nameTypedBlock,
  recordsAnswerState,
  type ServedAsk,
  TYPED_BLOCK_TYPE_ATTRIBUTE,
  type TypedBlockNames,
} from "./typed-block-drawing";

/** A document's last batch has landed. A reader can now tell if a block is absent. */
export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";
const THREAD_ANCHOR = "data-dispatch-thread-anchor";
const KEPT_ELEMENTS =
  "[data-dispatch-thread-slot], [data-dispatch-ask-header], [data-dispatch-ask-footer]";
// The editor's pulse (`@legion/proof-editor`'s `src/editor-highlights.ts`): one class and one
// length for a quote it centres, so a past version and the live editor pulse alike.
const PULSE_CLASS = "dispatch-mark-pulse";
const PULSE_DURATION_MS = 1200;
const typedBlocks = new Set(compiledBlockSchema.types.map(({ name }) => name));

export interface DocumentViewProps {
  artifactId: string;
  issueKey: string | null;
  owner?: DocumentOwner;
  mode: "display";
  text: { markdown: string; tree?: DisplayTree; blocks?: readonly ArtifactBlock[] };
  surface: DispatchReadingSurface;
  blockAsks: readonly Ask[];
  servedAsk?: (blockId: string) => ServedAsk | undefined;
  /** The block whose ask card the host draws outside this document. */
  hostedBlockId?: string;
  readOnly: boolean;
  rowResolution: boolean;
  onAskAnswered?: (askId: string) => void;
  /** The thread drawn in its anchor's slot. The host hands its own object through unchanged, so
   *  the composer census follows `children` from the host to this slot. */
  thread?: {
    markId: string | null;
    children: ReactNode;
  };
  /** Where `thread` is anchored, read only with a thread. */
  threadAnchor?: {
    /** The anchor's own block, which names the thread's slot; `threadPlacement` says where the
     *  thread is drawn. */
    blockId: string;
    /** The Inbox row, so changing its placement does not remount the thread. */
    item?: string;
  };
  threadPlacement?: ThreadPlacement;
  highlight?: Highlight;
  changeBaseline?: ChangeBaseline;
  blockReferences?: boolean;
  onDrawn?: () => void;
  onRefused?: (reason: string) => void;
  onHighlightMissing?: (missing: boolean) => void;
  keepServerAttributes?: boolean;
  /** Replaces each non-ask typed block's type and attribute labels with the host's words.
   *  Without this prop, the schema's tokens are drawn. Every data attribute, id, value and link
   *  stays unchanged. Keep this object stable to avoid repainting the document. */
  typedBlockNames?: TypedBlockNames;
}

type CardData = Pick<
  DocumentViewProps,
  "blockAsks" | "hostedBlockId" | "owner" | "servedAsk" | "readOnly" | "rowResolution" | "surface"
> & { onAnswered: (askId: string) => void };
const DocumentCards = createContext<CardData | null>(null);

/** An ask card the host draws around the document answers its own question: only the inner card
 *  of the block named `hostedBlockId` is withheld, never the block's text or any other card. */
function DocumentAskCard({ host }: { host: AskBlockHost }): ReactNode {
  const card = useContext(DocumentCards);
  if (card === null) throw new Error("A document ask card needs its document.");
  const blockId = blockIdOf(host.node) ?? "";
  if (blockId === card.hostedBlockId) return null;
  const storedAnswer =
    card.surface === "document-version-body" && recordsAnswerState(host.node.attrs);
  return (
    // The card's own words (an answer, its thread) mark a worded issue link as the card does
    // everywhere; only the document's text draws one as its words alone (`DrawnDocument`).
    <WordedLinksMarked.Provider value={true}>
      <AskBlockCard
        ask={card.blockAsks.find((ask) => ask.block_id === blockId)}
        host={host}
        inBody={false}
        onAnswered={card.onAnswered}
        owner={card.owner}
        readOnly={card.readOnly}
        rowResolution={card.rowResolution}
        served={storedAnswer ? undefined : card.servedAsk?.(blockId)}
      />
    </WordedLinksMarked.Provider>
  );
}

const documentAsks = { Card: DocumentAskCard };

function stripMintedIds(node: DocumentJSON): DocumentJSON {
  node.content?.forEach(stripMintedIds);
  if (node.attrs !== undefined && !typedBlocks.has(node.type) && "blockId" in node.attrs) {
    // Node.toJSON exposes attrs shared with its schema, so only mutate the new JSON object.
    const attrs = { ...node.attrs };
    delete attrs.blockId;
    Object.assign(node, { attrs });
  }
  return node;
}

function sliceDecorations(
  changes: ChangeDecorations | undefined,
  childCount: number
): (from: number, to: number) => ChangeDecorations | undefined {
  let textStart = 0;
  let widgetStart = 0;
  return (from, to) => {
    if (changes === undefined) return undefined;
    const text = [];
    const widgets = [];
    // The lists from changeMarksAgainst are already in document order. A widget immediately
    // before a slice belongs to that slice; the last slice also takes end-of-document widgets.
    while (textStart < changes.text.length && changes.text[textStart].blockIndex < to) {
      const mark = changes.text[textStart++];
      text.push({ ...mark, blockIndex: mark.blockIndex - from });
    }
    const widgetEnd = to === childCount ? to + 1 : to;
    while (
      widgetStart < changes.widgets.length &&
      changes.widgets[widgetStart].blockIndex < widgetEnd
    ) {
      const widget = changes.widgets[widgetStart++];
      widgets.push({ ...widget, blockIndex: widget.blockIndex - from });
    }
    return text.length === 0 && widgets.length === 0 ? undefined : { text, widgets };
  };
}

interface Replacement {
  id: string;
  from: number;
  to: number;
  createdAt: string;
  content: string;
}

function newerReplacement(a: Replacement, b: Replacement): boolean {
  const order = newestTimeFirst(a.createdAt, b.createdAt);
  return order < 0 || (order === 0 && a.id > b.id);
}

function replacementWinners(parsed: ProseMirrorNode): Map<string, Replacement> {
  const ranges = new Map<string, Replacement>();
  parsed.descendants((node, pos) => {
    if (!node.isInline) return true;
    for (const { attrs, type } of node.marks) {
      if (type.name !== "proofSuggestion" || attrs.kind !== "replace" || attrs.status !== "pending")
        continue;
      if (typeof attrs.id !== "string") continue;
      const range = ranges.get(attrs.id);
      if (range === undefined) {
        ranges.set(attrs.id, {
          id: attrs.id,
          from: pos,
          to: pos + node.nodeSize,
          createdAt: typeof attrs.createdAt === "string" ? attrs.createdAt : "",
          content: typeof attrs.content === "string" ? attrs.content : "",
        });
      } else {
        range.to = pos + node.nodeSize;
      }
    }
    return false;
  });
  const winners = new Map<string, Replacement>();
  for (const range of ranges.values()) {
    const key = `${range.from}:${range.to}`;
    const previous = winners.get(key);
    if (previous === undefined || newerReplacement(range, previous)) winners.set(key, range);
  }
  return new Map(Array.from(winners.values(), (winner) => [winner.id, winner]));
}

function resolvedComments(tree: DocumentJSON, resolved = new Set<string>()): ReadonlySet<string> {
  // Proof's comment mark schema only declares id and by. Its served state lives in the JSON.
  for (const { type, attrs } of tree.marks ?? []) {
    if (type === "proofComment" && attrs?.resolved === true && typeof attrs.id === "string") {
      resolved.add(attrs.id);
    }
  }
  for (const node of tree.content ?? []) resolvedComments(node, resolved);
  return resolved;
}

function decorateMarks(
  element: HTMLElement,
  resolved: ReadonlySet<string>,
  replacements: ReadonlyMap<string, Replacement>
): void {
  const ends = new Map<string, HTMLElement>();
  for (const span of element.querySelectorAll<HTMLElement>("span[data-proof][data-id]")) {
    const { id, proof, status, kind } = span.dataset;
    if (id === undefined) continue;
    if (proof === "comment" && !resolved.has(id)) span.classList.add("mark-comment");
    if (proof !== "suggestion") continue;
    // The editor sheet styles data-kind as well as the pane's classes. Inactive suggestions
    // keep their ids but must not pick up those editor colors.
    if (status !== "pending" || (kind === "replace" && !replacements.has(id))) {
      delete span.dataset.kind;
      continue;
    }
    if (kind === "insert") span.classList.add("mark-insert");
    if (kind === "delete") span.classList.add("mark-delete");
    if (kind === "replace") {
      span.classList.add("mark-replace", "mark-delete");
      ends.set(id, span);
    }
  }
  for (const [id, end] of ends) {
    const insert = element.ownerDocument.createElement("span");
    insert.className = "mark-replace-insert mark-insert";
    insert.dataset.markId = id;
    insert.setAttribute(DECORATION_ATTRIBUTE, "");
    insert.textContent = replacements.get(id)?.content ?? "";
    // Equal ranges can have nested spans. Put the new words outside the old marks.
    let after = end;
    while (
      after.nextSibling === null &&
      after.parentElement?.matches("span[data-proof][data-id]")
    ) {
      after = after.parentElement;
    }
    after.after(insert);
  }
}

function topLevelIds(parsed: ProseMirrorNode): ReadonlySet<string> {
  const ids = new Set<string>();
  parsed.forEach((node) => {
    const id = blockIdOf(node);
    if (id !== null) ids.add(id);
  });
  return ids;
}

function referenceCounts(
  blocks: readonly ArtifactBlock[] | undefined,
  ids: ReadonlySet<string>
): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  if (blocks === undefined) return counts;
  const ordered = [...new Map(blocks.map((block) => [block.id, block])).values()].sort(
    (a, b) => a.from - b.from || b.to - a.to
  );
  for (const [index, block] of ordered.entries()) {
    if (!ids.has(block.id)) continue;
    let count = block.references.asks + block.references.comments;
    if (block.type !== "table") {
      let coveredByTable = -1;
      for (let i = index + 1; i < ordered.length && ordered[i].from < block.to; i += 1) {
        const nested = ordered[i];
        if (nested.to > block.to || ids.has(nested.id) || nested.to <= coveredByTable) continue;
        count += nested.references.asks + nested.references.comments;
        if (nested.type === "table") coveredByTable = nested.to;
      }
    }
    if (count > 0) counts.set(block.id, count);
  }
  return counts;
}

interface KeptFocus {
  element: HTMLElement;
  start: number | null;
  end: number | null;
}

function saveFocus(root: HTMLElement): KeptFocus | undefined {
  const element = root.ownerDocument.activeElement;
  if (
    !(element instanceof HTMLElement) ||
    !root.contains(element) ||
    !element.closest(KEPT_ELEMENTS)
  ) {
    return undefined;
  }
  const field = element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement;
  return {
    element,
    start: field ? element.selectionStart : null,
    end: field ? element.selectionEnd : null,
  };
}

function restoreFocus(root: HTMLElement, focus: KeptFocus | undefined): void {
  if (focus === undefined || !root.contains(focus.element)) return;
  const { element, start, end } = focus;
  const active = root.ownerDocument.activeElement;
  if (active !== root.ownerDocument.body && active !== element) return;
  element.focus({ preventScroll: true });
  if (
    start !== null &&
    end !== null &&
    (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement)
  ) {
    element.setSelectionRange(start, end);
  }
}

interface Prepared {
  engine: MarkdownEngine;
  parsed: ProseMirrorNode;
  resolved: ReadonlySet<string>;
  highlightMissing: boolean;
}

function prepareDocument(
  engine: MarkdownEngine,
  markdown: string,
  served: DisplayTree | undefined,
  highlight: Highlight | undefined,
  keepServerAttributes: boolean | undefined
): Prepared {
  let tree = served as DocumentJSON | undefined;
  if (tree === undefined) {
    const parsed = engine.parse(markdown, undefined, undefined, keepServerAttributes);
    if (parsed === undefined) throw new Error("The document's Markdown could not be parsed.");
    tree = stripMintedIds(parsed.toJSON() as DocumentJSON);
  }
  const embedded = highlight === undefined ? undefined : embedHighlight(tree, highlight);
  return {
    engine,
    parsed: documentFromJSON(engine.displaySchema, embedded ?? tree),
    resolved: resolvedComments(tree),
    highlightMissing: highlight !== undefined && embedded === undefined,
  };
}

export function DocumentView(props: DocumentViewProps): ReactNode {
  // If the shell already warmed the engine and the editor's stylesheet has loaded, draw the text
  // in the same commit that receives it. Otherwise wait for both (the effect below): the first draw
  // starts the comment pulse, whose CSS that stylesheet carries.
  const [loaded, setLoaded] = useState<{ engine: MarkdownEngine } | { reason: string } | undefined>(
    () => {
      const engine = loadedEngine();
      return engine === undefined || !editorStylesLoaded() ? undefined : { engine };
    }
  );
  useEffect(() => {
    let mounted = true;
    void Promise.all([loadEditorStyles(), warmMarkdownRenderer()]).then(
      () => {
        const engine = loadedEngine();
        if (mounted && engine !== undefined) setLoaded((previous) => previous ?? { engine });
      },
      (error: unknown) => {
        if (mounted) setLoaded({ reason: error instanceof Error ? error.message : String(error) });
      }
    );
    return () => {
      mounted = false;
    };
  }, []);
  const {
    keepServerAttributes,
    text: { markdown, tree },
  } = props;
  const { id, by, quote } = props.highlight ?? {};
  const prepared = useMemo(() => {
    if (loaded === undefined || "reason" in loaded) return loaded;
    const highlight =
      id === undefined || by === undefined || quote === undefined ? undefined : { id, by, quote };
    try {
      return prepareDocument(loaded.engine, markdown, tree, highlight, keepServerAttributes);
    } catch (error) {
      return { reason: error instanceof Error ? error.message : String(error) };
    }
  }, [loaded, markdown, tree, id, by, quote, keepServerAttributes]);
  const onRefused = useRef(props.onRefused);
  onRefused.current = props.onRefused;
  useLayoutEffect(() => {
    if (prepared !== undefined && "reason" in prepared) onRefused.current?.(prepared.reason);
  }, [prepared]);
  // The link titles and the ask blocks read their records together, in reads of several records
  // (`ReadTogether`), let go once the body has drawn the links of its references
  // (`DrawnDocument`), as the live document's are once its editor has (`DocumentReferences`). A
  // text this view refuses draws nothing, so its reads go at once.
  const refused = prepared !== undefined && "reason" in prepared;
  return (
    <ReadTogether waiting={!refused}>
      {prepared === undefined || "reason" in prepared ? null : (
        <DrawnDocument {...props} prepared={prepared} />
      )}
    </ReadTogether>
  );
}

function DrawnDocument({
  artifactId,
  issueKey,
  owner,
  text,
  surface,
  blockAsks,
  servedAsk,
  hostedBlockId,
  readOnly,
  rowResolution,
  onAskAnswered,
  thread,
  threadAnchor,
  threadPlacement,
  highlight,
  changeBaseline,
  blockReferences,
  onDrawn,
  onHighlightMissing,
  typedBlockNames,
  prepared,
}: DocumentViewProps & { prepared: Prepared }): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const article = useRef<HTMLElement>(null);
  const navigate = useNavigate();
  // A decision pane passes its own placement too, but only a thread takes the anchor's wrapper.
  const threadBlockId =
    thread === undefined || threadPlacement?.kind !== "placed" ? undefined : threadPlacement.id;
  const anchorBlockId = thread === undefined ? undefined : threadAnchor?.blockId;
  const threadMarkId = thread?.markId;
  const threadItem =
    thread === undefined ? undefined : (threadAnchor?.item ?? threadMarkId ?? anchorBlockId);
  const threadSlot = useMemo(() => {
    if (threadItem === undefined) return undefined;
    const slot = document.createElement("div");
    slot.className = "not-prose";
    return slot;
  }, [threadItem]);
  const anchor = useRef<HTMLElement | null>(null);
  const focus = useRef<KeptFocus | undefined>(undefined);
  const stopFocus = useRef<(() => void) | undefined>(undefined);
  const highlightId = highlight?.id;
  const queryClient = useQueryClient();
  const onAnswered = useCallback(
    (askId: string) => {
      void queryClient.invalidateQueries({ queryKey: ["artifact", artifactId] });
      onAskAnswered?.(askId);
    },
    [artifactId, queryClient, onAskAnswered]
  );
  const cards = useMemo(
    () => ({
      blockAsks,
      hostedBlockId,
      onAnswered,
      owner,
      readOnly,
      rowResolution,
      servedAsk,
      surface,
    }),
    [blockAsks, hostedBlockId, onAnswered, owner, readOnly, rowResolution, servedAsk, surface]
  );
  const source = useMemo(
    () => textSourceOf("artifact", artifactId, issueKey),
    [artifactId, issueKey]
  );
  const references = useTextReferences(text.markdown, source);
  const { engine, parsed, resolved, highlightMissing } = prepared;
  const ids = useMemo(() => topLevelIds(parsed), [parsed]);
  const replacements = useMemo(() => replacementWinners(parsed), [parsed]);
  const activeMarks = useMemo(
    () => (threadMarkId == null ? undefined : new Set([threadMarkId])),
    [threadMarkId]
  );
  const baselineMarkdown = changeBaseline?.markdown;
  const baselineTree = changeBaseline?.tree;
  const changes = useMemo(() => {
    if (baselineMarkdown === undefined) return undefined;
    const change = changeMarksAgainst({ markdown: baselineMarkdown, tree: baselineTree }, parsed);
    return change.text.length === 0 && change.widgets.length === 0 ? undefined : change;
  }, [baselineMarkdown, baselineTree, parsed]);
  const draw = useCallback(
    (doc: ProseMirrorNode, decorations: ChangeDecorations | undefined) => {
      const drawn = drawDisplayTree(doc, {
        schema: engine.displaySchema,
        serializer: engine.serializer,
        activeMarks,
        changeDecorations: decorations,
      });
      if (typedBlockNames !== undefined) {
        for (const block of drawn.querySelectorAll(`[${TYPED_BLOCK_TYPE_ATTRIBUTE}]`)) {
          const type = block.getAttribute(TYPED_BLOCK_TYPE_ATTRIBUTE);
          if (type !== null && type !== "ask") nameTypedBlock(block, type, typedBlockNames);
        }
      }
      return drawn;
    },
    [activeMarks, engine, typedBlockNames]
  );
  const paint = useCallback(
    (element: HTMLElement, doc: ProseMirrorNode) => {
      element.replaceChildren(draw(doc, changes));
      finishBlock(element);
    },
    [changes, draw]
  );
  const paintInSlices = useCallback<PaintMarkdownInSlices>(
    function* (element, doc) {
      const built = element.ownerDocument.createElement("div");
      const decorations = sliceDecorations(changes, doc.childCount);
      for (let from = 0; from < doc.childCount; ) {
        const nodes = [];
        const start = from;
        let size = 0;
        do {
          const node = doc.child(from++);
          nodes.push(node);
          size += node.nodeSize;
        } while (from < doc.childCount && size < ATTACH_BATCH);
        built.append(draw(doc.type.create(doc.attrs, nodes), decorations(start, from)));
        yield;
      }
      finishBlock(built);
      // A new version takes the drawn blocks' places block for block, never emptying the
      // document first, so a reader deep in it keeps the line they read on.
      yield* replaceDrawnBlocksInSlices(element, built);
    },
    [changes, draw]
  );
  const decorate = useCallback(
    (element: HTMLElement) => {
      decorateMarks(element, resolved, replacements);
      anchor.current = null;
      if (threadBlockId === undefined || !ids.has(threadBlockId)) return;
      const block = findBlockHost(element, threadBlockId);
      // A display serializer can give a top-level block a wrapper (for example a picture).
      if (block === null) return;
      let top = block;
      while (top.parentElement !== null && top.parentElement !== element) top = top.parentElement;
      const wrapper = element.ownerDocument.createElement("div");
      wrapper.setAttribute(THREAD_ANCHOR, anchorBlockId ?? threadBlockId);
      top.replaceWith(wrapper);
      wrapper.append(top);
      anchor.current = wrapper;
    },
    [anchorBlockId, ids, replacements, resolved, threadBlockId]
  );

  const counts = useMemo(
    () => referenceCounts(blockReferences ? text.blocks : undefined, ids),
    [blockReferences, ids, text.blocks]
  );
  const [items, setItems] = useState<readonly BlockReferenceRailItem[]>([]);
  const measureRail = useCallback(() => {
    const body = root.current;
    const frame = article.current;
    if (body === null || frame === null || !frame.hasAttribute(DOCUMENT_DRAWN_ATTRIBUTE)) return;
    const measured: BlockReferenceRailItem[] = [];
    if (counts.size > 0) {
      const top = frame.getBoundingClientRect().top;
      for (const block of body.querySelectorAll<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}]`)) {
        const id = block.getAttribute(BLOCK_ID_ATTRIBUTE);
        if (id === null) continue;
        const count = counts.get(id);
        if (count === undefined || block.closest(KEPT_ELEMENTS) !== null) continue;
        const shown = block.closest("figure.dispatch-mermaid") ?? block;
        measured.push({ id, count, top: shown.getBoundingClientRect().top - top });
      }
    }
    setItems((old) =>
      old.length === measured.length &&
      old.every((item, i) => {
        const next = measured[i];
        return item.id === next.id && item.count === next.count && item.top === next.top;
      })
        ? old
        : measured
    );
  }, [counts]);
  useLayoutEffect(() => {
    measureRail();
    const frame = article.current;
    if (frame === null || counts.size === 0 || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measureRail);
    observer.observe(frame);
    return () => observer.disconnect();
  }, [counts, measureRail]);
  useEffect(() => () => stopFocus.current?.(), []);
  const focusOn = (readTarget: () => HTMLElement | null) => {
    const body = root.current;
    if (body === null) return;
    stopFocus.current?.();
    let pulsed: HTMLElement | null = null;
    let timer: number | undefined;
    function stopPulse() {
      pulsed?.classList.remove(PULSE_CLASS);
      pulsed = null;
      window.clearTimeout(timer);
    }
    const bringIntoView = () => {
      const target = readTarget();
      if (target === null) return;
      placeInView(target, { block: "center" });
      stopPulse();
      target.classList.add(PULSE_CLASS);
      pulsed = target;
      timer = window.setTimeout(stopPulse, PULSE_DURATION_MS);
    };
    bringIntoView();
    const stop = refocusWhenSettled(bringIntoView, body);
    stopFocus.current = () => {
      stop();
      stopPulse();
    };
  };

  const { drawnReferences, isPending, portals } = useRenderedMarkdown(
    root,
    text.markdown,
    text.tree,
    paint,
    {
      decorate,
      documentAsks,
      mermaidSourceOpen: true,
      paintInSlices,
      prepared,
      references,
      // A document's drawn tree is its text whole (`task-comments.ts`).
      taskComments: WHOLE_TEXT,
      tracksDrawnReferences: true,
      onBeforePaint() {
        if (root.current !== null) focus.current = saveFocus(root.current) ?? focus.current;
        stopFocus.current?.();
        article.current?.removeAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
      },
      onRendered({ isPending }) {
        if (threadSlot !== undefined) {
          if (anchor.current === null) threadSlot.remove();
          else {
            // Named by its anchor's block, so a reader finds it by that id.
            threadSlot.dataset.dispatchThreadSlot =
              anchor.current.dataset.dispatchThreadAnchor ?? "";
            anchor.current.append(threadSlot);
          }
        }
        if (isPending) return;
        const body = root.current;
        if (body !== null) restoreFocus(body, focus.current);
        focus.current = undefined;
        article.current?.setAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
        measureRail();
        if (body !== null && highlightId !== undefined && !highlightMissing) {
          focusOn(() =>
            body.querySelector<HTMLElement>(`span[data-id="${CSS.escape(highlightId)}"]`)
          );
        }
        onHighlightMissing?.(highlightMissing);
        onDrawn?.();
      },
    }
  );
  // A link's title is read by the `RefLink` its portal mounts, and an ask block's by its card,
  // so the first wave goes once the body has drawn the links of its current references: their
  // portals mount in that commit and subscribe before this effect runs, so the titles, the ask
  // blocks' reads and the key and question-map reads of the text go in one flush. The links an
  // answer resolves (a `#id`'s map, a shortened id's graph read) mount in a later paint, which
  // holds the page's last request until it has drawn them, so their titles join it.
  const linksDrawn = drawnReferences === references;
  useHoldReadsTogether(!linksDrawn);
  const firstWaveMounted = useFirstWaveMounted();
  useEffect(() => {
    if (linksDrawn) firstWaveMounted?.();
  }, [firstWaveMounted, linksDrawn]);
  const margin = useMargin();
  useLayoutEffect(() => {
    const body = root.current;
    if (body === null) return;
    const follow = (event: MouseEvent) => {
      if (event.defaultPrevented || !isPlainClick(event)) return;
      if (window.getSelection()?.isCollapsed === false) return;
      const link =
        event.target instanceof Element ? event.target.closest("a[data-dispatch-ref]") : null;
      if (link === null || link.closest(KEPT_ELEMENTS) !== null) return;
      const href = link.getAttribute("href");
      if (href === null || !href.startsWith("/") || href.startsWith("//")) return;
      event.preventDefault();
      navigate(href);
    };
    body.addEventListener("click", follow);
    return () => body.removeEventListener("click", follow);
  }, [navigate]);
  return (
    <DocumentCards.Provider value={cards}>
      <article
        aria-label="Document"
        className={`dispatch-doc relative${items.length > 0 ? " pr-12" : ""}`}
        data-read-only="true"
        ref={article}
      >
        <div
          className={`${markdownClassName} max-w-none`}
          data-markdown-pending={isPending || undefined}
          ref={root}
        />
        <RecordIssue.Provider value={source?.issue}>
          {/* A document draws a link whose words its author wrote as those words alone, with no
              status mark, as the document editor draws it (`reference-decorations.ts`). */}
          <WordedLinksMarked.Provider value={false}>{portals}</WordedLinksMarked.Provider>
        </RecordIssue.Provider>
        {/* The thread reads as it does beside any document, never in the document's reads. */}
        {threadSlot === undefined
          ? null
          : createPortal(<ReadApart>{thread?.children}</ReadApart>, threadSlot)}
        <BlockReferenceRail
          items={items}
          onFilterBlock={margin.filterToBlock}
          onFocusBlock={(id) =>
            focusOn(() => {
              const block = root.current === null ? null : findBlockHost(root.current, id);
              return block?.closest<HTMLElement>("figure.dispatch-mermaid") ?? block;
            })
          }
        />
      </article>
    </DocumentCards.Provider>
  );
}
