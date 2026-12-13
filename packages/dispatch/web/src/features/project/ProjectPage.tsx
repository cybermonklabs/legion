import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { Link, useNavigate } from "react-router-dom";

import { api } from "../../api/client";
import { projectArchitectureSourcesQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { type TabDefinition, Tabs } from "../../components/Tabs";
import { AddressRedirect, usePageAddress } from "../../lib/page-address";
import {
  surfaceMutedStrongBg,
  textMutedOnCanvas,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import { dangerText, textPrimaryOnCanvas, textSecondaryOnSurface } from "../../theme/shell-classes";
import { ArchitecturePage } from "../architecture/ArchitecturePage";
import { BlockedOnYou } from "../inbox/BlockedOnYouLink";
import { buildProjectPath, parseProjectPath } from "../refs/page-routes";
import { useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { DocumentList } from "./DocumentList";
import { IssuesTable } from "./IssuesTable";
import { IssueViewHeader } from "./IssueViewTabs";

type ProjectTab = "architecture" | "issues" | "documents";

const architectureTab: TabDefinition<ProjectTab> = { id: "architecture", label: "Architecture" };
const tabs: readonly TabDefinition<ProjectTab>[] = [
  { id: "issues", label: "Issues" },
  { id: "documents", label: "Documents" },
];

/**
 * A project's page. Its header's groups, in this order: Identity (the project's name and its
 * key), Attention (the questions on this project that wait on the reader), Navigation (the tabs,
 * and beside them, while the read of the project's architecture sources is pending or failed,
 * that read's state, since the Architecture tab exists only once it says there is a source) and,
 * on the Issues tab, View: the Table and Board switch and the Board's two toggles, which the tab
 * draws there (`IssueLayoutControls`, through `IssueViewHeader`), as `main` draws List and Board.
 * The tab draws its views and its control bar under the header (`IssueViewTabs`). Identity takes
 * the width its whole name needs; the title truncates, with its whole name as `title`, only when
 * it alone outgrows the row. A row too narrow for them all moves the last group that does not
 * fit to the next line whole. Below `md` Identity and Attention share the first line and the rest
 * start the next; from `md` Attention goes last, after the view controls.
 */
export function ProjectPage(): ReactNode {
  const address = usePageAddress();
  const navigate = useNavigate();
  // The header's View group, once it is drawn, where the Issues tab draws its layout controls.
  const [viewGroup, setViewGroup] = useState<HTMLDivElement | null>(null);
  const route = parseProjectPath(address.pathname, address.search);
  const projectKey = route?.project;
  const inbox = useQuery({
    queryKey: ["inbox", projectKey],
    queryFn: () => api.getInbox(projectKey),
    enabled: projectKey !== undefined,
  });
  // Whose questions the pill counts, read as every other surface that counts work waiting on
  // the reader reads it.
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const projects = useQuery(projectsQuery());
  const project = projects.data?.find((candidate) => candidate.key === route?.project);
  // Whether the project has an architecture source decides where the bare project path opens
  // and whether the Architecture tab exists at all: one read of its source list.
  const sources = useQuery({
    ...projectArchitectureSourcesQuery(projectKey ?? ""),
    enabled: projectKey !== undefined,
  });
  const hasSource = (sources.data?.length ?? 0) > 0;
  useKeymapScope("project");
  useDocumentTitle(
    project === undefined || route === undefined
      ? "Not found · Dispatch"
      : `${route.project} · ${project.name} · Dispatch`
  );
  if (route === undefined || route.kind === "document") {
    return <NotFoundPage />;
  }
  const sourceError = (
    <QueryError
      message="Could not load this project's architecture sources."
      onRetry={() => void sources.refetch()}
      retrying={sources.isFetching}
    />
  );
  if (projects.isPending) {
    return <p className={textMutedOnCanvas}>Loading project…</p>;
  }
  if (projects.isError) {
    return <p className={dangerText}>Could not load this project.</p>;
  }
  if (project === undefined) {
    return <NotFoundPage />;
  }
  if (route.kind === "project") {
    // The open-on rule: a project with an architecture source opens on its Architecture; one
    // without (the list is empty) opens on Issues, the filter parameters forwarded. A failed
    // read is shown, never quietly turned into Issues. `AddressRedirect` replaces the entry, so
    // Back leaves for the page before; sidebar links stay on the bare path.
    if (sources.isPending) {
      return null;
    }
    if (sources.isError) {
      return sourceError;
    }
    if (hasSource) {
      return (
        <AddressRedirect to={buildProjectPath({ kind: "architecture", project: route.project })} />
      );
    }
    return (
      <AddressRedirect
        keepQuery
        to={buildProjectPath({ kind: "issues", project: route.project })}
      />
    );
  }
  if (route.kind === "architecture") {
    // Like the bare path: nothing until the source lookup settles, so the tab strip never
    // renders without its active tab.
    if (sources.isPending) {
      return null;
    }
    if (sources.isError) {
      return sourceError;
    }
    if (!hasSource) {
      // A direct link to /architecture on a project without a source: nothing to show there.
      return <NotFoundPage />;
    }
  }

  const activeTab: ProjectTab = route.kind;
  const selectTab = (tab: ProjectTab) => {
    navigate(buildProjectPath({ kind: tab, project: route.project }));
  };

  return (
    <section>
      <header className="flex flex-wrap items-center gap-2 md:min-h-12">
        <div className="flex min-w-0 max-w-full items-center gap-2 md:max-w-[50%]">
          <h1
            className={`min-w-0 truncate text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
            title={project.name}
          >
            {project.name}
          </h1>
          <Link
            className={`inline-flex min-h-11 shrink-0 items-center rounded-full px-3 text-xs font-semibold md:min-h-9 md:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary}`}
            to={buildProjectPath({ kind: "issues", project: route.project })}
          >
            {route.project}
          </Link>
        </div>
        {/* The reader's own questions on this project, and no credential request: the pending
            list is global (a request belongs to no project), so counting one here would make
            this project's number partly about another page. */}
        <BlockedOnYou asks={inbox.data ?? []} className="shrink-0 md:order-last" viewer={viewer} />
        <div aria-hidden className="basis-full md:hidden" />
        <div className="flex max-w-full flex-wrap items-center gap-x-3 gap-y-1">
          <Tabs
            activeTab={activeTab}
            ariaLabel="Project"
            compact
            idPrefix="project"
            onSelect={selectTab}
            tabs={hasSource ? [architectureTab, ...tabs] : tabs}
          />
          {/* No source read yet is not no source: the reader sees that the tab strip may still
              gain Architecture, or why it cannot say. A refetch that fails after a read answered
              keeps that answer, and the tab strip with it, so it says nothing here. */}
          {sources.isPending ? (
            <span className={`text-xs ${textMutedOnCanvas}`} role="status">
              Checking for an architecture…
            </span>
          ) : sources.isError && sources.data === undefined ? (
            <span
              className={`flex flex-wrap items-center gap-2 text-xs ${dangerText}`}
              role="alert"
            >
              Could not check for an architecture.
              <button
                className="font-medium underline"
                onClick={() => void sources.refetch()}
                type="button"
              >
                Retry
              </button>
            </span>
          ) : null}
        </div>
        {activeTab === "issues" ? (
          // View: the Issues tab draws its Table and Board switch here, and on the Board its two
          // toggles beside it (`IssueLayoutControls`).
          <div className="flex flex-wrap items-center gap-2 md:ml-auto" ref={setViewGroup} />
        ) : null}
      </header>
      {hasSource ? (
        <div
          aria-hidden={activeTab !== "architecture"}
          aria-labelledby="project-architecture-tab"
          className="mt-3"
          hidden={activeTab !== "architecture"}
          id="project-architecture-panel"
          role="tabpanel"
        >
          {activeTab === "architecture" ? <ArchitecturePage project={route.project} /> : null}
        </div>
      ) : null}
      <div
        aria-hidden={activeTab !== "issues"}
        aria-labelledby="project-issues-tab"
        className="mt-3"
        hidden={activeTab !== "issues"}
        id="project-issues-panel"
        role="tabpanel"
      >
        {activeTab === "issues" ? (
          // The Issues tab's views, in the table or the Board, with their controls. Keyed by the
          // project: the Board holds what became of its last move, and a refusal of one project's
          // move names that project's issue, so another project's Board is drawn with none of it.
          <IssueViewHeader.Provider value={viewGroup}>
            <IssuesTable key={route.project} project={route.project} />
          </IssueViewHeader.Provider>
        ) : null}
      </div>
      <div
        aria-hidden={activeTab !== "documents"}
        aria-labelledby="project-documents-tab"
        hidden={activeTab !== "documents"}
        id="project-documents-panel"
        role="tabpanel"
      >
        {activeTab === "documents" ? <DocumentList project={route.project} /> : null}
      </div>
    </section>
  );
}
