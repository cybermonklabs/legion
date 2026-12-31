import { hashKey, type QueryKey, useQuery } from "@tanstack/react-query";
import {
  Fragment,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useNavigate } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
} from "../../../api/queries";
import type { Actor, DisplayTree, IssueDetails } from "../../../api/types";
import { errorOf, readOut } from "../../../components/read-button";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { KEPT_SCROLLER } from "../../../components/scroll-box-names";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import {
  pageDecisionText,
  pageFocusedRow,
  pageHairBg,
  pageHairBorder,
  pageKindBullet,
  pagePaperBg,
  pageStateText,
  pageWordsText,
} from "../../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { moveTheScroll } from "../../doc/readers-place";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { useAgentText } from "../../refs/AgentName";
import { blockFragment } from "../../refs/block-reference";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { standsFailed } from "../../refs/reference-target";
import {
  buildReferencePath,
  type PagedReferenceRoute,
  pagedRoute,
  parseNodeReference,
} from "../../refs/routes";
import { appKeymap } from "../../shell/keymap";
import { focusIsLoose } from "../../shell/roving";
import { treeItemOf, useAddressActed, useAddressLanding } from "../address-landing";
import { agentRoleWord } from "../agent-role";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { useDocumentAdmissions } from "../document-admission";
import { useDocumentStage } from "../document-stage";
import { useSetFocusedNode } from "../focused-node";
import { type BriefCounts, ChecksNumber, IssueThreeThings } from "../IssueThreeThings";
import { focusedNodeOf, type OutlineRequest, useReleaseFocus } from "../IssueTree";
import { CLEARANCE, partToPlace, useHeldInRoom } from "../identity-block";
import { presetPath } from "../issue-address";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";
import { NodeGlyph } from "../NodeGlyph";
import { NodeEdges, useRowOnScreen } from "../NodeRow";
import { shortDay } from "../node-time";
import { useIssueNames } from "../one-line";
import type { OutlineReads } from "../outline-reads";
import { useTakeOutlineRequest } from "../outline-request";
import { useOutlineWriter } from "../outline-writer";
import { editNote, noteAfterDraw, type OwnAct } from "../own-act";
import { authorText, KEY_REPORTS, pageChrome } from "../page-structure";
import {
  authorKind,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  nodeStateWord,
  SPEC_WORDS,
  STATE_LINES,
  sentenceCase,
  VERIFICATION_WORDS,
} from "../page-words";
import { usePressFocus } from "../press-focus";
import { RowText, useOutOfTabOrder } from "../RowText";
import { FailedReadLine } from "../slots/failed-read-line";
import { specSummary } from "../spec-summary";
import { treeContext } from "../target-naming";
import {
  type FocusedRowNote,
  focusedRowIn,
  focusedRowNote,
  focusedTreeItem,
  nearestRowIn,
  nodeRowSelectorOf,
  TAB_STOP_ROW,
} from "../tree-focus";
import { nodesInOrder, rowKeyOf } from "../tree-keys";
import { type LineRead, useLineRefusals } from "../useLineRefusals";
import { nodeEditable, type OnEditing, useNodeEditing } from "../useNodeEditing";
import { moveToRow, useTreeKeymap } from "../useTreeKeymap";
import { CAP } from "../verification-filter/VerificationFilterBody";
import { holdWhereItStands } from "./hold-where-it-stands";
import { statementWordsAt } from "./pressed-words";
import {
  type SpecDecision,
  type SpecGroup,
  type SpecMark,
  type SpecParent,
  type SpecSaid,
  type SpecStatement,
  specDecidedBy,
} from "./spec-decided-by";
import { treeRead } from "./tree-read";

const NOTHING = (): void => {};

