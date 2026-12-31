import { Button, Icon } from "@legion/design/ui";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  lazy,
  memo,
  type ReactNode,
  type RefObject,
  Suspense,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  createPath,
  createRoutesFromElements,
  Link,
  matchRoutes,
  NavigationType,
  Route,
  useLocation,
  useNavigate,
  useNavigationType,
  useRoutes,
} from "react-router-dom";

import { ApiError, api, isNoIdentity, isReadRefusal, isUnauthorized } from "./api/client";
import { useEventFeed } from "./api/event-feed";
import { githubAccountQuery, useGitHubAccountSharing } from "./api/github-account";
import { useLiveSocketPill } from "./api/live-socket";
import { readFailed, usePageRead } from "./api/page-error";
import { readWhoAmI, type SignedInUser, userAgentStateQuery, whoAmIQuery } from "./api/queries";
import { askAfterSignInNews, removeReaderReads, signInToldAt } from "./api/query-client";
import { AGENT_WORKSPACE_PATH } from "./app-route-paths";
import {
  armHandOff,
  endPressOnLeaving,
  endSavesOfPage,
  firstFocusableIn,
  takeFocusOfReplaced,
  useFocusOfReplaced,
  useFocusPlace,
  writtenByThePage,
} from "./components/focus-place";
import { heldPress } from "./components/held-press";
import { armBarFor } from "./components/narrow-bar";
import { loadPanelParts } from "./components/panel-parts-store";
import { focusGoesTo, useFocusAfterPress } from "./components/press-focus";
import { RETRYING } from "./components/QueryError";
import { type ButtonRead, useReadButton } from "./components/read-button";
import {
  type AgentWorkspace,
  hasPaneFocus,
  useAgentWorkspace,
} from "./features/agent-view/agent-workspace";
import { liveViewsSignedIn, liveViewsSignedOut } from "./features/agent-view/live-views";
import { MountedLiveViews } from "./features/agent-view/MountedLiveViews";
import { clampColumnWidth, DEFAULT_COLUMN_WIDTH } from "./features/agent-view/workspace-width";
import { legacyPinnedIds, useAgentPinWrite } from "./features/agents/pins";
import { draftStoresSignedIn, draftStoresSignedOut } from "./features/conversation/unsent-drafts";
import { lineSavesAnswered, unsentLines } from "./features/conversation-tree/kept-lines";
import { useConversationHere } from "./features/conversation-tree/tree-here";
import { TextAskBlockCard } from "./features/doc/AskBlockCard";
import { DraftsNotKept } from "./features/inbox/DraftsNotKept";
import { inboxSignInAddress } from "./features/inbox/entry-state";
import { useInboxFillsViewport } from "./features/inbox/fills-viewport";
import { LazyInboxDrawer, preloadInboxDrawer } from "./features/inbox/inbox-drawer-loader";
import {
  useDrawnInboxCount,
  useInboxCount,
  useInboxCountReads,
} from "./features/inbox/useInboxCount";
import { ISSUE_TAB_LABELS } from "./features/issue/issue-tab-list";
import { ChoiceSwapRange } from "./features/issue-page/ChoiceSwapRange";
import { useIssuePageChoice } from "./features/issue-page/choice";
import { PageDrawings } from "./features/issue-page/drawing";
import { IconRail } from "./features/issue-page/IconRail";
import {
  type MarginDrawer,
  MarginSlotProvider,
  useMarginDrawerState,
} from "./features/issue-page/margin-slot";
import { useOpenedDocumentAsks } from "./features/issue-page/opened-document-asks";
import { ShortcutHelpOpener } from "./features/issue-page/shortcut-help-opener";
import { continuesExpiredFollowing } from "./features/issue-page/slots/following";
import { MarginColumn } from "./features/margin/MarginColumn";
import { MarginProvider } from "./features/margin/margin-context";
import { DEFAULT_MARGIN_WIDTH } from "./features/margin/margin-width";
import { AgentRegistryPoller } from "./features/refs/agent-registry";
import { setGitHubSnippetReader } from "./features/refs/github-snippets";
import { LinkClickHost } from "./features/refs/link-open";
import { TextAskCard } from "./features/refs/markdown-cards";
import * as markdownEngine from "./features/refs/markdown-engine";
import {
  buildPersonPath,
  buildProjectPath,
  parseIssuePath,
  parseProjectPath,
  routeFillsViewport,
  routeHasMargin,
  routeIsInbox,
  routeProjectOf,
  threadsTabRoute,
} from "./features/refs/page-routes";
import { isPlainClick } from "./features/refs/picture-lightbox";
import { RefPreviewHost } from "./features/refs/RefPreview";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "./features/refs/ref-preview-card";
import { ReferenceNamesProvider } from "./features/refs/reference-names";
import { PageReadTogether, usePageReadsPending } from "./features/refs/reference-reads-together";
import { AgentWorkspaceNavigation, useWorkspaceDocumentLinks } from "./features/refs/WorkspaceLink";
import { useRecordRecents } from "./features/search/recents";
import { SearchPalette } from "./features/search/SearchPalette";
import { loadDialogParts } from "./features/shell/dialog-parts-store";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { KeymapProvider } from "./features/shell/KeymapProvider";
import {
  appKeymap,
  type KeyBindingDescription,
  MOD_KEY_LABEL,
  useKeymap,
} from "./features/shell/keymap";
import { RailButton } from "./features/shell/RailButton";
import { focusPageMain } from "./features/shell/roving";
import { ShellDialogs } from "./features/shell/ShellDialogs";
import {
  reloadForAnotherPerson,
  SAVE_BOUND_MS,
  UNSAVED_HOLD_WORDS,
  usePersonReload,
} from "./features/shell/save-before-reload";
import { type ShellNavigation, ShellNavigationContext } from "./features/shell/shell-navigation";
import {
  SIGN_OUT_SETTLE_MS,
  SignInChannel,
  type UnsentChange,
} from "./features/shell/sign-in-channel";
import {
  COMPACT_VIEWPORT_QUERY,
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_TIGHT_HEAD_QUERY,
  MD_VIEWPORT_QUERY,
  useCloseOnNavigation,
  useDialog,
  useMediaQuery,
} from "./features/shell/useDialog";
import { useDocumentTitle } from "./features/shell/useDocumentTitle";
import { useKeyboardFit } from "./features/shell/useKeyboardFit";
import { legacyPinnedAgentsKey, useUserPreference } from "./features/shell/userPreference";
import { Sidebar } from "./features/sidebar/Sidebar";
import { SelectedWordsBar } from "./features/threads/SelectedWordsBar";
import "./features/writes/kinds";
import { KeptWrites } from "./features/writes/KeptWrites";
import { SendStoppedError, stoppedWriteNote } from "./features/writes/keyed-write";
import { PendingWritesIndicator } from "./features/writes/PendingWritesIndicator";
import { useKeyedWrite, useRefusalOfSubject } from "./features/writes/useKeyedWrite";
import { type Write, writesOf } from "./features/writes/write-store";
import { useColumnEdges, useFloatEdges } from "./hooks/useColumnEdges";
import { DOCUMENT_SCROLL_ATTRIBUTE, useFootInset } from "./hooks/useFootInset";
import { type BrowserScreen, identifyBrowserUser, startBrowserVisit } from "./lib/browser-timings";
import { addressPath, copyAddress } from "./lib/page-address";
import { rumTracking } from "./lib/rum";
import { ROUTES } from "./route-data";
import { routeAt } from "./route-loaders";
import { ROUTE_COMPONENTS } from "./route-table";
import { pagePaperBg } from "./theme/classes";
import {
  backdrop50,
  badgeBlocking,
  borderDefault,
  borderStrong,
  borderTransparent,
  calloutDangerBg,
  calloutDangerBorder,
  calloutWarningBorder,
  canvasText,
  card,
  linkHoverText,
  linkText,
  primaryButtonBg,
  primaryButtonHoverBg,
  railAccentHoverText,
  railAccentText,
  railActiveBg,
  railBg,
  railBorder,
  railDangerText,
  railFocusOverlayBg,
  railFocusOverlayText,
  railHoverBg,
  railMutedText,
  railNeedsYouBadgeBg,
  railNeedsYouBadgeText,
  railText,
  shellLeftRailInset,
  shellMainInset,
  shellRightRailInset,
  skeletonBg,
  statusConnecting,
  textMutedOnSurface,
  textSecondaryOnSurface,
  textTransparent,
} from "./theme/shell-classes";

