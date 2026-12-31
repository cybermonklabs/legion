import { Collapsible } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FocusEvent,
  type KeyboardEvent,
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

import { api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { askThreadQuery, issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { KeptSelection } from "../../components/KeptSelection";
import { QueryError } from "../../components/QueryError";
import { useNearCards } from "../../lib/near-cards";
import { mayChangeAnswer } from "../ask-body/answer-change";
import { whatScrolls } from "../doc/readers-place";
import { askOptionForKey } from "../inbox/option-digits";
import { NoTooltips } from "../issue-page/NoTooltips";
import { isViewer } from "../refs/actor";
import { REF_PICKER_TEXT_MAX, type RefPickerRow } from "../refs/ref-picker";
import { TreeRowWordsHeld } from "../refs/tree-row-words";
import { takesText } from "../shell/keymap";
import { quoteBlocks } from "../threads/quote-reply";
import {
  answerRowId,
  askedBy,
  assembleTree,
  closedOf,
  firstLineIn,
  hereOf,
  isAskedBack,
  isFormerAnswer,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  markWaits,
  nobodySettled,
  rowOfAddress,
  type TreeRow,
  treeMap,
  wroteBy,
} from "./assemble";
import { type ConversationNode, conversationTreeKey } from "./conversation-wire";
import { useKeepTreePlace } from "./keep-tree-place";
import { rowLineKey } from "./kept-lines";
import { useNodesWithSentAnswers } from "./sent-answers";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";

interface MovePlaces {
  readonly address: string;
  readonly to: NodePlace;
  readonly back: NodePlace;
}

import { TreeCrumbs } from "./TreeCrumbs";
import { type LineHands, TreeLineItem } from "./TreeLine";
import { TreeMap } from "./TreeMap";
import { TreeRefreshLine } from "./TreeRefreshLine";
import {
  READING_PAPER,
  ROW_ATTRIBUTE,
  type RowAct,
  type RowHands,
  rowDomId,
  TreeRowItem,
} from "./TreeRow";
import {
  drawnItems,
  editedRow,
  type FrozenEdit,
  holdsNoWords,
  isAtRest,
  isLineKey,
  kindsReachable,
  kindsTyped,
  kindsUnder,
  type Line,
  type LineKind,
  type LineWords,
  nodeRowOf,
  placeAmong,
  placeOfKind,
  readKindTag,
  rowLine,
  rowOfLineKey,
  type StoredNode,
  siblingPlaces,
  storedAddress,
  storedRowId,
  underAddress,
  unsaved,
  wordsOf,
} from "./tree-lines";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { askAgain, commentAgain } from "./tree-remake";
import { keepStanding } from "./tree-standing";
import { TREE_WORDS } from "./tree-words";
import { crumbTrail, zoomedItems } from "./tree-zoom";
import { useConversationTree } from "./useConversationTree";
import { type NodePlace, type Opening, useNodeActs } from "./useNodeActs";
import { useTreeKeys } from "./useTreeKeys";
import { useTreeLines } from "./useTreeLines";

const NODE_LINK = /^dispatch:\/\/(requirement|check)\/([^/?#\s]+)$/u;

const TAP_TWICE = "(max-width: 79.99rem)";

function placeOf(element: HTMLElement | null): number | undefined {
  return element === null ? undefined : element.getBoundingClientRect().top;
}

function scrollerOf(element: HTMLElement): HTMLElement | null {
  const box = whatScrolls(element);
  if (box !== null) return box;
  const page = document.scrollingElement;
  return page instanceof HTMLElement && page.scrollHeight > page.clientHeight ? page : null;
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
  const read = useConversationTree(issueKey, visible);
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
  const lines = useTreeLines({
    issueKey,
    login: reader,
    onCreated,
    onEdited,
    readAgain,
    readAt: read.readAt,
    treeNow,
  });
  const { drop, holdDatePicker, leave: leaveLine, reopen: reopenLine, write: writeLine } = lines;
  const forget = useCallback((key: string) => drop([key]), [drop]);
  const [cameBack, setCameBack] = useState<string | null>(null);
  const wroteBack = useRef<(row: string, text: string) => boolean>(() => false);
  const writeBack = useCallback((row: string, text: string) => wroteBack.current(row, text), []);
  const unsavedNow = useRef<(row: string) => LineWords | undefined>(() => undefined);
  const unsavedWords = useCallback((row: string) => unsavedNow.current(row), []);
  const markRefused = useRef<(row: string) => void>(() => undefined);
  const onMarkRefused = useCallback((row: string) => markRefused.current(row), []);
  const acts = useNodeActs({
    forget,
    issueKey,
    login: reader,
    onMarkRefused,
    onUndone: setCameBack,
    treeNow,
    unsavedWords,
    writeBack,
  });
  created.current = (key, stored) =>
    acts.remember({
      addresses: [storedAddress(issueKey, stored)],
      created: { ...stored, line: key },
      kind: "create",
      rows: [storedRowId(stored)],
    });
  const openings = useRef(new Map<string, Opening>());
  const untyped = useRef(new Set<string>());
  const typesIn = useRef<(key: string) => void>(() => undefined);
  const openingOf = (key: string): Opening => {
    const now = openings.current.get(key);
    if (now !== undefined) return now;
    const made = Symbol(key);
    openings.current.set(key, made);
    return made;
  };
  edited.current = (line, edit, answer) => {
    const { stored } = line;
    if (stored === undefined || editedRow(line) === undefined) return;
    const own = openings.current.get(edit.key);
    openings.current.delete(edit.key);
    acts.edited(stored, edit, own === undefined ? openingOf(line.key) : own, answer);
  };
  const standing = useRef<readonly ConversationNode[]>([]);
  const answered = useNodesWithSentAnswers(read.nodes, reader);
  const nodes = useMemo(() => {
    const needed = new Set(
      lines.lines.flatMap((line) =>
        [line.parent, line.after, line.before ?? null].flatMap((id) =>
          id === null || isLineKey(id) ? [] : [nodeRowOf(id)]
        )
      )
    );
    return keepStanding(answered, standing.current, needed);
  }, [answered, lines.lines]);
  standing.current = nodes;
  const tree = useMemo(() => assembleTree(nodes), [nodes]);
  treeNow.current = tree;
  const [selected, setSelected] = useState<string | null>(null);
  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const [answering, setAnswering] = useState<string | null>(null);
  const [zoom, setZoom] = useState<string | null>(null);
  const [menuRow, setMenuRow] = useState<string | null>(null);
  const liveNow = useRef(lines.live);
  liveNow.current = lines.live;
  const editingRow = lines.live === null ? undefined : rowOfLineKey(lines.live);
  const [list, setList] = useState<HTMLDivElement | null>(null);
  const near = useNearCards(list, { attribute: ROW_ATTRIBUTE, root: null });
  const [tab, setTab] = useState<HTMLDivElement | null>(null);
  useKeepTreePlace(tab);

  const drawn = useMemo(() => drawnItems(tree, lines.lines, folded), [folded, lines.lines, tree]);
  const items = useMemo(() => zoomedItems(drawn, zoom), [drawn, zoom]);
  const crumbs = useMemo(
    () => (items === drawn ? [] : crumbTrail(tree, zoom)),
    [drawn, items, tree, zoom]
  );
  const itemOf = useMemo(() => new Map(items.map((item) => [item.id, item])), [items]);
  const shown = useMemo(() => items.map((item) => item.id), [items]);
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
    return line !== undefined && unsavedRows.has(row) ? wordsOf(line) : undefined;
  };
  const askedBack = useMemo(() => new Set(asks?.filter(isAskedBack).map((ask) => ask.id)), [asks]);
  const entries = useMemo(
    () => treeMap(tree, maySettle, reader, askedBack),
    [askedBack, maySettle, reader, tree]
  );
  const liveItem = lines.live === null ? undefined : itemOf.get(lines.live);
  const here =
    liveItem !== undefined ? (liveItem.parent ?? liveItem.id) : hereOf(tree, reader, maySettle);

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
        if (now !== null && now !== from && takesText(now)) return;
        focusRow(id, scroll);
      });
    },
    [focusRow]
  );

  const select = useCallback(
    (id: string, scroll = true) => {
      setSelected(id);
      focusRow(id, scroll);
    },
    [focusRow]
  );

  const zoomTo = useCallback((id: string | null) => {
    setZoom(id);
    if (id === null) return;
    setFolded((before) => {
      if (!before.has(id)) return before;
      const after = new Set(before);
      after.delete(id);
      return after;
    });
  }, []);

  const [showing, setShowing] = useState<{ id: string; into: boolean } | null>(null);
  const showRow = useCallback((id: string, into = false) => {
    const { rows } = treeNow.current;
    if (!rows.has(id)) return;
    setFolded((before) => {
      let after: Set<string> | undefined;
      const lowest = into ? id : rows.get(id)?.parent;
      for (let up = lowest; up != null; up = rows.get(up)?.parent) {
        if (!before.has(up)) continue;
        after ??= new Set(before);
        after.delete(up);
      }
      return after ?? before;
    });
    setZoom((now) => {
      if (into) return id;
      for (let at: string | null | undefined = id; at != null; at = rows.get(at)?.parent) {
        if (at === now) return now;
      }
      return null;
    });
    setSelected(id);
    setShowing({ id, into });
  }, []);
  useLayoutEffect(() => {
    if (showing === null || !itemOf.has(showing.id)) return;
    const element = document.getElementById(rowDomId(showing.id));
    if (element === null) return;
    setShowing(null);
    if (!showing.into) {
      focusRow(showing.id, true);
      return;
    }
    element.focus({ preventScroll: true });
    (tab?.querySelector("[data-tree-crumbs]") ?? element).scrollIntoView({ block: "start" });
    afterOwnScroll.current();
  }, [focusRow, itemOf, showing, tab]);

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

  const opened = useRef(false);
  useEffect(() => {
    if (opened.current || read.loading || read.error !== null || read.first === undefined) return;
    opened.current = true;
    if (tree.rows.size === 0 && lines.lines.length === 0 && mayWrite) {
      lines.open({ after: null, parent: null });
      return;
    }
    if (lines.live === null) {
      const id =
        target !== null && tree.rows.has(target) ? target : hereOf(tree, reader, maySettle);
      if (id !== undefined) {
        setSelected(id);
        focusRowSoon(id, true);
      }
    }
  }, [
    focusRowSoon,
    lines,
    maySettle,
    mayWrite,
    read.error,
    read.first,
    read.loading,
    reader,
    target,
    tree,
  ]);

  const shownTarget = useRef<string | null>(null);
  useEffect(() => {
    if (target === null) {
      shownTarget.current = null;
      return;
    }
    if (!visible || target === shownTarget.current || !tree.rows.has(target)) return;
    shownTarget.current = target;
    showRow(target);
  }, [showRow, target, tree.rows, visible]);

  const changesAnswer = useCallback(
    (row: TreeRow): boolean => {
      if (row.kind !== "answer" || isFormerAnswer(row)) return false;
      if (!mayWrite || isRemoved(row.state)) return false;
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
  const room = useRef<HTMLDivElement>(null);
  const anchorState = useRef({ itemOf, lineOf, list, selected, visible });
  anchorState.current = { itemOf, lineOf, list, selected, visible };
  const keeper = useRef({
    hold: () => {
      const before = anchor.current;
      const { list: drawn, visible: shownNow } = anchorState.current;
      if (before === undefined || drawn === null || !shownNow) return;
      const element = document.getElementById(rowDomId(before.id));
      const top = placeOf(element);
      if (element === null || top === undefined || drawn.getClientRects().length === 0) return;
      const moved = top - before.top;
      if (Math.abs(moved) < 1) return;
      const grow = (by: number) => {
        if (room.current !== null) {
          room.current.style.height = `${room.current.offsetHeight + Math.ceil(by)}px`;
        }
      };
      let box = scrollerOf(element);
      if (box === null && moved > 0) {
        grow(moved + window.innerHeight);
        box = scrollerOf(element);
      }
      if (box === null) return;
      const short = box.scrollTop + moved - (box.scrollHeight - box.clientHeight);
      if (moved > 0 && short > 0) grow(short);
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
      const top = placeOf(element);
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
    keeper.current.hold();
    keeper.current.record();
  }, [list, shown]);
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
      if (liveNow.current !== key) return;
      liveNow.current = null;
      leaveLine(key);
    },
    [leaveLine]
  );
  wroteBack.current = (id, text) => {
    const row = treeNow.current.rows.get(id);
    const line = row === undefined ? undefined : rowLine(row);
    if (line === undefined) return false;
    openings.current.set(line.key, null);
    writeLine(line, text);
    if (liveNow.current !== line.key) leaveLine(line.key);
    setCameBack(id);
    return true;
  };
  typesIn.current = (key) => {
    if (!untyped.current.delete(key)) return;
    const line = lineOf.get(key);
    const out = line?.failed === undefined ? line?.edit : undefined;
    if (out !== undefined && !openings.current.has(out.key)) {
      openings.current.set(out.key, openingOf(key));
    }
    openings.current.set(key, Symbol(key));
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
    (row: TreeRow, way: "indent" | "outdent"): MovePlaces | string => {
      const kind = row.kind;
      const writes = kind === "requirement" || kind === "check";
      if (!writes && kind !== "post" && kind !== "question") {
        return TREE_WORDS.reports.writeMoveHeld;
      }
      const address = underAddress(issueKey, row.id, tree);
      if (!mayWrite || isRemoved(row.state) || address === undefined) {
        return TREE_WORDS.reports.notYours;
      }
      if (!writes && !wroteBy(row, reader)) return TREE_WORDS.reports.notYours;
      const nodeAbove = (id: string | null): string | null => {
        const found = id === null ? null : tree.rows.get(id);
        return found?.kind === "answer" ? found.parent : id;
      };
      const takes = (parent: TreeRow | undefined): boolean => {
        if (kind !== "post") return kindsUnder(parent).includes(kind);
        if (parent === undefined) return true;
        const held = parent.node.kind;
        if (held !== "ask" && held !== "comment" && held !== "requirement" && held !== "check") {
          return false;
        }
        return parent.state !== "deleted";
      };
      const siblingsOf = (parent: string | null): readonly string[] =>
        parent === null ? tree.roots : (tree.rows.get(parent)?.children ?? []);
      const placeIn = (parent: string | null, above: string | null): NodePlace | undefined =>
        placeAmong(issueKey, tree, parent, above);
      const standing = nodeAbove(row.parent);
      if (!takes(standing === null ? undefined : tree.rows.get(standing))) {
        return TREE_WORDS.reports.standsNowhere;
      }
      const siblings = siblingsOf(row.parent);
      const at = siblings.indexOf(row.id);
      const above = at > 0 ? (siblings[at - 1] ?? null) : null;
      const back = placeIn(row.parent, above);
      if (back === undefined) return TREE_WORDS.reports.standsNowhere;
      if (way === "indent") {
        if (above === null) return TREE_WORDS.reports.firstUnderIt;
        const target = tree.rows.get(above);
        if (target === undefined || !takes(target)) return TREE_WORDS.reports.standsNowhere;
        const last = target.children.at(-1) ?? null;
        const to = placeIn(above, last);
        return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
      }
      const held = standing;
      if (held === null || held === nodeAbove(zoom)) return TREE_WORDS.reports.topLevel;
      const parent = tree.rows.get(held);
      if (parent === undefined) return TREE_WORDS.reports.standsNowhere;
      const out = nodeAbove(parent.parent);
      const over = out === null ? undefined : tree.rows.get(out);
      if (out !== null && over === undefined) return TREE_WORDS.reports.standsNowhere;
      if (!takes(over)) return TREE_WORDS.reports.standsNowhere;
      const to = placeIn(out, parent.id);
      return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
    },
    [issueKey, mayWrite, reader, tree, zoom]
  );

  const standingPlace = useCallback(
    (row: TreeRow): { readonly under: string; readonly after?: string } | undefined => {
      const siblings =
        row.parent === null ? tree.roots : (tree.rows.get(row.parent)?.children ?? []);
      const at = siblings.indexOf(row.id);
      return placeAmong(issueKey, tree, row.parent, at > 0 ? (siblings[at - 1] ?? null) : null);
    },
    [issueKey, tree]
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
    (id: string) => {
      const row = treeNow.current.rows.get(id);
      if (row === undefined || !mayDelete(row)) return;
      select(id, false);
      const node = row.node;
      if (node.kind !== "comment" && node.kind !== "ask") {
        acts.drop(row, undefined, undefined);
        return;
      }
      const key = encodeURIComponent(issueKey);
      const own = encodeURIComponent(node.id);
      const place = standingPlace(row);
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
            ? api.getComment(node.id).then((held) => commentAgain(held.comment, node, place))
            : client
                .fetchQuery({ ...askThreadQuery(node.id), staleTime: 0 })
                .then((held) => askAgain(held.ask, node, place));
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
          acts.drop(row, gone, again);
        });
    },
    [acts, client, issueKey, mayDelete, select, standingPlace]
  );

  const moveRow = useCallback(
    (id: string, way: "indent" | "outdent") => {
      const row = treeNow.current.rows.get(id);
      if (row === undefined) return;
      const places = movePlaces(row, way);
      select(id, false);
      if (typeof places === "string") {
        acts.say(id, places);
        return;
      }
      acts.say(id, undefined);
      acts.move(row, places.address, places.to, places.back);
    },
    [acts, movePlaces, select]
  );
  const moveNow = useRef(moveRow);
  moveNow.current = moveRow;

  const rowWords = useMemo<ReadonlyMap<string, string>>(() => {
    const words = new Map<string, string>();
    for (const id of tree.order) {
      const row = tree.rows.get(id);
      if (row?.address === undefined) continue;
      if (row.kind !== "requirement" && row.kind !== "check") continue;
      words.set(row.address, firstLineIn(tree, row.text, REF_PICKER_TEXT_MAX));
    }
    return words;
  }, [tree]);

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
            label: firstLineIn(tree, row.text, REF_PICKER_TEXT_MAX),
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
      if (at !== null) {
        setFolded((before) => {
          if (!before.has(at)) return before;
          const after = new Set(before);
          after.delete(at);
          return after;
        });
      }
      const children = at === null ? [] : (tree.rows.get(at)?.children ?? []);
      const checks = children.filter((id) => tree.rows.get(id)?.kind === "check");
      const key = lines.open({ after: checks.at(-1) ?? null, parent: at });
      if (words !== undefined && words !== "") lines.type(key, words);
      setSelected(key);
    },
    [kindsAt, lines, mayWrite, placeFor, tree.rows]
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

  const writesInPlace = useCallback(
    (row: TreeRow): boolean => {
      if (!mayWrite || row.kind === "answer" || row.id === zoom) return false;
      const above = row.parent === null ? undefined : tree.rows.get(row.parent);
      if (above?.superseded !== undefined) return false;
      return above?.kind === "question"
        ? above.node.answer === undefined
        : kindsAt(row.parent).includes("post");
    },
    [kindsAt, mayWrite, tree.rows, zoom]
  );

  const openInPlace = useCallback(
    (row: TreeRow) => {
      if (!writesInPlace(row)) return;
      const open = lines.lines.find((line) => line.before === row.id && line.stored === undefined);
      if (open !== undefined) {
        lines.reopen(open.key);
        setSelected(open.key);
        return;
      }
      const answers = row.node.responds_to;
      const named = answers === undefined ? undefined : rowOfAddress(answers);
      const standing = named !== undefined && tree.rows.get(named)?.superseded === undefined;
      setSelected(
        lines.open(
          { after: null, before: row.id, parent: row.parent },
          "post",
          standing ? named : undefined
        )
      );
    },
    [lines, tree.rows, writesInPlace]
  );

  markRefused.current = (head) => {
    const open = lines.lines.find(
      (line) => line.before === head && line.stored === undefined && line.create === undefined
    );
    if (open === undefined || !holdsNoWords(open)) return;
    const held = document.getElementById(rowDomId(open.key))?.contains(document.activeElement);
    lines.remove(open.key);
    if (held !== true && selected !== open.key) return;
    setSelected(head);
    focusRowSoon(head);
  };

  const enter = useCallback(() => {
    if (selected === null) return;
    const line = lineOf.get(selected);
    if (line !== undefined) {
      const waits = unsaved(line) && !lines.sending.has(line.key);
      if (line.stored === undefined || line.failed !== undefined || waits) lines.reopen(line.key);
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
  }, [besidePost, lineOf, lines, openBeside, openUnder, reader, selected, tree.rows]);

  const toggleFold = useCallback((id: string, open?: boolean) => {
    setFolded((before) => {
      const isFolded = before.has(id);
      const fold = open === undefined ? !isFolded : !open;
      if (fold === isFolded) return before;
      const after = new Set(before);
      if (fold) after.add(id);
      else after.delete(id);
      return after;
    });
  }, []);

  const hands = useMemo<RowHands>(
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
        typesIn.current(line.key);
        writeLine(line, text);
      },
      holdDatePicker: (id: string, open: boolean) => holdDatePicker(rowLineKey(id), open),
      leave: leaveRow,
      closeMenu: (id: string) => {
        setMenuRow((now) => (now === id ? null : now));
        focusRowSoon(id);
      },
      menuAct: (id: string, act: BulletAct) => {
        setMenuRow(null);
        const row = treeNow.current.rows.get(id);
        if (row === undefined) return;
        if (act === "fold") {
          toggleFold(id);
          select(id, false);
          return;
        }
        if (act === "zoom") {
          select(id, false);
          zoomTo(id);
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
        if (act === "indent" || act === "outdent") {
          moveRow(id, act);
          return;
        }
        if (act === "delete") {
          deleteRow(id);
          return;
        }
        select(id, false);
        if (act === "reopen") acts.reopen(row);
        if (act === "unsupersede") acts.reject(row);
        if (act === "supersede") acts.supersede(row);
        if (act === "supersede" || act === "replace") openInPlace(row);
      },
      stopAnswer: (id: string) => {
        setAnswering((now) => (now === id ? null : now));
        setSelected(id);
        focusRowSoon(id);
      },
    }),
    [
      acts,
      deleteRow,
      focusRowSoon,
      holdDatePicker,
      leaveRow,
      moveRow,
      openBeside,
      openInPlace,
      openUnder,
      select,
      startEdit,
      toggleFold,
      writeLine,
      zoomTo,
    ]
  );

  const linesNow = useRef({ itemOf, kindsAt, lineOf, lines, shown, zoom });
  linesNow.current = { itemOf, kindsAt, lineOf, lines, shown, zoom };

  const lineHands = useMemo<LineHands>(() => {
    const previousOf = (key: string): string | undefined => {
      const { shown: order } = linesNow.current;
      const at = order.indexOf(key);
      return at > 0 ? order[at - 1] : undefined;
    };
    const parentOf = (id: string): string | null | undefined =>
      linesNow.current.itemOf.get(id)?.parent;
    const pick = (key: string, kind: LineKind, rest: string) => {
      const { kindsAt: kinds, lines: held } = linesNow.current;
      const place = placeOfKind(key, kind, parentOf, kinds);
      if (place === undefined) return;
      held.setKind(key, kind, rest, place === "here" ? undefined : place);
    };
    const reachable = (key: string) => kindsReachable(key, parentOf, linesNow.current.kindsAt);
    const closeTo = (target: string | undefined) => {
      if (target === undefined) return;
      setSelected(target);
      focusRowSoon(target);
    };
    return {
      keyDown: (key: string, event: KeyboardEvent<HTMLTextAreaElement>) => {
        if (event.defaultPrevented || event.nativeEvent.isComposing) return;
        const { itemOf: items, kindsAt: kinds, lineOf: byKey, lines: held } = linesNow.current;
        const line = byKey.get(key);
        const item = items.get(key);
        if (line === undefined || item === undefined) return;
        const typed = line.stored === undefined ? kindsTyped(line.text, reachable(key)) : [];
        if ((event.key === "Enter" || event.key === "Tab") && typed[0] !== undefined) {
          event.preventDefault();
          pick(key, typed[0], "");
          return;
        }
        if (event.key === "Enter" && !event.shiftKey) {
          event.preventDefault();
          if (line.text.trim() === "") return;
          const after = kinds(item.parent);
          const nextKind: LineKind = after.includes("post") ? "post" : (after[0] ?? "post");
          const next = held.open({ after: key, parent: item.parent }, nextKind);
          held.leave(key);
          setSelected(next);
          return;
        }
        if (event.key === "Tab") {
          event.preventDefault();
          if (line.stored !== undefined) {
            const saved = treeNow.current.rows.get(storedRowId(line.stored));
            if (saved !== undefined)
              moveNow.current(saved.id, event.shiftKey ? "outdent" : "indent");
            return;
          }
          if (line.create !== undefined) return;
          if (event.shiftKey) {
            if (item.parent === null || item.parent === linesNow.current.zoom) return;
            const up = items.get(item.parent);
            held.move(key, { after: item.parent, parent: up?.parent ?? null });
            return;
          }
          const before = previousOf(key);
          const sibling = before === undefined ? undefined : items.get(before);
          if (sibling === undefined) return;
          let target: string | undefined = before;
          let cursor = sibling;
          while (cursor.depth > item.depth) {
            const up = cursor.parent === null ? undefined : items.get(cursor.parent);
            if (up === undefined) break;
            target = up.id;
            cursor = up;
          }
          if (target === undefined || cursor.depth !== item.depth || target === item.parent) return;
          if (!kinds(target).includes(line.kind)) return;
          const last = [...items.values()].filter(
            (each) => each.parent === target && each.id !== key
          );
          held.move(key, { after: last.at(-1)?.id ?? null, parent: target });
          return;
        }
        if (event.key === "Escape") {
          event.preventDefault();
          if (holdsNoWords(line) && line.stored === undefined) {
            const back = line.before ?? previousOf(key);
            held.remove(key);
            closeTo(back);
            return;
          }
          held.leave(key);
          closeTo(key);
          return;
        }
        if (
          event.key === "Backspace" &&
          line.text === "" &&
          holdsNoWords(line) &&
          line.stored === undefined &&
          line.create === undefined
        ) {
          event.preventDefault();
          const back = line.before ?? previousOf(key);
          held.remove(key);
          closeTo(back);
        }
      },
      leave: (key: string) => linesNow.current.lines.leave(key),
      holdDatePicker: (key, open) => linesNow.current.lines.holdDatePicker(key, open),
      typeNegative: (key: string, text: string) => linesNow.current.lines.setNegative(key, text),
      pickKind: (key: string, kind: LineKind) => pick(key, kind, ""),
      type: (key: string, text: string) => {
        const { lines: held } = linesNow.current;
        const tag = readKindTag(text, reachable(key));
        if (tag !== undefined) pick(key, tag.kind, tag.rest);
        else held.type(key, text.replace(/^\s+/u, ""));
      },
    };
  }, [focusRowSoon]);

  useTreeKeys({
    acts,
    moveRow,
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
    show: showRow,
    unsaved: unsavedRows,
    leave: () => {
      if (editingRow === undefined) return;
      leaveRow(editingRow);
      focusRow(editingRow, false);
    },
    next: () => {
      if (editingRow === undefined) return;
      const draft = rowEdits.get(editingRow)?.text ?? tree.rows.get(editingRow)?.text ?? "";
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
    maySettle,
    mayWrite,
    select,
    selected,
    shown,
    startEdit,
    toggleFold,
    tree,
  });

  const pressed = useRef<{ readonly selected: string | null; readonly touch: boolean }>(undefined);
  const pressedRow = useRef<string | null>(null);
  const onPointerDown = (event: PointerEvent<HTMLDivElement>) => {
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
    const link = target.closest<HTMLAnchorElement>("a[href]");
    const picked = link?.getAttribute("data-tree-select");
    if (picked != null) {
      event.preventDefault();
      showRow(picked);
      return;
    }
    const cited = target.closest<HTMLElement>("[data-dispatch-ref]");
    const address = cited?.getAttribute("data-dispatch-ref")?.match(NODE_LINK);
    if (address != null) {
      event.preventDefault();
      const id = tree.byAddress.get(`dispatch://${address[1]}/${address[2]}`);
      if (id !== undefined) showRow(id);
      return;
    }
    if (target.closest('[role="option"], [role="listbox"]') !== null) return;
    const rowElement = target.closest<HTMLElement>(`[${ROW_ATTRIBUTE}]`);
    const id = rowElement?.getAttribute(ROW_ATTRIBUTE);
    if (id == null) return;
    const bullet = target.closest("[data-tree-bullet]");
    if (bullet !== null) {
      setSelected(id);
      setMenuRow((now) => (now === id ? null : id));
      return;
    }
    const mark = target.closest("[data-fold-mark]");
    if (mark !== null) toggleFold(id);
    if (target.closest("textarea, button, a, input, label, [data-tree-answering]") !== null) {
      setSelected(id);
      return;
    }
    const again = (press === undefined ? selected : press.selected) === id;
    pressedRow.current = id;
    select(id, false);
    if (!again) return;
    if (press?.touch === true || window.matchMedia(TAP_TWICE).matches) {
      enter();
      return;
    }
    const row = tree.rows.get(id);
    const onWords = target.closest("[data-tree-words]") !== null;
    const selecting = window.getSelection()?.isCollapsed === false;
    if (row === undefined || !onWords || selecting || !wroteBy(row, reader)) return;
    startEdit(row);
  };

  const onFocus = (event: FocusEvent<HTMLDivElement>) => {
    const id = event.target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
    if (id != null) lastFocus.current = { id };
    if (id != null && id !== selected) setSelected(id);
    if (id != null && event.target.closest("[data-tree-answering]") !== null) setAnswering(id);
  };

  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    const next = event.relatedTarget;
    if (next instanceof Node && !event.currentTarget.contains(next)) lastFocus.current = undefined;
  };

  const pick = (id: string) => showRow(id, true);

  if (read.error !== null && read.first === undefined) {
    return (
      <QueryError
        error={read.error}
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
  const servesOf = (row: TreeRow) =>
    (row.node.serves ?? []).flatMap((address) => {
      const id = tree.byAddress.get(address);
      const served = id === undefined ? undefined : tree.rows.get(id);
      if (served === undefined || served.id === row.parent) return [];
      return [{ id: served.id, words: firstLineIn(tree, served.text, 60) }];
    });
  const places = siblingPlaces(items);
  const maySupersede = (row: TreeRow): boolean =>
    mayWrite &&
    (row.kind === "post" || row.kind === "question" || row.kind === "answer") &&
    row.node.visibility === "project" &&
    row.superseded === undefined &&
    !isRemoved(row.state);
  const mayTakeBack = (row: TreeRow): boolean => {
    if (row.mark === undefined || acts.pending.has(row.id)) return false;
    if (maySettle) return !markWaits(row);
    return mayWrite && isViewer(row.mark.by, reader) && nobodySettled(tree, row.mark);
  };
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
    for (const way of ["indent", "outdent"] as const) {
      if (typeof movePlaces(row, way) === "string") continue;
      items.push({
        act: way,
        keys: way === "indent" ? "Tab" : "Shift+Tab",
        words: way === "indent" ? TREE_WORDS.menu.indent : TREE_WORDS.menu.outdent,
      });
    }
    if (
      maySettle &&
      isProposalKind(row.kind) &&
      row.state === "settled" &&
      row.address !== undefined
    ) {
      items.push({ act: "reopen", words: TREE_WORDS.menu.reopen });
    }
    if (maySupersede(row)) items.push({ act: "supersede", words: TREE_WORDS.menu.supersede });
    if (row.mark !== undefined && writesInPlace(row)) {
      items.push({ act: "replace", words: TREE_WORDS.menu.replace });
    }
    if (mayTakeBack(row)) items.push({ act: "unsupersede", words: TREE_WORDS.menu.unsupersede });
    if (mayDelete(row)) items.push({ act: "delete", words: TREE_WORDS.menu.delete });
    if (row.children.length > 0) {
      items.push({
        act: "fold",
        keys: folded.has(row.id) ? "→" : "←",
        words: folded.has(row.id) ? TREE_WORDS.menu.unfold : TREE_WORDS.menu.fold,
      });
    }
    items.push({ act: "zoom", keys: ".", words: TREE_WORDS.menu.zoom });
    return items;
  };
  const map = <TreeMap current={current} entries={entries} onPick={pick} />;
  return (
    <NoTooltips>
      <TreeRowWordsHeld words={rowWords}>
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
                      here={
                        zoom === null
                          ? ""
                          : firstLineIn(tree, tree.rows.get(zoom)?.text ?? "", 40) ||
                            TREE_WORDS.kinds[tree.rows.get(zoom)?.kind ?? "post"]
                      }
                      key={zoom}
                      onZoom={zoomTo}
                      trail={crumbs}
                    />
                  )}
                  <TreeRefreshLine
                    failed={read.refreshFailed}
                    onRetry={read.retry}
                    retrying={read.retrying}
                  />
                  {/* biome-ignore lint/a11y/useKeyWithClickEvents: the tree's keys are the keymap's tree scope (useTreeKeys) */}
                  <div
                    aria-label={TREE_WORDS.treeLabel}
                    onBlur={onBlur}
                    onClick={onClick}
                    onFocus={onFocus}
                    onPointerDown={onPointerDown}
                    className="[overflow-anchor:none]"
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
                              here={here === item.id}
                              issueKey={issueKey}
                              key={item.id}
                              kinds={kindsReachable(
                                item.id,
                                (id) => itemOf.get(id)?.parent,
                                kindsAt
                              )}
                              line={line}
                              live={lines.live === item.id}
                              parent={parentNode}
                              pickRows={pickRows}
                              position={position}
                              selected={selected === item.id}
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
                            here={here === item.id}
                            issueKey={issueKey}
                            key={item.id}
                            maySettle={maySettle}
                            mayWrite={mayWrite}
                            near={near}
                            note={edit?.failed ?? acts.notes.get(item.id)}
                            parentNode={parentNode}
                            pending={
                              acts.pending.has(item.id) ||
                              (edit !== undefined && lines.sending.has(edit.key))
                            }
                            position={position}
                            row={
                              kept && !editing ? { ...row, text: edit.text, tree: undefined } : row
                            }
                            selected={selected === item.id}
                            serves={row.kind === "check" ? servesOf(row) : NO_SERVES}
                            siblings={siblings.length}
                            tabStop={tabStop === item.id}
                            unsaved={unsavedRows.has(row.id)}
                          />
                        );
                      })}
                    </KeptSelection>
                  </div>
                  <div aria-hidden data-tree-room="" ref={room} />
                </div>
              </div>
            </div>
          </div>
        </TreeTitlesProvider>
      </TreeRowWordsHeld>
    </NoTooltips>
  );
}

const NO_SERVES: readonly never[] = [];
const NO_SIBLINGS: readonly string[] = [];

const NO_MENU: readonly never[] = [];
