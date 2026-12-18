import type { BlockMark } from "@legion/proof-editor";
import { quoteAnchor } from "@legion/proof-editor/display";
import { bindRemoteMarks, FRAGMENT_NAME } from "@legion/proof-editor/roots";
import type { DocumentConnection } from "@legion/proof-editor/transport";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { holdVersionReadsWhileLive, type LiveRoomHold } from "../../api/event-feed";
import { artifactBlocksQuery } from "../../api/queries";
import type { ArtifactBlock, AskWithTrees, RequirementCoverage } from "../../api/types";
import type { EventFreshness } from "../../hooks/useIsHuman";
import type { AskAnswered } from "../ask-body/ask-writes";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { FrameSizeContext } from "../issue-page/page-frame";
import { useMargin } from "../margin/margin-context";
import type { MarginOwner, MarkPlacement } from "../margin/useMarginItems";
import { ReadTogether } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import type { TextSource } from "../refs/text-references";
import { keyTokens, useKeymap } from "../shell/keymap";
import { COMPACT_VIEWPORT_QUERY, COMPACT_VIEWPORT_REM } from "../shell/useDialog";
import { AskBlockCard } from "./AskBlockCard";
import type { RequirementBlockHost } from "./ask-block";
import { type ConnectionState, colorForLogin, type PendingReports } from "./connection";
import { DocumentInsertions } from "./DocumentInsertions";
import { DocumentRefPicker } from "./DocumentRefPicker";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./DocumentView";
import { defineKey, useDocumentDefine } from "./document-define";
import { DocumentReferences, useReferenceClick } from "./document-references";
import type { EditorHandle, EditorOptions } from "./editor";
import { composerKindFor, selectionBarKindFor } from "./marks";
import { BlockReferenceRail, type BlockReferenceRailItem } from "./panels/BlockReferenceRail";
import { createPendingWaiter } from "./pending-waiter";
import { beginPlacementWork, endPlacementWork, placementObserver } from "./placement-time";
import { RequirementMarks } from "./requirement-marks";
import type { AskBlockHost, ServedAsk } from "./typed-block-drawing";
import { type AdmissionBlock, type LiveEditorOptions, useLiveDocument } from "./useLiveDocument";

/** Define's chord while the editor takes typed text; `d` is for a reading selection. */
const DEFINE_IN_EDITOR_KEYS = "$mod+Alt+y";

interface SearchHighlightSupport {
  readonly CSS?: {
    readonly highlights?: {
      set(name: string, highlight: unknown): void;
    };
  };
  readonly Highlight?: new (...ranges: Range[]) => unknown;
}

function setSearchHighlights(root: HTMLElement, query: string): boolean {
  const { CSS, Highlight } = window as unknown as SearchHighlightSupport;
  if (CSS?.highlights === undefined || Highlight === undefined) return false;
  const ranges: Range[] = [];
  if (query !== "") {
    const lowerQuery = query.toLowerCase();
    const nodes: Text[] = [];
    let text = "";
    const markRun = () => {
      const lowerText = text.toLowerCase();
      let index = 0;
      let offset = 0;
      for (let start = lowerText.indexOf(lowerQuery); start !== -1; ) {
        while (offset + nodes[index].length <= start) {
          offset += nodes[index].length;
          index += 1;
        }
        const range = document.createRange();
        range.setStart(nodes[index], start - offset);
        const end = start + query.length;
        while (offset + nodes[index].length < end) {
          offset += nodes[index].length;
          index += 1;
        }
        range.setEnd(nodes[index], end - offset);
        ranges.push(range);
        start = lowerText.indexOf(lowerQuery, end);
      }
      nodes.length = 0;
      text = "";
    };
    // Inline formatting shares a text run; blocks and hard breaks separate runs.
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
    let block: Element | undefined;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node.nodeName === "BR") {
        markRun();
      } else if (node.nodeType === Node.TEXT_NODE) {
        const owner =
          node.parentElement?.closest(
            "p, pre, h1, h2, h3, h4, h5, h6, li, td, th, div, section, article, blockquote"
          ) ?? root;
        if (owner !== block) {
          markRun();
          block = owner;
        }
        nodes.push(node as Text);
        text += node.nodeValue ?? "";
      }
    }
    markRun();
  }
  CSS.highlights.set("dispatch-search", new Highlight(...ranges));
  return true;
}

