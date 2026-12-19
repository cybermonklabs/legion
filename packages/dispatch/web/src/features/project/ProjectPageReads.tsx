import { useQuery } from "@tanstack/react-query";
import type { Row as TableRow, VisibilityState } from "@tanstack/react-table";
import { type ReactNode, useMemo } from "react";

import {
  projectArchitectureSourcesQuery,
  projectAsksWaitingCountQuery,
  userStateQuery,
} from "../../api/queries";
import type { Actor } from "../../api/types";
import { initialTableRows } from "../../components/table-row-models";
import { readLayout } from "../../components/table-storage";
import { useIsHuman } from "../../hooks/useIsHuman";
import { AgentNameReads } from "../refs/agent-name-reads";
import type { ProjectRoute } from "../refs/page-routes";
import { useUserPreference } from "../shell/userPreference";
import { boardStatusDrawsCards, type IssueStatus } from "./board-model";
import { useBoardIssues, useIssueFilters } from "./issue-filters";
import { tableStorageKey } from "./issues-table-action-storage";
import { ISSUE_MODEL_COLUMNS, issueTableSearch } from "./issues-table-column-reads";
import { readsClosedIssues, useIssueTableItems } from "./issues-table-data";
import {
  compareGroups,
  createdBy,
  groupValue,
  ISSUE_TABLE_COLUMNS,
  type Item,
  listedTableItems,
  UNCLAIMED_FACET,
} from "./issues-table-model";
import { useTableView } from "./issues-table-view";

/** The stored choice used by both the project page and its early projection. */
export function readProjectIssueView(stored: string | null): "list" | "board" {
  return stored === "board" ? "board" : "list";
}

/** Only cells or group headings that this table view displays contribute actor names. */
export function ProjectRowScopeReads({
  rows,
  visibility,
}: {
  readonly rows: readonly TableRow<Item>[];
  readonly visibility: VisibilityState;
}): ReactNode {
  const actors: (Actor | undefined)[] = [];
  for (const row of rows) {
    const grouped = row.getIsGrouped();
    if ((!grouped && visibility.author !== false) || row.groupingColumnId === "author") {
      actors.push(createdBy(row.original.issue) ?? undefined);
    }
    if ((!grouped && visibility.claim !== false) || row.groupingColumnId === "claim") {
      actors.push(row.original.issue.claim?.actor);
    }
  }
  return <AgentNameReads actors={actors} />;
}

function TableReads({ project }: { readonly project: string }): ReactNode {
  const { view } = useTableView();
  const statuses = (view.filters.find((filter) => filter.id === "status")?.value ?? []) as string[];
  const claims = (view.filters.find((filter) => filter.id === "claim")?.value ?? []) as string[];
  const { allItems, issues } = useIssueTableItems(
    { project },
    {
      readsRegistry: claims.includes(UNCLAIMED_FACET),
      wantsDone: readsClosedIssues({ project }, statuses),
    }
  );
  const flags = useIssueFilters();
  const states = useQuery({ ...userStateQuery(), enabled: false });
  const saved = useMemo(() => readLayout(tableStorageKey(project), ISSUE_TABLE_COLUMNS), [project]);
  // The flags' two fields alone, as the table keeps its rows by (`IssuesTable`).
  const selected = useMemo(
    () =>
      listedTableItems(
        allItems,
        view,
        { needsYou: flags.needsYou, unread: flags.unread },
        states.data
      ),
    [allItems, view, flags.needsYou, flags.unread, states.data]
  );
  const rows = useMemo(
    () =>
      initialTableRows({
        rows: selected,
        columns: ISSUE_MODEL_COLUMNS,
        state: {
          sorting: view.sorting,
          grouping: view.grouping,
          columnFilters: view.filters,
          globalFilter: view.search,
          pagination: { pageIndex: view.page, pageSize: view.pageSize },
        },
        getRowId: (item) => item.issue.key,
        search: { column: "title", filterFn: issueTableSearch },
        groupOrder: { compare: compareGroups, heading: groupValue },
      }),
    [selected, view]
  );
  if (issues.data === undefined || states.data === undefined) return null;
  const headings = new Set(
    rows
      .filter((row) => !row.getIsGrouped())
      .flatMap((row) => row.getParentRows().map((parent) => parent.id))
  );
  return (
    <ProjectRowScopeReads
      rows={rows.filter((row) => !row.getIsGrouped() || headings.has(row.id))}
      visibility={saved.visibility}
    />
  );
}

/** What the mounted Board reads as it mounts (`IssueBoard`), by its own selection
 *  (`useBoardIssues`): the project's issues and, while `?label=` is active, the server-filtered
 *  list it draws, so a stored Board view with a label starts the read the board makes; and the
 *  claim holder of each issue it draws as a card, which is what its cards name. */
function BoardReads({ project }: { readonly project: string }): ReactNode {
  const { filters, issues } = useBoardIssues(project);
  const states = useQuery(userStateQuery());
  const [showEdges] = useUserPreference(
    "project.board-edges",
    (stored) => stored === "shown",
    (shown) => (shown ? "shown" : "hidden")
  );
  if (issues.data === undefined || states.data === undefined) return null;
  const drawn = issues.data.filter(
    (issue) =>
      boardStatusDrawsCards(issue.status as IssueStatus, showEdges) &&
      filters.matches(issue, states.data?.[issue.key]?.last_read_seq ?? 0)
  );
  return <AgentNameReads actors={drawn.map((issue) => issue.claim?.actor)} />;
}

/** Page data and selection only: no project renderer enters the entry chunk. Every project page
 *  but a document's reads the project's waiting count as `ProjectPage` mounts, so it starts here
 *  through that read's own factory, key and condition, and the mounted page takes its answer; no
 *  landing carries it. */
export function ProjectPageReads({
  route,
}: {
  readonly route: Exclude<ProjectRoute, { readonly kind: "document" }>;
}): ReactNode {
  const human = useIsHuman();
  useQuery({ ...projectAsksWaitingCountQuery(route.project), enabled: human });
  const sources = useQuery({
    ...projectArchitectureSourcesQuery(route.project),
    enabled: false,
  }).data;
  const [view] = useUserPreference("project.issue-view", readProjectIssueView, (value) => value);
  const issues = route.kind === "issues" || (route.kind === "project" && sources?.length === 0);
  if (!issues) return null;
  return view === "board" ? (
    <BoardReads project={route.project} />
  ) : (
    <TableReads project={route.project} />
  );
}
