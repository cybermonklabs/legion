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
import type { Artifact, IssueDetails, IssuePriority } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { QueryError } from "../../components/QueryError";
import { tabButtonId } from "../../components/Tabs";
import { type FirstLoadTrigger, firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { usePageAddress } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { ArtifactRoutePanel } from "../artifacts/ArtifactRoutePanel";
import type { IssueDocumentAddress } from "../conversation/ConversationCards";
import { type ConversationIssue, ConversationTab } from "../conversation/ConversationTab";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { putTheBoxAt, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { outsideAskCard } from "../inbox/ask-card";
import { IssueLoadError } from "../issue-page/IssueLoadError";
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { useMarginSidebarBox, useMarginSidebarComing } from "../issue-page/margin-slot";
import { ContinuedRedirect, FollowingReaderActsProvider } from "../issue-page/reader-acts";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { PlanTab } from "../plan/PlanTab";
import {
  type IssueRoute,
  type IssueTab,
  parseIssuePath,
  unknownToShell,
} from "../refs/page-routes";
import { usePageReadsPending } from "../refs/reference-reads-together";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { SIDEBAR_BESIDE_BODY_QUERY, useMediaQuery } from "../shell/useDialog";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { StepsTab } from "../steps/StepsTab";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { VerificationTab } from "../verification/VerificationTab";
import { ChildrenTab } from "./ChildrenTab";
import { IssueHeader, STATUS_TRIGGER_SELECTOR } from "./IssueHeader";
import { IssueReferencedBy } from "./IssueReferencedBy";
import { ISSUE_SIDEBAR_SELECTOR, SidebarFold } from "./IssueSidebar";
import { IssueTabs } from "./IssueTabs";
import { ItemMatchList } from "./ItemMatchList";
import { issuePriority } from "./issue-priority";
import { stateForIssue } from "./pins";
import { SpecToolbar } from "./SpecToolbar";
import { useIssueDetail } from "./useIssueDetail";
import { useIssuePriority } from "./useIssuePriority";
import { type ItemLanding, type ItemRoute, isItemRoute, useItemLanding } from "./useItemLanding";

/** Dashboard, today's first tab, in a chunk of its own that the browser fetches only when the
 *  reader opens the tab (dispatch://INFRA-5702/spec#b-r-today-tab): this is the one import of
 *  today's page that reaches it (R14). */
const DashboardTab = React.lazy(() => import("../dashboard/DashboardTab"));

// These panels have no work until a reader opens their tab. Keep their code out of the
// initial route, but leave each panel mounted after the first visit.
const ActivityTab = React.lazy(() =>
  import("../activity/ActivityTab").then(({ ActivityTab }) => ({ default: ActivityTab }))
);
const CollaboratorsTab = React.lazy(() =>
  import("./CollaboratorsTab").then(({ CollaboratorsTab }) => ({ default: CollaboratorsTab }))
);
const DecisionsPanel = React.lazy(() =>
  import("./DecisionsPanel").then(({ DecisionsPanel }) => ({ default: DecisionsPanel }))
);

export function IssuePage(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) {
    return <NotFoundPage />;
  }
  // Today's page draws its not-found page for each address of the new issue page alone, as it
  // does on main (dispatch://INFRA-5704 R18); `unknownToShell` lists those addresses.
  if (unknownToShell(pathname)) return <NotFoundPage />;
  // key={route.key}: switching to a different issue remounts IssueDetail
  // fresh (discarding any unsaved local drafts); switching tabs within the
  // same issue keeps route.key unchanged, so it only re-renders. The following's watch stands
  // above it, so the move to the issue that owns an item goes on with it (`ContinuedRedirect`).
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

/** An item deep link the SPA could not resolve: the id names nothing on this issue, or the
 *  lookup failed. Either way the reader is told which item, inside the issue page. */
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
        <QueryError message={`Couldn't load this ${noun.toLowerCase()}.`} onRetry={landing.retry} />
      </div>
    </section>
  );
}

/**
 * What the `issue` scope acts on. Every target is a control the header or the tablist already
 * renders, so a key does exactly what a click on it does. Scoping the lookup to
 * `[data-issue-header]` keeps a child issue's row in the Children tab - it carries the same
 * accessible names - out of reach.
 */
const HEADER = "[data-issue-header]";
const LABELS_TRIGGER = 'button[aria-label="Edit labels"]';
const PIN_TOGGLE = 'button[aria-label="Pin issue"], button[aria-label="Unpin issue"]';
const TITLE_BUTTON = 'button[aria-label="Edit title"]';

