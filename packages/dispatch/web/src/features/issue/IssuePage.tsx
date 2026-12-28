import { useQuery } from "@tanstack/react-query";
import * as React from "react";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  Navigate,
  NavigationType,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";

import { issueCoverageQuery, issueQuery } from "../../api/queries";
import type { Artifact, IssueDetails, IssuePriority, UserState } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { QueryError } from "../../components/QueryError";
import { tabButtonId } from "../../components/Tabs";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { type FirstLoadTrigger, firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { usePageAddress } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { ActivityTab } from "../activity/ActivityTab";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactRoutePanel } from "../artifacts/ArtifactRoutePanel";
import type { IssueDocumentAddress } from "../conversation/ConversationCards";
import { ConversationTab } from "../conversation/ConversationTab";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { putTheBoxAt, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { outsideAskCard } from "../inbox/ask-card";
import { useHandoffFold } from "../issue-page/HistoryHandoff";
import { HistoryNewest } from "../issue-page/HistoryNewest";
import { IssueHistory } from "../issue-page/IssueHistory";
import { useMarginSidebarBox, useMarginSidebarComing } from "../issue-page/margin-slot";
import { IssueLoadError } from "../issue-page/IssueLoadError";
import { ContinuedRedirect, FollowingReaderActsProvider } from "../issue-page/reader-acts";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { PlanTab } from "../plan/PlanTab";
import {
  buildIssuePath,
  type IssueRoute,
  type IssueTab,
  parseIssuePath,
  unknownToShell,
} from "../refs/page-routes";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { VerificationTab } from "../verification/VerificationTab";
import { ChildrenTab } from "./ChildrenTab";
import { CollaboratorsTab } from "./CollaboratorsTab";
import { DecisionsPanel } from "./DecisionsPanel";
import { IssueHeader, STATUS_TRIGGER_SELECTOR } from "./IssueHeader";
import { IssueReferencedBy } from "./IssueReferencedBy";
import { ISSUE_SIDEBAR_SELECTOR, pressSidebarControl, SidebarFold, SidebarGroup, useIssueSidebar } from "./IssueSidebar";
import { IssueTabs } from "./IssueTabs";
import { ItemMatchList } from "./ItemMatchList";
import { issuePriority } from "./issue-priority";
import { stateForIssue } from "./pins";
import { SpecToolbar } from "./SpecToolbar";
import { useIssueDetail } from "./useIssueDetail";
import { useIssuePriority } from "./useIssuePriority";
import { type ItemLanding, type ItemRoute, isItemRoute, useItemLanding } from "./useItemLanding";

const DashboardTab = React.lazy(() => import("../dashboard/DashboardTab"));

export function IssuePage(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) {
    return <NotFoundPage />;
  }
  if (unknownToShell(pathname)) return <NotFoundPage />;
  if (route.kind === "steps" && new URLSearchParams(search).has("task")) {
    return (
      <Navigate
        replace
        to={{ pathname: buildIssuePath({ key: route.key, kind: "plan" }), search }}
      />
    );
  }
  return (
    <FollowingReaderActsProvider>
      <IssueDetail key={route.key} route={route} />
    </FollowingReaderActsProvider>
  );
}

const itemNoun: Record<ItemRoute["kind"], string> = {
  ask: "Ask",
  comment: "Comment",
  message: "Message",
};

function ItemLandingFailure({
  landing,
  route,
}: {
  landing: Extract<ItemLanding, { kind: "missing" | "unavailable" }>;
  route: ItemRoute;
}): ReactNode {
  const noun = itemNoun[route.kind];
  if (landing.kind === "missing") {
    return (
      <NotFoundPage
        backLabel={`Back to ${route.key}`}
        backTo={`/issues/${route.key}`}
        detail={`That link doesn't name ${route.kind === "ask" ? "an" : "a"} ${noun.toLowerCase()} on ${route.key} — it may have been deleted.`}
        title={`${noun} not found`}
      />
    );
  }
  return (
    <section>
      <h1
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        {...{ elementtiming: PAGE_ERROR }}
      >
        Couldn&apos;t load this {noun.toLowerCase()}
      </h1>
      <div className="mt-2">
        <QueryError
          message={`Couldn't load this ${noun.toLowerCase()}.`}
          onRetry={landing.retry}
          retrying={landing.retrying}
        />
      </div>
    </section>
  );
}

