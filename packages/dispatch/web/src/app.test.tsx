import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { AuthenticatedUser, Comment, IssueDetails } from "@legion/contracts";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { signOutItem } from "./__tests__/account-menu";
import { answerDoneReads, doneIssue, pagesWithFacts } from "./__tests__/done-reads";
import { realClock, settle, tick } from "./__tests__/fake-clock";
import { afterFrameAndTasks, nextFrame } from "./__tests__/frames";
import { graphNode } from "./__tests__/graph-fixture";
import { heldSession } from "./__tests__/held-session";
import { noAnswer, refusal } from "./__tests__/kept-page";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { installFakeLiveSockets } from "./__tests__/live-socket-harness";
import { answerRegistry } from "./__tests__/registry-states";
import { answerAgentStates, answerIssuePatches } from "./__tests__/send-answers";
import { userOnFakeClock } from "./__tests__/user";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import { githubAccountQuery } from "./api/github-account";
import { liveSocketFor } from "./api/live-socket";
import { readContext } from "./api/read-purpose";
import { AuthGate } from "./app";
import { pageLoadedAgainFor, renderApp } from "./app-sign-out-fixture";
import {
  actionWriteBegins,
  endPressOnLeaving,
  pressIsArmedOwn,
  pressOfWrite,
  pressWriteOut,
} from "./components/focus-place";
import { heldPress } from "./components/held-press";
import { CREDENTIALS_PATH, INBOX_PATH } from "./lib/app-route-paths";
import "./features/document/DocumentPage";
import "./features/issue-page/IssuePage";
import "./features/issue-page/IssueOutlinePage";
import "./features/margin/Margin";
import "./features/project/ProjectPage";
import { issueDetails } from "./features/issue-page/decisions-filter/decisions-fixtures";
import { readComment } from "./features/issue-page/outline-fixtures";
import { stubReads } from "./features/issue-page/slots/stage-fixtures";
import { drawGitHubSnippets } from "./features/refs/github-snippets";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { buildIssuePath } from "./features/refs/page-routes";
import { MD_VIEWPORT_QUERY } from "./features/shell/useDialog";
import { SendStoppedError } from "./features/writes/keyed-write";
import { writesOf } from "./features/writes/useWrites";
import { plainWrite } from "./features/writes/write-store";
import { userPreferenceStorageKey } from "./hooks/userPreference";
import * as browserTimings from "./lib/browser-timings";
import * as rum from "./lib/rum";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test.each([200, 401])(
  "the former address links to the canonical Dispatch on whoami %i",
  async (status) => {
    const canonical = "https://new.example.test";
    const address = { former: true as const, origins: [canonical, "https://old.example.test"] };
    const user = { event_head: "0", kind: "user" as const, login: "alice", ...address };
    const refusal = { code: "NO_IDENTITY", error: "sign in", ...address };
    const whoami = spyOn(api, "whoAmI").mockImplementation(async () => {
      if (status === 401) throw new ApiError(401, refusal);
      return user;
    });
    const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queries}>
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      expect(await screen.findByRole("heading", { name: "Dispatch moved" })).toBeVisible();
      expect(screen.getByRole("link", { name: canonical })).toHaveAttribute("href", canonical);
      expect(screen.queryByRole("link", { name: "Sign in with Google" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
      liveSocketFor(queries).close();
      queries.clear();
      whoami.mockRestore();
    }
  }
);

test("signing out shows the sign-in page without a reload and ends the event feed's socket", async () => {
  const user = userEvent.setup();
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;

  let signedIn = true;
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(async () => {
    if (!signedIn) {
      throw new ApiError(401, { error: "unauthorized" });
    }
    return { event_head: "0", kind: "user", login: "alice" };
  });
  const logout = spyOn(api, "logout").mockImplementation(async () => {
    signedIn = false;
    return { ok: true };
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);

  const sockets = installFakeLiveSockets();

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const socket = await waitFor(() => sockets.latest());
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    expect(socket.closedWith).toBeUndefined();

    await user.click(await signOutItem(user));

    await waitFor(() => expect(logout).toHaveBeenCalled());
    await screen.findByRole("link", { name: "Sign in with Google" });

    expect(socket.unsubscribes()).toEqual([{ type: "unsubscribe", sub }]);
    await waitFor(() => expect(socket.closedWith).toBe(1000));
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
    whoAmI.mockRestore();
    logout.mockRestore();
    listIssues.mockRestore();
    listProjects.mockRestore();
    getMyState.mockRestore();
    getInbox.mockRestore();
    liveSocketFor(queryClient).close();
    sockets.restore();
  }
});

function aliceWrite(
  queryClient: QueryClient,
  attempts: string[],
  refuse = false
): Promise<unknown> {
  let pressed: Promise<unknown> = Promise.resolve();
  act(() => {
    pressed = writesOf(queryClient)
      .run({
        detail: null,
        kind: plainWrite,
        label: refuse ? "CORE-2 set to done" : "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          attempts.push(bounds.login ?? "nobody");
          bounds.sent?.({
            body: { status: "done" },
            method: "PATCH",
            path: "/api/v1/issues/CORE-1",
          });
          return Promise.reject(
            refuse
              ? new ApiError(422, { code: "ISSUE_INPUT", error: "refused" })
              : new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
          );
        },
      })
      .catch((error: unknown) => error);
  });
  return pressed;
}

