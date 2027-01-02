import type { Artifact, IssueDetails, IssuePriority } from "@legion/contracts";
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
  parsePath,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { currentTextKey } from "../../api/artifact-version";
import { usePageRead } from "../../api/page-error";
import { issueCoverageQuery, issueQuery, userStateQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { KeptPanel } from "../../components/KeptPanel";
import { LoadingLine } from "../../components/LoadingLine";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { PageError } from "../../components/PageError";
import { tabButtonId } from "../../components/Tabs";
import { type KeyBinding, takesPageKeys, useKeymap, useKeymapScope } from "../../hooks/keymap";
import { RowReadsProvider } from "../../hooks/row-reads";
import { type FirstLoadTrigger, firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { useNavigationState, usePageAddress } from "../../lib/page-address";
import { putTheBoxAt, whatScrolls, whereTheReaderIs } from "../../lib/readers-place";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderStrong,
  dangerText,
  dockedRoom,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactRoutePanel } from "../artifacts/ArtifactRoutePanel";
import type { IssueDocumentAddress } from "../conversation/ConversationCards";
import { ConversationTab } from "../conversation/ConversationTab";
import { opensIssueDocumentQuote } from "../conversation/composer-model";
import type { TreeViewName, ViewPlan } from "../conversation-tree/views/TreeView";
import type { EditorHandle } from "../doc/editor";
import type { DocumentToolbar, ProofDocumentProps } from "../doc/ProofDocument";
import { outsideAskCard } from "../inbox/ask-card";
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
  isTreeModeKind,
  parseIssuePath,
  treeRowOf,
  treeRowPath,
} from "../refs/page-routes";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { DismissNotice, FootNotice } from "../shell/FootNotice";
import { NotFoundPage, NotFoundView } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useSelectionBarKeys } from "../threads/quote-reply";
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
import { IssueHeader, STATUS_TRIGGER_SELECTOR } from "./IssueHeader";
import { IssueRefreshFailed } from "./IssueRefreshFailed";
import { IssueTabs } from "./IssueTabs";
import { ItemMatchList } from "./ItemMatchList";
import { issueDocuments } from "./issue-documents";
import { issuePriority } from "./issue-priority";
import { type ItemTabLanding, useItemTabLanding } from "./item-tab-landing";
import { stateForIssue } from "./pins";
import { SpecToolbar } from "./SpecToolbar";
import { useIssueDetail } from "./useIssueDetail";
import { useIssuePriority } from "./useIssuePriority";
import {
  type ItemLanding,
  type ItemRoute,
  isItemRoute,
  queriedItem,
  useItemLanding,
} from "./useItemLanding";

const ActivityTab = React.lazy(() =>
  import("../activity/ActivityTab").then((module) => ({ default: module.ActivityTab }))
);
const DashboardTab = React.lazy(() => import("../dashboard/DashboardTab"));
const ThreadsTab = React.lazy(() => import("../issue-threads/ThreadsTab"));
const ConversationTreeTab = React.lazy(() => import("../conversation-tree/ConversationTreeTab"));
const TreeViewTab = React.lazy(() => import("../conversation-tree/TreeViewTab"));

function OpenedOn({ children }: { children: (openedOn: Element | null) => ReactNode }): ReactNode {
  const [openedOn] = useState(() => document.activeElement);
  return children(openedOn);
}

export function IssuePage(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const threadsRuledOut = useThreadsRuledOut(search);
  const route = parseIssuePath(pathname, search);
  if (route === undefined) {
    return <NotFoundPage />;
  }
  if (route.kind === "threads" && threadsRuledOut) return <NotFoundPage />;
  if (route.kind === "steps" && new URLSearchParams(search).has("task")) {
    return (
      <Navigate
        replace
        to={{ hash, pathname: buildIssuePath({ key: route.key, kind: "plan" }), search }}
      />
    );
  }
  return (
    <FollowingReaderActsProvider>
      <RowReadsProvider key={route.key}>
        <IssueDetail route={route} />
      </RowReadsProvider>
    </FollowingReaderActsProvider>
  );
}

const itemNoun: Record<ItemRoute["kind"], string> = {
  ask: "Ask",
  comment: "Comment",
  message: "Message",
};

type FailedRead = Extract<ItemLanding, { kind: "unavailable" }>;

function ItemReadError({ landing, noun }: { landing: FailedRead; noun: string }): ReactNode {
  return <PageError message={`Couldn't load this ${noun.toLowerCase()}.`} reads={[landing.read]} />;
}

function ItemReadNotice(read: { landing: FailedRead; noun: string }): ReactNode {
  const [dismissed, setDismissed] = useState(false);
  return dismissed ? null : (
    <FootNotice className={`flex items-center justify-between gap-3 ${borderStrong}`} layer="read">
      <ItemReadError {...read} />
      <DismissNotice onDismiss={() => setDismissed(true)} />
    </FootNotice>
  );
}