const HEADER = "[data-issue-header]";
const LABELS_TRIGGER = '[data-sidebar-group="Labels"] button[aria-haspopup]';
const PIN_TOGGLE = 'button[aria-label="Pin issue"], button[aria-label="Unpin issue"]';
const TITLE_BUTTON = 'button[aria-label="Edit title"]';

function usableControl(selector: string, includeFolded = false): HTMLElement | null {
  const node =
    document.querySelector(HEADER)?.querySelector<HTMLElement>(selector) ??
    document.querySelector(ISSUE_SIDEBAR_SELECTOR)?.querySelector<HTMLElement>(selector);
  if (node == null || (!includeFolded && node.closest("[hidden]") !== null)) {
    return null;
  }
  const refused =
    node.getAttribute("aria-disabled") === "true" ||
    (node instanceof HTMLButtonElement && node.disabled);
  return refused ? null : node;
}

function outsideInputsAndAskCards(): boolean {
  return !(document.activeElement instanceof HTMLInputElement) && outsideAskCard();
}

const tabChords: readonly { keys: string; label: string; tab: IssueTab }[] = [
  { keys: "t s", label: "Spec tab", tab: "spec" },
  { keys: "t k", label: "Verification tab", tab: "verification" },
  { keys: "t p", label: "Plan tab", tab: "plan" },
  { keys: "t c", label: "Conversation tab", tab: "conversation" },
  { keys: "t h", label: "Children tab", tab: "children" },
  { keys: "t a", label: "Artifacts tab", tab: "artifacts" },
  { keys: "t v", label: "Activity tab", tab: "activity" },
  { keys: "t d", label: "Decisions tab", tab: "decisions" },
  { keys: "t o", label: "Collaborators tab", tab: "collaborators" },
];

const PANEL_CONTENT = "issue-panel-content";
const PAGE_ERROR = "issue-page-error";

function RoleDocumentPanel({
  Tab,
  activated,
  active,
  artifact,
  isClosed,
  issueKey,
  onVersionChange,
  tab,
}: {
  // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's standing results do not change
  Tab: (props: RoleDocumentTabProps) => ReactNode;
  activated: boolean;
  active: boolean;
  artifact: Artifact | undefined;
  isClosed: boolean;
  issueKey: string;
  onVersionChange: (artifact: Artifact, version: number | null) => void;
  tab: "verification" | "plan";
}): ReactNode {
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  return (
    <div
      aria-hidden={!active}
      aria-labelledby={`issue-${tab}-tab`}
      hidden={!active}
      id={`issue-${tab}-panel`}
      role="tabpanel"
    >
      {activated ? (
        <Tab
          active={active}
          artifact={artifact}
          documentHasWords={documentHasWords}
          issueKey={issueKey}
        >
          {artifact === undefined ? null : (
            <ArtifactDocument
              artifact={artifact}
              firstTextTiming={PANEL_CONTENT}
              onFirstText={setDocumentHasWords}
              isClosed={isClosed}
              owner={{ key: issueKey, kind: "issue" }}
              onVersionChange={(version) => onVersionChange(artifact, version)}
              showDiff={false}
              version={undefined}
            />
          )}
        </Tab>
      ) : null}
    </div>
  );
}

function SpecDocument({
  issueKey,
  ...documentProps
}: Omit<ComponentProps<typeof ArtifactDocument>, "requirementCoverage"> & {
  issueKey: string;
}): ReactNode {
  const coverage = useQuery(issueCoverageQuery(issueKey, false));
  const requirements =
    coverage.isError || coverage.data === undefined
      ? undefined
      : (coverage.data.requirements ?? []);
  const live = documentProps.version === undefined;
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  return (
    <div className="space-y-4">
      <ArtifactDocument
        {...documentProps}
        firstTextTiming={PANEL_CONTENT}
        onFirstText={setDocumentHasWords}
        requirementCoverage={{ requirements }}
      />
      {live && coverage.isError ? (
        <p className={dangerText}>Could not load the requirement coverage.</p>
      ) : null}
      {live && requirements?.length === 0 ? (
        <EmptyState
          elementTiming={documentHasWords === false ? "issue-panel-empty" : undefined}
          key={documentHasWords === false ? "marked" : "unmarked"}
          label="Requirements empty state"
          message="This spec marks no requirements."
        />
      ) : null}
    </div>
  );
}

