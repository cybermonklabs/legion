import type { Artifact, IssueDetails } from "@legion/contracts";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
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
  parsePath,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { isReadRefusal } from "../../api/client";
import { issueCoverageQuery, issueQuery, pageIssueRead } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { KeptPanel } from "../../components/KeptPanel";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { tabButtonId } from "../../components/Tabs";
import { tabInReach } from "../../components/tab-in-reach";
import { useKeptElement } from "../../components/useKeptElement";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { WholeIssueRead } from "../../hooks/usePageIssueQuery";
import { type FirstLoadTrigger, firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { putTheBoxAt, whatScrolls, whereTheReaderIs } from "../../lib/readers-place";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, dockedRoom, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactRoutePanel } from "../artifacts/ArtifactRoutePanel";
import type { IssueDocumentAddress } from "../conversation/ConversationCards";
import { ConversationTab } from "../conversation/ConversationTab";
import { opensIssueDocumentQuote } from "../conversation/composer-model";
import {
  TreeReplacesListContext,
  useTreeReplacesList,
} from "../conversation-tree/tree-replaces-list";
import { TreeReplyProvider } from "../conversation-tree/tree-reply";
import { TreeWaits } from "../conversation-tree/tree-waits";
import type { TreeViewName, ViewPlan } from "../conversation-tree/views/TreeView";
import type { EditorHandle } from "../doc/editor";
import type { DocumentToolbar, ProofDocumentProps } from "../doc/ProofDocument";
import { FocusedNodeProvider } from "../issue-page/focused-node";
import { IssueLoadError } from "../issue-page/IssueLoadError";
import { ContinuedRedirect, FollowingReaderActsProvider } from "../issue-page/reader-acts";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { PlanTab } from "../plan/PlanTab";
import { ServingSteps } from "../plan/ServingSteps";
import { blockFragment } from "../refs/block-reference";
import { IssueFootReferences } from "../refs/IssueReferencedBy";
import {
  buildIssuePath,
  type IssueRoute,
  type IssueTab,
  parseIssuePath,
  treeRowOf,
  treeRowPath,
} from "../refs/page-routes";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { standsFailed, useReadFailure } from "../refs/reference-target";
import { referencedByWindow } from "../refs/referenced-by-pages";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { VerificationTab } from "../verification/VerificationTab";
import { ChildrenTab } from "./ChildrenTab";
import { CollaboratorsTab } from "./CollaboratorsTab";
import {
  keptConversationSwitch,
  useConversationPage,
  useThreadsRuledOut,
} from "./conversation-switch";
import { DecisionsPanel } from "./DecisionsPanel";
import { useDocumentsDrawn } from "./documents-drawn";
import { ItemMatchList } from "./ItemMatchList";
import { issueDocuments } from "./issue-documents";
import type { DecisionsParts, IssueHead, PageFrame, VerificationTreeProps } from "./issue-frame";
import { type ItemTabLanding, useItemTabLanding } from "./item-tab-landing";
import { stateForIssue } from "./pins";
import { useQueriedInView } from "./queried-in-view";
import { SpecToolbar } from "./SpecToolbar";
import { useShownOnce } from "./shown-once";
import { type TabChord, tabBindings } from "./tab-chords";
import { useBlockLanding } from "./useBlockLanding";
import { useIssueDetail } from "./useIssueDetail";
import {
  type ItemLanding,
  type ItemRoute,
  isItemRoute,
  queriedItem,
  useItemLanding,
} from "./useItemLanding";
import { useVerificationLanding } from "./verification-landing";

const ActivityTab = React.lazy(() =>
  import("../activity/ActivityTab").then((module) => ({ default: module.ActivityTab }))
);
const DashboardTab = React.lazy(() => import("../dashboard/DashboardTab"));
const ThreadsTab = React.lazy(() => import("../issue-threads/ThreadsTab"));
const ConversationTreeTab = React.lazy(() => import("../conversation-tree/ConversationTreeTab"));
const TreeViewTab = React.lazy(() => import("../conversation-tree/TreeViewTab"));
const PlanPanel = React.lazy(() => import("../plan/PlanPanel"));