export function SpecFilterBody({
  addressActs,
  context,
  counts,
  emptyLine,
  holdsEscape,
  issue,
  namesLine,
  onEditing,
  published,
  reader,
  readsSettled,
  request,
  reveal,
  root,
  view,
}: {
  addressActs?: RefObject<AbortController | undefined>;
  context: ReadonlySet<string>;
  counts: BriefCounts | undefined;
  emptyLine: string;
  holdsEscape: boolean;
  issue: IssueDetails;
  namesLine: OutlineReads["names"];
  onEditing: OnEditing;
  published: PublishedReferences;
  reader: string | undefined;
  readsSettled: boolean;
  request?: OutlineRequest;
  reveal?: string;
  root: TreeNode;
  view: TreeNode;
}): ReactNode {
  const navigate = useNavigate();
  const spec = primarySpec(issue);
  const verification = roleDocument(issue, "verification");
  const coverageQuery = issueCoverageQuery(issue.key);
  const specBlocksQuery = artifactBlocksQuery(spec?.id ?? "");
  const resultsQuery = issueResultsQuery(issue.key);
  const checksQuery = artifactBlocksQuery(verification?.id ?? "");
  const decisionsQuery = issueDecisionsQuery(issue.key, true);
  const asksQuery = issueAsksQuery(issue.key);
  const coverageRead = useQuery(treeRead(coverageQuery));
  const specBlocksRead = useQuery(treeRead(specBlocksQuery));
  const resultsRead = useQuery(treeRead(resultsQuery));
  const checksRead = useQuery(treeRead(checksQuery));
  const decisionsRead = useQuery(treeRead(decisionsQuery));
  const asksRead = useQuery(treeRead(asksQuery));
  const coverageHeld = coverageRead.data !== undefined;
  const specBlocksHeld = spec === undefined || specBlocksRead.data !== undefined;
  const resultsHeld = resultsRead.data !== undefined;
  const verificationBlocksHeld = verification === undefined || checksRead.data !== undefined;
  const decisionsHeld = decisionsRead.data !== undefined;
  const asksHeld = asksRead.data !== undefined;
  const statementsHeld = specBlocksHeld && coverageHeld;
  const marked = resultsHeld && coverageHeld && verificationBlocksHeld;
  const decidedHeld = decisionsHeld && asksHeld;
  const lines = [
    {
      line: "statements",
      message: STATE_LINES.statements_unreadable,
      reads: [lineRead(coverageQuery, coverageRead), lineRead(specBlocksQuery, specBlocksRead)],
    },
    {
      line: "results",
      message: STATE_LINES.spec_results_unreadable,
      reads: [lineRead(resultsQuery, resultsRead), lineRead(checksQuery, checksRead)],
    },
    {
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      reads: [lineRead(decisionsQuery, decisionsRead)],
    },
    {
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      reads: [lineRead(asksQuery, asksRead)],
    },
  ] as const;
  const counted = useLineRefusals(lines.map(({ reads }) => reads));
  const unreadable = lines
    .map((group, at) => ({
      ...group,
      failed: group.reads.flatMap(({ failing, read }) => (failing ? [read] : [])),
      refusals: counted[at].refusals,
      speaks: counted[at].speaks,
      stands: counted[at].stands,
    }))
    .filter(({ stands }) => stands);
  const lineNames = useIssueNames(issue.key);
  const nodeIdOf = useMemo(() => treeContext({ issue }).nodeIdOf, [issue]);
  const { groups, others } = useMemo(
    () =>
      specDecidedBy({
        asksHeld,
        checks: resultsRead.data?.checks ?? [],
        decisions: decisionsRead.data,
        lineNames,
        nodeIdOf,
        reader,
        root,
        view,
      }),
    [asksHeld, decisionsRead.data, lineNames, nodeIdOf, reader, resultsRead.data, root, view]
  );
  const specSlug = spec?.slug ?? "";
  const summary = useMemo(() => specSummary(root, specSlug), [root, specSlug]);
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const tree = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [openCell, setOpenCell] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const [report, setReport] = useState<{ readonly line: string; readonly row: string }>();
  const reportHere = useCallback((line: string) => {
    const row = focusedRowIn(tree.current)?.dataset.nodeId;
    setReport(line === "" || row === undefined ? undefined : { line, row });
  }, []);
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const admissions = useDocumentAdmissions();
  const ownEdit = useRef<OwnAct | undefined>(undefined);
  const drawnView = useRef(view);
  drawnView.current = view;
  const noteEdit = useCallback((row: string, block: DisplayTree) => {
    const note = editNote(tree.current, row, block, drawnView.current);
    if (note !== undefined) ownEdit.current = note;
  }, []);
  const { edit, editing, stopEditing } = useNodeEditing({
    artifacts,
    container: tree,
    onEditing,
    onOwnEdit: noteEdit,
    onReport: reportHere,
  });
  const statements = useMemo(
    () => [
      ...groups.flatMap((group) =>
        group.runs.flatMap((run) => run.statements.map((statement) => statement.node))
      ),
      ...others,
    ],
    [groups, others]
  );
  const { rows, rowKeys } = useMemo(() => {
    const rows = statements.map((node) => ({ kind: "node" as const, level: 1, node, trail: [] }));
    const rowKeys = new Map(rows.map((row) => [row.node.id, rowKeyOf(row)]));
    return { rows, rowKeys };
  }, [statements]);
  const editingRow = editing?.row;
  const heldRow = useRef<FocusedRowNote | undefined>(undefined);
  useEffect(() => {
    const container = tree.current;
    const order = rows.map((row) => rowKeyOf(row));
    const held = heldRow.current;
    const own = ownEdit.current;
    if (editingRow !== undefined && !order.includes(editingRow)) stopEditing();
    if (
      held !== undefined &&
      !order.includes(held.key) &&
      own !== undefined &&
      own.id === held.node &&
      focusIsLoose(container)
    ) {
      ownEdit.current = undefined;
      const nearest = nearestRowIn(container, order, held.index);
      if (nearest !== null) moveToRow(nearest);
    }
    ownEdit.current = noteAfterDraw(ownEdit.current, view, editingRow);
    heldRow.current = focusedRowNote(container, order);
  }, [editingRow, rows, stopEditing, view]);
  const takeFocus = useCallback(
    (node: TreeNode) => {
      setFocused(node.id);
      setOpenCell(undefined);
      setStop(node.id);
      setReport((held) => (held?.row === node.id ? held : undefined));
      setFocusedNode(focusedNodeOf(node));
    },
    [setFocusedNode]
  );
  const takeCell = useCallback(
    (decision: SpecDecision | undefined, open: string | undefined) => {
      setFocused(undefined);
      setOpenCell(open);
      setReport(undefined);
      const id = decision?.node ?? decision?.id;
      const node = id === undefined ? undefined : nodesInOrder(root).find((one) => one.id === id);
      setFocusedNode(node === undefined ? undefined : focusedNodeOf(node));
    },
    [root, setFocusedNode]
  );
  type ItemFocus = {
    readonly item: HTMLElement;
    readonly take: () => void;
  };
  const pressReadPlacement = useRef<(() => void) | undefined>(undefined);
  const [readPressPlacement, setReadPressPlacement] = useState<(() => void) | undefined>();
  useLayoutEffect(() => readPressPlacement?.(), [readPressPlacement]);
  const press = usePressFocus<ItemFocus>(
    (focus) => {
      const readPlacement = pressReadPlacement.current;
      pressReadPlacement.current = undefined;
      focus.take();
      if (readPlacement !== undefined) setReadPressPlacement(() => readPlacement);
    },
    ({ item }) => item.contains(document.activeElement)
  );
  const focusItem = useCallback(
    (item: HTMLElement, take: () => void) => press.focus({ item, take }),
    [press]
  );
  const focusStatement = useCallback(
    (item: HTMLElement, node: TreeNode) => focusItem(item, () => takeFocus(node)),
    [focusItem, takeFocus]
  );
  const focusCell = useCallback(
    (item: HTMLElement, decision: SpecDecision | undefined, open: string | undefined) =>
      focusItem(item, () => takeCell(decision, open)),
    [focusItem, takeCell]
  );
  const leave = useCallback(() => {
    setFocused(undefined);
    setOpenCell(undefined);
  }, []);
  const releaseFocus = useReleaseFocus({ editing: editing !== undefined, onLeave: leave });
  const goTo = useCallback((id: string): boolean => {
    const target = treeItemOf(tree.current, id);
    if (target !== null) moveToRow(target);
    return target !== null;
  }, []);
  const toOwnCell = useCallback((): boolean => {
    const container = tree.current;
    const statement = document.activeElement?.closest<HTMLElement>("[data-spec-statement]");
    const id = statement?.dataset.nodeId;
    if (container === null || statement == null || id === undefined) return false;
    if (!container.contains(statement)) return false;
    const cell = container.querySelector<HTMLElement>(
      `[data-spec-cell][data-spec-statements~="${CSS.escape(id)}"]`
    );
    if (cell?.hasAttribute("data-decision-id") === true) cell.focus();
    else reportHere(decidedHeld ? KEY_REPORTS.no_decision : "");
    return true;
  }, [decidedHeld, reportHere]);
  const leaveCell = useCallback(
    (cell: HTMLElement, step: 1 | -1): void => {
      const rows = [...(tree.current?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])];
      const ids = (cell.dataset.specStatements ?? "").split(" ");
      const first = rows.findIndex((row) => row.dataset.nodeId === ids[0]);
      const last = rows.findIndex((row) => row.dataset.nodeId === ids.at(-1));
      reportHere("");
      const to = step > 0 ? (rows[last + 1] ?? rows[last]) : (rows[first - 1] ?? rows[first]);
      if (to !== undefined) moveToRow(to);
    },
    [reportHere]
  );
  const takeRequest = useTakeOutlineRequest();
  useEffect(() => {
    if (request === undefined || !takeRequest(request) || request.id === undefined) return;
    tree.current?.querySelector<HTMLElement>(nodeRowSelectorOf(request.id))?.focus();
  }, [request, takeRequest]);
  const drawn = useMemo(() => statements.map((node) => node.id).join(" "), [statements]);
  const landingHold = useAddressLanding({
    acts: addressActs,
    drawn,
    id: readsSettled ? reveal : undefined,
    tree,
  });

  const keyInTree = useRef<globalThis.KeyboardEvent | undefined>(undefined);
  const holdFocusedItem = (item: HTMLElement) => {
    if (editingRow !== undefined && item.dataset.rowKey === editingRow) return;
    return holdWhereItStands(item, landingHold);
  };
  const pressedWords = useRef<HTMLElement | null>(null);
  const [wordsPressRow, setWordsPressRow] = useState<string | undefined>(undefined);
  const wordsPressActs = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => wordsPressActs.current?.abort(), []);

  useTreeKeymap({
    container: tree,
    editing: editing !== undefined,
    holdsEscape,
    onCycle: NOTHING,
    onEdit: edit,
    onEditEnd: stopEditing,
    onFold: NOTHING,
    onOpenDeeper: NOTHING,
    onPin: NOTHING,
    onReport: (line) => reportHere(line === KEY_REPORTS.no_decision && !decidedHeld ? "" : line),
    onReveal: (id) => {
      const node = nodesInOrder(root).find((one) => one.id === id);
      const decided = node?.type === "decision";
      if (decided && toOwnCell()) return;
      if (goTo(id)) return;
      if (decided && !decidedHeld) return;
      const path = node === undefined ? undefined : conversationPath(node);
      if (path !== undefined) navigate(path);
    },
    onZoom: NOTHING,
    oneNodeAtATime: false,
    readsHeld: asksHeld,
    rows,
    root,
    writer,
    zoom: undefined,
  });

  const { acted, following } = useAddressActed(addressActs);
  const addressed = readsSettled ? statements.find((node) => node.id === reveal) : undefined;
  const addressKey = addressed === undefined ? undefined : `${following}:${addressed.id}`;
  const [addressStop, setAddressStop] = useState<{
    readonly gives: boolean;
    readonly key: string;
  }>();
  if (addressKey !== undefined && addressStop?.key !== addressKey) {
    setAddressStop({ gives: !acted, key: addressKey });
  }
  const addressTakes = addressStop?.key === addressKey && addressStop?.gives === true;
  const tabStop =
    stop !== undefined && statements.some((node) => node.id === stop)
      ? stop
      : ((addressTakes ? addressed : undefined) ?? statements[0])?.id;
  const rowProps = (node: TreeNode): SpecRowProps => {
    const rowKey = rowKeys.get(node.id);
    const place = documentOfNode(node.id, artifacts);
    return {
      editable: nodeEditable(place, issue.closed_at !== null, admissions),
      editing: editing !== undefined && editing.row === rowKey ? editing.artifactId : undefined,
      focused: focused === node.id,
      onFocus: (row) => focusStatement(row, node),
      ...(report?.row === node.id ? { report: report.line } : {}),
      rowKey,
      tabStop: tabStop === node.id,
    };
  };
  const drawnBody = (
    <div className="mt-3.5 mb-[120px] flex w-full min-w-0 flex-col" data-spec-body="">
      {}
      {unreadable.map(({ failed, line, message, refusals, speaks }) => (
        <FailedReadLine
          error={errorOf(failed)}
          failure={refusals}
          key={line}
          message={message}
          onRetry={() => {
            for (const read of failed) void read.refetch();
          }}
          retrying={failed.some(readOut)}
          speaks={speaks}
        />
      ))}
      {namesLine.map((line) => (
        <FailedReadLine
          error={line.error}
          failure={line.failure}
          key={line.key}
          message={line.message}
          onRetry={line.retry}
          retrying={line.retrying}
          speaks={line.speaks}
        />
      ))}
      <Legend />
      <div
        className={`sticky top-[var(--issue-identity-height,0px)] z-[6] grid grid-cols-[280px_minmax(0,1fr)] gap-x-5 border-b pt-2 pb-1.5 max-[901px]:hidden ${pageLineBorder} ${pagePaperBg}`}
        data-spec-head=""
      >
        <span className={CAP} {...pageChrome}>
          {SPEC_WORDS.decided_by}
        </span>
        <span className={`pl-[26px] ${CAP}`} {...pageChrome}>
          {sentenceCase(NODE_TYPE_NAMES.requirement)}
        </span>
      </div>
      {}
      <div className="mt-[18px] ml-[300px] min-w-0 max-[901px]:ml-0">
        <IssueThreeThings
          counts={counts}
          issueKey={issue.key}
          lineNames={lineNames}
          look="spec"
          summary={summary}
        />
      </div>
      {}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        data-spec-tree=""
        onBlur={releaseFocus}
        onClick={(event) => {
          const item = focusedTreeItem(event.currentTarget);
          const words = pressedWords.current;
          pressedWords.current = null;
          if (item === null || !(event.target instanceof Node) || !item.contains(event.target)) {
            return;
          }
          const rowKey = item.dataset.rowKey;
          if (
            event.detail > 0 &&
            words !== null &&
            words === statementWordsAt(event.target) &&
            window.getSelection()?.isCollapsed !== false &&
            rowKey !== undefined &&
            rowKey !== editingRow &&
            document.activeElement === item
          ) {
            const node = rows.find((row) => row.node.id === item.dataset.nodeId)?.node;
            if (node === undefined) return;
            window.setTimeout(() => {
              if (document.activeElement !== item || !item.contains(words)) return;
              reportHere("");
              edit(rowKey, node);
            }, 0);
            return;
          }
          pressReadPlacement.current = holdFocusedItem(item);
        }}
        onFocus={(event) => {
          if (event.target !== event.currentTarget) return;
          event.currentTarget.querySelector<HTMLElement>(TAB_STOP_ROW)?.focus();
        }}
        onKeyDown={(event) => {
          keyInTree.current = event.key === "Tab" ? undefined : event.nativeEvent;
          if (
            event.target instanceof HTMLElement &&
            (event.target.isContentEditable || event.target.matches("input, select, textarea"))
          ) {
            return;
          }
          const key = bareKey(event);
          if (key === "w") {
            if (toOwnCell()) event.preventDefault();
            return;
          }
          const step = key === undefined ? undefined : CELL_STEPS[key];
          const cell =
            event.target instanceof Element
              ? event.target.closest<HTMLElement>("[data-spec-cell]")
              : null;
          if (step === undefined || cell === null) return;
          if (
            (key === "ArrowDown" || key === "ArrowUp") &&
            event.target instanceof Element &&
            event.target.closest(`[${KEPT_SCROLLER}]`) !== null
          ) {
            return;
          }
          event.preventDefault();
          leaveCell(cell, step);
        }}
        onKeyUp={(event) => {
          const down = keyInTree.current;
          if (down?.key !== event.key) return;
          keyInTree.current = undefined;
          if (!down.defaultPrevented) return;
          const item = focusedTreeItem(event.currentTarget);
          if (item !== null) holdFocusedItem(item);
        }}
        onMouseDown={(event) => {
          pressReadPlacement.current = undefined;
          press.onMouseDown();
          const words =
            event.button === 0 && !event.defaultPrevented ? statementWordsAt(event.target) : null;
          pressedWords.current = words;
          const row = words?.closest<HTMLElement>("[data-spec-statement]")?.dataset.nodeId;
          wordsPressActs.current?.abort();
          wordsPressActs.current =
            row === undefined ? undefined : abortOnReaderAct(() => setWordsPressRow(undefined));
          setWordsPressRow(row);
          if (
            event.target instanceof Element &&
            event.target.closest('[role="treeitem"]') === null
          ) {
            event.preventDefault();
          }
        }}
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {groups.map((group) => (
          <Group
            drawStatement={(statement, decision) => (
              <Statement
                {...rowProps(statement.node)}
                context={context.has(statement.node.id)}
                decision={decision}
                key={statement.node.id}
                marked={marked}
                statement={statement}
                wordsPress={wordsPressRow === statement.node.id}
              />
            )}
            group={group}
            key={group.parent?.id ?? group.runs[0]?.statements[0]?.node.id ?? ""}
            known={decidedHeld}
            onCellFocus={focusCell}
            openCell={openCell}
          />
        ))}
        {others.map((node) => (
          <OtherRow {...rowProps(node)} key={node.id} node={node} />
        ))}
      </div>
      {statementsHeld && statements.length === 0 ? (
        <p className={`py-1 text-sm ${pageMutedText}`} data-spec-empty="" {...pageChrome}>
          {emptyLine}
        </p>
      ) : null}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

function lineRead<Read extends Parameters<typeof standsFailed>[0]>(
  options: { readonly queryKey: QueryKey },
  read: Read
): LineRead & { readonly read: Read } {
  return {
    errorUpdateCount: read.errorUpdateCount,
    failing: standsFailed(read),
    hash: hashKey(options.queryKey),
    read,
  };
}

const INLINE_LINK = "dispatch-inline-link underline decoration-page-hair underline-offset-[3px]";

const CELL_STEPS: Readonly<Partial<Record<string, 1 | -1>>> = {
  ArrowDown: 1,
  ArrowUp: -1,
  j: 1,
  k: -1,
};

function useOnScreenUnderHeads(
  item: RefObject<HTMLElement | null>,
  focused: boolean,
  placesItself = true
): () => void {
  const placeByRule = useRowOnScreen(item, focused, undefined, placesItself);
  const seen = useHeldInRoom(item, focused);
  const pressed = useRef(false);
  const placing = useRef(placesItself);
  placing.current = placesItself;
  useLayoutEffect(() => {
    const element = item.current;
    if (!focused || element === null) return;
    const place = () => {
      if (placing.current && !pressed.current) clearOfHeads(partToPlace(element, seen.current));
    };
    place();
    if (typeof ResizeObserver === "undefined") return;
    const grown = new ResizeObserver(place);
    grown.observe(element);
    return () => grown.disconnect();
  }, [focused, item, seen]);
  return () => {
    placeByRule();
    pressed.current = true;
    const ended = new AbortController();
    const release = () => {
      pressed.current = false;
      ended.abort();
    };
    window.addEventListener("pointerup", release, { capture: true, signal: ended.signal });
    window.addEventListener("pointercancel", release, { capture: true, signal: ended.signal });
  };
}

function clearOfHeads(element: HTMLElement): void {
  const heads = element
    .closest("[data-spec-body]")
    ?.querySelector("[data-spec-head]")
    ?.getBoundingClientRect();
  if (heads === undefined || heads.height === 0) return;
  const top = element.getBoundingClientRect().top;
  if (top < heads.bottom) moveTheScroll(element, top - heads.bottom - CLEARANCE);
}

function bareKey(event: KeyboardEvent): string | undefined {
  if (
    event.defaultPrevented ||
    inputMethodKey(event) ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey ||
    appKeymap.pending() !== ""
  ) {
    return undefined;
  }
  return event.key.length === 1 ? event.key.toLowerCase() : event.key;
}

const MARK_TONES: Readonly<Record<SpecMark, string>> = {
  met: pageStateText.passed,
  no_check: pageStateText.failed,
  not_met: pageStateText.failed,
  unknown: pageStateText.quiet,
};

const MARK_ORDER: readonly SpecMark[] = ["met", "not_met", "unknown", "no_check"];

const SAID_WORDS: Readonly<Record<SpecSaid, string>> = {
  agent: SPEC_WORDS.said_agent,
  person: SPEC_WORDS.said_person,
  you: SPEC_WORDS.said_you,
};

function markToken(mark: SpecMark): string {
  return mark === "no_check" ? GLYPH_TOKENS.no_check : GLYPH_TOKENS.statements[mark];
}

function markWord(mark: SpecMark): string {
  return mark === "no_check" ? SPEC_WORDS.no_check : VERIFICATION_WORDS.states[mark];
}

function Legend(): ReactNode {
  return (
    <p
      className={`mb-1 ml-[300px] flex flex-wrap gap-[14px] text-xs leading-5 max-[901px]:ml-0 ${pageQuietText}`}
      data-spec-legend=""
    >
      {MARK_ORDER.map((mark) => (
        <span
          className="inline-flex items-center gap-[5px]"
          data-spec-legend-mark={mark}
          key={mark}
        >
          <NodeGlyph className={`size-3 shrink-0 ${MARK_TONES[mark]}`} token={markToken(mark)} />
          <span {...pageChrome}>{markWord(mark)}</span>
        </span>
      ))}
    </p>
  );
}

function Author({ actor }: { actor: Actor | undefined }): ReactNode {
  const agentText = useAgentText(actor);
  const kind = authorKind(actor);
  if (kind === "unknown") return null;
  const name = agentText.author(actor);
  return (
    <span className="inline-flex items-center gap-1" data-spec-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
      <span {...authorText}>{kind === "agent" ? agentRoleWord(name) : name}</span>
    </span>
  );
}

function UnknownAuthor(): ReactNode {
  return (
    <span className="inline-flex items-center gap-1" data-spec-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors.unknown} />
      <span {...pageChrome}>{CONTROL_LABELS.unknown_author}</span>
    </span>
  );
}

