import {
  Fragment,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import type { DisplayTree } from "../../../api/types";
import { pageFailedText, pageHeaderControl } from "../../../theme/classes";
import { pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { getAskThread, rewriteAsk } from "../../ask-body/ask-writes";
import { rowText, textMarks } from "../../dashboard/row-text";
import { cardPaths, fromEntry } from "../../decision-card/adapters";
import type { CardPaths } from "../../decision-card/DecisionCard";
import { useAskAnswerForm } from "../../inbox/useAskAnswerForm";
import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { appKeymap, useKeymap } from "../../shell/keymap";
import { criterionNodeAuthor } from "../criteria-view/criteria-model";
import { decisionQuestion, projectDecisionsItems } from "../decisions-filter/decisions-items";
import type { AskEntry, DecisionsEntry } from "../decisions-filter/decisions-parts";
import { GraphDeleteDialog } from "../graph-editing/GraphDeleteDialog";
import { GraphDraftNode } from "../graph-editing/GraphDraftNode";
import { GraphEditStatus } from "../graph-editing/GraphEditStatus";
import { GraphNodeMenu } from "../graph-editing/GraphNodeMenu";
import { graphNodeFacts, pendingWords } from "../graph-editing/graph-editing-model";
import { useGraphEditing } from "../graph-editing/useGraphEditing";
import { CanonicalLenses, useCanonicalLensControls } from "../lenses-view/CanonicalLenses";
import { ConstraintList } from "../lenses-view/Constraints";
import { canonicalConstraint, canonicalNodeAddress } from "../lenses-view/canonical-lenses";
import { LensControl, LensMenuItems } from "../lenses-view/LensControl";
import type { LensActionsRenderer } from "../lenses-view/LensList";
import { lensNodeId } from "../lenses-view/lens-model";
import { SharedNodeRow } from "../NodeRow";
import { NodeEditor } from "../node-editor/NodeEditor";
import type { NodeEditorTransport } from "../node-editor/node-editor-state";
import { shortDay } from "../node-time";
import { MemoSurface } from "../outline/MemoSurface";
import { type NodeDispositionContext, outlineKind } from "../outline/node-kind-tables";
import { neutralKindMark, resolveNodeMarks } from "../outline/node-marks";
import {
  nextChildrenWindow,
  type OutlineNode,
  type OutlineReadFailure,
  type OutlineSource,
} from "../outline/outline-source";
import {
  foldPreview,
  heldChildrenSummary,
  type ReaderFolds,
  readerFoldKey,
  useReaderFolds,
} from "../outline/reader-fold";
import {
  type SharedNodeContent,
  SharedNodeItem,
  type SharedNodeItemProps,
} from "../outline/SharedNodeItem";
import { type ReplyItem, type StatementItem, useOutlineWriter } from "../outline-writer";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, EMPTY_STATE_LINES, GRAPH_WORDS, SETTLE_WORDS } from "../page-words";
import { RowText, withoutDirectiveLines } from "../RowText";
import { FailedReadLine } from "../slots/failed-read-line";
import { moveToRow } from "../useTreeKeymap";
import {
  type GraphRow,
  type GraphViewModel,
  projectGraphView,
  visibleGraphRows,
} from "./graph-model";
import { maySettle, type SettleTransport, useNodeSettle } from "./node-settle";

export interface GraphViewBodyProps {
  readonly issueKey: string;
  readonly view?: "conversation" | "graph";
  readonly ownerMode?: "document" | "node";
  readonly nodeEditorTransport?: NodeEditorTransport;
  readonly isClosed?: boolean;
  /** Graph's canonical answer as projected (`projectOutline(pages, "graph")`); undefined while
   *  its first page is out, which draws the tree with no row and no empty-state sentence. */
  readonly source: OutlineSource | undefined;
  /** The width the frame gives the view, never the window's. */
  readonly allocatedFrameWidthPx: number;
  /** The node an address, a chip, a Contents entry, `q` or `w` names, by the read's id. */
  readonly addressedNodeId?: string;
  /** The reader's acts since the address was followed: a reader who acted keeps their place. */
  readonly addressActs?: RefObject<AbortController | undefined>;
  /** Tells the host whether the outline draws the addressed node, once the read can say. */
  readonly onAddressDrawn?: (drawn: boolean) => void;
  /** The outline read that stands failed, drawn as its line with Retry where the unread rows go. */
  readonly failure?: OutlineReadFailure;
  /** Reads the next page of the outline; the control is drawn while a page remains. */
  readonly onNextPage?: () => void;
  /** A settle landed: the host reads the outline, the coverage and the open view again. */
  readonly onSettled: (nodeId: string) => void;
  /** The settle's transport, where a test hands a stand-in for the page's write path. */
  readonly settleTransport?: SettleTransport;
  /** Who is reading, whose own questions wait on them. */
  readonly reader?: string;
  /** Where a decision card's links go. */
  readonly paths?: CardPaths;
  /** Draws a node's stored words whole; the page's row text where none is given. */
  readonly renderText?: (node: OutlineNode) => ReactNode;
  /** Whether the body draws the memo's surface over the outline; false where the page's frame
   *  already draws the memo's sentences. */
  readonly drawMemo?: boolean;
}

const ROW = "[data-node-row]";
const MOVE_KEYS: ReadonlySet<string> = new Set(["j", "k", "ArrowDown", "ArrowUp", "Home", "End"]);
const NO_ROWS: GraphViewModel = {
  addressedNodeId: undefined,
  breadcrumbs: [],
  firstFocusNodeId: undefined,
  issue: undefined,
  memo: undefined,
  placements: new Map(),
  rows: [],
  zoomRootId: undefined,
};

/** A node's stored words as the page's rows draw them: the directive's own lines left out, from
 *  the server's reading of the text where the read sent one. */
function storedWords(node: OutlineNode): ReactNode {
  const tree = node.text_tree;
  return (
    <RowText
      markdown={withoutDirectiveLines(node.text)}
      {...(tree === undefined || tree === null ? {} : { tree: tree as DisplayTree })}
    />
  );
}

function rowElement(tree: HTMLElement | null, nodeId: string): HTMLElement | undefined {
  return [...(tree?.querySelectorAll<HTMLElement>(ROW) ?? [])].find(
    (row) => row.dataset.nodeId === nodeId
  );
}

/** A control inside a row is pressed without taking the focus off the row. */
function keepRowFocus(event: MouseEvent): void {
  event.preventDefault();
}

/** What each drawn row hands its frame, whichever renderer draws its words. */
type RowFrame = Omit<
  SharedNodeItemProps,
  "content" | "disposition" | "folds" | "heldChildren" | "node" | "onFoldsChange"
>;

interface RowViewProps {
  readonly row: GraphRow;
  readonly frame: RowFrame;
  readonly disposition: NodeDispositionContext;
  readonly folds: ReaderFolds;
  readonly onFoldsChange: (folds: ReaderFolds) => void;
  readonly words: ReactNode;
}

/**
 * Graph, the complete outline (R12): every node the read holds under the parent the server
 * answered, each whole and unfolded, as one WAI-ARIA tree of the shared rows. A shared node is
 * one stored node on each of its placements: the reader's fold and a settle are kept by its id,
 * so every placement folds and reads "Settling…" together.
 *
 * - The reader folds with a row's control, ← and →, or `o`, and `z` unfolds all
 *   (`useReaderFolds`); `j`, `k`, the arrows, Home and End move between rows while a row holds
 *   the focus.
 * - A row that holds others zooms: the outline then draws that row and what stands under it
 *   alone, under a breadcrumb of its ancestors from the issue down.
 * - A node draws its first 50 children, then a control with the exact remaining count.
 * - A focused proposed row has Settle, which `f` presses (`node-settle.ts`).
 * - The memo the read marks is no row; its surface stands over the outline.
 * - Structural write components share one controller. Until native routes are bound its
 *   transport stays undefined; a document-mode menu offers Lens alone.
 */
export function GraphViewBody({
  addressActs,
  addressedNodeId,
  allocatedFrameWidthPx,
  drawMemo = true,
  failure,
  isClosed = false,
  issueKey,
  nodeEditorTransport,
  onAddressDrawn,
  onNextPage,
  onSettled,
  paths,
  reader,
  renderText = storedWords,
  settleTransport,
  ownerMode: givenOwnerMode,
  view = "graph",
  source,
}: GraphViewBodyProps): ReactNode {
  const [zoomId, setZoomId] = useState<string | undefined>(undefined);
  const lenses = useCanonicalLensControls(issueKey, view);
  const writer = useOutlineWriter();
  // Only an explicit conversion flag can infer native ownership; absent metadata stays read-only.
  const ownerMode = givenOwnerMode ?? (source?.pages[0]?.converted === true ? "node" : "document");
  const whole = useMemo(
    () =>
      source === undefined
        ? NO_ROWS
        : projectGraphView(source, {
            view,
            ...(addressedNodeId === undefined ? {} : { addressedNodeId }),
          }),
    [addressedNodeId, source, view]
  );
  const model = useMemo(
    () =>
      source === undefined || zoomId === undefined
        ? whole
        : projectGraphView(source, {
            view,
            zoomRootId: zoomId,
            ...(addressedNodeId === undefined ? {} : { addressedNodeId }),
          }),
    [addressedNodeId, source, view, whole, zoomId]
  );
  const byKey = useMemo(() => {
    const held = new Map<string, GraphRow>();
    const walk = (row: GraphRow): void => {
      held.set(row.placementKey, row);
      for (const child of row.children) walk(child);
    };
    for (const row of model.rows) walk(row);
    return held;
  }, [model]);
  // The shared cards of a question and of a decision draw from the records the Decisions filter
  // reads off the same answer, so the two views agree on every field.
  const records = useMemo(() => {
    const held = new Map<string, DecisionsEntry>();
    if (source === undefined) return held;
    const { parts } = projectDecisionsItems(source, reader);
    for (const part of [
      parts.open_questions,
      parts.review,
      parts.yours,
      parts.others,
      parts.agents,
    ]) {
      for (const entry of part) held.set(entry.node.id, entry);
    }
    return held;
  }, [reader, source]);

  const tree = useRef<HTMLDivElement>(null);
  const [focusedKey, setFocusedKey] = useState<string | undefined>(undefined);
  const [focusWithin, setFocusWithin] = useState(false);
  const focusedRow = focusedKey === undefined ? undefined : byKey.get(focusedKey);
  const rowHasFocus = (): boolean => {
    const active = document.activeElement;
    return (
      active instanceof HTMLElement &&
      tree.current?.contains(active) === true &&
      active.closest(ROW) !== null
    );
  };
  const { folds, setFolds } = useReaderFolds({
    hasChildren: (focusedRow?.children.length ?? 0) > 0,
    hasRowFocus: rowHasFocus,
    nodeId: focusedRow?.nodeId,
  });
  const focusNode = (id: string) => rowElement(tree.current, id)?.focus({ preventScroll: true });
  const editing = useGraphEditing({
    onFocusNode: focusNode,
    onGone: () => {
      tree.current?.querySelector<HTMLElement>(ROW)?.focus({ preventScroll: true });
    },
    onReread: () => onSettled(focusedRow?.nodeId ?? issueKey),
    onUnfold: (id) => setFolds(new Set([...folds].filter((held) => held !== id))),
    reader,
    transport: undefined,
    view,
  });
  const renderLensActions: LensActionsRenderer = (target, triggeredBy) => {
    if (view !== "graph" || source === undefined) return null;
    const row = model.placements.get(lensNodeId(target.address))?.[0];
    if (row === undefined) return null;
    return (
      <GraphNodeMenu
        editing={editing}
        facts={graphNodeFacts(row, source, {
          closed: isClosed,
          issueKey,
          ownerMode,
          transportReady: false,
        })}
        placementKey={row.placementKey}
        renderLensItems={(close) => (
          <LensMenuItems
            {...lenses}
            close={close}
            issueKey={row.node.issue ?? issueKey}
            target={target}
            triggeredBy={triggeredBy}
          />
        )}
        view={view}
      />
    );
  };
  const lensChildren = useMemo(() => {
    const ids = new Set<string>();
    if (source === undefined) return ids;
    for (const node of source.nodes.values()) {
      if (
        outlineKind(node) === "lens" &&
        node.parent !== null &&
        (model.placements.has(node.parent.id) || node.parent.id === model.memo?.id)
      ) {
        ids.add(node.id);
      }
    }
    for (const node of source.nodes.values()) {
      if (node.parent !== null && ids.has(node.parent.id)) ids.add(node.id);
    }
    return ids;
  }, [model, source]);
  const [shown, setShown] = useState<ReadonlyMap<string, number>>(() => new Map());
  const entries = useMemo(
    () =>
      visibleGraphRows(model, {
        folds,
        shown,
        ...(model.addressedNodeId === undefined ? {} : { revealNodeId: model.addressedNodeId }),
      }),
    [folds, model, shown]
  );
  const drawnKeys = useMemo(
    () => entries.flatMap((entry) => (entry.kind === "row" ? [entry.row.placementKey] : [])),
    [entries]
  );

  const settles = useNodeSettle({
    issueKey,
    onSettled,
    ...(settleTransport === undefined ? {} : { transport: settleTransport }),
  });
  const { reconcile } = settles;
  useEffect(() => {
    reconcile((id) => source?.nodes.get(id)?.state === "proposed");
  }, [reconcile, source]);
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "graph-settle",
      keys: "f",
      label: SETTLE_WORDS.act,
      // The act is the focused row's alone, so the palette offers no row for it.
      palette: false,
      run: () => {
        if (focusedRow !== undefined) settles.settle(focusedRow.node);
      },
      when: () => focusedRow?.node.state === "proposed" && rowHasFocus(),
    },
  ]);

  // An address puts its node's row on the screen with the focus, once per address, whatever the
  // node's state (R18.20): out of a zoom that does not draw it, with every fold above it opened.
  const landed = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (addressedNodeId === undefined) {
      landed.current = undefined;
      return;
    }
    // The landing reads the row from the tree, so it waits until rows are drawn.
    if (landed.current === addressedNodeId || entries.length === 0) return;
    const target = model.addressedNodeId;
    if (target === undefined) {
      if (whole.addressedNodeId !== undefined && zoomId !== undefined) setZoomId(undefined);
      return;
    }
    const open = new Set(folds);
    const seen = new Set<string>();
    let above = model.placements.get(target)?.[0]?.parentId ?? null;
    while (above !== null && !seen.has(above)) {
      seen.add(above);
      open.delete(above);
      above = model.placements.get(above)?.[0]?.parentId ?? null;
    }
    if (open.size !== folds.size) {
      setFolds(open);
      return;
    }
    const row = rowElement(tree.current, target);
    if (row === undefined) return;
    landed.current = addressedNodeId;
    if (addressActs?.current?.signal.aborted !== true) moveToRow(row);
  }, [addressActs, addressedNodeId, entries, folds, model, setFolds, whole, zoomId]);
  useLayoutEffect(() => {
    if (onAddressDrawn === undefined || source === undefined || addressedNodeId === undefined) {
      return;
    }
    if (whole.addressedNodeId !== undefined) onAddressDrawn(true);
    // A node no loaded page holds may still come: the host reads on until the last page.
    else if (source.nextCursor === null && source.nextCommentsBefore === null) {
      onAddressDrawn(false);
    }
  }, [addressedNodeId, onAddressDrawn, source, whole]);

  // The tree's one tab stop: the row the reader left, else the first focus, else the first row.
  const firstKey =
    model.firstFocusNodeId === undefined
      ? undefined
      : model.placements.get(model.firstFocusNodeId)?.[0]?.placementKey;
  const tabStopKey =
    [focusedKey, firstKey].find((key) => key !== undefined && drawnKeys.includes(key)) ??
    drawnKeys[0];

  const keyDown = (event: KeyboardEvent<HTMLElement>) => {
    // Any key is the reader's next act, which a refusal's sentence stands until (R18.13).
    settles.acted();
    // A key with Ctrl, Alt or Meta is the browser's or another binding's, a key that goes on
    // with a chord is the keymap's, and a key a control inside a row held back is its own.
    if (event.altKey || event.ctrlKey || event.metaKey || event.defaultPrevented) return;
    if (appKeymap.pending() !== "" || !MOVE_KEYS.has(event.key)) return;
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    if (target.isContentEditable || target.matches("input, select, textarea")) return;
    const rows = [...event.currentTarget.querySelectorAll<HTMLElement>(ROW)];
    const row = target.closest<HTMLElement>(ROW);
    const at = row === null ? -1 : rows.indexOf(row);
    if (at === -1) return;
    const to =
      event.key === "Home"
        ? rows[0]
        : event.key === "End"
          ? rows.at(-1)
          : event.key === "j" || event.key === "ArrowDown"
            ? rows[Math.min(at + 1, rows.length - 1)]
            : rows[Math.max(at - 1, 0)];
    if (to === undefined) return;
    event.preventDefault();
    moveToRow(to);
  };

  const cardLinks = paths ?? cardPaths(issueKey, undefined);
  const line =
    failure === undefined ? null : (
      <div data-graph-unreadable="">
        <FailedReadLine
          message={failure.message}
          onRetry={failure.retry}
          retrying={failure.retrying}
          {...(failure.failure === undefined ? {} : { failure: failure.failure })}
          {...(failure.speaks === undefined ? {} : { speaks: failure.speaks })}
        />
      </div>
    );
  const remaining = source?.pages.at(-1)?.remaining ?? null;
  return (
    <div className="flex w-full min-w-0 flex-col" data-graph-body="" data-view={view}>
      {drawMemo && model.memo !== undefined ? (
        <div className="mb-3 min-w-0" {...authorText}>
          <MemoSurface nodeId={model.memo.id}>{renderText(model.memo)}</MemoSurface>
          {source === undefined ? null : (
            <CanonicalLenses
              controls={lenses}
              node={model.memo}
              renderActions={renderLensActions}
              source={source}
            />
          )}
        </div>
      ) : null}
      {model.breadcrumbs.length === 0 ? null : (
        <nav
          aria-label={GRAPH_WORDS.zoom_path}
          className={`mb-2 min-w-0 text-xs leading-4 ${pageMutedText}`}
          data-zoom-breadcrumbs=""
        >
          <ol className="m-0 flex min-w-0 list-none flex-wrap items-center gap-x-2 p-0">
            {model.breadcrumbs.map((crumb) => (
              <li className="min-w-0" key={crumb.nodeId ?? ""}>
                {crumb.current ? (
                  <span aria-current="location" data-zoom-crumb="" {...authorText}>
                    {crumb.line}
                  </span>
                ) : (
                  <button
                    className={pageHeaderControl}
                    data-zoom-crumb=""
                    onClick={() => setZoomId(crumb.nodeId ?? undefined)}
                    type="button"
                    {...authorText}
                  >
                    {crumb.line}
                  </button>
                )}
              </li>
            ))}
          </ol>
        </nav>
      )}
      {/* A failed read's line stands where the rows it could not read go, and never in the tree:
          over it while no row is drawn, and after the rows a later page failed behind. */}
      {entries.length === 0 ? line : null}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        data-graph-view=""
        onBlur={(event) => {
          const to = event.relatedTarget;
          if (!(to instanceof Node && event.currentTarget.contains(to))) setFocusWithin(false);
        }}
        onFocus={() => setFocusWithin(true)}
        onKeyDown={keyDown}
        onPointerDownCapture={settles.acted}
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {source !== undefined && failure === undefined && entries.length === 0 ? (
          <p className={`text-sm leading-5 ${pageQuietText}`} role="none" {...pageChrome}>
            {EMPTY_STATE_LINES.conversation}
          </p>
        ) : null}
        {entries.map((entry) => {
          if (entry.kind === "more") {
            return (
              <div
                className="min-w-0 pb-4"
                key={`more:${entry.pageKey}`}
                role="none"
                style={{ paddingInlineStart: Math.min(Math.max(entry.level - 1, 0), 6) * 28 + 32 }}
              >
                <button
                  className={pageHeaderControl}
                  data-graph-more={entry.pageKey}
                  onClick={() =>
                    setShown((held) =>
                      new Map(held).set(
                        entry.pageKey,
                        nextChildrenWindow(entry.shown + entry.remaining, entry.shown).shown
                      )
                    )
                  }
                  type="button"
                  {...pageChrome}
                >
                  {`${GRAPH_WORDS.next_children} · ${entry.remaining.toLocaleString()} ${GRAPH_WORDS.left}`}
                </button>
              </div>
            );
          }
          const { row } = entry;
          if (lensChildren.has(row.nodeId)) return null;
          const target = { ...row.node, address: canonicalNodeAddress(row.node) };
          const menu =
            view === "graph" && source !== undefined ? (
              <GraphNodeMenu
                editing={editing}
                facts={graphNodeFacts(row, source, {
                  closed: isClosed,
                  issueKey,
                  ownerMode,
                  transportReady: false,
                })}
                placementKey={row.placementKey}
                renderLensItems={(close) => (
                  <LensMenuItems
                    {...lenses}
                    close={close}
                    issueKey={row.node.issue ?? issueKey}
                    target={target}
                  />
                )}
                view={view}
              />
            ) : (
              <LensControl {...lenses} issueKey={row.node.issue ?? issueKey} target={target} />
            );
          const addressLink = (
            <Link
              className={pageHeaderControl}
              tabIndex={-1}
              to={buildIssuePath({
                key: row.node.issue ?? issueKey,
                kind: "graph",
                node: row.nodeId,
              })}
              {...pageChrome}
            >
              {GRAPH_WORDS.address}
            </Link>
          );
          if (row.kind === "constraint" && source !== undefined) {
            return (
              <Fragment key={row.placementKey}>
                <ConstraintList
                  constraints={[canonicalConstraint(row.node)]}
                  controls={lenses}
                  renderActions={() => (
                    <>
                      {addressLink}
                      {menu}
                    </>
                  )}
                  view={view}
                />
                <CanonicalLenses
                  controls={lenses}
                  level={row.level}
                  node={row.node}
                  renderActions={renderLensActions}
                  source={source}
                />
              </Fragment>
            );
          }
          const author = criterionNodeAuthor(row.node);
          const document = row.node.document;
          const artifact =
            document !== null && typeof document === "object" && "artifact_id" in document
              ? document.artifact_id
              : undefined;
          const ownIssue = row.node.issue === undefined || row.node.issue === issueKey;
          const reply: ReplyItem | StatementItem | undefined =
            ownIssue &&
            author !== undefined &&
            (row.kind === "ask" || row.kind === "comment" || row.kind === "message")
              ? { author, id: row.nodeId, kind: row.kind, text: row.node.text }
              : ownIssue &&
                  row.node.visibility !== "author" &&
                  (row.kind === "requirement" || row.kind === "criterion") &&
                  typeof artifact === "string"
                ? {
                    ...(author === undefined ? {} : { author }),
                    artifact,
                    id: row.nodeId,
                    kind: "statement",
                    text: withoutDirectiveLines(row.node.text),
                  }
                : undefined;
          const focused = focusWithin && focusedKey === row.placementKey;
          const held = settles.states.get(row.nodeId);
          const frame: RowFrame = {
            actions: (
              <>
                {addressLink}
                {reply === undefined || writer === undefined ? null : (
                  <button
                    className={pageHeaderControl}
                    onClick={() => writer.replyTo(reply)}
                    onMouseDown={keepRowFocus}
                    tabIndex={-1}
                    type="button"
                    {...pageChrome}
                  >
                    {CONTROL_LABELS.reply}
                  </button>
                )}
                {menu}
                {focused && row.node.state === "proposed" ? (
                  <button
                    aria-busy={!maySettle(settles.states, row.nodeId)}
                    className={pageHeaderControl}
                    data-row-action="settle"
                    onClick={() => settles.settle(row.node)}
                    onMouseDown={keepRowFocus}
                    tabIndex={-1}
                    type="button"
                    {...pageChrome}
                  >
                    {SETTLE_WORDS.act}
                  </button>
                ) : null}
                {row.children.length > 0 && row.nodeId !== model.zoomRootId ? (
                  <button
                    className={`${pageHeaderControl} ${focused ? "" : "opacity-0 hover:opacity-100"}`}
                    data-row-action="zoom"
                    onClick={() => setZoomId(row.nodeId)}
                    onMouseDown={keepRowFocus}
                    tabIndex={-1}
                    type="button"
                    {...pageChrome}
                  >
                    {GRAPH_WORDS.zoom_in}
                  </button>
                ) : null}
              </>
            ),
            allocatedFrameWidthPx,
            attribution: <GraphAttribution issueKey={issueKey} row={row} />,
            focused,
            level: row.level,
            onFocus: () => setFocusedKey(row.placementKey),
            state: row.node.state,
            status:
              held?.phase === "settling" ||
              held?.phase === "refused" ||
              pendingWords(editing.state, row.nodeId) !== undefined ||
              editing.state.notices.has(row.nodeId) ? (
                <>
                  <GraphEditStatus editing={editing} live={false} nodeId={row.nodeId} />
                  {held?.phase === "settling" ? (
                    <span data-settle-state="settling" {...pageChrome}>
                      {SETTLE_WORDS.settling}
                    </span>
                  ) : held?.phase === "refused" ? (
                    <span
                      className={pageFailedText}
                      data-settle-refusal={held.refusal.kind}
                      {...pageChrome}
                    >
                      {held.refusal.sentence}
                    </span>
                  ) : null}
                </>
              ) : undefined,
            tabStop: tabStopKey === row.placementKey,
            visibility: row.node.visibility,
          };
          return (
            <Fragment key={row.placementKey}>
              <GraphRowView
                cardLinks={cardLinks}
                disposition={{
                  anchorReady: false,
                  otherIssue: row.node.issue !== undefined && row.node.issue !== issueKey,
                  ownerMode,
                }}
                folds={folds}
                frame={frame}
                issueKey={issueKey}
                isClosed={isClosed}
                nodeEditorTransport={nodeEditorTransport}
                onFoldsChange={setFolds}
                record={records.get(row.nodeId)}
                row={row}
                words={renderText(row.node)}
              />
              {source === undefined || folds.has(row.nodeId) ? null : (
                <CanonicalLenses
                  controls={lenses}
                  level={row.level}
                  node={row.node}
                  renderActions={renderLensActions}
                  source={source}
                />
              )}
            </Fragment>
          );
        })}
      </div>
      <GraphDraftNode editing={editing} returnTo={(id) => rowElement(tree.current, id) ?? null} />
      <GraphDeleteDialog
        editing={editing}
        returnTo={(id) => rowElement(tree.current, id) ?? null}
      />
      {entries.length === 0 ? null : line}
      {source === undefined || source.nextCursor === null || onNextPage === undefined ? null : (
        <div className="min-w-0 pb-4">
          <button
            className={pageHeaderControl}
            data-graph-next-page=""
            onClick={onNextPage}
            type="button"
            {...pageChrome}
          >
            {remaining === null
              ? GRAPH_WORDS.more
              : `${GRAPH_WORDS.more} · ${remaining.toLocaleString()} ${GRAPH_WORDS.left}`}
          </button>
        </div>
      )}
    </div>
  );
}