// The query retains the full block listing for its other readers. This observer draws only the
// count beside each referenced block, not the positions and tokens that change on ordinary edits.
function referencedBlocks(
  blocks: readonly ArtifactBlock[]
): Pick<BlockReferenceRailItem, "id" | "count">[] {
  return blocks.flatMap(({ id, references }) => {
    const count = references.comments + references.asks;
    return count > 0 ? [{ id, count }] : [];
  });
}

/** Live work the page needs to show in its status lines and toolbar. */
export interface LiveDocumentStatus {
  readonly connection: ConnectionState;
  readonly pending: PendingReports;
  readonly admission: AdmissionBlock | undefined;
  readonly loadError: string | undefined;
  readonly schemaReadOnly: boolean;
  /** The room is drawing the current body and there is no ask card waiting for served text. */
  readonly roomSuppliesText: boolean;
}

/** What one placement read of the live editor hands `window.__dispatchPlacementReport`, where a
 *  browser check set one before the page loaded (`e2e/block-places.e2e.ts`). */
export interface PlacementReport {
  /** The block placements the read answered, which the margin was given where they changed its
   *  layout. */
  readonly blocks: ReadonlyMap<string, MarkPlacement>;
  /** The mark placements the read answered, given to the margin with the blocks. */
  readonly marks: ReadonlyMap<string, MarkPlacement>;
  /** Whether the read measured every block, rather than the blocks changed since the last read. */
  readonly readBlocks: boolean;
  /** How long the read and its publish to the margin took, in milliseconds. */
  readonly ms: number;
  /** The placements of every block and mark of the page as it is when called, measured afresh
   *  by the editor (`readPlacementsAfresh`), with nothing kept from an earlier read. */
  fullRead(): {
    blocks: ReadonlyMap<string, MarkPlacement>;
    marks: ReadonlyMap<string, MarkPlacement>;
  };
}

declare global {
  interface Window {
    /** Set before the page loads, it receives a report of each placement read of the live
     *  editor. Unset in production, where a read builds no report. */
    __dispatchPlacementReport?: (report: PlacementReport) => void;
  }
}

interface LiveDocumentBodyProps {
  artifactId: string;
  blockAsks: readonly AskWithTrees[];
  blockMarks: readonly BlockMark[];
  cancelEditorFocus(): void;
  definePlace: DefinitionPlace | undefined;
  documentRef: string;
  /** Focuses a target in the live editor now and again while the drawing settles
   *  (`ProofDocument`'s `focusInEditor`): `focus` is told whether to open the folds that hide
   *  its target and answers whether it found it. */
  focusInEditor(focus: (reveal: boolean) => boolean | undefined): void;
  /** The host's freshness for decision and card identity reads (`ProofDocumentProps.freshness`). */
  freshness?: EventFreshness;
  highlightTerm: string;
  /** The block whose ask card the host draws outside the document
   *  (`ProofDocumentProps.hostedBlockId`). */
  hostedBlockId?: string;
  /** Enables the insert and table menus, and uploads files into this document
   *  (`ProofDocumentProps.insertMenus`). */
  insertMenus: boolean;
  isClosed: boolean;
  /** The document's name and slug, which each row of edits this page saves names, so the row can
   *  be named once the document is gone. */
  artifactName: string;
  artifactSlug: string;
  login: string;
  onAskAnswered: AskAnswered;
  onEditorConstructed?(editor: Pick<EditorHandle, "view">): void;
  onEditorHandle(editor: EditorHandle | undefined): void;
  onFollowBlockHash(editor: EditorHandle): void;
  onLiveState(state: LiveDocumentStatus): void;
  onQuoteRefused(message: string | undefined): void;
  owner: MarginOwner;
  pastVersion: boolean;
  /** The live spec's coverage read (`ProofDocumentProps.requirementCoverage`). Passing it gives
   *  the editor's requirement blocks their slots, so it is fixed for the life of a mount. */
  requirementCoverage?: {
    readonly requirements: readonly RequirementCoverage[] | undefined;
  };
  servedAsk(blockId: string): ServedAsk | undefined;
  textSource: TextSource | undefined;
  /** Which history the editor's Undo and Redo take the reader's edits back from
   *  (`ProofDocumentProps.undo`). */
  undo: NonNullable<EditorOptions["undo"]>;
}

