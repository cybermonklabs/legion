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

import type { WriteRequest } from "../../api/client";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { useNearCards } from "../../lib/near-cards";
import { mayChangeAnswer } from "../ask-body/answer-change";
import { whatScrolls } from "../doc/readers-place";
import { askOptionForKey } from "../inbox/option-digits";
import { NoTooltips } from "../issue-page/NoTooltips";
import { REF_PICKER_TEXT_MAX, type RefPickerRow } from "../refs/ref-picker";
import { TreeRowWordsHeld } from "../refs/tree-row-words";
import { quoteBlocks } from "../threads/quote-reply";
import {
  answerRowId,
  askedBy,
  assembleTree,
  closedOf,
  firstLineIn,
  hereOf,
  isOpenQuestion,
  isProposalKind,
  isRemoved,
  type TreeRow,
  treeMap,
  wroteBy,
} from "./assemble";
import { type ConversationNode, conversationTreeKey } from "./conversation-wire";
import { useKeepTreePlace } from "./keep-tree-place";
import { useNodesWithSentAnswers } from "./sent-answers";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";

interface MovePlaces {
  readonly address: string;
  readonly to: NodePlace;
  readonly back: NodePlace;
}

import { type LineHands, TreeLineItem } from "./TreeLine";
import { TreeMap } from "./TreeMap";
import { ROW_ATTRIBUTE, type RowAct, type RowHands, rowDomId, TreeRowItem } from "./TreeRow";
import {
  drawnItems,
  isLineKey,
  kindsReachable,
  kindsTyped,
  kindsUnder,
  type LineKind,
  nodeRowOf,
  placeOfKind,
  readKindTag,
  type StoredNode,
  storedAddress,
  storedRowId,
  underAddress,
} from "./tree-lines";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { keepStanding } from "./tree-standing";
import { TREE_WORDS } from "./tree-words";
import { crumbTrail, zoomedItems } from "./tree-zoom";
import { useConversationTree } from "./useConversationTree";
import { type EditSession, type NodePlace, useNodeActs } from "./useNodeActs";
import { useTreeKeys } from "./useTreeKeys";
import { useTreeLines } from "./useTreeLines";