test("a sign-in from another tab drops every write of the person before, stops it and sends nothing", async () => {
  jest.useFakeTimers();
  let login = "alice";
  const purposes: string[] = [];
  const app = renderApp({
    whoAmI: async () => {
      purposes.push(readContext().purpose);
      return { event_head: "0", kind: "user", login };
    },
  });
  const otherTab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    const out = aliceWrite(app.queryClient, attempts);
    const refused = aliceWrite(app.queryClient, attempts, true);
    await waitFor(() =>
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["sending", "refused"])
    );
    expect(keptWrites()).toHaveLength(2);
    expect(await refused).toBeInstanceOf(ApiError);

    login = "bob";
    purposes.splice(0);
    act(() => otherTab.postMessage("bob"));
    await pageLoadedAgainFor("bob");
    expect(app.reload).toHaveBeenCalledTimes(1);
    expect(purposes[0]).not.toBe("background");
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(await out).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([]);
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(attempts.every((attempted) => attempted === "alice")).toBe(true);

    purposes.splice(0);
    act(() => {
      otherTab.postMessage({ signingOut: "alice", tab: "closing" });
      otherTab.postMessage({ gone: true, tab: "closing" });
    });
    await waitFor(() => expect(purposes).toHaveLength(1));
    expect(purposes).not.toContain("background");
  } finally {
    realClock();
    otherTab.close();
    app.teardown();
  }
});

test("the lines drawn for a GitHub link stay when a later read of the reader's GitHub account gets no answer, and go when Dispatch refuses it", async () => {
  const getAccount = spyOn(api, "getGitHubAccount").mockResolvedValue({
    connection_generation: "1",
    github_login: "alice-gh",
    github_user_id: "42",
    state: "connected",
  });
  const getSnippet = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: Date.now() + 60_000, repositoryId: "30" },
    snippet: { commit: "a".repeat(40), lines: ["the first line"], path: "guide.txt" },
  });
  const user = {
    event_head: "0",
    kind: "user",
    login: "alice",
    principal_key: "alice-key",
  } as const;
  const app = renderApp({ whoAmI: async () => user });
  const { queryKey } = githubAccountQuery(user.principal_key);
  const readAgain = (error: Error) => {
    getAccount.mockRejectedValue(error);
    return act(() => app.queryClient.invalidateQueries({ queryKey }));
  };
  const text = document.createElement("div");
  text.innerHTML = '<p><a href="https://github.com/acme/widgets/blob/main/guide.txt#L1"></a></p>';
  document.body.append(text);
  try {
    await waitFor(() => expect(app.queryClient.getQueryData(queryKey)).toBeDefined());
    const stop = drawGitHubSnippets(text);
    const lines = await within(text).findByText("the first line");
    await readAgain(noAnswer());
    expect(app.queryClient.getQueryState(queryKey)?.status).toBe("error");
    expect(lines.isConnected).toBe(true);
    await readAgain(refusal());
    expect(lines.isConnected).toBe(false);
    stop();
  } finally {
    text.remove();
    app.teardown();
    getAccount.mockRestore();
    getSnippet.mockRestore();
  }
});

