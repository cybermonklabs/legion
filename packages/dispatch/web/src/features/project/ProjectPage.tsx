import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, type RefObject, Suspense, useEffect, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { ApiError } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import {
  projectArchitectureSourcesQuery,
  projectAsksWaitingCountQuery,
  projectPlansQuery,
  projectsQuery,
} from "../../api/queries";
import { focusLost, focusNoScroll, useFocusLossOwner } from "../../components/focus-place";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { type TabDefinition, Tabs, tabButtonId } from "../../components/Tabs";
import { useIsHuman } from "../../hooks/useIsHuman";
import { pressNow } from "../../lib/first-load";
import { AddressRedirect, useAddressParams, usePageAddress } from "../../lib/page-address";
import {
  surfaceMutedStrongBg,
  textMutedOnCanvas,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  borderDefault,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ArchitecturePage } from "../architecture/ArchitecturePage";
import { BlockedOnYou } from "../inbox/BlockedOnYouLink";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  buildProjectPath,
  type ProjectTab,
  parseProjectPath,
  retiredProjectTabRedirect,
} from "../refs/page-routes";
import { ARCHITECTURE_COMPONENT_PARAM } from "../refs/routes";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useUserPreference } from "../shell/userPreference";
import { DocumentList } from "./DocumentList";
import { IssueBoard } from "./IssueBoard";
import { ProjectAccessPanel } from "./ProjectAccessPanel";
import { type FinishedIssuePage, ProjectFinishedIssues } from "./ProjectFinishedIssues";

const IssuesTable = lazy(() =>
  importWhenOnline(() => import("./IssuesTable")).then((module) => ({
    default: module.IssuesTable,
  }))
);

const architectureTab: TabDefinition<ProjectTab> = { id: "architecture", label: "Architecture" };
const tabs: readonly TabDefinition<ProjectTab>[] = [
  { id: "issues", label: "Issues" },
  { id: "documents", label: "Documents" },
  { id: "finished", label: "Finished" },
  { id: "access", label: "Access" },
];

type IssueView = "list" | "board";

export function ProjectPage(): ReactNode {
  const address = usePageAddress();
  const route = parseProjectPath(address.pathname, address.search);
  if (route?.kind === "finished") {
    return <FinishedProjectPage key={route.project} project={route.project} />;
  }
  return <ProjectPageContent />;
}

function FinishedProjectPage({ project }: { project: string }): ReactNode {
  const [asked, setAsked] = useState(() => ({ id: crypto.randomUUID(), offset: 0 }));
  const [shown, setShown] = useState(asked);
  const readOf = ({ id, offset }: typeof asked) => {
    const plans = projectPlansQuery(project, offset);
    return { ...plans, gcTime: 0, queryKey: [...plans.queryKey, id] };
  };
  const { queryKey } = readOf(asked);
  const query = useQuery(readOf(asked));
  const last = useQuery({ ...readOf(shown), enabled: false });
  const page = query.data ?? last.data;
  const read = usePageRead(queryKey, {
    data: page,
    error: query.error,
    fetchStatus: query.fetchStatus,
    refetch: query.refetch,
  });
  if (query.data !== undefined && shown !== asked) setShown(asked);
  const heading = useRef<HTMLHeadingElement>(null);
  const pageChange = useRef<{ readonly from: Element | null } | null>(null);
  useEffect(() => {
    const change = pageChange.current;
    if (change === null || query.data === undefined || heading.current === null) return;
    pageChange.current = null;
    if (focusLost() || document.activeElement === change.from) focusNoScroll(heading.current);
  });
  const denied =
    read.replaced &&
    read.error instanceof ApiError &&
    (read.error.status === 403 || read.error.status === 404);
  useDocumentTitle("Finished · Dispatch", !denied && (read.replaced || page === undefined));
  if (denied) {
    return <NotFoundPage reads={[read]} />;
  }
  if (read.replaced) {
    return <PageError message="Could not load this project's finished issues." reads={[read]} />;
  }
  if (page === undefined) {
    return <p className={textMutedOnCanvas}>Loading project…</p>;
  }
  const reading = query.data === undefined && query.fetchStatus !== "idle";
  return (
    <ProjectPageContent
      finishedPages={{
        opening: reading ? (asked.offset < page.offset ? "previous" : "next") : null,
        page,
        read,
        setOffset: (offset) => {
          pageChange.current = { from: document.activeElement };
          setAsked({ id: crypto.randomUUID(), offset });
        },
      }}
      headingRef={heading}
    />
  );
}

