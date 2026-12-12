import {
  closestCenter,
  DndContext,
  type DragEndEvent,
  getClientRect,
  type Modifier,
} from "@dnd-kit/core";
import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { hashKey, type QueryKey, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  createElement,
  type Dispatch,
  Fragment,
  type ReactNode,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { issueProject } from "../../lib/issue-key";
import {
  type MoveResult,
  type RankMoveAdapter,
  type RankMovePlan,
  useRankMove,
} from "../issue/rank-moves";
import { useDragSensors, useDropClickGuard } from "../project/drag-gesture";
import { ISSUE_ROW_ATTRIBUTE } from "../project/issues-table-model";
import { closeRefPreview } from "../refs/RefPreview";
import { useKeymap } from "../shell/keymap";
import type { PlaceRect } from "../shell/ViewportAnchor";
import { issuesListQueryKey, type ListAddress, listParameters } from "./list-declaration";
import { ISSUES_KEYS } from "./list-keys";
import { type ListIssue, listGroupValue } from "./list-order";
import type { ListPage } from "./list-pages";

type Pages = readonly { readonly key: QueryKey; readonly page: ListPage }[];
interface RankWriter {
  move(key: string, plan: RankMovePlan<Pages>, onPlaced?: () => void): Promise<MoveResult>;
}
type Placement = (rows: readonly ListIssue[], from: number) => number;

/** What a move of the row holding the focus follows: the row, the element that held the focus,
 *  the index among the rows held it was placed at, and whether it was revealed there. */
interface Follow {
  readonly at: number;
  readonly from: Element | null;
  readonly key: string;
  revealed: boolean;
}

/** The list's rank controls and their shared cache adapter. */
export interface ListMoves {
  readonly adapter: RankMoveAdapter<Pages>;
  readonly announcement: string;
  readonly enabled: boolean;
  readonly error: string | undefined;
  readonly identity: string;
  readonly onDragEnd: (event: DragEndEvent) => void;
  readonly projects: readonly string[];
  readonly root: RefObject<HTMLElement | null>;
  readonly rows: readonly ListIssue[];
  readonly setError: Dispatch<SetStateAction<string | undefined>>;
  readonly writers: RefObject<Map<string, RankWriter>>;
}

/** One move changes only the pages between its old and new places. Page sizes, totals and the
 *  server's visibility answer stay intact; no row outside the shown, filtered pages is a neighbour. */
function placeInPages(pages: Pages, key: string, placement: Placement, address: ListAddress) {
  const rows = pages.flatMap(({ page }) => page.items ?? []);
  const from = rows.findIndex((row) => row.key === key);
  if (from === -1 || address.sort !== "rank") return undefined;
  const to = placement(rows, from);
  const issue = rows[from]!;
  const target = rows[to];
  if (
    target === undefined ||
    to === from ||
    listGroupValue(issue, address.group) !== listGroupValue(target, address.group)
  ) {
    return undefined;
  }
  rows.splice(from, 1);
  rows.splice(to, 0, issue);
  const after = rows[to - 1];
  const before = rows[to + 1];
  const sameGroup = (row: ListIssue) =>
    listGroupValue(row, address.group) === listGroupValue(issue, address.group);
  const input = {
    rank: {
      ...(after !== undefined && sameGroup(after) ? { after: after.key } : {}),
      ...(before !== undefined && sameGroup(before) ? { before: before.key } : {}),
    },
  };
  const firstChanged = Math.min(from, to);
  const lastChanged = Math.max(from, to);
  let end = 0;
  return {
    input,
    rows: pages.map((entry) => {
      const start = end;
      end += entry.page.items?.length ?? 0;
      if (end <= firstChanged || start > lastChanged) return entry;
      const items = rows.slice(start, end);
      return items.every((row, index) => row === entry.page.items?.[index])
        ? entry
        : { ...entry, page: { ...entry.page, items, rankPlacement: true as const } };
    }),
  };
}

/** The list's adapter and keys, shared by its project-specific rank writers. Each writer uses
 *  the moved issue's project key, so that project's board waits too. A second press keeps its
 *  issue and direction, waits for the first answer and page reads, then plans from those rows.
 *  The first placement happens in the press itself, before any asynchronous work. A move of the
 *  row that holds the focus asks `reveal` for that row once `rows` hold it where it was placed,
 *  so the line it is shown at is its new one, and the focus follows it there. */
export function useListMoves(
  address: ListAddress,
  rows: readonly ListIssue[],
  root: RefObject<HTMLElement | null>,
  reveal: (key: string) => void
): ListMoves {
  const client = useQueryClient();
  const identity = hashKey(issuesListQueryKey(address, 0).slice(0, 2));
  const writers = useRef(new Map<string, RankWriter>());
  const pending = useRef<Promise<void> | undefined>(undefined);
  const changed = useRef<readonly QueryKey[]>([]);
  const follow = useRef<Follow | undefined>(undefined);
  const [error, setError] = useState<string>();
  const [announcement, setAnnouncement] = useState("");
  const enabled = address.sort === "rank";
  const projects = useMemo(() => [...new Set(rows.map((row) => issueProject(row.key)))], [rows]);
  const adapter = useMemo<RankMoveAdapter<Pages>>(
    () => ({
      // The observed pages in chain order: by place (`issuesListQueryKey`), since every answer's
      // offset is 0.
      read: () =>
        client
          .getQueriesData<ListPage>({
            queryKey: ["issues-list", listParameters(address)],
            type: "active",
          })
          .flatMap(([key, page]) => (page === undefined ? [] : [{ key, page }]))
          .sort((left, right) => Number(left.key[2]) - Number(right.key[2])),
      cancel: () => {
        for (const queryKey of changed.current) {
          void client.cancelQueries({ queryKey, exact: true });
        }
      },
      write: (pages) => {
        for (const { key, page } of pages) {
          if (client.getQueryData(key) !== page) client.setQueryData(key, page);
        }
      },
      refetch: async () => {
        const keys = changed.current;
        changed.current = [];
        await Promise.all(
          keys.map((queryKey) =>
            client.invalidateQueries({ queryKey, exact: true }, { cancelRefetch: false })
          )
        );
      },
    }),
    [address, client]
  );
  const move = (key: string, placement: Placement): Promise<void> => {
    if (!enabled) return Promise.resolve();
    const run = async () => {
      const writer = writers.current.get(issueProject(key));
      if (writer === undefined) return;
      let followed: Follow | undefined;
      const result = await writer.move(
        key,
        (pages) => {
          const moved = placeInPages(pages, key, placement, address);
          if (moved === undefined) return undefined;
          changed.current = moved.rows.flatMap((entry, index) =>
            entry === pages[index] ? [] : [entry.key]
          );
          return moved;
        },
        () => {
          const placed = adapter.read()?.flatMap(({ page }) => page.items ?? []) ?? [];
          const position = placed.findIndex((row) => row.key === key);
          setAnnouncement(`${key} → position ${position + 1} of ${placed.length}`);
          const from = document.activeElement;
          if (
            from?.closest(`[${ISSUE_ROW_ATTRIBUTE}]`)?.getAttribute(ISSUE_ROW_ATTRIBUTE) === key
          ) {
            followed = { at: position, from, key, revealed: false };
            follow.current = followed;
          }
        }
      );
      if (result.landed) setError(undefined);
      // A move rolled back leaves the row where it was: nothing follows it to a place it left.
      else if (follow.current === followed) follow.current = undefined;
    };
    const turn = pending.current === undefined ? run() : pending.current.then(run);
    pending.current = turn;
    void turn.finally(() => {
      if (pending.current === turn) pending.current = undefined;
    });
    return turn;
  };
  const focused = () => {
    const row = document.activeElement?.closest(`[${ISSUE_ROW_ATTRIBUTE}]`);
    return row !== null && row !== undefined && root.current?.contains(row)
      ? row.getAttribute(ISSUE_ROW_ATTRIBUTE)
      : null;
  };
  useKeymap(
    "issues",
    (
      [
        [-1, ISSUES_KEYS.moveUp],
        [1, ISSUES_KEYS.moveDown],
      ] as const
    ).map(([direction, binding]) => ({
      ...binding,
      when: () => enabled && focused() !== null,
      run: () => {
        const key = focused();
        if (key !== null) void move(key, (_rows, from) => from + direction);
      },
    }))
  );
  // The rows hold the placement: the row stands at its new line, which `reveal` scrolls to once,
  // and the focus follows the row once it is drawn. The cache's observers hear of the placement
  // a task after the press, so a render before then, of the announcement, still holds the rows
  // as they were, and waits. A reader who moved the focus elsewhere meanwhile keeps it, and
  // nothing is revealed for them.
  useLayoutEffect(() => {
    const target = follow.current;
    if (target === undefined) return;
    const active = document.activeElement;
    if (active !== target.from && active !== document.body) {
      follow.current = undefined;
      return;
    }
    if (rows.findIndex((row) => row.key === target.key) !== target.at) return;
    if (!target.revealed) {
      target.revealed = true;
      reveal(target.key);
    }
    const row = root.current?.querySelector<HTMLElement>(
      `[${ISSUE_ROW_ATTRIBUTE}="${CSS.escape(target.key)}"]`
    );
    if (row !== undefined && row !== null) {
      follow.current = undefined;
      if (!row.contains(active)) row.focus({ preventScroll: true });
    }
  });
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    if (over === null) return;
    void move(String(active.id), (held) => held.findIndex((row) => row.key === String(over.id)));
  };
  return {
    adapter,
    announcement,
    enabled,
    error,
    identity,
    onDragEnd,
    projects,
    root,
    rows,
    setError,
    writers,
  };
}

