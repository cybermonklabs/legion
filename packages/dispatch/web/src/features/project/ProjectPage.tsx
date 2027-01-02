import { Button, MD_CLEARANCE_FOR_28, TabPanel, Tabs, ToolbarButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useCallback, useEffect, useRef, useState } from "react";

import { Link, useNavigate } from "react-router-dom";

import { api, canReadAgain } from "../../api/client";
import { projectDocumentHolding } from "../../api/project-documents";
import {
  projectArchitectureSourcesQuery,
  projectAsksWaitingCountQuery,
  projectsQuery,
} from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import { useReadAfterGap } from "../../api/read-after-gap";
import { armAcceptedPress } from "../../components/focus-place";
import { armHeldClick, useReadPress } from "../../components/held-press";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { SegmentedControl, type SegmentedControlProps } from "../../components/SegmentedControl";
import { type TabDefinition, TabRow } from "../../components/Tabs";
import { useIsHuman } from "../../hooks/useIsHuman";
import { useUserPreference } from "../../hooks/userPreference";
import { pressNow } from "../../lib/first-load";
import { AddressRedirect, useAddressParams, usePageAddress } from "../../lib/page-address";
import {
  surfaceMutedStrongBg,
  textMutedOnCanvas,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  dangerText,
  pressClearance,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ArchitecturePage } from "../architecture/ArchitecturePage";
import { DocumentForm, useNewDocument } from "../artifacts/CreateDocument";
import { BlockedOnYou } from "../inbox/BlockedOnYouLink";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  buildDoneIssuesPath,
  buildProjectPath,
  type ProjectTab,
  parseProjectPath,
  retiredProjectTabRedirect,
} from "../refs/page-routes";
import { standsFailed } from "../refs/reference-target";
import { ARCHITECTURE_COMPONENT_PARAM } from "../refs/routes";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { openIssueStatuses } from "./board-model";
import { DocumentList } from "./DocumentList";
import { IssueBoard } from "./IssueBoard";
import { type IssuesView, issuesViewOf } from "./issues-table-view";
import { LateAccessPanel } from "./LateAccessPanel";
import { useIssueCount } from "./still-listed";

const IssuesTable = lazy(() =>
  importWhenOnline(() => import("./IssuesTable")).then((module) => ({
    default: module.IssuesTable,
  }))
);

const architectureTab: TabDefinition<ProjectTab> = { id: "architecture", label: "Architecture" };
const tabs: readonly TabDefinition<ProjectTab>[] = [
  { id: "issues", label: "Issues" },
  { id: "documents", label: "Documents" },
  { id: "access", label: "Access" },
];

type IssueView = "list" | "board";

const ISSUE_VIEWS: SegmentedControlProps<IssueView>["parts"] = [
  { label: "List", value: "list" },
  { label: "Board", value: "board" },
];

function ProjectIssues({
  onNotReadable,
  onOpen,
  project,
  view,
}: {
  onNotReadable: () => void;
  onOpen: () => void;
  project: string;
  view: IssuesView;
}): ReactNode {
  const navigate = useNavigate();
  const [listed, setListed] = useState<{ count: number | undefined; view: IssuesView }>();
  const onCount = useCallback(
    (count: number | undefined) =>
      setListed((before) =>
        count === undefined && before?.view !== view ? undefined : { count, view }
      ),
    [view]
  );
  const counts = {
    done: useIssueCount(project, ["done"], view !== "done"),
    open: useIssueCount(project, openIssueStatuses, view !== "open"),
  };
  if (listed?.view === view) counts[view] = listed.count;
  return (
    <Tabs
      onValueChange={(next) => {
        if (next === "done") {
          navigate(buildDoneIssuesPath(project));
          return;
        }
        onOpen();
        navigate(buildProjectPath({ kind: "issues", project }));
      }}
      value={view}
    >
      <TabRow
        ariaLabel="Issues"
        tabs={[
          { count: counts.open, id: "open", label: "Open" },
          { count: counts.done, id: "done", label: "Done" },
        ]}
      />
      <TabPanel value={view}>
        <Suspense fallback={<LoadingLine>Loading issues…</LoadingLine>}>
          <IssuesTable
            empty={view === "done" ? "This project has no done issues." : undefined}
            issuesView={view}
            key={project}
            label={view === "done" ? "Done issues" : undefined}
            listing={{ project }}
            onCount={onCount}
            onNotReadable={onNotReadable}
          />
        </Suspense>
      </TabPanel>
    </Tabs>
  );
}