function Day({ at }: { at: string }): ReactNode {
  return (
    <span className="whitespace-nowrap" {...authorText}>
      {shortDay(at)}
    </span>
  );
}

function Quote({ decision }: { decision: SpecDecision }): ReactNode {
  if (decision.quote === "") return <span {...pageChrome}>{NODE_TYPE_NAMES[decision.type]}</span>;
  const words = decision.quote;
  return (
    <>
      <span {...pageChrome}>“</span>
      <span {...authorText}>
        {}
        {words}
      </span>
      <span {...pageChrome}>”</span>
    </>
  );
}

function routeOf(decision: SpecDecision | undefined): PagedReferenceRoute | undefined {
  const route =
    decision?.reference === undefined ? undefined : parseNodeReference(decision.reference);
  return route === undefined ? undefined : pagedRoute(route);
}

interface LinePart {
  readonly drawn?: boolean;
  readonly key: string;
  readonly part: ReactNode;
}

function dotted(parts: readonly LinePart[]): ReactNode {
  const drawn = parts.map(({ drawn: shown, part }) => shown ?? part !== null);
  return parts.map(({ key, part }, place) => (
    <Fragment key={key}>
      {drawn[place] === true && drawn.slice(0, place).includes(true) ? (
        <span {...pageChrome}> · </span>
      ) : null}
      {part}
    </Fragment>
  ));
}