/** A hook per project, not per drawn row: windowing a moved row out cannot lose its write or
 *  refusal. All projects use the same listing scope; their mutation keys remain project-specific. */
function ProjectMoves({ moves, project }: { moves: ListMoves; project: string }): ReactNode {
  const rank = useRankMove(project, moves.adapter, {
    label: ({ key }) => `${key} moved in the Issues list`,
    scope: `issues-list:${moves.identity}`,
  });
  const { writers, setError } = moves;
  useLayoutEffect(() => {
    writers.current.set(project, rank);
    return () => {
      writers.current.delete(project);
    };
  }, [project, rank, writers]);
  useEffect(() => {
    if (rank.error !== undefined) setError(rank.error);
  }, [rank.error, setError]);
  return null;
}

/** A list row changes only its vertical place, never the table's width. */
const verticalMove: Modifier = ({ transform }) => ({ ...transform, x: 0 });

/** The board's mouse and touch sensors over the shared table rows. The whole row activates a
 *  drag, so its age is a grip too; no button role replaces the row or encloses its links. */
export function ListMoveRows({
  children,
  moves,
}: {
  children: ReactNode;
  moves: ListMoves;
}): ReactNode {
  const sensors = useDragSensors();
  const keys = useMemo(() => moves.rows.map((row) => row.key), [moves.rows]);
  const markDropClick = useDropClickGuard(moves.root);
  return createElement(
    Fragment,
    null,
    moves.projects.map((project) => createElement(ProjectMoves, { key: project, moves, project })),
    createElement(
      DndContext,
      {
        autoScroll: { threshold: { x: 0, y: 0.2 } },
        collisionDetection: closestCenter,
        modifiers: [verticalMove],
        onDragCancel: markDropClick,
        onDragEnd: (event) => {
          markDropClick();
          moves.onDragEnd(event);
        },
        onDragStart: () => {
          markDropClick();
          closeRefPreview();
        },
        sensors,
      },
      createElement(SortableContext, {
        children,
        items: keys,
        strategy: verticalListSortingStrategy,
      })
    )
  );
}

