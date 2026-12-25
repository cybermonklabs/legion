import { useInfiniteQuery } from "@tanstack/react-query";
import type { CellContext } from "@tanstack/react-table";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
} from "react";

import { api } from "../../api/client";
import type { Json200, Op } from "../../api/paths";
import type { IssueSummary } from "../../api/types";
import {
  DataTable,
  type DataTableNames,
  type DataTableState,
  flexRender,
  useDataTable,
} from "../../components/DataTable";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { ShowMore } from "../../components/ShowMore";
import { useTableLayout } from "../../components/table-layout";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  AllInContext,
  issueTableLayout,
  useIssueTableColumns,
} from "../project/issues-table-columns";
import {
  ALL_ROWS,
  buildItems,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
  type Item,
} from "../project/issues-table-model";
import { IssueRow } from "../project/issues-table-rows";
import { useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { InheritedRank } from "./InheritedRank";
import { useIssuesAcrossPreview } from "./IssuesAcrossPreference";
import { type IssueRanks, useIssuesAcrossRank } from "./issues-across-rank";

type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;

const PAGE_SIZE = 100;
const NEAR_END_ROWS = 20;
const COLUMNS = ["status", "key", "title", "project", "labels", "claim", "created"] as const;
const COLUMN_LAYOUT = issueTableLayout(["project"], COLUMNS, {}, 0, ["key"]);
const TABLE_NAMES: DataTableNames = {
  groupAttribute: ISSUE_GROUP_ATTRIBUTE,
  keymap: {
    next: { id: "list-next", keys: "j", label: "Next issue" },
    open: { id: "list-open", keys: "o", label: "Open issue" },
    openOnEnter: { id: "list-open-enter", keys: "Enter", label: "Open the focused issue" },
    previous: { id: "list-previous", keys: "k", label: "Previous issue" },
    scope: "project",
  },
  linkAttribute: ISSUE_LINK_ATTRIBUTE,
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
};
const TABLE_STATE: DataTableState = {
  columnFilters: [],
  globalFilter: "",
  grouping: [],
  pagination: { pageIndex: 0, pageSize: ALL_ROWS },
  sorting: [],
};
const SHOWN_COLUMNS = new Set<string>(COLUMNS);
const NO_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_MOVES: ReadonlySet<string> = new Set();
const RankContext = createContext<IssueRanks | undefined>(undefined);
const ignoreTableChange = () => {};

function nextIssuesOffset(page: IssuesPage): number | undefined {
  const shown = (page.items ?? []).length;
  const next = page.offset + shown;
  return shown === 0 || next >= page.total ? undefined : next;
}

function IssueRankMark({ issueKey }: { issueKey: string }): ReactNode {
  const rank = useContext(RankContext);
  return <InheritedRank entry={rank?.entries.get(issueKey)} loans={rank?.loans.get(issueKey)} />;
}

function IssuesAcrossTable({
  issues,
  hasMore,
  loadingMore,
  moreError,
  onLoadMore,
  total,
}: {
  issues: readonly IssueSummary[];
  hasMore: boolean;
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => void;
  total: number;
}): ReactNode {
  useKeymapScope("project");
  const layout = useTableLayout("dispatch-issues-across", COLUMN_LAYOUT);
  const allColumns = useIssueTableColumns(
    undefined,
    layout.responsive.compact,
    ignoreTableChange,
    COLUMN_LAYOUT,
    {}
  );
  const columns = useMemo(
    () =>
      allColumns
        .filter(({ id }) => id !== undefined && SHOWN_COLUMNS.has(id))
        .map((column) => ({
          ...column,
          ...(column.id === "title" && {
            cell: (cell: CellContext<Item, unknown>) => (
              <>
                {flexRender(column.cell, cell)}
                <IssueRankMark issueKey={cell.row.id} />
              </>
            ),
          }),
          enableColumnFilter: false,
          enableGrouping: false,
          enableSorting: false,
        })),
    [allColumns]
  );
  const rows = useMemo(() => buildItems(issues, (actor) => actor.id), [issues]);
  const model = useDataTable({
    columns,
    getRowId: (row) => row.issue.key,
    layout,
    names: TABLE_NAMES,
    onColumnFiltersChange: ignoreTableChange,
    onGlobalFilterChange: ignoreTableChange,
    onGroupingChange: ignoreTableChange,
    onPaginationChange: ignoreTableChange,
    onSortingChange: ignoreTableChange,
    rows,
    state: TABLE_STATE,
    viewKey: "open-rank",
  });
  const { scrollRef } = layout;
  const { virtualizer } = model;
  const lastDrawn = virtualizer.getVirtualItems().at(-1)?.index;
  const nearEnd = useRef<(drawn: number) => void>(() => {});
  nearEnd.current = (drawn) => {
    if (
      hasMore &&
      !loadingMore &&
      moreError === undefined &&
      drawn >= rows.length - NEAR_END_ROWS
    ) {
      onLoadMore();
    }
  };
  const firstDrawSeen = useRef(false);
  useEffect(() => {
    if (firstDrawSeen.current || lastDrawn === undefined) return;
    firstDrawSeen.current = true;
    nearEnd.current(lastDrawn);
  }, [lastDrawn]);
  useEffect(() => {
    const scroller = scrollRef.current;
    if (scroller === null) return;
    const page = scroller.ownerDocument;
    let drawnBefore: number | undefined;
    let frame: number | undefined;
    const check = () => {
      frame = undefined;
      const drawn = virtualizer.getVirtualItems().at(-1)?.index;
      if (drawn !== undefined && (drawnBefore === undefined || drawn > drawnBefore)) {
        nearEnd.current(drawn);
      }
    };
    const beforeTheVirtualizer = (event: Event) => {
      if (event.target !== scroller || frame !== undefined) return;
      drawnBefore = virtualizer.getVirtualItems().at(-1)?.index;
      frame = requestAnimationFrame(check);
    };
    page.addEventListener("scroll", beforeTheVirtualizer, { capture: true, passive: true });
    return () => {
      page.removeEventListener("scroll", beforeTheVirtualizer, { capture: true });
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [scrollRef, virtualizer]);

  return (
    <AllInContext.Provider value={issues.length === total}>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total ? `Showing ${issues.length} of ` : ""}
          {total} {total === 1 ? "open issue" : "open issues"} in board order.
        </p>
      </div>
      <DataTable
        empty="No open issues."
        fillColumn="title"
        filterCounts={NO_COUNTS}
        label="Issues across projects"
        model={model}
        noun={{
          group: { one: "group", many: "groups" },
          line: { one: "row", many: "rows" },
          many: "issues",
          one: "issue",
        }}
        onOpenFilterChange={ignoreTableChange}
        openFilter={undefined}
        renderGroup={() => null}
        renderRow={({ index, measure, row }) => (
          <IssueRow
            busy={false}
            index={index}
            measure={measure}
            moved={NO_MOVES}
            onStartNext={undefined}
            row={row}
          />
        )}
        scrollTestId="issues-across-scroll"
      />
      {moreError === undefined ? (
        <ShowMore fetching={loadingMore} hasMore={hasMore} onFetch={onLoadMore} />
      ) : (
        <QueryError
          error={moreError}
          message="Could not load more issues."
          onRetry={onLoadMore}
          retrying={loadingMore}
        />
      )}
    </AllInContext.Provider>
  );
}

function IssuesAcross(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const issues = useInfiniteQuery({
    getNextPageParam: nextIssuesOffset,
    initialPageParam: 0,
    queryKey: ["issues-across", "open-rank"],
    queryFn: ({ pageParam }) =>
      api.get(
        "/api/v2/issues",
        {},
        { limit: PAGE_SIZE, offset: pageParam, open: true, sort: "rank" }
      ),
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const rank = useIssuesAcrossRank(issues.data?.pages ?? []);
  const { fetchNextPage } = issues;
  const loadMore = useCallback(() => void fetchNextPage({ cancelRefetch: false }), [fetchNextPage]);
  const rows = useMemo(() => {
    const byKey = new Map<string, IssueSummary>();
    for (const page of issues.data?.pages ?? []) {
      for (const issue of page.items ?? []) byKey.set(issue.key, issue);
    }
    return [...byKey.values()];
  }, [issues.data]);
  const total = issues.data?.pages.at(-1)?.total;

  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>Issues</h1>
      </header>
      {issues.isError && total === undefined ? (
        <QueryError
          error={issues.error}
          message="Could not load open issues."
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <RankContext.Provider value={rank}>
          <IssuesAcrossTable
            hasMore={issues.hasNextPage}
            issues={rows}
            loadingMore={issues.isFetchingNextPage}
            moreError={issues.isFetchNextPageError ? issues.error : undefined}
            onLoadMore={loadMore}
            total={total}
          />
        </RankContext.Provider>
      )}
    </section>
  );
}

export function IssuesAcrossPage(): ReactNode {
  const [shown] = useIssuesAcrossPreview();
  return shown ? <IssuesAcross /> : <NotFoundPage />;
}