/** The right end of a row's first line, after its kind: its author and its time, as the read
 *  holds them, and the key of the issue a node of another issue belongs to. A child issue's row
 *  draws its key and no author, since the read gives a child none (R16.14). */
function GraphAttribution({ issueKey, row }: { issueKey: string; row: GraphRow }): ReactNode {
  const { node } = row;
  const actor =
    row.kind === "issue" ? undefined : criterionNodeAuthor(node, row.kind === "reading");
  const agentText = useAgentText(actor?.kind, actor?.id);
  if (row.kind === "issue") {
    return (
      <span data-node-key="" {...authorText}>
        {node.id}
      </span>
    );
  }
  return (
    <>
      {node.issue === undefined || node.issue === issueKey ? null : (
        <span data-node-issue="" {...authorText}>
          {node.issue}
        </span>
      )}
      <span data-node-author="" {...authorText}>
        {agentText.author(actor)}
      </span>
      {node.made_at === null ? null : (
        <span data-node-time="" {...authorText}>
          {shortDay(node.made_at)}
        </span>
      )}
    </>
  );
}

/** One row by its kind's renderer: a question by the shared ask body, a decision by the shared
 *  decision card or, for a person's, as a whole row, and every other kind as its whole words. A
 *  question or a decision the read holds no record of is still drawn whole, as a plain row. */