/** The attribute that marks a sortable row, valued with the issue it moves (`SortableListRow`). */
const DRAG_HANDLE = "data-list-drag-handle";

/** A sortable table row keeps its native role, tab stop and measurement. */
export function SortableListRow({
  children,
  issueKey,
  measure,
}: {
  children: (drag: ComponentProps<"tr">) => ReactNode;
  issueKey: string;
  measure: (element: Element | null) => void;
}): ReactNode {
  const { attributes, listeners, setActivatorNodeRef, setNodeRef, transform, transition } =
    useSortable({
      attributes: { role: "row", roleDescription: "sortable issue", tabIndex: -1 },
      id: issueKey,
    });
  const ref = useCallback(
    (element: HTMLTableRowElement | null) => {
      measure(element);
      setNodeRef(element);
      setActivatorNodeRef(element);
    },
    [measure, setActivatorNodeRef, setNodeRef]
  );
  const drag = {
    ...attributes,
    ...listeners,
    ref,
    [DRAG_HANDLE]: issueKey,
    style: {
      transform:
        transform === null ? undefined : `translate3d(${transform.x}px, ${transform.y}px, 0)`,
      transition,
    },
  };
  return children(drag);
}

/**
 * Where `element` stands in the list's layout, for the anchor that keeps the reader's place
 * (`DataTable`'s `placeRect`): its bounding rectangle, less the translation its sortable row
 * (`SortableListRow`) is painted by, where it is that row or inside one. A drag translates the
 * row it carries and the rows it moves aside, which moves no row in the layout, so the reader's
 * place holds through it, while a row that grows still moves the rows after it. What is taken
 * off is the row's computed transform (`getClientRect`), which a transition reads at the value
 * it paints now, not the one the drag aims at. `getClientRect` undoes an element's own transform
 * and never an ancestor's, so an element inside the row is moved back by as far as the row is
 * painted from where it is laid out. The rows translate and never scale, so the height is the
 * painted one. An element outside every sortable row is measured as painted.
 */
export function sortableRowPlace(element: Element): PlaceRect {
  const row = element.closest(`[${DRAG_HANDLE}]`);
  if (row === null) return element.getBoundingClientRect();
  const laid = getClientRect(row, { ignoreTransform: true });
  if (row === element) return laid;
  const painted = element.getBoundingClientRect();
  const by = row.getBoundingClientRect().top - laid.top;
  return { bottom: painted.bottom - by, height: painted.height, top: painted.top - by };
}