function hasNothingToShow(
  read: Pick<UseQueryResult, "data" | "error" | "errorUpdateCount" | "isError">
): boolean {
  return standsFailed(read) || (read.isError && isReadRefusal(read.error));
}

export function IssuePage({ opened, ...frame }: PageFrame): ReactNode {
  const { hash, pathname, search } = useLocation();
  const threadsRuledOut = useThreadsRuledOut(search);
  const route = parseIssuePath(pathname, search);
  if (route === undefined || (route.kind === "threads" && threadsRuledOut)) {
    return (
      <section {...frame.root}>
        <div className={frame.inset}>
          <NotFoundPage />
        </div>
      </section>
    );
  }
  if (route.kind === "steps" && new URLSearchParams(search).has("task")) {
    return (
      <section {...frame.root}>
        {frame.Loading === undefined ? null : <frame.Loading contents={false} />}
        <Navigate
          replace
          to={{ hash, pathname: buildIssuePath({ key: route.key, kind: "plan" }), search }}
        />
      </section>
    );
  }
  return (
    <FollowingReaderActsProvider>
      <IssueDetail
        key={route.key}
        {...frame}
        route={opened === undefined ? route : opened(route, { hash, search })}
      />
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

const DOCUMENT_FIRST = { inDocument: true } as const;

function drawsItsDocument(route: IssueRoute, to: string, issue: IssueDetails): boolean {
  const { pathname = "", search = "" } = parsePath(to);
  const there = parseIssuePath(pathname, search);
  if (there === undefined) return false;
  const here = issueDocuments(route, issue);
  const landed = issueDocuments(there, issue);
  return (
    here.activeTab === landed.activeTab && here.drawn.artifacts?.id === landed.drawn.artifacts?.id
  );
}

function queriedLanding(
  route: IssueRoute,
  queried: ItemRoute,
  landing: ItemLanding | undefined,
  itemTab: ItemTabLanding | undefined,
  issue: IssueDetails
): string | undefined {
  const to =
    itemTab?.kind === "opens"
      ? itemTab.to
      : landing?.kind === "redirect" || landing?.kind === "rewrite"
        ? landing.to
        : undefined;
  if (to === undefined) {
    return landing?.kind === "turn" && itemTab === undefined ? buildIssuePath(queried) : undefined;
  }
  return landing?.kind === "redirect" && drawsItsDocument(route, to, issue) ? undefined : to;
}

const TAB_CHORDS: readonly TabChord[] = [
  { keys: "t c", label: "Conversation tab", tab: "conversation" },
  { keys: "t s", label: "Spec tab", tab: "spec" },
  { keys: "t k", label: "Verification tab", tab: "verification" },
  { keys: "t d", label: "Decisions tab", tab: "decisions" },
  { keys: ["t p", "t e"], label: "Plan tab", tab: "plan" },
  { keys: "t t", label: "Threads tab", tab: "threads" },
  { keys: "t h", label: "Children tab", tab: "children" },
  { keys: "t a", label: "Artifacts tab", tab: "artifacts" },
  { keys: "t v", label: "Activity tab", tab: "activity" },
  { keys: "t o", label: "Collaborators tab", tab: "collaborators" },
];

const PANEL_CONTENT = "issue-panel-content";
const BELOW_THE_TABS = "pt-2";
const DOCUMENT_PANEL = `space-y-6 ${BELOW_THE_TABS}`;
const PAGE_ERROR = "issue-page-error";

function RoleDocumentPanel({
  Tab,
  activated,
  active,
  artifact,
  children,
  isClosed,
  issueKey,
  onEditorHandle,
  onVersionChange,
  tab,
  waits = false,
}: {
  // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's standing results do not change
  Tab: (props: RoleDocumentTabProps) => ReactNode;
  activated: boolean;
  active: boolean;
  artifact: Artifact | undefined;
  children?: ReactNode;
  isClosed: boolean;
  issueKey: string;
  onEditorHandle?: ProofDocumentProps["onEditorHandle"];
  onVersionChange: (artifact: Artifact, version: number | null) => void;
  tab: "verification" | "plan";
  waits?: boolean;
}): ReactNode {
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  const [settledOn, setSettledOn] = useState<string>();
  return (
    <KeptPanel
      aria-labelledby={`issue-${tab}-tab`}
      className={DOCUMENT_PANEL}
      id={`issue-${tab}-panel`}
      shown={active && !waits}
    >
      {children}
      {activated ? (
        <Tab
          active={active}
          artifact={artifact}
          documentHasWords={waits ? undefined : documentHasWords}
          documentSettled={artifact === undefined || settledOn === artifact.id}
          issueKey={issueKey}
        >
          {artifact === undefined ? null : (
            <ArtifactDocument
              artifact={artifact}
              firstTextTiming={PANEL_CONTENT}
              onEditorHandle={onEditorHandle}
              onFirstText={setDocumentHasWords}
              ItemMatches={ItemMatchList}
              isClosed={isClosed}
              owner={{ key: issueKey, kind: "issue" }}
              paragraphsActive={active}
              onSettled={() => setSettledOn(artifact.id)}
              onVersionChange={(version) => onVersionChange(artifact, version)}
              showDiff={false}
              version={undefined}
            />
          )}
        </Tab>
      ) : null}
    </KeptPanel>
  );
}

function SpecDocument({
  besideTree,
  issueKey,
  trees,
  ...documentProps
}: Omit<
  Extract<ComponentProps<typeof ArtifactDocument>, { owner: { kind: "issue" } }>,
  "requirementCoverage"
> & {
  besideTree: boolean;
  issueKey: string;
  trees: boolean;
}): ReactNode {
  const coverage = useQuery(issueCoverageQuery(issueKey, trees));
  const failed = coverage.isError || coverage.errorUpdatedAt > coverage.dataUpdatedAt;
  const requirements =
    failed || coverage.data === undefined ? undefined : (coverage.data.requirements ?? []);
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  const [settledOn, setSettledOn] = useState<string>();
  const notesBelow = documentProps.version === undefined && settledOn === documentProps.artifact.id;
  return (
    <div className="space-y-4">
      <ArtifactDocument
        {...documentProps}
        firstTextTiming={PANEL_CONTENT}
        onFirstText={setDocumentHasWords}
        onSettled={() => setSettledOn(documentProps.artifact.id)}
        requirementCoverage={{ requirements }}
      />
      {notesBelow && failed ? (
        <QueryError
          error={coverage.error}
          message="Could not load the requirement coverage."
          onRetry={() => coverage.refetch()}
          retrying={coverage.isFetching}
        />
      ) : null}
      {notesBelow && !besideTree && requirements?.length === 0 ? (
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

const DETAILS_ADDRESSES: ReadonlySet<IssueRoute["kind"]> = new Set([
  "activity",
  "collaborators",
  "handoff",
]);

function useBodyUnderDetails(address: IssueRoute, detailsHoldHistory: boolean): IssueRoute {
  const opensDetails = detailsHoldHistory && DETAILS_ADDRESSES.has(address.kind);
  const [body, setBody] = useState<IssueRoute>(() => ({ key: address.key, kind: "dashboard" }));
  const under: IssueRoute = !opensDetails
    ? address
    : body.key === address.key
      ? body
      : { key: address.key, kind: "dashboard" };
  if (JSON.stringify(body) !== JSON.stringify(under)) setBody(under);
  return under;
}

function PlainTree({ children }: VerificationTreeProps): ReactNode {
  return children;
}

function IssueDetail({
  Decisions,
  Frame,
  Loading,
  OverPanels,
  TabRow,
  Verification = VerificationTab,
  VerificationTree = PlainTree,
  body,
  contentsInSheet,
  dashboard,
  detailsHoldHistory = false,
  inset,
  moreWords,
  planChart = false,
  root,
  route: address,
  threadsInset = "",
}: Omit<PageFrame, "opened"> & { readonly route: IssueRoute }): ReactNode {
  const whole = dashboard === "new";
  const route = useBodyUnderDetails(address, detailsHoldHistory);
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
  } = useIssueDetail(route, whole);
  const { hash, search } = useLocation();
  const queried = queriedItem(route, search);
  const landing = useItemLanding(queried ?? route, issue.data);
  const conversationPage = useConversationPage(route.key, issue.data, drawn, search);
  const navigation = useNavigationState();
  const itemTab = useItemTabLanding(queried ?? route, landing, conversationPage, {
    historyInDetails: detailsHoldHistory,
    search,
    state: queried === undefined ? navigation : DOCUMENT_FIRST,
  });
  const waitsOnThreads =
    queried === undefined
      ? itemTab?.kind === "waits"
      : conversationPage.threads === undefined &&
        (route.kind === "threads" || route.kind === "handoff");
  const queriedInView = useQueriedInView(route, queried);
  const queriedSettles =
    queried !== undefined &&
    itemTab?.kind !== "waits" &&
    conversationPage.threads !== undefined &&
    queriedInView !== undefined;
  const bodyShown = useShownOnce(
    whole &&
      issue.data !== undefined &&
      !state.isPending &&
      landing?.kind !== "pending" &&
      !waitsOnThreads
  );
  const { pathname } = usePageAddress();
  const conversationTree =
    route.kind === "conversation" && opensIssueDocumentQuote(navigation)
      ? false
      : conversationPage.tree;
  const treeViews = conversationPage.views;
  const blockLanding = useBlockLanding(address, issue.data, conversationTree, whole);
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
  const queryClient = useQueryClient();
  const panelScroll = useRef<Partial<Record<IssueTab, number>>>({});
  const page = useRef<HTMLElement>(null);
  const [over, holdOver] = useKeptElement<HTMLDivElement>();
  const [beside, holdBeside] = useKeptElement<HTMLDivElement>();
  const planEditor = useRef<EditorHandle | undefined>(undefined);
  const [knownPlan, setKnownPlan] = useState<string>();
  const theBoxThatScrollsIt = useCallback(
    () => (page.current === null ? null : whatScrolls(page.current)),
    []
  );
  const keepScroll = () => {
    panelScroll.current[activeTab] = whereTheReaderIs(theBoxThatScrollsIt());
  };
  const verifyAt = useVerificationLanding(issue.data?.key ?? route.key, panelScroll, () =>
    whereTheReaderIs(theBoxThatScrollsIt())
  );
  const showTab = (tab: IssueTab) =>
    navigate({
      pathname: buildIssuePath({ key: issue.data?.key ?? route.key, kind: tab }),
      search: keptConversationSwitch(search),
    });
  const [specShowDiff, setSpecShowDiff] = useState(false);
  const [specToolbar, setSpecToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const [artifactShowDiff, setArtifactShowDiff] = useState(false);
  const [artifactToolbar, setArtifactToolbar] = useState<DocumentToolbar | undefined>(undefined);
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

  useKeymapScope("issue");
  useKeymap("issue", tabBindings(TAB_CHORDS));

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
    threads: activeTab === "threads",
    verification: activeTab === "verification",
  }));
  if (!activatedTabs[activeTab]) {
    setActivatedTabs({ ...activatedTabs, [activeTab]: true });
  }
  const documentsDrawn = useDocumentsDrawn(conversationPage, drawn, activatedTabs);
  const treeReplacesList = useTreeReplacesList(
    activatedTabs.conversation === true && conversationTree === false
  );
  const issueRead = pageIssueRead(route.key, whole, documentAddressesOf);
  const issueFailure = useReadFailure(issueRead.queryKey, issue);
  const documentAddresses = useQuery(issueRead).data;
  const issueArtifacts = useMemo(
    () => new Map((documentAddresses ?? []).map((address) => [address.id, address])),
    [documentAddresses]
  );

  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  const footPages = useMemo(
    () =>
      moreWords === undefined ? undefined : { window: referencedByWindow(), words: moreWords },
    [moreWords]
  );
  const fills = activeTab === "threads";
  const framed = (children: ReactNode, head?: IssueHead, waiting?: ReactNode) => (
    <WholeIssueRead.Provider value={whole}>
      <section className={fills ? "flex min-h-0 flex-1 flex-col" : undefined} ref={page} {...root}>
        <FocusedNodeProvider>
          <TreeReplyProvider
            show={() => showTab("conversation")}
            threads={conversationPage.threads === true}
            writes={conversationTree === true && issue.data?.closed_at === null}
          >
            <div className="contents" ref={holdOver} />
            <Frame beside={beside} head={head} over={over} route={route} />
            {waiting}
            <div className={`flex min-w-0 ${fills ? "min-h-0 flex-1" : "items-start"}`}>
              <div
                className={`min-w-0 flex-1 ${inset} ${fills ? "flex min-h-0 flex-col" : (body?.className ?? "")}`}
                data-testid="issue-body"
                {...(fills ? {} : body?.attributes)}
              >
                {children}
              </div>
              <div className="flex shrink-0 self-stretch empty:hidden" ref={holdBeside} />
            </div>
          </TreeReplyProvider>
        </FocusedNodeProvider>
      </section>
    </WholeIssueRead.Provider>
  );

  const withFiles = { exact: true, queryKey: issueQuery(route.key, true).queryKey };
  const readAgain = () =>
    Promise.all([
      issue.refetch(),
      state.refetch(),
      ...(whole ? [] : [queryClient.refetchQueries(withFiles)]),
    ]);
  if (hasNothingToShow(issue) || hasNothingToShow(state)) {
    return framed(
      <IssueLoadError
        elementTiming={PAGE_ERROR}
        error={issueFailure?.error ?? state.error}
        issueKey={route.key}
        onRetry={readAgain}
        retrying={issue.isFetching || state.isFetching}
      />
    );
  }
  if (
    issue.isPending ||
    state.isPending ||
    (queried === undefined && landing?.kind === "pending" && !bodyShown) ||
    waitsOnThreads
  ) {
    if (Loading === undefined) return framed(<LoadingLine>Loading issue…</LoadingLine>);
    const contents = activeTab === "conversation" && conversationTree !== false;
    return framed(
      <Loading contents={contents} part="body" />,
      undefined,
      <Loading contents={contents} part="head" />
    );
  }
  if (issue.data === undefined) {
    return framed(
      <p className={dangerText} {...{ elementtiming: PAGE_ERROR }}>
        Could not load this issue.
      </p>
    );
  }
  if (route.kind === "threads" && !conversationPage.threads) return framed(<NotFoundPage />);
  if (landing?.kind === "redirect" && landing.owner !== undefined) {
    return framed(<ContinuedRedirect to={landing.to} />);
  }
  if (queried === undefined && itemTab?.kind === "opens") {
    return framed(<Navigate replace to={itemTab.to} />);
  }
  if (queried === undefined && (landing?.kind === "redirect" || landing?.kind === "rewrite")) {
    return framed(<Navigate replace to={landing.to} />);
  }
  const queriedGoes =
    queried !== undefined && queriedSettles && !queriedInView
      ? queriedLanding(route, queried, landing, itemTab, issue.data)
      : undefined;
  const queriedAbsent =
    queried !== undefined &&
    queriedSettles &&
    (landing?.kind === "missing" || landing?.kind === "unavailable")
      ? landing
      : undefined;
  if (
    route.kind === "issue" &&
    conversationTree === true &&
    !conversationPage.written &&
    !documentsDrawn.spec &&
    askId === undefined &&
    commentId === undefined &&
    hash === ""
  ) {
    return framed(
      <Navigate
        replace
        to={{ pathname: buildIssuePath({ key: route.key, kind: "conversation" }), search }}
      />
    );
  }
  if (isItemRoute(route) && landing?.kind === "ambiguous") {
    return framed(<ItemMatchList candidates={landing.candidates} route={route} />);
  }
  if (isItemRoute(route) && (landing?.kind === "missing" || landing?.kind === "unavailable")) {
    return framed(<ItemLandingFailure landing={landing} route={route} />);
  }

  const spec = drawn.spec;
  const routeDocument = drawn.artifacts;
  if (spec === undefined) {
    return framed(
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
  const treeRowHref = (rowId: string) => treeRowPath(issueKey, rowId);
  const planStepHref = (stepId: string) =>
    `${buildIssuePath({ key: issueKey, kind: "plan" })}${keptConversationSwitch(search)}${blockFragment(stepId)}`;
  const openPlanStep = (stepId: string) => {
    navigate(planStepHref(stepId), { replace: hash === blockFragment(stepId) });
    planEditor.current?.focusBlock(stepId);
  };
  const treeView = (view: TreeViewName, plan?: ViewPlan, onDrawn?: () => void) =>
    activatedTabs[view] && documentsDrawn.treeShown ? (
      <React.Suspense fallback={null}>
        <TreeViewTab
          hrefOf={treeRowHref}
          isClosed={isClosed}
          issueKey={issueKey}
          onOpen={(rowId) => {
            panelScroll.current[view] = whereTheReaderIs(theBoxThatScrollsIt());
            navigate(treeRowHref(rowId));
          }}
          onDrawn={onDrawn}
          onVerify={view === "spec" ? verifyAt.onVerify : undefined}
          plan={plan}
          target={view === "verification" ? verifyAt.target : undefined}
          verifyHrefOf={view === "spec" ? verifyAt.verifyHrefOf : undefined}
          view={view}
          visible={activeTab === view}
        />
      </React.Suspense>
    ) : null;

  const footShown = activeTab !== "threads" && activeTab !== "artifacts";
  const composerDocked =
    queriedAbsent === undefined && activeTab === "conversation" && conversationTree === false;
  const decisionsInTree = treeView("decisions");
  const decisionsPanel = (parts?: DecisionsParts) => (
    <DecisionsPanel
      besideTree={treeViews !== "today"}
      artifacts={issue.data?.artifacts ?? []}
      isClosed={isClosed}
      issueKey={issueKey}
      parts={parts}
    />
  );

  const tabRow = (
    <TabRow
      activeTab={activeTab}
      issue={issue.data}
      onBeforeTabChange={keepScroll}
      onSelect={showTab}
      page={conversationPage}
    />
  );
  const foot = (
    <div className={composerDocked ? `${dockedRoom} pb-(--docked-room)` : undefined}>
      <IssueFootReferences
        handTo={() => tabInReach("issue", activeTab)}
        issueKey={issueKey}
        pages={footPages}
        shown={footShown}
      />
    </div>
  );
  const head = {
    issue: issue.data,
    spec,
    specVersion: isPrimaryArtifactRoute ? artifactRoute?.version : undefined,
    state: issueState,
  };
  if (queried !== undefined && queriedAbsent !== undefined) {
    return framed(
      <>
        {tabRow}
        <KeptPanel
          aria-labelledby={tabButtonId("issue", activeTab)}
          id={`issue-${activeTab}-panel`}
          key="absent"
          shown
        >
          <ItemLandingFailure landing={queriedAbsent} route={queried} />
        </KeptPanel>
        {foot}
      </>,
      head
    );
  }

  return framed(
    <>
      {tabRow}
      {issue.isError || state.isError ? (
        <div className={BELOW_THE_TABS}>
          <QueryError
            message="Could not refresh this issue. Showing what was last loaded."
            onRetry={readAgain}
            retrying={issue.isFetching || state.isFetching}
          />
        </div>
      ) : null}
      {OverPanels === undefined ? null : <OverPanels activeTab={activeTab} issue={issue.data} />}
      <div className={footShown ? "min-h-dvh" : "contents"}>
        <KeptPanel
          aria-labelledby="issue-dashboard-tab"
          className={BELOW_THE_TABS}
          id="issue-dashboard-panel"
          shown={activeTab === "dashboard"}
        >
          {activatedTabs.dashboard ? (
            <React.Suspense fallback={null}>
              <DashboardTab
                active={activeTab === "dashboard"}
                issueKey={issueKey}
                page={dashboard}
                views={treeViews}
              />
            </React.Suspense>
          ) : null}
        </KeptPanel>
        <KeptPanel
          aria-labelledby="issue-conversation-tab"
          id="issue-conversation-panel"
          shown={activeTab === "conversation"}
        >
          {activatedTabs.conversation ? (
            conversationTree === undefined ? (
              <p className={textMutedOnCanvas}>Loading conversation…</p>
            ) : conversationTree ? (
              <React.Suspense fallback={<TreeWaits Loading={Loading} />}>
                <TreeReplacesListContext.Provider value={treeReplacesList}>
                  <ConversationTreeTab
                    Loading={Loading}
                    contentsInSheet={contentsInSheet}
                    isClosed={isClosed}
                    issueKey={issueKey}
                    target={treeRowOf(search)}
                    {...(isItemRoute(route) ? { turn: route } : {})}
                    visible={activeTab === "conversation"}
                  />
                </TreeReplacesListContext.Provider>
              </React.Suspense>
            ) : (
              <ConversationTab
                issueArtifacts={issueArtifacts}
                focusItemId={conversationFocusItemId}
                {...(conversationHandoffId === undefined
                  ? {}
                  : { focusItemId: conversationHandoffId })}
                isClosed={isClosed}
                issueKey={issueKey}
                onFirstPlacement={forgetConversationScroll}
                state={state.data}
                visible={activeTab === "conversation"}
              />
            )
          ) : null}
        </KeptPanel>
        <KeptPanel
          aria-labelledby="issue-spec-tab"
          className={DOCUMENT_PANEL}
          id="issue-spec-panel"
          shown={activeTab === "spec"}
        >
          {specToolbar !== undefined ? (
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
          ) : null}
          {treeView("spec")}
          {documentsDrawn.spec && !(artifactRoute !== undefined && !isPrimaryArtifactRoute) ? (
            <SpecDocument
              artifact={spec}
              askId={askId}
              besideTree={documentsDrawn.treeShown}
              commentId={commentId}
              highlightTerm={highlightTerm}
              ItemMatches={ItemMatchList}
              isClosed={isClosed}
              issueKey={issueKey}
              onToolbarChange={handleSpecToolbarChange}
              owner={{ key: issueKey, kind: "issue" }}
              paragraphsActive={activeTab === "spec"}
              onVersionChange={(version) => {
                setSpecShowDiff(false);
                selectDocumentVersion(spec, version);
              }}
              showDiff={specShowDiff}
              trees={dashboard === "new"}
              version={isPrimaryArtifactRoute ? artifactRoute?.version : undefined}
            />
          ) : null}
        </KeptPanel>
        <RoleDocumentPanel
          Tab={Verification}
          activated={documentsDrawn.verification}
          active={activeTab === "verification"}
          artifact={drawn.verification}
          isClosed={isClosed}
          issueKey={issueKey}
          onVersionChange={selectDocumentVersion}
          tab="verification"
        >
          {documentsDrawn.verificationWithoutTree ? null : (
            <VerificationTree active={activeTab === "verification"}>
              {treeView("verification")}
            </VerificationTree>
          )}
        </RoleDocumentPanel>
        {planChart ? (
          <KeptPanel
            aria-labelledby="issue-plan-tab"
            className={DOCUMENT_PANEL}
            id="issue-plan-panel"
            shown={activeTab === "plan"}
          >
            {activatedTabs.plan ? (
              <React.Suspense fallback={null}>
                <PlanPanel active={activeTab === "plan"} issue={issue.data} />
              </React.Suspense>
            ) : null}
          </KeptPanel>
        ) : (
          <RoleDocumentPanel
            Tab={PlanTab}
            activated={activatedTabs.plan}
            active={activeTab === "plan"}
            artifact={drawn.plan}
            isClosed={isClosed}
            issueKey={issueKey}
            onEditorHandle={(editor) => {
              planEditor.current = editor;
            }}
            onVersionChange={selectDocumentVersion}
            tab="plan"
            waits={treeViews !== "today" && drawn.plan !== undefined && knownPlan !== drawn.plan.id}
          >
            {drawn.plan === undefined || !activatedTabs.plan ? null : (
              <ServingSteps
                artifact={drawn.plan}
                inTree={treeViews !== "today"}
                issueKey={issueKey}
                key={drawn.plan.id}
                onKnown={setKnownPlan}
              >
                {(steps, onDrawn) =>
                  treeView("plan", { hrefOf: planStepHref, onOpen: openPlanStep, steps }, onDrawn)
                }
              </ServingSteps>
            )}
          </RoleDocumentPanel>
        )}
        <KeptPanel
          aria-labelledby="issue-decisions-tab"
          className={DOCUMENT_PANEL}
          id="issue-decisions-panel"
          shown={activeTab === "decisions"}
        >
          {decisionsInTree}
          {activatedTabs.decisions && treeViews !== "wait" ? (
            Decisions === undefined ? (
              decisionsPanel()
            ) : (
              <Decisions issueKey={issueKey}>{decisionsPanel}</Decisions>
            )
          ) : null}
        </KeptPanel>
        {activatedTabs.threads ? (
          <KeptPanel
            aria-labelledby="issue-threads-tab"
            className={
              activeTab === "threads" ? `flex min-h-0 flex-1 flex-col ${threadsInset}` : undefined
            }
            id="issue-threads-panel"
            shown={activeTab === "threads"}
          >
            <React.Suspense fallback={null}>
              <ThreadsTab
                issueKey={issueKey}
                priorities={{
                  priority: issue.data.priority,
                  priority_from: issue.data.priority_from ?? null,
                  resolved_priority: issue.data.resolved_priority ?? null,
                }}
                record={route.kind === "threads" ? route.record : undefined}
                title={issue.data.title}
              />
            </React.Suspense>
          </KeptPanel>
        ) : null}
        <KeptPanel
          aria-labelledby="issue-children-tab"
          id="issue-children-panel"
          shown={activeTab === "children"}
        >
          {activatedTabs.children ? <ChildrenTab issue={issue.data} /> : null}
        </KeptPanel>
        <ArtifactRoutePanel
          active={activeTab === "artifacts"}
          artifact={artifactMissing ? undefined : routeDocument}
          artifactFailure={artifactFailure}
          artifactPending={artifactPending}
          artifactRoute={artifactRoute}
          documentHasWords={routeDocumentHasWords}
          isClosed={isClosed}
          isPrimaryArtifactRoute={isPrimaryArtifactRoute}
          listSearch={keptConversationSwitch(search)}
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
              ItemMatches={ItemMatchList}
              isClosed={isClosed}
              onToolbarChange={handleArtifactToolbarChange}
              owner={{ key: issueKey, kind: "issue" }}
              paragraphsActive={activeTab === "artifacts"}
              onVersionChange={(version) => {
                setArtifactShowDiff(false);
                selectDocumentVersion(routeDocument, version);
              }}
              showDiff={artifactShowDiff}
              version={artifactRoute?.version}
            />
          ) : null}
        </ArtifactRoutePanel>
        <KeptPanel
          aria-labelledby="issue-activity-tab"
          className={BELOW_THE_TABS}
          id="issue-activity-panel"
          shown={activeTab === "activity"}
        >
          {activatedTabs.activity ? (
            <React.Suspense fallback={<p className={textMutedOnCanvas}>Loading activity…</p>}>
              <ActivityTab issueKey={issueKey} state={state.data} />
            </React.Suspense>
          ) : null}
        </KeptPanel>
        <KeptPanel
          aria-labelledby="issue-collaborators-tab"
          className={BELOW_THE_TABS}
          id="issue-collaborators-panel"
          shown={activeTab === "collaborators"}
        >
          {activatedTabs.collaborators ? <CollaboratorsTab issueKey={issueKey} /> : null}
        </KeptPanel>
      </div>
      {queriedGoes === undefined ? null : <Navigate replace to={queriedGoes} />}
      {blockLanding === undefined ? null : <Navigate replace to={blockLanding} />}
      {foot}
    </>,
    head
  );
}