const missingWords = (route: ItemRoute) => {
  const noun = itemNoun[route.kind];
  return {
    backLabel: `Back to ${route.key}`,
    backTo: `/issues/${route.key}`,
    detail: `That link doesn't name ${route.kind === "ask" ? "an" : "a"} ${noun.toLowerCase()} on ${route.key} — it may have been deleted.`,
    title: `${noun} not found`,
  };
};

const readsOfMissing = ({ read }: Extract<ItemLanding, { kind: "missing" }>) =>
  read === undefined ? [] : [read];

function ItemLandingFailure({
  landing,
  route,
}: {
  landing: Extract<ItemLanding, { kind: "missing" | "unavailable" }>;
  route: ItemRoute;
}): ReactNode {
  if (landing.kind === "missing") {
    return <NotFoundPage {...missingWords(route)} reads={readsOfMissing(landing)} />;
  }
  const noun = itemNoun[route.kind];
  return (
    <section>
      <h1
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        {...{ elementtiming: PAGE_ERROR }}
      >
        Couldn&apos;t load this {noun.toLowerCase()}
      </h1>
      <div className="mt-2">
        <ItemReadError landing={landing} noun={noun} />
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

const HEADER = "[data-issue-header]";
const LABELS_TRIGGER = 'button[aria-label="Edit labels"]';
const PIN_TOGGLE = 'button[aria-label="Pin issue"], button[aria-label="Unpin issue"]';
const TITLE_BUTTON = 'button[aria-label="Edit title"]';

function usableControl(selector: string): HTMLElement | null {
  const node = document.querySelector(HEADER)?.querySelector<HTMLElement>(selector);
  if (node == null || node.matches('[aria-disabled="true"]')) {
    return null;
  }
  const refused =
    node.getAttribute("aria-disabled") === "true" ||
    (node instanceof HTMLButtonElement && node.disabled);
  return refused ? null : node;
}

function outsideInputsAndAskCards(): boolean {
  return !takesPageKeys(document.activeElement) && outsideAskCard();
}

const tabChords: readonly { keys: KeyBinding["keys"]; label: string; tab: IssueTab }[] = [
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
const DOCUMENT_PANEL = "space-y-6 pt-2";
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
  ...documentProps
}: Omit<
  Extract<ComponentProps<typeof ArtifactDocument>, { owner: { kind: "issue" } }>,
  "requirementCoverage"
> & {
  besideTree: boolean;
  issueKey: string;
}): ReactNode {
  const coverageQuery = issueCoverageQuery(issueKey, false);
  const coverage = useQuery(coverageQuery);
  const { replaced } = usePageRead(coverageQuery.queryKey, coverage);
  const requirements =
    replaced || coverage.data === undefined ? undefined : (coverage.data.requirements ?? []);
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
      {live && replaced ? (
        <p className={dangerText}>Could not load the requirement coverage.</p>
      ) : null}
      {live && !besideTree && requirements?.length === 0 ? (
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
    artifactRead,
    artifactReadKey,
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
  const { hash, search } = useLocation();
  const queried = queriedItem(route, search);
  const landing = useItemLanding(queried ?? route, issue.data);
  const conversationPage = useConversationPage(route.key, issue.data, drawn, search);
  const navigation = useNavigationState();
  const itemTab = useItemTabLanding(queried ?? route, landing, conversationPage, {
    search,
    state: queried === undefined ? navigation : DOCUMENT_FIRST,
  });
  const waitsOnThreads =
    queried === undefined
      ? itemTab?.kind === "waits"
      : conversationPage.threads === undefined &&
        (route.kind === "threads" || route.kind === "handoff");
  const queriedSettles =
    queried !== undefined && itemTab?.kind !== "waits" && conversationPage.threads !== undefined;
  const { pathname } = usePageAddress();
  const conversationTree =
    route.kind === "conversation" && opensIssueDocumentQuote(navigation)
      ? false
      : conversationPage.tree;
  const treeViews = conversationPage.views;
  const pushed = useNavigationType() === NavigationType.Push;
  const loadTrigger = useRef<FirstLoadTrigger | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the address is the trigger; how the router reached it is read as it stands, since a move of the query alone starts no load
  useEffect(() => {
    loadTrigger.current = firstLoadTrigger(pathname, { pushed });
  }, [pathname]);
  const issueRead = usePageRead(issueQuery(route.key).queryKey, issue);
  const stateRead = usePageRead(userStateQuery().queryKey, state);
  const answered = issueRead.kind !== "loading";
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
    !issueRead.replaced &&
      !stateRead.replaced &&
      (issue.isPending || state.isPending || artifactRead?.kind === "loading") &&
      activeTab in drawn
  );
  const navigate = useNavigate();
  const panelScroll = useRef<Partial<Record<IssueTab, number>>>({});
  const page = useRef<HTMLElement>(null);
  const planEditor = useRef<EditorHandle | undefined>(undefined);
  const [knownPlan, setKnownPlan] = useState<string>();
  const theBoxThatScrollsIt = useCallback(
    () => (page.current === null ? null : whatScrolls(page.current)),
    []
  );
  const keepScroll = () => {
    panelScroll.current[activeTab] = whereTheReaderIs(theBoxThatScrollsIt());
  };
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
      run: () => usableControl(LABELS_TRIGGER)?.click(),
      when: () => usableControl(LABELS_TRIGGER) !== null,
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
    threads: activeTab === "threads",
    verification: activeTab === "verification",
  }));
  if (!activatedTabs[activeTab]) {
    setActivatedTabs({ ...activatedTabs, [activeTab]: true });
  }
  const documentsDrawn = useDocumentsDrawn(conversationPage, drawn, activatedTabs);
  const documentAddresses = useQuery({
    ...issueQuery(route.key),
    select: documentAddressesOf,
  }).data;
  const issueArtifacts = useMemo(
    () => new Map((documentAddresses ?? []).map((address) => [address.id, address])),
    [documentAddresses]
  );

  useDocumentTitle(
    issue.data === undefined || issueRead.replaced
      ? "Dispatch"
      : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  if (issueRead.replaced || stateRead.replaced) {
    return (
      <IssueLoadError
        elementTiming={PAGE_ERROR}
        error={issueRead.error}
        issueKey={route.key}
        reads={[issueRead, stateRead]}
      />
    );
  }
  if (
    issue.isPending ||
    state.isPending ||
    (queried === undefined && landing?.kind === "pending") ||
    waitsOnThreads
  ) {
    return <LoadingLine>Loading issue…</LoadingLine>;
  }
  if (issue.data === undefined) {
    return (
      <p className={dangerText} {...{ elementtiming: PAGE_ERROR }}>
        Could not load this issue.
      </p>
    );
  }
  if (route.kind === "threads" && !conversationPage.threads) return <NotFoundPage />;
  if (landing?.kind === "redirect" && landing.owner !== undefined) {
    return <ContinuedRedirect to={landing.to} />;
  }
  if (queried === undefined && itemTab?.kind === "opens") {
    return <Navigate replace to={itemTab.to} />;
  }
  if (queried === undefined && (landing?.kind === "redirect" || landing?.kind === "rewrite")) {
    return <Navigate replace to={landing.to} />;
  }
  const queriedGoes =
    queried !== undefined && queriedSettles
      ? queriedLanding(route, queried, landing, itemTab, issue.data)
      : undefined;
  const queriedFailure = queriedSettles && landing?.kind === "unavailable" ? landing : undefined;
  const queriedMissing = queriedSettles && landing?.kind === "missing";
  if (
    route.kind === "issue" &&
    conversationTree === true &&
    !conversationPage.written &&
    !documentsDrawn.spec &&
    askId === undefined &&
    commentId === undefined &&
    hash === ""
  ) {
    return (
      <Navigate
        replace
        to={{ pathname: buildIssuePath({ key: route.key, kind: "conversation" }), search }}
      />
    );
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
  const specVersion = isPrimaryArtifactRoute ? artifactRoute?.version : undefined;
  const selectDocumentVersion = (artifact: Artifact, version: number | null) =>
    navigate(buildReferencePath(documentRoute(artifact, version ?? undefined)));
  const treeRowHref = (rowId: string) => treeRowPath(issueKey, rowId);
  const drawsTreeView = (view: string) =>
    documentsDrawn.treeShown &&
    !(view === "verification" && documentsDrawn.verificationWithoutTree);
  const planShown = activeTab === "plan" ? drawn.plan : undefined;
  const planStepHref = (stepId: string) =>
    `${buildIssuePath({ key: issueKey, kind: "plan" })}${keptConversationSwitch(search)}${blockFragment(stepId)}`;
  const openPlanStep = (stepId: string) => {
    navigate(planStepHref(stepId), { replace: hash === blockFragment(stepId) });
    planEditor.current?.focusBlock(stepId);
  };
  const treeView = (view: TreeViewName, plan?: ViewPlan, onDrawn?: () => void) =>
    activatedTabs[view] && drawsTreeView(view) ? (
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
          plan={plan}
          view={view}
          visible={activeTab === view}
        />
      </React.Suspense>
    ) : null;

  const footShown = activeTab !== "threads" && activeTab !== "artifacts";
  const sectionClass =
    activeTab === "threads" ? "flex min-h-0 flex-1 flex-col" : footShown ? "min-h-dvh" : undefined;
  const composerDocked =
    !queriedMissing && activeTab === "conversation" && conversationTree === false;
  const foot = (
    <div className={composerDocked ? `${dockedRoom} pb-(--docked-room)` : undefined}>
      <IssueFootReferences
        handTo={() => document.getElementById(tabButtonId("issue", activeTab))}
        issueKey={issueKey}
        shown={footShown}
      />
    </div>
  );
  const head = (
    <>
      <IssueRefreshFailed
        drawsTree={
          activeTab === "conversation"
            ? conversationTree === true
            : (isTreeModeKind(activeTab) || planShown !== undefined) && drawsTreeView(activeTab)
        }
        issueKey={issueKey}
        plan={planShown}
        reads={
          landing?.kind === "turn" ? [issueRead, stateRead, landing.read] : [issueRead, stateRead]
        }
      />
      <IssueHeader
        documentArtifact={spec}
        documentPageVersion={specVersion}
        documentReads={
          activeTab === "spec" && specShowDiff && specVersion !== undefined
            ? [currentTextKey(spec.id)]
            : undefined
        }
        isClosed={isClosed}
        issue={issue.data}
        priorityWrite={priorityWrite}
        state={issueState}
      />
      <IssueTabs
        activeTab={activeTab}
        artifactCount={issue.data.artifact_count ?? (issue.data.artifacts ?? []).length}
        issueKey={issueKey}
        onBeforeTabChange={keepScroll}
        onSelect={showTab}
        threads={conversationPage.threads === true}
      />
    </>
  );
  if (queried !== undefined && queriedMissing) {
    return (
      <>
        <section className={sectionClass} ref={page}>
          {head}
          <KeptPanel
            aria-labelledby={tabButtonId("issue", activeTab)}
            id={`issue-${activeTab}-panel`}
            key="absent"
            shown
          >
            <NotFoundView {...missingWords(queried)} heading="h2" reads={readsOfMissing(landing)} />
          </KeptPanel>
        </section>
        {foot}
      </>
    );
  }

  const views = (
    <section className={sectionClass} ref={page}>
      {head}
      <KeptPanel
        aria-labelledby="issue-dashboard-tab"
        id="issue-dashboard-panel"
        shown={activeTab === "dashboard"}
      >
        {activatedTabs.dashboard ? (
          <React.Suspense fallback={null}>
            <DashboardTab active={activeTab === "dashboard"} issueKey={issueKey} page="today" />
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
            <OpenedOn>
              {(openedOn) => (
                <React.Suspense fallback={null}>
                  <ConversationTreeTab
                    isClosed={isClosed}
                    issueKey={issueKey}
                    openedOn={openedOn}
                    target={treeRowOf(search)}
                    visible={activeTab === "conversation"}
                  />
                </React.Suspense>
              )}
            </OpenedOn>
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
            reference={documentRoute(spec, specVersion)}
            showDiff={specShowDiff}
            toolbar={specToolbar}
            version={specVersion}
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
            version={specVersion}
          />
        ) : null}
      </KeptPanel>
      <RoleDocumentPanel
        Tab={VerificationTab}
        activated={documentsDrawn.verification}
        active={activeTab === "verification"}
        artifact={drawn.verification}
        isClosed={isClosed}
        issueKey={issueKey}
        onVersionChange={selectDocumentVersion}
        tab="verification"
      >
        {treeView("verification")}
      </RoleDocumentPanel>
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
      <KeptPanel
        aria-labelledby="issue-decisions-tab"
        className={DOCUMENT_PANEL}
        id="issue-decisions-panel"
        shown={activeTab === "decisions"}
      >
        {treeView("decisions")}
        {activatedTabs.decisions && treeViews !== "wait" ? (
          <DecisionsPanel
            besideTree={treeViews !== "today"}
            artifacts={issue.data?.artifacts ?? []}
            isClosed={isClosed}
            issueKey={issueKey}
          />
        ) : null}
      </KeptPanel>
      {activatedTabs.threads ? (
        <KeptPanel
          aria-labelledby="issue-threads-tab"
          className={activeTab === "threads" ? "flex min-h-0 flex-1 flex-col" : undefined}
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
        artifact={routeDocument}
        artifactRead={artifactRead}
        artifactReadKey={artifactReadKey}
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
        id="issue-collaborators-panel"
        shown={activeTab === "collaborators"}
      >
        {activatedTabs.collaborators ? <CollaboratorsTab issueKey={issueKey} /> : null}
      </KeptPanel>
      {queriedGoes === undefined ? null : <Navigate replace to={queriedGoes} />}
    </section>
  );
  return (
    <>
      {views}
      {foot}
      {queried !== undefined && queriedFailure !== undefined ? (
        <ItemReadNotice
          key={`${queried.kind}/${queried.id}`}
          landing={queriedFailure}
          noun={itemNoun[queried.kind]}
        />
      ) : null}
    </>
  );
}
