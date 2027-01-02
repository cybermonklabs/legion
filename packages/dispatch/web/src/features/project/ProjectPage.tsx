import { Button, MD_CLEARANCE_FOR_28, TabPanel, Tabs, ToolbarButton } from "@legion/design/ui";
import { type AnyUseQueryOptions, useQuery } from "@tanstack/react-query";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link, useNavigate } from "react-router-dom";
import { usePageRead } from "../../api/page-error";
import { projectDocumentHolding } from "../../api/project-documents";
import {
  projectArchitectureSourcesQuery,
  projectAsksWaitingCountQuery,
  projectsQuery,
} from "../../api/queries";
import {
  armAcceptedPress,
  focusNoScroll,
  pressOfWrite,
  pressWriteOut,
  useFocusLossOwner,
} from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { LoadingLine } from "../../components/LoadingLine";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { SegmentedControl, type SegmentedControlProps } from "../../components/SegmentedControl";
import { type TabDefinition, TabRow, tabButtonId } from "../../components/Tabs";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { useIsHuman } from "../../hooks/useIsHuman";
import { useUserPreference } from "../../hooks/userPreference";
import { pressNow } from "../../lib/first-load";
import { openIssueStatuses } from "../../lib/issue-status";
import { AddressRedirect, useAddressParams, usePageAddress } from "../../lib/page-address";
import {
  surfaceMutedStrongBg,
  textMutedOnCanvas,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnSurface } from "../../theme/shell-classes";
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
import { ARCHITECTURE_COMPONENT_PARAM } from "../refs/routes";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { DocumentList } from "./DocumentList";
import type { OnNotReadable } from "./done-issues-data";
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

const TABLE_TABS = "project-issue-view";

function LoadingIssues({ view }: { view: IssuesView }): ReactNode {
  useLayoutEffect(() => (view === "done" ? pressWriteOut(pressOfWrite()) : undefined), [view]);
  return <LoadingLine>Loading issues…</LoadingLine>;
}

function ProjectIssues({
  onNotReadable,
  onOpen,
  project,
  view,
}: {
  onNotReadable: OnNotReadable;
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
        const pressed = document.getElementById(tabButtonId(TABLE_TABS, next));
        if (pressed !== null) armAcceptedPress(pressed);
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
        tabProps={(id) => ({ id: tabButtonId(TABLE_TABS, id) })}
        tabs={[
          { count: counts.open, id: "open", label: "Open" },
          { count: counts.done, id: "done", label: "Done" },
        ]}
      />
      <TabPanel value={view}>
        <Suspense fallback={<LoadingIssues view={view} />}>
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

function NotReadableProject({
  onReadable,
  query,
}: {
  onReadable: () => void;
  query: AnyUseQueryOptions;
}): ReactNode {
  const read = usePageRead(query.queryKey, useQuery(query));
  useLayoutEffect(() => {
    if (!read.replaced) onReadable();
  });
  return <NotFoundPage reads={[read]} />;
}

function HeadEnd({
  blockedOnYou,
  children,
}: {
  blockedOnYou: number | undefined;
  children?: ReactNode;
}): ReactNode {
  return (
    <div
      className={`contents md:ml-auto md:flex md:flex-wrap md:items-center md:justify-end md:gap-2 md:empty:hidden ${MD_CLEARANCE_FOR_28}`}
    >
      {children}
      <BlockedOnYou className="shrink-0 max-md:-order-1" count={blockedOnYou} />
    </div>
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
            data-acts-at-once={form.open ? "" : undefined}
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
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
  const [refused, setRefused] = useState<{
    project: string | undefined;
    query: AnyUseQueryOptions;
  }>();
  const notReadable =
    issuesView === "done" && refused?.project === projectKey ? refused?.query : undefined;
  if (refused !== undefined && refused.project !== projectKey) setRefused(undefined);
  const onNotReadable = useCallback(
    (query: AnyUseQueryOptions) => setRefused({ project: projectKey, query }),
    [projectKey]
  );
  const project =
    notReadable === undefined
      ? projects.data?.find((candidate) => candidate.key === projectKey)
      : undefined;
  const sourcesQuery = projectArchitectureSourcesQuery(projectKey ?? "");
  const sources = useQuery({ ...sourcesQuery, enabled: projectKey !== undefined });
  const sourcesRead = usePageRead(sourcesQuery.queryKey, sources);
  const hasSource = (sources.data?.length ?? 0) > 0;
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
    return <LateAccessPanel key={route.project} project={route.project} standalone />;
  }
  if (projectsRead.replaced) {
    return <PageError message="Could not load this project." reads={[projectsRead]} />;
  }
  if (notReadable !== undefined) {
    return <NotReadableProject onReadable={() => setRefused(undefined)} query={notReadable} />;
  }
  if (project === undefined && projectsRead.kind === "old") {
    return (
      <PageError
        message="Could not load this project."
        reads={[{ ...projectsRead, replaced: true }]}
      />
    );
  }
  if (
    projects.data === undefined ||
    (issuesView === "done" && project === undefined && projects.isFetching)
  ) {
    return <LoadingLine>Loading project…</LoadingLine>;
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
    <Tabs onValueChange={selectTab} value={activeTab}>
      <RefreshFailed className="mb-3" reads={[projectsRead, sourcesRead]} what="this project" />
      <header
        className={`flex flex-wrap items-center gap-2 md:any-pointer-coarse:mb-1 ${MD_CLEARANCE_FOR_28}`}
      >
        <div className="flex min-w-0 max-w-full items-center gap-2 max-md:-order-2 md:min-h-12 md:max-w-[50%]">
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
        <div aria-hidden className="basis-full md:hidden" />
        <div className="flex max-w-full flex-wrap items-center gap-x-3 gap-y-1" ref={navigation}>
          <TabRow
            ariaLabel="Project"
            compact
            tabProps={(id) => ({ id: tabButtonId("project", id) })}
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
        {activeTab === "documents" ? (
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
                  size="page"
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
        <ArchitecturePage key={route.project} project={route.project} />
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
