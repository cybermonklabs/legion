import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  lazy,
  type ReactNode,
  Suspense,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { ApiError, api, isNoIdentity, isUnauthorized } from "./api/client";
import { useEventFeed } from "./api/event-feed";
import { githubAccountQuery, useGitHubAccountSharing } from "./api/github-account";
import { type SignedInUser, whoAmIQuery } from "./api/queries";
import { askSignInAgain, removeReaderReads } from "./api/query-client";
import { backgroundRead, readingAs, sameRead } from "./api/read-purpose";
import { AppShell, signIns, unsentChanges } from "./app-shell";
import { KeymapProvider } from "./components/KeymapProvider";
import { MarkdownTableViewsProvider } from "./components/markdown-table-state";
import { DRAFT_STORES } from "./drafts.generated";
import { classifyDocumentParagraph } from "./features/doc/document-paragraphs";
import { TextAskBlockCard } from "./features/doc/TextAskBlockCard";
import {
  CheckInChartSlot,
  CheckInStandingSlot,
} from "./features/inbox/check-ins/check-in-chart-slots";
import { AgentRegistryPoller } from "./features/refs/agent-registry";
import { setGitHubSnippetReader } from "./features/refs/github-snippets";
import { TextAskCard } from "./features/refs/markdown-cards";
import { StandaloneParagraphClassifier } from "./features/refs/standalone-paragraphs";
import { SIGN_OUT_SETTLE_MS } from "./features/shell/sign-in-channel";
import { resetQuotes } from "./features/threads/quote-reply";
import "./writes.generated";
import { writesOf } from "./features/writes/useWrites";
import { identifyBrowserUser } from "./lib/browser-timings";
import { ShellSkeleton } from "./loading-frames";
import { ConnectionErrorPage, ShellMessagePage, SignInPage } from "./message-pages";
import { linkHoverText, linkText, textSecondaryOnSurface } from "./theme/shell-classes";

const noPushUI = () => ({ default: () => null });
// The Inbox's check-in chart and row chips read the issue's timeline, which the issue page owns;
// the Inbox takes them from these slots (features/inbox/check-ins/check-in-chart-slots.ts).
const CheckInChart = lazy(() =>
  import("./features/issue-page/timeline/check-in/CheckInChart").then((module) => ({
    default: module.CheckInChart,
  }))
);
const CheckInStanding = lazy(() =>
  import("./features/issue-page/timeline/check-in/CheckInStanding").then((module) => ({
    default: module.CheckInStanding,
  }))
);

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

function AuthenticatedApp({ user }: { user: SignedInUser }): ReactNode {
  const queryClient = useQueryClient();
  const login = user.login;
  useEffect(() => {
    writesOf(queryClient).resume(login);
  }, [login, queryClient]);
  const githubAccount = useQuery(githubAccountQuery(user.principal_key));
  useGitHubAccountSharing(user.principal_key, githubAccount.data);
  setGitHubSnippetReader(
    login,
    user.principal_key ?? "",
    user.principal_key === undefined || githubAccount.isError
      ? null
      : (githubAccount.data ?? "pending")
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
        <StandaloneParagraphClassifier.Provider value={classifyDocumentParagraph}>
          <MarkdownTableViewsProvider key={login}>
            <CheckInChartSlot.Provider value={CheckInChart}>
              <CheckInStandingSlot.Provider value={CheckInStanding}>
                <AppShell user={user} />
              </CheckInStandingSlot.Provider>
            </CheckInChartSlot.Provider>
          </MarkdownTableViewsProvider>
        </StandaloneParagraphClassifier.Provider>
      </TextAskCard.Provider>
    </KeymapProvider>
  );
}

async function heldWritesOfGoneHolder(queryClient: QueryClient, login: string): Promise<void> {
  const writes = writesOf(queryClient);
  const held = writes.heldSignOut(login);
  const same = sameRead();
  const signedInNow = () =>
    same(() => api.whoAmI()).then(
      (user) => user.login,
      (error: unknown) => (isNoIdentity(error) ? null : login)
    );
  let who = await signedInNow();
  if (who === login) {
    const settled = Promise.withResolvers<void>();
    setTimeout(settled.resolve, SIGN_OUT_SETTLE_MS);
    await settled.promise;
    who = await signedInNow();
  }
  if (who === null) writes.dropLogin(login);
  else if (who === login) writes.releaseUnsettled(login, held);
  else writes.release(login, held);
  if (who !== login) void same(() => askSignInAgain(queryClient));
}

function shownLogin(queryClient: QueryClient): string | null | undefined {
  const whoAmI = queryClient.getQueryState(whoAmIQuery().queryKey);
  return isUnauthorized(whoAmI?.error) ? null : whoAmI?.data?.login;
}

function followingSignIns(queryClient: QueryClient): (login: string | null) => void {
  let asked: string | null | undefined;
  return (login) => {
    if (login === asked) return;
    const same = asked === undefined && login === shownLogin(queryClient);
    asked = login;
    const ask = () => askSignInAgain(queryClient);
    void (same ? readingAs(backgroundRead(), ask) : ask()).finally(() => {
      if (asked === login) asked = undefined;
    });
  };
}

export function AuthGate(): ReactNode {
  const queryClient = useQueryClient();
  const whoAmI = useQuery(whoAmIQuery());
  const signedOut = whoAmI.isError && isUnauthorized(whoAmI.error);
  const login = signedOut ? undefined : whoAmI.data?.login;
  useEffect(() => {
    if (!signedOut) return;
    setGitHubSnippetReader("");
    removeReaderReads(queryClient);
  }, [queryClient, signedOut]);
  useEffect(
    () =>
      writesOf(queryClient).onSignedOut((person) => {
        if (person === login) resetQuotes();
        setGitHubSnippetReader("");
        for (const store of DRAFT_STORES) store.signedOut(queryClient, person);
      }),
    [login, queryClient]
  );
  const known = signedOut || whoAmI.data !== undefined;
  useLayoutEffect(() => {
    if (!known) return;
    resetQuotes();
    identifyBrowserUser(login);
  }, [known, login]);
  const [shellFor, setShellFor] = useState<string>();
  if (shellFor !== undefined && login !== shellFor) setShellFor(undefined);
  const readsFor = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!known) return;
    if (login !== undefined && readsFor.current !== undefined && login !== readsFor.current) {
      removeReaderReads(queryClient);
    }
    readsFor.current = login;
    writesOf(queryClient).signedIn(login);
    for (const store of DRAFT_STORES) store.signedIn?.(queryClient, login);
    signIns.signedIn(login ?? null);
    if (login !== undefined) setShellFor(login);
  }, [known, login, queryClient]);
  useEffect(() => {
    const writes = writesOf(queryClient);
    return signIns.listen({
      changed: followingSignIns(queryClient),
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

  if (whoAmI.isPending) {
    return <ShellSkeleton />;
  }
  const identity = signedOut && whoAmI.error instanceof ApiError ? whoAmI.error.body : whoAmI.data;
  const canonical =
    identity?.former === true && Array.isArray(identity.origins) ? identity.origins[0] : undefined;
  if (typeof canonical === "string" && /^https?:\/\//i.test(canonical)) {
    return (
      <ShellMessagePage title="Dispatch moved">
        <Suspense fallback={null}>
          <CloseFormerPush />
        </Suspense>
        <p className={`mt-2 text-sm ${textSecondaryOnSurface}`}>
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
  return <ConnectionErrorPage onRetry={() => void whoAmI.refetch()} />;
}

export function App(): ReactNode {
  return <AuthGate />;
}
