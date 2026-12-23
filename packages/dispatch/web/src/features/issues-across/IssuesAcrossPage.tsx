import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { api } from "../../api/client";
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
import { useTableLayout } from "../../components/table-layout";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { issueTableLayout, useIssueTableColumns } from "../project/issues-table-columns";
import {
  buildItems,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
} from "../project/issues-table-model";
import { useKeymapScope } from "../shell/keymap";
import { useDocumentTitle } from "../shell/useDocumentTitle";

const PAGE_SIZE = 100;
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
  pagination: { pageIndex: 0, pageSize: PAGE_SIZE },
  sorting: [],
};
const SHOWN_COLUMNS = new Set<string>(COLUMNS);
const NO_COUNTS: ReadonlyMap<string, number> = new Map();
const NO_MOVES: ReadonlySet<string> = new Set();
const ignoreTableChange = () => {};

function IssuesAcrossTable({
  issues,
  total,
}: {
  issues: readonly IssueSummary[];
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

  return (
    <>
      <div className="mb-3" ref={layout.attachAbove}>
        <p className={`text-sm ${textSecondaryOnCanvas}`}>
          {issues.length < total
            ? `Showing the first ${issues.length} of ${total} open issues in board order.`
            : "Open issues in board order."}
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
    </>
  );
}

export function IssuesAcrossPage(): ReactNode {
  useDocumentTitle("Issues · Dispatch");
  const issues = useQuery({
    queryKey: ["issues-across", "open-rank"],
    queryFn: () => api.get("/api/v2/issues", {}, { limit: PAGE_SIZE, open: true, sort: "rank" }),
    refetchOnWindowFocus: false,
    staleTime: 0,
  });

  return (
    <section className="min-w-0">
      <header className="mb-3 flex min-h-12 items-center">
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Issues
        </h1>
      </header>
      {issues.isError ? (
        <QueryError
          error={issues.error}
          message="Could not load open issues."
          onRetry={() => void issues.refetch()}
          retrying={issues.isFetching}
        />
      ) : issues.data === undefined ? (
        <LoadingSkeleton label="Loading open issues" />
      ) : (
        <IssuesAcrossTable issues={issues.data.items ?? []} total={issues.data.total} />
      )}
    </section>
  );
}