function HeadEnd({
  blockedOnYou,
  children,
}: {
  blockedOnYou: number | undefined;
  children?: ReactNode;
}): ReactNode {
  return (
    <>
    <div
      className={`contents md:ml-auto md:flex md:flex-wrap md:items-center md:justify-end md:gap-2 md:empty:hidden ${MD_CLEARANCE_FOR_28}`}
    >
      {children}
    </div>
    <BlockedOnYou className="shrink-0 max-md:-order-1" count={blockedOnYou} />
    </>
  );
}

export function DocumentsHeadEnd({
  blockedOnYou,
  project,
}: {
  blockedOnYou: number | undefined;
  project: string;
}): ReactNode {
  const opener = useRef<HTMLButtonElement>(null);
  const { action, form } = useNewDocument({
    check: (title) => projectDocumentHolding(project, title),
    owner: { project },
  });
  return (
    <>
      <HeadEnd blockedOnYou={blockedOnYou}>
        <div className="flex max-md:w-full">
          <Button
            onClick={(event) => {
              armHeldClick(event);
              action.onPress();
            }}
            pending={action.pending}
            ref={opener}
            variant="secondary-compact"
          >
            {action.label}
          </Button>
        </div>
      </HeadEnd>
      <DocumentForm {...form} opener={() => opener.current} />
    </>
  );
}

export function ProjectPage(): ReactNode {
  const retiredTab = retiredProjectTabRedirect(usePageAddress().pathname);
  return retiredTab === undefined ? <ProjectPageContent /> : <AddressRedirect to={retiredTab} />;
}