function documentAddressesOf(issue: IssueDetails): IssueDocumentAddress[] {
  return (issue.artifacts ?? []).map(
    ({ id, issue_key, kind, primary, project, session_id, slug }) => ({
      id,
      issue_key,
      kind,
      primary,
      project,
      session_id,
      slug,
    })
  );
}

function IssueDetail({ route }: { route: IssueRoute }): ReactNode {
  const {
    artifactFailure,
    artifactMissing,
    artifactPending,
    activeTab,
    artifactRoute,
    askId,
    commentId,
    conversationFocusItemId,
    conversationHandoffId,
    drawn,
    isPrimaryArtifactRoute,
    highlightTerm,
    issue,
    state,
  } = useIssueDetail(route);
  const landing = useItemLanding(route, issue.data);
  const { pathname } = usePageAddress();
  const pushed = useNavigationType() === NavigationType.Push;
  const loadTrigger = useRef<FirstLoadTrigger | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the address is the trigger; how the router reached it is read as it stands, since a move of the query alone starts no load
  useEffect(() => {
    loadTrigger.current = firstLoadTrigger(pathname, { pushed });
  }, [pathname]);
  const answered = issue.data !== undefined || issue.isError;
  // biome-ignore lint/correctness/useExhaustiveDependencies: the answer, the issue and the tab are the triggers; the address is read as it stands, since a replaced one keeps the record
  useEffect(() => {
    if (!answered) return;
    const trigger = loadTrigger.current ?? firstLoadTrigger(pathname);
    loadTrigger.current = undefined;
    return startFirstLoad({ issueKey: route.key, kind: "issue", tab: activeTab }, trigger);
  }, [answered, route.key, activeTab]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pathname` is the trigger, not a read
  useEffect(() => {
    if (answered) loadTrigger.current = undefined;
  }, [answered, pathname]);
  usePageReadsPending(
    !issue.isError &&
      !state.isError &&
      (issue.isPending || state.isPending || artifactPending) &&
      activeTab in drawn
  );
  const navigate = useNavigate();
  const panelScroll = useRef<Partial<Record<IssueTab, number>>>({});
  const page = useRef<HTMLElement>(null);
  const theBoxThatScrollsIt = useCallback(
    () => (page.current === null ? null : whatScrolls(page.current)),
    []
  );
  const [specShowDiff, setSpecShowDiff] = useState(false);
  const [specToolbar, setSpecToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const [artifactShowDiff, setArtifactShowDiff] = useState(false);
  const [artifactToolbar, setArtifactToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const [sidebar, setSidebar] = useState<HTMLElement | null>(null);
  const { revealSidebar, setSidebarOpen, sidebarAfter, sidebarFolds, sidebarOpen } =
    useIssueSidebar();
  const marginSidebar = useMarginSidebarBox();
  const marginSidebarComing = useMarginSidebarComing();
  const usesMargin = !sidebarAfter && !sidebarFolds && marginSidebar !== null;
  const awaitsMargin = !sidebarAfter && !sidebarFolds && marginSidebarComing;
  const [routeDocumentHasWords, setRouteDocumentHasWords] = useState<boolean | undefined>(
    undefined
  );
  const handleSpecToolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setSpecToolbar(next);
    if (next === undefined) {
      setSpecShowDiff(false);
    }
  }, []);
  const handleArtifactToolbarChange = useCallback((next: DocumentToolbar | undefined) => {
    setArtifactToolbar(next);
    if (next === undefined) {
      setArtifactShowDiff(false);
    }
  }, []);

  const forgetConversationScroll = useCallback(() => {
    delete panelScroll.current.conversation;
  }, []);

  const priorityWrite = useIssuePriority(
    route.key,
    issuePriority(issue.data ?? { priority: null })
  );
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "status",
      keys: "s",
      label: "Focus the status",
      run: () => usableControl(STATUS_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(STATUS_TRIGGER_SELECTOR) !== null,
    },
    {
      effect: "moves the reader",
      id: "priority",
      keys: "p",
      label: "Focus the priority",
      run: () => usableControl(PRIORITY_TRIGGER_SELECTOR)?.focus(),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null,
    },
    {
      effect: "moves nothing",
      id: "set-priority",
      keys: ["0", "1", "2", "3"],
      label: "Set priority P0–P3",
      run: (event) => priorityWrite.submit(Number(event.key) as IssuePriority),
      when: () => usableControl(PRIORITY_TRIGGER_SELECTOR) !== null && outsideInputsAndAskCards(),
    },
    {
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: "Edit labels",
      run: () => {
        const control = usableControl(LABELS_TRIGGER, true);
        if (control !== null) pressSidebarControl(control, revealSidebar);
      },
      when: () => usableControl(LABELS_TRIGGER, true) !== null,
    },
    {
      effect: "moves the reader",
      id: "title",
      keys: "e",
      label: "Edit the title",
      run: () => usableControl(TITLE_BUTTON)?.click(),
      when: () => usableControl(TITLE_BUTTON) !== null,
    },
    {
      effect: "moves nothing",
      id: "pin",
      keys: "Shift+P",
      label: "Pin or unpin the issue",
      run: () => usableControl(PIN_TOGGLE)?.click(),
      when: () => usableControl(PIN_TOGGLE) !== null && outsideInputsAndAskCards(),
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back out of the focused header control",
      run: () => (document.activeElement as HTMLElement | null)?.blur(),
      when: () => {
        const active = document.activeElement;
        const header = document.querySelector(HEADER);
        return (
          active === header?.querySelector(STATUS_TRIGGER_SELECTOR) ||
          active === header?.querySelector(PRIORITY_TRIGGER_SELECTOR)
        );
      },
    },
    ...tabChords.map(({ keys, label, tab }) => ({
      effect: "moves the reader" as const,
      id: `tab-${tab}`,
      keys,
      label,
      run: () => document.getElementById(tabButtonId("issue", tab))?.click(),
      when: () => document.getElementById(tabButtonId("issue", tab)) !== null,
    })),
  ]);

  useLayoutEffect(() => {
    const top = panelScroll.current[activeTab];
    if (top !== undefined) {
      putTheBoxAt(theBoxThatScrollsIt(), top);
    }
  }, [activeTab, theBoxThatScrollsIt]);

  const [activatedTabs, setActivatedTabs] = useState<Record<IssueTab, boolean>>(() => ({
    activity: activeTab === "activity",
    artifacts: activeTab === "artifacts",
    children: activeTab === "children",
    collaborators: activeTab === "collaborators",
    conversation: activeTab === "conversation",
    dashboard: activeTab === "dashboard",
    decisions: activeTab === "decisions",
    plan: activeTab === "plan",
    spec: activeTab === "spec",
    verification: activeTab === "verification",
  }));
  if (!activatedTabs[activeTab]) {
    setActivatedTabs({ ...activatedTabs, [activeTab]: true });
  }
  const documentAddresses = useQuery({
    ...issueQuery(route.key),
    select: documentAddressesOf,
  }).data;
  const issueArtifacts = useMemo(
    () => new Map((documentAddresses ?? []).map((address) => [address.id, address])),
    [documentAddresses]
  );

  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  if (issue.isError || state.isError) {
    return (
      <IssueLoadError
        elementTiming={PAGE_ERROR}
        error={issue.error}
        issueKey={route.key}
        onRetry={() => {
          void issue.refetch();
          void state.refetch();
        }}
        retrying={issue.isFetching || state.isFetching}
      />
    );
  }
  if (issue.isPending || state.isPending || landing?.kind === "pending") {
    return <p className={textMutedOnCanvas}>Loading issue…</p>;
  }
  if (issue.data === undefined) {
    return (
      <p className={dangerText} {...{ elementtiming: PAGE_ERROR }}>
        Could not load this issue.
      </p>
    );
  }
  if (landing?.kind === "redirect" && landing.owner !== undefined) {
    return <ContinuedRedirect to={landing.to} />;
  }
  if (landing?.kind === "redirect" || landing?.kind === "rewrite") {
    return <Navigate replace to={landing.to} />;
  }
  if (isItemRoute(route) && landing?.kind === "ambiguous") {
    return <ItemMatchList candidates={landing.candidates} route={route} />;
  }
  if (isItemRoute(route) && (landing?.kind === "missing" || landing?.kind === "unavailable")) {
    return <ItemLandingFailure landing={landing} route={route} />;
  }

  const spec = drawn.spec;
  const routeDocument = drawn.artifacts;
  if (spec === undefined) {
    return (
      <p className={dangerText} {...{ elementtiming: PAGE_ERROR }}>
        Could not load this issue&apos;s primary document.
      </p>
    );
  }

  const issueState = stateForIssue(state.data, issue.data.key);
  const isClosed = issue.data.closed_at !== null;
  const issueKey = issue.data.key;
  const selectDocumentVersion = (artifact: Artifact, version: number | null) =>
    navigate(buildReferencePath(documentRoute(artifact, version ?? undefined)));

  return (
    <section className="@container" ref={page} {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
      <IssueHeader
        deferBackgroundReads={route.kind !== "issue" && activeTab !== "dashboard"}
        documentArtifact={spec}
        isClosed={isClosed}
        issue={issue.data}
        onRevealSidebar={revealSidebar}
        priorityWrite={priorityWrite}
        sidebar={usesMargin ? marginSidebar : awaitsMargin ? null : sidebar}
        sidebarAfterContent={<TabsSidebarHistory issue={issue.data} state={state.data} />}
        sidebarFolded={!sidebarOpen}
        state={issueState}
      />
      {sidebarFolds ? (
        <SidebarFold onOpenChange={setSidebarOpen} open={sidebarOpen} slot={setSidebar} />
      ) : null}
      <IssueTabs
        activeTab={activeTab}
        artifactCount={issue.data.artifact_count ?? (issue.data.artifacts ?? []).length}
        issueKey={issueKey}
        onBeforeTabChange={(current) => {
          panelScroll.current[current] = whereTheReaderIs(theBoxThatScrollsIt());
        }}
        toolbar={
          activeTab === "spec" && specToolbar !== undefined ? (
            <SpecToolbar
              isClosed={isClosed}
              onShowDiffChange={setSpecShowDiff}
              onVersionChange={(version) => {
                setSpecShowDiff(false);
                selectDocumentVersion(spec, version);
              }}
              reference={documentRoute(
                spec,
                isPrimaryArtifactRoute ? artifactRoute?.version : undefined
              )}
              showDiff={specShowDiff}
              toolbar={specToolbar}
              version={isPrimaryArtifactRoute ? artifactRoute?.version : undefined}
            />
          ) : undefined
        }
      />
      <div className={sidebarAfter || sidebarFolds || usesMargin ? "mt-4" : "mt-4 flex items-start gap-6"}>
        <div className="min-w-0 flex-1">
          <div
            aria-hidden={activeTab !== "dashboard"}
            aria-labelledby="issue-dashboard-tab"
            hidden={activeTab !== "dashboard"}
            id="issue-dashboard-panel"
            role="tabpanel"
          >
            {activatedTabs.dashboard ? (
              <React.Suspense fallback={null}>
                <DashboardTab active={activeTab === "dashboard"} issueKey={issueKey} page="today" />
              </React.Suspense>
            ) : null}
          </div>
          <div
            aria-hidden={activeTab !== "spec"}
            aria-labelledby="issue-spec-tab"
            hidden={activeTab !== "spec"}
            id="issue-spec-panel"
            role="tabpanel"
          >
            {activatedTabs.spec && !(artifactRoute !== undefined && !isPrimaryArtifactRoute) ? (
              <SpecDocument
                artifact={spec}
                askId={askId}
                commentId={commentId}
                highlightTerm={highlightTerm}
                isClosed={isClosed}
                issueKey={issueKey}
                onToolbarChange={handleSpecToolbarChange}
                owner={{ key: issueKey, kind: "issue" }}
                onVersionChange={(version) => {
                  setSpecShowDiff(false);
                  selectDocumentVersion(spec, version);
                }}
                showDiff={specShowDiff}
                version={isPrimaryArtifactRoute ? artifactRoute?.version : undefined}
              />
            ) : null}
          </div>
          <RoleDocumentPanel
            Tab={VerificationTab}
            activated={activatedTabs.verification}
            active={activeTab === "verification"}
            artifact={drawn.verification}
            isClosed={isClosed}
            issueKey={issueKey}
            onVersionChange={selectDocumentVersion}
            tab="verification"
          />
          <RoleDocumentPanel
            Tab={PlanTab}
            activated={activatedTabs.plan}
            active={activeTab === "plan"}
            artifact={drawn.plan}
            isClosed={isClosed}
            issueKey={issueKey}
            onVersionChange={selectDocumentVersion}
            tab="plan"
          />
          <div
            aria-hidden={activeTab !== "conversation"}
            aria-labelledby="issue-conversation-tab"
            hidden={activeTab !== "conversation"}
            id="issue-conversation-panel"
            role="tabpanel"
          >
            {activatedTabs.conversation ? (
              <ConversationTab
                issueArtifacts={issueArtifacts}
                focusItemId={conversationFocusItemId}
                {...(conversationHandoffId === undefined ? {} : { focusItemId: conversationHandoffId })}
                isClosed={isClosed}
                issueKey={issueKey}
                onFirstPlacement={forgetConversationScroll}
                state={state.data}
                visible={activeTab === "conversation"}
              />
            ) : null}
          </div>
          <div
            aria-hidden={activeTab !== "children"}
            aria-labelledby="issue-children-tab"
            hidden={activeTab !== "children"}
            id="issue-children-panel"
            role="tabpanel"
          >
            {activatedTabs.children ? <ChildrenTab issue={issue.data} /> : null}
          </div>
          <ArtifactRoutePanel
            active={activeTab === "artifacts"}
            artifact={artifactMissing ? undefined : routeDocument}
            artifactFailure={artifactFailure}
            artifactPending={artifactPending}
            artifactRoute={artifactRoute}
            documentHasWords={routeDocumentHasWords}
            isClosed={isClosed}
            isPrimaryArtifactRoute={isPrimaryArtifactRoute}
            mounted={activatedTabs.artifacts}
            onShowDiffChange={setArtifactShowDiff}
            route={route}
            showDiff={artifactShowDiff}
            toolbar={artifactToolbar}
          >
            {routeDocument?.kind === "doc" ? (
              <ArtifactDocument
                artifact={routeDocument}
                askId={askId}
                commentId={commentId}
                firstTextTiming={PANEL_CONTENT}
                onFirstText={setRouteDocumentHasWords}
                highlightTerm={highlightTerm}
                isClosed={isClosed}
                onToolbarChange={handleArtifactToolbarChange}
                owner={{ key: issueKey, kind: "issue" }}
                onVersionChange={(version) => {
                  setArtifactShowDiff(false);
                  selectDocumentVersion(routeDocument, version);
                }}
                showDiff={artifactShowDiff}
                version={artifactRoute?.version}
              />
            ) : null}
          </ArtifactRoutePanel>
          <div
            aria-hidden={activeTab !== "activity"}
            aria-labelledby="issue-activity-tab"
            hidden={activeTab !== "activity"}
            id="issue-activity-panel"
            role="tabpanel"
          >
            {activatedTabs.activity ? <ActivityTab issueKey={issueKey} state={state.data} /> : null}
          </div>
          <div
            aria-hidden={activeTab !== "decisions"}
            aria-labelledby="issue-decisions-tab"
            hidden={activeTab !== "decisions"}
            id="issue-decisions-panel"
            role="tabpanel"
          >
            {activatedTabs.decisions ? (
              <DecisionsPanel
                artifacts={issue.data?.artifacts ?? []}
                isClosed={isClosed}
                issueKey={issueKey}
              />
            ) : null}
          </div>
          <div
            aria-hidden={activeTab !== "collaborators"}
            aria-labelledby="issue-collaborators-tab"
            hidden={activeTab !== "collaborators"}
            id="issue-collaborators-panel"
            role="tabpanel"
          >
            {activatedTabs.collaborators ? <CollaboratorsTab issueKey={issueKey} /> : null}
          </div>
          <IssueReferencedBy issue={issue.data} />
        </div>
        {sidebarFolds || usesMargin || awaitsMargin ? null : (
          <aside
            aria-label="Issue properties"
            className={sidebarAfter
              ? `mt-4 w-full min-w-0 border-t pt-4 [overflow-anchor:none] ${borderDefault}`
              : `w-72 shrink-0 border-l pl-4 ${borderDefault}`}
            data-issue-sidebar-slot=""
            hidden={!sidebarOpen}
            ref={setSidebar}
          />
        )}
      </div>
    </section>
  );
}

function TabsSidebarHistory({
  issue,
  state,
}: {
  issue: IssueDetails;
  state: UserState | undefined;
}): ReactNode {
  const [showAll, setShowAll] = useState(false);
  const fold = useHandoffFold(issue.key, undefined);
  return (
    <SidebarGroup ownHeading={false} title="History">
      {showAll ? (
        <IssueHistory
          activityFollowing={undefined}
          addressed={undefined}
          fold={fold}
          issue={issue}
          item={undefined}
          open
          state={state}
          visitMark={stateForIssue(state, issue.key).last_read_seq}
        />
      ) : (
        <HistoryNewest fold={fold} issue={issue} onShowAll={() => setShowAll(true)} state={state} />
      )}
    </SidebarGroup>
  );
}