test("a lapsed session keeps every write, and the same person's sign-in resumes them", async () => {
  jest.useFakeTimers();
  const sockets = installFakeLiveSockets();
  let signedIn = true;
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  const spies = [
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const rereadWhoAmI = () =>
    act(() => void queryClient.invalidateQueries({ queryKey: ["whoami"] }));
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const keys: string[] = [];
    let up = false;
    let out: Promise<{ key: string } | null> = Promise.resolve(null);
    act(() => {
      out = writesOf(queryClient).run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          keys.push(bounds.key);
          bounds.sent?.({
            body: { status: "done" },
            method: "PATCH",
            path: "/api/v1/issues/CORE-1",
          });
          return up
            ? Promise.resolve({ key: "CORE-1" })
            : Promise.reject(new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed")));
        },
      });
    });
    const attempts: string[] = [];
    void aliceWrite(queryClient, attempts, true);
    await waitFor(() =>
      expect(
        writesOf(queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["sending", "refused"])
    );

    signedIn = false;
    await rereadWhoAmI();
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() =>
      expect(
        writesOf(queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["queued", "refused"])
    );
    expect(keptWrites()).toHaveLength(2);
    const made = keys.length;
    await tick(2_500);
    expect(keys).toHaveLength(made);

    signedIn = true;
    up = true;
    await rereadWhoAmI();
    await screen.findByText(wholeText("Signed in as alice"));
    expect(await out).toEqual({ key: "CORE-1" });
    expect(new Set(keys).size).toBe(1);
    expect(writesOf(queryClient).rows()).toMatchObject([
      { label: "CORE-2 set to done", status: "refused" },
    ]);
    expect(keptWrites()).toHaveLength(1);
  } finally {
    realClock();
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    whoAmI.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

test("signing out asks first, then drops every write here and tells every other tab", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const sockets = installFakeLiveSockets();
  let signedIn = true;
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  const logout = spyOn(api, "logout").mockImplementation(async () => {
    signedIn = false;
    return { ok: true };
  });
  const spies = [
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const originalConfirm = window.confirm;
  const asked: string[] = [];
  let answer = false;
  window.confirm = (message?: string) => {
    asked.push(message ?? "");
    return answer;
  };
  const otherTab = new BroadcastChannel("dispatch-sign-in");
  const told: unknown[] = [];
  otherTab.addEventListener("message", (event) => told.push(event.data));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const asksBeforeLeaving = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    const out = aliceWrite(queryClient, attempts);
    void aliceWrite(queryClient, attempts, true);
    await waitFor(() => expect(writesOf(queryClient).rows()).toHaveLength(2));
    expect(keptWrites()).toHaveLength(2);
    expect(asksBeforeLeaving()).toBe(true);

    await user.click(await signOutItem(user));
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(asked).toEqual([
      "Sign out and discard 2 unsent changes?\n\n• CORE-1 set to done\n• CORE-2 set to done",
    ]);
    expect(logout).not.toHaveBeenCalled();
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(writesOf(queryClient).rows()).toHaveLength(2);
    expect(keptWrites()).toHaveLength(2);

    answer = true;
    const signOut = await signOutItem(user);
    await waitFor(() => expect(signOut).not.toHaveAttribute("aria-disabled", "true"));
    await user.click(signOut);
    await waitFor(() => expect(writesOf(queryClient).rows()).toEqual([]));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(logout).toHaveBeenCalledTimes(1);
    expect(await out).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([]);
    expect(asksBeforeLeaving()).toBe(false);
    await waitFor(() =>
      expect(told).toContainEqual(expect.objectContaining({ signedOut: "alice" }))
    );
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
  } finally {
    realClock();
    otherTab.close();
    window.confirm = originalConfirm;
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    whoAmI.mockRestore();
    logout.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

test("a sign-out in another tab drops that person's writes here", async () => {
  jest.useFakeTimers();
  const sockets = installFakeLiveSockets();
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const spies = [
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const otherTab = new BroadcastChannel("dispatch-sign-in");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    const out = aliceWrite(queryClient, attempts);
    void aliceWrite(queryClient, attempts, true);
    await waitFor(() => expect(writesOf(queryClient).rows()).toHaveLength(2));
    expect(keptWrites()).toHaveLength(2);

    act(() => otherTab.postMessage({ signedOut: "alice" }));
    await waitFor(() => expect(writesOf(queryClient).rows()).toEqual([]));
    expect(await out).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([]);
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
  } finally {
    realClock();
    otherTab.close();
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    whoAmI.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

test("nothing is read and no socket opens until whoami answers, and the feed resumes from its event_head", async () => {
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const signedIn = Promise.withResolvers<AuthenticatedUser>();
  const whoAmI = spyOn(api, "whoAmI").mockReturnValue(signedIn.promise);
  const client = Object.getPrototypeOf(api) as Record<string, unknown>;
  const methods = Object.getOwnPropertyNames(client).filter(
    (name) => name !== "constructor" && name !== "whoAmI" && typeof client[name] === "function"
  );
  const held = methods.map((name) =>
    spyOn(api as unknown as Record<string, () => Promise<unknown>>, name).mockImplementation(
      () => Promise.withResolvers<never>().promise
    )
  );
  const called = () => methods.filter((_, index) => (held[index]?.mock.calls.length ?? 0) > 0);
  const sockets = installFakeLiveSockets();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() => expect(whoAmI).toHaveBeenCalledTimes(1));
    expect(called()).toEqual([]);
    expect(sockets.sockets).toHaveLength(0);

    await act(async () => signedIn.resolve({ event_head: "41", kind: "user", login: "alice" }));
    await waitFor(() => expect(sockets.sockets).toHaveLength(1));
    const socket = sockets.latest();
    act(() => socket.open());
    const [first] = socket.subscribes().filter((frame) => frame.view.kind === "events");
    expect(first?.resume).toEqual({ since: "41" });
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
    whoAmI.mockRestore();
    for (const spy of held) spy.mockRestore();
    liveSocketFor(queryClient).close();
    sockets.restore();
  }
});

test("project routes render the project page and a project document route", async () => {
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-10T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ]);
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue({
    items: [],
    limit: 200,
    offset: 0,
    total: 0,
  });
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue({
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: null,
    kind: "doc" as const,
    name: "Design notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE/design-notes",
    session_id: null,
    slug: "design-notes",
    versions: [],
  });
  const artifact = {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-1",
    issue_key: null,
    kind: "doc" as const,
    name: "Design notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE/design-notes",
    session_id: null,
    slug: "design-notes",
    versions: [],
  };
  const documentReads = [
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "sha256:design-notes",
      version: null,
      unsettled: true,
    }),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "listArtifactComments").mockResolvedValue([]),
    spyOn(api, "listArtifactAsks").mockResolvedValue([]),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "artifact-1", kind: "artifact" }),
    }),
  ];
  const done = answerDoneReads({ issues: [doneIssue(1)] });
  const renderRoute = (path: string) => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={queryClient}>
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
  };

  try {
    const issues = renderRoute("/projects/CORE");
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("tab", { name: "Issues" })).toHaveAttribute("aria-selected", "true");
    issues.unmount();

    const documents = renderRoute("/projects/CORE/documents");
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
    documents.unmount();

    const finished = renderRoute("/projects/CORE/finished");
    const heading = await screen.findByRole("heading", { name: /^(Core|Page not found)$/u });
    expect(heading).toHaveTextContent("Core");
    await screen.findByRole("table", { name: "Done issues table" });
    expect(await screen.findByRole("tab", { name: "Done 1" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(pagesWithFacts(done)).toHaveLength(1);
    finished.unmount();

    const document = renderRoute("/projects/CORE/documents/design-notes");
    await screen.findByTestId("artifact-header");
    expect(screen.getByRole("link", { name: "Project CORE" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents"
    );
    document.unmount();
  } finally {
    for (const read of documentReads) read.mockRestore();
    listProjectArchitectureSources.mockRestore();
    getInbox.mockRestore();
    getProjectArtifact.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjectArtifacts.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

const routerAddress = { key: "", pathname: "" };
function RouterAddress(): null {
  const location = useLocation();
  routerAddress.pathname = location.pathname;
  routerAddress.key = location.key;
  return null;
}

// If this test fails because it is brittle, delete it.
test("the credentials alias renders and times the Inbox, but not machine login", async () => {
  const user = userEvent.setup();
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const listMyAnswers = spyOn(api, "listMyAnswers").mockResolvedValue({
    limit: 50,
    offset: 0,
    rows: [],
    total: 0,
  });
  const capabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const identity = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const renderRoute = (path: string) =>
    render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );

  try {
    const alias = "/credentials/record-old-broker";
    const inbox = renderRoute(alias);
    await screen.findByRole("heading", { name: "Inbox" });
    expect(startView).toHaveBeenLastCalledWith(CREDENTIALS_PATH);
    expect(await screen.findByRole("button", { name: "Done" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    expect(screen.queryByRole("link", { name: "Answered by you" })).not.toBeInTheDocument();
    expect(listMyAnswers).not.toHaveBeenCalled();
    inbox.unmount();

    const answers = renderRoute("/answers");
    await screen.findByRole("heading", { name: "Inbox" });
    expect(await screen.findByRole("button", { name: "Done" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(
      await screen.findByText(
        "Nothing here yet. The threads you dismiss and the asks you answer come here."
      )
    ).toBeTruthy();
    expect(startView).toHaveBeenLastCalledWith(INBOX_PATH);
    expect(listMyAnswers).toHaveBeenCalledWith({ limit: 50, offset: 0 }, expect.any(AbortSignal));
    answers.unmount();

    const machinePath = "/credentials/machine";
    const machine = renderRoute(machinePath);
    await screen.findByRole("heading", { name: "Page not found" });
    expect(startView).toHaveBeenLastCalledWith(machinePath);
    await user.click(screen.getByRole("link", { name: "Back to inbox" }));
    await screen.findByRole("heading", { name: "Inbox" });
    expect(startView).toHaveBeenLastCalledWith(INBOX_PATH);
    machine.unmount();
  } finally {
    browserTimings.identifyBrowserUser(undefined);
    identity.mockRestore();
    startView.mockRestore();
    tracking.mockRestore();
    capabilities.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listMyAnswers.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

test("a failed identity refetch keeps the cached user's sidebar preference", async () => {
  const sidebarStorageKey = "dispatch.shell.sidebar:alice";
  const originalMatchMedia = window.matchMedia;
  const originalInnerWidth = window.innerWidth;
  const innerWidthDescriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  window.localStorage.setItem(sidebarStorageKey, "hidden");
  const whoAmI = spyOn(api, "whoAmI").mockRejectedValue(new Error("temporary outage"));
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() => expect(queryClient.getQueryState(["whoami"])?.status).toBe("error"));
    expect(screen.getByRole("button", { name: "Show sidebar" })).toBeTruthy();
  } finally {
    view.unmount();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.localStorage.removeItem(sidebarStorageKey);
    window.matchMedia = originalMatchMedia;
    if (innerWidthDescriptor === undefined) {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        value: originalInnerWidth,
      });
    } else {
      Object.defineProperty(window, "innerWidth", innerWidthDescriptor);
    }
  }
});

test.each([
  ["the app", "its main region"],
  ["the app, after a second failure and a read that the window's focus starts", "its main region"],
  ["the sign-in page", "Sign in with Google"],
] as const)(
  "Retry on the page that could not reach Dispatch is held while it reads, and hands the focus on to %s",
  async (comes, landing) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<{ event_head: string; kind: "user"; login: string }>();
    const failures = comes.includes("second failure") ? 2 : 1;
    let reads = 0;
    const app = renderApp({
      whoAmI: () => {
        reads += 1;
        return reads <= failures ? Promise.reject(new Error("temporary outage")) : answer.promise;
      },
    });
    try {
      await screen.findByRole("heading", { name: "Couldn't reach Dispatch." });
      const retry = screen.getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      if (failures === 2) {
        await waitFor(() => expect(reads).toBe(2));
        await afterFrameAndTasks();
        act(() => {
          focusManager.setFocused(false);
          focusManager.setFocused(true);
        });
      }
      await waitFor(() => expect(reads).toBe(failures + 1));
      expect(retry).toHaveAccessibleName("Retrying…");
      await user.keyboard("{Enter}");
      expect(reads).toBe(failures + 1);
      expect(document.activeElement).toBe(retry);

      if (comes === "the sign-in page") {
        await act(async () => answer.reject(new ApiError(401, { error: "no session" })));
        await screen.findByRole("link", { name: "Sign in with Google" });
      } else {
        await act(async () => answer.resolve({ event_head: "0", kind: "user", login: "alice" }));
        await screen.findByText(wholeText("Signed in as alice"));
      }
      for (const _ of [0, 1, 2]) await afterFrameAndTasks();
      const places = {
        "Sign in with Google": screen.queryByRole("link", { name: "Sign in with Google" }),
        "its main region": document.getElementById("main-content"),
      };
      expect(places[landing]).not.toBeNull();
      expect(document.activeElement).toBe(places[landing]);
    } finally {
      focusManager.setFocused(undefined);
      app.teardown();
    }
  }
);

test("a whoami 401 drops every other read the page holds", async () => {
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const whoAmI = spyOn(api, "whoAmI").mockRejectedValue(new ApiError(401, { error: "no session" }));
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "41", kind: "user", login: "alice" });
  queryClient.setQueryData(["issue", "CORE-1"], { key: "CORE-1", title: "Read before the 401" });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() => expect(queryClient.getQueryData(["issue", "CORE-1"])).toBeUndefined());
    expect(queryClient.getQueryState(["whoami"])?.status).toBe("error");
  } finally {
    view.unmount();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

test("a page identity change at an unchanged location leaves the focus on the body, while navigation focuses main", async () => {
  const user = userEvent.setup();
  const storageKey = userPreferenceStorageKey("alice", "issue.page");
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === MD_VIEWPORT_QUERY,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  window.localStorage.setItem(storageKey, "outline");
  const sockets = installFakeLiveSockets();
  const reads = [
    spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    }),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssue").mockRejectedValue(new ApiError(404, { error: "not_found" })),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1/threads"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
        <RouterAddress />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await screen.findByRole("heading", { name: "Issue not found" });
    expect(screen.getByTestId("main-content")).not.toHaveFocus();
    const navigation = within(screen.getByRole("navigation", { name: "App" })).getByRole("button", {
      name: "Open navigation",
    });
    act(() => navigation.focus());
    expect(navigation).toHaveFocus();
    await act(async () => {
      window.localStorage.setItem(storageKey, "tabs");
      window.dispatchEvent(
        new StorageEvent("storage", {
          key: storageKey,
          newValue: "tabs",
          oldValue: "outline",
          storageArea: window.localStorage,
        })
      );
    });
    await screen.findByRole("heading", { name: "Page not found" });
    expect(routerAddress.pathname).toBe("/issues/CORE-1/threads");
    expect(navigation.isConnected).toBe(false);
    expect(document.body).toHaveFocus();

    await user.click(screen.getByRole("link", { name: "Back to inbox" }));
    await waitFor(() => expect(routerAddress.pathname).toBe("/"));
    expect(screen.getByTestId("main-content")).toHaveFocus();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    for (const read of reads) read.mockRestore();
    window.localStorage.removeItem(storageKey);
    window.matchMedia = originalMatchMedia;
  }
});

const ADDRESSED_ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [],
  title: "The address starts here",
};
const OWNER_ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [],
  key: "CORE-2",
  number: 2,
  title: "The comment belongs here",
};
const OWNED_COMMENT: Comment = {
  ...readComment("9b1d7e52-4c3a-4f0e-8d21-6a5b3c2e1f40", 1),
  issue_key: OWNER_ISSUE.key,
};
const MISADDRESSED = buildIssuePath({
  id: OWNED_COMMENT.id,
  key: ADDRESSED_ISSUE.key,
  kind: "comment",
});
const OWNED_ADDRESS = buildIssuePath({
  id: OWNED_COMMENT.id,
  key: OWNER_ISSUE.key,
  kind: "comment",
});

const router: { navigate?: NavigateFunction } = {};
function RouterNavigate(): null {
  router.navigate = useNavigate();
  return null;
}

const OWNED_ROW = `[data-node-row][data-node-id="${OWNED_COMMENT.id}"]`;
function ownedRow(): HTMLElement | null {
  return document.querySelector<HTMLElement>(OWNED_ROW);
}

function loadOwnedCommentUnderAnotherKey() {
  const storageKey = userPreferenceStorageKey("alice", "issue.page");
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  window.localStorage.setItem(storageKey, "outline");
  const sockets = installFakeLiveSockets();
  const comment = Promise.withResolvers<void>();
  const owner = Promise.withResolvers<void>();
  const reads = [
    ...stubReads(),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssue").mockImplementation(async (key) => {
      if (key !== OWNER_ISSUE.key) return ADDRESSED_ISSUE;
      await owner.promise;
      return OWNER_ISSUE;
    }),
    spyOn(api, "getComment").mockImplementation(async () => {
      await comment.promise;
      return { comment: OWNED_COMMENT, replies: [] };
    }),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: OWNER_ISSUE.key,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: OWNER_ISSUE.key, tasks: [] }),
  ];
  (api.listComments as Mock<typeof api.listComments>).mockImplementation(async (key) =>
    key === OWNER_ISSUE.key ? [OWNED_COMMENT] : []
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${ADDRESSED_ISSUE.key}`, MISADDRESSED]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
        <RouterAddress />
        <RouterNavigate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    answerComment: () => act(async () => comment.resolve()),
    answerOwner: () => act(async () => owner.resolve()),
    done(): void {
      view.unmount();
      liveSocketFor(queryClient).close();
      sockets.restore();
      for (const read of reads) read.mockRestore();
      window.localStorage.removeItem(storageKey);
      window.matchMedia = originalMatchMedia;
    },
  };
}

test("an item's address under another issue's key, sent to the owner issue after the reader's key, keeps their focus until a new navigation", async () => {
  const page = loadOwnedCommentUnderAnotherKey();
  try {
    await waitFor(() => expect(api.getComment).toHaveBeenCalledWith(OWNED_COMMENT.id));
    const control = screen.getByRole("link", { name: "Skip to content" });
    act(() => {
      control.focus();
      control.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
    });
    expect(document.activeElement).toBe(control);

    await page.answerComment();
    await waitFor(() => expect(routerAddress.pathname).toBe(OWNED_ADDRESS));
    await act(nextFrame);
    expect(
      document.activeElement,
      "the page change to the owner issue took the focus from the reader's control"
    ).toBe(control);

    await page.answerOwner();
    await waitFor(() =>
      expect(ownedRow(), "the owner issue drew no row of the comment").not.toBeNull()
    );
    await act(nextFrame);
    await act(nextFrame);
    expect(
      document.activeElement,
      "the owner issue's row of the comment took the focus from the reader's control"
    ).toBe(control);

    await act(async () => router.navigate?.(`/issues/${ADDRESSED_ISSUE.key}`));
    await waitFor(() => expect(routerAddress.pathname).toBe(`/issues/${ADDRESSED_ISSUE.key}`));
    await act(async () => router.navigate?.(-1));
    await waitFor(() => expect(routerAddress.pathname).toBe(OWNED_ADDRESS));
    await waitFor(() =>
      expect(document.activeElement, "Back to the owner issue's entry landed on no row").toBe(
        ownedRow()
      )
    );

    await act(async () => router.navigate?.(-1));
    await waitFor(() => expect(routerAddress.pathname).toBe(`/issues/${ADDRESSED_ISSUE.key}`));
    await act(async () => router.navigate?.(1));
    await waitFor(() => expect(routerAddress.pathname).toBe(OWNED_ADDRESS));
    await waitFor(() =>
      expect(document.activeElement, "Forward to the owner issue's entry landed on no row").toBe(
        ownedRow()
      )
    );

    act(() => {
      control.focus();
      control.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Shift" }));
    });
    await act(async () => router.navigate?.(OWNED_ADDRESS));
    await waitFor(() =>
      expect(document.activeElement, "following the owner address again landed on no row").toBe(
        ownedRow()
      )
    );
  } finally {
    page.done();
  }
});

test("an item's address under another issue's key, sent to the owner issue before the reader acts, lands on main and then on the comment's row", async () => {
  const page = loadOwnedCommentUnderAnotherKey();
  try {
    await waitFor(() => expect(api.getComment).toHaveBeenCalledWith(OWNED_COMMENT.id));
    expect(document.activeElement).toBe(document.body);

    await page.answerComment();
    await waitFor(() => expect(routerAddress.pathname).toBe(OWNED_ADDRESS));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the page change to the owner issue left the focus off main"
      ).toBe(screen.getByTestId("main-content"))
    );

    await page.answerOwner();
    await waitFor(() =>
      expect(document.activeElement, "the owner issue's row of the comment took no focus").toBe(
        ownedRow()
      )
    );
  } finally {
    page.done();
  }
});

// If this test fails because it is brittle, delete it.
test("desktop shell persists collapsed sidebars and gives the main region the full layout", async () => {
  const user = userEvent.setup();
  const sidebarStorageKey = "dispatch.shell.sidebar:alice";
  const marginStorageKey = "dispatch.shell.margin:alice";
  const marginWidthStorageKey = "dispatch.shell.margin-width:alice";
  const originalMatchMedia = window.matchMedia;
  const originalInnerWidth = window.innerWidth;
  const innerWidthDescriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  window.localStorage.removeItem(sidebarStorageKey);
  window.localStorage.removeItem(marginStorageKey);
  window.localStorage.removeItem(marginWidthStorageKey);
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const unread = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
  const issueReads = [
    spyOn(api, "getIssue").mockRejectedValue(unread),
    spyOn(api, "listComments").mockRejectedValue(unread),
    spyOn(api, "listIssueAsks").mockRejectedValue(unread),
  ];
  try {
    const first = render(
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await screen.findByRole("navigation", { name: "Navigation" });
      (await screen.findByRole("separator", { name: "Resize margin" })).focus();
      await user.keyboard("{ArrowLeft}");
      await waitFor(() => expect(window.localStorage.getItem(marginWidthStorageKey)).toBe("408"));
      await user.click(screen.getByRole("button", { name: "Hide sidebar" }));
      await user.click(screen.getByRole("button", { name: "Hide margin" }));

      expect(screen.getByRole("button", { name: "Show sidebar" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Show margin" })).toBeTruthy();
      expect(screen.getByTestId("main-content")).toHaveAttribute("data-shell-layout", "full-width");
      const main = screen.getByTestId("main-content");
      expect(main).toHaveClass("xl:w-full");
      expect(main).toHaveClass("xl:pl-20");
      expect(main).toHaveClass("xl:pr-20");
      expect(window.localStorage.getItem(sidebarStorageKey)).toBe("hidden");
      expect(window.localStorage.getItem(marginStorageKey)).toBe("hidden");
    } finally {
      first.unmount();
    }

    const second = render(
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await screen.findByRole("button", { name: "Show sidebar" });
      expect(screen.getByRole("button", { name: "Show margin" })).toBeTruthy();

      await user.click(screen.getByRole("button", { name: "Show margin" }));
      expect(screen.getByTestId("desktop-margin-shell").getAttribute("style")).toContain(
        "width: 408px"
      );
      await user.click(screen.getByRole("button", { name: "Show sidebar" }));

      await screen.findByRole("navigation", { name: "Navigation" });
      expect(screen.getByRole("button", { name: "Hide margin" })).toBeTruthy();
      expect(screen.getByTestId("main-content")).toHaveAttribute("data-shell-layout", "standard");
    } finally {
      second.unmount();
    }
  } finally {
    for (const read of issueReads) read.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.localStorage.removeItem(sidebarStorageKey);
    window.localStorage.removeItem(marginStorageKey);
    window.localStorage.removeItem(marginWidthStorageKey);
    window.matchMedia = originalMatchMedia;
    if (innerWidthDescriptor === undefined) {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        value: originalInnerWidth,
      });
    } else {
      Object.defineProperty(window, "innerWidth", innerWidthDescriptor);
    }
  }
});

async function renderSignedIn(whoAmI: () => Promise<AuthenticatedUser>, path = "/") {
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const spies = [
    spyOn(api, "whoAmI").mockImplementation(whoAmI),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "listProjectArtifacts").mockResolvedValue({
      items: [],
      limit: 200,
      offset: 0,
      total: 0,
    }),
    spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]),
    spyOn(api, "listAgentTokens").mockResolvedValue([]),
    spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    }),
    spyOn(api, "getCredentialGrants").mockResolvedValue([]),
    spyOn(api, "getSignIns").mockResolvedValue([]),
    spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <RouterAddress />
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findByText(wholeText("Signed in as alice"));
  return () => {
    view.unmount();
    liveSocketFor(queryClient).close();
    for (const spy of spies) spy.mockRestore();
    window.matchMedia = originalMatchMedia;
  };
}

for (const held of [true, false]) {
  test(`go shortcuts respect a ${held ? "held" : "settled"} press on the current and next route`, async () => {
    const sockets = installFakeLiveSockets();
    const teardown = await renderSignedIn(
      async () => ({ event_head: "0", kind: "user", login: "alice" }),
      "/projects/CORE/issues"
    );
    const user = userEvent.setup();
    let settleWrite = () => {};
    const action = render(
      <button
        type="button"
        {...heldPress(false, () => {
          const press = pressOfWrite();
          actionWriteBegins(press);
          settleWrite = pressWriteOut(press);
        })}
      >
        Save draft
      </button>
    );
    try {
      const control = action.getByRole("button", { name: "Save draft" });
      for (const [keys, path] of [
        ["gd", "/projects/CORE/documents"],
        ["ga", "/agents"],
        ["gs", "/settings"],
        ["gi", "/"],
      ] as const) {
        for (const same of [false, true]) {
          expect(routerAddress.pathname === path).toBe(same);
          const previous = routerAddress.key;
          await user.click(control);
          expect(pressIsArmedOwn(control)).toBe(true);
          if (!held) {
            settleWrite();
            await waitFor(() => expect(pressIsArmedOwn(control)).toBe(false));
          }
          expect(pressIsArmedOwn(control)).toBe(held);
          await user.keyboard(keys);
          await waitFor(() => expect(routerAddress.key).not.toBe(previous));
          expect(routerAddress.pathname).toBe(path);
          expect(pressIsArmedOwn(control)).toBe(same && held);
          if (held) {
            settleWrite();
            await waitFor(() => expect(pressIsArmedOwn(control)).toBe(false));
          }
        }
      }
    } finally {
      endPressOnLeaving();
      action.unmount();
      teardown();
      sockets.restore();
    }
  });
}

test("the connection pill follows the live socket: none while it connects, Reconnecting… once lost, and a Reload once two minutes pass", async () => {
  const sockets = installFakeLiveSockets();
  const teardown = await renderSignedIn(async () => ({
    event_head: "0",
    kind: "user",
    login: "alice",
  }));
  await waitFor(() => expect(sockets.sockets).toHaveLength(1));
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    expect(sockets.sockets).toHaveLength(1);
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();
    act(() => sockets.latest().open());
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();

    act(() => sockets.latest().drop(1006));
    expect(screen.getByTestId("connection-pill").textContent).toBe("Reconnecting…");

    act(() => {
      for (let ran = 0; ran < 120_000; ran += 500) {
        jest.advanceTimersByTime(500);
        const socket = sockets.latest();
        if (socket.readyState === 0) socket.drop(1006);
      }
    });
    const pill = screen.getByTestId("connection-pill");
    expect(pill).toHaveTextContent("Live updates are not reaching this page");
    expect(within(pill).getByRole("button", { name: "Reload" })).toBeTruthy();

    const attempts = sockets.sockets.length;
    act(() => jest.advanceTimersByTime(16_000));
    expect(sockets.sockets).toHaveLength(attempts + 1);
    act(() => sockets.latest().open());
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();

    act(() => sockets.latest().drop(4001));
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();
  } finally {
    realClock();
    random.mockRestore();
    teardown();
    sockets.restore();
  }
});

test("the connection pill's Reload waits for the open document's save, holds while unsaved input shows, and a second press reloads", async () => {
  const sockets = installFakeLiveSockets();
  const teardown = await renderSignedIn(async () => ({
    event_head: "0",
    kind: "user",
    login: "alice",
  }));
  await waitFor(() => expect(sockets.sockets).toHaveLength(1));
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-pill-reload");
  const refused = { unsaved: [{ from: 1, text: "refused by the store", to: 1 }] };
  const press = () =>
    user.click(
      within(screen.getByTestId("connection-pill")).getByRole("button", { name: "Reload" })
    );
  try {
    act(() => sockets.latest().open());
    act(() => sockets.latest().drop(1006));
    act(() => {
      for (let ran = 0; ran < 120_000; ran += 500) {
        jest.advanceTimersByTime(500);
        const socket = sockets.latest();
        if (socket.readyState === 0) socket.drop(1006);
      }
    });

    await press();
    expect(save.asked(), "the press asked the document's save").toBe(1);
    expect(reload).not.toHaveBeenCalled();
    await act(async () => {
      save.answer(refused);
      await settle();
    });
    expect(reload.mock.calls.length, "the first press reloads nothing").toBe(0);
    expect(screen.getByTestId("connection-pill")).toHaveTextContent("not saved");

    await press();
    await act(async () => {
      save.answer(refused);
      await settle();
    });
    expect(reload).toHaveBeenCalledTimes(1);
  } finally {
    save.close();
    realClock();
    reload.mockRestore();
    random.mockRestore();
    teardown();
    sockets.restore();
  }
});

test("a live socket refused once the person is signed out takes the page to sign-in", async () => {
  const sockets = installFakeLiveSockets();
  let signedIn = true;
  const teardown = await renderSignedIn(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  await waitFor(() => expect(sockets.sockets).toHaveLength(1));
  try {
    act(() => sockets.latest().open());
    signedIn = false;
    act(() => sockets.latest().drop(1008));
    await screen.findByRole("link", { name: "Sign in with Google" });
  } finally {
    teardown();
    sockets.restore();
  }
});

test("a live view stays mounted when the route changes", async () => {
  const session = "01a0e090-4848-7473-acc5-fc96e6a646d3";
  const originalMatchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const sockets = installFakeLiveSockets();
  const { listAgentStates, listAgents } = answerRegistry([
    {
      capabilities: ["aside", "btw", "steer"],
      dir: "/workspaces/legion",
      host: "planner-host",
      last_activity: null,
      last_seen: Date.now(),
      machine_id: "planner-host",
      open_asks: 0,
      roles: [],
      session_id: session,
      state: "running",
      title: "Planner",
    },
  ]);
  const reads = [
    listAgents,
    listAgentStates,
    answerAgentStates(),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/agents/${session}/live`]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
        <RouterAddress />
        <RouterNavigate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const live = await screen.findByTestId("agent-live-view");
    expect(live.getAttribute("data-session-id")).toBe(session);
    await waitFor(() => expect(live.getAttribute("data-front")).toBe("true"));
    const socket = sockets.latest();
    act(() => socket.open());
    const watches = () =>
      socket
        .subscribes()
        .filter((frame) => frame.view.kind === "agent" && frame.view.session_id === session);
    await waitFor(() => expect(watches()).toHaveLength(1));
    const watch = watches()[0]?.sub;

    await act(async () => {
      await router.navigate?.("/agents");
    });
    await waitFor(() => expect(routerAddress.pathname).toBe("/agents"));
    await waitFor(() => expect(live.getAttribute("data-front")).toBe("false"));
    expect(live.isConnected).toBe(true);

    await act(async () => {
      await router.navigate?.(-1);
    });
    await waitFor(() => expect(routerAddress.pathname).toBe(`/agents/${session}/live`));
    await waitFor(() => expect(live.getAttribute("data-front")).toBe("true"));
    expect(screen.getAllByTestId("agent-live-view")).toEqual([live]);
    expect(sockets.sockets).toEqual([socket]);
    expect(watches().map((frame) => frame.sub)).toEqual([watch]);
    expect(socket.unsubscribes().filter((frame) => frame.sub === watch)).toEqual([]);
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    for (const read of reads) read.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});
