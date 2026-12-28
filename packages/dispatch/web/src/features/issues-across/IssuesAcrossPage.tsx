import { useInfiniteQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo } from "react";

import { api } from "../../api/client";
import type { Json200, Op } from "../../api/paths";
import type { IssueSummary } from "../../api/types";
import {
  DataTable,
  type DataTableNames,
  type DataTableState,
  useDataTable,
} from "../../components/DataTable";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { IssueRow } from "../../components/list/IssueRow";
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
} from "../project/issues-table-model";
import { useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssuesAcrossControls } from "./IssuesAcrossControls";
import { useIssuesAcrossPreview } from "./IssuesAcrossPreference";
import { acrossParams, useIssuesAcrossAddress } from "./issues-across-address";

type IssuesAnswer = Json200<Op<"/api/v2/issues", "get">>;
type IssuesPage = IssuesAnswer & { readonly total: number };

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
const ignoreTableChange = () => {};

function countedPage(page: IssuesAnswer): IssuesPage {
  if (page.total === null) {
    throw new Error(
      "the Issues list's page answered no total, which only a changed_after read may"
    );
  }
  return { ...page, total: page.total };
}

function nextIssuesOffset(page: IssuesPage): number | undefined {
  const shown = (page.items ?? []).length;
  const next = page.offset + shown;
  return shown === 0 || next >= page.total ? undefined : next;
}

function IssuesAcrossTable({
  issues,
  hasMore,
  loadingMore,
  moreError,
  onLoadMore,
  openOnly,
  total,
  viewKey,
}: {
  issues: readonly IssueSummary[];
  hasMore: boolean;
  loadingMore: boolean;
  moreError: Error | undefined;
  onLoadMore: () => void;
  openOnly: boolean;
  total: number;
  viewKey: string;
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
    viewKey,
  });
  const lastDrawn = model.virtualizer.getVirtualItems().at(-1)?.index;
  useEffect(() => {
    if (
      hasMore &&
      !loadingMore &&
      moreError === undefined &&
      lastDrawn !== undefined &&
      lastDrawn >= rows.length - NEAR_END_ROWS
    ) {
      onLoadMore();
    }
  }, [hasMore, lastDrawn, loadingMore, moreError, onLoadMore, rows.length]);
  const issueNoun = openOnly ? "open issue" : "issue";

  return (
    <AllInContext.Provider value={issues.length === total}>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total ? `Showing ${issues.length} of ` : ""}
          {total} {issueNoun}
          {total === 1 ? "" : "s"} in board order.
        </p>
      </div>
      <DataTable
        empty={openOnly ? "No open issues." : "No matching issues."}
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
            allIn={issues.length === total}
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
  const [address, changeAddress] = useIssuesAcrossAddress();
  const params = useMemo(() => acrossParams(address), [address]);
  const openOnly = params.open === true;
  const issues = useInfiniteQuery({
    getNextPageParam: nextIssuesOffset,
    initialPageParam: 0,
    queryKey: ["issues-across", "open-rank", params],
    queryFn: async ({ pageParam, signal }) =>
      countedPage(
        await api.get(
          "/api/v2/issues",
          {},
          { limit: PAGE_SIZE, offset: pageParam, ...params },
          { signal }
        )
      ),
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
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
      <IssuesAcrossControls address={address} change={changeAddress} />
      {issues.isError && total === undefined ? (
        <QueryError
          error={issues.error}
          message={openOnly ? "Could not load open issues." : "Could not load issues."}
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : total === undefined ? (
        <LoadingSkeleton label={openOnly ? "Loading open issues" : "Loading issues"} />
      ) : (
        <IssuesAcrossTable
          hasMore={issues.hasNextPage}
          issues={rows}
          loadingMore={issues.isFetchingNextPage}
          moreError={issues.isFetchNextPageError ? issues.error : undefined}
          onLoadMore={loadMore}
          openOnly={openOnly}
          total={total}
          viewKey={JSON.stringify(params)}
        />
      )}
    </section>
  );
}

export function IssuesAcrossPage(): ReactNode {
  const [shown] = useIssuesAcrossPreview();
  return shown ? <IssuesAcross /> : <NotFoundPage />;
}
