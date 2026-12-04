import type { AnchoredBlockHost, BlockMark } from "@legion/proof-editor";
import { quoteAnchor } from "@legion/proof-editor/display";
import { bindRemoteMarks, FRAGMENT_NAME } from "@legion/proof-editor/roots";
import type { DocumentConnection, PendingState } from "@legion/proof-editor/transport";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { artifactBlocksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { useMargin } from "../margin/margin-context";
import type { MarginOwner } from "../margin/useMarginItems";
import { watchPicturePath } from "../refs/reference-target";
import type { TextSource } from "../refs/text-references";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { AskBlockCard } from "./AskBlockCard";
import { type ConnectionState, colorForLogin } from "./connection";
import { DocumentRefPicker } from "./DocumentRefPicker";
import { DocumentReferences, useReferenceClick } from "./document-references";
import type { EditorHandle, EditorOptions } from "./editor";
import {
  blockOffsets,
  blockPlacements as collectBlockPlacements,
  composerKindFor,
  markPlacements,
  selectionBarKindFor,
} from "./marks";
import { createPendingWaiter } from "./pending-waiter";
import type { AskBlockHost, ServedAsk } from "./typed-block-drawing";
import { type AdmissionBlock, type LiveEditorOptions, useLiveDocument } from "./useLiveDocument";

interface SearchHighlightSupport {
  readonly CSS?: {
    readonly highlights?: {
      set(name: string, highlight: unknown): void;
    };
  };
  readonly Highlight?: new (...ranges: Range[]) => unknown;
}

function setSearchHighlights(root: HTMLElement, query: string): void {
  const { CSS, Highlight } = window as unknown as SearchHighlightSupport;
  if (CSS?.highlights === undefined || Highlight === undefined) {
    return;
  }
  const ranges: Range[] = [];
  if (query !== "") {
    const lowerQuery = query.toLowerCase();
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.nodeValue ?? "";
      const lowerText = text.toLowerCase();
      for (let start = lowerText.indexOf(lowerQuery); start !== -1; ) {
        const range = document.createRange();
        range.setStart(node, start);
        range.setEnd(node, start + query.length);
        ranges.push(range);
        start = lowerText.indexOf(lowerQuery, start + query.length);
      }
    }
  }
  CSS.highlights.set("dispatch-search", new Highlight(...ranges));
}

/** Live work the page needs to show in its status lines and toolbar. */
export interface LiveDocumentStatus {
  readonly connection: ConnectionState;
  readonly pending: PendingState | undefined;
  readonly admission: AdmissionBlock | undefined;
  readonly loadError: string | undefined;
  readonly schemaReadOnly: boolean;
}

interface LiveDocumentBodyProps {
  anchoredThread?: {
    readonly blockId: string;
    readonly children: ReactNode;
    readonly markId: string | null;
  };
  artifactId: string;
  blockAsks: readonly AskWithTrees[];
  blockMarks: readonly BlockMark[];
  cancelEditorFocus(): void;
  countChip: string;
  documentRef: string;
  focusInEditor(focus: () => void, refocus?: () => void): void;
  highlightTerm: string;
  isClosed: boolean;
  login: string;
  onAskAnswered(askId: string): void;
  onEditorConstructed?(editor: Pick<EditorHandle, "view">): void;
  onEditorHandle(editor: EditorHandle | undefined): void;
  onFollowBlockHash(editor: EditorHandle): void;
  onLiveState(state: LiveDocumentStatus): void;
  onQuoteRefused(message: string | undefined): void;
  onUnavailable?(reason: string): void;
  owner: MarginOwner;
  page: boolean;
  pastVersion: boolean;
  servedAsk(blockId: string): ServedAsk | undefined;
  textSource: TextSource | undefined;
}