function Group({
  drawStatement,
  group,
  known,
  onCellFocus,
  openCell,
}: {
  drawStatement: (statement: SpecStatement, decision: SpecDecision | undefined) => ReactNode;
  group: SpecGroup;
  known: boolean;
  onCellFocus: (
    cell: HTMLElement,
    decision: SpecDecision | undefined,
    open: string | undefined
  ) => void;
  openCell: string | undefined;
}): ReactNode {
  return (
    <section
      className="mt-[18px] min-w-0"
      data-parent-id={group.parent?.id}
      data-spec-group=""
      role="presentation"
    >
      {group.parent === undefined ? null : <GroupHeading parent={group.parent} />}
      {group.runs.map((run) => (
        <div
          className="grid min-w-0 grid-cols-[280px_minmax(0,1fr)] gap-x-5 max-[901px]:grid-cols-[minmax(0,1fr)]"
          data-spec-run=""
          key={run.statements[0]?.node.id ?? ""}
          role="presentation"
        >
          <DecisionCell
            decision={run.decision}
            focused={openCell !== undefined && openCell === run.statements[0]?.node.id}
            known={known}
            onFocus={(cell, opens) =>
              onCellFocus(cell, run.decision, opens ? run.statements[0]?.node.id : undefined)
            }
            statements={run.statements}
          />
          <div className="flex min-w-0 flex-col" role="presentation">
            {run.statements.map((statement) => drawStatement(statement, run.decision))}
          </div>
        </div>
      ))}
    </section>
  );
}