export function LiveDocumentBody({
  artifactId,
  artifactName,
  artifactSlug,
  blockAsks,
  blockMarks,
  cancelEditorFocus,
  definePlace,
  documentRef,
  focusInEditor,
  freshness,
  highlightTerm,
  hostedBlockId,
  insertMenus,
  isClosed,
  login,
  onAskAnswered,
  onEditorConstructed,
  onEditorHandle,
  onFollowBlockHash,
  onLiveState,
  onQuoteRefused,
  owner,
  pastVersion,
  requirementCoverage,
  servedAsk,
  textSource,
  undo,
}: LiveDocumentBodyProps): ReactNode {
  const article = useRef<HTMLElement>(null);
  const root = useRef<HTMLDivElement>(null);
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  const defineAction = useRef<(() => void) | undefined>(undefined);
  const definable = definePlace !== undefined;
  // The room's hold on this document's version reads while it draws the current text, which
  // each edit in the room extends (`holdVersionReadsWhileLive`).
  const versionHold = useRef<LiveRoomHold | undefined>(undefined);
  const queryClient = useQueryClient();
  const margin = useMargin();
  const marginRef = useRef(margin);
  marginRef.current = margin;
  const followReference = useReferenceClick();
  const frameSize = useContext(FrameSizeContext);
  const blockReferencesQuery = useQuery({
    ...artifactBlocksQuery(artifactId),
    enabled: !pastVersion,
    select: referencedBlocks,
  });
  const pendingWaiter = useMemo(() => createPendingWaiter(), []);
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  const servedAsks = new Map(
    askBlockHosts.map((host) => {
      const blockId = String(host.node.attrs.blockId);
      return [blockId, servedAsk(blockId)] as const;
    })
  );
  // The requirement blocks' slots the coverage marks are drawn in, as the editor's node views
  // publish them. Whether its blocks have slots is the one thing the editor's options read of the
  // coverage, so a new read redraws the marks and rebuilds nothing.
  const [requirementHosts, setRequirementHosts] = useState<readonly RequirementBlockHost[]>([]);
  const hasRequirementSlots = requirementCoverage !== undefined;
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
  const latest = useRef({ login, onQuoteRefused });
  latest.current = { login, onQuoteRefused };

  // A closed issue takes comments by quote. On an open issue a read-only admission takes
  // neither edits nor comments until a reload.
  const editorAccess = useCallback(
    (schemaReadOnly: boolean): NonNullable<EditorOptions["access"]> => {
      if (isClosed) return "comment";
      return schemaReadOnly ? "read" : "edit";
    },
    [isClosed]
  );

  const editorOptions = useCallback(
    (connection: DocumentConnection): LiveEditorOptions => {
      // Read at synchronization, not render: resizing the frame never reopens the editor.
      const frame = frameSize?.read();
      const compact =
        frame === undefined
          ? document.documentElement.clientWidth > 0 &&
            window.matchMedia(COMPACT_VIEWPORT_QUERY).matches
          : frame.width > 0 && frame.width < COMPACT_VIEWPORT_REM * frame.rem;
      return {
        // At the compact layout's width the labels sit outside the bar and yCursor's edge
        // widget disrupts the mobile browser's post-update text selection.
        awareness: compact ? null : connection.awareness,
        askStateOf: (blockId) => askStates.current.get(blockId),
        heatMapMode: "hidden",
        onAskBlockHosts: setAskBlockHosts,
        onDefine: definable ? () => defineAction.current?.() : undefined,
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
              const anchor =
                doc === undefined ? undefined : quoteAnchor(doc, action.from, action.to);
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
        // The requirement blocks' slots, which the Spec panel's live spec draws the coverage marks
        // in. Every other document passes none.
        requirementSlots: hasRequirementSlots ? { onHostsChange: setRequirementHosts } : undefined,
        undo,
        documentRef,
      };
    },
    [artifactId, definable, documentRef, frameSize, hasRequirementSlots, queryClient, undo]
  );

  // Bind the drawn editor for as long as it is this article's editor. The library installs the
  // typed-block node views earlier, when it constructs the view.
  const bindEditor = (handle: EditorHandle, connection: DocumentConnection) => {
    editorRef.current = handle;
    onEditorHandle(handle);
    handle.setBlockMarks(blockMarks);
    // False once this editor unbinds, so a queued focus cannot reach the destroyed view.
    let bound = true;
    onFollowBlockHash(handle);
    marginRef.current.registerDocument({
      artifactId,
      focusBlock: (blockId) => {
        requestAnimationFrame(() => {
          if (bound) focusInEditor((reveal) => handle.focusBlock(blockId, { reveal }));
        });
      },
      focusMark: (markId) => focusInEditor((reveal) => handle.focusMark(markId, { reveal })),
      removeMark: (markId) => handle.removeMark(markId),
      // The composer keeps the placement it opened over. The editor reads an absent one as null.
      remarkMark: (markId, kind, quote, placement) =>
        handle.remarkMark(markId, selectionBarKindFor(kind), quote, placement ?? null),
      retypeMark: (markId, kind) => handle.retypeMark(markId, selectionBarKindFor(kind)),
      setActiveBlocks: (blockIds) => handle.setActiveBlocks(blockIds),
      setActiveMarks: (markIds) => handle.setActiveMarks(markIds),
      // Wait for a pending report after the edit that marked the comment's words.
      whenSent: (timeoutMs) => pendingWaiter.whenSent(artifactId, timeoutMs),
    });
    const unbindRemoteMarks = bindRemoteMarks(connection.doc, handle);
    const fragment = connection.doc.getXmlFragment(FRAGMENT_NAME);
    let frame = 0;
    let lastLayout: object | undefined;
    const publishPlacements = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        // A hidden editor has no layout. Its zero offsets would give a false landing to a link
        // the reader presses after the panel is shown again.
        if (handle.view.dom.getClientRects().length === 0) {
          if (lastLayout === undefined) return;
          lastLayout = undefined;
          marginRef.current.withdrawPlacements();
          return;
        }
        const report = window.__dispatchPlacementReport;
        const started = report === undefined ? 0 : performance.now();
        const placementRead = beginPlacementWork("read");
        const placements = handle.readPlacements();
        endPlacementWork(placementRead);
        const publication = beginPlacementWork("publication");
        const { marks, blocks, layout } = placements;
        // The margin uses order and geometry. Offsets that only advance with the text do not
        // change what it draws, so keep the previous pair of maps (whose order is still valid),
        // and only have its card stacks place their cards again: the box a placement is measured
        // from can have moved while every placement stayed the same. A publish has them do so too.
        if (layout === lastLayout) {
          marginRef.current.placementsRead();
        } else {
          lastLayout = layout;
          marginRef.current.setMarkPlacements(marks);
          marginRef.current.setBlockPlacements(blocks);
        }
        endPlacementWork(publication);
        report?.({
          blocks,
          fullRead: () => handle.readPlacementsAfresh(),
          marks,
          ms: performance.now() - started,
          readBlocks: placements.readEveryBlock,
        });
      });
    };
    const resizeObserver = new ResizeObserver(() => {
      const observer = beginPlacementWork("observer");
      publishPlacements();
      endPlacementWork(observer);
    });
    resizeObserver.observe(handle.view.dom);
    const stopWatchingBlocks = handle.watchPlacements(publishPlacements, placementObserver());
    // A face that arrives can move a mark to another line inside a block whose box keeps its
    // size, which no block's resize reports. The unit suite's DOM has no font set.
    const fonts = "fonts" in document ? document.fonts : undefined;
    const forgetPlacements = () => handle.forgetPlacements();
    fonts?.addEventListener("loadingdone", forgetPlacements);
    publishPlacements();
    fragment.observeDeep(publishPlacements);
    // Every edit in the room, the reader's or a peer's, keeps the version reads held.
    const noteEdit = () => versionHold.current?.edited();
    fragment.observeDeep(noteEdit);
    return () => {
      bound = false;
      cancelEditorFocus();
      cancelAnimationFrame(frame);
      resizeObserver.disconnect();
      stopWatchingBlocks();
      fonts?.removeEventListener("loadingdone", forgetPlacements);
      unbindRemoteMarks();
      fragment.unobserveDeep(publishPlacements);
      fragment.unobserveDeep(noteEdit);
      marginRef.current.registerDocument(undefined);
    };
  };

  const {
    admission,
    connection,
    editor,
    editorConnected,
    loadError,
    pending,
    readmit,
    schemaReadOnly,
    syncGivenUp,
  } = useLiveDocument({
    access: editorAccess,
    artifactId,
    editorOptions,
    onBuilt: bindEditor,
    onConstructed: onEditorConstructed,
    onTorndown: () => {
      editorRef.current = undefined;
      onEditorHandle(undefined);
    },
    root,
    // Each row this page saves names the signed-in login, whose rows alone, with the rows of no
    // login, it restores and counts, and the document, so the row can be named once the document
    // is gone.
    writer: {
      document: {
        issue: owner.kind === "issue" ? owner.key : null,
        name: artifactName,
        slug: artifactSlug,
      },
      login,
    },
  });
  useEffect(() => pendingWaiter.follow(artifactId, pending), [artifactId, pending, pendingWaiter]);
  const { define, popover: definition } = useDocumentDefine(
    root,
    definePlace,
    blockAsks,
    editorAccess(schemaReadOnly) === "edit" ? keyTokens(DEFINE_IN_EDITOR_KEYS).join(" ") : "d"
  );
  defineAction.current = define;
  useKeymap(
    "document",
    !definable || pastVersion
      ? []
      : [
          {
            effect: "moves nothing",
            id: "define-selection-in-editor",
            inEditable: true,
            keys: DEFINE_IN_EDITOR_KEYS,
            label: "Define the selected words",
            run: () => editorRef.current?.defineSelection(),
            when: () => {
              const view = editorRef.current?.view;
              return view?.editable === true && view.hasFocus() && !view.state.selection.empty;
            },
          },
          defineKey(root, () => editorRef.current?.defineSelection()),
        ]
  );
  const roomSuppliesText = editorConnected && askBlockHosts.length === 0;
  useEffect(() => {
    onLiveState({ admission, connection, loadError, pending, roomSuppliesText, schemaReadOnly });
  }, [admission, connection, loadError, onLiveState, pending, roomSuppliesText, schemaReadOnly]);
  // While the room draws the current text, the feed asks for the reads this document's versions
  // start once the document has been still for a while, not at each version
  // (`holdVersionReadsWhileLive`). A past version on screen, and a room that is not connected,
  // read at each version as before.
  const roomDrawsCurrentText = editorConnected && !pastVersion;
  useEffect(() => {
    if (!roomDrawsCurrentText) return;
    const hold = holdVersionReadsWhileLive(queryClient, artifactId);
    versionHold.current = hold;
    return () => {
      versionHold.current = undefined;
      hold.release();
    };
  }, [artifactId, queryClient, roomDrawsCurrentText]);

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
    if (editor === undefined || pastVersion) return;
    const root = editor.view.dom;
    const refresh = () => setSearchHighlights(root, highlightTerm);
    if (!refresh() || highlightTerm === "") return;
    let frame = 0;
    // Decorations can replace text nodes without changing the shared document.
    const observer = new MutationObserver(() => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(refresh);
    });
    observer.observe(root, { characterData: true, childList: true, subtree: true });
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
      setSearchHighlights(root, "");
    };
  }, [editor, highlightTerm, pastVersion]);

  const admissionHidesEditor = admission !== undefined && admission.kind !== "failed";
  const shownLoadError = admission?.kind === "failed" ? admission.message : loadError;
  // When the rail is drawn, leave 3rem for its 2.75rem button and a gap.
  const referenceItems =
    blockReferencesQuery.data?.map(({ id, count }) => ({
      id,
      count,
      top: margin.blockPlacements.get(id)?.top ?? 0,
    })) ?? [];
  const uploadOwner = owner.kind === "issue" ? { issue: owner.key } : { project: owner.project };

  return (
    <>
      {pastVersion ? null : definition}
      {insertMenus ? (
        <DocumentInsertions
          editor={editor}
          enabled={editorAccess(schemaReadOnly) === "edit" && !pastVersion}
          owner={uploadOwner}
        />
      ) : null}
      {/* biome-ignore lint/a11y/useKeyWithClickEvents: dispatch:// link clicks bubble here; the editor handles keyboard activation. */}
      <article
        aria-label="Document"
        className={`dispatch-doc relative${referenceItems.length > 0 ? " pr-12" : ""}`}
        data-live-document
        data-read-only={isClosed || schemaReadOnly}
        hidden={pastVersion || admissionHidesEditor}
        onClick={followReference}
        {...{ [DOCUMENT_DRAWN_ATTRIBUTE]: editor !== undefined || undefined }}
        ref={article}
      >
        <div ref={root} />
        {pastVersion || requirementCoverage === undefined ? null : (
          <RequirementMarks
            hosts={requirementHosts}
            requirements={requirementCoverage.requirements}
          />
        )}
        {/* The link titles and the ask blocks read their records together, in reads of several
            records (`ReadTogether`), let go once every link title has mounted
            (`DocumentReferences`), unless the page stops waiting for the first sync that builds
            the editor they mount in (`FIRST_SYNC_WAIT_MS`). */}
        <ReadTogether
          waiting={
            !pastVersion && shownLoadError === undefined && !admissionHidesEditor && !syncGivenUp
          }
        >
          <DocumentReferences editor={editor} source={textSource} />
          <DocumentRefPicker
            editor={editor}
            enabled={editorAccess(schemaReadOnly) === "edit"}
            issueKey={owner.kind === "issue" ? owner.key : undefined}
            project={owner.kind === "document" ? owner.project : undefined}
          />
          {askBlockHosts.map((host) => {
            const blockId = String(host.node.attrs.blockId);
            if (blockId === hostedBlockId) return null;
            return (
              <AskBlockCard
                ask={blockAsks.find((candidate) => candidate.block_id === blockId)}
                freshness={freshness}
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
        </ReadTogether>
        <BlockReferenceRail
          items={referenceItems}
          onFilterBlock={(blockId) => marginRef.current.filterToBlock(blockId)}
          onFocusBlock={(blockId) =>
            focusInEditor((reveal) => editorRef.current?.focusBlock(blockId, { reveal }))
          }
        />
      </article>
    </>
  );
}