/** The address of a row of this tree, which stands in no page of its own. */
const NODE_LINK = /^dispatch:\/\/(requirement|check)\/([^/?#\s]+)$/u;

const TAP_TWICE = "(max-width: 79.99rem)";

interface Editing {
  readonly row: string;
  readonly draft: string;
}

function placeOf(element: HTMLElement | null): number | undefined {
  return element === null ? undefined : element.getBoundingClientRect().top;
}

function scrollerOf(element: HTMLElement): HTMLElement | null {
  const box = whatScrolls(element);
  if (box !== null) return box;
  const page = document.scrollingElement;
  return page instanceof HTMLElement && page.scrollHeight > page.clientHeight ? page : null;
}

export default function ConversationTreeTab({
  issueKey,
  isClosed,
  visible = true,
  target = null,
}: {
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible?: boolean;
  readonly target?: string | null;
}): ReactNode {
  const read = useConversationTree(issueKey, visible);
  const titles = useTreeTitles(issueKey, read.nodes);
  const maySettle = !isClosed && read.first?.may_settle === true;
  const mayWrite = !isClosed && read.first?.may_write === true;
  const client = useQueryClient();
  const readAgain = useCallback(() => {
    void client.invalidateQueries({ queryKey: conversationTreeKey(issueKey) });
  }, [client, issueKey]);
  const reader = useQuery(whoAmIQuery()).data?.login;
  const asks = useQuery(issueAsksQuery(issueKey)).data;
  const treeNow = useRef(assembleTree([]));
  const created = useRef<(key: string, stored: StoredNode) => void>(() => undefined);
  const onCreated = useCallback(
    (key: string, stored: StoredNode) => created.current(key, stored),
    []
  );
  const lines = useTreeLines({ issueKey, onCreated, readAgain, treeNow });
  const { drop } = lines;
  const forget = useCallback((key: string) => drop([key]), [drop]);
  /** The row Ctrl+Z brought back, selected once it is drawn again. */
  const [cameBack, setCameBack] = useState<string | null>(null);
  const acts = useNodeActs({
    forget,
    issueKey,
    onTextRefused: (session, text) => setEditing({ draft: text, row: session.row }),
    onUndone: setCameBack,
    treeNow,
  });
  created.current = (key, stored) =>
    acts.remember({
      addresses: [storedAddress(issueKey, stored)],
      created: { ...stored, line: key },
      kind: "create",
      rows: [storedRowId(stored)],
    });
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
  const tree = useMemo(() => assembleTree(nodes), [nodes]);
  treeNow.current = tree;
  const [selected, setSelected] = useState<string | null>(null);
  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const [editing, setEditing] = useState<Editing | null>(null);
  const [answering, setAnswering] = useState<string | null>(null);
  const [zoom, setZoom] = useState<string | null>(null);
  const [menuRow, setMenuRow] = useState<string | null>(null);
  const sessions = useRef(new Map<string, EditSession>());
  const editingNow = useRef(editing);
  editingNow.current = editing;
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
  const entries = useMemo(() => treeMap(tree, maySettle, reader), [maySettle, reader, tree]);
  const liveItem = lines.live === null ? undefined : itemOf.get(lines.live);
  const here =
    liveItem !== undefined ? (liveItem.parent ?? liveItem.id) : hereOf(tree, reader, maySettle);

  /** The row keeper takes its anchor again after the tree's own scroll to a row, so a size change
      that comes before that scroll's event keeps the row it scrolled to. */
  const afterOwnScroll = useRef<() => void>(() => {});
  const focusRow = useCallback((id: string, scroll: boolean) => {
    const element = document.getElementById(rowDomId(id));
    if (element === null) return;
    element.focus({ preventScroll: true });
    if (!scroll) return;
    element.scrollIntoView({ block: "nearest" });
    afterOwnScroll.current();
  }, []);

  const select = useCallback(
    (id: string, scroll = true) => {
      setSelected(id);
      focusRow(id, scroll);
    },
    [focusRow]
  );

  /** Zoom to one row, or back to the whole tree. The zoom is this page's, as the issue outline's
      is: a reload or Back shows the whole tree again. */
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
        line.failed === undefined &&
        line.text === line.savedText &&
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
        requestAnimationFrame(() => focusRow(id, true));
      }
    }
  }, [
    focusRow,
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
    if (!visible || target === null || target === shownTarget.current) return;
    if (!tree.rows.has(target)) return;
    shownTarget.current = target;
    setFolded((before) => {
      const after = new Set(before);
      for (let row = tree.rows.get(target)?.parent; row != null; row = tree.rows.get(row)?.parent) {
        after.delete(row);
      }
      return after.size === before.size ? before : after;
    });
    setSelected(target);
    requestAnimationFrame(() => focusRow(target, true));
  }, [focusRow, target, tree.rows, visible]);

  /** An answer row the reader may change, where the Inbox offers Change answer for it. */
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

  const anchor = useRef<{ id: string; top: number } | undefined>(undefined);
  /** The keeper's own last scroll: the box it scrolled and where that box then stood. */
  const ownScroll = useRef<{ box: HTMLElement; top: number } | undefined>(undefined);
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
      /** An empty row the writer has only opened holds nothing to keep still, so what arrives
          above it leaves the rows above where they are and moves the empty row down. A row with
          words in it keeps its place, and the caret with it. */
      const holds = (id: string): boolean => (written.get(id)?.text ?? "x").trim() !== "";
      const id =
        inView(focusedRow) && holds(focusedRow)
          ? focusedRow
          : inView(chosen) && holds(chosen)
            ? chosen
            : [...drawn.children]
                .find((child) => child.getBoundingClientRect().bottom > 0)
                ?.getAttribute(ROW_ATTRIBUTE);
      const top = id == null ? undefined : placeOf(document.getElementById(rowDomId(id)));
      anchor.current = id == null || top === undefined ? undefined : { id, top };
    },
  });
  afterOwnScroll.current = keeper.current.record;
  if (list !== null) keeper.current.record();
  useLayoutEffect(() => {
    keeper.current.hold();
    keeper.current.record();
  }, [list, shown]);
  useEffect(() => {
    if (list === null) return;
    const { hold, record } = keeper.current;
    const watch = new ResizeObserver(() => {
      hold();
      record();
    });
    /** The event of the keeper's own scroll can come after a later draw in the same frame grew a
        row above the reader. Taking the place again then would take that growth as the reader's
        own, and the resize would see nothing to give back; so the keeper's own scroll keeps the
        place it took when it scrolled, and the resize gives the growth back. Any other scroll, the
        reader's or another part of the page keeping its own place, takes the place again. */
    const scrolled = (event: Event) => {
      const own = ownScroll.current;
      ownScroll.current = undefined;
      const target = event.target === document ? document.scrollingElement : event.target;
      if (own !== undefined && target === own.box && own.box.scrollTop === own.top) return;
      record();
    };
    watch.observe(list);
    window.addEventListener("scroll", scrolled, { capture: true, passive: true });
    return () => {
      watch.disconnect();
      window.removeEventListener("scroll", scrolled, { capture: true });
    };
  }, [list]);

  const save = useCallback(
    (row: string, draft: string) => {
      const session = sessions.current.get(row);
      if (session === undefined || draft === session.sent || draft === session.refused) return;
      acts.save(session, draft);
    },
    [acts]
  );

  /** Whose words a press on Edit, or e, opens in place: a proposal, the reader's own post or
      question, which Dispatch rewords while the question is still open, and the reader's own
      answer, which opens the Inbox's Change answer form in its row. */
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
      const own: StoredNode | undefined =
        row.node.kind === "comment" || row.node.kind === "ask"
          ? { id: row.node.id, kind: row.node.kind }
          : undefined;
      const address = own === undefined ? row.address : storedAddress(issueKey, own);
      if (address === undefined) return;
      sessions.current.set(row.id, {
        address,
        original: row.text,
        refused: undefined,
        revision: row.node.revision,
        row: row.id,
        saved: false,
        sent: row.text,
        ...(own === undefined ? {} : { stored: own }),
      });
      setSelected(row.id);
      setEditing({ draft: row.text, row: row.id });
    },
    [issueKey, mayEdit]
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

  /** Where Indent or Outdent would put a row, and where it stands now, or the words that say why
   *  it cannot go there. The server moves a requirement, a check, and a person's own post or
   *  question; an answer is a drawing of its question and stays with it. */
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
      /** An answer is a drawing of its question, not a node of its own, so a row drawn under an
          answer stands under the question, and the way out leads to the question's parent. */
      const nodeAbove = (id: string | null): string | null => {
        const found = id === null ? null : tree.rows.get(id);
        return found?.kind === "answer" ? found.parent : id;
      };
      /** The server takes a post under the issue, an ask, a comment, a requirement or a check,
          answered or not, where it is a place and not a reply; under a message, a constraint or a
          deleted comment it takes none. Whether the post is itself a reply the server says, and
          the page shows its words. */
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
      const placeIn = (parent: string | null, after: string | null): NodePlace | undefined => {
        const under = underAddress(issueKey, parent, tree);
        if (under === undefined) return undefined;
        const over = after === null ? undefined : underAddress(issueKey, after, tree);
        if (after !== null && over === undefined) return undefined;
        const serves =
          row.kind === "check" && parent !== null && tree.rows.get(parent)?.kind === "requirement"
            ? [under]
            : undefined;
        return {
          under,
          ...(over === undefined ? {} : { after: over }),
          ...(serves === undefined ? {} : { serves }),
        };
      };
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
      if (held === null) return TREE_WORDS.reports.topLevel;
      const parent = tree.rows.get(held);
      if (parent === undefined) return TREE_WORDS.reports.standsNowhere;
      const out = nodeAbove(parent.parent);
      const over = out === null ? undefined : tree.rows.get(out);
      if (out !== null && over === undefined) return TREE_WORDS.reports.standsNowhere;
      if (!takes(over)) return TREE_WORDS.reports.standsNowhere;
      const to = placeIn(out, parent.id);
      return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
    },
    [issueKey, mayWrite, reader, tree]
  );

  /** Where the row stands now: under this node, after the row above it. */
  const standingPlace = useCallback(
    (row: TreeRow): { readonly under: string; readonly after?: string } | undefined => {
      const siblings =
        row.parent === null ? tree.roots : (tree.rows.get(row.parent)?.children ?? []);
      const at = siblings.indexOf(row.id);
      const above = at > 0 ? siblings[at - 1] : undefined;
      const under = underAddress(issueKey, row.parent, tree);
      if (under === undefined) return undefined;
      /** The first place is the parent's own address: a write with no after stands after every
          node already under the parent, so a row written again this way would land last. */
      const over =
        at === 0 ? under : above === undefined ? undefined : underAddress(issueKey, above, tree);
      return { under, ...(over === undefined ? {} : { after: over }) };
    },
    [issueKey, tree]
  );

  /** Whose row a press on Delete takes away: the reader's own, with nothing under it, and a
      question only while it is open, since Dispatch takes a question back by retracting it. */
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
      const key = encodeURIComponent(issueKey);
      const node = encodeURIComponent(row.node.id);
      const place = standingPlace(row);
      const gone: WriteRequest | undefined =
        row.node.kind === "comment"
          ? { body: {}, method: "DELETE", path: `/api/v2/comments/${node}` }
          : row.node.kind === "ask"
            ? {
                body: { kind: "retracted", reason: TREE_WORDS.takenBack },
                method: "POST",
                path: `/api/v1/asks/${node}/resolve`,
              }
            : undefined;
      /** The server has no undelete for a post or a question, so Ctrl+Z writes it again with the
          same words where it stood. */
      const again: WriteRequest | undefined =
        place === undefined || row.node.kind === "requirement" || row.node.kind === "check"
          ? undefined
          : row.node.kind === "comment"
            ? {
                body: { body: row.text, ...place },
                method: "POST",
                path: `/api/v2/issues/${key}/comments`,
              }
            : {
                body: { question: row.text, ...place },
                method: "POST",
                path: `/api/v2/issues/${key}/asks`,
              };
      acts.drop(row, gone, again);
      acts.say(id, TREE_WORDS.reports.deleted);
    },
    [acts, issueKey, mayDelete, select, standingPlace, treeNow]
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
    [acts, movePlaces, select, treeNow]
  );
  /** The line's keys are built once, so they reach this render's move through a ref. */
  const moveNow = useRef(moveRow);
  moveNow.current = moveRow;

  /** The words of each row that stands in no page of its own, so a reference to one is drawn as
      the row reads, not as its address. */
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

  /** The tree's own requirements and checks, offered by [[ beside what search finds, so a writer
      can point at a row of this outline. */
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
      /** A check stands before the words under its requirement, so a row opened there opens after
          the checks: it is drawn where the store will keep it, and nothing moves when it saves. */
      const children = at === null ? [] : (tree.rows.get(at)?.children ?? []);
      const checks = children.filter((id) => tree.rows.get(id)?.kind === "check");
      const key = lines.open({ after: checks.at(-1) ?? null, parent: at });
      if (words !== undefined && words !== "") lines.type(key, words);
      setSelected(key);
    },
    [kindsAt, lines, mayWrite, placeFor, tree.rows]
  );

  /** A plain post is answered at its own level: the new row stands right after the post and what
      stands under it, and holds which post it responds to. */
  const besidePost = useCallback(
    (row: TreeRow): boolean =>
      mayWrite &&
      row.kind === "post" &&
      row.node.kind === "comment" &&
      !isRemoved(row.state) &&
      kindsAt(row.parent).includes("post"),
    [kindsAt, mayWrite]
  );

  const openBeside = useCallback(
    (row: TreeRow) => {
      if (!besidePost(row)) return;
      setSelected(lines.open({ after: row.id, parent: row.parent }, "post", row.id));
    },
    [besidePost, lines]
  );

  const enter = useCallback(() => {
    if (selected === null) return;
    const line = lineOf.get(selected);
    if (line !== undefined) {
      if (line.stored === undefined) lines.reopen(line.key);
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
      /** Words selected in a row are answered under that row, with the quote above the answer. */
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
      /* The words of an edit go to the server when the writer leaves the row, never after a pause:
         half a requirement must not be stored or wake an agent (the plan, "Saving"). */
      draft: (id: string, text: string) => {
        setEditing({ draft: text, row: id });
      },
      leave: (id: string) => {
        const now = editingNow.current;
        if (now?.row !== id) return;
        save(id, now.draft);
        setEditing(null);
      },
      closeMenu: (id: string) => {
        setMenuRow((now) => (now === id ? null : now));
        requestAnimationFrame(() => focusRow(id, false));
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
        if (act === "reopen") {
          select(id, false);
          acts.reopen(row);
        }
      },
      stopAnswer: (id: string) => {
        setAnswering((now) => (now === id ? null : now));
        setSelected(id);
        requestAnimationFrame(() => focusRow(id, false));
      },
    }),
    [acts, deleteRow, focusRow, moveRow, openUnder, save, select, startEdit, toggleFold, zoomTo]
  );

  const linesNow = useRef({ itemOf, kindsAt, lineOf, lines, shown });
  linesNow.current = { itemOf, kindsAt, lineOf, lines, shown };

  const lineHands = useMemo<LineHands>(() => {
    const previousOf = (key: string): string | undefined => {
      const { shown: order } = linesNow.current;
      const at = order.indexOf(key);
      return at > 0 ? order[at - 1] : undefined;
    };
    const parentOf = (id: string): string | null | undefined =>
      linesNow.current.itemOf.get(id)?.parent;
    /** A kind the line's parent does not take, but a row above it does, moves the line out to
        stand right after the row it stood under: a check written under a check stands after it,
        under the same requirement. The words and the caret stay. */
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
      requestAnimationFrame(() => focusRow(target, false));
    };
    return {
      keyDown: (key: string, event: KeyboardEvent<HTMLTextAreaElement>) => {
        if (event.defaultPrevented || event.nativeEvent.isComposing) return;
        const { itemOf: items, kindsAt: kinds, lineOf: byKey, lines: held } = linesNow.current;
        const line = byKey.get(key);
        const item = items.get(key);
        if (line === undefined || item === undefined) return;
        /** A saved line holds a comment, so Enter and Tab pick no kind for it. */
        const typed = line.stored === undefined ? kindsTyped(line.text, reachable(key)) : [];
        if ((event.key === "Enter" || event.key === "Tab") && typed[0] !== undefined) {
          event.preventDefault();
          pick(key, typed[0], "");
          return;
        }
        if (event.key === "Enter" && !event.shiftKey) {
          event.preventDefault();
          if (line.text.trim() === "") return;
          held.leave(key);
          /* Enter opens a plain row, whatever this row's kind: the next thought is not another
             requirement unless the writer tags it (the prototype's newSiblingAfter). */
          const after = kinds(item.parent);
          const nextKind: LineKind = after.includes("post") ? "post" : (after[0] ?? "post");
          const next = held.open({ after: key, parent: item.parent }, nextKind);
          setSelected(next);
          return;
        }
        if (event.key === "Tab") {
          event.preventDefault();
          /** A line that saved itself stands in the tree as a node: it moves where its row moves,
              through the server, and says why where it cannot. */
          if (line.stored !== undefined) {
            const saved = treeNow.current.rows.get(storedRowId(line.stored));
            if (saved !== undefined)
              moveNow.current(saved.id, event.shiftKey ? "outdent" : "indent");
            return;
          }
          if (line.create !== undefined) return;
          if (event.shiftKey) {
            if (item.parent === null) return;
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
          if (line.text.trim() === "" && line.stored === undefined) {
            const back = previousOf(key);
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
          line.stored === undefined &&
          line.create === undefined
        ) {
          event.preventDefault();
          const back = previousOf(key);
          held.remove(key);
          closeTo(back);
        }
      },
      leave: (key: string) => linesNow.current.lines.leave(key),
      typeNegative: (key: string, text: string) => linesNow.current.lines.setNegative(key, text),
      pickKind: (key: string, kind: LineKind) => pick(key, kind, ""),
      type: (key: string, text: string) => {
        const { lines: held } = linesNow.current;
        const tag = readKindTag(text, reachable(key));
        // A row's words never start with a space: the tag a writer types takes the row's kind as
        // soon as it reads, and the space the writer typed after it would stand before the words.
        if (tag !== undefined) pick(key, tag.kind, tag.rest);
        else held.type(key, text.replace(/^\s+/u, ""));
      },
    };
  }, [focusRow]);

  useTreeKeys({
    acts,
    moveRow,
    zoom,
    zoomTo,
    editing:
      editing === null
        ? false
        : isProposalKind(tree.rows.get(editing.row)?.kind ?? "post")
          ? "proposal"
          : "own",
    enter,
    folded,
    leave: () => {
      if (editing === null) return;
      hands.leave(editing.row);
      focusRow(editing.row, false);
    },
    next: () => {
      const now = editingNow.current;
      if (now === null || now.draft.trim() === "") return;
      const item = itemOf.get(now.row);
      hands.leave(now.row);
      const allowed = item === undefined || !mayWrite ? [] : kindsAt(item.parent);
      if (item === undefined || allowed.length === 0) {
        focusRow(now.row, false);
        return;
      }
      const kind: LineKind = allowed.includes("post") ? "post" : (allowed[0] ?? "post");
      setSelected(lines.open({ after: now.row, parent: item.parent }, kind));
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
  /** The row the reader's own last press took. A press on it again writes under it; a row the page
      chose for the reader is taken by the first press, even when the page gave it the focus. */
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
      select(picked);
      return;
    }
    /** A link to a row of this tree has no page of its own: the press goes to the row, which the
        tree selects and brings to the middle, as the outline the person chose does. */
    const cited = target.closest<HTMLElement>("[data-dispatch-ref]");
    const address = cited?.getAttribute("data-dispatch-ref")?.match(NODE_LINK);
    if (address != null) {
      event.preventDefault();
      const id = tree.byAddress.get(`dispatch://${address[1]}/${address[2]}`);
      if (id !== undefined) {
        select(id);
        document.getElementById(rowDomId(id))?.scrollIntoView({ block: "center" });
      }
      return;
    }
    /** The [[ picker stands inside the row being written: its own rows take the press, and the
        tree neither selects a row nor leaves the line the writer is still writing. */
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
    /** With a mouse, a second press on the words of a row the reader wrote puts the caret in
        them; another author's proposal opens with its Edit button. A press that ends a selection
        of words keeps the selection. */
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

  const pick = (id: string) => {
    let parent = tree.rows.get(id)?.parent ?? null;
    if (parent !== null) {
      setFolded((before) => {
        const after = new Set(before);
        while (parent !== null) {
          after.delete(parent);
          parent = tree.rows.get(parent)?.parent ?? null;
        }
        return after.size === before.size ? before : after;
      });
    }
    setSelected(id);
    requestAnimationFrame(() => {
      const element = document.getElementById(rowDomId(id));
      element?.focus({ preventScroll: true });
      element?.scrollIntoView({ block: "start" });
    });
  };

  if (read.error !== null && read.nodes.length === 0) {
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
  let current = here;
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
  const siblingsOf = new Map<string | null, string[]>();
  for (const item of items) {
    const list = siblingsOf.get(item.parent) ?? [];
    list.push(item.id);
    siblingsOf.set(item.parent, list);
  }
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
              <div className="@container/tree min-w-0 flex-1">
                <div className="py-3 @min-[300px]/tab:px-2 @min-[600px]/tab:px-4">
                  {entries.length === 0 ? null : (
                    <div className="mb-2 @min-[600px]/tab:hidden">
                      <Collapsible label={TREE_WORDS.contents}>{map}</Collapsible>
                    </div>
                  )}
                  {crumbs.length === 0 ? null : (
                    <nav
                      aria-label={TREE_WORDS.crumbs}
                      className="mb-1 flex min-w-0 flex-wrap items-baseline gap-x-1 text-xs text-page-quiet"
                      data-tree-crumbs=""
                    >
                      {crumbs.map((crumb) => (
                        <span className="flex min-w-0 items-baseline gap-1" key={crumb.id ?? ""}>
                          {/* biome-ignore lint/plugin/native-control: a breadcrumb step drawn as an inline link that takes no focus; the design Button draws a control box */}
                          <button
                            className="dispatch-inline-link max-w-[14rem] min-h-0! min-w-0! truncate py-1 text-left underline"
                            data-tree-crumb={crumb.id ?? ""}
                            onClick={() => zoomTo(crumb.id)}
                            onMouseDown={(event) => event.preventDefault()}
                            tabIndex={-1}
                            type="button"
                          >
                            {crumb.words}
                          </button>
                          <span aria-hidden>›</span>
                        </span>
                      ))}
                      <span
                        aria-current="page"
                        className="max-w-[14rem] truncate font-semibold text-page-ink"
                        data-tree-crumb-here=""
                      >
                        {zoom === null
                          ? ""
                          : firstLineIn(tree, tree.rows.get(zoom)?.text ?? "", 40) ||
                            TREE_WORDS.kinds[tree.rows.get(zoom)?.kind ?? "post"]}
                      </span>
                    </nav>
                  )}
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
                    {items.map((item) => {
                      const siblings = siblingsOf.get(item.parent) ?? [];
                      const position = siblings.indexOf(item.id) + 1;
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
                            kinds={kindsReachable(item.id, (id) => itemOf.get(id)?.parent, kindsAt)}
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
                      return (
                        <TreeRowItem
                          answering={answering === row.id}
                          asked={askedBy(row, reader)}
                          depth={item.depth}
                          menuItems={menuRow === item.id ? menuItemsFor(row) : NO_MENU}
                          menuOpen={menuRow === item.id}
                          draft={editing?.row === item.id ? editing.draft : ""}
                          editing={editing?.row === item.id}
                          folded={folded.has(item.id)}
                          hands={hands}
                          here={here === item.id}
                          issueKey={issueKey}
                          key={item.id}
                          maySettle={maySettle}
                          mayWrite={mayWrite}
                          near={near}
                          note={acts.notes.get(item.id)}
                          parentNode={parentNode}
                          pending={acts.pending.has(item.id)}
                          position={position}
                          row={row}
                          selected={selected === item.id}
                          serves={row.kind === "check" ? servesOf(row) : NO_SERVES}
                          siblings={siblings.length}
                          tabStop={tabStop === item.id}
                        />
                      );
                    })}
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

const NO_MENU: readonly never[] = [];