function GraphRowView({
  cardLinks,
  isClosed,
  issueKey,
  nodeEditorTransport,
  record,
  ...view
}: RowViewProps & {
  readonly cardLinks: CardPaths;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly nodeEditorTransport: NodeEditorTransport | undefined;
  readonly record: DecisionsEntry | undefined;
}): ReactNode {
  const { disposition, folds, frame, onFoldsChange, row, words } = view;
  // A block whose supertag names no kind of the tables is drawn as text.
  const node = outlineKind(row.node) === undefined ? { ...row.node, supertag: "" } : row.node;
  const item = { ...frame, disposition, folds, heldChildren: row.held, node, onFoldsChange };
  if (row.kind === "ask") {
    return record?.kind === "ask" ? (
      <GraphAskRow entry={record} item={item} />
    ) : (
      <GraphPlainRow {...view} />
    );
  }
  if (row.kind === "decision") {
    if (record?.kind !== "decision" || record.decision === undefined) {
      return <GraphPlainRow {...view} />;
    }
    const decision = fromEntry(record.decision);
    const content: SharedNodeContent = {
      card: {
        decision,
        heading: { node: decision.heading, words: decision.heading },
        issueKey,
        palette: "page",
        paths: cardLinks,
        renderText: (text) => (
          <RowText
            markdown={withoutDirectiveLines(text.markdown)}
            {...(text.tree === undefined ? {} : { tree: text.tree })}
          />
        ),
      },
      kind: "decision",
    };
    return <SharedNodeItem {...item} content={content} />;
  }
  return (
    <SharedNodeItem
      {...item}
      content={{
        kind: "text",
        renderText: () =>
          disposition.ownerMode === "node" && nodeEditorTransport !== undefined ? (
            <NodeEditor
              isClosed={isClosed}
              nodeId={row.nodeId}
              onReturnToRow={() => {
                document.activeElement
                  ?.closest<HTMLElement>("[data-node-row]")
                  ?.focus({ preventScroll: true });
              }}
              ownerMode="node"
              protectedContent={row.node.kind === "issue"}
              readOnly={row.node.read_only === true}
              transport={nodeEditorTransport}
            >
              {words}
            </NodeEditor>
          ) : (
            words
          ),
      }}
    />
  );
}