const noPushUI = () => ({ default: () => null });
const PushBrowser = lazy(() =>
  import("./features/push/PushBrowser").then(
    ({ PushBrowser }) => ({ default: PushBrowser }),
    noPushUI
  )
);
const CloseFormerPush = lazy(() =>
  import("./features/push/PushBrowser").then(
    ({ CloseFormerPush }) => ({ default: CloseFormerPush }),
    noPushUI
  )
);

async function signOutWithDeviceCleanup(
  login: string,
  takenOver: () => boolean
): Promise<{ ok: true }> {
  let revocation: Promise<{ ok: true }> | undefined;
  const revoke = () =>
    (revocation ??= takenOver() ? Promise.reject(new SendStoppedError()) : api.logout());
  if (!navigator.serviceWorker) return revoke();
  const deadline = Promise.withResolvers<void>();
  const timer = setTimeout(deadline.resolve, 5_000);
  try {
    return await Promise.race([
      import("./features/push/browser-push").then(
        ({ logoutWithPushCleanup }) => logoutWithPushCleanup(login, revoke),
        revoke
      ),
      deadline.promise.then(revoke),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

type ScreenHandle = { screen: BrowserScreen };

export const DASHBOARD_ROUTES = createRoutesFromElements(
  ROUTES.flatMap((route) => {
    const Page = ROUTE_COMPONENTS[route.id];
    const handle =
      "screen" in route ? ({ screen: route.screen } satisfies ScreenHandle) : undefined;
    return route.paths.map((path) => (
      <Route element={<Page route={route} />} handle={handle} key={path} path={path} />
    ));
  })
);

const ShellRoutes = memo(function ShellRoutes(): ReactNode {
  return useRoutes(DASHBOARD_ROUTES);
});

function IssuePageFallback(): ReactNode {
  usePageReadsPending(true);
  return (
    <div aria-busy="true">
      <header className={`mb-6 border-b pb-6 ${borderDefault}`}>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <p className={`text-sm font-semibold ${linkText}`}>
            <span
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`inline-block h-4 w-16 animate-pulse rounded align-middle ${skeletonBg}`}
            />
          </p>
          {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
          <button
            className={`rounded-lg border px-3 py-2 text-sm font-medium ${textTransparent} ${borderStrong}`}
            disabled
            type="button"
          >
            Pin issue
          </button>
        </div>
        <h1
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          className={`mt-2 w-full rounded-lg border px-2 py-1 text-2xl font-semibold ${borderTransparent}`}
        >
          <span
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            className={`inline-block h-7 w-2/3 animate-pulse rounded align-middle ${skeletonBg}`}
          />
        </h1>
      </header>
      {}
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <div className={`mb-4 flex gap-2 overflow-hidden border-b ${borderDefault}`} role="tablist">
        {ISSUE_TAB_LABELS.map((label) => (
          <span
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            className={`animate-pulse rounded px-3 py-2 text-sm ${textTransparent} ${skeletonBg}`}
            key={label}
          >
            {label}
          </span>
        ))}
      </div>
      <div className="space-y-3">
        {[0, 1, 2, 3].map((row) => (
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          <div className={`h-4 w-full animate-pulse rounded ${skeletonBg}`} key={row} />
        ))}
      </div>
    </div>
  );
}

function IssueFrameFallback(): ReactNode {
  usePageReadsPending(true);
  return (
    // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
    <div aria-busy="true" className="px-3.5 pt-2 md:px-7">
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <div className={`h-4 w-16 animate-pulse rounded ${skeletonBg}`} />
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <div className={`mt-2 h-7 w-2/3 animate-pulse rounded ${skeletonBg}`} />
      <div
        className={`mt-4 mb-4 flex min-w-0 gap-2 overflow-hidden border-b pb-2 ${borderDefault}`}
        role="toolbar"
      >
        {[0, 1, 2, 3, 4].map((box) => (
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          <span className={`h-5 w-16 shrink-0 animate-pulse rounded ${skeletonBg}`} key={box} />
        ))}
      </div>
      <div className="space-y-3">
        {[0, 1, 2, 3].map((row) => (
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          <div className={`h-4 w-full animate-pulse rounded ${skeletonBg}`} key={row} />
        ))}
      </div>
    </div>
  );
}

function ShellMessagePage({ children, title }: { children?: ReactNode; title: string }): ReactNode {
  useDocumentTitle("Dispatch");
  return (
    <main className={`grid min-h-dvh place-items-center px-6 ${canvasText}`}>
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <section className={`w-full max-w-md rounded-2xl p-8 shadow-sm ${card}`}>
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <p className={`text-sm font-medium tracking-wide uppercase ${textMutedOnSurface}`}>
          Dispatch
        </p>
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <h1 className="mt-3 text-2xl font-semibold">{title}</h1>
        {children}
      </section>
    </main>
  );
}

function SignInPage(): ReactNode {
  const notKeptWordsId = useId();
  const queryClient = useQueryClient();
  const { pathname, search, state } = useLocation();
  const query = copyAddress();
  query.set("next", inboxSignInAddress(pathname, search, state));
  return (
    <ShellMessagePage title="Make the next decision clear.">
      <p className={`mt-3 ${textSecondaryOnSurface}`}>
        Sign in to review your team&apos;s open decisions.
      </p>
      <a
        aria-describedby={notKeptWordsId}
        className={`mt-8 inline-flex rounded-lg px-4 py-2 font-semibold ${primaryButtonBg} ${primaryButtonHoverBg}`}
        href={addressPath("/auth/start", query)}
        onClick={(event) => {
          if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          writesOf(queryClient).leavingToSignIn();
        }}
      >
        Sign in with Google
      </a>
      <KeptWrites notKeptWordsId={notKeptWordsId} />
    </ShellMessagePage>
  );
}

function ConnectionErrorPage({
  onRetry,
  read,
}: {
  onRetry: () => void;
  read: ButtonRead;
}): ReactNode {
  const retry = useReadButton({
    landing: () => {
      const page = document.querySelector("main");
      return page === null ? undefined : firstFocusableIn(page, () => true);
    },
    reads: [read],
    start: onRetry,
    words: { busy: RETRYING, idle: "Retry" },
  });
  return (
    <ShellMessagePage title="Couldn't reach Dispatch.">
      <div className="mt-4 flex" role="alert">
        <Button {...retry.props} pending={retry.out} variant="link">
          {retry.label}
        </Button>
      </div>
    </ShellMessagePage>
  );
}

function ShellSkeleton(): ReactNode {
  return (
    <div aria-busy="true" className={`xl:flex ${canvasText}`}>
      <header
        className={`flex items-center px-3 xl:hidden ${railBorder} ${railBg} ${railText} border-b`}
      >
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <span className="text-lg font-semibold">Dispatch</span>
      </header>
      <aside
        // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
        className={`hidden p-5 xl:block xl:min-h-dvh xl:w-80 xl:border-r ${railBorder} ${railBg} ${railText}`}
      >
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <span className="text-lg font-semibold">Dispatch</span>
        <div aria-label="Loading navigation" className="mt-6 space-y-2" role="status">
          {[0, 1, 2, 3].map((row) => (
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            <div className={`h-4 w-full animate-pulse rounded ${railActiveBg}`} key={row} />
          ))}
        </div>
      </aside>
      <main className="min-w-0 flex-1 p-6">
        <div aria-label="Loading Dispatch" className="space-y-3" role="status">
          {[0, 1, 2].map((row) => (
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            <div className={`h-4 w-full animate-pulse rounded ${skeletonBg}`} key={row} />
          ))}
        </div>
      </main>
    </div>
  );
}

function signOutFailure(error: Error): string {
  return error instanceof SendStoppedError
    ? stoppedWriteNote("the sign-out", "made", {
        anew: "Every change is still here. Retry ends your session, or finds it ended, and signs you out here.",
      })
    : "The sign-out did not go through. You are still signed in, with every change.";
}

function NavigationContents({
  closeButtonRef,
  compact,
  onClose,
  onCreateIssue,
  onHideSidebar,
  onOpenInboxDrawer,
  onSearch,
  onSignOut,
  signOutError,
  signOutPending,
  user,
}: {
  closeButtonRef: RefObject<HTMLButtonElement | null>;
  compact: boolean;
  onClose: () => void;
  onCreateIssue: () => void;
  onHideSidebar: () => void;
  onOpenInboxDrawer: () => void;
  onSearch: () => void;
  onSignOut: () => void;
  signOutError: string | undefined;
  signOutPending: boolean;
  user: SignedInUser;
}): ReactNode {
  const signOutFooter = useRef<HTMLDivElement>(null);
  const signOutButton = useRef<HTMLButtonElement>(null);
  const noteSignOutFocus = useFocusPlace(
    () => signOutFooter.current,
    () => signOutButton.current
  );
  return (
    <>
      <div className="flex items-center justify-between">
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <Link className="text-lg font-semibold" onClick={onClose} to="/">
          Dispatch
        </Link>
        {compact ? (
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          <button
            aria-label="Close navigation"
            className={`rounded-lg px-3 py-2 text-sm font-medium ${railHoverBg}`}
            onClick={onClose}
            ref={closeButtonRef}
            type="button"
          >
            Close
          </button>
        ) : null}
      </div>
      {}
      <RailButton
        ariaKeyshortcuts={MOD_KEY_LABEL === "⌘" ? "Meta+K" : "Control+K"}
        className="mt-4"
        label="Search"
        onOpen={() => {
          onClose();
          onSearch();
        }}
        shortcut={MOD_KEY_LABEL === "⌘" ? "⌘K" : "Ctrl K"}
      />
      {}
      <RailButton
        ariaKeyshortcuts="C"
        className="mt-1"
        label="New issue"
        onOpen={() => {
          onClose();
          onCreateIssue();
        }}
        shortcut="c"
      />
      <Sidebar
        onHide={compact ? undefined : onHideSidebar}
        onNavigate={onClose}
        onOpenInboxDrawer={compact ? undefined : onOpenInboxDrawer}
        user={user}
      />
      {}
      <div className={`mt-auto border-t pt-4 ${railBorder}`} ref={signOutFooter}>
        {}
        <p className={`px-2 text-sm ${railMutedText}`}>
          Signed in as{" "}
          <Link
            className={`underline ${railAccentText} ${railAccentHoverText}`}
            onClick={onClose}
            to={buildPersonPath(user.login)}
          >
            {user.login}
          </Link>
        </p>
        {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
        <button
          className={`mt-1 px-2 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${railAccentText} ${railAccentHoverText}`}
          {...heldPress(signOutPending, onSignOut)}
          ref={signOutButton}
          type="button"
        >
          {signOutPending ? "Signing out…" : "Sign out"}
        </button>
        {signOutError === undefined ? null : (
          <p className={`mt-1 px-2 text-sm ${railDangerText}`} role="alert">
            {signOutError}{" "}
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            <button
              className="font-medium underline"
              {...heldPress(signOutPending, onSignOut)}
              onFocus={noteSignOutFocus}
              type="button"
            >
              Retry
            </button>
          </p>
        )}
      </div>
    </>
  );
}

function ShellProviders({
  agentWorkspace,
  children,
  drawer,
  navigation,
  openHelp,
}: {
  agentWorkspace: AgentWorkspace["navigation"];
  children: ReactNode;
  drawer: MarginDrawer | undefined;
  navigation: ShellNavigation | undefined;
  openHelp: () => void;
}): ReactNode {
  return (
    <MarginProvider>
      <ReferenceNamesProvider>
        <MarginSlotProvider drawer={drawer} drawsSlot={drawer !== undefined}>
          <ShellNavigationContext.Provider value={navigation}>
            <ShortcutHelpOpener.Provider value={openHelp}>
              <AgentWorkspaceNavigation.Provider value={agentWorkspace}>
                {children}
              </AgentWorkspaceNavigation.Provider>
            </ShortcutHelpOpener.Provider>
          </ShellNavigationContext.Provider>
        </MarginSlotProvider>
      </ReferenceNamesProvider>
    </MarginProvider>
  );
}

function CompactInboxBadge({ onInboxPage }: { onInboxPage: boolean }): ReactNode {
  const { count, pending } = useDrawnInboxCount();
  const counted = count !== undefined && count !== 0;
  const label = counted ? `Inbox ${count}` : "Inbox";
  const badge = {
    className: `whitespace-nowrap rounded-full px-2 py-1 text-xs font-semibold ${
      counted ? `${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}` : railHoverBg
    }`,
    "data-inbox-count-pending": pending || undefined,
  };
  return onInboxPage ? (
    <span {...badge}>{label}</span>
  ) : (
    <Link {...badge} to="/">
      {label}
    </Link>
  );
}

function ShellIconRail(props: Omit<ComponentProps<typeof IconRail>, "inboxCount">): ReactNode {
  return <IconRail {...props} inboxCount={useInboxCount()} />;
}

function ShellReads(): null {
  useInboxCountReads();
  useQuery({ ...userAgentStateQuery(), notifyOnChangeProps: [] });
  return null;
}

function LiveUpdatesStopped(): ReactNode {
  const reload = usePersonReload();
  return (
    <p
      aria-live="polite"
      className={`flex items-center gap-2 rounded-full border px-3 py-1 text-xs font-medium shadow-lg xl:any-pointer-coarse:min-h-11 ${calloutDangerBorder} ${calloutDangerBg} ${badgeBlocking.text}`}
      data-testid="connection-pill"
    >
      {reload.held ? UNSAVED_HOLD_WORDS : "Live updates are not reaching this page"}
      <Button onClick={reload.press}>Reload</Button>
    </p>
  );
}

function AppShell({ user }: { user: SignedInUser }): ReactNode {
  const queryClient = useQueryClient();
  const [navigationOpen, setNavigationOpen] = useState(false);
  const [inboxDrawer, setInboxDrawer] = useState<"unopened" | "open" | "closed">("unopened");
  const closeInboxDrawer = useCallback(() => setInboxDrawer("closed"), []);
  useCloseOnNavigation(inboxDrawer === "open", closeInboxDrawer);
  const [barOpen, setBarOpen] = useState(false);
  useRecordRecents();
  useOpenedDocumentAsks();
  const [sidebarHidden, setSidebarHidden] = useUserPreference(
    "shell.sidebar",
    (stored) => stored === "hidden",
    (hidden) => (hidden ? "hidden" : "shown")
  );
  const [marginHidden, setMarginHidden] = useUserPreference(
    "shell.margin",
    (stored) => stored === "hidden",
    (hidden) => (hidden ? "hidden" : "shown")
  );
  const [marginWidth, setMarginWidth] = useUserPreference(
    "shell.margin-width",
    (storedWidth) => {
      const parsedWidth = Number(storedWidth);
      return storedWidth !== null && Number.isInteger(parsedWidth)
        ? parsedWidth
        : DEFAULT_MARGIN_WIDTH;
    },
    String
  );
  const [agentColumnHidden, setAgentColumnHidden] = useState(false);
  const [agentColumnWidth, setAgentColumnWidth] = useState<number>(DEFAULT_COLUMN_WIDTH);
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const workspace = useAgentWorkspace(user.login, isCompactViewport);
  useWorkspaceDocumentLinks(workspace.navigation);
  const [agentSheetOpen, setAgentSheetOpen] = useState(false);
  const agentSheetTrigger = useRef<HTMLButtonElement>(null);
  if (agentSheetOpen && (!workspace.shown || !isCompactViewport)) setAgentSheetOpen(false);
  const location = useLocation();
  const [issuePageChoice] = useIssuePageChoice();
  const issueFrame =
    issuePageChoice === "outline" &&
    parseIssuePath(location.pathname, location.search) !== undefined;
  const railFits = useMediaQuery(MD_VIEWPORT_QUERY);
  const iconRailShown = issueFrame && railFits;
  const detailsIssue = parseIssuePath(location.pathname)?.key;
  const drawerState = useMarginDrawerState(detailsIssue);
  const detailsDrawer = issueFrame ? drawerState : undefined;
  const conversationHere = useConversationHere(location.pathname, location.search);
  const hasMargin = routeHasMargin(
    location.pathname,
    location.search,
    conversationHere.tree && !issueFrame
  );
  const marginRailShown = hasMargin && marginHidden;
  const agentColumnShown = workspace.shown && !agentColumnHidden;
  const rightRailShown = marginRailShown || (workspace.shown && agentColumnHidden);
  const marginColumnShown = hasMargin && !marginHidden;
  const fullWidth = sidebarHidden && !marginColumnShown && !agentColumnShown;
  const mainLayoutClass =
    sidebarHidden && rightRailShown
      ? `xl:w-full ${shellLeftRailInset} ${shellRightRailInset}`
      : sidebarHidden && !hasMargin && !agentColumnShown
        ? `xl:w-full ${shellLeftRailInset}`
        : sidebarHidden
          ? shellLeftRailInset
          : rightRailShown
            ? shellRightRailInset
            : "";
  const inboxFillsViewport = useInboxFillsViewport();
  const phoneViewport = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const threadsTab = !issueFrame && threadsTabRoute(location.pathname, conversationHere.threads);
  const fillsViewport =
    routeFillsViewport(location.pathname) ||
    (threadsTab && !phoneViewport) ||
    (routeIsInbox(location.pathname) && inboxFillsViewport);
  const inboxOnPhone = phoneViewport && routeIsInbox(location.pathname);
  const [pageNavigation, setPageNavigation] = useState(0);
  const menuButton = useRef<HTMLButtonElement>(null);
  const pageMenuButton = useRef<HTMLButtonElement>(null);
  const drawerDeparture = useRef<HTMLButtonElement>(null);
  const openedByMenu = useRef<HTMLButtonElement>(null);
  const holdNavigation = useCallback((button: HTMLButtonElement) => {
    pageMenuButton.current = button;
    if (document.activeElement === menuButton.current) button.focus({ preventScroll: true });
    setPageNavigation((count) => count + 1);
    return () => {
      pageMenuButton.current = null;
      setPageNavigation((count) => count - 1);
    };
  }, []);
  const inboxBarOnPhone = inboxOnPhone && pageNavigation > 0;
  const inboxTightHead = useMediaQuery(INBOX_TIGHT_HEAD_QUERY) && routeIsInbox(location.pathname);
  const pageInset = inboxTightHead ? `${shellMainInset} pt-2` : shellMainInset;
  const mainInset = inboxBarOnPhone
    ? fillsViewport
      ? "px-5 pb-3"
      : "px-5 pb-32"
    : fillsViewport
      ? pageInset
      : threadsTab
        ? `${pageInset} pb-0`
        : `${pageInset} pb-32 xl:pb-6`;
  const { pathname } = location;
  const replaced = useNavigationType() === NavigationType.Replace;
  useLayoutEffect(() => {
    if (!rumTracking()) return;
    const route = matchRoutes(DASHBOARD_ROUTES, pathname)?.[0]?.route;
    if (route?.path === undefined) return;
    const screen: BrowserScreen | undefined = route.handle?.screen;
    startBrowserVisit(
      pathname,
      route.path,
      screen,
      screen === "issue" ? parseIssuePath(pathname)?.key : undefined,
      replaced
    );
  }, [pathname, replaced]);
  useEffect(() => {
    if (!routeAt(pathname)?.markdown) return;
    setTimeout(() => void markdownEngine.warmMarkdownRenderer().catch(() => undefined), 0);
  }, [pathname]);
  useEffect(() => {
    setTimeout(() => {
      void loadPanelParts().catch(() => undefined);
      void loadDialogParts().catch(() => undefined);
    }, 0);
  }, []);
  const writePin = useAgentPinWrite({ unasked: true });
  const migrated = useRef<string | null>(null);
  useEffect(() => {
    const key = legacyPinnedAgentsKey(user.login);
    if (migrated.current === key) return;
    if (window.localStorage.getItem(key) === null) return;
    migrated.current = key;
    void (async () => {
      for (;;) {
        const [sessionId] = legacyPinnedIds(window.localStorage.getItem(key));
        if (sessionId === undefined) break;
        if (!(await writtenByThePage(() => writePin(sessionId, true)))) return;
        const left = legacyPinnedIds(window.localStorage.getItem(key));
        window.localStorage.setItem(key, JSON.stringify(left.filter((id) => id !== sessionId)));
      }
      window.localStorage.removeItem(key);
    })();
  }, [user.login, writePin]);
  const connection = useLiveSocketPill();

  const mainRef = useRef<HTMLElement | null>(null);
  const focusGoes = useFocusOfReplaced();
  const takeMain = useCallback(
    (main: HTMLElement | null) => {
      mainRef.current = main;
      if (main !== null) takeFocusOfReplaced(main, focusGoes.current);
    },
    [focusGoes]
  );
  useKeyboardFit(mainRef, fillsViewport);
  useColumnEdges(mainRef, true);
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const statusCornerRef = useRef<HTMLDivElement>(null);
  useFootInset(statusCornerRef, true, "status");
  useFloatEdges(statusCornerRef);
  const drawer = useDialog<HTMLElement>({
    initialFocusRef: closeButtonRef,
    onClose: () => setNavigationOpen(false),
    open: navigationOpen && (isCompactViewport || issueFrame),
    restoreFocusTo: () => {
      const opener = openedByMenu.current;
      openedByMenu.current = null;
      if (opener === null || opener.isConnected) return undefined;
      return menuButton.current ?? pageMenuButton.current ?? undefined;
    },
  });
  const shellNavigation = useMemo<ShellNavigation | undefined>(
    () =>
      (issueFrame && !railFits) || inboxOnPhone
        ? { hold: holdNavigation, onOpen: () => setNavigationOpen(true), open: navigationOpen }
        : undefined,
    [holdNavigation, inboxOnPhone, issueFrame, navigationOpen, railFits]
  );
  const navigate = useNavigate();
  const goTo = (path: string) => {
    if (path !== location.pathname) endPressOnLeaving();
    navigate(path);
  };
  const [helpSnapshot, setHelpSnapshot] = useState<readonly KeyBindingDescription[] | null>(null);
  const openHelp = useCallback(() => setHelpSnapshot(appKeymap.describe()), []);
  const [createOpen, setCreateOpen] = useState(false);
  const unknownRoute = conversationHere.unknownToShell;
  const routeProject = unknownRoute ? undefined : routeProjectOf(location.pathname);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search and actions",
      run: () => setBarOpen(true),
    },
    {
      effect: "moves the reader",
      id: "search-only",
      keys: "/",
      label: "Search",
      palette: false,
      run: () => setBarOpen(true),
    },
    {
      effect: "moves the reader",
      id: "help",
      keys: "?",
      label: "Keyboard shortcuts",
      run: () => setHelpSnapshot(appKeymap.describe()),
    },
    {
      effect: "moves the reader",
      id: "create",
      keys: "c",
      label: "Create issue",
      run: () => setCreateOpen(true),
    },
    {
      effect: "moves the reader",
      id: "go-inbox",
      keys: "g i",
      label: "Go to Inbox",
      run: () => goTo("/"),
    },
    {
      effect: "moves the reader",
      id: "go-agents",
      keys: "g a",
      label: "Go to Agents",
      run: () => goTo("/agents"),
    },
    {
      effect: "moves the reader",
      id: "go-settings",
      keys: "g s",
      label: "Go to Settings",
      run: () => goTo("/settings"),
    },
    {
      effect: "moves the reader",
      id: "go-documents",
      keys: "g d",
      label: "Go to Documents",
      run: () => {
        if (routeProject !== undefined) {
          goTo(buildProjectPath({ kind: "documents", project: routeProject }));
        }
      },
      when: () => routeProject !== undefined,
    },
    {
      effect: "moves the reader",
      id: "go-project",
      keys: "g p",
      label: "Go to project…",
      palette: false,
      run: () => setBarOpen(true),
    },
    {
      effect: "moves the reader",
      id: "inbox-drawer",
      keys: "i",
      label: "Open the inbox",
      run: () => {
        void preloadInboxDrawer();
        setInboxDrawer((state) => (state === "open" ? "closed" : "open"));
      },
      when: () => !routeIsInbox(location.pathname),
    },
    {
      effect: "moves nothing",
      id: "toggle-sidebar",
      keys: "Shift+S",
      label: "Toggle sidebar",
      run: () => {
        const focused = document.activeElement;
        const region = workspace.area.current?.parentElement;
        if (workspace.shown && focused !== null && region?.contains(focused)) {
          armHandOff(focused, region);
        }
        armBarFor(focused);
        setSidebarHidden(!sidebarHidden);
      },
      when: () => !isCompactViewport && !issueFrame,
    },
    detailsDrawer === undefined
      ? {
          effect: "moves nothing",
          id: "toggle-margin",
          keys: "Shift+M",
          label: "Toggle margin",
          run: () => {
            armBarFor(document.activeElement);
            setMarginHidden(!marginHidden);
          },
          when: () => !isCompactViewport && hasMargin,
        }
      : {
          effect: "moves the reader",
          id: "toggle-details",
          keys: "Shift+M",
          label: "Open or close Details",
          run: () => detailsDrawer.setOpen(!detailsDrawer.open, "reader"),
        },
  ]);
  const login = user.login;
  const signOut = useKeyedWrite({
    endsWithSession: true,
    inline: true,
    keyed: false,
    label: (_signingOut: string) => "Sign out",
    onError: (_error, signingOut) => signIns.stillSignedIn(signingOut),
    onSuccess: (_answer, signingOut) => {
      identifyBrowserUser(undefined, signingOut);
      void queryClient.resetQueries({ queryKey: ["whoami"] });
      removeReaderReads(queryClient);
      writesOf(queryClient).signedOut(signingOut);
      signIns.signedOut(signingOut);
    },
    method: "POST",
    write: (signingOut) =>
      signOutWithDeviceCleanup(signingOut, () => writesOf(queryClient).takenOver()).catch(
        (error) => (isNoIdentity(error) ? { ok: true as const } : Promise.reject(error))
      ),
  });
  const signOutRefused = useRefusalOfSubject(signOut, (signingOut) => signingOut === login);
  const [askingTabs, setAskingTabs] = useState(false);
  const projectRoute = parseProjectPath(location.pathname);
  const pageIdentity =
    (unknownRoute ? undefined : parseIssuePath(location.pathname)?.key) ??
    projectRoute?.project ??
    (workspace.shown ? AGENT_WORKSPACE_PATH : location.pathname);
  const savesPage = projectRoute?.kind === "document" ? location.pathname : pageIdentity;
  // biome-ignore lint/correctness/useExhaustiveDependencies: the page is what the saves are of; leaving it ends them.
  useLayoutEffect(() => endSavesOfPage, [savesPage]);
  const continuesExpired = replaced && continuesExpiredFollowing(location);

  const previousPage = useRef(pageIdentity);
  const previousLocation = useRef(location.key);
  useEffect(() => {
    const pageChanged = previousPage.current !== pageIdentity;
    const navigated = previousLocation.current !== location.key;
    previousPage.current = pageIdentity;
    previousLocation.current = location.key;
    if (navigated) drawerDeparture.current = null;
    if (!pageChanged || !navigated) return;
    if (workspace.shown && hasPaneFocus()) return;
    if (continuesExpired) return;
    focusPageMain(mainRef.current);
  }, [continuesExpired, location.key, pageIdentity, workspace.shown]);
  useFocusAfterPress(mainRef);

  const navigation = (
    <NavigationContents
      closeButtonRef={closeButtonRef}
      compact={isCompactViewport || issueFrame}
      onClose={() => setNavigationOpen(false)}
      onCreateIssue={() => setCreateOpen(true)}
      onHideSidebar={() => setSidebarHidden(true)}
      onOpenInboxDrawer={() => setInboxDrawer("open")}
      onSearch={() => setBarOpen(true)}
      onSignOut={() => {
        if (askingTabs) return;
        setAskingTabs(true);
        const askTabs = () => signIns.unsentElsewhere(login);
        void (lineSavesAnswered(login)?.then(askTabs) ?? askTabs()).then((elsewhere) => {
          setAskingTabs(false);
          const writes = writesOf(queryClient);
          if (writes.takenOver()) return;
          const unsent = new Map<string, string>();
          for (const { key, label } of [
            ...unsentChanges(writes.rows(), login),
            ...elsewhere.unsent,
          ]) {
            if (!unsent.has(key)) unsent.set(key, label);
          }
          const ask = unsent.size > 0 || elsewhere.unanswered;
          const question = signOutQuestion([...unsent.values()], elsewhere.unanswered);
          if (ask && !window.confirm(question)) return;
          signIns.signingOut(login);
          signOut.mutate(login);
        });
      }}
      signOutError={
        signOutRefused && signOut.error !== null ? signOutFailure(signOut.error) : undefined
      }
      signOutPending={signOut.isPending || askingTabs}
      user={user}
    />
  );

  return (
    <ShellProviders
      agentWorkspace={workspace.navigation}
      drawer={detailsDrawer}
      navigation={shellNavigation}
      openHelp={openHelp}
    >
      <div
        className={`${fillsViewport ? "flex h-screen flex-col supports-[height:100dvh]:h-dvh xl:flex-row" : "xl:flex"} ${canvasText}`}
        data-testid="app-shell"
      >
        <ShellReads />
        <a
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          className={`sr-only focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:z-50 focus:rounded-lg focus:px-4 focus:py-2 ${railFocusOverlayBg} ${railFocusOverlayText}`}
          href="#main-content"
        >
          Skip to content
        </a>
        {}
        <div
          // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
          className="pointer-events-none fixed right-[calc(var(--page-end,0px)_+_1rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] z-50 flex w-[min(28rem,calc(100%_-_var(--page-start,0px)_-_var(--page-end,0px)_-_2rem))] flex-col items-end gap-2 [--foot-floor:5rem] xl:[--foot-floor:0px] *:pointer-events-auto"
          ref={statusCornerRef}
        >
          <PendingWritesIndicator />
          <DraftsNotKept />
          {connection === "stuck" ? (
            <LiveUpdatesStopped />
          ) : connection === "reconnecting" ? (
            <p
              aria-live="polite"
              className={`rounded-full border px-3 py-1 text-xs font-medium shadow-lg ${calloutWarningBorder} ${statusConnecting.bg} ${statusConnecting.text}`}
              data-testid="connection-pill"
            >
              Reconnecting…
            </p>
          ) : null}
        </div>
        {}
        {isCompactViewport && !issueFrame && !inboxBarOnPhone ? (
          <header
            className={`flex items-center justify-between border-b px-3 xl:hidden ${railBorder} ${railBg} ${railText}`}
          >
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
              {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
              <Link className="shrink-0 text-lg font-semibold" to="/">
                Dispatch
              </Link>
              <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1">
                {routeIsInbox(location.pathname) ? (
                  <CompactInboxBadge onInboxPage />
                ) : (
                  <>
                    {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
                    <button
                      aria-label="Peek at the inbox without leaving this page"
                      className={`whitespace-nowrap rounded-full px-2 py-1 text-xs font-semibold ${railHoverBg}`}
                      onClick={() => setInboxDrawer("open")}
                      onFocus={preloadInboxDrawer}
                      onPointerEnter={preloadInboxDrawer}
                      type="button"
                    >
                      Peek
                    </button>
                    <CompactInboxBadge onInboxPage={false} />
                  </>
                )}
              </span>
            </div>
            <div className="flex shrink-0 items-center">
              {workspace.shown ? (
                // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
                <button
                  aria-expanded={agentSheetOpen}
                  aria-label="Open agents"
                  className={`rounded-lg px-3 py-2 text-sm font-medium ${railHoverBg}`}
                  onClick={() => setAgentSheetOpen(true)}
                  ref={agentSheetTrigger}
                  type="button"
                >
                  <span className="flex h-5 items-center">
                    <Icon name="rows" />
                  </span>
                </button>
              ) : null}
              {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
              <button
                aria-expanded={navigationOpen}
                aria-label="Open navigation"
                className={`rounded-lg px-3 py-2 text-sm font-medium ${railHoverBg}`}
                onClick={({ currentTarget }) => {
                  currentTarget.focus({ preventScroll: true });
                  openedByMenu.current = currentTarget;
                  setNavigationOpen(true);
                }}
                ref={menuButton}
                type="button"
              >
                Menu
              </button>
            </div>
          </header>
        ) : null}
        {(isCompactViewport || issueFrame) && navigationOpen ? (
          <>
            {}
            <div
              aria-hidden="true"
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`fixed inset-0 z-50 ${backdrop50}`}
              onClick={() => setNavigationOpen(false)}
            />
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            {/* biome-ignore lint/a11y/useKeyWithClickEvents: observes activation of links by pointer or keyboard */}
            <aside
              aria-label="Navigation"
              aria-modal="true"
              // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
              className={`fixed inset-y-0 left-0 z-50 flex w-80 max-w-[calc(100vw-2rem)] flex-col overflow-y-auto border-b p-5 shadow-2xl ${railBorder} ${railBg} ${railText}`}
              onClick={(event) => {
                if (!event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
                const link = event.target instanceof Element && event.target.closest("a[href]");
                if (
                  link instanceof HTMLAnchorElement &&
                  link.href === window.location.href &&
                  createPath(location) !== createPath(window.location)
                ) {
                  drawerDeparture.current = pageMenuButton.current;
                }
              }}
              ref={drawer.containerRef}
              role="dialog"
            >
              {navigation}
            </aside>
          </>
        ) : null}
        {iconRailShown ? (
          <ShellIconRail
            navigationOpen={navigationOpen}
            onOpenNavigation={() => setNavigationOpen(true)}
            project={routeProject}
            user={user}
          />
        ) : issueFrame ? null : isCompactViewport ? (
          sidebarHidden ? null : (
            <div
              aria-hidden="true"
              className={`hidden order-1 w-80 xl:block ${workspace.shown ? "box-content border-r" : ""}`}
            />
          )
        ) : sidebarHidden ? (
          <aside
            aria-label="Collapsed sidebar"
            // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
            className={`fixed inset-y-0 left-0 z-10 hidden w-14 justify-center border-r p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
            data-testid="sidebar-rail"
            {...focusGoesTo('[aria-label="Hide sidebar"]')}
          >
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            <button
              aria-label="Show sidebar"
              className={`min-h-11 min-w-11 rounded-lg text-sm font-medium ${railHoverBg}`}
              onClick={() => setSidebarHidden(false)}
              type="button"
            >
              <span aria-hidden="true">›</span>
            </button>
          </aside>
        ) : (
          <aside
            aria-label="Navigation"
            className={`relative hidden order-1 w-80 max-w-none border-r [overflow-anchor:none] xl:block ${workspace.shown ? "box-content" : ""} ${railBorder} ${railBg} ${railText}`}
            {...focusGoesTo('[aria-label="Show sidebar"]')}
          >
            {}
            {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
            <div className="sticky top-0 flex h-dvh flex-col overflow-y-auto p-5" tabIndex={-1}>
              {navigation}
            </div>
          </aside>
        )}
        {}
        <PageReadTogether page={location.pathname}>
          <main
            className={
              issueFrame
                ? // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
                  `min-h-dvh min-w-0 flex-1 outline-none md:pl-14 ${pagePaperBg}`
                : `min-w-0 flex-1 outline-none xl:order-2 ${mainInset} ${fillsViewport ? "flex min-h-0 flex-col" : ""} ${mainLayoutClass}`
            }
            data-shell-layout={issueFrame || fullWidth ? "full-width" : "standard"}
            {...(issueFrame ? { [NO_HOVER_PREVIEW_ATTRIBUTE]: "" } : {})}
            {...(!issueFrame && !fillsViewport ? { [DOCUMENT_SCROLL_ATTRIBUTE]: "" } : {})}
            data-testid="main-content"
            id="main-content"
            ref={takeMain}
            tabIndex={-1}
          >
            <ChoiceSwapRange entry={location.key} frame={issueFrame} main={mainRef} />
            <ErrorBoundary region="this page" resetKey={location.pathname}>
              <Suspense fallback={issueFrame ? <IssueFrameFallback /> : <IssuePageFallback />}>
                <PageDrawings
                  drawerDeparture={drawerDeparture}
                  navigationTrigger={pageMenuButton}
                  page={mainRef}
                >
                  <ShellRoutes />
                </PageDrawings>
              </Suspense>
            </ErrorBoundary>
            {}
            <MountedLiveViews
              collapsed={agentColumnHidden}
              compact={isCompactViewport}
              onCollapsedChange={setAgentColumnHidden}
              onSheetClose={() => setAgentSheetOpen(false)}
              onWidthChange={(width) => setAgentColumnWidth(clampColumnWidth(width))}
              sheetOpen={agentSheetOpen}
              sheetTriggerRef={agentSheetTrigger}
              width={agentColumnWidth}
              workspace={workspace}
            />
          </main>
          <ErrorBoundary region="the margin" resetKey={location.pathname}>
            <MarginColumn
              collapsed={marginHidden}
              onCollapsedChange={setMarginHidden}
              onWidthChange={setMarginWidth}
              width={marginWidth}
            />
          </ErrorBoundary>
        </PageReadTogether>
        <SearchPalette onClose={() => setBarOpen(false)} open={barOpen} />
        {inboxDrawer !== "unopened" ? (
          <ErrorBoundary region="the Inbox drawer" resetKey={location.pathname}>
            <Suspense fallback={null}>
              <LazyInboxDrawer onClose={closeInboxDrawer} open={inboxDrawer === "open"} />
            </Suspense>
          </ErrorBoundary>
        ) : null}
        <ShellDialogs
          creating={createOpen}
          onCreateClose={() => setCreateOpen(false)}
          onHelpClose={() => setHelpSnapshot(null)}
          shortcuts={helpSnapshot}
        />
        <LinkClickHost />
        <RefPreviewHost surface="reference-hover-card" />
        <SelectedWordsBar />
      </div>
    </ShellProviders>
  );
}

function AuthenticatedApp({ user }: { user: SignedInUser }): ReactNode {
  const queryClient = useQueryClient();
  const login = user.login;
  useEffect(() => {
    writesOf(queryClient).resume(login);
  }, [login, queryClient]);
  const accountQuery = githubAccountQuery(user.principal_key);
  const githubAccount = useQuery(accountQuery);
  const { replaced: accountUnread } = usePageRead(accountQuery.queryKey, githubAccount);
  useGitHubAccountSharing(user.principal_key, githubAccount.data);
  setGitHubSnippetReader(
    login,
    user.principal_key ?? "",
    user.principal_key === undefined || accountUnread ? null : (githubAccount.data ?? "pending")
  );
  useEventFeed();
  return (
    <KeymapProvider>
      <AgentRegistryPoller />
      {navigator.serviceWorker ? (
        <Suspense fallback={null}>
          <PushBrowser login={login} />
        </Suspense>
      ) : null}
      <TextAskCard.Provider value={TextAskBlockCard}>
        <AppShell user={user} />
      </TextAskCard.Provider>
    </KeymapProvider>
  );
}

const signIns = new SignInChannel(
  typeof BroadcastChannel === "undefined" ? undefined : new BroadcastChannel("dispatch-sign-in"),
  typeof window === "undefined" ? undefined : window,
  typeof navigator === "undefined" ? undefined : (navigator.locks ?? undefined)
);

export function unsentChanges(rows: readonly Write[], login: string): UnsentChange[] {
  const writes = rows
    .filter((row) => row.login === login && row.presentation !== "quiet" && row.status !== "made")
    .map((row) => ({ key: row.key, label: row.label }));
  return [...writes, ...unsentLines(login)];
}

export function signOutQuestion(unsent: readonly string[], unanswered = false): string {
  const elsewhere = "any unsent changes in your other Dispatch tabs";
  if (unsent.length === 0) return `Sign out and discard ${elsewhere}?`;
  const count = unsent.length === 1 ? "1 unsent change" : `${unsent.length} unsent changes`;
  const what = unanswered ? `${count}, and ${elsewhere}` : count;
  return `Sign out and discard ${what}?\n\n${unsent.map((label) => `• ${label}`).join("\n")}`;
}

async function heldWritesOfGoneHolder(queryClient: QueryClient, login: string): Promise<void> {
  const writes = writesOf(queryClient);
  const held = writes.heldSignOut(login);
  const signedInNow = async () =>
    readWhoAmI(queryClient).then(
      (user) => user?.login,
      (error: unknown) => (isNoIdentity(error) ? null : login)
    );
  let who = await signedInNow();
  if (who === login || who === undefined) {
    do {
      const settled = Promise.withResolvers<void>();
      setTimeout(settled.resolve, SIGN_OUT_SETTLE_MS);
      await settled.promise;
      if (writes.heldSignOut(login) !== held) return;
      if (queryClient.getQueryState(whoAmIQuery().queryKey) === undefined) return;
      who = await signedInNow();
    } while (who === undefined);
  }
  if (who === null) writes.dropLogin(login);
  else if (who === login) writes.releaseUnsettled(login, held);
}

function ReloadForAnotherPerson(): ReactNode {
  useDocumentTitle("Dispatch");
  const [stillHere, setStillHere] = useState(false);
  useEffect(() => {
    const bound = window.setTimeout(() => setStillHere(true), SAVE_BOUND_MS);
    return () => window.clearTimeout(bound);
  }, []);
  if (!stillHere) return <ShellSkeleton />;
  return (
    <ShellMessagePage title="Another person signed in.">
      <div className="mt-4" role="alert">
        {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
        <button
          className={`text-sm font-medium underline ${linkText} ${linkHoverText}`}
          onClick={() => void reloadForAnotherPerson()}
          type="button"
        >
          Reload
        </button>
      </div>
    </ShellMessagePage>
  );
}

const SIGN_IN_ASKED_AGAIN_MS = 10_000;

export function AuthGate(): ReactNode {
  const queryClient = useQueryClient();
  const [lastEnd, setLastEnd] = useState<Error | null>(null);
  const whoAmI = useQuery({
    ...whoAmIQuery(),
    refetchInterval: ({ state: { data, dataUpdatedAt, error } }) => {
      const unanswered =
        dataUpdatedAt < signInToldAt(queryClient) && error !== null && !isReadRefusal(error);
      const showsPerson = lastEnd === null && data !== undefined;
      return unanswered && showsPerson ? SIGN_IN_ASKED_AGAIN_MS : false;
    },
  });
  const sessionEnd = isUnauthorized(whoAmI.error)
    ? whoAmI.error
    : whoAmI.isSuccess
      ? null
      : lastEnd;
  if (sessionEnd !== lastEnd) setLastEnd(sessionEnd);
  const signedOut = sessionEnd !== null;
  useEffect(() => {
    if (!signedOut) return;
    setGitHubSnippetReader("");
    removeReaderReads(queryClient);
  }, [queryClient, signedOut]);
  useEffect(
    () =>
      writesOf(queryClient).onSignedOut((person) => {
        setGitHubSnippetReader("");
        liveViewsSignedOut(queryClient, person);
        draftStoresSignedOut(queryClient, person);
      }),
    [queryClient]
  );
  const login = signedOut ? undefined : whoAmI.data?.login;
  const known = signedOut || whoAmI.data !== undefined;
  useLayoutEffect(() => {
    if (known) identifyBrowserUser(login);
  }, [known, login]);
  const [shellFor, setShellFor] = useState<string>();
  if (shellFor !== undefined && login !== shellFor) setShellFor(undefined);
  const [reloading, setReloading] = useState(false);
  useEffect(() => {
    if (!known || reloading) return;
    const writes = writesOf(queryClient);
    writes.signedIn(login, login !== undefined);
    liveViewsSignedIn(queryClient, login);
    draftStoresSignedIn(queryClient, login);
    if (writes.takenOver()) {
      setReloading(true);
      void reloadForAnotherPerson();
      return;
    }
    signIns.signedIn(login ?? null);
    if (login !== undefined) setShellFor(login);
  }, [known, login, queryClient, reloading]);
  const endConfirmed = isNoIdentity(sessionEnd);
  useEffect(() => {
    if (endConfirmed) writesOf(queryClient).signedIn(undefined);
  }, [endConfirmed, queryClient]);
  useEffect(() => {
    const writes = writesOf(queryClient);
    return signIns.listen({
      changed: () => void askAfterSignInNews(queryClient),
      holderGone: (gone) => void heldWritesOfGoneHolder(queryClient, gone),
      signedOut: (signedOut) => {
        writes.dropLogin(signedOut);
        identifyBrowserUser(undefined, signedOut);
      },
      signingOut: (signingOut) => writes.holdFor(signingOut),
      stillSignedIn: (still) => writes.release(still),
      unsent: (of) => unsentChanges(writes.rows(), of),
    });
  }, [queryClient]);

  if (reloading) return <ReloadForAnotherPerson />;
  if (!known && !readFailed(whoAmI)) {
    return <ShellSkeleton />;
  }
  const identity = sessionEnd instanceof ApiError ? sessionEnd.body : whoAmI.data;
  const canonical =
    identity?.former === true && Array.isArray(identity.origins) ? identity.origins[0] : undefined;
  if (typeof canonical === "string" && /^https?:\/\//i.test(canonical)) {
    return (
      <ShellMessagePage title="Dispatch moved">
        <Suspense fallback={null}>
          <CloseFormerPush />
        </Suspense>
        <p className={`mt-3 ${textSecondaryOnSurface}`}>
          Open Dispatch at{" "}
          <a className={`underline ${linkText} ${linkHoverText}`} href={canonical}>
            {canonical}
          </a>
          .
        </p>
      </ShellMessagePage>
    );
  }
  if (signedOut) {
    return <SignInPage />;
  }
  if (whoAmI.data !== undefined) {
    return shellFor === whoAmI.data.login ? (
      <AuthenticatedApp user={whoAmI.data} />
    ) : (
      <ShellSkeleton />
    );
  }
  return <ConnectionErrorPage onRetry={() => void whoAmI.refetch()} read={whoAmI} />;
}

export function App(): ReactNode {
  return <AuthGate />;
}
