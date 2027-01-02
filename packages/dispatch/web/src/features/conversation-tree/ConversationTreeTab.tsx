import { Collapsible } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FocusEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { askThreadQuery, issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { KeptSelection } from "../../components/KeptSelection";
import { QueryError } from "../../components/QueryError";
import { takesText } from "../../hooks/keymap";
import { useNearCards } from "../../lib/near-cards";
import { whatScrollsAt } from "../../lib/readers-place";
import { mayChangeAnswer } from "../ask-body/answer-change";
import { askOptionForKey } from "../inbox/option-digits";
import { NoTooltips } from "../issue-page/NoTooltips";
import { REF_PICKER_TEXT_MAX, type RefPickerRow } from "../refs/ref-picker";
import { isTreeNodeRoute, parseDispatchReference } from "../refs/routes";
import { TreeRowWordsHeld } from "../refs/tree-row-words";
import { theReaderCameBack } from "../shell/PlaceAfterBack";
import { quoteBlocks } from "../threads/quote-reply";
import {
  answerRowId,
  askedBy,
  assembleTree,
  closedOf,
  firstLineIn,
  isAskedBack,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  landingOf,
  type TreeRow,
  treeMap,
  waitsOnOthers,
  wroteBy,
} from "./assemble";
import { type ConversationNode, conversationTreeKey, nodeAddress } from "./conversation-wire";
import { useKeepTreePlace } from "./keep-tree-place";
import { rowLineKey } from "./kept-lines";
import { ROW_ATTRIBUTE } from "./row-name";
import { useNodesWithSentAnswers } from "./sent-answers";
import { keptRows, sameLists, servedRowsOf, useSameItems, useSteadyHands } from "./steady-rows";
import { IN_ANSWER } from "./TreeAnswer";
import { TreeBlankLine } from "./TreeBlankLine";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";
import { TreeCrumbs } from "./TreeCrumbs";
import { DecidedProvider } from "./TreeDecided";
import { TreeDropLine } from "./TreeDropLine";
import { TreeFoot } from "./TreeFoot";
import { TreeLineItem } from "./TreeLine";
import { TreeMap } from "./TreeMap";
import { TreeRefreshLine } from "./TreeRefreshLine";
import { READING_PAPER, type RowAct, type RowHands, rowDomId, TreeRowItem } from "./TreeRow";
import { withAnswered } from "./tree-answered";
import { useRowCopy } from "./tree-copy";
import { withoutRows } from "./tree-cut";
import { useReaderFirst, useTreeAfterAsks } from "./tree-first-paint";
import { foldItems, opensFirst, pathTo, shownAt, useTreeFolds } from "./tree-folds";
import { kindsReachable } from "./tree-line-kinds";
import { LinesNowProvider } from "./tree-line-now";
import {
  drawnItems,
  editedRow,
  type FrozenEdit,
  holdsNoWords,
  isAtRest,
  isLineKey,
  kindsUnder,
  type Line,
  type LineKind,
  type LineWords,
  nodeRowOf,
  placeAmong,
  rowLine,
  rowOfLineKey,
  type StoredNode,
  siblingPlaces,
  storedAddress,
  storedRowId,
  unsaved,
  wordsOf,
} from "./tree-lines";
import { moveItems } from "./tree-move-items";
import { type MovePlaces, type MoveWay, movePlaces as placesOfMove } from "./tree-move-places";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { type Opening, openingBefore } from "./tree-node-acts";
import { OptionEditsContext } from "./tree-option-context";
import { placedNodes, useTreePlacing } from "./tree-placing";
import { useTreePoint } from "./tree-point";
import { rowReference } from "./tree-reference";
import { askAgain, commentAgain } from "./tree-remake";
import { roomToScroll } from "./tree-room";
import { blockMoves, reachStep, rowsTaken, topRows } from "./tree-several";
import { keepStanding } from "./tree-standing";
import { treeThreadMarks } from "./tree-thread-read";
import { TREE_WORDS } from "./tree-words";
import { crumbTrail, crumbWords, zoomedItems } from "./tree-zoom";
import { useBulletDrag } from "./useBulletDrag";
import { useClosedIssueLines } from "./useClosedIssueLines";
import { treeReadError } from "./useConversationTree";
import { useFieldThroughMove } from "./useFieldThroughMove";
import { useLineHands } from "./useLineHands";
import { useNodeActs } from "./useNodeActs";
import { useOptionEdits } from "./useOptionEdits";
import { useTreeKeys } from "./useTreeKeys";
import { usePasteSteps, useTreeLinePaste } from "./useTreeLinePaste";
import { useTreeLines } from "./useTreeLines";
import { useWordsCut } from "./useWordsCut";
import { rowWordsOf } from "./views/tree-views";

const TAP_TWICE = "(max-width: 79.99rem)";
const TOUCH_FIRST = "(pointer: coarse)";

function scrollerOf(element: HTMLElement): HTMLElement | null {
  const box = whatScrollsAt(element);
  if (box !== null) return box;
  const page = document.scrollingElement;
  return page instanceof HTMLElement && page.scrollHeight > page.clientHeight ? page : null;
}

function rowInWindow(list: HTMLElement, chosen: string | null): string | undefined {
  const rows = [...list.querySelectorAll(`[${ROW_ATTRIBUTE}]`)];
  const startsInWindow = (row: Element) => {
    const { top } = row.getBoundingClientRect();
    return top >= 0 && top < window.innerHeight;
  };
  const reachesIntoWindow = (row: Element) => {
    const { bottom, top } = row.getBoundingClientRect();
    return bottom > 0 && top < window.innerHeight;
  };
  const held = rows.find((row) => row.getAttribute(ROW_ATTRIBUTE) === chosen);
  const row =
    held !== undefined && startsInWindow(held)
      ? held
      : (rows.find(startsInWindow) ?? rows.find(reachesIntoWindow));
  return row?.getAttribute(ROW_ATTRIBUTE) ?? undefined;
}

interface TreeTabProps {
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible?: boolean;
  readonly target?: string | null;
}

export default function ConversationTreeTab(props: TreeTabProps): ReactNode {
  const reader = useQuery(whoAmIQuery()).data?.login;
  return reader === undefined ? null : <ReadersTree key={reader} {...props} reader={reader} />;
}

function ReadersTree({
  issueKey,
  isClosed,
  visible = true,
  target = null,
  reader,
}: TreeTabProps & { readonly reader: string }): ReactNode {
  const read = useTreeAfterAsks(issueKey, visible);
  const first = useReaderFirst(read.first !== undefined, scrollerOf);
  const titles = useTreeTitles(issueKey, read.nodes);
  const maySettle = !isClosed && read.first?.may_settle === true;
  const mayWrite = !isClosed && read.first?.may_write === true;
  const client = useQueryClient();
  const readAgain = useCallback(() => {
    void client.invalidateQueries({ queryKey: conversationTreeKey(issueKey) });
  }, [client, issueKey]);
  const asks = useQuery(issueAsksQuery(issueKey)).data;
  const treeNow = useRef(assembleTree([]));
  const created = useRef<(key: string, stored: StoredNode) => void>(() => undefined);
  const onCreated = useCallback(
    (key: string, stored: StoredNode) => created.current(key, stored),
    []
  );
  const edited = useRef<(line: Line, edit: FrozenEdit, answer: unknown) => void>(() => undefined);
  const onEdited = useCallback(
    (line: Line, edit: FrozenEdit, answer: unknown) => edited.current(line, edit, answer),
    []
  );
  const sentWith = useRef<(key: string) => readonly string[] | undefined>(() => undefined);
  const keptLines = useTreeLines({
    issueKey,
    login: reader,
    onCreated,
    onEdited,
    optionsOf: (key) => sentWith.current(key),
    readAgain,
    readAt: read.readAt,
    treeNow,
  });
  const lines = useClosedIssueLines(issueKey, keptLines, isClosed, read);
  const { lineOf: lineNow } = lines.store;
  const { drop, holdDatePicker, leave: leaveLine, reopen: reopenLine, write: writeLine } = lines;
  const cut = useWordsCut({ issueKey, lines, readAgain, readAt: read.readAt, reader, treeNow });
  const options = useOptionEdits({ cut, issueKey, lines, reader, readAgain, treeNow });
  sentWith.current = options.edits.sentWith;
  const forget = useCallback((key: string) => drop([key]), [drop]);
  const [cameBack, setCameBack] = useState<string | null>(null);
  const wroteBack = useRef<(row: string, text: string) => boolean>(() => false);
  const writeBack = useCallback((row: string, text: string) => wroteBack.current(row, text), []);
  const unsavedNow = useRef<(row: string) => LineWords | undefined>(() => undefined);
  const unsavedWords = useCallback((row: string) => unsavedNow.current(row), []);
  const takenAway = useRef(new Set<string>());
  const onTakeAway = useCallback((rows: readonly string[]) => {
    for (const row of rows) takenAway.current.add(row);
  }, []);
  const onTakeAwayRefused = useCallback((rows: readonly string[]) => {
    for (const row of rows) takenAway.current.delete(row);
  }, []);
  const through = useFieldThroughMove();
  const { onPlace, placing } = useTreePlacing(through.hold);
  const acts = useNodeActs({
    forget,
    issueKey,
    login: reader,
    onPlace,
    onTakeAway,
    onTakeAwayRefused,
    onUndone: setCameBack,
    treeNow,
    unsavedWords,
    writeBack,
  });
  const pastes = usePasteSteps({ acts, lines });
  created.current = pastes.madeOr(
    (key, stored) =>
      options.edits.made(key, stored) ||
      cut.made(key, stored) ||
      acts.remember({
        addresses: [storedAddress(issueKey, stored)],
        created: { ...stored, line: key },
        kind: "create",
        rows: [storedRowId(stored)],
      })
  );
  const openings = useRef(new Map<string, readonly Opening[]>());
  const untyped = useRef(new Set<string>());
  const typesIn = useRef<(line: Line) => void>(() => undefined);
  edited.current = (line, edit, answer) => {
    const { stored } = line;
    if (stored === undefined || editedRow(line) === undefined) return;
    if (cut.quiet(line.key)) openings.current.set(line.key, []);
    const held = openings.current.get(line.key);
    const of = held === undefined ? [openingBefore(edit)] : held;
    if (held === undefined) openings.current.set(line.key, of);
    acts.edited(stored, edit, of, answer);
  };
  const standing = useRef<readonly ConversationNode[]>([]);
  const answered = useNodesWithSentAnswers(read.nodes, reader);
  const nodes = useMemo(() => {
    const needed = new Set(
      lines.lines.flatMap((line) =>
        [line.parent, line.after].flatMap((id) =>
          id === null || isLineKey(id) ? [] : [nodeRowOf(id)]
        )
      )
    );
    return keepStanding(answered, standing.current, needed);
  }, [answered, lines.lines]);
  standing.current = nodes;
  const readTree = useMemo(() => assembleTree(placedNodes(nodes, placing)), [nodes, placing]);
  const answeredTree = useMemo(
    () => withAnswered(readTree, lines.answered),
    [lines.answered, readTree]
  );
  treeNow.current = answeredTree;
  const tree = useMemo(
    () => withoutRows(withoutRows(answeredTree, cut.gone), options.gone),
    [answeredTree, cut.gone, options.gone]
  );
  const decided = useMemo(() => ({ hrefOf: (id: string) => `#${rowDomId(id)}`, tree }), [tree]);
  const threadMarks = useMemo(() => treeThreadMarks(tree), [tree]);
  const drawnNow = useRef(tree);
  drawnNow.current = tree;
  const [selected, setSelected] = useState<string | null>(null);
  const onOthers = useMemo(
    () => new Set(asks?.filter((ask) => waitsOnOthers(ask, reader)).map((ask) => ask.id)),
    [asks, reader]
  );
  const {
    folded,
    foldUnder,
    show: showFolded,
    toggle: toggleFold,
    unfoldAll,
    unfoldUnder,
  } = useTreeFolds({
    issueKey,
    opens: () =>
      opensFirst(tree, {
        maySettle,
        onOthers,
        reader,
        target,
        writing: lines.lines.map((line) => line.parent),
      }),
    read,
    reader,
    tree,
  });
  const [answering, setAnswering] = useState<string | null>(null);
  const [zoom, setZoom] = useState<string | null>(null);
  const [menuRow, setMenuRow] = useState<string | null>(null);
  const { copy: copyRow, failed: copyFailed, said: copySaid } = useRowCopy(issueKey, asks);
  const liveNow = useRef(lines.live);
  liveNow.current = lines.live;
  const editingRow = lines.live === null ? undefined : rowOfLineKey(lines.live);
  const [list, setList] = useState<HTMLDivElement | null>(null);
  const near = useNearCards(list, { attribute: ROW_ATTRIBUTE, root: null });
  const [tab, setTab] = useState<HTMLDivElement | null>(null);
  useKeepTreePlace(tab);

  const drawn = useSameItems(
    useMemo(() => drawnItems(tree, lines.lines, folded), [folded, lines.lines, tree])
  );
  const items = useMemo(() => zoomedItems(drawn, zoom), [drawn, zoom]);
  const crumbs = useMemo(
    () => (items === drawn ? [] : crumbTrail(tree, zoom)),
    [drawn, items, tree, zoom]
  );
  const itemOf = useMemo(() => new Map(items.map((item) => [item.id, item])), [items]);
  const shown = useMemo(() => items.map((item) => item.id), [items]);
  const places = useMemo(() => siblingPlaces(items), [items]);
  const serves = useMemo(() => servedRowsOf(tree), [tree]);
  const [keptRow] = useState(keptRows);
  const [sameKinds] = useState(sameLists<LineKind>);
  const [reach, setReach] = useState<{ readonly first: string; readonly end: string } | null>(null);
  const reachEnd =
    reach !== null && reach.first === selected && lines.live === null ? reach.end : null;
  const taken = useMemo(() => rowsTaken(shown, selected, reachEnd), [reachEnd, selected, shown]);
  const takenSet = useMemo(() => new Set(taken), [taken]);
  useEffect(() => {
    if (lines.live !== null) setReach(null);
  }, [lines.live]);
  const lineOf = useMemo(() => new Map(lines.lines.map((line) => [line.key, line])), [lines.lines]);
  const rowEdits = useMemo(
    () =>
      new Map(
        lines.lines.flatMap((line) => {
          const row = editedRow(line);
          return row === undefined ? [] : [[row, line] as const];
        })
      ),
    [lines.lines]
  );
  const unsavedRows = useMemo(
    () =>
      new Set(
        [...rowEdits].flatMap(([row, line]) =>
          line.failed !== undefined && unsaved(line) ? [row] : []
        )
      ),
    [rowEdits]
  );
  unsavedNow.current = (row) => {
    const line = rowEdits.get(row);
    return line !== undefined && unsavedRows.has(row)
      ? wordsOf(lineNow(line.key) ?? line)
      : undefined;
  };
  const askedBack = useMemo(() => new Set(asks?.filter(isAskedBack).map((ask) => ask.id)), [asks]);
  const entries = useMemo(
    () => treeMap(tree, maySettle, reader, askedBack),
    [askedBack, maySettle, reader, tree]
  );
  const [onOthersAtOpening, setOnOthersAtOpening] = useState<ReadonlySet<string>>();
  const { here, marks } = useTreePoint(
    tree,
    itemOf,
    lines.live,
    reader,
    onOthers,
    onOthersAtOpening
  );

  const afterOwnScroll = useRef<() => void>(() => {});
  const focusRow = useCallback((id: string, scroll: boolean) => {
    const element = document.getElementById(rowDomId(id));
    if (element === null) return;
    element.focus({ preventScroll: true });
    if (!scroll) return;
    element.scrollIntoView({ block: "nearest" });
    afterOwnScroll.current();
  }, []);

  const focusRowSoon = useCallback(
    (id: string, scroll = false) => {
      const from = document.activeElement;
      requestAnimationFrame(() => {
        const now = document.activeElement;
        const taken = now !== null && now !== from && now !== document.body;
        const out =
          document.getElementById(rowDomId(id))?.closest('[role="tree"]')?.contains(now) === false;
        if (taken && (out || takesText(now) || now.closest('[role="menu"]') !== null)) return;
        focusRow(id, scroll);
      });
    },
    [focusRow]
  );

  const select = useCallback(
    (id: string, scroll = true) => {
      setSelected(id);
      setReach(null);
      focusRow(id, scroll);
    },
    [focusRow]
  );

  const zoomTo = useCallback(
    (id: string | null) => {
      setZoom(id);
      if (id !== null) showFolded([id]);
    },
    [showFolded]
  );

  const [showing, setShowing] = useState<{ id: string; into: boolean } | null>(null);
  const showRow = useCallback(
    (id: string, into = false) => {
      const { rows } = treeNow.current;
      if (!rows.has(id)) return;
      const path = pathTo(treeNow.current, id);
      showFolded(into ? [id, ...path] : path);
      setZoom((now) => {
        if (into) return id;
        for (let at: string | null | undefined = id; at != null; at = rows.get(at)?.parent) {
          if (at === now) return now;
        }
        return null;
      });
      setSelected(id);
      setShowing({ id, into });
    },
    [showFolded]
  );
  useLayoutEffect(() => {
    if (showing === null || !itemOf.has(showing.id)) return;
    const element = document.getElementById(rowDomId(showing.id));
    if (element === null) return;
    setShowing(null);
    if (!showing.into) {
      focusRow(showing.id, !first.scrolled(element));
      return;
    }
    element.focus({ preventScroll: true });
    (tab?.querySelector("[data-tree-crumbs]") ?? element).scrollIntoView({ block: "start" });
    afterOwnScroll.current();
  }, [first, focusRow, itemOf, showing, tab]);

  useLayoutEffect(() => {
    if (cameBack === null || !itemOf.has(cameBack)) return;
    setCameBack(null);
    select(cameBack);
  }, [cameBack, itemOf, select]);

  const focusAfterDrop = useRef<string | undefined>(undefined);
  useEffect(() => {
    const arrived = lines.lines.filter(
      (line) =>
        line.key !== lines.live &&
        line.stored !== undefined &&
        isAtRest(line) &&
        !lines.sending.has(line.key) &&
        tree.rows.has(storedRowId(line.stored))
    );
    if (arrived.length === 0) return;
    const chosen = arrived.find((line) => line.key === selected);
    const lost = document.activeElement === null || document.activeElement === document.body;
    const focused =
      arrived.find(
        (line) =>
          document.getElementById(rowDomId(line.key))?.contains(document.activeElement) === true
      ) ?? (lost ? chosen : undefined);
    lines.drop(arrived.map((line) => line.key));
    if (chosen?.stored !== undefined) setSelected(storedRowId(chosen.stored));
    if (focused?.stored !== undefined) focusAfterDrop.current = storedRowId(focused.stored);
  }, [lines, selected, tree.rows]);
  useLayoutEffect(() => {
    const id = focusAfterDrop.current;
    if (id === undefined) return;
    const element = document.getElementById(rowDomId(id));
    if (element === null) return;
    focusAfterDrop.current = undefined;
    element.focus({ preventScroll: true });
  });

  const lastFocus = useRef<{ id: string; stands?: string } | undefined>(undefined);
  const shownBefore = useRef<readonly string[]>([]);
  useLayoutEffect(() => {
    const before = shownBefore.current;
    shownBefore.current = shown;
    const lost = lastFocus.current;
    if (lost === undefined) return;
    const stored = lineOf.get(lost.id)?.stored;
    if (stored !== undefined) lost.stands = storedRowId(stored);
    if (document.getElementById(rowDomId(lost.id)) !== null) return;
    const active = document.activeElement;
    if (active !== null && active !== document.body) return;
    if (!isLineKey(lost.id) && !takenAway.current.delete(lost.id)) {
      lastFocus.current = undefined;
      return;
    }
    const at = before.indexOf(lost.id);
    let next = lost.stands !== undefined && itemOf.has(lost.stands) ? lost.stands : undefined;
    for (let index = at - 1; next === undefined && index >= 0; index -= 1) {
      const id = before[index];
      if (id !== undefined && itemOf.has(id)) next = id;
    }
    for (let index = at + 1; next === undefined && at >= 0 && index < before.length; index += 1) {
      const id = before[index];
      if (id !== undefined && itemOf.has(id)) next = id;
    }
    if (next === undefined) return;
    lastFocus.current = { id: next };
    setSelected(next);
    focusRow(next, false);
  });

  const readerMoved = useRef(false);
  const stopWatching = useRef(() => {});
  useLayoutEffect(() => {
    const watching = new AbortController();
    stopWatching.current = () => watching.abort();
    document.addEventListener(
      "focusin",
      (event) => {
        const to = event.target;
        if (to instanceof Element && to.closest(`[${ROW_ATTRIBUTE}]`) !== null) return;
        if (!first.chose()) return;
        readerMoved.current = true;
        watching.abort();
      },
      { capture: true, signal: watching.signal }
    );
    return () => watching.abort();
  }, [first]);

  const opened = useRef(false);
  const openedOn = useRef<string | null | undefined>(undefined);
  useEffect(() => {
    if (opened.current || read.loading || read.error !== null || read.first === undefined) return;
    opened.current = true;
    openedOn.current = target;
    setOnOthersAtOpening(onOthers);
    if (tree.rows.size === 0 && lines.lines.length === 0 && mayWrite) {
      stopWatching.current();
      if (!window.matchMedia(TOUCH_FIRST).matches) lines.open({ after: null, parent: null });
      return;
    }
    const at =
      lines.live !== null
        ? undefined
        : target !== null && tree.rows.has(target)
          ? target
          : landingOf(tree, reader, onOthers);
    const id = at === undefined ? undefined : shownAt(tree, folded, at);
    if (id === undefined) {
      stopWatching.current();
      return;
    }
    setSelected(id);
    first.focusSoon(rowDomId(id), (scroll) => {
      stopWatching.current();
      if (!readerMoved.current) focusRow(id, scroll && !theReaderCameBack());
    });
  }, [
    first,
    focusRow,
    folded,
    lines,
    mayWrite,
    onOthers,
    read.error,
    read.first,
    read.loading,
    reader,
    target,
    tree,
  ]);

  const shownTarget = useRef<string | null>(null);
  const wasVisible = useRef(visible);
  useEffect(() => {
    const cameBackToIt = visible && !wasVisible.current;
    wasVisible.current = visible;
    if (!cameBackToIt || !opened.current || list === null) return;
    if (target !== null && target !== shownTarget.current && tree.rows.has(target)) return;
    const active = document.activeElement;
    if (active !== null && takesText(active)) return;
    const onRow =
      active !== null && list.contains(active)
        ? active.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE)
        : undefined;
    const id = rowInWindow(list, onRow ?? selected);
    if (id === undefined || id === onRow) return;
    setSelected(id);
    focusRow(id, false);
  }, [focusRow, list, selected, target, tree.rows, visible]);

  useEffect(() => {
    if (target !== openedOn.current) openedOn.current = undefined;
    if (target === null) {
      shownTarget.current = null;
      return;
    }
    if (!visible || target === shownTarget.current || !tree.rows.has(target)) return;
    shownTarget.current = target;
    if (theReaderCameBack()) return;
    const picked = opened.current && target !== openedOn.current;
    if (!picked && (first.chose() || readerMoved.current)) return;
    if (picked) readerMoved.current = true;
    showRow(target);
  }, [first, showRow, target, tree.rows, visible]);

  const changesAnswer = useCallback(
    (row: TreeRow): boolean => {
      if (row.kind !== "answer" || !mayWrite || isRemoved(row.state)) return false;
      const ask = asks?.find((each) => each.id === row.node.id);
      return ask !== undefined && mayChangeAnswer(ask, reader);
    },
    [asks, mayWrite, reader]
  );

  useLayoutEffect(() => {
    if (answering === null) return;
    const row = tree.rows.get(answering);
    if (row !== undefined && (isOpenQuestion(row) || changesAnswer(row))) return;
    setAnswering(null);
    const lost = document.activeElement === null || document.activeElement === document.body;
    if (row === undefined || !lost) return;
    const id = tree.rows.has(answerRowId(row.id)) ? answerRowId(row.id) : row.id;
    setSelected(id);
    focusRow(id, false);
  }, [answering, changesAnswer, focusRow, tree.rows]);

  const anchor = useRef<
    { id: string; top: number; box: HTMLElement | null; scroll: number } | undefined
  >(undefined);
  const ownScroll = useRef<{ box: HTMLElement; top: number } | undefined>(undefined);
  const listSeen = useRef<number | undefined>(undefined);
  const placedSeen = useRef(placing);
  const room = useRef<HTMLDivElement>(null);
  const anchorState = useRef({ itemOf, lineOf, list, selected, visible });
  anchorState.current = { itemOf, lineOf, list, selected, visible };
  const keeper = useRef({
    hold: () => {
      const before = anchor.current;
      const { list: drawn, visible: shownNow } = anchorState.current;
      if (before === undefined || drawn === null || !shownNow) return;
      const element = document.getElementById(rowDomId(before.id));
      const top = element?.getBoundingClientRect().top;
      if (element === null || top === undefined || drawn.getClientRects().length === 0) return;
      const moved = top - before.top;
      if (Math.abs(moved) < 1) return;
      const box = roomToScroll(room.current, () => scrollerOf(element), moved);
      if (box === null) return;
      box.scrollTop += moved;
      ownScroll.current = { box, top: box.scrollTop };
    },
    record: () => {
      const {
        itemOf: items,
        lineOf: written,
        list: drawn,
        selected: chosen,
        visible: shownNow,
      } = anchorState.current;
      if (drawn === null || !shownNow || drawn.getClientRects().length === 0) {
        anchor.current = undefined;
        return;
      }
      const inView = (id: string | null | undefined): id is string => {
        if (id == null || !items.has(id)) return false;
        const box = document.getElementById(rowDomId(id))?.getBoundingClientRect();
        return box !== undefined && box.bottom > 0 && box.top < window.innerHeight;
      };
      const focus = document.activeElement;
      const focusedRow =
        focus !== null && drawn.contains(focus)
          ? focus.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE)
          : undefined;
      const holds = (id: string): boolean => (written.get(id)?.text ?? "x").trim() !== "";
      const id =
        inView(focusedRow) && holds(focusedRow)
          ? focusedRow
          : inView(chosen) && holds(chosen)
            ? chosen
            : [...drawn.children]
                .find((child) => child.getBoundingClientRect().bottom > 0)
                ?.getAttribute(ROW_ATTRIBUTE);
      const element = id == null ? null : document.getElementById(rowDomId(id));
      const top = element?.getBoundingClientRect().top;
      const box = element === null ? null : scrollerOf(element);
      anchor.current =
        id == null || top === undefined ? undefined : { box, id, scroll: box?.scrollTop ?? 0, top };
    },
    waits: (): boolean => {
      const before = anchor.current;
      const drawn = anchorState.current.list;
      const seen = listSeen.current;
      if (before === undefined || drawn === null || seen === undefined) return false;
      const element = document.getElementById(rowDomId(before.id));
      if (element === null) return false;
      const box = scrollerOf(element);
      return (
        box === before.box &&
        (box?.scrollTop ?? 0) === before.scroll &&
        Math.abs(drawn.getBoundingClientRect().height - seen) >= 0.5
      );
    },
  });
  afterOwnScroll.current = keeper.current.record;
  if (list !== null && !keeper.current.waits()) keeper.current.record();
  // biome-ignore lint/correctness/useExhaustiveDependencies: `list` and `shown` are the triggers: each commit that draws other rows puts the held row back at its place, which the keeper reads from refs
  useLayoutEffect(() => {
    if (placedSeen.current === placing) keeper.current.hold();
    placedSeen.current = placing;
    keeper.current.record();
  }, [list, placing, shown]);
  useEffect(() => {
    if (list === null) return;
    const { hold, record } = keeper.current;
    const watch = new ResizeObserver(() => {
      listSeen.current = list.getBoundingClientRect().height;
      hold();
      record();
    });
    const scrolled = (event: Event) => {
      const target = event.target === document ? document.scrollingElement : event.target;
      if (!(target instanceof Node) || !target.contains(list)) return;
      const own = ownScroll.current;
      ownScroll.current = undefined;
      if (own !== undefined && target === own.box && own.box.scrollTop === own.top) return;
      record();
    };
    watch.observe(list);
    window.addEventListener("scroll", scrolled, { capture: true, passive: true });
    return () => {
      watch.disconnect();
      listSeen.current = undefined;
      window.removeEventListener("scroll", scrolled, { capture: true });
    };
  }, [list]);

  const leaveRow = useCallback(
    (id: string) => {
      const key = rowLineKey(id);
      if (liveNow.current !== key || through.holds(id)) return;
      liveNow.current = null;
      leaveLine(key);
    },
    [leaveLine, through]
  );
  wroteBack.current = (id, text) => {
    const row = treeNow.current.rows.get(id);
    const line = row === undefined ? undefined : rowLine(row);
    if (line === undefined) return false;
    openings.current.set(line.key, []);
    writeLine(line, text);
    if (liveNow.current !== line.key) leaveLine(line.key);
    setCameBack(id);
    return true;
  };
  typesIn.current = (row) => {
    const { key } = row;
    if (!untyped.current.delete(key)) return;
    const line = lineNow(key) ?? row;
    const out = line.edit;
    const now = out === undefined && !unsaved(line) ? undefined : openings.current.get(key);
    const before = now === undefined && out !== undefined ? [openingBefore(out)] : now;
    openings.current.set(key, [...(before ?? []), { from: line.text }]);
  };
  const leaveOpen = useRef(() => {});
  leaveOpen.current = () => {
    if (editingRow !== undefined) leaveRow(editingRow);
  };
  useEffect(() => () => leaveOpen.current(), []);

  const mayEdit = useCallback(
    (row: TreeRow): boolean => {
      if (!mayWrite || isRemoved(row.state)) return false;
      if (row.kind === "answer") return changesAnswer(row);
      if (isProposalKind(row.kind)) return row.address !== undefined;
      if (!wroteBy(row, reader)) return false;
      if (row.node.kind === "comment") return true;
      return (
        row.node.kind === "ask" && row.node.answer === undefined && closedOf(row) === undefined
      );
    },
    [changesAnswer, mayWrite, reader]
  );

  const startEdit = useCallback(
    (row: TreeRow) => {
      if (!mayEdit(row)) return;
      if (row.kind === "answer") {
        setSelected(row.id);
        setAnswering(row.id);
        return;
      }
      if (rowLine(row) === undefined) return;
      const key = rowLineKey(row.id);
      const open = rowOfLineKey(liveNow.current ?? "");
      if (open !== undefined && open !== row.id) leaveRow(open);
      untyped.current.add(key);
      liveNow.current = key;
      setSelected(row.id);
      reopenLine(key);
    },
    [leaveRow, mayEdit, reopenLine]
  );

  const placeFor = useCallback(
    (parent: string | null): string | null => {
      if (parent === null || isLineKey(parent)) return parent;
      const node = nodeRowOf(parent);
      if (tree.rows.has(answerRowId(node))) return answerRowId(node);
      return tree.rows.has(node) ? node : parent;
    },
    [tree.rows]
  );

  const kindsAt = useCallback(
    (parent: string | null): readonly LineKind[] => {
      if (parent !== null && isLineKey(parent)) {
        const line = lineOf.get(parent);
        return line === undefined ? [] : kindsUnder(undefined, line);
      }
      return kindsUnder(parent === null ? undefined : tree.rows.get(parent));
    },
    [lineOf, tree.rows]
  );

  const movePlaces = useCallback(
    (row: TreeRow, way: MoveWay) =>
      placesOfMove({ issueKey, mayWrite, reader, tree, zoom }, row, way),
    [issueKey, mayWrite, reader, tree, zoom]
  );

  const standingPlace = useCallback(
    (id: string): { readonly under: string; readonly after?: string } | undefined => {
      const drawn = drawnNow.current;
      const row = drawn.rows.get(id);
      if (row === undefined) return undefined;
      const siblings =
        row.parent === null ? drawn.roots : (drawn.rows.get(row.parent)?.children ?? []);
      const at = siblings.indexOf(row.id);
      return placeAmong(issueKey, drawn, row.parent, at > 0 ? (siblings[at - 1] ?? null) : null);
    },
    [issueKey]
  );

  const mayDelete = useCallback(
    (row: TreeRow): boolean => {
      if (!mayWrite || isRemoved(row.state) || row.children.length > 0) return false;
      if (!wroteBy(row, reader)) return false;
      if (isProposalKind(row.kind)) return row.address !== undefined;
      if (row.node.kind === "comment") return true;
      return (
        row.node.kind === "ask" && row.node.answer === undefined && closedOf(row) === undefined
      );
    },
    [mayWrite, reader]
  );

  const deleteRow = useCallback(
    (id: string, group?: string) => {
      const row = treeNow.current.rows.get(id);
      if (row === undefined || !mayDelete(row)) return;
      if (group === undefined) select(id, false);
      const node = row.node;
      if (node.kind !== "comment" && node.kind !== "ask") {
        acts.drop(row, undefined, undefined, group);
        return;
      }
      const key = encodeURIComponent(issueKey);
      const own = encodeURIComponent(node.id);
      const place = standingPlace(id);
      const gone: WriteRequest =
        node.kind === "comment"
          ? deleteCommentRequest(node.id)
          : {
              body: { kind: "retracted", reason: TREE_WORDS.takenBack },
              method: "POST",
              path: `/api/v1/asks/${own}/resolve`,
            };
      const read: Promise<Record<string, unknown> | undefined> =
        place === undefined
          ? Promise.resolve(undefined)
          : node.kind === "comment"
            ? api
                .getComment(node.id)
                .then((held) => commentAgain(held.comment, node, standingPlace(id) ?? place))
            : client
                .fetchQuery({ ...askThreadQuery(node.id), staleTime: 0 })
                .then((held) => askAgain(held.ask, node, standingPlace(id) ?? place));
      void read
        .catch(() => undefined)
        .then((body) => {
          const again: WriteRequest | undefined =
            body === undefined
              ? undefined
              : {
                  body,
                  method: "POST",
                  path: `/api/v2/issues/${key}/${node.kind === "comment" ? "comments" : "asks"}`,
                };
          acts.drop(row, gone, again, group);
        });
    },
    [acts, client, issueKey, mayDelete, select, standingPlace]
  );

  const moveRow = useCallback(
    (id: string, way: MoveWay | MovePlaces) => {
      const row = treeNow.current.rows.get(id);
      if (row === undefined) return;
      const places = typeof way === "string" ? movePlaces(row, way) : way;
      if (typeof places === "string" && (way === "up" || way === "down")) return;
      if (!through.writing()) select(id, false);
      if (typeof places === "string") {
        acts.say(id, places);
        return;
      }
      acts.say(id, undefined);
      acts.move([row.id], [places]);
    },
    [acts, movePlaces, select, through]
  );
  const moveNow = useRef(moveRow);
  moveNow.current = moveRow;

  const takeIn = (by: 1 | -1) => {
    if (selected === null) return;
    const end = reachStep(shown, selected, reachEnd, by);
    setReach(end === null ? null : { end, first: selected });
  };

  const moveTaken = (way: MoveWay) => {
    if (selected === null) return;
    if (taken.length < 2) {
      moveRow(selected, way);
      return;
    }
    const now = treeNow.current;
    const tops = topRows(now, taken);
    const rows = tops.flatMap((id) => now.rows.get(id) ?? []);
    if (rows.length !== tops.length) return;
    const moves = blockMoves({ issueKey, mayWrite, reader, tree: now, zoom }, rows, way);
    if (moves === undefined) return;
    acts.say(selected, undefined);
    acts.move(tops, moves);
  };

  const deleteTaken = () => {
    if (selected === null) return;
    if (taken.length < 2) {
      deleteRow(selected);
      return;
    }
    const now = treeNow.current;
    const rows = taken.flatMap((id) => now.rows.get(id) ?? []);
    if (rows.length !== taken.length || !rows.every(mayDelete)) return;
    const group = acts.openGroup(rows.map((row) => row.id));
    const posted = (row: TreeRow) => row.node.kind === "comment" || row.node.kind === "ask";
    acts.dropNodes(
      rows.filter((row) => !posted(row)),
      group
    );
    for (const row of rows) if (posted(row)) deleteRow(row.id, group);
    setReach(null);
  };

  const rowWords = useMemo(() => rowWordsOf(tree, REF_PICKER_TEXT_MAX), [tree]);

  const pickRows = useMemo<readonly RefPickerRow[]>(
    () =>
      tree.order.flatMap((id): RefPickerRow[] => {
        const row = tree.rows.get(id);
        if (row === undefined || row.address === undefined || isRemoved(row.state)) return [];
        if (row.kind !== "requirement" && row.kind !== "check") return [];
        return [
          {
            detail: TREE_WORDS.kinds[row.kind],
            id: `ref-picker-node-${row.address}`,
            kind: row.kind,
            label: firstLineIn(tree, row, REF_PICKER_TEXT_MAX),
            reference: row.address,
          },
        ];
      }),
    [tree]
  );

  const openUnder = useCallback(
    (parent: string | null, words?: string) => {
      if (!mayWrite) return;
      if (kindsAt(parent).length === 0) return;
      const at = placeFor(parent);
      if (at !== null) showFolded([at]);
      const children = at === null ? [] : (tree.rows.get(at)?.children ?? []);
      const checks = children.filter((id) => tree.rows.get(id)?.kind === "check");
      const key = lines.open({ after: checks.at(-1) ?? null, parent: at });
      if (words !== undefined && words !== "") lines.type(key, words);
      setSelected(key);
    },
    [kindsAt, lines, mayWrite, placeFor, showFolded, tree.rows]
  );

  const besidePost = useCallback(
    (row: TreeRow): boolean =>
      mayWrite &&
      row.kind === "post" &&
      row.id !== zoom &&
      row.node.kind === "comment" &&
      !isRemoved(row.state) &&
      kindsAt(row.parent).includes("post"),
    [kindsAt, mayWrite, zoom]
  );

  const openBeside = useCallback(
    (row: TreeRow) => {
      if (!besidePost(row)) return;
      setSelected(lines.open({ after: row.id, parent: row.parent }, "post", row.id));
    },
    [besidePost, lines]
  );

  const reopens = useCallback(
    (line: Line): boolean =>
      line.stored === undefined ||
      line.failed !== undefined ||
      (unsaved(line) && !lines.sending.has(line.key)),
    [lines.sending]
  );

  const reopenLineAt = useCallback(
    (id: string) => {
      const line = lineOf.get(id);
      if (line !== undefined && reopens(line)) lines.reopen(line.key);
    },
    [lineOf, lines, reopens]
  );

  const enter = useCallback(() => {
    if (selected === null) return;
    if (lineOf.has(selected)) {
      reopenLineAt(selected);
      return;
    }
    const row = tree.rows.get(selected);
    if (row === undefined) return;
    if (isOpenQuestion(row)) {
      if (!askedBy(row, reader)) setAnswering(row.id);
      return;
    }
    if (besidePost(row)) openBeside(row);
    else openUnder(row.id);
  }, [besidePost, lineOf, openBeside, openUnder, reader, reopenLineAt, selected, tree.rows]);

  const handsNow = useMemo<RowHands>(
    () => ({
      quote: (id: string, blocks: readonly string[]) => {
        const row = treeNow.current.rows.get(id);
        if (row === undefined) return;
        select(id, false);
        openUnder(id, `${quoteBlocks(blocks)}\n\n`);
      },
      act: (id: string, act: RowAct) => {
        const row = treeNow.current.rows.get(id);
        if (row === undefined) return;
        if (act === "edit") {
          startEdit(row);
          return;
        }
        select(id, false);
        if (act === "accept") acts.accept(row);
        else acts.reject(row);
      },
      draft: (id: string, text: string) => {
        const row = treeNow.current.rows.get(id);
        const line = row === undefined ? undefined : rowLine(row);
        if (line === undefined) return;
        typesIn.current(line);
        writeLine(line, text);
      },
      holdDatePicker: (id: string, open: boolean) => holdDatePicker(rowLineKey(id), open),
      leave: leaveRow,
      closeMenu: (id: string) => {
        setMenuRow((now) => (now === id ? null : now));
        if (document.activeElement?.id !== rowDomId(id)) focusRowSoon(id);
      },
      menuAct: (id: string, act: BulletAct) => {
        setMenuRow(null);
        const row = treeNow.current.rows.get(id);
        if (row === undefined) return;
        if (act === "fold" || act === "foldUnder" || act === "unfoldUnder") {
          const fold = { fold: toggleFold, foldUnder, unfoldUnder }[act];
          fold(id);
          select(id, false);
          return;
        }
        if (act === "zoom") {
          select(id, false);
          zoomTo(id);
          return;
        }
        if (act === "copy") {
          select(id, false);
          copyRow(row);
          return;
        }
        if (act === "edit") {
          startEdit(row);
          return;
        }
        if (act === "write") {
          select(id, false);
          openUnder(id);
          return;
        }
        if (act === "beside") {
          select(id, false);
          openBeside(row);
          return;
        }
        if (act === "indent" || act === "outdent" || act === "up" || act === "down") {
          moveRow(id, act);
          return;
        }
        if (act === "delete") {
          deleteRow(id);
          return;
        }
        if (act === "reopen") {
          select(id, false);
          acts.reopen(row);
        }
      },
      stopAnswer: (id: string) => {
        setAnswering((now) => (now === id ? null : now));
        setSelected(id);
        focusRowSoon(id);
      },
    }),
    [
      acts,
      copyRow,
      deleteRow,
      focusRowSoon,
      foldUnder,
      holdDatePicker,
      leaveRow,
      moveRow,
      openBeside,
      openUnder,
      select,
      startEdit,
      toggleFold,
      unfoldUnder,
      writeLine,
      zoomTo,
    ]
  );
  const hands = useSteadyHands(handsNow);

  cut.page.current = {
    acts,
    cameBack: setCameBack,
    items,
    kindsAt,
    leaveRow,
    mayDelete,
    mayEdit,
    select: setSelected,
    startEdit,
  };
  const mayMove = (id: string, way: MoveWay): boolean => {
    const row = tree.rows.get(id);
    return row !== undefined && typeof movePlaces(row, way) !== "string";
  };
  const lineHands = useLineHands({
    cut,
    focusRowSoon,
    itemOf,
    kindsAt,
    lineOf,
    lines,
    mayMove,
    menuRow,
    moveNow,
    options: options.edits,
    setMenuRow,
    setSelected,
    shown,
    through,
    treeNow,
    zoom,
  });

  useTreeKeys({
    acts,
    cut: cut.keyDown,
    edited: editingRow,
    mayMove,
    moveRow,
    several: taken.length > 1,
    taken: { delete: deleteTaken, drop: () => setReach(null), move: moveTaken, takeIn },
    zoom,
    zoomTo,
    editing:
      editingRow === undefined
        ? false
        : isProposalKind(tree.rows.get(editingRow)?.kind ?? "post")
          ? "proposal"
          : "own",
    enter,
    folded,
    foldUnder,
    show: showRow,
    unsaved: unsavedRows,
    leave: () => {
      if (editingRow === undefined) return;
      leaveRow(editingRow);
      focusRow(editingRow, false);
    },
    next: () => {
      if (editingRow === undefined) return;
      const draft = lineNow(rowLineKey(editingRow))?.text ?? tree.rows.get(editingRow)?.text ?? "";
      if (draft.trim() === "") return;
      const item = itemOf.get(editingRow);
      leaveRow(editingRow);
      const allowed = item === undefined || !mayWrite ? [] : kindsAt(item.parent);
      if (item === undefined || allowed.length === 0) {
        focusRow(editingRow, false);
        return;
      }
      const kind: LineKind = allowed.includes("post") ? "post" : (allowed[0] ?? "post");
      setSelected(lines.open({ after: editingRow, parent: item.parent }, kind));
    },
    list,
    option: (key: string) => {
      const row = selected === null ? null : document.getElementById(rowDomId(selected));
      const option = askOptionForKey(row, key);
      if (option === null) return false;
      option.click();
      option.focus();
      return true;
    },
    options: options.edits,
    maySettle,
    mayWrite,
    openMenu: setMenuRow,
    openUnder,
    select,
    selected,
    shown,
    startEdit,
    toggleFold,
    tree,
    unfoldAll,
    unfoldUnder,
  });

  const pressed = useRef<{ readonly selected: string | null; readonly touch: boolean }>(undefined);
  const pressedRow = useRef<string | null>(null);
  const drag = useBulletDrag({
    ground: { issueKey, mayWrite, reader, tree, zoom },
    items,
    list,
    moveRow,
  });
  const onPointerDown = (event: PointerEvent<HTMLDivElement>) => {
    drag.press(event);
    pressed.current = {
      selected: pressedRow.current === selected ? selected : null,
      touch: event.pointerType === "touch",
    };
  };

  const onClick = (event: MouseEvent<HTMLDivElement>) => {
    const press = pressed.current;
    pressed.current = undefined;
    const target = event.target;
    if (!(target instanceof Element)) return;
    options.edits.press(target);
    const link = target.closest<HTMLAnchorElement>("a[href]");
    const picked = link?.getAttribute("data-tree-select");
    if (picked != null) {
      event.preventDefault();
      showRow(picked);
      return;
    }
    const cited = target.closest<HTMLElement>("[data-dispatch-ref]");
    const route = parseDispatchReference(cited?.getAttribute("data-dispatch-ref") ?? "");
    if (isTreeNodeRoute(route)) {
      event.preventDefault();
      const id = tree.byAddress.get(nodeAddress(route));
      if (id !== undefined) showRow(id);
      return;
    }
    if (target.closest('[role="option"], [role="listbox"]') !== null) return;
    const rowElement = target.closest<HTMLElement>(`[${ROW_ATTRIBUTE}]`);
    const id = rowElement?.getAttribute(ROW_ATTRIBUTE);
    if (id == null) return;
    const bullet = target.closest("[data-tree-bullet]");
    if (bullet !== null) {
      if (drag.dragged()) return;
      setSelected(id);
      if (menuRow === id) (isLineKey(id) ? lineHands : hands).closeMenu(id);
      else if (!isLineKey(id) || lineHands.menuItems(id).length > 0) setMenuRow(id);
      return;
    }
    const mark = target.closest("[data-fold-mark]");
    if (mark !== null) toggleFold(id);
    if (target.closest(`textarea, button, a, input, label, ${IN_ANSWER}`) !== null) {
      setSelected(id);
      return;
    }
    const again = (press === undefined ? selected : press.selected) === id;
    const row = tree.rows.get(id);
    const onWords = target.closest("[data-tree-words]") !== null;
    const selecting = window.getSelection()?.isCollapsed === false;
    pressedRow.current = id;
    if (press?.touch === true && onWords && !selecting) {
      const line = lineOf.get(id);
      if (line !== undefined && reopens(line)) {
        flushSync(() => {
          setSelected(id);
          lines.reopen(line.key);
        });
        return;
      }
      if (line === undefined && row !== undefined && row.kind !== "answer" && mayEdit(row)) {
        flushSync(() => startEdit(row));
        return;
      }
    }
    select(id, false);
    if (!again) return;
    if (press?.touch === true || window.matchMedia(TAP_TWICE).matches) {
      flushSync(enter);
      return;
    }
    if (row === undefined || !onWords || selecting || !wroteBy(row, reader)) return;
    startEdit(row);
  };

  useTreeLinePaste({
    asks,
    focusRowSoon,
    itemOf,
    kindsAt,
    lines,
    list,
    setSelected,
    steps: pastes,
    treeNow,
  });

  const onFocus = (event: FocusEvent<HTMLDivElement>) => {
    const id = event.target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
    if (id != null) lastFocus.current = { id };
    if (id != null && id !== selected) setSelected(id);
    if (id != null && event.target.closest(IN_ANSWER) !== null) setAnswering(id);
  };

  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    const next = event.relatedTarget;
    if (next instanceof Node && !event.currentTarget.contains(next)) lastFocus.current = undefined;
  };

  const pick = useCallback((id: string) => showRow(id, true), [showRow]);

  if (read.error !== null && read.first === undefined) {
    return (
      <QueryError
        error={treeReadError(read.error)}
        message={TREE_WORDS.failed}
        onRetry={read.retry}
        retrying={read.retrying}
      />
    );
  }
  if (read.loading) return null;
  const tabStop = selected !== null && itemOf.has(selected) ? selected : shown[0];
  const mapped = new Set(entries.map((entry) => entry.id));
  let current = items === drawn || zoom === null ? here : zoom;
  while (current !== undefined && !mapped.has(current)) {
    current = tree.rows.get(current)?.parent ?? undefined;
  }
  const level = items === drawn || zoom === null ? null : placeFor(zoom);
  const lastAtLevel = places.siblings.get(level)?.at(-1) ?? null;
  const blank = (id: string | null | undefined): boolean => {
    const line = id == null ? undefined : lineOf.get(id);
    return line !== undefined && line.stored === undefined && holdsNoWords(line);
  };
  const mayPostLast =
    mayWrite && kindsAt(level).includes("post") && !blank(lastAtLevel) && !blank(items.at(-1)?.id);
  const writeLast = () =>
    flushSync(() => {
      const before = liveNow.current;
      setSelected(lines.open({ after: lastAtLevel, parent: level }, "post"));
      if (before === null) return;
      const edited = rowOfLineKey(before);
      if (edited === undefined) leaveLine(before);
      else leaveRow(edited);
    });
  const blankDepth = level === null ? 0 : (itemOf.get(level)?.depth ?? 0) + 1;
  const menuItemsFor = (row: TreeRow): readonly BulletItem[] => {
    const items: BulletItem[] = [];
    const beside = besidePost(row);
    if (beside) items.push({ act: "beside", keys: "Enter", words: TREE_WORDS.menu.beside });
    if (mayWrite && kindsAt(row.id).length > 0) {
      items.push({
        act: "write",
        ...(beside ? {} : { keys: "Enter" }),
        words: TREE_WORDS.menu.write,
      });
    }
    if (mayEdit(row)) items.push({ act: "edit", keys: "e", words: TREE_WORDS.menu.edit });
    items.push(...moveItems((way) => mayMove(row.id, way)));
    if (
      maySettle &&
      isProposalKind(row.kind) &&
      row.state === "settled" &&
      row.address !== undefined
    ) {
      items.push({ act: "reopen", words: TREE_WORDS.menu.reopen });
    }
    if (mayDelete(row)) items.push({ act: "delete", words: TREE_WORDS.menu.delete });
    items.push(...foldItems(row, tree, folded));
    items.push({ act: "zoom", keys: ".", words: TREE_WORDS.menu.zoom });
    if (rowReference(row, issueKey, asks) !== undefined) {
      items.push({ act: "copy", words: TREE_WORDS.menu.copy });
    }
    return items;
  };
  const map = <TreeMap current={current} entries={entries} onPick={pick} />;
  const outline = (
    <NoTooltips>
      <TreeRowWordsHeld words={rowWords}>
        <OptionEditsContext value={options.edits}>
          <TreeTitlesProvider titles={titles}>
            <div
              className="@container/tab"
              data-conversation-tree=""
              data-testid="tree-tab"
              ref={setTab}
            >
              <div className="flex items-stretch [--tree-cap:3] [--tree-step:8px] @min-[400px]/tab:[--tree-cap:64] @min-[400px]/tab:[--tree-step:14px] @min-[600px]/tab:[--tree-step:22px]">
                <aside className="hidden w-[240px] shrink-0 border-r border-page-line bg-page-pane @min-[600px]/tab:block @min-[1000px]/tab:w-[320px] @min-[1600px]/tab:w-[400px]">
                  <div
                    className="sticky top-0 max-h-dvh overflow-y-auto px-3 py-3"
                    data-tree-map-pane=""
                  >
                    <h2 className="mb-2 px-2 text-xs font-semibold text-page-quiet">
                      {TREE_WORDS.contents}
                    </h2>
                    {map}
                  </div>
                </aside>
                <div className={`@container/tree min-w-0 flex-1 ${READING_PAPER}`}>
                  <div className="py-3 @min-[300px]/tab:px-2 @min-[600px]/tab:px-4">
                    {entries.length === 0 ? null : (
                      <div className="mb-2 @min-[600px]/tab:hidden">
                        <Collapsible label={TREE_WORDS.contents}>{map}</Collapsible>
                      </div>
                    )}
                    {crumbs.length === 0 ? null : (
                      <TreeCrumbs
                        here={zoom === null ? "" : crumbWords(tree, zoom)}
                        key={zoom}
                        onZoom={zoomTo}
                        trail={crumbs}
                      />
                    )}
                    <TreeRefreshLine
                      error={read.refreshError}
                      onRetry={read.retry}
                      retrying={read.retrying}
                    />
                    {/* biome-ignore lint/a11y/useKeyWithClickEvents: the tree's keys are the keymap's tree scope (useTreeKeys) */}
                    <div
                      aria-label={TREE_WORDS.treeLabel}
                      aria-multiselectable
                      onBlur={onBlur}
                      onClick={onClick}
                      onFocus={onFocus}
                      onPointerDown={onPointerDown}
                      className="relative [overflow-anchor:none]"
                      ref={setList}
                      role="tree"
                    >
                      <KeptSelection within={`[${ROW_ATTRIBUTE}]`}>
                        {items.map((item) => {
                          const siblings = places.siblings.get(item.parent) ?? NO_SIBLINGS;
                          const position = places.position.get(item.id) ?? 1;
                          const parentNode = item.parent === null ? null : nodeRowOf(item.parent);
                          const line = lineOf.get(item.id);
                          if (line !== undefined) {
                            return (
                              <TreeLineItem
                                depth={item.depth}
                                hands={lineHands}
                                here={marks.get(item.id)}
                                issueKey={issueKey}
                                key={item.id}
                                kinds={sameKinds(
                                  item.id,
                                  kindsReachable(item.id, (id) => itemOf.get(id)?.parent, kindsAt)
                                )}
                                line={line}
                                live={lines.live === item.id}
                                maySettle={maySettle}
                                menuItems={
                                  menuRow === item.id ? lineHands.menuItems(item.id) : NO_MENU
                                }
                                menuOpen={menuRow === item.id}
                                parent={parentNode}
                                pickRows={pickRows}
                                position={position}
                                selected={takenSet.has(item.id)}
                                siblings={siblings.length}
                                tabStop={tabStop === item.id}
                              />
                            );
                          }
                          const row = tree.rows.get(item.id);
                          if (row === undefined) return null;
                          const edit = rowEdits.get(row.id);
                          const editing = lines.live === rowLineKey(row.id);
                          const kept =
                            edit !== undefined &&
                            (unsaved(edit) || edit.failed !== undefined || edit.edit !== undefined);
                          return (
                            <TreeRowItem
                              answering={answering === row.id}
                              asked={askedBy(row, reader)}
                              depth={item.depth}
                              menuItems={menuRow === item.id ? menuItemsFor(row) : NO_MENU}
                              menuOpen={menuRow === item.id}
                              draft={editing ? (edit?.text ?? row.text) : ""}
                              editing={editing}
                              folded={folded.has(item.id)}
                              hands={hands}
                              here={marks.get(item.id)}
                              issueKey={issueKey}
                              key={item.id}
                              maySettle={maySettle}
                              mayWrite={mayWrite}
                              near={near}
                              note={edit?.failed ?? acts.notes.get(item.id)}
                              copyNote={
                                copyFailed === item.id ? TREE_WORDS.notes.copyFailed : undefined
                              }
                              parentNode={parentNode}
                              pending={
                                acts.pending.has(item.id) ||
                                (edit !== undefined && lines.sending.has(edit.key))
                              }
                              position={position}
                              row={kept && !editing ? keptRow(row, edit.text) : row}
                              selected={takenSet.has(item.id)}
                              serves={serves.get(row.id) ?? NO_SERVES}
                              siblings={siblings.length}
                              tabStop={tabStop === item.id}
                              threadRead={threadMarks.get(row.id)}
                              unsaved={unsavedRows.has(row.id)}
                            />
                          );
                        })}
                      </KeptSelection>
                      <TreeDropLine line={drag.line} />
                    </div>
                    {mayPostLast ? <TreeBlankLine depth={blankDepth} onWrite={writeLast} /> : null}
                    <TreeFoot issueKey={issueKey} read={read} ref={room} zoomed={level !== null} />
                  </div>
                </div>
              </div>
              <span className="sr-only" data-tree-copied="" role="status">
                {copySaid}
              </span>
            </div>
          </TreeTitlesProvider>
        </OptionEditsContext>
      </TreeRowWordsHeld>
    </NoTooltips>
  );
  return (
    <LinesNowProvider value={lines.store}>
      <DecidedProvider value={decided}>{outline}</DecidedProvider>
    </LinesNowProvider>
  );
}

const NO_SERVES: readonly never[] = [];
const NO_SIBLINGS: readonly string[] = [];
const NO_MENU: readonly never[] = [];