/** A question's row: the shared ask body over the ask the read holds, in the page's palette. */
function GraphAskRow({
  entry,
  item,
}: {
  entry: AskEntry;
  item: Omit<SharedNodeItemProps, "content">;
}): ReactNode {
  const ask = useMemo(() => decisionQuestion(entry), [entry]);
  const form = useAskAnswerForm({ ask, getAskThread, readThread: false });
  return (
    <SharedNodeItem
      {...item}
      content={{
        body: {
          agentNames: "cache",
          ask,
          documentLink: true,
          form,
          frame: "card",
          kindWords: true,
          marks: textMarks,
          palette: "page",
          renderText: rowText,
          rewrite: rewriteAsk,
        },
        kind: "ask",
      }}
    />
  );
}

/** A row drawn by the shared row frame itself, its stored words whole. */
function GraphPlainRow({ folds, frame, onFoldsChange, row, words }: RowViewProps): ReactNode {
  const folded = folds.has(row.nodeId);
  return (
    <SharedNodeRow
      {...frame}
      {...(row.held === 0
        ? {}
        : {
            fold: {
              folded,
              onToggle: () => onFoldsChange(readerFoldKey(folds, row.nodeId, "o")),
              summary: heldChildrenSummary(row.held),
            },
          })}
      kind={neutralKindMark(row.kind)}
      marks={resolveNodeMarks(row.node.state, row.node.visibility)}
      nodeId={row.nodeId}
      words={
        folded ? (
          <p data-node-fold-preview="" {...authorText}>
            {foldPreview(row.node.text)}
          </p>
        ) : (
          words
        )
      }
    />
  );
}