function ProjectPageContent({
  finishedPages,
  headingRef,
}: {
  finishedPages?: FinishedIssuePage & { readonly read: PageRead };
  headingRef?: RefObject<HTMLHeadingElement | null>;
}): ReactNode {
  const address = usePageAddress();
  const navigate = useNavigate();
  const [issueView, setIssueView] = useUserPreference<IssueView>(
    "project.issue-view",
    (stored) => (stored === "board" ? "board" : "list"),
    (view) => view
  );
  const [boardPress, setBoardPress] = useState<number | undefined>(undefined);
  const pickView = (view: IssueView) => {
    setBoardPress(view === "board" && issueView !== "board" ? pressNow() : undefined);
    setIssueView(view);
  };
  const [showEdges, setShowEdges] = useUserPreference(
    "project.board-edges",
    (stored) => stored === "shown",
    (shown) => (shown ? "shown" : "hidden")
  );
  const [lanes, setLanes] = useUserPreference(
    "project.board-lanes",
    (stored) => stored === "shown",
    (shown) => (shown ? "shown" : "hidden")
  );
  const route = parseProjectPath(address.pathname, address.search);
  const projectKey = route?.project;
  const human = useIsHuman();
  const blockedOnYou = useQuery({
    ...projectAsksWaitingCountQuery(projectKey ?? ""),
    enabled: human && projectKey !== undefined,
  }).data;
  const projects = useQuery({
    ...projectsQuery(),
    refetchOnMount: (query) =>
      finishedPages !== undefined &&
      query.state.data?.some(({ key }) => key === projectKey) === false
        ? "always"
        : true,
  });
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
  const project = projects.data?.find((candidate) => candidate.key === route?.project);
  const sourcesQuery = projectArchitectureSourcesQuery(projectKey ?? "");
  const sources = useQuery({ ...sourcesQuery, enabled: projectKey !== undefined });
  const sourcesRead = usePageRead(sourcesQuery.queryKey, sources);
  const hasSource = (sources.data?.length ?? 0) > 0;
  const params = useAddressParams();
  const view = params.get("view");
  const architectureMarkdown =
    route?.kind === "architecture" &&
    (!!params.get(ARCHITECTURE_COMPONENT_PARAM) || (!!view && view !== "no-work"));
  useEffect(() => {
    if (architectureMarkdown) void warmMarkdownRenderer().catch(() => undefined);
  }, [architectureMarkdown]);
  useKeymapScope("project");
  useKeymap("project", [
    {
      effect: "moves the reader",
      id: "toggle-view",
      keys: "v",
      label: "Toggle List / Board",
      run: () => pickView(issueView === "list" ? "board" : "list"),
      when: () => route?.kind === "issues",
    },
  ]);
  const standaloneAccess =
    route?.kind === "access" && project === undefined && projectsRead.kind !== "loading";
  useDocumentTitle(
    route === undefined
      ? "Not found · Dispatch"
      : projects.data === undefined || projectsRead.replaced
        ? "Dispatch"
        : project === undefined
          ? "Not found · Dispatch"
          : `${route.project} · ${project.name} · Dispatch`,
    !standaloneAccess
  );
  const navigation = useRef<HTMLDivElement>(null);
  useFocusLossOwner(navigation, () => {
    const selected =
      route === undefined ? null : document.getElementById(tabButtonId("project", route.kind));
    return selected !== null && focusNoScroll(selected);
  });
  const retiredTab = retiredProjectTabRedirect(address.pathname);
  if (retiredTab !== undefined) {
    return <AddressRedirect to={retiredTab} />;
  }
  if (route === undefined || route.kind === "document") {
    return <NotFoundPage />;
  }
  const sourceError = (
    <PageError
      message="Could not load this project's architecture sources."
      reads={[sourcesRead]}
    />
  );
  if (standaloneAccess) {
    return <ProjectAccessPanel key={route.project} project={route.project} standalone />;
  }
  if (projectsRead.replaced) {
    return <PageError message="Could not load this project." reads={[projectsRead]} />;
  }
  if (
    projects.data === undefined ||
    (finishedPages !== undefined && project === undefined && projects.isFetching)
  ) {
    return <p className={textMutedOnCanvas}>Loading project…</p>;
  }
  if (project === undefined) {
    return <NotFoundPage />;
  }
  if (route.kind === "project") {
    if (sourcesRead.replaced) {
      return sourceError;
    }
    if (sources.data === undefined) {
      return null;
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
    if (sourcesRead.replaced) {
      return sourceError;
    }
    if (sources.data === undefined) {
      return null;
    }
    if (!hasSource) {
      return <NotFoundPage />;
    }
  }

  const activeTab: ProjectTab = route.kind;
  const selectTab = (tab: ProjectTab) => {
    navigate(buildProjectPath({ kind: tab, project: route.project }));
  };

  return (
    <section>
      <RefreshFailed
        className="mb-3"
        reads={[
          projectsRead,
          sourcesRead,
          ...(finishedPages === undefined ? [] : [finishedPages.read]),
        ]}
        what="this project"
      />
      <header className="flex flex-wrap items-center gap-2 md:min-h-12">
        <div className="flex min-w-0 max-w-full items-center gap-2 md:max-w-[50%]">
          <h1
            className={`min-w-0 truncate text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
            ref={headingRef}
            tabIndex={headingRef === undefined ? undefined : -1}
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
        {}
        <BlockedOnYou className="shrink-0 md:order-last" count={blockedOnYou} />
        <div aria-hidden className="basis-full md:hidden" />
        <div className="flex max-w-full flex-wrap items-center gap-x-3 gap-y-1" ref={navigation}>
          <Tabs
            activeTab={activeTab}
            ariaLabel="Project"
            compact
            idPrefix="project"
            onSelect={selectTab}
            tabs={hasSource ? [architectureTab, ...tabs] : tabs}
          />
          {sourcesRead.kind === "loading" ? (
            <span className={`text-xs ${textMutedOnCanvas}`} role="status">
              Checking for an architecture…
            </span>
          ) : sources.data === undefined ? (
            <div className="any-pointer-coarse:[&_button]:min-h-11 any-pointer-coarse:[&_button]:min-w-11">
              <QueryError
                error={sourcesRead.error}
                message="Could not check for an architecture."
                onRetry={() => void sourcesRead.refetch()}
                reads={[sourcesRead]}
              />
            </div>
          ) : null}
        </div>
        {activeTab === "issues" ? (
          <div className="flex flex-wrap items-center gap-2 md:ml-auto">
            <fieldset className={`inline-flex shrink-0 rounded-xl border p-1 ${borderDefault}`}>
              <legend className="sr-only">Issue view</legend>
              {(["list", "board"] as const).map((view) => (
                <button
                  aria-pressed={issueView === view}
                  className={`min-h-11 rounded-lg px-3 text-sm font-medium md:min-h-9 md:px-2 ${
                    issueView === view ? surfaceMutedStrongBg : surfaceMutedBg
                  } ${textSecondaryOnCanvas}`}
                  key={view}
                  onClick={() => pickView(view)}
                  type="button"
                >
                  {view === "list" ? "List" : "Board"}
                </button>
              ))}
            </fieldset>
            {issueView === "board" ? (
              <button
                aria-pressed={showEdges}
                className={`min-h-11 shrink-0 rounded-xl border px-3 text-sm font-medium md:min-h-9 md:px-2 ${borderDefault} ${
                  showEdges ? surfaceMutedStrongBg : surfaceMutedBg
                } ${textSecondaryOnCanvas}`}
                onClick={() => setShowEdges(!showEdges)}
                type="button"
              >
                {showEdges ? "Hide Icebox and Done" : "Show Icebox and Done"}
              </button>
            ) : null}
            {issueView === "board" ? (
              <button
                aria-pressed={lanes}
                className={`min-h-11 shrink-0 rounded-xl border px-3 text-sm font-medium md:min-h-9 md:px-2 ${borderDefault} ${
                  lanes ? surfaceMutedStrongBg : surfaceMutedBg
                } ${textSecondaryOnCanvas}`}
                onClick={() => setLanes(!lanes)}
                type="button"
              >
                {lanes ? "Hide lanes" : "Show lanes"}
              </button>
            ) : null}
          </div>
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
          issueView === "list" ? (
            <Suspense fallback={<p className={textMutedOnCanvas}>Loading issues…</p>}>
              <IssuesTable key={route.project} listing={{ project: route.project }} />
            </Suspense>
          ) : (
            <IssueBoard
              key={route.project}
              lanes={lanes}
              openedBy={boardPress}
              project={route.project}
              showEdges={showEdges}
            />
          )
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
      <div
        aria-hidden={activeTab !== "access"}
        aria-labelledby="project-access-tab"
        className="mt-3"
        hidden={activeTab !== "access"}
        id="project-access-panel"
        role="tabpanel"
      >
        {activeTab === "access" ? (
          <ProjectAccessPanel key={route.project} project={route.project} />
        ) : null}
      </div>
      <div
        aria-hidden={activeTab !== "finished"}
        aria-labelledby="project-finished-tab"
        className="mt-3"
        hidden={activeTab !== "finished"}
        id="project-finished-panel"
        role="tabpanel"
      >
        {activeTab === "finished" && finishedPages !== undefined ? (
          <ProjectFinishedIssues {...finishedPages} />
        ) : null}
      </div>
    </section>
  );
}