function ProjectPageContent(): ReactNode {
  const control = usePageAddress().pathname.split("/")[2] ?? "";
  const late =
    useQuery({
      queryFn: () => api.listProjectArtifacts(control, { limit: 1 }),
      queryKey: ["control", control],
    }).data !== undefined;
  const address = usePageAddress();
  const navigate = useNavigate();
  const [issueView, setIssueView] = useUserPreference<IssueView>(
    "project.issue-view",
    (stored) => (stored === "board" ? "board" : "list"),
    (view) => view
  );
  const [boardPress, setBoardPress] = useState<number | undefined>(undefined);
  const params = useAddressParams();
  const issuesView = issuesViewOf(params);
  const shownView: IssueView = issuesView === "done" ? "list" : issueView;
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
  const pickView = (view: IssueView) => {
    if (view === shownView) return;
    setBoardPress(view === "board" ? pressNow() : undefined);
    setIssueView(view);
    if (issuesView === "done" && projectKey !== undefined) {
      navigate(buildProjectPath({ kind: "issues", project: projectKey }));
    }
  };
  const human = useIsHuman();
  const blockedOnYou = useQuery({
    ...projectAsksWaitingCountQuery(projectKey ?? ""),
    enabled: human && projectKey !== undefined,
  }).data;
  const projects = useQuery({
    ...projectsQuery(),
    refetchOnMount: (query) =>
      issuesView === "done" && query.state.data?.some(({ key }) => key === projectKey) === false
        ? "always"
        : true,
  });
  const [projectsRead] = useReadAfterGap(issuesView === "done" ? [projectsQuery().queryKey] : []);
  const named = projectsRead === undefined || projectsRead === "answered";
  const projectsReadAt = projects.dataUpdatedAt;
  const [refused, setRefused] = useState<{ project: string | undefined; readAt: number }>();
  const onNotReadable = useCallback(
    () => setRefused({ project: projectKey, readAt: projectsReadAt }),
    [projectKey, projectsReadAt]
  );
  const project =
    refused?.project === projectKey && refused?.readAt === projectsReadAt
      ? undefined
      : projects.data?.find((candidate) => candidate.key === projectKey);
  const sources = useQuery({
    ...projectArchitectureSourcesQuery(projectKey ?? ""),
    enabled: projectKey !== undefined,
  });
  const hasSource = (sources.data?.length ?? 0) > 0;
  const sourcesFailed = standsFailed(sources) || sources.isError;
  const sourcesError =
    useFailedRead(projectArchitectureSourcesQuery(projectKey ?? "").queryKey)?.error ??
    sources.error;
  const checkPress = useReadPress(sources.isFetching, () => sources.refetch());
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
      run: () => {
        const focused = document.activeElement;
        if (focused !== null && focused !== document.body) armAcceptedPress(focused);
        pickView(shownView === "list" ? "board" : "list");
      },
      when: () => route?.kind === "issues",
    },
  ]);
  const standaloneAccess = route?.kind === "access" && project === undefined && !projects.isPending;
  useDocumentTitle(
    project === undefined || route === undefined
      ? "Not found · Dispatch"
      : named
        ? `${route.project} · ${project.name} · Dispatch`
        : `${route.project} · Dispatch`,
    !standaloneAccess
  );
  if (route === undefined || route.kind === "document") {
    return <NotFoundPage />;
  }
  const sourceError = (
    <QueryError
      error={sourcesError}
      message="Could not load this project's architecture sources."
      onRetry={() => sources.refetch()}
      retrying={sources.isFetching}
    />
  );
  if (standaloneAccess) {
    return <LateAccessPanel key={route.project} project={route.project} standalone />;
  }
  if (
    projects.isPending ||
    (issuesView === "done" && project === undefined && projects.isFetching)
  ) {
    return <LoadingLine>Loading project…</LoadingLine>;
  }
  if (project === undefined && projects.isError) {
    return <p className={dangerText}>Could not load this project.</p>;
  }
  if (project === undefined) {
    return <NotFoundPage />;
  }
  if (route.kind === "project") {
    if (sourcesFailed) {
      return sourceError;
    }
    if (sources.isPending) {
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
    if (sourcesFailed) {
      return sourceError;
    }
    if (sources.isPending) {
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
    <Tabs onValueChange={selectTab} value={activeTab}>
      <header
        className={`flex flex-wrap items-center gap-2 md:any-pointer-coarse:mb-1 ${MD_CLEARANCE_FOR_28}`}
      >
        <div className="flex min-w-0 max-w-full items-center gap-2 max-md:-order-2 md:min-h-12 md:max-w-[50%]">
          <h1
            className={`min-w-0 truncate text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
            title={named ? project.name : route.project}
          >
            {named ? project.name : route.project}
          </h1>
          <Link
            className={`inline-flex min-h-11 shrink-0 items-center rounded-full px-3 text-xs font-semibold md:min-h-9 md:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary}`}
            to={buildProjectPath({ kind: "issues", project: route.project })}
          >
            {route.project}
          </Link>
        </div>
        <div aria-hidden className="basis-full md:hidden" />
        <div className="flex max-w-full flex-wrap items-center gap-x-3 gap-y-1">
          <TabRow
            ariaLabel="Project"
            compact
            tabs={hasSource ? [architectureTab, ...tabs] : tabs}
          />
          {}
          {sources.data !== undefined ? null : sourcesFailed ? (
            <span
              className={`flex flex-wrap items-center gap-2 text-xs ${pressClearance} ${dangerText}`}
              role="alert"
            >
              Could not check for an architecture.
              {canReadAgain(sourcesError) ? (
                <Button onClick={checkPress.onClick} pending={sources.isFetching} variant="link">
                  Retry
                </Button>
              ) : null}
            </span>
          ) : (
            <span className={`text-xs ${textMutedOnCanvas}`} role="status">
              Checking for an architecture…
            </span>
          )}
        </div>
        {activeTab === "documents" && !late ? null : activeTab === "documents" ? (
          <DocumentsHeadEnd
            blockedOnYou={blockedOnYou}
            key={route.project}
            project={route.project}
          />
        ) : (
          <HeadEnd blockedOnYou={blockedOnYou}>
            {activeTab === "issues" ? (
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedControl
                  label="Issue view"
                  onChange={pickView}
                  parts={ISSUE_VIEWS}
                  size="compact"
                  value={shownView}
                />
                {shownView === "board" ? (
                  <ToolbarButton
                    aria-pressed={showEdges}
                    label={showEdges ? "Hide Icebox and Done" : "Show Icebox and Done"}
                    onClick={() => setShowEdges(!showEdges)}
                    size="compact"
                    tone={showEdges ? "pressed" : "quiet"}
                  />
                ) : null}
                {shownView === "board" ? (
                  <ToolbarButton
                    aria-pressed={lanes}
                    label={lanes ? "Hide lanes" : "Show lanes"}
                    onClick={() => setLanes(!lanes)}
                    size="compact"
                    tone={lanes ? "pressed" : "quiet"}
                  />
                ) : null}
              </div>
            ) : null}
          </HeadEnd>
        )}
      </header>
      <TabPanel className="mt-3" value="architecture">
        <ArchitecturePage project={route.project} />
      </TabPanel>
      <TabPanel className="mt-3" id="project-issues-panel" value="issues">
        {shownView === "list" ? (
          <ProjectIssues
            onNotReadable={onNotReadable}
            onOpen={() => setIssueView("list")}
            project={route.project}
            view={issuesView}
          />
        ) : (
          <IssueBoard
            key={route.project}
            lanes={lanes}
            openedBy={boardPress}
            project={route.project}
            showEdges={showEdges}
          />
        )}
      </TabPanel>
      <TabPanel className="mt-3" id="project-documents-panel" value="documents">
        <DocumentList key={route.project} project={route.project} />
      </TabPanel>
      <TabPanel className="mt-3" value="access">
        <LateAccessPanel key={route.project} project={route.project} />
      </TabPanel>
    </Tabs>
  );
}
