import { useQuery } from "@tanstack/react-query";
import {
  type FocusEvent,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { KeptPanel } from "../../components/KeptPanel";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { ListMoreControl } from "../../components/ShowMore";
import { copyText } from "../../lib/clipboard";
import { useNearCards } from "../../lib/near-cards";
import { LIST_MORE_WORDS } from "../issue-page/details-leaves";
import { NoTooltips } from "../issue-page/NoTooltips";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { isTreeNodeRoute, parseDispatchReference } from "../refs/routes";
import { withAnalyses } from "./analyses/analysis-nodes";
import { checkIssues, useCheckBlocks, withResults } from "./analyses/check-results";
import { type AssembledTree, askedBy, assembleTree, type TreeRow } from "./assemble";
import { nodeAddress } from "./conversation-wire";
import { EARLIER_COMMENTS } from "./graph-pages";
import {
  askInDocument,
  askOfBlock,
  GRAPH_LOOK,
  type GraphMore,
  graphLines,
  graphNodes,
  moreId,
} from "./graph-rows";
import { useKeepTreePlace } from "./keep-tree-place";
import { ROW_ATTRIBUTE } from "./row-name";
import { servedRowsOf, useSteadyHands } from "./steady-rows";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";
import { TreeCrumbs } from "./TreeCrumbs";
import { DecidedProvider } from "./TreeDecided";
import { TreeList } from "./TreeList";
import { TreeRefreshLine } from "./TreeRefreshLine";
import {
  depthStyle,
  READING_PAPER,
  ROW_GRID,
  ROW_SPACE,
  type RowHands,
  rowDomId,
  TREE_STEPS,
  TreeRowItem,
} from "./TreeRow";
import { TreeTitlesProvider, useTreeTitles } from "./tree-names";
import { rowReference } from "./tree-reference";
import { GRAPH_WORDS, TREE_WORDS } from "./tree-words";
import { crumbWords } from "./tree-zoom";
import { treeReadError } from "./useConversationTree";
import { useIssueGraph } from "./useIssueGraph";
import { readingBindings, type TreeKeys, useTreeKeys } from "./useTreeKeys";
import { useTreePlace } from "./useTreePlace";

const MORE_ATTRIBUTE = "data-graph-more";

const EARLIER_WORDS = { ...LIST_MORE_WORDS, show_more: GRAPH_WORDS.earlier };

const NO_LINES: readonly never[] = [];
const NO_MENU: readonly never[] = [];
const NO_SERVES: readonly never[] = [];
const NONE: ReadonlySet<string> = new Set();

const nothing = () => {};

const READS_ONLY: Pick<
  TreeKeys,
  | "acts"
  | "editing"
  | "enter"
  | "leave"
  | "maySettle"
  | "mayWrite"
  | "moveRow"
  | "next"
  | "openUnder"
  | "option"
  | "startEdit"
  | "unsaved"
> = {
  acts: { accept: nothing, reject: nothing, say: nothing, undo: nothing, undoSteps: [] },
  editing: false,
  enter: nothing,
  leave: nothing,
  maySettle: false,
  mayWrite: false,
  moveRow: nothing,
  next: nothing,
  openUnder: nothing,
  option: () => false,
  startEdit: nothing,
  unsaved: NONE,
};

function rowOfNode(tree: AssembledTree, node: string | null): string | null {
  if (node === null) return null;
  return tree.order.find((id) => tree.rows.get(id)?.node.id === node) ?? null;
}

function standsIn(tree: AssembledTree, zoom: string | null, id: string | null): id is string {
  if (id === null || !tree.rows.has(id)) return false;
  if (zoom === null) return true;
  for (let at: string | null | undefined = id; at != null; at = tree.rows.get(at)?.parent) {
    if (at === zoom) return true;
  }
  return false;
}

export default function GraphTab({
  issueKey,
  route,
  search,
  visible,
}: {
  readonly issueKey: string;
  readonly route: IssueRoute;
  readonly search: string;
  readonly visible: boolean;
}): ReactNode {
  const navigate = useNavigate();
  return (
    <KeptPanel aria-label={GRAPH_WORDS.label} id="issue-graph-panel" shown={visible}>
      <GraphOutline
        issueKey={issueKey}
        node={route.kind === "graph" ? (route.node ?? null) : null}
        onZoom={(node) =>
          navigate({
            pathname: buildIssuePath({
              key: issueKey,
              kind: "graph",
              ...(node === undefined ? {} : { node }),
            }),
            search,
          })
        }
        visible={visible}
      />
    </KeptPanel>
  );
}

function GraphOutline({
  issueKey,
  node,
  onZoom,
  visible,
}: {
  readonly issueKey: string;
  readonly node: string | null;
  readonly onZoom: (node: string | undefined) => void;
  readonly visible: boolean;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey)).data;
  const read = useIssueGraph(issueKey, askInDocument(issueKey, asks, node), visible);
  const reader = useQuery(whoAmIQuery()).data?.login;
  const drawn = useMemo(
    () => withAnalyses(graphNodes(issueKey, read.nodes, read.conversation, asks), read.issueLenses),
    [asks, issueKey, read.conversation, read.issueLenses, read.nodes]
  );
  const blocks = useCheckBlocks(
    useMemo(() => checkIssues(issueKey, drawn), [drawn, issueKey]),
    visible
  );
  const nodes = useMemo(() => withResults(drawn, blocks), [blocks, drawn]);
  const titles = useTreeTitles(issueKey, nodes);
  const tree = useMemo(() => assembleTree(nodes, GRAPH_LOOK), [nodes]);
  const decided = useMemo(() => ({ hrefOf: (id: string) => `#${rowDomId(id)}`, tree }), [tree]);
  const zoom = useMemo(
    () => rowOfNode(tree, askOfBlock(issueKey, asks, node)),
    [asks, issueKey, node, tree]
  );
  const [list, setList] = useState<HTMLDivElement | null>(null);
  const [tab, setTab] = useState<HTMLDivElement | null>(null);
  const near = useNearCards(list, { attribute: ROW_ATTRIBUTE, root: null });
  useKeepTreePlace(tab);

  const now = useRef({ node, onZoom, tree, zoom });
  now.current = { node, onZoom, tree, zoom };
  const setZoom = useCallback((next: (before: string | null) => string | null) => {
    const { node: at, onZoom: open, tree: drawn, zoom: before } = now.current;
    const to = next(before);
    const id = to === null ? undefined : drawn.rows.get(to)?.node.id;
    if (to !== before && (id ?? null) !== at) open(id);
  }, []);
  const afterScroll = useRef(nothing);
  const place = useTreePlace({
    afterScroll,
    lines: NO_LINES,
    list,
    scrolledTo: () => false,
    setZoom,
    tab,
    tree,
    whole: issueKey,
    zoom,
  });
  const { focusRowSoon, folded, itemOf, items, select, selected, setSelected, showRow } = place;
  const { toggleFold, zoomTo } = place;
  const serves = useMemo(() => servedRowsOf(tree), [tree]);
  const lines = useMemo(
    () => graphLines(issueKey, tree, items, read.places, folded, place.zoomed),
    [folded, issueKey, items, place.zoomed, read.places, tree]
  );
  const shown = useMemo(
    () => lines.map((line) => ("item" in line ? line.item.id : line.more.id)),
    [lines]
  );

  const ready = visible && !read.loading;
  const landedAt = useRef<string | null | undefined>(undefined);
  useEffect(() => {
    if (!visible) landedAt.current = undefined;
    if (!ready || landedAt.current === zoom) return;
    const row = standsIn(tree, zoom, selected) ? selected : (zoom ?? tree.order[0]);
    if (row === undefined) return;
    landedAt.current = zoom;
    showRow(row);
  }, [ready, selected, showRow, tree, visible, zoom]);

  const opened = useRef<
    { above: string | undefined; before: ReadonlySet<string>; place: string } | undefined
  >(undefined);
  const openMore = (at: string) => {
    const above = shown[shown.indexOf(moreId(at)) - 1];
    opened.current = { above, before: new Set(tree.order), place: at };
    read.open(at);
  };
  useLayoutEffect(() => {
    const waits = opened.current;
    if (waits === undefined) return;
    const fresh = tree.order.filter((id) => !waits.before.has(id));
    const row =
      waits.place === EARLIER_COMMENTS
        ? fresh.filter((id) => tree.rows.get(id)?.parent === null).at(-1)
        : fresh[0];
    if (row === undefined && read.opening !== null) return;
    opened.current = undefined;
    const next = row ?? (read.places.has(waits.place) ? undefined : (waits.above ?? tree.order[0]));
    if (next !== undefined) select(next);
  }, [read.opening, read.places, select, tree]);

  const [menuRow, setMenuRow] = useState<string | null>(null);
  const [copied, setCopied] = useState<{ row: string; words: string } | null>(null);
  const copy = (row: TreeRow) => {
    const reference = rowReference(row.node, issueKey);
    if (reference === undefined) return;
    setCopied(null);
    void copyText(reference).then((done) =>
      setCopied({
        row: row.id,
        words: done ? TREE_WORDS.notes.copied : TREE_WORDS.notes.copyFailed,
      })
    );
  };
  const hands = useSteadyHands<RowHands>({
    act: nothing,
    closeMenu: (id) => {
      setMenuRow((open) => (open === id ? null : open));
      if (document.activeElement?.id !== rowDomId(id)) focusRowSoon(id);
    },
    draft: nothing,
    holdDatePicker: nothing,
    leave: nothing,
    menuAct: (id: string, act: BulletAct) => {
      setMenuRow(null);
      const row = tree.rows.get(id);
      if (row === undefined) return;
      select(id, false);
      if (act === "fold") toggleFold(id);
      else if (act === "zoom") zoomTo(id);
      else if (act === "copy") copy(row);
    },
    quote: nothing,
    show: showRow,
    stopAnswer: nothing,
  });
  const menuItemsFor = (row: TreeRow): readonly BulletItem[] => {
    const shut = folded.has(row.id);
    return [
      ...(row.children.length === 0
        ? []
        : [
            {
              act: "fold" as const,
              keys: shut ? "→" : "←",
              words: shut ? TREE_WORDS.menu.unfold : TREE_WORDS.menu.fold,
            },
          ]),
      ...(rowReference(row.node, issueKey) === undefined
        ? []
        : [{ act: "copy" as const, words: TREE_WORDS.menu.copy }]),
      { act: "zoom", keys: ".", words: TREE_WORDS.menu.zoom },
    ];
  };

  useTreeKeys(
    {
      ...READS_ONLY,
      folded,
      list,
      select,
      selected,
      show: showRow,
      shown,
      toggleFold,
      tree,
      zoom,
      zoomTo,
    },
    "graph",
    readingBindings
  );

  const onClick = (event: MouseEvent<HTMLDivElement>) => {
    const target = event.target;
    if (!(target instanceof Element)) return;
    const picked = target.closest("a[data-tree-select]")?.getAttribute("data-tree-select");
    if (picked != null) {
      event.preventDefault();
      showRow(picked);
      return;
    }
    const cited = target.closest("[data-dispatch-ref]")?.getAttribute("data-dispatch-ref");
    const route = parseDispatchReference(cited ?? "");
    const known = isTreeNodeRoute(route) ? tree.byAddress.get(nodeAddress(route)) : undefined;
    if (known !== undefined) {
      event.preventDefault();
      showRow(known);
      return;
    }
    const id = target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
    if (id == null) return;
    if (target.closest("[data-tree-bullet]") !== null) {
      setSelected(id);
      if (menuRow === id) hands.closeMenu(id);
      else setMenuRow(id);
      return;
    }
    if (target.closest("[data-fold-mark]") !== null) toggleFold(id);
    else if (target.closest("button, a") !== null) {
      setSelected(id);
      return;
    }
    select(id, false);
  };

  const onFocus = ({ target }: FocusEvent<HTMLDivElement>) => {
    const row = target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
    const id = row ?? lines.find((line) => "more" in line && rowDomId(line.more.id) === target.id);
    if (id === undefined) return;
    setSelected(typeof id === "string" ? id : "more" in id ? id.more.id : id.item.id);
  };

  if (read.error !== null) {
    return (
      <QueryError
        error={treeReadError(read.error)}
        message={GRAPH_WORDS.failed}
        onRetry={read.retry}
        retrying={read.retrying}
      />
    );
  }
  if (read.loading) return <LoadingLine>{GRAPH_WORDS.loading}</LoadingLine>;
  const tabStop = selected !== null && itemOf.has(selected) ? selected : items[0]?.id;
  const drawMore = ({ depth, id, left, place: at }: GraphMore) => (
    <div className={`${ROW_GRID} ${ROW_SPACE} pr-2`} key={id} role="none" style={depthStyle(depth)}>
      <div className="col-start-3 min-w-0">
        <ListMoreControl
          marks={{ [MORE_ATTRIBUTE]: at, id: rowDomId(id) }}
          more={{
            held: read.opening === at,
            left,
            onMore: () => openMore(at),
            words: at === EARLIER_COMMENTS ? EARLIER_WORDS : LIST_MORE_WORDS,
          }}
        />
      </div>
    </div>
  );
  return (
    <NoTooltips>
      <DecidedProvider value={decided}>
        <TreeTitlesProvider titles={titles}>
          <div className="@container/tab" data-testid="graph-tab" ref={setTab}>
            <div className={TREE_STEPS}>
              <div className={`@container/tree min-w-0 ${READING_PAPER}`}>
                <div className="py-3 @min-[300px]/tab:px-2 @min-[600px]/tab:px-4">
                  {place.crumbs.length === 0 || zoom === null ? null : (
                    <TreeCrumbs
                      here={crumbWords(tree, zoom)}
                      key={zoom}
                      onZoom={zoomTo}
                      trail={place.crumbs}
                    />
                  )}
                  {read.absent ? (
                    <p className="pb-2 text-sm text-page-muted" data-graph-absent="" role="status">
                      {GRAPH_WORDS.absent}
                    </p>
                  ) : null}
                  <TreeRefreshLine
                    error={read.refreshError}
                    onRetry={read.retry}
                    retrying={read.retrying}
                  />
                  {lines.length === 0 ? (
                    <p className="text-sm text-page-muted">{GRAPH_WORDS.empty}</p>
                  ) : null}
                  <TreeList
                    label={GRAPH_WORDS.label}
                    onClick={onClick}
                    onFocus={onFocus}
                    ref={setList}
                  >
                    {lines.map((line) => {
                      if ("more" in line) return drawMore(line.more);
                      const { depth, id, parent } = line.item;
                      const row = tree.rows.get(id);
                      if (row === undefined) return null;
                      return (
                        <TreeRowItem
                          answering={false}
                          asked={askedBy(row, reader)}
                          depth={depth}
                          draft=""
                          editing={false}
                          folded={folded.has(id)}
                          hands={hands}
                          here={undefined}
                          issueKey={issueKey}
                          key={id}
                          maySettle={false}
                          mayWrite={false}
                          menuItems={menuRow === id ? menuItemsFor(row) : NO_MENU}
                          menuOpen={menuRow === id}
                          near={near}
                          note={
                            copied?.row === id && copied.words === TREE_WORDS.notes.copyFailed
                              ? copied.words
                              : undefined
                          }
                          parentNode={parent}
                          pending={false}
                          position={place.places.position.get(id) ?? 1}
                          row={row}
                          selected={selected === id}
                          serves={serves.get(id) ?? NO_SERVES}
                          siblings={place.places.siblings.get(parent)?.length ?? 1}
                          tabStop={tabStop === id}
                        />
                      );
                    })}
                  </TreeList>
                </div>
              </div>
            </div>
            <span className="sr-only" data-tree-copied="" role="status">
              {copied?.words === TREE_WORDS.notes.copied ? copied.words : ""}
            </span>
          </div>
        </TreeTitlesProvider>
      </DecidedProvider>
    </NoTooltips>
  );
}
