import { EmptyState } from "@legion/design/compositions";
import { Collapsible } from "@legion/design/ui";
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

import { QueryError } from "../../components/QueryError";
import { useNearCards } from "../../lib/near-cards";
import { whatScrolls } from "../doc/readers-place";
import {
  assembleTree,
  firstLine,
  isProposalKind,
  rootOf,
  type TreeRow,
  treeMap,
  visibleRows,
} from "./assemble";
import { TreeMap } from "./TreeMap";
import { ROW_ATTRIBUTE, type RowAct, type RowHands, rowDomId, TreeRowItem } from "./TreeRow";
import { TREE_WORDS } from "./tree-words";
import { useConversationTree } from "./useConversationTree";
import { type EditSession, useNodeActs } from "./useNodeActs";
import { useTreeKeys } from "./useTreeKeys";

export const SAVE_PAUSE_MS = 1000;

const NODE_LINK = /^dispatch:\/\/(requirement|check)\/([^/?#\s]+)$/;

interface Editing {
  readonly row: string;
  readonly draft: string;
}

function placeOf(element: HTMLElement | null): number | undefined {
  return element === null ? undefined : element.getBoundingClientRect().top;
}

export default function ConversationTreeTab({
  issueKey,
  isClosed,
  visible = true,
}: {
  readonly issueKey: string;
  readonly isClosed: boolean;
  readonly visible?: boolean;
}): ReactNode {
  const read = useConversationTree(issueKey, visible);
  const maySettle = !isClosed && read.first?.may_settle === true;
  const mayWrite = !isClosed && read.first?.may_write === true;
  const treeNow = useRef(assembleTree([]));
  const acts = useNodeActs({ issueKey, treeNow });
  const { forgetKept, kept } = acts;
  const tree = useMemo(() => assembleTree(read.nodes, kept), [kept, read.nodes]);
  treeNow.current = tree;
  const [selected, setSelected] = useState<string | null>(null);
  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const [editing, setEditing] = useState<Editing | null>(null);
  const sessions = useRef(new Map<string, EditSession>());
  const pause = useRef<number | undefined>(undefined);
  const editingNow = useRef(editing);
  editingNow.current = editing;
  const [list, setList] = useState<HTMLDivElement | null>(null);
  const near = useNearCards(list, { attribute: ROW_ATTRIBUTE, root: null });

  useEffect(() => {
    const back = read.nodes
      .filter((node) => node.state !== "gone")
      .map((node) => `${node.kind}/${node.id}`)
      .filter((id) => {
        const copy = kept.get(id);
        return copy !== undefined && copy.node.state !== "gone";
      });
    forgetKept(back);
  }, [forgetKept, kept, read.nodes]);

  const shown = useMemo(() => visibleRows(tree, folded), [folded, tree]);
  const entries = useMemo(() => treeMap(tree, maySettle), [maySettle, tree]);

  const anchor = useRef<{ id: string; top: number } | undefined>(undefined);
  if (list !== null) {
    const id =
      selected !== null && tree.rows.has(selected)
        ? selected
        : [...list.children]
            .find((child) => child.getBoundingClientRect().bottom > 0)
            ?.getAttribute(ROW_ATTRIBUTE);
    const top = id == null ? undefined : placeOf(document.getElementById(rowDomId(id)));
    anchor.current = id == null || top === undefined ? undefined : { id, top };
  }
  useLayoutEffect(() => {
    const before = anchor.current;
    if (before === undefined || list === null) return;
    const element = document.getElementById(rowDomId(before.id));
    const top = placeOf(element);
    if (element === null || top === undefined) return;
    const moved = top - before.top;
    if (Math.abs(moved) < 1) return;
    const scroller = whatScrolls(element);
    if (scroller === null) window.scrollBy(0, moved);
    else scroller.scrollTop += moved;
  }, [list, shown]);

  const focusRow = useCallback((id: string, scroll: boolean) => {
    const element = document.getElementById(rowDomId(id));
    if (element === null) return;
    element.focus({ preventScroll: true });
    if (scroll) element.scrollIntoView({ block: "nearest" });
  }, []);

  const select = useCallback(
    (id: string, scroll = true) => {
      setSelected(id);
      focusRow(id, scroll);
    },
    [focusRow]
  );

  const save = useCallback(
    (row: string, draft: string) => {
      const session = sessions.current.get(row);
      if (session === undefined || draft === session.sent || draft === session.refused) return;
      acts.save(session, draft);
    },
    [acts]
  );

  const startEdit = useCallback(
    (row: TreeRow) => {
      if (!mayWrite || !isProposalKind(row.kind) || row.address === undefined) return;
      if (row.state === "gone") return;
      sessions.current.set(row.id, {
        address: row.address,
        original: row.text,
        refused: undefined,
        revision: row.node.revision,
        row: row.id,
        saved: false,
        sent: row.text,
      });
      setSelected(row.id);
      setEditing({ draft: row.text, row: row.id });
    },
    [mayWrite]
  );

  const hands = useMemo<RowHands>(
    () => ({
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
        setEditing({ draft: text, row: id });
        window.clearTimeout(pause.current);
        pause.current = window.setTimeout(() => save(id, text), SAVE_PAUSE_MS);
      },
      leave: (id: string) => {
        window.clearTimeout(pause.current);
        const now = editingNow.current;
        if (now?.row !== id) return;
        save(id, now.draft);
        setEditing(null);
      },
    }),
    [acts, save, select, startEdit]
  );

  useEffect(() => () => window.clearTimeout(pause.current), []);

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

  useTreeKeys({
    acts,
    editing: editing !== null,
    folded,
    leave: () => {
      if (editing === null) return;
      hands.leave(editing.row);
      focusRow(editing.row, false);
    },
    list,
    maySettle,
    mayWrite,
    select,
    selected,
    shown,
    startEdit,
    toggleFold,
    tree,
  });

  const onClick = (event: MouseEvent<HTMLDivElement>) => {
    const target = event.target;
    if (!(target instanceof Element)) return;
    const link = target.closest<HTMLAnchorElement>("a[href]");
    const picked = link?.getAttribute("data-tree-select");
    if (picked != null) {
      event.preventDefault();
      select(picked);
      return;
    }
    const address = link?.getAttribute("href")?.match(NODE_LINK);
    if (address != null) {
      event.preventDefault();
      const id = tree.byAddress.get(`dispatch://${address[1]}/${address[2]}`);
      if (id !== undefined) select(id);
      return;
    }
    const rowElement = target.closest<HTMLElement>(`[${ROW_ATTRIBUTE}]`);
    const id = rowElement?.getAttribute(ROW_ATTRIBUTE);
    if (id == null) return;
    const mark = target.closest("[data-fold-mark]");
    if (mark !== null) toggleFold(id);
    if (target.closest("textarea, button, a") !== null) {
      setSelected(id);
      return;
    }
    select(id, false);
  };

  const onFocus = (event: FocusEvent<HTMLDivElement>) => {
    const id = event.target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
    if (id != null && id !== selected) setSelected(id);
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
  const tabStop = selected !== null && tree.rows.has(selected) ? selected : shown[0];
  const current = selected === null ? undefined : rootOf(tree, selected);
  const servesOf = (row: TreeRow) =>
    (row.node.serves ?? []).flatMap((address) => {
      const id = tree.byAddress.get(address);
      const served = id === undefined ? undefined : tree.rows.get(id);
      return served === undefined ? [] : [{ id: served.id, words: firstLine(served.text, 60) }];
    });
  const map = <TreeMap current={current} entries={entries} onPick={pick} />;
  return (
    <div className="@container/tab" data-testid="tree-tab">
      <div className="flex items-stretch [--tree-cap:3] [--tree-step:8px] @min-[400px]/tab:[--tree-cap:64] @min-[400px]/tab:[--tree-step:14px] @min-[600px]/tab:[--tree-step:22px]">
        {shown.length === 0 ? null : (
          <aside className="hidden w-[220px] shrink-0 border-r border-page-line bg-page-pane @min-[600px]/tab:block @min-[1000px]/tab:w-[280px]">
            <div className="sticky top-0 max-h-dvh overflow-y-auto px-3 py-3" data-tree-map-pane="">
              <h2 className="mb-2 px-2 text-xs font-semibold text-page-quiet">
                {TREE_WORDS.contents}
              </h2>
              {map}
            </div>
          </aside>
        )}
        <div className="@container/tree min-w-0 flex-1">
          <div className="mx-auto max-w-[880px] py-3 @min-[300px]/tab:px-2 @min-[600px]/tab:px-4">
            {shown.length === 0 ? (
              <EmptyState label={TREE_WORDS.emptyLabel} message={TREE_WORDS.empty} />
            ) : (
              <>
                <div className="mb-2 @min-[600px]/tab:hidden">
                  <Collapsible label={TREE_WORDS.contents}>{map}</Collapsible>
                </div>
                {/* biome-ignore lint/a11y/useKeyWithClickEvents: the tree's keys are the keymap's tree scope (useTreeKeys) */}
                <div
                  aria-label={TREE_WORDS.treeLabel}
                  onClick={onClick}
                  onFocus={onFocus}
                  ref={setList}
                  role="tree"
                >
                  {shown.map((id) => {
                    const row = tree.rows.get(id);
                    if (row === undefined) return null;
                    const siblings =
                      row.parent === null
                        ? tree.roots
                        : (tree.rows.get(row.parent)?.children ?? []);
                    return (
                      <TreeRowItem
                        draft={editing?.row === id ? editing.draft : ""}
                        editing={editing?.row === id}
                        folded={folded.has(id)}
                        hands={hands}
                        issueKey={issueKey}
                        key={id}
                        maySettle={maySettle}
                        mayWrite={mayWrite}
                        near={near}
                        note={acts.notes.get(id)}
                        pending={acts.pending.has(id)}
                        position={siblings.indexOf(id) + 1}
                        row={row}
                        selected={selected === id}
                        serves={row.kind === "check" ? servesOf(row) : NO_SERVES}
                        siblings={siblings.length}
                        tabStop={tabStop === id}
                      />
                    );
                  })}
                </div>
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}

const NO_SERVES: readonly never[] = [];