export function LiveDocumentBody({
  anchoredThread,
  artifactId,
  blockAsks,
  blockMarks,
  cancelEditorFocus,
  countChip,
  documentRef,
  focusInEditor,
  highlightTerm,
  isClosed,
  login,
  onAskAnswered,
  onEditorConstructed,
  onEditorHandle,
  onFollowBlockHash,
  onLiveState,
  onQuoteRefused,
  onUnavailable,
  owner,
  page,
  pastVersion,
  servedAsk,
  textSource,
}: LiveDocumentBodyProps): ReactNode {
  const article = useRef<HTMLElement>(null);
  const root = useRef<HTMLDivElement>(null);
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  const queryClient = useQueryClient();
  const margin = useMargin();
  const marginRef = useRef(margin);
  marginRef.current = margin;
  const followReference = useReferenceClick();
  const blockReferencesQuery = useQuery({
    ...artifactBlocksQuery(artifactId),
    enabled: !pastVersion,
  });
  // When the aside is drawn, leave 3rem for its 2.75rem button and a gap.
  const hasBlockReferences = blockReferencesQuery.data?.some(
    (block) => block.references.comments + block.references.asks > 0
  );
  const pendingWaiter = useMemo(() => createPendingWaiter(), []);
  const [anchoredHost, setAnchoredHost] = useState<AnchoredBlockHost | undefined>(undefined);
  const anchoredBlockId = anchoredThread?.blockId;
  const activeMarkId = anchoredThread?.markId ?? undefined;
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  const servedAsks = new Map(
    askBlockHosts.map((host) => {
      const blockId = String(host.node.attrs.blockId);
      return [blockId, servedAsk(blockId)] as const;
    })
  );
  // The editor reads current answer states while handling an edit, without rebuilding when the
  // asks, login, or callbacks change.
  const askStates = useRef<ReadonlyMap<string, string>>(new Map());
  askStates.current = new Map(
    [...servedAsks].flatMap(([blockId, served]) =>
      served === undefined
        ? []
        : [[blockId, "ask" in served ? served.ask.state : served.rendered.state] as const]
    )
  );
  const latest = useRef({ highlightTerm, login, onQuoteRefused, onUnavailable });
  latest.current = { highlightTerm, login, onQuoteRefused, onUnavailable };

  // A pane takes neither edits nor comments. A closed issue takes comments by quote, since its
  // read-only admission cannot tell whether the editor's schema is outdated. On an open issue a
  // read-only admission takes neither until a reload.
  const access = useCallback(
    (schemaReadOnly: boolean): NonNullable<EditorOptions["access"]> => {
      if (!page) return "read";
      if (isClosed) return "comment";
      return schemaReadOnly ? "read" : "edit";
    },
    [isClosed, page]
  );

  const editorOptions = useCallback(
    (connection: DocumentConnection): LiveEditorOptions => ({
      // A pane publishes no presence. At the compact layout's width the labels sit outside the
      // bar and yCursor's edge widget disrupts the mobile browser's post-update text selection.
      awareness:
        !page ||
        (document.documentElement.clientWidth > 0 &&
          window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)
          ? null
          : connection.awareness,
      askStateOf: (blockId) => askStates.current.get(blockId),
      heatMapMode: "hidden",
      onAskBlockHosts: setAskBlockHosts,
      onMarkAction: (action) => {
        switch (action.kind) {
          case "comment":
          case "suggest":
          case "ask":
            // The margin owns the mark from here: it removes it when the composer ends unsaved
            // and retypes it when the composer's kind changes.
            return marginRef.current.composeForMark({
              anchor: {
                artifact: artifactId,
                mark_id: action.markId,
                placement: action.placement ?? undefined,
                quote: action.quote,
              },
              kind: composerKindFor(action.kind),
            });
          case "quote-comment": {
            // A closed issue's document takes no mark: the server writes it from the quote.
            const doc = editorRef.current?.view.state.doc;
            const anchor = doc === undefined ? undefined : quoteAnchor(doc, action.from, action.to);
            if (anchor === undefined) {
              latest.current.onQuoteRefused(
                "This selection holds no text to quote. Select text to comment on it."
              );
              return;
            }
            latest.current.onQuoteRefused(undefined);
            return marginRef.current.composeForMark({
              anchor: { artifact: artifactId, ...anchor },
              kind: "comment",
            });
          }
          default:
            throw new Error(
              `Dispatch renders mark threads in the margin; popover action ${action.kind} cannot fire`
            );
        }
      },
      onMarkClick: (markId) => marginRef.current.focusItemForMark(markId),
      onMarkHover: (markId) => marginRef.current.hoverItemForMark(markId),
      user: {
        color: colorForLogin(latest.current.login),
        name: latest.current.login,
      },
      watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
      // The pane's node view publishes the slot this component portals the thread into.
      anchoredBlock:
        anchoredBlockId === undefined
          ? undefined
          : { blockId: anchoredBlockId, onHostChange: setAnchoredHost },
      documentRef,
    }),
    [anchoredBlockId, artifactId, documentRef, page, queryClient]
  );

  // Bind the drawn editor for as long as it is this article's editor. The library installs the
  // typed-block node views earlier, when it constructs the view.
  const bindEditor = (handle: EditorHandle, connection: DocumentConnection) => {
    editorRef.current = handle;
    onEditorHandle(handle);
    handle.setActiveMarks(activeMarkId === undefined ? [] : [activeMarkId]);
    handle.setBlockMarks(blockMarks);
    // False once this editor unbinds, so a queued focus cannot reach the destroyed view.
    let bound = true;
    // The hash, the search highlight registry, and the margin's open document belong to the page.
    if (page) {
      onFollowBlockHash(handle);
      setSearchHighlights(handle.view.dom, latest.current.highlightTerm);
      marginRef.current.registerDocument({
        artifactId,
        focusBlock: (blockId) => {
          requestAnimationFrame(() => {
            if (bound) focusInEditor(() => handle.focusBlock(blockId));
          });
        },
        focusMark: (markId) => focusInEditor(() => handle.focusMark(markId)),
        removeMark: (markId) => handle.removeMark(markId),
        // The composer keeps the placement it was opened over, or nothing where the editor had
        // none to give; the editor reads an absent one as null.
        remarkMark: (markId, kind, quote, placement) =>
          handle.remarkMark(markId, selectionBarKindFor(kind), quote, placement ?? null),
        retypeMark: (markId, kind) => handle.retypeMark(markId, selectionBarKindFor(kind)),
        setActiveBlocks: (blockIds) => handle.setActiveBlocks(blockIds),
        setActiveMarks: (markIds) => handle.setActiveMarks(markIds),
        // Wait for a pending report after the edit that marked the comment's words.
        whenSent: (timeoutMs) => pendingWaiter.whenSent(artifactId, timeoutMs),
      });
    }
    const unbindRemoteMarks = bindRemoteMarks(connection.doc, handle);
    const fragment = connection.doc.getXmlFragment(FRAGMENT_NAME);
    let searchFrame = 0;
    const refreshSearchHighlights = () => {
      cancelAnimationFrame(searchFrame);
      searchFrame = requestAnimationFrame(() => {
        setSearchHighlights(handle.view.dom, latest.current.highlightTerm);
      });
    };
    if (page) {
      refreshSearchHighlights();
      fragment.observeDeep(refreshSearchHighlights);
    }
    let frame = 0;
    const publishPlacements = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        // A hidden editor has no layout. Its zero offsets would give a false landing to a link
        // the reader presses after the panel is shown again.
        if (handle.view.dom.getClientRects().length === 0) {
          marginRef.current.withdrawPlacements();
          return;
        }
        marginRef.current.setMarkPlacements(
          markPlacements(handle.view.state.doc, handle.markOffsets())
        );
        marginRef.current.setBlockPlacements(
          collectBlockPlacements(handle.view.state.doc, blockOffsets(handle.view.dom))
        );
      });
    };
    const resizeObserver = new ResizeObserver(publishPlacements);
    resizeObserver.observe(handle.view.dom);
    publishPlacements();
    fragment.observeDeep(publishPlacements);
    return () => {
      bound = false;
      cancelEditorFocus();
      cancelAnimationFrame(frame);
      cancelAnimationFrame(searchFrame);
      resizeObserver.disconnect();
      unbindRemoteMarks();
      fragment.unobserveDeep(publishPlacements);
      if (page) {
        fragment.unobserveDeep(refreshSearchHighlights);
        marginRef.current.registerDocument(undefined);
      }
    };
  };

  const { admission, connection, editor, loadError, pending, readmit, schemaReadOnly } =
    useLiveDocument({
      access,
      artifactId,
      editorOptions,
      onBuilt: bindEditor,
      onConstructed: onEditorConstructed,
      onPending: pendingWaiter.report,
      onTorndown: () => {
        editorRef.current = undefined;
        // The pane must not discover a torn-down editor marked as drawn before React commits.
        article.current?.removeAttribute("data-document-drawn");
        onEditorHandle(undefined);
      },
      root,
    });
  useEffect(() => {
    onLiveState({ admission, connection, loadError, pending, schemaReadOnly });
  }, [admission, connection, loadError, onLiveState, pending, schemaReadOnly]);
  // The pane offers no repair or rebuild. Its host falls back to the question's own card.
  useEffect(() => {
    if (!page && admission !== undefined) latest.current.onUnavailable?.(admission.message);
  }, [admission, page]);

  // The server decides admission once per socket. Reopen asks it again, including for sockets
  // the server's own close did not reach.
  const wasClosed = useRef(isClosed);
  useEffect(() => {
    if (wasClosed.current && !isClosed) readmit();
    wasClosed.current = isClosed;
  }, [isClosed, readmit]);
  useEffect(() => {
    editorRef.current?.setBlockMarks(blockMarks);
  }, [blockMarks]);
  useEffect(() => {
    editorRef.current?.setActiveMarks(activeMarkId === undefined ? [] : [activeMarkId]);
  }, [activeMarkId]);
  useEffect(() => {
    const handle = editorRef.current;
    if (page && handle !== undefined) setSearchHighlights(handle.view.dom, highlightTerm);
  }, [highlightTerm, page]);

  const admissionHidesEditor = page && admission !== undefined && admission.kind !== "failed";
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: dispatch:// link clicks bubble here; the editor handles keyboard activation.
    <article
      aria-label="Document"
      className={`dispatch-doc relative${hasBlockReferences ? " pr-12" : ""}`}
      data-document-drawn={editor !== undefined || undefined}
      data-live-document
      data-read-only={isClosed || schemaReadOnly}
      hidden={pastVersion || admissionHidesEditor}
      onClick={followReference}
      ref={article}
    >
      <div ref={root} />
      {anchoredThread === undefined || anchoredHost === undefined
        ? null
        : createPortal(anchoredThread.children, anchoredHost.slot, String(anchoredHost.key))}
      {/* The editor paints the body and draws references as decorations; see the reading list's
          `document-body` surface. */}
      <DocumentReferences editor={editor} source={textSource} />
      <DocumentRefPicker
        editor={editor}
        enabled={access(schemaReadOnly) === "edit"}
        issueKey={owner.kind === "issue" ? owner.key : undefined}
        project={owner.kind === "document" ? owner.project : undefined}
      />
      {askBlockHosts.map((host) => {
        const blockId = String(host.node.attrs.blockId);
        return (
          <AskBlockCard
            ask={blockAsks.find((candidate) => candidate.block_id === blockId)}
            host={host}
            inBody={false}
            key={host.key}
            onAnswered={onAskAnswered}
            owner={owner.kind === "document" ? owner : undefined}
            readOnly={isClosed || schemaReadOnly}
            rowResolution={isClosed}
            served={servedAsks.get(blockId)}
          />
        );
      })}
      {hasBlockReferences && blockReferencesQuery.data !== undefined ? (
        <aside
          aria-label="Block references"
          className="pointer-events-none absolute top-0 right-0 z-10 w-8"
        >
          {blockReferencesQuery.data
            .filter((block) => block.references.comments + block.references.asks > 0)
            .map((block) => {
              const count = block.references.comments + block.references.asks;
              return (
                <button
                  aria-label={`${count} references on block`}
                  className={`pointer-events-auto absolute right-0 min-h-11 min-w-11 rounded-full text-xs font-semibold ${countChip}`}
                  data-block-references={block.id}
                  key={block.id}
                  onClick={() => {
                    marginRef.current.filterToBlock(block.id);
                    focusInEditor(() => editorRef.current?.focusBlock(block.id));
                  }}
                  style={{ top: `${margin.blockPlacements.get(block.id)?.top ?? 0}px` }}
                  type="button"
                >
                  {count}
                </button>
              );
            })}
        </aside>
      ) : null}
    </article>
  );
}