function GroupHeading({ parent }: { parent: SpecParent }): ReactNode {
  return (
    <div
      className="mb-1 ml-[300px] flex min-w-0 flex-col pl-[26px] max-[901px]:ml-0 max-[901px]:pl-0"
      data-spec-group-heading=""
      role="presentation"
    >
      <p className={`min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}>
        {dotted([
          { key: "kind", part: <span {...pageChrome}>{NODE_TYPE_NAMES[parent.type]}</span> },
          { drawn: parent.by !== undefined, key: "author", part: <Author actor={parent.by} /> },
          { key: "day", part: parent.at === undefined ? null : <Day at={parent.at} /> },
        ])}
      </p>
      <p
        className={`min-w-0 text-[15px] leading-6 font-semibold break-words ${pageInkText}`}
        {...(parent.line === "" ? pageChrome : authorText)}
      >
        {parent.line === "" ? NODE_TYPE_NAMES[parent.type] : parent.line}
      </p>
    </div>
  );
}

function DecisionCell({
  decision,
  focused,
  known,
  onFocus,
  statements,
}: {
  decision: SpecDecision | undefined;
  focused: boolean;
  known: boolean;
  onFocus: (cell: HTMLElement, opens: boolean) => void;
  statements: readonly SpecStatement[];
}): ReactNode {
  const words = useRef<HTMLDivElement | null>(null);
  const press = useOnScreenUnderHeads(words, focused);
  const [holdsFocus, setHoldsFocus] = useState(false);
  const rule = decision === undefined ? pageHairBorder : "border-page-decision";
  const cap = decision === undefined ? pageHairBg : pageKindBullet.decision;
  return (
    <div
      aria-level={1}
      className={`relative self-stretch rounded-l-[4px] border-r-2 pt-1 pr-3.5 pb-2 pl-0.5 text-xs leading-[18px] max-[901px]:my-1.5 max-[901px]:rounded-none max-[901px]:border-r-0 max-[901px]:border-l-2 max-[901px]:py-0.5 max-[901px]:pr-0 max-[901px]:pl-2.5 ${
        decision?.said === "agent" ? "border-dashed" : ""
      } ${rule} ${pageMutedText}`}
      data-decision-id={decision?.id}
      data-node-id={decision?.node ?? decision?.id}
      data-said={decision?.said}
      data-spec-cell=""
      data-spec-statements={statements.map((statement) => statement.node.id).join(" ")}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (!(to instanceof Node && event.currentTarget.contains(to))) setHoldsFocus(false);
      }}
      onFocus={(event) => {
        setHoldsFocus(true);
        onFocus(event.currentTarget, focused || event.target === event.currentTarget);
      }}
      onPointerDown={press}
      role="treeitem"
      tabIndex={-1}
    >
      <span
        aria-hidden="true"
        className={`absolute top-0 -right-0.5 h-0.5 w-2 max-[901px]:hidden ${cap}`}
      />
      <span
        aria-hidden="true"
        className={`absolute -right-0.5 bottom-0 h-0.5 w-2 max-[901px]:hidden ${cap}`}
      />
      <div
        className="sticky top-[calc(var(--issue-identity-height,0px)+44px)] flex min-w-0 flex-col gap-[3px] max-[901px]:static"
        data-spec-cell-words=""
        ref={words}
      >
        {decision === undefined ? (
          known ? (
            <p data-spec-nothing="" {...pageChrome}>
              {statements.length === 1
                ? EMPTY_STATE_LINES.spec_no_decision_one
                : EMPTY_STATE_LINES.spec_no_decision_many}
            </p>
          ) : null
        ) : (
          <>
            <p className={`font-semibold ${pageDecisionText}`} data-spec-said="" {...pageChrome}>
              {SAID_WORDS[decision.said]}
            </p>
            {decision.words === undefined ? (
              <p
                className={`min-w-0 text-sm leading-[21px] [overflow-wrap:anywhere] ${pageInkText}`}
                data-spec-quote=""
              >
                <Quote decision={decision} />
              </p>
            ) : (
              <div className="flex min-w-0 flex-col [overflow-wrap:anywhere]" data-spec-quote="">
                <div className={`text-sm leading-[21px] ${pageInkText}`} data-node-words="">
                  <RowText
                    focused={holdsFocus}
                    markdown={decision.words.markdown}
                    source={decision.words.source}
                    tree={decision.words.tree}
                  />
                </div>
              </div>
            )}
            {focused && decision.whole !== undefined ? (
              <p
                className={`min-w-0 text-sm leading-[21px] whitespace-pre-wrap [overflow-wrap:anywhere] ${pageInkText}`}
                data-spec-whole-answer=""
                {...authorText}
              >
                {decision.whole}
              </p>
            ) : null}
            <p className={`min-w-0 [overflow-wrap:anywhere] ${pageQuietText}`} data-spec-source="">
              {dotted([
                {
                  key: "question",
                  part:
                    decision.question === undefined ? null : (
                      <span data-spec-question="" {...authorText}>
                        {}
                        {decision.question}
                      </span>
                    ),
                },
                {
                  drawn: decision.by !== undefined || focused,
                  key: "author",
                  part:
                    decision.by === undefined && focused ? (
                      <UnknownAuthor />
                    ) : (
                      <Author actor={decision.by} />
                    ),
                },
                { key: "day", part: decision.at === undefined ? null : <Day at={decision.at} /> },
                {
                  key: "chose",
                  part:
                    decision.chose.length === 0 ? null : (
                      <>
                        <span {...pageChrome}>{SPEC_WORDS.chose} </span>
                        <span {...authorText}>{decision.chose.join(", ")}</span>
                      </>
                    ),
                },
                {
                  key: "state",
                  part:
                    decision.state === undefined ? null : (
                      <span data-node-state={decision.state} {...pageChrome}>
                        {nodeStateWord(decision.state)}
                      </span>
                    ),
                },
                {
                  key: "unsure",
                  part: decision.unsure ? (
                    <span data-node-unsure="" {...pageChrome}>
                      {CONTROL_LABELS.unsure}
                    </span>
                  ) : null,
                },
              ])}
            </p>
            <WholeOf decision={decision} />
          </>
        )}
      </div>
    </div>
  );
}

function WholeOf({ decision }: { decision: SpecDecision }): ReactNode {
  const route = routeOf(decision);
  if (route === undefined) return null;
  return (
    <Link
      className={`${INLINE_LINK} self-start text-left font-semibold ${pageInkText}`}
      data-spec-whole=""
      tabIndex={-1}
      to={buildReferencePath(route)}
      {...pageChrome}
    >
      {decision.type === "ask" ? SPEC_WORDS.whole_answer : SPEC_WORDS.whole_decision}{" "}
      <span aria-hidden="true">›</span>
    </Link>
  );
}

interface SpecRowProps {
  editable: boolean;
  editing: string | undefined;
  focused: boolean;
  onFocus: (row: HTMLElement) => void;
  report?: string;
  rowKey: string | undefined;
  tabStop: boolean;
}

function Statement({
  context,
  decision,
  editable,
  editing,
  focused,
  marked,
  onFocus,
  report,
  rowKey,
  statement,
  tabStop,
  wordsPress,
}: SpecRowProps & {
  context: boolean;
  decision: SpecDecision | undefined;
  marked: boolean;
  wordsPress: boolean;
  statement: SpecStatement;
}): ReactNode {
  const node = statement.node;
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  const press = useOnScreenUnderHeads(row, focused, editing === undefined && !wordsPress);
  useOutOfTabOrder(words, editing === undefined);
  const checks = node.counts?.checks ?? 0;
  const toChecks = checks > 0 ? verificationPath(node) : undefined;
  const edged = { ...node, gaps: node.gaps.filter((gap) => gap !== "no_check") };
  const edges = edged.alsoUnder.length > 0 || edged.chips.length > 0 || edged.gaps.length > 0;
  const trail = edges ? (
    <span
      className={`ml-1.5 inline-flex max-w-full flex-wrap items-baseline gap-x-2 align-baseline text-xs leading-6 ${pageQuietText}`}
      data-node-trail=""
    >
      <NodeEdges node={edged} />
    </span>
  ) : null;
  return (
    <div
      aria-level={1}
      className={`grid min-w-0 ${
        toChecks === undefined ? STATEMENT_COLUMNS.plain : STATEMENT_COLUMNS.counted
      } items-start gap-x-2 rounded-md py-[3px] pr-1.5 outline-none max-[761px]:gap-x-1.5 ${
        focused ? pageFocusedRow : ""
      }`}
      data-editable={editable ? "" : undefined}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-row-key={rowKey}
      data-spec-mark={marked ? statement.mark : undefined}
      data-spec-statement=""
      onFocus={(event) => onFocus(event.currentTarget)}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <span className="flex h-6 w-[18px] items-center justify-center max-[761px]:w-4">
        <i
          aria-hidden="true"
          className={`block size-[7px] rounded-full ${
            context ? pageKindBullet.context : pageKindBullet.statement
          }`}
        />
      </span>
      <div className="flex min-w-0 flex-col">
        <div
          className={`text-[15px] leading-6 ${context ? pageQuietText : pageWordsText}`}
          data-node-words=""
          ref={words}
        >
          {editing !== undefined ? (
            <div className="flex min-w-0 flex-col" ref={stage} {...authorText} />
          ) : (
            <>
              <RowText
                focused={focused}
                markdown={node.text}
                source={node.source}
                tree={node.tree}
              />
              {}
              {trail}
            </>
          )}
        </div>
        {editing !== undefined && trail !== null ? (
          <div className="flex min-w-0 flex-wrap items-baseline">{trail}</div>
        ) : null}
        <Because decision={decision} statement={statement} />
        <RowReport line={report} />
      </div>
      {toChecks === undefined ? null : <CheckCount count={checks} to={toChecks} />}
      {}
      {marked ? (
        <NodeGlyph
          className={`mx-auto mt-[5px] size-3.5 shrink-0 ${MARK_TONES[statement.mark]}`}
          token={markToken(statement.mark)}
        />
      ) : null}
    </div>
  );
}

const STATEMENT_COLUMNS = {
  counted:
    "grid-cols-[18px_minmax(0,1fr)_auto_26px] max-[761px]:grid-cols-[16px_minmax(0,1fr)_auto_22px]",
  plain: "grid-cols-[18px_minmax(0,1fr)_26px] max-[761px]:grid-cols-[16px_minmax(0,1fr)_22px]",
} as const;

function CheckCount({ count, to }: { count: number; to: string }): ReactNode {
  return (
    <Link
      className={`${INLINE_LINK} text-xs leading-6 whitespace-nowrap ${pageQuietText}`}
      data-spec-checks={count}
      tabIndex={-1}
      to={to}
    >
      <ChecksNumber count={count} />
    </Link>
  );
}

function verificationPath(node: Pick<TreeNode, "reference">): string | undefined {
  const route = node.reference === undefined ? undefined : parseNodeReference(node.reference);
  if (route === undefined || !("key" in route)) return undefined;
  const block = "block" in route ? route.block : undefined;
  return block === undefined
    ? undefined
    : `${presetPath(route.key, "verification")}${blockFragment(block.id)}`;
}

function OtherRow({
  editable,
  editing,
  focused,
  node,
  onFocus,
  report,
  rowKey,
  tabStop,
}: SpecRowProps & { node: TreeNode }): ReactNode {
  const row = useRef<HTMLDivElement | null>(null);
  const words = useRef<HTMLDivElement | null>(null);
  const stage = useDocumentStage(editing);
  const press = useOnScreenUnderHeads(row, focused, editing === undefined);
  useOutOfTabOrder(words, editing === undefined);
  return (
    <div
      aria-level={1}
      className={`mt-[18px] ml-[300px] min-w-0 rounded-md py-[3px] pr-1.5 pl-[26px] outline-none max-[901px]:ml-0 max-[901px]:pl-0 ${
        focused ? pageFocusedRow : ""
      }`}
      data-editable={editable ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-row-key={rowKey}
      data-spec-other=""
      onFocus={(event) => onFocus(event.currentTarget)}
      onPointerDown={press}
      ref={row}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <p className={`text-xs leading-5 ${pageQuietText}`} {...pageChrome}>
        {NODE_TYPE_NAMES[node.type]}
      </p>
      {editing !== undefined ? (
        <div className="flex min-w-0 flex-col" ref={stage} {...authorText} />
      ) : (
        <div className={`text-[15px] leading-6 ${pageWordsText}`} data-node-words="" ref={words}>
          <RowText focused={focused} markdown={node.text} source={node.source} tree={node.tree} />
        </div>
      )}
      <RowReport line={report} />
    </div>
  );
}

function RowReport({ line }: { line: string | undefined }): ReactNode {
  if (line === undefined) return null;
  return (
    <p
      className={`text-xs leading-5 ${pageMutedText}`}
      data-row-report=""
      role="status"
      {...pageChrome}
    >
      {line}
    </p>
  );
}

function Because({
  decision,
  statement,
}: {
  decision: SpecDecision | undefined;
  statement: SpecStatement;
}): ReactNode {
  if (decision === undefined && statement.alsoShapedBy.length === 0) return null;
  const route = routeOf(decision);
  const quoted = decision === undefined ? null : <Quote decision={decision} />;
  const changed = statement.changedSince;
  const after = decision?.by !== undefined || decision?.at !== undefined || changed;
  return (
    <p
      className={`mb-0.5 min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}
      data-spec-because=""
    >
      {decision === undefined ? null : (
        <>
          <span {...pageChrome}>{SPEC_WORDS.because} </span>
          {decision.question === undefined ? null : (
            <>
              <span data-spec-question="" {...authorText}>
                {}
                {decision.question}
              </span>{" "}
            </>
          )}
          {route === undefined ? (
            quoted
          ) : (
            <Link
              className={INLINE_LINK}
              data-spec-because-link=""
              tabIndex={-1}
              to={buildReferencePath(route)}
            >
              {quoted}
            </Link>
          )}
          {after ? <span {...pageChrome}> — </span> : null}
          {dotted([
            {
              drawn: decision.by !== undefined,
              key: "author",
              part: <Author actor={decision.by} />,
            },
            { key: "day", part: decision.at === undefined ? null : <Day at={decision.at} /> },
            {
              key: "changed",
              part: changed ? (
                <span data-spec-changed-since="" {...pageChrome}>
                  {SPEC_WORDS.changed_since}
                </span>
              ) : null,
            },
          ])}
        </>
      )}
      {statement.alsoShapedBy.length === 0 ? null : (
        <>
          <span {...pageChrome}>
            {decision === undefined ? "" : " · "}
            {SPEC_WORDS.informed_by}{" "}
          </span>
          {statement.alsoShapedBy.map((informed, place) => (
            <Fragment key={informed.id}>
              {place === 0 ? null : <span {...pageChrome}>, </span>}
              <Informed decision={informed} />
            </Fragment>
          ))}
        </>
      )}
    </p>
  );
}

function Informed({ decision }: { decision: SpecDecision }): ReactNode {
  const route = routeOf(decision);
  const words = decision.chip;
  const named =
    words === "" ? (
      <span {...pageChrome}>{NODE_TYPE_NAMES[decision.type]}</span>
    ) : (
      <span {...authorText}>{words}</span>
    );
  return (
    <>
      {route === undefined ? (
        <span data-spec-informed="">{named}</span>
      ) : (
        <Link
          className={INLINE_LINK}
          data-spec-informed=""
          tabIndex={-1}
          to={buildReferencePath(route)}
        >
          {named}
        </Link>
      )}
      {decision.at === undefined ? null : (
        <>
          <span {...pageChrome}> · </span>
          <Day at={decision.at} />
        </>
      )}
    </>
  );
}