/** The header's or the sidebar's control `selector` names, or `null` when it is absent, stands
 *  in a folded box (the sidebar's fold, closed, where a press would open a list nobody sees), or
 *  refuses input: disabled, or held with `aria-disabled` (the status's and the priority's
 *  triggers on a closed issue or while a save is in flight, the labels' trigger while their
 *  save is out, `IssueLabels`). The labels stand in the sidebar (the design's 11.2), so `l`
 *  reaches them there. It is the one fact both the key's `run` and the `when` that offers it
 *  read, so a shortcut is listed exactly while its control would take a click. */
function usableControl(selector: string): HTMLElement | null {
  const node =
    document.querySelector(HEADER)?.querySelector<HTMLElement>(selector) ??
    document.querySelector(ISSUE_SIDEBAR_SELECTOR)?.querySelector<HTMLElement>(selector);
  if (node == null || node.closest("[hidden]") !== null) {
    return null;
  }
  const refused =
    node.getAttribute("aria-disabled") === "true" ||
    (node instanceof HTMLButtonElement && node.disabled);
  return refused ? null : node;
}

/**
 * Whether focus is outside every `<input>` and outside every ask card. `0`-`3` and `Shift+P` are
 * the two keys that write the issue without focusing a control, so they are the two that have to
 * say where the reader is not: a digit typed straight after pressing the Conversation's `Open`
 * filter or picking an ask's option belongs to that control's own surface, not to the issue's
 * priority. The registry passes single keys through every control that takes no typed text, so
 * this is the page's own question to answer.
 *
 * A focused `<button>` is deliberately not excluded. Every single-key binding in the registry
 * fires from one: a digit has no native meaning on a button, and after any click - a tab, a
 * disclosure, Copy - focus sits on the button that was clicked, which is where a reader reaching
 * for the next shortcut stands. Withholding these keys there would make them work only from the
 * page's own background. An ask card's buttons are the exception, and that is what
 * `outsideAskCard` covers (`inbox/ask-card.ts`, the one definition both pages read): inside the
 * card, the card's controls own the keys. `l` and `e` open a control rather
 * than write, so a stray press is visible and undoable and they are offered throughout.
 */
function outsideInputsAndAskCards(): boolean {
  return !(document.activeElement instanceof HTMLInputElement) && outsideAskCard();
}

/** The tabs the chords reach, each through the tablist button `IssueTabs` renders for it. */
const tabChords: readonly { keys: string; label: string; tab: IssueTab }[] = [
  { keys: "t s", label: "Spec tab", tab: "spec" },
  // `t v` is Activity and `t c` the Conversation, so Verification takes its checks' `k`; `t p`
  // is free (`p` alone focuses the priority, which is a different scope of key).
  { keys: "t k", label: "Verification tab", tab: "verification" },
  { keys: "t p", label: "Plan tab", tab: "plan" },
  // `t s` is the Spec, so Steps takes the next letter of its name.
  { keys: "t e", label: "Steps tab", tab: "steps" },
  { keys: "t c", label: "Conversation tab", tab: "conversation" },
  { keys: "t h", label: "Children tab", tab: "children" },
  { keys: "t a", label: "Artifacts tab", tab: "artifacts" },
  // `t a` is Artifacts and `l` is the issue's label editor, so Activity takes `t v`.
  { keys: "t v", label: "Activity tab", tab: "activity" },
  { keys: "t d", label: "Decisions tab", tab: "decisions" },
  // `s k p e c h a v d` are taken, so Collaborators, the last tab, takes `t o`.
  { keys: "t o", label: "Collaborators tab", tab: "collaborators" },
];

/** The Element Timing marks of a panel's first-screen content, and of a page that draws an error
 *  in place of the issue: their paint is the tab's first screen (`lib/first-load.ts`). */
const PANEL_CONTENT = "issue-panel-content";
const PAGE_ERROR = "issue-page-error";

/** One of the two role-document tab panels, Verification and Plan. They differ only in the tab
 *  they name and the component that frames the document; the panel itself, the lazy-mount guard
 *  and the `ArtifactDocument` under it are one thing, written once. */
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
        <Tab artifact={artifact} documentHasWords={documentHasWords} issueKey={issueKey}>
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

/**
 * The Spec panel's document: the spec, with the coverage read of its requirements
 * (`GET /api/v1/issues/{key}/coverage`), read once for each mount of the panel. While the panel
 * draws the live spec, each requirement's block carries its own marks
 * (`features/doc/requirement-marks.tsx`), and one line under the document says when the read
 * failed or found no requirement. A past version draws neither, and nothing is drawn for the read
 * while it is out.
 */
function SpecDocument({
  issueKey,
  ...documentProps
}: Omit<ComponentProps<typeof ArtifactDocument>, "requirementCoverage"> & {
  issueKey: string;
}): ReactNode {
  const coverage = useQuery(issueCoverageQuery(issueKey));
  // The marks follow the state of the read and not its data alone: a refetch that fails keeps the
  // data of the answer before it, and an `artifact.version` event refetches this read
  // (`api/event-refresh.ts`).
  const requirements =
    coverage.isError || coverage.data === undefined
      ? undefined
      : (coverage.data.requirements ?? []);
  const live = documentProps.version === undefined;
  // The tab's first screen is the spec's first words; a spec with none paints its requirements'
  // empty state in their place (`lib/first-load.ts`). Element Timing reports an element only if it
  // carries its mark when it paints, so the empty state is drawn anew once the editor says the
  // spec holds no words (`key`).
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

/** The Conversation's part of the issue read, shared structurally. A new issue event changes
 *  the sequence and time but keeps this projection, so the list need not draw again. */
function conversationOf(issue: IssueDetails): {
  issue: ConversationIssue;
  documentAddresses: IssueDocumentAddress[];
} {
  const { closed_at, key, priority, priority_from, resolved_priority, status, title } = issue;
  return {
    issue: { closed_at, key, priority, priority_from, resolved_priority, status, title },
    documentAddresses: (issue.artifacts ?? []).map(
      ({ id, issue_key, kind, primary, project, session_id, slug }) => ({
        id,
        issue_key,
        kind,
        primary,
        project,
        session_id,
        slug,
      })
    ),
  };
}

function IssueDetail({ route }: { route: IssueRoute }): ReactNode {
  const {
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
  // Each tab's first load is recorded here, by today's page and only by it (`lib/first-load.ts`):
  // the record reads its first screen from the active tab panel, which the new outline page does
  // not draw. Where the load starts is read as the address changes, so a load an address moved to
  // with no press starts at that change, and the record counts every read since, the issue's own
  // among them. The record itself starts once the issue's read has answered, as the tab is only
  // known then (a document's address names Spec or Artifacts by the issue's documents). A change
  // of tab or issue stops the record before and starts the next; an address replaced on the same
  // tab keeps it, and spends the start read for that address, so a later change of tab with no
  // change of address starts from then.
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
    // After the effect above: an address the issue's answer met that started no record spends
    // its start.
    if (answered) loadTrigger.current = undefined;
  }, [answered, pathname]);
  // Keep the margin's opening reads with the document while this page still waits to mount it:
  // on a tab that draws a document (`drawn`, `issue-documents.ts`), until the issue is read. An
  // error or an item landing has no document to wait for.
  usePageReadsPending(
    !issue.isError && !state.isError && (issue.isPending || state.isPending) && activeTab in drawn
  );
  const navigate = useNavigate();
  const panelScroll = useRef<Partial<Record<IssueTab, number>>>({});
  const page = useRef<HTMLElement>(null);
  /** The box that scrolls this page: the column of a reading pane, or the page itself (`null`)
   *  where the page scrolls it. A tab's place is recorded down that box and put back down the
   *  same one (`whereTheReaderIs`, `features/doc/readers-place.ts`); recorded from the window
   *  in a column it would be a number the reader never moves, and every tab would come back at
   *  the same place. */
  const theBoxThatScrollsIt = useCallback(
    () => (page.current === null ? null : whatScrolls(page.current)),
    []
  );
  const [specShowDiff, setSpecShowDiff] = useState(false);
  const [specToolbar, setSpecToolbar] = useState<DocumentToolbar | undefined>(undefined);
  const [artifactShowDiff, setArtifactShowDiff] = useState(false);
  const [artifactToolbar, setArtifactToolbar] = useState<DocumentToolbar | undefined>(undefined);
  // The sidebar's place (the design's Part 2, 11.2): never between the header and the body where
  // a column beside it can hold it. While the margin is a column, the sidebar stands in it,
  // above Comments and Pinned (`useMarginSidebarBox`), and the body keeps the page's column;
  // with the margin collapsed to its rail, beside the body where the page's column holds both
  // (60rem), else above it. From 761 to 1279 px it stands under the header folded to one line of
  // its group names (`SidebarFold`); at 760 px and below, after the body. The header draws the
  // sidebar's groups into whichever box this is, and opens the fold when a press of its own
  // opens an editor in it (the "⋯" menu's Set the parent).
  const [sidebar, setSidebar] = useState<HTMLElement | null>(null);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const marginSidebar = useMarginSidebarBox();
  // The margin's own code is fetched after the first paint, and the box it offers this page's
  // sidebar comes with it (`useMarginSidebarComing`). Until then the page draws no sidebar at
  // all: one drawn in the page's own column now is one the margin takes into its own the moment
  // that code lands, and every property moves with it - the approval's state, Approve and
  // Request changes among them (row 26 of Verification).
  const marginSidebarComing = useMarginSidebarComing();
  const desktopLayout = useMediaQuery(SIDEBAR_BESIDE_BODY_QUERY);
  const phoneLayout = useMediaQuery(HEADER_SCROLLS_QUERY);
  // Whether the page folds the sidebar's groups to one line under the header, from 761 to 1279
  // px (`SidebarFold`). A sidebar the page has not drawn yet is folded nowhere.
  const foldsSidebar =
    !marginSidebarComing && marginSidebar === null && !desktopLayout && !phoneLayout;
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

  // The Conversation's first placement runs as a child layout effect, before the restore below
  // in the same commit, so a position recorded while the tab showed only its loading text is
  // forgotten here and the reader lands on the newest message. A return to a list the reader was
  // already placed in never fires it, so that restore stands (INFRA-303).
  const forgetConversationScroll = useCallback(() => {
    delete panelScroll.current.conversation;
  }, []);

  // The scope is the issue page itself, and every binding drives the header control or the tab
  // its label names - the same handler a click reaches, offered while that control is. The
  // digits go through `useIssuePriority` on the route's key, the query key this page reads, so
  // a keyed priority lands in the same cache the picker writes. `IssueHeader` registers the
  // palette-only issue actions into this same scope; it never pushes one of its own. Each says
  // what it does to the reader (`effect`): a key that focuses a header control scrolls the page
  // to it and a tab chord switches the tab, so both move the reader and the page lets go of
  // their place for them, where the digits and the pin write without moving anybody.
  const priorityWrite = useIssuePriority(
    route.key,
    issuePriority(issue.data ?? { priority: null })
  );
  useKeymapScope("issue");
  // Quote reply and Define on words of a comment, a message or an ask on the page
  // (`threads/quote-reply.ts`).
  useSelectionBarKeys("issue");
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "sidebar",
      keys: "Shift+M",
      label: "Open or close the issue's properties",
      run: () => setSidebarOpen((open) => !open),
      when: () => foldsSidebar,
    },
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
      // The header draws its Edit title button only while the issue is open, so the key is
      // offered exactly while the title can be edited. The key presses that button, which opens
      // the editor when it is activated and not when it takes the focus.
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
      // `s` and `p` put the focus on an option list's trigger, the status's or the priority's.
      // There every single-key binding is suspended, and the next keystroke is the control's own:
      // the list's search, which a character typed on its closed trigger opens. So `t` opens the
      // list with `t` in its text box rather than start the tab chord. Escape is the way back
      // out, as it is on the Inbox rows, the board's cards and the architecture rows. Each
      // trigger keeps the focus while it is held (`aria-disabled`), so Escape leaves it then too.
      // The blur takes the focus off the control and back to the page, which moves the reader.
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

  // Once a panel's tab has ever been active, keep rendering its content even
  // while hidden — that is what keeps the Spec document connected and the Conversation's read
  // observer alive across tab switches (see the `hidden` panels below). A panel the user has
  // never opened stays unmounted, so a fresh page load doesn't pay for panels it never shows.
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
    steps: activeTab === "steps",
    verification: activeTab === "verification",
  }));
  if (!activatedTabs[activeTab]) {
    setActivatedTabs({ ...activatedTabs, [activeTab]: true });
  }
  const conversation = useQuery({
    ...issueQuery(route.key),
    select: conversationOf,
  }).data;
  const documentAddresses = conversation?.documentAddresses;
  const issueArtifacts = useMemo(
    () => new Map((documentAddresses ?? []).map((address) => [address.id, address])),
    [documentAddresses]
  );

  // The title bar holds no markup, so an issue's key and title go in as the characters they
  // are; the reading list's `issue-page-title` (`DISPATCH_READING_SURFACES`) says why.
  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  // A failed issue read is reported before an item link's landing: the landing waits on the
  // issue to tell it which artifact an anchor names, so reading its pending state first turns a
  // 500 into "Loading issue…" for good.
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
  // The rewrite replaces the address with the whole id rather than adding to the reader's
  // history, so Back still leaves the page they came from. The move to the issue that owns the
  // item is replaced too, as the same following of the address (`ContinuedRedirect`).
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

  // The page draws each tab's document as `issueDocuments` chooses it (`drawn`), the choice the
  // dashboard's pages file is generated from.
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
  const conversationIssue = conversation?.issue ?? issue.data;
  const selectDocumentVersion = (artifact: Artifact, version: number | null) =>
    navigate(buildReferencePath(documentRoute(artifact, version ?? undefined)));

  return (
    // A container, so the sidebar stands beside the body only where the page's own column has
    // room for both (60rem). The section is the page's own element, which says what scrolls it
    // (`theBoxThatScrollsIt`).
    <section className="@container" ref={page}>
      <IssueHeader
        // The bare issue address is the overview. Explicit tabs need only their own data.
        deferBackgroundReads={route.kind !== "issue" && activeTab !== "dashboard"}
        documentArtifact={spec}
        isClosed={isClosed}
        issue={issue.data}
        onRevealSidebar={() => setSidebarOpen(true)}
        priorityWrite={priorityWrite}
        sidebar={marginSidebarComing ? null : (marginSidebar ?? sidebar)}
        sidebarFolded={foldsSidebar && !sidebarOpen}
        state={issueState}
      />
      <IssueTabs
        activeTab={activeTab}
        artifactCount={(issue.data.artifacts ?? []).length}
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
      <div
        className={
          marginSidebar === null && desktopLayout
            ? "flex flex-col gap-4 @min-[60rem]:flex-row @min-[60rem]:items-start @min-[60rem]:gap-8"
            : "flex flex-col gap-4"
        }
      >
        {foldsSidebar ? (
          <SidebarFold onOpenChange={setSidebarOpen} open={sidebarOpen} slot={setSidebar} />
        ) : marginSidebarComing || marginSidebar !== null ? null : (
          // On a phone (under 761 px) the aside is first in the document but drawn after the
          // column (`order-last`), and kept out of scroll anchoring so the column's growth above
          // it does not move the reader. From 80rem, with the margin collapsed to its rail, it
          // stands beside the column where the page's column holds both (60rem), else above it,
          // where the column's growth does not move it, so that branch keeps the default.
          <aside
            aria-label="Issue properties"
            className={
              desktopLayout
                ? `border-b pb-4 @min-[60rem]:order-last @min-[60rem]:w-[22rem] @min-[60rem]:shrink-0 @min-[60rem]:border-b-0 @min-[60rem]:border-l @min-[60rem]:pb-0 @min-[60rem]:pl-6 ${borderDefault}`
                : `order-last border-t pt-4 [overflow-anchor:none] ${borderDefault}`
            }
            data-issue-sidebar-slot=""
            ref={setSidebar}
          />
        )}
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
                <DashboardTab issueKey={issueKey} page="today" />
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
            aria-hidden={activeTab !== "steps"}
            aria-labelledby="issue-steps-tab"
            hidden={activeTab !== "steps"}
            id="issue-steps-panel"
            role="tabpanel"
          >
            {activatedTabs.steps ? (
              <StepsTab active={activeTab === "steps"} issueKey={issueKey} />
            ) : null}
          </div>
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
                {...(conversationHandoffId === undefined
                  ? {}
                  : { focusItemId: conversationHandoffId })}
                issue={conversationIssue}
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
            {activatedTabs.children ? (
              <ChildrenTab issue={issue.data} visible={activeTab === "children"} />
            ) : null}
          </div>
          <ArtifactRoutePanel
            active={activeTab === "artifacts"}
            artifact={routeDocument}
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
            {activatedTabs.activity ? (
              <React.Suspense fallback={null}>
                <ActivityTab issueKey={issueKey} state={state.data} />
              </React.Suspense>
            ) : null}
          </div>
          <div
            aria-hidden={activeTab !== "decisions"}
            aria-labelledby="issue-decisions-tab"
            hidden={activeTab !== "decisions"}
            id="issue-decisions-panel"
            role="tabpanel"
          >
            {activatedTabs.decisions ? (
              <React.Suspense fallback={null}>
                <DecisionsPanel
                  artifacts={issue.data?.artifacts ?? []}
                  isClosed={isClosed}
                  issueKey={issueKey}
                />
              </React.Suspense>
            ) : null}
          </div>
          <div
            aria-hidden={activeTab !== "collaborators"}
            aria-labelledby="issue-collaborators-tab"
            hidden={activeTab !== "collaborators"}
            id="issue-collaborators-panel"
            role="tabpanel"
          >
            {activatedTabs.collaborators ? (
              <React.Suspense fallback={null}>
                <CollaboratorsTab issueKey={issueKey} />
              </React.Suspense>
            ) : null}
          </div>
          <IssueReferencedBy issue={issue.data} />
        </div>
      </div>
    </section>
  );
}
